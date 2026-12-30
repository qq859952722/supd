package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/supdorg/supd/internal/safego"
)

// ShutdownCoordinator 优雅退出协调器
// REQ-F-032: supd退出流程（6步：pre_shutdown→停止接受请求→反序停服务→等扩展任务→关HTTP→退出）
// REQ-F-047: shutdown_grace_seconds控制关机流程上限，超时强杀
type ShutdownCoordinator struct {
	mu             sync.RWMutex
	processManager *ProcessManager
	depGraph       *DependencyGraph
	stateMachines  map[string]*StateMachine // 服务名→状态机
	sharedStateMu  *sync.RWMutex            // 可选共享锁（EX-2 修复：与 StateProvider/ServiceOperator 共享保护 stateMachines）
	stopConfigs    map[string]StopConfig    // 服务名→停止配置
	graceSeconds   int                      // shutdown_grace_seconds（默认30秒）
	shutdownCh     chan struct{}            // 关机请求信号channel，close表示已请求关机
	shutdownOnce   sync.Once                // 确保只触发一次关机

	// REQ-D-004: 生命周期触发回调（由 run.go 注入）
	// supd_lifecycle:pre_shutdown — supd 退出第1步触发
	runPreShutdown func(ctx context.Context) error
	// service_lifecycle:pre_stop — 服务停止前触发，返回 runPreStop 闭包
	preStopHook          func(serviceName string, servicePID int) func(context.Context) error
	markDraining         func()
	stopCron             func(context.Context)
	waitExtensions       func(time.Duration) int
	killExtensions       func() int
	stopHTTP             func(context.Context) error
	stopWatcher          func()
	sweepOrphans         func(context.Context)
	acquireLifecycleLock func(string) func()
	runtime              *ServiceRuntime // 可选统一运行态中心（注入时委托 StopServiceLocked 执行单服停止）
}

// NewShutdownCoordinator 创建优雅退出协调器
// REQ-F-032: 优雅退出协调器
// REQ-F-047: shutdown_grace_seconds默认30秒
func NewShutdownCoordinator(pm *ProcessManager, dg *DependencyGraph, sms map[string]*StateMachine, stopCfgs map[string]StopConfig, graceSeconds int) *ShutdownCoordinator {
	if graceSeconds <= 0 {
		graceSeconds = 30 // REQ-F-047: shutdown_grace_seconds默认30秒（数值锁定）
	}
	return &ShutdownCoordinator{
		processManager: pm,
		depGraph:       dg,
		stateMachines:  sms,
		stopConfigs:    stopCfgs,
		graceSeconds:   graceSeconds,
		shutdownCh:     make(chan struct{}),
	}
}

// SetPreShutdownHook 设置 supd_lifecycle:pre_shutdown 回调
// REQ-D-004, 2.8.1: supd 退出第1步触发
func (sc *ShutdownCoordinator) SetPreShutdownHook(hook func(ctx context.Context) error) {
	sc.runPreShutdown = hook
}

// SetPreStopHook 设置 service_lifecycle:pre_stop 回调（接收总超时 ctx，WP1-EX-03）。
// REQ-D-004, 2.1.4: 服务停止前触发
func (sc *ShutdownCoordinator) SetPreStopHook(hook func(serviceName string, servicePID int) func(context.Context) error) {
	sc.preStopHook = hook
}

func (sc *ShutdownCoordinator) SetDrainingHook(hook func()) {
	sc.markDraining = hook
}

// SetRuntime 注入统一 ServiceRuntime，使关机单服停止委托给 rt.StopServiceLocked（取消 supervisor ctx + 记录 shutdown 历史）。
func (sc *ShutdownCoordinator) SetRuntime(rt *ServiceRuntime) {
	sc.mu.Lock()
	sc.runtime = rt
	sc.mu.Unlock()
}

func (sc *ShutdownCoordinator) SetCronStopper(stop func(context.Context)) {
	sc.stopCron = stop
}

func (sc *ShutdownCoordinator) SetExtensionWaiter(wait func(time.Duration) int) {
	sc.waitExtensions = wait
}

// SetExtensionKiller 注入关机超时后同步强杀剩余扩展进程组的回调（WP1-EX-02）。
func (sc *ShutdownCoordinator) SetExtensionKiller(kill func() int) {
	sc.killExtensions = kill
}

func (sc *ShutdownCoordinator) SetHTTPStopper(stop func(context.Context) error) {
	sc.stopHTTP = stop
}

func (sc *ShutdownCoordinator) SetWatcherStopper(stop func()) {
	sc.stopWatcher = stop
}

func (sc *ShutdownCoordinator) SetOrphanSweeper(sweep func(context.Context)) {
	sc.sweepOrphans = sweep
}

func (sc *ShutdownCoordinator) SetLifecycleLockAcquirer(acquire func(string) func()) {
	sc.acquireLifecycleLock = acquire
}

// SetSharedStateMu 注入保护 stateMachines 的共享读写锁（EX-2 修复）。
func (sc *ShutdownCoordinator) SetSharedStateMu(mu *sync.RWMutex) {
	sc.mu.Lock()
	sc.sharedStateMu = mu
	sc.mu.Unlock()
}

// SetGraceSeconds 并发安全更新关机总超时预算（K-04-1 热重载立即生效）。
func (sc *ShutdownCoordinator) SetGraceSeconds(sec int) {
	if sec <= 0 {
		return
	}
	sc.mu.Lock()
	sc.graceSeconds = sec
	sc.mu.Unlock()
}

// UpdateServices 在运行期热重载或新增服务后同步更新依赖图、状态机与停止配置（R-01-001 修复）。
func (sc *ShutdownCoordinator) UpdateServices(dg *DependencyGraph, sms map[string]*StateMachine, stopCfgs map[string]StopConfig) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if dg != nil {
		sc.depGraph = dg
	}
	if sms != nil {
		sc.stateMachines = sms
	}
	if stopCfgs != nil {
		sc.stopConfigs = stopCfgs
	}
}

// GracefulShutdown 执行优雅关机流程
// REQ-F-032: supd退出流程（6步）
// REQ-F-047: shutdown_grace_seconds控制整个关机流程上限，超时→强制SIGKILL所有剩余进程
func (sc *ShutdownCoordinator) GracefulShutdown(ctx context.Context) error {
	// 标记关机请求
	sc.shutdownOnce.Do(func() {
		close(sc.shutdownCh)
	})

	// REQ-F-047: 如果ctx没有deadline，创建shutdown_grace_seconds的context
	if _, ok := ctx.Deadline(); !ok {
		sc.mu.Lock()
		grace := sc.graceSeconds
		sc.mu.Unlock()
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(grace)*time.Second)
		defer cancel()
	}

	// 使用channel收集结果，避免共享状态（REQ-C-003: goroutine间用channel通信）
	resultCh := make(chan error, 1)
	go func() {
		var execErr error
		if rec := safego.Run("shutdown-execute", func() {
			execErr = sc.executeShutdown(ctx)
		}); rec != nil {
			resultCh <- fmt.Errorf("shutdown panic: %v", rec)
			return
		}
		resultCh <- execErr
	}()

	var err error
	select {
	case err = <-resultCh:
	case <-ctx.Done():
		err = ctx.Err()
	}
	// A-13-001 修复：无论 resultCh 与 ctx.Done() 哪个先被 select 选中，只要总预算到期均无条件强杀剩余进程。
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
		// REQ-F-047: 关机超时→强制SIGKILL所有剩余进程
		slog.Warn("shutdown: grace period exceeded, force killing all remaining processes")
		sc.forceKillAll()
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return err
}

// executeShutdown 执行关机的6个步骤
// REQ-F-032: 6步关机流程
func (sc *ShutdownCoordinator) executeShutdown(ctx context.Context) error {
	// Step 1: 触发supd_lifecycle:pre_shutdown扩展
	// REQ-D-004, 2.8.1: supd 退出第1步，触发 pre_shutdown 扩展
	sc.mu.RLock()
	rt := sc.runtime
	sc.mu.RUnlock()
	if rt != nil {
		rt.BeginShutdown(ctx)
	}
	if sc.runPreShutdown != nil {
		if err := sc.runPreShutdown(ctx); err != nil {
			slog.Warn("shutdown: pre_shutdown hook error", "error", err)
		}
	}

	// Step 2: 拒绝新业务请求和新调度任务。
	if sc.markDraining != nil {
		sc.markDraining()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if sc.stopCron != nil {
		sc.stopCron(ctx)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// Step 3: 按依赖反序停止所有运行中的服务
	// REQ-F-032: 每个服务执行完整停止流程，含pre_stop扩展，受各自的stop.timeout_seconds约束
	if err := sc.stopServicesInOrder(ctx); err != nil {
		slog.Warn("shutdown: error stopping services", "error", err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// Step 4: 等待运行中扩展任务结束（最多30秒，且不超过全局剩余预算）。
	if sc.waitExtensions != nil {
		timeout := remainingTimeout(ctx, 30*time.Second)
		if timeout > 0 {
			if still := sc.waitExtensions(timeout); still > 0 {
				slog.Warn("shutdown: extension tasks still running", "count", still)
				if sc.killExtensions != nil {
					if killed := sc.killExtensions(); killed > 0 {
						slog.Warn("shutdown: force killed remaining extensions", "count", killed)
					}
				}
			}
		} else if sc.killExtensions != nil {
			if killed := sc.killExtensions(); killed > 0 {
				slog.Warn("shutdown: force killed remaining extensions", "count", killed)
			}
		}
	}

	// Step 5: 关闭HTTP服务器。
	if sc.stopHTTP != nil {
		timeout := remainingTimeout(ctx, 5*time.Second)
		if timeout > 0 {
			httpCtx, cancel := context.WithTimeout(ctx, timeout)
			if err := sc.stopHTTP(httpCtx); err != nil {
				slog.Warn("shutdown: http server stop failed", "error", err)
			}
			cancel()
		}
	}

	// Step 6: 停止 watcher，并在容器模式下清扫残留孤儿进程后退出。
	if sc.stopWatcher != nil {
		sc.stopWatcher()
	}
	if sc.sweepOrphans != nil {
		sc.sweepOrphans(ctx)
	}
	return nil
}

func remainingTimeout(ctx context.Context, limit time.Duration) time.Duration {
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining < limit {
			return remaining
		}
	}
	return limit
}

// stopServicesInOrder 按依赖反序停止服务
// REQ-F-032: 按依赖反序停止所有运行中的服务
// 同层并行停止，同层全部停止后才停止下一层
func (sc *ShutdownCoordinator) stopServicesInOrder(ctx context.Context) error {
	// REQ-F-032: 按依赖反序层级停止
	sc.mu.RLock()
	dg := sc.depGraph
	sc.mu.RUnlock()

	var layers [][]string
	if dg != nil {
		layers = dg.ReverseLayers()
	}

	handled := make(map[string]struct{})
	var firstErr error
	for _, layer := range layers {
		for _, name := range layer {
			handled[name] = struct{}{}
		}
		if err := sc.stopServiceLayer(ctx, layer); err != nil && firstErr == nil {
			firstErr = err
		}
		// 即使某层出错也继续处理下一层
	}

	// R-01-001 兜底：检查 ProcessManager 中任何尚未被依赖图覆盖的运行中受管服务（如运行期刚创建启动的新服务）
	if sc.processManager != nil {
		var extra []string
		for _, name := range sc.processManager.ListRunning() {
			if _, ok := handled[name]; !ok {
				extra = append(extra, name)
			}
		}
		if len(extra) > 0 {
			if err := sc.stopServiceLayer(ctx, extra); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// stopServiceLayer 并行停止同层服务
// REQ-F-032: 同层服务并行停止，同层全部停止后才停止下一层
// 同层并行停止的总时长 = max(各服务stop.timeout_seconds)
func (sc *ShutdownCoordinator) stopServiceLayer(ctx context.Context, layer []string) error {
	// 过滤出需要停止的服务（正在运行中的）
	sc.mu.RLock()
	sharedMu := sc.sharedStateMu
	sms := sc.stateMachines
	sc.mu.RUnlock()

	if sharedMu != nil {
		sharedMu.RLock()
	}
	var runningServices []string
	for _, name := range layer {
		if sm, ok := sms[name]; ok {
			state := sm.Current()
			// REQ-F-032 / A-01-001: 停止运行中或正在停止中的服务，避免漏停
			if state == StateUp || state == StateReady || state == StateStarting || state == StateStopping {
				runningServices = append(runningServices, name)
			}
		} else if sc.processManager != nil {
			// 兜底：无状态机条目但 ProcessManager 中仍有运行进程的受管服务
			if _, exists := sc.processManager.Get(name); exists {
				runningServices = append(runningServices, name)
			}
		}
	}
	if sharedMu != nil {
		sharedMu.RUnlock()
	}

	sc.mu.RLock()
	if len(runningServices) == 0 {
		sc.mu.RUnlock()
		return nil
	}

	// REQ-F-032: 同层并行停止的总时长 = max(各服务stop.timeout_seconds)
	var maxTimeout int
	for _, name := range runningServices {
		cfg, ok := sc.stopConfigs[name]
		if !ok {
			cfg = DefaultStopConfig()
		}
		if cfg.TimeoutSeconds > maxTimeout {
			maxTimeout = cfg.TimeoutSeconds
		}
	}
	sc.mu.RUnlock()

	// 创建层级超时context（如果父context的deadline更短则自动继承）
	layerCtx, cancel := context.WithTimeout(ctx, time.Duration(maxTimeout)*time.Second)
	defer cancel()

	// REQ-F-032: 同层并行停止，每个服务一个goroutine
	errCh := make(chan error, len(runningServices))
	var wg sync.WaitGroup

	for _, name := range runningServices {
		wg.Add(1)
		go func(serviceName string) {
			defer wg.Done()
			var stopErr error
			if r := safego.Run("shutdown-"+serviceName, func() {
				stopErr = sc.stopSingleService(layerCtx, serviceName)
			}); r != nil {
				errCh <- errors.New("shutdown panic for service " + serviceName)
				return
			}
			errCh <- stopErr
		}(name)
	}

	// 等待所有服务停止完成
	go func() {
		wg.Wait()
		close(errCh)
	}()

	// 收集错误
	var firstErr error
	for err := range errCh {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// stopSingleService 停止单个服务
// REQ-F-032: 每个服务执行完整停止流程：pre_stop扩展→SIGTERM→等grace_seconds→SIGKILL
// 状态变更：stopping → down
// A-07-001 修复：starting 状态服务在关机时同样走正常 Transition(EventStopRequested)（starting → stopping → down）
func (sc *ShutdownCoordinator) stopSingleService(ctx context.Context, name string) error {
	unlock := func() {}
	if sc.acquireLifecycleLock != nil {
		unlock = sc.acquireLifecycleLock(name)
	}
	defer unlock()

	sc.mu.RLock()
	rt := sc.runtime
	sms := sc.stateMachines
	sharedMu := sc.sharedStateMu
	cfg, hasCfg := sc.stopConfigs[name]
	sc.mu.RUnlock()

	if rt != nil {
		return rt.StopServiceLocked(ctx, name, "shutdown")
	}

	var sm *StateMachine
	if sharedMu != nil {
		sharedMu.RLock()
	}
	if sms != nil {
		sm = sms[name]
	}
	if sharedMu != nil {
		sharedMu.RUnlock()
	}

	if sm != nil {
		// REQ-F-032: 状态变更为stopping
		// A-07-001 修复：注释错误已修正 — 状态机允许 starting→stopping（规则4）
		// 关机时 starting 状态服务也应走正常 stopping 流程
		currentState := sm.Current()
		switch currentState {
		case StateUp, StateReady, StateStarting:
			// 规则4: up/ready/starting → stopping，通过 EventStopRequested 触发
			// A-07-001 修复：starting 状态使用 Transition 而非 ResetTo(StateDown) 绕过
			if _, transitioned := sm.Transition(EventStopRequested); !transitioned {
				slog.Warn("shutdown: failed to transition to stopping",
					"service", name, "current_state", currentState)
			}
		default:
			// pending/stopping/down/failed 等状态：跳过状态转移
		}
	}

	// 获取进程
	proc, ok := sc.processManager.Get(name)
	if !ok {
		// 进程不存在，可能已退出
		if sm != nil && sm.Current() == StateStopping {
			sm.Transition(EventProcessExited)
		}
		return nil
	}

	// 获取停止配置
	if !hasCfg {
		cfg = DefaultStopConfig()
	}

	// REQ-F-032: 调用StopServiceWithPreStopCtx执行完整停止流程（含pre_stop扩展，传播总超时 ctx）
	// REQ-D-004: service_lifecycle:pre_stop — 服务停止前触发
	var runPreStop func(context.Context) error
	if sc.preStopHook != nil {
		runPreStop = sc.preStopHook(name, proc.PID())
	}
	_, err := StopServiceWithPreStopCtx(ctx, proc, cfg, runPreStop)

	// 从ProcessManager注销
	sc.processManager.Unregister(name)

	// REQ-F-032: 状态变更为down
	if sm != nil && sm.Current() == StateStopping {
		sm.Transition(EventProcessExited)
	}

	return err
}

// forceKillAll 强制SIGKILL所有剩余进程
// REQ-F-047: 关机超时→强制SIGKILL所有剩余进程，supd立即退出
func (sc *ShutdownCoordinator) forceKillAll() {
	names := sc.processManager.List()
	for _, name := range names {
		if err := sc.processManager.KillProcessGroup(name); err != nil {
			slog.Warn("shutdown: force kill failed", "service", name, "error", err)
		}
		sc.processManager.Unregister(name)
	}
	if sc.killExtensions != nil {
		if killed := sc.killExtensions(); killed > 0 {
			slog.Warn("shutdown: force killed remaining extensions on grace timeout", "count", killed)
		}
	}
}

// ShutdownRequested 检查是否已请求关机
// REQ-F-032: 启动中收到SIGTERM/SIGINT时，检查此标志以决定是否继续拉起服务
func (sc *ShutdownCoordinator) ShutdownRequested() bool {
	select {
	case <-sc.shutdownCh:
		return true
	default:
		return false
	}
}
