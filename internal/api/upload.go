package api

import (
	stderrors "errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"log/slog"
	"strings"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/errors"
)

// MaxUploadSize 上传大小限制 100MB（数值锁定，复用 config.DefaultMaxUploadSizeMB，WP8GAP-06）
// REQ-C-009: 上传大小限制100MB
const MaxUploadSize = config.DefaultMaxUploadSizeMB * 1024 * 1024 // 100MB

// UploadResult 上传校验结果
type UploadResult struct {
	File     multipart.File
	Filename string
	Size     int64
	Header   *multipart.FileHeader
}

// ValidateUpload 校验上传文件
// REQ-E-006: 上传文件安全（大小限制+类型检查+路径校验）
// REQ-C-009: 数值锁定100MB
// H-02-002/D-06-001 修复：第一个参数必须传 ResponseWriter，
// 以便超限时 MaxBytesReader 能正确触发 413 响应并关闭连接
func ValidateUpload(w http.ResponseWriter, r *http.Request, maxUploadMB int) (*UploadResult, error) {
	// 1. 限制请求体大小（在ParseMultipartForm之前）
	maxBytes := int64(maxUploadMB) * 1024 * 1024
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)

	// 2. 解析 multipart form（G-04-001 修复：内存阈值上限 32MB，超出自动落盘临时文件避免 OOM）
	const multipartMemLimit int64 = 32 << 20
	parseMem := maxBytes
	if parseMem > multipartMemLimit {
		parseMem = multipartMemLimit
	}
	if err := r.ParseMultipartForm(parseMem); err != nil {
		var maxErr *http.MaxBytesError
		if stderrors.As(err, &maxErr) {
			return nil, errors.NewServiceError(errors.ErrFileTooLarge,
				fmt.Sprintf("upload exceeds size limit of %d MB", maxUploadMB))
		}
		return nil, errors.NewServiceError(errors.ErrInvalidRequest,
			fmt.Sprintf("parse upload form: %v", err))
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		if stderrors.Is(err, http.ErrMissingFile) {
			return nil, errors.NewServiceError(errors.ErrInvalidRequest, "upload requires a 'file' field")
		}
		return nil, errors.NewServiceError(errors.ErrInvalidRequest,
			fmt.Sprintf("read upload file: %v", err))
	}

	// 3. 清理文件名
	filename := SanitizeFilename(header.Filename)
	if filename == "" || filename == "." {
		// I-03-002 修复：Close 错误记录日志，便于诊断资源清理失败
		if err := file.Close(); err != nil {
			slog.Warn("close upload file failed", "filename", header.Filename, "error", err)
		}
		return nil, errors.NewServiceError(errors.ErrInvalidRequest,
			"invalid filename after sanitization")
	}

	// 4. H-03-001 修复：仅拒绝独立 ".." 路径段，允许合法文件名（如 a..b.yaml）
	if filename == ".." || strings.ContainsAny(filename, `/\`) {
		// I-03-002 修复：Close 错误记录日志，便于诊断资源清理失败
		if err := file.Close(); err != nil {
			slog.Warn("close upload file failed", "filename", header.Filename, "error", err)
		}
		return nil, errors.NewServiceError(errors.ErrFileAccessDenied,
			fmt.Sprintf("invalid filename: %s", header.Filename))
	}

	// 5. 获取实际文件大小（G-04-001 修复：优先流式计数 + Seek 复用 multipart.File，避免 100MB 全量读入内存）
	size := header.Size
	if size <= 0 {
		lr := io.LimitReader(file, maxBytes+1)
		n, copyErr := io.Copy(io.Discard, lr)
		if copyErr != nil && !stderrors.Is(copyErr, io.EOF) {
			if err := file.Close(); err != nil {
				slog.Warn("close upload file failed", "filename", header.Filename, "error", err)
			}
			return nil, errors.NewServiceError(errors.ErrInternal,
				fmt.Sprintf("read file content: %v", copyErr))
		}
		if _, seekErr := file.Seek(0, io.SeekStart); seekErr != nil {
			if err := file.Close(); err != nil {
				slog.Warn("close upload file failed", "filename", header.Filename, "error", err)
			}
			return nil, errors.NewServiceError(errors.ErrInternal,
				fmt.Sprintf("rewind upload file: %v", seekErr))
		}
		size = n
		header.Size = size
	}

	// 6. 再次校验大小（O-05-001 修复：报错信息使用实际配置上限）
	effectiveLimit := int64(MaxUploadSize)
	if maxBytes > 0 && maxBytes < effectiveLimit {
		effectiveLimit = maxBytes
	}
	if size > effectiveLimit {
		// I-03-002 修复：Close 错误记录日志，便于诊断资源清理失败
		if err := file.Close(); err != nil {
			slog.Warn("close upload file failed", "filename", header.Filename, "error", err)
		}
		return nil, errors.NewServiceError(errors.ErrFileTooLarge,
			fmt.Sprintf("file size %d bytes exceeds limit %d bytes", size, effectiveLimit))
	}

	return &UploadResult{
		File:     file,
		Filename: filename,
		Size:     size,
		Header:   header,
	}, nil
}

// ValidateUploadedFilename 校验上传后的目标文件路径是否安全
// REQ-E-006: 上传后存储路径必须在白名单目录下
func ValidateUploadedFilename(baseDir, filename string) (string, error) {
	safeName := SanitizeFilename(filename)
	if safeName == "" {
		return "", errors.NewServiceError(errors.ErrInvalidRequest,
			"invalid filename after sanitization")
	}

	targetPath := filepath.Join(baseDir, safeName)

	// 确保最终路径在 baseDir 下
	if !IsPathInBase(targetPath, baseDir) {
		return "", errors.NewServiceError(errors.ErrFileAccessDenied,
			fmt.Sprintf("resolved path is outside allowed directory: %s", targetPath))
	}

	return targetPath, nil
}
