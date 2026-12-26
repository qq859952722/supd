package api

import (
	"net/http"

	"github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/watch"
)

// triggerReload 执行配置热重载核心逻辑：优先走统一 applyReload 回调（A-06-3），
// 测试/独立 Server 未注入回调时回退到 CoreWatchProvider 扫描路径。
func (s *Server) triggerReload() (newDiscovery *watch.DiscoveryResult, errCount int, errDetails []map[string]string) {
	if s.reloadCallback != nil {
		if res := s.reloadCallback("api"); res != nil {
			details := res.ErrorDetails
			if details == nil {
				details = []map[string]string{}
			}
			return res.Discovery, res.ErrorCount, details
		}
	}

	wp, ok := s.watchProvider.(*CoreWatchProvider)
	if !ok || wp == nil {
		return nil, -1, nil // -1 表示 watch provider 未配置（调用方需特殊处理）
	}

	oldDiscovery, wpCfg := wp.snapshot()
	var extensionDirs []string
	if wpCfg != nil {
		extensionDirs = wpCfg.ExtensionDirs
	}
	disc := watch.NewDiscovery(wp.BaseDir, wp.LogDir, extensionDirs...)
	newDiscovery = disc.Scan()

	// N-04-I2 修复：配置错误时保留旧配置（不中断服务）
	watch.PreserveOldConfigOnError(oldDiscovery, newDiscovery)

	// 更新所有 providers 的 Discovery 引用
	s.UpdateDiscovery(newDiscovery)

	// 收集扫描错误摘要（C-03-001：不再静默吞错；N-04-001 修复：始终初始化为非 nil 切片，避免 JSON 序列化为 null）
	errCount = len(newDiscovery.Errors)
	errDetails = make([]map[string]string, 0, errCount)
	for _, e := range newDiscovery.Errors {
		errDetails = append(errDetails, map[string]string{
			"path":    e.Path,
			"message": e.Message,
		})
	}

	// 发送 config_reloaded 事件（规格 §2.9.7）
	if s.eventRing != nil {
		s.eventRing.Publish("config_reloaded", map[string]any{
			"source":            "api",
			"immediate_changes": 0,
			"pending_changes":   0,
			"errors":            errCount,
		})
		// N-04-I1 修复：有扫描错误时发布 config_reload_failed 事件
		if errCount > 0 {
			s.eventRing.Publish("config_reload_failed", map[string]any{
				"source": "api",
				"errors": errDetails,
			})
		}
	}
	return newDiscovery, errCount, errDetails
}

// handleReload POST /api/reload
// N-04-002 修复：手动触发配置热重载端点
// 规格 §2.4.2 热重载是核心特性，自动重载失效时用户需可手动触发
// C-03-001 修复：扫描产生的 DiscoveryError 计入响应和事件，避免静默吞错
func (s *Server) handleReload(w http.ResponseWriter, r *http.Request) {
	newDiscovery, errCount, errDetails := s.triggerReload()
	if newDiscovery == nil {
		respondError(w, errors.ErrInternal, "watch provider not configured")
		return
	}

	// N-04-I3 修复：有扫描错误时状态为 partial（部分成功）
	status := "ok"
	if errCount > 0 {
		status = "partial"
	}

	resp := map[string]any{
		"status":            status,
		"message":           "configuration reloaded",
		"services":          len(newDiscovery.Services),
		"global_extensions": len(newDiscovery.GlobalExts),
		"scan_errors":       errCount,
		"error_details":     errDetails,
	}
	if s.reloadManager != nil {
		if pendingRestart := s.reloadManager.PendingSupdRestartFields(); len(pendingRestart) > 0 {
			resp["pending_restart_fields"] = pendingRestart
		}
	}
	respondJSON(w, http.StatusOK, resp)
}
