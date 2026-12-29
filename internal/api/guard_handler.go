package api

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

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

// decodeGuardBody 统一解码 guard 端点请求体：MaxBytesReader 超限映射 413，其余解码失败映射 400。
// allowEmptyBody=true 时把 io.EOF（chunked 空体 ContentLength=-1）视为合法空请求。
func decodeGuardBody(w http.ResponseWriter, r *http.Request, dst any, allowEmptyBody bool) bool {
	r.Body = http.MaxBytesReader(w, r.Body, guardMaxBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		if allowEmptyBody && stderrors.Is(err, io.EOF) {
			return true
		}
		var maxErr *http.MaxBytesError
		if stderrors.As(err, &maxErr) {
			respondError(w, errors.ErrFileTooLarge, "request body too large")
			return false
		}
		respondError(w, errors.ErrInvalidRequest, "invalid request body: "+err.Error())
		return false
	}
	return true
}

// handleKillOrphans POST /api/system/orphans/kill
func (s *Server) handleKillOrphans(w http.ResponseWriter, r *http.Request) {
	if s.orphanGuard == nil {
		respondError(w, errors.ErrInternal, "orphan guard not configured")
		return
	}
	var req OrphanKillRequest
	if !decodeGuardBody(w, r, &req, false) {
		return
	}
	if len(req.Targets) == 0 && req.Scope != "residual" && req.Scope != "all" {
		respondError(w, errors.ErrInvalidRequest, "targets or valid scope ('residual' | 'all') is required")
		return
	}
	res := s.orphanGuard.KillByRequestContext(r.Context(), req.Targets, req.Scope, req.Force)
	respondJSON(w, http.StatusOK, res)
}

// handleIgnoreOrphan POST /api/system/orphans/ignore
func (s *Server) handleIgnoreOrphan(w http.ResponseWriter, r *http.Request) {
	if s.orphanGuard == nil {
		respondError(w, errors.ErrInternal, "orphan guard not configured")
		return
	}
	var req OrphanIgnoreRequest
	if !decodeGuardBody(w, r, &req, false) {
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
	var req StorageRefreshRequest
	// D-03-001 修复：识别 io.EOF 空体，兼容 chunked 传输空请求体（ContentLength=-1）
	if !decodeGuardBody(w, r, &req, true) {
		return
	}
	svc := strings.TrimSpace(req.Service)
	if svc != "" && !isValidServiceName(svc) {
		respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("invalid service name: %s", svc))
		return
	}
	// A-15-02: 对手动刷新附加有界上下文超时，避免慢停服或大目录长阻塞 HTTP 线程。
	refreshCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	entries, err := s.storageGuard.RefreshServiceCtx(refreshCtx, svc)
	if err != nil {
		if stderrors.Is(err, context.Canceled) || stderrors.Is(err, context.DeadlineExceeded) {
			respondError(w, errors.ErrServiceBusy, err.Error())
			return
		}
		if stderrors.Is(err, guard.ErrServicesProviderUnavailable) {
			respondError(w, errors.ErrInternal, err.Error())
			return
		}
		respondError(w, errors.ErrServiceNotFound, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"refreshed": len(entries),
		"services":  entries,
	})
}
