package extension

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/identity"
	"github.com/supdorg/supd/internal/watch"
)

// DispatchRequest 调度请求
// REQ-F-022: 触发执行顺序与工作目录
// REQ-D-004: service_lifecycle/supd_lifecycle 触发时携带上下文字段
type DispatchRequest struct {
	// EventType 事件类型：on_demand/on_schedule/service_lifecycle/supd_lifecycle
	EventType string
	// Phase lifecycle 时的 phase（如 pre_start、post_ready、on_failure、pre_stop、pre_shutdown）
	Phase string
	// ServiceName 触发的服务名（service_lifecycle时，用于过滤只匹配该服务的扩展）
	ServiceName string
	// ServicePID 服务 PID（service_lifecycle 的 post_ready/pre_stop/on_failure 时）
	// REQ-D-004, 2.2.5: pre_start 时为 0（进程尚未启动），post_ready/pre_stop 时为实际 PID，
	// on_failure 时为进程退出前的 PID（proc.PID() 在进程退出后仍返回创建时存储的 PID）
	ServicePID int
	// ServiceExitCode on_failure 时的退出码
	// REQ-D-004, 2.2.5: SUPD_SERVICE_EXIT_CODE
	ServiceExitCode int
	// ServiceSignal on_failure 时的信号
	// REQ-D-004, 2.2.5: SUPD_SERVICE_SIGNAL
	ServiceSignal int
	// RestartCount 服务重启次数
	// REQ-D-004, 2.2.5: SUPD_SERVICE_RESTART_COUNT
	RestartCount int
	// Discovery 当前发现结果
	Discovery *watch.DiscoveryResult
	// TriggerUser 触发者
	TriggerUser string
	// TriggeredAt 原始触发时刻；零值时 Dispatch 入口补当前时间。
	TriggeredAt time.Time
}

// Dispatcher 触发调度器
// REQ-F-022: 根据触发事件调度扩展执行，管理执行顺序和工作目录
type Dispatcher struct {
	executor         *Executor
	baseDir          string
	logDir           string
	hardLimitSeconds int                 // REQ-F-019: config.yaml 的 extension_hard_limit_seconds
	concurrencyMgr   *ConcurrencyManager // REQ-F-018: 并发策略管理器
	mu               sync.RWMutex        // B-06-001 修复：保护 eventPublisher 与 globalEnvFiles 并发读写
	eventPublisher   core.EventPublisher // P-03-001 修复：事件发布器
	globalEnvFiles   []string            // config.yaml env_files；相对路径基于 baseDir
	taskMgr          *TaskManager        // E-06 / A-04-01：供 serialize 排队时统一记录 pending→running 状态
}

// SetTaskManager 注入任务管理器，用于 serialize 排队任务的 pending→running 状态统一登记（E-06 / A-04-01）。
func (d *Dispatcher) SetTaskManager(tm *TaskManager) {
	d.mu.Lock()
	d.taskMgr = tm
	d.mu.Unlock()
}

func (d *Dispatcher) getTaskManager() *TaskManager {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.taskMgr
}

// SetHardLimitSeconds 并发安全更新扩展硬超时上限（K-04-1 热重载立即生效）。
func (d *Dispatcher) SetHardLimitSeconds(sec int) {
	if sec <= 0 {
		return
	}
	d.mu.Lock()
	d.hardLimitSeconds = sec
	d.mu.Unlock()
}

// SetDefaultTimeoutSeconds 并发安全更新扩展默认超时秒数（K-04-1 热重载立即生效）。
func (d *Dispatcher) SetDefaultTimeoutSeconds(sec int) {
	if d.executor != nil {
		d.executor.SetDefaultTimeoutSeconds(sec)
	}
}

// NewDispatcher 创建触发调度器
// REQ-F-022: 初始化调度器
func NewDispatcher(executor *Executor, baseDir, logDir string, hardLimitSeconds int) *Dispatcher {
	return &Dispatcher{
		executor:         executor,
		baseDir:          baseDir,
		logDir:           logDir,
		hardLimitSeconds: hardLimitSeconds,
		concurrencyMgr:   NewConcurrencyManager(), // B-05-001 修复：接入 ConcurrencyManager
	}
}

// SetEventPublisher 注入事件发布器
// P-03-001 修复：用于发布扩展执行相关事件
func (d *Dispatcher) SetEventPublisher(publisher core.EventPublisher) {
	d.mu.Lock()
	d.eventPublisher = publisher
	d.mu.Unlock()
}

// SetGlobalEnvFiles 注入 config.yaml 的全局环境文件加载顺序。
func (d *Dispatcher) SetGlobalEnvFiles(paths []string) {
	d.mu.Lock()
	d.globalEnvFiles = append([]string(nil), paths...)
	d.mu.Unlock()
}

func (d *Dispatcher) getEventPublisher() core.EventPublisher {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.eventPublisher
}

func (d *Dispatcher) getGlobalEnvFiles() []string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if len(d.globalEnvFiles) == 0 {
		return nil
	}
	return append([]string(nil), d.globalEnvFiles...)
}

// SetRuntimes 更新扩展执行器使用的 runtime 配置与扫描结果。
func (d *Dispatcher) SetRuntimes(configRuntimes, discoveredRuntimes map[string]string) {
	if d.executor != nil {
		d.executor.SetRuntimes(configRuntimes, discoveredRuntimes)
	}
}

// GetConcurrencyManager 返回内部 ConcurrencyManager
// N-03-001 修复：供 TaskManager 关联使用
func (d *Dispatcher) GetConcurrencyManager() *ConcurrencyManager {
	return d.concurrencyMgr
}

// CleanupRemovedExtensions 清理被删除扩展的 ConcurrencyManager tracker
// B-05-002: 热重载删除扩展时调用，避免 trackers 残留导致内存泄漏
// 对比 old/new DiscoveryResult，找出被删除的全局扩展和服务级扩展，调用 RemoveExtension
func (d *Dispatcher) CleanupRemovedExtensions(old, new *watch.DiscoveryResult) {
	if old == nil || new == nil {
		return
	}
	// 全局扩展（serviceName 为空字符串哨兵值）
	for extName := range old.GlobalExts {
		if _, exists := new.GlobalExts[extName]; !exists {
			d.concurrencyMgr.RemoveExtension("", extName)
		}
	}
	// 服务级扩展
	for svcName, oldSvc := range old.Services {
		newSvc, exists := new.Services[svcName]
		if !exists {
			// 整个服务被删除，清理其所有扩展
			for extName := range oldSvc.Extensions {
				d.concurrencyMgr.RemoveExtension(svcName, extName)
			}
		} else {
			// 服务存在，检查扩展是否被删除
			for extName := range oldSvc.Extensions {
				if _, exists := newSvc.Extensions[extName]; !exists {
					d.concurrencyMgr.RemoveExtension(svcName, extName)
				}
			}
		}
	}
}

// ExecuteOnDemand 执行单个 on_demand 扩展调用
// A-03-001 修复：on_demand API/CLI 入口需走 ConcurrencyManager 路径，
// 应用 concurrency 策略和 4 层 env 合并（与 service_lifecycle/supd_lifecycle/on_schedule 一致）
// progressCb 由调用方传入，用于实时更新 TaskManager 中的进度
func (d *Dispatcher) ExecuteOnDemand(ctx context.Context, meta *config.ExtensionMeta, tc TriggerContext, actionID string, progressCb ProgressCallback) (*RunResult, error) {
	return d.executeWithConcurrency(ctx, meta, tc, actionID, progressCb)
}

// matchedExtension 匹配到的扩展
// REQ-F-022: 触发匹配结果
type matchedExtension struct {
	extEntry    *watch.ExtensionEntry
	actionID    string
	serviceName string // 空=全局扩展
	// serviceSpec 服务级扩展匹配时携带的服务身份配置，
	// 用于扩展执行时 ResolveRunAs 的服务级身份继承（REQ-F-023, §2.2.13）
	// 全局扩展此字段为空 → ResolveRunAs 回退到 supd 启动用户
	serviceSpec identity.CredentialSpec
}

// Dispatch 触发调度
// REQ-F-022: 根据事件类型和阶段找到匹配扩展，按执行顺序触发
// 执行顺序规则：
//   - 以服务为粒度独立执行：不同服务的扩展可并行
//   - 同一服务内：先串行执行全局扩展（字母序），再串行执行服务级扩展（字母序）
//   - 前一个失败不影响后一个执行
func (d *Dispatcher) Dispatch(ctx context.Context, req DispatchRequest) []*RunResult {
	if req.TriggeredAt.IsZero() {
		req.TriggeredAt = time.Now()
	}
	// Step 1: 找到所有匹配的扩展
	matched := findMatchingExtensions(req)
	if len(matched) == 0 {
		return nil
	}

	// A-05-01 修复：supd_lifecycle 分两阶段执行，对齐 §2.2.12「先全局后服务级」顺序且全局扩展仅执行一次，
	// 避免全局扩展被复制进每个服务组并行触发并在共享 tracker 下互相取消。
	if req.EventType == "supd_lifecycle" {
		var globalExts []matchedExtension
		serviceExtsByName := make(map[string][]matchedExtension)
		for _, m := range matched {
			if m.serviceName == "" {
				globalExts = append(globalExts, m)
			} else {
				serviceExtsByName[m.serviceName] = append(serviceExtsByName[m.serviceName], m)
			}
		}
		var allResults []*RunResult
		if len(globalExts) > 0 {
			allResults = append(allResults, d.executeForService(ctx, "", globalExts, req)...)
		}
		if len(serviceExtsByName) > 0 {
			var mu sync.Mutex
			var wg sync.WaitGroup
			for svcName, exts := range serviceExtsByName {
				wg.Add(1)
				go func(svc string, extensions []matchedExtension) {
					defer wg.Done()
					results := d.executeForService(ctx, svc, extensions, req)
					mu.Lock()
					allResults = append(allResults, results...)
					mu.Unlock()
				}(svcName, exts)
			}
			wg.Wait()
		}
		return allResults
	}

	// Step 2: 按服务分组
	serviceGroups := groupByService(matched)

	// Step 3: 不同服务的组可并行执行
	var mu sync.Mutex
	var wg sync.WaitGroup
	var allResults []*RunResult

	for svcName, exts := range serviceGroups {
		wg.Add(1)
		go func(svc string, extensions []matchedExtension) {
			defer wg.Done()
			results := d.executeForService(ctx, svc, extensions, req)
			mu.Lock()
			allResults = append(allResults, results...)
			mu.Unlock()
		}(svcName, exts)
	}

	wg.Wait()
	return allResults
}

// findMatchingExtensions 找到所有匹配当前事件的扩展
// REQ-F-022: 遍历 DiscoveryResult 中的所有扩展的 triggers，匹配 EventType+Phase
// REQ-D-004: service_lifecycle 时仅匹配指定服务的服务级扩展
// REQ-F-023, §2.2.13: 服务级扩展匹配时携带服务的身份配置，供执行时 ResolveRunAs 继承
func findMatchingExtensions(req DispatchRequest) []matchedExtension {
	var matched []matchedExtension

	// 遍历全局扩展（serviceSpec 为空 → ResolveRunAs 回退到 supd 启动用户）
	for _, extEntry := range req.Discovery.GlobalExts {
		matched = append(matched, matchExtension(extEntry, req, "", identity.CredentialSpec{})...)
	}

	// 遍历服务级扩展（serviceSpec = svcEntry.Config 的身份配置）
	for _, svcEntry := range req.Discovery.Services {
		// REQ-D-004: service_lifecycle 时仅匹配触发该事件的服务
		if req.EventType == "service_lifecycle" && req.ServiceName != "" && svcEntry.Name != req.ServiceName {
			continue
		}
		// 防御性：Config 可能在异常 DiscoveryResult 中为 nil（如测试桩或部分加载）
		var serviceSpec identity.CredentialSpec
		if svcEntry.Config != nil {
			serviceSpec = svcEntry.Config.ToCredentialSpec()
		}
		for _, extEntry := range svcEntry.Extensions {
			matched = append(matched, matchExtension(extEntry, req, svcEntry.Name, serviceSpec)...)
		}
	}

	return matched
}

// matchExtension 检查单个扩展是否匹配当前触发事件
// REQ-F-022: 根据 EventType+Phase 匹配扩展的 triggers 定义
// REQ-F-023: serviceName/serviceSpec 描述扩展所属服务的上下文，供执行时身份继承
// R-06 修复：meta.yaml 解析失败时 Meta 为 nil，跳过该扩展的触发匹配（不可执行）
// A-05-EX-02 修复：返回全部匹配触发器，避免同一 event 多条 lifecycle 触发器仅执行首条。
func matchExtension(extEntry *watch.ExtensionEntry, req DispatchRequest, serviceName string, serviceSpec identity.CredentialSpec) []matchedExtension {
	meta := extEntry.Meta
	if meta == nil {
		// Meta=nil 表示 meta.yaml 解析失败，扩展保留在列表仅供诊断，不参与触发匹配
		return nil
	}
	if !meta.IsEnabled() {
		return nil
	}

	var out []matchedExtension
	switch req.EventType {
	case "on_demand":
		if meta.Triggers.OnDemand != nil && *meta.Triggers.OnDemand {
			actionID := FindActionByID(meta, "")
			out = append(out, matchedExtension{
				extEntry:    extEntry,
				actionID:    actionID,
				serviceName: serviceName,
				serviceSpec: serviceSpec,
			})
		}
	case "on_schedule":
		for _, schedule := range meta.Triggers.OnSchedule {
			if schedule.Cron != "" {
				actionID := schedule.Action
				if actionID == "" {
					actionID = FindActionByID(meta, "")
				} else if FindActionByID(meta, actionID) == "" {
					slog.Warn("extension trigger references unknown action, skipping", "extension", meta.Name, "trigger", "on_schedule", "action", actionID)
					continue
				}
				out = append(out, matchedExtension{
					extEntry:    extEntry,
					actionID:    actionID,
					serviceName: serviceName,
					serviceSpec: serviceSpec,
				})
			}
		}
	case "service_lifecycle":
		for _, lc := range meta.Triggers.ServiceLifecycle {
			if lc.Event == req.Phase {
				actionID := lc.Action
				if actionID == "" {
					actionID = FindActionByID(meta, "")
				} else if FindActionByID(meta, actionID) == "" {
					slog.Warn("extension trigger references unknown action, skipping", "extension", meta.Name, "trigger", "service_lifecycle", "action", actionID)
					continue
				}
				out = append(out, matchedExtension{
					extEntry:    extEntry,
					actionID:    actionID,
					serviceName: serviceName,
					serviceSpec: serviceSpec,
				})
			}
		}
	case "supd_lifecycle":
		for _, lc := range meta.Triggers.SupdLifecycle {
			if lc.Event == req.Phase {
				actionID := lc.Action
				if actionID == "" {
					actionID = FindActionByID(meta, "")
				} else if FindActionByID(meta, actionID) == "" {
					slog.Warn("extension trigger references unknown action, skipping", "extension", meta.Name, "trigger", "supd_lifecycle", "action", actionID)
					continue
				}
				out = append(out, matchedExtension{
					extEntry:    extEntry,
					actionID:    actionID,
					serviceName: serviceName,
					serviceSpec: serviceSpec,
				})
			}
		}
	}

	return out
}

// FindActionByID 查找 action
// REQ-F-022: 根据 actionID 查找 action，id 为空时返回第一个 action
// 返回 actionID（args 已删除，统一用 SUPD_ACTION 环境变量区分 action）
func FindActionByID(meta *config.ExtensionMeta, actionID string) string {
	if actionID != "" {
		for _, a := range meta.Actions {
			if a.ID == actionID {
				return a.ID
			}
		}
	}
	// 返回第一个 action
	if len(meta.Actions) > 0 {
		return meta.Actions[0].ID
	}
	return "run"
}

// groupByService 按服务名分组
// REQ-F-022: 以服务为粒度独立执行，全局扩展包含在拥有匹配扩展的服务组中
// 同一服务内：先全局扩展（字母序），后服务级扩展（字母序）
// 无服务级扩展时，全局扩展形成独立组
func groupByService(matched []matchedExtension) map[string][]matchedExtension {
	var globalExts, serviceExts []matchedExtension
	for _, m := range matched {
		if m.serviceName == "" {
			globalExts = append(globalExts, m)
		} else {
			serviceExts = append(serviceExts, m)
		}
	}

	groups := make(map[string][]matchedExtension)

	// 服务级扩展按服务名分组
	for _, m := range serviceExts {
		groups[m.serviceName] = append(groups[m.serviceName], m)
	}

	// 全局扩展的处理：
	// 如果有服务级扩展，全局扩展包含在每个服务组中
	// 如果没有服务级扩展，全局扩展形成独立组（serviceName 为空）
	if len(globalExts) > 0 {
		if len(groups) > 0 {
			// 全局扩展包含在每个服务组中
			// executeForService 会负责排序：先全局后服务级
			for svcName := range groups {
				// A-05-EX-01 修复：显式分配新切片，避免 append(globalExts, ...) 共享底层数组串写多服务组
				merged := make([]matchedExtension, 0, len(globalExts)+len(groups[svcName]))
				merged = append(merged, globalExts...)
				merged = append(merged, groups[svcName]...)
				groups[svcName] = merged
			}
		} else {
			// 无服务级扩展，全局扩展独立组
			groups[""] = append(groups[""], globalExts...)
		}
	}

	return groups
}

// buildWorkDir 构建扩展工作目录和相对 entry 的解析根：扩展自身目录（meta.yaml 所在目录）。
// 这样 entry 中的相对路径（如 run.js）基于扩展自身目录解析，与扩展目录结构保持一致。
func buildWorkDir(baseDir string, extEntry *watch.ExtensionEntry) string {
	// 创建 script_tmp 临时目录，供扩展脚本写入临时文件
	var dirName string
	if extEntry.ServiceName == "" {
		dirName = "global+" + extEntry.Name
	} else {
		dirName = extEntry.ServiceName + "+" + extEntry.Name
	}
	scriptTmp := filepath.Join(baseDir, "script_tmp", dirName)
	if err := os.MkdirAll(scriptTmp, 0755); err != nil {
		slog.Warn("create extension script_tmp dir failed", "dir", scriptTmp, "extension", extEntry.Name, "service", extEntry.ServiceName, "error", err)
	}

	// 工作目录为扩展自身目录（meta.yaml 所在目录），相对 entry 基于此解析
	return filepath.Dir(extEntry.ConfigPath)
}

// executeForService 以服务为粒度执行扩展
// REQ-F-022: 先全局扩展（字母序），后服务级扩展（字母序），串行执行，前失败不影响后
func (d *Dispatcher) executeForService(ctx context.Context, serviceName string, exts []matchedExtension, req DispatchRequest) []*RunResult {
	// 分离全局扩展和服务级扩展
	var globalExts, serviceExts []matchedExtension
	for _, ext := range exts {
		if ext.serviceName == "" {
			globalExts = append(globalExts, ext)
		} else {
			serviceExts = append(serviceExts, ext)
		}
	}

	// REQ-F-022: 同类型内部按目录名字母序串行执行
	sort.Slice(globalExts, func(i, j int) bool {
		return globalExts[i].extEntry.Name < globalExts[j].extEntry.Name
	})
	sort.Slice(serviceExts, func(i, j int) bool {
		return serviceExts[i].extEntry.Name < serviceExts[j].extEntry.Name
	})

	// REQ-F-022: 先串行执行全局扩展，再串行执行服务级扩展
	ordered := make([]matchedExtension, 0, len(globalExts)+len(serviceExts))
	ordered = append(ordered, globalExts...)
	ordered = append(ordered, serviceExts...)

	var results []*RunResult
	for _, ext := range ordered {
		// REQ-F-022: 构建工作目录
		workDir := buildWorkDir(d.baseDir, ext.extEntry)

		// 构建触发上下文
		// REQ-D-004, 2.2.5: 全局扩展在 service_lifecycle 触发时，SUPD_SERVICE 注入触发源服务名
		svcName := ext.serviceName
		if svcName == "" && req.EventType == "service_lifecycle" && req.ServiceName != "" {
			svcName = req.ServiceName
		}
		// REQ-F-023, §2.2.13 line 677: 全局扩展默认 run_as = supd 启动用户（不继承任何服务身份）
		// 即使被 service_lifecycle 触发，全局扩展的 ServiceSpec 也必须为空，
		// 让 ResolveRunAs 走全局分支继承 supd 用户。
		// 服务级扩展的 serviceSpec 在 findMatchingExtensions 中已填充为 svcEntry.Config 的身份配置。
		var serviceDir string
		var serviceSystem string
		var serviceMounts []string
		var serviceROHost bool
		if ext.extEntry.ServiceName != "" {
			if req.Discovery != nil && req.Discovery.Services != nil {
				if se, ok := req.Discovery.Services[ext.extEntry.ServiceName]; ok {
					if se.ConfigPath != "" {
						serviceDir = filepath.Dir(se.ConfigPath)
					}
					if se.Config != nil {
						serviceSystem = se.Config.System
						serviceMounts = se.Config.Mounts
						serviceROHost = se.Config.ReadOnlyHostSystem
					}
				}
			}
			if serviceDir == "" && d.baseDir != "" {
				serviceDir = filepath.Join(d.baseDir, "services", ext.extEntry.ServiceName)
			}
		}

		tc := TriggerContext{
			EventType:                 req.EventType,
			TriggerSource:             req.EventType,
			TriggerUser:               req.TriggerUser,
			Phase:                     req.Phase,
			ServiceName:               svcName,
			ServiceDir:                serviceDir,
			ServiceSystem:             serviceSystem,
			ServiceMounts:             serviceMounts,
			ServiceReadOnlyHostSystem: serviceROHost,
			ServiceSpec:               ext.serviceSpec,
			ServicePID:       req.ServicePID,
			ServiceExitCode:  req.ServiceExitCode,
			ServiceSignal:    req.ServiceSignal,
			RestartCount:     req.RestartCount,
			ActionID:         ext.actionID,
			WorkDir:          workDir,
			ExtensionEnvPath: ext.extEntry.EnvPath,
			ServiceLevel:     ext.extEntry.ServiceName != "",
			TriggeredAt:      req.TriggeredAt,
		}

		// REQ-F-022: 前一个失败不影响后一个执行
		// B-05-001 修复：通过 ConcurrencyManager 执行，应用 concurrency 策略
		result, _ := d.executeWithConcurrency(ctx, ext.extEntry.Meta, tc, ext.actionID, nil)
		if result != nil {
			results = append(results, result)
		}
	}

	return results
}

// executeWithConcurrency 通过 ConcurrencyManager 执行扩展，应用并发策略
// B-05-001 修复：将 ConcurrencyManager 接入生产代码
// REQ-F-018, 2.2.7: 同一 action 多次触发的行为由 concurrency 字段控制
// J-02-001 修复：接入 REQ-F-015 4层 env 合并逻辑
// A-03-001 修复：添加 progressCb 参数，支持 on_demand 调用的实时进度回调
func (d *Dispatcher) executeWithConcurrency(ctx context.Context, meta *config.ExtensionMeta, tc TriggerContext, actionID string, progressCb ProgressCallback) (*RunResult, error) {
	// 生成 runID（与 executor.Execute 内部逻辑一致）
	runID := tc.RunID
	if runID == "" {
		runID = uuid.New().String()
		tc.RunID = runID
	}

	// B-05-01 修复：关机 draining 期间拒绝非生命周期类新扩展任务，防止挤占关机等待预算
	if d.concurrencyMgr.IsDraining() && tc.EventType != "supd_lifecycle" && tc.EventType != "service_lifecycle" {
		now := time.Now()
		return &RunResult{
			RunID:         runID,
			ExtensionName: meta.Name,
			ActionID:      actionID,
			State:         TaskCanceled,
			StartedAt:     now,
			FinishedAt:    now,
			TriggerType:   tc.EventType,
			ServiceName:   tc.ServiceName,
			ResultLevel:   "warning",
			ResultMsg:     "supd is draining; new extension run rejected",
		}, nil
	}

	// 解析并发策略（默认 replace）
	concurrencyStr := meta.Concurrency
	if concurrencyStr == "" {
		concurrencyStr = "replace"
	}
	cfg, parseErr := ParseConcurrency(concurrencyStr)
	if parseErr != nil {
		// 配置校验本应拦截，此处为运行时兜底：记录警告并降级为 replace
		slog.Warn("invalid concurrency value, falling back to replace",
			"extension", meta.Name, "concurrency", concurrencyStr, "err", parseErr)
		cfg = ConcurrencyConfig{Policy: PolicyReplace}
	}

	// 获取该扩展+action 的追踪器
	// D-07-2 修复：全局扩展（ServiceLevel=false，即使被 service_lifecycle 触发携带了 ServiceName）
	// 统一以 "" 作为作用域键，避免与同名服务级扩展串扰及删除时误判。
	trackerScope := ""
	if tc.ServiceLevel {
		trackerScope = tc.ServiceName
	}
	tracker := d.concurrencyMgr.GetTracker(trackerScope, meta.Name, actionID, cfg.Policy, cfg.DebounceMs)

	// J-02-001 / R-N2: 构建 4 层 env 合并结果并叠加运行时临时 TempEnv
	mergedEnvSlice := d.BuildMergedEnv(tc)

	// 通过 tracker 执行，应用并发策略（replace/serialize/parallel/debounce）
	// 传入 ctx 作为父 context，确保外部取消能传播到扩展任务

	// P-03-001 修复：发布 extension_started 事件
	if pub := d.getEventPublisher(); pub != nil {
		pub.Publish("extension_started", map[string]any{
			"run_id":       runID,
			"extension":    meta.Name,
			"action":       actionID,
			"trigger_type": tc.EventType,
			"service":      tc.ServiceName,
		})
	}

	// E-06 / A-04-01：serialize 排队时在锁同步入队点记录 TaskPending，真正执行时经 OnStart 推进为 TaskRunning，
	// 覆盖 on_demand / cron / service_lifecycle / supd_lifecycle / operation 全路径，消除预检 TOCTOU。
	var onQueued func()
	if tm := d.getTaskManager(); tm != nil && !tc.DryRun {
		onQueued = func() {
			tm.RecordRun(&RunResult{
				RunID:         runID,
				ExtensionName: meta.Name,
				ActionID:      actionID,
				State:         TaskPending,
				StartedAt:     time.Now(),
				TriggerType:   tc.EventType,
				ServiceName:   tc.ServiceName,
			})
		}
		prevOnStart := tc.OnStart
		tc.OnStart = func() {
			if cur := tm.GetRun(runID); cur != nil && cur.State == TaskPending {
				tm.RecordRun(&RunResult{
					RunID:         runID,
					ExtensionName: meta.Name,
					ActionID:      actionID,
					State:         TaskRunning,
					StartedAt:     time.Now(),
					TriggerType:   tc.EventType,
					ServiceName:   tc.ServiceName,
				})
			}
			if prevOnStart != nil {
				prevOnStart()
			}
		}
	}

	result, err := tracker.ApplyWithQueuedHook(ctx, runID, onQueued, func(childCtx context.Context) (*RunResult, error) {
		d.mu.RLock()
		hardLimit := d.hardLimitSeconds
		d.mu.RUnlock()
		return d.executor.Execute(childCtx, meta, tc, mergedEnvSlice, hardLimit, progressCb)
	})

	// F2-001 修复：tracker.Apply 在 serialize 队列满等失败路径返回的 RunResult 仅含
	// RunID/State/ResultMsg，缺少 ExtensionName/ActionID/TriggerType/StartedAt/FinishedAt。
	// 缺失 StartedAt（零值 time.Time{}）会导致 TaskHistory.lazyCleanupLocked 误判为超期记录
	// 立即删除（task_history.go:158 r.StartedAt.Before(cutoff)），使 queue full 的 failed 记录
	// 无法进入任务历史，违反规格 §2.2.7「超过上限的触发立即以 failed 结束」与 §2.2.9 任务历史保留要求。
	// 此处统一补全元数据字段，确保所有失败路径的 result 可被正确持久化与查询。
	if result != nil {
		if result.ExtensionName == "" {
			result.ExtensionName = meta.Name
		}
		if result.ActionID == "" {
			result.ActionID = actionID
		}
		if result.TriggerType == "" {
			result.TriggerType = tc.EventType
		}
		if result.ServiceName == "" {
			result.ServiceName = tc.ServiceName
		}
		now := time.Now()
		if result.StartedAt.IsZero() {
			result.StartedAt = now
		}
		if result.FinishedAt.IsZero() {
			result.FinishedAt = now
		}
	}

	// P-03-001 / C-05-01 修复：根据执行结果发布对应事件
	if pub := d.getEventPublisher(); pub != nil && result != nil {
		eventType, payload := buildExtensionTerminalEvent(result, meta)
		pub.Publish(eventType, payload)
	}

	// C-05-005 修复：接入 failure_handler，记录扩展执行失败
	if err == nil && result != nil && !result.IsSuccess() {
		HandleExtensionFailure(result, slog.Default())
	}
	return result, err
}

// extensionEventTypeForState 将扩展终态映射为规格 §2.9.7 锁定的 14 种事件类型之一。
// C-05-01 / C-05-02: TaskKilled 归入 extension_canceled（由 payload.terminal_state 区分 killed/canceled），
// 严禁滑落为 extension_completed；未知态 Fail-Closed 映射为 extension_failed。
func extensionEventTypeForState(state TaskState) string {
	switch state {
	case TaskSuccess:
		return "extension_completed"
	case TaskFailed:
		return "extension_failed"
	case TaskCanceled, TaskKilled:
		return "extension_canceled"
	case TaskTimeout:
		return "extension_timeout"
	default:
		return "extension_failed"
	}
}

// buildExtensionTerminalEvent 构造扩展终态事件的事件类型与载荷。
func buildExtensionTerminalEvent(result *RunResult, meta *config.ExtensionMeta) (string, map[string]any) {
	eventType := extensionEventTypeForState(result.State)
	payload := map[string]any{
		"run_id":         result.RunID,
		"extension":      result.ExtensionName,
		"action":         result.ActionID,
		"state":          string(result.State),
		"terminal_state": string(result.State), // C-05-02: 保持 14 种事件不变，通过 terminal_state 区分 killed/canceled
		"exit_code":      result.ExitCode,
	}
	if !result.StartedAt.IsZero() && !result.FinishedAt.IsZero() {
		payload["duration_ms"] = result.FinishedAt.Sub(result.StartedAt).Milliseconds()
	}
	if result.State == TaskTimeout && meta != nil && meta.TimeoutSeconds > 0 {
		payload["timeout_seconds"] = meta.TimeoutSeconds
	}
	if (eventType == "extension_failed" || eventType == "extension_canceled") && result.ResultMsg != "" {
		payload["error"] = result.ResultMsg
	}
	return eventType, payload
}

// buildMergedEnv 构建合并后的环境变量切片
// J-02-001 修复：接入 REQ-F-015 的 4 层 env 合并逻辑
// 合并顺序（后者覆盖前者）：
//  1. 全局 env 文件（env/*.yaml，按文件名字母序）
//  2. 当前全局扩展私有 env（由发现结果提供真实路径）
//  3. 服务 env（services/<svc>/env.yaml）
//  4. 当前服务级扩展私有 env（由发现结果提供真实路径）
//
// loadOptionalEnvFile 加载可选 env.yaml：文件不存在时静默跳过（不 WARN），
// 存在但读取/解析失败时输出 WARN 并返回 nil。
// 运行时优化方案 §1.2：缺失的 env 文件是正常的缺省情况，不视为问题。
func loadOptionalEnvFile(path string) *config.EnvFile {
	ef, err := config.LoadEnv(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("load env file failed", "path", path, "error", err)
		}
		return nil
	}
	return ef
}

// BuildMergedEnv 构建 4 层 env 合并结果并叠加运行时临时 TempEnv（供并发路径与 dry_run 共用）。
func (d *Dispatcher) BuildMergedEnv(tc TriggerContext) []string {
	mergedEnvSlice := d.buildMergedEnv(tc)
	if len(tc.TempEnv) > 0 {
		for k, v := range tc.TempEnv {
			mergedEnvSlice = append(mergedEnvSlice, fmt.Sprintf("%s=%s", k, v))
		}
	}
	return mergedEnvSlice
}

func (d *Dispatcher) buildMergedEnv(tc TriggerContext) []string {
	var layers []*config.EnvFile

	// Layer 1: config.yaml env_files；未注入时保留旧行为，扫描 env/ 目录。
	globalEnvFiles := d.getGlobalEnvFiles()
	paths := make([]string, 0, len(globalEnvFiles))
	if len(globalEnvFiles) > 0 {
		for _, path := range globalEnvFiles {
			if path != "" {
				paths = append(paths, config.ResolvePath(d.baseDir, path))
			}
		}
	} else {
		globalEnvDir := filepath.Join(d.baseDir, "env")
		if entries, err := os.ReadDir(globalEnvDir); err == nil {
			for _, entry := range entries {
				if entry.IsDir() {
					continue
				}
				name := entry.Name()
				if strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml") {
					paths = append(paths, filepath.Join(globalEnvDir, name))
				}
			}
			sort.Strings(paths)
		}
	}
	for _, path := range paths {
		if ef := loadOptionalEnvFile(path); ef != nil {
			layers = append(layers, ef)
		}
	}

	// Layer 2: 当前全局扩展私有 env。
	if !tc.ServiceLevel && tc.ExtensionEnvPath != "" {
		if ef := loadOptionalEnvFile(tc.ExtensionEnvPath); ef != nil {
			layers = append(layers, ef)
		}
	}

	// Layer 3: 服务 env。
	if tc.ServiceLevel && tc.ServiceName != "" {
		svcEnvPath := filepath.Join(d.baseDir, "services", tc.ServiceName, "env.yaml")
		if ef := loadOptionalEnvFile(svcEnvPath); ef != nil {
			layers = append(layers, ef)
		}
	}

	// Layer 4: 当前服务级扩展私有 env。
	if tc.ServiceLevel && tc.ExtensionEnvPath != "" {
		if ef := loadOptionalEnvFile(tc.ExtensionEnvPath); ef != nil {
			layers = append(layers, ef)
		}
	}

	if len(layers) == 0 {
		return nil
	}

	// 合并并过滤 enabled=false 的变量
	merged := config.MergeEnv(layers...)
	injected := config.ToInjectEnv(merged)

	// 转为 "KEY=VALUE" 格式
	result := make([]string, 0, len(injected))
	for k, v := range injected {
		result = append(result, k+"="+v)
	}
	return result
}
