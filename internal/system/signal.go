package system

import (
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// SignalHandler 信号处理器
// REQ-F-012: PID1 模式下的信号注册
// REQ-F-013: SIGHUP → 热重载，SIGTERM/SIGINT → 优雅退出
type SignalHandler struct {
	shutdownCh chan os.Signal
	reloadCh   chan os.Signal
	stopCh     chan struct{}
	stopOnce   sync.Once
}

// NewSignalHandler 创建信号处理器
func NewSignalHandler() *SignalHandler {
	return &SignalHandler{
		shutdownCh: make(chan os.Signal, 1),
		reloadCh:   make(chan os.Signal, 1),
		stopCh:     make(chan struct{}),
	}
}

// Start 开始监听信号
// REQ-F-013: 注册 SIGTERM/SIGINT → 优雅退出，SIGHUP → 热重载
func (h *SignalHandler) Start() {
	// SIGTERM/SIGINT → 优雅退出
	signal.Notify(h.shutdownCh, syscall.SIGTERM, syscall.SIGINT)
	// SIGHUP → 热重载
	signal.Notify(h.reloadCh, syscall.SIGHUP)
}

// StartReloadOnly 仅监听 SIGHUP。SIGTERM/SIGINT 由启动前创建的 signal.NotifyContext 统一处理。
func (h *SignalHandler) StartReloadOnly() {
	signal.Notify(h.reloadCh, syscall.SIGHUP)
}

// WaitShutdown 等待关闭信号（SIGTERM 或 SIGINT）
func (h *SignalHandler) WaitShutdown() <-chan os.Signal {
	return h.shutdownCh
}

// WaitReload 等待热重载信号（SIGHUP）
// REQ-F-013: supd 收到 SIGHUP 信号时触发配置热重载
func (h *SignalHandler) WaitReload() <-chan os.Signal {
	return h.reloadCh
}

// Stop 停止信号处理，释放资源（B-04-002 修复：sync.Once 防并发双关 panic）
func (h *SignalHandler) Stop() {
	signal.Stop(h.shutdownCh)
	signal.Stop(h.reloadCh)
	h.stopOnce.Do(func() {
		close(h.stopCh)
	})
}

// ZombieReaper 僵尸进程回收器
// REQ-F-012: PID1 模式下，监听 SIGCHLD 并回收孤儿进程
// 当 supd 作为 PID1 运行时，设置了 CHILD_SUBREAPER 后，
// 孤儿进程会被重新挂载到 supd 下，需要通过 wait 回收
//
// 设计要点（PID 1 加固）：
//   - 监听 SIGCHLD 信号触发回收（主路径）
//   - 周期性 ticker 兜底（10s），防止极端情况下 SIGCHLD 丢失导致僵尸积累
//   - reapZombies 用 Wait4(-1, WNOHANG) 循环批量回收所有死亡子进程，
//     与触发信号数量无关
type ZombieReaper struct {
	sigChld   chan os.Signal
	stopCh    chan struct{}
	stopped   chan struct{}
	stopOnce  sync.Once
	mu        sync.RWMutex
	started   bool
	isManaged func(pid int) bool
}

// NewZombieReaper 创建僵尸进程回收器
func NewZombieReaper() *ZombieReaper {
	return &ZombieReaper{
		sigChld: make(chan os.Signal, 1),
		stopCh:  make(chan struct{}),
		stopped: make(chan struct{}),
	}
}

// SetManagedPIDCheck 注册受管子进程 PID 判定回调，避免 PID 1 回收器抢先 Wait4(-1)
// 偷走由 exec.Cmd.Wait() 同步等待的受管服务进程退出码。
func (r *ZombieReaper) SetManagedPIDCheck(fn func(pid int) bool) {
	r.mu.Lock()
	r.isManaged = fn
	r.mu.Unlock()
}

// Start 启动僵尸进程回收 goroutine
// REQ-F-012: PID1 模式下监听 SIGCHLD，并增加 10s 周期 poll 兜底
func (r *ZombieReaper) Start() {
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return
	}
	r.started = true
	r.mu.Unlock()
	signal.Notify(r.sigChld, syscall.SIGCHLD)

	go func() {
		defer close(r.stopped)
		// P1-003 加固：10s ticker 作为 SIGCHLD 丢失的兜底
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		// A-13-4 优化：对高频 SIGCHLD 做 100ms 防抖合并，避免扩展高频退出时重复扫描
		var debounceTimer *time.Timer
		var debounceCh <-chan time.Time
		stopDebounce := func() {
			if debounceTimer != nil {
				debounceTimer.Stop()
				debounceTimer = nil
				debounceCh = nil
			}
		}
		defer stopDebounce()
		for {
			select {
			case <-r.sigChld:
				if debounceTimer == nil {
					debounceTimer = time.NewTimer(100 * time.Millisecond)
					debounceCh = debounceTimer.C
				}
			case <-debounceCh:
				debounceTimer = nil
				debounceCh = nil
				r.reap()
			case <-ticker.C:
				stopDebounce()
				r.reap()
			case <-r.stopCh:
				signal.Stop(r.sigChld)
				return
			}
		}
	}()

	slog.Info("僵尸进程回收 goroutine 已启动", "fallback_poll_interval", "10s")
}

// Stop 停止僵尸进程回收 goroutine，释放信号注册
// 幂等：多次并发调用安全（B-04-002 修复）
func (r *ZombieReaper) Stop() {
	r.mu.RLock()
	started := r.started
	r.mu.RUnlock()
	if !started {
		return
	}
	r.stopOnce.Do(func() {
		close(r.stopCh)
	})
	<-r.stopped
}

func (r *ZombieReaper) reap() {
	r.mu.RLock()
	fn := r.isManaged
	r.mu.RUnlock()
	if fn == nil {
		reapZombies()
		return
	}
	reapUnmanagedZombies(fn)
}

// reapUnmanagedZombies 扫描父进程为当前进程的僵尸子进程，
// 优先经 /proc/<myPID>/task/*/children O(children) 获取直属子进程（A-13-4），失败时回退全扫 /proc。
// 仅对非受管孤儿子进程调用 Wait4(pid, WNOHANG)，防止抢收 exec.Cmd.Wait() 正在等待的受管进程。
func reapUnmanagedZombies(isManaged func(pid int) bool) {
	myPID := os.Getpid()
	candidatePIDs, ok := listDirectChildPIDs(myPID)
	if !ok {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return
		}
		candidatePIDs = make([]int, 0, len(entries))
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			pid, err := strconv.Atoi(entry.Name())
			if err != nil || pid <= 0 || pid == myPID {
				continue
			}
			candidatePIDs = append(candidatePIDs, pid)
		}
	}

	for _, pid := range candidatePIDs {
		if pid <= 0 || pid == myPID || isManaged(pid) {
			continue
		}
		statBytes, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
		if err != nil {
			continue
		}
		// /proc/<pid>/stat 格式: "<pid> (<comm>) <state> <ppid> ..."
		raw := string(statBytes)
		rparen := strings.LastIndexByte(raw, ')')
		if rparen < 0 || rparen+2 >= len(raw) {
			continue
		}
		fields := strings.Fields(raw[rparen+2:])
		if len(fields) < 2 || fields[0] != "Z" {
			continue
		}
		ppid, err := strconv.Atoi(fields[1])
		if err != nil || ppid != myPID {
			continue
		}
		var status syscall.WaitStatus
		wpid, err := syscall.Wait4(pid, &status, syscall.WNOHANG, nil)
		if err == nil && wpid > 0 {
			slog.Debug("回收非受管僵尸孤儿进程", "pid", wpid, "status", status)
		}
	}
}

// listDirectChildPIDs 读取 /proc/<myPID>/task/*/children 获取直属子进程 PID 列表（Linux 3.5+ CONFIG_PROC_CHILDREN）。
func listDirectChildPIDs(myPID int) ([]int, bool) {
	taskDir := filepath.Join("/proc", strconv.Itoa(myPID), "task")
	tasks, err := os.ReadDir(taskDir)
	if err != nil || len(tasks) == 0 {
		return nil, false
	}
	seen := make(map[int]struct{})
	var pids []int
	readable := false
	for _, t := range tasks {
		data, err := os.ReadFile(filepath.Join(taskDir, t.Name(), "children"))
		if err != nil {
			continue
		}
		readable = true
		for _, tok := range strings.Fields(string(data)) {
			if pid, err := strconv.Atoi(tok); err == nil && pid > 0 {
				if _, dup := seen[pid]; !dup {
					seen[pid] = struct{}{}
					pids = append(pids, pid)
				}
			}
		}
	}
	if !readable {
		return nil, false
	}
	return pids, true
}

// reapZombies 回收所有已结束的子进程（WNOHANG 非阻塞）
func reapZombies() {
	for {
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &status, syscall.WNOHANG, nil)
		if err != nil || pid <= 0 {
			break
		}
		slog.Debug("回收僵尸进程", "pid", pid, "status", status)
	}
}
