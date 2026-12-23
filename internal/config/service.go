package config

import (
	"fmt"
	"os"

	"github.com/supdorg/supd/internal/identity"
)

// ServiceConfig 服务配置
// REQ-D-007: service.yaml
type ServiceConfig struct {
	Name               string           `yaml:"name" json:"name"`
	Version            string           `yaml:"version" json:"version,omitempty"`
	Description        string           `yaml:"description" json:"description,omitempty"`
	Icon               string           `yaml:"icon" json:"icon,omitempty"`
	Autostart          *bool            `yaml:"autostart" json:"autostart,omitempty"` // pointer to distinguish unset from false
	Command            CommandArgs      `yaml:"command" json:"command,omitempty"`
	Runtime            string           `yaml:"runtime" json:"runtime,omitempty"`
	System             string           `yaml:"system" json:"system,omitempty"`
	ReadOnlyHostSystem bool             `yaml:"readonly_host_system" json:"readonly_host_system,omitempty"`
	Mounts             []string         `yaml:"mounts" json:"mounts,omitempty"`
	User               string           `yaml:"user" json:"user,omitempty"`
	Group              string           `yaml:"group" json:"group,omitempty"`
	UID                int              `yaml:"uid" json:"uid,omitempty"`       // UID 模式：直接指定 uid（与 user 互斥）
	GID                int              `yaml:"gid" json:"gid,omitempty"`       // UID 模式：直接指定 gid（0 表示 = uid）
	Groups             []int            `yaml:"groups" json:"groups,omitempty"` // UID 模式：补充组 gid 列表
	Workdir            string           `yaml:"workdir" json:"workdir,omitempty"`
	DependsOn          []string         `yaml:"depends_on" json:"depends_on,omitempty"`
	Tags               []string         `yaml:"tags" json:"tags,omitempty"`
	MaxDirSizeMB       int              `yaml:"max_dir_size_mb,omitempty" json:"max_dir_size_mb,omitempty"`
	OnDiskExceeded     string           `yaml:"on_disk_exceeded,omitempty" json:"on_disk_exceeded,omitempty"` // "" | "alert" | "stop"
	OrphanPolicy       string           `yaml:"orphan_policy,omitempty" json:"orphan_policy,omitempty"`       // "" | "inherit" | "ignore"
	Readiness          *ReadinessConfig `yaml:"readiness" json:"readiness,omitempty"`
	Restart            *RestartConfig   `yaml:"restart" json:"restart,omitempty"`
	Stop               *StopConfig      `yaml:"stop" json:"stop,omitempty"`
	Logging            *LoggingConfig   `yaml:"logging" json:"logging,omitempty"`
	Signals            *SignalsConfig   `yaml:"signals" json:"signals,omitempty"`
	Package            *PackageConfig   `yaml:"package" json:"package,omitempty"`
}

// ReadinessConfig readiness 检查配置
// REQ-F-009: 4种类型 fd_notify/tcp_check/http_check/script
type ReadinessConfig struct {
	Type            string      `yaml:"type" json:"type,omitempty"`                         // fd_notify | tcp_check | http_check | script
	Fd              int         `yaml:"fd" json:"fd,omitempty"`                             // type=fd_notify
	Port            int         `yaml:"port" json:"port,omitempty"`                         // type=tcp_check
	URL             string      `yaml:"url" json:"url,omitempty"`                           // type=http_check
	ExpectedStatus  int         `yaml:"expected_status" json:"expected_status,omitempty"`   // type=http_check, 默认 200
	Check           CommandArgs `yaml:"check" json:"check,omitempty"`                       // type=script
	IntervalSeconds int         `yaml:"interval_seconds" json:"interval_seconds,omitempty"` // 默认 1
	TimeoutSeconds  int         `yaml:"timeout_seconds" json:"timeout_seconds,omitempty"`   // 默认 5
}

// StopConfig 停止配置
// REQ-F-007: stop.timeout_seconds 覆盖整个停止流程
type StopConfig struct {
	GraceSeconds   int `yaml:"grace_seconds" json:"grace_seconds,omitempty"`     // 默认 10
	TimeoutSeconds int `yaml:"timeout_seconds" json:"timeout_seconds,omitempty"` // 默认 60
}

// LoggingConfig 日志配置
type LoggingConfig struct {
	Enabled   *bool `yaml:"enabled" json:"enabled,omitempty"`         // 默认 true
	MaxSizeMB int   `yaml:"max_size_mb" json:"max_size_mb,omitempty"` // 默认 10
	MaxFiles  int   `yaml:"max_files" json:"max_files,omitempty"`     // 默认 5
}

// SignalsConfig 自定义信号配置
type SignalsConfig struct {
	Reload       string `yaml:"reload" json:"reload,omitempty"`
	RotateLogs   string `yaml:"rotate_logs" json:"rotate_logs,omitempty"`
	GracefulQuit string `yaml:"graceful_quit" json:"graceful_quit,omitempty"`
}

// PackageConfig 打包配置
type PackageConfig struct {
	Include []string `yaml:"include" json:"include,omitempty"`
	Exclude []string `yaml:"exclude" json:"exclude,omitempty"`
	Default string   `yaml:"default" json:"default,omitempty"` // include | exclude
}

// LoadService 从文件加载服务配置，填充默认值并校验
func LoadService(path string) (*ServiceConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read service config: %w", err)
	}

	sc := &ServiceConfig{}
	if err := StrictUnmarshal(data, sc, DefaultSafeYAMLOptions); err != nil {
		return nil, fmt.Errorf("parse service config %s: %w", path, err)
	}

	if err := ValidateService(sc); err != nil {
		return nil, err
	}

	return sc, nil
}

// ToCredentialSpec 从服务配置构造身份 spec。
// §2.2.13: User 模式（user/group）与 UID 模式（uid/gid/groups）互斥，
// 互斥由 validateService 保证，此处直接映射。
func (sc *ServiceConfig) ToCredentialSpec() identity.CredentialSpec {
	return identity.CredentialSpec{
		User:   sc.User,
		Group:  sc.Group,
		UID:    sc.UID,
		GID:    sc.GID,
		Groups: sc.Groups,
	}
}
