package cli

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/supdorg/supd/internal/api"
	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/extension"
	"github.com/supdorg/supd/internal/guard"
	"github.com/supdorg/supd/internal/logging"
	"github.com/supdorg/supd/internal/safego"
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
	rt *core.ServiceRuntime,
	storageGuard *guard.StorageGuard,
	evWriter *logging.RotatingLogWriter,
) {
	if watcher == nil {
		return
	}
	eventCh := watcher.Events()
	for range eventCh {
		applyReload(result, baseDir, logDir, reloadMgr,
			serviceLifecycleTrigger, supdLifecycleTrigger,
			cronScheduler, eventRing, "watcher", apiServer, dispatcher, taskMgr, svcOperator, opRegistry, opGateway, shutdownCoord, orphanGuard, reaper, rt, storageGuard, evWriter)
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
	rt *core.ServiceRuntime,
	storageGuard *guard.StorageGuard,
	evWriter *logging.RotatingLogWriter,
) *api.ReloadCallbackResult {
	applyReloadMu.Lock()
	defer applyReloadMu.Unlock()

	var ret *api.ReloadCallbackResult
	if rec := safego.Run("apply-reload-"+source, func() {
		slog.Info("检测到配置变更，执行热重载", "source", source)
		// --- Phase A：纯计算、零副作用 ---
		var oldCfg *config.Config
		var oldDiscovery *watch.DiscoveryResult
		var oldReg *config.RuntimeRegistry
		if rt != nil {
			if snap := rt.Snapshot(); snap != nil {
				oldCfg = snap.Config
				oldDiscovery = snap.Discovery
				oldReg = snap.RuntimeRegistry
			}
		}
		if oldDiscovery == nil {
			oldDiscovery = result.Discovery
		}
		if oldCfg == nil {
			oldCfg = result.Config
		}
		if oldReg == nil {
			oldReg = result.RuntimeRegistry
		}

		var newCfg *config.Config
		var cfgLoadErr error
		extensionDirs := []string(nil)
		if oldCfg != nil {
			extensionDirs = oldCfg.ExtensionDirs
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

		reloadResult, pendingDisc := reloadMgr.ComputeReload(oldDiscovery, newDiscovery)
		var pendingCfg []watch.PendingChange
		var supdRestartFields []string
		nextCfg := oldCfg
		nextReg := oldReg
		if oldCfg != nil {
			cfgPath := filepath.Join(baseDir, "config.yaml")
			if newCfg == nil {
				if cfgLoadErr != nil {
					reloadResult.Errors = append(reloadResult.Errors, fmt.Errorf("config.yaml load failed: %w", cfgLoadErr))
				} else {
					reloadResult.Errors = append(reloadResult.Errors, fmt.Errorf("config.yaml load failed"))
				}
			} else {
				cfgResult, pCfg, sFields := reloadMgr.ComputeConfigReload(cfgPath, oldCfg, newCfg)
				reloadResult.ImmediateChanges = append(reloadResult.ImmediateChanges, cfgResult.ImmediateChanges...)
				reloadResult.PendingChanges = append(reloadResult.PendingChanges, cfgResult.PendingChanges...)
				pendingCfg = pCfg
				supdRestartFields = sFields
				nextCfg = newCfg
				nextReg = config.BuildRegistryAt(baseDir, newCfg.Runtimes, newDiscovery.Runtimes)
			}
		}

		// 预构建依赖图与停止配置（Phase A 纯计算）
		var dg *core.DependencyGraph
		var stopCfgs map[string]core.StopConfig
		if shutdownCoord != nil {
			dg = core.NewDependencyGraph()
			stopCfgs = make(map[string]core.StopConfig, len(newDiscovery.Services))
			for name, svcEntry := range newDiscovery.Services {
				if svcEntry == nil || svcEntry.Config == nil {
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
		}

		// --- Phase B：一次性原子提交 ---
		allPending := append(pendingDisc, pendingCfg...)
		pendingSeqs := reloadMgr.CommitPendingChangesAndSnapshotSeqs(allPending, supdRestartFields)
		newDiscovery.SetPendingSeqs(pendingSeqs)

		if rt != nil {
			rt.CommitSnapshot(&core.RuntimeSnapshot{
				Config:          nextCfg,
				Discovery:       newDiscovery,
				RuntimeRegistry: nextReg,
			})
		}
		if newCfg != nil {
			result.Config = newCfg
			result.RuntimeRegistry = nextReg
			if evWriter != nil {
				evWriter.SetRotation(newCfg.Settings.LogMaxSizeMB, newCfg.Settings.LogMaxFiles)
			}
			if apiServer != nil {
				apiServer.UpdateConfig(newCfg)
			} else {
				logging.SetSupdLogLevel(newCfg.Settings.LogLevel)
				logging.SetSupdLogRotation(newCfg.Settings.LogMaxSizeMB, newCfg.Settings.LogMaxFiles)
				if shutdownCoord != nil {
					shutdownCoord.SetGraceSeconds(newCfg.Settings.ShutdownGraceSeconds)
				}
				config.SetExtensionHardLimit(newCfg.Settings.ExtensionHardLimitSeconds)
				if taskMgr != nil && newCfg.Settings.RunHistoryRetentionSeconds > 0 {
					taskMgr.SetRetentionDuration(time.Duration(newCfg.Settings.RunHistoryRetentionSeconds) * time.Second)
				}
			}
			if reaper != nil && orphanGuard != nil && orphanGuard.IsActive() {
				reaper.Start()
			}
			if dispatcher != nil {
				dispatcher.SetGlobalEnvFiles(newCfg.EnvFiles)
				dispatcher.SetRuntimes(newCfg.Runtimes, newDiscovery.Runtimes)
				dispatcher.SetHardLimitSeconds(newCfg.Settings.ExtensionHardLimitSeconds)
				dispatcher.SetDefaultTimeoutSeconds(newCfg.Settings.ExtensionDefaultTimeoutSeconds)
			}
		}

		// B-05-002 / V2-2 修复：CleanupRemovedExtensions 移入 Phase B，避免 Phase A panic 误取消排队任务
		if dispatcher != nil {
			dispatcher.CleanupRemovedExtensions(oldDiscovery, newDiscovery)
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

		result.Discovery = newDiscovery
		if serviceLifecycleTrigger != nil {
			serviceLifecycleTrigger.SetDiscovery(newDiscovery)
		}
		if supdLifecycleTrigger != nil {
			supdLifecycleTrigger.SetDiscovery(newDiscovery)
		}
		if opRegistry != nil {
			opRegistry.Rebuild(newDiscovery)
		}
		if gw, ok := opGateway.(interface{ SetDiscovery(*watch.DiscoveryResult) }); ok {
			gw.SetDiscovery(newDiscovery)
		}
		if cronScheduler != nil {
			cronScheduler.ClearAllJobs()
			registerCronJobs(cronScheduler, newDiscovery)
		}
		if svcOperator != nil {
			svcOperator.UpdateRestartEngines(nextCfg, newDiscovery)
			svcOperator.UpdateServiceLoggers(newDiscovery)
		}
		if apiServer != nil {
			apiServer.UpdateDiscovery(newDiscovery)
		}
		if shutdownCoord != nil {
			if svcOperator != nil && svcOperator.DependencyCoordinator != nil {
				svcOperator.DependencyCoordinator.UpdateGraph(dg)
			}
			if svcOperator != nil && svcOperator.SharedMu != nil {
				shutdownCoord.UpdateServices(dg, nil, stopCfgs)
			} else {
				shutdownCoord.UpdateServices(dg, result.StateMachines, stopCfgs)
			}
		}
		// A-15-01：service.yaml 配额变更也唤醒 StorageGuard 重评
		if storageGuard != nil {
			storageGuard.NotifyPolicyChanged()
		}

		if eventRing != nil {
			eventRing.Publish("config_reloaded", map[string]any{
				"source":            source,
				"immediate_changes": len(reloadResult.ImmediateChanges),
				"pending_changes":   len(reloadResult.PendingChanges),
				"errors":            len(reloadResult.Errors),
			})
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
		if len(reloadResult.Errors) > 0 {
			for _, re := range reloadResult.Errors {
				msg := re.Error()
				errPath := ""
				if strings.HasPrefix(msg, "config.yaml") {
					errPath = "config.yaml"
				} else if idx := strings.Index(msg, ":"); idx > 0 {
					errPath = strings.TrimSpace(msg[:idx])
				}
				errDetails = append(errDetails, map[string]string{
					"path":    errPath,
					"message": msg,
				})
			}
		}
		ret = &api.ReloadCallbackResult{
			Discovery:        newDiscovery,
			ImmediateChanges: len(reloadResult.ImmediateChanges),
			PendingChanges:   len(reloadResult.PendingChanges),
			ErrorCount:       len(errDetails),
			ErrorDetails:     errDetails,
		}
	}); rec != nil {
		if eventRing != nil {
			eventRing.Publish("config_reload_failed", map[string]any{
				"source": source,
				"errors": []string{fmt.Sprintf("reload panic recovered: %v", rec)},
			})
		}
		return &api.ReloadCallbackResult{
			ErrorCount:   1,
			ErrorDetails: []map[string]string{{"path": "reload", "message": fmt.Sprintf("panic recovered: %v", rec)}},
		}
	}
	return ret
}

// registerCronJobs 将发现的 on_schedule 扩展注册到 CronScheduler
// REQ-D-004: type: on_schedule — 定时触发，标准 5 段 cron 表达式
func registerCronJobs(cronScheduler *extension.CronScheduler, discovery *watch.DiscoveryResult) {
	// 全局扩展
	for extName, extEntry := range discovery.GlobalExts {
		if !extEntry.Meta.IsEnabled() {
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
			if !extEntry.Meta.IsEnabled() {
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
