package guard

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
)

// OrphanRiskCategory 孤儿进程风险分类。
const (
	RiskResidualStopped = "residual_stopped" // 关联服务已停/已删或扩展已结束（高确信残留）
	RiskEscapedRunning  = "escaped_running"  // 关联服务仍在运行，但进程已脱离 PGID
	RiskUnattributed    = "unattributed"     // 无主未知来源
)

// ServiceMeta 服务元数据快照（由调用方注入，解耦 api/watch）。
type ServiceMeta struct {
	Name           string
	State          core.ServiceState
	PID            int
	PGID           int
	MountNSInode   uint64
	SystemName     string
	OrphanPolicy   string // "" | "inherit" | "ignore"
	MaxDirSizeMB   int
	OnDiskExceeded string // "" | "alert" | "stop"
	ServiceDir     string
}

// MountNSOwner 记录某 Mount Namespace inode 的历史归属，服务停止后仍可用于精确溯源。
type MountNSOwner struct {
	Kind        string // "service" | "extension"
	ServiceName string
	ExtName     string
	SystemName  string
	RecordedAt  time.Time
}

// OrphanProcessTree 聚合后的孤儿进程树（以归口至 supd 的根孤儿为首节点）。
type OrphanProcessTree struct {
	PID                  int          `json:"pid"`
	PPID                 int          `json:"ppid"`
	PGID                 int          `json:"pgid"`
	StartTimeTicks       int64        `json:"start_time_ticks"`
	Command              string       `json:"command"`
	Comm                 string       `json:"comm"`
	User                 string       `json:"user"`
	UID                  int          `json:"uid"`
	State                string       `json:"status"`
	ChildCount           int          `json:"child_count"`
	Children             []ProcDetail `json:"children"`
	CPUPercent           float64      `json:"cpu_percent"`
	MemoryMB             float64      `json:"memory_mb"`
	MemoryRSSMB          float64      `json:"memory_rss_mb"`
	MemoryMetric         string       `json:"memory_metric"`
	FDCount              int          `json:"fd_count"`
	DeletedOpenMB        float64      `json:"deleted_open_mb,omitempty"`
	DeletedOpenFiles     []string     `json:"deleted_open_files,omitempty"`
	OriginKind           string       `json:"origin_kind"` // service | extension | unknown
	OriginService        string       `json:"origin_service,omitempty"`
	OriginServiceState   string       `json:"origin_service_state,omitempty"`
	OriginExtension      string       `json:"origin_extension,omitempty"`
	VirtualSystem        string       `json:"virtual_system,omitempty"`
	AttributionSource    string       `json:"attribution_source,omitempty"` // mount_ns | env | mountinfo | cwd | sid
	RiskCategory         string       `json:"risk_category"`                // residual_stopped | escaped_running | unattributed
	Ignored              bool         `json:"ignored"`
	IgnoreReason         string       `json:"ignore_reason,omitempty"` // temp | command_whitelist | service_policy
	FirstSeenAt          string       `json:"first_seen_at"`
	AgeSeconds           int64        `json:"age_seconds"`
	AutoReapInSeconds    *int64       `json:"auto_reap_in_seconds,omitempty"`
	StartedAt            int64        `json:"started_at"`
}

// OrphanAuditEntry 治理审计记录（保留最近 100 条）。
type OrphanAuditEntry struct {
	Time          string  `json:"time"`
	PID           int     `json:"pid"`
	Command       string  `json:"command"`
	OriginService string  `json:"origin_service,omitempty"`
	VirtualSystem string  `json:"virtual_system,omitempty"`
	RiskCategory  string  `json:"risk_category"`
	Action        string  `json:"action"` // auto_reap | service_stop_cleanup | system_cleanup | shutdown_sweep | resource_fuse | manual_kill | ignore
	Reason        string  `json:"reason"`
	ReleasedMemMB float64 `json:"released_mem_mb,omitempty"`
	Success       bool    `json:"success"`
	Error         string  `json:"error,omitempty"`
}

// OrphanOverviewResponse GET /api/system/orphans 完整响应模型。
type OrphanOverviewResponse struct {
	Env                RuntimeEnvInfo          `json:"env"`
	Active             bool                    `json:"active"`
	InactiveReason     string                  `json:"inactive_reason,omitempty"`
	Config             config.OrphanGuardConfig `json:"config"`
	CurrentIntervalSec int                     `json:"current_interval_seconds"`
	AdaptiveStage      string                  `json:"adaptive_stage"` // idle | active | fixed | dormant
	LastScanAt         string                  `json:"last_scan_at,omitempty"`
	Summary            OrphanSummaryStats      `json:"summary"`
	Orphans            []OrphanProcessTree     `json:"orphans"`
	DeletedFileLeaks   []DeletedFileLeak       `json:"deleted_file_leaks"`
	AuditLog           []OrphanAuditEntry      `json:"audit_log"`
}

// OrphanSummaryStats 孤儿统计汇总。
type OrphanSummaryStats struct {
	TotalTrees       int     `json:"total_trees"`
	TotalProcesses   int     `json:"total_processes"`
	ResidualCount    int     `json:"residual_count"`
	EscapedCount     int     `json:"escaped_count"`
	UnattributedCnt  int     `json:"unattributed_count"`
	IgnoredCount     int     `json:"ignored_count"`
	TotalCPUPercent  float64 `json:"total_cpu_percent"`
	TotalMemoryMB    float64 `json:"total_memory_mb"`
	DeletedOpenTotal float64 `json:"deleted_open_mb"`
}

// KillResult 单次清理操作汇总结果。
type KillResult struct {
	Requested     int      `json:"requested"`
	Killed        int      `json:"killed"`
	Skipped       int      `json:"skipped"`
	ReleasedMemMB float64  `json:"released_mem_mb"`
	Errors        []string `json:"errors,omitempty"`
}

type trackedOrphanState struct {
	firstSeen time.Time
	tree      OrphanProcessTree
}

type attrCacheEntry struct {
	originKind    string
	originService string
	originExt     string
	virtualSystem string
	source        string
}

// OrphanGuardHooks 外部回调接口，解耦 core/api/store。
type OrphanGuardHooks struct {
	GetServices            func() map[string]ServiceMeta
	OnNotify               func(level, content string)
	OnEvent                func(payload map[string]any)
	OnPersistIgnoreCommand func(cmd string, add bool) error
}

// OrphanGuard 容器孤儿进程自动识别、溯源与分级自动治理引擎。
type OrphanGuard struct {
	mu           sync.Mutex
	baseDir      string
	supdPID      int
	supdPGID     int
	supdMountNS  uint64
	env          RuntimeEnvInfo
	cfg          config.OrphanGuardConfig
	snapEngine   *ProcessSnapshotEngine
	hooks        OrphanGuardHooks

	active       bool
	inactiveWhy  string
	idleStreak   int
	lastScanAt   time.Time
	adaptiveMode string

	mountNSOwners map[uint64]MountNSOwner
	suspected     map[ProcKey]time.Time
	confirmed     map[ProcKey]*trackedOrphanState
	tempIgnored   map[ProcKey]struct{}
	attrCache     map[ProcKey]attrCacheEntry
	notifiedKeys  map[ProcKey]struct{}
	deletedLeaks  []DeletedFileLeak
	auditLog      []OrphanAuditEntry

	triggerCh chan string
	stopCh    chan struct{}
	stopped   chan struct{}
	started   bool
}

const maxAuditEntries = 100

// NewOrphanGuard 创建孤儿进程治理引擎。
func NewOrphanGuard(baseDir string, cfg config.OrphanGuardConfig, snapEngine *ProcessSnapshotEngine, hooks OrphanGuardHooks) *OrphanGuard {
	env := DetectRuntimeEnv()
	myPID := os.Getpid()
	myPGID, _ := syscall.Getpgid(myPID)
	g := &OrphanGuard{
		baseDir:       baseDir,
		supdPID:       myPID,
		supdPGID:      myPGID,
		supdMountNS:   ReadMountNSInode(myPID),
		env:           env,
		cfg:           cfg,
		snapEngine:    snapEngine,
		hooks:         hooks,
		mountNSOwners: make(map[uint64]MountNSOwner),
		suspected:     make(map[ProcKey]time.Time),
		confirmed:     make(map[ProcKey]*trackedOrphanState),
		tempIgnored:   make(map[ProcKey]struct{}),
		attrCache:     make(map[ProcKey]attrCacheEntry),
		notifiedKeys:  make(map[ProcKey]struct{}),
		triggerCh:     make(chan string, 8),
		stopCh:        make(chan struct{}),
		stopped:       make(chan struct{}),
	}
	g.recomputeActiveLocked()
	return g
}

func (g *OrphanGuard) recomputeActiveLocked() {
	mode := g.cfg.Mode
	if mode == "" {
		mode = "auto"
	}
	switch mode {
	case "disabled":
		g.active = false
		g.inactiveWhy = "已在配置中显式关闭 (mode: disabled)"
		g.adaptiveMode = "dormant"
	case "enabled":
		if !g.env.IsPID1 {
			if err := core.EnsureSubreaper(); err == nil {
				g.env.SubreaperEnabled = true
			}
		} else {
			g.env.SubreaperEnabled = true
		}
		g.active = true
		g.inactiveWhy = ""
		if g.cfg.ScanIntervalSeconds > 0 {
			g.adaptiveMode = "fixed"
		} else {
			g.adaptiveMode = "idle"
		}
	default: // auto
		if g.env.InContainer {
			if !g.env.IsPID1 {
				if err := core.EnsureSubreaper(); err == nil {
					g.env.SubreaperEnabled = true
				}
			} else {
				g.env.SubreaperEnabled = true
			}
			g.active = true
			g.inactiveWhy = ""
			if g.cfg.ScanIntervalSeconds > 0 {
				g.adaptiveMode = "fixed"
			} else {
				g.adaptiveMode = "idle"
			}
		} else {
			g.active = false
			g.inactiveWhy = "当前为非容器宿主机环境，auto 模式下自动休眠以防误判宿主机进程"
			g.adaptiveMode = "dormant"
		}
	}
}

// Start 启动孤儿治理巡检协程。
func (g *OrphanGuard) Start(ctx context.Context) {
	g.mu.Lock()
	if g.started {
		g.mu.Unlock()
		return
	}
	g.started = true
	g.mu.Unlock()

	go g.runLoop(ctx)
}

// Stop 停止巡检协程。
func (g *OrphanGuard) Stop() {
	g.mu.Lock()
	if !g.started {
		g.mu.Unlock()
		return
	}
	g.mu.Unlock()

	select {
	case <-g.stopCh:
	default:
		close(g.stopCh)
	}
	<-g.stopped
}

// IsActive 返回孤儿治理引擎当前是否处于激活态（A-13-1/A-13-2 单点真相源）。
func (g *OrphanGuard) IsActive() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	active := g.active
	g.mu.Unlock()
	return active
}

// UpdateConfig 运行期热更新孤儿治理配置，无需重启 supd。
func (g *OrphanGuard) UpdateConfig(cfg config.OrphanGuardConfig) {
	g.mu.Lock()
	g.cfg = cfg
	g.recomputeActiveLocked()
	active := g.active
	g.mu.Unlock()
	if active {
		g.NotifyLifecycleEvent("config_updated")
	}
}

// NotifyLifecycleEvent 生命周期事件（服务停止/崩溃/扩展结束）触发瞬时双次嗅探（+1.5s, +5s）。
func (g *OrphanGuard) NotifyLifecycleEvent(reason string) {
	select {
	case g.triggerCh <- reason:
	default:
	}
}

// RegisterMountNSOwner 记录隔离进程的 Mount Namespace 归属，供服务退出后溯源。
func (g *OrphanGuard) RegisterMountNSOwner(inode uint64, owner MountNSOwner) {
	if inode == 0 || inode == g.supdMountNS {
		return
	}
	owner.RecordedAt = time.Now()
	g.mu.Lock()
	g.mountNSOwners[inode] = owner
	// 限制历史映射表上限，淘汰超 24h 旧条目
	if len(g.mountNSOwners) > 512 {
		cutoff := time.Now().Add(-24 * time.Hour)
		for k, v := range g.mountNSOwners {
			if v.RecordedAt.Before(cutoff) {
				delete(g.mountNSOwners, k)
			}
		}
	}
	g.mu.Unlock()
}

func (g *OrphanGuard) runLoop(ctx context.Context) {
	defer close(g.stopped)

	// 启动后延迟 3 秒做一次基线扫描
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()

	var burstTimer1, burstTimer2 *time.Timer
	stopBurst := func() {
		if burstTimer1 != nil {
			burstTimer1.Stop()
		}
		if burstTimer2 != nil {
			burstTimer2.Stop()
		}
	}
	defer stopBurst()

	for {
		select {
		case <-ctx.Done():
			return
		case <-g.stopCh:
			return
		case <-g.triggerCh:
			g.mu.Lock()
			active := g.active
			g.mu.Unlock()
			if !active {
				continue
			}
			// 事件驱动瞬时嗅探：+1.5s 与 +5s 双次快扫（防抖合并）
			stopBurst()
			burstTimer1 = time.AfterFunc(1500*time.Millisecond, func() {
				g.ScanAndEnforce(ctx, true)
			})
			burstTimer2 = time.AfterFunc(5*time.Second, func() {
				g.ScanAndEnforce(ctx, true)
			})
		case <-timer.C:
			g.mu.Lock()
			active := g.active
			g.mu.Unlock()
			if active {
				g.ScanAndEnforce(ctx, false)
			}
			next := g.nextScanInterval()
			timer.Reset(next)
		}
	}
}

func (g *OrphanGuard) nextScanInterval() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.active {
		g.adaptiveMode = "dormant"
		return 60 * time.Second
	}
	if g.cfg.ScanIntervalSeconds > 0 {
		g.adaptiveMode = "fixed"
		return time.Duration(g.cfg.ScanIntervalSeconds) * time.Second
	}
	// 自适应三级步长：存在未豁免孤儿或疑似进程 → 10s；连续 3 轮空闲 → 60s
	hasActiveOrphans := len(g.suspected) > 0
	if !hasActiveOrphans {
		for _, st := range g.confirmed {
			if !st.tree.Ignored {
				hasActiveOrphans = true
				break
			}
		}
	}
	if hasActiveOrphans || g.idleStreak < 3 {
		g.adaptiveMode = "active"
		return 10 * time.Second
	}
	g.adaptiveMode = "idle"
	return 60 * time.Second
}

// ScanAndEnforce 执行一次完整孤儿扫描、血缘溯源与自动化策略判定。
func (g *OrphanGuard) ScanAndEnforce(ctx context.Context, forceSnap bool) []OrphanProcessTree {
	return g.scanInternal(ctx, forceSnap, true)
}

// ScanOnly 仅执行只读孤儿扫描与快照刷新，不触发自动查杀策略（A14-02）。
func (g *OrphanGuard) ScanOnly(ctx context.Context, forceSnap bool) []OrphanProcessTree {
	return g.scanInternal(ctx, forceSnap, false)
}

func (g *OrphanGuard) scanInternal(ctx context.Context, forceSnap bool, enforce bool) []OrphanProcessTree {
	if ctx != nil && ctx.Err() != nil {
		return nil
	}
	g.mu.Lock()
	if !g.active {
		g.mu.Unlock()
		return nil
	}
	cfg := g.cfg
	g.mu.Unlock()

	snap := g.snapEngine.Snapshot(forceSnap)
	services := map[string]ServiceMeta{}
	if g.hooks.GetServices != nil {
		services = g.hooks.GetServices()
	}

	// 自动学习活跃隔离服务的 Mount NS inode 映射
	for name, sm := range services {
		if sm.PID > 0 {
			inode := sm.MountNSInode
			if inode == 0 {
				inode = ReadMountNSInode(sm.PID)
			}
			if inode != 0 && inode != g.supdMountNS {
				g.RegisterMountNSOwner(inode, MountNSOwner{
					Kind:        "service",
					ServiceName: name,
					SystemName:  sm.SystemName,
				})
			}
		}
	}

	// 1. 构建全量受管进程 PID 集合与活跃服务 PGID 集合
	managedSet := make(map[int]bool, 64)
	activePGIDs := make(map[int]bool, len(services))
	managedRoots := make([]int, 0, len(services)+8)
	for _, sm := range services {
		if sm.PID > 0 {
			managedRoots = append(managedRoots, sm.PID)
			if sm.PGID > 0 {
				activePGIDs[sm.PGID] = true
			} else {
				activePGIDs[sm.PID] = true
			}
		}
	}
	for pid := range core.ListManagedPIDs() {
		managedRoots = append(managedRoots, pid)
	}

	var markManaged func(pid, depth int)
	markManaged = func(pid, depth int) {
		if depth > 32 || managedSet[pid] {
			return
		}
		if _, ok := snap.Procs[pid]; !ok {
			return
		}
		managedSet[pid] = true
		for _, child := range snap.Children[pid] {
			markManaged(child, depth+1)
		}
	}
	for _, root := range managedRoots {
		markManaged(root, 0)
	}
	// 同活跃 PGID 的进程仍受 StopService Kill(-pgid) 管控，标记为受管
	for pid, rp := range snap.Procs {
		if activePGIDs[rp.PGID] && !managedSet[pid] {
			markManaged(pid, 0)
		}
	}

	// 2. 识别归口至 supdPID 的非受管孤儿根进程（严格豁免 docker exec 的 PPID==0 外部根）
	orphanRoots := make([]*RawProc, 0)
	for _, rp := range snap.Procs {
		if rp.PID == g.supdPID || managedSet[rp.PID] {
			continue
		}
		// 跳过已死亡僵尸（由 ZombieReaper 处理）
		if rp.State == "Z" {
			continue
		}
		// 仅选取直接归口至 supdPID 的孤儿根（其子孙将聚合进同一棵 OrphanProcessTree）
		if rp.PPID == g.supdPID {
			orphanRoots = append(orphanRoots, rp)
		}
	}

	now := time.Now()
	confirmDur := time.Duration(cfg.ConfirmSeconds) * time.Second
	if confirmDur < time.Second {
		confirmDur = 3 * time.Second
	}

	seenKeys := make(map[ProcKey]bool, len(orphanRoots))
	newConfirmedToNotify := make([]OrphanProcessTree, 0)
	var allDeletedLeaks []DeletedFileLeak

	// 扫描受管服务的已删未释放大文件句柄（>10MB）
	for name, sm := range services {
		if sm.PID <= 0 {
			continue
		}
		for _, pid := range CollectServiceTreePIDs(snap, sm.PID, sm.PGID) {
			rp := snap.Procs[pid]
			if rp == nil {
				continue
			}
			if delBytes, delPaths := scanProcDeletedOpenFiles(pid, 10<<20); delBytes > 0 {
				for _, p := range delPaths {
					allDeletedLeaks = append(allDeletedLeaks, DeletedFileLeak{
						PID:         pid,
						Comm:        rp.Comm,
						ServiceName: name,
						IsOrphan:    false,
						Path:        p,
						SizeMB:      float64(delBytes) / (1024 * 1024),
					})
				}
			}
		}
	}

	g.mu.Lock()
	for _, root := range orphanRoots {
		key := ProcKey{PID: root.PID, StartTimeTicks: root.StartTimeTicks}
		seenKeys[key] = true

		// 双次采样稳定确认（消除 cmd.Start -> RegisterManagedPID 竞态）
		if _, alreadyConfirmed := g.confirmed[key]; !alreadyConfirmed {
			firstSuspect, exists := g.suspected[key]
			if !exists {
				g.suspected[key] = now
				continue
			}
			if now.Sub(firstSuspect) < confirmDur {
				continue
			}
			delete(g.suspected, key)
			tree := g.buildOrphanTreeLocked(snap, root, services, now, firstSuspect)
			g.confirmed[key] = &trackedOrphanState{
				firstSeen: firstSuspect,
				tree:      tree,
			}
			if !tree.Ignored {
				if _, notified := g.notifiedKeys[key]; !notified {
					g.notifiedKeys[key] = struct{}{}
					newConfirmedToNotify = append(newConfirmedToNotify, tree)
				}
			}
		} else {
			st := g.confirmed[key]
			st.tree = g.buildOrphanTreeLocked(snap, root, services, now, st.firstSeen)
		}

		// 收集孤儿持有的已删未释放文件
		if st, ok := g.confirmed[key]; ok && st.tree.DeletedOpenMB > 0 {
			for _, p := range st.tree.DeletedOpenFiles {
				allDeletedLeaks = append(allDeletedLeaks, DeletedFileLeak{
					PID:         st.tree.PID,
					Comm:        st.tree.Comm,
					ServiceName: st.tree.OriginService,
					IsOrphan:    true,
					Path:        p,
					SizeMB:      st.tree.DeletedOpenMB,
				})
			}
		}
	}

	// 清理已消失的疑似与已确认条目
	for k := range g.suspected {
		if !seenKeys[k] {
			delete(g.suspected, k)
		}
	}
	for k := range g.confirmed {
		if !seenKeys[k] {
			delete(g.confirmed, k)
			delete(g.tempIgnored, k)
			delete(g.attrCache, k)
			delete(g.notifiedKeys, k)
		}
	}

	g.deletedLeaks = allDeletedLeaks
	g.lastScanAt = now

	result := make([]OrphanProcessTree, 0, len(g.confirmed))
	unignoredCount := 0
	for _, st := range g.confirmed {
		result = append(result, st.tree)
		if !st.tree.Ignored {
			unignoredCount++
		}
	}
	if unignoredCount == 0 && len(g.suspected) == 0 {
		g.idleStreak++
	} else {
		g.idleStreak = 0
	}
	g.mu.Unlock()

	// 发送新检出孤儿通知（去重）
	if cfg.EffectiveNotifyOnAction() && len(newConfirmedToNotify) > 0 {
		g.emitDetectNotifications(newConfirmedToNotify)
	}

	// 3. 仅后台巡检路径执行自动化策略（reap_residual / reap_all + 资源熔断），只读刷新不带写副作用（A14-02）
	if enforce {
		g.enforcePolicies(ctx, cfg, result)
	}

	sort.Slice(result, func(i, j int) bool {
		if result[i].RiskCategory != result[j].RiskCategory {
			return riskRank(result[i].RiskCategory) < riskRank(result[j].RiskCategory)
		}
		return result[i].MemoryMB > result[j].MemoryMB
	})
	return result
}

func riskRank(cat string) int {
	switch cat {
	case RiskResidualStopped:
		return 0
	case RiskEscapedRunning:
		return 1
	default:
		return 2
	}
}

func (g *OrphanGuard) buildOrphanTreeLocked(
	snap *RawSnapshot,
	root *RawProc,
	services map[string]ServiceMeta,
	now time.Time,
	firstSeen time.Time,
) OrphanProcessTree {
	key := ProcKey{PID: root.PID, StartTimeTicks: root.StartTimeTicks}
	rootDetail := g.snapEngine.BuildProcDetail(root, snap.TakenAt, snap.BootTime)

	// 收集孤儿根及其全部子孙
	visited := map[int]bool{root.PID: true}
	var children []ProcDetail
	var walk func(pid, depth int)
	walk = func(pid, depth int) {
		if depth > 24 {
			return
		}
		for _, childPID := range snap.Children[pid] {
			if visited[childPID] {
				continue
			}
			visited[childPID] = true
			if crp := snap.Procs[childPID]; crp != nil {
				children = append(children, g.snapEngine.BuildProcDetail(crp, snap.TakenAt, snap.BootTime))
			}
			walk(childPID, depth+1)
		}
	}
	walk(root.PID, 0)
	if children == nil {
		children = []ProcDetail{}
	}

	totalCPU := rootDetail.CPUPercent
	totalMem := rootDetail.MemoryMB
	totalRSS := rootDetail.MemoryRSSMB
	totalFD := rootDetail.FDCount
	var delBytes uint64
	var delFiles []string

	if b, f := scanProcDeletedOpenFiles(root.PID, 10<<20); b > 0 {
		delBytes += b
		delFiles = append(delFiles, f...)
	}
	for _, c := range children {
		totalCPU += c.CPUPercent
		totalMem += c.MemoryMB
		totalRSS += c.MemoryRSSMB
		totalFD += c.FDCount
		if b, f := scanProcDeletedOpenFiles(c.PID, 10<<20); b > 0 {
			delBytes += b
			delFiles = append(delFiles, f...)
		}
	}

	// 四维血缘溯源（带缓存）
	attr, cached := g.attrCache[key]
	if !cached {
		attr = g.attributeOrphanLocked(root, services)
		g.attrCache[key] = attr
	}

	// 风险分类
	risk := RiskUnattributed
	svcState := ""
	if attr.originKind == "service" && attr.originService != "" {
		if sm, exists := services[attr.originService]; exists {
			svcState = string(sm.State)
			if sm.State == core.StateStarting || sm.State == core.StateUp || sm.State == core.StateReady {
				risk = RiskEscapedRunning
			} else {
				risk = RiskResidualStopped
			}
		} else {
			svcState = "deleted"
			risk = RiskResidualStopped
		}
	} else if attr.originKind == "extension" {
		// 扩展根进程已不在 managedPIDSet 说明扩展已结束
		risk = RiskResidualStopped
	}

	// 豁免判定
	ignored := false
	ignoreReason := ""
	if _, ok := g.tempIgnored[key]; ok {
		ignored = true
		ignoreReason = "temp"
	} else if matchesIgnoreCommand(rootDetail.Comm, rootDetail.Command, g.cfg.IgnoreCommands) {
		ignored = true
		ignoreReason = "command_whitelist"
	} else if risk == RiskEscapedRunning && attr.originService != "" {
		if sm, exists := services[attr.originService]; exists && sm.OrphanPolicy == "ignore" {
			ignored = true
			ignoreReason = "service_policy"
		}
	}

	ageSec := int64(now.Sub(firstSeen).Seconds())
	if ageSec < 0 {
		ageSec = 0
	}

	// 计算自动清理倒计时
	var autoReapIn *int64
	if !ignored {
		shouldAuto := false
		if g.cfg.AutoAction == "reap_all" {
			shouldAuto = true
		} else if g.cfg.AutoAction == "reap_residual" && risk == RiskResidualStopped {
			shouldAuto = true
		}
		if shouldAuto {
			rem := int64(g.cfg.GracePeriodSeconds) - ageSec
			if rem < 0 {
				rem = 0
			}
			autoReapIn = &rem
		}
	}

	return OrphanProcessTree{
		PID:                root.PID,
		PPID:               root.PPID,
		PGID:               root.PGID,
		StartTimeTicks:     root.StartTimeTicks,
		Command:            rootDetail.Command,
		Comm:               rootDetail.Comm,
		User:               rootDetail.User,
		UID:                rootDetail.UID,
		State:              rootDetail.State,
		ChildCount:         len(children),
		Children:           children,
		CPUPercent:         totalCPU,
		MemoryMB:           totalMem,
		MemoryRSSMB:        totalRSS,
		MemoryMetric:       rootDetail.MemoryMetric,
		FDCount:            totalFD,
		DeletedOpenMB:      float64(delBytes) / (1024 * 1024),
		DeletedOpenFiles:   delFiles,
		OriginKind:         attr.originKind,
		OriginService:      attr.originService,
		OriginServiceState: svcState,
		OriginExtension:    attr.originExt,
		VirtualSystem:      attr.virtualSystem,
		AttributionSource:  attr.source,
		RiskCategory:       risk,
		Ignored:            ignored,
		IgnoreReason:       ignoreReason,
		FirstSeenAt:        firstSeen.Format(time.RFC3339),
		AgeSeconds:         ageSec,
		AutoReapInSeconds:  autoReapIn,
		StartedAt:          rootDetail.StartedAt,
	}
}

func (g *OrphanGuard) attributeOrphanLocked(root *RawProc, services map[string]ServiceMeta) attrCacheEntry {
	res := attrCacheEntry{originKind: "unknown"}

	// 维度 1: Mount Namespace Inode 精确匹配（抗 clearenv + setsid）
	if inode := ReadMountNSInode(root.PID); inode != 0 && inode != g.supdMountNS {
		if owner, ok := g.mountNSOwners[inode]; ok {
			res.originKind = owner.Kind
			res.originService = owner.ServiceName
			res.originExt = owner.ExtName
			res.virtualSystem = owner.SystemName
			res.source = "mount_ns"
			return res
		}
	}

	// 维度 2: /proc/<pid>/environ 中的 SUPD_ORIGIN / SUPD_VIRTUAL_SYSTEM / SUPD_EXTENSION / SUPD_SERVICE
	if envMap := readProcSupdEnv(root.PID); len(envMap) > 0 {
		if vs := envMap["SUPD_VIRTUAL_SYSTEM"]; vs != "" {
			res.virtualSystem = vs
		}
		if origin := envMap["SUPD_ORIGIN"]; origin != "" {
			if strings.HasPrefix(origin, "extension:") {
				res.originKind = "extension"
				res.originExt = strings.TrimPrefix(origin, "extension:")
				res.originService = envMap["SUPD_SERVICE"]
				res.source = "env"
				return res
			}
			if strings.HasPrefix(origin, "service:") {
				res.originKind = "service"
				res.originService = strings.TrimPrefix(origin, "service:")
				if res.virtualSystem == "" {
					if sm, ok := services[res.originService]; ok {
						res.virtualSystem = sm.SystemName
					}
				}
				res.source = "env"
				return res
			}
		}
		if ext := envMap["SUPD_EXTENSION"]; ext != "" {
			res.originKind = "extension"
			res.originExt = ext
			res.originService = envMap["SUPD_SERVICE"]
			res.source = "env"
			return res
		}
		if svc := envMap["SUPD_SERVICE"]; svc != "" {
			res.originKind = "service"
			res.originService = svc
			res.source = "env"
			return res
		}
	}

	// 维度 3: /proc/<pid>/mountinfo 无状态解析虚拟系统 rootfs 与 /opt/<svc>
	if sysName, svcName := parseMountInfoOrigin(root.PID); sysName != "" || svcName != "" {
		res.virtualSystem = sysName
		if svcName != "" {
			res.originKind = "service"
			res.originService = svcName
		}
		res.source = "mountinfo"
		return res
	}

	// 维度 4: /proc/<pid>/cwd 或 exe 路径前缀匹配 services/<svc>
	if g.baseDir != "" {
		svcPrefix := filepath.Join(g.baseDir, "services") + string(filepath.Separator)
		for _, p := range []string{readProcSymlink(root.PID, "cwd"), readProcSymlink(root.PID, "exe")} {
			if strings.HasPrefix(p, svcPrefix) {
				rest := strings.TrimPrefix(p, svcPrefix)
				if svcName, _, _ := strings.Cut(rest, string(filepath.Separator)); svcName != "" {
					res.originKind = "service"
					res.originService = svcName
					if sm, ok := services[svcName]; ok {
						res.virtualSystem = sm.SystemName
					}
					res.source = "cwd"
					return res
				}
			}
		}
	}

	return res
}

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
		if cfg.EffectiveNotifyOnAction() && g.hooks.OnNotify != nil {
			level := "info"
			if p.action == "resource_fuse" {
				level = "warning"
			}
			origin := p.tree.OriginService
			if origin == "" {
				origin = "未知来源"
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
	return g.executeBatchKill(trees, false, killTimeout, "service_stop_cleanup", fmt.Sprintf("服务 %s 停止连带清扫", serviceName))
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
		return t.VirtualSystem == systemName
	})
	return g.executeBatchKill(trees, false, killTimeout, "system_cleanup", fmt.Sprintf("虚拟系统 %s 变更前清扫", systemName))
}

// ShutdownSweep supd 关机最后阶段清扫容器内残留孤儿，避免 docker stop 干等 30s 超时。
func (g *OrphanGuard) ShutdownSweep(ctx context.Context) KillResult {
	g.mu.Lock()
	active := g.active
	g.mu.Unlock()
	if !active {
		return KillResult{}
	}
	trees := g.findImmediateOrphans(func(t OrphanProcessTree) bool { return true })
	if len(trees) == 0 {
		return KillResult{}
	}
	slog.Info("关机收尾：正在清扫容器残留孤儿进程", "count", len(trees))
	return g.executeBatchKill(trees, false, 2*time.Second, "shutdown_sweep", "supd 关机收尾全量清扫")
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
		if rp.PID == g.supdPID || managedSet[rp.PID] || rp.State == "Z" || rp.PPID != g.supdPID {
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
	g.ScanAndEnforce(context.Background(), false)
	return nil
}

// UnignoreOrphan 移除临时忽略或永久命令白名单。
func (g *OrphanGuard) UnignoreOrphan(pid int, startTicks int64, command string) error {
	if pid > 0 {
		g.mu.Lock()
		for k, st := range g.confirmed {
			if k.PID == pid && (startTicks == 0 || k.StartTimeTicks == startTicks) {
				delete(g.tempIgnored, k)
				st.tree.Ignored = false
				st.tree.IgnoreReason = ""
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
	g.ScanAndEnforce(context.Background(), false)
	return nil
}

func (g *OrphanGuard) executeBatchKill(trees []OrphanProcessTree, force bool, timeout time.Duration, action, reason string) KillResult {
	res := KillResult{Requested: len(trees)}
	for _, t := range trees {
		if err := g.killSingleOrphanTree(t, force, timeout); err != nil {
			res.Skipped++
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
	if tree.PID <= 1 || tree.PID == g.supdPID {
		return fmt.Errorf("refuse to signal protected pid %d", tree.PID)
	}
	if core.IsManagedPID(tree.PID) {
		return fmt.Errorf("pid %d is managed", tree.PID)
	}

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
			time.Sleep(200 * time.Millisecond)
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
					expanded[child] = ProcKey{PID: child, StartTimeTicks: crp.StartTimeTicks}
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

func verifyProcKey(tk ProcKey, pageSize uint64) bool {
	rp, err := parseProcStat(tk.PID, pageSize)
	if err != nil {
		return false
	}
	return tk.StartTimeTicks == 0 || rp.StartTimeTicks == tk.StartTimeTicks
}

func verifyProcAliveAndNotZombie(tk ProcKey, pageSize uint64) bool {
	rp, err := parseProcStat(tk.PID, pageSize)
	if err != nil || rp.State == "Z" {
		return false
	}
	return tk.StartTimeTicks == 0 || rp.StartTimeTicks == tk.StartTimeTicks
}

func matchesIgnoreCommand(comm, cmdline string, patterns []string) bool {
	if len(patterns) == 0 {
		return false
	}
	cmdBase := comm
	if fields := strings.Fields(cmdline); len(fields) > 0 {
		if b := filepath.Base(fields[0]); b != "" && b != "." && b != "/" {
			cmdBase = b
		}
	}
	for _, pat := range patterns {
		p := strings.TrimSpace(pat)
		if p == "" {
			continue
		}
		if p == comm || p == cmdBase {
			return true
		}
		if ok, _ := filepath.Match(p, comm); ok {
			return true
		}
		if ok, _ := filepath.Match(p, cmdBase); ok {
			return true
		}
	}
	return false
}

func readProcSupdEnv(pid int) map[string]string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil || len(data) == 0 {
		return nil
	}
	out := make(map[string]string)
	for _, entry := range strings.Split(string(data), "\x00") {
		if !strings.HasPrefix(entry, "SUPD_") {
			continue
		}
		if k, v, ok := strings.Cut(entry, "="); ok {
			out[k] = v
		}
	}
	return out
}

func parseMountInfoOrigin(pid int) (sysName, svcName string) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/mountinfo", pid))
	if err != nil {
		return "", ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		rootField := fields[3]
		mountPoint := fields[4]
		if sysName == "" && strings.Contains(rootField, "/systems/") && strings.HasSuffix(rootField, "/rootfs") {
			idx := strings.Index(rootField, "/systems/")
			rest := rootField[idx+len("/systems/"):]
			if name, _, ok := strings.Cut(rest, "/"); ok && name != "" {
				sysName = name
			}
		}
		if svcName == "" && strings.HasPrefix(mountPoint, "/opt/") && !strings.HasPrefix(mountPoint, "/opt/.supd-ext/") {
			rest := strings.TrimPrefix(mountPoint, "/opt/")
			if name, _, _ := strings.Cut(rest, "/"); name != "" {
				svcName = name
			}
		}
	}
	return sysName, svcName
}

func readProcSymlink(pid int, name string) string {
	target, err := os.Readlink(fmt.Sprintf("/proc/%d/%s", pid, name))
	if err != nil {
		return ""
	}
	return target
}

func collectTreePIDsList(trees []OrphanProcessTree) []int {
	pids := make([]int, 0, len(trees))
	for _, t := range trees {
		pids = append(pids, t.PID)
	}
	return pids
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
