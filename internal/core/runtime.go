package core

import (
	"context"
	"log/slog"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/logging"
	"github.com/supdorg/supd/internal/safego"
	"github.com/supdorg/supd/internal/watch"
)

// HistoryRecorder 精确对齐 api.ServiceHistoryStore（internal/api/service_history.go:30,46,63），零适配器。
type HistoryRecorder interface {
	RecordStart(name string, pid int)
	RecordStop(name string, pid int, exitCode int, duration int64, reason string)
	RecordDeath(name string, pid int, exitCode int, duration int64)
}

// RuntimeSnapshot 不可变全局运行态快照（Config / Discovery / RuntimeRegistry 整体原子替换，根治 B-06-01 & M2）。
type RuntimeSnapshot struct {
	Config          *config.Config
	Discovery       *watch.DiscoveryResult
	RuntimeRegistry *config.RuntimeRegistry
}

// RuntimeHooks 解耦 ServiceRuntime 与外部触发器 / 守护引擎（所有回调严禁在持 stateMu 期间调用）。
type RuntimeHooks struct {
	OnServiceUnloaded func(name string)
	OnAfterStop       func(ctx context.Context, name string)
	OnPreStop         func(ctx context.Context, name string) error
	OnDependable      func(ctx context.Context, name string)
	OnPublishEvent    EventPublisher
}

// ServiceRuntime 是运行态快照、StateMachine、RestartEngine 与 CancelFunc 的单一权威所有者。
// 严格单向锁序（铁律）：
//
//	LifecycleLocks[name] -> stateMu -> LogHub.mu -> slot.mu -> RotatingLogWriter.mu
//	（slot.notifyMu 为叶子锁，绝不在其内获取任何其他锁）
//
// 铁律：严禁在持有 stateMu 期间执行 Wait、Readiness、I/O、logger.Close()、
// sm.Close()、LogHub.RemoveService() 或任何外部钩子！
type cancelEntry struct {
	token  uint64
	cancel context.CancelFunc
}

type ServiceRuntime struct {
	baseDir string
	logDir  string

	stateMu        sync.RWMutex
	snapshot       atomic.Pointer[RuntimeSnapshot]
	stateMachines  map[string]*StateMachine
	restartEngines map[string]*RestartEngine
	cancelFuncs    map[string]cancelEntry
	cancelSeq      atomic.Uint64
	unloading      map[string]bool

	loggersMu sync.Mutex
	loggers   map[string]*logging.ServiceLogger

	shuttingDown    atomic.Bool
	shutdownOnce    sync.Once
	shutdownGraceCh chan struct{}
	shutdownGrace   atomic.Pointer[context.Context]
	runWG           sync.WaitGroup

	ProcessMgr     *ProcessManager
	LogHub         *logging.ServiceLogHub
	History        HistoryRecorder
	LifecycleLocks *LifecycleLocks
	Hooks          RuntimeHooks
}

// NewServiceRuntime 创建统一运行态中心。
func NewServiceRuntime(
	baseDir, logDir string,
	locks *LifecycleLocks,
	pm *ProcessManager,
	logHub *logging.ServiceLogHub,
	hooks RuntimeHooks,
) *ServiceRuntime {
	if locks == nil {
		locks = NewLifecycleLocks()
	}
	if pm == nil {
		pm = NewProcessManager()
	}
	if logHub == nil {
		logHub = logging.NewServiceLogHub(filepath.Join(logDir, "services"))
	}
	return &ServiceRuntime{
		baseDir:         baseDir,
		logDir:          logDir,
		stateMachines:   make(map[string]*StateMachine),
		restartEngines:  make(map[string]*RestartEngine),
		cancelFuncs:     make(map[string]cancelEntry),
		unloading:       make(map[string]bool),
		loggers:         make(map[string]*logging.ServiceLogger),
		shutdownGraceCh: make(chan struct{}),
		ProcessMgr:      pm,
		LogHub:          logHub,
		LifecycleLocks:  locks,
		Hooks:           hooks,
	}
}

// Snapshot 无锁读取当前不可变运行态快照。
func (rt *ServiceRuntime) Snapshot() *RuntimeSnapshot {
	if rt == nil {
		return nil
	}
	return rt.snapshot.Load()
}

// StateMu 返回共享状态锁（供过渡期兼容现有 Provider / ShutdownCoordinator）。
func (rt *ServiceRuntime) StateMu() *sync.RWMutex {
	return &rt.stateMu
}

// StateMachinesMap 返回受 stateMu 保护的状态机 map 引用（调用方须持 StateMu）。
func (rt *ServiceRuntime) StateMachinesMap() map[string]*StateMachine {
	return rt.stateMachines
}

// RestartEnginesMap 返回受 stateMu 保护的重启引擎 map 引用（调用方须持 StateMu）。
func (rt *ServiceRuntime) RestartEnginesMap() map[string]*RestartEngine {
	return rt.restartEngines
}

// UpdateConfig 原子刷新快照中的全局 Config（供 PUT /api/settings 即时同步）。
func (rt *ServiceRuntime) UpdateConfig(cfg *config.Config) {
	if rt == nil || cfg == nil {
		return
	}
	rt.stateMu.Lock()
	defer rt.stateMu.Unlock()
	cur := rt.snapshot.Load()
	next := &RuntimeSnapshot{Config: cfg}
	if cur != nil {
		next.Discovery = cur.Discovery
		next.RuntimeRegistry = cur.RuntimeRegistry
	}
	rt.snapshot.Store(next)
}

// SetLogger 在 ServiceRuntime 中统一登记服务的活跃 ServiceLogger（若已有旧实例则在锁外关闭，消除双轨所有权）。
func (rt *ServiceRuntime) SetLogger(name string, l *logging.ServiceLogger) {
	if rt == nil {
		return
	}
	rt.loggersMu.Lock()
	if rt.loggers == nil {
		rt.loggers = make(map[string]*logging.ServiceLogger)
	}
	old := rt.loggers[name]
	if l != nil {
		rt.loggers[name] = l
	} else {
		delete(rt.loggers, name)
	}
	rt.loggersMu.Unlock()
	if old != nil && old != l {
		if err := old.Close(); err != nil {
			slog.Warn("close replaced service logger failed", "service", name, "error", err)
		}
	}
}

// GetLogger 返回 ServiceRuntime 托管的指定服务活跃 ServiceLogger（不存在时返回 nil）。
func (rt *ServiceRuntime) GetLogger(name string) *logging.ServiceLogger {
	if rt == nil {
		return nil
	}
	rt.loggersMu.Lock()
	defer rt.loggersMu.Unlock()
	return rt.loggers[name]
}

// DetachLogger 仅从 map 中摘除并返回指定服务的活跃 ServiceLogger（零阻塞，不执行 Close），
// 供两段式清理在短临界区内解除所有权后于锁外关闭，避免持 LifecycleLocks 等待 250ms+500ms 排空。
func (rt *ServiceRuntime) DetachLogger(name string) *logging.ServiceLogger {
	if rt == nil {
		return nil
	}
	rt.loggersMu.Lock()
	l := rt.loggers[name]
	delete(rt.loggers, name)
	rt.loggersMu.Unlock()
	return l
}

// CloseLogger 摘除并关闭指定服务的活跃 ServiceLogger。
// 排空/超时/强关全部由 ServiceLogger.Close() 内部实现（含 started 判定与 250ms+500ms 有界等待），
// 外层不得再叠加 select 等待：否则未启动日志器白发 750ms，已启动日志器叠加成 1.5s 双重阻塞。
func (rt *ServiceRuntime) CloseLogger(name string) {
	l := rt.DetachLogger(name)
	if l == nil {
		return
	}
	if err := l.Close(); err != nil {
		slog.Warn("close service logger failed", "service", name, "error", err)
	}
}

// UpdateServiceLoggers 原地同步所有托管 ServiceLogger 的日志开关与轮转参数（热重载零中断）。
func (rt *ServiceRuntime) UpdateServiceLoggers(discovery *watch.DiscoveryResult) {
	if rt == nil || discovery == nil {
		return
	}
	rt.loggersMu.Lock()
	snap := make(map[string]*logging.ServiceLogger, len(rt.loggers))
	for name, l := range rt.loggers {
		snap[name] = l
	}
	rt.loggersMu.Unlock()
	for name, logger := range snap {
		if logger == nil {
			continue
		}
		svcEntry, ok := discovery.Services[name]
		if !ok || svcEntry == nil || svcEntry.Config == nil {
			continue
		}
		logEnabled := svcEntry.Config.Logging == nil || svcEntry.Config.Logging.Enabled == nil || *svcEntry.Config.Logging.Enabled
		maxSizeMB, maxFiles := 0, 0
		if lcfg := svcEntry.Config.Logging; lcfg != nil {
			maxSizeMB, maxFiles = lcfg.MaxSizeMB, lcfg.MaxFiles
		}
		logger.SetEnabled(logEnabled)
		logger.SetRotation(maxSizeMB, maxFiles)
	}
}

// CloseAllLoggers 摘除并关闭 ServiceRuntime 托管的所有活跃 ServiceLogger。
// 生产路径日志器统一注册到 ServiceRuntime（BootstrapResult.Loggers 为空），
// 因此启动失败/中断执行 Cleanup 时必须经由本方法关闭，否则管道 FD、读取 goroutine
// 与 ServiceLogHub 句柄全部泄漏（日志器所有权单一归口）。
func (rt *ServiceRuntime) CloseAllLoggers() {
	if rt == nil {
		return
	}
	rt.loggersMu.Lock()
	toClose := make(map[string]*logging.ServiceLogger, len(rt.loggers))
	for name, l := range rt.loggers {
		if l != nil {
			toClose[name] = l
		}
		delete(rt.loggers, name)
	}
	rt.loggersMu.Unlock()
	for name, l := range toClose {
		if err := l.Close(); err != nil {
			slog.Warn("close service logger failed", "service", name, "error", err)
		}
	}
}

func (rt *ServiceRuntime) bindStateMachineMeta(name string, sm *StateMachine) {
	if sm == nil {
		return
	}
	sm.SetName(name)
	if rt.Hooks.OnPublishEvent != nil {
		sm.SetPublisher(rt.Hooks.OnPublishEvent)
	}
	if rt.ProcessMgr != nil {
		svcName := name
		pm := rt.ProcessMgr
		sm.SetPIDProvider(func() int {
			return pm.ActivePID(svcName)
		})
	}
}

// SeedFromBootstrap 在 Bootstrap.Run 完成后接管其初始快照、状态机、重启引擎与 cancelFuncs。
func (rt *ServiceRuntime) SeedFromBootstrap(
	snap *RuntimeSnapshot,
	sms map[string]*StateMachine,
	engines map[string]*RestartEngine,
	cancels map[string]context.CancelFunc,
) {
	rt.stateMu.Lock()
	defer rt.stateMu.Unlock()
	if snap != nil {
		rt.snapshot.Store(snap)
	}
	if sms != nil {
		rt.stateMachines = sms
		for name, sm := range sms {
			rt.bindStateMachineMeta(name, sm)
		}
	}
	if engines != nil {
		rt.restartEngines = engines
	}
	if cancels != nil {
		copied := make(map[string]cancelEntry, len(cancels))
		for k, v := range cancels {
			if v == nil {
				continue
			}
			copied[k] = cancelEntry{token: rt.cancelSeq.Add(1), cancel: v}
		}
		rt.cancelFuncs = copied
	}
}

// RegisterCancelFunc 登记服务的 supervisor/readiness cancel 函数并返回单调代次令牌。
// cancel == nil 时删除条目并返回 0。
func (rt *ServiceRuntime) RegisterCancelFunc(name string, cancel context.CancelFunc) uint64 {
	if rt == nil {
		return 0
	}
	if cancel == nil {
		rt.stateMu.Lock()
		delete(rt.cancelFuncs, name)
		rt.stateMu.Unlock()
		return 0
	}
	token := rt.cancelSeq.Add(1)
	rt.stateMu.Lock()
	if rt.cancelFuncs == nil {
		rt.cancelFuncs = make(map[string]cancelEntry)
	}
	rt.cancelFuncs[name] = cancelEntry{token: token, cancel: cancel}
	rt.stateMu.Unlock()
	return token
}

// DeleteCancelFuncIfMatch 仅当 name 当前登记的令牌精确匹配 token 时才移除条目（不触发 cancel）。
// 供 supervisor defer 安全清理自身条目，杜绝跨代误删新世代进程的 cancelFunc。
func (rt *ServiceRuntime) DeleteCancelFuncIfMatch(name string, token uint64) bool {
	if rt == nil || token == 0 {
		return false
	}
	rt.stateMu.Lock()
	entry, ok := rt.cancelFuncs[name]
	if !ok || entry.token != token {
		rt.stateMu.Unlock()
		return false
	}
	delete(rt.cancelFuncs, name)
	rt.stateMu.Unlock()
	return true
}

// SetCancelFunc 唯一写入口：登记服务的 supervisor/readiness cancel 函数（根治 M3）。
func (rt *ServiceRuntime) SetCancelFunc(name string, cancel context.CancelFunc) {
	_ = rt.RegisterCancelFunc(name, cancel)
}

// CancelAndDelete 取消并移除服务的 cancel 函数（幂等）。
func (rt *ServiceRuntime) CancelAndDelete(name string) {
	if rt == nil {
		return
	}
	rt.stateMu.Lock()
	entry := rt.cancelFuncs[name]
	delete(rt.cancelFuncs, name)
	rt.stateMu.Unlock()
	if entry.cancel != nil {
		entry.cancel()
	}
}

// GetStateMachine 线程安全获取服务状态机。
func (rt *ServiceRuntime) GetStateMachine(name string) (*StateMachine, bool) {
	rt.stateMu.RLock()
	sm, ok := rt.stateMachines[name]
	rt.stateMu.RUnlock()
	return sm, ok
}

// GetRestartEngine 线程安全获取服务重启引擎。
func (rt *ServiceRuntime) GetRestartEngine(name string) (*RestartEngine, bool) {
	rt.stateMu.RLock()
	e, ok := rt.restartEngines[name]
	rt.stateMu.RUnlock()
	return e, ok
}

// ListServiceNames 返回当前所有受管服务名快照（含配置损坏但存在于 Discovery 的服务）。
func (rt *ServiceRuntime) ListServiceNames() []string {
	rt.stateMu.RLock()
	snap := rt.snapshot.Load()
	seen := make(map[string]struct{}, len(rt.stateMachines))
	names := make([]string, 0, len(rt.stateMachines))
	for name := range rt.stateMachines {
		seen[name] = struct{}{}
		names = append(names, name)
	}
	if snap != nil && snap.Discovery != nil {
		for name, svc := range snap.Discovery.Services {
			if svc != nil && svc.ParseError != "" {
				if _, ok := seen[name]; !ok {
					seen[name] = struct{}{}
					names = append(names, name)
				}
			}
		}
	}
	rt.stateMu.RUnlock()
	return names
}

// MutateSystems 在 rt.stateMu 内基于当前快照浅拷贝 DiscoveryResult 并原子替换 Systems（消除 M-b 双写与锁不同源）。
// 调用方（CoreVirtualSystemProvider）须持 ReloadMu 与 applyReload 串行化。
func (rt *ServiceRuntime) MutateSystems(fn func(cur map[string]*watch.SystemEntry) map[string]*watch.SystemEntry) *watch.DiscoveryResult {
	if rt == nil || fn == nil {
		return nil
	}
	rt.stateMu.Lock()
	curSnap := rt.snapshot.Load()
	if curSnap == nil || curSnap.Discovery == nil {
		rt.stateMu.Unlock()
		return nil
	}
	oldDisc := curSnap.Discovery
	curSys := oldDisc.SystemsSnapshot()
	nextSys := fn(curSys)
	newDisc := &watch.DiscoveryResult{
		Services:   oldDisc.Services,
		GlobalExts: oldDisc.GlobalExts,
		Runtimes:   oldDisc.Runtimes,
		Systems:    nextSys,
		Errors:     oldDisc.Errors,
	}
	newDisc.SetPendingSeqs(oldDisc.PendingSeqsSnapshot())
	nextSnap := &RuntimeSnapshot{
		Config:          curSnap.Config,
		Discovery:       newDisc,
		RuntimeRegistry: curSnap.RuntimeRegistry,
	}
	rt.snapshot.Store(nextSnap)
	rt.stateMu.Unlock()
	return newDisc
}

type unloadAction struct {
	name string
	sm   *StateMachine
}

// CommitSnapshot 原子提交新运行态快照，按 N4 裁决安全卸载被删除服务（锁外 Close/Remove/Hook + 单代 SM 互斥）。
func (rt *ServiceRuntime) CommitSnapshot(nextSnap *RuntimeSnapshot) {
	if rt == nil || nextSnap == nil {
		return
	}
	var postActions []unloadAction
	var toUnloadAsync []unloadAction
	var cancelsToRun []context.CancelFunc

	rt.stateMu.Lock()
	rt.snapshot.Store(nextSnap)
	disc := nextSnap.Discovery
	if disc != nil {
		// 1. 新增有效服务创建 SM（单代 SM 互斥铁律：若 unloading[name]==true，绝不新建第二代 SM）
		for name, svc := range disc.Services {
			if svc == nil || svc.Config == nil {
				continue
			}
			if _, exists := rt.stateMachines[name]; !exists && !rt.unloading[name] {
				sm := NewStateMachine()
				rt.bindStateMachineMeta(name, sm)
				rt.stateMachines[name] = sm
			}
			if eng := rt.restartEngines[name]; eng == nil {
				rt.restartEngines[name] = BuildRestartEngine(nextSnap.Config, svc.Config)
			} else {
				eng.SyncConfigFrom(BuildRestartEngine(nextSnap.Config, svc.Config))
			}
		}
		// 2. 检测从 Discovery 消失的服务
		for name, oldSM := range rt.stateMachines {
			if _, exists := disc.Services[name]; exists {
				continue
			}
			if oldSM == nil {
				delete(rt.stateMachines, name)
				delete(rt.restartEngines, name)
				if entry, ok := rt.cancelFuncs[name]; ok {
					delete(rt.cancelFuncs, name)
					if entry.cancel != nil {
						cancelsToRun = append(cancelsToRun, entry.cancel)
					}
				}
				postActions = append(postActions, unloadAction{name: name})
				continue
			}
			st := oldSM.Current()
			if (st == StatePending || st == StateDown || st == StateFailed) && !rt.unloading[name] {
				delete(rt.stateMachines, name)
				delete(rt.restartEngines, name)
				if entry, ok := rt.cancelFuncs[name]; ok {
					delete(rt.cancelFuncs, name)
					if entry.cancel != nil {
						cancelsToRun = append(cancelsToRun, entry.cancel)
					}
				}
				postActions = append(postActions, unloadAction{name: name, sm: oldSM})
				continue
			}
			if !rt.unloading[name] {
				rt.unloading[name] = true
				toUnloadAsync = append(toUnloadAsync, unloadAction{name: name, sm: oldSM})
			}
		}
		// 清理仅剩 engine 无 SM 的孤立项
		for name := range rt.restartEngines {
			if _, exists := disc.Services[name]; !exists {
				if _, hasSM := rt.stateMachines[name]; !hasSM {
					delete(rt.restartEngines, name)
					if entry, ok := rt.cancelFuncs[name]; ok {
						delete(rt.cancelFuncs, name)
						if entry.cancel != nil {
							cancelsToRun = append(cancelsToRun, entry.cancel)
						}
					}
					postActions = append(postActions, unloadAction{name: name})
				}
			}
		}
	}
	rt.stateMu.Unlock()

	for _, c := range cancelsToRun {
		c()
	}

	// 严格锁外执行外部副作用：先排空关闭 logger 再销毁 LogHub 槽位，避免尾部日志被静默丢弃
	for _, a := range postActions {
		if a.sm != nil {
			a.sm.Close()
		}
		rt.CloseLogger(a.name)
		if rt.Hooks.OnServiceUnloaded != nil {
			rt.Hooks.OnServiceUnloaded(a.name)
		}
		if rt.LogHub != nil {
			if err := rt.LogHub.RemoveService(a.name); err != nil {
				slog.Warn("remove service log slot failed", "service", a.name, "error", err)
			}
		}
	}

	for _, a := range toUnloadAsync {
		action := a
		rt.runWG.Add(1)
		safego.Go("unload-"+action.name, func() {
			defer rt.runWG.Done()
			rt.unloadRunningService(action.name, action.sm)
		})
	}
}

// BeginShutdown 标记进入关机阶段并发布关机总预算 ctx（供在途异步 unload 协同退出）。
func (rt *ServiceRuntime) BeginShutdown(graceCtx context.Context) {
	if rt == nil {
		return
	}
	rt.shuttingDown.Store(true)
	if graceCtx != nil {
		rt.shutdownGrace.Store(&graceCtx)
	}
	rt.shutdownOnce.Do(func() {
		close(rt.shutdownGraceCh)
	})
}

// IsShuttingDown 返回是否已进入关机阶段。
func (rt *ServiceRuntime) IsShuttingDown() bool {
	return rt != nil && rt.shuttingDown.Load()
}

// WaitUnloads 在关机预算内等待所有异步卸载协程退出。
func (rt *ServiceRuntime) WaitUnloads(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		rt.runWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// StopServiceLocked 在调用方已持 LifecycleLocks[name] 时停止服务，复刻全部 4 项副作用：
// ① pre_stop 扩展；② 状态转移（→stopping→down）；③ ProcessMgr.Unregister；④ EventProcessExited（+ History.RecordStop）。
// 关机时（reason=="shutdown" 或 IsShuttingDown()）跳过逐服 OnAfterStop，统一交 Step 6 ShutdownSweep。
func (rt *ServiceRuntime) StopServiceLocked(ctx context.Context, name, reason string) error {
	sm, _ := rt.GetStateMachine(name)
	var prevState ServiceState
	if sm != nil {
		prevState = sm.Current()
		if prevState == StateDown || prevState == StatePending || prevState == StateFailed {
			return nil
		}
		sm.Transition(EventStopRequested)
	}

	rt.CancelAndDelete(name)

	var proc *Process
	if rt.ProcessMgr != nil {
		if alive, ok := rt.ProcessMgr.GetAlive(name); ok {
			proc = alive
		} else if stale, exists := rt.ProcessMgr.Get(name); exists && stale != nil {
			rt.ProcessMgr.UnregisterIfMatch(name, stale)
			rt.CloseLogger(name)
		}
	}

	stopCfg := DefaultStopConfig()
	if snap := rt.Snapshot(); snap != nil && snap.Discovery != nil {
		if entry, ok := snap.Discovery.Services[name]; ok && entry != nil && entry.Config != nil && entry.Config.Stop != nil {
			if entry.Config.Stop.GraceSeconds > 0 {
				stopCfg.GraceSeconds = entry.Config.Stop.GraceSeconds
			}
			if entry.Config.Stop.TimeoutSeconds > 0 {
				stopCfg.TimeoutSeconds = entry.Config.Stop.TimeoutSeconds
			}
		}
	}

	var preStop func(context.Context) error
	if rt.Hooks.OnPreStop != nil {
		preStop = func(pCtx context.Context) error {
			return rt.Hooks.OnPreStop(pCtx, name)
		}
	}

	var stopRes StopResult
	var stopErr error
	var pid int
	var duration int64
	if proc != nil {
		pid = proc.PID()
		start := proc.StartTime()
		stopRes, stopErr = StopServiceWithPreStopCtx(ctx, proc, stopCfg, preStop)
		duration = int64(time.Since(start).Seconds())
		if rt.ProcessMgr != nil {
			rt.ProcessMgr.UnregisterIfMatch(name, proc)
		}
		rt.CloseLogger(name)
	}

	if sm != nil {
		ev := EventProcessExited
		if proc == nil && prevState == StateStarting {
			ev = EventBackoffAbort
		}
		if _, ok := sm.Transition(ev); !ok {
			sm.ResetTo(StateDown)
		}
	}
	if rt.History != nil && pid > 0 {
		rt.History.RecordStop(name, pid, stopRes.ExitCode, duration, reason)
	}
	if reason != "shutdown" && !rt.IsShuttingDown() && rt.Hooks.OnAfterStop != nil {
		rt.Hooks.OnAfterStop(ctx, name)
	}
	return stopErr
}

// unloadRunningService 按 N4 协议异步停止并清理已删除目录的运行中服务。
// 不给 unloadCtx 叠加 stop.timeout_seconds（避免与 stop.go totalCtx 双重超时），仅桥接关机 graceCtx。
func (rt *ServiceRuntime) unloadRunningService(name string, oldSM *StateMachine) {
	unloadCtx, cancelUnload := context.WithCancel(context.Background())
	bridgeDone := make(chan struct{})
	defer func() {
		close(bridgeDone)
		cancelUnload()
	}()
	go func() {
		select {
		case <-rt.shutdownGraceCh:
			if p := rt.shutdownGrace.Load(); p != nil && *p != nil {
				select {
				case <-(*p).Done():
					cancelUnload()
				case <-bridgeDone:
				}
			} else {
				cancelUnload()
			}
		case <-bridgeDone:
		}
	}()

	unlock := rt.LifecycleLocks.Lock(name)
	_ = rt.StopServiceLocked(unloadCtx, name, "unload")
	unlock()

	var shouldCleanup bool
	rt.stateMu.Lock()
	snap := rt.snapshot.Load()
	var rebuiltEntry *watch.ServiceEntry
	if snap != nil && snap.Discovery != nil {
		if entry, ok := snap.Discovery.Services[name]; ok && entry != nil && entry.Config != nil {
			rebuiltEntry = entry
		}
	}
	if rebuiltEntry != nil {
		// 仅重建有效配置时才保留唯一 oldSM（已处于 down），并同步刷新其 RestartEngine
		delete(rt.unloading, name)
		if eng, ok := rt.restartEngines[name]; ok && eng != nil {
			eng.SyncConfigFrom(BuildRestartEngine(snap.Config, rebuiltEntry.Config))
		} else {
			rt.restartEngines[name] = BuildRestartEngine(snap.Config, rebuiltEntry.Config)
		}
	} else {
		delete(rt.stateMachines, name)
		delete(rt.restartEngines, name)
		delete(rt.unloading, name)
		shouldCleanup = true
	}
	rt.stateMu.Unlock()

	if shouldCleanup {
		if oldSM != nil {
			oldSM.Close()
		}
		rt.CloseLogger(name)
		if rt.Hooks.OnServiceUnloaded != nil {
			rt.Hooks.OnServiceUnloaded(name)
		}
		if rt.LogHub != nil {
			if err := rt.LogHub.RemoveService(name); err != nil {
				slog.Warn("remove unloaded service log slot failed", "service", name, "error", err)
			}
		}
	}
}
