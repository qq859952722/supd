package api

import (
	stderrors "errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/logging"
)

// REQ-I-006: 日志 API

// LogSearchResponse 日志搜索响应
type LogSearchResponse struct {
	Lines []LogLine `json:"lines"`
	Total int       `json:"total"`
}

// LogLine 日志行
type LogLine struct {
	Timestamp         string `json:"timestamp"`
	Level             string `json:"level"`
	Content           string `json:"content"`
	IsExtensionOutput bool   `json:"is_extension_output"`
}

// handleServiceLogs GET /api/services/{name}/logs
// REQ-I-006: 服务日志长轮询
func (s *Server) handleServiceLogs(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if name == "" {
		respondError(w, errors.ErrInvalidRequest, "service name is required")
		return
	}

	if s.stateProvider != nil {
		if _, exists := s.stateProvider.GetServiceState(name); !exists {
			respondError(w, errors.ErrServiceNotFound, fmt.Sprintf("service %s not found", name))
			return
		}
	}

	if s.logProvider == nil {
		respondError(w, errors.ErrInternal, "log provider not configured")
		return
	}

	// 解析 since 参数（字节位置）
	var sincePos int64
	sinceStr := r.URL.Query().Get("since")
	if sinceStr != "" {
		var err error
		sincePos, err = strconv.ParseInt(sinceStr, 10, 64)
		if err != nil || sincePos < 0 {
			respondError(w, errors.ErrInvalidRequest, "invalid since parameter: must be >= 0")
			return
		}
	}

	// D-03-2 修复：解析 limit 参数（默认 500，上限 1000）
	limit := 500
	if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
		parsedLimit, err := strconv.Atoi(limitStr)
		if err != nil || parsedLimit <= 0 {
			respondError(w, errors.ErrInvalidRequest, "invalid limit parameter")
			return
		}
		if parsedLimit > logging.DefaultMaxLines {
			parsedLimit = logging.DefaultMaxLines
		}
		limit = parsedLimit
	}

	// 获取日志（优先使用支持 limit 头部截断与精确游标的扩展接口，避免 D-03-2 尾部截断丢行）
	type limitedLogProvider interface {
		GetServiceLogsLimited(serviceName string, sincePos int64, limit int) ([]string, int64, bool, error)
	}
	var (
		lines   []string
		newPos  int64
		hasMore bool
		err     error
	)
	if lp, ok := s.logProvider.(limitedLogProvider); ok {
		lines, newPos, hasMore, err = lp.GetServiceLogsLimited(name, sincePos, limit)
	} else {
		lines, newPos, err = s.logProvider.GetServiceLogs(name, sincePos)
	}
	if err != nil {
		if stderrors.Is(err, os.ErrPermission) {
			respondError(w, errors.ErrFilePermission, "permission denied reading service logs")
			return
		}
		slog.Warn("failed to get service logs", "service", name, "error", err)
		respondError(w, errors.ErrInternal, "failed to get logs")
		return
	}

	// REQ-I-006 / D-03-2 修复：长轮询支持整数秒 wait=1..60（兼容历史 wait=true 等价 30s）
	waitSeconds := 0
	waitParam := strings.TrimSpace(r.URL.Query().Get("wait"))
	if waitParam == "true" {
		waitSeconds = 30
	} else if waitParam != "" && waitParam != "false" && waitParam != "0" {
		sec, err := strconv.Atoi(waitParam)
		if err != nil || sec < 1 || sec > 60 {
			respondError(w, errors.ErrInvalidRequest, "invalid wait parameter: must be 'true' or integer 1..60")
			return
		}
		waitSeconds = sec
	}
	if waitSeconds > 0 && len(lines) == 0 && newPos == sincePos {
		// D-03-001 修复：日志长轮询端点必须受 LongPollLimiter 限制（规格 §1.2 全局50/单客户端5）
		clientKey := extractClientIP(r).String()
		if !s.longPollLimiter.Acquire(clientKey) {
			respondError(w, errors.ErrServiceBusy, "too many concurrent long-poll requests")
			return
		}
		defer s.longPollLimiter.Release(clientKey)

		longPollTimeout := time.Duration(waitSeconds) * time.Second
		const fallbackInterval = 200 * time.Millisecond
		deadline := time.Now().Add(longPollTimeout)
		for time.Now().Before(deadline) {
			var notifyCh <-chan struct{}
			var cancelSub func()
			if s.serviceLogHub != nil {
				notifyCh, cancelSub = s.serviceLogHub.Subscribe(name)
			}
			waitDur := time.Until(deadline)
			if waitDur > fallbackInterval {
				waitDur = fallbackInterval
			}
			timer := time.NewTimer(waitDur)
			select {
			case <-r.Context().Done():
				timer.Stop()
				if cancelSub != nil {
					cancelSub()
				}
				return
			case <-notifyCh:
				timer.Stop()
			case <-timer.C:
			}
			if cancelSub != nil {
				cancelSub()
			}
			if lp, ok := s.logProvider.(limitedLogProvider); ok {
				lines, newPos, hasMore, err = lp.GetServiceLogsLimited(name, sincePos, limit)
			} else {
				lines, newPos, err = s.logProvider.GetServiceLogs(name, sincePos)
			}
			if err != nil {
				respondError(w, errors.ErrInternal, fmt.Sprintf("failed to get logs: %v", err))
				return
			}
			if len(lines) > 0 || newPos > sincePos {
				break
			}
		}
	}

	if len(lines) > limit {
		lines = lines[:limit]
		hasMore = true
	}

	// 构造响应
	var data []any
	for _, line := range lines {
		data = append(data, map[string]string{
			"content": line,
		})
	}

	// 如果有数据直接返回，否则返回空结果
	response := LongPollResponse{
		Data:      data,
		NextSince: fmt.Sprintf("%d", newPos),
		HasMore:   hasMore,
	}

	if data == nil {
		response.Data = []any{}
	}

	respondJSON(w, http.StatusOK, response)
}

// handleSearchLogs GET /api/services/{name}/logs/search
// REQ-I-006: 日志搜索，上限1000行（REQ-F-010数值锁定）
func (s *Server) handleSearchLogs(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if name == "" {
		respondError(w, errors.ErrInvalidRequest, "service name is required")
		return
	}

	if s.stateProvider != nil {
		if _, exists := s.stateProvider.GetServiceState(name); !exists {
			respondError(w, errors.ErrServiceNotFound, fmt.Sprintf("service %s not found", name))
			return
		}
	}

	if s.logProvider == nil {
		respondError(w, errors.ErrInternal, "log provider not configured")
		return
	}

	// 解析搜索参数
	q := r.URL.Query().Get("q")
	if q == "" {
		respondError(w, errors.ErrInvalidRequest, "search query 'q' is required")
		return
	}

	limit := logging.DefaultMaxLines // REQ-F-010: 默认1000
	if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
		n, err := strconv.Atoi(limitStr)
		if err != nil || n < 1 {
			respondError(w, errors.ErrInvalidRequest, "invalid limit parameter")
			return
		}
		if n > logging.DefaultMaxLines {
			n = logging.DefaultMaxLines // REQ-F-010: 不超过1000
		}
		limit = n
	}

	// D-04-2 / G-01-01 修复：解析时间范围参数（RFC3339Nano 向下兼容秒级 RFC3339），
	// 下沉至流式扫描阶段前置过滤，避免旧日志先耗尽 limit 导致新时间窗口返回假空。
	var sinceTime, untilTime time.Time
	if sinceStr := r.URL.Query().Get("since"); sinceStr != "" {
		t, err := time.Parse(time.RFC3339Nano, sinceStr)
		if err != nil {
			respondError(w, errors.ErrInvalidRequest, "invalid since parameter, expected ISO8601 format")
			return
		}
		sinceTime = t
	}

	if untilStr := r.URL.Query().Get("until"); untilStr != "" {
		t, err := time.Parse(time.RFC3339Nano, untilStr)
		if err != nil {
			respondError(w, errors.ErrInvalidRequest, "invalid until parameter, expected ISO8601 format")
			return
		}
		untilTime = t
	}

	hasTimeFilter := !sinceTime.IsZero() || !untilTime.IsZero()
	type filteredLogSearchProvider interface {
		SearchServiceLogsFiltered(serviceName string, pattern string, maxLines int, filter func(line string) bool) ([]string, error)
	}

	// 调用日志搜索（优先使用支持前置过滤的扩展接口，自定义/Mock Provider 自动回退后置过滤）
	var (
		results            []string
		err                error
		filteredInProvider bool
	)
	if fp, ok := s.logProvider.(filteredLogSearchProvider); ok {
		var lineFilter func(string) bool
		if hasTimeFilter {
			lineFilter = func(line string) bool {
				return matchesLogTimeRange(line, sinceTime, untilTime)
			}
		}
		results, err = fp.SearchServiceLogsFiltered(name, q, limit, lineFilter)
		filteredInProvider = true
	} else {
		results, err = s.logProvider.SearchServiceLogs(name, q, limit)
	}
	if err != nil {
		respondError(w, errors.ErrInternal, fmt.Sprintf("search failed: %v", err))
		return
	}

	// 转换为 API 响应格式，解析 [timestamp] [level] ([ext:name]) 结构
	response := LogSearchResponse{
		Lines: make([]LogLine, 0, len(results)),
	}

	for _, raw := range results {
		if hasTimeFilter && !filteredInProvider && !matchesLogTimeRange(raw, sinceTime, untilTime) {
			continue
		}
		response.Lines = append(response.Lines, parseStructuredLogLine(raw))
	}
	response.Total = len(response.Lines)

	respondJSON(w, http.StatusOK, response)
}

// extractLogLineTimestamp 解析日志行开头的 "[RFC3339Nano]" 时间戳前缀。
func extractLogLineTimestamp(raw string) (time.Time, string, string, bool) {
	if !strings.HasPrefix(raw, "[") {
		return time.Time{}, "", raw, false
	}
	idx := strings.IndexByte(raw, ']')
	if idx <= 1 {
		return time.Time{}, "", raw, false
	}
	tsStr := raw[1:idx]
	ts, err := time.Parse(time.RFC3339Nano, tsStr)
	if err != nil {
		return time.Time{}, "", raw, false
	}
	return ts, tsStr, strings.TrimSpace(raw[idx+1:]), true
}

// matchesLogTimeRange 检查日志行是否落在 [sinceTime, untilTime] 闭区间内（G-01-01）。
// 无 [RFC3339Nano] 前缀的非结构化续行（如多行堆栈）保持放行，与既有契约一致。
func matchesLogTimeRange(raw string, sinceTime, untilTime time.Time) bool {
	if sinceTime.IsZero() && untilTime.IsZero() {
		return true
	}
	ts, _, _, ok := extractLogLineTimestamp(raw)
	if !ok {
		return true
	}
	if !sinceTime.IsZero() && ts.Before(sinceTime) {
		return false
	}
	if !untilTime.IsZero() && ts.After(untilTime) {
		return false
	}
	return true
}

// parseStructuredLogLine 解析形如 "[2026-01-01T00:00:00Z] [info] [ext:foo] msg" 的日志行（D-04-2）。
func parseStructuredLogLine(raw string) LogLine {
	ll := LogLine{Content: raw}
	rest := raw
	if _, tsStr, afterTS, ok := extractLogLineTimestamp(rest); ok {
		ll.Timestamp = tsStr
		rest = afterTS
	}
	if strings.HasPrefix(rest, "[") {
		if idx := strings.IndexByte(rest, ']'); idx > 1 {
			lvl := strings.ToLower(rest[1:idx])
			switch lvl {
			case "debug", "info", "warn", "warning", "error", "fatal", "stderr", "stdout":
				ll.Level = lvl
				rest = strings.TrimSpace(rest[idx+1:])
			}
		}
	}
	if strings.HasPrefix(rest, "[ext:") {
		ll.IsExtensionOutput = true
	}
	return ll
}
