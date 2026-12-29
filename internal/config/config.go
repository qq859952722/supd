// Package config 实现 supd 配置解析与校验。
// REQ-C-009: 配置管理使用标准库 + yaml.v4，禁止使用 viper
// REQ-D-006: config.yaml 全局主配置
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"go.yaml.in/yaml/v4"
)

// Settings 全局设置
// REQ-D-006: config.yaml 全局主配置
type Settings struct {
	HTTPListen                     string   `yaml:"http_listen" json:"http_listen"`
	AuthMode                       string   `yaml:"auth_mode" json:"auth_mode"`
	AuthToken                      string   `yaml:"auth_token" json:"auth_token,omitempty"`
	LocalNetworks                  []string `yaml:"local_networks" json:"local_networks"`
	LogMaxSizeMB                   int      `yaml:"log_max_size_mb" json:"log_max_size_mb"`
	LogMaxFiles                    int      `yaml:"log_max_files" json:"log_max_files"`
	LogLevel                       string   `yaml:"log_level" json:"log_level"`
	ShutdownGraceSeconds           int      `yaml:"shutdown_grace_seconds" json:"shutdown_grace_seconds"`
	ExtensionDefaultTimeoutSeconds int      `yaml:"extension_default_timeout_seconds" json:"extension_default_timeout_seconds"`
	ExtensionHardLimitSeconds      int      `yaml:"extension_hard_limit_seconds" json:"extension_hard_limit_seconds"`
	RunHistoryRetentionSeconds     int      `yaml:"run_history_retention_seconds" json:"run_history_retention_seconds"`
	FileHistoryVersions            int                `yaml:"file_history_versions" json:"file_history_versions"`
	MaxUploadSizeMB                int                `yaml:"max_upload_size_mb" json:"max_upload_size_mb"`
	OrphanGuard                    OrphanGuardConfig  `yaml:"orphan_guard,omitempty" json:"orphan_guard"`
	StorageGuard                   StorageGuardConfig `yaml:"storage_guard,omitempty" json:"storage_guard"`
}

// OrphanGuardConfig 容器孤儿进程自动识别与治理配置（规格 v1.7）
type OrphanGuardConfig struct {
	Mode                 string   `yaml:"mode" json:"mode"`                                     // auto | enabled | disabled
	ScanIntervalSeconds  int      `yaml:"scan_interval_seconds" json:"scan_interval_seconds"`   // 0=自适应, 10..3600=固定秒数
	ConfirmSeconds       int      `yaml:"confirm_seconds" json:"confirm_seconds"`               // 1..30, 默认 3
	CleanupOnServiceStop *bool    `yaml:"cleanup_on_service_stop" json:"cleanup_on_service_stop"` // 默认 true
	AutoAction           string   `yaml:"auto_action" json:"auto_action"`                       // observe | reap_residual | reap_all
	GracePeriodSeconds   int      `yaml:"grace_period_seconds" json:"grace_period_seconds"`     // 5..3600, 默认 30
	KillTimeoutSeconds   int      `yaml:"kill_timeout_seconds" json:"kill_timeout_seconds"`     // 1..60, 默认 5
	NotifyOnAction       *bool    `yaml:"notify_on_action" json:"notify_on_action"`             // 默认 true
	MaxMemoryMB          int      `yaml:"max_memory_mb" json:"max_memory_mb"`                   // 0=不限
	MaxLifetimeMinutes   int      `yaml:"max_lifetime_minutes" json:"max_lifetime_minutes"`     // 0=不限
	MaxOrphanCount       int      `yaml:"max_orphan_count" json:"max_orphan_count"`             // 0=不限
	IgnoreCommands       []string `yaml:"ignore_commands" json:"ignore_commands"`
}

func (c *OrphanGuardConfig) EffectiveCleanupOnServiceStop() bool {
	if c == nil || c.CleanupOnServiceStop == nil {
		return true
	}
	return *c.CleanupOnServiceStop
}

func (c *OrphanGuardConfig) EffectiveNotifyOnAction() bool {
	if c == nil || c.NotifyOnAction == nil {
		return true
	}
	return *c.NotifyOnAction
}

// StorageGuardConfig 低唤醒服务目录空间统计与防爆盘配置（规格 v1.7）
type StorageGuardConfig struct {
	Enabled               *bool `yaml:"enabled" json:"enabled"`                                 // 默认 true
	DiskWarnPercent       int   `yaml:"disk_warn_percent" json:"disk_warn_percent"`             // 默认 85
	DiskCriticalPercent   int   `yaml:"disk_critical_percent" json:"disk_critical_percent"`     // 默认 95
	WriteTriggerMB        int   `yaml:"write_trigger_mb" json:"write_trigger_mb"`               // 默认 100
	MinRescanMinutes      int   `yaml:"min_rescan_minutes" json:"min_rescan_minutes"`           // 默认 15
	DefaultServiceQuotaMB int   `yaml:"default_service_quota_mb" json:"default_service_quota_mb"` // 0=不限
}

func (c *StorageGuardConfig) EffectiveEnabled() bool {
	if c == nil || c.Enabled == nil {
		return true
	}
	return *c.Enabled
}

// Config 全局配置
// REQ-D-006: config.yaml
type Config struct {
	Settings      Settings          `yaml:"settings"`
	EnvFiles      []string          `yaml:"env_files"`
	ExtensionDirs []string          `yaml:"extension_dirs"`
	Runtimes      map[string]string `yaml:"runtimes"`
	Defaults      DefaultRestart    `yaml:"defaults"`
}

// DefaultRestart 全局默认重启策略
type DefaultRestart struct {
	Restart RestartConfig `yaml:"restart" json:"restart"`
}

// IntPtr 返回整数指针辅助函数（用于区分未设置与显式 0）
func IntPtr(v int) *int { return &v }

// RestartConfig 重启策略配置（数值字段使用 *int 区分未设置与显式 0，A-02-1）
type RestartConfig struct {
	Policy            string `yaml:"policy" json:"policy"`
	BackoffMs         *int   `yaml:"backoff_ms,omitempty" json:"backoff_ms,omitempty"`
	MaxBackoffMs      *int   `yaml:"max_backoff_ms,omitempty" json:"max_backoff_ms,omitempty"`
	Multiplier        *int   `yaml:"multiplier,omitempty" json:"multiplier,omitempty"`
	MaxRetries        *int   `yaml:"max_retries,omitempty" json:"max_retries,omitempty"`
	ResetAfterSeconds *int   `yaml:"reset_after_seconds,omitempty" json:"reset_after_seconds,omitempty"`
}

// LoadConfig 从文件加载配置，填充默认值并校验
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	cfg := &Config{}
	// REQ-E-003: 使用安全YAML解析（深度100层+别名50）
	if err := StrictUnmarshal(data, cfg, DefaultSafeYAMLOptions); err != nil {
		// C-03-001 修复：错误消息包含文件路径
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}

	if err := ValidateExplicitZeroGuardFieldsYAML(data); err != nil {
		return nil, err
	}
	SetDefaults(cfg)
	if err := ValidateConfig(cfg); err != nil {
		return nil, err
	}

	return cfg, nil
}

type rawOrphanGuardZeroCheck struct {
	ConfirmSeconds     *int `yaml:"confirm_seconds" json:"confirm_seconds"`
	GracePeriodSeconds *int `yaml:"grace_period_seconds" json:"grace_period_seconds"`
	KillTimeoutSeconds *int `yaml:"kill_timeout_seconds" json:"kill_timeout_seconds"`
}

type rawStorageGuardZeroCheck struct {
	DiskWarnPercent     *int `yaml:"disk_warn_percent" json:"disk_warn_percent"`
	DiskCriticalPercent *int `yaml:"disk_critical_percent" json:"disk_critical_percent"`
	WriteTriggerMB      *int `yaml:"write_trigger_mb" json:"write_trigger_mb"`
	MinRescanMinutes    *int `yaml:"min_rescan_minutes" json:"min_rescan_minutes"`
}

func checkExplicitZeroGuardFields(og rawOrphanGuardZeroCheck, sg rawStorageGuardZeroCheck) error {
	var errs []string
	if og.ConfirmSeconds != nil && *og.ConfirmSeconds == 0 {
		errs = append(errs, "settings.orphan_guard.confirm_seconds: must be positive, got 0")
	}
	if og.GracePeriodSeconds != nil && *og.GracePeriodSeconds == 0 {
		errs = append(errs, "settings.orphan_guard.grace_period_seconds: must be between 5 and 3600, got 0")
	}
	if og.KillTimeoutSeconds != nil && *og.KillTimeoutSeconds == 0 {
		errs = append(errs, "settings.orphan_guard.kill_timeout_seconds: must be between 1 and 60, got 0")
	}
	if sg.DiskWarnPercent != nil && *sg.DiskWarnPercent == 0 {
		errs = append(errs, "settings.storage_guard.disk_warn_percent: must be between 50 and 98, got 0")
	}
	if sg.DiskCriticalPercent != nil && *sg.DiskCriticalPercent == 0 {
		errs = append(errs, "settings.storage_guard.disk_critical_percent: must be > disk_warn_percent and <= 99, got 0")
	}
	if sg.WriteTriggerMB != nil && *sg.WriteTriggerMB == 0 {
		errs = append(errs, "settings.storage_guard.write_trigger_mb: must be between 10 and 102400, got 0")
	}
	if sg.MinRescanMinutes != nil && *sg.MinRescanMinutes == 0 {
		errs = append(errs, "settings.storage_guard.min_rescan_minutes: must be between 1 and 1440, got 0")
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// ValidateExplicitZeroGuardFieldsYAML 检测 config.yaml 中对正数守护阈值显式写入 0 的情况（K-06-1），
// 防止 SetDefaults 静默将非法 0 替换为默认值而绕过下界校验；不改变结构体字段类型保持兼容。
func ValidateExplicitZeroGuardFieldsYAML(data []byte) error {
	var raw struct {
		Settings struct {
			OrphanGuard  rawOrphanGuardZeroCheck  `yaml:"orphan_guard"`
			StorageGuard rawStorageGuardZeroCheck `yaml:"storage_guard"`
		} `yaml:"settings"`
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil
	}
	return checkExplicitZeroGuardFields(raw.Settings.OrphanGuard, raw.Settings.StorageGuard)
}

// ValidateExplicitZeroGuardFieldsJSON 检测 PUT /api/settings 请求 JSON 中对正数守护阈值显式传入 0 的情况（C-01 / K-06-1），
// 与 config.yaml 加载口径保持单一事实源。
func ValidateExplicitZeroGuardFieldsJSON(body []byte) error {
	var raw struct {
		OrphanGuard  rawOrphanGuardZeroCheck  `json:"orphan_guard"`
		StorageGuard rawStorageGuardZeroCheck `json:"storage_guard"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil
	}
	return checkExplicitZeroGuardFields(raw.OrphanGuard, raw.StorageGuard)
}
