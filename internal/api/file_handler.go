package api

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/errors"
)

// MaxReadFileSize GET /api/files 读取文件大小上限（10MB）
// D-04-01: 防止读取大文件导致 OOM（os.ReadFile 全量读入内存）
const MaxReadFileSize = 10 * 1024 * 1024 // 10MB

// REQ-P-001, REQ-E-002: 文件操作端点
// 所有路径必须通过PathValidator校验
// 写操作需ValidateWritePath
// YAML校验返回行列位置信息
// REQ-2.3.1: 文件历史版本50个（数值锁定）

// FileTreeResponse 文件树响应
type FileTreeResponse struct {
	Path     string         `json:"path"`
	Children []FileTreeNode `json:"children"`
}

// FileContentResponse 文件内容响应
type FileContentResponse struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// FileHistoryResponse 文件历史响应
type FileHistoryResponse struct {
	Path     string        `json:"path"`
	Versions []FileVersion `json:"versions"`
}

// ValidateFileRequest 文件校验请求
type ValidateFileRequest struct {
	Content string `json:"content"`
}

// ValidateFileResponse 文件校验响应
type ValidateFileResponse struct {
	Valid  bool              `json:"valid"`
	Errors []ValidationError `json:"errors,omitempty"`
}

// FileWriteResponse 文件保存响应；写盘成功不代表异步热重载已经完成。
type FileWriteResponse struct {
	Saved           bool              `json:"saved"`            // 是否已成功写盘
	ReloadState     string            `json:"reload_state"`     // skipped（非配置文件）/ queued（配置文件已入队等待热重载）
	RequiresRestart string            `json:"requires_restart"` // 保留字段，当前固定 "unknown"
	Warnings        []string          `json:"warnings"`         // 非阻断性提示
	Errors          []ValidationError `json:"errors"`           // 校验失败时填充，Saved=false
}

// MoveFileRequest 移动文件请求
type MoveFileRequest struct {
	Destination string `json:"destination"`
}

// handleFileTree GET /api/files/tree
// D-04-001 修复：非空 path 参数需通过 PathValidator 校验，提供纵深防御
func (s *Server) handleFileTree(w http.ResponseWriter, r *http.Request) {
	if s.fileProvider == nil || s.pathValidator == nil {
		respondError(w, errors.ErrInternal, "file provider or path validator not configured")
		return
	}

	path := r.URL.Query().Get("path")
	// D-04-001 修复：非空 path 需校验白名单（空 path 表示列出根目录，FileTree 内部基于 baseDir 安全）
	if path != "" {
		if _, err := s.pathValidator.Validate(path); err != nil {
			respondProviderError(w, err)
			return
		}
	}

	nodes, err := s.fileProvider.FileTree(path)
	if err != nil {
		respondError(w, errors.ErrInternal, err.Error())
		return
	}

	respondJSON(w, http.StatusOK, nodes)
}

// handleReadFile GET /api/files
func (s *Server) handleReadFile(w http.ResponseWriter, r *http.Request) {
	if s.fileProvider == nil || s.pathValidator == nil {
		respondError(w, errors.ErrInternal, "file provider or path validator not configured")
		return
	}

	path := r.URL.Query().Get("path")
	if path == "" {
		respondError(w, errors.ErrInvalidRequest, "path parameter required")
		return
	}

	// REQ-P-001: 所有路径必须通过PathValidator校验
	validatedPath, err := s.pathValidator.Validate(path)
	if err != nil {
		respondProviderError(w, err)
		return
	}

	// D-04-01 / H-04-001: 读取前检查文件大小；不向客户端回显服务端绝对路径
	info, err := os.Stat(validatedPath)
	if err != nil {
		slog.Debug("read file stat failed", "path", validatedPath, "error", err)
		if os.IsPermission(err) {
			respondError(w, errors.ErrFilePermission, "permission denied")
			return
		}
		respondError(w, errors.ErrFileNotFound, "file not found")
		return
	}
	if info.IsDir() {
		// D-04-001 修复：读取目录返回 400 而非 404
		respondError(w, errors.ErrInvalidRequest, "path is a directory, not a file")
		return
	}
	if info.Size() > MaxReadFileSize {
		respondError(w, errors.ErrFileTooLarge, fmt.Sprintf("file size %d bytes exceeds read limit %d bytes", info.Size(), MaxReadFileSize))
		return
	}

	content, err := s.fileProvider.ReadFile(validatedPath)
	if err != nil {
		slog.Debug("read file failed", "path", validatedPath, "error", err)
		if os.IsPermission(err) {
			respondError(w, errors.ErrFilePermission, "permission denied")
			return
		}
		respondError(w, errors.ErrFileNotFound, "failed to read file")
		return
	}

	respondJSON(w, http.StatusOK, FileContentResponse{
		Path:    validatedPath,
		Content: string(content),
	})
}

// handleWriteFile PUT /api/files
// REQ-P-001: 写操作需ValidateWritePath
// REQ-2.12.6: 上传大小限制100MB
func (s *Server) handleWriteFile(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, s.maxUploadBytes()) // D-06-1: 统一读取配置上传上限

	if s.fileProvider == nil || s.pathValidator == nil {
		respondError(w, errors.ErrInternal, "file provider or path validator not configured")
		return
	}

	path := r.URL.Query().Get("path")
	if path == "" {
		respondError(w, errors.ErrInvalidRequest, "path parameter required")
		return
	}

	// REQ-P-001: 写操作需要ValidateWritePath（C-02-01：保留 400 vs 403 区分）
	validatedPath, err := s.pathValidator.ValidateWritePath(path)
	if err != nil {
		respondProviderError(w, err)
		return
	}

	var req struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, errors.ErrInvalidRequest, "invalid request body")
		return
	}

	content := []byte(req.Content)
	_, validationErrors, err := s.authorizeFileMutationWithErrs(mutationWrite, validatedPath, content, true)
	if err != nil {
		respondProviderError(w, err)
		return
	}
	if len(validationErrors) > 0 {
		respondJSON(w, http.StatusUnprocessableEntity, FileWriteResponse{
			Saved:           false,
			ReloadState:     "skipped",
			RequiresRestart: "unknown",
			Warnings:        []string{},
			Errors:          validationErrors,
		})
		return
	}

	if err := s.fileProvider.WriteFile(validatedPath, content); err != nil {
		slog.Warn("write file failed", "path", path, "error", err)
		respondError(w, errors.ErrFilePermission, "failed to write file")
		return
	}

	reloadState := "skipped"
	if s.isReloadableConfigFilePath(validatedPath) {
		reloadState = "queued"
	}
	respondJSON(w, http.StatusOK, FileWriteResponse{
		Saved:           true,
		ReloadState:     reloadState,
		RequiresRestart: "unknown",
		Warnings:        []string{},
		Errors:          []ValidationError{},
	})
}

// isReloadableConfigFile 判断路径是否为受 watcher 监控的配置文件（包级兼容）。
func isReloadableConfigFile(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	if config.IsExtensionMetaFileName(base) {
		return true
	}
	switch base {
	case "service.yaml", "env.yaml", "config.yaml", "system.yaml":
		return true
	default:
		return false
	}
}

// isReloadableConfigFilePath 判断路径是否为受 watcher 监控的配置文件（含全局 env_files），
// 决定 FileWriteResponse.ReloadState 返回 queued 还是 skipped。
func (s *Server) isReloadableConfigFilePath(path string) bool {
	if isReloadableConfigFile(path) {
		return true
	}
	if cfg := s.currentConfig(); cfg != nil && s.pathValidator != nil {
		return isGlobalEnvFile(s.pathValidator.baseDir, path, cfg.EnvFiles)
	}
	return false
}

// handleCreateFile POST /api/files
// REQ-2.12.6: 上传大小限制100MB
// 支持 is_dir=true 创建目录
func (s *Server) handleCreateFile(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, s.maxUploadBytes()) // D-06-1: 统一读取配置上传上限

	if s.fileProvider == nil || s.pathValidator == nil {
		respondError(w, errors.ErrInternal, "file provider or path validator not configured")
		return
	}

	path := r.URL.Query().Get("path")
	if path == "" {
		respondError(w, errors.ErrInvalidRequest, "path parameter required")
		return
	}

	// 写操作需要ValidateWritePath（C-02-01）
	validatedPath, err := s.pathValidator.ValidateWritePath(path)
	if err != nil {
		respondProviderError(w, err)
		return
	}

	var req struct {
		Content string `json:"content"`
		IsDir   bool   `json:"is_dir"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		respondError(w, errors.ErrInvalidRequest, "invalid request body")
		return
	}

	if req.IsDir {
		if err := s.fileProvider.CreateDir(validatedPath); err != nil {
			slog.Warn("create directory failed", "path", path, "error", err)
			respondError(w, errors.ErrFilePermission, "failed to create directory")
			return
		}
	} else {
		// D-04-001 修复：新建文件时若同名文件已存在，返回 409 Conflict（覆盖请使用 PUT /api/files）
		if _, statErr := os.Stat(validatedPath); statErr == nil {
			respondJSON(w, http.StatusConflict, map[string]any{
				"error": map[string]string{
					"code":    string(errors.ErrInvalidRequest),
					"message": "file already exists; use PUT /api/files to overwrite",
				},
			})
			return
		}
		content := []byte(req.Content)
		// D-04-01：受管配置文件无论是否为空都必须通过统一写门禁校验（阻止空内容抹掉 service.yaml/meta.yaml 等）
		_, validationErrors, err := s.authorizeFileMutationWithErrs(mutationCreate, validatedPath, content, len(content) > 0 || s.isManagedYAMLFile(validatedPath))
		if err != nil {
			respondProviderError(w, err)
			return
		}
		if len(validationErrors) > 0 {
			writeValidationFailure(w, validationErrors)
			return
		}
		if err := s.fileProvider.CreateFile(validatedPath, content); err != nil {
			slog.Warn("create file failed", "path", path, "error", err)
			respondError(w, errors.ErrFilePermission, "failed to create file")
			return
		}
	}

	respondJSON(w, http.StatusCreated, map[string]string{"status": "ok"})
}

// handleDeleteFile DELETE /api/files
func (s *Server) handleDeleteFile(w http.ResponseWriter, r *http.Request) {
	if s.fileProvider == nil || s.pathValidator == nil {
		respondError(w, errors.ErrInternal, "file provider or path validator not configured")
		return
	}

	path := r.URL.Query().Get("path")
	if path == "" {
		respondError(w, errors.ErrInvalidRequest, "path parameter required")
		return
	}

	validatedPath, err := s.pathValidator.ValidateWritePath(path)
	if err != nil {
		respondProviderError(w, err)
		return
	}
	if s.pathValidator.IsTopLevelDir(validatedPath) {
		respondError(w, errors.ErrFileAccessDenied, "cannot delete top-level workspace directory")
		return
	}
	unlock := s.lockManagedServiceForFile(validatedPath)
	defer unlock()
	handled, gerr := s.authorizeFileMutation(mutationDelete, validatedPath, nil, false)
	if gerr != nil {
		respondProviderError(w, gerr)
		return
	}
	if handled {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if err := s.fileProvider.DeleteFile(validatedPath); err != nil {
		slog.Warn("delete file failed", "path", path, "error", err)
		respondError(w, errors.ErrFileNotFound, "file not found or cannot be deleted")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// handleMoveFile POST /api/files/move
func (s *Server) handleMoveFile(w http.ResponseWriter, r *http.Request) {
	if s.fileProvider == nil || s.pathValidator == nil {
		respondError(w, errors.ErrInternal, "file provider or path validator not configured")
		return
	}

	path := r.URL.Query().Get("path")
	if path == "" {
		respondError(w, errors.ErrInvalidRequest, "path parameter required")
		return
	}

	oldPath, err := s.pathValidator.ValidateWritePath(path)
	if err != nil {
		respondProviderError(w, err)
		return
	}
	if s.pathValidator.IsTopLevelDir(oldPath) {
		respondError(w, errors.ErrFileAccessDenied, "cannot move top-level workspace directory")
		return
	}
	unlock := s.lockManagedServiceForFile(oldPath)
	defer unlock()
	if _, gerr := s.authorizeFileMutation(mutationMoveSrc, oldPath, nil, false); gerr != nil {
		respondProviderError(w, gerr)
		return
	}

	var req MoveFileRequest
	if err := decodeJSONBody(r, &req); err != nil {
		respondError(w, errors.ErrInvalidRequest, "invalid request body")
		return
	}
	if req.Destination == "" {
		respondError(w, errors.ErrInvalidRequest, "destination required")
		return
	}

	newPath, err := s.pathValidator.ValidateWritePath(req.Destination)
	if err != nil {
		respondProviderError(w, err)
		return
	}
	if s.pathValidator.IsTopLevelDir(newPath) {
		respondError(w, errors.ErrFileAccessDenied, "cannot move into top-level workspace directory")
		return
	}
	if _, gerr := s.authorizeFileMutation(mutationMoveDst, newPath, nil, false); gerr != nil {
		respondProviderError(w, gerr)
		return
	}
	if s.isManagedYAMLFile(newPath) {
		fi, serr := os.Stat(oldPath)
		if serr != nil {
			if os.IsNotExist(serr) {
				respondError(w, errors.ErrFileNotFound, "move source file not found")
			} else {
				respondError(w, errors.ErrInvalidRequest, "cannot stat move source for managed config validation")
			}
			return
		}
		if fi.IsDir() {
			respondError(w, errors.ErrInvalidRequest, "cannot move directory onto managed config file")
			return
		}
		if fi.Size() > MaxReadFileSize {
			respondError(w, errors.ErrFileTooLarge, fmt.Sprintf("file too large to validate as managed config (max %d bytes)", MaxReadFileSize))
			return
		}
		srcBytes, rerr := os.ReadFile(oldPath)
		if rerr != nil {
			respondError(w, errors.ErrInvalidRequest, "cannot read move source for managed config validation")
			return
		}
		vErrs, verr := s.fileProvider.ValidateFile(newPath, srcBytes)
		if verr != nil {
			respondError(w, errors.ErrInternal, fmt.Sprintf("validate move target failed: %v", verr))
			return
		}
		if len(vErrs) > 0 {
			writeValidationFailure(w, vErrs)
			return
		}
	}

	if err := s.fileProvider.MoveFile(oldPath, newPath); err != nil {
		slog.Warn("move file failed", "src", path, "dst", req.Destination, "error", err)
		respondError(w, errors.ErrInternal, "failed to move file")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// handleFileHistory GET /api/files/history
func (s *Server) handleFileHistory(w http.ResponseWriter, r *http.Request) {
	if s.fileProvider == nil || s.pathValidator == nil {
		respondError(w, errors.ErrInternal, "file provider or path validator not configured")
		return
	}

	path := r.URL.Query().Get("path")
	if path == "" {
		respondError(w, errors.ErrInvalidRequest, "path parameter required")
		return
	}

	validatedPath, err := s.pathValidator.Validate(path)
	if err != nil {
		respondProviderError(w, err)
		return
	}

	versions, err := s.fileProvider.FileHistory(validatedPath)
	if err != nil {
		slog.Warn("list file history failed", "path", path, "error", err)
		respondError(w, errors.ErrFileNotFound, "file history not found")
		return
	}

	respondJSON(w, http.StatusOK, versions)
}

// handleRollbackFile POST /api/files/rollback
// REQ-2.3.1: 文件历史版本50个（数值锁定）
func (s *Server) handleRollbackFile(w http.ResponseWriter, r *http.Request) {
	if s.fileProvider == nil || s.pathValidator == nil {
		respondError(w, errors.ErrInternal, "file provider or path validator not configured")
		return
	}

	path := r.URL.Query().Get("path")
	if path == "" {
		respondError(w, errors.ErrInvalidRequest, "path parameter required")
		return
	}

	validatedPath, err := s.pathValidator.ValidateWritePath(path)
	if err != nil {
		respondProviderError(w, err)
		return
	}

	var req struct {
		Version int `json:"version"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, errors.ErrInvalidRequest, "invalid request body")
		return
	}

	if req.Version <= 0 {
		respondError(w, errors.ErrInvalidRequest, "version must be positive")
		return
	}
	if hr, ok := s.fileProvider.(historyVersionReader); ok && s.isManagedYAMLFile(validatedPath) {
		histBytes, herr := hr.ReadHistoryVersion(validatedPath, req.Version)
		if herr != nil {
			respondProviderError(w, herr)
			return
		}
		_, vErrs, verr := s.authorizeFileMutationWithErrs(mutationRollback, validatedPath, histBytes, true)
		if verr != nil {
			respondProviderError(w, verr)
			return
		}
		if len(vErrs) > 0 {
			writeValidationFailure(w, vErrs)
			return
		}
	}

	if err := s.fileProvider.RollbackFile(validatedPath, req.Version); err != nil {
		respondProviderError(w, err)
		return
	}

	respondJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleValidateFile POST /api/files/validate
// REQ-P-001, REQ-E-002: YAML校验返回行列位置信息
// D-04-002 修复：限制请求体大小防止 DoS（content 字段可为任意大小）
func (s *Server) handleValidateFile(w http.ResponseWriter, r *http.Request) {
	if s.fileProvider == nil || s.pathValidator == nil {
		respondError(w, errors.ErrInternal, "file provider or path validator not configured")
		return
	}

	// D-04-002 / D-06-1 修复：按配置上限限制请求体大小，防止超大 content 导致 OOM
	r.Body = http.MaxBytesReader(w, r.Body, s.maxUploadBytes())

	path := r.URL.Query().Get("path")

	// D-04-003 修复：非空 path 需通过 PathValidator 校验，防止路径穿越
	// （path 仅用于判断文件扩展名以选择校验方式，但仍需 baseDir 边界检查）
	validateTarget := path
	if path != "" {
		vp, err := s.pathValidator.Validate(path)
		if err != nil {
			respondProviderError(w, err)
			return
		}
		validateTarget = vp
	}

	var req ValidateFileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, errors.ErrInvalidRequest, "invalid request body")
		return
	}

	validationErrors, err := s.fileProvider.ValidateFile(validateTarget, []byte(req.Content))
	if err != nil {
		// 内部错误（如路径校验失败）
		respondError(w, errors.ErrInternal, fmt.Sprintf("validate failed: %v", err))
		return
	}
	// BUG-01 修复：ValidateFile 返回 (errs, nil) 时，应检查 errs 长度判断是否有校验错误。
	// 原代码检查 err（永远为 nil），导致所有 yaml 都返回 valid:true。
	if len(validationErrors) > 0 {
		respondJSON(w, http.StatusOK, ValidateFileResponse{
			Valid:  false,
			Errors: validationErrors,
		})
		return
	}

	respondJSON(w, http.StatusOK, ValidateFileResponse{
		Valid: true,
	})
}

// handleSnapshotFile POST /api/files/snapshot
func (s *Server) handleSnapshotFile(w http.ResponseWriter, r *http.Request) {
	if s.fileProvider == nil || s.pathValidator == nil {
		respondError(w, errors.ErrInternal, "file provider or path validator not configured")
		return
	}

	path := r.URL.Query().Get("path")
	if path == "" {
		respondError(w, errors.ErrInvalidRequest, "path parameter required")
		return
	}

	validatedPath, err := s.pathValidator.ValidateWritePath(path)
	if err != nil {
		respondProviderError(w, err)
		return
	}

	if err := s.fileProvider.SnapshotFile(validatedPath); err != nil {
		respondError(w, errors.ErrInternal, err.Error())
		return
	}

	respondJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleUploadFile POST /api/files/upload
// 通用文件上传：multipart/form-data，字段名 file
// 查询参数 path 指定目标目录（baseDir 下的相对路径或绝对路径）
// REQ-2.12.6: 上传大小限制100MB
func (s *Server) handleUploadFile(w http.ResponseWriter, r *http.Request) {
	if s.fileProvider == nil || s.pathValidator == nil {
		respondError(w, errors.ErrInternal, "file provider or path validator not configured")
		return
	}

	// 限制上传大小（D-06-1 修复：读取动态配置上限）
	maxBytes := s.maxUploadBytes()
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)

	// 目标目录
	targetDir := r.URL.Query().Get("path")
	// 空字符串表示根目录
	var validatedDir string
	if targetDir != "" {
		validatedDirTemp, err := s.pathValidator.ValidateWritePath(targetDir)
		if err != nil {
			respondProviderError(w, err)
			return
		}
		validatedDir = validatedDirTemp
	} else {
		// 根目录使用 baseDir 本身
		validatedDir = s.pathValidator.baseDir
	}

	// 解析 multipart
	// MaxBytesReader 限制了整体请求体大小，32MB 内存阈值即可
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		var maxBytesErr *http.MaxBytesError
		if stderrors.As(err, &maxBytesErr) {
			respondError(w, errors.ErrFileTooLarge, "upload exceeds maximum allowed size")
			return
		}
		respondError(w, errors.ErrInvalidRequest, "invalid multipart upload request")
		return
	}
	// D-06-3 修复：chi RequestID 中间件会浅拷贝 r，导致标准库 finishRequest 无法清理 MultipartForm 临时文件
	if r.MultipartForm != nil {
		defer func() { _ = r.MultipartForm.RemoveAll() }()
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		respondError(w, errors.ErrInvalidRequest, "missing 'file' field in multipart form")
		return
	}
	defer file.Close()

	// 校验文件名：仅允许简单文件名（不含路径分隔符、不含 ..）
	safeName := SanitizeFilename(header.Filename)
	if safeName == "" || safeName == "." || safeName == ".." || strings.ContainsAny(safeName, `/\`) {
		respondError(w, errors.ErrInvalidRequest, "invalid filename")
		return
	}

	// 组合最终路径并再次校验，确保目标仍属于可写白名单。
	destPath, err := s.pathValidator.ValidateWritePath(filepath.Join(validatedDir, safeName))
	if err != nil {
		respondProviderError(w, err)
		return
	}

	// R-002 修复：流式写入磁盘，避免 io.ReadAll 全量读入内存导致多并发上传 OOM
	// MaxBytesReader 已在请求层限制 100MB，此处再以硬上限兜底
	tmpPath := destPath + ".supd-tmp-" + randomSuffix()
	tmpFile, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		// 父目录可能不存在，先 CreateFile 的等价路径：通过 fileProvider 创建父目录
		if mkdirErr := os.MkdirAll(filepath.Dir(destPath), 0755); mkdirErr != nil {
			slog.Warn("prepare upload directory failed", "path", destPath, "error", mkdirErr)
			respondError(w, errors.ErrInternal, "failed to prepare upload directory")
			return
		}
		tmpFile, err = os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
		if err != nil {
			slog.Warn("create upload temp file failed", "path", tmpPath, "error", err)
			respondError(w, errors.ErrInternal, "failed to create upload temporary file")
			return
		}
	}

	// 流式拷贝，边写边检查总大小（MaxBytesReader 已限制请求体，此处再以 MaxUploadSize 兜底）
	written, copyErr := io.Copy(tmpFile, file)
	// WP8GAP-04：Close 前先 fsync 确保落盘
	if copyErr == nil {
		if syncErr := tmpFile.Sync(); syncErr != nil {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
			slog.Warn("fsync uploaded file failed", "path", tmpPath, "error", syncErr)
			respondError(w, errors.ErrInternal, "failed to sync uploaded file")
			return
		}
	}
	// 显式 Close 后再判断错误（写入路径 Close 错误可能意味着数据未刷盘）
	closeErr := tmpFile.Close()
	if closeErr != nil {
		os.Remove(tmpPath)
		slog.Warn("flush uploaded file failed", "path", tmpPath, "error", closeErr)
		respondError(w, errors.ErrInternal, "failed to flush uploaded file")
		return
	}
	if copyErr != nil {
		os.Remove(tmpPath)
		slog.Warn("write uploaded file failed", "path", tmpPath, "error", copyErr)
		respondError(w, errors.ErrInternal, "failed to write uploaded file")
		return
	}
	if written > maxBytes {
		os.Remove(tmpPath)
		respondError(w, errors.ErrFileTooLarge, fmt.Sprintf("uploaded file size %d exceeds limit %d", written, maxBytes))
		return
	}
	// D-04-01：受管配置文件上传校验经统一写门禁（不通过删临时文件返 422）；先限制大小防止 100MB 读入内存
	if s.isManagedYAMLFile(destPath) {
		if written > MaxReadFileSize {
			os.Remove(tmpPath)
			respondError(w, errors.ErrFileTooLarge, fmt.Sprintf("managed config file size %d exceeds validation limit %d", written, MaxReadFileSize))
			return
		}
		uploadedBytes, rerr := os.ReadFile(tmpPath)
		if rerr != nil {
			os.Remove(tmpPath)
			respondError(w, errors.ErrInternal, "failed to read uploaded file for validation")
			return
		}
		_, vErrs, verr := s.authorizeFileMutationWithErrs(mutationUpload, destPath, uploadedBytes, true)
		if verr != nil {
			os.Remove(tmpPath)
			respondProviderError(w, verr)
			return
		}
		if len(vErrs) > 0 {
			os.Remove(tmpPath)
			writeValidationFailure(w, vErrs)
			return
		}
	}

	// 原子重命名到目标路径
	if err := os.Rename(tmpPath, destPath); err != nil {
		os.Remove(tmpPath)
		slog.Warn("finalize upload failed", "path", destPath, "error", err)
		respondError(w, errors.ErrFilePermission, "failed to finalize upload")
		return
	}

	respondJSON(w, http.StatusCreated, map[string]string{
		"status": "ok",
		"path":   destPath,
	})
}

// randomSuffix 返回 8 字节十六进制随机串，用于临时文件名后缀，避免并发上传冲突
func randomSuffix() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		// 极端情况下回退到时间戳
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
