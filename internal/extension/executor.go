package extension

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	supderr "github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/logging"
	"github.com/supdorg/supd/internal/notification"
	"github.com/supdorg/supd/internal/nsenter"
	"github.com/supdorg/supd/internal/safego"
	"github.com/supdorg/supd/internal/stream"
)

// Executor 扩展执行器
// REQ-F-016: 11步执行流程编排
type Executor struct {
	logDir  string
	baseDir string
	mu      sync.RWMutex // 保护运行期配置与运行时映射读写互斥

	// REQ-F-028, REQ-F-029: runtime 别名解析
	runtimes              map[string]string // config.yaml 声明的运行时
	discoveredRuntimes    map[string]string // 扫描发现的运行时
	defaultTimeoutSeconds int               // K-04-1: config.yaml 的 extension_default_timeout_seconds

	// notifySink 通知接收点（未注入时通知不落库）。
	// notifyDropped 队列满时丢弃的 notify 计数。
	notifySink    notification.NotifySink
	notifyDropped atomic.Int64

	// activeProcs 追踪运行中扩展进程，供关机超时同步强杀（WP1-EX-02）。
	activeProcsMu sync.Mutex
	activeProcs   map[string]*core.Process

	// svcLogHub / runLogHub 日志中心（经 SetLogHubs 注入，不破坏 NewExecutor 签名）。
	svcLogHub *logging.ServiceLogHub
	runLogHub *logging.RunLogHub

	// onIsolatedStart 隔离扩展启动回调（C-06 / A-14-02：登记扩展进程的 Mount Namespace inode 至孤儿治理血缘表）。
	onIsolatedStart func(mountNSInode uint64, serviceName, extName, systemName string)
}

// SetOnIsolatedStart 注册隔离扩展启动回调，用于将扩展的 Mount Namespace inode 登记至孤儿治理血缘表（C-06 / A-14-02）。
func (e *Executor) SetOnIsolatedStart(fn func(mountNSInode uint64, serviceName, extName, systemName string)) {
	e.mu.Lock()
	e.onIsolatedStart = fn
	e.mu.Unlock()
}

// SetLogHubs 注入共享服务日志中心与扩展任务日志唤醒中心（G-01-EX-01, G-02-01）。
func (e *Executor) SetLogHubs(svcHub *logging.ServiceLogHub, runHub *logging.RunLogHub) {
	e.mu.Lock()
	e.svcLogHub = svcHub
	e.runLogHub = runHub
	e.mu.Unlock()
}

// RunLogHub 返回已注入的扩展任务日志唤醒中心。
func (e *Executor) RunLogHub() *logging.RunLogHub {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.runLogHub
}

func (e *Executor) notifyIsolatedStart(mountNSInode uint64, serviceName, extName, systemName string) {
	if mountNSInode == 0 {
		return
	}
	e.mu.RLock()
	fn := e.onIsolatedStart
	e.mu.RUnlock()
	if fn != nil {
		fn(mountNSInode, serviceName, extName, systemName)
	}
}

func (e *Executor) registerActiveProc(runID string, proc *core.Process) {
	if runID == "" || proc == nil {
		return
	}
	e.activeProcsMu.Lock()
	if e.activeProcs == nil {
		e.activeProcs = make(map[string]*core.Process)
	}
	e.activeProcs[runID] = proc
	e.activeProcsMu.Unlock()
}

func (e *Executor) unregisterActiveProc(runID string) {
	if runID == "" {
		return
	}
	e.activeProcsMu.Lock()
	delete(e.activeProcs, runID)
	e.activeProcsMu.Unlock()
}

// KillAllRunning 同步强杀所有运行中扩展进程组及主 PID（关机超时兜底，WP1-EX-02）。
func (e *Executor) KillAllRunning() int {
	e.activeProcsMu.Lock()
	procs := make([]*core.Process, 0, len(e.activeProcs))
	for _, p := range e.activeProcs {
		procs = append(procs, p)
	}
	e.activeProcsMu.Unlock()
	killed := 0
	for _, p := range procs {
		if p == nil {
			continue
		}
		if err := p.KillProcessGroup(); err != nil && !errors.Is(err, syscall.ESRCH) {
			slog.Warn("kill active extension process group failed", "pid", p.PID(), "error", err)
		}
		if pid := p.PID(); pid > 0 {
			if err := p.KillPIDVerified(syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				slog.Warn("kill active extension pid failed", "pid", pid, "error", err)
			}
		}
		killed++
	}
	return killed
}

// SetNotifySink 注入通知接收点。扩展 stdout 中合法的 ::notify:: 行写入日志外，
// 还会非阻塞 TryEnqueue 提交通知；nil 或队列满时被忽略（丢弃并计数），
// 不影响扩展执行与新任务状态。
func (e *Executor) SetNotifySink(sink notification.NotifySink) {
	e.mu.Lock()
	e.notifySink = sink
	e.mu.Unlock()
}

// NewExecutor 创建扩展执行器
// REQ-F-016: 初始化执行器，logDir 为日志根目录（如 /var/log/supd）
func NewExecutor(logDir, baseDir string) *Executor {
	return &Executor{
		logDir:  logDir,
		baseDir: baseDir,
	}
}

// SetRuntimes 设置运行时配置，用于 runtime 别名解析
// REQ-F-028: 三层运行时来源（config > scan > builtin）
// REQ-F-029: 运行时可用性校验
func (e *Executor) SetRuntimes(configRuntimes map[string]string, discoveredRuntimes map[string]string) {
	e.mu.Lock()
	e.runtimes = configRuntimes
	e.discoveredRuntimes = discoveredRuntimes
	e.mu.Unlock()
}

// SetDefaultTimeoutSeconds 并发安全更新扩展默认超时秒数（K-04-1 热重载立即生效）。
func (e *Executor) SetDefaultTimeoutSeconds(sec int) {
	if sec <= 0 {
		return
	}
	e.mu.Lock()
	e.defaultTimeoutSeconds = sec
	e.mu.Unlock()
}

// execContext 构建后的执行上下文（Steps 1-5 输出）
type execContext struct {
	runID      string
	envSlice   []string
	command    []string
	credential *syscall.Credential
	workDir    string
	systemName string
	isolation  *nsenter.IsolationSpec // 仅扩展需要运行在虚拟系统或虚拟路径隔离中时非 nil
}

// buildExecContext 构建执行上下文（Steps 2-5）
// REQ-F-016: 环境变量合并、命令构建、run_as 解析、工作目录确定
// runID 由调用方在 Step 1 生成后传入
func (e *Executor) buildExecContext(runID string, meta *config.ExtensionMeta, tc TriggerContext, mergedEnv []string) (*execContext, error) {
	isServiceLevel := tc.ServiceLevel || tc.ServiceName != ""

	// 判断生效的虚拟系统与挂载视图
	inheritService := tc.ServiceLevel && meta.EffectiveInheritServiceEnv()
	effectiveSystem := meta.System
	effectiveMounts := meta.Mounts
	effectiveROHost := false
	mountOwnerDir := tc.WorkDir
	if mountOwnerDir == "" {
		mountOwnerDir = e.baseDir
	}
	if inheritService {
		effectiveSystem = tc.ServiceSystem
		effectiveMounts = tc.ServiceMounts
		effectiveROHost = tc.ServiceReadOnlyHostSystem
		if tc.ServiceDir != "" {
			mountOwnerDir = tc.ServiceDir
		} else if tc.ServiceName != "" {
			mountOwnerDir = filepath.Join(e.baseDir, "services", tc.ServiceName)
		}
	}

	// 外层 runtime 与虚拟系统互斥校验
	if effectiveSystem != "" && meta.Runtime != "" {
		return nil, fmt.Errorf("extension %s: outer runtime %q is not visible inside virtual system %q (set inherit_service_env: false to run outside the virtual system)",
			meta.Name, meta.Runtime, effectiveSystem)
	}

	// 若服务私有扩展继承虚拟系统，SUPD_SERVICE_DIR 自动重写为虚拟系统内 /opt/<svc>
	hostServiceDir := tc.ServiceDir
	if inheritService && effectiveSystem != "" && tc.ServiceName != "" {
		tc.ServiceDir = "/opt/" + tc.ServiceName
	}

	// 加载虚拟系统配置（如有）
	var sysCfg *config.SystemConfig
	var sysRootFS string
	var sysDir string
	if effectiveSystem != "" {
		sysDir = filepath.Join(e.baseDir, "systems", effectiveSystem)
		sysRootFS = filepath.Join(sysDir, "rootfs")
		// H-06-01: 入口预检 rootfs 真实路径合法性（Fail-Closed，与 launcher.go / nsenter 对齐）
		resolvedRootFS, rerr := config.ValidateRootFSPath(sysRootFS)
		if rerr != nil {
			if !errors.Is(rerr, config.ErrInvalidRootFS) && errors.Is(rerr, os.ErrNotExist) {
				return nil, supderr.NewServiceError(supderr.ErrSystemNotFound,
					fmt.Sprintf("extension %s: virtual system %q rootfs not found", meta.Name, effectiveSystem))
			}
			return nil, supderr.NewServiceError(supderr.ErrServiceConfigInvalid,
				fmt.Sprintf("extension %s: virtual system %q rootfs invalid: %s", meta.Name, effectiveSystem, config.SanitizeBaseDir(e.baseDir, rerr.Error())))
		}
		sysRootFS = resolvedRootFS
		loaded, err := config.LoadSystem(filepath.Join(sysDir, "system.yaml"), effectiveSystem)
		if err != nil {
			return nil, fmt.Errorf("extension %s: load virtual system %q: %w", meta.Name, effectiveSystem, err)
		}
		sysCfg = loaded
	}

	// A-03-4 / WP2-10 修复：严格对齐实际进入的虚拟系统名（未进入则清空，全局/自有 system 进入则回填）
	tc.ServiceSystem = effectiveSystem

	// Step 2: 构造环境变量：os.Environ()（基础）+ 虚拟系统 env + 合并层级 env + 注入的 SUPD_* 上下文变量
	supdEnv := BuildSupdEnv(runID, meta.Name, tc)
	var baseEnv []string
	if sysCfg != nil {
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "PATH=") {
				continue
			}
			baseEnv = append(baseEnv, kv)
		}
		hasPath := false
		for k, v := range sysCfg.Env {
			if k == "PATH" {
				hasPath = true
			}
			baseEnv = append(baseEnv, k+"="+v)
		}
		if !hasPath {
			baseEnv = append(baseEnv, "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
		}
	} else {
		baseEnv = os.Environ()
	}
	envSlice := make([]string, 0, len(baseEnv)+len(mergedEnv)+len(supdEnv)+1)
	envSlice = append(envSlice, baseEnv...)
	envSlice = append(envSlice, mergedEnv...)
	envSlice = append(envSlice, supdEnv...)
	// 注入只读血缘来源标记（覆盖继承自服务的 SUPD_ORIGIN，防止扩展脱管孤儿被误归因给服务）
	envSlice = append(envSlice, "SUPD_ORIGIN=extension:"+meta.Name)
	// A-03-EX-06 修复：统一执行 last-wins 去重，确保隔离路径下 Python/Node/glibc 等 first-wins 运行时层级优先级与 os/exec 一致。
	envSlice = dedupEnvLastWins(envSlice)

	// 工作目录与 entry 路径解析
	workDir := e.baseDir
	if tc.WorkDir != "" {
		workDir = tc.WorkDir
	}
	if effectiveSystem != "" {
		if inheritService && tc.ServiceName != "" {
			workDir = "/opt/" + tc.ServiceName + "/extensions/" + meta.Name
		} else {
			workDir = "/opt/.supd-ext/" + meta.Name
		}
	}

	// Step 3: 构造命令：<runtime 路径> entry 或 entry
	runtimePath := ""
	if meta.Runtime != "" {
		e.mu.RLock()
		cfgRuntimes := e.runtimes
		discRuntimes := e.discoveredRuntimes
		e.mu.RUnlock()
		registry := config.BuildRegistryAt(e.baseDir, cfgRuntimes, discRuntimes)
		rt, err := config.Resolve(registry, meta.Runtime)
		if err != nil {
			return nil, fmt.Errorf("extension %s runtime %q: %w", meta.Name, meta.Runtime, err)
		}
		runtimePath = rt.AbsPath
	}
	entryPath := config.ResolvePath(workDir, meta.Entry)
	command := BuildCommand(meta.Runtime, runtimePath, entryPath)
	if len(command) == 0 {
		return nil, fmt.Errorf("extension %s: command is empty", meta.Name)
	}

	// Step 4 & 5: 执行身份解析
	var credential *syscall.Credential
	var isolation *nsenter.IsolationSpec

	if effectiveSystem != "" || len(effectiveMounts) > 0 {
		var mountLayers [][]config.MountSpec
		if sysCfg != nil && len(sysCfg.Mounts) > 0 {
			sysMounts, err := config.ResolveMountSpecs(sysDir, sysCfg.Mounts)
			if err != nil {
				return nil, fmt.Errorf("extension %s: system %s mounts: %w", meta.Name, effectiveSystem, err)
			}
			mountLayers = append(mountLayers, sysMounts)
		}
		if effectiveSystem != "" {
			if inheritService && tc.ServiceName != "" {
				svcRoot := hostServiceDir
				if svcRoot == "" {
					svcRoot = filepath.Join(e.baseDir, "services", tc.ServiceName)
				}
				if absSvc, err := filepath.Abs(svcRoot); err == nil {
					mountLayers = append(mountLayers, []config.MountSpec{{
						Source:   absSvc,
						Target:   "/opt/" + tc.ServiceName,
						ReadOnly: false,
					}})
				}
			} else if tc.WorkDir != "" {
				if absExt, err := filepath.Abs(tc.WorkDir); err == nil {
					mountLayers = append(mountLayers, []config.MountSpec{{
						Source:   absExt,
						Target:   "/opt/.supd-ext/" + meta.Name,
						ReadOnly: true,
					}})
				}
			}
		}
		if len(effectiveMounts) > 0 {
			extMounts, err := config.ResolveMountSpecs(mountOwnerDir, effectiveMounts)
			if err != nil {
				return nil, fmt.Errorf("extension %s: mounts: %w", meta.Name, err)
			}
			mountLayers = append(mountLayers, extMounts)
		}

		spec := &nsenter.IsolationSpec{
			RootFS:             sysRootFS,
			ReadOnlyHostSystem: effectiveROHost,
			Mounts:             config.MergeMounts(mountLayers...),
			Workdir:            workDir,
			Command:            command,
			Env:                envSlice,
		}
		if sysCfg != nil {
			spec.ReadOnlyRoot = sysCfg.ReadOnly
			spec.InheritHostNetFiles = sysCfg.EffectiveInheritHostNetFiles()
			spec.TmpfsSizeMB = sysCfg.EffectiveTmpfsSizeMB()
		}

		// A-03-01: 虚拟系统延迟降权（切根后查虚拟系统 /etc/passwd）；纯 mounts 宿主机校验并透传有效 spec；
		// 隐式当前用户返 nil 守住 R-N1，非 root 切他用户按 §2.2.13 宽松告警降级。
		credSpec, warn, rerr := resolveIsolatedCredentialSpec(
			meta.ToCredentialSpec(), tc.ServiceSpec, isServiceLevel,
			effectiveSystem != "", uint32(os.Getuid()), uint32(os.Getgid()),
		)
		if rerr != nil {
			return nil, fmt.Errorf("extension %s: resolve run_as: %w", meta.Name, rerr)
		}
		if warn != "" {
			slog.Warn(warn, "extension", meta.Name, "run_id", runID)
		}
		spec.CredentialSpec = credSpec
		isolation = spec
	} else {
		uid, gid, groups, warn, rerr := ResolveRunAs(meta.ToCredentialSpec(), tc.ServiceSpec, isServiceLevel)
		if rerr != nil {
			return nil, fmt.Errorf("extension %s: resolve run_as: %w", meta.Name, rerr)
		}
		if warn != "" {
			slog.Warn(warn, "extension", meta.Name, "run_id", runID)
		}
		if uid != uint32(os.Getuid()) || gid != uint32(os.Getgid()) {
			credential = BuildCredential(uid, gid, groups)
		}
	}

	return &execContext{
		runID:      runID,
		envSlice:   envSlice,
		command:    command,
		credential: credential,
		workDir:    workDir,
		systemName: effectiveSystem,
		isolation:  isolation,
	}, nil
}

// protocolUpdate stdout 协议解析结果（通过 channel 传递，避免并发写 result）
type protocolUpdate struct {
	progress    int
	resultLevel string
	resultMsg   string
	hasProgress bool
	hasResult   bool
}

// startOutputGoroutines 启动 stdout/stderr 读取 goroutine（Steps 7-8）
// REQ-F-017: stdout 解析 ::progress:: 和 ::result:: 协议指令
// 进度更新仅通过 onProgress 回调实时转发，不发 channel（避免缓冲区满阻塞）
// protocolCh 仅用于 result 指令（最多1条，不会阻塞）
func (e *Executor) startOutputGoroutines(meta *config.ExtensionMeta, tc TriggerContext, runID string,
	process *core.Process, extLogger *logging.ExtensionLogger, onProgress ProgressCallback, lastProgress *atomic.Int32) (
	stdoutDone, stderrDone chan struct{}, protocolCh chan protocolUpdate) {

	stdoutDone = make(chan struct{}, 1)
	stderrDone = make(chan struct{}, 1)
	protocolCh = make(chan protocolUpdate, 64)

	// stdout 读取 goroutine — REQ-F-017: 解析 ::progress:: 和 ::result:: 协议指令
	// 设计稿 §六.4/§六.5：stdout 唯一 reader；排水安全读取；notify 非阻塞。
	go func() {
		defer func() {
			if p := process.StdoutPipe(); p != nil {
				_ = p.Close()
			}
			stdoutDone <- struct{}{}
		}()
		safego.Run("ext-stdout-"+meta.Name+"-"+runID, func() {
			parser := NewProtocolParser()
		rerr := stream.ReadLines(process.StdoutPipe(), executorLineLimit, func(line string) {
			// A-03-2 修复：超过 8KB 被截断的行按普通日志处理，不参与 ::progress::/::result::/::notify:: 协议解析（§2.2.6）
			if !strings.HasSuffix(line, stream.TruncationMarker) {
				// REQ-F-017: 解析 stdout 协议指令（progress/result 行为保持不变）
				parsed := parser.Feed(line)
				switch parsed.Type {
				case LineTypeProgress:
					p := parser.Progress()
					if lastProgress != nil {
						lastProgress.Store(int32(p))
					}
					// 实时回调：更新 TaskManager 中的进度
					if onProgress != nil {
						onProgress(p, "")
					}
				case LineTypeResult:
					update := protocolUpdate{hasResult: true}
					if p := parser.Progress(); p > 0 {
						update.progress = p
						update.hasProgress = true
					}
					if r := parser.Result(); r != nil {
						update.resultLevel = r.ResultStatus
						update.resultMsg = r.Message
					}
					// A-03-002 修复：非阻塞 latest-wins 写入，防止输出 >64 条 ::result:: 时死锁 stdout reader
					select {
					case protocolCh <- update:
					default:
						select {
						case <-protocolCh:
						default:
						}
						select {
						case protocolCh <- update:
						default:
						}
					}
					// 实时回调：更新 TaskManager 中的结果消息
					if onProgress != nil {
						onProgress(update.progress, update.resultMsg)
					}
				}

				// 新增 ::notify:: 协议：非阻塞提交，不阻塞 reader。
				// 协议行但格式/等级非法（isProto && pn==nil）时记一条 warning，
				// 与服务侧 ServiceLogger 行为一致（否则脚本引号写错无任何提示）。
				if pn, isProto := notification.ParseNotifyLine(line); isProto {
					if pn != nil {
						// A-03-001 修复：dry_run 试运行不向生产通知中心写入通知
						if !tc.DryRun {
							e.enqueueNotify(pn, meta, tc, runID)
						}
					} else if extLogger != nil {
						// Write 内部含时间戳/级别格式化（"[warn]" 触发 detectLevel→warn）；
						// 写失败不告警：磁盘满场景 extLogger 主路径已 slog.Warn，避免重复告警。
						_, _ = extLogger.Write([]byte("[warn] invalid ::notify:: line, treated as log: " + line))
					}
				}
			}

			// 所有行（含协议行）都写日志
			if extLogger != nil {
				// C-01-006: 记录写入错误，不阻塞主流程
				if _, werr := extLogger.Write([]byte(line)); werr != nil {
					slog.Warn("extension log write failed", "extension", meta.Name, "run_id", runID, "log_dir", e.logDir, "stream", "stdout", "error", werr)
				}
			}
		})
			if rerr != nil && !isBenignReadErr(rerr) {
				slog.Warn("extension stdout read error", "extension", meta.Name, "run_id", runID, "error", rerr)
			}
		})
		close(protocolCh)
	}()

	// stderr 读取 goroutine（只写日志，不解析协议；排水安全读取）
	go func() {
		defer func() {
			if p := process.StderrPipe(); p != nil {
				_ = p.Close()
			}
			stderrDone <- struct{}{}
		}()
		safego.Run("ext-stderr-"+meta.Name+"-"+runID, func() {
			rerr := stream.ReadLines(process.StderrPipe(), executorLineLimit, func(line string) {
				if extLogger != nil {
					if _, werr := extLogger.Write([]byte(line)); werr != nil {
						slog.Warn("extension log write failed", "extension", meta.Name, "run_id", runID, "log_dir", e.logDir, "stream", "stderr", "error", werr)
					}
				} else {
					slog.Info("extension stderr (logger unavailable)", "extension", meta.Name, "run_id", runID, "line", line)
				}
			})
			if rerr != nil && !isBenignReadErr(rerr) {
				slog.Warn("extension stderr read error", "extension", meta.Name, "run_id", runID, "error", rerr)
			}
		})
	}()

	return stdoutDone, stderrDone, protocolCh
}

// isBenignReadErr 判断管道读取错误是否为进程正常退出时的良性终止
// （exec.Cmd 在 Wait/进程退出时会关闭 StdoutPipe/StderrPipe 读端，此时正在
// 排水的 Reader 可能读到 os.ErrClosed/io.ErrClosedPipe）。此类错误不代表
// 真实读取故障，按正常 EOF 处理，不记录告警。
func isBenignReadErr(err error) bool {
	// C-05-001 修复：纳入 io.ErrClosedPipe，避免正常进程退出管道关闭时误报告警
	return errors.Is(err, os.ErrClosed) || errors.Is(err, os.ErrInvalid) || errors.Is(err, io.ErrClosedPipe)
}

// enqueueNotify 非阻塞提交通知。来源上下文由 supd 侧填充（脚本不可覆盖）。
// 操作 Run（tc.OperationExecutionID 非空）携带 execution 上下文，NotifyRouter 据此
// 路由到对应操作 Topic；普通 Run 该字段为空 → 路由到扩展/服务默认 Topic。
// Sink 为 nil 或队列满时忽略并计数，不影响扩展执行。
func (e *Executor) enqueueNotify(pn *notification.ParsedNotify, meta *config.ExtensionMeta, tc TriggerContext, runID string) {
	e.mu.RLock()
	sink := e.notifySink
	e.mu.RUnlock()
	if sink == nil {
		return
	}
	if !sink.TryEnqueue(notification.PendingNotification{
		Level:         pn.Level,
		Content:       pn.Content,
		ServiceName:   tc.ServiceName,
		ExtensionName: meta.Name,
		ActionID:      tc.ActionID,
		RunID:         runID,
		ExecutionID:   tc.OperationExecutionID,
	}) {
		dropped := e.notifyDropped.Add(1)
		// A-10-EX-09 修复：首次及每 100 次丢弃输出告警，提供可观测性
		if dropped == 1 || dropped%100 == 0 {
			slog.Warn("extension notification dropped (queue full)", "extension", meta.Name, "dropped_total", dropped)
		}
	}
}

// NotifyDropped 返回累计被丢弃的扩展通知数量（A-10-EX-09）。
func (e *Executor) NotifyDropped() int64 {
	return e.notifyDropped.Load()
}

// executorLineLimit 扩展 stdout/stderr 单行读取字节上限（复用 protocol.go maxLineLen=8192）。
const executorLineLimit = maxLineLen

// determineFinalState 判定最终任务状态（Step 11）
// A-03-001 修复：最终状态判定优先级 — timeout/killed/canceled > ::result:: 协议 > exit code
// 仅在非 timeout/killed/canceled 情况下，根据协议或 exit code 判定 success/failed
func determineFinalState(result *RunResult, wr waitResult,
	hasResultProtocol bool, protocolResultLevel, protocolResultMsg string,
	hasProtocolProgress bool, protocolProgress int) {

	if result.State != "" && result.State != TaskRunning {
		// 状态已由 timeout/killed/canceled 路径确定，不再覆盖
		return
	}

	if hasResultProtocol {
		// 有 ::result:: 协议输出，以协议为准
		result.ResultLevel = protocolResultLevel
		result.ResultMsg = protocolResultMsg
		// A-03-3 修复：无论 ::result:: 级别为何，始终回填真实进程退出码
		result.ExitCode = wr.exitCode
		if hasProtocolProgress {
			result.Progress = protocolProgress
		}
		// 根据协议级别判定最终状态
		switch protocolResultLevel {
		case "success":
			result.State = TaskSuccess
		case "warning":
			// warning 视为成功（扩展通过协议报告非致命警告）
			result.State = TaskSuccess
		case "error":
			result.State = TaskFailed
		default:
			// 未知级别，回退到 exit code 判定
			if wr.exitCode == 0 {
				result.State = TaskSuccess
			} else {
				result.State = TaskFailed
			}
		}
	} else {
		// 无 ::result:: 协议输出，用 exit code 判定
		if wr.exitCode == 0 {
			result.State = TaskSuccess
			result.ResultLevel = "success"
		} else {
			result.State = TaskFailed
			result.ExitCode = wr.exitCode
			result.ResultMsg = fmt.Sprintf("exit code %d", wr.exitCode)
			result.ResultLevel = "error"
		}
	}
}

// Execute 执行扩展任务，按11步流程编排
// REQ-F-016, 2.2.5: 扩展执行11步完整流程
// REQ-F-019: hardLimitSeconds 为 config.yaml 的 extension_hard_limit_seconds（默认1800）
// onProgress: 进度回调，可为 nil；stdout goroutine 解析 ::progress:: / ::result:: 时调用
func (e *Executor) Execute(ctx context.Context, meta *config.ExtensionMeta, tc TriggerContext, mergedEnv []string, hardLimitSeconds int, onProgress ProgressCallback) (*RunResult, error) {
	// Step 1: 生成 run_id（UUID）— 优先使用调用方预生成的 RunID
	runID := tc.RunID
	if runID == "" {
		runID = uuid.New().String()
	}
	startedAt := time.Now()

	// 构建结果对象
	result := &RunResult{
		RunID:         runID,
		ExtensionName: meta.Name,
		ActionID:      tc.ActionID,
		State:         TaskRunning,
		StartedAt:     startedAt,
		TriggerType:   tc.EventType,
		ServiceName:   tc.ServiceName,
	}

	// Steps 2-5: 构建执行上下文（环境变量、命令、run_as、工作目录）
	ec, err := e.buildExecContext(runID, meta, tc, mergedEnv)
	if err != nil {
		result.State = TaskFailed
		result.ExitCode = -1
		// N-04-USER-CRED 修复：run_as 解析失败（如用户不存在）时填充 ResultMsg，
		// 让前端能直接看到错误原因和解决方法（用户要求"详细的记录并提示错误原因和解决方法"）
		result.ResultMsg = err.Error()
		result.ResultLevel = "error"
		result.FinishedAt = time.Now()
		slog.Error("extension build context failed",
			"extension", meta.Name,
			"run_as", meta.RunAs,
			"run_as_uid", meta.RunAsUID,
			"service", tc.ServiceName,
			"error", err)
		return result, err
	}

	// A-03-01: fork 前检查 ctx 是否已取消，避免已取消任务仍拉起子进程
	if err := ctx.Err(); err != nil {
		result.State = TaskCanceled
		result.ExitCode = -1
		result.ResultMsg = "canceled before start"
		result.FinishedAt = time.Now()
		return result, err
	}

	// Step 6: 启动进程（隔离或原生）
	shortRunID := ec.runID
	if len(shortRunID) > 8 {
		shortRunID = shortRunID[:8]
	}
	var process *core.Process
	if ec.isolation != nil {
		process, err = core.StartIsolatedProcess(
			fmt.Sprintf("ext:%s[%s]", meta.Name, shortRunID),
			*ec.isolation,
		)
	} else {
		process, err = core.StartProcess(
			fmt.Sprintf("ext:%s[%s]", meta.Name, shortRunID),
			ec.command,
			ec.envSlice,
			ec.workDir,
			ec.credential,
		)
	}
	if err != nil {
		result.State = TaskFailed
		result.ExitCode = -1
		// 同上：填充 ResultMsg 让前端可见
		result.ResultMsg = fmt.Sprintf("start process failed: %v", err)
		result.ResultLevel = "error"
		result.FinishedAt = time.Now()
		return result, fmt.Errorf("extension %s: start process failed: %w", meta.Name, err)
	}
	e.registerActiveProc(ec.runID, process)
	defer e.unregisterActiveProc(ec.runID)
	// C-06 / A-14-02：隔离扩展启动后立即登记其 Mount Namespace inode，使四维血缘第 1 维对扩展生效
	if ec.isolation != nil {
		e.notifyIsolatedStart(process.MountNSInode(), tc.ServiceName, meta.Name, ec.systemName)
	}
	if tc.OnStart != nil {
		tc.OnStart()
	}

	// Steps 7-8: 启动 stdout/stderr 读取 goroutine + 创建扩展日志器（dry_run 不落盘，WP2-03）
	e.mu.RLock()
	svcHub := e.svcLogHub
	runHub := e.runLogHub
	e.mu.RUnlock()
	var extLogger *logging.ExtensionLogger
	if !tc.DryRun {
		extLogger, err = logging.NewExtensionLogger(logging.ExtensionLogConfig{
			ExtName:        meta.Name,
			IsServiceLevel: tc.ServiceName != "",
			ServiceName:    tc.ServiceName,
			RunID:          ec.runID,
			LogRootDir:     e.logDir,
			ServiceLogHub:  svcHub,
		})
		if err != nil {
			// 日志器创建失败不影响主流程
			extLogger = nil
		} else if runHub != nil {
			if lw := extLogger.LogWriter(); lw != nil {
				runHub.RegisterRun(ec.runID, lw)
				defer runHub.UnregisterRun(ec.runID)
			}
		}
	}

	var lastProgress atomic.Int32
	lastProgress.Store(-1)
	stdoutDone, stderrDone, protocolCh := e.startOutputGoroutines(
		meta, tc, ec.runID, process, extLogger, onProgress, &lastProgress)

	// Step 9: 启动超时定时器
	// REQ-F-019, 2.2.8: 三层防线 — extension timeout → SIGTERM(5s) → SIGKILL；硬上限直接SIGKILL
	// K-04-1 修复：meta.yaml 未显式声明 timeout_seconds（TimeoutOmitted=true）时优先使用全局 extension_default_timeout_seconds
	extTimeout := meta.TimeoutSeconds
	if extTimeout <= 0 || meta.TimeoutOmitted {
		e.mu.RLock()
		if e.defaultTimeoutSeconds > 0 {
			extTimeout = e.defaultTimeoutSeconds
		}
		e.mu.RUnlock()
	}
	// WP2-04: 试运行单次自定义超时覆盖（仍由 TimeoutGuard 受 hardLimitSeconds 钳制）
	if tc.TimeoutOverrideSeconds > 0 {
		extTimeout = tc.TimeoutOverrideSeconds
	}
	timeoutGuard := NewTimeoutGuard(TimeoutConfig{
		ExtensionTimeout: extTimeout,
		HardLimitSeconds: hardLimitSeconds,
	}, process)
	timeoutGuard.Start(ctx)

	// Step 10: 阻塞等待 cmd.Wait() 返回
	waitCh := make(chan waitResult, 1)
	safego.Go("ext-wait-"+meta.Name+"-"+ec.runID, func() {
		exitCode, signaled, sig := process.Wait()
		waitCh <- waitResult{exitCode: exitCode, signaled: signaled, sig: sig}
	})

	// 同时监听 context 取消和进程退出
	var wr waitResult
	select {
	case <-ctx.Done():
		// C-05-01/02 + A-04-001 修复：实现规格 §2.2.7 的 SIGTERM → 5s → SIGKILL 流程
		// ctx 被取消（用户取消或 replace 策略取消前任务）时：
		//   1. 先发 SIGTERM 优雅终止，等待进程退出（最多 5s）
		//   2. 5s 内退出 → canceled（规格 §2.2.10: 主动取消）
		//   3. 5s 后仍未退出 → SIGKILL 强杀 → killed（规格 §2.2.10: 被 SIGKILL）
		timeoutGuard.Stop()
		// N-C-01 修复：race 场景 — timeout 与 ctx.Done 近似同时触发时，
		// 优先判定为 timeout/killed（避免误标为 canceled）
		timedOut, _ := timeoutGuard.Check()
		if timedOut {
			// A-03-1 修复：TimeoutGuard.Stop() 已停止其内部 5s SIGKILL graceTimer，
			// 因此 timedOut 分支必须补齐对称的 5s 等待 → SIGKILL 进程组+主 PID → 5s 有界等待，
			// 避免忽略 SIGTERM 的进程导致 Execute 永久挂起。终态仍保持 TaskTimeout。
			result.State = TaskTimeout
			select {
			case wr = <-waitCh:
				result.ExitCode = wr.exitCode
			case <-time.After(5 * time.Second):
				slog.Warn("timed-out process did not exit 5s after SIGTERM on cancel, sending SIGKILL",
					"extension", meta.Name, "run_id", ec.runID)
				if err := process.KillProcessGroup(); err != nil {
					slog.Warn("failed to send SIGKILL after timeout+cancel", "extension", meta.Name, "run_id", ec.runID, "error", err)
				}
				if err := process.KillPIDVerified(syscall.SIGKILL); err != nil {
					slog.Warn("fallback PID SIGKILL after timeout+cancel failed", "pid", process.PID(), "error", err)
				}
				select {
				case wr = <-waitCh:
					result.ExitCode = wr.exitCode
				case <-time.After(5 * time.Second):
					slog.Error("timed-out process still did not exit 5s after SIGKILL, detaching waiter",
						"extension", meta.Name, "run_id", ec.runID, "pid", process.PID())
					result.ExitCode = -1
				}
			}
		} else {
			if err := process.SendSignal(syscall.SIGTERM); err != nil {
				slog.Warn("failed to send SIGTERM on context cancel", "extension", meta.Name, "run_id", ec.runID, "error", err)
			}
			select {
			case wr = <-waitCh:
				// 进程响应 SIGTERM 在 5s 内退出 → canceled
				result.State = TaskCanceled
				result.ExitCode = wr.exitCode
			case <-time.After(5 * time.Second):
				// 5s 后仍未退出 → SIGKILL 强杀 → killed
				slog.Warn("process did not exit 5s after SIGTERM, sending SIGKILL", "extension", meta.Name, "run_id", ec.runID)
				// C-05-001 / WP2-EX-04: 强杀进程组并按主 PID 兜底（防 setsid 逃逸），等待加 5s 有界超时防 D 状态挂死
				if err := process.KillProcessGroup(); err != nil {
					slog.Warn("failed to send SIGKILL after context cancel", "extension", meta.Name, "run_id", ec.runID, "error", err)
				}
				if err := process.KillPIDVerified(syscall.SIGKILL); err != nil {
					slog.Warn("fallback PID SIGKILL after context cancel failed", "pid", process.PID(), "error", err)
				}
				select {
				case wr = <-waitCh:
					result.ExitCode = wr.exitCode
				case <-time.After(5 * time.Second):
					slog.Error("process still did not exit 5s after SIGKILL, detaching waiter", "extension", meta.Name, "run_id", ec.runID, "pid", process.PID())
					result.ExitCode = -1
				}
				result.State = TaskKilled
			}
		}
	case wr = <-waitCh:
		// 进程退出，停止超时监控
		timeoutGuard.Stop()
		// Step 11 (part 1): 判定 timeout/killed/canceled 状态
		timedOut, _ := timeoutGuard.Check()
		if timedOut {
			// SIGKILL 仅是终止手段；超时触发的终态始终是 timeout。
			result.State = TaskTimeout
			result.ExitCode = wr.exitCode
		} else if wr.signaled {
			if wr.sig == syscall.SIGKILL {
				result.State = TaskKilled
			} else {
				// C-05-1 修复：非主动取消（ctx 未 Done）场景下因信号终止（如 SIGSEGV/SIGABRT/外部 SIGTERM）
				// 属于异常失败而非 canceled，以便准确统计失败与触发重试。
				result.State = TaskFailed
				result.ResultLevel = "error"
				result.ResultMsg = fmt.Sprintf("terminated by signal: %s", wr.sig)
			}
			result.ExitCode = wr.exitCode
		}
		// A-03-001 修复：不在此处用 exit code 判定 success/failed，
		// 先读取 ::result:: 协议输出，优先以协议为准（§2.2.10）
	}

	// 等待 stdout/stderr goroutine 完成（给予 250ms 缓冲排水期；若脱管孤儿继承了管道写端导致
	// 永远无 EOF，则主动关闭读端释放读取协程，防止扩展永久死锁）。
	drainPipesWithTimeout := func(done <-chan struct{}) {
		select {
		case <-done:
			return
		case <-time.After(250 * time.Millisecond):
			process.ClosePipes()
			<-done
		}
	}
	drainPipesWithTimeout(stdoutDone)
	drainPipesWithTimeout(stderrDone)

	// 从 protocolCh 读取所有更新，在主 goroutine 中安全写入 result
	hasResultProtocol := false
	var protocolResultLevel string
	var protocolResultMsg string
	var protocolProgress int
	hasProtocolProgress := false
	for update := range protocolCh {
		if update.hasProgress {
			result.Progress = update.progress
			protocolProgress = update.progress
			hasProtocolProgress = true
		}
		if update.hasResult {
			hasResultProtocol = true
			protocolResultLevel = update.resultLevel
			protocolResultMsg = update.resultMsg
		}
	}

	// Step 11 (part 2): 判定最终状态（协议 > exit code）
	determineFinalState(result, wr, hasResultProtocol, protocolResultLevel, protocolResultMsg, hasProtocolProgress, protocolProgress)
	// A-03-04: 退出时回填最后一次 ::progress:: 值，避免最终 RunResult.Progress 被重置为 0
	if lp := int(lastProgress.Load()); lp >= 0 && result.Progress == 0 {
		result.Progress = lp
	}

	// 关闭日志器
	if extLogger != nil {
		// C-01-006: 记录关闭错误，不影响任务结果
		if cerr := extLogger.Close(); cerr != nil {
			slog.Warn("extension log close failed", "extension", meta.Name, "run_id", ec.runID, "log_dir", e.logDir, "error", cerr)
		}
	}

	result.FinishedAt = time.Now()
	return result, nil
}

// waitResult 进程等待结果
type waitResult struct {
	exitCode int
	signaled bool
	sig      syscall.Signal
}

// dedupEnvLastWins 按环境变量 key 执行 last-wins 去重，
// 避免隔离路径直传重复 key 给 syscall.Exec 导致 first-wins 运行时层级优先级反转（A-03-EX-06）。
func dedupEnvLastWins(env []string) []string {
	if len(env) <= 1 {
		return env
	}
	lastIdx := make(map[string]int, len(env))
	for i, kv := range env {
		if eq := strings.IndexByte(kv, '='); eq > 0 {
			lastIdx[kv[:eq]] = i
		}
	}
	out := make([]string, 0, len(lastIdx))
	for i, kv := range env {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			out = append(out, kv)
			continue
		}
		if lastIdx[kv[:eq]] == i {
			out = append(out, kv)
		}
	}
	return out
}
