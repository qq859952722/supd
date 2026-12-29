package config

import (
	"fmt"
	"log/slog"
	"net"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// runtimeAliasRe 温和兼容正则（K-02b / §9 #4）：允许字母数字开头，可含 . _ -，限长 64。
var runtimeAliasRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// warnedIgnoreCmdPatterns 对存量配置 ignore_commands 非法模式告警执行进程内去重，避免热重载反复刷屏。
var warnedIgnoreCmdPatterns sync.Map

// ValidateConfig 校验配置的合法性
// REQ-D-006, REQ-C-009 / J-02-1 修复：按配置域拆分为职责单一的校验函数，降低圈复杂度
func ValidateConfig(cfg *Config) error {
	s := &cfg.Settings
	if err := validateAuthSettings(s); err != nil {
		return err
	}
	if err := validateLogAndTimeoutSettings(s); err != nil {
		return err
	}
	if err := validateOrphanGuardSettings(&s.OrphanGuard); err != nil {
		return err
	}
	if err := validateStorageGuardSettings(&s.StorageGuard); err != nil {
		return err
	}
	if err := validateRestartDefaults(&cfg.Defaults.Restart); err != nil {
		return err
	}
	if err := validateRuntimesMap(cfg.Runtimes); err != nil {
		return err
	}
	if err := ValidatePathList("env_files", cfg.EnvFiles); err != nil {
		return err
	}
	if err := ValidatePathList("extension_dirs", cfg.ExtensionDirs); err != nil {
		return err
	}

	// K-04-3：ValidateConfig 保持纯校验无全局副作用；SetExtensionHardLimit 由真正采用配置的调用点显式执行
	return nil
}

// isValidUserOrGroupName 轻量 POSIX 用户名/组名字符校验（K-02-1）。
// 不调用 user.Lookup，以免破坏虚拟系统 rootfs 用户与离线校验场景。
func isValidUserOrGroupName(name string) bool {
	if name == "" {
		return true
	}
	for _, r := range name {
		if r <= 0x20 || r == 0x7f || r == ':' || r == '/' || r == '\\' {
			return false
		}
	}
	return true
}

func validateHTTPListen(addr string) error {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		return nil
	}
	host, portStr, err := net.SplitHostPort(trimmed)
	if err != nil {
		return fmt.Errorf("settings.http_listen: invalid address %q: %w", addr, err)
	}
	if strings.ContainsAny(host, " \t\r\n") {
		return fmt.Errorf("settings.http_listen: host must not contain whitespace: %q", addr)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("settings.http_listen: port must be integer 1..65535, got %q", portStr)
	}
	return nil
}

func validateAuthSettings(s *Settings) error {
	validAuthModes := map[string]bool{"none": true, "local_skip": true, "always_token": true}
	if !validAuthModes[s.AuthMode] {
		return fmt.Errorf("settings.auth_mode: invalid value %q, must be one of: none, local_skip, always_token", s.AuthMode)
	}
	if s.AuthMode != "none" && s.AuthToken == "" {
		return fmt.Errorf("settings.auth_token: required when auth_mode is not 'none'")
	}
	for i, n := range s.LocalNetworks {
		if _, _, err := net.ParseCIDR(strings.TrimSpace(n)); err != nil {
			return fmt.Errorf("settings.local_networks[%d]: invalid CIDR %q: %w", i, n, err)
		}
	}
	return nil
}

func validateLogAndTimeoutSettings(s *Settings) error {
	if err := validateHTTPListen(s.HTTPListen); err != nil {
		return err
	}
	validLogLevels := map[string]bool{"debug": true, "info": true, "warn": true, "error": true}
	if !validLogLevels[s.LogLevel] {
		return fmt.Errorf("settings.log_level: invalid value %q, must be one of: debug, info, warn, error", s.LogLevel)
	}
	if s.LogMaxSizeMB <= 0 {
		return fmt.Errorf("settings.log_max_size_mb: must be positive, got %d", s.LogMaxSizeMB)
	}
	if s.LogMaxFiles <= 0 {
		return fmt.Errorf("settings.log_max_files: must be positive, got %d", s.LogMaxFiles)
	}
	if s.ShutdownGraceSeconds <= 0 {
		return fmt.Errorf("settings.shutdown_grace_seconds: must be positive, got %d", s.ShutdownGraceSeconds)
	}
	if s.ExtensionDefaultTimeoutSeconds <= 0 {
		return fmt.Errorf("settings.extension_default_timeout_seconds: must be positive, got %d", s.ExtensionDefaultTimeoutSeconds)
	}
	if s.ExtensionHardLimitSeconds <= s.ExtensionDefaultTimeoutSeconds {
		return fmt.Errorf("settings.extension_hard_limit_seconds (%d) must be greater than extension_default_timeout_seconds (%d)", s.ExtensionHardLimitSeconds, s.ExtensionDefaultTimeoutSeconds)
	}
	if s.ExtensionHardLimitSeconds > ExtensionHardLimitSeconds {
		return fmt.Errorf("settings.extension_hard_limit_seconds (%d) must not exceed spec hard limit %d", s.ExtensionHardLimitSeconds, ExtensionHardLimitSeconds)
	}
	if s.RunHistoryRetentionSeconds <= 0 {
		return fmt.Errorf("settings.run_history_retention_seconds: must be positive, got %d", s.RunHistoryRetentionSeconds)
	}
	if s.FileHistoryVersions <= 0 {
		return fmt.Errorf("settings.file_history_versions: must be positive, got %d", s.FileHistoryVersions)
	}
	// O-05-01: 限制上传上限 <= 1024MB，防止误配超大值引发内存放大
	if s.MaxUploadSizeMB <= 0 || s.MaxUploadSizeMB > 1024 {
		return fmt.Errorf("settings.max_upload_size_mb: must be between 1 and 1024, got %d", s.MaxUploadSizeMB)
	}
	return nil
}

func validateOrphanGuardSettings(og *OrphanGuardConfig) error {
	validOrphanModes := map[string]bool{"auto": true, "enabled": true, "disabled": true}
	if !validOrphanModes[og.Mode] {
		return fmt.Errorf("settings.orphan_guard.mode: invalid value %q, must be one of: auto, enabled, disabled", og.Mode)
	}
	if og.ScanIntervalSeconds < 0 || (og.ScanIntervalSeconds > 0 && (og.ScanIntervalSeconds < 10 || og.ScanIntervalSeconds > 3600)) {
		return fmt.Errorf("settings.orphan_guard.scan_interval_seconds: must be 0 (adaptive) or between 10 and 3600, got %d", og.ScanIntervalSeconds)
	}
	if og.ConfirmSeconds < 1 || og.ConfirmSeconds > 30 {
		return fmt.Errorf("settings.orphan_guard.confirm_seconds: must be between 1 and 30, got %d", og.ConfirmSeconds)
	}
	validAutoActions := map[string]bool{"observe": true, "reap_residual": true, "reap_all": true}
	if !validAutoActions[og.AutoAction] {
		return fmt.Errorf("settings.orphan_guard.auto_action: invalid value %q, must be one of: observe, reap_residual, reap_all", og.AutoAction)
	}
	if og.GracePeriodSeconds < 5 || og.GracePeriodSeconds > 3600 {
		return fmt.Errorf("settings.orphan_guard.grace_period_seconds: must be between 5 and 3600, got %d", og.GracePeriodSeconds)
	}
	if og.KillTimeoutSeconds < 1 || og.KillTimeoutSeconds > 60 {
		return fmt.Errorf("settings.orphan_guard.kill_timeout_seconds: must be between 1 and 60, got %d", og.KillTimeoutSeconds)
	}
	if og.MaxMemoryMB < 0 {
		return fmt.Errorf("settings.orphan_guard.max_memory_mb: must be non-negative, got %d", og.MaxMemoryMB)
	}
	if og.MaxLifetimeMinutes < 0 {
		return fmt.Errorf("settings.orphan_guard.max_lifetime_minutes: must be non-negative, got %d", og.MaxLifetimeMinutes)
	}
	if og.MaxOrphanCount < 0 {
		return fmt.Errorf("settings.orphan_guard.max_orphan_count: must be non-negative, got %d", og.MaxOrphanCount)
	}
	for i, cmd := range og.IgnoreCommands {
		trimmed := strings.TrimSpace(cmd)
		if strings.ContainsAny(trimmed, "*?[]/\\ \t") {
			key := fmt.Sprintf("%d:%s", i, trimmed)
			if _, loaded := warnedIgnoreCmdPatterns.LoadOrStore(key, struct{}{}); !loaded {
				slog.Warn("settings.orphan_guard.ignore_commands contains wildcard/path/whitespace pattern; ignored at runtime (use exact process name, run `supd validate` to inspect)",
					"index", i, "value", cmd)
			}
		}
	}
	return nil
}

// ValidateOrphanIgnoreCommands 严格校验 orphan_guard.ignore_commands（供 `supd validate` 调用）。
// 启动期 LoadConfig 仅输出警告并运行期忽略非法模式以保持向后兼容，避免存量配置升级阻断。
func ValidateOrphanIgnoreCommands(og *OrphanGuardConfig) error {
	if og == nil {
		return nil
	}
	for i, cmd := range og.IgnoreCommands {
		if strings.ContainsAny(strings.TrimSpace(cmd), "*?[]/\\ \t") {
			return fmt.Errorf("settings.orphan_guard.ignore_commands[%d]: must be an exact process name without wildcards or path separators, got %q", i, cmd)
		}
	}
	return nil
}

func validateStorageGuardSettings(sg *StorageGuardConfig) error {
	if sg.DiskWarnPercent < 50 || sg.DiskWarnPercent > 98 {
		return fmt.Errorf("settings.storage_guard.disk_warn_percent: must be between 50 and 98, got %d", sg.DiskWarnPercent)
	}
	if sg.DiskCriticalPercent <= sg.DiskWarnPercent || sg.DiskCriticalPercent > 99 {
		return fmt.Errorf("settings.storage_guard.disk_critical_percent (%d) must be greater than disk_warn_percent (%d) and <= 99", sg.DiskCriticalPercent, sg.DiskWarnPercent)
	}
	if sg.WriteTriggerMB < 10 || sg.WriteTriggerMB > 102400 {
		return fmt.Errorf("settings.storage_guard.write_trigger_mb: must be between 10 and 102400, got %d", sg.WriteTriggerMB)
	}
	if sg.MinRescanMinutes < 1 || sg.MinRescanMinutes > 1440 {
		return fmt.Errorf("settings.storage_guard.min_rescan_minutes: must be between 1 and 1440, got %d", sg.MinRescanMinutes)
	}
	if sg.DefaultServiceQuotaMB < 0 {
		return fmt.Errorf("settings.storage_guard.default_service_quota_mb: must be non-negative, got %d", sg.DefaultServiceQuotaMB)
	}
	return nil
}

func validateRestartDefaults(d *RestartConfig) error {
	validPolicies := map[string]bool{"always": true, "on-failure": true, "never": true}
	if !validPolicies[d.Policy] {
		return fmt.Errorf("defaults.restart.policy: invalid value %q, must be one of: always, on-failure, never", d.Policy)
	}
	if d.BackoffMs != nil && *d.BackoffMs <= 0 {
		return fmt.Errorf("defaults.restart.backoff_ms: must be positive, got %d", *d.BackoffMs)
	}
	if d.MaxBackoffMs != nil && *d.MaxBackoffMs <= 0 {
		return fmt.Errorf("defaults.restart.max_backoff_ms: must be positive, got %d", *d.MaxBackoffMs)
	}
	if d.BackoffMs != nil && d.MaxBackoffMs != nil && *d.MaxBackoffMs < *d.BackoffMs {
		return fmt.Errorf("defaults.restart.max_backoff_ms (%d) must be >= backoff_ms (%d)", *d.MaxBackoffMs, *d.BackoffMs)
	}
	if d.Multiplier != nil && *d.Multiplier < 1 {
		return fmt.Errorf("defaults.restart.multiplier: must be >= 1, got %d", *d.Multiplier)
	}
	if d.MaxRetries != nil && *d.MaxRetries < 0 {
		return fmt.Errorf("defaults.restart.max_retries: must be non-negative, got %d", *d.MaxRetries)
	}
	if d.ResetAfterSeconds != nil && *d.ResetAfterSeconds < 0 {
		return fmt.Errorf("defaults.restart.reset_after_seconds: must be non-negative, got %d", *d.ResetAfterSeconds)
	}
	return nil
}

// ValidateRestartDefaults 导出单域重启默认策略校验（供 API UpdateDefaults 复用，D-EX-01）。
func ValidateRestartDefaults(d *RestartConfig) error {
	return validateRestartDefaults(d)
}

// ValidateRuntimes 导出单域运行时映射校验（供 API UpdateRuntimesConfig 复用，D-EX-01 / K-02b）。
func ValidateRuntimes(runtimes map[string]string) error {
	return validateRuntimesMap(runtimes)
}

// ValidatePathList 校验 env_files / extension_dirs 路径列表（K-01b：拒空串、NUL 字节与 .. 段）。
func ValidatePathList(field string, paths []string) error {
	for i, p := range paths {
		if strings.TrimSpace(p) == "" {
			return fmt.Errorf("%s[%d]: path must not be empty", field, i)
		}
		if strings.ContainsRune(p, '\x00') {
			return fmt.Errorf("%s[%d]: path must not contain NUL byte", field, i)
		}
		for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
			if seg == ".." {
				return fmt.Errorf("%s[%d]: path %q must not contain '..' segment", field, i, p)
			}
		}
	}
	return nil
}

// ValidateRuntimeAlias 校验运行时别名格式（单一事实源，供 config.yaml runtimes、service.yaml、meta.yaml 复用，C-09 / K-01-1）。
func ValidateRuntimeAlias(field, alias string) error {
	if alias == "" {
		return fmt.Errorf("%s: empty alias not allowed", field)
	}
	if strings.Contains(alias, "/") {
		return fmt.Errorf("%s: alias %q must not contain '/'", field, alias)
	}
	if !runtimeAliasRe.MatchString(alias) {
		return fmt.Errorf("%s: invalid alias %q, must match ^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$", field, alias)
	}
	return nil
}

func validateRuntimesMap(runtimes map[string]string) error {
	for k, v := range runtimes {
		if k == "" {
			return fmt.Errorf("runtimes: empty key not allowed")
		}
		if err := ValidateRuntimeAlias("runtimes", k); err != nil {
			return err
		}
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("runtimes.%s: path must not be empty", k)
		}
	}
	return nil
}
