package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ErrInvalidRootFS 表示虚拟系统 rootfs 路径不合法（指向核心系统目录、断链/循环软链、非目录或权限异常）。
// 与普通 os.ErrNotExist 区分，便于调用方准确返回配置错误而非“系统不存在”。
var ErrInvalidRootFS = errors.New("invalid virtual system rootfs")

// isForbiddenRootFSTarget 检查规范绝对路径是否落入禁止作为虚拟系统 rootfs 的宿主机核心目录。
// 禁止：精确等于 / 或 /etc，或落入 /proc、/sys、/dev（及其子树）。
// 注意：严禁匹配 /etc/* 子树，因为 supd 默认生产工作目录为 /etc/supd。
func isForbiddenRootFSTarget(clean string) bool {
	if clean == "/" || clean == "/etc" {
		return true
	}
	for _, prefix := range []string{"/proc", "/sys", "/dev"} {
		if clean == prefix || strings.HasPrefix(clean, prefix+"/") {
			return true
		}
	}
	return false
}

// checkAncestorSymlinks 检查 absPath 上所有已存在祖先目录：
//   - 若祖先目录为软链且断链/循环/不可解析，或指向核心目录禁区，一律 Fail-Closed 返回 ErrInvalidRootFS；
//   - 将最近已存在祖先解析后的真实路径与未存在尾段拼接，若最终目标落入核心目录禁区，同样拒绝。
func checkAncestorSymlinks(absPath string) error {
	cur := filepath.Dir(absPath)
	tail := []string{filepath.Base(absPath)}
	nearestChecked := false

	for {
		fi, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				parent := filepath.Dir(cur)
				if parent == cur {
					break
				}
				tail = append([]string{filepath.Base(cur)}, tail...)
				cur = parent
				continue
			}
			return fmt.Errorf("%w: lstat rootfs ancestor %q: %v", ErrInvalidRootFS, cur, err)
		}

		if fi.Mode()&os.ModeSymlink != 0 {
			resolved, rerr := filepath.EvalSymlinks(cur)
			if rerr != nil {
				return fmt.Errorf("%w: rootfs ancestor symlink %q unresolved: %v", ErrInvalidRootFS, cur, rerr)
			}
			cleanAnc, aerr := filepath.Abs(resolved)
			if aerr != nil {
				return fmt.Errorf("%w: abs rootfs ancestor %q: %v", ErrInvalidRootFS, resolved, aerr)
			}
			cleanAnc = filepath.Clean(cleanAnc)
			if isForbiddenRootFSTarget(cleanAnc) {
				return fmt.Errorf("%w: rootfs ancestor symlink %q target %q is forbidden (core system directory)", ErrInvalidRootFS, cur, cleanAnc)
			}
		}

		if !nearestChecked {
			nearestChecked = true
			resolvedNearest, rerr := filepath.EvalSymlinks(cur)
			if rerr != nil {
				return fmt.Errorf("%w: resolve rootfs ancestor %q: %v", ErrInvalidRootFS, cur, rerr)
			}
			cleanNearest, aerr := filepath.Abs(resolvedNearest)
			if aerr != nil {
				return fmt.Errorf("%w: abs rootfs ancestor %q: %v", ErrInvalidRootFS, resolvedNearest, aerr)
			}
			effective := filepath.Clean(filepath.Join(append([]string{cleanNearest}, tail...)...))
			if isForbiddenRootFSTarget(effective) {
				return fmt.Errorf("%w: rootfs path %q resolves to forbidden target %q (core system directory)", ErrInvalidRootFS, absPath, effective)
			}
		}

		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return nil
}

// ValidateRootFSPath 对虚拟系统 rootfs 执行严格 Fail-Closed 终审校验并返回规范真实绝对路径（H-06-01）。
// 适用于所有挂载/启动/进入入口（nsenter、launcher、extension executor、cli sys shell）：
//   - 拒绝空路径、断链/循环软链、权限/IO 错误、非目录；
//   - 拒绝直接传入或经叶/父目录软链解析到核心目录禁区（/、/etc、/proc*、/sys*、/dev*）。
// 若路径仅是普通不存在（无非法/断链祖先软链且目标非禁区），返回仅包装 os.ErrNotExist 的错误（不含 ErrInvalidRootFS）。
func ValidateRootFSPath(rootfsPath string) (string, error) {
	if strings.TrimSpace(rootfsPath) == "" {
		return "", fmt.Errorf("%w: rootfs path is empty", ErrInvalidRootFS)
	}
	absPath, err := filepath.Abs(rootfsPath)
	if err != nil {
		return "", fmt.Errorf("%w: resolve abs path %q: %v", ErrInvalidRootFS, rootfsPath, err)
	}
	absPath = filepath.Clean(absPath)

	if err := checkAncestorSymlinks(absPath); err != nil {
		return "", err
	}

	fi, lerr := os.Lstat(absPath)
	if lerr != nil {
		if errors.Is(lerr, os.ErrNotExist) {
			if isForbiddenRootFSTarget(absPath) {
				return "", fmt.Errorf("%w: rootfs path %q is forbidden (core system directory)", ErrInvalidRootFS, absPath)
			}
			return "", fmt.Errorf("rootfs %q not found: %w", absPath, lerr)
		}
		return "", fmt.Errorf("%w: lstat rootfs %q: %v", ErrInvalidRootFS, absPath, lerr)
	}

	resolved, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		// 含叶断链软链（Lstat 成功但 EvalSymlinks 返 ENOENT）、循环软链（ELOOP）、权限错等，一律 Fail-Closed
		return "", fmt.Errorf("%w: resolve rootfs %q: %v", ErrInvalidRootFS, absPath, err)
	}
	clean, err := filepath.Abs(resolved)
	if err != nil {
		return "", fmt.Errorf("%w: abs resolved rootfs %q: %v", ErrInvalidRootFS, resolved, err)
	}
	clean = filepath.Clean(clean)

	if fi.Mode()&os.ModeSymlink != 0 || clean != absPath {
		slog.Warn("virtual system rootfs resolves via symlink", "path", rootfsPath, "target", clean)
	}
	if isForbiddenRootFSTarget(clean) {
		return "", fmt.Errorf("%w: rootfs target %q is forbidden (core system directory)", ErrInvalidRootFS, clean)
	}

	statInfo, err := os.Stat(clean)
	if err != nil {
		return "", fmt.Errorf("%w: stat resolved rootfs %q: %v", ErrInvalidRootFS, clean, err)
	}
	if !statInfo.IsDir() {
		return "", fmt.Errorf("%w: rootfs %q is not a directory", ErrInvalidRootFS, clean)
	}
	return clean, nil
}

// SanitizeBaseDir 脱敏对外错误消息中的宿主机工作目录（BaseDir）绝对/物理/相对路径前缀，
// 避免通过 HTTP JSON 错误响应回显宿主机目录结构。
// 候选路径（raw、Abs、EvalSymlinks）去重后严格按长度降序替换，防止短相对路径先抠掉中间片段导致父目录残留。
func SanitizeBaseDir(baseDir, msg string) string {
	if baseDir == "" || msg == "" {
		return msg
	}
	seen := make(map[string]struct{}, 3)
	cands := make([]string, 0, 3)
	add := func(dir string) {
		clean := filepath.Clean(dir)
		if clean == "" || clean == "/" || clean == "." {
			return
		}
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		cands = append(cands, clean)
	}
	add(baseDir)
	if absBase, err := filepath.Abs(baseDir); err == nil {
		add(absBase)
		if realBase, rerr := filepath.EvalSymlinks(absBase); rerr == nil {
			add(realBase)
		}
	} else if realBase, rerr := filepath.EvalSymlinks(baseDir); rerr == nil {
		add(realBase)
	}
	sort.Slice(cands, func(i, j int) bool {
		return len(cands[i]) > len(cands[j])
	})
	for _, dir := range cands {
		msg = strings.ReplaceAll(msg, strings.TrimSuffix(dir, "/")+"/", "")
		msg = strings.ReplaceAll(msg, dir, "<workdir>")
	}
	return msg
}

// ValidateRootFSSymlink 校验虚拟系统 rootfs 路径及软链安全性（A-11-01 / H-06-01）。
// 直接复用 ValidateRootFSPath 单一事实源：
//   - 若路径仅是普通不存在（未触发 ErrInvalidRootFS），返回 nil 以兼容尚未创建 rootfs 的配置校验场景；
//   - 对直传核心目录禁区、叶/父目录软链指向禁区、断链/循环软链、非目录及权限错误一律 Fail-Closed 拒绝。
func ValidateRootFSSymlink(rootfsPath string) error {
	_, err := ValidateRootFSPath(rootfsPath)
	if err == nil {
		return nil
	}
	if !errors.Is(err, ErrInvalidRootFS) && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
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
