package watch

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/supdorg/supd/internal/config"
)

// REQ-F-027, 2.4.3: 配置热重载管理

// PendingChange 待生效的变更
// REQ-F-027: "需重启服务"类型的变更标记为"待生效"，不自动重启服务，下次服务重启时应用
type PendingChange struct {
	ServiceName string             // 所属服务（全局配置为空）
	Changes     []ClassifiedChange // 变更列表
	DetectedAt  time.Time          // 检测时间
	Seq         uint64             // A-06-02: 单调递增代次，用于避免旧快照启动误清并发热重载的新待生效变更
}

// ReloadResult 热重载处理结果
// REQ-F-027: 将变更分为立即生效和待生效两类
type ReloadResult struct {
	ImmediateChanges []ClassifiedChange // 立即生效的变更
	PendingChanges   []PendingChange    // 待生效的变更
	Errors           []error            // 重载过程中的错误
}

// ReloadManager 配置热重载管理器
// REQ-F-027 / A-06-2: 使用 mu sync.RWMutex 保护 pendingChanges，支持 API 层并发读取与清理
type ReloadManager struct {
	mu                 sync.RWMutex
	discovery          *Discovery
	pendingChanges     map[string]*PendingChange // key=服务名或"global"
	nextSeq            uint64                    // A-06-02: 单调递增代次计数器（由 mu 保护）
	supdPendingRestart []string                  // N-04-01: 需重启 supd 本身才能生效的 config.yaml 字段
}

// NewReloadManager 创建热重载管理器
// REQ-F-027: 依赖 Discovery 进行文件发现
func NewReloadManager(discovery *Discovery) *ReloadManager {
	return &ReloadManager{
		discovery:      discovery,
		pendingChanges: make(map[string]*PendingChange),
	}
}

// Reload 对比旧的 DiscoveryResult 和新的 DiscoveryResult，生成并提交 ReloadResult，
// 同时将提交时刻的各服务 PendingChange 代次绑定至 newResult（A-06-02）。
func (rm *ReloadManager) Reload(oldResult, newResult *DiscoveryResult) *ReloadResult {
	result, pending := rm.ComputeReload(oldResult, newResult)
	seqs := rm.CommitPendingChangesAndSnapshotSeqs(pending, nil)
	if newResult != nil {
		newResult.SetPendingSeqs(seqs)
	}
	return result
}

// ComputeReload 纯计算版本：仅对比新旧 DiscoveryResult 生成 ReloadResult 与待提交 PendingChange，
// 不修改 rm.pendingChanges（供 applyReload Phase A 零副作用调用）。
func (rm *ReloadManager) ComputeReload(oldResult, newResult *DiscoveryResult) (*ReloadResult, []PendingChange) {
	result := &ReloadResult{}

	// N-04-I2 / A-06-1 修复：配置错误时保留旧配置（不中断服务），并按资源类型生成准确告警文案
	preserved := PreserveOldConfigOnError(oldResult, newResult)
	for _, entry := range preserved {
		switch {
		case strings.HasPrefix(entry, "extension:"):
			result.Errors = append(result.Errors, fmt.Errorf("extension %q meta.yaml load failed, using old config", strings.TrimPrefix(entry, "extension:")))
		case strings.HasPrefix(entry, "system:"):
			result.Errors = append(result.Errors, fmt.Errorf("system %q config load failed, using old config", strings.TrimPrefix(entry, "system:")))
		default:
			result.Errors = append(result.Errors, fmt.Errorf("service %q config load failed, using old config", entry))
		}
	}

	rm.compareConfig(oldResult, newResult, result)
	rm.compareServices(oldResult, newResult, result)
	rm.compareGlobalExtensions(oldResult, newResult, result)
	rm.compareServiceExtensions(oldResult, newResult, result)
	rm.compareSystems(oldResult, newResult, result)

	pending := make([]PendingChange, len(result.PendingChanges))
	copy(pending, result.PendingChanges)
	return result, pending
}

// CommitPendingChanges 原子提交 Phase A 计算出的待生效变更与需重启 supd 字段（N-04-01）。
func (rm *ReloadManager) CommitPendingChanges(pending []PendingChange, supdRestartFields []string) {
	if len(pending) == 0 && len(supdRestartFields) == 0 {
		return
	}
	_ = rm.CommitPendingChangesAndSnapshotSeqs(pending, supdRestartFields)
}

// CommitPendingChangesAndSnapshotSeqs 在同一把锁内提交待生效变更与需重启 supd 字段，
// 并返回此刻全部活跃 pendingChanges 的 key -> Seq 快照（即使本次 pending 为空也返回完整快照，A-06-02）。
func (rm *ReloadManager) CommitPendingChangesAndSnapshotSeqs(pending []PendingChange, supdRestartFields []string) map[string]uint64 {
	now := time.Now()
	rm.mu.Lock()
	defer rm.mu.Unlock()
	for _, pc := range pending {
		if len(pc.Changes) == 0 {
			continue
		}
		key := pc.ServiceName
		if key == "" {
			key = "global"
		}
		// 即使同一字段连续修改且 mergeUniqueChanges 去重后切片长度不变，代次仍须无条件递增，
		// 防止前一次启动尾部误清最新变更。
		rm.nextSeq++
		seq := rm.nextSeq
		if existing, ok := rm.pendingChanges[key]; ok {
			existing.Changes = mergeUniqueChanges(existing.Changes, pc.Changes)
			existing.DetectedAt = now
			existing.Seq = seq
		} else {
			copied := append([]ClassifiedChange(nil), pc.Changes...)
			rm.pendingChanges[key] = &PendingChange{
				ServiceName: pc.ServiceName,
				Changes:     copied,
				DetectedAt:  now,
				Seq:         seq,
			}
		}
	}
	if len(supdRestartFields) > 0 {
		seen := make(map[string]struct{}, len(rm.supdPendingRestart))
		for _, f := range rm.supdPendingRestart {
			seen[f] = struct{}{}
		}
		for _, f := range supdRestartFields {
			if _, ok := seen[f]; !ok {
				seen[f] = struct{}{}
				rm.supdPendingRestart = append(rm.supdPendingRestart, f)
			}
		}
	}
	if len(rm.pendingChanges) == 0 {
		return nil
	}
	seqs := make(map[string]uint64, len(rm.pendingChanges))
	for k, pc := range rm.pendingChanges {
		seqs[k] = pc.Seq
	}
	return seqs
}

// SnapshotPendingSeqs 返回当前所有活跃 pendingChanges 的 key -> Seq 副本（A-06-02）。
func (rm *ReloadManager) SnapshotPendingSeqs() map[string]uint64 {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	if len(rm.pendingChanges) == 0 {
		return nil
	}
	seqs := make(map[string]uint64, len(rm.pendingChanges))
	for k, pc := range rm.pendingChanges {
		seqs[k] = pc.Seq
	}
	return seqs
}

// GetPendingSeq 返回指定服务当前待生效变更的代次（无待生效记录返回 0，A-06-02）。
func (rm *ReloadManager) GetPendingSeq(serviceName string) uint64 {
	key := serviceName
	if key == "" {
		key = "global"
	}
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	if pc, ok := rm.pendingChanges[key]; ok {
		return pc.Seq
	}
	return 0
}

// PendingSupdRestartFields 返回需重启 supd 才能生效的字段列表副本（N-04-01）。
func (rm *ReloadManager) PendingSupdRestartFields() []string {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	if len(rm.supdPendingRestart) == 0 {
		return nil
	}
	out := make([]string, len(rm.supdPendingRestart))
	copy(out, rm.supdPendingRestart)
	return out
}

// compareSystems 对比虚拟系统配置变更，对绑定该系统的未删服务生成待生效变更（A-06-1）。
func (rm *ReloadManager) compareSystems(oldResult, newResult *DiscoveryResult, result *ReloadResult) {
	if oldResult == nil || newResult == nil {
		return
	}
	oldSystems := oldResult.SystemsSnapshot()
	newSystems := newResult.SystemsSnapshot()
	for sysName, oldSys := range oldSystems {
		newSys, exists := newSystems[sysName]
		if !exists || oldSys == nil || newSys == nil || newSys.Config == nil {
			continue
		}
		changes := ClassifyChange(newSys.ConfigPath, oldSys.Config, newSys.Config)
		if len(changes) == 0 {
			continue
		}
		for svcName, svc := range newResult.Services {
			if svc == nil || svc.Config == nil || svc.Config.System != sysName {
				continue
			}
			rm.processChanges(svcName, changes, result)
		}
	}
}

// compareConfig 对比全局配置变更
// REQ-F-027: config.yaml 中不同字段有不同的生效方式
// A-06-001: DiscoveryResult 不携带 *config.Config，此函数无法直接分类。
// config.yaml 变更由调用方（internal/cli/run.go 的 applyReload）独立加载 baseDir/config.yaml，
// 调用 ReloadConfig(cfgPath, oldCfg, newCfg) 完成分类，并合并到 ReloadResult。
// 此处保留空实现以维持 Reload() 主路径结构不变，分类实际在调用方完成。
func (rm *ReloadManager) compareConfig(oldResult, newResult *DiscoveryResult, result *ReloadResult) {
}

// compareServices 对比服务配置变更
// REQ-F-027: 对比 DiscoveryResult 中每个服务的 ServiceConfig 和 EnvPath
func (rm *ReloadManager) compareServices(oldResult, newResult *DiscoveryResult, result *ReloadResult) {
	// 检查旧结果中的每个服务
	for name, oldSvc := range oldResult.Services {
		newSvc, exists := newResult.Services[name]
		if !exists {
			// 服务被删除，不做热重载处理（由上层处理）
			continue
		}

		// REQ-F-027: 对比 service.yaml
		changes := ClassifyChange(oldSvc.ConfigPath, oldSvc.Config, newSvc.Config)
		if len(changes) > 0 {
			rm.processChanges(name, changes, result)
		}

		// A-06-001 修复：服务级 env.yaml 变更检测增加内容对比，避免误报
		// REQ-F-027: env.yaml（服务）→ 需重启服务
		// 当 env.yaml 路径变化或内容变化时，将变更加入处理列表
		if newSvc.EnvPath != "" || oldSvc.EnvPath != "" {
			envPath := newSvc.EnvPath
			if envPath == "" {
				envPath = oldSvc.EnvPath // 被删除时用旧路径记录
			}
			// A-06-001 修复：优先对比扫描时刻记录的 EnvContent 快照，避免两次读取同一当前磁盘路径恒相等
			oldContent := oldSvc.EnvContent
			if oldContent == nil && oldSvc.EnvPath != "" {
				oldContent = readFileIfExists(oldSvc.EnvPath)
			}
			newContent := newSvc.EnvContent
			if newContent == nil && newSvc.EnvPath != "" {
				newContent = readFileIfExists(newSvc.EnvPath)
			}
			// 路径变化或内容变化时才生成变更
			if oldSvc.EnvPath != newSvc.EnvPath || !bytes.Equal(oldContent, newContent) {
				envChanges := ClassifyChange(envPath, nil, nil)
				if len(envChanges) > 0 {
					rm.processChanges(name, envChanges, result)
				}
			}
		}
	}

	// 新增服务由上层服务启动流程处理，此处不做热重载
}

// compareGlobalExtensions 对比全局扩展配置变更
// REQ-F-027: 对比全局扩展的 ExtensionMeta
func (rm *ReloadManager) compareGlobalExtensions(oldResult, newResult *DiscoveryResult, result *ReloadResult) {
	for name, oldExt := range oldResult.GlobalExts {
		newExt, exists := newResult.GlobalExts[name]
		if !exists {
			continue
		}

		changes := ClassifyChange(oldExt.ConfigPath, oldExt.Meta, newExt.Meta)
		if len(changes) > 0 {
			// 全局扩展的变更归属到 "global" 键
			rm.processChanges("global", changes, result)
		}
		rm.compareExtensionEnv("global", oldExt, newExt, result)
	}
}

func (rm *ReloadManager) compareExtensionEnv(scopeKey string, oldExt, newExt *ExtensionEntry, result *ReloadResult) {
	if oldExt == nil || newExt == nil {
		return
	}
	if newExt.EnvPath == "" && oldExt.EnvPath == "" {
		return
	}
	envPath := newExt.EnvPath
	if envPath == "" {
		envPath = oldExt.EnvPath
	}
	oldContent := oldExt.EnvContent
	if oldContent == nil && oldExt.EnvPath != "" {
		oldContent = readFileIfExists(oldExt.EnvPath)
	}
	newContent := newExt.EnvContent
	if newContent == nil && newExt.EnvPath != "" {
		newContent = readFileIfExists(newExt.EnvPath)
	}
	if oldExt.EnvPath != newExt.EnvPath || !bytes.Equal(oldContent, newContent) {
		rm.processChanges(scopeKey, []ClassifiedChange{{
			File:     envPath,
			Category: CategoryNextRun,
			Fields:   []string{"env"},
			Detail:   "扩展环境变量已更新，下次运行生效",
		}}, result)
	}
}

// compareServiceExtensions 对比服务级扩展配置变更
// REQ-F-027: 对比每个服务下的扩展配置
func (rm *ReloadManager) compareServiceExtensions(oldResult, newResult *DiscoveryResult, result *ReloadResult) {
	for svcName, oldSvc := range oldResult.Services {
		newSvc, exists := newResult.Services[svcName]
		if !exists {
			continue
		}

		for extName, oldExt := range oldSvc.Extensions {
			newExt, exists := newSvc.Extensions[extName]
			if !exists {
				continue
			}

			changes := ClassifyChange(oldExt.ConfigPath, oldExt.Meta, newExt.Meta)
			if len(changes) > 0 {
				rm.processChanges(svcName, changes, result)
			}
			rm.compareExtensionEnv(svcName, oldExt, newExt, result)
		}
	}
}

// processChanges 将分类后的变更分为立即生效和待生效
// REQ-F-027: 立即生效变更放入 ImmediateChanges，待生效变更放入 PendingChanges
func (rm *ReloadManager) processChanges(serviceName string, changes []ClassifiedChange, result *ReloadResult) {
	var immediateChanges []ClassifiedChange
	var pendingChanges []ClassifiedChange

	for _, change := range changes {
		switch change.Category {
		case CategoryImmediate:
			immediateChanges = append(immediateChanges, change)
		case CategoryNeedRestart, CategoryNextStart, CategoryNextRun, CategoryNeedSupdRestart:
			pendingChanges = append(pendingChanges, change)
		case CategoryNoImpact:
			// 无影响的变更不记录
		}
	}

	if len(immediateChanges) > 0 {
		result.ImmediateChanges = append(result.ImmediateChanges, immediateChanges...)
	}

	if len(pendingChanges) > 0 {
		pc := PendingChange{
			ServiceName: serviceName,
			Changes:     pendingChanges,
			DetectedAt:  time.Now(),
		}
		result.PendingChanges = append(result.PendingChanges, pc)
	}
}

func mergeUniqueChanges(existing, incoming []ClassifiedChange) []ClassifiedChange {
	seen := make(map[string]struct{}, len(existing))
	changeKey := func(c ClassifiedChange) string {
		return fmt.Sprintf("%s|%s|%v", c.File, c.Category, c.Fields)
	}
	for _, c := range existing {
		seen[changeKey(c)] = struct{}{}
	}
	out := append([]ClassifiedChange(nil), existing...)
	for _, c := range incoming {
		k := changeKey(c)
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			out = append(out, c)
		}
	}
	return out
}

// GetPendingChanges 获取指定服务的待生效变更
// REQ-F-027: WebUI 在服务详情页对"待生效"的变更显示提示"配置已更新，重启服务后生效"
// serviceName: 服务名，空字符串返回全局待生效变更
func (rm *ReloadManager) GetPendingChanges(serviceName string) []PendingChange {
	key := serviceName
	if key == "" {
		key = "global"
	}

	rm.mu.RLock()
	defer rm.mu.RUnlock()
	if pc, ok := rm.pendingChanges[key]; ok {
		cp := PendingChange{
			ServiceName: pc.ServiceName,
			Changes:     append([]ClassifiedChange(nil), pc.Changes...),
			DetectedAt:  pc.DetectedAt,
			Seq:         pc.Seq,
		}
		return []PendingChange{cp}
	}
	return nil
}

// ClearPendingChanges 清除指定服务的待生效变更
// REQ-F-027: 服务重启后调用，清除该服务的待生效变更
func (rm *ReloadManager) ClearPendingChanges(serviceName string) {
	key := serviceName
	if key == "" {
		key = "global"
	}
	rm.mu.Lock()
	delete(rm.pendingChanges, key)
	rm.mu.Unlock()
}

// ClearPendingChangesIfOlderThan 仅当指定服务的待生效变更代次 <= maxSeq 时清除（A-06-02）。
// 返回 true 表示已清除或原本无待生效记录；返回 false 表示存在更新代次的变更而被保留。
func (rm *ReloadManager) ClearPendingChangesIfOlderThan(serviceName string, maxSeq uint64) bool {
	key := serviceName
	if key == "" {
		key = "global"
	}
	rm.mu.Lock()
	defer rm.mu.Unlock()
	pc, ok := rm.pendingChanges[key]
	if !ok {
		return true
	}
	if pc.Seq <= maxSeq {
		delete(rm.pendingChanges, key)
		return true
	}
	return false
}

// ReloadConfig 对比全局配置变更并提交待生效与 supd 重启字段。
func (rm *ReloadManager) ReloadConfig(configPath string, oldCfg, newCfg *config.Config) *ReloadResult {
	result, pending, supdFields := rm.ComputeConfigReload(configPath, oldCfg, newCfg)
	rm.CommitPendingChanges(pending, supdFields)
	return result
}

// ComputeConfigReload 纯计算版本：不修改 rm.pendingChanges / supdPendingRestart（applyReload Phase A）。
func (rm *ReloadManager) ComputeConfigReload(configPath string, oldCfg, newCfg *config.Config) (*ReloadResult, []PendingChange, []string) {
	result := &ReloadResult{}
	changes := ClassifyChange(configPath, oldCfg, newCfg)
	var supdFields []string
	if len(changes) > 0 {
		rm.processChanges("global", changes, result)
		for _, c := range changes {
			if c.Category == CategoryNeedSupdRestart {
				supdFields = append(supdFields, c.Fields...)
			}
		}
	}
	pending := make([]PendingChange, len(result.PendingChanges))
	copy(pending, result.PendingChanges)
	return result, pending, supdFields
}

// ReloadServiceEnv 对比服务级 env.yaml 变更
// REQ-F-027: env.yaml（服务）→ 需重启服务
func (rm *ReloadManager) ReloadServiceEnv(envPath string, serviceName string) *ReloadResult {
	result := &ReloadResult{}

	changes := ClassifyChange(envPath, nil, nil)
	if len(changes) > 0 {
		rm.processChanges(serviceName, changes, result)
		rm.CommitPendingChanges(result.PendingChanges, nil)
	}

	return result
}

// GetAllPendingChanges 获取所有待生效变更
// REQ-F-027: 用于 WebUI 展示所有待生效变更
// RACE-1 修复：加读锁并深拷贝 Changes slice，避免与热重载并发读写
func (rm *ReloadManager) GetAllPendingChanges() []PendingChange {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	all := make([]PendingChange, 0, len(rm.pendingChanges))
	for _, pc := range rm.pendingChanges {
		cp := *pc
		if len(pc.Changes) > 0 {
			cp.Changes = make([]ClassifiedChange, len(pc.Changes))
			copy(cp.Changes, pc.Changes)
		}
		all = append(all, cp)
	}
	return all
}

// HasPendingChanges 检查是否有待生效变更
// REQ-F-027: 用于判断是否需要提示用户
func (rm *ReloadManager) HasPendingChanges(serviceName string) bool {
	key := serviceName
	if key == "" {
		key = "global"
	}
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	_, ok := rm.pendingChanges[key]
	return ok
}

// FormatPendingMessage 格式化待生效变更的提示信息
// REQ-F-027: WebUI 在服务详情页显示"配置已更新，重启服务后生效"
func FormatPendingMessage(pc PendingChange) string {
	if len(pc.Changes) == 0 {
		return ""
	}

	var fieldNames []string
	for _, change := range pc.Changes {
		fieldNames = append(fieldNames, change.Fields...)
	}

	if pc.ServiceName == "" || pc.ServiceName == "global" {
		return fmt.Sprintf("全局配置已更新（%s），需重启后生效", formatFieldList(fieldNames))
	}
	return fmt.Sprintf("服务 %s 配置已更新（%s），重启服务后生效", pc.ServiceName, formatFieldList(fieldNames))
}

// formatFieldList 格式化字段列表
func formatFieldList(fields []string) string {
	if len(fields) == 0 {
		return ""
	}
	result := fields[0]
	for i := 1; i < len(fields); i++ {
		result += ", " + fields[i]
	}
	return result
}

// readFileIfExists 读取文件内容，文件不存在或读取失败时返回 nil
// A-06-001 修复：用于 env.yaml 内容对比，避免误报
func readFileIfExists(path string) []byte {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return data
}

// PreserveOldConfigOnError 在配置加载失败时保留旧配置
// N-04-I2 修复：若某服务在旧结果中存在但在新结果中缺失，且新结果有该服务配置加载错误，
// 则复用旧配置，避免服务从注册表消失（规格 §2.4: 配置错误时旧配置仍然生效，不中断服务）
// 返回被保留的服务名列表，供调用方记录提示
func PreserveOldConfigOnError(oldResult, newResult *DiscoveryResult) []string {
	if oldResult == nil || newResult == nil {
		return nil
	}
	var preserved []string
	// 1. 服务配置损坏时回填旧 ServiceEntry（并保留新 ParseError 供前端展示）
	for name, oldSvc := range oldResult.Services {
		newSvc, exists := newResult.Services[name]
		if exists && newSvc.Config != nil {
			continue
		}
		// A-06-4: 配置加载失败（语法错误，错误路径为 ConfigPath）或仅删除 service.yaml（目录仍在，
		// 错误路径为 svcDir）时均按配置损坏处理：保留旧配置并填充 ParseError，触发 config_reload_failed。
		// 仅当整个服务目录被删除（无错误记录）时才允许卸载服务。
		svcDir := filepath.Dir(oldSvc.ConfigPath)
		errPath := ""
		if hasDiscoveryError(newResult.Errors, oldSvc.ConfigPath) {
			errPath = oldSvc.ConfigPath
		} else if oldSvc.ConfigPath != "" && hasDiscoveryError(newResult.Errors, svcDir) {
			errPath = svcDir
		}
		if errPath != "" {
			cp := *oldSvc
			if exists && newSvc.ParseError != "" {
				cp.ParseError = newSvc.ParseError
			} else {
				cp.ParseError = findDiscoveryError(newResult.Errors, errPath)
			}
			newResult.Services[name] = &cp
			preserved = append(preserved, name)
		}
	}
	// 2. INV-6-1 / A-06-04：全局扩展 meta.yaml 损坏或仅删 meta.yaml/meta.yml（目录仍在）时回填旧 Meta（保留 ParseError 以便前端告警）
	for name, oldExt := range oldResult.GlobalExts {
		if oldExt == nil || oldExt.Meta == nil {
			continue
		}
		newExt, exists := newResult.GlobalExts[name]
		if exists && newExt != nil && newExt.Meta != nil {
			continue
		}
		if exists && newExt != nil && newExt.ParseError != "" {
			newExt.Meta = oldExt.Meta
			// A-06-1 修复：将保留的扩展纳入返回值，触发日志与 config_reload_failed 事件
			preserved = append(preserved, "extension:"+name)
			continue
		}
		if !exists && oldExt.ConfigPath != "" {
			extDir := filepath.Dir(oldExt.ConfigPath)
			if hasDiscoveryError(newResult.Errors, extDir) {
				cp := *oldExt
				cp.ParseError = findDiscoveryError(newResult.Errors, extDir)
				if newResult.GlobalExts == nil {
					newResult.GlobalExts = make(map[string]*ExtensionEntry)
				}
				newResult.GlobalExts[name] = &cp
				preserved = append(preserved, "extension:"+name)
			}
		}
	}
	// 3. INV-6-1 / A-06-04：服务级扩展 meta.yaml 损坏或仅删 meta.yaml/meta.yml（目录仍在）时回填旧 Meta
	for svcName, oldSvc := range oldResult.Services {
		newSvc, ok := newResult.Services[svcName]
		if !ok || newSvc == nil || oldSvc == nil {
			continue
		}
		for extName, oldExt := range oldSvc.Extensions {
			if oldExt == nil || oldExt.Meta == nil {
				continue
			}
			newExt, exists := newSvc.Extensions[extName]
			if exists && newExt != nil && newExt.Meta != nil {
				continue
			}
			if exists && newExt != nil && newExt.ParseError != "" {
				newExt.Meta = oldExt.Meta
				preserved = append(preserved, "extension:"+svcName+"/"+extName)
				continue
			}
			if !exists && oldExt.ConfigPath != "" {
				extDir := filepath.Dir(oldExt.ConfigPath)
				if hasDiscoveryError(newResult.Errors, extDir) {
					cp := *oldExt
					cp.ParseError = findDiscoveryError(newResult.Errors, extDir)
					if newSvc.Extensions == nil {
						newSvc.Extensions = make(map[string]*ExtensionEntry)
					}
					newSvc.Extensions[extName] = &cp
					preserved = append(preserved, "extension:"+svcName+"/"+extName)
				}
			}
		}
	}
	// 4. INV-6-2 修复：虚拟系统 system.yaml 损坏时回填旧 SystemConfig（保留 ParseError）
	oldSystems := oldResult.SystemsSnapshot()
	newSystems := newResult.SystemsSnapshot()
	for name, oldSys := range oldSystems {
		if oldSys == nil || oldSys.Config == nil {
			continue
		}
		if newSys, exists := newSystems[name]; exists && newSys.Config == nil && newSys.ParseError != "" {
			newSys.Config = oldSys.Config
			preserved = append(preserved, "system:"+name)
		}
	}
	return preserved
}

// findDiscoveryError 返回指定路径对应的首条错误消息
func findDiscoveryError(errs []DiscoveryError, path string) string {
	for _, e := range errs {
		if e.Path == path {
			return e.Message
		}
	}
	return ""
}

// hasDiscoveryError 检查错误列表中是否包含指定路径的错误
func hasDiscoveryError(errs []DiscoveryError, path string) bool {
	for _, e := range errs {
		if e.Path == path {
			return true
		}
	}
	return false
}
