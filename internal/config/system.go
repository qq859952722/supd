package config

import (
	"fmt"
	"os"
)

// SystemConfig 虚拟系统配置（systems/<name>/system.yaml）。
type SystemConfig struct {
	Name                string            `yaml:"name" json:"name"`
	Description         string            `yaml:"description" json:"description,omitempty"`
	ReadOnly            bool              `yaml:"readonly" json:"readonly"`
	InheritHostNetFiles *bool             `yaml:"inherit_host_net_files" json:"inherit_host_net_files,omitempty"`
	TmpfsSizeMB         int               `yaml:"tmpfs_size_mb,omitempty" json:"tmpfs_size_mb,omitempty"`
	Env                 map[string]string `yaml:"env" json:"env,omitempty"`
	Mounts              []string          `yaml:"mounts" json:"mounts,omitempty"`
}

// EffectiveTmpfsSizeMB 返回虚拟系统 /tmp tmpfs 上限（MB），默认 512MB。
func (sc *SystemConfig) EffectiveTmpfsSizeMB() int {
	if sc == nil || sc.TmpfsSizeMB <= 0 {
		return 512
	}
	return sc.TmpfsSizeMB
}

// EffectiveInheritHostNetFiles 返回是否自动继承宿主机网络配置文件（默认 true）。
func (sc *SystemConfig) EffectiveInheritHostNetFiles() bool {
	if sc == nil || sc.InheritHostNetFiles == nil {
		return true
	}
	return *sc.InheritHostNetFiles
}

// SetSystemDefaults 为 system.yaml 未设置的字段填充默认值。
func SetSystemDefaults(sc *SystemConfig) {
	if sc.InheritHostNetFiles == nil {
		t := true
		sc.InheritHostNetFiles = &t
	}
}

// ValidateSystem 校验虚拟系统配置。若 expectedName 非空，要求 sc.Name 与目录名一致。
func ValidateSystem(sc *SystemConfig, expectedName string) error {
	if sc == nil {
		return fmt.Errorf("system config is nil")
	}
	SetSystemDefaults(sc)

	if sc.Name == "" {
		return fmt.Errorf("name: is required")
	}
	if !serviceNameRegex.MatchString(sc.Name) {
		return fmt.Errorf("name: invalid value %q, must match ^[a-z][a-z0-9-]*$", sc.Name)
	}
	if expectedName != "" && sc.Name != expectedName {
		return fmt.Errorf("name: %q does not match directory name %q", sc.Name, expectedName)
	}

	for k := range sc.Env {
		if k == "" {
			return fmt.Errorf("env: key must not be empty")
		}
	}

	if sc.TmpfsSizeMB < 0 || sc.TmpfsSizeMB > 65536 {
		return fmt.Errorf("tmpfs_size_mb: must be between 0 and 65536, got %d", sc.TmpfsSizeMB)
	}

	if _, err := ValidateMountList("mounts", sc.Mounts); err != nil {
		return err
	}

	return nil
}

// LoadSystem 从 system.yaml 文件加载并校验虚拟系统配置。
func LoadSystem(path string, expectedName string) (*SystemConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read system config: %w", err)
	}

	sc := &SystemConfig{}
	if err := StrictUnmarshal(data, sc, DefaultSafeYAMLOptions); err != nil {
		return nil, fmt.Errorf("parse system config %s: %w", path, err)
	}

	if err := ValidateSystem(sc, expectedName); err != nil {
		return nil, err
	}

	return sc, nil
}
