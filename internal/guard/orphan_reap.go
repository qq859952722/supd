package guard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
)

// enforcePolicies 评估孤儿进程树的资源熔断与自动查杀策略（Q-01-001）。
// 前置条件：trees 须由当前有效快照构建；跳过 Ignored 条目。
// 副作用：在锁外按风险优先级执行 SIGTERM/SIGKILL 并追加审计日志。
func (g *OrphanGuard) enforcePolicies(ctx context.Context, cfg config.OrphanGuardConfig, trees []OrphanProcessTree) {
	if len(trees) == 0 {
		return
	}

	type killPlan struct {
		tree   OrphanProcessTree
		action string
		reason string
	}
	var plans []killPlan
	planned := make(map[int]bool)

	for _, t := range trees {
		if t.Ignored {
			continue
		}
		// 1. 资源熔断优先检查（适用于任意策略档位）
		if cfg.MaxMemoryMB > 0 && t.MemoryMB >= float64(cfg.MaxMemoryMB) {
			plans = append(plans, killPlan{
				tree:   t,
				action: "resource_fuse",
				reason: fmt.Sprintf("内存占用 %.1f MB 超过熔断上限 %d MB", t.MemoryMB, cfg.MaxMemoryMB),
			})
			planned[t.PID] = true
			continue
		}
		if cfg.MaxLifetimeMinutes > 0 && t.AgeSeconds >= int64(cfg.MaxLifetimeMinutes)*60 {
			plans = append(plans, killPlan{
				tree:   t,
				action: "resource_fuse",
				reason: fmt.Sprintf("存活 %d 分钟超过熔断上限 %d 分钟", t.AgeSeconds/60, cfg.MaxLifetimeMinutes),
			})
			planned[t.PID] = true
			continue
		}
		// 2. 周期策略（reap_residual / reap_all）
		if cfg.AutoAction == "reap_residual" && t.RiskCategory == RiskResidualStopped && t.AgeSeconds >= int64(cfg.GracePeriodSeconds) {
			plans = append(plans, killPlan{
				tree:   t,
				action: "auto_reap",
				reason: fmt.Sprintf("关联服务/扩展已停止且残留超过 %ds 宽限期", cfg.GracePeriodSeconds),
			})
			planned[t.PID] = true
			continue
		}
		if cfg.AutoAction == "reap_all" && t.AgeSeconds >= int64(cfg.GracePeriodSeconds) {
			plans = append(plans, killPlan{
				tree:   t,
				action: "auto_reap",
				reason: fmt.Sprintf("严格模式：孤儿存活超过 %ds 宽限期", cfg.GracePeriodSeconds),
			})
			planned[t.PID] = true
			continue
		}
	}

	// 3. 孤儿总数熔断（淘汰最老/已停优先）
	if cfg.MaxOrphanCount > 0 {
		var unignored []OrphanProcessTree
		for _, t := range trees {
			if !t.Ignored && !planned[t.PID] {
				unignored = append(unignored, t)
			}
		}
		if len(unignored) > cfg.MaxOrphanCount {
			sort.Slice(unignored, func(i, j int) bool {
				if unignored[i].RiskCategory != unignored[j].RiskCategory {
					return riskRank(unignored[i].RiskCategory) < riskRank(unignored[j].RiskCategory)
				}
				return unignored[i].AgeSeconds > unignored[j].AgeSeconds
			})
			excess := len(unignored) - cfg.MaxOrphanCount
			for i := 0; i < excess; i++ {
				t := unignored[i]
				plans = append(plans, killPlan{
					tree:   t,
					action: "resource_fuse",
					reason: fmt.Sprintf("容器孤儿总数超过上限 %d", cfg.MaxOrphanCount),
				})
				planned[t.PID] = true
			}
		}
	}

	killTimeout := time.Duration(cfg.KillTimeoutSeconds) * time.Second
	if killTimeout <= 0 {
		killTimeout = 5 * time.Second
	}
	for _, p := range plans {
		if ctx.Err() != nil {
			return
		}
		err := g.killSingleOrphanTree(p.tree, false, killTimeout)
		g.recordAudit(OrphanAuditEntry{
			Time:          time.Now().Format(time.RFC3339),
			PID:           p.tree.PID,
			Command:       p.tree.Command,
			OriginService: p.tree.OriginService,
			VirtualSystem: p.tree.VirtualSystem,
			RiskCategory:  p.tree.RiskCategory,
			Action:        p.action,
			Reason:        p.reason,
			ReleasedMemMB: p.tree.MemoryMB,
			Success:       err == nil,
			Error:         errString(err),
		})
		origin := p.tree.OriginService
		if origin == "" {
			origin = "未知来源"
		}
		// C-03 / A-14-04：自动清理或触发资源熔断时同步发布 system_resource_warning 事件（规格 §2.17.1）
		if g.hooks.OnEvent != nil {
			g.hooks.OnEvent(map[string]any{
				"category":        "orphan_guard",
				"action":          p.action,
				"pid":             p.tree.PID,
				"comm":            p.tree.Comm,
				"origin_service":  origin,
				"virtual_system":  p.tree.VirtualSystem,
				"risk_category":   p.tree.RiskCategory,
				"released_mem_mb": p.tree.MemoryMB,
				"success":         err == nil,
				"reason":          p.reason,
				"message": fmt.Sprintf("已自动清理孤儿进程 PID %d (%s，来源: %s，释放 %.1f MB)：%s",
					p.tree.PID, p.tree.Comm, origin, p.tree.MemoryMB, p.reason),
			})
		}
		if cfg.EffectiveNotifyOnAction() && g.hooks.OnNotify != nil {
			level := "info"
			if p.action == "resource_fuse" {
				level = "warning"
			}
			g.hooks.OnNotify(level, fmt.Sprintf("已自动清理孤儿进程 PID %d (%s，来源: %s，释放 %.1f MB)：%s",
				p.tree.PID, p.tree.Comm, origin, p.tree.MemoryMB, p.reason))
		}
	}
}

func (g *OrphanGuard) emitDetectNotifications(newTrees []OrphanProcessTree) {
	if g.hooks.OnEvent != nil {
		g.hooks.OnEvent(map[string]any{
			"category": "orphan_guard",
			"count":    len(newTrees),
			"pids":     collectTreePIDsList(newTrees),
			"message":  fmt.Sprintf("检测到 %d 个新孤儿进程树", len(newTrees)),
		})
	}
	if g.hooks.OnNotify != nil {
		var parts []string
		for i, t := range newTrees {
			if i >= 3 {
				parts = append(parts, fmt.Sprintf("等共 %d 个", len(newTrees)))
				break
			}
			origin := t.OriginService
			if origin == "" {
				origin = "未知来源"
			}
			parts = append(parts, fmt.Sprintf("PID %d(%s/%s, %.1fMB)", t.PID, t.Comm, origin, t.MemoryMB))
		}
		g.hooks.OnNotify("warning", "检测到脱管孤儿进程："+strings.Join(parts, "、"))
	}
}

// CleanupForService 服务停止/重启/删除前自动连带清扫归属该服务的脱管孤儿进程。
func (g *OrphanGuard) CleanupForService(ctx context.Context, serviceName string) KillResult {
	g.mu.Lock()
	active := g.active
	enabled := g.cfg.EffectiveCleanupOnServiceStop()
	killTimeout := time.Duration(g.cfg.KillTimeoutSeconds) * time.Second
	g.mu.Unlock()
	if !active || !enabled || serviceName == "" {
		return KillResult{}
	}
	if killTimeout <= 0 {
		killTimeout = 5 * time.Second
	}

	// 快速扫描一次直接查找归属 serviceName 的非受管孤儿（不等待 3s 确认期）
	trees := g.findImmediateOrphans(func(t OrphanProcessTree) bool {
		return t.OriginService == serviceName && !t.Ignored
	})
	return g.executeBatchKillCtx(ctx, trees, false, killTimeout, "service_stop_cleanup", fmt.Sprintf("服务 %s 停止连带清扫", serviceName))
}

// CleanupForSystem 删除/重导虚拟系统前清扫驻留在该虚拟系统内的孤儿进程。
func (g *OrphanGuard) CleanupForSystem(ctx context.Context, systemName string) KillResult {
	g.mu.Lock()
	active := g.active
	killTimeout := time.Duration(g.cfg.KillTimeoutSeconds) * time.Second
	g.mu.Unlock()
	if !active || systemName == "" {
		return KillResult{}
	}
	if killTimeout <= 0 {
		killTimeout = 3 * time.Second
	}
	trees := g.findImmediateOrphans(func(t OrphanProcessTree) bool {
		return t.VirtualSystem == systemName && !t.Ignored
	})
	return g.executeBatchKillCtx(ctx, trees, false, killTimeout, "system_cleanup", fmt.Sprintf("虚拟系统 %s 变更前清扫", systemName))
}

// ShutdownSweep supd 关机最后阶段清扫容器内残留孤儿，避免 docker stop 干等 30s 超时。
func (g *OrphanGuard) ShutdownSweep(ctx context.Context) KillResult {
	g.mu.Lock()
	active := g.active
	g.mu.Unlock()
	if !active || ctx.Err() != nil {
		return KillResult{}
	}
	// A-14-3 修复：关机收尾清扫遵守忽略豁免策略，不强杀已豁免（orphan_policy: ignore / 白名单 / 临时忽略）的进程树
	trees := g.findImmediateOrphans(func(t OrphanProcessTree) bool { return !t.Ignored })
	if len(trees) == 0 {
		return KillResult{}
	}
	graceTimeout := 2 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		rem := time.Until(deadline)
		if rem <= 0 {
			return KillResult{}
		}
		if rem < graceTimeout {
			graceTimeout = rem
		}
	}
	slog.Info("关机收尾：正在清扫容器残留孤儿进程", "count", len(trees), "grace_timeout", graceTimeout)
	return g.executeBatchKillCtx(ctx, trees, false, graceTimeout, "shutdown_sweep", "supd 关机收尾全量清扫")
}

func (g *OrphanGuard) findImmediateOrphans(match func(OrphanProcessTree) bool) []OrphanProcessTree {
	snap := g.snapEngine.Snapshot(true)
	services := map[string]ServiceMeta{}
	if g.hooks.GetServices != nil {
		services = g.hooks.GetServices()
	}

	managedSet := make(map[int]bool, 64)
	activePGIDs := make(map[int]bool, len(services))
	var roots []int
	for _, sm := range services {
		if sm.PID > 0 {
			roots = append(roots, sm.PID)
			if sm.PGID > 0 {
				activePGIDs[sm.PGID] = true
			} else {
				activePGIDs[sm.PID] = true
			}
		}
	}
	for pid := range core.ListManagedPIDs() {
		roots = append(roots, pid)
	}
	var mark func(pid, depth int)
	mark = func(pid, depth int) {
		if depth > 32 || managedSet[pid] {
			return
		}
		if _, ok := snap.Procs[pid]; !ok {
			return
		}
		managedSet[pid] = true
		for _, c := range snap.Children[pid] {
			mark(c, depth+1)
		}
	}
	for _, r := range roots {
		mark(r, 0)
	}
	for pid, rp := range snap.Procs {
		if activePGIDs[rp.PGID] && !managedSet[pid] {
			mark(pid, 0)
		}
	}

	now := time.Now()
	var matched []OrphanProcessTree
	g.mu.Lock()
	for _, rp := range snap.Procs {
		if !isOrphanCandidate(rp, g.supdPID, managedSet) {
			continue
		}
		tree := g.buildOrphanTreeLocked(snap, rp, services, now, now)
		if match(tree) {
			matched = append(matched, tree)
		}
	}
	g.mu.Unlock()
	return matched
}

// GetOverview 获取孤儿治理中心完整数据快照（前端 /orphans 页与 CLI 复用）。
func (g *OrphanGuard) GetOverview(forceScan bool) OrphanOverviewResponse {
	return g.GetOverviewContext(context.Background(), forceScan)
}

// GetOverviewContext 带上下文获取孤儿治理中心只读快照（A14-02：仅扫描不执行自动查杀）。
func (g *OrphanGuard) GetOverviewContext(ctx context.Context, forceScan bool) OrphanOverviewResponse {
	if forceScan {
		g.ScanOnly(ctx, true)
	}

	g.mu.Lock()
	env := g.env
	PopulateMemoryStats(&env)
	active := g.active
	inactiveWhy := g.inactiveWhy
	cfg := g.cfg
	stage := g.adaptiveMode
	lastScan := ""
	if !g.lastScanAt.IsZero() {
		lastScan = g.lastScanAt.Format(time.RFC3339)
	}
	trees := make([]OrphanProcessTree, 0, len(g.confirmed))
	for _, st := range g.confirmed {
		trees = append(trees, st.tree)
	}
	leaks := append([]DeletedFileLeak(nil), g.deletedLeaks...)
	if leaks == nil {
		leaks = []DeletedFileLeak{}
	}
	audit := append([]OrphanAuditEntry(nil), g.auditLog...)
	if audit == nil {
		audit = []OrphanAuditEntry{}
	}
	g.mu.Unlock()

	sort.Slice(trees, func(i, j int) bool {
		if trees[i].Ignored != trees[j].Ignored {
			return !trees[i].Ignored
		}
		if trees[i].RiskCategory != trees[j].RiskCategory {
			return riskRank(trees[i].RiskCategory) < riskRank(trees[j].RiskCategory)
		}
		return trees[i].MemoryMB > trees[j].MemoryMB
	})

	intervalSec := cfg.ScanIntervalSeconds
	if intervalSec == 0 {
		if stage == "active" {
			intervalSec = 10
		} else {
			intervalSec = 60
		}
	}

	var stats OrphanSummaryStats
	for _, t := range trees {
		stats.TotalTrees++
		stats.TotalProcesses += 1 + t.ChildCount
		stats.TotalCPUPercent += t.CPUPercent
		stats.TotalMemoryMB += t.MemoryMB
		stats.DeletedOpenTotal += t.DeletedOpenMB
		if t.Ignored {
			stats.IgnoredCount++
		} else {
			switch t.RiskCategory {
			case RiskResidualStopped:
				stats.ResidualCount++
			case RiskEscapedRunning:
				stats.EscapedCount++
			default:
				stats.UnattributedCnt++
			}
		}
	}

	return OrphanOverviewResponse{
		Env:                env,
		Active:             active,
		InactiveReason:     inactiveWhy,
		Config:             cfg,
		CurrentIntervalSec: intervalSec,
		AdaptiveStage:      stage,
		LastScanAt:         lastScan,
		Summary:            stats,
		Orphans:            trees,
		DeletedFileLeaks:   leaks,
		AuditLog:           audit,
	}
}

// EscapedOrphansForService 返回当前归属于指定服务的脱管孤儿树（供服务详情进程页联动展示）。
func (g *OrphanGuard) EscapedOrphansForService(serviceName string) []OrphanProcessTree {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]OrphanProcessTree, 0)
	for _, st := range g.confirmed {
		if st.tree.OriginService == serviceName {
			out = append(out, st.tree)
		}
	}
	return out
}

// OrphansByVirtualSystem 返回每个虚拟系统名下关联的未豁免孤儿数（供 /systems 页卡片角标展示）。
func (g *OrphanGuard) OrphansByVirtualSystem() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	counts := make(map[string]int)
	for _, st := range g.confirmed {
		if !st.tree.Ignored && st.tree.VirtualSystem != "" {
			counts[st.tree.VirtualSystem]++
		}
	}
	return counts
}

// KillByRequest 执行 API/CLI 手动终止（支持指定 PID 列表，或 scope="residual"/"all"）。
func (g *OrphanGuard) KillByRequest(targets []ProcKey, scope string, force bool) KillResult {
	g.mu.Lock()
	killTimeout := time.Duration(g.cfg.KillTimeoutSeconds) * time.Second
	if killTimeout <= 0 {
		killTimeout = 5 * time.Second
	}
	var selected []OrphanProcessTree
	if len(targets) > 0 {
		targetMap := make(map[int]int64, len(targets))
		for _, t := range targets {
			targetMap[t.PID] = t.StartTimeTicks
		}
		for _, st := range g.confirmed {
			wantTicks, ok := targetMap[st.tree.PID]
			if !ok {
				continue
			}
			if wantTicks == 0 || wantTicks == st.tree.StartTimeTicks {
				selected = append(selected, st.tree)
			}
		}
	} else if scope == "residual" {
		for _, st := range g.confirmed {
			if !st.tree.Ignored && st.tree.RiskCategory == RiskResidualStopped {
				selected = append(selected, st.tree)
			}
		}
	} else if scope == "all" {
		for _, st := range g.confirmed {
			if !st.tree.Ignored {
				selected = append(selected, st.tree)
			}
		}
	}
	g.mu.Unlock()

	reason := "管理员手动终止"
	if force {
		reason = "管理员手动强制杀死 (SIGKILL)"
	}
	res := g.executeBatchKill(selected, force, killTimeout, "manual_kill", reason)
	// A14-02 修复：手动杀指定目标后仅做只读快照刷新，避免顺带触发 auto_reap 误杀其他孤儿
	g.ScanOnly(context.Background(), true)
	g.NotifyLifecycleEvent("manual_kill")
	return res
}

// IgnoreOrphan 将指定孤儿加入临时忽略或永久命令白名单。
func (g *OrphanGuard) IgnoreOrphan(pid int, startTicks int64, command string, temporary bool) error {
	if temporary {
		g.mu.Lock()
		defer g.mu.Unlock()
		for k, st := range g.confirmed {
			if k.PID == pid && (startTicks == 0 || k.StartTimeTicks == startTicks) {
				g.tempIgnored[k] = struct{}{}
				st.tree.Ignored = true
				st.tree.IgnoreReason = "temp"
				st.tree.AutoReapInSeconds = nil
				return nil
			}
		}
		return fmt.Errorf("orphan pid %d not found", pid)
	}
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return fmt.Errorf("command is required for persistent whitelist")
	}
	if g.hooks.OnPersistIgnoreCommand != nil {
		if err := g.hooks.OnPersistIgnoreCommand(cmd, true); err != nil {
			return err
		}
	}
	g.recomputeIgnored(cmd, true)
	return nil
}

const ignoreReasonCommandWhitelist = "command_whitelist"

// recomputeTreeIgnoreStateLocked 按统一优先级刷新单棵 confirmed 孤儿树的豁免状态。
// 优先级：temp > command_whitelist > service_policy > 未豁免。
func (g *OrphanGuard) recomputeTreeIgnoreStateLocked(k ProcKey, st *trackedOrphanState) {
	if _, tmp := g.tempIgnored[k]; tmp {
		st.tree.Ignored = true
		st.tree.IgnoreReason = "temp"
		st.tree.AutoReapInSeconds = nil
		return
	}
	if matchesIgnoreCommand(st.tree.Comm, st.tree.Command, g.cfg.IgnoreCommands) {
		st.tree.Ignored = true
		st.tree.IgnoreReason = ignoreReasonCommandWhitelist
		st.tree.AutoReapInSeconds = nil
		return
	}
	if st.tree.OriginService != "" && g.lastServicePolicy[st.tree.OriginService] == "ignore" {
		st.tree.Ignored = true
		st.tree.IgnoreReason = "service_policy"
		st.tree.AutoReapInSeconds = nil
		return
	}
	st.tree.Ignored = false
	st.tree.IgnoreReason = ""
}

// recomputeIgnored 在内存中即时刷新 confirmed 孤儿树的白名单豁免状态（A-14-02：避免全盘 ScanAndEnforce）。
func (g *OrphanGuard) recomputeIgnored(cmd string, add bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if add {
		found := false
		for _, c := range g.cfg.IgnoreCommands {
			if c == cmd {
				found = true
				break
			}
		}
		if !found {
			g.cfg.IgnoreCommands = append(g.cfg.IgnoreCommands, cmd)
		}
	} else {
		next := make([]string, 0, len(g.cfg.IgnoreCommands))
		for _, c := range g.cfg.IgnoreCommands {
			if c != cmd {
				next = append(next, c)
			}
		}
		g.cfg.IgnoreCommands = next
	}
	for k, st := range g.confirmed {
		g.recomputeTreeIgnoreStateLocked(k, st)
	}
}

// UnignoreOrphan 移除临时忽略或永久命令白名单。
func (g *OrphanGuard) UnignoreOrphan(pid int, startTicks int64, command string) error {
	if pid > 0 {
		g.mu.Lock()
		for k, st := range g.confirmed {
			if k.PID == pid && (startTicks == 0 || k.StartTimeTicks == startTicks) {
				delete(g.tempIgnored, k)
				g.recomputeTreeIgnoreStateLocked(k, st)
			}
		}
		g.mu.Unlock()
		return nil
	}
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return fmt.Errorf("pid or command is required")
	}
	if g.hooks.OnPersistIgnoreCommand != nil {
		if err := g.hooks.OnPersistIgnoreCommand(cmd, false); err != nil {
			return err
		}
	}
	g.recomputeIgnored(cmd, false)
	return nil
}

func (g *OrphanGuard) executeBatchKill(trees []OrphanProcessTree, force bool, timeout time.Duration, action, reason string) KillResult {
	return g.executeBatchKillCtx(context.Background(), trees, force, timeout, action, reason)
}

// errOrphanAlreadyKilling 表示该孤儿树根正由另一并发路径执行查杀，调用方应计入 Skipped 而非 Killed。
var errOrphanAlreadyKilling = errors.New("orphan process tree is already being killed")

func (g *OrphanGuard) executeBatchKillCtx(ctx context.Context, trees []OrphanProcessTree, force bool, timeout time.Duration, action, reason string) KillResult {
	res := KillResult{Requested: len(trees)}
	for _, t := range trees {
		if ctx.Err() != nil {
			break
		}
		if err := g.killSingleOrphanTreeCtx(ctx, t, force, timeout); err != nil {
			res.Skipped++
			if errors.Is(err, errOrphanAlreadyKilling) {
				continue
			}
			res.Errors = append(res.Errors, fmt.Sprintf("PID %d: %v", t.PID, err))
			g.recordAudit(OrphanAuditEntry{
				Time:          time.Now().Format(time.RFC3339),
				PID:           t.PID,
				Command:       t.Command,
				OriginService: t.OriginService,
				VirtualSystem: t.VirtualSystem,
				RiskCategory:  t.RiskCategory,
				Action:        action,
				Reason:        reason,
				Success:       false,
				Error:         err.Error(),
			})
		} else {
			res.Killed++
			res.ReleasedMemMB += t.MemoryMB
			g.recordAudit(OrphanAuditEntry{
				Time:          time.Now().Format(time.RFC3339),
				PID:           t.PID,
				Command:       t.Command,
				OriginService: t.OriginService,
				VirtualSystem: t.VirtualSystem,
				RiskCategory:  t.RiskCategory,
				Action:        action,
				Reason:        reason,
				ReleasedMemMB: t.MemoryMB,
				Success:       true,
			})
		}
	}
	return res
}

// killSingleOrphanTree 防 PID 复用与防 fork 逃逸的安全查杀实现。
func (g *OrphanGuard) killSingleOrphanTree(tree OrphanProcessTree, force bool, graceTimeout time.Duration) error {
	return g.killSingleOrphanTreeCtx(context.Background(), tree, force, graceTimeout)
}

// killSingleOrphanTreeCtx 安全查杀单个孤儿进程树（Q-01-001）。
// 前置条件：拒绝 PID<=1/自身/受管 PID，按 killingPIDs 互斥，并二次校验 StartTimeTicks 防 PID 复用。
// 副作用：SIGSTOP 冻结后收集整棵子树发信号并释放，避免 fork 逃逸。
func (g *OrphanGuard) killSingleOrphanTreeCtx(ctx context.Context, tree OrphanProcessTree, force bool, graceTimeout time.Duration) error {
	if tree.PID <= 1 || tree.PID == g.supdPID {
		return fmt.Errorf("refuse to signal protected pid %d", tree.PID)
	}
	if core.IsManagedPID(tree.PID) {
		return fmt.Errorf("pid %d is managed", tree.PID)
	}
	// H-07-2 修复：按树根 PID 互斥，防止并发清理路径交叉发送 SIGSTOP/SIGCONT。
	g.mu.Lock()
	if g.killingPIDs == nil {
		g.killingPIDs = make(map[int]bool)
	}
	if g.killingPIDs[tree.PID] {
		g.mu.Unlock()
		return errOrphanAlreadyKilling
	}
	g.killingPIDs[tree.PID] = true
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.killingPIDs, tree.PID)
		g.mu.Unlock()
	}()

	// 二次指纹校验防 PID 复用
	cur, err := parseProcStat(tree.PID, g.snapEngine.pageSize)
	if err != nil {
		return nil // 进程已退出
	}
	if tree.StartTimeTicks > 0 && cur.StartTimeTicks != tree.StartTimeTicks {
		return fmt.Errorf("pid %d start time changed (pid reused), abort", tree.PID)
	}

	// 收集当前整棵孤儿子树
	targets := []ProcKey{{PID: cur.PID, StartTimeTicks: cur.StartTimeTicks}}
	for _, c := range tree.Children {
		if c.PID > 1 && c.PID != g.supdPID && !core.IsManagedPID(c.PID) {
			targets = append(targets, ProcKey{PID: c.PID, StartTimeTicks: c.StartTimeTicks})
		}
	}

	if !force {
		// 1. 优雅阶段：发 SIGTERM（若进程暂停则补发 SIGCONT）
		for _, tk := range targets {
			if verifyProcKey(tk, g.snapEngine.pageSize) {
				_ = syscall.Kill(tk.PID, syscall.SIGCONT)
				if err := syscall.Kill(tk.PID, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
					slog.Warn("orphan SIGTERM failed", "pid", tk.PID, "error", err)
				}
			}
		}
		deadline := time.Now().Add(graceTimeout)
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for time.Now().Before(deadline) {
			allDead := true
			for _, tk := range targets {
				if verifyProcAliveAndNotZombie(tk, g.snapEngine.pageSize) {
					allDead = false
					break
				}
			}
			if allDead {
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
		}
	}

	// 2. 强杀阶段：先 SIGSTOP 冻结防 fork 逃逸，重扫子进程后统一 SIGKILL
	for _, tk := range targets {
		if verifyProcKey(tk, g.snapEngine.pageSize) {
			_ = syscall.Kill(tk.PID, syscall.SIGSTOP)
		}
	}
	// 重扫快照捕获 SIGSTOP 前瞬间 fork 的新子进程
	freshSnap := g.snapEngine.Snapshot(true)
	expanded := make(map[int]ProcKey, len(targets))
	for _, tk := range targets {
		expanded[tk.PID] = tk
	}
	var expandChildren func(pid, depth int)
	expandChildren = func(pid, depth int) {
		if depth > 24 {
			return
		}
		for _, child := range freshSnap.Children[pid] {
			if child <= 1 || child == g.supdPID || core.IsManagedPID(child) {
				continue
			}
			if _, exists := expanded[child]; !exists {
				if crp := freshSnap.Procs[child]; crp != nil {
					ck := ProcKey{PID: child, StartTimeTicks: crp.StartTimeTicks}
					// A-14-002 修复：SIGSTOP 前校验 procKey，防 PID 复用误冻无关进程
					if !verifyProcKey(ck, g.snapEngine.pageSize) {
						continue
					}
					expanded[child] = ck
					_ = syscall.Kill(child, syscall.SIGSTOP)
					expandChildren(child, depth+1)
				}
			}
		}
	}
	expandChildren(tree.PID, 0)

	var killErrs []string
	var failedKeys []ProcKey
	for _, tk := range expanded {
		if verifyProcKey(tk, g.snapEngine.pageSize) {
			if err := syscall.Kill(tk.PID, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
				killErrs = append(killErrs, fmt.Sprintf("pid %d: %v", tk.PID, err))
				failedKeys = append(failedKeys, tk)
			}
		}
	}
	if len(failedKeys) > 0 {
		// A14-03 修复：强杀失败时经 verifyProcKey 校验后补发 SIGCONT 解冻，避免遗留 SIGSTOP 停止态
		for _, tk := range failedKeys {
			if verifyProcKey(tk, g.snapEngine.pageSize) {
				if err := syscall.Kill(tk.PID, syscall.SIGCONT); err != nil && err != syscall.ESRCH {
					slog.Warn("orphan SIGCONT rollback failed", "pid", tk.PID, "error", err)
				}
			}
		}
		return fmt.Errorf("SIGKILL failed for orphan tree %d: %s", tree.PID, strings.Join(killErrs, "; "))
	}
	return nil
}

func (g *OrphanGuard) recordAudit(entry OrphanAuditEntry) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.auditLog = append([]OrphanAuditEntry{entry}, g.auditLog...)
	if len(g.auditLog) > maxAuditEntries {
		g.auditLog = g.auditLog[:maxAuditEntries]
	}
}
