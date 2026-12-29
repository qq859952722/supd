package api

import (
	"context"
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

	"github.com/go-chi/chi/v5"

	"github.com/supdorg/supd/internal/archive"
	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/errors"
)

// REQ-F-014~024: 扩展 CRUD + 详情 + 运行端点

// ExtensionSummary 扩展列表项
// REQ-2.2.14: 扩展列表展示含状态、运行历史、触发时机
type ExtensionSummary struct {
	Name         string `json:"name"`
	Version      string `json:"version"`
	Description  string `json:"description,omitempty"`
	Enabled      bool   `json:"enabled"`
	DisplayState string `json:"display_state"`
	TriggerType  string `json:"trigger_type"`
	Service      string `json:"service,omitempty"`
	RunCount     int    `json:"run_count"`
	SuccessCount int    `json:"success_count"`
	FailCount    int    `json:"fail_count"`
	LastRunAt    string `json:"last_run_at,omitempty"`
	LastStatus   string `json:"last_status,omitempty"`
	// 完整触发器配置，便于前端展示所有触发条件（on_demand/on_schedule/service_lifecycle/supd_lifecycle）
	Triggers *config.Triggers `json:"triggers,omitempty"`
	// 动作列表，便于前端展示可执行的操作按钮
	Actions []config.Action `json:"actions,omitempty"`
	// 并发策略
	Concurrency string `json:"concurrency,omitempty"`
	// 运行时和入口（便于前端快速识别扩展用途）
	Runtime string `json:"runtime,omitempty"`
	Entry   string `json:"entry,omitempty"`
	EnvPath string `json:"env_path,omitempty"`
	// ConfigErrors 配置错误列表（meta.yaml 解析失败或 trigger.action 引用不存在时填充）
	// R-06 修复：暴露给前端用于在列表显示错误诊断图标，避免"扩展消失且无提示"
	ConfigErrors []string `json:"config_errors,omitempty"`
}

// ExtensionDetail 扩展详情
type ExtensionDetail struct {
	Name         string                `json:"name"`
	Version      string                `json:"version"`
	Description  string                `json:"description,omitempty"`
	Enabled      bool                  `json:"enabled"`
	Config       *config.ExtensionMeta `json:"config,omitempty"`
	DisplayState string                `json:"display_state"`
	TriggerType  string                `json:"trigger_type,omitempty"`
	Concurrency  string                `json:"concurrency,omitempty"`
	RunCount     int                   `json:"run_count"`
	SuccessCount int                   `json:"success_count"`
	FailCount    int                   `json:"fail_count"`
	Actions      []config.Action       `json:"actions,omitempty"`
	ConfigErrors []string              `json:"config_errors,omitempty"`
	ConfigPath   string                `json:"config_path,omitempty"`
	EnvPath      string                `json:"env_path,omitempty"`
	Service      string                `json:"service,omitempty"`
}

// RunExtensionRequest POST /api/extensions/{name}/run body
// N-03-01 修复：支持 dry_run 字段（REQ-F-037 A.2）
// Env 字段：运行时临时环境变量（仅本次执行，不持久化到 env.yaml）
type RunExtensionRequest struct {
	Action         string            `json:"action"`
	DryRun         bool              `json:"dry_run,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
}

// ExtensionImportPreviewResponse 扩展导入预览响应（§2.12.5 两阶段导入）
type ExtensionImportPreviewResponse struct {
	Name        string `json:"name"`                    // 包内扩展名
	ArchiveVer  string `json:"archive_version"`         // 压缩包内版本
	LocalVer    string `json:"local_version,omitempty"` // 本地已有版本
	ExistsLocal bool   `json:"exists_local"`            // 本地是否已存在
	Service     string `json:"service,omitempty"`       // 关联的服务名（服务级扩展）
}

// handleListExtensions GET /api/extensions
func (s *Server) handleListExtensions(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	exts := s.extProvider.ListExtensions()
	summaries := make([]ExtensionSummary, 0, len(exts))
	for _, ext := range exts {
		if q != "" {
			if !strings.Contains(strings.ToLower(ext.Name), q) &&
				!strings.Contains(strings.ToLower(ext.Description), q) &&
				!strings.Contains(strings.ToLower(ext.Service), q) {
				continue
			}
		}
		summary := ExtensionSummary{
			Name:         ext.Name,
			Version:      ext.Version,
			Description:  ext.Description,
			Enabled:      ext.Enabled,
			DisplayState: ext.DisplayState,
			TriggerType:  ext.TriggerType,
			Service:      ext.Service,
			RunCount:     ext.RunCount,
			SuccessCount: ext.SuccessCount,
			FailCount:    ext.FailCount,
			LastRunAt:    ext.LastRunAt,
			LastStatus:   ext.LastStatus,
			EnvPath:      s.stripWorkdirPrefix(ext.EnvPath),
			ConfigErrors: ext.ConfigErrors,
		}
		// D-05-001 设计说明：当 ext.Meta 为 nil（meta.yaml 解析失败）时，
		// Triggers/Actions/Concurrency/Runtime/Entry 等可选字段保持零值并按 omitted 省略。
		// R-06 修复：ConfigErrors 已在上方赋值，列表与详情均可查看错误诊断；
		// ExtensionSummary 仍不混入完整 Meta，保持响应体精简。
		if ext.Meta != nil {
			summary.Triggers = &ext.Meta.Triggers
			summary.Actions = ext.Meta.Actions
			summary.Concurrency = ext.Meta.Concurrency
			summary.Runtime = ext.Meta.Runtime
			summary.Entry = ext.Meta.Entry
		}
		summaries = append(summaries, summary)
	}

	respondJSON(w, http.StatusOK, summaries)
}

// requireValidExtName 统一校验路由参数中的扩展/服务名格式（WP8GAP-08），非法格式返回 400。
func requireValidExtName(w http.ResponseWriter, name, label string) bool {
	if !isValidServiceName(name) {
		respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("invalid %s name %q", label, name))
		return false
	}
	return true
}

// handleGetExtension GET /api/extensions/{name}
func (s *Server) handleGetExtension(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	name := chi.URLParam(r, "name")
	if !requireValidExtName(w, name, "extension") {
		return
	}
	serviceQuery := strings.TrimSpace(r.URL.Query().Get("service"))
	var (
		ext *ExtensionInfo
		ok  bool
	)
	if serviceQuery != "" {
		ext, ok = s.extProvider.GetExtensionForService(serviceQuery, name)
	} else {
		ext, ok = s.extProvider.GetExtension(name)
	}
	if !ok {
		respondError(w, errors.ErrExtensionNotFound, "extension not found")
		return
	}

	// env.yaml 不存在时，从 config_path 推导正确路径（meta.yaml → env.yaml）
	// 确保服务级扩展也能返回正确的 env_path，而非回退到全局路径
	configPath := s.stripWorkdirPrefix(ext.ConfigPath)
	envPath := s.stripWorkdirPrefix(ext.EnvPath)
	if envPath == "" && configPath != "" {
		envPath = config.ExtensionEnvPath(configPath)
	}

	detail := ExtensionDetail{
		Name:         ext.Name,
		Version:      ext.Version,
		Description:  ext.Description,
		Enabled:      ext.Enabled,
		Config:       ext.Meta,
		DisplayState: ext.DisplayState,
		TriggerType:  ext.TriggerType,
		RunCount:     ext.RunCount,
		SuccessCount: ext.SuccessCount,
		FailCount:    ext.FailCount,
		ConfigPath:   configPath,
		EnvPath:      envPath,
		Service:      ext.Service,
		ConfigErrors: ext.ConfigErrors,
	}
	// D-05-004 修复：ext.Meta 可能为 nil，访问 Concurrency/Actions 前需检查
	if ext.Meta != nil {
		detail.Concurrency = ext.Meta.Concurrency
		detail.Actions = ext.Meta.Actions
	}

	respondJSON(w, http.StatusOK, detail)
}

// handleCreateExtension POST /api/extensions
func (s *Server) handleCreateExtension(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	var meta config.ExtensionMeta
	rawBody, err := decodeJSONBodyWithRaw(r, &meta)
	if err != nil {
		respondError(w, errors.ErrInvalidRequest, err.Error())
		return
	}

	if err := config.ApplyTimeoutPresenceJSON(rawBody, &meta); err != nil {
		respondError(w, errors.ErrServiceConfigInvalid, err.Error())
		return
	}
	config.SetExtensionDefaults(&meta)
	if err := config.ValidateExtension(&meta); err != nil {
		respondError(w, errors.ErrServiceConfigInvalid, err.Error())
		return
	}
	if err := config.ValidateExtensionForScope(&meta, false); err != nil {
		respondError(w, errors.ErrServiceConfigInvalid, err.Error())
		return
	}

	if err := s.extProvider.CreateExtension(&meta, ""); err != nil {
		respondProviderError(w, err)
		return
	}

	respondJSON(w, http.StatusCreated, ExtensionDetail{
		Name:         meta.Name,
		Version:      meta.Version,
		Description:  meta.Description,
		Enabled:      meta.IsEnabled(),
		Config:       &meta,
		DisplayState: string(getDisplayStateFromMeta(&meta)),
	})
}

// handleUpdateExtension PUT /api/extensions/{name}
// F-01-001 修复：支持部分更新（如仅切换 enabled 状态）
// 当请求体中 name 为空时，视为部分更新：加载现有配置，仅合并请求中提供的字段
func (s *Server) handleUpdateExtension(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	name := chi.URLParam(r, "name")
	if !requireValidExtName(w, name, "extension") {
		return
	}
	serviceQuery := strings.TrimSpace(r.URL.Query().Get("service"))

	// D-07-001 修复：先读取原始请求体，部分更新时深拷贝现有配置并叠加全部传入字段后校验；超限返回 413
	r.Body = http.MaxBytesReader(w, r.Body, settingsMaxBodyBytes)
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if stderrors.As(err, &maxErr) {
			respondError(w, errors.ErrFileTooLarge, "request body too large")
			return
		}
		respondError(w, errors.ErrInvalidRequest, "failed to read request body: "+err.Error())
		return
	}
	var meta config.ExtensionMeta
	if err := json.Unmarshal(rawBody, &meta); err != nil {
		respondError(w, errors.ErrInvalidRequest, err.Error())
		return
	}

	// E-EX-01 防护：未指定 ?service= 时禁止经全局端点误改服务级扩展
	if serviceQuery == "" {
		if existing, ok := s.extProvider.GetExtension(name); ok && existing.Service != "" {
			respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("extension %s belongs to service %s; specify ?service=%s or use /api/services/%s/extensions/%s", name, existing.Service, existing.Service, existing.Service, name))
			return
		}
	}

	// F-01-001 / D-07-001: 部分更新检测 — 请求体未提供 name 时，在现有配置克隆上叠加全部请求字段
	if meta.Name == "" {
		var (
			existing *ExtensionInfo
			ok       bool
		)
		if serviceQuery != "" {
			existing, ok = s.extProvider.GetExtensionForService(serviceQuery, name)
		} else {
			existing, ok = s.extProvider.GetExtension(name)
		}
		if !ok {
			respondError(w, errors.ErrExtensionNotFound, "extension not found")
			return
		}
		if existing.Meta == nil {
			respondError(w, errors.ErrServiceConfigInvalid, "extension metadata is corrupted or unavailable; use full update to repair meta.yaml")
			return
		}
		// R-1 修复：通过 JSON 往返深拷贝 existing.Meta，避免 json.Unmarshal 浅拷贝原地篡改共享切片/指针
		var merged config.ExtensionMeta
		baseBytes, merr := json.Marshal(existing.Meta)
		if merr != nil {
			respondError(w, errors.ErrInternal, "failed to clone existing extension metadata")
			return
		}
		if uerr := json.Unmarshal(baseBytes, &merged); uerr != nil {
			respondError(w, errors.ErrInternal, "failed to clone existing extension metadata")
			return
		}
		if err := json.Unmarshal(rawBody, &merged); err != nil {
			respondError(w, errors.ErrInvalidRequest, err.Error())
			return
		}
		// 保留 TimeoutOmitted 语义：该字段带 json:"-"，未显式传 timeout_seconds 时继承原值，避免硬上限下调误拒部分更新；
		// 显式传入 timeout_seconds: 0 时直接拒绝（E-01 / K-02-1）。
		var rawFields map[string]json.RawMessage
		if err := json.Unmarshal(rawBody, &rawFields); err == nil {
			if _, hasTimeout := rawFields["timeout_seconds"]; !hasTimeout {
				merged.TimeoutOmitted = existing.Meta.TimeoutOmitted
			} else if err := config.ApplyTimeoutPresenceJSON(rawBody, &merged); err != nil {
				respondError(w, errors.ErrServiceConfigInvalid, err.Error())
				return
			}
		}
		merged.Name = existing.Meta.Name
		meta = merged
		if err := config.ValidateExtension(&meta); err != nil {
			respondError(w, errors.ErrServiceConfigInvalid, err.Error())
			return
		}
		if err := config.ValidateExtensionForScope(&meta, existing.Service != ""); err != nil {
			respondError(w, errors.ErrServiceConfigInvalid, err.Error())
			return
		}
	} else {
		// 完整更新：校验路径名与请求体 name 一致，走正常校验流程
		if meta.Name != name {
			respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("extension name mismatch: path %q vs body %q", name, meta.Name))
			return
		}
		if err := config.ApplyTimeoutPresenceJSON(rawBody, &meta); err != nil {
			respondError(w, errors.ErrServiceConfigInvalid, err.Error())
			return
		}
		config.SetExtensionDefaults(&meta)
		if err := config.ValidateExtension(&meta); err != nil {
			respondError(w, errors.ErrServiceConfigInvalid, err.Error())
			return
		}
		if err := config.ValidateExtensionForScope(&meta, serviceQuery != ""); err != nil {
			respondError(w, errors.ErrServiceConfigInvalid, err.Error())
			return
		}
	}

	if err := s.extProvider.UpdateExtension(name, &meta, serviceQuery); err != nil {
		respondProviderError(w, err)
		return
	}

	respondJSON(w, http.StatusOK, ExtensionDetail{
		Name:         meta.Name,
		Version:      meta.Version,
		Description:  meta.Description,
		Enabled:      meta.IsEnabled(),
		Config:       &meta,
		DisplayState: string(getDisplayStateFromMeta(&meta)),
	})
}

// handleDeleteExtension DELETE /api/extensions/{name}
// REQ-F-014: 扩展不能运行中，否则409
func (s *Server) handleDeleteExtension(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	name := chi.URLParam(r, "name")
	if !requireValidExtName(w, name, "extension") {
		return
	}
	serviceQuery := strings.TrimSpace(r.URL.Query().Get("service"))
	if serviceQuery == "" {
		if existing, ok := s.extProvider.GetExtension(name); ok && existing.Service != "" {
			respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("extension %s belongs to service %s; specify ?service=%s", name, existing.Service, existing.Service))
			return
		}
	}

	// D-07-2 修复：规格 §2.6.5 要求运行中的扩展不可删除，返回 409
	if s.isExtensionRunning(name, serviceQuery) {
		respondError(w, errors.ErrServiceRunning, fmt.Sprintf("extension %s is currently running and cannot be deleted", name))
		return
	}

	if err := s.extProvider.DeleteExtension(name, serviceQuery); err != nil {
		// N-03-DELETE-404 修复：provider 返回 ErrExtensionNotFound 时映射为 404
		respondProviderError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// handleSaveExtensionEnv PUT /api/extensions/{name}/env
func (s *Server) handleSaveExtensionEnv(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	name := chi.URLParam(r, "name")
	if !requireValidExtName(w, name, "extension") {
		return
	}
	serviceQuery := strings.TrimSpace(r.URL.Query().Get("service"))
	if serviceQuery == "" {
		if existing, ok := s.extProvider.GetExtension(name); ok && existing.Service != "" {
			respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("extension %s belongs to service %s; specify ?service=%s", name, existing.Service, existing.Service))
			return
		}
	}

	var envFile config.EnvFile
	if err := decodeJSONBody(r, &envFile); err != nil {
		respondError(w, errors.ErrInvalidRequest, err.Error())
		return
	}
	if envFile.Env == nil {
		envFile.Env = make(map[string]config.EnvVar)
	}
	if err := config.ValidateEnv(&envFile); err != nil {
		respondError(w, errors.ErrInvalidRequest, err.Error())
		return
	}

	if err := s.extProvider.SaveExtensionEnv(name, &envFile, serviceQuery); err != nil {
		respondProviderError(w, err)
		return
	}

	respondJSON(w, http.StatusOK, envFile)
}

// handleRunExtension POST /api/extensions/{name}/run
func (s *Server) handleRunExtension(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	name := chi.URLParam(r, "name")
	if !requireValidExtName(w, name, "extension") {
		return
	}
	serviceQuery := strings.TrimSpace(r.URL.Query().Get("service"))

	// N-03-001 / E-EX-01 修复：先校验存在性与作用域，防止全局端点误触发服务级扩展
	var (
		info *ExtensionInfo
		ok   bool
	)
	if serviceQuery != "" {
		info, ok = s.extProvider.GetExtensionForService(serviceQuery, name)
	} else {
		info, ok = s.extProvider.GetExtension(name)
		if ok && info.Service != "" {
			respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("extension %s belongs to service %s; specify ?service=%s or use /api/services/%s/extensions/%s/run", name, info.Service, info.Service, info.Service, name))
			return
		}
	}
	if !ok {
		respondError(w, errors.ErrExtensionNotFound, fmt.Sprintf("extension %s not found", name))
		return
	}

	var req RunExtensionRequest
	// N-01-001 修复：RunExtension 允许空 body（用户可使用默认 action 运行）
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !stderrors.Is(err, io.EOF) {
		respondError(w, errors.ErrInvalidRequest, "invalid request body")
		return
	}

	// dry_run 支持通过 query string 传递（规格 §2.2.16）：?dry_run=true
	if q := r.URL.Query().Get("dry_run"); q == "true" || q == "1" {
		req.DryRun = true
	}

	// N-03-002 修复：原 FindActionByID 在 actionID 不存在时静默回退到第一个 action，
	// 用户传入错误的 actionID 也会执行默认 action，违反"明确错误"原则。
	// 修复：若用户显式提供 actionID 且扩展中不存在该 action，返回 400 INVALID_REQUEST。
	// N-03-01 修复：meta.yaml 缺失或校验失败时明确返回 400，避免以 HTTP 200 返回 EXTENSION_FAILED
	if info == nil || info.Meta == nil {
		respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("extension %s has invalid or missing meta.yaml", name))
		return
	}
	if req.Action != "" {
		found := false
		for _, a := range info.Meta.Actions {
			if a.ID == req.Action {
				found = true
				break
			}
		}
		if !found {
			respondFieldErrors(w, errors.ErrInvalidRequest,
				fmt.Sprintf("action %q not found in extension %s", req.Action, name),
				errors.FieldError{Field: "action", Message: fmt.Sprintf("unknown action: %s", req.Action)})
			return
		}
	}

	runCtx, errMsg := s.buildRunContextWithTimeout(r, req.TimeoutSeconds)
	if errMsg != "" {
		respondError(w, errors.ErrInvalidRequest, errMsg)
		return
	}
	result, err := s.extProvider.RunExtension(runCtx, name, req.Action, serviceQuery, req.DryRun, req.Env)
	if err != nil {
		var se *errors.ServiceError
		if stderrors.As(err, &se) {
			respondProviderError(w, err)
			return
		}
		respondError(w, errors.ErrExtensionFailed, err.Error())
		return
	}

	respondJSON(w, http.StatusOK, result)
}

// handleGetExtensionStatus GET /api/extensions/{name}/status
func (s *Server) handleGetExtensionStatus(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	name := chi.URLParam(r, "name")
	if !requireValidExtName(w, name, "extension") {
		return
	}
	serviceQuery := strings.TrimSpace(r.URL.Query().Get("service"))

	status, err := s.extProvider.GetExtensionStatus(name, serviceQuery)
	if err != nil {
		respondProviderError(w, err)
		return
	}

	respondJSON(w, http.StatusOK, status)
}

// handleExportExtension GET /api/extensions/{name}/export
// 导出整个扩展目录为 tar.gz
func (s *Server) handleExportExtension(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	name := chi.URLParam(r, "name")
	if !requireValidExtName(w, name, "extension") {
		return
	}
	serviceQuery := strings.TrimSpace(r.URL.Query().Get("service"))

	var (
		info *ExtensionInfo
		ok   bool
	)
	if serviceQuery != "" {
		info, ok = s.extProvider.GetExtensionForService(serviceQuery, name)
	} else {
		info, ok = s.extProvider.GetExtension(name)
	}
	if !ok {
		respondError(w, errors.ErrExtensionNotFound, fmt.Sprintf("extension %s not found", name))
		return
	}

	// 从 ConfigPath 推导扩展目录
	extDir := filepath.Dir(info.ConfigPath)
	if _, err := os.Stat(extDir); os.IsNotExist(err) {
		respondError(w, errors.ErrExtensionNotFound, fmt.Sprintf("extension directory %s not found", extDir))
		return
	}

	// entry 以扩展自身目录为解析根（与运行期工作目录一致）
	if err := validateExtensionForExport(extDir, info.ConfigPath, extDir, extDir); err != nil {
		respondError(w, errors.ErrServiceConfigInvalid, fmt.Sprintf("extension export validation failed: %v", err))
		return
	}

	// X-08 修复：先打包到临时文件，成功后再设置 200 响应头流式输出，避免打包失败时客户端收到残缺 gzip
	tmpArchive, err := os.CreateTemp("", "supd-ext-export-*.tar.gz")
	if err != nil {
		slog.Error("创建扩展导出临时文件失败", "name", name, "error", err)
		respondError(w, errors.ErrInternal, "failed to prepare extension export archive")
		return
	}
	tmpPath := tmpArchive.Name()
	defer os.Remove(tmpPath)

	if err := archive.PackExtensionDir(extDir, tmpArchive); err != nil {
		_ = tmpArchive.Close()
		slog.Error("导出扩展失败", "name", name, "error", err)
		respondError(w, errors.ErrInternal, "failed to pack extension archive")
		return
	}
	if _, err := tmpArchive.Seek(0, io.SeekStart); err != nil {
		_ = tmpArchive.Close()
		respondError(w, errors.ErrInternal, "failed to read extension export archive")
		return
	}
	// D-06-02 / R-N7: 扩展导出文件名与服务导出及规格 §2.12.1 对齐（附带 -v<version>）。
	exportFilename := name + ".tar.gz"
	if info.Meta != nil && info.Meta.Version != "" {
		exportFilename = fmt.Sprintf("%s-v%s.tar.gz", name, info.Meta.Version)
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s", exportFilename))
	_, _ = io.Copy(w, tmpArchive)
	_ = tmpArchive.Close()
}

func validateExtensionForExport(extDir, metaPath, entryRoot, finalExtDir string) error {
	meta, err := config.LoadExtension(metaPath)
	if err != nil {
		return fmt.Errorf("load meta.yaml: %w", err)
	}
	// entry 以扩展自身目录为解析根（entryRoot == 当前 staging 或真实扩展目录）
	entryPath := config.ResolvePath(entryRoot, meta.Entry)
	// 扩展单独导入时 staging 目录并不位于最终层级。若 entry 为指向最终目录内的绝对路径，
	// 将最终路径映射回 staging；相对路径（已基于当前扩展目录解析）无需映射。
	if finalExtDir != "" {
		if rel, relErr := filepath.Rel(finalExtDir, entryPath); relErr == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			entryPath = filepath.Join(extDir, rel)
		}
	}
	info, err := os.Stat(entryPath)
	if err != nil {
		return fmt.Errorf("entry file %s: %w", meta.Entry, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("entry is not a regular file: %s", meta.Entry)
	}
	if envPath := filepath.Join(extDir, "env.yaml"); true {
		if _, err := os.Stat(envPath); err == nil {
			var env config.EnvFile
			data, readErr := os.ReadFile(envPath)
			if readErr != nil {
				return fmt.Errorf("read env.yaml: %w", readErr)
			}
			if err := config.StrictUnmarshal(data, &env, config.DefaultSafeYAMLOptions); err != nil {
				return fmt.Errorf("parse env.yaml: %w", err)
			}
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("stat env.yaml: %w", err)
		}
	}
	return nil
}

// handleImportExtension POST /api/extensions/import
// §2.12.5 两阶段导入-预览：接收 .tar.gz，提取 meta.yaml，返回版本对比信息
func (s *Server) handleImportExtension(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	maxSize := s.maxUploadBytes()
	r.Body = http.MaxBytesReader(w, r.Body, maxSize)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		var maxBytesErr *http.MaxBytesError
		if stderrors.As(err, &maxBytesErr) {
			respondError(w, errors.ErrFileTooLarge, "upload exceeds maximum size limit")
		} else {
			respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("invalid multipart upload: %v", err))
		}
		return
	}
	if r.MultipartForm != nil {
		defer func() { _ = r.MultipartForm.RemoveAll() }()
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		respondError(w, errors.ErrInvalidRequest, "missing file in request")
		return
	}
	defer file.Close()

	// 从压缩包提取 meta.yaml / meta.yml（basename 匹配，可能含子目录下的清单文件）
	fileContents, err := archive.FileContentFromArchive(file, config.ExtensionMetaFileNames)
	if err != nil {
		respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("invalid archive: %v", err))
		return
	}

	// 取顶层 meta.yaml / meta.yml（路径深度最浅优先；同深度 meta.yaml 优先于 meta.yml，字典序兜底消非确定性）
	primaryMeta := config.ExtensionMetaFileNames[0]
	var metaData []byte
	var bestPath string
	minDepth := 9999
	for path, data := range fileContents {
		clean := filepath.Clean(path)
		depth := strings.Count(clean, string(os.PathSeparator))
		base := filepath.Base(clean)
		bestBase := filepath.Base(bestPath)
		better := false
		if depth < minDepth {
			better = true
		} else if depth == minDepth {
			if base == primaryMeta && bestBase != primaryMeta {
				better = true
			} else if base == bestBase && clean < bestPath {
				better = true
			}
		}
		if better {
			minDepth = depth
			bestPath = clean
			metaData = data
		}
	}
	if metaData == nil {
		respondError(w, errors.ErrInvalidRequest, "meta.yaml not found in archive")
		return
	}

	var meta config.ExtensionMeta
	if err := config.SafeUnmarshal(metaData, &meta, config.DefaultSafeYAMLOptions); err != nil {
		respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("invalid meta.yaml: %v", err))
		return
	}
	if err := config.ApplyTimeoutPresenceYAML(metaData, &meta); err != nil {
		respondError(w, errors.ErrServiceConfigInvalid, fmt.Sprintf("meta.yaml validation failed: %v", err))
		return
	}
	config.SetExtensionDefaults(&meta)
	if err := config.ValidateExtension(&meta); err != nil {
		respondError(w, errors.ErrServiceConfigInvalid, fmt.Sprintf("meta.yaml validation failed: %v", err))
		return
	}

	resp := ExtensionImportPreviewResponse{
		Name:       meta.Name,
		ArchiveVer: meta.Version,
	}
	if existing, ok := s.extProvider.GetExtension(meta.Name); ok {
		resp.ExistsLocal = true
		resp.LocalVer = existing.Version
	}

	respondJSON(w, http.StatusOK, resp)
}

// handleImportExtensionConfirm POST /api/extensions/import/confirm
// §2.12.5 两阶段导入-确认：接收 .tar.gz 二次上传，备份现有目录，原子解压覆盖，触发热重载
func (s *Server) handleImportExtensionConfirm(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	maxSize := s.maxUploadBytes()
	r.Body = http.MaxBytesReader(w, r.Body, maxSize)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		var maxBytesErr *http.MaxBytesError
		if stderrors.As(err, &maxBytesErr) {
			respondError(w, errors.ErrFileTooLarge, "upload exceeds maximum size limit")
		} else {
			respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("invalid multipart upload: %v", err))
		}
		return
	}
	if r.MultipartForm != nil {
		defer func() { _ = r.MultipartForm.RemoveAll() }()
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		respondError(w, errors.ErrInvalidRequest, "missing file in request")
		return
	}
	defer file.Close()

	name := r.FormValue("name")
	if name == "" {
		respondFieldErrors(w, errors.ErrInvalidRequest, "name is required",
			errors.FieldError{Field: "name", Message: "extension name is required"})
		return
	}
	service := r.FormValue("service")

	// 安全校验扩展名（防路径穿越）— 扩展名格式与服务名一致 ^[a-z][a-z0-9-]*$
	safeName := SanitizeFilename(name)
	if safeName != name || !isValidServiceName(name) {
		respondFieldErrors(w, errors.ErrInvalidRequest, "invalid extension name",
			errors.FieldError{Field: "name", Message: "name must match ^[a-z][a-z0-9-]*$"})
		return
	}

	// 确定目标目录
	var baseDir string
	if s.pathValidator != nil {
		baseDir = s.pathValidator.baseDir
	} else {
		baseDir = "/etc/supd/"
	}

	var targetDir string
	if service != "" {
		if !isValidServiceName(service) {
			respondError(w, errors.ErrInvalidRequest, "invalid service name")
			return
		}
		targetDir = filepath.Join(baseDir, "services", service, "extensions", name)
	} else {
		targetDir = filepath.Join(baseDir, "extensions", name)
	}

	// 防御性前缀检查（name/service 已通过 isValidServiceName 校验，此为纵深防御）
	if !strings.HasPrefix(filepath.Clean(targetDir), filepath.Clean(baseDir)) {
		respondError(w, errors.ErrFileAccessDenied, "invalid target directory")
		return
	}

	// D-06-03: 按目标目录加锁，防止并发导入同名扩展导致目录损坏/数据丢失
	// 锁覆盖备份-创建-解包-回滚全过程；不同扩展互不阻塞
	unlockImport := acquireImportLock(targetDir)
	defer unlockImport()

	backupDir, err := executeImportTransaction(importTransactionConfig{
		TargetDir: targetDir,
		Reader:    file,
		Name:      name,
		KeepData:  false,
		Validator: func(stagingDir string) error {
			return validateExtensionImport(stagingDir, name, targetDir)
		},
	})
	if err != nil {
		slog.Error("extension import transaction failed", "extension", name, "error", err)
		code := importErrorCode(err)
		message := fmt.Sprintf("import failed: %v", err)
		if code == errors.ErrFileAccessDenied {
			message = fmt.Sprintf("archive contains path traversal: %v", err)
		}
		respondError(w, code, message)
		return
	}
	cleanupImportBackups(targetDir, 7*24*time.Hour)

	slog.Info("extension imported successfully", "name", name, "service", service, "backup", backupDir)

	// R-001 修复：导入成功后显式触发热重载，避免依赖 fsnotify 异步检测的延迟和漏事件风险
	// 失败时不影响导入本身（导入已成功），仅记录 warn 日志
	// H-03-001 修复：脱敏 backup_dir，避免泄露服务端绝对工作目录路径
	displayBackupDir := backupDir
	if displayBackupDir != "" && s.pathValidator != nil && s.pathValidator.baseDir != "" {
		if rel, rerr := filepath.Rel(s.pathValidator.baseDir, displayBackupDir); rerr == nil && !strings.HasPrefix(rel, "..") {
			displayBackupDir = filepath.ToSlash(rel)
		} else {
			displayBackupDir = filepath.Base(displayBackupDir)
		}
	}
	resp := map[string]any{
		"name":       name,
		"message":    "extension imported, hot-reload triggered",
		"backup_dir": displayBackupDir,
	}
	newDiscovery, errCount, errDetails := s.triggerReload()
	if newDiscovery != nil {
		resp["services"] = len(newDiscovery.Services)
		resp["global_extensions"] = len(newDiscovery.GlobalExts)
		resp["scan_errors"] = errCount
		if errCount > 0 {
			resp["error_details"] = errDetails
			slog.Warn("extension import triggered reload with scan errors", "name", name, "errors", errCount)
		}
	} else {
		slog.Warn("extension import reload skipped: watch provider not configured", "name", name)
	}

	respondJSON(w, http.StatusCreated, resp)
}

// --- 服务级扩展端点 ---

// handleListServiceExtensions GET /api/services/{name}/extensions
func (s *Server) handleListServiceExtensions(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	svcName := chi.URLParam(r, "name")
	if !requireValidExtName(w, svcName, "service") {
		return
	}
	exts := s.extProvider.ListExtensions()
	summaries := make([]ExtensionSummary, 0)
	for _, ext := range exts {
		if ext.Service == svcName {
			summary := ExtensionSummary{
				Name:         ext.Name,
				Version:      ext.Version,
				Description:  ext.Description,
				Enabled:      ext.Enabled,
				DisplayState: ext.DisplayState,
				TriggerType:  ext.TriggerType,
				Service:      ext.Service,
				RunCount:     ext.RunCount,
				SuccessCount: ext.SuccessCount,
				FailCount:    ext.FailCount,
				LastRunAt:    ext.LastRunAt,
				LastStatus:   ext.LastStatus,
				EnvPath:      s.stripWorkdirPrefix(ext.EnvPath),
				ConfigErrors: ext.ConfigErrors,
			}
			if ext.Meta != nil {
				summary.Triggers = &ext.Meta.Triggers
				summary.Actions = ext.Meta.Actions
				summary.Concurrency = ext.Meta.Concurrency
			}
			summaries = append(summaries, summary)
		}
	}

	respondJSON(w, http.StatusOK, summaries)
}

// handleGetServiceExtension GET /api/services/{name}/extensions/{ext}
func (s *Server) handleGetServiceExtension(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	svcName := chi.URLParam(r, "name")
	extName := chi.URLParam(r, "ext")
	if !requireValidExtName(w, svcName, "service") || !requireValidExtName(w, extName, "extension") {
		return
	}

	// 修复多服务同名扩展偶发 404：原 GetExtension(extName) 遍历 Discovery.Services
	// （Go map 随机序）返回首个同名匹配，再校验 ext.Service != svcName → 偶发 404。
	// 改用 GetExtensionForService 按服务作用域精确查找，结果确定。
	ext, ok := s.extProvider.GetExtensionForService(svcName, extName)
	if !ok {
		respondError(w, errors.ErrExtensionNotFound, "extension not found")
		return
	}

	// env.yaml 不存在时，从 config_path 推导正确路径（与 handleGetExtension 一致）
	configPath := s.stripWorkdirPrefix(ext.ConfigPath)
	envPath := s.stripWorkdirPrefix(ext.EnvPath)
	if envPath == "" && configPath != "" {
		envPath = config.ExtensionEnvPath(configPath)
	}

	detail := ExtensionDetail{
		Name:         ext.Name,
		Version:      ext.Version,
		Description:  ext.Description,
		Enabled:      ext.Enabled,
		Config:       ext.Meta,
		DisplayState: ext.DisplayState,
		TriggerType:  ext.TriggerType,
		RunCount:     ext.RunCount,
		SuccessCount: ext.SuccessCount,
		FailCount:    ext.FailCount,
		ConfigPath:   configPath,
		EnvPath:      envPath,
		Service:      ext.Service,
		ConfigErrors: ext.ConfigErrors,
	}
	// D-05-004 修复：ext.Meta 可能为 nil，访问 Concurrency/Actions 前需检查
	if ext.Meta != nil {
		detail.Concurrency = ext.Meta.Concurrency
		detail.Actions = ext.Meta.Actions
	}

	respondJSON(w, http.StatusOK, detail)
}

// handleCreateServiceExtension POST /api/services/{name}/extensions
func (s *Server) handleCreateServiceExtension(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	svcName := chi.URLParam(r, "name")
	if !isValidServiceName(svcName) {
		respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("invalid service name: %q", svcName))
		return
	}
	if s.stateProvider != nil {
		if _, exists := s.stateProvider.GetServiceState(svcName); !exists {
			respondError(w, errors.ErrServiceNotFound, fmt.Sprintf("service %s not found", svcName))
			return
		}
	}

	var meta config.ExtensionMeta
	rawBody, err := decodeJSONBodyWithRaw(r, &meta)
	if err != nil {
		respondError(w, errors.ErrInvalidRequest, err.Error())
		return
	}

	if err := config.ApplyTimeoutPresenceJSON(rawBody, &meta); err != nil {
		respondError(w, errors.ErrServiceConfigInvalid, err.Error())
		return
	}
	config.SetExtensionDefaults(&meta)
	if err := config.ValidateExtension(&meta); err != nil {
		respondError(w, errors.ErrServiceConfigInvalid, err.Error())
		return
	}
	if err := config.ValidateExtensionForScope(&meta, true); err != nil {
		respondError(w, errors.ErrServiceConfigInvalid, err.Error())
		return
	}

	if err := s.extProvider.CreateExtension(&meta, svcName); err != nil {
		respondProviderError(w, err)
		return
	}

	respondJSON(w, http.StatusCreated, ExtensionDetail{
		Name:         meta.Name,
		Version:      meta.Version,
		Description:  meta.Description,
		Enabled:      meta.IsEnabled(),
		Config:       &meta,
		DisplayState: string(getDisplayStateFromMeta(&meta)),
	})
}

// handleUpdateServiceExtension PUT /api/services/{name}/extensions/{ext}
func (s *Server) handleUpdateServiceExtension(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	svcName := chi.URLParam(r, "name")
	extName := chi.URLParam(r, "ext")
	if !requireValidExtName(w, svcName, "service") || !requireValidExtName(w, extName, "extension") {
		return
	}

	var meta config.ExtensionMeta
	rawBody, err := decodeJSONBodyWithRaw(r, &meta)
	if err != nil {
		respondError(w, errors.ErrInvalidRequest, err.Error())
		return
	}
	if meta.Name != extName {
		respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("extension name mismatch: path %q vs body %q", extName, meta.Name))
		return
	}

	if err := config.ApplyTimeoutPresenceJSON(rawBody, &meta); err != nil {
		respondError(w, errors.ErrServiceConfigInvalid, err.Error())
		return
	}
	config.SetExtensionDefaults(&meta)
	if err := config.ValidateExtension(&meta); err != nil {
		respondError(w, errors.ErrServiceConfigInvalid, err.Error())
		return
	}
	if err := config.ValidateExtensionForScope(&meta, true); err != nil {
		respondError(w, errors.ErrServiceConfigInvalid, err.Error())
		return
	}

	if err := s.extProvider.UpdateExtension(extName, &meta, svcName); err != nil {
		respondProviderError(w, err)
		return
	}

	respondJSON(w, http.StatusOK, ExtensionDetail{
		Name:         meta.Name,
		Version:      meta.Version,
		Description:  meta.Description,
		Enabled:      meta.IsEnabled(),
		Config:       &meta,
		DisplayState: string(getDisplayStateFromMeta(&meta)),
	})
}

// handleDeleteServiceExtension DELETE /api/services/{name}/extensions/{ext}
func (s *Server) handleDeleteServiceExtension(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	svcName := chi.URLParam(r, "name")
	extName := chi.URLParam(r, "ext")
	if !requireValidExtName(w, svcName, "service") || !requireValidExtName(w, extName, "extension") {
		return
	}

	// D-07-2 修复：规格 §2.6.5 要求运行中的服务扩展不可删除，返回 409
	if s.isExtensionRunning(extName, svcName) {
		respondError(w, errors.ErrServiceRunning, fmt.Sprintf("extension %s for service %s is currently running and cannot be deleted", extName, svcName))
		return
	}

	if err := s.extProvider.DeleteExtension(extName, svcName); err != nil {
		// N-03-DELETE-404 修复：provider 返回 ErrExtensionNotFound 时映射为 404
		respondProviderError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// handleSaveServiceExtensionEnv PUT /api/services/{name}/extensions/{ext}/env
func (s *Server) handleSaveServiceExtensionEnv(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	svcName := chi.URLParam(r, "name")
	extName := chi.URLParam(r, "ext")
	if !requireValidExtName(w, svcName, "service") || !requireValidExtName(w, extName, "extension") {
		return
	}

	var envFile config.EnvFile
	if err := decodeJSONBody(r, &envFile); err != nil {
		respondError(w, errors.ErrInvalidRequest, err.Error())
		return
	}
	if envFile.Env == nil {
		envFile.Env = make(map[string]config.EnvVar)
	}
	if err := config.ValidateEnv(&envFile); err != nil {
		respondError(w, errors.ErrInvalidRequest, err.Error())
		return
	}

	if err := s.extProvider.SaveExtensionEnv(extName, &envFile, svcName); err != nil {
		respondProviderError(w, err)
		return
	}

	respondJSON(w, http.StatusOK, envFile)
}

// handleRunServiceExtension POST /api/services/{name}/extensions/{ext}/run
func (s *Server) handleRunServiceExtension(w http.ResponseWriter, r *http.Request) {
	if s.extProvider == nil {
		respondError(w, errors.ErrInternal, "extension provider not configured")
		return
	}

	svcName := chi.URLParam(r, "name")
	extName := chi.URLParam(r, "ext")
	if !requireValidExtName(w, svcName, "service") || !requireValidExtName(w, extName, "extension") {
		return
	}

	var req RunExtensionRequest
	// N-01-001 修复：RunExtension 允许空 body（用户可使用默认 action 运行）
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !stderrors.Is(err, io.EOF) {
		respondError(w, errors.ErrInvalidRequest, "invalid request body")
		return
	}

	// dry_run 支持通过 query string 传递（规格 §2.2.16）：?dry_run=true
	if q := r.URL.Query().Get("dry_run"); q == "true" || q == "1" {
		req.DryRun = true
	}

	// 修复多服务同名扩展偶发 404：原 GetExtension(extName) 遍历 Discovery.Services
	// （Go map 随机序）返回首个同名匹配，再校验 info.Service != svcName → 偶发 404。
	// 改用 GetExtensionForService 按服务作用域精确查找，结果确定。
	info, ok := s.extProvider.GetExtensionForService(svcName, extName)
	if !ok {
		respondError(w, errors.ErrExtensionNotFound, "extension not found")
		return
	}
	if req.Action != "" && info.Meta != nil {
		found := false
		for _, a := range info.Meta.Actions {
			if a.ID == req.Action {
				found = true
				break
			}
		}
		if !found {
			respondFieldErrors(w, errors.ErrInvalidRequest,
				fmt.Sprintf("action %q not found in extension %s", req.Action, extName),
				errors.FieldError{Field: "action", Message: fmt.Sprintf("unknown action: %s", req.Action)})
			return
		}
	}

	// WP2-04: 服务级端点统一校验并注入可选 timeout_seconds，且识别 *ServiceError（如禁用扩展 400）
	runCtx, errMsg := s.buildRunContextWithTimeout(r, req.TimeoutSeconds)
	if errMsg != "" {
		respondError(w, errors.ErrInvalidRequest, errMsg)
		return
	}
	result, err := s.extProvider.RunExtension(runCtx, extName, req.Action, svcName, req.DryRun, req.Env)
	if err != nil {
		var se *errors.ServiceError
		if stderrors.As(err, &se) {
			respondProviderError(w, err)
			return
		}
		respondError(w, errors.ErrExtensionFailed, err.Error())
		return
	}

	respondJSON(w, http.StatusOK, result)
}

func (s *Server) buildRunContextWithTimeout(r *http.Request, timeoutSeconds int) (context.Context, string) {
	if timeoutSeconds < 0 {
		return nil, "timeout_seconds must be positive"
	}
	if timeoutSeconds > 0 {
		hardLimit := config.ExtensionHardLimitSeconds
		if s.settingsProvider != nil {
			if st := s.settingsProvider.GetSettings(); st != nil && st.ExtensionHardLimitSeconds > 0 {
				hardLimit = st.ExtensionHardLimitSeconds
			}
		}
		if timeoutSeconds > hardLimit {
			return nil, fmt.Sprintf("timeout_seconds (%d) exceeds extension hard limit (%d)", timeoutSeconds, hardLimit)
		}
	}
	runCtx := withTriggerMetaFromRequest(r)
	if timeoutSeconds > 0 {
		tm, _ := runCtx.Value(triggerMetaCtxKey{}).(triggerMeta)
		tm.timeoutSeconds = timeoutSeconds
		runCtx = context.WithValue(runCtx, triggerMetaCtxKey{}, tm)
	}
	return runCtx, ""
}

// getDisplayStateFromMeta 从 ExtensionMeta 获取展示状态
func getDisplayStateFromMeta(meta *config.ExtensionMeta) string {
	if !meta.IsEnabled() {
		return "disabled"
	}
	if len(meta.Actions) == 0 {
		return "automated"
	}
	return "active"
}

type triggerMetaCtxKey struct{}

type triggerMeta struct {
	source         string
	user           string
	timeoutSeconds int
}

// withTriggerMetaFromRequest 从 HTTP 请求头提取触发来源与用户（A-05-1 修复：支持 CLI 传递 cli + 系统用户名）。
// A-03-02 / R-N3: 仅允许规格 §2.2.5 中的外部触发源（webui/cli）；schedule/lifecycle 仅由内部路径注入。
func withTriggerMetaFromRequest(r *http.Request) context.Context {
	src := strings.TrimSpace(r.Header.Get("X-Supd-Trigger-Source"))
	switch src {
	case "", "webui", "cli":
	default:
		src = ""
	}
	usr := strings.TrimSpace(r.Header.Get("X-Supd-Trigger-User"))
	if src == "" && usr == "" {
		return r.Context()
	}
	return context.WithValue(r.Context(), triggerMetaCtxKey{}, triggerMeta{source: src, user: usr})
}
