package config

import (
	"fmt"
	"net"
	"strings"
)

// ValidateConfig 校验配置的合法性
// REQ-D-006, REQ-C-009: 校验规则
func ValidateConfig(cfg *Config) error {
	s := &cfg.Settings

	// auth_mode 必须是三种之一
	// REQ-2.7.1: none | local_skip | always_token
	validAuthModes := map[string]bool{"none": true, "local_skip": true, "always_token": true}
	if !validAuthModes[s.AuthMode] {
		return fmt.Errorf("settings.auth_mode: invalid value %q, must be one of: none, local_skip, always_token", s.AuthMode)
	}

	// auth_mode != none 时 auth_token 必填
	if s.AuthMode != "none" && s.AuthToken == "" {
		return fmt.Errorf("settings.auth_token: required when auth_mode is not 'none'")
	}

	// local_networks 必须是合法的 CIDR
	// K-04-002 修复：使用 net.ParseCIDR 校验每个网段
	for i, n := range s.LocalNetworks {
		if _, _, err := net.ParseCIDR(strings.TrimSpace(n)); err != nil {
			return fmt.Errorf("settings.local_networks[%d]: invalid CIDR %q: %w", i, n, err)
		}
	}

	// log_level 必须是四种之一
	validLogLevels := map[string]bool{"debug": true, "info": true, "warn": true, "error": true}
	if !validLogLevels[s.LogLevel] {
		return fmt.Errorf("settings.log_level: invalid value %q, must be one of: debug, info, warn, error", s.LogLevel)
	}

	// 数值范围校验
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
	if s.ExtensionHardLimitSeconds > 1800 {
		return fmt.Errorf("settings.extension_hard_limit_seconds (%d) must not exceed spec hard limit 1800", s.ExtensionHardLimitSeconds)
	}
	if s.RunHistoryRetentionSeconds <= 0 {
		return fmt.Errorf("settings.run_history_retention_seconds: must be positive, got %d", s.RunHistoryRetentionSeconds)
	}
	if s.FileHistoryVersions <= 0 {
		return fmt.Errorf("settings.file_history_versions: must be positive, got %d", s.FileHistoryVersions)
	}
	if s.MaxUploadSizeMB <= 0 {
		return fmt.Errorf("settings.max_upload_size_mb: must be positive, got %d", s.MaxUploadSizeMB)
	}

	// orphan_guard 校验
	og := &s.OrphanGuard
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

	// storage_guard 校验
	sg := &s.StorageGuard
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

	// restart policy 校验
	d := &cfg.Defaults.Restart
	validPolicies := map[string]bool{"always": true, "on-failure": true, "never": true}
	if !validPolicies[d.Policy] {
		return fmt.Errorf("defaults.restart.policy: invalid value %q, must be one of: always, on-failure, never", d.Policy)
	}
	if d.BackoffMs != nil && *d.BackoffMs <= 0 {
		return fmt.Errorf("defaults.restart.backoff_ms: must be positive, got %d", *d.BackoffMs)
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

	// runtimes 键名校验：不允许空键或包含特殊字符
	for k, v := range cfg.Runtimes {
		if k == "" {
			return fmt.Errorf("runtimes: empty key not allowed")
		}
		if strings.Contains(k, "/") {
			return fmt.Errorf("runtimes: key %q must not contain '/'", k)
		}
		if v == "" {
			return fmt.Errorf("runtimes.%s: path must not be empty", k)
		}
	}

	// K-NEW-01 修复：将 config.yaml 的 extension_hard_limit_seconds 注入校验器
	// 使 ValidateExtensionMeta 中的硬上限检查与 config.yaml 配置一致
	SetExtensionHardLimit(s.ExtensionHardLimitSeconds)

	return nil
}
