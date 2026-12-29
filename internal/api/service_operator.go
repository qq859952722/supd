package api

import (
	"context"
	stderrors "errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/extension"
	"github.com/supdorg/supd/internal/logging"
	"github.com/supdorg/supd/internal/notification"
	"github.com/supdorg/supd/internal/nsenter"
	"github.com/supdorg/supd/internal/watch"
)

// --- ServiceOperator 适配器 ---

type CoreServiceOperator struct {
	ProcessMgr    *core.ProcessManager
	StateMachines map[string]*core.StateMachine
	Discovery     *watch.DiscoveryResult
	Config        *config.Config
	BaseDir       string
	LogDir        string
	// REQ-D-004: service_lifecycle 触发器（由 run.go 注入）
	ServiceLifecycleTrigger *extension.ServiceLifecycleTrigger
	// 服务历史记录
	HistoryStore *ServiceHistoryStore
	// 服务日志器（API启动的服务进程日志捕获）
	loggers   map[string]*logging.ServiceLogger
	loggersMu sync.Mutex
	// notifySink 服务 stdout ::notify:: 接收点（API 启动的服务通知入落库路由）。
	notifySink notification.NotifySink
	// stateMachinesMu 保护 StateMachines/RestartEngines map 的并发访问；若注入 SharedMu 则优先使用共享锁（EX-2 修复）
	stateMachinesMu sync.RWMutex
	SharedMu        *sync.RWMutex
	// 事件发布器（发布 service_died/service_exited 等事件）
	EventPublisher core.EventPublisher
	// 重启引擎 map（与 CoreStateProvider 共享同一实例，由 smMu() 统一保护）
	RestartEngines map[string]*core.RestartEngine
	// 服务 supervisor 的 cancel context（用于停止退避等待中的服务）
	cancelFuncs             map[string]context.CancelFunc
	cancelTokens            map[string]uint64
	cancelSeq               atomic.Uint64
	cancelFuncsMu           sync.Mutex
	LifecycleLocks          *core.LifecycleLocks
	DependencyCoordinator   *core.DependencyCoordinator
	OnAfterServiceStop      func(serviceName string)
	OnServiceCrashRestart   func(serviceName string)
	OnUpdateExternalLoggers func(*watch.DiscoveryResult) // NEW-02：同步更新 Bootstrap 启动的 autostart 服务日志器
	ReloadManager           *watch.ReloadManager
	// M-d / 五轮 #3 可选依赖：供 DeleteServiceDirPreservingData 校验服务级扩展活跃态（不改 SetProviders 签名）
	ConcurrencyMgr *extension.ConcurrencyManager
	TaskProvider   TaskProvider
	// G-01-EX-01 / M3：共享服务日志中心与运行态中心（nil 时回退兼容独立单测）
	LogHub  *logging.ServiceLogHub
	Runtime *core.ServiceRuntime

	// ForceStopService 按 *core.Process 实例去重 Wait() 与超时异步回收协程，
	// 防止对永久 D 状态进程重复调用 force-stop 导致 2*N 协程泄漏。
	forceStopWaiters  sync.Map // map[*core.Process]struct{}
	forceStopWatchers sync.Map // map[*core.Process]struct{}
}

func (o *CoreServiceOperator) registerCancelFunc(name string, cancel context.CancelFunc) uint64 {
	if o.Runtime != nil {
		return o.Runtime.RegisterCancelFunc(name, cancel)
	}
	if cancel == nil {
		o.cancelFuncsMu.Lock()
		delete(o.cancelFuncs, name)
		delete(o.cancelTokens, name)
		o.cancelFuncsMu.Unlock()
		return 0
	}
	token := o.cancelSeq.Add(1)
	o.cancelFuncsMu.Lock()
	if o.cancelFuncs == nil {
		o.cancelFuncs = make(map[string]context.CancelFunc)
	}
	if o.cancelTokens == nil {
		o.cancelTokens = make(map[string]uint64)
	}
	o.cancelFuncs[name] = cancel
	o.cancelTokens[name] = token
	o.cancelFuncsMu.Unlock()
	return token
}

func (o *CoreServiceOperator) cancelAndDelete(name string) {
	if o.Runtime != nil {
		o.Runtime.CancelAndDelete(name)
		return
	}
	o.cancelFuncsMu.Lock()
	cancel := o.cancelFuncs[name]
	delete(o.cancelFuncs, name)
	delete(o.cancelTokens, name)
	o.cancelFuncsMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (o *CoreServiceOperator) deleteCancelFuncIfMatch(name string, token uint64) bool {
	if o.Runtime != nil {
		return o.Runtime.DeleteCancelFuncIfMatch(name, token)
	}
	if token == 0 {
		return false
	}
	o.cancelFuncsMu.Lock()
	curToken, ok := o.cancelTokens[name]
	if !ok || curToken != token {
		o.cancelFuncsMu.Unlock()
		return false
	}
	delete(o.cancelFuncs, name)
	delete(o.cancelTokens, name)
	o.cancelFuncsMu.Unlock()
	return true
}

// LockService 实现包内可选接口 serviceLifecycleLocker，供 file_handler 受管实体门禁复用。
func (o *CoreServiceOperator) LockService(name string) func() {
	if o == nil || o.LifecycleLocks == nil {
		return func() {}
	}
	return o.LifecycleLocks.Lock(name)
}

// HasRunningServiceExtensions 检查指定服务下是否有活跃（running/pending）的服务级扩展。
func (o *CoreServiceOperator) HasRunningServiceExtensions(name string) bool {
	if o == nil {
		return false
	}
	if o.ConcurrencyMgr != nil && o.ConcurrencyMgr.HasRunningExtensionForService(name) {
		return true
	}
	if o.TaskProvider != nil {
		runs := o.TaskProvider.ListRuns(extension.RunFilter{ServiceName: name})
		for _, run := range runs {
			if run != nil && (run.State == extension.TaskRunning || run.State == extension.TaskPending) {
				return true
			}
		}
	}
	return false
}

// DeleteServiceDirPreservingData 持 LifecycleLocks 复核服务与服务级扩展运行态后删除服务目录并保留 data/（D-04-01 / N5）。
func (o *CoreServiceOperator) DeleteServiceDirPreservingData(name string) error {
	if !isValidServiceName(name) {
		return errors.NewServiceError(errors.ErrInvalidRequest, fmt.Sprintf("invalid service name: %s", name))
	}
	unlock := o.LockService(name)
	defer unlock()

	// 1. 复核服务运行状态（已停 / 损坏 service.yaml / 无 service.yaml 孤立目录均允许删除）
	var sm *core.StateMachine
	o.smMu().RLock()
	if o.StateMachines != nil {
		sm = o.StateMachines[name]
	}
	o.smMu().RUnlock()
	if sm != nil {
		st := sm.Current()
		if st == core.StateStarting || st == core.StateUp || st == core.StateReady || st == core.StateStopping {
			return errors.NewServiceError(errors.ErrServiceRunning, fmt.Sprintf("service %s is running (status: %s), stop it first", name, st))
		}
	}

	// 2. 复核该服务下是否有 running/pending 的服务级扩展（五轮 #2：严格过滤终态，防 7 天历史误判 409）
	if o.ConcurrencyMgr != nil && o.ConcurrencyMgr.HasRunningExtensionForService(name) {
		return errors.NewServiceError(errors.ErrServiceRunning, fmt.Sprintf("service %s has running extensions, stop them first", name))
	}
	if o.TaskProvider != nil {
		runs := o.TaskProvider.ListRuns(extension.RunFilter{ServiceName: name})
		for _, run := range runs {
			if run != nil && (run.State == extension.TaskRunning || run.State == extension.TaskPending) {
				return errors.NewServiceError(errors.ErrServiceRunning, fmt.Sprintf("service %s has running extension %s, stop it first", name, run.ExtensionName))
			}
		}
	}

	baseDir := o.BaseDir
	if baseDir == "" {
		baseDir = "/etc/supd"
	}
	svcDir := filepath.Join(baseDir, "services", name)
	entries, rerr := os.ReadDir(svcDir)
	if rerr != nil {
		if os.IsNotExist(rerr) {
			return nil
		}
		return fmt.Errorf("failed to read service directory: %w", rerr)
	}
	hasData := false
	for _, entry := range entries {
		if entry.Name() == "data" && entry.IsDir() {
			hasData = true
			continue
		}
		if err := os.RemoveAll(filepath.Join(svcDir, entry.Name())); err != nil {
			return fmt.Errorf("failed to remove service entry %s: %w", entry.Name(), err)
		}
	}
	if !hasData {
		if err := os.RemoveAll(svcDir); err != nil {
			return fmt.Errorf("failed to remove service directory: %w", err)
		}
	}
	return nil
}

// SetNotifySink 注入服务 stdout ::notify:: 接收点。在服务启动/重启创建
// 日志器时应用到每个服务日志器；nil 时服务通知不落库。
func (o *CoreServiceOperator) SetNotifySink(sink notification.NotifySink) {
	o.notifySink = sink
}

func (o *CoreServiceOperator) smMu() *sync.RWMutex {
	if o.SharedMu != nil {
		return o.SharedMu
	}
	return &o.stateMachinesMu
}

// SetCancelFuncs 设置从 Bootstrap 传递的 cancel context map
// 用于 bootstrap 启动的服务，在 API 层需要能停止退避等待中的服务
func (o *CoreServiceOperator) SetCancelFuncs(cancelFuncs map[string]context.CancelFunc) {
	for k, v := range cancelFuncs {
		_ = o.registerCancelFunc(k, v)
	}
}

// CanAutoRecover 判断服务是否可被依赖恢复协调器自动拉起。
// 条件：autostart 启用 + 当前处于 pending + 所有依赖均已进入可依赖终态
// （有 readiness 的依赖须 ready，无 readiness 的依赖须 up）。
// 作为 DependencyCoordinator 的 canStart 回调使用。
func (o *CoreServiceOperator) CanAutoRecover(name string) bool {
	o.smMu().RLock()
	defer o.smMu().RUnlock()
	svc, ok := o.Discovery.Services[name]
	if !ok || svc.Config == nil || !isServiceAutostart(svc.Config) {
		return false
	}
	sm, ok := o.StateMachines[name]
	if !ok || sm.Current() != core.StatePending {
		return false
	}
	for _, dep := range svc.Config.DependsOn {
		depEntry, exists := o.Discovery.Services[dep]
		depSM, hasSM := o.StateMachines[dep]
		if !exists || !hasSM || depEntry.Config == nil {
			return false
		}
		state := depSM.Current()
		if depEntry.Config.Readiness != nil {
			if state != core.StateReady {
				return false
			}
		} else if state != core.StateUp {
			return false
		}
	}
	return true
}

// isServiceAutostart 判断服务是否启用自动启动（nil 视为 true，与规格默认值一致）。
func isServiceAutostart(svc *config.ServiceConfig) bool {
	return svc.Autostart == nil || *svc.Autostart
}

// SetDiscovery 热重载时更新 Discovery 引用
// N-04-001 修复：providers 持有 Discovery 指针值拷贝，reload 后需要显式更新
func (o *CoreServiceOperator) SetDiscovery(d *watch.DiscoveryResult) {
	if o == nil || d == nil {
		return
	}
	o.smMu().Lock()
	defer o.smMu().Unlock()
	o.Discovery = d
}

// UpdateRestartEngines 热重载"立即生效"：用最新全局/服务配置原地更新所有 RestartEngine。
// 规格 §2.4.3: service.yaml:restart 与 config.yaml:defaults.restart 变更均"立即生效"。
// 保留各 engine 的 retries/lastStartTime 运行时状态，仅更新 policy/backoff/maxRetries 等配置字段。
// 例如服务在无限重试（max_retries=0）时，用户改为 max_retries=5 后下次 MaxRetriesReached 即为 true。
func (o *CoreServiceOperator) UpdateRestartEngines(cfg *config.Config, discovery *watch.DiscoveryResult) {
	if o == nil || cfg == nil || discovery == nil {
		return
	}
	o.smMu().Lock()
	defer o.smMu().Unlock()
	for name, engine := range o.RestartEngines {
		svcEntry, ok := discovery.Services[name]
		if !ok || svcEntry == nil || svcEntry.Config == nil {
			continue // 服务已删除或配置损坏，跳过（绝不降级运行中策略，R-01-01）
		}
		// 用最新配置构建临时 engine，再原地将配置同步到现有 engine
		freshEngine := core.BuildRestartEngine(cfg, svcEntry.Config)
		engine.SyncConfigFrom(freshEngine)
	}
}

// SetConfig 热重载时并发安全更新全局配置引用（D-EX-001 / B-06-002 修复）。
func (o *CoreServiceOperator) SetConfig(cfg *config.Config) {
	if o == nil || cfg == nil {
		return
	}
	o.smMu().Lock()
	o.Config = cfg
	o.smMu().Unlock()
}

// GetDiscovery 并发安全地读取当前 Discovery 快照（R-2 修复）。
func (o *CoreServiceOperator) GetDiscovery() *watch.DiscoveryResult {
	_, d := o.snapshotConfigAndDiscovery()
	return d
}

func (o *CoreServiceOperator) snapshotConfigAndDiscovery() (*config.Config, *watch.DiscoveryResult) {
	o.smMu().RLock()
	defer o.smMu().RUnlock()
	return o.Config, o.Discovery
}

// StartService 启动服务。先非阻塞检查当前状态与 TryLock 生命周期锁，
// 与关机路径、自动重启路径互斥，避免并发 start 在 stopping 期间长时间阻塞后误启动（C-02-01）。
func (o *CoreServiceOperator) StartService(name string) error {
	o.smMu().RLock()
	sm := o.StateMachines[name]
	o.smMu().RUnlock()
	if sm != nil {
		if st := sm.Current(); st == core.StateUp || st == core.StateReady || st == core.StateStarting {
			return fmt.Errorf("service %s: %w (state: %s)", name, core.ErrServiceAlreadyRunning, st)
		} else if st == core.StateStopping {
			return errors.NewServiceError(errors.ErrServiceBusy, fmt.Sprintf("service %s is stopping, please wait", name))
		}
	}
	unlock, ok := o.LifecycleLocks.TryLock(name)
	if !ok {
		if sm != nil {
			if st := sm.Current(); st == core.StateUp || st == core.StateReady || st == core.StateStarting {
				return fmt.Errorf("service %s: %w (state: %s)", name, core.ErrServiceAlreadyRunning, st)
			}
		}
		return errors.NewServiceError(errors.ErrServiceBusy, fmt.Sprintf("service %s is busy, please wait", name))
	}
	defer unlock()
	return o.startServiceLocked(name)
}

// startServiceLocked 已持有生命周期锁的内部启动实现。
// RestartService 在同一把锁内依次调用 stopServiceLocked + startServiceLocked，避免重入死锁。
func (o *CoreServiceOperator) startServiceLocked(name string) error {
	o.smMu().RLock()
	disc := o.Discovery
	cfg := o.Config
	svcEntry, ok := disc.Services[name]
	if !ok {
		o.smMu().RUnlock()
		return fmt.Errorf("service %s not found", name)
	}
	if svcEntry == nil || svcEntry.Config == nil {
		o.smMu().RUnlock()
		msg := fmt.Sprintf("service %s configuration is invalid", name)
		if svcEntry != nil && svcEntry.ParseError != "" {
			parseErr := config.SanitizeBaseDir(o.BaseDir, svcEntry.ParseError)
			msg = fmt.Sprintf("service %s configuration is invalid: %s", name, parseErr)
		}
		return errors.NewServiceError(errors.ErrServiceConfigInvalid, msg)
	}
	// A-06-02: 从同一份 Discovery 快照捕获代次戳，杜绝启动窗口内并发热重载的新待生效变更被误清
	snapshotPendingSeq := disc.PendingSeq(name)

	sm, ok := o.StateMachines[name]
	o.smMu().RUnlock()
	if !ok {
		return fmt.Errorf("state machine for %s not found", name)
	}

	// 防止重复启动：服务已在运行（up/ready/starting）或正在停止（stopping）时直接返回错误。
	// 放行 stopping 会与 stopServiceLocked/ForceStopService 的退出路径竞争：进程被 fork 并覆盖
	// ProcessMgr.Register，造成状态机与真实进程分裂（旧进程变孤儿、新进程无人监管）。
	if st := sm.Current(); st == core.StateUp || st == core.StateReady || st == core.StateStarting {
		return fmt.Errorf("service %s: %w (state: %s)", name, core.ErrServiceAlreadyRunning, st)
	} else if st == core.StateStopping {
		return errors.NewServiceError(errors.ErrServiceBusy, fmt.Sprintf("service %s is stopping, please wait", name))
	}

	svcConfig := svcEntry.Config

	// REQ-D-004: service_lifecycle:pre_start — 服务启动前触发
	if o.ServiceLifecycleTrigger != nil {
		o.ServiceLifecycleTrigger.OnPreStart(context.Background(), name)
	}

	// 状态转移:
	// - pending → starting: 通过 depends_ready（简化原则：依赖管理只做提示，手动启动时直接触发）
	// - down/failed → starting: 通过 manual_start
	// 转移失败（状态机已被并发改变或已 Close）时必须立即返回，绝不能在状态机未进入 starting
	// 的情况下 fork 进程——否则进程真实运行而状态机停在旧状态，后续 start/stop 全部错乱。
	currentState := sm.Current()
	var startEvent core.StateEvent
	if currentState == core.StatePending {
		startEvent = core.EventDependsReady
	} else {
		startEvent = core.EventManualStart
	}
	if _, ok := sm.Transition(startEvent); !ok {
		return errors.NewServiceError(errors.ErrServiceBusy, fmt.Sprintf("service %s start rejected: illegal transition from state %s (event %s)", name, currentState, startEvent))
	}

	// fd_notify readiness 需在 StartProcess 前创建 checker，
	// 以便通过 cmd.ExtraFiles 将管道写端传递给子进程（fd=3）
	var preChecker core.ReadinessChecker
	var extraFiles []*os.File
	if svcConfig.Readiness != nil && svcConfig.Readiness.Type == "fd_notify" {
		nc, cerr := core.NewNotifyChecker(svcConfig.Readiness)
		if cerr != nil {
			sm.Transition(core.EventMaxRetries)
			o.writeServiceLog(name, "error", fmt.Sprintf("fd_notify checker create failed: %s", cerr))
			return fmt.Errorf("readiness fd_notify for %s: %w", name, cerr)
		}
		preChecker = nc
		extraFiles = []*os.File{nc.WriterFd()}
	}

	// 统一经由 core.LaunchServiceProcess 启动（支持原生 / 仅虚拟路径 / 虚拟系统 / 叠加模式）
	var cfgRuntimes map[string]string
	var cfgEnvFiles []string
	if cfg != nil {
		cfgRuntimes = cfg.Runtimes
		cfgEnvFiles = cfg.EnvFiles
	}
	registry := config.BuildRegistryAt(o.BaseDir, cfgRuntimes, disc.Runtimes)
	launchRes, err := core.LaunchServiceProcess(core.ServiceLaunchOptions{
		BaseDir:         o.BaseDir,
		ServiceEntry:    svcEntry,
		EnvFiles:        cfgEnvFiles,
		RuntimeRegistry: registry,
		Systems:         disc.SystemsSnapshot(),
		ExtraFiles:      extraFiles,
	})
	if err != nil {
		if preChecker != nil {
			preChecker.Close()
		}
		sm.Transition(core.EventMaxRetries)
		// 启动失败原因写入服务日志，用户可通过日志页面查看
		// N-04-USER-CRED: ServiceError 会被 fmt.Errorf %w 包裹，service_ops.go 通过 errors.As 识别并映射 HTTP 422
		slog.Error("failed to start service",
			"service", name,
			"user", svcConfig.User,
			"system", svcConfig.System,
			"config_path", svcEntry.ConfigPath,
			"error", err)
		o.writeServiceLog(name, "error", fmt.Sprintf("start failed: %s", err))
		return fmt.Errorf("start process: %w", err)
	}
	proc := launchRes.Process
	workdir := launchRes.Workdir
	env := launchRes.Env
	serviceRoot := launchRes.ServiceRoot

	// fd_notify: StartProcess 成功后关闭 supd 侧的管道写端
	// 子进程关闭写端后，supd 读端能收到 EOF
	// C-01-001 修复：CloseWriter 错误记录日志，便于诊断管道异常
	if nc, ok := preChecker.(*core.NotifyChecker); ok {
		if err := nc.CloseWriter(); err != nil {
			slog.Warn("close notify pipe writer failed", "service", name, "error", err)
		}
	}

	// 先注册新进程再触发 starting → up，确保 service_state 事件携带准确 PID
	o.ProcessMgr.Register(name, proc)

	// 状态转移: starting → up
	// 转移失败说明状态机已被并发改变（如已被 stop/force-stop 打断或已 Close）。
	// 此时必须按 doRestartProcess 相同路径回滚：注销刚注册的进程、关闭 checker、
	// 杀掉进程组、排空管道并异步回收，否则留下无人监管的孤儿进程与 managedPID 残留。
	if _, ok := sm.Transition(core.EventProcessStarted); !ok {
		slog.Warn("service state transition rejected after start, killing process",
			"service", name, "state", sm.Current())
		o.ProcessMgr.UnregisterIfMatch(name, proc)
		if preChecker != nil {
			preChecker.Close()
		}
		if kerr := proc.KillProcessGroup(); kerr != nil {
			slog.Warn("KillProcessGroup failed after rejected start transition", "service", name, "error", kerr)
		}
		core.DrainProcessPipes(proc)
		go func() { _, _, _ = proc.Wait() }()
		o.writeServiceLog(name, "error", "start aborted: state transition rejected")
		return fmt.Errorf("service %s start aborted: state transition rejected (state: %s)", name, sm.Current())
	}

	// REQ-F-010: 创建并启动服务日志器，捕获进程 stdout/stderr
	// K-01-3 / K-04-2 修复：始终尽量挂载可热切换的 ServiceLogger，logging.enabled: false 时仅排水解析 notify 不落盘
	logEnabled := svcConfig.Logging == nil || svcConfig.Logging.Enabled == nil || *svcConfig.Logging.Enabled
	logBaseDir := filepath.Join(o.LogDir, "services")
	maxSizeMB, maxFiles := 0, 0
	if lcfg := svcConfig.Logging; lcfg != nil {
		maxSizeMB, maxFiles = lcfg.MaxSizeMB, lcfg.MaxFiles
	}
	var svcLogger *logging.ServiceLogger
	var loggerErr error
	if o.LogHub != nil {
		svcLogger, loggerErr = logging.NewServiceLoggerWithHub(o.LogHub, name, maxSizeMB, maxFiles, logEnabled)
	} else {
		svcLogger, loggerErr = logging.NewServiceLoggerWithEnabled(name, logBaseDir, maxSizeMB, maxFiles, logEnabled)
	}
	if loggerErr != nil {
		slog.Error("create service logger failed", "service", name, "error", loggerErr)
		core.DrainProcessPipes(proc)
	} else {
		svcLogger.SetNotifySink(o.notifySink)
		svcLogger.Start(proc.StdoutPipe(), proc.StderrPipe())
		if o.Runtime != nil {
			o.Runtime.SetLogger(name, svcLogger)
		} else {
			o.loggersMu.Lock()
			// 锁内摘出旧 logger，锁外 Close 防止锁内 I/O 阻塞并记录错误（C-01-01 / M3）
			var old *logging.ServiceLogger
			if prev, ok := o.loggers[name]; ok {
				old = prev
			}
			if o.loggers == nil {
				o.loggers = make(map[string]*logging.ServiceLogger)
			}
			o.loggers[name] = svcLogger
			o.loggersMu.Unlock()
			if old != nil {
				if cerr := old.Close(); cerr != nil {
					slog.Warn("close replaced service logger failed", "service", name, "error", cerr)
				}
			}
		}
	}

	engine := core.BuildRestartEngine(cfg, svcConfig)
	if svcConfig.Readiness == nil {
		engine.RecordStart()
	}
	o.smMu().Lock()
	if o.RestartEngines == nil {
		o.RestartEngines = make(map[string]*core.RestartEngine)
	}
	o.RestartEngines[name] = engine
	o.smMu().Unlock()

	// A-EX-001 修复：提前创建并注册 svcCtx，确保 readiness 检查与 supervisor 共享取消上下文，停止服务时可及时中止就绪探测
	svcCtx, svcCancel := context.WithCancel(context.Background())
	cancelToken := o.registerCancelFunc(name, svcCancel)

	// REQ-F-009: readiness 检查（异步执行，不阻塞 API 响应）
	if svcConfig.Readiness != nil {
		if preChecker != nil {
			// fd_notify: 使用在 StartProcess 前创建的 checker
			go o.runReadinessCheck(svcCtx, name, svcConfig.Readiness, sm, proc, engine, preChecker)
		} else {
			checker, cerr := core.NewReadinessCheckerWithIsolation(svcConfig.Readiness, workdir, env, serviceRoot, launchRes.Isolation)
			if cerr != nil {
				slog.Error("create readiness checker failed", "service", name, "error", cerr)
				// C-04-2 修复：readiness 创建失败时取消 svcCancel、杀进程组、注销、关日志并提前返回，不启动 supervisor
				o.deleteCancelFuncIfMatch(name, cancelToken)
				svcCancel()
				sm.Transition(core.EventReadinessTimeout)
				if kerr := proc.KillProcessGroup(); kerr != nil && !stderrors.Is(kerr, syscall.ESRCH) {
					slog.Warn("KillProcessGroup failed after readiness checker creation error", "service", name, "error", kerr)
				}
				// A-13-1 / X-2 修复：启动幂等 Wait() 实际回收僵尸并关闭 proc.Done()，再做有界等待后注销受管 PID 与 ProcessMgr
				reapProcessBounded(proc, 3*time.Second)
				core.UnregisterManagedPID(proc.PID())
				o.ProcessMgr.UnregisterIfMatch(name, proc)
				o.closeLogger(name)
				return fmt.Errorf("readiness checker for %s: %w", name, cerr)
			} else {
				go o.runReadinessCheck(svcCtx, name, svcConfig.Readiness, sm, proc, engine, checker)
			}
		}
	}

	// A-06-02: 仅清除 <= 本次启动所消费 Discovery 快照代次的待生效变更，保留启动期间并发到达的新变更
	if o.ReloadManager != nil {
		o.ReloadManager.ClearPendingChangesIfOlderThan(name, snapshotPendingSeq)
	}

	// 记录服务启动历史
	if o.HistoryStore != nil {
		o.HistoryStore.RecordStart(name, proc.PID())
	}

	if svcConfig.Readiness == nil && o.DependencyCoordinator != nil {
		o.DependencyCoordinator.OnServiceDependable(context.Background(), name)
	}

	// API 启动的服务同样启动 supervisor，监控退出并应用重启策略。
	go o.superviseService(svcCtx, cancelToken, name, svcEntry, sm, proc, engine)

	return nil
}

// cleanupFailedReadiness 两段式统一清理 API 路径下 readiness 超时/创建失败/隔离构建失败的进程与资源（B-01-01）。
// Phase A 短持 LifecycleLocks[name]（零 Wait / 零 logger.Close）：归属门控 UnregisterIfMatch → 取消 ctx → 摘除 logger → 转 failed → 非阻塞 SIGKILL → 解锁；
// Phase B 锁外仅操作局部变量 proc 与 detachedLoggers：有界 Wait 回收僵尸并去重关闭旧日志器。
func (o *CoreServiceOperator) cleanupFailedReadiness(name string, sm *core.StateMachine, proc *core.Process, reason string) {
	if proc == nil {
		return
	}

	// Phase A：短锁解绑 + 状态转移 + 非阻塞强杀
	unlock := o.LockService(name)
	if o.ProcessMgr != nil {
		if !o.ProcessMgr.UnregisterIfMatch(name, proc) {
			unlock()
			return
		}
	}
	o.cancelAndDelete(name)
	closeDetached := o.detachLoggers(name)
	if sm != nil {
		sm.Transition(core.EventReadinessTimeout)
	}
	if kerr := proc.KillProcessGroup(); kerr != nil && !stderrors.Is(kerr, syscall.ESRCH) {
		slog.Warn("KillProcessGroup failed", "reason", reason, "service", name, "error", kerr)
	}
	unlock()

	// Phase B：锁外有界回收进程并去重关闭摘除的旧日志器
	reapProcessBounded(proc, 3*time.Second)
	core.UnregisterManagedPID(proc.PID())
	closeDetached()
}

// runReadinessCheck 异步执行就绪检查，通过则转 ready，超时则转 failed
func (o *CoreServiceOperator) runReadinessCheck(ctx context.Context, name string, readinessCfg *config.ReadinessConfig, sm *core.StateMachine, proc *core.Process, engine *core.RestartEngine, checker core.ReadinessChecker) {
	defer checker.Close()

	interval := time.Duration(readinessCfg.IntervalSeconds) * time.Second
	if interval <= 0 {
		interval = time.Second
	}
	timeout := time.Duration(readinessCfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var procDone <-chan struct{}
	if proc != nil {
		procDone = proc.Done()
	}

	for {
		if err := checker.Check(checkCtx); err == nil {
			// A-01-1 / B-01-01: 短锁内校验进程归属并原子转移至 ready，解锁后再触发下游依赖与 post_ready。
			core.CompleteReadinessGuarded(
				func() func() { return o.LockService(name) },
				func() bool {
					if ctx.Err() != nil {
						return false
					}
					if procDone != nil {
						select {
						case <-procDone:
							return false
						default:
						}
					}
					if o.ProcessMgr != nil {
						cur, ok := o.ProcessMgr.Get(name)
						if !ok || cur != proc {
							return false
						}
					}
					return true
				},
				sm,
				engine,
				func() {
					if o.DependencyCoordinator != nil {
						o.DependencyCoordinator.OnServiceDependable(ctx, name)
					}
				},
				func() {
					if o.ServiceLifecycleTrigger != nil {
						pid := 0
						if proc != nil {
							pid = proc.PID()
						}
						o.ServiceLifecycleTrigger.OnPostReady(context.Background(), name, pid)
					}
				},
			)
			return
		}
		select {
		case <-ticker.C:
			continue
		case <-procDone:
			slog.Warn("process exited during readiness check", "service", name)
			return
		case <-checkCtx.Done():
			if ctx.Err() != nil {
				return
			}
			if procDone != nil {
				select {
				case <-procDone:
					slog.Warn("process exited during readiness check", "service", name)
					return
				default:
				}
			}
			// REQ-F-004 / B-01-01: 两段式归属校验清理，防止误删并发新启动进程与日志器
			slog.Error("readiness check timeout", "service", name)
			o.cleanupFailedReadiness(name, sm, proc, "readiness timeout")
			return
		case <-ctx.Done():
			return
		}
	}
}

// superviseService 监督 API 启动的服务进程，处理退出后的自动重启
// M-04-001/TD-003 修复：抽取共享 RunSupervisor，此处为薄包装
func (o *CoreServiceOperator) superviseService(ctx context.Context, cancelToken uint64, name string, svcEntry *watch.ServiceEntry, sm *core.StateMachine, proc *core.Process, engine *core.RestartEngine) {
	// A-02-001 / B-01-01 修复：按单调 cancelToken 归属删除，杜绝自动重启或跨代重启动后旧 defer 误删新世代 cancelFunc
	defer o.deleteCancelFuncIfMatch(name, cancelToken)

	// B-06-002 修复：入口处持读锁快照 Config 与 Discovery，避免与热重载并发读写竞态
	cfgSnap, discSnap := o.snapshotConfigAndDiscovery()
	var cfgRuntimes map[string]string
	var cfgEnvFiles []string
	if cfgSnap != nil {
		cfgRuntimes = cfgSnap.Runtimes
		cfgEnvFiles = cfgSnap.EnvFiles
	}
	var discRuntimes map[string]string
	var discSystems map[string]*watch.SystemEntry
	if discSnap != nil {
		discRuntimes = discSnap.Runtimes
		discSystems = discSnap.SystemsSnapshot()
	}
	registry := config.BuildRegistryAt(o.BaseDir, cfgRuntimes, discRuntimes)

	callbacks := core.SupervisorCallbacks{
		AcquireLifecycleLock: o.LifecycleLocks.Lock,
		WriteServiceLog:      o.writeServiceLog,
		PublishEvent:         o.EventPublisher,
		OnFailure: func(_ context.Context, n string, exitCode, signal, restartCount, pid int) {
			if o.ServiceLifecycleTrigger != nil {
				// 统一使用 context.Background()，避免 StopService cancel 截断在途 on_failure 扩展
				o.ServiceLifecycleTrigger.OnFailure(context.Background(), n, exitCode, signal, restartCount, pid)
			}
		},
		RuntimeRegistry: registry,
		GetLaunchContext: func() ([]string, *config.RuntimeRegistry, map[string]*watch.SystemEntry) {
			latestCfg, latestDisc := o.snapshotConfigAndDiscovery()
			var ef []string
			var cfgRT map[string]string
			if latestCfg != nil {
				ef = latestCfg.EnvFiles
				cfgRT = latestCfg.Runtimes
			}
			var discRT map[string]string
			var sys map[string]*watch.SystemEntry
			if latestDisc != nil {
				discRT = latestDisc.Runtimes
				sys = latestDisc.SystemsSnapshot()
			}
			return ef, config.BuildRegistryAt(o.BaseDir, cfgRT, discRT), sys
		},
		GetServiceEntry: func(n string) *watch.ServiceEntry {
			_, latestDisc := o.snapshotConfigAndDiscovery()
			if latestDisc != nil {
				return latestDisc.Services[n]
			}
			return nil
		},
		BuildEnv: func(n string) []string {
			latestCfg, _ := o.snapshotConfigAndDiscovery()
			var envFiles []string
			if latestCfg != nil {
				envFiles = latestCfg.EnvFiles
			}
			return core.BuildServiceProcessEnv(o.BaseDir, n, envFiles)
		},
		RegisterProcess: func(n string, p *core.Process) {
			o.ProcessMgr.Register(n, p)
		},
		GetProcess: func(n string) (*core.Process, bool) {
			if o.ProcessMgr == nil {
				return nil, false
			}
			return o.ProcessMgr.Get(n)
		},
		UnregisterProcess: func(n string, p *core.Process) bool {
			return o.ProcessMgr != nil && o.ProcessMgr.UnregisterIfMatch(n, p)
		},
		DetachLogger:  o.detachLoggers,
		CloseLogger:   o.closeLogger,
		RebuildLogger: o.rebuildLogger,
		RecordRestartHistory: func(n string, pid int) {
			if o.HistoryStore != nil {
				o.HistoryStore.RecordStart(n, pid)
			}
		},
		RecordDeathHistory: func(n string, pid int, exitCode int, duration int64) {
			if o.HistoryStore != nil {
				o.HistoryStore.RecordDeath(n, pid, exitCode, duration)
			}
		},
		SpawnNextSupervisor: func(n string, entry *watch.ServiceEntry, s *core.StateMachine,
			p *core.Process, e *core.RestartEngine) context.Context {
			newCtx, newCancel := context.WithCancel(context.Background())
			newToken := o.registerCancelFunc(n, newCancel)
			go o.superviseService(newCtx, newToken, n, entry, s, p, e)
			// 返回 newCtx：service_operator 的 readiness 受 StopService cancelFuncs 控制（与原行为一致）
			return newCtx
		},
		OnDependable: func(depCtx context.Context, n string) {
			if o.DependencyCoordinator != nil {
				o.DependencyCoordinator.OnServiceDependable(depCtx, n)
			}
		},
		BaseDir:  o.BaseDir,
		EnvFiles: cfgEnvFiles,
		Systems:  discSystems,
		RunReadiness: func(rCtx context.Context, n string, entry *watch.ServiceEntry,
			s *core.StateMachine, p *core.Process, pre core.ReadinessChecker) error {
			// 异步模式：返回 nil（无同步 error，RunSupervisor 不处理 newProc.Done）
			if pre != nil {
				go o.runReadinessCheck(rCtx, n, entry.Config.Readiness, s, p, engine, pre)
			} else {
				curCfg, curDisc := o.snapshotConfigAndDiscovery()
				var curRuntimes map[string]string
				var curEnvFiles []string
				if curCfg != nil {
					curRuntimes = curCfg.Runtimes
					curEnvFiles = curCfg.EnvFiles
				}
				var curDiscRuntimes map[string]string
				var curSystems map[string]*watch.SystemEntry
				if curDisc != nil {
					curDiscRuntimes = curDisc.Runtimes
					curSystems = curDisc.SystemsSnapshot()
				}
				workdir := core.ResolveWorkdir(entry.Config, entry)
				var env []string
				var isolation *nsenter.IsolationSpec
				if entry.Config.System != "" || len(entry.Config.Mounts) > 0 {
					reg := config.BuildRegistryAt(o.BaseDir, curRuntimes, curDiscRuntimes)
					spec, isoEnv, err := core.BuildServiceIsolationSpec(core.ServiceLaunchOptions{
						BaseDir:         o.BaseDir,
						ServiceEntry:    entry,
						EnvFiles:        curEnvFiles,
						RuntimeRegistry: reg,
						Systems:         curSystems,
					})
					if err != nil {
						// H-06-001 / B-01-01 修复：严禁吞错降级宿主机执行 script readiness（fail-closed），经由归属门控两段式清理
						slog.Error("build service isolation spec failed on restart readiness, aborting", "service", n, "error", err)
						o.cleanupFailedReadiness(n, s, p, "isolation spec error on restart readiness")
						return fmt.Errorf("build isolation spec for %s: %w", n, err)
					}
					isolation = spec
					env = isoEnv
				}
				if env == nil {
					env = core.BuildServiceProcessEnv(o.BaseDir, n, curEnvFiles)
				}
				checker, cerr := core.NewReadinessCheckerWithIsolation(entry.Config.Readiness, workdir, env, filepath.Dir(entry.ConfigPath), isolation)
				if cerr != nil {
					slog.Error("create readiness checker failed on restart", "service", n, "error", cerr)
					// C-04-2 / B-01-01 修复：重启路径同样经由归属门控两段式清理
					o.cleanupFailedReadiness(n, s, p, "readiness checker creation error on restart")
					return cerr
				} else {
					go o.runReadinessCheck(rCtx, n, entry.Config.Readiness, s, p, engine, checker)
				}
			}
			return nil
		},
		OnCrashRestart: o.OnServiceCrashRestart,
		Source:         "api",
	}

	core.RunSupervisor(ctx, name, svcEntry, sm, proc, engine, callbacks)
}

// reapProcessBounded 触发幂等 Wait() 回收已终止进程并关闭 Done()，避免无人 Wait 导致 Done() 永不关闭及僵尸泄漏（A-13-1 / X-2）。
func reapProcessBounded(p *core.Process, timeout time.Duration) {
	if p == nil {
		return
	}
	go func() {
		_, _, _ = p.Wait()
	}()
	select {
	case <-p.Done():
	case <-time.After(timeout):
	}
}

// UpdateServiceLoggers 热重载时原地更新运行中服务的日志开关与轮转参数（K-04-2，零中断不关闭管道）。
func (o *CoreServiceOperator) UpdateServiceLoggers(discovery *watch.DiscoveryResult) {
	if o == nil || discovery == nil {
		return
	}
	if o.Runtime != nil {
		o.Runtime.UpdateServiceLoggers(discovery)
	}
	o.loggersMu.Lock()
	loggers := make(map[string]*logging.ServiceLogger, len(o.loggers))
	for name, l := range o.loggers {
		loggers[name] = l
	}
	o.loggersMu.Unlock()

	for name, logger := range loggers {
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
	if o.OnUpdateExternalLoggers != nil {
		o.OnUpdateExternalLoggers(discovery)
	}
}

// rebuildLogger 关闭旧日志器，创建并启动新日志器
// M-04-001 / B-01-02 修复：优先从最新 Discovery 快照读取 logging.enabled 策略，
// 防止退避前旧 logger 已摘除关闭导致重启后静默回退为 enabled=true。
func (o *CoreServiceOperator) rebuildLogger(name string, newProc *core.Process, maxSizeMB, maxFiles int) {
	logBaseDir := filepath.Join(o.LogDir, "services")
	logEnabled := true
	hasConfigEnabled := false
	var discSnap *watch.DiscoveryResult
	if o.Runtime != nil {
		if snap := o.Runtime.Snapshot(); snap != nil && snap.Discovery != nil {
			discSnap = snap.Discovery
		}
	}
	if discSnap == nil {
		_, discSnap = o.snapshotConfigAndDiscovery()
	}
	if discSnap != nil {
		if svcEntry, ok := discSnap.Services[name]; ok && svcEntry != nil && svcEntry.Config != nil {
			hasConfigEnabled = true
			logEnabled = svcEntry.Config.Logging == nil || svcEntry.Config.Logging.Enabled == nil || *svcEntry.Config.Logging.Enabled
		}
	}
	if o.Runtime != nil {
		if !hasConfigEnabled {
			if rtLogger := o.Runtime.GetLogger(name); rtLogger != nil {
				logEnabled = rtLogger.IsEnabled()
			}
		}
		o.Runtime.CloseLogger(name)
	}
	o.loggersMu.Lock()
	oldLogger := o.loggers[name]
	if oldLogger != nil {
		if !hasConfigEnabled {
			logEnabled = oldLogger.IsEnabled()
		}
		delete(o.loggers, name)
	}
	o.loggersMu.Unlock()
	if oldLogger != nil {
		if closeErr := oldLogger.Close(); closeErr != nil {
			slog.Warn("close old service logger failed on restart",
				"service", name, "error", closeErr)
		}
	}
	var newLogger *logging.ServiceLogger
	var loggerErr error
	if o.LogHub != nil {
		newLogger, loggerErr = logging.NewServiceLoggerWithHub(o.LogHub, name, maxSizeMB, maxFiles, logEnabled)
	} else {
		newLogger, loggerErr = logging.NewServiceLoggerWithEnabled(name, logBaseDir, maxSizeMB, maxFiles, logEnabled)
	}
	if loggerErr != nil {
		slog.Error("create service logger failed on restart", "service", name, "error", loggerErr)
		core.DrainProcessPipes(newProc)
		return
	}
	newLogger.SetNotifySink(o.notifySink)
	newLogger.Start(newProc.StdoutPipe(), newProc.StderrPipe())
	if o.Runtime != nil {
		o.Runtime.SetLogger(name, newLogger)
		return
	}
	o.loggersMu.Lock()
	if o.loggers == nil {
		o.loggers = make(map[string]*logging.ServiceLogger)
	}
	o.loggers[name] = newLogger
	o.loggersMu.Unlock()
}

// StopService 停止服务。先获取生命周期锁再委托 stopServiceLocked。
func (o *CoreServiceOperator) StopService(name string) error {
	unlock := o.LifecycleLocks.Lock(name)
	defer unlock()
	return o.stopServiceLocked(name)
}

// stopWithoutAliveProcessLocked 在已持 LifecycleLocks[name] 且无活跃进程（退避期或进程刚退未注销窄窗口）时收口停服（B-01-02）：
// 清理可能残留的已退出进程/PID/日志器，取消 supervisor/退避 ctx，将所有非终态收敛至 down，
// 并在实际收口时触发 OnAfterServiceStop（绝不触发 pre_stop）。
func (o *CoreServiceOperator) stopWithoutAliveProcessLocked(name string) {
	if o.ProcessMgr != nil {
		if stale, exists := o.ProcessMgr.Get(name); exists && stale != nil {
			o.ProcessMgr.UnregisterIfMatch(name, stale)
			o.closeLogger(name)
		}
	}

	o.smMu().RLock()
	sm, hasSM := o.StateMachines[name]
	o.smMu().RUnlock()
	if (!hasSM || sm == nil) && o.Runtime != nil {
		sm, hasSM = o.Runtime.GetStateMachine(name)
	}
	if !hasSM || sm == nil {
		o.cancelAndDelete(name)
		return
	}

	// B32-AUD-01：先在持 LifecycleLocks[name] 内推进非终态 → StateStopping 再 cancelAndDelete，
	// 防止并发 doBackoff 抢先转至 StateDown 导致本方法误判未停机而漏触发 OnAfterServiceStop。
	stopped := false
	switch sm.Current() {
	case core.StateStarting:
		sm.Transition(core.EventStopRequested) // starting → stopping
		o.cancelAndDelete(name)
		sm.Transition(core.EventBackoffAbort) // stopping → down
		stopped = true
	case core.StateUp, core.StateReady:
		sm.Transition(core.EventStopRequested) // up/ready → stopping
		o.cancelAndDelete(name)
		sm.Transition(core.EventProcessExited) // stopping → down
		stopped = true
	case core.StateStopping:
		o.cancelAndDelete(name)
		sm.Transition(core.EventProcessExited) // stopping → down
		stopped = true
	default:
		o.cancelAndDelete(name)
	}
	if stopped && o.OnAfterServiceStop != nil {
		o.OnAfterServiceStop(name)
	}
}

// stopServiceLocked 已持有生命周期锁的内部停止实现，供 RestartService 复用。
func (o *CoreServiceOperator) stopServiceLocked(name string) error {
	proc, alive := o.ProcessMgr.GetAlive(name)
	if !alive {
		o.stopWithoutAliveProcessLocked(name)
		return nil
	}

	// 取消 superviseService 的 context，避免 OLD goroutine 在 RestartService 时
	// 与新启动的 supervisor 竞争（旧 goroutine 检测到 proc.Wait() 返回后可能误触发重启）
	o.cancelAndDelete(name)

	o.smMu().RLock()
	sm, hasSM := o.StateMachines[name]

	stopCfg := core.DefaultStopConfig()
	if svcEntry, ok := o.Discovery.Services[name]; ok && svcEntry.Config != nil && svcEntry.Config.Stop != nil {
		if svcEntry.Config.Stop.GraceSeconds > 0 {
			stopCfg.GraceSeconds = svcEntry.Config.Stop.GraceSeconds
		}
		if svcEntry.Config.Stop.TimeoutSeconds > 0 {
			stopCfg.TimeoutSeconds = svcEntry.Config.Stop.TimeoutSeconds
		}
	}
	o.smMu().RUnlock()

	// 严禁持 rt.stateMu.RLock() 触发事件 I/O，释放读锁后再转移状态
	if hasSM {
		sm.Transition(core.EventStopRequested)
	}

	// REQ-D-004: service_lifecycle:pre_stop — 服务停止前触发
	var runPreStop func(context.Context) error
	if o.ServiceLifecycleTrigger != nil {
		svcName := name
		svcPID := proc.PID()
		trigger := o.ServiceLifecycleTrigger
		runPreStop = func(preCtx context.Context) error {
			trigger.OnPreStop(preCtx, svcName, svcPID)
			return nil
		}
	}

	stopResult, err := core.StopServiceWithPreStopCtx(context.Background(), proc, stopCfg, runPreStop)
	o.ProcessMgr.UnregisterIfMatch(name, proc)
	o.closeLogger(name)

	// 记录服务停止历史
	if o.HistoryStore != nil {
		duration := int64(time.Since(proc.StartTime()).Seconds())
		reason := "manual_stop"
		if err != nil {
			reason = "stop_error"
		}
		o.HistoryStore.RecordStop(name, proc.PID(), stopResult.ExitCode, duration, reason)
	}

	if hasSM && sm.Current() == core.StateStopping {
		sm.Transition(core.EventProcessExited)
	}
	if o.OnAfterServiceStop != nil {
		o.OnAfterServiceStop(name)
	}

	return err
}

// closeLogger 关闭并清理服务日志器（进程退出后调用）
// A-14-1 修复：复刻 executor.drainPipesWithTimeout 范式，先给予 250ms 缓冲排水期，
// 若脱管孤儿继承了管道写端导致永远无 EOF，则主动关闭管道读端并有界等待，防止持生命周期锁永久挂起。
// CloseLogger 导出供卸载清理关闭并移除 API 侧服务日志器句柄。
func (o *CoreServiceOperator) CloseLogger(name string) {
	o.closeLogger(name)
}

func (o *CoreServiceOperator) detachFallbackLogger(name string) *logging.ServiceLogger {
	o.loggersMu.Lock()
	logger := o.loggers[name]
	delete(o.loggers, name)
	o.loggersMu.Unlock()
	return logger
}

// detachLoggers 零阻塞摘除 Runtime 与 fallback 两侧的服务日志器句柄，返回在锁外执行的去重关闭闭包。
func (o *CoreServiceOperator) detachLoggers(name string) func() {
	var rtLogger *logging.ServiceLogger
	if o.Runtime != nil {
		rtLogger = o.Runtime.DetachLogger(name)
	}
	opLogger := o.detachFallbackLogger(name)
	return func() {
		// ServiceLogger.Close() 内部已自带 started 判定与 250ms+500ms 有界排空/强关逻辑，
		// 此处锁外直接调用即可（再包一层 select 会叠加成 1.5s 双重等待）。
		if rtLogger != nil {
			if err := rtLogger.Close(); err != nil {
				slog.Warn("close service logger failed", "service", name, "error", err)
			}
		}
		if opLogger != nil && opLogger != rtLogger {
			if err := opLogger.Close(); err != nil {
				slog.Warn("close service logger failed", "service", name, "error", err)
			}
		}
	}
}

func (o *CoreServiceOperator) closeLogger(name string) {
	o.detachLoggers(name)()
}

// writeServiceLog 向服务日志文件写入自定义消息（如启动失败原因）
// 即使没有 ServiceLogger 实例，也直接写入日志文件
func (o *CoreServiceOperator) writeServiceLog(name string, level, message string) {
	if o.Runtime != nil {
		if rtLogger := o.Runtime.GetLogger(name); rtLogger != nil {
			rtLogger.WriteLine(level, message)
			return
		}
	}
	o.loggersMu.Lock()
	if logger, ok := o.loggers[name]; ok {
		logger.WriteLine(level, message)
		o.loggersMu.Unlock()
		return
	}
	o.loggersMu.Unlock()

	// 没有 ServiceLogger 实例时，仍须尊重服务的 logging.enabled 策略（避免启动失败创建多余文件）
	enabled := true
	_, discSnap := o.snapshotConfigAndDiscovery()
	if discSnap != nil {
		if svcEntry, exists := discSnap.Services[name]; exists && svcEntry.Config != nil && svcEntry.Config.Logging != nil && svcEntry.Config.Logging.Enabled != nil {
			enabled = *svcEntry.Config.Logging.Enabled
		}
	}
	if !enabled {
		return
	}
	if o.LogHub != nil {
		formatted := fmt.Sprintf("[%s] [%s] %s\n", time.Now().Format(time.RFC3339Nano), level, message)
		if werr := o.LogHub.WriteServiceLine(name, []byte(formatted)); werr != nil {
			slog.Error("write service log line via hub failed", "service", name, "error", werr)
		}
		return
	}
	logBaseDir := filepath.Join(o.LogDir, "services")
	logger, err := logging.NewServiceLoggerWithEnabled(name, logBaseDir, 0, 0, true)
	if err != nil {
		slog.Error("create service logger for error message failed", "service", name, "error", err)
		return
	}
	logger.WriteLine(level, message)
	// fallback 路径也记录 Close 错误
	if err := logger.Close(); err != nil {
		slog.Error("close fallback service logger failed", "service", name, "error", err)
	}
}

// RestartService 重启服务。在同一把生命周期锁内依次 stop→start，
// 复用 *Locked 内部方法避免重入死锁，保证重启期间不被其他 start/stop 并发干扰。
func (o *CoreServiceOperator) RestartService(name string) error {
	unlock := o.LifecycleLocks.Lock(name)
	defer unlock()
	if err := o.stopServiceLocked(name); err != nil {
		return fmt.Errorf("stop failed: %w", err)
	}
	return o.startServiceLocked(name)
}

func (o *CoreServiceOperator) SendSignal(name string, signal syscall.Signal) error {
	return o.ProcessMgr.SendSignal(name, signal)
}

// ForceStopService 强制停止服务（SIGKILL）
func (o *CoreServiceOperator) ForceStopService(name string) error {
	unlock := o.LifecycleLocks.Lock(name)
	defer unlock()

	proc, alive := o.ProcessMgr.GetAlive(name)
	if !alive {
		o.stopWithoutAliveProcessLocked(name)
		return nil
	}

	// 取消 superviseService 的 context，避免 OLD goroutine 在重启时与新 supervisor 竞争
	o.cancelAndDelete(name)

	o.smMu().RLock()
	sm, hasSM := o.StateMachines[name]
	o.smMu().RUnlock()

	// 严禁持 rt.stateMu.RLock() 触发事件发布与 events.log I/O（与 stopServiceLocked 同一锁序不变量）
	if hasSM {
		sm.Transition(core.EventStopRequested)
	}

	// 向进程组发送 SIGKILL（A-07-1：记录非 ESRCH 错误并对等待加有界超时，防 D 状态挂死生命周期锁）
	if err := proc.KillProcessGroup(); err != nil && !stderrors.Is(err, syscall.ESRCH) {
		slog.Warn("ForceStopService KillProcessGroup failed", "service", name, "pid", proc.PID(), "error", err)
	}

	// 确保幂等 proc.Wait() 正在运行以关闭 proc.Done()（按 proc 实例去重，避免重复调用泄漏协程）
	if _, loaded := o.forceStopWaiters.LoadOrStore(proc, struct{}{}); !loaded {
		go func(p *core.Process) {
			defer o.forceStopWaiters.Delete(p)
			_, _, _ = p.Wait()
		}(proc)
	}

	waitTimeout := 10 * time.Second
	select {
	case <-proc.Done():
	case <-time.After(waitTimeout):
		slog.Error("ForceStopService timed out waiting for process exit", "service", name, "pid", proc.PID(), "timeout", waitTimeout)
		// 超时后若进程最终退出（如脱离 D 状态），按 proc 实例去重异步回收；
		// 仅当 ProcessMgr 当前仍指向同一个 targetProc 时才执行注销与 stopping -> down，
		// 杜绝旧进程延迟退出误把新启动进程的 StateStopping 推进为 StateDown。
		if _, loaded := o.forceStopWatchers.LoadOrStore(proc, struct{}{}); !loaded {
			go func(targetProc *core.Process) {
				defer o.forceStopWatchers.Delete(targetProc)
				<-targetProc.Done()
				relock := o.LifecycleLocks.Lock(name)
				defer relock()
				cur, exists := o.ProcessMgr.Get(name)
				if !exists || cur != targetProc {
					return
				}
				o.ProcessMgr.UnregisterIfMatch(name, targetProc)
				o.closeLogger(name)
				if o.HistoryStore != nil {
					duration := int64(time.Since(targetProc.StartTime()).Seconds())
					o.HistoryStore.RecordStop(name, targetProc.PID(), -1, duration, "force_stop_delayed")
				}
				o.smMu().RLock()
				curSM, okSM := o.StateMachines[name]
				o.smMu().RUnlock()
				if okSM && curSM.Current() == core.StateStopping {
					curSM.Transition(core.EventProcessExited)
				}
				if o.OnAfterServiceStop != nil {
					o.OnAfterServiceStop(name)
				}
			}(proc)
		}
		return fmt.Errorf("force stop service %s timed out after %v (process pid %d still alive)", name, waitTimeout, proc.PID())
	}

	o.ProcessMgr.UnregisterIfMatch(name, proc)
	o.closeLogger(name)

	// 记录强制停止历史
	if o.HistoryStore != nil {
		duration := int64(time.Since(proc.StartTime()).Seconds())
		o.HistoryStore.RecordStop(name, proc.PID(), -1, duration, "force_killed")
	}

	if hasSM && sm.Current() == core.StateStopping {
		sm.Transition(core.EventProcessExited)
	}
	if o.OnAfterServiceStop != nil {
		o.OnAfterServiceStop(name)
	}

	return nil
}

// ClearFailedState 清除失败状态，重置为 down。
// 规格 §2.8.1 允许重置为 down/pending；选择 down 的理由：
//   - pending → starting 仅由 depends_ready（依赖就绪）或 bootstrap 推进，
//     clear-failed 不触发依赖图重算，无上游依赖的服务会永久卡在 pending；
//   - down 可由用户通过 manual_start 直接启动（状态机规则 StateDown→StateStarting），
//     语义明确，避免"等待中"假象。
func (o *CoreServiceOperator) ClearFailedState(name string) error {
	unlock := o.LifecycleLocks.Lock(name)
	defer unlock()

	o.smMu().RLock()
	sm, ok := o.StateMachines[name]
	o.smMu().RUnlock()
	if !ok {
		return fmt.Errorf("state machine for %s not found", name)
	}
	if sm.Current() != core.StateFailed {
		return errors.NewServiceError(errors.ErrInvalidRequest,
			fmt.Sprintf("service %s is not in failed state (current: %s)", name, sm.Current()))
	}
	sm.ResetTo(core.StateDown)
	return nil
}
