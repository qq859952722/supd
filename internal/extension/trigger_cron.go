package extension

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/identity"
	"github.com/supdorg/supd/internal/safego"
	"github.com/supdorg/supd/internal/watch"
)

// cronRetryKey 构造 (service, extension, action, schedule) 四维重试计数键（A-05-01 SSOT）。
// schedule 为空时退化为三元组裸键，兼容历史无 schedule 场景与既有测试。
func cronRetryKey(serviceName, extName, actionID, schedule string) string {
	base := cronJobKey(serviceName, extName, actionID)
	if schedule != "" {
		return base + "@" + schedule
	}
	return base
}

// CronTrigger cron 触发器
// REQ-D-004: type: on_schedule — 定时触发 + retry_on_failure
type CronTrigger struct {
	scheduler *CronScheduler
	// retryAttempts 记录每个 (service, ext, action, schedule) 维度的当前重试次数
	retryAttempts map[string]int
	// retryCtx/retryCancel 用于取消所有待执行的重试 goroutine（热重载时调用 ClearRetryState）
	retryCtx    context.Context
	retryCancel context.CancelFunc
	// retryGen 每次 ClearRetryState 单调递增，阻止热重载/Stop 前旧在途重试链复活或误清新世代计数（A-05-01）
	retryGen uint64
	mu       sync.Mutex // B-05-001 修复：保护 retryAttempts / retryCtx / retryGen 的并发访问
	// retryDelayFn 仅用于包内单测注入短重试间隔（默认 nil 严格使用 IntervalMinutes * time.Minute）
	retryDelayFn func(cfg *RetryConfig) time.Duration
}

// NewCronTrigger 创建 cron 触发器
// REQ-D-004: 初始化 cron 触发器
func NewCronTrigger(scheduler *CronScheduler) *CronTrigger {
	ctx, cancel := context.WithCancel(context.Background())
	return &CronTrigger{
		scheduler:     scheduler,
		retryAttempts: make(map[string]int),
		retryCtx:      ctx,
		retryCancel:   cancel,
	}
}

// ClearRetryState 取消所有待执行的重试 goroutine 并清理重试计数
// 热重载时由 CronScheduler.ClearAllJobs 调用，避免待执行的重试用旧 discovery 执行
func (ct *CronTrigger) ClearRetryState() {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	ct.retryGen++
	if ct.retryCancel != nil {
		ct.retryCancel() // 取消所有持有 retryCtx 的待执行 goroutine
	}
	ct.retryAttempts = make(map[string]int)
	ct.retryCtx, ct.retryCancel = context.WithCancel(context.Background())
}

// currentRetryGen 返回当前世代号，供 CronScheduler.AddJobForService 绑定首次触发闭包。
func (ct *CronTrigger) currentRetryGen() uint64 {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	return ct.retryGen
}

// HandleResult 处理 cron 触发的执行结果（向后兼容薄包装；生产路径统一使用 HandleResultForSchedule）。
// REQ-D-004, REQ-F-020: retry_on_failure — 失败后每次重试生成新的 run_id，
// 在任务历史中标记为重试，max_retries 用尽后不再重试
func (ct *CronTrigger) HandleResult(ctx context.Context, result *RunResult, retryConfig *RetryConfig, discovery *watch.DiscoveryResult) {
	ct.HandleResultForSchedule(ctx, "", result, retryConfig, discovery)
}

// HandleResultForSchedule 按 (service, extension, action, schedule) 独立维度处理重试计数与调度（A-05-01 / A-05-03）。
func (ct *CronTrigger) HandleResultForSchedule(ctx context.Context, schedule string, result *RunResult, retryConfig *RetryConfig, discovery *watch.DiscoveryResult) {
	ct.handleResultForSchedule(ctx, schedule, result, retryConfig, discovery, false, 0)
}

func (ct *CronTrigger) handleResultForSchedule(
	ctx context.Context,
	schedule string,
	result *RunResult,
	retryConfig *RetryConfig,
	discovery *watch.DiscoveryResult,
	checkGen bool,
	expectedGen uint64,
) {
	if result == nil {
		return
	}
	if ctx != nil && ctx.Err() != nil {
		return
	}

	key := cronRetryKey(result.ServiceName, result.ExtensionName, result.ActionID, schedule)

	ct.mu.Lock()
	if checkGen && ct.retryGen != expectedGen {
		ct.mu.Unlock()
		return
	}
	if result.IsSuccess() {
		delete(ct.retryAttempts, key)
		ct.mu.Unlock()
		return
	}

	// C-05-003 修复：使用 ShouldRetry 判断是否应重试；耗尽清理在同一把锁内完成消除双锁 TOCTOU（A-05-01）
	attempts := ct.retryAttempts[key]
	if !ShouldRetry(result.State, retryConfig, attempts) {
		exhausted := attempts > 0 && retryConfig != nil && attempts >= retryConfig.MaxRetries
		if exhausted {
			delete(ct.retryAttempts, key)
		}
		ct.mu.Unlock()
		if exhausted {
			slog.Warn("cron retry: max retries exhausted",
				"service", result.ServiceName,
				"extension", result.ExtensionName,
				"action", result.ActionID,
				"schedule", schedule,
				"attempts", attempts,
				"max_retries", retryConfig.MaxRetries,
			)
		}
		return
	}

	nextAttempt := attempts + 1
	ct.retryAttempts[key] = nextAttempt
	// 在锁内读取 retryCtx / retryGen / retryDelayFn 快照，避免与 ClearRetryState 的写入竞态
	retryCtx := ct.retryCtx
	gen := ct.retryGen
	delayFn := ct.retryDelayFn
	ct.mu.Unlock()

	// REQ-D-004: 失败后每次重试生成新的 run_id，按配置的间隔延迟后重试
	interval := time.Duration(retryConfig.IntervalMinutes) * time.Minute
	if delayFn != nil {
		interval = delayFn(retryConfig)
	}
	slog.Info("cron retry: scheduling retry",
		"service", result.ServiceName,
		"extension", result.ExtensionName,
		"action", result.ActionID,
		"schedule", schedule,
		"attempt", nextAttempt,
		"max_retries", retryConfig.MaxRetries,
		"interval", interval,
		"original_run_id", result.RunID,
	)

	// 使用 retryCtx 调度重试（热重载时 ClearRetryState 可取消待执行的重试）
	go func() {
		safego.Run("cron-retry-"+result.ServiceName+"-"+result.ExtensionName+"-"+result.ActionID, func() {
			timer := time.NewTimer(interval)
			defer timer.Stop()
			select {
			case <-retryCtx.Done():
				return
			case <-timer.C:
				ct.executeRetry(retryCtx, gen, result.ServiceName, result.ExtensionName, result.ActionID, schedule, retryConfig, discovery, nextAttempt)
			}
		})
	}()
}

// executeRetry 执行重试
// REQ-D-004: 每次重试生成新的 run_id，在任务历史中标记为重试
// A-04-001 修复：cron retry 走 Dispatcher 路径，应用并发策略和 env 合并
// A-04-003 修复：TriggerSource 使用规格枚举值 "schedule"（非 "schedule_retry"）
// A-05-01 修复：透传 schedule 与 expectedGen，无论成功或失败均回调 handleResultForSchedule
func (ct *CronTrigger) executeRetry(ctx context.Context, expectedGen uint64, serviceName, extName, actionID, schedule string, retryConfig *RetryConfig, discovery *watch.DiscoveryResult, attempt int) {
	if ctx != nil && ctx.Err() != nil {
		return
	}
	if ct.scheduler == nil || ct.scheduler.dispatcher == nil {
		return
	}
	extEntry, svcName, err := findExtensionByScope(discovery, serviceName, extName)
	if err != nil {
		slog.Error("cron retry: extension not found", "service", serviceName, "extension", extName, "error", err)
		return
	}

	resolvedActionID := FindActionByID(extEntry.Meta, actionID)
	workDir := buildWorkDir(ct.scheduler.dispatcher.baseDir, extEntry)

	var serviceDir string
	var serviceSystem string
	var serviceMounts []string
	var serviceROHost bool
	var serviceSpec identity.CredentialSpec
	if svcName != "" {
		serviceDir = filepath.Join(ct.scheduler.dispatcher.baseDir, "services", svcName)
		if svcEntry, ok := discovery.Services[svcName]; ok && svcEntry.Config != nil {
			serviceSpec = svcEntry.Config.ToCredentialSpec()
			serviceSystem = svcEntry.Config.System
			serviceMounts = svcEntry.Config.Mounts
			serviceROHost = svcEntry.Config.ReadOnlyHostSystem
		}
	}

	// REQ-D-004: 每次重试生成新的 run_id（由 Executor.Execute 内部 uuid.New() 生成）
	tc := TriggerContext{
		EventType:                 "on_schedule",
		TriggerSource:             "schedule", // A-04-003 修复：使用规格枚举值，不使用 "schedule_retry"
		TriggerUser:               "schedule",
		TriggeredAt:               time.Now(),
		ActionID:                  resolvedActionID,
		ServiceName:               svcName,
		ServiceDir:                serviceDir,
		ServiceSystem:             serviceSystem,
		ServiceMounts:             serviceMounts,
		ServiceReadOnlyHostSystem: serviceROHost,
		ServiceSpec:               serviceSpec,
		WorkDir:                   workDir,
		ExtensionEnvPath:          extEntry.EnvPath,
		ServiceLevel:              extEntry.ServiceName != "",
	}

	slog.Info("cron retry: executing",
		"extension", extName,
		"action", actionID,
		"attempt", attempt,
		"new_run_id_prefix", uuid.New().String()[:8], // 仅用于日志，实际 run_id 由 executor 生成
	)

	// A-04-001 修复：走 dispatcher.executeWithConcurrency 路径，应用并发策略和 env 合并
	// A-04-004 修复：hardLimitSeconds 由 dispatcher 内部管理，不再硬编码
	result, err := ct.scheduler.dispatcher.executeWithConcurrency(ctx, extEntry.Meta, tc, resolvedActionID, nil)
	if err != nil {
		if ctx != nil && ctx.Err() != nil && result == nil {
			return
		}
		slog.Error("cron retry: execution failed", "extension", extName, "error", err)
		// A-05-001 修复：重试路径执行报错也记录历史
		if result == nil {
			result = &RunResult{
				RunID:         uuid.New().String(),
				ExtensionName: extName,
				ActionID:      resolvedActionID,
				ServiceName:   svcName,
				State:         TaskFailed,
				ExitCode:      -1,
				ResultMsg:     err.Error(),
				ResultLevel:   "error",
				TriggerType:   "on_schedule",
				StartedAt:     time.Now(),
				FinishedAt:    time.Now(),
			}
		}
	}

	// 记录重试结果到 TaskManager（与 jobFunc 一致，使前端可见重试历史）
	if result != nil {
		result.RetryAttempt = attempt
		ct.scheduler.mu.Lock()
		taskMgr := ct.scheduler.taskMgr
		ct.scheduler.mu.Unlock()
		if taskMgr != nil {
			taskMgr.RecordRun(result)
		}
		slog.Info("cron retry: result",
			"extension", extName,
			"action", actionID,
			"schedule", schedule,
			"attempt", attempt,
			"run_id", result.RunID,
			"state", result.State,
		)
	}

	// A-05-01: 无论成功或失败均透传原 schedule 与世代号 expectedGen，
	// 保证成功时归零原 @schedule 计数、失败时沿同一 @schedule 维度续调且绝不跨热重载世代复活。
	if result != nil && retryConfig != nil {
		ct.handleResultForSchedule(ctx, schedule, result, retryConfig, discovery, true, expectedGen)
	}
}

// resolveScheduleActionID 解析 on_schedule 触发器的 actionID
// REQ-D-004: action 为空时使用第一个 action，若无 action 则使用 "run"
func resolveScheduleActionID(meta *config.ExtensionMeta, scheduleAction string) string {
	if scheduleAction != "" {
		return scheduleAction
	}
	if len(meta.Actions) > 0 {
		return meta.Actions[0].ID
	}
	return "run"
}

// RegisterSchedule 从扩展配置中注册 cron 调度
// REQ-D-004: 遍历扩展的 on_schedule triggers，为每个调度注册 cron job
// R-06 修复：Meta=nil（meta.yaml 解析失败）时跳过注册，避免 nil 解引用 panic
func (ct *CronTrigger) RegisterSchedule(extEntry *watch.ExtensionEntry, discovery *watch.DiscoveryResult) error {
	if extEntry.Meta == nil {
		return nil
	}
	if !extEntry.Meta.IsEnabled() {
		return nil
	}

	for _, schedule := range extEntry.Meta.Triggers.OnSchedule {
		if schedule.Cron == "" {
			continue
		}

		actionID := resolveScheduleActionID(extEntry.Meta, schedule.Action)

		// REQ-D-004: 验证 action 引用存在
		if !validateActionID(extEntry.Meta, actionID) {
			return fmt.Errorf("extension %s: cron action %s not found in actions", extEntry.Name, actionID)
		}

		err := ct.scheduler.AddJobForService(extEntry.ServiceName, extEntry.Name, actionID, schedule.Cron, ToRetryConfig(schedule.RetryOnFailure), discovery)
		if err != nil {
			return fmt.Errorf("extension %s: register cron job failed: %w", extEntry.Name, err)
		}
	}

	return nil
}

// UnregisterSchedule 移除扩展的所有 cron 调度
// REQ-D-004: 移除指定扩展的所有 on_schedule cron jobs
// R-06 修复：Meta=nil 时无 cron 可注销，直接返回
func (ct *CronTrigger) UnregisterSchedule(extEntry *watch.ExtensionEntry) {
	if extEntry.Meta == nil {
		return
	}
	if ct.scheduler != nil {
		for _, schedule := range extEntry.Meta.Triggers.OnSchedule {
			actionID := resolveScheduleActionID(extEntry.Meta, schedule.Action)
			ct.scheduler.RemoveJobForService(extEntry.ServiceName, extEntry.Name, actionID)
		}
	}

	// 清理重试计数（A-05-01：同步清除裸键与全部 @schedule 维度键，与 RemoveJobForService 对称）
	ct.mu.Lock()
	defer ct.mu.Unlock()
	for _, schedule := range extEntry.Meta.Triggers.OnSchedule {
		actionID := resolveScheduleActionID(extEntry.Meta, schedule.Action)
		base := cronJobKey(extEntry.ServiceName, extEntry.Name, actionID)
		prefix := base + "@"
		delete(ct.retryAttempts, base)
		if schedule.Cron != "" {
			delete(ct.retryAttempts, cronRetryKey(extEntry.ServiceName, extEntry.Name, actionID, schedule.Cron))
		}
		for k := range ct.retryAttempts {
			if strings.HasPrefix(k, prefix) {
				delete(ct.retryAttempts, k)
			}
		}
	}
}

// GetRetryAttempts 获取指定扩展 action 的当前重试次数（A-05-002：兼容按作用域索引）
func (ct *CronTrigger) GetRetryAttempts(extName, actionID string) int {
	return ct.GetRetryAttemptsForSchedule("", extName, actionID, "")
}

// GetRetryAttemptsForService 获取指定服务作用域下扩展 action 的当前重试次数
func (ct *CronTrigger) GetRetryAttemptsForService(serviceName, extName, actionID string) int {
	return ct.GetRetryAttemptsForSchedule(serviceName, extName, actionID, "")
}

// GetRetryAttemptsForSchedule 获取指定 (service, extension, action, schedule) 维度的当前重试次数（A-05-01）。
func (ct *CronTrigger) GetRetryAttemptsForSchedule(serviceName, extName, actionID, schedule string) int {
	key := cronRetryKey(serviceName, extName, actionID, schedule)
	ct.mu.Lock()
	defer ct.mu.Unlock()
	return ct.retryAttempts[key]
}
