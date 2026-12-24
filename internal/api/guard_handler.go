package api

import (
	"encoding/json"
	stderrors "errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/guard"
)

const guardMaxBodyBytes = 256 << 10 // 256KB

// OrphanKillRequest POST /api/system/orphans/kill 请求体。
type OrphanKillRequest struct {
	Targets []guard.ProcKey `json:"targets,omitempty"`
	Scope   string          `json:"scope,omitempty"` // "residual" | "all"
	Force   bool            `json:"force,omitempty"`
}

// OrphanIgnoreRequest POST /api/system/orphans/ignore 请求体。
type OrphanIgnoreRequest struct {
	PID            int    `json:"pid,omitempty"`
	StartTimeTicks int64  `json:"start_time_ticks,omitempty"`
	Command        string `json:"command,omitempty"`
	Temporary      bool   `json:"temporary"`
}

// StorageRefreshRequest POST /api/system/storage/refresh 请求体。
type StorageRefreshRequest struct {
	Service string `json:"service,omitempty"` // 为空表示刷新全部服务
}

// handleGetOrphans GET /api/system/orphans
func (s *Server) handleGetOrphans(w http.ResponseWriter, r *http.Request) {
	if s.orphanGuard == nil {
		env := guard.DetectRuntimeEnv()
		respondJSON(w, http.StatusOK, guard.OrphanOverviewResponse{
			Env:              env,
			Active:           false,
			InactiveReason:   "孤儿进程治理引擎未初始化",
			AdaptiveStage:    "dormant",
			Orphans:          []guard.OrphanProcessTree{},
			DeletedFileLeaks: []guard.DeletedFileLeak{},
			AuditLog:         []guard.OrphanAuditEntry{},
		})
		return
	}
	forceRefresh := r.URL.Query().Get("refresh") == "true"
	resp := s.orphanGuard.GetOverviewContext(r.Context(), forceRefresh)
	respondJSON(w, http.StatusOK, resp)
}

// handleKillOrphans POST /api/system/orphans/kill
func (s *Server) handleKillOrphans(w http.ResponseWriter, r *http.Request) {
	if s.orphanGuard == nil {
		respondError(w, errors.ErrInternal, "orphan guard not configured")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, guardMaxBodyBytes)
	var req OrphanKillRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, errors.ErrInvalidRequest, "invalid request body: "+err.Error())
		return
	}
	if len(req.Targets) == 0 && req.Scope != "residual" && req.Scope != "all" {
		respondError(w, errors.ErrInvalidRequest, "targets or valid scope ('residual' | 'all') is required")
		return
	}
	res := s.orphanGuard.KillByRequest(req.Targets, req.Scope, req.Force)
	respondJSON(w, http.StatusOK, res)
}

// handleIgnoreOrphan POST /api/system/orphans/ignore
func (s *Server) handleIgnoreOrphan(w http.ResponseWriter, r *http.Request) {
	if s.orphanGuard == nil {
		respondError(w, errors.ErrInternal, "orphan guard not configured")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, guardMaxBodyBytes)
	var req OrphanIgnoreRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, errors.ErrInvalidRequest, "invalid request body: "+err.Error())
		return
	}
	if req.Temporary && req.PID <= 0 {
		respondError(w, errors.ErrInvalidRequest, "pid is required for temporary ignore")
		return
	}
	if !req.Temporary {
		cmd := strings.TrimSpace(req.Command)
		if cmd == "" {
			respondError(w, errors.ErrInvalidRequest, "command is required for persistent whitelist")
			return
		}
		// A-14-2 修复：禁止通配符/路径分隔符/空白，防止 "*" 绕过全部孤儿治理与资源熔断
		if strings.ContainsAny(cmd, "*?[]/\\ \t") {
			respondError(w, errors.ErrInvalidRequest, "command must be an exact process name without wildcards or path separators")
			return
		}
	}
	if err := s.orphanGuard.IgnoreOrphan(req.PID, req.StartTimeTicks, req.Command, req.Temporary); err != nil {
		respondError(w, errors.ErrInvalidRequest, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleUnignoreOrphan DELETE /api/system/orphans/ignore
func (s *Server) handleUnignoreOrphan(w http.ResponseWriter, r *http.Request) {
	if s.orphanGuard == nil {
		respondError(w, errors.ErrInternal, "orphan guard not configured")
		return
	}
	pid, _ := strconv.Atoi(r.URL.Query().Get("pid"))
	startTicks, _ := strconv.ParseInt(r.URL.Query().Get("start_time_ticks"), 10, 64)
	cmd := strings.TrimSpace(r.URL.Query().Get("command"))
	if pid <= 0 && cmd == "" {
		respondError(w, errors.ErrInvalidRequest, "pid or command query parameter is required")
		return
	}
	if err := s.orphanGuard.UnignoreOrphan(pid, startTicks, cmd); err != nil {
		respondError(w, errors.ErrInvalidRequest, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleGetStorage GET /api/system/storage
func (s *Server) handleGetStorage(w http.ResponseWriter, r *http.Request) {
	if s.storageGuard == nil {
		respondJSON(w, http.StatusOK, guard.StorageOverviewResponse{
			Enabled:  false,
			Services: []guard.ServiceStorageEntry{},
		})
		return
	}
	respondJSON(w, http.StatusOK, s.storageGuard.GetOverview())
}

// handleRefreshStorage POST /api/system/storage/refresh
func (s *Server) handleRefreshStorage(w http.ResponseWriter, r *http.Request) {
	if s.storageGuard == nil {
		respondError(w, errors.ErrInternal, "storage guard not configured")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, guardMaxBodyBytes)
	var req StorageRefreshRequest
	// D-03-001 修复：使用 json.Decoder 识别 io.EOF 空体，兼容 chunked 传输空请求体（ContentLength=-1）
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !stderrors.Is(err, io.EOF) {
		var maxErr *http.MaxBytesError
		if stderrors.As(err, &maxErr) {
			respondError(w, errors.ErrFileTooLarge, "request body too large")
			return
		}
		respondError(w, errors.ErrInvalidRequest, "invalid request body: "+err.Error())
		return
	}
	entries, err := s.storageGuard.RefreshService(strings.TrimSpace(req.Service))
	if err != nil {
		respondError(w, errors.ErrServiceNotFound, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"refreshed": len(entries),
		"services":  entries,
	})
}
