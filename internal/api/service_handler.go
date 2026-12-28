package api

import (
	"bytes"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-chi/chi/v5"
	"go.yaml.in/yaml/v4"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/guard"
)

// MaxConfigSize 配置文件请求体大小上限（1MB）
// N-01-001: 限制服务配置更新请求体，防止超大请求 DoS（配置文件通常远小于此值）
const MaxConfigSize = 1 << 20 // 1MB

// stripWorkdirPrefix 将路径转为相对于 workdir 的相对路径
// config_path 在 discovery 中基于 CWD 构造（如 test_workdir/services/...），
// 但 /api/files 白名单期望相对于 workdir 的路径（如 services/...）
func (s *Server) stripWorkdirPrefix(p string) string {
	if p == "" {
		return p
	}
	base := s.pathValidator.baseDir
	candidates := []string{p}
	if realP, rerr := filepath.EvalSymlinks(p); rerr == nil && realP != p {
		candidates = append(candidates, realP)
	}
	for _, c := range candidates {
		rel, err := filepath.Rel(base, c)
		if err == nil && !strings.HasPrefix(rel, "..") {
			return rel
		}
		trimmed := strings.TrimPrefix(c, base)
		if trimmed != c {
			return strings.TrimPrefix(trimmed, "/")
		}
		trimmed = strings.TrimPrefix(c, strings.TrimSuffix(base, "/"))
		if trimmed != c {
			return strings.TrimPrefix(trimmed, "/")
		}
	}
	return p
}

// collectPendingChanges 汇总指定服务的待生效变更说明（F-03-01，供列表与详情共享）。
func (s *Server) collectPendingChanges(name string) []string {
	if s.reloadManager == nil {
		return nil
	}
	pcs := s.reloadManager.GetPendingChanges(name)
	if len(pcs) == 0 {
		return nil
	}
	var msgs []string
	for _, pc := range pcs {
		for _, ch := range pc.Changes {
			if ch.Detail != "" {
				msgs = append(msgs, ch.Detail)
			} else if len(ch.Fields) > 0 {
				msgs = append(msgs, fmt.Sprintf("%s (%v)", ch.Category, ch.Fields))
			}
		}
	}
	return msgs
}

// checkRuntimeWarning 检测非空 runtime 别名是否当前可解析（N-02-01 软警告，不阻断分步部署）。
func (s *Server) checkRuntimeWarning(runtimeAlias string) []string {
	alias := strings.TrimSpace(runtimeAlias)
	if alias == "" || s.runtimeProvider == nil {
		return nil
	}
	for _, rt := range s.runtimeProvider.ListRuntimes() {
		if rt.Alias == alias {
			return nil
		}
	}
	return []string{fmt.Sprintf("运行时别名 %q 当前未注册或不可用", alias)}
}

// REQ-I-006: 服务管理 API 数据结构

// ServiceListResponse GET /api/services 响应
type ServiceListResponse struct {
	Services []ServiceSummary `json:"services"`
}

// ServiceSummary 服务列表项
// REQ-I-006: 返回name/status/pid/uptime/restart_count/icon/tags
type ServiceSummary struct {
	Name         string     `json:"name"`
	Status       string     `json:"status"`
	PID          int        `json:"pid,omitempty"`
	Uptime       int64      `json:"uptime,omitempty"` // 秒
	RestartCount int        `json:"restart_count"`
	Icon         string     `json:"icon,omitempty"`
	Tags         []string   `json:"tags,omitempty"`
	CPUPercent         float64    `json:"cpu_percent"`
	MemoryMB           float64    `json:"memory_mb"`
	MemoryRSSMB        float64    `json:"memory_rss_mb,omitempty"`
	MemoryMetric       string     `json:"memory_metric,omitempty"`
	ProcessCount       int        `json:"process_count,omitempty"`
	ZombieCount        int        `json:"zombie_count,omitempty"`
	EscapedOrphanCount int        `json:"escaped_orphan_count,omitempty"`
	DirAllocatedMB     float64    `json:"dir_allocated_mb,omitempty"`
	DirQuotaMB         int        `json:"dir_quota_mb,omitempty"`
	DirQuotaExceeded   bool       `json:"dir_quota_exceeded,omitempty"`
	Ports              []PortInfo `json:"ports,omitempty"` // 服务监听端口（含 HTTP 判定）
	ConfigErrors       []string   `json:"config_errors,omitempty"`
	Warnings           []string   `json:"warnings,omitempty"`
	PendingChanges     []string   `json:"pending_changes,omitempty"` // F-03-01 / §9 #6
}

// ServiceDetail GET /api/services/{name} 响应
// REQ-I-006: 含完整service.yaml解析结果+运行时状态+待生效变更标记
type ServiceDetail struct {
	Name           string               `json:"name"`
	Status         string               `json:"status"`
	PID            int                  `json:"pid,omitempty"`
	Uptime         int64                `json:"uptime,omitempty"` // 秒
	RestartCount   int                  `json:"restart_count"`
	Config         *ServiceConfigDetail `json:"config"`
	ConfigPath     string               `json:"config_path,omitempty"`
	ConfigErrors   []string             `json:"config_errors,omitempty"`
	Warnings       []string             `json:"warnings,omitempty"`
	PendingChanges []string             `json:"pending_changes,omitempty"`
	CPUPercent     float64              `json:"cpu_percent"`
	MemoryMB       float64              `json:"memory_mb"`
	Ports          []PortInfo           `json:"ports,omitempty"` // 服务监听端口
}

// ServiceConfigDetail 服务配置详情（用于API响应）
type ServiceConfigDetail struct {
	Name               string                `json:"name"`
	Version            string                `json:"version"`
	Description        string                `json:"description"`
	Icon               string                `json:"icon"`
	Autostart          *bool                 `json:"autostart"`
	Command            []string              `json:"command"`
	Runtime            string                `json:"runtime"`
	System             string                `json:"system,omitempty"`
	ReadOnlyHostSystem bool                  `json:"readonly_host_system,omitempty"`
	Mounts             []string              `json:"mounts,omitempty"`
	User               string                `json:"user"`
	Group              string                `json:"group"`
	UID                int                   `json:"uid,omitempty"`
	GID                int                   `json:"gid,omitempty"`
	Groups             []int                 `json:"groups,omitempty"`
	Workdir            string                `json:"workdir"`
	DependsOn          []string              `json:"depends_on"`
	Tags               []string              `json:"tags"`
	MaxDirSizeMB       int                   `json:"max_dir_size_mb,omitempty"`
	OnDiskExceeded     string                `json:"on_disk_exceeded,omitempty"`
	OrphanPolicy       string                `json:"orphan_policy,omitempty"`
	Signals            *config.SignalsConfig `json:"signals,omitempty"`
	Package            *config.PackageConfig `json:"package,omitempty"`
}

// CreateServiceRequest POST /api/services 请求体
type CreateServiceRequest struct {
	Name               string                `json:"name"`
	Version            string                `json:"version,omitempty"`
	Description        string                `json:"description,omitempty"`
	Icon               string                `json:"icon,omitempty"`
	Autostart          *bool                 `json:"autostart,omitempty"`
	Command            config.CommandArgs    `json:"command"`
	Runtime            string                `json:"runtime,omitempty"`
	System             string                `json:"system,omitempty"`
	ReadOnlyHostSystem bool                  `json:"readonly_host_system,omitempty"`
	Mounts             []string              `json:"mounts,omitempty"`
	User               string                `json:"user,omitempty"`
	Group              string                `json:"group,omitempty"`
	UID                *int                  `json:"uid,omitempty"`
	GID                *int                  `json:"gid,omitempty"`
	Groups             []int                 `json:"groups,omitempty"`
	Workdir            string                `json:"workdir,omitempty"`
	DependsOn          []string              `json:"depends_on,omitempty"`
	Tags               []string              `json:"tags,omitempty"`
	MaxDirSizeMB       int                   `json:"max_dir_size_mb,omitempty"`
	OnDiskExceeded     string                `json:"on_disk_exceeded,omitempty"`
	OrphanPolicy       string                `json:"orphan_policy,omitempty"`
	// E-09-002/F-01-001 修复：补充完整配置块（与 service.yaml 字段一致）
	Readiness *ReadinessRequest     `json:"readiness,omitempty"`
	Restart   *RestartRequest       `json:"restart,omitempty"`
	Stop      *StopRequest          `json:"stop,omitempty"`
	Logging   *LoggingRequest       `json:"logging,omitempty"`
	Signals   *SignalsRequest       `json:"signals,omitempty"`
	Package   *config.PackageConfig `json:"package,omitempty"`
}

// ReadinessRequest 对应 service.yaml 的 readiness 配置
type ReadinessRequest struct {
	Type            string   `json:"type"`
	Fd              int      `json:"fd,omitempty"`
	Port            int      `json:"port,omitempty"`
	URL             string   `json:"url,omitempty"`
	ExpectedStatus  int      `json:"expected_status,omitempty"`
	Check           []string `json:"check,omitempty"`
	IntervalSeconds int      `json:"interval_seconds,omitempty"`
	TimeoutSeconds  int      `json:"timeout_seconds,omitempty"`
}

// RestartRequest 对应 service.yaml 的 restart 配置
type RestartRequest struct {
	Policy            string `json:"policy"`
	BackoffMs         *int   `json:"backoff_ms,omitempty"`
	MaxBackoffMs      *int   `json:"max_backoff_ms,omitempty"`
	Multiplier        *int   `json:"multiplier,omitempty"`
	MaxRetries        *int   `json:"max_retries,omitempty"`
	ResetAfterSeconds *int   `json:"reset_after_seconds,omitempty"`
}

// StopRequest 对应 service.yaml 的 stop 配置
type StopRequest struct {
	GraceSeconds   int `json:"grace_seconds,omitempty"`
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
}

// LoggingRequest 对应 service.yaml 的 logging 配置
type LoggingRequest struct {
	Enabled   *bool `json:"enabled,omitempty"`
	MaxSizeMB int   `json:"max_size_mb,omitempty"`
	MaxFiles  int   `json:"max_files,omitempty"`
}

// SignalsRequest 对应 service.yaml 的 signals 配置
type SignalsRequest struct {
	Reload       string `json:"reload,omitempty"`
	RotateLogs   string `json:"rotate_logs,omitempty"`
	GracefulQuit string `json:"graceful_quit,omitempty"`
}

// handleListServices GET /api/services
// REQ-I-006: 列出所有服务，含运行时状态
func (s *Server) handleListServices(w http.ResponseWriter, r *http.Request) {
	if s.stateProvider == nil {
		respondError(w, errors.ErrInternal, "state provider not configured")
		return
	}

	states := s.stateProvider.ListServiceStates()
	var storageEntries map[string]guard.ServiceStorageEntry
	if s.storageGuard != nil {
		storageEntries = s.storageGuard.GetServiceEntries()
	}

	services := make([]ServiceSummary, 0, len(states))
	for name, info := range states {
		summary := ServiceSummary{
			Name:         name,
			Status:       string(info.State),
			PID:          info.PID,
			Uptime:       info.Uptime,
			RestartCount: info.RestartCount,
			ConfigErrors: info.ConfigErrors,
		}

		if info.Config != nil {
			summary.Icon = info.Config.Icon
			summary.Tags = info.Config.Tags
		}

		// 采集运行中服务的 CPU/内存/端口（v0.3.0 优先复用单遍进程快照引擎，精准整树 PSS 聚合）
		if info.PID > 0 {
			var treePIDs []int
			if s.snapEngine != nil {
				snap := s.snapEngine.Snapshot(false)
				agg := s.snapEngine.CollectServiceResources(snap, info.PID, info.PID, 0)
				if agg.ProcessCount > 0 {
					summary.CPUPercent = agg.CPUPercent
					summary.MemoryMB = agg.MemoryMB
					summary.MemoryRSSMB = agg.MemoryRSSMB
					summary.MemoryMetric = agg.MemoryMetric
					summary.ProcessCount = agg.ProcessCount
					summary.ZombieCount = agg.ZombieCount
					treePIDs = make([]int, 0, len(agg.Processes))
					for _, p := range agg.Processes {
						treePIDs = append(treePIDs, p.PID)
					}
				}
			} else if res, err := collectProcessResources(info.PID); err == nil {
				summary.CPUPercent = res.CPUPercent
				summary.MemoryMB = res.MemoryMB
				summary.ProcessCount = res.ProcessCount
			} else {
				// 降级方案：PID命名空间不一致时，通过命令行匹配 /proc
				cmdPattern := ""
				if info.Config != nil && len(info.Config.Command) > 0 {
					cmdPattern = info.Config.Command[0]
				}
				procs := collectProcessTreeByCommand(info.PID, cmdPattern)
				for _, p := range procs {
					summary.MemoryMB += p.MemoryMB
				}
			}
			// G-06-01: 有快照 PID 列表时直接复用，避免每服务重扫 /proc
			if len(treePIDs) > 0 {
				summary.Ports = collectProcessPortsForPIDs(treePIDs)
			} else {
				summary.Ports = collectProcessPorts(info.PID)
			}
		}
		if s.orphanGuard != nil {
			for _, o := range s.orphanGuard.EscapedOrphansForService(name) {
				if !o.Ignored {
					summary.EscapedOrphanCount += 1 + o.ChildCount
				}
			}
		}
		if s.storageGuard != nil {
			if se, ok := storageEntries[name]; ok && !se.NeverScanned {
				summary.DirAllocatedMB = se.AllocatedMB
				summary.DirQuotaMB = se.QuotaMB
				summary.DirQuotaExceeded = se.QuotaExceeded
			}
		}
		if pending := s.collectPendingChanges(name); len(pending) > 0 {
			summary.PendingChanges = pending
		}

		services = append(services, summary)
	}

	respondJSON(w, http.StatusOK, ServiceListResponse{Services: services})
}

// handleGetService GET /api/services/{name}
// REQ-I-006: 获取服务详情，含完整配置+运行时状态+待生效变更
func (s *Server) handleGetService(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if name == "" {
		respondError(w, errors.ErrInvalidRequest, "service name is required")
		return
	}
	// K-01-003: 校验 URL name 格式，防止路径穿越
	if !isValidServiceName(name) {
		respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("invalid service name: %s", name))
		return
	}

	if s.stateProvider == nil {
		respondError(w, errors.ErrInternal, "state provider not configured")
		return
	}

	info, exists := s.stateProvider.GetServiceState(name)
	if !exists {
		respondError(w, errors.ErrServiceNotFound, fmt.Sprintf("service %s not found", name))
		return
	}

	detail := ServiceDetail{
		Name:         name,
		Status:       string(info.State),
		PID:          info.PID,
		Uptime:       info.Uptime,
		RestartCount: info.RestartCount,
		ConfigPath:   s.stripWorkdirPrefix(info.ConfigPath),
	}

	if info.Config != nil {
		cmd := info.Config.Command
		if cmd == nil {
			cmd = []string{}
		}
		deps := info.Config.DependsOn
		if deps == nil {
			deps = []string{}
		}
		tags := info.Config.Tags
		if tags == nil {
			tags = []string{}
		}
		detail.Config = &ServiceConfigDetail{
			Name:               info.Config.Name,
			Version:            info.Config.Version,
			Description:        info.Config.Description,
			Icon:               info.Config.Icon,
			Autostart:          info.Config.Autostart,
			Command:            cmd,
			Runtime:            info.Config.Runtime,
			System:             info.Config.System,
			ReadOnlyHostSystem: info.Config.ReadOnlyHostSystem,
			Mounts:             info.Config.Mounts,
			User:               info.Config.User,
			Group:              info.Config.Group,
			UID:                info.Config.UID,
			GID:                info.Config.GID,
			Groups:             info.Config.Groups,
			Workdir:            info.Config.Workdir,
			DependsOn:          deps,
			Tags:               tags,
			MaxDirSizeMB:       info.Config.MaxDirSizeMB,
			OnDiskExceeded:     info.Config.OnDiskExceeded,
			OrphanPolicy:       info.Config.OrphanPolicy,
			Signals:            info.Config.Signals,
			Package:            info.Config.Package,
		}
	}
	if len(info.ConfigErrors) > 0 {
		detail.ConfigErrors = info.ConfigErrors
	}
	// G-05-2 修复：计算并暴露循环依赖/自引用/缺失依赖诊断警告，供 WebUI 展示（规格 §2.1.2）
	if info.Config != nil && len(info.Config.DependsOn) > 0 {
		allStates := s.stateProvider.ListServiceStates()
		dg := core.NewDependencyGraph()
		known := make(map[string]bool, len(allStates))
		for svcName, st := range allStates {
			known[svcName] = true
			if st.Config != nil {
				dg.AddService(svcName, st.Config.DependsOn)
			}
		}
		for _, selfRef := range dg.DetectSelfReference() {
			if selfRef == name {
				detail.Warnings = append(detail.Warnings, fmt.Sprintf("服务 %s 存在自引用依赖", name))
			}
		}
		if cycle := dg.DetectCycle(); len(cycle) > 0 {
			for _, c := range cycle {
				if c == name {
					detail.Warnings = append(detail.Warnings, fmt.Sprintf("检测到循环依赖：%s", strings.Join(cycle, " -> ")))
					break
				}
			}
		}
		if missing := dg.MissingDependencies(known); len(missing[name]) > 0 {
			detail.Warnings = append(detail.Warnings, fmt.Sprintf("依赖的服务不存在：%s", strings.Join(missing[name], ", ")))
		}
	}

	// A-06-2 / F-03-01 修复：复用共享 collectPendingChanges(name)
	if pending := s.collectPendingChanges(name); len(pending) > 0 {
		detail.PendingChanges = pending
	}

	// 采集运行中服务的 CPU/内存/端口（G-06-2：优先复用 snapEngine，与列表接口一致）
	if info.PID > 0 {
		var treePIDs []int
		if s.snapEngine != nil {
			snap := s.snapEngine.Snapshot(false)
			agg := s.snapEngine.CollectServiceResources(snap, info.PID, info.PID, 0)
			detail.CPUPercent = agg.CPUPercent
			detail.MemoryMB = agg.MemoryMB
			if agg.ProcessCount > 0 {
				treePIDs = make([]int, 0, len(agg.Processes))
				for _, p := range agg.Processes {
					treePIDs = append(treePIDs, p.PID)
				}
			}
		} else if res, err := collectProcessResources(info.PID); err == nil {
			detail.CPUPercent = res.CPUPercent
			detail.MemoryMB = res.MemoryMB
		}
		// G-06-01: 有快照 PID 列表时直接复用，避免重扫 /proc
		if len(treePIDs) > 0 {
			detail.Ports = collectProcessPortsForPIDs(treePIDs)
		} else {
			detail.Ports = collectProcessPorts(info.PID)
		}
	}

	respondJSON(w, http.StatusOK, detail)
}

// handleCreateService POST /api/services
// REQ-I-006: 创建服务，body为JSON等价格式，后端生成service.yaml文件
func (s *Server) handleCreateService(w http.ResponseWriter, r *http.Request) {
	// D-EX-01 修复：限制创建服务请求体大小，与 handleUpdateService 对齐
	r.Body = http.MaxBytesReader(w, r.Body, MaxConfigSize)
	var req CreateServiceRequest
	// N-01-001 修复：空 body 时返回友好错误消息（避免向用户暴露 "EOF"）
	if err := decodeJSONBody(r, &req); err != nil {
		respondError(w, errors.ErrInvalidRequest, err.Error())
		return
	}

	if req.Name == "" {
		respondFieldErrors(w, errors.ErrInvalidRequest, "service config validation failed",
			errors.FieldError{Field: "name", Message: "name is required"})
		return
	}

	// N-01-01: 校验服务名格式，防止路径穿越（如 ../evil 逃逸 services/ 目录）
	// REQ-D-007: 服务名必须匹配 ^[a-z][a-z0-9-]*$
	if !isValidServiceName(req.Name) {
		respondFieldErrors(w, errors.ErrInvalidRequest, "service config validation failed",
			errors.FieldError{Field: "name", Message: "name must match ^[a-z][a-z0-9-]*$ (lowercase letters, digits, hyphens; max 64 chars)"})
		return
	}

	if len(req.Command) == 0 {
		respondFieldErrors(w, errors.ErrInvalidRequest, "service config validation failed",
			errors.FieldError{Field: "command", Message: "command is required"})
		return
	}

	// N-01-002: 校验 version 必填（与配置层 validateService 一致）
	if req.Version == "" {
		respondFieldErrors(w, errors.ErrInvalidRequest, "service config validation failed",
			errors.FieldError{Field: "version", Message: "version is required"})
		return
	}

	// 检查服务是否已存在
	if s.stateProvider != nil {
		if _, exists := s.stateProvider.GetServiceState(req.Name); exists {
			respondError(w, errors.ErrServiceExists, fmt.Sprintf("service %s already exists", req.Name))
			return
		}
	}

	// K-01 / §5.4 修复：缺失 depends_on 不再 400 硬拒，改为 201 + warnings（与磁盘加载语义对齐，前端 toast 提示）
	var warnings []string
	if s.stateProvider != nil && len(req.DependsOn) > 0 {
		for _, dep := range req.DependsOn {
			if _, exists := s.stateProvider.GetServiceState(dep); !exists {
				warnings = append(warnings, fmt.Sprintf("依赖的服务 %q 当前不存在", dep))
			}
		}
	}
	warnings = append(warnings, s.checkRuntimeWarning(req.Runtime)...)

	// 生成服务目录路径
	var svcDir string
	if s.pathValidator != nil {
		svcDir = filepath.Join(s.pathValidator.baseDir, "services", req.Name)
	} else {
		svcDir = filepath.Join("/etc/supd/services", req.Name)
	}

	// 校验虚拟系统与虚拟路径隔离字段（system/runtime 互斥、readonly_host_system 互斥、mounts 合法性与去重）
	if err := validateServiceIsolationRequest(req); err != nil {
		respondError(w, errors.ErrInvalidRequest, err.Error())
		return
	}

	// 构建配置、序列化并统一调用配置层校验（确保 API 创建与磁盘加载校验完全一致，K-01-001 修复）
	svcConfig := serviceRequestToConfig(req)
	data, err := yaml.Marshal(svcConfig)
	if err != nil {
		respondError(w, errors.ErrInternal, fmt.Sprintf("failed to marshal service config: %v", err))
		return
	}
	var parsedSvc config.ServiceConfig
	if err := config.SafeUnmarshal(data, &parsedSvc, config.DefaultSafeYAMLOptions); err != nil {
		respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("invalid service config: %v", err))
		return
	}
	if err := config.ValidateService(&parsedSvc); err != nil {
		respondError(w, errors.ErrInvalidRequest, err.Error())
		return
	}

	// 创建服务目录
	if err := os.MkdirAll(svcDir, 0755); err != nil {
		respondError(w, errors.ErrInternal, fmt.Sprintf("failed to create service directory: %v", err))
		return
	}

	configPath := filepath.Join(svcDir, "service.yaml")
	if err := atomicWriteFile(configPath, data, 0644); err != nil {
		respondError(w, errors.ErrInternal, fmt.Sprintf("failed to write service config: %v", err))
		return
	}

	// N-02-1 / A-06-3 修复：创建文件成功后走统一热重载链路（优先 applyReload 回调），使新服务立即可见
	if s.reloadCallback != nil {
		s.triggerReload()
	} else if s.watchProvider != nil {
		if err := s.watchProvider.ReloadConfig(); err != nil {
			// 刷新失败不影响创建结果，仅记录日志
			slog.Warn("failed to reload discovery after service creation", "name", req.Name, "error", err)
		} else if wp, ok := s.watchProvider.(*CoreWatchProvider); ok {
			if disc, _ := wp.snapshot(); disc != nil {
				// 将新的 Discovery 传播到 stateProvider 等所有 providers，
				// 为新发现的服务创建状态机（SetDiscovery 内部处理）
				s.UpdateDiscovery(disc)
			}
		}
	}

	resp := map[string]any{
		"name":    req.Name,
		"message": "service created",
	}
	if len(warnings) > 0 {
		resp["warnings"] = warnings
	}
	respondJSON(w, http.StatusCreated, resp)
}

// handleUpdateService PUT /api/services/{name}
// REQ-I-006: 更新服务配置
func (s *Server) handleUpdateService(w http.ResponseWriter, r *http.Request) {
	// N-01-001: 限制请求体大小，防止超大请求 DoS
	r.Body = http.MaxBytesReader(w, r.Body, MaxConfigSize)

	name := chi.URLParam(r, "name")
	if name == "" {
		respondError(w, errors.ErrInvalidRequest, "service name is required")
		return
	}
	// K-01-003: 校验 URL name 格式，防止路径穿越
	if !isValidServiceName(name) {
		respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("invalid service name: %s", name))
		return
	}

	// 检查服务是否存在
	if s.stateProvider != nil {
		if _, exists := s.stateProvider.GetServiceState(name); !exists {
			respondError(w, errors.ErrServiceNotFound, fmt.Sprintf("service %s not found", name))
			return
		}
	}

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, MaxConfigSize+1))
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if stderrors.As(err, &maxBytesErr) {
			respondError(w, errors.ErrFileTooLarge, fmt.Sprintf("request body exceeds maximum size of %d bytes", MaxConfigSize))
			return
		}
		respondError(w, errors.ErrInvalidRequest, "invalid request body: "+err.Error())
		return
	}
	if len(rawBody) > MaxConfigSize {
		respondError(w, errors.ErrFileTooLarge, fmt.Sprintf("request body exceeds maximum size of %d bytes", MaxConfigSize))
		return
	}
	if len(bytes.TrimSpace(rawBody)) == 0 {
		respondError(w, errors.ErrInvalidRequest, "请求体不能为空")
		return
	}
	var req CreateServiceRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		respondError(w, errors.ErrInvalidRequest, "invalid request body: "+err.Error())
		return
	}
	rawFields := map[string]json.RawMessage{}
	if err := json.Unmarshal(rawBody, &rawFields); err != nil {
		respondError(w, errors.ErrInvalidRequest, "invalid request body: "+err.Error())
		return
	}

	// F-07-4 修复：若 body 中显式指定了不同的 name，拒绝而不是静默覆写
	if req.Name != "" && req.Name != name {
		respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("body name %q does not match path parameter %q", req.Name, name))
		return
	}
	req.Name = name

	// 生成 service.yaml 文件路径
	var svcDir string
	if s.pathValidator != nil {
		svcDir = filepath.Join(s.pathValidator.baseDir, "services", name)
	} else {
		svcDir = filepath.Join("/etc/supd/services", name)
	}

	configPath := filepath.Join(svcDir, "service.yaml")
	existingYAML, rerr := os.ReadFile(configPath)
	if rerr != nil && !os.IsNotExist(rerr) {
		respondError(w, errors.ErrInternal, fmt.Sprintf("failed to read existing service config: %v", rerr))
		return
	}

	// M1 / N-EX-01：按 JSON 字段存在性合并 YAML AST，保留省略顶层键与注释；嵌套块整块替换；6 组互斥清理
	data, err := mergeServiceYAMLAST(existingYAML, req, rawFields)
	if err != nil {
		respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("invalid service config merge: %v", err))
		return
	}
	// D-07-01 / S-01 修复：对合并后的最终 ServiceConfig 执行严格解析与目录一致校验
	var parsedSvc config.ServiceConfig
	if err := config.StrictUnmarshal(data, &parsedSvc, config.DefaultSafeYAMLOptions); err != nil {
		respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("invalid service config: %v", err))
		return
	}
	if err := config.ValidateServiceInDir(&parsedSvc, name); err != nil {
		respondError(w, errors.ErrInvalidRequest, err.Error())
		return
	}

	if err := atomicWriteFile(configPath, data, 0644); err != nil {
		respondError(w, errors.ErrInternal, fmt.Sprintf("failed to write service config: %v", err))
		return
	}
	s.triggerReload()
	warnings := s.checkRuntimeWarning(parsedSvc.Runtime)
	resp := map[string]any{
		"name":    name,
		"message": "service updated",
	}
	if len(warnings) > 0 {
		resp["warnings"] = warnings
	}
	respondJSON(w, http.StatusOK, resp)
}

// handleDeleteService DELETE /api/services/{name}
// REQ-I-006: 删除服务，必须down或failed状态；运行中返回409 SERVICE_RUNNING
// REQ-I-006: 删除整个服务目录含extensions/，保留data/目录
func (s *Server) handleDeleteService(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if name == "" {
		respondError(w, errors.ErrInvalidRequest, "service name is required")
		return
	}
	// K-01-003: 校验 URL name 格式，防止路径穿越
	if !isValidServiceName(name) {
		respondError(w, errors.ErrInvalidRequest, fmt.Sprintf("invalid service name: %s", name))
		return
	}

	if s.stateProvider == nil {
		respondError(w, errors.ErrInternal, "state provider not configured")
		return
	}

	info, exists := s.stateProvider.GetServiceState(name)
	if !exists {
		respondError(w, errors.ErrServiceNotFound, fmt.Sprintf("service %s not found", name))
		return
	}

	if d, ok := s.serviceOperator.(serviceDirDeleter); ok {
		if derr := d.DeleteServiceDirPreservingData(name); derr != nil {
			respondProviderError(w, derr)
			return
		}
		if s.storageGuard != nil {
			s.storageGuard.ForgetService(name)
		}
		s.triggerReload()
		respondJSON(w, http.StatusOK, map[string]string{
			"name":    name,
			"message": "service deleted",
		})
		return
	}

	// N-02-2 修复：检查服务状态，运行中（starting/up/ready/stopping）不允许删除
	// pending 是初始状态（未启动），与 down/failed 一样允许删除
	status := string(info.State)
	isRunning := status == "starting" || status == "up" || status == "ready" || status == "stopping"
	if isRunning {
		respondError(w, errors.ErrServiceRunning, fmt.Sprintf("service %s is running (status: %s), stop it first", name, status))
		return
	}

	// 生成服务目录路径
	var svcDir string
	if s.pathValidator != nil {
		svcDir = filepath.Join(s.pathValidator.baseDir, "services", name)
	} else {
		svcDir = filepath.Join("/etc/supd/services", name)
	}

	// REQ-I-006 / R-02-002 修复：原地保留 data/ 目录，遍历删除 svcDir 下除 data 外的所有条目，
	// 消除“搬迁 data/ 到隐藏目录 → RemoveAll → 搬回”的崩溃丢失窗口。
	entries, rerr := os.ReadDir(svcDir)
	if rerr != nil {
		if !os.IsNotExist(rerr) {
			respondError(w, errors.ErrInternal, fmt.Sprintf("failed to read service directory: %v", rerr))
			return
		}
	} else {
		hasData := false
		for _, entry := range entries {
			if entry.Name() == "data" && entry.IsDir() {
				hasData = true
				continue
			}
			if err := os.RemoveAll(filepath.Join(svcDir, entry.Name())); err != nil {
				respondError(w, errors.ErrInternal, fmt.Sprintf("failed to remove service entry %s: %v", entry.Name(), err))
				return
			}
		}
		if !hasData {
			if err := os.RemoveAll(svcDir); err != nil {
				respondError(w, errors.ErrInternal, fmt.Sprintf("failed to remove service directory: %v", err))
				return
			}
		}
	}

	respondJSON(w, http.StatusOK, map[string]string{
		"name":    name,
		"message": "service deleted",
	})
}

func validateServiceIsolationRequest(req CreateServiceRequest) error {
	if req.System != "" {
		if !isValidServiceName(req.System) {
			return fmt.Errorf("system: invalid value %q, must match ^[a-z][a-z0-9-]*$", req.System)
		}
		if req.Runtime != "" {
			return fmt.Errorf("system and runtime are mutually exclusive: outer runtime %q is not visible inside virtual system %q", req.Runtime, req.System)
		}
		if req.ReadOnlyHostSystem {
			return fmt.Errorf("readonly_host_system cannot be true when system %q is set", req.System)
		}
	}
	if len(req.Mounts) > 0 {
		if _, err := config.ValidateMountList("mounts", req.Mounts); err != nil {
			return err
		}
	}
	return nil
}

// serviceRequestToConfig 将 API 请求转为 ServiceConfig
func serviceRequestToConfig(req CreateServiceRequest) map[string]any {
	cfg := map[string]any{
		"name":        req.Name,
		"version":     req.Version,
		"description": req.Description,
		"icon":        req.Icon,
		"command":     []string(req.Command),
		"runtime":     req.Runtime,
		"user":        req.User,
		"group":       req.Group,
		"workdir":     req.Workdir,
		"depends_on":  req.DependsOn,
		"tags":        req.Tags,
	}
	if req.Autostart != nil {
		cfg["autostart"] = *req.Autostart
	}
	if req.System != "" {
		cfg["system"] = req.System
	}
	if req.ReadOnlyHostSystem {
		cfg["readonly_host_system"] = true
	}
	if len(req.Mounts) > 0 {
		cfg["mounts"] = req.Mounts
	}
	if req.UID != nil {
		cfg["uid"] = *req.UID
	}
	if req.GID != nil {
		cfg["gid"] = *req.GID
	}
	if len(req.Groups) > 0 {
		cfg["groups"] = req.Groups
	}
	// K-06-2 修复：负数 max_dir_size_mb 透传给 ValidateService 返回 400，不再静默丢弃
	if req.MaxDirSizeMB != 0 {
		cfg["max_dir_size_mb"] = req.MaxDirSizeMB
	}
	if req.OnDiskExceeded != "" {
		cfg["on_disk_exceeded"] = req.OnDiskExceeded
	}
	if req.OrphanPolicy != "" {
		cfg["orphan_policy"] = req.OrphanPolicy
	}
	if req.Package != nil {
		cfg["package"] = req.Package
	}
	// E-09-002/F-01-001 修复：补充完整配置块
	if req.Readiness != nil {
		r := map[string]any{"type": req.Readiness.Type}
		if req.Readiness.Fd != 0 {
			r["fd"] = req.Readiness.Fd
		}
		if req.Readiness.Port != 0 {
			r["port"] = req.Readiness.Port
		}
		if req.Readiness.URL != "" {
			r["url"] = req.Readiness.URL
		}
		if req.Readiness.ExpectedStatus != 0 {
			r["expected_status"] = req.Readiness.ExpectedStatus
		}
		if len(req.Readiness.Check) > 0 {
			r["check"] = req.Readiness.Check
		}
		if req.Readiness.IntervalSeconds != 0 {
			r["interval_seconds"] = req.Readiness.IntervalSeconds
		}
		if req.Readiness.TimeoutSeconds != 0 {
			r["timeout_seconds"] = req.Readiness.TimeoutSeconds
		}
		cfg["readiness"] = r
	}
	if req.Restart != nil {
		r := map[string]any{"policy": req.Restart.Policy}
		if req.Restart.BackoffMs != nil {
			r["backoff_ms"] = *req.Restart.BackoffMs
		}
		if req.Restart.MaxBackoffMs != nil {
			r["max_backoff_ms"] = *req.Restart.MaxBackoffMs
		}
		if req.Restart.Multiplier != nil {
			r["multiplier"] = *req.Restart.Multiplier
		}
		if req.Restart.MaxRetries != nil {
			r["max_retries"] = *req.Restart.MaxRetries
		}
		if req.Restart.ResetAfterSeconds != nil {
			r["reset_after_seconds"] = *req.Restart.ResetAfterSeconds
		}
		cfg["restart"] = r
	}
	if req.Stop != nil {
		s := map[string]any{}
		if req.Stop.GraceSeconds != 0 {
			s["grace_seconds"] = req.Stop.GraceSeconds
		}
		if req.Stop.TimeoutSeconds != 0 {
			s["timeout_seconds"] = req.Stop.TimeoutSeconds
		}
		if len(s) > 0 {
			cfg["stop"] = s
		}
	}
	if req.Logging != nil {
		l := map[string]any{}
		if req.Logging.Enabled != nil {
			l["enabled"] = *req.Logging.Enabled
		}
		if req.Logging.MaxSizeMB != 0 {
			l["max_size_mb"] = req.Logging.MaxSizeMB
		}
		if req.Logging.MaxFiles != 0 {
			l["max_files"] = req.Logging.MaxFiles
		}
		if len(l) > 0 {
			cfg["logging"] = l
		}
	}
	if req.Signals != nil {
		s := map[string]any{}
		if req.Signals.Reload != "" {
			s["reload"] = req.Signals.Reload
		}
		if req.Signals.RotateLogs != "" {
			s["rotate_logs"] = req.Signals.RotateLogs
		}
		if req.Signals.GracefulQuit != "" {
			s["graceful_quit"] = req.Signals.GracefulQuit
		}
		if len(s) > 0 {
			cfg["signals"] = s
		}
	}
	return cfg
}
