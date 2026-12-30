package guard

import (
	"context"
	"os"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/safego"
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

// isServiceMetaActive 终审守卫（B-01-02）：仅当服务拥有有效 PID 且不处于 down/failed/pending 终态时
// 才计入受管进程根与 activePGIDs；保留 State=="" 兼容未填状态的单测夹具。
func isServiceMetaActive(sm ServiceMeta) bool {
	if sm.PID <= 0 {
		return false
	}
	switch sm.State {
	case core.StateDown, core.StateFailed, core.StatePending:
		return false
	default:
		return true
	}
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
	PID                int          `json:"pid"`
	PPID               int          `json:"ppid"`
	PGID               int          `json:"pgid"`
	StartTimeTicks     int64        `json:"start_time_ticks"`
	Command            string       `json:"command"`
	Comm               string       `json:"comm"`
	User               string       `json:"user"`
	UID                int          `json:"uid"`
	State              string       `json:"status"`
	ChildCount         int          `json:"child_count"`
	Children           []ProcDetail `json:"children"`
	CPUPercent         float64      `json:"cpu_percent"`
	MemoryMB           float64      `json:"memory_mb"`
	MemoryRSSMB        float64      `json:"memory_rss_mb"`
	MemoryMetric       string       `json:"memory_metric"`
	FDCount            int          `json:"fd_count"`
	DeletedOpenMB      float64      `json:"deleted_open_mb,omitempty"`
	DeletedOpenFiles   []string     `json:"deleted_open_files,omitempty"`
	OriginKind         string       `json:"origin_kind"` // service | extension | unknown
	OriginService      string       `json:"origin_service,omitempty"`
	OriginServiceState string       `json:"origin_service_state,omitempty"`
	OriginExtension    string       `json:"origin_extension,omitempty"`
	VirtualSystem      string       `json:"virtual_system,omitempty"`
	AttributionSource  string       `json:"attribution_source,omitempty"` // mount_ns | env | mountinfo | cwd | sid
	RiskCategory       string       `json:"risk_category"`                // residual_stopped | escaped_running | unattributed
	Ignored            bool         `json:"ignored"`
	IgnoreReason       string       `json:"ignore_reason,omitempty"` // temp | command_whitelist | service_policy
	FirstSeenAt        string       `json:"first_seen_at"`
	AgeSeconds         int64        `json:"age_seconds"`
	AutoReapInSeconds  *int64       `json:"auto_reap_in_seconds,omitempty"`
	StartedAt          int64        `json:"started_at"`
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
	Env                RuntimeEnvInfo           `json:"env"`
	Active             bool                     `json:"active"`
	InactiveReason     string                   `json:"inactive_reason,omitempty"`
	Config             config.OrphanGuardConfig `json:"config"`
	CurrentIntervalSec int                      `json:"current_interval_seconds"`
	AdaptiveStage      string                   `json:"adaptive_stage"` // idle | active | fixed | dormant
	LastScanAt         string                   `json:"last_scan_at,omitempty"`
	Summary            OrphanSummaryStats       `json:"summary"`
	Orphans            []OrphanProcessTree      `json:"orphans"`
	DeletedFileLeaks   []DeletedFileLeak        `json:"deleted_file_leaks"`
	AuditLog           []OrphanAuditEntry       `json:"audit_log"`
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
	NoPID1                 bool                                     // WP1-01：在 NewOrphanGuard 构造期即传入，防止 recomputeActiveLocked 提前调用 EnsureSubreaper
	IsExtensionRunning     func(extName, svcName string) bool       // A-14-1：判断扩展是否仍在运行，避免误清运行中扩展的脱管子进程
}

// OrphanGuard 容器孤儿进程自动识别、溯源与分级自动治理引擎。
type OrphanGuard struct {
	mu          sync.Mutex
	baseDir     string
	supdPID     int
	supdPGID    int
	supdMountNS uint64
	noPID1      bool // WP1-01：--no-pid1 时严格不调用 PR_SET_CHILD_SUBREAPER
	env         RuntimeEnvInfo
	cfg         config.OrphanGuardConfig
	snapEngine  *ProcessSnapshotEngine
	hooks       OrphanGuardHooks

	active       bool
	inactiveWhy  string
	idleStreak   int
	lastScanAt   time.Time
	adaptiveMode string

	mountNSOwners     map[uint64]MountNSOwner
	lastServicePolicy map[string]string // A-14-3: 缓存已见服务的 orphan_policy，服务被删除后仍保留豁免判定
	suspected         map[ProcKey]time.Time
	confirmed     map[ProcKey]*trackedOrphanState
	tempIgnored   map[ProcKey]struct{}
	attrCache     map[ProcKey]attrCacheEntry
	notifiedKeys  map[ProcKey]struct{}
	killingPIDs   map[int]bool // H-07-2：按孤儿树根 PID 互斥，防止并发清理交叉发 SIGSTOP/SIGCONT
	deletedLeaks  []DeletedFileLeak
	auditLog      []OrphanAuditEntry

	triggerCh chan string
	stopCh    chan struct{}
	stopped   chan struct{}
	stopOnce  sync.Once
	burstWG   sync.WaitGroup
	runCtx    context.Context    // A-14-01: Start 派生的可取消运行期上下文，Stop 时主动取消打断在途查杀
	runCancel context.CancelFunc // A-14-01: 由 g.mu 保护
	stopping  bool
	started   bool
}

const maxAuditEntries = 100

// NewOrphanGuard 创建孤儿进程治理引擎。
func NewOrphanGuard(baseDir string, cfg config.OrphanGuardConfig, snapEngine *ProcessSnapshotEngine, hooks OrphanGuardHooks) *OrphanGuard {
	env := DetectRuntimeEnv()
	myPID := os.Getpid()
	myPGID, _ := syscall.Getpgid(myPID)
	cfg.IgnoreCommands = append([]string(nil), cfg.IgnoreCommands...)
	g := &OrphanGuard{
		baseDir:       baseDir,
		supdPID:       myPID,
		supdPGID:      myPGID,
		supdMountNS:   ReadMountNSInode(myPID),
		noPID1:        hooks.NoPID1,
		env:           env,
		cfg:           cfg,
		snapEngine:    snapEngine,
		hooks:         hooks,
		mountNSOwners:     make(map[uint64]MountNSOwner),
		lastServicePolicy: make(map[string]string),
		suspected:         make(map[ProcKey]time.Time),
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
		if !g.env.IsPID1 && !g.noPID1 {
			if err := core.EnsureSubreaper(); err == nil {
				g.env.SubreaperEnabled = true
			}
		} else if g.env.IsPID1 {
			g.env.SubreaperEnabled = true
		} else if g.noPID1 {
			g.env.SubreaperEnabled = false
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
			if !g.env.IsPID1 && !g.noPID1 {
				if err := core.EnsureSubreaper(); err == nil {
					g.env.SubreaperEnabled = true
				}
			} else if g.env.IsPID1 {
				g.env.SubreaperEnabled = true
			} else if g.noPID1 {
				g.env.SubreaperEnabled = false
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
	if ctx == nil {
		ctx = context.Background()
	}
	g.mu.Lock()
	if g.started {
		g.mu.Unlock()
		return
	}
	runCtx, runCancel := context.WithCancel(ctx)
	g.runCtx = runCtx
	g.runCancel = runCancel
	g.started = true
	g.mu.Unlock()

	go g.runLoop(runCtx, runCancel)
}

// Stop 停止巡检协程并取消在途扫描与查杀（A-14-01）。
func (g *OrphanGuard) Stop() {
	g.mu.Lock()
	if !g.started {
		g.mu.Unlock()
		return
	}
	g.stopping = true
	cancel := g.runCancel
	g.mu.Unlock()

	// B-05-001 / A-14-01：先取消 runCtx 打断在途 ScanAndEnforce/enforcePolicies，再关 stopCh 并等待退出。
	g.stopOnce.Do(func() {
		if cancel != nil {
			cancel()
		}
		close(g.stopCh)
	})
	<-g.stopped
	g.burstWG.Wait()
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
	cfg.IgnoreCommands = append([]string(nil), cfg.IgnoreCommands...)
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

// isOrphanCandidate 统一孤儿根进程候选判据（M6：消除 orphan_guard 与 orphan_reap 两处重复实现）。
// 活跃 docker exec 会话根进程在容器 PID NS 内观测为 PPID==0，天然不命中 rp.PPID == supdPID（§2.17.1 / A-14-EX-01）。
func isOrphanCandidate(rp *RawProc, supdPID int, managedSet map[int]bool) bool {
	return rp != nil && rp.PID != supdPID && !managedSet[rp.PID] && rp.State != "Z" && rp.PPID == supdPID
}

func (g *OrphanGuard) runLoop(ctx context.Context, cancel context.CancelFunc) {
	defer func() {
		if cancel != nil {
			cancel()
		}
		close(g.stopped)
	}()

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
			scheduleBurst := func(delay time.Duration) *time.Timer {
				return time.AfterFunc(delay, func() {
					g.runBurstScan(ctx)
				})
			}
			burstTimer1 = scheduleBurst(1500 * time.Millisecond)
			burstTimer2 = scheduleBurst(5 * time.Second)
		case <-timer.C:
			g.mu.Lock()
			active := g.active
			g.mu.Unlock()
			if active {
				safego.Run("orphan-guard-scan", func() {
					g.ScanAndEnforce(ctx, false)
				})
			}
			next := g.nextScanInterval()
			timer.Reset(next)
		}
	}
}

func (g *OrphanGuard) runBurstScan(ctx context.Context) {
	if ctx != nil && ctx.Err() != nil {
		return
	}
	g.mu.Lock()
	if g.stopping {
		g.mu.Unlock()
		return
	}
	scanCtx := ctx
	if g.runCtx != nil {
		scanCtx = g.runCtx
	}
	if scanCtx == nil {
		scanCtx = context.Background()
	}
	if scanCtx.Err() != nil {
		g.mu.Unlock()
		return
	}
	g.burstWG.Add(1)
	g.mu.Unlock()
	defer g.burstWG.Done()
	safego.Run("orphan-guard-burst", func() {
		g.ScanAndEnforce(scanCtx, true)
	})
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

// scanInternal 执行孤儿检测核心循环（Q-01-001）。
// 前置条件：g.active 为 true 且 ctx 未取消。
// 副作用：更新 suspected/confirmed/attrCache/deletedLeaks；仅 enforce=true 时触发自动查杀策略。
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
		if isServiceMetaActive(sm) {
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
		if isServiceMetaActive(sm) {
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

	// 2. 识别直接归口至 supdPID 的非受管孤儿根进程（活跃 docker exec PPID==0 天然不命中 PPID==supdPID，§2.17.1）。
	orphanRoots := make([]*RawProc, 0)
	for _, rp := range snap.Procs {
		if isOrphanCandidate(rp, g.supdPID, managedSet) {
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
		if !isServiceMetaActive(sm) {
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

// buildOrphanTreeLocked 基于单遍快照组装单棵孤儿进程树（Q-01-001）。
// 前置条件：调用方持有 g.mu；root 为孤儿根进程。
// 副作用：读写 g.attrCache 缓存四维血缘结果，不直接修改进程状态。
func (g *OrphanGuard) buildOrphanTreeLocked(
	snap *RawSnapshot,
	root *RawProc,
	services map[string]ServiceMeta,
	now time.Time,
	firstSeen time.Time,
) OrphanProcessTree {
	key := ProcKey{PID: root.PID, StartTimeTicks: root.StartTimeTicks}
	// A-14-3 修复：跳过 buildProcDetail 内置的 FD 计数，合并为下方 scanProcFDsAndDeletedOpenFiles 单遍扫描
	rootDetail := g.snapEngine.buildProcDetail(root, snap.TakenAt, snap.BootTime, false)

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
				children = append(children, g.snapEngine.buildProcDetail(crp, snap.TakenAt, snap.BootTime, false))
			}
			walk(childPID, depth+1)
		}
	}
	walk(root.PID, 0)
	if children == nil {
		children = []ProcDetail{}
	}

	rootFD, rootDelBytes, rootDelFiles := scanProcFDsAndDeletedOpenFiles(root.PID, 10<<20)
	rootDetail.FDCount = rootFD
	totalCPU := rootDetail.CPUPercent
	totalMem := rootDetail.MemoryMB
	totalRSS := rootDetail.MemoryRSSMB
	totalFD := rootDetail.FDCount
	delBytes := rootDelBytes
	delFiles := rootDelFiles

	for i := range children {
		cFD, cDelBytes, cDelFiles := scanProcFDsAndDeletedOpenFiles(children[i].PID, 10<<20)
		children[i].FDCount = cFD
		totalCPU += children[i].CPUPercent
		totalMem += children[i].MemoryMB
		totalRSS += children[i].MemoryRSSMB
		totalFD += cFD
		if cDelBytes > 0 {
			delBytes += cDelBytes
			delFiles = append(delFiles, cDelFiles...)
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
		// A-14-1 修复：扩展仍在运行时其脱管子进程判为 escaped_running，避免 reap_residual 误清
		if g.hooks.IsExtensionRunning != nil && g.hooks.IsExtensionRunning(attr.originExt, attr.originService) {
			risk = RiskEscapedRunning
		} else {
			risk = RiskResidualStopped
		}
	}

	// 服务策略快照必须无条件刷新（在任何豁免优先级判断之前）：
	// 否则若本次先命中 temp/command_whitelist 分支就会跳过写入，导致首次访问不记录 policy
	// （temp 解除后丢失服务豁免），或服务策略变更后不刷新（解除后沿用过期 ignore）。
	if attr.originService != "" {
		if g.lastServicePolicy == nil {
			g.lastServicePolicy = make(map[string]string)
		}
		if sm, exists := services[attr.originService]; exists {
			g.lastServicePolicy[attr.originService] = sm.OrphanPolicy
		}
	}

	// 豁免判定：优先级 temp > command_whitelist > service_policy
	ignored := false
	ignoreReason := ""
	if _, ok := g.tempIgnored[key]; ok {
		ignored = true
		ignoreReason = "temp"
	} else if matchesIgnoreCommand(rootDetail.Comm, rootDetail.Command, g.cfg.IgnoreCommands) {
		ignored = true
		ignoreReason = "command_whitelist"
	} else if attr.originService != "" {
		// A-14-3 修复：对齐规格 §2.3.1「orphan_policy: ignore（豁免该服务）」，
		// 同时豁免运行期 escaped_running 与停服后 residual_stopped（含 CleanupForService），
		// 若服务已被删除则回退到 lastServicePolicy 快照，手动 orphans kill 仍可清理。
		if g.lastServicePolicy[attr.originService] == "ignore" {
			ignored = true
			ignoreReason = "service_policy"
		}
	}

	// C-05 / A-14-05：优先使用内核进程真实启动时间计算存活时长，避免 supd 重启后清零影响宽限期与资源熔断
	ageSec := computeOrphanAgeSeconds(now, firstSeen, rootDetail.StartedAt)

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

// computeOrphanAgeSeconds 优先基于内核进程真实启动时间（Unix 毫秒时间戳）计算存活秒数，
// 缺失时回退到首次检测时间 firstSeen，并钳制为非负值（C-05 / A-14-05）。
func computeOrphanAgeSeconds(now, firstSeen time.Time, startedAtMs int64) int64 {
	var ageSec int64
	if startedAtMs > 0 {
		ageSec = int64(now.Sub(time.UnixMilli(startedAtMs)).Seconds())
	} else {
		ageSec = int64(now.Sub(firstSeen).Seconds())
	}
	if ageSec < 0 {
		return 0
	}
	return ageSec
}
