package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MountSpec 表示一条解析后的路径挂载规则。
// 短格式语法：<source>:<target>[:ro|rw]，省略权限默认 rw。
type MountSpec struct {
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only"`
}

// ParseMountSpec 解析短格式挂载规则 <source>:<target>[:ro|rw]。
func ParseMountSpec(raw string) (MountSpec, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return MountSpec{}, fmt.Errorf("mount spec must not be empty")
	}

	parts := strings.Split(raw, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return MountSpec{}, fmt.Errorf("invalid mount spec %q: expected <source>:<target>[:ro|rw]", raw)
	}

	src := strings.TrimSpace(parts[0])
	dst := strings.TrimSpace(parts[1])
	if src == "" {
		return MountSpec{}, fmt.Errorf("invalid mount spec %q: source must not be empty", raw)
	}
	if dst == "" {
		return MountSpec{}, fmt.Errorf("invalid mount spec %q: target must not be empty", raw)
	}
	if !filepath.IsAbs(dst) {
		return MountSpec{}, fmt.Errorf("invalid mount spec %q: target %q must be an absolute path", raw, dst)
	}

	cleanDst := filepath.Clean(dst)
	if IsForbiddenMountTarget(cleanDst) {
		return MountSpec{}, fmt.Errorf("invalid mount spec %q: target %q is forbidden", raw, cleanDst)
	}

	// 相对源路径不能通过 .. 逃逸出所属配置目录
	if !filepath.IsAbs(src) {
		cleanRel := filepath.Clean(src)
		if cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
			return MountSpec{}, fmt.Errorf("invalid mount spec %q: relative source %q escapes config directory", raw, src)
		}
	}

	readOnly := false
	if len(parts) == 3 {
		mode := strings.TrimSpace(parts[2])
		switch mode {
		case "ro":
			readOnly = true
		case "rw":
			readOnly = false
		default:
			return MountSpec{}, fmt.Errorf("invalid mount spec %q: mode %q must be 'ro' or 'rw'", raw, mode)
		}
	}

	return MountSpec{
		Source:   src,
		Target:   cleanDst,
		ReadOnly: readOnly,
	}, nil
}

// IsForbiddenMountTarget 检查目标路径是否落入禁止覆盖的系统核心路径。
// 禁止：/、/proc、/dev、/sys 及其子路径。
func IsForbiddenMountTarget(target string) bool {
	clean := filepath.Clean(target)
	if clean == "/" {
		return true
	}
	for _, prefix := range []string{"/proc", "/dev", "/sys"} {
		if clean == prefix || strings.HasPrefix(clean, prefix+"/") {
			return true
		}
	}
	return false
}

// ValidateMountList 校验同一配置文件内的一组 mounts（格式、禁区、目标路径去重）。
func ValidateMountList(fieldName string, rawMounts []string) ([]MountSpec, error) {
	seenTargets := make(map[string]int, len(rawMounts))
	specs := make([]MountSpec, 0, len(rawMounts))
	for i, raw := range rawMounts {
		spec, err := ParseMountSpec(raw)
		if err != nil {
			return nil, fmt.Errorf("%s[%d]: %w", fieldName, i, err)
		}
		if prevIdx, exists := seenTargets[spec.Target]; exists {
			return nil, fmt.Errorf("%s[%d]: duplicate target %q (already declared at index %d)", fieldName, i, spec.Target, prevIdx)
		}
		seenTargets[spec.Target] = i
		specs = append(specs, spec)
	}
	return specs, nil
}

// ResolveMountSpecs 将 MountSpec 中的相对 Source 基于 ownerDir 解析为绝对路径并再次防逃逸校验。
func ResolveMountSpecs(ownerDir string, rawMounts []string) ([]MountSpec, error) {
	specs, err := ValidateMountList("mounts", rawMounts)
	if err != nil {
		return nil, err
	}
	absOwner, err := filepath.Abs(ownerDir)
	if err != nil {
		return nil, fmt.Errorf("resolve owner dir %q: %w", ownerDir, err)
	}
	absOwner = filepath.Clean(absOwner)
	evalOwner := absOwner
	if resolved, err := filepath.EvalSymlinks(absOwner); err == nil {
		evalOwner = resolved
	}

	for i := range specs {
		src := specs[i].Source
		if filepath.IsAbs(src) {
			specs[i].Source = filepath.Clean(src)
			continue
		}
		joined := filepath.Clean(filepath.Join(absOwner, src))
		rel, err := filepath.Rel(absOwner, joined)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("mounts[%d]: relative source %q escapes %q", i, src, absOwner)
		}
		// H-06-01 修复：解析符号链接防止相对路径通过 symlink 逃逸 ownerDir；
		// 若叶子路径尚不存在，向上回溯到最近存在的祖先目录做 EvalSymlinks 边界校验。
		if resolved, err := filepath.EvalSymlinks(joined); err == nil {
			evalRel, rerr := filepath.Rel(evalOwner, resolved)
			if rerr != nil || evalRel == ".." || strings.HasPrefix(evalRel, ".."+string(filepath.Separator)) {
				return nil, fmt.Errorf("mounts[%d]: relative source %q resolves via symlink outside %q", i, src, absOwner)
			}
			joined = resolved
		} else if os.IsNotExist(err) {
			ancestor := joined
			var tail []string
			for {
				parent := filepath.Dir(ancestor)
				if parent == ancestor {
					break
				}
				tail = append([]string{filepath.Base(ancestor)}, tail...)
				ancestor = parent
				if resolvedAnc, aerr := filepath.EvalSymlinks(ancestor); aerr == nil {
					evalRel, rerr := filepath.Rel(evalOwner, resolvedAnc)
					if rerr != nil || evalRel == ".." || strings.HasPrefix(evalRel, ".."+string(filepath.Separator)) {
						return nil, fmt.Errorf("mounts[%d]: relative source %q resolves via parent symlink outside %q", i, src, absOwner)
					}
					joined = filepath.Join(append([]string{resolvedAnc}, tail...)...)
					break
				} else if !os.IsNotExist(aerr) {
					return nil, fmt.Errorf("mounts[%d]: resolve parent of %q: %w", i, src, aerr)
				}
			}
		} else {
			return nil, fmt.Errorf("mounts[%d]: resolve source %q: %w", i, src, err)
		}
		specs[i].Source = joined
	}
	return specs, nil
}

// MergeMounts 按层级顺序合并挂载列表；同一 Target 后者覆盖前者，并保持最终确定性顺序。
func MergeMounts(layers ...[]MountSpec) []MountSpec {
	var order []string
	byTarget := make(map[string]MountSpec)
	for _, layer := range layers {
		for _, m := range layer {
			t := filepath.Clean(m.Target)
			m.Target = t
			if _, exists := byTarget[t]; !exists {
				order = append(order, t)
			}
			byTarget[t] = m
		}
	}
	res := make([]MountSpec, 0, len(order))
	for _, t := range order {
		res = append(res, byTarget[t])
	}
	return res
}
