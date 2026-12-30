package api

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/google/uuid"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/extension"
	"github.com/supdorg/supd/internal/identity"
	"github.com/supdorg/supd/internal/watch"
)

// --- ExtensionProvider 适配器 ---

type CoreExtensionProvider struct {
	mu         sync.RWMutex
	Discovery  *watch.DiscoveryResult
	Executor   *extension.Executor
	Dispatcher *extension.Dispatcher // A-03-001 修复：on_demand 调用走 Dispatcher 路径，应用并发策略和 env 合并
	TaskMgr    *extension.TaskManager
	BaseDir    string
	// B-04-001 修复：on_demand 异步执行的根 context，由 run.go 的 app context 派生
	// supd 退出时此 context 被取消，避免扩展进程孤儿化
	AppCtx context.Context
	runWG  sync.WaitGroup // 精确追踪异步 on_demand goroutine 退出（消除测试 TempDir RemoveAll flake）
}

// WaitRuns 等待所有已派发的异步 on_demand 扩展 goroutine 退出。
func (p *CoreExtensionProvider) WaitRuns() {
	if p == nil {
		return
	}
	p.runWG.Wait()
}

func (p *CoreExtensionProvider) getDiscovery() *watch.DiscoveryResult {
	p.mu.RLock()
	d := p.Discovery
	p.mu.RUnlock()
	return d
}

// SetDiscovery 热重载时并发安全更新 Discovery 引用（B-06-1）
func (p *CoreExtensionProvider) SetDiscovery(d *watch.DiscoveryResult) {
	if p == nil || d == nil {
		return
	}
	p.mu.Lock()
	p.Discovery = d
	p.mu.Unlock()
}

func (p *CoreExtensionProvider) ListExtensions() []ExtensionInfo {
	exts := make([]ExtensionInfo, 0)
	disc := p.getDiscovery()
	// D-05-02 修复：Discovery 为 nil 时返回空列表（热重载期间可能短暂为 nil）
	if disc == nil {
		return exts
	}

	// 全局扩展
	for name, extEntry := range disc.GlobalExts {
		exts = append(exts, p.extEntryToInfo(name, extEntry, ""))
	}

	// 服务级扩展
	for _, svcEntry := range disc.Services {
		for extName, extEntry := range svcEntry.Extensions {
			exts = append(exts, p.extEntryToInfo(extName, extEntry, svcEntry.Name))
		}
	}

	return exts
}

func (p *CoreExtensionProvider) extEntryToInfo(name string, extEntry *watch.ExtensionEntry, serviceName string) ExtensionInfo {
	// D-05-02 修复：extEntry 或 Meta 为 nil 时返回最小化 info，避免 nil 解引用 panic
	// R-06 修复：Meta 为 nil 但 ParseError 非空时，暴露错误信息给前端用于诊断
	if extEntry == nil || extEntry.Meta == nil {
		info := ExtensionInfo{
			Name:    name,
			Service: serviceName,
			Enabled: false,
		}
		if extEntry != nil && extEntry.ParseError != "" {
			info.DisplayState = string(extension.DisplayConfigError)
			info.ConfigErrors = []string{config.SanitizeBaseDir(p.BaseDir, extEntry.ParseError)}
			info.ConfigPath = extEntry.ConfigPath
			info.EnvPath = extEntry.EnvPath
		}
		return info
	}
	meta := extEntry.Meta
	enabled := meta.IsEnabled()
	displayState := string(extension.GetDisplayState(meta))
	triggerType := extension.GetTriggerType(meta)

	// R-06 / Y21-AUD-01：除 trigger.action 等语义校验错误外，热重载 PreserveOldConfigOnError
	// 保留旧 Meta 同时填充的 extEntry.ParseError 也必须暴露到 ConfigErrors（脱敏 BaseDir），
	// 与服务（state_provider.go）及虚拟系统（system_env_handler.go）错误可见性保持一致。
	configErrors := extension.GetConfigErrors(meta)
	if extEntry.ParseError != "" {
		configErrors = append(configErrors, config.SanitizeBaseDir(p.BaseDir, extEntry.ParseError))
	}

	info := ExtensionInfo{
		Name:         name,
		Version:      meta.Version,
		Description:  meta.Description,
		Enabled:      enabled,
		DisplayState: displayState,
		TriggerType:  triggerType,
		Service:      serviceName,
		Meta:         meta,
		ConfigPath:   extEntry.ConfigPath,
		EnvPath:      extEntry.EnvPath,
		ConfigErrors: configErrors,
	}

	// REQ-2.2.14: 扩展列表展示运行历史统计
	// 从 TaskManager 获取该扩展的任务历史并聚合统计
	if p.TaskMgr != nil {
		runs := p.TaskMgr.ListRuns(extension.RunFilter{
			ExtensionName: name,
			ServiceName:   serviceName,
			GlobalOnly:    serviceName == "",
		})
		info.RunCount = len(runs)
		var lastRun *extension.RunResult
		for i := range runs {
			r := runs[i]
			if r.State == extension.TaskSuccess {
				info.SuccessCount++
			} else if r.State == extension.TaskFailed || r.State == extension.TaskTimeout ||
				r.State == extension.TaskKilled {
				info.FailCount++
			}
			if lastRun == nil || r.StartedAt.After(lastRun.StartedAt) {
				lastRun = r
			}
		}
		if lastRun != nil {
			info.LastRunAt = lastRun.StartedAt.Format("2006-01-02T15:04:05Z07:00")
			info.LastStatus = string(lastRun.State)
		}
	}

	return info
}

func (p *CoreExtensionProvider) GetExtension(name string) (*ExtensionInfo, bool) {
	disc := p.getDiscovery()
	// D-05-1 修复：Discovery 为 nil 时返回 nil, false（热重载期间可能短暂为 nil）
	if disc == nil {
		return nil, false
	}
	// 先搜索全局扩展
	if extEntry, ok := disc.GlobalExts[name]; ok {
		info := p.extEntryToInfo(name, extEntry, "")
		return &info, true
	}
	// 再搜索服务级扩展
	// 注意：当多个服务存在同名服务级扩展时，Go map 迭代顺序随机，返回首个匹配不确定。
	// 服务级扩展操作应使用 GetExtensionForService 精确查找。本方法仅用于全局命名空间
	// （GlobalExts 中扩展名唯一）或导入预览等"任意作用域存在即可"的检查。
	for _, svcEntry := range disc.Services {
		if extEntry, ok := svcEntry.Extensions[name]; ok {
			info := p.extEntryToInfo(name, extEntry, svcEntry.Name)
			return &info, true
		}
	}
	return nil, false
}

// GetExtensionForService 按服务作用域精确查找服务级扩展。
//
// service 非空时直接定位 Discovery.Services[service].Extensions[name]，无 map 遍历，
// 结果确定，杜绝多服务同名扩展时的随机匹配。service 为空时退化为 GetExtension 语义。
//
// 修复多服务同名扩展查找竞态：GetExtension 在该场景下随机返回首个匹配，导致
// handleRunServiceExtension/handleGetServiceExtension 偶发 404，且 UpdateExtension/
// DeleteExtension/SaveExtensionEnv/RunExtension/GetExtensionStatus 可能静默误操作
// 到错误服务的扩展（写错 meta.yaml / 删错目录 / 写错 env）。
func (p *CoreExtensionProvider) GetExtensionForService(service, name string) (*ExtensionInfo, bool) {
	// service 为空：退化为按名查找（用于"任意作用域存在即可"的场景，如导入预览）
	if service == "" {
		return p.GetExtension(name)
	}
	disc := p.getDiscovery()
	// D-05-1 修复：Discovery 为 nil 时返回 nil, false（热重载期间可能短暂为 nil）
	if disc == nil {
		return nil, false
	}
	svcEntry, ok := disc.Services[service]
	if !ok {
		return nil, false
	}
	extEntry, ok := svcEntry.Extensions[name]
	if !ok {
		return nil, false
	}
	info := p.extEntryToInfo(name, extEntry, service)
	return &info, true
}

// marshalExtensionMetaYAML 序列化 meta.yaml：若 TimeoutOmitted=true，不将默认 600 固化到磁盘，
// 使手写 YAML 与 WebUI/API 创建/更新的扩展均一致地受全局 extension_default_timeout_seconds 控制（K-04-1）。
func marshalExtensionMetaYAML(meta *config.ExtensionMeta) ([]byte, error) {
	if meta != nil && meta.TimeoutOmitted {
		cp := *meta
		cp.TimeoutSeconds = 0
		return yaml.Marshal(&cp)
	}
	return yaml.Marshal(meta)
}

func (p *CoreExtensionProvider) CreateExtension(meta *config.ExtensionMeta, service string) error {
	if meta == nil || meta.Name == "" || strings.Contains(meta.Name, "/") || strings.Contains(meta.Name, "\\") || strings.Contains(meta.Name, "..") {
		return fmt.Errorf("invalid extension name")
	}
	var dir string
	if service != "" {
		if strings.Contains(service, "/") || strings.Contains(service, "\\") || strings.Contains(service, "..") {
			return fmt.Errorf("invalid service name: %q", service)
		}
		dir = filepath.Join(p.BaseDir, "services", service, "extensions", meta.Name)
	} else {
		dir = filepath.Join(p.BaseDir, "extensions", meta.Name)
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}

	data, err := marshalExtensionMetaYAML(meta)
	if err != nil {
		return fmt.Errorf("marshal extension meta: %w", err)
	}
	return atomicWriteFile(filepath.Join(dir, "meta.yaml"), data, 0644)
}

func (p *CoreExtensionProvider) UpdateExtension(name string, meta *config.ExtensionMeta, service string) error {
	if meta == nil {
		return errors.NewServiceError(errors.ErrServiceConfigInvalid, "extension metadata is required")
	}
	// 修复多服务同名扩展误操作：service 非空时按服务作用域精确查找，
	// 避免写入到错误服务的 meta.yaml（configPath 来自查找结果）。
	info, ok := p.GetExtensionForService(service, name)
	if !ok {
		return errors.NewServiceError(errors.ErrExtensionNotFound, fmt.Sprintf("extension %s not found", name))
	}

	configPath := strings.TrimSpace(info.ConfigPath)
	if configPath == "" {
		return errors.NewServiceError(errors.ErrServiceConfigInvalid, fmt.Sprintf("extension %s config path is empty", name))
	}
	// D-07-01 Sink 防线：无论经哪条入口调用，写盘前强制校验名称一致、schema 合法与作用域合法
	if meta.Name != name {
		return errors.NewServiceError(errors.ErrServiceConfigInvalid, fmt.Sprintf("extension name mismatch: target %q vs meta %q", name, meta.Name))
	}
	if err := config.ValidateExtension(meta); err != nil {
		return errors.NewServiceError(errors.ErrServiceConfigInvalid, err.Error())
	}
	if err := config.ValidateExtensionForScope(meta, info.Service != ""); err != nil {
		return errors.NewServiceError(errors.ErrServiceConfigInvalid, err.Error())
	}

	// service 参数在 UpdateExtension 中不用于定位文件（configPath 已定位），
	// 保留参数以与 CreateExtension 接口一致

	data, err := marshalExtensionMetaYAML(meta)
	if err != nil {
		return fmt.Errorf("marshal extension meta: %w", err)
	}
	if err := atomicWriteFile(configPath, data, 0644); err != nil {
		return err
	}
	// 写入成功后立即通过 COW 更新本 Provider 的 Discovery 内存快照，避免 GET 命中旧缓存
	// 同时不原地改写共享 *watch.DiscoveryResult，消除跨锁竞态（B-06-1）。
	p.refreshDiscoveryMeta(info.Service, name, meta)
	return nil
}

// refreshDiscoveryMeta 通过 COW 替换当前 Provider 的 Discovery 快照中指定扩展的 Meta 指针，
// 避免原地修改共享 ExtensionEntry 与其他持有同一 Discovery 的 Provider 触发 Data Race（B-06-1）。
func (p *CoreExtensionProvider) refreshDiscoveryMeta(service, name string, meta *config.ExtensionMeta) {
	p.mu.Lock()
	defer p.mu.Unlock()
	old := p.Discovery
	if old == nil {
		return
	}
	next := &watch.DiscoveryResult{
		Services:   old.Services,
		GlobalExts: old.GlobalExts,
		Systems:    old.SystemsSnapshot(),
		Runtimes:   old.Runtimes,
		Errors:     old.Errors,
	}
	next.SetPendingSeqs(old.PendingSeqsSnapshot())
	if service != "" {
		svc, ok := old.Services[service]
		if !ok {
			return
		}
		ext, ok := svc.Extensions[name]
		if !ok {
			return
		}
		nextSvcs := make(map[string]*watch.ServiceEntry, len(old.Services))
		for k, v := range old.Services {
			nextSvcs[k] = v
		}
		svcCopy := *svc
		nextExts := make(map[string]*watch.ExtensionEntry, len(svc.Extensions))
		for k, v := range svc.Extensions {
			nextExts[k] = v
		}
		extCopy := *ext
		extCopy.Meta = meta
		extCopy.ParseError = ""
		nextExts[name] = &extCopy
		svcCopy.Extensions = nextExts
		nextSvcs[service] = &svcCopy
		next.Services = nextSvcs
	} else {
		ext, ok := old.GlobalExts[name]
		if !ok {
			return
		}
		nextGlobals := make(map[string]*watch.ExtensionEntry, len(old.GlobalExts))
		for k, v := range old.GlobalExts {
			nextGlobals[k] = v
		}
		extCopy := *ext
		extCopy.Meta = meta
		extCopy.ParseError = ""
		nextGlobals[name] = &extCopy
		next.GlobalExts = nextGlobals
	}
	p.Discovery = next
}

// IsExtensionRunning 检查指定扩展（按全局/服务作用域）在 ConcurrencyManager 中是否有运行/排队任务（D-07-2 修复）。
func (p *CoreExtensionProvider) IsExtensionRunning(name, service string) bool {
	if p == nil || p.Dispatcher == nil {
		return false
	}
	cm := p.Dispatcher.GetConcurrencyManager()
	if cm == nil {
		return false
	}
	return cm.IsExtensionRunning(service, name)
}

func (p *CoreExtensionProvider) DeleteExtension(name string, service string) error {
	// D-07-2 修复：在重命名删除前二次复查活跃运行状态，覆盖 cron/lifecycle/on_demand 全路径
	if p.IsExtensionRunning(name, service) {
		return errors.NewServiceError(errors.ErrServiceRunning,
			fmt.Sprintf("extension %s is currently running and cannot be deleted", name))
	}
	// 修复多服务同名扩展误操作：service 非空时按服务作用域精确查找，
	// 避免备份并删除错误服务的扩展目录（数据丢失）。
	info, ok := p.GetExtensionForService(service, name)
	if !ok {
		// N-03-DELETE-404 修复：返回 ErrExtensionNotFound 以便 handler 映射为 404
		return errors.NewServiceError(errors.ErrExtensionNotFound,
			fmt.Sprintf("extension %s not found", name))
	}

	dir := filepath.Dir(info.ConfigPath)

	// N-03-1 / R-04-001 修复：删除前备份到 .bak.<timestamp>/（含纳秒防同秒冲突），与导入流程一致
	backupDir := dir + ".bak." + time.Now().Format("20060102-150405.000000000")
	if err := os.Rename(dir, backupDir); err != nil {
		return fmt.Errorf("failed to backup extension before delete: %w", err)
	}

	// 备份成功后，异步清理旧的备份目录（保留最近 5 个）
	go cleanupOldBackups(filepath.Dir(dir), filepath.Base(dir)+".bak.")

	return nil
}

// cleanupOldBackups 保留最近 maxKeep 个备份目录，删除更早的
func cleanupOldBackups(parentDir, prefix string) {
	entries, err := os.ReadDir(parentDir)
	if err != nil {
		return
	}
	var backups []os.DirEntry
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if strings.HasPrefix(e.Name(), prefix) {
			backups = append(backups, e)
		}
	}
	// 按名称排序（时间戳保证字典序=时间序）
	sort.Slice(backups, func(i, j int) bool {
		return backups[i].Name() > backups[j].Name()
	})
	// 删除超出保留数量的旧备份
	// C-01-005/I-03-002 修复：RemoveAll 错误记录日志，便于诊断备份清理失败
	maxKeep := 5
	for i := maxKeep; i < len(backups); i++ {
		if rmErr := os.RemoveAll(filepath.Join(parentDir, backups[i].Name())); rmErr != nil {
			slog.Warn("remove old backup failed", "file", backups[i].Name(), "error", rmErr)
		}
	}
}

func (p *CoreExtensionProvider) SaveExtensionEnv(name string, envData *config.EnvFile, service string) error {
	if err := config.ValidateEnv(envData); err != nil {
		return errors.NewServiceError(errors.ErrInvalidRequest, err.Error())
	}
	// 修复多服务同名扩展误操作：service 非空时按服务作用域精确查找，
	// 避免将 env.yaml 写入到错误服务的扩展目录。
	info, ok := p.GetExtensionForService(service, name)
	if !ok {
		return errors.NewServiceError(errors.ErrExtensionNotFound, fmt.Sprintf("extension %s not found", name))
	}

	envPath := info.EnvPath
	if envPath == "" {
		dir := filepath.Dir(info.ConfigPath)
		envPath = filepath.Join(dir, "env.yaml")
	}

	data, err := yaml.Marshal(envData)
	if err != nil {
		return fmt.Errorf("marshal env data: %w", err)
	}
	return atomicWriteFile(envPath, data, 0644)
}

// RunExtension 校验扩展启用状态、作用域与并发策略后触发执行（支持 dry_run 与附加 env 注入）。
func (p *CoreExtensionProvider) RunExtension(ctx context.Context, name string, actionID string, service string, dryRun bool, env map[string]string) (*extension.RunResult, error) {
	if p.Executor == nil {
		return nil, fmt.Errorf("extension executor not configured")
	}

	// 修复多服务同名扩展误操作：service 非空时按服务作用域精确查找，
	// 避免执行到错误服务作用域下同名扩展的 Meta（workDir/serviceDir/serviceSpec
	// 均来自查找结果，误匹配会导致在错误目录下执行错误扩展）。
	info, ok := p.GetExtensionForService(service, name)
	if !ok {
		return nil, errors.NewServiceError(errors.ErrExtensionNotFound, fmt.Sprintf("extension %s not found", name))
	}

	if info.Meta == nil {
		return nil, fmt.Errorf("extension %s has no meta", name)
	}
	// WP2-01：对齐 §2.2.14，enabled: false 的扩展完全不工作，不触发、不执行
	if !info.Meta.IsEnabled() {
		return nil, errors.NewServiceError(errors.ErrInvalidRequest, fmt.Sprintf("extension %s is disabled", name))
	}

	resolvedActionID := extension.FindActionByID(info.Meta, actionID)
	svcName := info.Service

	// WP2-02 / WP2-16：serialize 策略下预检忙碌与队列满状态
	initialState := extension.TaskRunning
	if p.Dispatcher != nil {
		concStr := info.Meta.Concurrency
		if concStr == "" {
			concStr = "replace"
		}
		if concCfg, parseErr := extension.ParseConcurrency(concStr); parseErr == nil && concCfg.Policy == extension.PolicySerialize {
			trackerScope := ""
			if svcName != "" {
				trackerScope = svcName
			}
			busy, queueFull := p.Dispatcher.GetConcurrencyManager().PeekSerializeState(trackerScope, name, resolvedActionID)
			if queueFull {
				return nil, errors.NewServiceError(errors.ErrExtensionFailed, fmt.Sprintf("extension %s serialize queue full", name))
			}
			if busy {
				initialState = extension.TaskPending
			}
		}
	}

	// 预生成 run_id — 异步执行模式：
	// 1. 预记录 TaskRunning 状态到 TaskManager，使 runs API 立即返回此任务
	// 2. goroutine 中执行扩展，通过 onProgress 回调实时更新进度
	// 3. 立即返回预记录结果，前端可通过 runs API 轮询进度和日志
	runID := uuid.New().String()

	// 工作目录为扩展自身目录（meta.yaml 所在目录），相对 entry 基于此解析
	// 服务级扩展单独注入 serviceDir 供 SUPD_SERVICE_DIR 环境变量使用
	serviceDir := ""
	var serviceSpec identity.CredentialSpec
	var serviceSystem string
	var serviceMounts []string
	var serviceROHost bool
	if svcName != "" && p.BaseDir != "" {
		serviceDir = filepath.Join(p.BaseDir, "services", svcName)
	}
	workDir := filepath.Dir(info.ConfigPath)
	// REQ-F-023, §2.2.13: 服务级扩展 on_demand 触发时携带服务的身份配置与虚拟系统视图
	disc := p.getDiscovery()
	if svcName != "" && disc != nil {
		if svcEntry, exists := disc.Services[svcName]; exists && svcEntry.Config != nil {
			serviceSpec = svcEntry.Config.ToCredentialSpec()
			serviceSystem = svcEntry.Config.System
			serviceMounts = svcEntry.Config.Mounts
			serviceROHost = svcEntry.Config.ReadOnlyHostSystem
		}
	}

	triggerSource := "webui"
	triggerUser := "webui"
	timeoutOverride := 0
	if tm, ok := ctx.Value(triggerMetaCtxKey{}).(triggerMeta); ok {
		if tm.source != "" {
			triggerSource = tm.source
		}
		if tm.user != "" {
			triggerUser = tm.user
		}
		if tm.timeoutSeconds > 0 {
			timeoutOverride = tm.timeoutSeconds
		}
	}

	tc := extension.TriggerContext{
		EventType:                 "on_demand",
		TriggerSource:             triggerSource,
		TriggerUser:               triggerUser,
		TriggeredAt:               time.Now(),
		ActionID:                  resolvedActionID,
		TempEnv:                   env, // 运行时临时环境变量（仅本次执行，不持久化）
		ServiceName:               svcName,
		ServiceDir:                serviceDir,
		ServiceSystem:             serviceSystem,
		ServiceMounts:             serviceMounts,
		ServiceReadOnlyHostSystem: serviceROHost,
		ServiceSpec:               serviceSpec,
		WorkDir:                   workDir,
		ExtensionEnvPath:          info.EnvPath,
		ServiceLevel:              svcName != "",
		RunID:                     runID,
		DryRun:                    dryRun,
		TimeoutOverrideSeconds:    timeoutOverride,
	}

	// 预记录 TaskRunning/TaskPending 状态（A-03-5 / WP2-02 / WP2-03：dry_run=true 按规格 §2.11.9 真实执行一次、
	// 支持临时 env 与自定义超时，跳过 TaskMgr.RecordRun 与磁盘日志落盘）
	preliminary := &extension.RunResult{
		RunID:         runID,
		ExtensionName: name,
		ActionID:      resolvedActionID,
		State:         initialState,
		StartedAt:     time.Now(),
		TriggerType:   "on_demand",
		ServiceName:   svcName,
	}
	if !dryRun && p.TaskMgr != nil {
		taskMgr := p.TaskMgr
		if initialState == extension.TaskPending {
			tc.OnStart = func() {
				if existing := taskMgr.GetRun(runID); existing != nil && existing.State == extension.TaskPending {
					updated := *existing
					updated.State = extension.TaskRunning
					updated.StartedAt = time.Now()
					taskMgr.RecordRun(&updated)
				}
			}
		}
		taskMgr.RecordRun(preliminary)
	}

	// 异步执行扩展 — 使用 AppCtx 派生的 context，不受 HTTP 请求生命周期影响
	// B-04-001 修复：supd 退出时 AppCtx 被取消，可终止运行中的 on_demand 扩展
	p.runWG.Add(1)
	go func() {
		defer p.runWG.Done()
		bgCtx := p.AppCtx
		if bgCtx == nil {
			// 兼容路径：AppCtx 未注入时回退到 Background（行为同修复前）
			bgCtx = context.Background()
		}

		// 进度回调：实时更新 TaskManager 中的进度（dry_run 不写正式历史）
		var onProgress extension.ProgressCallback
		if !dryRun && p.TaskMgr != nil {
			taskMgr := p.TaskMgr
			onProgress = func(progress int, resultMsg string) {
				taskMgr.UpdateProgress(runID, progress, resultMsg)
			}
		}

		// A-03-001 修复：on_demand 调用走 Dispatcher 路径，应用 concurrency 策略和 4 层 env 合并
		// 之前直接调用 p.Executor.Execute 绕过了 ConcurrencyManager，导致并发策略和 env 合并失效
		var result *extension.RunResult
		var err error
		if dryRun {
			// A-03-03 / R-N2: dry_run 绕过生产 ConcurrencyManager，但保留 4 层 env 合并与 TempEnv 覆盖。
			var mergedEnv []string
			if p.Dispatcher != nil {
				mergedEnv = p.Dispatcher.BuildMergedEnv(tc)
			} else if len(tc.TempEnv) > 0 {
				for k, v := range tc.TempEnv {
					mergedEnv = append(mergedEnv, k+"="+v)
				}
			}
			result, err = p.Executor.Execute(bgCtx, info.Meta, tc, mergedEnv, config.ExtensionHardLimitSeconds, onProgress)
		} else if p.Dispatcher != nil {
			result, err = p.Dispatcher.ExecuteOnDemand(bgCtx, info.Meta, tc, resolvedActionID, onProgress)
		} else {
			// 兼容路径：Dispatcher 未注入时回退到直接执行（不应用并发策略）
			slog.Warn("Dispatcher not injected, on_demand extension bypasses ConcurrencyManager", "extension", name)
			// O-05-001 修复：使用 config.ExtensionHardLimitSeconds 常量替代字面量 1800
			result, err = p.Executor.Execute(bgCtx, info.Meta, tc, nil, config.ExtensionHardLimitSeconds, onProgress)
		}
		if err != nil {
			slog.Error("异步扩展执行失败", "extension", name, "run_id", runID, "dry_run", dryRun, "error", err)
			if !dryRun && p.TaskMgr != nil && result != nil {
				p.TaskMgr.RecordRun(result)
			}
			return
		}
		// 记录最终结果（同一 run_id，更新预记录；dry_run 跳过正式历史落盘）
		// 进度由 onProgress 回调实时更新到 TaskManager，Execute 的 result.Progress 可能为 0
		// 合并 TaskManager 中的最新进度，避免覆盖
		if !dryRun && p.TaskMgr != nil && result != nil {
			if existing := p.TaskMgr.GetRun(runID); existing != nil && existing.Progress > result.Progress {
				result.Progress = existing.Progress
			}
			p.TaskMgr.RecordRun(result)
		}
	}()

	// 立即返回预记录结果，前端通过 runs API 轮询进度
	return preliminary, nil
}

func (p *CoreExtensionProvider) GetExtensionStatus(name string, service string) (map[string]any, error) {
	// 修复多服务同名扩展误操作：service 非空时按服务作用域精确查找，
	// 避免返回错误服务作用域下同名扩展的状态。
	info, ok := p.GetExtensionForService(service, name)
	if !ok {
		return nil, errors.NewServiceError(errors.ErrExtensionNotFound, fmt.Sprintf("extension %s not found", name))
	}
	// N-03-1 修复：补齐上次执行结果与运行统计字段（规格 §2.6.5）
	resp := map[string]any{
		"name":          info.Name,
		"enabled":       info.Enabled,
		"display_state": info.DisplayState,
		"last_status":   info.LastStatus,
		"run_count":     info.RunCount,
		"success_count": info.SuccessCount,
		"fail_count":    info.FailCount,
	}
	if info.LastRunAt != "" {
		resp["last_run_at"] = info.LastRunAt
	}
	return resp, nil
}
