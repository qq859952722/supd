package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/logging"
	"github.com/supdorg/supd/internal/notification"
	"github.com/supdorg/supd/internal/nsenter"
	"github.com/supdorg/supd/internal/watch"
)

// BootstrapConfig 启动配置
// REQ-F-033, REQ-F-034: supd 启动流程配置
type BootstrapConfig struct {
	ConfigPath     string         // config.yaml 路径
	BaseDir        string         // /etc/supd/
	LogDir         string         // /var/log/supd/
	NoPID1         bool           // --no-pid1 标志
	HTTPListen     string         // 覆盖 http_listen
	LogLevel       string         // 覆盖 log_level（--log-level 标志）
	EventPublisher EventPublisher // REQ-2.9.7: 事件发布器
	LifecycleLocks *LifecycleLocks
	LogHub         *logging.ServiceLogHub
	Runtime        *ServiceRuntime
	NotifySink     notification.NotifySink

	// REQ-F-028: 运行时配置来源
	Runtimes           map[string]string // config.yaml 声明的运行时别名映射
	DiscoveredRuntimes map[string]string // 扫描发现的运行时别名映射

	// REQ-D-004: 生命周期触发回调（由 run.go 注入）
	// service_lifecycle:pre_start — 服务启动前触发
	OnServicePreStart func(ctx context.Context, serviceName string)
	// service_lifecycle:post_ready — 服务进入 ready 状态后触发
	OnServicePostReady func(ctx context.Context, serviceName string, servicePID int)
	// service_lifecycle:on_failure — 服务失败后触发（手动停止不算 failure）
	// A-05-001 修复：增加 restartCount 参数，传递 RestartEngine.Retries() 实际重启次数
	// 规格 §2.2.5: on_failure 时 SUPD_SERVICE_PID 为进程退出前的 PID
	OnServiceFailure func(ctx context.Context, serviceName string, exitCode, signal, restartCount, servicePID int)
	// supd_lifecycle:pre_start — supd 启动前触发（Step 9，在 startAutostartServices 之前）
	OnSupdPreStart func(ctx context.Context)
	// OnServiceCrashRestart 崩溃重启换代后回调，供孤儿治理清扫旧世代残留（WP3 裁决-1）
	OnServiceCrashRestart func(serviceName string)
}

// BootstrapResult 启动结果
// REQ-F-033, REQ-F-034: 11步启动流程结果
type BootstrapResult struct {
	Config          *config.Config
	Discovery       *watch.DiscoveryResult
	DepGraph        *DependencyGraph
	StateMachines   map[string]*StateMachine
	ProcessMgr      *ProcessManager
	Watcher         *watch.Watcher
	Loggers         map[string]*logging.ServiceLogger
	RuntimeRegistry *config.RuntimeRegistry       // REQ-F-028: 运行时注册表
	RestartEngines  map[string]*RestartEngine     // REQ-F-008: 每服务重启策略引擎
	CancelFuncs     map[string]context.CancelFunc // supervisor goroutine 的 cancel context
	Errors          []error                       // 非致命错误（单个服务配置错误等）
}

// Bootstrap 启动管理器
// REQ-F-033, REQ-F-034: supd 启动流程
type Bootstrap struct {
	cfg    BootstrapConfig
	result *BootstrapResult
	done   chan struct{} // 启动完成信号
	stopCh chan struct{} // 启动中收到停止信号
	// B-01-RACE 修复：保护 BootstrapResult 的 Loggers/RestartEngines/CancelFuncs maps
	// 主 goroutine 在 startAutostartServices 中写入，supervisor goroutine 在
	// writeServiceLog/restart 路径中读取或写入，需要 mutex 防止数据竞态
	loggersMu         sync.RWMutex
	serviceLogEnabled map[string]bool // NEW-02：缓存各服务 logging.enabled 供热重载与崩溃重启 rebuildLogger 复用
	restartEnginesMu  sync.RWMutex
	cancelFuncsMu    sync.RWMutex
	aborted          atomic.Bool
	dependableMu     sync.RWMutex
	onDependable     func(string)
}

// SetOnServiceDependable 线程安全注入依赖恢复通知回调（G-05-1），供 checkReadiness 与 superviseService 统一调用。
func (b *Bootstrap) SetOnServiceDependable(fn func(string)) {
	b.dependableMu.Lock()
	b.onDependable = fn
	b.dependableMu.Unlock()
}

func (b *Bootstrap) notifyDependable(name string) {
	b.dependableMu.RLock()
	fn := b.onDependable
	b.dependableMu.RUnlock()
	if fn != nil {
		fn(name)
	}
}

// NewBootstrap 创建启动管理器
// REQ-F-033, REQ-F-034
func NewBootstrap(cfg BootstrapConfig) *Bootstrap {
	return &Bootstrap{
		cfg:    cfg,
		done:   make(chan struct{}),
		stopCh: make(chan struct{}),
	}
}

func logStartupConfigurationHints(baseDir string) {
	slog.Info("ALLID 自动创建/修正用户",
		"format", "name[:uid[:gid]],多个条目用逗号分隔",
		"examples", "ALLID=abd:1000:1000,claw:1001 或 ALLID=abd,claw",
		"behavior", "省略 gid 时等于 uid；仅用户名时由系统分配 uid/gid；需以 root 运行")
	slog.Info("全局环境变量 YAML 写法",
		"path", filepath.Join(baseDir, "env", "00-base.yaml"),
		"config", "config.yaml 的 env_files 需引用该文件",
		"example", `env: { ALLID: { value: "abd:1000:1000,claw:1001", enabled: true, hint: "启动前创建或修正用户" } }`,
		"note", "必须包含 env 包装层，变量必须使用 value/enabled/hint 结构，不能写成 ALLID: value")
}

// Run 执行11步启动流程
// REQ-F-033: supd 启动流程（11步）
// REQ-F-034: 零状态启动，不持久化
// 返回 BootstrapResult（即使出错也返回部分结果供调用方清理资源）
func (b *Bootstrap) Run(ctx context.Context) (*BootstrapResult, error) {
	b.result = &BootstrapResult{
		StateMachines:  make(map[string]*StateMachine),
		Loggers:        make(map[string]*logging.ServiceLogger),
		RestartEngines: make(map[string]*RestartEngine),
		CancelFuncs:    make(map[string]context.CancelFunc),
	}
	result := b.result

	// Step 0: 清理上次 supd 异常退出（如 SIGKILL）遗留的孤儿进程
	// 通过扫描 PID 文件识别仍存活的子进程并 SIGKILL，避免端口/锁文件冲突
	if reaped := ReapOrphans(b.cfg.BaseDir); len(reaped) > 0 {
		slog.Info("已清理上次 supd 异常退出遗留的孤儿进程", "services", reaped)
	}

	// Step 1: 读取 config.yaml
	// REQ-F-033: 解析失败则拒绝启动
	cfg, err := config.LoadConfig(b.cfg.ConfigPath)
	if err != nil {
		return nil, fmt.Errorf("step 1 load config: %w", err)
	}
	result.Config = cfg
	if b.cfg.HTTPListen != "" {
		cfg.Settings.HTTPListen = b.cfg.HTTPListen
	}
	if b.cfg.LogLevel != "" {
		cfg.Settings.LogLevel = b.cfg.LogLevel
	}

	// Step 2: 初始化日志系统
	// REQ-F-033: log/slog + 文件输出
	// P-03-1/O-03-1/O-03-2 修复：slog 默认 handler 同时写入 supd.log 和 stderr，并应用 log_level
	logLevel := ""
	logMaxSizeMB, logMaxFiles := 0, 0
	if cfg != nil {
		logLevel = cfg.Settings.LogLevel
		logMaxSizeMB = cfg.Settings.LogMaxSizeMB
		logMaxFiles = cfg.Settings.LogMaxFiles
	}
	if err := logging.InitSupdLoggerWithRotation(b.cfg.LogDir, logLevel, logMaxSizeMB, logMaxFiles); err != nil {
		return nil, fmt.Errorf("step 2 init supd logger: %w", err)
	}
	logStartupConfigurationHints(b.cfg.BaseDir)

	// Step 3: 运行时注册表在 Step 4 后构建（依赖 Discovery 结果）

	// Step 4: 扫描配置
	// REQ-F-033: services/ + extensions/ + env/ + 服务级 extensions/
	disc := watch.NewDiscovery(b.cfg.BaseDir, b.cfg.LogDir, cfg.ExtensionDirs...)
	result.Discovery = disc.Scan()

	// 收集发现过程中的非致命错误
	for _, discErr := range result.Discovery.Errors {
		result.Errors = append(result.Errors,
			fmt.Errorf("discovery %s: %s", discErr.Path, discErr.Message))
	}

	// REQ-F-028: 构建运行时注册表（三层来源：config > scan > builtin）
	// REQ-F-029: 运行时可用性校验
	configRuntimes := cfg.Runtimes
	scanRuntimes := result.Discovery.Runtimes
	registry := config.BuildRegistryAt(b.cfg.BaseDir, configRuntimes, scanRuntimes)
	result.RuntimeRegistry = registry

	// Step 5: 构建依赖图 + 循环检测（含自引用检测）
	// REQ-F-033: 构建依赖图 + 循环检测
	depGraph := NewDependencyGraph()
	result.DepGraph = depGraph
	for name, svc := range result.Discovery.Services {
		if svc == nil || svc.Config == nil {
			continue
		}
		depGraph.AddService(name, svc.Config.DependsOn)
	}
	if cycle := depGraph.DetectCycle(); len(cycle) > 0 {
		result.Errors = append(result.Errors,
			fmt.Errorf("dependency cycle detected: %v", cycle))
	}
	if selfRef := depGraph.DetectSelfReference(); len(selfRef) > 0 {
		result.Errors = append(result.Errors,
			fmt.Errorf("self-reference detected: %v", selfRef))
	}

	// Step 6: 启动 fsnotify 监听
	// REQ-F-033: fsnotify 初始化失败 → 拒绝启动
	watcher, err := watch.NewWatcher(b.cfg.BaseDir, cfg.ExtensionDirs...)
	if err != nil {
		return result, fmt.Errorf("step 6 init fsnotify watcher: %w", err)
	}
	if b.cfg.EventPublisher != nil {
		pub := b.cfg.EventPublisher
		watcher.SetOnDisable(func(reason string) {
			pub.Publish("system_resource_warning", map[string]any{
				"source": "watcher",
				"reason": reason,
			})
		})
	}
	watcher.Start()
	result.Watcher = watcher

	// Step 7: 启动 cron 调度器（加载 on_schedule 触发器）
	// 由 run.go 中启动 CronScheduler

	// Step 8: 启动 HTTP 服务器
	// 由 run.go 中启动 HTTP 服务器

	// 创建进程管理器
	result.ProcessMgr = NewProcessManager()
	// 启用 PID 文件记录：Register 时写，Unregister 时删
	// 下次 supd 启动时 ReapOrphans 通过 PID 文件识别并清理孤儿进程
	result.ProcessMgr.SetPIDFileDir(b.cfg.BaseDir)

	// 为所有已发现的有效服务创建状态机（配置损坏的条目 Config==nil 仅保留于 Discovery 供 API 暴露 config_errors）
	for name, svcEntry := range result.Discovery.Services {
		if svcEntry == nil || svcEntry.Config == nil {
			continue
		}
		sm := NewStateMachine()
		sm.SetName(name)
		if b.cfg.EventPublisher != nil {
			sm.SetPublisher(b.cfg.EventPublisher)
		}
		svcName := name
		pm := result.ProcessMgr
		sm.SetPIDProvider(func() int {
			return pm.ActivePID(svcName)
		})
		if svcEntry.Config != nil && !isAutostart(svcEntry.Config) {
			sm.ResetTo(StateDown)
		}
		result.StateMachines[name] = sm
	}

	if err := ctx.Err(); err != nil {
		return result, err
	}

	// Step 9: 触发 supd_lifecycle:pre_start 扩展
	// REQ-D-004, 2.8.1: supd 启动第9步，在启动 autostart 服务之前
	// I-04-002 修复：移除上方重复的 Step 9 注释，步骤顺序统一为 9 → 10
	if b.cfg.OnSupdPreStart != nil {
		b.cfg.OnSupdPreStart(ctx)
	}

	// Step 10: 按 autostart + 依赖图启动服务（同层并行，跨层等待 ready）
	// REQ-F-033: 同层并行，跨层等待 ready
	if err := b.startAutostartServices(ctx); err != nil {
		return result, fmt.Errorf("step 10 start autostart services: %w", err)
	}

	// Step 11: 所有 autostart=true 的服务进入终态后触发 supd_lifecycle:post_ready
	// 由 run.go 中触发

	close(b.done)
	return result, nil
}

// currentSnapshot 返回当前运行态快照（优先读 ServiceRuntime 的原子快照，杜绝 M2 / B-06-01 竞态）。
func (b *Bootstrap) currentSnapshot() (cfg *config.Config, disc *watch.DiscoveryResult, reg *config.RuntimeRegistry) {
	if b.cfg.Runtime != nil {
		if snap := b.cfg.Runtime.Snapshot(); snap != nil {
			return snap.Config, snap.Discovery, snap.RuntimeRegistry
		}
	}
	if b.result != nil {
		return b.result.Config, b.result.Discovery, b.result.RuntimeRegistry
	}
	return nil, nil, nil
}

// startAutostartServices 按 autostart + 依赖图启动服务
// REQ-F-033: 同层并行，跨层等待 ready；服务配置错误或循环依赖→跳过
// REQ-F-034: autostart=true 按依赖图拉起，autostart=false 保持 down
func (b *Bootstrap) startAutostartServices(ctx context.Context) error {
	result := b.result

	// 构建配置错误服务集合（discovery 阶段解析失败的服务不在 Services map 中，
	// 但如果服务目录存在且解析失败，需要标记跳过）
	configErrServices := make(map[string]bool)
	for _, discErr := range result.Discovery.Errors {
		for name, svc := range result.Discovery.Services {
			if discErr.Path == svc.ConfigPath {
				configErrServices[name] = true
			}
		}
	}

	// 构建循环依赖服务集合
	// G-05-1 修复：迭代检测并剔除全部独立循环与自引用，避免多环场景下仅剔除首环导致其余无关服务全部无法启动
	cycleServices := make(map[string]bool)
	if selfRef := result.DepGraph.DetectSelfReference(); len(selfRef) > 0 {
		for _, name := range selfRef {
			cycleServices[name] = true
		}
	}

	// K-01-002 修复：检测依赖了不存在服务的服务，保持 pending 状态（规格 §2.1.2 第222行）
	// missingDepServices 集合在 autostart 筛选和 cleanGraph 构建时跳过，
	// 这些服务的状态机保持初始 pending 状态
	missingDepServices := make(map[string]bool)
	knownServices := make(map[string]bool, len(result.Discovery.Services))
	for name := range result.Discovery.Services {
		knownServices[name] = true
	}
	for svc, deps := range result.DepGraph.MissingDependencies(knownServices) {
		missingDepServices[svc] = true
		slog.Warn("service has missing dependencies, keeping pending",
			"service", svc, "missing", deps)
	}

	// 尝试拓扑排序
	layers, firstCycle := result.DepGraph.TopologicalSort()
	for _, name := range firstCycle {
		cycleServices[name] = true
	}

	// 如果存在循环依赖，迭代剔除所有环成员直至剩余子图无环
	for layers == nil {
		cleanGraph := NewDependencyGraph()
		remaining := 0
		for name, svc := range result.Discovery.Services {
			if cycleServices[name] || configErrServices[name] || missingDepServices[name] || svc.Config == nil {
				continue
			}
			// 过滤掉对循环/异常服务的依赖（若依赖处于循环中，则该下游自身也无法满足依赖，保持 pending）
			dependsOnBlocked := false
			var deps []string
			for _, dep := range svc.Config.DependsOn {
				if cycleServices[dep] || configErrServices[dep] || missingDepServices[dep] {
					dependsOnBlocked = true
					break
				}
				deps = append(deps, dep)
			}
			if dependsOnBlocked {
				continue
			}
			cleanGraph.AddService(name, deps)
			remaining++
		}
		if remaining == 0 {
			layers = nil
			break
		}
		var newCycle []string
		layers, newCycle = cleanGraph.TopologicalSort()
		if layers != nil {
			break
		}
		if len(newCycle) == 0 {
			slog.Warn("unresolvable dependency cycle, no remaining services started")
			return nil
		}
		for _, name := range newCycle {
			cycleServices[name] = true
		}
	}

	// 按层启动服务
	for _, layer := range layers {
		// 筛选本层中 autostart=true、无配置错误且上游依赖均已就绪的服务
		var autostartSvcs []string
		for _, name := range layer {
			if configErrServices[name] || missingDepServices[name] || cycleServices[name] {
				continue
			}
			svcEntry, ok := result.Discovery.Services[name]
			if !ok || svcEntry.Config == nil {
				continue
			}
			// REQ-F-034: autostart=false 的服务保持 down，不启动
			if !isAutostart(svcEntry.Config) {
				continue
			}
			// G-05-3 修复：校验所有 depends_on 依赖是否到达可依赖终态（有 readiness 须 ready，无 readiness 须 up）
			// 若上游依赖启动失败（failed/down/pending），跳过本服务使其保持 pending 等待依赖恢复
			depsOK := true
			for _, dep := range svcEntry.Config.DependsOn {
				depEntry, exists := result.Discovery.Services[dep]
				depSM, hasSM := result.StateMachines[dep]
				if !exists || depEntry == nil || !hasSM || depEntry.Config == nil {
					depsOK = false
					break
				}
				depState := depSM.Current()
				if depEntry.Config.Readiness != nil {
					if depState != StateReady {
						depsOK = false
						break
					}
				} else if depState != StateUp {
					depsOK = false
					break
				}
			}
			if !depsOK {
				slog.Warn("skipping service start because upstream dependency is not ready",
					"service", name, "depends_on", svcEntry.Config.DependsOn)
				continue
			}
			autostartSvcs = append(autostartSvcs, name)
		}

		if len(autostartSvcs) == 0 {
			continue
		}

		// 同层并行启动（C-04-1 修复：startService 启动成功后立即持锁注册，中断时置 aborted 并等待本层 goroutine 收口）
		type startResult struct {
			name string
			err  error
		}
		resultCh := make(chan startResult, len(autostartSvcs))
		var layerWg sync.WaitGroup

		for _, name := range autostartSvcs {
			layerWg.Add(1)
			go func(n string) {
				defer layerWg.Done()
				svcEntry := result.Discovery.Services[n]
				_, _, _, _, err := b.startService(ctx, n, svcEntry)
				resultCh <- startResult{name: n, err: err}
			}(name)
		}

		// 等待本层所有服务到达终态后再启动下一层
		// REQ-F-033: 跨层等待 ready
		for i := 0; i < len(autostartSvcs); i++ {
			select {
			case sr := <-resultCh:
				if sr.err != nil {
					slog.Error("failed to start service",
						"service", sr.name, "error", sr.err)
				}
			case <-ctx.Done():
				b.aborted.Store(true)
				layerWg.Wait()
				return ctx.Err()
			case <-b.stopCh:
				// REQ-F-033: 启动中收到 SIGTERM/SIGINT 时，立即停止拉起剩余服务并等待本层收口交 Cleanup 回收
				b.aborted.Store(true)
				layerWg.Wait()
				return fmt.Errorf("startup interrupted by signal")
			}
		}
	}

	return nil
}

// startService 启动单个服务
// REQ-F-033: 创建 Process → Logger → StateMachine → Readiness
// 返回 (进程, 日志器, 重启引擎, cancelFunc, 错误)，进程/日志器/引擎/cancelFunc 在主 goroutine 中注册到 map
func (b *Bootstrap) startService(ctx context.Context, name string, svcEntry *watch.ServiceEntry) (*Process, *logging.ServiceLogger, *RestartEngine, context.CancelFunc, error) {
	unlock := b.cfg.LifecycleLocks.Lock(name)
	var unlockOnce sync.Once
	releaseLock := func() { unlockOnce.Do(unlock) }
	defer releaseLock()
	result := b.result
	svcConfig := svcEntry.Config
	sm := result.StateMachines[name]

	if b.aborted.Load() || ctx.Err() != nil {
		return nil, nil, nil, nil, context.Canceled
	}

	// 状态转移: pending → starting
	// REQ-F-004: 规则1 pending→starting，所有 depends_on 服务进入 ready 后触发
	if _, ok := sm.Transition(EventDependsReady); !ok {
		return nil, nil, nil, nil, fmt.Errorf("service %s start rejected: illegal transition from state %s", name, sm.Current())
	}

	// REQ-D-004: service_lifecycle:pre_start — 服务启动前触发
	if b.cfg.OnServicePreStart != nil {
		b.cfg.OnServicePreStart(ctx, name)
	}

	// A-03-002 修复：fd_notify readiness 需在 StartProcess 前创建 checker，
	// 以便通过 cmd.ExtraFiles 将管道写端传递给子进程（fd=3）
	var preChecker ReadinessChecker
	var extraFiles []*os.File
	if svcConfig.Readiness != nil && svcConfig.Readiness.Type == "fd_notify" {
		nc, cerr := NewNotifyChecker(svcConfig.Readiness)
		if cerr != nil {
			sm.Transition(EventMaxRetries)
			return nil, nil, nil, nil, fmt.Errorf("readiness fd_notify for %s: %w", name, cerr)
		}
		preChecker = nc
		extraFiles = []*os.File{nc.WriterFd()}
	}

	// 统一经由 LaunchServiceProcess 启动（支持原生 / 仅虚拟路径 / 虚拟系统 / 叠加模式）
	snapCfg, snapDisc, snapReg := b.currentSnapshot()
	var envFiles []string
	if snapCfg != nil {
		envFiles = snapCfg.EnvFiles
	}
	var systems map[string]*watch.SystemEntry
	if snapDisc != nil {
		systems = snapDisc.SystemsSnapshot()
	}
	launchRes, err := LaunchServiceProcess(ServiceLaunchOptions{
		BaseDir:         b.cfg.BaseDir,
		ServiceEntry:    svcEntry,
		EnvFiles:        envFiles,
		RuntimeRegistry: snapReg,
		Systems:         systems,
		ExtraFiles:      extraFiles,
	})
	if err != nil {
		// 进程启动失败，转移至 failed
		if preChecker != nil {
			if cerr := preChecker.Close(); cerr != nil {
				slog.Warn("close preChecker failed", "service", name, "error", cerr)
			}
		}
		// N-04-USER-CRED 修复：用户身份解析失败时写入服务日志便于诊断
		b.writeServiceLog(name, "error", fmt.Sprintf("start failed: %s", err))
		slog.Error("failed to start service",
			"service", name,
			"user", svcConfig.User,
			"system", svcConfig.System,
			"config_path", svcEntry.ConfigPath,
			"error", err)
		sm.Transition(EventMaxRetries)
		return nil, nil, nil, nil, fmt.Errorf("start process: %w", err)
	}
	proc := launchRes.Process
	workdir := launchRes.Workdir
	env := launchRes.Env
	serviceRoot := launchRes.ServiceRoot

	// A-03-002 修复：StartProcess 成功后关闭 supd 侧的管道写端
	// 子进程关闭写端后，supd 读端能收到 EOF
	// C-01-001 修复：CloseWriter 错误记录日志，便于诊断管道异常
	if nc, ok := preChecker.(*NotifyChecker); ok {
		if err := nc.CloseWriter(); err != nil {
			slog.Warn("close notify pipe writer failed", "service", name, "error", err)
		}
	}

	// C-04-1 / A-13-1 修复：若启动过程中已收到中断信号，立即自清理并有界 Wait 回收僵尸与 managedPIDSet
	if b.aborted.Load() || ctx.Err() != nil {
		if preChecker != nil {
			if cerr := preChecker.Close(); cerr != nil {
				slog.Warn("close preChecker on abort failed", "service", name, "error", cerr)
			}
		}
		_ = proc.KillProcessGroup()
		DrainProcessPipes(proc)
		reapDetachedProcess(proc, 2*time.Second)
		return nil, nil, nil, nil, context.Canceled
	}

	// C-04-1 修复：立即注册进程，确保后续任何时刻中断都能被 Cleanup 统一回收
	result.ProcessMgr.Register(name, proc)

	// 状态转移: starting → up
	// REQ-F-004: 规则2 starting→up，进程启动后立即进入
	if _, ok := sm.Transition(EventProcessStarted); !ok {
		result.ProcessMgr.UnregisterIfMatch(name, proc)
		if preChecker != nil {
			if cerr := preChecker.Close(); cerr != nil {
				slog.Warn("close preChecker on rejected start transition failed", "service", name, "error", cerr)
			}
		}
		_ = proc.KillProcessGroup()
		DrainProcessPipes(proc)
		reapDetachedProcess(proc, 2*time.Second)
		return nil, nil, nil, nil, fmt.Errorf("service %s start aborted: state transition rejected (state: %s)", name, sm.Current())
	}

	// 创建并启动服务日志器
	// REQ-F-010: per-service logger goroutine
	// K-01-3 / NEW-02 修复：始终尽量挂载可热切换的 ServiceLogger，logging.enabled: false 时仅排水解析 notify 不落盘
	logEnabled := svcEntry.Config.Logging == nil || svcEntry.Config.Logging.Enabled == nil || *svcEntry.Config.Logging.Enabled
	b.loggersMu.Lock()
	if b.serviceLogEnabled == nil {
		b.serviceLogEnabled = make(map[string]bool)
	}
	b.serviceLogEnabled[name] = logEnabled
	b.loggersMu.Unlock()

	var svcLogger *logging.ServiceLogger
	logBaseDir := filepath.Join(b.cfg.LogDir, "services")
	maxSizeMB, maxFiles := 0, 0
	if cfg := svcEntry.Config.Logging; cfg != nil {
		maxSizeMB, maxFiles = cfg.MaxSizeMB, cfg.MaxFiles
	}
	if b.cfg.LogHub != nil {
		svcLogger, err = logging.NewServiceLoggerWithHub(b.cfg.LogHub, name, maxSizeMB, maxFiles, logEnabled)
	} else {
		svcLogger, err = logging.NewServiceLoggerWithEnabled(name, logBaseDir, maxSizeMB, maxFiles, logEnabled)
	}
	if err != nil {
		slog.Error("create service logger failed",
			"service", name, "error", err)
		// C-04-3 修复：logger 创建失败时启动轻量排水协程，防止子进程写满 64KB 管道缓冲阻塞
		DrainProcessPipes(proc)
	} else {
		svcLogger.SetNotifySink(b.cfg.NotifySink)
		svcLogger.Start(proc.StdoutPipe(), proc.StderrPipe())
		if b.cfg.Runtime != nil {
			b.cfg.Runtime.SetLogger(name, svcLogger)
		} else {
			b.loggersMu.Lock()
			result.Loggers[name] = svcLogger
			b.loggersMu.Unlock()
		}
	}

	if b.cfg.Runtime != nil && b.cfg.Runtime.History != nil {
		b.cfg.Runtime.History.RecordStart(name, proc.PID())
	}

	// REQ-F-008: 创建并立即注册重启策略引擎
	engine := BuildRestartEngine(snapCfg, svcConfig)
	if svcConfig.Readiness == nil {
		engine.RecordStart()
	}
	b.restartEnginesMu.Lock()
	result.RestartEngines[name] = engine
	b.restartEnginesMu.Unlock()

	// 启动 supervisor goroutine：等待进程退出+自动重启
	svcCtx, svcCancel := context.WithCancel(context.Background())
	if b.cfg.Runtime != nil {
		b.cfg.Runtime.SetCancelFunc(name, svcCancel)
	}
	b.cancelFuncsMu.Lock()
	result.CancelFuncs[name] = svcCancel
	b.cancelFuncsMu.Unlock()
	go b.superviseService(svcCtx, name, svcEntry, sm, proc, engine)

	// B-01-01：进入多秒阻塞的 checkReadiness 前释放 LifecycleLocks[name]，
	// 既避免锁内长阻塞（AGENTS §4.5 #7），又彻底消除 cleanupFailedReadiness/CompleteReadinessGuarded 拿锁自死锁。
	releaseLock()

	// readiness 检查
	if svcConfig.Readiness != nil {
		err := b.checkReadiness(ctx, name, svcConfig.Readiness, sm, proc, engine, preChecker, workdir, env, serviceRoot, launchRes.Isolation)
		return proc, svcLogger, engine, svcCancel, err
	}

	// 无 readiness 配置，服务在 up 状态为终态
	return proc, svcLogger, engine, svcCancel, nil
}

// checkReadiness 执行 readiness 检查，等待服务就绪或超时
// REQ-F-009: 4种readiness检查类型
// REQ-F-033: readiness 通过则 Transition(StateReady)
// A-03-002 修复：preChecker 用于 fd_notify 类型，需在 StartProcess 前创建以传递写端 fd
// workdir 为服务目录，传递给 script 类型 checker 以解析相对路径
// env 为服务进程环境变量，传递给 script 类型 checker 以继承服务 env（规格 §2.2.3）
func (b *Bootstrap) checkReadiness(
	ctx context.Context,
	name string,
	readinessCfg *config.ReadinessConfig,
	sm *StateMachine,
	proc *Process,
	engine *RestartEngine,
	preChecker ReadinessChecker,
	workdir string,
	env []string,
	serviceRoot string,
	isolation *nsenter.IsolationSpec,
) error {
	var checker ReadinessChecker
	if preChecker != nil {
		// A-03-002 修复：fd_notify 的 checker 已在 StartProcess 前创建
		checker = preChecker
	} else {
		var err error
		checker, err = NewReadinessCheckerWithIsolation(readinessCfg, workdir, env, serviceRoot, isolation)
		if err != nil {
			b.cleanupFailedReadiness(name, sm, proc, "readiness checker creation error")
			return fmt.Errorf("readiness checker for %s: %w", name, err)
		}
	}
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
			completed := CompleteReadinessGuarded(
				func() func() { return b.cfg.LifecycleLocks.Lock(name) },
				func() bool {
					if ctx.Err() != nil || b.aborted.Load() {
						return false
					}
					select {
					case <-b.stopCh:
						return false
					default:
					}
					if procDone != nil {
						select {
						case <-procDone:
							return false
						default:
						}
					}
					if b.result != nil && b.result.ProcessMgr != nil {
						cur, ok := b.result.ProcessMgr.Get(name)
						if !ok || cur != proc {
							return false
						}
					}
					return true
				},
				sm,
				engine,
				func() { b.notifyDependable(name) },
				func() {
					if b.cfg.OnServicePostReady != nil {
						pid := 0
						if proc != nil {
							pid = proc.PID()
						}
						b.cfg.OnServicePostReady(ctx, name, pid)
					}
				},
			)
			if !completed {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if b.aborted.Load() {
					return fmt.Errorf("startup interrupted by signal")
				}
				select {
				case <-b.stopCh:
					return fmt.Errorf("startup interrupted by signal")
				default:
				}
				if procDone != nil {
					select {
					case <-procDone:
						return fmt.Errorf("process exited during readiness check for service %s", name)
					default:
					}
				}
				return fmt.Errorf("readiness ownership lost for service %s", name)
			}
			return nil
		}
		select {
		case <-ticker.C:
			continue
		case <-procDone:
			// 进程在 readiness 检查期间退出
			// 不做状态转移，由 supervisor goroutine 处理重启逻辑
			return fmt.Errorf("process exited during readiness check for service %s", name)
		case <-checkCtx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			select {
			case <-b.stopCh:
				return fmt.Errorf("startup interrupted by signal")
			default:
			}
			if procDone != nil {
				select {
				case <-procDone:
					return fmt.Errorf("process exited during readiness check for service %s", name)
				default:
				}
			}
			// C-04-1 / B-01-01 修复：两段式归属校验清理，防止误删新世代进程与日志器。
			b.cleanupFailedReadiness(name, sm, proc, "readiness timeout")
			return fmt.Errorf("readiness check timeout for service %s", name)
		case <-ctx.Done():
			return ctx.Err()
		case <-b.stopCh:
			return fmt.Errorf("startup interrupted by signal")
		}
	}
}

// StopStartup 启动中收到信号时调用，停止拉起剩余服务
// REQ-F-033: 启动中收到 SIGTERM/SIGINT 时，立即停止拉起剩余服务
func (b *Bootstrap) StopStartup() {
	select {
	case <-b.stopCh:
		// 已经停止
	default:
		close(b.stopCh)
	}
}

// Cleanup 清理 Bootstrap 已分配的资源（启动失败时由调用方调用）。
//
// 背景：Bootstrap.Run 在 startAutostartServices 阶段可能已拉起部分服务，
// 每个 autostart 服务对应一个 supervisor goroutine（阻塞在 proc.Wait 或退避等待），
// 以及一个运行中的子进程。若直接返回而不清理，会导致：
//   - supervisor goroutine 泄漏：进程未退出则 proc.Wait 永久阻塞；退避中的 goroutine
//     也因无进程退出信号而无法收尾。
//   - 孤儿进程：子进程脱离 supd 管理继续运行，占用端口/PID 文件/锁文件。
//
// 清理顺序（关键）：
//  1. 先取消所有 supervisor 的 context（cancelFuncsMu 保护）→ 中断退避等待，
//     使后续 doBackoff 立即返回 false，goroutine 不再尝试重启。
//  2. 再杀死所有已注册进程组 → 使 supervisor 的 proc.Wait() 返回，
//     goroutine 走完退出路径后因 ctx 已取消而退出（doBackoff 返回 false）。
//     Unregister 同时删除 PID 文件，避免下次启动时 ReapOrphans 误杀。
//  3. 停止 watcher（关闭 fsnotify + debouncer，回收 forwardEvents goroutine）。
//  4. 关闭所有服务日志器（loggersMu 保护，防止与 supervisor 退出路径中
//     writeServiceLog 并发读写 Loggers map）。
//
// 说明：writeServiceLog 取得 logger 引用后释放读锁再 WriteLine，存在与 Close
// 并发的窄窗口；WriteLine 向已关闭的 RotatingLogWriter 写入仅静默丢弃（bufio 缓冲，
// 不 panic），对失败清理路径可接受。
func (b *Bootstrap) Cleanup() {
	result := b.result
	if result == nil {
		return
	}

	// 1. 取消所有 supervisor goroutine 的 context，中断退避等待。
	b.cancelFuncsMu.Lock()
	for _, cancel := range result.CancelFuncs {
		if cancel != nil {
			cancel()
		}
	}
	b.cancelFuncsMu.Unlock()

	// 2. 杀死所有已注册进程组，使 supervisor 的 proc.Wait() 返回并走退出路径。
	//    ctx 已取消 → doBackoff 返回 false → goroutine 不重启、直接退出。
	//    B-01-EX-1: 按服务持 LifecycleLocks 等待在途 restartProcessLocked 退出后再杀进程与注销，防漏杀残留。
	if result.ProcessMgr != nil {
		for _, name := range result.ProcessMgr.List() {
			unlock := b.cfg.LifecycleLocks.Lock(name)
			proc, _ := result.ProcessMgr.Get(name)
			if err := result.ProcessMgr.KillProcessGroup(name); err != nil {
				slog.Warn("cleanup: kill process group failed", "service", name, "error", err)
			}
			if proc != nil {
				reapDetachedProcess(proc, 2*time.Second)
			}
			// Unregister 同时删除 PID 文件，避免下次启动 ReapOrphans 误杀已退出的服务。
			result.ProcessMgr.Unregister(name)
			unlock()
		}
	}

	// 3. 停止 watcher（关闭 fsnotify + debouncer）。
	if result.Watcher != nil {
		result.Watcher.Stop()
	}

	// 4. 关闭所有服务日志器（锁内摘出，锁外 Close 避免阻塞并发读取并记录错误，C-01-01）。
	b.loggersMu.Lock()
	toClose := make([]*logging.ServiceLogger, 0, len(result.Loggers))
	for name, logger := range result.Loggers {
		if logger != nil {
			toClose = append(toClose, logger)
		}
		delete(result.Loggers, name)
	}
	b.loggersMu.Unlock()
	for _, logger := range toClose {
		if cerr := logger.Close(); cerr != nil {
			slog.Warn("cleanup: close service logger failed", "error", cerr)
		}
	}
	// 生产路径（Runtime 非 nil）日志器统一注册在 ServiceRuntime 而非 result.Loggers，
	// 遗漏此路径会导致管道 FD、读取 goroutine 与 Hub 句柄泄漏。
	// 委托给 ServiceRuntime 的统一归口实现（与 SetLogger/CloseLogger 同一把锁，天然幂等）。
	if b.cfg.Runtime != nil {
		b.cfg.Runtime.CloseAllLoggers()
	}
}

// isAutostart 判断服务是否自动启动
// REQ-F-034: autostart 为 nil 或 true → true，false → false
func isAutostart(svc *config.ServiceConfig) bool {
	return svc.Autostart == nil || *svc.Autostart
}

// BuildRestartEngine 根据服务配置和全局默认值构建重启策略引擎
// REQ-F-008: 服务级 restart 配置覆盖全局默认
// 导出以供 API 路径（CoreServiceOperator）复用
func BuildRestartEngine(cfg *config.Config, svcConfig *config.ServiceConfig) *RestartEngine {
	// 全局默认值
	var policy RestartPolicy = RestartAlways
	backoffMs := 1000
	maxBackoffMs := 30000
	multiplier := 2
	maxRetries := 0 // 0 = 不限制
	resetAfterSeconds := 300

	// 应用全局默认值
	if cfg != nil {
		d := cfg.Defaults.Restart
		if d.Policy != "" {
			policy = RestartPolicy(d.Policy)
		}
		if d.BackoffMs != nil {
			backoffMs = *d.BackoffMs
		}
		if d.MaxBackoffMs != nil {
			maxBackoffMs = *d.MaxBackoffMs
		}
		if d.Multiplier != nil {
			multiplier = *d.Multiplier
		}
		if d.MaxRetries != nil {
			maxRetries = *d.MaxRetries
		}
		if d.ResetAfterSeconds != nil {
			resetAfterSeconds = *d.ResetAfterSeconds
		}
	}

	// 服务级配置覆盖全局默认（A-02-1：按指针非 nil 判断，允许显式 0 覆盖；R-01-01：svcConfig==nil 时返回默认非 nil 引擎）
	if svcConfig != nil && svcConfig.Restart != nil {
		r := svcConfig.Restart
		if r.Policy != "" {
			policy = RestartPolicy(r.Policy)
		}
		if r.BackoffMs != nil {
			backoffMs = *r.BackoffMs
		}
		if r.MaxBackoffMs != nil {
			maxBackoffMs = *r.MaxBackoffMs
		}
		if r.Multiplier != nil {
			multiplier = *r.Multiplier
		}
		if r.MaxRetries != nil {
			maxRetries = *r.MaxRetries
		}
		if r.ResetAfterSeconds != nil {
			resetAfterSeconds = *r.ResetAfterSeconds
		}
	}

	return NewRestartEngine(policy, backoffMs, maxBackoffMs, multiplier, maxRetries, resetAfterSeconds)
}

// writeServiceLog 向服务日志文件写入自定义消息
func (b *Bootstrap) writeServiceLog(name string, level, message string) {
	if b.cfg.Runtime != nil {
		if rtLogger := b.cfg.Runtime.GetLogger(name); rtLogger != nil {
			rtLogger.WriteLine(level, message)
			return
		}
	}
	b.loggersMu.RLock()
	logger, ok := b.result.Loggers[name]
	cachedEnabled, hasCached := b.serviceLogEnabled[name]
	b.loggersMu.RUnlock()
	if ok {
		logger.WriteLine(level, message)
		return
	}
	// 没有 ServiceLogger 实例时，仍须尊重服务的 logging.enabled 策略（避免启动失败创建多余文件）
	enabled := true
	if hasCached {
		enabled = cachedEnabled
	} else if _, snapDisc, _ := b.currentSnapshot(); snapDisc != nil {
		if svcEntry, exists := snapDisc.Services[name]; exists && svcEntry.Config != nil && svcEntry.Config.Logging != nil && svcEntry.Config.Logging.Enabled != nil {
			enabled = *svcEntry.Config.Logging.Enabled
		}
	}
	if !enabled {
		return
	}
	if b.cfg.LogHub != nil {
		formatted := fmt.Sprintf("[%s] [%s] %s\n", time.Now().Format(time.RFC3339Nano), level, message)
		if werr := b.cfg.LogHub.WriteServiceLine(name, []byte(formatted)); werr != nil {
			slog.Error("write service log line via hub failed", "service", name, "error", werr)
		}
		return
	}
	logBaseDir := filepath.Join(b.cfg.LogDir, "services")
	logger, err := logging.NewServiceLoggerWithEnabled(name, logBaseDir, 0, 0, true)
	if err != nil {
		slog.Error("create service logger for error message failed", "service", name, "error", err)
		return
	}
	logger.WriteLine(level, message)
	if cerr := logger.Close(); cerr != nil {
		slog.Warn("close temp service logger failed", "service", name, "error", cerr)
	}
}

// detachServiceLoggers 零阻塞摘除 Runtime 与 Bootstrap 持有的指定服务日志器，返回锁外去重关闭闭包。
func (b *Bootstrap) detachServiceLoggers(name string) func() {
	if b == nil {
		return func() {}
	}
	var rtLogger *logging.ServiceLogger
	if b.cfg.Runtime != nil {
		rtLogger = b.cfg.Runtime.DetachLogger(name)
	}
	var bsLogger *logging.ServiceLogger
	b.loggersMu.Lock()
	if b.result != nil && b.result.Loggers != nil {
		bsLogger = b.result.Loggers[name]
		delete(b.result.Loggers, name)
	}
	b.loggersMu.Unlock()
	return func() {
		if rtLogger != nil {
			if cerr := rtLogger.Close(); cerr != nil {
				slog.Warn("close service logger failed", "service", name, "error", cerr)
			}
		}
		if bsLogger != nil && bsLogger != rtLogger {
			if cerr := bsLogger.Close(); cerr != nil {
				slog.Warn("close bootstrap service logger failed", "service", name, "error", cerr)
			}
		}
	}
}

// CloseServiceLogger 关闭并移除 Bootstrap 持有的指定服务日志器（供热重载卸载清理使用）。
func (b *Bootstrap) CloseServiceLogger(name string) {
	b.detachServiceLoggers(name)()
}

// superviseService 监督单个服务的进程，处理退出后的自动重启
// REQ-F-006: 每个服务一个专属 Wait goroutine（避免僵尸进程）
// REQ-F-008: 进程意外退出时按 restart policy 自动重启
// M-04-001/TD-003 修复：抽取共享 RunSupervisor，此处为薄包装
func (b *Bootstrap) superviseService(ctx context.Context, name string, svcEntry *watch.ServiceEntry, sm *StateMachine, proc *Process, engine *RestartEngine) {
	callbacks := SupervisorCallbacks{
		AcquireLifecycleLock: b.cfg.LifecycleLocks.Lock,
		WriteServiceLog:      b.writeServiceLog,
		PublishEvent:         b.cfg.EventPublisher,
		OnFailure: func(fCtx context.Context, n string, exitCode, signal, restartCount, pid int) {
			if b.cfg.OnServiceFailure != nil {
				// 原行为：用 context.Background()，OnFailure 不受 supervisor ctx 影响
				b.cfg.OnServiceFailure(context.Background(), n, exitCode, signal, restartCount, pid)
			}
		},
		BaseDir: b.cfg.BaseDir,
		GetLaunchContext: func() ([]string, *config.RuntimeRegistry, map[string]*watch.SystemEntry) {
			c, d, r := b.currentSnapshot()
			var ef []string
			if c != nil {
				ef = c.EnvFiles
			}
			var sys map[string]*watch.SystemEntry
			if d != nil {
				sys = d.SystemsSnapshot()
			}
			return ef, r, sys
		},
		GetServiceEntry: func(n string) *watch.ServiceEntry {
			_, d, _ := b.currentSnapshot()
			if d != nil {
				return d.Services[n]
			}
			return nil
		},
		BuildEnv: func(n string) []string {
			c, _, _ := b.currentSnapshot()
			var ef []string
			if c != nil {
				ef = c.EnvFiles
			}
			return BuildServiceProcessEnv(b.cfg.BaseDir, n, ef)
		},
		RegisterProcess: func(n string, p *Process) {
			b.result.ProcessMgr.Register(n, p)
		},
		GetProcess: func(n string) (*Process, bool) {
			if b.result == nil || b.result.ProcessMgr == nil {
				return nil, false
			}
			return b.result.ProcessMgr.Get(n)
		},
		UnregisterProcess: func(n string, p *Process) bool {
			return b.result != nil && b.result.ProcessMgr != nil && b.result.ProcessMgr.UnregisterIfMatch(n, p)
		},
		DetachLogger: b.detachServiceLoggers,
		CloseLogger: func(n string) {
			b.CloseServiceLogger(n)
		},
		RebuildLogger: b.rebuildLogger,
		RecordRestartHistory: func(n string, pid int) {
			if b.cfg.Runtime != nil && b.cfg.Runtime.History != nil {
				b.cfg.Runtime.History.RecordStart(n, pid)
			}
		},
		RecordDeathHistory: func(n string, pid int, exitCode int, duration int64) {
			if b.cfg.Runtime != nil && b.cfg.Runtime.History != nil {
				b.cfg.Runtime.History.RecordDeath(n, pid, exitCode, duration)
			}
		},
		SpawnNextSupervisor: func(n string, entry *watch.ServiceEntry, s *StateMachine,
			p *Process, e *RestartEngine) context.Context {
			newCtx, newCancel := context.WithCancel(context.Background())
			if b.cfg.Runtime != nil {
				b.cfg.Runtime.SetCancelFunc(n, newCancel)
			}
			b.cancelFuncsMu.Lock()
			b.result.CancelFuncs[n] = newCancel
			b.cancelFuncsMu.Unlock()
			go b.superviseService(newCtx, n, entry, s, p, e)
			// 返回新世代 newCtx，确保后续 StopService / CancelAndDelete 可即时取消新实例的 readiness 检查
			return newCtx
		},
		OnDependable: func(_ context.Context, n string) {
			b.notifyDependable(n)
		},
		OnCrashRestart: b.cfg.OnServiceCrashRestart,
		RunReadiness: func(rCtx context.Context, n string, entry *watch.ServiceEntry,
			s *StateMachine, p *Process, pre ReadinessChecker) error {
			// 构建工作目录、环境变量与可选隔离规格
			c, d, r := b.currentSnapshot()
			var ef []string
			if c != nil {
				ef = c.EnvFiles
			}
			var sys map[string]*watch.SystemEntry
			if d != nil {
				sys = d.SystemsSnapshot()
			}
			workdir := ResolveWorkdir(entry.Config, entry)
			var env []string
			var isolation *nsenter.IsolationSpec
			if entry.Config.System != "" || len(entry.Config.Mounts) > 0 {
				spec, isoEnv, err := BuildServiceIsolationSpec(ServiceLaunchOptions{
					BaseDir:         b.cfg.BaseDir,
					ServiceEntry:    entry,
					EnvFiles:        ef,
					RuntimeRegistry: r,
					Systems:         sys,
				})
				if err != nil {
					// H-06-001 修复：严禁吞错降级宿主机执行 script readiness（fail-closed）
					slog.Error("build service isolation spec failed on restart readiness, aborting", "service", n, "error", err)
					b.cleanupFailedReadiness(n, s, p, "isolation spec error on restart readiness")
					return fmt.Errorf("build isolation spec for %s: %w", n, err)
				}
				isolation = spec
				env = isoEnv
			}
			if env == nil {
				env = BuildServiceProcessEnv(b.cfg.BaseDir, n, ef)
			}
			// 返回 error，供 RunSupervisor 区分进程退出 vs 超时
			return b.checkReadiness(rCtx, n, entry.Config.Readiness, s, p, engine, pre, workdir, env, filepath.Dir(entry.ConfigPath), isolation)
		},
		Source: "cli",
	}

	RunSupervisor(ctx, name, svcEntry, sm, proc, engine, callbacks)
}

// cleanupFailedReadiness 两段式统一清理 readiness 创建失败/超时/隔离构建失败后的进程与资源（C-04-001 / H-06-001 / B-01-01）。
// Phase A 短持 LifecycleLocks[name]（零 Wait / 零 logger.Close）：归属门控 UnregisterIfMatch → 取消 ctx → 摘除 logger → 转 failed → 非阻塞 SIGKILL → 解锁；
// Phase B 锁外仅操作局部变量 proc 与 detachedLoggers：有界 Wait 回收僵尸并关闭旧日志器。
func (b *Bootstrap) cleanupFailedReadiness(name string, sm *StateMachine, proc *Process, reason string) {
	if proc == nil {
		return
	}

	// Phase A：短锁解绑 + 状态转移 + 非阻塞强杀
	unlock := b.cfg.LifecycleLocks.Lock(name)
	if b.result != nil && b.result.ProcessMgr != nil {
		if !b.result.ProcessMgr.UnregisterIfMatch(name, proc) {
			unlock()
			return
		}
	}
	if b.cfg.Runtime != nil {
		b.cfg.Runtime.CancelAndDelete(name)
	}
	var bsCancel context.CancelFunc
	if b.result != nil && b.result.CancelFuncs != nil {
		b.cancelFuncsMu.Lock()
		if cancel, exists := b.result.CancelFuncs[name]; exists {
			bsCancel = cancel
			delete(b.result.CancelFuncs, name)
		}
		b.cancelFuncsMu.Unlock()
	}
	if bsCancel != nil {
		bsCancel()
	}
	closeDetached := b.detachServiceLoggers(name)
	if sm != nil {
		sm.Transition(EventReadinessTimeout)
	}
	if err := proc.KillProcessGroup(); err != nil && !errors.Is(err, syscall.ESRCH) {
		slog.Warn("KillProcessGroup failed", "reason", reason, "service", name, "error", err)
	}
	unlock()

	// Phase B：锁外有界回收进程并关闭摘除的旧日志器
	reapDetachedProcess(proc, 3*time.Second)
	UnregisterManagedPID(proc.PID())
	closeDetached()
}

// UpdateServiceLoggers 热重载时原地更新由 Bootstrap 启动的运行中服务日志开关与轮转参数（NEW-02）。
func (b *Bootstrap) UpdateServiceLoggers(discovery *watch.DiscoveryResult) {
	if b == nil || b.result == nil || discovery == nil {
		return
	}
	if b.cfg.Runtime != nil {
		b.cfg.Runtime.UpdateServiceLoggers(discovery)
	}
	b.loggersMu.Lock()
	if b.serviceLogEnabled == nil {
		b.serviceLogEnabled = make(map[string]bool)
	}
	for name, svcEntry := range discovery.Services {
		if svcEntry == nil || svcEntry.Config == nil {
			continue
		}
		logEnabled := svcEntry.Config.Logging == nil || svcEntry.Config.Logging.Enabled == nil || *svcEntry.Config.Logging.Enabled
		b.serviceLogEnabled[name] = logEnabled
	}
	loggers := make(map[string]*logging.ServiceLogger, len(b.result.Loggers))
	for name, l := range b.result.Loggers {
		loggers[name] = l
	}
	b.loggersMu.Unlock()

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
}

// rebuildLogger 关闭旧日志器，创建并启动新日志器（NEW-02：尊重最新的 logging.enabled 策略）。
// M-04-001 修复：从 superviseService 中提取为独立方法
func (b *Bootstrap) rebuildLogger(name string, newProc *Process, maxSizeMB, maxFiles int) {
	logBaseDir := filepath.Join(b.cfg.LogDir, "services")
	b.loggersMu.Lock()
	logEnabled, hasCached := b.serviceLogEnabled[name]
	if !hasCached {
		logEnabled = true
	}
	oldLogger := b.result.Loggers[name]
	delete(b.result.Loggers, name)
	b.loggersMu.Unlock()

	if !hasCached {
		if _, discSnap, _ := b.currentSnapshot(); discSnap != nil {
			if svcEntry, ok := discSnap.Services[name]; ok && svcEntry != nil && svcEntry.Config != nil && svcEntry.Config.Logging != nil && svcEntry.Config.Logging.Enabled != nil {
				logEnabled = *svcEntry.Config.Logging.Enabled
			}
		}
	}
	if b.cfg.Runtime != nil {
		if rtLogger := b.cfg.Runtime.GetLogger(name); rtLogger != nil {
			logEnabled = rtLogger.IsEnabled()
		}
		b.cfg.Runtime.CloseLogger(name)
	}
	if oldLogger != nil {
		if closeErr := oldLogger.Close(); closeErr != nil {
			slog.Warn("close old service logger failed on restart",
				"service", name, "error", closeErr)
		}
	}
	var newLogger *logging.ServiceLogger
	var loggerErr error
	if b.cfg.LogHub != nil {
		newLogger, loggerErr = logging.NewServiceLoggerWithHub(b.cfg.LogHub, name, maxSizeMB, maxFiles, logEnabled)
	} else {
		newLogger, loggerErr = logging.NewServiceLoggerWithEnabled(name, logBaseDir, maxSizeMB, maxFiles, logEnabled)
	}
	if loggerErr != nil {
		slog.Error("create service logger failed on restart",
			"service", name, "error", loggerErr)
		DrainProcessPipes(newProc)
	} else {
		newLogger.SetNotifySink(b.cfg.NotifySink)
		newLogger.Start(newProc.StdoutPipe(), newProc.StderrPipe())
		if b.cfg.Runtime != nil {
			b.cfg.Runtime.SetLogger(name, newLogger)
		} else {
			b.loggersMu.Lock()
			b.result.Loggers[name] = newLogger
			b.loggersMu.Unlock()
		}
	}
}

// reapDetachedProcess 在 abort/Cleanup 路径中有界等待已杀进程退出，回收僵尸并注销 managedPIDSet（A-13-1 修复）。
func reapDetachedProcess(proc *Process, timeout time.Duration) {
	if proc == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		proc.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		slog.Warn("reapDetachedProcess timed out waiting for process exit",
			"pid", proc.PID(), "timeout", timeout)
		UnregisterManagedPID(proc.PID())
	}
}
