package config

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/robfig/cron/v3"
)

// shellMetaChars 需要拦截的shell元字符（S-04: 扩展 entry 路径安全校验）
var shellMetaChars = map[rune]bool{
	';':  true,
	'|':  true,
	'&':  true,
	'$':  true,
	'`':  true,
	'(':  true,
	')':  true,
	'{':  true,
	'}':  true,
	'\n': true,
	'\r': true,
}

// extensionHardLimit 扩展执行时长硬上限（秒，原子变量保证并发安全）
// K-02-001: 默认为编译期常量 ExtensionHardLimitSeconds（REQ-2.2.8: 1800）
var extensionHardLimit atomic.Int64

func init() {
	extensionHardLimit.Store(int64(ExtensionHardLimitSeconds))
}

// SetExtensionHardLimit 从 config.yaml 注入 extension_hard_limit_seconds
// 允许校验时使用用户配置的硬上限而非编译期常量
func SetExtensionHardLimit(seconds int) {
	if seconds > 0 {
		extensionHardLimit.Store(int64(seconds))
	}
}

// GetExtensionHardLimit 返回当前生效的扩展执行时长硬上限（秒）。
func GetExtensionHardLimit() int {
	return getExtensionHardLimit()
}

func getExtensionHardLimit() int {
	v := int(extensionHardLimit.Load())
	if v <= 0 {
		return ExtensionHardLimitSeconds
	}
	return v
}

// validateEntryPath 校验扩展 entry 路径安全性。
// entry 支持绝对路径和相对路径；相对路径由执行器基于扩展所属层级的工作目录解析。
func validateEntryPath(entry string) error {
	if entry == "" {
		return fmt.Errorf("entry: must not be empty")
	}
	// 禁止独立的 .. 路径段，允许文件名中合法包含连续点字符。
	for _, part := range strings.Split(filepath.ToSlash(entry), "/") {
		if part == ".." {
			return fmt.Errorf("entry: must not contain '..' path segments: %s", entry)
		}
	}
	// 不含 shell 元字符
	for _, ch := range entry {
		if shellMetaChars[ch] {
			return fmt.Errorf("entry: contains invalid character '%c': %s", ch, entry)
		}
	}
	// K-02-2: 保持严格规范路径校验，同时提示规范写法（如 run.sh）
	cleaned := filepath.Clean(entry)
	if cleaned == "." {
		return fmt.Errorf("entry: must identify an executable file, got %q", entry)
	}
	if cleaned != entry {
		return fmt.Errorf("entry: contains redundant path components: %q (use %q)", entry, cleaned)
	}
	return nil
}

// ValidateExtension 校验扩展 meta.yaml 的合法性
// REQ-2.2.3: meta.yaml Schema 校验规则
func ValidateExtension(meta *ExtensionMeta) error {
	// 必填字段校验
	if meta.Name == "" {
		return fmt.Errorf("name: required")
	}
	// K-02-001: 校验扩展名格式，与服务名一致 ^[a-z][a-z0-9-]*$
	if !serviceNameRegex.MatchString(meta.Name) {
		return fmt.Errorf("name: invalid value %q, must match ^[a-z][a-z0-9-]*$", meta.Name)
	}
	if len(meta.Name) > 64 {
		return fmt.Errorf("name: length %d exceeds max 64 characters", len(meta.Name))
	}
	if meta.Version == "" {
		return fmt.Errorf("version: required")
	}
	if !versionRegex.MatchString(meta.Version) {
		return fmt.Errorf("version: invalid value %q, must match ^[0-9]+\\.[0-9]+\\.[0-9]+$", meta.Version)
	}
	if meta.Entry == "" {
		return fmt.Errorf("entry: required")
	}
	// S-04: 校验 entry 路径安全性（防止任意二进制执行）
	if err := validateEntryPath(meta.Entry); err != nil {
		return err
	}

	if meta.Runtime != "" {
		if err := ValidateRuntimeAlias("runtime", meta.Runtime); err != nil {
			return err
		}
	}

	// timeout_seconds 范围校验
	// REQ-2.2.8: 硬上限 1800 秒（可通过 config.yaml extension_hard_limit_seconds 配置）
	if meta.TimeoutSeconds <= 0 {
		return fmt.Errorf("timeout_seconds: must be positive, got %d", meta.TimeoutSeconds)
	}
	// K-02-001 / K-02-1: 使用可配置的 extensionHardLimit 而非编译期常量；
	// 省略 timeout_seconds 时（TimeoutOmitted==true），运行期会按全局默认/硬上限钳制，不应被硬编码默认 600 阻断加载。
	hardLimit := getExtensionHardLimit()
	if !meta.TimeoutOmitted && meta.TimeoutSeconds > hardLimit {
		return fmt.Errorf("timeout_seconds: must be <= %d, got %d", hardLimit, meta.TimeoutSeconds)
	}

	// concurrency 格式校验
	// REQ-2.2.7: replace | serialize | parallel | debounce:Ns
	if err := validateConcurrency(meta.Concurrency); err != nil {
		return err
	}

	// ui.button_style 枚举校验
	// REQ-2.2.3: default | primary | danger
	if err := validateButtonStyle("ui.button_style", meta.UI.ButtonStyle); err != nil {
		return err
	}

	// actions 校验
	actionIDs := make(map[string]bool)
	// §三.3：同一扩展内（action 集合展平后）同一操作 ID 只能出现一次，重复是配置错误。
	extOpIDs := make(map[string]bool)
	for i, a := range meta.Actions {
		if a.ID == "" {
			return fmt.Errorf("actions[%d].id: required", i)
		}
		for _, r := range a.ID {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
				return fmt.Errorf("actions[%d].id: invalid value %q, must match ^[a-zA-Z0-9_-]+$", i, a.ID)
			}
		}
		if a.Label == "" {
			return fmt.Errorf("actions[%d].label: required", i)
		}
		if actionIDs[a.ID] {
			return fmt.Errorf("actions[%d].id: duplicate id %q", i, a.ID)
		}
		actionIDs[a.ID] = true

		// action 级别 button_style 校验
		if err := validateButtonStyle(fmt.Sprintf("actions[%d].button_style", i), a.ButtonStyle); err != nil {
			return err
		}

		// operation id 校验（§三.3）：^[a-z][a-z0-9-]*$；同一扩展内不可重复。
		for _, op := range a.Operations {
			if !serviceNameRegex.MatchString(op) {
				return fmt.Errorf("actions[%d].operations: invalid operation id %q, must match ^[a-z][a-z0-9-]*$", i, op)
			}
			if extOpIDs[op] {
				return fmt.Errorf("actions[%d].operations: duplicate operation id %q in extension", i, op)
			}
			extOpIDs[op] = true
		}
	}

	// triggers 校验
	if err := validateTriggers(&meta.Triggers, actionIDs); err != nil {
		return err
	}

	// 虚拟系统与挂载校验
	if meta.System != "" {
		if !serviceNameRegex.MatchString(meta.System) {
			return fmt.Errorf("system: invalid value %q, must match ^[a-z][a-z0-9-]*$", meta.System)
		}
		if len(meta.System) > 64 {
			return fmt.Errorf("system: length %d exceeds max 64 characters", len(meta.System))
		}
		if meta.Runtime != "" {
			return fmt.Errorf("system and runtime are mutually exclusive: outer runtime %q is not visible inside virtual system %q", meta.Runtime, meta.System)
		}
	}
	if len(meta.Mounts) > 0 {
		if _, err := ValidateMountList("mounts", meta.Mounts); err != nil {
			return err
		}
	}
	if meta.InheritServiceEnv != nil && *meta.InheritServiceEnv && (meta.System != "" || len(meta.Mounts) > 0) {
		return fmt.Errorf("inherit_service_env: true cannot be combined with explicit system or mounts (set inherit_service_env: false to override)")
	}

	// 身份字段互斥校验：run_as（User 模式）与 run_as_uid（UID 模式）不能同时指定
	// §2.2.13: User 模式通过用户名查找，UID 模式直接用数字，同时指定会产生歧义
	if meta.RunAs != "" && !isValidUserOrGroupName(meta.RunAs) {
		return fmt.Errorf("run_as: invalid characters in %q", meta.RunAs)
	}
	if meta.RunAs != "" && meta.RunAsUID != 0 {
		return fmt.Errorf("run_as and run_as_uid are mutually exclusive: specify either run_as (by name) or run_as_uid (by number), not both")
	}

	// UID 模式数值校验：run_as_uid > 0（0=未设置），run_as_gid >= 0（0=等于 uid），groups 元素 > 0
	// K-01-1 / A-13-1 修复：拦截上界溢出与缺少 run_as_uid 的孤立 run_as_gid/run_as_groups。
	const maxUIDGID = 0xfffffffe
	if meta.RunAsUID < 0 {
		return fmt.Errorf("run_as_uid: must be positive, got %d", meta.RunAsUID)
	}
	if meta.RunAsUID > maxUIDGID {
		return fmt.Errorf("run_as_uid: must be <= %d, got %d", maxUIDGID, meta.RunAsUID)
	}
	if meta.RunAsGID < 0 {
		return fmt.Errorf("run_as_gid: must be non-negative, got %d (0 means = run_as_uid)", meta.RunAsGID)
	}
	if meta.RunAsGID > maxUIDGID {
		return fmt.Errorf("run_as_gid: must be <= %d, got %d", maxUIDGID, meta.RunAsGID)
	}
	for i, g := range meta.RunAsGroups {
		if g <= 0 {
			return fmt.Errorf("run_as_groups[%d]: must be positive, got %d", i, g)
		}
		if g > maxUIDGID {
			return fmt.Errorf("run_as_groups[%d]: must be <= %d, got %d", i, maxUIDGID, g)
		}
	}
	if (meta.RunAsGID > 0 || len(meta.RunAsGroups) > 0) && meta.RunAsUID == 0 {
		return fmt.Errorf("run_as_gid/run_as_groups require run_as_uid to be specified")
	}

	return nil
}

// ValidateExtensionForScope 根据扩展所属层级（全局 / 服务私有）补充校验。
// - 全局扩展禁止显式设置 inherit_service_env: true
// - 服务私有扩展若配置了独立 system 或 mounts，必须显式设置 inherit_service_env: false
func ValidateExtensionForScope(meta *ExtensionMeta, isServiceLevel bool) error {
	if meta == nil {
		return nil
	}
	if !isServiceLevel {
		if meta.InheritServiceEnv != nil && *meta.InheritServiceEnv {
			return fmt.Errorf("inherit_service_env: true is only valid for service-level extensions")
		}
		return nil
	}
	if (meta.System != "" || len(meta.Mounts) > 0) && (meta.InheritServiceEnv == nil || *meta.InheritServiceEnv) {
		return fmt.Errorf("service-level extension with explicit system or mounts must set inherit_service_env: false")
	}
	return nil
}

// validateConcurrency 校验 concurrency 字段格式
// REQ-2.2.7: replace | serialize | parallel | debounce:Ns
func validateConcurrency(val string) error {
	switch val {
	case "replace", "serialize", "parallel":
		return nil
	}
	// 检查 debounce:Ns 格式
	if strings.HasPrefix(val, "debounce:") {
		suffix := strings.TrimPrefix(val, "debounce:")
		if suffix == "" {
			return fmt.Errorf("concurrency: invalid debounce format %q, expected debounce:Ns", val)
		}
		// 去掉末尾的 's' 后解析数字
		if !strings.HasSuffix(suffix, "s") {
			return fmt.Errorf("concurrency: invalid debounce format %q, expected debounce:Ns", val)
		}
		numStr := strings.TrimSuffix(suffix, "s")
		n, err := strconv.Atoi(numStr)
		if err != nil || n <= 0 {
			return fmt.Errorf("concurrency: invalid debounce format %q, N must be a positive integer", val)
		}
		// A-04-002 修复：REQ-2.2.7 规定 debounce:Ns 的 N 上限为 3600s
		if n > 3600 {
			return fmt.Errorf("concurrency: invalid debounce format %q, N must be <= 3600", val)
		}
		return nil
	}
	return fmt.Errorf("concurrency: invalid value %q, must be one of: replace, serialize, parallel, debounce:Ns", val)
}

// validateButtonStyle 校验 button_style 枚举值
// REQ-2.2.3: default | primary | danger
func validateButtonStyle(field, val string) error {
	switch val {
	case "default", "primary", "danger", "": // 空字符串在默认值设置前允许
		return nil
	}
	return fmt.Errorf("%s: invalid value %q, must be one of: default, primary, danger", field, val)
}

// validateTriggers 校验触发器定义
func validateTriggers(triggers *Triggers, actionIDs map[string]bool) error {
	// on_schedule 校验
	for i, s := range triggers.OnSchedule {
		if s.Cron == "" {
			return fmt.Errorf("triggers.on_schedule[%d].cron: required", i)
		}
		// K-02-001 修复：配置阶段校验 cron 表达式格式，避免延迟到运行时才发现
		if err := validateCronExpression(s.Cron); err != nil {
			return fmt.Errorf("triggers.on_schedule[%d].cron: %w", i, err)
		}
		if err := validateActionRef(fmt.Sprintf("triggers.on_schedule[%d].action", i), s.Action, actionIDs); err != nil {
			return err
		}
		if s.RetryOnFailure != nil {
			if s.RetryOnFailure.MaxRetries < 0 {
				return fmt.Errorf("triggers.on_schedule[%d].retry_on_failure.max_retries: must be non-negative, got %d", i, s.RetryOnFailure.MaxRetries)
			}
			if s.RetryOnFailure.IntervalMinutes < 1 {
				return fmt.Errorf("triggers.on_schedule[%d].retry_on_failure.interval_minutes: must be >= 1, got %d", i, s.RetryOnFailure.IntervalMinutes)
			}
		}
	}

	// service_lifecycle 校验
	// REQ-D-004, 2.2.3: pre_start | post_ready | on_failure | pre_stop
	validServiceEvents := map[string]bool{
		"pre_start": true, "post_ready": true, "on_failure": true, "pre_stop": true,
	}
	for i, s := range triggers.ServiceLifecycle {
		if !validServiceEvents[s.Event] {
			return fmt.Errorf("triggers.service_lifecycle[%d].event: invalid value %q, must be one of: pre_start, post_ready, on_failure, pre_stop", i, s.Event)
		}
		if err := validateActionRef(fmt.Sprintf("triggers.service_lifecycle[%d].action", i), s.Action, actionIDs); err != nil {
			return err
		}
	}

	// supd_lifecycle 校验
	// REQ-D-004, 2.2.3: pre_start | post_ready | pre_shutdown
	validSupdEvents := map[string]bool{
		"pre_start": true, "post_ready": true, "pre_shutdown": true,
	}
	for i, s := range triggers.SupdLifecycle {
		if !validSupdEvents[s.Event] {
			return fmt.Errorf("triggers.supd_lifecycle[%d].event: invalid value %q, must be one of: pre_start, post_ready, pre_shutdown", i, s.Event)
		}
		if err := validateActionRef(fmt.Sprintf("triggers.supd_lifecycle[%d].action", i), s.Action, actionIDs); err != nil {
			return err
		}
	}

	return nil
}

// validateActionRef 校验触发器中的 action 引用是否指向已定义的 actions
func validateActionRef(field, actionID string, actionIDs map[string]bool) error {
	if actionID == "" {
		return fmt.Errorf("%s: required", field)
	}
	if !actionIDs[actionID] {
		return fmt.Errorf("%s: references undefined action %q", field, actionID)
	}
	return nil
}

// validateCronExpression 校验 cron 表达式格式
// K-02-001 / A-05-3 修复：严格校验标准 5 段 cron（分 时 日 月 周），
// 拒绝 TZ=/CRON_TZ= 时区前缀（守住统一 Asia/Shanghai 约束）及 @every/@daily 等非标准描述符。
func validateCronExpression(expr string) error {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return fmt.Errorf("cron expression must not be empty")
	}
	if strings.HasPrefix(trimmed, "@") {
		return fmt.Errorf("invalid cron expression %q: descriptors (@daily/@every etc.) are not allowed; use standard 5-field cron", expr)
	}
	upper := strings.ToUpper(trimmed)
	if strings.HasPrefix(upper, "TZ=") || strings.HasPrefix(upper, "CRON_TZ=") {
		return fmt.Errorf("invalid cron expression %q: TZ=/CRON_TZ= prefix is not allowed", expr)
	}
	if len(strings.Fields(trimmed)) != 5 {
		return fmt.Errorf("invalid cron expression %q: expected exactly 5 fields (minute hour dom month dow)", expr)
	}
	if _, err := cron.ParseStandard(trimmed); err != nil {
		return fmt.Errorf("invalid cron expression %q: %w", expr, err)
	}
	return nil
}
