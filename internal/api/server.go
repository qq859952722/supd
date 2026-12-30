package api

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	chiMiddleware "github.com/go-chi/chi/v5/middleware"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/extension"
	"github.com/supdorg/supd/internal/guard"
	"github.com/supdorg/supd/internal/logging"
	"github.com/supdorg/supd/internal/watch"
)

// Server HTTP API 服务器。
// REQ-I-001, REQ-I-002: chi 路由注册 + HTTP 服务器
type Server struct {
	router     chi.Router
	httpServer *http.Server
	config     *config.Config

	// 依赖注入接口（由 adapters.go 中的 Core*Provider 实现）
	stateProvider        StateProvider
	serviceOperator      ServiceOperator
	extProvider          ExtensionProvider
	taskProvider         TaskProvider
	cronProvider         CronProvider
	settingsProvider     SettingsProvider
	runtimeProvider      RuntimeProvider
	systemProvider       SystemProvider
	fileProvider         FileProvider
	authProvider         AuthProvider
	logProvider          LogProvider
	watchProvider        WatchProvider
	serviceHistoryGetter ServiceHistoryGetter
	operationProvider     OperationProvider
	notificationProvider  NotificationProvider
	virtualSystemProvider VirtualSystemProvider
	snapEngine            *guard.ProcessSnapshotEngine
	orphanGuard           *guard.OrphanGuard
	storageGuard          *guard.StorageGuard
	reloadManager         *watch.ReloadManager
	reloadCallback        func(source string) *ReloadCallbackResult
	configUpdatedHook     func(cfg *config.Config) // F-06-001 修复：PUT /api/settings 后同步全部运行期组件
	serviceLogHub         *logging.ServiceLogHub
	runLogHub             *logging.RunLogHub
	eventRing             *EventRingBuffer
	longPollLimiter      *LongPollLimiter
	pathValidator        *PathValidator
	draining             atomic.Bool
	httpServerMu         sync.RWMutex
}

// NewServer 创建并配置 API 服务器。
func NewServer(cfg *config.Config) *Server {
	s := &Server{
		router:          chi.NewRouter(),
		config:          cfg,
		longPollLimiter: NewLongPollLimiter(GlobalLongPollLimit, PerClientLongPollLimit), // REQ-I-003: 长轮询并发限制器，全局50/单客户端5
	}

	s.setupMiddleware()
	s.setupRoutes()

	return s
}

// SetupStaticFiles 注册前端静态文件服务和 SPA fallback。
// REQ-F-002: 单二进制架构，前端通过 embed.FS 嵌入
func (s *Server) SetupStaticFiles(webFS http.FileSystem) {
	SetupStaticFiles(s.router, webFS)
}

// SetProviders 注入所有依赖接口。
// cmd/supd 中调用此方法完成依赖注入。
func (s *Server) SetProviders(
	stateProvider StateProvider,
	serviceOperator ServiceOperator,
	extProvider ExtensionProvider,
	taskProvider TaskProvider,
	cronProvider CronProvider,
	settingsProvider SettingsProvider,
	runtimeProvider RuntimeProvider,
	systemProvider SystemProvider,
	fileProvider FileProvider,
	authProvider AuthProvider,
	logProvider LogProvider,
	watchProvider WatchProvider,
	serviceHistoryGetter ServiceHistoryGetter,
	eventRing *EventRingBuffer,
	pathValidator *PathValidator,
) {
	s.stateProvider = stateProvider
	s.serviceOperator = serviceOperator
	s.extProvider = extProvider
	s.taskProvider = taskProvider
	s.cronProvider = cronProvider
	s.settingsProvider = settingsProvider
	if csp, ok := settingsProvider.(*ConfigSettingsProvider); ok && csp.OnConfigUpdated == nil {
		csp.OnConfigUpdated = s.onSettingsCommitted
	}
	s.runtimeProvider = runtimeProvider
	s.systemProvider = systemProvider
	s.fileProvider = fileProvider
	s.authProvider = authProvider
	s.logProvider = logProvider
	s.watchProvider = watchProvider
	s.serviceHistoryGetter = serviceHistoryGetter
	s.eventRing = eventRing
	s.pathValidator = pathValidator
}

// SetOperationProvider 注入操作中心 Provider（5 个核心操作端点及执行历史端点依赖）。
func (s *Server) SetOperationProvider(op OperationProvider) {
	s.operationProvider = op
}

// SetNotificationProvider 注入通知中心 Provider（通知中心 7 个端点依赖）。
func (s *Server) SetNotificationProvider(np NotificationProvider) {
	s.notificationProvider = np
}

// panicRecoverer 自定义 panic 恢复中间件
// C-02-003 修复：chi 的 Recoverer 中间件 panic 时返回纯文本 "Internal Server Error"，
// 改为返回与 respondError 一致的 JSON 格式错误响应 {"error":{"code":"INTERNAL_ERROR",...}}
func panicRecoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rv := recover(); rv != nil {
				slog.Error("panic recovered",
					"error", rv,
					"stack", string(debug.Stack()),
					"method", r.Method,
					"path", r.URL.Path,
				)
				// H-04-001 修复：响应体固定返回 "internal server error"，不泄露 rv 值（rv 仅记录到 slog）
				err := errors.NewServiceError(errors.ErrInternal, "internal server error")
				errors.WriteErrorResponse(w, err)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// setupMiddleware 配置全局中间件。
// SetDraining 标记关机阶段；之后新的非只读 API 请求返回 503。
func (s *Server) SetDraining() {
	s.draining.Store(true)
}

func (s *Server) shutdownMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.draining.Load() && r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			errors.WriteErrorResponse(w, errors.NewServiceError(errors.ErrServiceBusy, "supd 正在关机，暂不接受新请求"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) setupMiddleware() {
	r := s.router

	// chi 内置中间件
	// NOTE: 不使用 chiMiddleware.RealIP — 它会用 X-Forwarded-For 覆盖 r.RemoteAddr，
	// 导致 local_skip 认证模式可被伪造 IP 头绕过（H-05-001）。
	// 如需支持反向代理，应显式校验上游可信后再解析 XFF。
	r.Use(chiMiddleware.RequestID)
	r.Use(accessLogMiddleware)
	// C-02-003 修复：使用自定义 panic 恢复中间件，返回 JSON 格式错误响应
	// （替代 chi Recoverer 的纯文本 "Internal Server Error"）
	r.Use(panicRecoverer)
	r.Use(s.shutdownMiddleware)

	// 动态认证中间件：无条件注册，每次请求动态读取最新 Settings（修复 D-02-001 空 auth_mode 启动后运行期切换无效）
	r.Use(DynamicAuthMiddleware(func() (string, string, []string) {
		if csp, ok := s.settingsProvider.(*ConfigSettingsProvider); ok {
			if st := csp.GetSettings(); st != nil {
				return st.AuthMode, st.AuthToken, st.LocalNetworks
			}
		}
		s.httpServerMu.RLock()
		cfg := s.config
		s.httpServerMu.RUnlock()
		if cfg != nil {
			return cfg.Settings.AuthMode, cfg.Settings.AuthToken, cfg.Settings.LocalNetworks
		}
		return "", "", nil
	}))
}

type discoveryUpdater interface {
	SetDiscovery(*watch.DiscoveryResult)
}

type configUpdater interface {
	SetConfig(*config.Config)
}

func (s *Server) registeredProviders() []any {
	return []any{
		s.stateProvider,
		s.serviceOperator,
		s.extProvider,
		s.cronProvider,
		s.settingsProvider,
		s.runtimeProvider,
		s.systemProvider,
		s.fileProvider,
		s.authProvider,
		s.watchProvider,
		s.virtualSystemProvider,
	}
}

// UpdateDiscovery 热重载后更新所有支持刷新 Discovery 引用的 providers
// N-04-001 / J-01-001 修复：统一通过 discoveryUpdater 接口遍历刷新
func (s *Server) UpdateDiscovery(d *watch.DiscoveryResult) {
	if d == nil {
		return
	}
	for _, p := range s.registeredProviders() {
		if u, ok := p.(discoveryUpdater); ok {
			u.SetDiscovery(d)
		}
	}
}

// SetConfigUpdatedHook 注入 PUT /api/settings 后的全局运行期组件同步回调（F-06-001）。
func (s *Server) SetConfigUpdatedHook(fn func(cfg *config.Config)) {
	s.httpServerMu.Lock()
	s.configUpdatedHook = fn
	s.httpServerMu.Unlock()
}

// UpdateConfig 热重载后并发安全地更新所有支持刷新 Config 引用的 providers（B-06-002 / D-EX-001 / J-01-001 修复）。
func (s *Server) UpdateConfig(cfg *config.Config) {
	s.applyConfigUpdate(cfg, true)
}

// onSettingsCommitted 由 ConfigSettingsProvider 提交落盘后触发：同步下游组件但跳过回写 settingsProvider 自身，
// 防止并发写设置场景下旧通知反向调用 csp.SetConfig 导致已提交配置倒退（H-07-EX-01）。
func (s *Server) onSettingsCommitted(cfg *config.Config) {
	s.applyConfigUpdate(cfg, false)
}

func (s *Server) applyConfigUpdate(cfg *config.Config, updateSettingsProvider bool) {
	if cfg == nil {
		return
	}
	s.httpServerMu.Lock()
	s.config = cfg
	hook := s.configUpdatedHook
	s.httpServerMu.Unlock()
	for _, p := range s.registeredProviders() {
		if !updateSettingsProvider && p == s.settingsProvider {
			continue
		}
		if u, ok := p.(configUpdater); ok {
			u.SetConfig(cfg)
		}
	}
	if s.orphanGuard != nil {
		s.orphanGuard.UpdateConfig(cfg.Settings.OrphanGuard)
	}
	if s.storageGuard != nil {
		s.storageGuard.UpdateConfig(cfg.Settings.StorageGuard)
	}
	// K-04-1 修复：PUT /api/settings 路径也直接生效日志级别与轮转参数（不依赖 fsnotify）
	if cfg.Settings.LogLevel != "" {
		logging.SetSupdLogLevel(cfg.Settings.LogLevel)
	}
	logging.SetSupdLogRotation(cfg.Settings.LogMaxSizeMB, cfg.Settings.LogMaxFiles)
	if hook != nil {
		hook(cfg)
	}
}

// currentConfig 并发安全地读取当前全局配置指针（RACE-2 修复）。
func (s *Server) currentConfig() *config.Config {
	s.httpServerMu.RLock()
	cfg := s.config
	s.httpServerMu.RUnlock()
	return cfg
}

// maxUploadBytes 返回当前生效的上传大小上限（字节）。
// D-06-1 修复：优先读取动态 settingsProvider，其次回退当前全局配置，最后回退默认 100MB。
func (s *Server) maxUploadBytes() int64 {
	if s.settingsProvider != nil {
		if settings := s.settingsProvider.GetSettings(); settings != nil && settings.MaxUploadSizeMB > 0 {
			return int64(settings.MaxUploadSizeMB) * 1024 * 1024
		}
	}
	if cfg := s.currentConfig(); cfg != nil && cfg.Settings.MaxUploadSizeMB > 0 {
		return int64(cfg.Settings.MaxUploadSizeMB) * 1024 * 1024
	}
	return int64(MaxUploadSize)
}

// isExtensionRunning 检查指定扩展（按全局/服务作用域）当前是否存在 running 或 pending 任务（D-07-2 修复）。
// 同时检查 ConcurrencyManager 活跃 tracker（覆盖 cron/lifecycle/on_demand 全路径）与 TaskProvider 记录。
func (s *Server) isExtensionRunning(name, service string) bool {
	if checker, ok := s.extProvider.(interface{ IsExtensionRunning(name, service string) bool }); ok {
		if checker.IsExtensionRunning(name, service) {
			return true
		}
	}
	if s.taskProvider == nil {
		return false
	}
	runs := s.taskProvider.ListRuns(extension.RunFilter{
		ExtensionName: name,
		ServiceName:   service,
	})
	for _, run := range runs {
		if run == nil {
			continue
		}
		// service == "" 时仅匹配全局扩展任务，避免同名服务扩展阻塞全局扩展删除
		if service == "" && run.ServiceName != "" {
			continue
		}
		if run.State == extension.TaskRunning || run.State == extension.TaskPending {
			return true
		}
	}
	return false
}

// SetVirtualSystemProvider 注入虚拟系统管理 Provider。
func (s *Server) SetVirtualSystemProvider(p VirtualSystemProvider) {
	s.virtualSystemProvider = p
}

// SetLogHubs 注入服务日志与扩展任务日志 post-flush 唤醒中心（G-02-01）。
func (s *Server) SetLogHubs(svcHub *logging.ServiceLogHub, runHub *logging.RunLogHub) {
	s.serviceLogHub = svcHub
	s.runLogHub = runHub
}

// SetGuardEngines 注入单遍进程快照引擎、容器孤儿治理引擎与低唤醒目录空间防爆盘引擎。
func (s *Server) SetGuardEngines(snap *guard.ProcessSnapshotEngine, orphan *guard.OrphanGuard, storage *guard.StorageGuard) {
	s.snapEngine = snap
	s.orphanGuard = orphan
	s.storageGuard = storage
}

// ReloadCallbackResult 统一热重载回调结果（A-06-3）。
type ReloadCallbackResult struct {
	Discovery        *watch.DiscoveryResult
	ImmediateChanges int
	PendingChanges   int
	ErrorCount       int
	ErrorDetails     []map[string]string
}

// SetReloadManager 注入热重载管理器，供服务详情页展示待生效变更（A-06-2）。
func (s *Server) SetReloadManager(rm *watch.ReloadManager) {
	s.reloadManager = rm
}

// SetReloadCallback 注入统一热重载回调，使 POST /api/reload 与服务写操作共用 applyReload 链路（A-06-3）。
func (s *Server) SetReloadCallback(fn func(source string) *ReloadCallbackResult) {
	s.reloadCallback = fn
}

// SettingsProvider 返回已注入的 SettingsProvider。
func (s *Server) SettingsProvider() (SettingsProvider, bool) {
	return s.settingsProvider, s.settingsProvider != nil
}

// StateProvider 返回已注入的 StateProvider（线程安全读取服务状态与配置快照）。
func (s *Server) StateProvider() (StateProvider, bool) {
	return s.stateProvider, s.stateProvider != nil
}

// setupRoutes 注册所有 API 路由（含服务/扩展/文件/设置/操作/通知/虚拟系统共 106 端点，含 /api/health/、/api/auth/verify/ 尾斜杠兼容路由）。
func (s *Server) setupRoutes() {
	r := s.router

	r.Route("/api", func(r chi.Router) {
		// 健康检查（兼容尾斜杠，避免反向代理/监控探针 404）
		healthHandler := func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			if _, err := w.Write([]byte(`{"status":"ok"}`)); err != nil {
				slog.Warn("failed to write health check response", "error", err)
			}
		}
		r.Get("/health", healthHandler)
		r.Get("/health/", healthHandler)

		// 认证（兼容尾斜杠，显式注册避免 RedirectSlashes 丢失 POST 方法）
		// REQ-I-002: POST /api/auth/verify
		r.Post("/auth/verify", s.handleAuthVerify)
		r.Post("/auth/verify/", s.handleAuthVerify)

		// 服务管理
		// REQ-I-001: 服务 CRUD 端点
		r.Route("/services", func(r chi.Router) {
			r.Get("/", s.handleListServices)                 // GET /api/services
			r.Post("/", s.handleCreateService)               // POST /api/services
			r.Post("/import", s.handleImportService)         // POST /api/services/import
			r.Post("/import/confirm", s.handleImportConfirm) // POST /api/services/import/confirm
			r.Post("/start", s.handleStartAllServices)       // POST /api/services/start (批量启动)
			r.Post("/stop", s.handleStopAllServices)         // POST /api/services/stop (批量停止)

			r.Route("/{name}", func(r chi.Router) {
				r.Get("/", s.handleGetService)       // GET /api/services/{name}
				r.Put("/", s.handleUpdateService)    // PUT /api/services/{name}
				r.Delete("/", s.handleDeleteService) // DELETE /api/services/{name}

				// 服务操作
				r.Post("/start", s.handleStartService)              // POST /api/services/{name}/start
				r.Post("/stop", s.handleStopService)                // POST /api/services/{name}/stop
				r.Post("/restart", s.handleRestartService)          // POST /api/services/{name}/restart
				r.Post("/signal", s.handleSignalService)            // POST /api/services/{name}/signal
				r.Post("/force-stop", s.handleForceStopService)     // POST /api/services/{name}/force-stop
				r.Post("/clear-failed", s.handleClearFailedService) // POST /api/services/{name}/clear-failed
				r.Put("/config", s.handleUpdateServiceConfig)       // PUT /api/services/{name}/config
				r.Put("/env", s.handleSaveServiceEnv)               // PUT /api/services/{name}/env

				// 服务日志
				r.Get("/logs", s.handleServiceLogs)       // GET /api/services/{name}/logs
				r.Get("/logs/search", s.handleSearchLogs) // GET /api/services/{name}/logs/search

				// 服务资源
				r.Get("/resources", s.handleServiceResources) // GET /api/services/{name}/resources
				r.Get("/processes", s.handleServiceProcesses) // GET /api/services/{name}/processes

				// 服务历史
				r.Get("/history", s.handleServiceHistory) // GET /api/services/{name}/history
				r.Get("/deaths", s.handleServiceDeaths)   // GET /api/services/{name}/deaths

				// 服务导入导出
				r.Get("/export", s.handleExportService)               // GET /api/services/{name}/export[?profile=<name>]
				r.Get("/export-profiles", s.handleListExportProfiles) // GET /api/services/{name}/export-profiles

				// 服务级扩展
				r.Route("/extensions", func(r chi.Router) {
					r.Get("/", s.handleListServiceExtensions)
					r.Post("/", s.handleCreateServiceExtension)

					r.Route("/{ext}", func(r chi.Router) {
						r.Get("/", s.handleGetServiceExtension)
						r.Put("/", s.handleUpdateServiceExtension)
						r.Delete("/", s.handleDeleteServiceExtension)
						r.Put("/env", s.handleSaveServiceExtensionEnv)
						r.Post("/run", s.handleRunServiceExtension)
					})
				})
			})
		})

		// 全局扩展
		r.Route("/extensions", func(r chi.Router) {
			r.Get("/", s.handleListExtensions)
			r.Post("/", s.handleCreateExtension)
			r.Post("/import", s.handleImportExtension)
			r.Post("/import/confirm", s.handleImportExtensionConfirm)

			r.Route("/{name}", func(r chi.Router) {
				r.Get("/", s.handleGetExtension)
				r.Put("/", s.handleUpdateExtension)
				r.Delete("/", s.handleDeleteExtension)
				r.Put("/env", s.handleSaveExtensionEnv)
				r.Post("/run", s.handleRunExtension)
				r.Get("/status", s.handleGetExtensionStatus)
				r.Get("/export", s.handleExportExtension)
			})

			// 任务
			r.Route("/runs", func(r chi.Router) {
				r.Get("/", s.handleListRuns)
				r.Delete("/", s.handleClearRuns)

				r.Route("/{runID}", func(r chi.Router) {
					r.Get("/", s.handleGetRun)
					r.Get("/logs", s.handleGetRunLogs)
					r.Delete("/logs", s.handleDeleteRunLogs)
					r.Post("/cancel", s.handleCancelRun)
				})
			})
		})

		// 定时任务
		r.Get("/cron", s.handleListCron)
		r.Get("/cron/history", s.handleCronHistory)

		// 事件流
		// REQ-I-003: 长轮询端点（挂载并发限制器：全局50/单客户端5）
		r.With(s.longPollLimiter.Middleware()).Get("/events", s.handleEvents)

		// 文件操作
		r.Route("/files", func(r chi.Router) {
			r.Get("/tree", s.handleFileTree)
			r.Get("/", s.handleReadFile)
			r.Put("/", s.handleWriteFile)
			r.Post("/", s.handleCreateFile)
			r.Delete("/", s.handleDeleteFile)
			r.Post("/move", s.handleMoveFile)
			r.Post("/upload", s.handleUploadFile)
			r.Get("/history", s.handleFileHistory)
			r.Post("/rollback", s.handleRollbackFile)
			r.Post("/validate", s.handleValidateFile)
			r.Post("/snapshot", s.handleSnapshotFile)
		})

		// 设置
		r.Route("/settings", func(r chi.Router) {
			r.Get("/", s.handleGetSettings)
			r.Put("/", s.handleUpdateSettings)
			r.Get("/env", s.handleGetEnv)
			r.Put("/env", s.handleUpdateEnv)
			r.Get("/runtimes", s.handleGetRuntimesConfig)
			r.Put("/runtimes", s.handleUpdateRuntimesConfig)
		})

		// 运行时
		r.Route("/runtimes", func(r chi.Router) {
			r.Get("/", s.handleListRuntimes)
			r.Post("/upload", s.handleUploadRuntime)

			r.Route("/{name}", func(r chi.Router) {
				r.Delete("/", s.handleDeleteRuntime)
			})
		})

		// 虚拟系统管理（仅元数据与生命周期，不暴露命令执行接口）
		r.Route("/systems", func(r chi.Router) {
			r.Get("/", s.handleListVirtualSystems)        // GET  /api/systems
			r.Post("/import", s.handleImportVirtualSystem) // POST /api/systems/import
			r.Route("/{name}", func(r chi.Router) {
				r.Get("/", s.handleGetVirtualSystem)          // GET    /api/systems/{name}
				r.Put("/", s.handleUpdateVirtualSystem)       // PUT    /api/systems/{name}
				r.Post("/clone", s.handleCloneVirtualSystem)  // POST   /api/systems/{name}/clone
				r.Delete("/", s.handleDeleteVirtualSystem)    // DELETE /api/systems/{name}
			})
		})

		// 系统
		r.Route("/system", func(r chi.Router) {
			r.Get("/status", s.handleSystemStatus)
			r.Get("/diagnostic", s.handleDiagnostic)
			r.Get("/events/recent", s.handleRecentEvents)
			// 容器孤儿进程治理（v0.3.0）
			r.Get("/orphans", s.handleGetOrphans)
			r.Post("/orphans/kill", s.handleKillOrphans)
			r.Post("/orphans/ignore", s.handleIgnoreOrphan)
			r.Delete("/orphans/ignore", s.handleUnignoreOrphan)
			// 低唤醒目录空间防爆盘（v0.3.0）
			r.Get("/storage", s.handleGetStorage)
			r.Post("/storage/refresh", s.handleRefreshStorage)
		})

		// 热重载
		// N-04-002 修复：POST /api/reload 手动触发配置热重载
		r.Post("/reload", s.handleReload)

		// 操作中心（查询/触发与执行历史管理）
		r.Route("/operations", func(r chi.Router) {
			r.Get("/", s.handleListOperations) // GET /api/operations
			r.Route("/{id}", func(r chi.Router) {
				r.Get("/", s.handleGetOperation)     // GET /api/operations/{id}
				r.Post("/run", s.handleRunOperation) // POST /api/operations/{id}/run
			})
		})
		r.Route("/operation-executions", func(r chi.Router) {
			r.Get("/", s.handleListOperationExecutions)     // GET    /api/operation-executions
			r.Delete("/", s.handleDeleteAllOperationExecutions) // DELETE /api/operation-executions（清空）
			r.Route("/{id}", func(r chi.Router) {
				r.Get("/", s.handleGetOperationExecution)    // GET    /api/operation-executions/{id}
				r.Delete("/", s.handleDeleteOperationExecution) // DELETE /api/operation-executions/{id}
			})
		})

		// 通知中心（Topic 与通知查询、已读与清理）
		// 明确不存在通知写 API（设计稿 §八：POST /api/notifications 与
		// POST /api/notifications/topics/{id}/notifications 均被否定）。
		r.Route("/notifications", func(r chi.Router) {
			r.Route("/topics", func(r chi.Router) {
				r.Get("/", s.handleListTopics)         // GET    /api/notifications/topics
				r.Delete("/", s.handleDeleteAllTopics) // DELETE /api/notifications/topics （清空软删）
				r.Route("/{id}", func(r chi.Router) {
					r.Get("/", s.handleGetTopic)       // GET    /api/notifications/topics/{id}
					r.Delete("/", s.handleDeleteTopic) // DELETE /api/notifications/topics/{id} （软删）
					r.Post("/read", s.handleReadTopic) // POST   /api/notifications/topics/{id}/read
				})
			})
			r.Post("/read-all", s.handleReadAll) // POST /api/notifications/read-all
			// changes 长轮询：复用 s.longPollLimiter（与 /api/events 共用全局50/单客户端5，超限503/SERVICE_BUSY）。
			r.Get("/changes", s.handleChanges) // GET /api/notifications/changes?epoch=&since=&wait=
		})
	})

	// N-01-001 / WP7-004 / D-EX-01 修复：未知路由与方法不允许返回结构化 JSON，且严格遵守 26 错误码红线（复用 INVALID_REQUEST）
	r.NotFound(writeNotFoundJSON)
	r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		respondJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"error": map[string]any{
				"code":    string(errors.ErrInvalidRequest),
				"message": fmt.Sprintf("method %s not allowed for %s", r.Method, r.URL.Path),
			},
		})
	})
}

// writeNotFoundJSON 返回统一的结构化 404 JSON 响应，严守 26 错误码红线（复用 INVALID_REQUEST）。
func writeNotFoundJSON(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusNotFound, map[string]any{
		"error": map[string]any{
			"code":    string(errors.ErrInvalidRequest),
			"message": "endpoint not found: " + r.URL.Path,
		},
	})
}

// Start 启动 HTTP 服务器。
// addrReady 在 net.Listen 成功、Serve 开始前被调用一次，传入实际监听地址
// （解决 :0 动态端口、IPv6 双栈显示等问题）。传 nil 表示不需要回调。
// 返回值：Serve 退出时的错误（语义同原 ListenAndServe）。
func (s *Server) Start(addrReady func(addr string)) error {
	addr := ":7979"
	if s.config != nil && s.config.Settings.HTTPListen != "" {
		addr = s.config.Settings.HTTPListen
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	actual := ln.Addr().String()
	server := &http.Server{
		Handler:           s.router,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second, // D-03-001 修复：限制空闲 keep-alive 连接生命周期
	}
	s.httpServerMu.Lock()
	s.httpServer = server
	s.httpServerMu.Unlock()
	if addrReady != nil {
		addrReady(actual)
	}
	return server.Serve(ln)
}

// Stop 优雅关闭 HTTP 服务器。
func (s *Server) Stop(ctx context.Context) error {
	s.httpServerMu.RLock()
	server := s.httpServer
	s.httpServerMu.RUnlock()
	if server == nil {
		return nil
	}
	return server.Shutdown(ctx)
}

// Router 返回底层 chi.Router，供外部使用（如静态文件服务）。
func (s *Server) Router() chi.Router {
	return s.router
}
