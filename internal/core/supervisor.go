package core

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/watch"
)

// SupervisorCallbacks 封装 supervisor 差异依赖，由调用方（bootstrap/api）注入。
// 所有字段均为可选（nil 安全），未注入时静默跳过。
// LifecycleLocks 按服务名串行化生命周期操作，不同服务之间互不阻塞。
type LifecycleLocks struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// NewLifecycleLocks 创建共享生命周期锁集合。
func NewLifecycleLocks() *LifecycleLocks {
	return &LifecycleLocks{locks: make(map[string]*sync.Mutex)}
}

// Lock 获取指定服务的生命周期锁并返回解锁函数。
func (l *LifecycleLocks) Lock(name string) func() {
	if l == nil {
		return func() {}
	}
	l.mu.Lock()
	lock := l.locks[name]
	if lock == nil {
		lock = &sync.Mutex{}
		l.locks[name] = lock
	}
	l.mu.Unlock()
	lock.Lock()
	return lock.Unlock
}

// TryLock 尝试非阻塞获取指定服务的生命周期锁。
// C-02-01: 供 StartService 入口快速探测并发操作，避免阻塞等待 stop 完成。
func (l *LifecycleLocks) TryLock(name string) (func(), bool) {
	if l == nil {
		return func() {}, true
	}
	l.mu.Lock()
	lock := l.locks[name]
	if lock == nil {
		lock = &sync.Mutex{}
		l.locks[name] = lock
	}
	l.mu.Unlock()
	if !lock.TryLock() {
		return nil, false
	}
	return lock.Unlock, true
}

type SupervisorCallbacks struct {
	// AcquireLifecycleLock 在自动重启 fork 前获取与 API/关机路径共享的服务锁。
	AcquireLifecycleLock func(name string) func()

	// WriteServiceLog 写服务日志（进程退出原因、重启失败原因）
	WriteServiceLog func(name, level, message string)

	// PublishEvent 发布 service_died / service_exited 事件
	PublishEvent EventPublisher

	// OnFailure 服务意外失败回调（触发 on_failure 扩展）
	// nil 安全；手动停止时不调用（由 sm.Current() 判断）
	// ctx 由 RunSupervisor 传入（handleProcessExit 传 supervisor 的 ctx）
	// bootstrap 闭包内可用 context.Background()（原行为），service_operator 用传入 ctx（原行为）
	OnFailure func(ctx context.Context, name string, exitCode, signal, restartCount, servicePID int)

	// RuntimeRegistry 运行时注册表（重启时解析 runtime 别名）
	// bootstrap: 预构建（启动时复用）；service_operator: 薄包装顶部一次性构建（有意策略变更）
	RuntimeRegistry *config.RuntimeRegistry

	// 统一启动器所需上下文（BaseDir 非空时 doRestartProcess 经由 LaunchServiceProcess 启动）
	BaseDir  string
	EnvFiles []string
	Systems  map[string]*watch.SystemEntry

	// GetLaunchContext 可选动态快照读取器（优先于静态 EnvFiles/RuntimeRegistry/Systems，确保热重载后崩溃自启读取最新配置）。
	GetLaunchContext func() (envFiles []string, reg *config.RuntimeRegistry, systems map[string]*watch.SystemEntry)

	// GetServiceEntry 保留用于兼容回调签名；崩溃自动重启遵循 §2.4.3 HD-2，
	// 复用启动时捕获的不可变 svcEntry 快照，不提前应用未确认重启的 pending 配置（A-06-1 / I-04-01）。
	GetServiceEntry func(name string) *watch.ServiceEntry

	// BuildEnv 构建服务进程环境变量列表（闭包捕获 baseDir + envFiles）
	BuildEnv func(name string) []string

	// RegisterProcess 重启后向进程管理器注册新进程
	RegisterProcess func(name string, proc *Process)

	// RebuildLogger 关闭旧日志器，创建并启动新日志器
	RebuildLogger func(name string, newProc *Process, maxSizeMB, maxFiles int)

	// RecordRestartHistory 记录重启历史
	RecordRestartHistory func(name string, pid int)

	// RecordDeathHistory 记录服务意外死亡历史（P-03-01；durationSeconds 单位为秒，对齐 HistoryEntry.Duration）
	RecordDeathHistory func(name string, pid int, exitCode int, durationSeconds int64)

	// SpawnNextSupervisor 为新进程启动 supervisor goroutine
	// 由调用方提供，负责创建 newCtx、写 cancelFuncs、launch goroutine
	// 返回新进程的 context.Context（用于 readiness 检查）
	// bootstrap 返回旧 ctx（readiness 用 supervisor 自己的 ctx，与原行为一致）
	// service_operator 返回 newCtx（readiness 用新进程的 ctx，与原行为一致：StopService cancelFuncs 同步）
	SpawnNextSupervisor func(name string, svcEntry *watch.ServiceEntry,
		sm *StateMachine, proc *Process, engine *RestartEngine) context.Context

	// OnDependable 在进程进入可依赖终态时通知依赖恢复协调器。
	OnDependable func(ctx context.Context, name string)

	// OnCrashRestart 崩溃重启换代启动新进程后回调，供孤儿治理清扫旧世代残留（WP3 裁决-1）。
	OnCrashRestart func(name string)

	// RunReadiness 重启后执行 readiness 检查
	// bootstrap: 同步（阻塞），返回 error（checkReadiness 的错误）
	// service_operator: 异步（goroutine），返回 nil（异步模式无同步 error）
	// RunSupervisor 在同步模式下处理 error → newProc.Done() 区分进程退出 vs 超时
	RunReadiness func(ctx context.Context, name string, svcEntry *watch.ServiceEntry,
		sm *StateMachine, proc *Process, preChecker ReadinessChecker) error

	// GetProcess 获取当前已注册进程（用于代际安全 panic recover 核实归属）。
	GetProcess func(name string) (*Process, bool)

	// UnregisterProcess 按进程指针精确归属注销进程（统一委托 ProcessManager.UnregisterIfMatch）。
	UnregisterProcess func(name string, proc *Process) bool

	// DetachLogger 在短锁内零阻塞摘除服务日志器句柄，返回在锁外执行的去重关闭闭包。
	DetachLogger func(name string) func()

	// CloseLogger 保留作未注入 DetachLogger 时的兜底关闭回调（生产路径均注入 DetachLogger）。
	CloseLogger func(name string)

	// Source 标识服务来源（"cli"/"api"），用于 slog 日志区分
	Source string
}

// RestartAction 重启决策结果（export 以便测试）
type RestartAction int

const (
	RestartActionWait   RestartAction = iota // 允许重启，进入退避
	RestartActionFailed                      // → failed
	RestartActionDown                        // → down
	RestartActionAbort                       // 状态已被外部接管，静默退出
)

// RunSupervisor 监督单个服务进程：等待退出→决策→重启。
// 在独立 goroutine 中运行（go RunSupervisor(...)）。
// ctx 取消时中断退避等待，转 stopping→down 路径。
func RunSupervisor(
	ctx context.Context,
	name string,
	svcEntry *watch.ServiceEntry,
	sm *StateMachine,
	proc *Process,
	engine *RestartEngine,
	callbacks SupervisorCallbacks,
) {
	// 代际安全 panic 隔离（R-01-01）：
	// 仅在未移交下一代 (!handedOff) 且注册进程仍为当前代 activeProc 时才执行收尾，
	// 绝不干扰已移交的健康第 N+1 代或并发手动启停。
	activeProc := proc
	handedOff := false
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		slog.Error("supervisor panic recovered",
			"service", name,
			"panic", fmt.Sprint(r),
			"stack", string(debug.Stack()),
		)
		if handedOff {
			return
		}
		unlock := func() {}
		if callbacks.AcquireLifecycleLock != nil {
			unlock = callbacks.AcquireLifecycleLock(name)
		}
		if activeProc == nil {
			// B32-AUD-02：退避前 cleanupBeforeBackoff 已注销旧进程；仅当未取消且无新世代接管时才收口至 failed。
			if ctx.Err() != nil {
				unlock()
				return
			}
			if callbacks.GetProcess != nil {
				if cur, ok := callbacks.GetProcess(name); ok && cur != nil {
					unlock()
					return
				}
			}
		} else if callbacks.UnregisterProcess != nil {
			if !callbacks.UnregisterProcess(name, activeProc) {
				unlock()
				return
			}
		} else if callbacks.GetProcess != nil {
			cur, ok := callbacks.GetProcess(name)
			if !ok || cur != activeProc {
				unlock()
				return
			}
		}
		var closeDetached func()
		if callbacks.DetachLogger != nil {
			closeDetached = callbacks.DetachLogger(name)
		}
		if sm != nil {
			sm.Transition(EventMaxRetries)
		}
		if activeProc != nil {
			_ = activeProc.KillProcessGroup()
		}
		unlock()

		if activeProc != nil {
			DrainProcessPipes(activeProc)
			reapDetachedProcess(activeProc, 2*time.Second)
		}
		if closeDetached != nil {
			closeDetached()
		} else if callbacks.DetachLogger == nil && callbacks.CloseLogger != nil {
			callbacks.CloseLogger(name)
		}
	}()

	// 1. 等待进程退出
	exitCode, signaled, sig := proc.Wait()

	// 1.1 slog.Debug 输出进程退出级别的日志（补全 P2 发现）
	sourceTag := callbacks.Source
	if sourceTag == "api" {
		sourceTag = "api-started"
	}
	slog.Debug("process exited",
		"source", sourceTag,
		"service", name,
		"exitCode", exitCode,
		"signaled", signaled,
		"signal", sig)

	// 2. 退出处理（日志+事件+on_failure）
	// 传入 ctx：bootstrap 闭包用 Background()，service_operator 闭包用 ctx（与原行为一致）
	handleProcessExit(ctx, name, exitCode, signaled, sig, sm, engine, proc, callbacks)

	// B-01-01 防跨代污染：若本世代 supervisor ctx 已被取消（停服/readiness 失败/关机），
	// 严禁读取可能已属于下一代进程的 StateMachine 状态或触发 DecideRestart。
	if ctx.Err() != nil {
		return
	}

	// 3. 检查是否需要重启
	currentState := sm.Current()
	if currentState != StateUp && currentState != StateReady && currentState != StateStarting {
		return
	}

	// 4. 重启策略决策（含 engine/sm 状态副作用，可验证）
	action := DecideRestart(engine, sm, exitCode, signaled, sig)
	switch action {
	case RestartActionFailed:
		cleanupTerminalExit(ctx, name, proc, sm, EventMaxRetries, callbacks)
		return
	case RestartActionDown:
		cleanupTerminalExit(ctx, name, proc, sm, EventNormalExit, callbacks)
		return
	case RestartActionAbort:
		// P1 修复：EventRestartAllowed 状态转移失败（外部已改变状态），静默退出，不再二次触发 EventMaxRetries
		return
	}

	// 4.5 B-01-02：进入退避等待前按归属注销旧进程并锁外关闭旧日志器，避免死进程滞留 ProcessMgr/PID/OrphanGuard
	if !cleanupBeforeBackoff(ctx, name, proc, callbacks) {
		return
	}
	if callbacks.UnregisterProcess != nil {
		activeProc = nil
	}

	// 5. 退避等待（可被 ctx 中断）
	delay := engine.BackoffDuration()
	slog.Info("restarting service after unexpected exit",
		"source", sourceTag, "service", name, "attempt", engine.Retries(), "delay", delay)
	if !doBackoff(ctx, sm, name, delay) {
		return // ctx 取消，stopping→down 已处理
	}

	// 6. 退避后再次检查（等待期间可能被手动停止）
	if sm.Current() != StateStarting {
		slog.Info("service state changed during backoff, skip restart",
			"source", sourceTag, "service", name, "state", sm.Current())
		return
	}

	// 7. 启动新进程+重建日志器，与 API/关机路径共享同服务生命周期锁（defer unlock 防 panic 死锁）。
	// A-06-1: 遵循 §2.4.3 HD-2，崩溃自动重启复用启动时捕获的不可变 svcEntry 快照，
	// 绝不提前应用未确认重启的 pending 配置。
	// onRegistered 在 RegisterProcess 返回后立即同步更新 activeProc，消除注册后至函数返回前的 panic 泄漏窗口。
	newProc, preChecker, ok := restartProcessLocked(ctx, name, sourceTag, svcEntry, sm, engine, callbacks, func(p *Process) {
		activeProc = p
	})
	if !ok {
		return // 启动失败或状态被接管
	}
	if callbacks.OnCrashRestart != nil {
		callbacks.OnCrashRestart(name)
	}

	// 8. 启动新 supervisor → 返回新进程的 context（用于 readiness 检查）
	readinessCtx := ctx
	if callbacks.SpawnNextSupervisor != nil {
		readinessCtx = callbacks.SpawnNextSupervisor(name, svcEntry, sm, newProc, engine)
		handedOff = true
	}

	// 9. readiness 检查；无 readiness 的 up 即为可依赖终态。
	// bootstrap: 同步+error 处理（区分进程退出 vs 超时）
	// service_operator: 异步，返回 nil（无同步 error）
	if svcEntry.Config.Readiness == nil {
		if callbacks.OnDependable != nil {
			callbacks.OnDependable(readinessCtx, name)
		}
	} else if callbacks.RunReadiness != nil {
		if err := callbacks.RunReadiness(readinessCtx, name, svcEntry, sm, newProc, preChecker); err != nil {
			// 同步模式下 checkReadiness 返回 error
			// 区分"进程在 readiness 期间退出"和"readiness 超时"
			select {
			case <-newProc.Done():
				// 进程在 readiness 检查期间退出 → 新 supervisor 会处理重启，无需额外状态转移
			default:
				// readiness 超时/失败 → RunReadiness 内部（checkReadiness）已处理状态转移至 failed
			}
		}
	}
}

// DecideRestart 基于重启引擎与状态机决定下一步行为
// 含 engine 状态 mutation（ResetIfNeeded + IncrementRetries）和 sm 状态转移（Transition）
// Export 以便 supervisor_test.go 直接测试
func DecideRestart(engine *RestartEngine, sm *StateMachine,
	exitCode int, signaled bool, sig syscall.Signal) RestartAction {
	engine.ResetIfNeeded()
	if !engine.ShouldRestart(exitCode, signaled, sig) {
		// A-02-001 修复：区分 failed vs down
		// never 策略：进程退出 → failed（规格明确定义）
		// on-failure + 正常退出：不算失败 → down
		if engine.Policy() == RestartNever {
			return RestartActionFailed
		}
		return RestartActionDown
	}
	if engine.MaxRetriesReached() {
		return RestartActionFailed
	}
	if _, ok := sm.Transition(EventRestartAllowed); !ok {
		// P1 修复：状态转移失败（外部已变更状态），返回 Abort 静默终止且不递增重试计数（A-02-3）
		return RestartActionAbort
	}
	engine.IncrementRetries()
	return RestartActionWait
}

// handleProcessExit 处理进程退出后的日志、事件、on_failure 回调
func handleProcessExit(ctx context.Context, name string, exitCode int, signaled bool, sig syscall.Signal,
	sm *StateMachine, engine *RestartEngine, proc *Process, cb SupervisorCallbacks) {
	// 写退出日志
	if cb.WriteServiceLog != nil {
		switch {
		case signaled:
			cb.WriteServiceLog(name, "warn",
				fmt.Sprintf("process killed by signal: %s (exit code: %d)", sig, exitCode))
		case exitCode != 0:
			cb.WriteServiceLog(name, "warn",
				fmt.Sprintf("process exited with code: %d", exitCode))
		default:
			cb.WriteServiceLog(name, "warn", "process exited unexpectedly (exit code: 0)")
		}
	}

	// 发布事件
	if cb.PublishEvent != nil {
		eventType := "service_exited"
		if signaled {
			eventType = "service_died"
		}
		cb.PublishEvent.Publish(eventType, map[string]any{
			"service":   name,
			"exit_code": exitCode,
			"signaled":  signaled,
			"signal":    int(sig),
		})
	}

	// A-02-001 / B-01-01 修复：区分手动停止/主动取消与意外崩溃，主动取消或停服不算 failure（规格 §2.1.4）
	// bootstrap 与 service_operator 闭包内统一使用 context.Background()，避免 StopService cancel 截断在途 on_failure 扩展
	currentState := sm.Current()
	if ctx.Err() == nil && currentState != StateStopping && currentState != StateDown {
		if exitCode != 0 || signaled {
			if cb.RecordDeathHistory != nil {
				dur := int64(0)
				if st := proc.StartTime(); !st.IsZero() {
					dur = int64(time.Since(st).Seconds())
				}
				cb.RecordDeathHistory(name, proc.PID(), exitCode, dur)
			}
			if cb.OnFailure != nil {
				sigInt := 0
				if signaled {
					sigInt = int(sig)
				}
				// A-05-001 修复：传递 engine.Retries()，使 SUPD_SERVICE_RESTART_COUNT 反映实际重启次数
				// 规格 §2.2.5: 传递 proc.PID()（进程退出前的 PID），使 SUPD_SERVICE_PID 可用
				cb.OnFailure(ctx, name, exitCode, sigInt, engine.Retries(), proc.PID())
			}
		}
	}
}

// cleanupTerminalExit 在进程以终态退出（failed/down）时执行两段式归属清理（B-01-02）：
// 短锁内复检 ctx.Err() → 按进程指针归属注销 → 零阻塞摘除 logger → 转移终态 → 解锁后锁外关闭旧日志器，
// 防止与自动化收到终态事件后立即 StartService 的新世代发生竞态误伤，且杜绝持锁关闭日志阻塞。
func cleanupTerminalExit(ctx context.Context, name string, proc *Process, sm *StateMachine, event StateEvent, cb SupervisorCallbacks) {
	unlock := func() {}
	if cb.AcquireLifecycleLock != nil {
		unlock = cb.AcquireLifecycleLock(name)
	}
	if ctx.Err() != nil {
		unlock()
		return
	}
	if cb.UnregisterProcess != nil {
		if proc != nil && !cb.UnregisterProcess(name, proc) {
			unlock()
			return
		}
	} else if cb.GetProcess != nil && proc != nil {
		if cur, ok := cb.GetProcess(name); !ok || cur != proc {
			unlock()
			return
		}
	}
	var closeDetached func()
	if cb.DetachLogger != nil {
		closeDetached = cb.DetachLogger(name)
	}
	if sm != nil {
		sm.Transition(event)
	}
	unlock()

	if closeDetached != nil {
		closeDetached()
	} else if cb.DetachLogger == nil && cb.CloseLogger != nil {
		cb.CloseLogger(name)
	}
}

// cleanupBeforeBackoff 在进入退避等待前按归属注销已退出旧进程并锁外关闭旧日志器（B-01-02）。
// 返回 false 表示 ctx 已取消或进程已被新世代接管，应中止本轮退避重启。
// 当 UnregisterProcess 与 DetachLogger 均未注入（如极简桩测试）时直接返回 true，不额外消耗 AcquireLifecycleLock。
func cleanupBeforeBackoff(ctx context.Context, name string, proc *Process, cb SupervisorCallbacks) bool {
	if cb.UnregisterProcess == nil && cb.DetachLogger == nil {
		return true
	}
	unlock := func() {}
	if cb.AcquireLifecycleLock != nil {
		unlock = cb.AcquireLifecycleLock(name)
	}
	if ctx.Err() != nil {
		unlock()
		return false
	}
	if cb.UnregisterProcess != nil && proc != nil {
		if !cb.UnregisterProcess(name, proc) {
			unlock()
			return false
		}
	}
	var closeDetached func()
	if cb.DetachLogger != nil {
		closeDetached = cb.DetachLogger(name)
	}
	unlock()

	if closeDetached != nil {
		closeDetached()
	}
	return true
}

// doBackoff 退避等待（可被 ctx 中断），返回 true 表示等待结束可继续重启
func doBackoff(ctx context.Context, sm *StateMachine, name string, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		slog.Info("restart backoff aborted by stop request", "service", name)
		// 状态转换可能已由 StopService 执行，此处幂等处理
		if sm.Current() == StateStarting {
			sm.Transition(EventStopRequested) // starting → stopping
			sm.Transition(EventBackoffAbort)  // stopping → down
		}
		return false
	}
}

// restartProcessLocked 在生命周期锁与 defer unlock 保护下完成二次检查与进程拉起。
func restartProcessLocked(ctx context.Context, name, sourceTag string, svcEntry *watch.ServiceEntry,
	sm *StateMachine, engine *RestartEngine, callbacks SupervisorCallbacks, onRegistered func(*Process)) (*Process, ReadinessChecker, bool) {
	unlock := func() {}
	if callbacks.AcquireLifecycleLock != nil {
		unlock = callbacks.AcquireLifecycleLock(name)
	}
	defer unlock()
	// A-07-1 修复：持锁后二次校验 ctx 与状态，消除退避后锁外检查窗口内的停止/重启竞态。
	if ctx.Err() != nil || sm.Current() != StateStarting {
		slog.Info("service state changed before restart lock acquired, skip restart",
			"source", sourceTag, "service", name, "state", sm.Current())
		return nil, nil, false
	}
	return doRestartProcess(name, svcEntry, sm, engine, callbacks, onRegistered)
}

// doRestartProcess 启动新进程、重建日志器、记录历史
func doRestartProcess(name string, svcEntry *watch.ServiceEntry, sm *StateMachine,
	engine *RestartEngine, cb SupervisorCallbacks, onRegistered func(*Process)) (retProc *Process, retChecker ReadinessChecker, retOK bool) {
	svcConfig := svcEntry.Config
	var registered bool
	defer func() {
		if r := recover(); r != nil {
			// 若 panic 发生在 newProc 启动后、RegisterProcess 之前，局部回收避免孤儿进程与 fd 泄漏
			if !registered && retProc != nil {
				_ = retProc.KillProcessGroup()
				DrainProcessPipes(retProc)
				reapDetachedProcess(retProc, 2*time.Second)
				if retChecker != nil {
					retChecker.Close()
				}
			}
			panic(r)
		}
	}()

	// A-03-002 修复：fd_notify readiness 需在 StartProcess 前创建 checker
	var preChecker ReadinessChecker
	var extraFiles []*os.File
	if svcConfig.Readiness != nil && svcConfig.Readiness.Type == "fd_notify" {
		nc, cerr := NewNotifyChecker(svcConfig.Readiness)
		if cerr != nil {
			slog.Error("readiness fd_notify for restart", "service", name, "error", cerr)
			sm.Transition(EventMaxRetries)
			return nil, nil, false
		}
		preChecker = nc
		extraFiles = []*os.File{nc.WriterFd()}
	}

	envFiles := cb.EnvFiles
	runtimeReg := cb.RuntimeRegistry
	systems := cb.Systems
	if cb.GetLaunchContext != nil {
		envFiles, runtimeReg, systems = cb.GetLaunchContext()
	}

	var newProc *Process
	var err error
	if cb.BaseDir != "" || svcConfig.System != "" || len(svcConfig.Mounts) > 0 {
		launchRes, lerr := LaunchServiceProcess(ServiceLaunchOptions{
			BaseDir:         cb.BaseDir,
			ServiceEntry:    svcEntry,
			EnvFiles:        envFiles,
			RuntimeRegistry: runtimeReg,
			Systems:         systems,
			ExtraFiles:      extraFiles,
		})
		if lerr != nil {
			err = lerr
		} else {
			newProc = launchRes.Process
		}
	} else {
		// 兼容未注入 BaseDir 的旧单测路径
		serviceRoot := filepath.Dir(svcEntry.ConfigPath)
		command := ResolveCommandPath(serviceRoot, svcConfig.Command)
		if svcConfig.Runtime != "" {
			rt, rerr := config.Resolve(runtimeReg, svcConfig.Runtime)
			if rerr != nil {
				slog.Error("runtime resolve failed during restart", "service", name, "runtime", svcConfig.Runtime, "error", rerr)
				if preChecker != nil {
					preChecker.Close()
				}
				sm.Transition(EventMaxRetries)
				return nil, nil, false
			}
			command = append([]string{rt.AbsPath}, command...)
		}
		var env []string
		if cb.BuildEnv != nil {
			env = cb.BuildEnv(name)
		}
		workdir := ResolveWorkdir(svcConfig, svcEntry)
		newProc, err = StartServiceProcess(name, command, env, workdir, svcConfig.ToCredentialSpec(), svcEntry.ConfigPath, extraFiles...)
	}
	if err != nil {
		if preChecker != nil {
			preChecker.Close()
		}
		if cb.WriteServiceLog != nil {
			cb.WriteServiceLog(name, "error", fmt.Sprintf("restart failed: %s", err))
		}
		slog.Error("failed to restart service",
			"service", name,
			"user", svcConfig.User,
			"system", svcConfig.System,
			"config_path", svcEntry.ConfigPath,
			"error", err)
		sm.Transition(EventMaxRetries)
		return nil, nil, false
	}
	retProc = newProc
	retChecker = preChecker

	// A-03-002 修复：StartProcess 成功后关闭 supd 侧的管道写端
	// C-01-001 修复：CloseWriter 错误记录日志，便于诊断管道异常
	if nc, ok := preChecker.(*NotifyChecker); ok {
		if err := nc.CloseWriter(); err != nil {
			slog.Warn("close notify pipe writer failed", "service", name, "error", err)
		}
	}

	// 先注册新进程再触发 starting → up，确保 service_state 事件携带新进程 PID 而非旧崩溃进程 PID。
	if cb.RegisterProcess != nil {
		cb.RegisterProcess(name, newProc)
	}
	registered = true
	if onRegistered != nil {
		onRegistered(newProc)
	}

	// 状态转移: starting → up；有 readiness 时在 ready 后记录稳定锚点。
	// A-07-1 修复：状态转移失败说明服务已被停止/外部改变，立即注销并杀死新进程、排空管道并异步回收，避免僵尸进程、fd 泄漏与 managedPID 永久残留。
	if _, ok := sm.Transition(EventProcessStarted); !ok {
		slog.Warn("service state transition rejected after restart, killing process",
			"service", name, "state", sm.Current())
		if cb.UnregisterProcess != nil {
			cb.UnregisterProcess(name, newProc)
		}
		if preChecker != nil {
			preChecker.Close()
		}
		_ = newProc.KillProcessGroup()
		DrainProcessPipes(newProc)
		go func() { _, _, _ = newProc.Wait() }()
		return nil, nil, false
	}
	if svcConfig.Readiness == nil {
		engine.RecordStart()
	}

	// 重建日志器
	maxSizeMB, maxFiles := 0, 0
	if cfg := svcConfig.Logging; cfg != nil {
		maxSizeMB, maxFiles = cfg.MaxSizeMB, cfg.MaxFiles
	}
	if cb.RebuildLogger != nil {
		cb.RebuildLogger(name, newProc, maxSizeMB, maxFiles)
	}

	// 历史记录
	if cb.RecordRestartHistory != nil {
		cb.RecordRestartHistory(name, newProc.PID())
	}

	return newProc, preChecker, true
}
