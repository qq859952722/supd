package watch

import (
	"path/filepath"
	"strings"

	"github.com/supdorg/supd/internal/config"
)

// REQ-F-027, 2.4.3: 配置热重载分类

// ChangeCategory 变更分类
// REQ-F-027: 按需求规格说明书2.4.3节的分类表定义
type ChangeCategory string

const (
	// CategoryImmediate 立即生效
	CategoryImmediate ChangeCategory = "immediate"
	// CategoryNeedRestart 需重启服务
	CategoryNeedRestart ChangeCategory = "need_restart"
	// CategoryNextStart 下次启动生效
	CategoryNextStart ChangeCategory = "next_start"
	// CategoryNextRun 下次运行生效
	CategoryNextRun ChangeCategory = "next_run"
	// CategoryNeedSupdRestart 需重启supd
	CategoryNeedSupdRestart ChangeCategory = "need_supd_restart"
	// CategoryNoImpact 无影响（已运行服务不受影响）
	CategoryNoImpact ChangeCategory = "no_impact"
)

// ClassifiedChange 分类后的变更项
// REQ-F-027: 每个变更字段都有对应的分类和说明
type ClassifiedChange struct {
	File     string         // 变更的文件路径
	Category ChangeCategory // 分类
	Fields   []string       // 具体变更的字段列表
	Detail   string         // 分类说明（如"重启服务后生效"）
}

// ClassifyChange 根据文件类型和配置差异对变更进行分类
// REQ-F-027: 按需求规格说明书2.4.3节完整分类表
// filePath: 变更文件的路径
// oldConfig: 变更前的配置（类型取决于文件类型）
// newConfig: 变更后的配置（类型取决于文件类型）
func ClassifyChange(filePath string, oldConfig, newConfig interface{}) []ClassifiedChange {
	fileType := detectFileType(filePath)
	switch fileType {
	case "service":
		old, ok1 := oldConfig.(*config.ServiceConfig)
		new_, ok2 := newConfig.(*config.ServiceConfig)
		if ok1 && ok2 {
			return classifyServiceChange(filePath, old, new_)
		}
	case "extension":
		old, ok1 := oldConfig.(*config.ExtensionMeta)
		new_, ok2 := newConfig.(*config.ExtensionMeta)
		if ok1 && ok2 {
			return classifyExtensionChange(filePath, old, new_)
		}
	case "config":
		old, ok1 := oldConfig.(*config.Config)
		new_, ok2 := newConfig.(*config.Config)
		if ok1 && ok2 {
			return classifyConfigChange(filePath, old, new_)
		}
	case "system":
		old, ok1 := oldConfig.(*config.SystemConfig)
		new_, ok2 := newConfig.(*config.SystemConfig)
		if ok1 && ok2 {
			return classifySystemChange(filePath, old, new_)
		}
	case "service_env":
		// REQ-F-027: env.yaml（服务）→ 需重启服务
		return []ClassifiedChange{{
			File:     filePath,
			Category: CategoryNeedRestart,
			Fields:   []string{"env"},
			Detail:   "重启服务后生效",
		}}
	case "extension_env":
		// REQ-F-027: env.yaml（扩展）→ 下次运行生效
		return []ClassifiedChange{{
			File:     filePath,
			Category: CategoryNextRun,
			Fields:   []string{"env"},
			Detail:   "下次运行生效",
		}}
	case "global_env":
		// REQ-F-027: env/*.yaml（全局）→ 不影响已运行服务；新启动的服务用新 env
		return []ClassifiedChange{{
			File:     filePath,
			Category: CategoryNoImpact,
			Fields:   []string{"env"},
			Detail:   "不影响已运行服务，新启动的服务使用新环境变量",
		}}
	}
	return nil
}

// detectFileType 根据文件路径判断配置文件类型
// REQ-F-027: service.yaml / meta.yaml / env.yaml / config.yaml 各有不同的分类规则
func detectFileType(filePath string) string {
	base := filepath.Base(filePath)
	dir := filepath.Dir(filePath)

	if config.IsExtensionMetaFileName(base) {
		return "extension"
	}

	switch base {
	case "service.yaml":
		return "service"
	case "config.yaml":
		return "config"
	case "system.yaml":
		return "system"
	case "env.yaml":
		// 区分服务级env、扩展级env、全局env
		// 路径结构：
		//   全局: /etc/supd/env/*.yaml (不在services/或extensions/下)
		//   服务: /etc/supd/services/<name>/env.yaml
		//   扩展: /etc/supd/extensions/<name>/env.yaml 或 /etc/supd/services/<name>/extensions/<name>/env.yaml
		// A-06-001: 使用路径分隔符感知匹配，避免 "myservices" 误匹配 "services"
		if pathContainsComponent(dir, "services") && pathContainsComponent(dir, "extensions") {
			return "extension_env"
		}
		if pathContainsComponent(dir, "services") {
			return "service_env"
		}
		if pathContainsComponent(dir, "extensions") {
			return "extension_env"
		}
		// WP4-EX-3 / A-06-01：自定义 extension_dirs 下的 env.yaml（同级存在 meta.yaml 或 meta.yml 即归属扩展，
		// 即使扩展目录名恰为 env 也不误判；全局 env/ 目录不含 meta 文件仍自然回落 global_env）
		if _, ok := config.ResolveExtensionMetaPath(dir); ok {
			return "extension_env"
		}
		return "global_env"
	}

	// 全局 env 目录下的 .yaml 文件
	if strings.Contains(dir, string(filepath.Separator)+"env"+string(filepath.Separator)) ||
		strings.HasSuffix(dir, string(filepath.Separator)+"env") {
		if strings.HasSuffix(base, ".yaml") {
			return "global_env"
		}
	}

	return ""
}

// pathContainsComponent 检查路径中是否包含指定的路径分量（路径分隔符感知）
// A-06-001: 替代 strings.Contains 误匹配（如 "myservices" 匹配 "services"）
// 仅当 name 作为独立的路径分量出现时返回 true
func pathContainsComponent(dir, name string) bool {
	sep := string(filepath.Separator)
	if dir == name {
		return true
	}
	if strings.HasPrefix(dir, name+sep) {
		return true
	}
	return strings.Contains(dir, sep+name+sep) || strings.HasSuffix(dir, sep+name)
}

// classifyServiceChange 对比 ServiceConfig 各字段变更，按分类表归类
// REQ-F-027: 需求规格说明书2.4.3节 service.yaml 分类表
func classifyServiceChange(filePath string, old, new_ *config.ServiceConfig) []ClassifiedChange {
	if old == nil && new_ == nil {
		return nil
	}
	if old == nil || new_ == nil {
		// WP4-EX-4：单侧 nil 表示 service.yaml 解析状态发生转换（启动损坏→修复好，或好→坏）
		return []ClassifiedChange{{
			File:     filePath,
			Category: CategoryImmediate,
			Fields:   []string{"service"},
			Detail:   "service.yaml 解析状态变更",
		}}
	}
	var changes []ClassifiedChange

	// command/user/group/workdir → NeedRestart
	needRestartFields := []string{}
	if !sliceEqual(old.Command, new_.Command) {
		needRestartFields = append(needRestartFields, "command")
	}
	if old.User != new_.User {
		needRestartFields = append(needRestartFields, "user")
	}
	if old.Group != new_.Group {
		needRestartFields = append(needRestartFields, "group")
	}
	if old.UID != new_.UID {
		needRestartFields = append(needRestartFields, "uid")
	}
	if old.GID != new_.GID {
		needRestartFields = append(needRestartFields, "gid")
	}
	if !intSliceEqual(old.Groups, new_.Groups) {
		needRestartFields = append(needRestartFields, "groups")
	}
	if old.Runtime != new_.Runtime {
		needRestartFields = append(needRestartFields, "runtime")
	}
	if old.Workdir != new_.Workdir {
		needRestartFields = append(needRestartFields, "workdir")
	}
	if old.System != new_.System {
		needRestartFields = append(needRestartFields, "system")
	}
	if old.ReadOnlyHostSystem != new_.ReadOnlyHostSystem {
		needRestartFields = append(needRestartFields, "readonly_host_system")
	}
	if !sliceEqual(old.Mounts, new_.Mounts) {
		needRestartFields = append(needRestartFields, "mounts")
	}
	if len(needRestartFields) > 0 {
		changes = append(changes, ClassifiedChange{
			File:     filePath,
			Category: CategoryNeedRestart,
			Fields:   needRestartFields,
			Detail:   "重启服务后生效",
		})
	}

	// depends_on/readiness → NextStart
	nextStartFields := []string{}
	if !sliceEqual(old.DependsOn, new_.DependsOn) {
		nextStartFields = append(nextStartFields, "depends_on")
	}
	if !readinessEqual(old.Readiness, new_.Readiness) {
		nextStartFields = append(nextStartFields, "readiness")
	}
	if len(nextStartFields) > 0 {
		changes = append(changes, ClassifiedChange{
			File:     filePath,
			Category: CategoryNextStart,
			Fields:   nextStartFields,
			Detail:   "下次启动生效",
		})
	}

	// restart/logging/tags/stop/signals/package → Immediate
	immediateFields := []string{}
	if !restartEqual(old.Restart, new_.Restart) {
		immediateFields = append(immediateFields, "restart")
	}
	if !loggingEqual(old.Logging, new_.Logging) {
		immediateFields = append(immediateFields, "logging")
	}
	if old.MaxDirSizeMB != new_.MaxDirSizeMB {
		immediateFields = append(immediateFields, "max_dir_size_mb")
	}
	if old.OnDiskExceeded != new_.OnDiskExceeded {
		immediateFields = append(immediateFields, "on_disk_exceeded")
	}
	if old.OrphanPolicy != new_.OrphanPolicy {
		immediateFields = append(immediateFields, "orphan_policy")
	}
	if !sliceEqual(old.Tags, new_.Tags) {
		immediateFields = append(immediateFields, "tags")
	}
	if !stopEqual(old.Stop, new_.Stop) {
		immediateFields = append(immediateFields, "stop")
	}
	if !signalsEqual(old.Signals, new_.Signals) {
		immediateFields = append(immediateFields, "signals")
	}
	if !packageEqual(old.Package, new_.Package) {
		immediateFields = append(immediateFields, "package")
	}
	// A-06-2 修复：补齐元数据字段变更可见性
	if old.Version != new_.Version {
		immediateFields = append(immediateFields, "version")
	}
	if old.Description != new_.Description {
		immediateFields = append(immediateFields, "description")
	}
	if old.Icon != new_.Icon {
		immediateFields = append(immediateFields, "icon")
	}
	if !boolPtrEqual(old.Autostart, new_.Autostart) {
		immediateFields = append(immediateFields, "autostart")
	}
	if len(immediateFields) > 0 {
		changes = append(changes, ClassifiedChange{
			File:     filePath,
			Category: CategoryImmediate,
			Fields:   immediateFields,
			Detail:   "立即生效",
		})
	}

	return changes
}

// classifyExtensionChange 对比 ExtensionMeta 各字段变更，按分类表归类
// REQ-F-027: 需求规格说明书2.4.3节 meta.yaml 分类表
// R-06 修复回归：old/new_ 任一为 nil（meta.yaml 解析失败/恢复）时，归类为 Immediate 变更，
// 由调用方按"扩展恢复/损坏"路径处理，避免对 nil Meta 解引用导致 panic。
func classifyExtensionChange(filePath string, old, new_ *config.ExtensionMeta) []ClassifiedChange {
	if old == nil && new_ == nil {
		return nil
	}
	if old == nil || new_ == nil {
		// 一侧为 nil 表示 meta.yaml 解析状态发生转换（坏→好 或 好→坏），
		// 此处无法按字段对比归类，统一作为 Immediate（立即生效）变更。
		return []ClassifiedChange{{
			File:     filePath,
			Category: CategoryImmediate,
			Fields:   []string{"meta"},
			Detail:   "meta.yaml 解析状态变更",
		}}
	}

	var changes []ClassifiedChange

	// triggers/actions/concurrency → Immediate
	immediateFields := []string{}
	if !triggersEqual(old.Triggers, new_.Triggers) {
		immediateFields = append(immediateFields, "triggers")
	}
	if !actionsEqual(old.Actions, new_.Actions) {
		immediateFields = append(immediateFields, "actions")
	}
	if old.Concurrency != new_.Concurrency {
		immediateFields = append(immediateFields, "concurrency")
	}
	if !boolPtrEqual(old.Enabled, new_.Enabled) {
		immediateFields = append(immediateFields, "enabled")
	}
	// A-06-2 修复：补齐扩展元数据变更可见性
	if old.Version != new_.Version {
		immediateFields = append(immediateFields, "version")
	}
	if old.Description != new_.Description {
		immediateFields = append(immediateFields, "description")
	}
	// A-06-1：补齐扩展 ui.* 变更可见性（按有效默认值比较）
	if !extensionUIEqual(old.UI, new_.UI) {
		immediateFields = append(immediateFields, "ui")
	}
	if len(immediateFields) > 0 {
		changes = append(changes, ClassifiedChange{
			File:     filePath,
			Category: CategoryImmediate,
			Fields:   immediateFields,
			Detail:   "立即生效",
		})
	}

	// timeout/run_as/entry/runtime/run_as_uid/run_as_gid/run_as_groups → NextRun
	nextRunFields := []string{}
	if old.TimeoutSeconds != new_.TimeoutSeconds {
		nextRunFields = append(nextRunFields, "timeout")
	}
	if old.Entry != new_.Entry {
		nextRunFields = append(nextRunFields, "entry")
	}
	if old.Runtime != new_.Runtime {
		nextRunFields = append(nextRunFields, "runtime")
	}
	if old.RunAs != new_.RunAs {
		nextRunFields = append(nextRunFields, "run_as")
	}
	if old.RunAsUID != new_.RunAsUID {
		nextRunFields = append(nextRunFields, "run_as_uid")
	}
	if old.RunAsGID != new_.RunAsGID {
		nextRunFields = append(nextRunFields, "run_as_gid")
	}
	if !intSliceEqual(old.RunAsGroups, new_.RunAsGroups) {
		nextRunFields = append(nextRunFields, "run_as_groups")
	}
	if old.System != new_.System {
		nextRunFields = append(nextRunFields, "system")
	}
	if !sliceEqual(old.Mounts, new_.Mounts) {
		nextRunFields = append(nextRunFields, "mounts")
	}
	if old.EffectiveInheritServiceEnv() != new_.EffectiveInheritServiceEnv() {
		nextRunFields = append(nextRunFields, "inherit_service_env")
	}
	if len(nextRunFields) > 0 {
		changes = append(changes, ClassifiedChange{
			File:     filePath,
			Category: CategoryNextRun,
			Fields:   nextRunFields,
			Detail:   "下次运行生效",
		})
	}

	return changes
}

// classifyConfigChange 对比 Config 各字段变更，按分类表归类
// REQ-F-027: 需求规格说明书2.4.3节 config.yaml 分类表
func classifyConfigChange(filePath string, old, new_ *config.Config) []ClassifiedChange {
	if old == nil || new_ == nil {
		return nil
	}
	var changes []ClassifiedChange

	// http_listen/extension_dirs → NeedSupdRestart
	// A-06-002 修复：auth_mode/auth_token/local_networks 已由 DynamicAuthMiddleware 动态立即生效，移入 immediateFields
	needSupdRestartFields := []string{}
	if old.Settings.HTTPListen != new_.Settings.HTTPListen {
		needSupdRestartFields = append(needSupdRestartFields, "settings.http_listen")
	}
	// extension_dirs 的扫描结果可立即刷新，但 fsnotify 根集合仅在启动时建立。
	if !sliceEqual(old.ExtensionDirs, new_.ExtensionDirs) {
		needSupdRestartFields = append(needSupdRestartFields, "extension_dirs")
	}
	if len(needSupdRestartFields) > 0 {
		changes = append(changes, ClassifiedChange{
			File:     filePath,
			Category: CategoryNeedSupdRestart,
			Fields:   needSupdRestartFields,
			Detail:   "重启 supd 后生效",
		})
	}

	// auth_*/local_networks/log_*/shutdown_grace_seconds/extension_*/max_upload_size_mb/run_history_retention_seconds/file_history_versions → Immediate
	immediateFields := []string{}
	if old.Settings.AuthMode != new_.Settings.AuthMode {
		immediateFields = append(immediateFields, "settings.auth_mode")
	}
	if old.Settings.AuthToken != new_.Settings.AuthToken {
		immediateFields = append(immediateFields, "settings.auth_token")
	}
	if !sliceEqual(old.Settings.LocalNetworks, new_.Settings.LocalNetworks) {
		immediateFields = append(immediateFields, "settings.local_networks")
	}
	if old.Settings.LogMaxSizeMB != new_.Settings.LogMaxSizeMB {
		immediateFields = append(immediateFields, "settings.log_max_size_mb")
	}
	if old.Settings.LogMaxFiles != new_.Settings.LogMaxFiles {
		immediateFields = append(immediateFields, "settings.log_max_files")
	}
	if old.Settings.LogLevel != new_.Settings.LogLevel {
		immediateFields = append(immediateFields, "settings.log_level")
	}
	if old.Settings.ShutdownGraceSeconds != new_.Settings.ShutdownGraceSeconds {
		immediateFields = append(immediateFields, "settings.shutdown_grace_seconds")
	}
	if old.Settings.ExtensionDefaultTimeoutSeconds != new_.Settings.ExtensionDefaultTimeoutSeconds {
		immediateFields = append(immediateFields, "settings.extension_default_timeout_seconds")
	}
	if old.Settings.ExtensionHardLimitSeconds != new_.Settings.ExtensionHardLimitSeconds {
		immediateFields = append(immediateFields, "settings.extension_hard_limit_seconds")
	}
	if old.Settings.MaxUploadSizeMB != new_.Settings.MaxUploadSizeMB {
		immediateFields = append(immediateFields, "settings.max_upload_size_mb")
	}
	if old.Settings.RunHistoryRetentionSeconds != new_.Settings.RunHistoryRetentionSeconds {
		immediateFields = append(immediateFields, "settings.run_history_retention_seconds")
	}
	if old.Settings.FileHistoryVersions != new_.Settings.FileHistoryVersions {
		immediateFields = append(immediateFields, "settings.file_history_versions")
	}
	if !orphanGuardEqual(old.Settings.OrphanGuard, new_.Settings.OrphanGuard) {
		immediateFields = append(immediateFields, "settings.orphan_guard")
	}
	if !storageGuardEqual(old.Settings.StorageGuard, new_.Settings.StorageGuard) {
		immediateFields = append(immediateFields, "settings.storage_guard")
	}
	if len(immediateFields) > 0 {
		changes = append(changes, ClassifiedChange{
			File:     filePath,
			Category: CategoryImmediate,
			Fields:   immediateFields,
			Detail:   "立即生效",
		})
	}

	// A-06-2：env_files / runtimes 变更不影响已运行服务，仅对新启动的服务/扩展生效
	nextStartFields := []string{}
	if !sliceEqual(old.EnvFiles, new_.EnvFiles) {
		nextStartFields = append(nextStartFields, "env_files")
	}
	if !stringMapEqual(old.Runtimes, new_.Runtimes) {
		nextStartFields = append(nextStartFields, "runtimes")
	}
	if len(nextStartFields) > 0 {
		changes = append(changes, ClassifiedChange{
			File:     filePath,
			Category: CategoryNoImpact,
			Fields:   nextStartFields,
			Detail:   "不影响已运行服务，新启动的服务/扩展生效",
		})
	}

	// defaults.restart → Immediate
	if !restartEqual(&old.Defaults.Restart, &new_.Defaults.Restart) {
		changes = append(changes, ClassifiedChange{
			File:     filePath,
			Category: CategoryImmediate,
			Fields:   []string{"defaults.restart"},
			Detail:   "立即生效",
		})
	}

	return changes
}

// classifySystemChange 对比 SystemConfig 各字段变更。
// readonly/inherit_host_net_files/env/mounts 变更归入 NeedRestart（需重启绑定该虚拟系统的服务生效）。
func classifySystemChange(filePath string, old, new_ *config.SystemConfig) []ClassifiedChange {
	if old == nil && new_ == nil {
		return nil
	}
	if old == nil || new_ == nil {
		return []ClassifiedChange{{
			File:     filePath,
			Category: CategoryNeedRestart,
			Fields:   []string{"system"},
			Detail:   "system.yaml 解析状态变更，重启绑定服务后生效",
		}}
	}

	var needRestartFields []string
	if old.ReadOnly != new_.ReadOnly {
		needRestartFields = append(needRestartFields, "readonly")
	}
	if old.EffectiveInheritHostNetFiles() != new_.EffectiveInheritHostNetFiles() {
		needRestartFields = append(needRestartFields, "inherit_host_net_files")
	}
	if old.EffectiveTmpfsSizeMB() != new_.EffectiveTmpfsSizeMB() {
		needRestartFields = append(needRestartFields, "tmpfs_size_mb")
	}
	if !stringMapEqual(old.Env, new_.Env) {
		needRestartFields = append(needRestartFields, "env")
	}
	if !sliceEqual(old.Mounts, new_.Mounts) {
		needRestartFields = append(needRestartFields, "mounts")
	}

	var changes []ClassifiedChange
	if len(needRestartFields) > 0 {
		changes = append(changes, ClassifiedChange{
			File:     filePath,
			Category: CategoryNeedRestart,
			Fields:   needRestartFields,
			Detail:   "重启绑定该虚拟系统的服务后生效",
		})
	}
	// A-06-4：description 仅展示用途，单独归 Immediate，绝不触发绑定服务「需重启」提示
	if old.Description != new_.Description {
		changes = append(changes, ClassifiedChange{
			File:     filePath,
			Category: CategoryImmediate,
			Fields:   []string{"description"},
			Detail:   "立即生效",
		})
	}
	return changes
}

func extensionUIEqual(a, b config.UIConfig) bool {
	showLogs := func(u config.UIConfig) bool {
		if u.ShowLogs == nil {
			return true
		}
		return *u.ShowLogs
	}
	btnStyle := func(u config.UIConfig) string {
		if u.ButtonStyle == "" {
			return "default"
		}
		return u.ButtonStyle
	}
	return showLogs(a) == showLogs(b) && btnStyle(a) == btnStyle(b) && a.Icon == b.Icon
}

func stringMapEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// --- 比较辅助函数 ---

func orphanGuardEqual(a, b config.OrphanGuardConfig) bool {
	return a.Mode == b.Mode &&
		a.ScanIntervalSeconds == b.ScanIntervalSeconds &&
		a.ConfirmSeconds == b.ConfirmSeconds &&
		a.EffectiveCleanupOnServiceStop() == b.EffectiveCleanupOnServiceStop() &&
		a.AutoAction == b.AutoAction &&
		a.GracePeriodSeconds == b.GracePeriodSeconds &&
		a.KillTimeoutSeconds == b.KillTimeoutSeconds &&
		a.EffectiveNotifyOnAction() == b.EffectiveNotifyOnAction() &&
		a.MaxMemoryMB == b.MaxMemoryMB &&
		a.MaxLifetimeMinutes == b.MaxLifetimeMinutes &&
		a.MaxOrphanCount == b.MaxOrphanCount &&
		sliceEqual(a.IgnoreCommands, b.IgnoreCommands)
}

func storageGuardEqual(a, b config.StorageGuardConfig) bool {
	return a.EffectiveEnabled() == b.EffectiveEnabled() &&
		a.DiskWarnPercent == b.DiskWarnPercent &&
		a.DiskCriticalPercent == b.DiskCriticalPercent &&
		a.WriteTriggerMB == b.WriteTriggerMB &&
		a.MinRescanMinutes == b.MinRescanMinutes &&
		a.DefaultServiceQuotaMB == b.DefaultServiceQuotaMB
}

// sliceEqual 比较两个字符串切片是否相等
func sliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// readinessEqual 比较两个 ReadinessConfig 是否相等
func readinessEqual(a, b *config.ReadinessConfig) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Type == b.Type &&
		a.Fd == b.Fd &&
		a.Port == b.Port &&
		a.URL == b.URL &&
		a.ExpectedStatus == b.ExpectedStatus &&
		sliceEqual(a.Check, b.Check) &&
		a.IntervalSeconds == b.IntervalSeconds &&
		a.TimeoutSeconds == b.TimeoutSeconds
}

func intPtrEqual(a, b *int) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

// restartEqual 比较两个 RestartConfig 是否相等
func restartEqual(a, b *config.RestartConfig) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Policy == b.Policy &&
		intPtrEqual(a.BackoffMs, b.BackoffMs) &&
		intPtrEqual(a.MaxBackoffMs, b.MaxBackoffMs) &&
		intPtrEqual(a.Multiplier, b.Multiplier) &&
		intPtrEqual(a.MaxRetries, b.MaxRetries) &&
		intPtrEqual(a.ResetAfterSeconds, b.ResetAfterSeconds)
}

// loggingEqual 比较两个 LoggingConfig 是否相等
func loggingEqual(a, b *config.LoggingConfig) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	aEnabled := a.Enabled != nil && *a.Enabled
	bEnabled := b.Enabled != nil && *b.Enabled
	if a.Enabled == nil {
		aEnabled = true
	}
	if b.Enabled == nil {
		bEnabled = true
	}
	return aEnabled == bEnabled &&
		a.MaxSizeMB == b.MaxSizeMB &&
		a.MaxFiles == b.MaxFiles
}

// stopEqual 比较两个 StopConfig 是否相等
func stopEqual(a, b *config.StopConfig) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.GraceSeconds == b.GraceSeconds &&
		a.TimeoutSeconds == b.TimeoutSeconds
}

// signalsEqual 比较两个 SignalsConfig 是否相等
func signalsEqual(a, b *config.SignalsConfig) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Reload == b.Reload &&
		a.RotateLogs == b.RotateLogs &&
		a.GracefulQuit == b.GracefulQuit
}

// packageEqual 比较两个 PackageConfig 是否相等
func packageEqual(a, b *config.PackageConfig) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return sliceEqual(a.Include, b.Include) &&
		sliceEqual(a.Exclude, b.Exclude) &&
		a.Default == b.Default
}

// triggersEqual 比较两个 Triggers 是否相等
func triggersEqual(a, b config.Triggers) bool {
	aOnDemand := a.OnDemand != nil && *a.OnDemand
	bOnDemand := b.OnDemand != nil && *b.OnDemand
	if a.OnDemand == nil {
		aOnDemand = false
	}
	if b.OnDemand == nil {
		bOnDemand = false
	}
	if aOnDemand != bOnDemand {
		return false
	}
	if !triggerSchedulesEqual(a.OnSchedule, b.OnSchedule) {
		return false
	}
	if !triggerServiceLifecyclesEqual(a.ServiceLifecycle, b.ServiceLifecycle) {
		return false
	}
	if !triggerSupdLifecyclesEqual(a.SupdLifecycle, b.SupdLifecycle) {
		return false
	}
	return true
}

// triggerSchedulesEqual 比较两个 TriggerSchedule 切片是否相等
func triggerSchedulesEqual(a, b []config.TriggerSchedule) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Cron != b[i].Cron || a[i].Action != b[i].Action {
			return false
		}
		// A-06-4 修复：补齐 RetryOnFailure 比较
		if !retryOnFailureEqual(a[i].RetryOnFailure, b[i].RetryOnFailure) {
			return false
		}
	}
	return true
}

func retryOnFailureEqual(a, b *config.RetryOnFailureConfig) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.MaxRetries == b.MaxRetries && a.IntervalMinutes == b.IntervalMinutes
}

// triggerServiceLifecyclesEqual 比较两个 TriggerServiceLifecycle 切片是否相等
func triggerServiceLifecyclesEqual(a, b []config.TriggerServiceLifecycle) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Event != b[i].Event || a[i].Action != b[i].Action {
			return false
		}
	}
	return true
}

// triggerSupdLifecyclesEqual 比较两个 TriggerSupdLifecycle 切片是否相等
func triggerSupdLifecyclesEqual(a, b []config.TriggerSupdLifecycle) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Event != b[i].Event || a[i].Action != b[i].Action {
			return false
		}
	}
	return true
}

func boolPtrEqual(a, b *bool) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func intSliceEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// actionsEqual 比较两个 Action 切片是否相等
func actionsEqual(a, b []config.Action) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID ||
			a[i].Label != b[i].Label ||
			a[i].ButtonStyle != b[i].ButtonStyle ||
			!sliceEqual(a[i].Operations, b[i].Operations) {
			return false
		}
	}
	return true
}
