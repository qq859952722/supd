package core

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// 进程启停哨兵错误，供 API/CLI 层通过 errors.Is 精确归因（禁止文本子串匹配）。
var (
	ErrServiceAlreadyRunning = errors.New("service is already running")
	ErrWorkdirNotFound       = errors.New("working directory not found")
	ErrExecutableNotFound    = errors.New("executable not found")
)

func classifyStartError(name string, prefix string, dir string, err error) error {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) && pathErr.Op == "chdir" && errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("process %s: %s: %w: %w", name, prefix, ErrWorkdirNotFound, err)
	}
	if errors.Is(err, os.ErrNotExist) && dir != "" {
		if _, statErr := os.Stat(dir); statErr != nil && errors.Is(statErr, os.ErrNotExist) {
			return fmt.Errorf("process %s: %s: %w: %w", name, prefix, ErrWorkdirNotFound, err)
		}
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("process %s: %s: %w: %w", name, prefix, ErrExecutableNotFound, err)
	}
	return fmt.Errorf("process %s: %s: %w", name, prefix, err)
}

// managedPIDRegistry 记录由 core.StartProcess / StartIsolatedProcess 启动的受管子进程 PID
// （含服务、扩展等），防止 PID 1 ZombieReaper 抢先 Wait4 收割导致 exec.Cmd.Wait() 报 ECHILD（A-13-001 修复）。
var (
	managedPIDMu   sync.RWMutex
	managedPIDSet  = make(map[int]struct{})
	// managedSpawnMu 在 cmd.Start() + RegisterManagedPID 期间持读锁，
	// IsManagedPID（由 ZombieReaper 调用）持写锁屏障，彻底消除刚启动子进程被抢收的窄竞态窗口（A-13-3 修复）。
	managedSpawnMu sync.RWMutex
)

// RegisterManagedPID 注册由 supd 内部通过 exec.Cmd.Wait 管理的子进程 PID。
func RegisterManagedPID(pid int) {
	if pid <= 0 {
		return
	}
	managedPIDMu.Lock()
	managedPIDSet[pid] = struct{}{}
	managedPIDMu.Unlock()
}

// UnregisterManagedPID 注销已由 exec.Cmd.Wait 回收的受管子进程 PID。
func UnregisterManagedPID(pid int) {
	if pid <= 0 {
		return
	}
	managedPIDMu.Lock()
	delete(managedPIDSet, pid)
	managedPIDMu.Unlock()
}

// IsManagedPID 判断指定 PID 是否正由 supd 内部 exec.Cmd.Wait 托管。
func IsManagedPID(pid int) bool {
	if pid <= 0 {
		return false
	}
	// A-13-3 修复：等待所有进行中的 cmd.Start()+RegisterManagedPID 临界区完成，防止 ZombieReaper 抢收
	managedSpawnMu.Lock()
	managedPIDMu.RLock()
	_, ok := managedPIDSet[pid]
	managedPIDMu.RUnlock()
	managedSpawnMu.Unlock()
	return ok
}

// ListManagedPIDs 返回当前受管子进程 PID 快照，供孤儿巡检器排除受管树（B-04 补 managedSpawnMu 屏障）。
func ListManagedPIDs() map[int]struct{} {
	managedSpawnMu.Lock()
	managedPIDMu.RLock()
	out := make(map[int]struct{}, len(managedPIDSet))
	for pid := range managedPIDSet {
		out[pid] = struct{}{}
	}
	managedPIDMu.RUnlock()
	managedSpawnMu.Unlock()
	return out
}

// StartManagedCmd 在 managedSpawnMu.RLock() 屏障内启动 exec.Cmd 并注册其 PID，返回注销函数。
// 供 archive 等无法直接依赖 core 的包注入使用（A-13-3）。
func StartManagedCmd(cmd *exec.Cmd) (func(), error) {
	managedSpawnMu.RLock()
	if err := cmd.Start(); err != nil {
		managedSpawnMu.RUnlock()
		return nil, err
	}
	pid := cmd.Process.Pid
	RegisterManagedPID(pid)
	managedSpawnMu.RUnlock()
	return func() { UnregisterManagedPID(pid) }, nil
}

// RunManagedCommand 启动并等待 exec.Cmd，期间将其 PID 注册到全局受管表，
// 防止 PID 1 ZombieReaper 抢收以及孤儿治理器误判。
// A-13-3 修复：使用 managedSpawnMu.RLock() 包裹 Start() + RegisterManagedPID()，形成 spawn 屏障。
func RunManagedCommand(cmd *exec.Cmd) error {
	managedSpawnMu.RLock()
	err := cmd.Start()
	if err != nil {
		managedSpawnMu.RUnlock()
		return err
	}
	pid := cmd.Process.Pid
	RegisterManagedPID(pid)
	managedSpawnMu.RUnlock()
	defer UnregisterManagedPID(pid)
	return cmd.Wait()
}

// readMountNSInode 读取指定 PID 的 /proc/<pid>/ns/mnt 命名空间 inode 号（失败返回 0）。
func readMountNSInode(pid int) uint64 {
	if pid <= 0 {
		return 0
	}
	link, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/mnt", pid))
	if err != nil {
		return 0
	}
	// 格式: "mnt:[4026532199]"
	const prefix = "mnt:["
	if len(link) > len(prefix)+1 && link[:len(prefix)] == prefix && link[len(link)-1] == ']' {
		var inode uint64
		for i := len(prefix); i < len(link)-1; i++ {
			c := link[i]
			if c < '0' || c > '9' {
				return 0
			}
			inode = inode*10 + uint64(c-'0')
		}
		return inode
	}
	return 0
}

// Process 代表一个被监督的子进程
// REQ-F-006: fork+exec+进程组
// REQ-F-011: 进程管理核心机制
type Process struct {
	name           string
	cmd            *exec.Cmd
	displayCommand []string // 隔离进程记录真实目标命令，供 pidfile 与 ReapOrphans 校验
	pid            int
	pgid           int
	mountNSInode   uint64        // 进程所属 Mount Namespace inode（隔离服务血缘溯源）
	startTime      time.Time     // 进程启动时间
	startTimeTicks int64         // 启动时刻 /proc/<pid>/stat starttime（防 PID 复用误杀，H-07-01）
	exited         atomic.Bool   // Wait() 已回收后置 true，避免向复用 PID 补发信号（H-07-01）
	done           chan struct{} // 进程退出信号
	stdout         io.ReadCloser
	stderr         io.ReadCloser
	closePipesOnce sync.Once
	waitOnce       sync.Once      // 确保 Wait 只执行一次
	exitCode       int            // 缓存退出码，供多次 Wait 调用使用
	signaled       bool           // 缓存信号标记
	sig            syscall.Signal // 缓存信号
}

// StartProcess 启动子进程
// REQ-F-006: fork+exec，设置 Setpgid=true 创建独立进程组
// REQ-F-011: Stdin=nil 关闭标准输入，禁止服务进程后台化
// REQ-F-023: credential 非 nil 时设置执行身份（含补充组），实现 run_as / user 字段切换
// A-03-002 修复：extraFiles 用于 fd_notify readiness 传递管道写端给子进程（fd=3）
func StartProcess(name string, command []string, env []string, dir string, credential *syscall.Credential, extraFiles ...*os.File) (*Process, error) {
	if len(command) == 0 {
		return nil, fmt.Errorf("process %s: command is empty", name)
	}

	cmd := exec.Command(command[0], command[1:]...)
	cmd.Env = env
	cmd.Dir = dir

	// REQ-F-011: 服务 stdin 必须关闭
	cmd.Stdin = nil

	// A-03-002 修复：设置 ExtraFiles，子进程通过 fd 3+ 访问
	// 主要用于 fd_notify readiness：管道写端传递给子进程
	if len(extraFiles) > 0 {
		cmd.ExtraFiles = extraFiles
	}

	// REQ-F-006: Setpgid=true，每个子进程独立进程组
	// REQ-F-023: credential 非 nil 时切换执行身份
	sysProcAttr := &syscall.SysProcAttr{
		Setpgid: true,
	}
	if credential != nil {
		sysProcAttr.Credential = credential
	}
	cmd.SysProcAttr = sysProcAttr

	// 使用 os.Pipe() 替代 cmd.StdoutPipe()/StderrPipe()：
	// exec.Cmd.Wait() 会自动关闭 StdoutPipe/StderrPipe 读端，与并发读取 goroutine 竞争导致短生命周期进程输出丢失。
	// 使用显式 os.Pipe() 后，父进程在 cmd.Start() 后立即关闭写端，读端完全由调用方/reader 排空至 EOF 后关闭，消除竞态。
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("process %s: stdout pipe: %w", name, err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, fmt.Errorf("process %s: stderr pipe: %w", name, err)
	}
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW

	// 启动进程（A-13-3 修复：与 RegisterManagedPID 纳入同一读锁区间，阻止 ZombieReaper 抢收）
	managedSpawnMu.RLock()
	if err := cmd.Start(); err != nil {
		managedSpawnMu.RUnlock()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		_ = stderrR.Close()
		_ = stderrW.Close()
		return nil, classifyStartError(name, "start failed", dir, err)
	}
	RegisterManagedPID(cmd.Process.Pid)
	managedSpawnMu.RUnlock()
	_ = stdoutW.Close()
	_ = stderrW.Close()

	ticks, _ := readProcStartTimeTicks(cmd.Process.Pid)
	p := &Process{
		name:           name,
		cmd:            cmd,
		pid:            cmd.Process.Pid,
		pgid:           cmd.Process.Pid, // Setpgid=true 时 PGID == PID
		mountNSInode:   readMountNSInode(cmd.Process.Pid),
		startTime:      time.Now(),
		startTimeTicks: ticks,
		done:           make(chan struct{}),
		stdout:         stdoutR,
		stderr:         stderrR,
	}

	return p, nil
}

// Wait 等待进程退出，返回退出状态
// REQ-F-006: 每个服务一个专属 Wait goroutine（避免僵尸进程）
// 安全：多次调用不会 panic，后续调用返回首次结果
func (p *Process) Wait() (exitCode int, signaled bool, sig syscall.Signal) {
	p.waitOnce.Do(func() {
		defer p.exited.Store(true)
		defer close(p.done)
		defer UnregisterManagedPID(p.pid)
		err := p.cmd.Wait()

		if err == nil {
			// 进程正常退出，exit code = 0
			p.exitCode = 0
			return
		}

		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			// 非 ExitError，可能是 I/O 错误等
			p.exitCode = -1
			return
		}

		status, ok := exitErr.Sys().(syscall.WaitStatus)
		if !ok {
			p.exitCode = exitErr.ExitCode()
			return
		}

		if status.Signaled() {
			p.exitCode = -1
			p.signaled = true
			p.sig = status.Signal()
			return
		}

		p.exitCode = status.ExitStatus()
	})
	<-p.done // 确保调用者等待进程实际退出
	return p.exitCode, p.signaled, p.sig
}

// SendSignal 向进程组发送信号
// REQ-F-006: 使用 syscall.Kill(-pgid, sig) 发到整个进程组
func (p *Process) SendSignal(sig syscall.Signal) error {
	if p == nil || p.pgid <= 0 {
		return fmt.Errorf("process: invalid pgid")
	}
	// B-01-002 修复：发送信号前检查进程是否已退出，缩小 PID/PGID 复用误杀窗口
	select {
	case <-p.done:
		return fmt.Errorf("process %s: already exited (pgid %d)", p.name, p.pgid)
	default:
	}
	// -pgid 表示向整个进程组发送信号
	if err := syscall.Kill(-p.pgid, sig); err != nil {
		return fmt.Errorf("process %s: send signal %d to pgid %d: %w", p.name, sig, p.pgid, err)
	}
	return nil
}

// KillPIDVerified 校验进程尚未退出且 /proc/<pid>/stat starttime 一致后向主 PID 发信号（H-07-01 防 PID 复用误杀）。
func (p *Process) KillPIDVerified(sig syscall.Signal) error {
	if p == nil || p.pid <= 0 || p.exited.Load() {
		return nil
	}
	select {
	case <-p.done:
		return nil
	default:
	}
	if p.startTimeTicks > 0 {
		curTicks, ok := readProcStartTimeTicks(p.pid)
		if !ok || curTicks != p.startTimeTicks {
			return nil
		}
	}
	if err := syscall.Kill(p.pid, sig); err != nil && err != syscall.ESRCH {
		return err
	}
	return nil
}

// KillProcessGroup 强制杀死进程组（SIGKILL）
// REQ-F-006: 使用 syscall.Kill(-pgid, SIGKILL) 强制杀死整个进程组
func (p *Process) KillProcessGroup() error {
	if p == nil || p.pgid <= 0 {
		return fmt.Errorf("process: invalid pgid")
	}
	select {
	case <-p.done:
		return fmt.Errorf("process %s: already exited (pgid %d)", p.name, p.pgid)
	default:
	}
	if err := syscall.Kill(-p.pgid, syscall.SIGKILL); err != nil {
		return fmt.Errorf("process %s: kill pgid %d: %w", p.name, p.pgid, err)
	}
	return nil
}

// DrainProcessPipes 在 ServiceLogger 创建失败时启动轻量排水协程排空 stdout/stderr，
// 防止子进程写满 64KB 管道缓冲区永久阻塞，且在管道 EOF 后显式关闭读端防 fd 泄漏（C-04-3）。
func DrainProcessPipes(proc *Process) {
	if proc == nil {
		return
	}
	drain := func(r io.ReadCloser) {
		if r == nil {
			return
		}
		go func() {
			defer r.Close()
			_, _ = io.Copy(io.Discard, r)
		}()
	}
	drain(proc.StdoutPipe())
	drain(proc.StderrPipe())
}

// PID 返回进程ID
func (p *Process) PID() int {
	return p.pid
}

// StartTime 返回进程启动时间
func (p *Process) StartTime() time.Time {
	return p.startTime
}

// PGID 返回进程组ID
func (p *Process) PGID() int {
	return p.pgid
}

// Command 返回启动命令行（用于 PID 文件记录和孤儿进程验证）
func (p *Process) Command() []string {
	if len(p.displayCommand) > 0 {
		return p.displayCommand
	}
	return p.cmd.Args
}

// Done 返回进程退出channel
func (p *Process) Done() <-chan struct{} {
	return p.done
}

// MountNSInode 返回进程启动时记录的 Mount Namespace inode（0 表示不可用）
func (p *Process) MountNSInode() uint64 {
	return p.mountNSInode
}

// ClosePipes 幂等关闭 stdout/stderr 管道读端，防止脱管孤儿继承写端导致读取协程永久阻塞。
func (p *Process) ClosePipes() {
	p.closePipesOnce.Do(func() {
		if p.stdout != nil {
			_ = p.stdout.Close()
		}
		if p.stderr != nil {
			_ = p.stderr.Close()
		}
	})
}

// StdoutPipe 返回stdout pipe
// 子进程退出后，pipe 写端关闭，logger goroutine 收 EOF 退出
func (p *Process) StdoutPipe() io.ReadCloser {
	return p.stdout
}

// StderrPipe 返回stderr pipe
// 子进程退出后，pipe 写端关闭，logger goroutine 收 EOF 退出
func (p *Process) StderrPipe() io.ReadCloser {
	return p.stderr
}
