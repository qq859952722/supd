package cli

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/supdorg/supd/internal/api"
	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/extension"
	"github.com/supdorg/supd/internal/guard"
	"github.com/supdorg/supd/internal/logging"
	"github.com/supdorg/supd/internal/system"
	"github.com/supdorg/supd/internal/watch"
)

// buildStopConfigs 从 BootstrapResult 构建服务停止配置映射
func buildStopConfigs(result *core.BootstrapResult) map[string]core.StopConfig {
	stopConfigs := make(map[string]core.StopConfig)
	if result == nil || result.Discovery == nil {
		return stopConfigs
	}
	for name, svc := range result.Discovery.Services {
		if svc.Config == nil || svc.Config.Stop == nil {
			stopConfigs[name] = core.DefaultStopConfig()
			continue
		}
		grace := svc.Config.Stop.GraceSeconds
		timeout := svc.Config.Stop.TimeoutSeconds
		if grace <= 0 {
			grace = config.DefaultStopGraceSeconds // REQ-F-007: 默认10秒
		}
		if timeout <= 0 {
			timeout = config.DefaultStopTimeoutSeconds // REQ-F-007: 默认60秒
		}
		stopConfigs[name] = core.StopConfig{
			GraceSeconds:   grace,
			TimeoutSeconds: timeout,
		}
	}
	return stopConfigs
}

// handleWatcherEvents 处理 watcher 事件（配置热重载）
// REQ-F-013: SIGHUP 触发配置热重载
// REQ-F-027: 配置热重载管理
// N-04-01 修复：热重载后同步更新 lifecycle triggers 和 cron scheduler
// N-04-02 修复：发送 config_reloaded 事件
// N-04-001 修复：同时更新 API Server 的 providers Discovery 引用
func handleWatcherEvents(
	watcher *watch.Watcher,
	reloadMgr *watch.ReloadManager,
	result *core.BootstrapResult,
	baseDir, logDir string,
	serviceLifecycleTrigger *extension.ServiceLifecycleTrigger,
	supdLifecycleTrigger *extension.SupdLifecycleTrigger,
	cronScheduler *extension.CronScheduler,
	eventRing *api.EventRingBuffer,
	apiServer *api.Server,
	dispatcher *extension.Dispatcher,
	taskMgr *extension.TaskManager,
	svcOperator *api.CoreServiceOperator,
	opRegistry *extension.OperationRegistry,
	opGateway extension.RunGateway,
	shutdownCoord *core.ShutdownCoordinator,
	orphanGuard *guard.OrphanGuard,
	reaper *system.ZombieReaper,
) {
	if watcher == nil {
		return
	}
	eventCh := watcher.Events()
	for range eventCh {
		applyReload(result, baseDir, logDir, reloadMgr,
			serviceLifecycleTrigger, supdLifecycleTrigger,
			cronScheduler, eventRing, "watcher", apiServer, dispatcher, taskMgr, svcOperator, opRegistry, opGateway, shutdownCoord, orphanGuard, reaper)
	}
}

// ensureBuiltinTjsLink 在容器内置 /usr/local/bin/tjs 存在但 <baseDir>/runtimes/tjs 缺失时自动补建符号链接，
// 防止 docker-compose bind mount（./etc:/etc/supd）遮盖镜像预置的 tjs 运行时入口。
func ensureBuiltinTjsLink(baseDir string) {
	const systemTjs = "/usr/local/bin/tjs"
	fi, err := os.Stat(systemTjs)
	if err != nil || fi.IsDir() || fi.Mode().Perm()&0111 == 0 {
		return
	}
	runtimesDir := filepath.Join(baseDir, "runtimes")
	linkPath := filepath.Join(runtimesDir, "tjs")
	if _, err := os.Lstat(linkPath); err == nil {
		return
	}
	if err := os.MkdirAll(runtimesDir, 0755); err != nil {
		return
	}
	if err := os.Symlink(systemTjs, linkPath); err != nil {
		slog.Debug("自动补建 tjs 运行时符号链接跳过", "path", linkPath, "error", err)
	}
}

// applyReloadMu 串行化 watcher 与 SIGHUP 两条热重载路径，防止并发写 pendingChanges 与共享状态撕裂（B-EXP-002 修复）
var applyReloadMu sync.Mutex

// applyReload 应用一次热重载：扫描、对比、更新 Discovery 引用、刷新 triggers/cron、发送事件
// N-04-01/N-04-02 修复：抽出公共逻辑，watcher 事件和 SIGHUP 信号共用
// N-04-001 修复：更新 API Server 的 providers Discovery 引用
func applyReload(
	result *core.BootstrapResult,
	baseDir, logDir string,
	reloadMgr *watch.ReloadManager,
	serviceLifecycleTrigger *extension.ServiceLifecycleTrigger,
	supdLifecycleTrigger *extension.SupdLifecycleTrigger,
	cronScheduler *extension.CronScheduler,
	eventRing *api.EventRingBuffer,
	source string,
	apiServer *api.Server,
	dispatcher *extension.Dispatcher,
	taskMgr *extension.TaskManager,
	svcOperator *api.CoreServiceOperator,
	opRegistry *extension.OperationRegistry,
	opGateway extension.RunGateway,
	shutdownCoord *core.ShutdownCoordinator,
	orphanGuard *guard.OrphanGuard,
	reaper *system.ZombieReaper,
) *api.ReloadCallbackResult {
	applyReloadMu.Lock()
	defer applyReloadMu.Unlock()

	slog.Info("检测到配置变更，执行热重载", "source", source)
	oldDiscovery := result.Discovery
	var newCfg *config.Config
	var cfgLoadErr error
	extensionDirs := []string(nil)
	if result.Config != nil {
		extensionDirs = result.Config.ExtensionDirs
		cfgPath := filepath.Join(baseDir, "config.yaml")
		loaded, cfgErr := config.LoadConfig(cfgPath)
		if cfgErr != nil {
			cfgLoadErr = cfgErr
			slog.Warn("config.yaml 加载失败，保留当前全局配置", "error", cfgErr)
		} else {
			newCfg = loaded
			extensionDirs = newCfg.ExtensionDirs
		}
	}
	disc := watch.NewDiscovery(baseDir, logDir, extensionDirs...)
	newDiscovery := disc.Scan()

	// B-05-002: 清理被删除扩展的 ConcurrencyManager tracker，避免内存泄漏
	if dispatcher != nil {
		dispatcher.CleanupRemovedExtensions(oldDiscovery, newDiscovery)
	}

	reloadResult := reloadMgr.Reload(oldDiscovery, newDiscovery)

	// A-06-001 修复：config.yaml 变更分类
	// DiscoveryResult 不携带 *config.Config，ReloadManager.compareConfig 无法在此路径分类；
	// 由调用方独立加载 baseDir/config.yaml，复用 ReloadConfig() 完成分类并合并到主结果
	if result.Config != nil {
		cfgPath := filepath.Join(baseDir, "config.yaml")
		if newCfg == nil {
			if cfgLoadErr != nil {
				reloadResult.Errors = append(reloadResult.Errors, fmt.Errorf("config.yaml load failed: %w", cfgLoadErr))
			} else {
				reloadResult.Errors = append(reloadResult.Errors, fmt.Errorf("config.yaml load failed"))
			}
		} else {
			cfgResult := reloadMgr.ReloadConfig(cfgPath, result.Config, newCfg)
			reloadResult.ImmediateChanges = append(reloadResult.ImmediateChanges, cfgResult.ImmediateChanges...)
			reloadResult.PendingChanges = append(reloadResult.PendingChanges, cfgResult.PendingChanges...)
			// B-06-002 修复：替换新 Config 指针并通知 API providers 锁内刷新，禁止无锁原地覆写共享结构体
			result.Config = newCfg
			// K-03-1 修复：同步刷新 RuntimeRegistry，避免后续重启服务仍引用旧运行时路径
			result.RuntimeRegistry = config.BuildRegistryAt(baseDir, newCfg.Runtimes, newDiscovery.Runtimes)
			// K-04-1 修复：兑现全部立即生效全局 settings（日志级别/轮转、关机预算、扩展硬上限/默认超时）
			logging.SetSupdLogLevel(newCfg.Settings.LogLevel)
			logging.SetSupdLogRotation(newCfg.Settings.LogMaxSizeMB, newCfg.Settings.LogMaxFiles)
			if shutdownCoord != nil {
				shutdownCoord.SetGraceSeconds(newCfg.Settings.ShutdownGraceSeconds)
			}
			if apiServer != nil {
				apiServer.UpdateConfig(newCfg)
			}
			// A-13-2 修复：若热重载启用了孤儿治理，幂等启动 ZombieReaper（切回 disabled 不可 Stop，Linux subreaper 不可逆）
			if reaper != nil && orphanGuard != nil && orphanGuard.IsActive() {
				reaper.Start()
			}
			if dispatcher != nil {
				dispatcher.SetGlobalEnvFiles(newCfg.EnvFiles)
				dispatcher.SetRuntimes(newCfg.Runtimes, newDiscovery.Runtimes)
				dispatcher.SetHardLimitSeconds(newCfg.Settings.ExtensionHardLimitSeconds)
				dispatcher.SetDefaultTimeoutSeconds(newCfg.Settings.ExtensionDefaultTimeoutSeconds)
			}
			// K-04-3：热重载确认采用新主配置后显式同步全局扩展硬上限
			config.SetExtensionHardLimit(newCfg.Settings.ExtensionHardLimitSeconds)
			if taskMgr != nil && newCfg.Settings.RunHistoryRetentionSeconds > 0 {
				retentionDays := newCfg.Settings.RunHistoryRetentionSeconds / 86400
				if retentionDays <= 0 {
					retentionDays = extension.DefaultTaskRetentionDays
				}
				taskMgr.SetRetentionDays(retentionDays)
			}
		}
	}

	for _, imm := range reloadResult.ImmediateChanges {
		slog.Info("立即生效变更", "file", imm.File, "fields", imm.Fields)
	}
	for _, pending := range reloadResult.PendingChanges {
		slog.Info("待生效变更", "service", pending.ServiceName, "fields", pending.Changes)
	}
	for _, e := range reloadResult.Errors {
		slog.Warn("热重载错误", "error", e)
	}

	// N-04-01: 更新 DiscoveryResult 引用，并同步刷新 lifecycle triggers 和 cron scheduler
	result.Discovery = newDiscovery
	if serviceLifecycleTrigger != nil {
		serviceLifecycleTrigger.SetDiscovery(newDiscovery)
	}
	if supdLifecycleTrigger != nil {
		supdLifecycleTrigger.SetDiscovery(newDiscovery)
	}
	// 热重载重建操作注册表（新 Execution 用新快照）；更新 RunGateway 的 Discovery 引用。
	if opRegistry != nil {
		opRegistry.Rebuild(newDiscovery)
	}
	if gw, ok := opGateway.(interface{ SetDiscovery(*watch.DiscoveryResult) }); ok {
		gw.SetDiscovery(newDiscovery)
	}
	if cronScheduler != nil {
		// 先清除所有旧 jobs（闭包可能捕获旧 discovery），再用新 discovery 重新注册
		cronScheduler.ClearAllJobs()
		registerCronJobs(cronScheduler, newDiscovery)
	}

	// 规格 §2.4.3: restart 配置变更"立即生效"，原地更新所有 RestartEngine 的配置字段。
	// 使正在重试循环中的服务下次 ShouldRestart/MaxRetriesReached 决策使用最新配置，
	// 例如 max_retries 从 0（无限）改为 5 后，重试中的服务达到上限即停止。
	if svcOperator != nil {
		svcOperator.UpdateRestartEngines(result.Config, newDiscovery)
		svcOperator.UpdateServiceLoggers(newDiscovery)
	}

	// N-04-001 修复：更新 API Server 中各 provider 的 Discovery 引用
	// providers 持有 Discovery 指针值拷贝，reload 后需要显式更新，否则 API 响应仍使用旧 Discovery
	if apiServer != nil {
		apiServer.UpdateDiscovery(newDiscovery)
	}

	// R-01-001 修复：同步更新 ShutdownCoordinator 的依赖图、状态机与停止配置，防止运行期新增服务在关机时漏停
	if shutdownCoord != nil {
		dg := core.NewDependencyGraph()
		stopCfgs := make(map[string]core.StopConfig, len(newDiscovery.Services))
		for name, svcEntry := range newDiscovery.Services {
			if svcEntry.Config == nil {
				continue
			}
			dg.AddService(name, svcEntry.Config.DependsOn)
			scfg := core.DefaultStopConfig()
			if svcEntry.Config.Stop != nil {
				if svcEntry.Config.Stop.GraceSeconds > 0 {
					scfg.GraceSeconds = svcEntry.Config.Stop.GraceSeconds
				}
				if svcEntry.Config.Stop.TimeoutSeconds > 0 {
					scfg.TimeoutSeconds = svcEntry.Config.Stop.TimeoutSeconds
				}
			}
			stopCfgs[name] = scfg
		}
		// G-05-1 修复：同步更新 DependencyCoordinator 的依赖图，使热重载新增依赖立即参与自动恢复
		if svcOperator != nil && svcOperator.DependencyCoordinator != nil {
			svcOperator.DependencyCoordinator.UpdateGraph(dg)
		}
		// EX-2 修复：若已注入 SharedMu，ShutdownCoordinator 共享同一 stateMachines map 指针，
		// 无需用静态快照覆盖（避免此后新增服务对关机不可见）。
		if svcOperator != nil && svcOperator.SharedMu != nil {
			shutdownCoord.UpdateServices(dg, nil, stopCfgs)
		} else {
			shutdownCoord.UpdateServices(dg, result.StateMachines, stopCfgs)
		}
	}

	// N-04-02: 发送 config_reloaded 事件（规格 §2.9.7）
	if eventRing != nil {
		eventRing.Publish("config_reloaded", map[string]any{
			"source":            source,
			"immediate_changes": len(reloadResult.ImmediateChanges),
			"pending_changes":   len(reloadResult.PendingChanges),
			"errors":            len(reloadResult.Errors),
		})
		// P-03-001 修复：重载有错误时发布 config_reload_failed 事件
		// N-04-001/P-01-001 修复：reloadResult.Errors 是 []error 接口，
		// encoding/json 对 error 接口序列化时仅输出 {}（无导出字段），
		// 导致事件流 UI 看到 errors: [{}]，无法定位具体配置错误。
		// 修复：发布前转换为 []string（调用 .Error()），并附加 path 信息（如有）。
		if len(reloadResult.Errors) > 0 {
			errMsgs := make([]string, 0, len(reloadResult.Errors))
			for _, e := range reloadResult.Errors {
				errMsgs = append(errMsgs, e.Error())
			}
			eventRing.Publish("config_reload_failed", map[string]any{
				"source": source,
				"errors": errMsgs,
			})
		}
	}

	errDetails := make([]map[string]string, 0, len(newDiscovery.Errors)+len(reloadResult.Errors))
	for _, de := range newDiscovery.Errors {
		errDetails = append(errDetails, map[string]string{
			"path":    de.Path,
			"message": de.Message,
		})
	}
	if len(errDetails) == 0 && len(reloadResult.Errors) > 0 {
		for _, re := range reloadResult.Errors {
			errDetails = append(errDetails, map[string]string{
				"path":    "config.yaml",
				"message": re.Error(),
			})
		}
	}
	return &api.ReloadCallbackResult{
		Discovery:        newDiscovery,
		ImmediateChanges: len(reloadResult.ImmediateChanges),
		PendingChanges:   len(reloadResult.PendingChanges),
		ErrorCount:       len(errDetails),
		ErrorDetails:     errDetails,
	}
}

// registerCronJobs 将发现的 on_schedule 扩展注册到 CronScheduler
// REQ-D-004: type: on_schedule — 定时触发，标准 5 段 cron 表达式
func registerCronJobs(cronScheduler *extension.CronScheduler, discovery *watch.DiscoveryResult) {
	// 全局扩展
	for extName, extEntry := range discovery.GlobalExts {
		if extEntry.Meta == nil || extEntry.Meta.Enabled == nil || !*extEntry.Meta.Enabled {
			continue
		}
		for _, schedule := range extEntry.Meta.Triggers.OnSchedule {
			if schedule.Cron == "" {
				continue
			}
			retryCfg := extension.ToRetryConfig(schedule.RetryOnFailure)
			if err := cronScheduler.AddJob(extName, schedule.Action, schedule.Cron, retryCfg, discovery); err != nil {
				slog.Error("注册 cron 任务失败", "extension", extName, "schedule", schedule.Cron, "error", err)
			}
		}
	}

	// 服务级扩展
	for _, svcEntry := range discovery.Services {
		for extName, extEntry := range svcEntry.Extensions {
			if extEntry.Meta == nil || extEntry.Meta.Enabled == nil || !*extEntry.Meta.Enabled {
				continue
			}
			for _, schedule := range extEntry.Meta.Triggers.OnSchedule {
				if schedule.Cron == "" {
					continue
				}
				retryCfg := extension.ToRetryConfig(schedule.RetryOnFailure)
				if err := cronScheduler.AddJobForService(svcEntry.Name, extName, schedule.Action, schedule.Cron, retryCfg, discovery); err != nil {
					slog.Error("注册 cron 任务失败", "service", svcEntry.Name, "extension", extName, "schedule", schedule.Cron, "error", err)
				}
			}
		}
	}
}

// startDiskSpaceMonitor 定期检查磁盘空间，磁盘满时发布 system_resource_warning 事件
// P-03-001 修复：规格§2.9.7 要求14种事件类型，system_resource_warning 之前从未发布
// 结合实际使用场景：内网个人应用，检查间隔60秒足够，避免过度设计
func startDiskSpaceMonitor(ctx context.Context, logDir string, publisher *api.EventRingBuffer) {
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	warningSent := false // 防止重复发送告警

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			diskFull := logging.IsDiskFull(logDir)
			if diskFull && !warningSent {
				slog.Warn("磁盘空间不足，可能影响日志写入", "log_dir", logDir)
				publisher.Publish("system_resource_warning", map[string]any{
					"resource":  "disk",
					"status":    "full",
					"path":      logDir,
					"timestamp": time.Now().Format(time.RFC3339),
				})
				warningSent = true
			} else if !diskFull && warningSent {
				// 磁盘恢复，重置告警状态
				slog.Info("磁盘空间恢复", "log_dir", logDir)
				warningSent = false
			}
		}
	}
}

// validateLogDir 启动期校验 log_dir：创建目录（如不存在）并验证可写性
// K-04-001 修复：避免运行时才发现日志目录不可写导致日志静默丢失
func validateLogDir(logDir string) error {
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return fmt.Errorf("创建目录失败: %w", err)
	}
	// 写入测试文件验证可写性，写完立即删除
	testFile := filepath.Join(logDir, ".supd_writable_test")
	if err := os.WriteFile(testFile, []byte("supd writability test"), 0644); err != nil {
		return fmt.Errorf("目录不可写: %w", err)
	}
	if err := os.Remove(testFile); err != nil {
		return fmt.Errorf("删除测试文件失败: %w", err)
	}
	return nil
}

// cleanupStaleMultipartTempFiles 清理 os.TempDir() 中超过 maxAge 的历史 multipart-* 泄漏临时文件（D-06-3 修复）。
func cleanupStaleMultipartTempFiles(maxAge time.Duration) {
	tmpDir := os.TempDir()
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		matched, _ := filepath.Match("multipart-*", entry.Name())
		if !matched {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(tmpDir, entry.Name())); err == nil {
			removed++
		}
	}
	if removed > 0 {
		slog.Info("已清理历史遗留 multipart 临时文件", "count", removed, "tmp_dir", tmpDir)
	}
}
