package api

import (
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/go-chi/chi/v5"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/errors"
)

// REQ-F-028~030: 运行时管理端点

// RuntimeListResponse 运行时列表响应
type RuntimeListResponse struct {
	Runtimes []RuntimeEntry `json:"runtimes"`
	Default  string         `json:"default"` // 默认值（空：不强制默认）
}

// RuntimeEntry 运行时条目
type RuntimeEntry struct {
	Alias     string `json:"alias"`
	Path      string `json:"path"`
	Source    string `json:"source"`    // builtin/config/scan
	Available bool   `json:"available"`
}

// handleListRuntimes GET /api/runtimes
// 列出所有运行时含 source 和 available
func (s *Server) handleListRuntimes(w http.ResponseWriter, r *http.Request) {
	if s.runtimeProvider == nil {
		respondError(w, errors.ErrInternal, "runtime provider not configured")
		return
	}

	runtimes := s.runtimeProvider.ListRuntimes()
	entries := make([]RuntimeEntry, 0, len(runtimes))
	for _, rt := range runtimes {
		entries = append(entries, RuntimeEntry(rt))
	}

	respondJSON(w, http.StatusOK, RuntimeListResponse{
		Runtimes: entries,
		Default:  "",
	})
}

// handleUploadRuntime POST /api/runtimes/upload
func (s *Server) handleUploadRuntime(w http.ResponseWriter, r *http.Request) {
	if s.runtimeProvider == nil {
		respondError(w, errors.ErrInternal, "runtime provider not configured")
		return
	}

	// A-12-02：在读取请求体前先快速校验 name 参数、路径安全与运行时别名格式，避免非法名称白读大请求体
	name := r.URL.Query().Get("name")
	if name == "" {
		respondError(w, errors.ErrInvalidRequest, "name parameter required")
		return
	}
	// S-03: 校验 name 防止路径穿越（绝对路径/含 / 或 ..）
	safeName := SanitizeFilename(name)
	if safeName == "" || safeName == "." || safeName == ".." || safeName != name {
		respondError(w, errors.ErrInvalidRequest, "invalid runtime name: must be a simple filename without path separators")
		return
	}
	if err := config.ValidateRuntimeAlias("name", safeName); err != nil {
		respondError(w, errors.ErrInvalidRequest, err.Error())
		return
	}

	// D-06-002 / D-06-1 修复：统一通过 maxUploadBytes() 动态读取配置上限（默认 100MB）
	maxBytes := s.maxUploadBytes()
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)

	data, err := io.ReadAll(r.Body)
	if err != nil {
		// D-06-002 修复：区分 MaxBytesError(413) 与网络中断/读取错误(400)
		var maxErr *http.MaxBytesError
		if stderrors.As(err, &maxErr) {
			respondError(w, errors.ErrFileTooLarge, "request body too large")
			return
		}
		respondError(w, errors.ErrInvalidRequest, "failed to read request body")
		return
	}

	if err := s.runtimeProvider.UploadRuntime(safeName, data); err != nil {
		// 保留 provider 返回的错误码（分类失败为 INVALID_REQUEST=400，避免降级为 500）
		respondProviderError(w, err)
		return
	}

	respondJSON(w, http.StatusCreated, map[string]string{"status": "ok"})
}

// handleDeleteRuntime DELETE /api/runtimes/{name}
func (s *Server) handleDeleteRuntime(w http.ResponseWriter, r *http.Request) {
	if s.runtimeProvider == nil {
		respondError(w, errors.ErrInternal, "runtime provider not configured")
		return
	}

	name := chi.URLParam(r, "name")
	// S-03: 校验 name 防止路径穿越
	safeName := SanitizeFilename(name)
	if safeName == "" || safeName == "." || safeName == ".." || safeName != name {
		respondError(w, errors.ErrInvalidRequest, "invalid runtime name: must be a simple filename without path separators")
		return
	}

	if err := s.runtimeProvider.DeleteRuntime(safeName); err != nil {
		// C-02-1 修复：不存在返回 404 FILE_NOT_FOUND 且不泄露服务端绝对路径
		if stderrors.Is(err, os.ErrNotExist) {
			respondError(w, errors.ErrFileNotFound, fmt.Sprintf("runtime %s not found", safeName))
			return
		}
		respondProviderError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
