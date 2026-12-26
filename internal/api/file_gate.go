package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/errors"
)

// serviceDirDeleter / serviceLifecycleLocker 为包内可选接口（参照 server.go:200-206 惯用法），
// 由 CoreServiceOperator 实现，零破坏 SetProviders 与既有 mock 测试签名（M-d）。
type serviceDirDeleter interface {
	DeleteServiceDirPreservingData(name string) error
}

type serviceLifecycleLocker interface {
	LockService(name string) func()
}

type serviceRunningExtChecker interface {
	HasRunningServiceExtensions(name string) bool
}

type historyVersionReader interface {
	ReadHistoryVersion(path string, version int) ([]byte, error)
}

type fileMutationKind int

const (
	mutationWrite fileMutationKind = iota
	mutationCreate
	mutationDelete
	mutationMoveSrc
	mutationMoveDst
	mutationUpload
	mutationRollback
)

// lockManagedServiceForFile 对 services/<svc>/service.yaml 的删除/移动在校验与 I/O 全程持服务生命周期锁，
// 消除校验通过后释放锁再删文件之间的 TOCTOU 竞态窗口。
func (s *Server) lockManagedServiceForFile(validatedPath string) func() {
	if s.pathValidator == nil || s.serviceOperator == nil {
		return func() {}
	}
	l, ok := s.serviceOperator.(serviceLifecycleLocker)
	if !ok {
		return func() {}
	}
	rel, rerr := filepath.Rel(s.pathValidator.baseDir, filepath.Clean(validatedPath))
	if rerr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return func() {}
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) == 3 && parts[0] == "services" && strings.ToLower(parts[2]) == "service.yaml" {
		return l.LockService(parts[1])
	}
	return func() {}
}

// authorizeFileMutation 执行受管实体级文件写门禁（D-04-01，覆盖全 6 个文件写端点）。
// 返回 (handled, err)：
// - handled == true 表示调用方（如 DELETE services/<svc>）已完成实体级删除，无需再调 fileProvider.DeleteFile。
// - err != nil 为 *errors.ServiceError（403/409/422/400），由调用方 respondProviderError 返回。
func (s *Server) authorizeFileMutation(kind fileMutationKind, validatedPath string, content []byte, validateContent bool) (handled bool, err error) {
	handled, vErrs, err := s.authorizeFileMutationWithErrs(kind, validatedPath, content, validateContent)
	if err != nil {
		return handled, err
	}
	if len(vErrs) > 0 {
		return handled, errors.NewServiceError(errors.ErrInvalidRequest, vErrs[0].Message)
	}
	return handled, nil
}

// authorizeFileMutationWithErrs 为 authorizeFileMutation 的结构化校验版本，
// 供写/创建/上传/移动/回滚端点直接输出 422 ValidationError 列表。
func (s *Server) authorizeFileMutationWithErrs(kind fileMutationKind, validatedPath string, content []byte, validateContent bool) (handled bool, validationErrors []ValidationError, err error) {
	if s.pathValidator == nil {
		return false, nil, nil
	}
	baseDir := s.pathValidator.baseDir
	rel, rerr := filepath.Rel(baseDir, filepath.Clean(validatedPath))
	if rerr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false, nil, nil
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) == 0 {
		return false, nil, nil
	}

	// 根 config.yaml：禁止删除/移走
	if len(parts) == 1 && strings.ToLower(parts[0]) == "config.yaml" {
		if kind == mutationDelete || kind == mutationMoveSrc || kind == mutationMoveDst {
			return false, nil, errors.NewServiceError(errors.ErrFileAccessDenied, "cannot delete or move root config.yaml")
		}
	}

	cleanRel := filepath.ToSlash(filepath.Clean(rel))

	// 全局扩展目录门禁置于 switch parts[0] 之外执行（且使用最长前缀匹配 + EvalSymlinks），
	// 杜绝自定义 extension_dirs 位于 services/、systems/ 或 extensions/sub 下时被外层分支遮蔽。
	if _, subParts, isAncestor, matched := s.matchGlobalExtensionPath(cleanRel, parts); matched {
		if isAncestor || len(subParts) == 0 {
			if kind == mutationDelete || kind == mutationMoveSrc || kind == mutationMoveDst {
				return false, nil, errors.NewServiceError(errors.ErrFileAccessDenied, "cannot delete, move, or overwrite managed extension directory or its ancestor")
			}
		} else {
			extName := subParts[0]
			if len(subParts) == 1 && (kind == mutationMoveSrc || kind == mutationMoveDst) {
				return false, nil, errors.NewServiceError(errors.ErrFileAccessDenied, "cannot move managed extension root directory")
			}
			if kind == mutationDelete || kind == mutationMoveSrc {
				isMeta := len(subParts) == 1 || (len(subParts) == 2 && (strings.ToLower(subParts[1]) == "meta.yaml" || strings.ToLower(subParts[1]) == "meta.yml"))
				if isMeta && s.isExtensionRunning(extName, "") {
					return false, nil, errors.NewServiceError(errors.ErrServiceRunning, fmt.Sprintf("extension %s is running, stop it first", extName))
				}
			}
		}
	}

	switch parts[0] {
	case "services":
		if len(parts) == 2 {
			svcName := parts[1]
			if kind == mutationDelete {
				fi, lerr := os.Lstat(validatedPath)
				if lerr != nil || !fi.IsDir() {
					// 不存在（交由 DeleteFile 返回 404）或非目录普通文件/软链（直接走普通删除），不误转实体级删服
					return false, nil, nil
				}
				_, knownSvc := false, false
				if s.stateProvider != nil {
					_, knownSvc = s.stateProvider.GetServiceState(svcName)
				}
				if !isValidServiceName(svcName) && !knownSvc {
					return false, nil, nil
				}
				if d, ok := s.serviceOperator.(serviceDirDeleter); ok {
					if derr := d.DeleteServiceDirPreservingData(svcName); derr != nil {
						return true, nil, derr
					}
					if s.storageGuard != nil {
						s.storageGuard.ForgetService(svcName)
					}
					s.triggerReload()
					return true, nil, nil
				}
				// fallback：校验状态后原地保留 data/ 删除
				if s.stateProvider != nil {
					if info, exists := s.stateProvider.GetServiceState(svcName); exists {
						st := string(info.State)
						if st == "starting" || st == "up" || st == "ready" || st == "stopping" {
							return true, nil, errors.NewServiceError(errors.ErrServiceRunning, fmt.Sprintf("service %s is running (status: %s), stop it first", svcName, st))
						}
					}
				}
				return false, nil, nil
			}
			if kind == mutationMoveSrc || kind == mutationMoveDst {
				return false, nil, errors.NewServiceError(errors.ErrFileAccessDenied, "cannot move managed service root directory")
			}
		}
		if len(parts) == 3 && parts[2] == "data" {
			if kind == mutationDelete || kind == mutationMoveSrc || kind == mutationMoveDst {
				return false, nil, errors.NewServiceError(errors.ErrFileAccessDenied, "cannot delete or move service data root directory")
			}
		}
		if len(parts) == 3 && strings.ToLower(parts[2]) == "service.yaml" {
			svcName := parts[1]
			if kind == mutationDelete || kind == mutationMoveSrc {
				if s.stateProvider != nil {
					if info, exists := s.stateProvider.GetServiceState(svcName); exists {
						st := string(info.State)
						if st == "starting" || st == "up" || st == "ready" || st == "stopping" {
							return false, nil, errors.NewServiceError(errors.ErrServiceRunning, fmt.Sprintf("service %s is running (status: %s), stop it first", svcName, st))
						}
					}
				}
			}
		}
		// 服务级扩展：services/<svc>/extensions 目录本身禁止删/移出，也禁止**移入**
		// （否则可整目录移入含非法 meta.yaml/env.yaml 的扩展目录，绕过 YAML 校验）。
		if len(parts) == 3 && parts[2] == "extensions" {
			svcName := parts[1]
			switch kind {
			case mutationMoveDst:
				return false, nil, errors.NewServiceError(errors.ErrFileAccessDenied, "cannot move a directory into services/<svc>/extensions (managed extension directory)")
			case mutationDelete, mutationMoveSrc:
				if checker, ok := s.serviceOperator.(serviceRunningExtChecker); ok && checker.HasRunningServiceExtensions(svcName) {
					return false, nil, errors.NewServiceError(errors.ErrServiceRunning, fmt.Sprintf("service %s has running extensions, stop them first", svcName))
				}
			}
		}
		if len(parts) >= 4 && parts[2] == "extensions" {
			svcName, extName := parts[1], parts[3]
			if len(parts) == 4 && (kind == mutationMoveSrc || kind == mutationMoveDst) {
				return false, nil, errors.NewServiceError(errors.ErrFileAccessDenied, "cannot move managed extension root directory")
			}
			if kind == mutationDelete || kind == mutationMoveSrc {
				isMeta := len(parts) == 4 || (len(parts) == 5 && (strings.ToLower(parts[4]) == "meta.yaml" || strings.ToLower(parts[4]) == "meta.yml"))
				if isMeta && s.isExtensionRunning(extName, svcName) {
					return false, nil, errors.NewServiceError(errors.ErrServiceRunning, fmt.Sprintf("extension %s is running on service %s, stop it first", extName, svcName))
				}
			}
		}

	case "systems":
		if len(parts) >= 2 {
			sysName := parts[1]
			if len(parts) == 2 && (kind == mutationMoveSrc || kind == mutationMoveDst) {
				return false, nil, errors.NewServiceError(errors.ErrFileAccessDenied, "cannot move managed virtual system root directory")
			}
			if (kind == mutationDelete || kind == mutationMoveSrc) && (len(parts) == 2 || (len(parts) == 3 && strings.ToLower(parts[2]) == "system.yaml")) {
				if s.virtualSystemProvider != nil {
					if item, gerr := s.virtualSystemProvider.GetSystem(sysName); gerr == nil && item != nil && len(item.BoundServices) > 0 {
						return false, nil, errors.NewServiceError(errors.ErrSystemInUse, fmt.Sprintf("virtual system %q is still referenced by services: %v", sysName, item.BoundServices))
					}
				}
			}
		}
	}

	// 写入/创建/上传/移动目标/回滚：强制校验受管配置文件（422）
	if validateContent && s.fileProvider != nil {
		vErrs, verr := s.fileProvider.ValidateFile(validatedPath, content)
		if verr != nil {
			return false, nil, verr
		}
		if len(vErrs) > 0 {
			return false, vErrs, nil
		}
	}
	return false, nil, nil
}

// matchGlobalExtensionPath 统一判断路径是否属于全局扩展目录（默认 extensions/ 或配置 extension_dirs）。
// authorizeFileMutationWithErrs 与 isManagedYAMLFile 共享此单一真相源，特性：
//  1. 对 baseDir 与每个 extension_dirs 均做 EvalSymlinks 归一化，消除软链目录/父目录绕过；
//  2. 使用最长前缀匹配，杜绝 "extensions" 遮蔽 "extensions/sub" 或嵌套自定义扩展目录；
//  3. 识别自定义扩展根目录的严格祖先目录（isAncestor=true），防止删/移/覆盖父目录间接注入或破坏扩展。
func (s *Server) matchGlobalExtensionPath(cleanRel string, parts []string) (extRoot string, subParts []string, isAncestor bool, matched bool) {
	roots := []string{"extensions"}
	seen := map[string]struct{}{"extensions": {}}
	if s.pathValidator != nil && s.pathValidator.baseDir != "" {
		baseDir := s.pathValidator.baseDir
		if realBase, err := filepath.EvalSymlinks(baseDir); err == nil && realBase != "" {
			baseDir = filepath.Clean(realBase)
		}
		// 统一经由 PathValidator.safeResolve（最近已存在祖先 EvalSymlinks）解析默认 "extensions" 与每个自定义 extension_dirs，
		// 与 ValidateWritePath 保持完全同源归一化（覆盖默认 extensions/ 为软链及软链父目录下尚未创建的子目录）。
		addRoot := func(rawDir string) {
			if strings.TrimSpace(rawDir) == "" {
				return
			}
			absDir := config.ResolvePath(baseDir, rawDir)
			if absDir == "" {
				return
			}
			if resolved, rerr := s.pathValidator.safeResolve(absDir); rerr == nil && resolved != "" {
				absDir = resolved
			} else if realDir, err := filepath.EvalSymlinks(absDir); err == nil && realDir != "" {
				absDir = filepath.Clean(realDir)
			}
			resolvedRel, rerr := filepath.Rel(baseDir, absDir)
			if rerr != nil {
				return
			}
			resolvedRel = filepath.ToSlash(filepath.Clean(resolvedRel))
			if resolvedRel == "" || resolvedRel == "." || resolvedRel == ".." || strings.HasPrefix(resolvedRel, "../") {
				return
			}
			if _, dup := seen[resolvedRel]; !dup {
				seen[resolvedRel] = struct{}{}
				roots = append(roots, resolvedRel)
			}
		}
		addRoot("extensions")
		if cfg := s.currentConfig(); cfg != nil {
			for _, dir := range cfg.ExtensionDirs {
				addRoot(dir)
			}
		}
	}

	// 1. 最长前缀匹配扩展根或其下路径
	bestRoot := ""
	var bestSub []string
	for _, root := range roots {
		if cleanRel == root {
			if len(root) > len(bestRoot) {
				bestRoot = root
				bestSub = nil
			}
		} else if strings.HasPrefix(cleanRel, root+"/") {
			if len(root) > len(bestRoot) {
				bestRoot = root
				rootLen := len(strings.Split(root, "/"))
				bestSub = parts[rootLen:]
			}
		}
	}
	if bestRoot != "" {
		return bestRoot, bestSub, false, true
	}

	// 2. 检查 cleanRel 是否为某个自定义扩展根目录的严格祖先（例如 extension_dirs=["assets/a/b/exts"] 时的 "assets/a"）
	for _, root := range roots {
		if strings.HasPrefix(root, cleanRel+"/") {
			return root, nil, true, true
		}
	}
	return "", nil, false, false
}

// isManagedYAMLFile 判断文件是否为必须严格校验的受管配置文件（按路径结构匹配，含全局 env_files 与自定义 extension_dirs）。
func (s *Server) isManagedYAMLFile(path string) bool {
	if s.pathValidator != nil && s.pathValidator.baseDir != "" {
		if rel, err := filepath.Rel(s.pathValidator.baseDir, path); err == nil {
			cleanRel := filepath.ToSlash(filepath.Clean(rel))
			parts := strings.Split(cleanRel, "/")
			base := strings.ToLower(parts[len(parts)-1])
			switch {
			case strings.EqualFold(cleanRel, "config.yaml"):
				return true
			case len(parts) == 3 && parts[0] == "services" && (base == "service.yaml" || base == "env.yaml"):
				return true
			case len(parts) == 3 && parts[0] == "systems" && base == "system.yaml":
				return true
			// 服务级扩展：services/<svc>/extensions/<ext>/meta.yaml|meta.yml|env.yaml
			case len(parts) == 5 && parts[0] == "services" && parts[2] == "extensions" && isExtensionManagedFile(base):
				return true
			}
			// 全局扩展（默认 extensions/ + 自定义 extension_dirs 共用 matchGlobalExtensionPath）
			if _, subParts, isAncestor, matched := s.matchGlobalExtensionPath(cleanRel, parts); matched && !isAncestor {
				if len(subParts) == 2 && isExtensionManagedFile(base) {
					return true
				}
			}
			if cfg := s.currentConfig(); cfg != nil {
				return isGlobalEnvFile(s.pathValidator.baseDir, path, cfg.EnvFiles)
			}
		}
		return false
	}
	base := strings.ToLower(filepath.Base(path))
	switch base {
	case "service.yaml", "meta.yaml", "meta.yml", "env.yaml", "config.yaml", "system.yaml":
		return true
	}
	return false
}

// isExtensionManagedFile 扩展目录下的受管配置文件名（meta 与 env 都需严格 YAML 校验）。
func isExtensionManagedFile(base string) bool {
	return base == "meta.yaml" || base == "meta.yml" || base == "env.yaml"
}

// writeValidationFailure 统一返回 422 校验失败响应。
func writeValidationFailure(w http.ResponseWriter, errs []ValidationError) {
	respondJSON(w, http.StatusUnprocessableEntity, FileWriteResponse{
		Saved:           false,
		ReloadState:     "skipped",
		RequiresRestart: "unknown",
		Warnings:        []string{},
		Errors:          errs,
	})
}
