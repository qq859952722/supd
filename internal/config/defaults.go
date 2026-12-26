package config

// ExtensionHardLimitSeconds 扩展执行时长硬上限（秒）
// REQ-2.2.8: 数值锁定 1800 秒
// O-05-001: 提取为常量，避免字面量重复
const ExtensionHardLimitSeconds = 1800

// DefaultStopGraceSeconds 停止流程默认优雅期（秒）
// REQ-2.1.4: 数值锁定 10 秒
const DefaultStopGraceSeconds = 10

// DefaultStopTimeoutSeconds 停止流程默认总超时（秒）
// REQ-2.1.4: 数值锁定 60 秒
const DefaultStopTimeoutSeconds = 60

// DefaultExtensionTimeoutSeconds 扩展默认超时（秒）
// REQ-2.2.3, REQ-2.2.8: 数值锁定 600 秒
const DefaultExtensionTimeoutSeconds = 600

// DefaultRetentionDays 数据保留天数（任务历史、运行历史共用）
// REQ-2.2.9: 任务历史保留 7 天（内存）
const DefaultRetentionDays = 7

// DefaultFileHistoryVersions 文件历史版本数
// REQ-2.3.1: 数值锁定 50 个
const DefaultFileHistoryVersions = 50

// DefaultMaxUploadSizeMB 上传文件大小上限（MB，§2.12.6 锁定 100MB，WP8GAP-06）
const DefaultMaxUploadSizeMB = 100

// DefaultLogMaxSizeMB / DefaultLogMaxFiles / DefaultShutdownGraceSeconds 等规格锁定默认值（WP8GAP-07）
const (
	DefaultLogMaxSizeMB          = 10
	DefaultLogMaxFiles           = 5
	DefaultShutdownGraceSeconds  = 30
	DefaultDiskWarnPercent       = 85
	DefaultDiskCriticalPercent   = 95
	DefaultWriteTriggerMB        = 100
	DefaultMinRescanMinutes      = 15
	DefaultRestartBackoffMs      = 1000
	DefaultRestartMaxBackoffMs   = 30000
	DefaultRestartMultiplier     = 2
	DefaultRestartMaxRetries     = 0
	DefaultRestartResetAfterSecs = 300
)

// DefaultRunHistoryRetentionSeconds 运行历史保留秒数（由 DefaultRetentionDays 派生）
// REQ-2.2.9: 数值锁定 7 天
func DefaultRunHistoryRetentionSeconds() int {
	return DefaultRetentionDays * 24 * 60 * 60
}

// SetDefaults 为未设置的字段填充默认值
// REQ-D-006: 所有字段都有默认值
// REQ-2.4.3: 数值锁定清单中的值必须与需求规格说明书一致
func SetDefaults(cfg *Config) {
	s := &cfg.Settings
	if s.HTTPListen == "" {
		s.HTTPListen = ":7979"
	}
	if s.AuthMode == "" {
		s.AuthMode = "local_skip"
	}
	// HD-7：仅省略（nil）时填默认，显式 [] 保留为空
	if s.LocalNetworks == nil {
		s.LocalNetworks = []string{
			"192.168.0.0/16",
			"10.0.0.0/8",
			"127.0.0.0/8",
			"::1/128",
			"172.16.0.0/12",
		}
	}
	if s.LogMaxSizeMB == 0 {
		s.LogMaxSizeMB = DefaultLogMaxSizeMB
	}
	if s.LogMaxFiles == 0 {
		s.LogMaxFiles = DefaultLogMaxFiles
	}
	if s.LogLevel == "" {
		s.LogLevel = "info"
	}
	if s.ShutdownGraceSeconds == 0 {
		s.ShutdownGraceSeconds = DefaultShutdownGraceSeconds
	}
	if s.ExtensionDefaultTimeoutSeconds == 0 {
		s.ExtensionDefaultTimeoutSeconds = DefaultExtensionTimeoutSeconds
	}
	if s.ExtensionHardLimitSeconds == 0 {
		s.ExtensionHardLimitSeconds = ExtensionHardLimitSeconds
	}
	if s.RunHistoryRetentionSeconds == 0 {
		s.RunHistoryRetentionSeconds = DefaultRunHistoryRetentionSeconds() // 7天
	}
	if s.FileHistoryVersions == 0 {
		s.FileHistoryVersions = DefaultFileHistoryVersions
	}
	if s.MaxUploadSizeMB == 0 {
		s.MaxUploadSizeMB = DefaultMaxUploadSizeMB
	}

	// 容器孤儿进程治理默认值（规格 v1.7）
	og := &s.OrphanGuard
	if og.Mode == "" {
		og.Mode = "auto"
	}
	if og.ConfirmSeconds == 0 {
		og.ConfirmSeconds = 3
	}
	if og.CleanupOnServiceStop == nil {
		t := true
		og.CleanupOnServiceStop = &t
	}
	if og.AutoAction == "" {
		og.AutoAction = "reap_residual"
	}
	// D-05-1 修复：初始化空切片避免 JSON 序列化为 null
	if og.IgnoreCommands == nil {
		og.IgnoreCommands = []string{}
	}
	if og.GracePeriodSeconds == 0 {
		og.GracePeriodSeconds = 30
	}
	if og.KillTimeoutSeconds == 0 {
		og.KillTimeoutSeconds = 5
	}
	if og.NotifyOnAction == nil {
		t := true
		og.NotifyOnAction = &t
	}

	// 低唤醒目录空间防爆盘默认值（规格 v1.7）
	sg := &s.StorageGuard
	if sg.Enabled == nil {
		t := true
		sg.Enabled = &t
	}
	if sg.DiskWarnPercent == 0 {
		sg.DiskWarnPercent = DefaultDiskWarnPercent
	}
	if sg.DiskCriticalPercent == 0 {
		sg.DiskCriticalPercent = DefaultDiskCriticalPercent
	}
	if sg.WriteTriggerMB == 0 {
		sg.WriteTriggerMB = DefaultWriteTriggerMB
	}
	if sg.MinRescanMinutes == 0 {
		sg.MinRescanMinutes = DefaultMinRescanMinutes
	}

	// HD-7：仅省略（nil）时填默认，显式 [] 保留为空
	if cfg.EnvFiles == nil {
		cfg.EnvFiles = []string{"env/00-base.yaml"}
	}

	// 默认扩展目录
	if cfg.ExtensionDirs == nil {
		cfg.ExtensionDirs = []string{"extensions/"}
	}

	// 默认重启策略（nil 才填默认值，保留显式 0 覆盖语义，A-02-1）
	d := &cfg.Defaults.Restart
	if d.Policy == "" {
		d.Policy = "always"
	}
	if d.BackoffMs == nil {
		d.BackoffMs = IntPtr(DefaultRestartBackoffMs)
	}
	if d.MaxBackoffMs == nil {
		d.MaxBackoffMs = IntPtr(DefaultRestartMaxBackoffMs)
	}
	if d.Multiplier == nil {
		d.Multiplier = IntPtr(DefaultRestartMultiplier)
	}
	if d.MaxRetries == nil {
		d.MaxRetries = IntPtr(DefaultRestartMaxRetries) // 0 = 不限制
	}
	if d.ResetAfterSeconds == nil {
		d.ResetAfterSeconds = IntPtr(DefaultRestartResetAfterSecs)
	}
}
