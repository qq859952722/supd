package api

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/supdorg/supd/internal/errors"
)

type pathTier int

const (
	tierForbidden pathTier = iota
	tierReadOnly
	tierReadWrite
)

var readWriteSubdirs = map[string]struct{}{
	"services":   {},
	"extensions": {},
	"env":        {},
	"assets":     {},
}

var readOnlySubdirs = map[string]struct{}{
	"runtimes": {},
}

// PathValidator 文件路径校验器。
// 文件 API 仅允许访问显式登记的顶层目录；额外绝对路径只读。
type PathValidator struct {
	baseDir      string
	extraAllowed []string
}

// NewPathValidator 创建路径校验器（H-03-02：对已存在 baseDir 执行 EvalSymlinks 规范化）。
func NewPathValidator(baseDir string) *PathValidator {
	if baseDir == "" {
		baseDir = "/etc/supd"
	}
	abs, err := filepath.Abs(baseDir)
	if err == nil {
		baseDir = abs
	}
	if realBase, rerr := filepath.EvalSymlinks(baseDir); rerr == nil {
		baseDir = realBase
	}
	return &PathValidator{baseDir: filepath.Clean(baseDir)}
}

// AddAllowedPath 添加额外允许的只读绝对目录（H-03-02：对已存在目录执行 EvalSymlinks 规范化）。
func (v *PathValidator) AddAllowedPath(absPath string) {
	abs, err := filepath.Abs(absPath)
	if err != nil {
		return
	}
	if realPath, rerr := filepath.EvalSymlinks(abs); rerr == nil {
		abs = realPath
	}
	v.extraAllowed = append(v.extraAllowed, filepath.Clean(abs))
}

func pathWithin(base, path string) bool {
	rel, err := filepath.Rel(base, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (v *PathValidator) tierOf(absPath string) pathTier {
	absPath = filepath.Clean(absPath)
	if pathWithin(v.baseDir, absPath) {
		rel, err := filepath.Rel(v.baseDir, absPath)
		if err != nil {
			return tierForbidden
		}
		if rel == "." {
			// H-EX-01 修复：baseDir 根目录仅允许只读列举，禁止直接写入/删除根目录
			return tierReadOnly
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		first := parts[0]
		if _, ok := readWriteSubdirs[first]; ok {
			return tierReadWrite
		}
		if _, ok := readOnlySubdirs[first]; ok {
			return tierReadOnly
		}
		// 虚拟系统安全边界：仅允许读写 systems/<name>/system.yaml，严格禁止访问 rootfs/ 子树
		if first == "systems" && len(parts) == 3 && parts[2] == "system.yaml" {
			return tierReadWrite
		}
		return tierForbidden
	}
	for _, allowed := range v.extraAllowed {
		if pathWithin(allowed, absPath) {
			return tierReadOnly
		}
	}
	return tierForbidden
}

// safeResolve 解析目标或最近存在祖先的符号链接，防止不存在目标借父目录 symlink 逃逸。
func (v *PathValidator) safeResolve(absPath string) (string, error) {
	probe := absPath
	var tail []string
	for {
		resolved, err := filepath.EvalSymlinks(probe)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			resolved = filepath.Clean(resolved)
			if v.tierOf(resolved) == tierForbidden {
				// H-03-3 修复：不回显宿主机绝对路径，防止服务端目录结构泄露
				return "", errors.NewServiceError(errors.ErrFileAccessDenied,
					"symlink resolves outside allowed paths")
			}
			return resolved, nil
		}
		if !os.IsNotExist(err) {
			return "", errors.NewServiceError(errors.ErrFileAccessDenied,
				"cannot resolve path")
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return "", errors.NewServiceError(errors.ErrFileAccessDenied,
				"cannot resolve path ancestry")
		}
		tail = append(tail, filepath.Base(probe))
		probe = parent
	}
}

// Validate 校验读路径并返回解析后的绝对路径。
func (v *PathValidator) Validate(requestedPath string) (string, error) {
	if strings.ContainsRune(requestedPath, 0) {
		return "", errors.NewServiceError(errors.ErrInvalidRequest, "path must not contain NUL byte")
	}
	// H-03-001 修复：按路径段检查 ".."（同时检查原始与 URL 解码后路径），拦截 ..%2F 且允许合法文件名（如 a..b.yaml）
	checkPaths := []string{requestedPath}
	if unescaped, uerr := url.PathUnescape(requestedPath); uerr == nil && unescaped != requestedPath {
		checkPaths = append(checkPaths, unescaped)
	}
	for _, cp := range checkPaths {
		for _, seg := range strings.Split(filepath.ToSlash(cp), "/") {
			if seg == ".." {
				return "", errors.NewServiceError(errors.ErrInvalidRequest,
					fmt.Sprintf("path must not contain '..' segment: %s", requestedPath))
			}
		}
	}

	var absPath string
	if filepath.IsAbs(requestedPath) {
		absPath = filepath.Clean(requestedPath)
	} else {
		absPath = filepath.Clean(filepath.Join(v.baseDir, requestedPath))
	}
	if v.tierOf(absPath) == tierForbidden {
		return "", errors.NewServiceError(errors.ErrFileAccessDenied,
			fmt.Sprintf("access to path is forbidden: %s", requestedPath))
	}

	resolved, err := v.safeResolve(absPath)
	if err != nil {
		return "", err
	}
	return resolved, nil
}

// IsReadOnly 检查已解析路径是否只读。
func (v *PathValidator) IsReadOnly(absPath string) bool {
	return v.tierOf(absPath) == tierReadOnly
}

// IsTopLevelDir 检查已解析路径是否为工作区根目录或顶层分类目录本身（如 services/extensions/env/assets）。
func (v *PathValidator) IsTopLevelDir(absPath string) bool {
	absPath = filepath.Clean(absPath)
	if !pathWithin(v.baseDir, absPath) {
		return false
	}
	rel, err := filepath.Rel(v.baseDir, absPath)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) != 1 {
		return false
	}
	if _, ok := readWriteSubdirs[parts[0]]; ok {
		return true
	}
	if _, ok := readOnlySubdirs[parts[0]]; ok {
		return true
	}
	return false
}

// ValidateWritePath 校验写路径。
func (v *PathValidator) ValidateWritePath(requestedPath string) (string, error) {
	absPath, err := v.Validate(requestedPath)
	if err != nil {
		return "", err
	}
	if v.tierOf(absPath) != tierReadWrite || absPath == v.baseDir {
		return "", errors.NewServiceError(errors.ErrFileAccessDenied,
			fmt.Sprintf("path is read-only or forbidden: %s", requestedPath))
	}
	return absPath, nil
}
