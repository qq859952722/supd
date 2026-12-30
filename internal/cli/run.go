package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/supdorg/supd/internal/api"
	"github.com/supdorg/supd/internal/archive"
	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/extension"
	"github.com/supdorg/supd/internal/guard"
	"github.com/supdorg/supd/internal/logging"
	"github.com/supdorg/supd/internal/notification"
	"github.com/supdorg/supd/internal/store"
	"github.com/supdorg/supd/internal/system"
	"github.com/supdorg/supd/internal/watch"
)

// REQ-F-039: run 命令 — 启动监督器
var (
	runListen   string
	runLogLevel string
	runNoPID1   bool
)

var runCmd = &cobra.Command{
	Use:   "run",
	Short: "启动 supd 监督器",
	Args:  maximumNArgs(0),
	Long:  "启动 supd 进程监督器。若工作目录不存在，自动调用 init 流程。",
	Example: `  # 启动监督器（使用默认工作目录与默认监听 :7979）
  supd run

  # 指定工作目录与监听地址
  supd --workdir /path/to/workdir run --listen :9090

  # 指定日志级别（debug/info/warn/error）
  supd run --log-level debug

  # 作为 systemd 服务运行时禁用 PID1 模式（Docker 容器中不要使用）
  supd run --no-pid1`,
	RunE: runRun,
}

func init() {
	runCmd.Flags().StringVar(&runListen, "listen", "", "指定监听地址 (如 :7979)")
	runCmd.Flags().StringVar(&runLogLevel, "log-level", "", "日志级别 (debug/info/warn/error)")
	runCmd.Flags().BoolVar(&runNoPID1, "no-pid1", false,
		"不启用 PID1 模式（仅适用于 systemd 服务场景，Docker 容器中禁用）")
}

// runRun 执行 run 命令
// REQ-F-039: 启动监督器，若工作目录不存在自动调用 init 流程
func runRun(cmd *cobra.Command, args []string) error {
	// 设置默认时区：优先使用 TZ 环境变量，未设置时默认 Asia/Shanghai。
	// 影响日志时间戳（slog handler 与手动 time.Now().Format）和所有 time.Now() 调用。
	tz := os.Getenv("TZ")
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	if loc, err := time.LoadLocation(tz); err == nil {
		time.Local = loc
	}
	if tz != "Asia/Shanghai" {
		// F-05-001 修复：明确提示双时区语义（cron 调度与 SUPD_TRIGGER_TIME 按规格固定 Asia/Shanghai）
		slog.Info("时区配置提示：日志使用自定义 TZ，但 cron 调度与 SUPD_TRIGGER_TIME 固定为 Asia/Shanghai", "tz", tz)
	}

	dir := getWorkDir()
	cfgPath := getConfigPath()

	// 若工作目录或配置文件不存在，自动调用 init 流程
	// REQ-F-039: 若工作目录不存在，自动调用init流程
	// Docker 场景：/etc/supd 目录可能已由镜像创建（含 runtimes/），但 config.yaml 缺失
	_, dirErr := os.Stat(dir)
	_, cfgErr := os.Stat(cfgPath)
	if os.IsNotExist(dirErr) || os.IsNotExist(cfgErr) {
		if os.IsNotExist(dirErr) {
			infof("工作目录 %s 不存在，自动初始化...", dir)
		} else {
			infof("配置文件 %s 不存在，自动初始化...", cfgPath)
		}
		if err := runInit(cmd, args); err != nil {
			return fmt.Errorf("自动初始化失败: %w", err)
		}
	}

	// A-13-EX-1 修复：获取基于工作目录的排他单实例文件锁，防止同 baseDir 双实例互相误杀受管服务
	releaseInstanceLock, err := core.AcquireInstanceLock(dir)
	if err != nil {
		return fmt.Errorf("获取单实例锁失败: %w", err)
	}
	defer releaseInstanceLock()

	// H-05-1 修复：收紧存量 config.yaml 权限至 0600，防止含明文 auth_token 被同机其他用户读取
	if info, statErr := os.Stat(cfgPath); statErr == nil && info.Mode().Perm()&0077 != 0 {
		if chmodErr := os.Chmod(cfgPath, 0600); chmodErr != nil {
			slog.Warn("收紧 config.yaml 权限至 0600 失败", "path", cfgPath, "error", chmodErr)
		}
	}

	// D-06-3 修复：启动期清理 os.TempDir() 中超过 1 小时的历史 multipart-* 泄漏临时文件
	cleanupStaleMultipartTempFiles(time.Hour)

	// 前台运行
	infof("supd 启动中...")
	verbosef("工作目录: %s", dir)
	verbosef("配置文件: %s", cfgPath)

	// Step 1: 加载配置
	// REQ-F-033: 解析失败则拒绝启动
	cfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		return fmt.Errorf("加载配置失败: %w", err)
	}
	if runListen != "" {
		cfg.Settings.HTTPListen = runListen
		verbosef("监听地址: %s", runListen)
	}
	if runLogLevel != "" {
		cfg.Settings.LogLevel = runLogLevel
		verbosef("日志级别: %s", runLogLevel)
	}

	// Step 2: PID1 模式
	// REQ-F-012: 作为 PID1 运行时设置 CHILD_SUBREAPER
	if err := core.SetupPID1IfNeeded(runNoPID1); err != nil {
		slog.Warn("PID1 模式设置失败", "error", err)
	}
	// P1-007: 显式记录 PID 1 模式状态，便于 Docker 场景调试
	if core.IsPID1() && !runNoPID1 {
		slog.Info("以 PID 1 模式运行",
			"subreaper", "enabled",
			"zombie_reaper", "enabled",
			"note", "Docker 容器场景")
	} else if runNoPID1 {
		slog.Info("PID 1 模式已禁用（--no-pid1）",
			"note", "适用于 systemd 场景，Docker 容器中不建议使用")
		verbosef("PID1 模式: 已禁用")
	} else {
		slog.Info("以非 PID 1 模式运行",
			"note", "由父进程（如 systemd）管理生命周期")
	}

	// Step 3: 在 Bootstrap 前接管退出信号，使启动期也能进入正常关机流程。
	signalCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stopSignals()
	ctx, cancel := context.WithCancel(signalCtx)
	defer cancel()
	lifecycleLocks := core.NewLifecycleLocks()

	// Step 4: 运行 Bootstrap（11步启动流程）
	// REQ-F-033, REQ-F-034: supd 启动流程
	logDir := os.Getenv("SUPD_LOG_DIR")
	if logDir == "" {
		logDir = "/var/log/supd"
	}
	// K-04-001 修复：启动期校验 log_dir 存在性/可写性，避免运行时才发现权限问题
	if err := validateLogDir(logDir); err != nil {
		return fmt.Errorf("log_dir %q 校验失败: %w", logDir, err)
	}

	// REQ-2.9.7: 事件环形缓冲200条（在Bootstrap之前创建，以便注入EventPublisher）
	eventRing := api.NewEventRingBuffer(api.DefaultEventRingCapacity)
	// P-03-01 修复：events.log 落盘（HD-10 格式 {time,type,payload}），打开失败仅告警降级内存环
	// 五轮 #7 修复：用 sync.OnceFunc 控制关闭时机——顶部 defer 仅兜底启动早退，正常关机显式按 LogHub → evWriter → CloseSupdLogger 顺序关闭
	var evWriter *logging.RotatingLogWriter
	if w, err := logging.NewRotatingLogWriter(filepath.Join(logDir, "events.log"), cfg.Settings.LogMaxSizeMB, cfg.Settings.LogMaxFiles); err == nil {
		evWriter = w
		eventRing.SetEventLogger(evWriter)
	} else {
		slog.Warn("初始化 events.log 失败，降级为仅内存缓冲", "error", err)
	}
	closeEvWriter := sync.OnceFunc(func() {
		if evWriter != nil {
			if cerr := evWriter.Close(); cerr != nil {
				slog.Warn("关闭 events.log 失败", "error", cerr)
			}
		}
	})
	defer closeEvWriter()
	// R-02-001 修复：启动期清理残留虚拟系统 staging 目录
	if sysEntries, rerr := os.ReadDir(filepath.Join(dir, "systems")); rerr == nil {
		for _, e := range sysEntries {
			if e.IsDir() && strings.HasPrefix(e.Name(), ".staging-") {
				p := filepath.Join(dir, "systems", e.Name())
				slog.Warn("清理残留虚拟系统导入 staging 目录", "path", p)
				_ = os.RemoveAll(p)
			}
		}
	}
	// R-02-002 修复：启动期扫描历史遗留服务 data 备份目录并告警
	if svcEntries, rerr := os.ReadDir(filepath.Join(dir, "services")); rerr == nil {
		for _, e := range svcEntries {
			if e.IsDir() && strings.HasPrefix(e.Name(), ".data-preserve-") {
				slog.Warn("发现遗留服务 data 备份目录，请人工确认恢复", "path", filepath.Join(dir, "services", e.Name()))
			}
		}
	}

	// REQ-D-004: 在 Bootstrap 之前创建 Executor/Dispatcher/LifecycleTriggers
	// 以便在服务启动时触发 service_lifecycle 扩展
	hardLimit := cfg.Settings.ExtensionHardLimitSeconds
	if hardLimit <= 0 {
		hardLimit = config.ExtensionHardLimitSeconds // O-05-001 修复：使用常量替代字面量 1800
	}
	// K-04-3：启动加载确认采用主配置后，显式注入进程级扩展硬上限
	config.SetExtensionHardLimit(hardLimit)
	// G-01-EX-01 / G-02-01 修复：将 ServiceLogHub 与 RunLogHub 前置至 NewExecutor 之前并注入
	svcLogHub := logging.NewServiceLogHub(filepath.Join(logDir, "services"))
	runLogHub := logging.NewRunLogHub()
	closeLogHub := sync.OnceFunc(func() {
		if cerr := svcLogHub.CloseAll(); cerr != nil {
			slog.Warn("关闭 ServiceLogHub 失败", "error", cerr)
		}
	})
	defer closeLogHub()
	executor := extension.NewExecutor(logDir, dir)
	executor.SetLogHubs(svcLogHub, runLogHub)
	if cfg.Settings.ExtensionDefaultTimeoutSeconds > 0 {
		executor.SetDefaultTimeoutSeconds(cfg.Settings.ExtensionDefaultTimeoutSeconds)
	}
	dispatcher := extension.NewDispatcher(executor, dir, logDir, hardLimit)
	dispatcher.SetGlobalEnvFiles(cfg.EnvFiles)
	// P-03-001 修复：给 dispatcher 注入事件发布器，发布扩展执行相关事件
	dispatcher.SetEventPublisher(eventRing)

	// 预扫描 Discovery，供 LifecycleTrigger 在 Bootstrap 期间使用
	preDiscovery := watch.NewDiscovery(dir, logDir, cfg.ExtensionDirs...).Scan()
	// REQ-F-028: 提前设置运行时配置，确保 Bootstrap 启动期间的 pre_start 生命周期扩展能解析自定义运行时
	dispatcher.SetRuntimes(cfg.Runtimes, preDiscovery.Runtimes)
	serviceLifecycleTrigger := extension.NewServiceLifecycleTrigger(dispatcher, preDiscovery)
	supdLifecycleTrigger := extension.NewSupdLifecycleTrigger(dispatcher, preDiscovery)

	// 提前创建 TaskManager 并注入给两个 LifecycleTrigger
	// 关键：必须在 Bootstrap.Run 之前注入，因为 Bootstrap 启动 autostart 服务时会触发
	// service_lifecycle:pre_start/post_ready 和 supd_lifecycle:pre_start/post_ready 回调，
	// 此时需要 taskMgr 已就绪才能记录执行历史
	// 与 CronScheduler.SetTaskManager 保持一致的模式（参考 cron_scheduler.go）
	retentionDays := cfg.Settings.RunHistoryRetentionSeconds / 86400
	if retentionDays <= 0 {
		retentionDays = extension.DefaultTaskRetentionDays
	}
	taskMgr := extension.NewTaskManager(retentionDays) // REQ-F-020: 默认7天保留
	dispatcher.SetTaskManager(taskMgr)
	// A-10-3 修复：超期任务从内存历史淘汰时同步清理对应磁盘 .log 文件（§2.2.16）
	// 注意：extension_log.go 中服务级与全局扩展均统一落盘于 <logDir>/extensions/<ext>/<runID>.log
	taskMgr.SetOnEvict(func(r *extension.RunResult) {
		if r == nil || r.RunID == "" || r.ExtensionName == "" {
			return
		}
		logPath := filepath.Join(logDir, "extensions", r.ExtensionName, r.RunID+".log")
		_ = os.Remove(logPath)
	})
	// N-03-001 修复：关联 ConcurrencyManager，使 CancelRun 能实际终止任务
	taskMgr.SetConcurrencyManager(dispatcher.GetConcurrencyManager())
	serviceLifecycleTrigger.SetTaskManager(taskMgr)
	supdLifecycleTrigger.SetTaskManager(taskMgr)

	// A-06-EX-01 修复：将 dbStore、notifyRouter、historyStore 与 ServiceRuntime 前置到 bootstrap.Run 之前，
	// 确保启动期 autostart 服务天然享有 NotifySink、HistoryRecorder 与统一日志中心。
	dbStore, err := store.Open(dir)
	if err != nil {
		return fmt.Errorf("打开存储失败 (%s): %w", filepath.Join(dir, "data", "supd.db"), err)
	}
	notifyRouter := notification.NewRouter(dbStore)
	executor.SetNotifySink(notifyRouter)
	historyStore := api.NewServiceHistoryStore()
	rt := core.NewServiceRuntime(dir, logDir, lifecycleLocks, nil, svcLogHub, core.RuntimeHooks{
		OnPublishEvent: eventRing,
	})
	rt.History = historyStore

	bsCfg := core.BootstrapConfig{
		ConfigPath:     cfgPath,
		BaseDir:        dir,
		LogDir:         logDir,
		NoPID1:         runNoPID1,
		HTTPListen:     runListen,
		LogLevel:       runLogLevel,
		EventPublisher: eventRing, // BUG-02: 将 EventRingBuffer 注入 Bootstrap
		LifecycleLocks: lifecycleLocks,
		LogHub:         svcLogHub,
		Runtime:        rt,
		NotifySink:     notifyRouter,
		Runtimes:       cfg.Runtimes, // REQ-F-028: 运行时配置来源
		// REQ-D-004: 生命周期回调
		OnServicePreStart: func(ctx context.Context, serviceName string) {
			serviceLifecycleTrigger.OnPreStart(ctx, serviceName)
		},
		OnServicePostReady: func(ctx context.Context, serviceName string, servicePID int) {
			serviceLifecycleTrigger.OnPostReady(ctx, serviceName, servicePID)
		},
		OnServiceFailure: func(ctx context.Context, serviceName string, exitCode, signal, restartCount, servicePID int) {
			serviceLifecycleTrigger.OnFailure(ctx, serviceName, exitCode, signal, restartCount, servicePID)
		},
		OnSupdPreStart: func(ctx context.Context) {
			supdLifecycleTrigger.OnPreStart(ctx)
		},
	}
	var orphanGuardRef atomic.Pointer[guard.OrphanGuard]
	bsCfg.OnServiceCrashRestart = func(serviceName string) {
		if og := orphanGuardRef.Load(); og != nil {
			go og.CleanupForService(context.Background(), serviceName)
		}
	}
	// R-03-001 修复：Docker bind mount 挂载宿主机 ./etc:/etc/supd 会遮盖镜像预置的 /etc/supd/runtimes/tjs 符号链接，
	// 启动前若宿主机/容器存在 /usr/local/bin/tjs 且 <baseDir>/runtimes/tjs 缺失，则自动补建软链接（只读挂载时静默跳过）。
	ensureBuiltinTjsLink(dir)
	// 在 discovery/watcher 启动前恢复被异常中断的目录导入事务。
	api.RecoverInterruptedImports(dir)
	// 规格 §8.5：启动时检测有效用户，非 root 时记录警告并列出受限功能
	if idCaps := config.CapabilitiesFor(os.Geteuid()); !idCaps.IsRoot {
		slog.Warn("以非 root 身份运行 supd，部分能力受限",
			"euid", idCaps.EUID,
			"identity_mode", idCaps.Mode,
			"restricted", idCaps.RestrictedReasons,
		)
	}

	// 提前提升 RLIMIT_NOFILE 与设置 Subreaper，确保 autostart 服务继承高 FD 软限并由 supd 收养启动期孤儿
	core.BumpNoFileLimit()
	// WP1-01：--no-pid1 时严格不调用 PR_SET_CHILD_SUBREAPER（对齐规格 §2.1.9）
	if !runNoPID1 && (cfg.Settings.OrphanGuard.Mode == "enabled" || (cfg.Settings.OrphanGuard.Mode == "auto" && guard.DetectRuntimeEnv().InContainer)) {
		if serr := core.EnsureSubreaper(); serr != nil {
			slog.Warn("设置 PR_SET_CHILD_SUBREAPER 失败", "error", serr)
		}
	} else if runNoPID1 && cfg.Settings.OrphanGuard.Mode == "enabled" {
		slog.Warn("--no-pid1 已启用：跳过 PR_SET_CHILD_SUBREAPER 设置（孤儿收养能力受限）")
	}
	bootstrap := core.NewBootstrap(bsCfg)
	result, err := bootstrap.Run(ctx)
	if err != nil {
		// Bootstrap 失败：调用 Cleanup 取消 supervisor goroutine、杀死已拉起的子进程、
		// 停止 watcher 并关闭日志器与前置 dbStore，避免 goroutine、fd 与孤儿进程泄漏。
		bootstrap.Cleanup()
		_ = dbStore.Close(2 * time.Second)
		return fmt.Errorf("启动失败: %w", err)
	}
	rt.ProcessMgr = result.ProcessMgr
	rt.SeedFromBootstrap(&core.RuntimeSnapshot{
		Config:          result.Config,
		Discovery:       result.Discovery,
		RuntimeRegistry: result.RuntimeRegistry,
	}, result.StateMachines, result.RestartEngines, result.CancelFuncs)

	// 记录非致命错误
	for _, e := range result.Errors {
		slog.Warn("启动警告", "error", e)
	}

	// 启动摘要（第一段）：Bootstrap 完成后打印静态配置信息
	summary := buildStartupSummary(Version, BuildTime, dir, cfgPath, logDir, runNoPID1, cfg, result.Discovery)
	infof("%s", formatStartupSummary(summary))
	logStartupSummary(summary)

	// 操作注册表 + RunGateway + 两阶段 OperationRunner（dbStore/notifyRouter 已前置至 bootstrap.Run 之前）。
	opRegistry := extension.NewOperationRegistry()
	opRegistry.Rebuild(result.Discovery)
	opGateway := extension.NewRunGateway(dispatcher, taskMgr, result.Discovery)
	opRunner := extension.NewOperationRunner(opGateway, dbStore, opRegistry)
	opRunner.SetAppContext(ctx)
	// 重启恢复：将未完成 Execution 标记为中断（执行记录 interrupted_at；run 状态保留原值；
	// 不恢复子进程——supd 重启不恢复子进程）。Runner 内存态由进程重建，无子进程恢复逻辑。
	if rerr := opRunner.RecoverInterruptedExecutions(ctx); rerr != nil {
		slog.Warn("加载未完成操作执行失败", "error", rerr)
	}
	// 保留清理：启动立即执行一次 + 每 10 分钟定时。
	dbStore.StartRetentionLoop(ctx)

	// REQ-D-004: Bootstrap 完成后，用最终 Discovery 更新触发器
	serviceLifecycleTrigger.SetDiscovery(result.Discovery)
	supdLifecycleTrigger.SetDiscovery(result.Discovery)

	// Step 5: 创建并启动 HTTP API 服务器
	// REQ-F-033 Step 8: 启动 HTTP 服务器
	apiServer := api.NewServer(cfg)
	apiServer.SetLogHubs(svcLogHub, runLogHub)
	// 注入操作中心 Provider（registry/runner/store 最小面）。
	apiServer.SetOperationProvider(api.NewCoreOperationProvider(opRegistry, opRunner, dbStore))
	// 注入通知中心 Provider（store 最小面，含 changes epoch/seq）。
	apiServer.SetNotificationProvider(api.NewCoreNotificationProvider(dbStore))
	// 虚拟系统管理 Provider（仅元数据与生命周期，不暴露命令执行接口；读写统一经 ServiceRuntime）
	vsysProvider := &api.CoreVirtualSystemProvider{
		BaseDir:           dir,
		Discovery:         result.Discovery,
		Runtime:           rt,
		ReloadMu:          &applyReloadMu,
		OnUpdateDiscovery: apiServer.UpdateDiscovery,
	}
	apiServer.SetVirtualSystemProvider(vsysProvider)

	// 注册归档解压子进程 PID 追踪
	archive.StartManagedCmd = core.StartManagedCmd
	archive.TrackChildPID = func(pid int) func() {
		core.RegisterManagedPID(pid)
		return func() { core.UnregisterManagedPID(pid) }
	}

	// REQ-F-028: 设置 runtime 别名解析所需的三层来源
	executor.SetRuntimes(cfg.Runtimes, result.Discovery.Runtimes)
	cronScheduler := extension.NewCronScheduler(dispatcher)
	// REQ-D-004: 创建 CronTrigger 并注入 CronScheduler，用于 retry_on_failure 处理
	cronTrigger := extension.NewCronTrigger(cronScheduler)
	cronScheduler.SetCronTrigger(cronTrigger)

	// 将 on_schedule 扩展注册到 CronScheduler
	// REQ-D-004: type: on_schedule — 定时触发
	registerCronJobs(cronScheduler, result.Discovery)

	svcOperator := injectProviders(apiServer, result, cfg, dir, logDir, eventRing, executor, cronScheduler, serviceLifecycleTrigger, supdLifecycleTrigger, dispatcher, taskMgr, ctx, lifecycleLocks, rt, historyStore)
	// NEW-02：打通 Bootstrap 启动的 autostart 服务日志器热更新
	svcOperator.OnUpdateExternalLoggers = bootstrap.UpdateServiceLoggers
	// 服务侧通知接入落库路由（API 启动/重启的服务 stdout ::notify:: 入 store）。
	svcOperator.SetNotifySink(notifyRouter)

	// v0.3.0: 初始化单遍进程快照引擎、容器孤儿治理引擎与低唤醒目录空间防爆盘引擎
	snapEngine := guard.NewProcessSnapshotEngine()
	getGuardServices := func() map[string]guard.ServiceMeta {
		sp, ok := apiServer.StateProvider()
		if !ok {
			return map[string]guard.ServiceMeta{}
		}
		return buildGuardServices(dir, result.ProcessMgr, sp.ListServiceStates())
	}

	orphanGuard := guard.NewOrphanGuard(dir, cfg.Settings.OrphanGuard, snapEngine, guard.OrphanGuardHooks{
		NoPID1:      runNoPID1,
		GetServices: getGuardServices,
		IsExtensionRunning: func(extName, svcName string) bool {
			cm := dispatcher.GetConcurrencyManager()
			return cm != nil && cm.IsExtensionRunning(svcName, extName)
		},
		OnNotify: func(level, content string) {
			notifyRouter.TryEnqueue(notification.PendingNotification{
				Level:      notification.NotifyLevel(level),
				Content:    content,
				TopicKind:  notification.TopicKindSystem,
				SourceType: notification.SrcTypeSystem,
				SourceName: "orphan-guard",
			})
		},
		OnEvent: func(payload map[string]any) {
			if eventRing != nil {
				eventRing.Publish("system_resource_warning", payload)
			}
		},
		OnPersistIgnoreCommand: func(cmd string, add bool) error {
			// 通过 ConfigSettingsProvider 单锁原子持久化白名单并写回 config.yaml（H-07-EX-01）
			if sp, ok := apiServer.SettingsProvider(); ok {
				if csp, ok := sp.(*api.ConfigSettingsProvider); ok {
					return csp.MutateOrphanIgnoreCommands(cmd, add)
				}
				cur := cfg.Settings
				if latest := sp.GetSettings(); latest != nil {
					cur = *latest
				}
				list := append([]string(nil), cur.OrphanGuard.IgnoreCommands...)
				if add {
					exists := false
					for _, item := range list {
						if item == cmd {
							exists = true
							break
						}
					}
					if !exists {
						list = append(list, cmd)
					}
				} else {
					filtered := make([]string, 0, len(list))
					for _, item := range list {
						if item != cmd {
							filtered = append(filtered, item)
						}
					}
					list = filtered
				}
				cur.OrphanGuard.IgnoreCommands = list
				if err := sp.UpdateSettings(&cur); err != nil {
					return err
				}
			}
			return nil
		},
	})

	storageGuard := guard.NewStorageGuard(dir, logDir, cfg.Settings.StorageGuard, snapEngine, guard.StorageGuardHooks{
		GetServices: getGuardServices,
		OnStopService: func(serviceName string) error {
			return svcOperator.StopService(serviceName)
		},
		OnNotify: func(level, content string) {
			notifyRouter.TryEnqueue(notification.PendingNotification{
				Level:      notification.NotifyLevel(level),
				Content:    content,
				TopicKind:  notification.TopicKindSystem,
				SourceType: notification.SrcTypeSystem,
				SourceName: "storage-guard",
			})
		},
		OnEvent: func(payload map[string]any) {
			if eventRing != nil {
				eventRing.Publish("system_resource_warning", payload)
			}
		},
	})

	apiServer.SetGuardEngines(snapEngine, orphanGuard, storageGuard)
	orphanGuardRef.Store(orphanGuard)
	// C-06 / A-14-02：隔离扩展启动时向孤儿治理注册 Mount Namespace inode 血缘
	executor.SetOnIsolatedStart(func(inode uint64, svcName, extName, sysName string) {
		orphanGuard.RegisterMountNSOwner(inode, guard.MountNSOwner{
			Kind:        "extension",
			ServiceName: svcName,
			ExtName:     extName,
			SystemName:  sysName,
		})
	})
	rt.Hooks.OnPreStop = func(pCtx context.Context, svcName string) error {
		pid := 0
		if p, ok := rt.ProcessMgr.GetAlive(svcName); ok {
			pid = p.PID()
		}
		serviceLifecycleTrigger.OnPreStop(pCtx, svcName, pid)
		return nil
	}
	rt.Hooks.OnAfterStop = func(pCtx context.Context, svcName string) {
		orphanGuard.CleanupForService(pCtx, svcName)
		orphanGuard.NotifyLifecycleEvent("service_stop:" + svcName)
	}
	rt.Hooks.OnServiceUnloaded = func(svcName string) {
		svcOperator.CloseLogger(svcName)
		bootstrap.CloseServiceLogger(svcName)
		storageGuard.ForgetService(svcName)
	}
	vsysProvider.GetOrphanCounts = orphanGuard.OrphansByVirtualSystem
	vsysProvider.OnBeforeSystemDelete = func(sysName string) {
		orphanGuard.CleanupForSystem(context.Background(), sysName)
	}
	svcOperator.OnAfterServiceStop = func(svcName string) {
		orphanGuard.CleanupForService(context.Background(), svcName)
		orphanGuard.NotifyLifecycleEvent("service_stop:" + svcName)
	}
	svcOperator.OnServiceCrashRestart = func(svcName string) {
		go orphanGuard.CleanupForService(context.Background(), svcName)
	}
	// G-05-1 修复：为 Bootstrap 注入依赖恢复通知回调，使 autostart 服务就绪及崩溃重启恢复也能唤醒下游 pending
	if svcOperator.DependencyCoordinator != nil {
		depCoord := svcOperator.DependencyCoordinator
		bootstrap.SetOnServiceDependable(func(name string) {
			depCoord.OnServiceDependable(ctx, name)
		})
	}
	orphanGuard.Start(ctx)
	defer orphanGuard.Stop()
	storageGuard.Start(ctx)
	defer storageGuard.Stop()
	// REQ-F-002: 前端静态文件嵌入（非dev模式）
	webFS := getWebFS()
	if webFS != nil {
		apiServer.SetupStaticFiles(webFS)
	}
	// 在单独的 goroutine 中启动 HTTP 服务器
	go func() {
		if err := apiServer.Start(func(actual string) {
			// 启动摘要（第二段）：HTTP 实际绑定后打印真实监听地址 + 可访问 URL 列表
			urls := enumerateAccessURLs(actual)
			infof("%s", formatListenSummary(actual, urls))
			slog.Info("HTTP 服务器已监听", "addr", actual, "access_urls", urls)
		}); err != nil && !errors.Is(err, http.ErrServerClosed) {
			// P-03-001 修复：优雅关机返回 http.ErrServerClosed 为正常退出，不打 ERROR
			slog.Error("HTTP 服务器异常退出", "error", err)
			cancel()
		}
	}()

	// REQ-D-004, 2.8.1 Step 11: 所有 autostart=true 的服务进入终态后触发 supd_lifecycle:post_ready
	// 异步执行：规格 §2.8.3 要求 Step 8（HTTP）在 Step 11（post_ready）之前；
	// post_ready 扩展失败不阻止 supd 启停（trigger 注释），异步不阻塞主 goroutine，
	// 使启动摘要第二段与"运行中"提示立即可见，无需等待扩展执行完成。
	// dispatcher/taskRecorder/TaskHistory 均有 mutex 保护，异步执行线程安全。
	go supdLifecycleTrigger.OnPostReady(ctx)

	// REQ-D-004: 启动 cron 调度器
	cronScheduler.Start()

	// P-03-001 修复：启动磁盘空间监控 goroutine，磁盘满时发布 system_resource_warning 事件
	// 规格§2.9.7: 14种事件类型包含 system_resource_warning
	go startDiskSpaceMonitor(ctx, logDir, eventRing)

	// Step 6: 信号处理
	// REQ-F-012: PID1 模式下的信号注册
	// REQ-F-013: SIGHUP → 热重载，SIGTERM/SIGINT → 优雅退出
	sigHandler := system.NewSignalHandler()
	sigHandler.StartReloadOnly()
	defer sigHandler.Stop()

	// REQ-F-012 / A-13-1 / A-13-2 修复：无条件创建 ZombieReaper（Stop 幂等），
	// 启动条件以 (IsPID1 && !noPID1) || orphanGuard.IsActive() 为单点真相源，并支持热重载动态启用。
	reaper := system.NewZombieReaper()
	reaper.SetManagedPIDCheck(func(pid int) bool {
		return result.ProcessMgr.HasPID(pid) || core.IsManagedPID(pid)
	})
	defer reaper.Stop()
	if (core.IsPID1() && !runNoPID1) || orphanGuard.IsActive() {
		reaper.Start()
	}

	// 构建 ShutdownCoordinator
	stopConfigs := buildStopConfigs(result)
	graceSeconds := cfg.Settings.ShutdownGraceSeconds
	shutdownCoord := core.NewShutdownCoordinator(
		result.ProcessMgr,
		result.DepGraph,
		result.StateMachines,
		stopConfigs,
		graceSeconds,
	)
	// EX-2 修复：共享 StateMachines 读写锁，消除关机与热重载/API provider 之间的跨锁 Data Race
	if svcOperator != nil && svcOperator.SharedMu != nil {
		shutdownCoord.SetSharedStateMu(svcOperator.SharedMu)
	}
	// REQ-D-004: 注入 supd_lifecycle:pre_shutdown 和 service_lifecycle:pre_stop 回调
	slt := serviceLifecycleTrigger
	sltDeref := slt
	shutdownCoord.SetPreShutdownHook(func(ctx context.Context) error {
		supdLifecycleTrigger.OnPreShutdown(ctx)
		return nil
	})
	shutdownCoord.SetPreStopHook(func(serviceName string, servicePID int) func(context.Context) error {
		trigger := sltDeref
		return func(preCtx context.Context) error {
			// WP1-EX-03：直接继承 StopServiceWithPreStopCtx 传入的 totalCtx（派生自关机 graceCtx 且受 stop.timeout_seconds 约束）
			trigger.OnPreStop(preCtx, serviceName, servicePID)
			return nil
		}
	})
	shutdownCoord.SetDrainingHook(func() {
		apiServer.SetDraining()
		dispatcher.GetConcurrencyManager().MarkDraining()
	})
	shutdownCoord.SetCronStopper(func(ctx context.Context) {
		cronScheduler.Stop(ctx)
	})
	shutdownCoord.SetExtensionWaiter(func(timeout time.Duration) int {
		return dispatcher.GetConcurrencyManager().WaitForAllRunning(timeout)
	})
	shutdownCoord.SetExtensionKiller(executor.KillAllRunning)
	shutdownCoord.SetHTTPStopper(func(ctx context.Context) error {
		return apiServer.Stop(ctx)
	})
	shutdownCoord.SetWatcherStopper(func() {
		if result.Watcher != nil {
			result.Watcher.Stop()
		}
	})
	shutdownCoord.SetLifecycleLockAcquirer(lifecycleLocks.Lock)
	shutdownCoord.SetRuntime(rt)
	shutdownCoord.SetOrphanSweeper(func(sCtx context.Context) {
		orphanGuard.ShutdownSweep(sCtx)
	})

	// Watcher 事件处理 goroutine（SIGHUP 热重载）
	// N-04-01/N-04-02: 传入 lifecycle triggers、cron scheduler、event ring 以便热重载后同步更新
	// N-04-001: 传入 apiServer 以便热重载后更新 providers 的 Discovery 引用
	reloadMgr := watch.NewReloadManager(watch.NewDiscovery(dir, logDir, cfg.ExtensionDirs...))
	apiServer.SetReloadManager(reloadMgr)
	svcOperator.ReloadManager = reloadMgr
	// F-06-001 / R-2 修复：PUT /api/settings 立即通过并发安全 setter 同步关机预算、扩展超时、保留期与运行时映射，
	// 不从 HTTP goroutine 无锁覆写 Bootstrap 使用的 result.Config / result.RuntimeRegistry。
	apiServer.SetConfigUpdatedHook(func(newCfg *config.Config) {
		if newCfg == nil {
			return
		}
		rt.UpdateConfig(newCfg)
		var discRuntimes map[string]string
		if curDisc := svcOperator.GetDiscovery(); curDisc != nil {
			discRuntimes = curDisc.Runtimes
		}
		if shutdownCoord != nil {
			shutdownCoord.SetGraceSeconds(newCfg.Settings.ShutdownGraceSeconds)
		}
		if dispatcher != nil {
			dispatcher.SetGlobalEnvFiles(newCfg.EnvFiles)
			dispatcher.SetRuntimes(newCfg.Runtimes, discRuntimes)
			dispatcher.SetHardLimitSeconds(newCfg.Settings.ExtensionHardLimitSeconds)
			dispatcher.SetDefaultTimeoutSeconds(newCfg.Settings.ExtensionDefaultTimeoutSeconds)
		}
		config.SetExtensionHardLimit(newCfg.Settings.ExtensionHardLimitSeconds)
		if taskMgr != nil && newCfg.Settings.RunHistoryRetentionSeconds > 0 {
			taskMgr.SetRetentionDuration(time.Duration(newCfg.Settings.RunHistoryRetentionSeconds) * time.Second)
		}
		if evWriter != nil {
			evWriter.SetRotation(newCfg.Settings.LogMaxSizeMB, newCfg.Settings.LogMaxFiles)
		}
		if storageGuard != nil {
			storageGuard.NotifyPolicyChanged()
		}
	})
	apiServer.SetReloadCallback(func(source string) *api.ReloadCallbackResult {
		return applyReload(result, dir, logDir, reloadMgr,
			serviceLifecycleTrigger, supdLifecycleTrigger,
			cronScheduler, eventRing, source, apiServer, dispatcher, taskMgr, svcOperator, opRegistry, opGateway, shutdownCoord, orphanGuard, reaper, rt, storageGuard, evWriter)
	})
	go handleWatcherEvents(result.Watcher, reloadMgr, result, dir, logDir,
		serviceLifecycleTrigger, supdLifecycleTrigger, cronScheduler, eventRing, apiServer, dispatcher, taskMgr, svcOperator, opRegistry, opGateway, shutdownCoord, orphanGuard, reaper, rt, storageGuard, evWriter)

	infof("supd 运行中 (按 Ctrl+C 停止)")

	// Step 7: 等待信号
	for {
		select {
		case <-sigHandler.WaitReload():
			// REQ-F-013: SIGHUP 触发配置热重载
			// N-04-01/N-04-02: 通过 applyReload 统一处理，同步更新 triggers/cron 并发送事件
			// N-04-001: 同时更新 API Server providers 的 Discovery 引用
			applyReload(result, dir, logDir, reloadMgr,
				serviceLifecycleTrigger, supdLifecycleTrigger,
				cronScheduler, eventRing, "sighup", apiServer, dispatcher, taskMgr, svcOperator, opRegistry, opGateway, shutdownCoord, orphanGuard, reaper, rt, storageGuard, evWriter)
		case <-ctx.Done():
			infof("收到退出信号或服务器停止，开始退出...")
			goto shutdown
		}
	}

shutdown:

	// Step 8: 优雅退出
	// REQ-F-032: 6步退出流程
	// REQ-F-047: shutdown_grace_seconds 控制关机流程上限
	// P1-002 修复：将整个关机流程纳入单一 shutdown_grace_seconds 预算
	// 规格 §2.8.1: 关机流程总时长 = 服务停止总时长 + 扩展任务等待 30 秒，受此上限约束
	// K-04-1 修复：热重载/设置更新后读取最新的 shutdown_grace_seconds（而非启动期静态 cfg）
	shutdownGraceSeconds := cfg.Settings.ShutdownGraceSeconds
	if sp, ok := apiServer.SettingsProvider(); ok {
		if latest := sp.GetSettings(); latest != nil && latest.ShutdownGraceSeconds > 0 {
			shutdownGraceSeconds = latest.ShutdownGraceSeconds
		}
	}
	if shutdownGraceSeconds <= 0 {
		shutdownGraceSeconds = 30
	}
	graceCtx, graceCancel := context.WithTimeout(context.Background(),
		time.Duration(shutdownGraceSeconds)*time.Second)
	defer graceCancel()

	// ShutdownCoordinator 统一执行：pre_shutdown → draining/cron → 服务 → 扩展 → HTTP → watcher。
	rt.BeginShutdown(graceCtx)
	if err := shutdownCoord.GracefulShutdown(graceCtx); err != nil {
		slog.Error("优雅退出出错", "error", err)
	}
	rt.WaitUnloads(graceCtx)

	// R-02-001 修复：先停止护卫协程（Stop 幂等），确保收尾通知不再写入已关闭的 dbStore
	orphanGuard.Stop()
	storageGuard.Stop()

	// 排空 writer 队列并关闭存储，纳入 shutdown_grace_seconds 剩余预算（A-13-2 修复）。
	if dbStore != nil {
		closeBudget := 10 * time.Second
		if deadline, ok := graceCtx.Deadline(); ok {
			rem := time.Until(deadline)
			if rem <= 0 {
				closeBudget = 500 * time.Millisecond
			} else if rem < closeBudget {
				closeBudget = rem
			}
		}
		if cerr := dbStore.Close(closeBudget); cerr != nil {
			slog.Warn("关闭存储出错", "error", cerr)
		}
	}

	infof("supd 已退出")
	// 五轮 #7 / A-07-EX-01：显式按序关闭 ServiceLogHub → events.log → supd.log，确保最后 64KB 落盘
	closeLogHub()
	closeEvWriter()
	if cerr := logging.CloseSupdLogger(); cerr != nil {
		slog.Warn("关闭 supd.log 失败", "error", cerr)
	}
	return nil
}

// injectProviders 将 BootstrapResult 中的组件注入到 API Server
// REQ-F-033 Step 8: HTTP 服务器依赖注入
// taskMgr 在调用本函数前已创建并注入给 LifecycleTrigger（确保 Bootstrap 阶段触发的回调能记录历史）
func injectProviders(server *api.Server, result *core.BootstrapResult, cfg *config.Config, baseDir string, logDir string, eventRing *api.EventRingBuffer, executor *extension.Executor, cronScheduler *extension.CronScheduler, serviceLifecycleTrigger *extension.ServiceLifecycleTrigger, supdLifecycleTrigger *extension.SupdLifecycleTrigger, dispatcher *extension.Dispatcher, taskMgr *extension.TaskManager, appCtx context.Context, lifecycleLocks *core.LifecycleLocks, rt *core.ServiceRuntime, historyStore *api.ServiceHistoryStore) *api.CoreServiceOperator {
	startTime := time.Now()

	pathValidator := api.NewPathValidator(baseDir)

	// 将 TaskManager 注入 CronScheduler，使 cron 触发的执行能记录到历史
	// LifecycleTrigger 的注入已在 Bootstrap 之前完成（见上方 runRun 函数）
	cronScheduler.SetTaskManager(taskMgr)

	// 创建 CoreServiceOperator，持有引用以设置 cancelFuncs
	// EX-2 修复：StateProvider、ServiceOperator 与热重载共享同一把 RWMutex 保护 StateMachines/RestartEngines
	sharedStateMu := rt.StateMu()
	svcOperator := &api.CoreServiceOperator{
		ProcessMgr:              result.ProcessMgr,
		StateMachines:           result.StateMachines,
		SharedMu:                sharedStateMu,
		Discovery:               result.Discovery,
		Config:                  cfg,
		BaseDir:                 baseDir,
		LogDir:                  logDir,
		ServiceLifecycleTrigger: serviceLifecycleTrigger, // REQ-D-004: 注入 service_lifecycle 触发器
		HistoryStore:            historyStore,
		EventPublisher:          eventRing,             // 修复：API 启动的服务需要发布 service_died/exited 事件
		RestartEngines:          result.RestartEngines, // 修复：共享重启引擎 map
		LifecycleLocks:          lifecycleLocks,
		ConcurrencyMgr:          dispatcher.GetConcurrencyManager(),
		TaskProvider:            &api.CoreTaskProvider{TaskMgr: taskMgr, LogDir: logDir},
		LogHub:                  rt.LogHub,
		Runtime:                 rt,
	}
	// 从 Bootstrap 传递 cancel context（用于停止退避等待中的服务）
	svcOperator.SetCancelFuncs(result.CancelFuncs)
	// 构建依赖恢复协调器：上游就绪后自动拉起因依赖未就绪而停留在 pending 的下游服务。
	// canStart 复用 svcOperator.CanAutoRecover（校验 autostart+pending+依赖终态），
	// start 复用 svcOperator.StartService（与 API/CLI 路径同一启动流程）。
	dependencyCoordinator := core.NewDependencyCoordinator(result.DepGraph, svcOperator.CanAutoRecover, func(ctx context.Context, name string) error {
		return svcOperator.StartService(name)
	})
	svcOperator.DependencyCoordinator = dependencyCoordinator
	dependencyCoordinator.Enable()
	// 启动后补偿扫描：对已在 up/ready 终态的服务触发一次 OnServiceDependable，
	// 唤醒因启动顺序错位而未能在启动期被拉起的 pending 下游服务。
	for name, entry := range result.Discovery.Services {
		if entry.Config == nil {
			continue
		}
		stateMachine := result.StateMachines[name]
		if stateMachine == nil {
			continue
		}
		state := stateMachine.Current()
		if (entry.Config.Readiness == nil && state == core.StateUp) || (entry.Config.Readiness != nil && state == core.StateReady) {
			dependencyCoordinator.OnServiceDependable(appCtx, name)
		}
	}

	server.SetProviders(
		&api.CoreStateProvider{
			SharedMu:       sharedStateMu,
			StateMachines:  result.StateMachines,
			ProcessMgr:     result.ProcessMgr,
			Discovery:      result.Discovery,
			Config:         cfg,
			StartTime:      startTime,
			RestartEngines: result.RestartEngines, // D-05-001 修复：传入重启引擎以获取实际重启次数
			Runtime:        rt,
		},
		svcOperator,
		&api.CoreExtensionProvider{
			Discovery:  result.Discovery,
			Executor:   executor,
			Dispatcher: dispatcher, // A-03-001 修复：on_demand 走 Dispatcher 路径
			TaskMgr:    taskMgr,
			BaseDir:    baseDir,
			AppCtx:     appCtx, // B-04-001 修复：注入 app context 供 on_demand 异步执行
		},
		&api.CoreTaskProvider{
			TaskMgr: taskMgr,
			LogDir:  logDir,
		},
		&api.CoreCronProvider{
			CronScheduler: cronScheduler, // REQ-D-004: CronScheduler 已接入
			Discovery:     result.Discovery,
			TaskMgr:       taskMgr,
		},
		&api.ConfigSettingsProvider{
			Config:  cfg,
			BaseDir: baseDir,
		},
		&api.ConfigRuntimeProvider{
			Config:  cfg,
			BaseDir: baseDir,
		},
		&api.CoreSystemProvider{
			Config:    cfg,
			StartTime: startTime,
			BaseDir:   baseDir,
			Version:   Version,
		},
		&api.OsFileProvider{
			BaseDir: func() string {
				if resolved, err := filepath.EvalSymlinks(baseDir); err == nil {
					return resolved
				}
				return filepath.Clean(baseDir)
			}(),
			PathValidator:  pathValidator,
			HistoryDir:     filepath.Join(baseDir, "history"),
			MaxVersions:    cfg.Settings.FileHistoryVersions,
			EnvFilesGetter: func() []string {
				if rt == nil {
					return nil
				}
				snap := rt.Snapshot()
				if snap == nil || snap.Config == nil {
					return nil
				}
				return snap.Config.EnvFiles
			},
		},
		&api.ConfigAuthProvider{
			AuthToken: cfg.Settings.AuthToken,
		},
		&api.FileLogProvider{
			LogDir: logDir,
		},
		&api.CoreWatchProvider{
			Watcher:   result.Watcher,
			Discovery: result.Discovery,
			BaseDir:   baseDir,
			LogDir:    logDir,
			Config:    cfg,
		},
		&api.CoreHistoryGetter{
			ProcessMgr:    result.ProcessMgr,
			StateMachines: result.StateMachines,
			Store:         historyStore,
		},
		eventRing,
		pathValidator,
	)
	return svcOperator
}

// buildGuardServices 将服务状态表与 ProcessManager 活跃进程视图合成为 OrphanGuard/StorageGuard 的 ServiceMeta（B-01-02）。
// 仅当服务处于活跃态（starting/up/ready/stopping）且 ProcessManager.GetAlive 命中存活进程时才填充 PID/PGID/MountNSInode，
// 防止终态或退避期已退出进程的 PGID 注入 activePGIDs 导致残留子进程逃逸孤儿治理。
func buildGuardServices(baseDir string, pm *core.ProcessManager, states map[string]api.ServiceStateInfo) map[string]guard.ServiceMeta {
	out := make(map[string]guard.ServiceMeta, len(states))
	for name, st := range states {
		meta := guard.ServiceMeta{
			Name:       name,
			State:      st.State,
			ServiceDir: filepath.Join(baseDir, "services", name),
		}
		if st.ConfigPath != "" {
			meta.ServiceDir = filepath.Dir(st.ConfigPath)
		}
		if st.Config != nil {
			meta.SystemName = st.Config.System
			meta.OrphanPolicy = st.Config.OrphanPolicy
			meta.MaxDirSizeMB = st.Config.MaxDirSizeMB
			meta.OnDiskExceeded = st.Config.OnDiskExceeded
		}
		isActiveState := st.State == core.StateStarting ||
			st.State == core.StateUp ||
			st.State == core.StateReady ||
			st.State == core.StateStopping
		if isActiveState {
			if pm != nil {
				if p, ok := pm.GetAlive(name); ok {
					meta.PID = p.PID()
					meta.PGID = p.PGID()
					meta.MountNSInode = p.MountNSInode()
				}
			} else if st.PID > 0 {
				meta.PID = st.PID
			}
		}
		out[name] = meta
	}
	return out
}
