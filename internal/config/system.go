package config

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// ValidateRootFSSymlink 检查虚拟系统 rootfs 是否为符号链接并拦截指向核心系统路径（A-11-01 / §9 #3）。
// 禁止：精确等于 / 或 /etc，或落入 /proc、/sys、/dev（及其子树）。
func ValidateRootFSSymlink(rootfsPath string) error {
	fi, err := os.Lstat(rootfsPath)
	if err != nil {
		return nil
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	resolved, err := filepath.EvalSymlinks(rootfsPath)
	if err != nil {
		slog.Warn("virtual system rootfs symlink target unresolved", "path", rootfsPath, "error", err)
		return nil
	}
	clean := filepath.Clean(resolved)
	slog.Warn("virtual system rootfs is a symlink", "path", rootfsPath, "target", clean)
	if clean == "/" || clean == "/etc" {
		return fmt.Errorf("rootfs symlink target %q is forbidden (core system directory)", clean)
	}
	for _, prefix := range []string{"/proc", "/sys", "/dev"} {
		if clean == prefix || strings.HasPrefix(clean, prefix+"/") {
			return fmt.Errorf("rootfs symlink target %q is forbidden (core system directory)", clean)
		}
	}
	return nil
}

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

	for k, v := range sc.Env {
		if k == "" {
			return fmt.Errorf("env: key must not be empty")
		}
		// K-05-1: 拒绝环境变量键/值包含 NUL 字节，避免 execve 参数截断
		if strings.ContainsRune(k, 0) || strings.ContainsRune(v, 0) {
			return fmt.Errorf("env: key or value for %q must not contain NUL byte", k)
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
