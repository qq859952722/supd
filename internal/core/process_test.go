package core

import (
	"encoding/json"
	"io"
	"os"
	"syscall"
	"testing"
	"time"
)

// startAndWaitHelper 启动进程并在后台 goroutine 中调用 Wait（模拟僵尸进程回收）
// 返回 Process 和 Wait 结果 channel
func startAndWaitHelper(t *testing.T, name string, command []string) (*Process, <-chan waitResult) {
	t.Helper()
	proc, err := StartProcess(name, command, nil, "", nil)
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}
	resultCh := make(chan waitResult, 1)
	go func() {
		exitCode, signaled, sig := proc.Wait()
		resultCh <- waitResult{exitCode: exitCode, signaled: signaled, sig: sig}
	}()
	return proc, resultCh
}

// TestStartProcess_Basic 启动子进程并验证基本属性
func TestStartProcess_Basic(t *testing.T) {
	proc, resultCh := startAndWaitHelper(t, "test-sleep", []string{"sleep", "60"})

	// 验证 PID > 0
	if proc.PID() <= 0 {
		t.Errorf("PID = %d, want > 0", proc.PID())
	}

	// 验证 PGID == PID（Setpgid=true 时 PGID 等于 PID）
	if proc.PGID() != proc.PID() {
		t.Errorf("PGID = %d, want %d (same as PID)", proc.PGID(), proc.PID())
	}

	// 验证进程确实在运行
	if err := syscall.Kill(proc.PID(), 0); err != nil {
		t.Errorf("process not running: %v", err)
	}

	// 清理：杀死进程
	if err := proc.KillProcessGroup(); err != nil {
		t.Fatalf("KillProcessGroup failed: %v", err)
	}

	// 等待 Wait goroutine 返回
	select {
	case r := <-resultCh:
		if !r.signaled || r.sig != syscall.SIGKILL {
			t.Errorf("Wait result: signaled=%v sig=%d, want signaled=true sig=SIGKILL", r.signaled, r.sig)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Wait goroutine did not return within timeout")
	}
}

// TestStartProcess_StdinNil 验证 stdin 为 nil
func TestStartProcess_StdinNil(t *testing.T) {
	_, resultCh := startAndWaitHelper(t, "test-echo", []string{"echo", "hello"})

	// echo 立即退出（stdin 已关闭，不会等待输入）
	select {
	case <-resultCh:
		// 预期：echo 命令立即退出
	case <-time.After(5 * time.Second):
		t.Fatal("echo process should have exited immediately (stdin closed)")
	}
}

// TestProcess_Wait_NormalExit 验证 Wait 返回正确的退出码
func TestProcess_Wait_NormalExit(t *testing.T) {
	proc, err := StartProcess("test-exit0", []string{"true"}, nil, "", nil)
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}

	exitCode, signaled, sig := proc.Wait()
	if exitCode != 0 {
		t.Errorf("exitCode = %d, want 0", exitCode)
	}
	if signaled {
		t.Errorf("signaled = true, want false")
	}
	if sig != 0 {
		t.Errorf("sig = %d, want 0", sig)
	}
}

// TestProcess_Wait_NonZeroExit 验证 Wait 返回非零退出码
func TestProcess_Wait_NonZeroExit(t *testing.T) {
	proc, err := StartProcess("test-exit1", []string{"false"}, nil, "", nil)
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}

	exitCode, signaled, sig := proc.Wait()
	if exitCode != 1 {
		t.Errorf("exitCode = %d, want 1", exitCode)
	}
	if signaled {
		t.Errorf("signaled = true, want false")
	}
	if sig != 0 {
		t.Errorf("sig = %d, want 0", sig)
	}
}

// TestProcess_Wait_Signaled 验证 Wait 返回被信号杀死的状态
func TestProcess_Wait_Signaled(t *testing.T) {
	proc, err := StartProcess("test-sleep", []string{"sleep", "60"}, nil, "", nil)
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}

	// 发送 SIGKILL
	if err := proc.KillProcessGroup(); err != nil {
		t.Fatalf("KillProcessGroup failed: %v", err)
	}

	exitCode, signaled, sig := proc.Wait()
	if !signaled {
		t.Errorf("signaled = false, want true")
	}
	if sig != syscall.SIGKILL {
		t.Errorf("sig = %d, want SIGKILL (%d)", sig, syscall.SIGKILL)
	}
	if exitCode != -1 {
		t.Errorf("exitCode = %d, want -1 for signaled process", exitCode)
	}
}

// TestProcess_SendSignal_SIGTERM 验证 SIGTERM 信号发送
func TestProcess_SendSignal_SIGTERM(t *testing.T) {
	proc, err := StartProcess("test-sleep", []string{"sleep", "60"}, nil, "", nil)
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}

	// 发送 SIGTERM
	if err := proc.SendSignal(syscall.SIGTERM); err != nil {
		t.Fatalf("SendSignal(SIGTERM) failed: %v", err)
	}

	exitCode, signaled, sig := proc.Wait()
	if !signaled {
		t.Errorf("signaled = false, want true")
	}
	if sig != syscall.SIGTERM {
		t.Errorf("sig = %d, want SIGTERM (%d)", sig, syscall.SIGTERM)
	}
	_ = exitCode
}

// TestProcess_DoneChannel 验证 Done channel 在 Wait 返回后关闭
func TestProcess_DoneChannel(t *testing.T) {
	proc, err := StartProcess("test-echo", []string{"echo", "done"}, nil, "", nil)
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}

	// Wait 关闭 done channel
	proc.Wait()

	select {
	case <-proc.Done():
		// 预期：Done channel 已关闭
	default:
		t.Error("Done channel should be closed after Wait returns")
	}
}

// TestProcess_EmptyCommand 验证空命令返回错误
func TestProcess_EmptyCommand(t *testing.T) {
	_, err := StartProcess("test-empty", []string{}, nil, "", nil)
	if err == nil {
		t.Error("expected error for empty command, got nil")
	}
}

// TestProcess_InvalidCommand 验证不存在的命令返回错误
func TestProcess_InvalidCommand(t *testing.T) {
	_, err := StartProcess("test-invalid", []string{"nonexistent_command_xyz"}, nil, "", nil)
	if err == nil {
		t.Error("expected error for invalid command, got nil")
	}
}

// TestProcess_Setpgid 验证进程组独立于父进程
func TestProcess_Setpgid(t *testing.T) {
	proc, resultCh := startAndWaitHelper(t, "test-setpgid", []string{"sleep", "60"})

	// PGID 应该等于 PID，不等于父进程的 PGID
	parentPGID, _ := syscall.Getpgid(os.Getpid())
	if proc.PGID() == parentPGID {
		t.Errorf("child PGID %d equals parent PGID %d, should be independent", proc.PGID(), parentPGID)
	}
	if proc.PGID() != proc.PID() {
		t.Errorf("PGID %d != PID %d, should be equal with Setpgid=true", proc.PGID(), proc.PID())
	}

	// 清理
	proc.KillProcessGroup()
	<-resultCh
}

// TestProcess_StdoutPipe 验证 stdout pipe 可以读取输出
func TestProcess_StdoutPipe(t *testing.T) {
	proc, err := StartProcess("test-stdout-pipe", []string{"echo", "hello-stdout"}, nil, "", nil)
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}

	outPipe := proc.StdoutPipe()
	if outPipe == nil {
		t.Fatal("StdoutPipe() returned nil")
	}

	// 读取 stdout
	data, err := io.ReadAll(outPipe)
	if err != nil {
		t.Fatalf("ReadAll stdout pipe: %v", err)
	}

	expected := "hello-stdout\n"
	if string(data) != expected {
		t.Errorf("stdout = %q, want %q", string(data), expected)
	}

	proc.Wait()
}

// TestProcess_StderrPipe 验证 stderr pipe 可以读取输出
func TestProcess_StderrPipe(t *testing.T) {
	// 使用 bash 将输出重定向到 stderr
	proc, err := StartProcess("test-stderr-pipe", []string{"bash", "-c", "echo hello-stderr >&2"}, nil, "", nil)
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}

	errPipe := proc.StderrPipe()
	if errPipe == nil {
		t.Fatal("StderrPipe() returned nil")
	}

	// 读取 stderr
	data, err := io.ReadAll(errPipe)
	if err != nil {
		t.Fatalf("ReadAll stderr pipe: %v", err)
	}

	expected := "hello-stderr\n"
	if string(data) != expected {
		t.Errorf("stderr = %q, want %q", string(data), expected)
	}

	proc.Wait()
}

// --- ProcessManager 测试 ---

// TestProcessManager_RegisterUnregister 注册和注销进程
func TestProcessManager_RegisterUnregister(t *testing.T) {
	pm := NewProcessManager()

	proc, resultCh := startAndWaitHelper(t, "pm-test", []string{"sleep", "60"})
	defer func() {
		proc.KillProcessGroup()
		<-resultCh
	}()

	// 注册
	pm.Register("svc1", proc)

	// 获取
	got, ok := pm.Get("svc1")
	if !ok {
		t.Fatal("Get(svc1) returned not found")
	}
	if got != proc {
		t.Error("Get(svc1) returned wrong process")
	}

	// 注销
	pm.Unregister("svc1")

	// 再次获取应该失败
	_, ok = pm.Get("svc1")
	if ok {
		t.Error("Get(svc1) should return false after Unregister")
	}
}

// TestProcessManager_GetNotFound 获取不存在的服务
func TestProcessManager_GetNotFound(t *testing.T) {
	pm := NewProcessManager()

	_, ok := pm.Get("nonexistent")
	if ok {
		t.Error("Get(nonexistent) should return false")
	}
}

// TestProcessManager_List 列出所有已注册服务
func TestProcessManager_List(t *testing.T) {
	pm := NewProcessManager()

	proc1, resultCh1 := startAndWaitHelper(t, "pm-list1", []string{"sleep", "60"})
	defer func() {
		proc1.KillProcessGroup()
		<-resultCh1
	}()

	proc2, resultCh2 := startAndWaitHelper(t, "pm-list2", []string{"sleep", "60"})
	defer func() {
		proc2.KillProcessGroup()
		<-resultCh2
	}()

	pm.Register("svc1", proc1)
	pm.Register("svc2", proc2)

	list := pm.List()
	if len(list) != 2 {
		t.Fatalf("List() returned %d items, want 2", len(list))
	}

	found := map[string]bool{}
	for _, name := range list {
		found[name] = true
	}
	if !found["svc1"] || !found["svc2"] {
		t.Errorf("List() = %v, want [svc1, svc2]", list)
	}
}

// TestProcessManager_SendSignal 通过 ProcessManager 发送信号
func TestProcessManager_SendSignal(t *testing.T) {
	pm := NewProcessManager()

	proc, resultCh := startAndWaitHelper(t, "pm-signal", []string{"sleep", "60"})

	pm.Register("svc1", proc)

	// 通过 ProcessManager 发送 SIGTERM
	if err := pm.SendSignal("svc1", syscall.SIGTERM); err != nil {
		t.Fatalf("SendSignal failed: %v", err)
	}

	select {
	case r := <-resultCh:
		if !r.signaled {
			t.Errorf("signaled = false, want true")
		}
		if r.sig != syscall.SIGTERM {
			t.Errorf("sig = %d, want SIGTERM", r.sig)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Wait goroutine did not return within timeout")
	}
}

// TestProcessManager_SendSignal_NotFound 向不存在的服务发送信号
func TestProcessManager_SendSignal_NotFound(t *testing.T) {
	pm := NewProcessManager()

	err := pm.SendSignal("nonexistent", syscall.SIGTERM)
	if err == nil {
		t.Error("expected error for nonexistent service, got nil")
	}
}

// TestProcessManager_KillProcessGroup 通过 ProcessManager 强制杀死进程组
func TestProcessManager_KillProcessGroup(t *testing.T) {
	pm := NewProcessManager()

	proc, resultCh := startAndWaitHelper(t, "pm-kill", []string{"sleep", "60"})

	pm.Register("svc1", proc)

	// 通过 ProcessManager 强制杀死
	if err := pm.KillProcessGroup("svc1"); err != nil {
		t.Fatalf("KillProcessGroup failed: %v", err)
	}

	select {
	case r := <-resultCh:
		if !r.signaled {
			t.Errorf("signaled = false, want true")
		}
		if r.sig != syscall.SIGKILL {
			t.Errorf("sig = %d, want SIGKILL", r.sig)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Wait goroutine did not return within timeout")
	}
}

// TestProcessManager_KillProcessGroup_NotFound 向不存在的服务强杀
func TestProcessManager_KillProcessGroup_NotFound(t *testing.T) {
	pm := NewProcessManager()

	err := pm.KillProcessGroup("nonexistent")
	if err == nil {
		t.Error("expected error for nonexistent service, got nil")
	}
}

// TestProcess_WaitInGoroutine 验证 Wait 在 goroutine 中调用（僵尸进程回收场景）
func TestProcess_WaitInGoroutine(t *testing.T) {
	proc, resultCh := startAndWaitHelper(t, "test-goroutine-wait", []string{"sleep", "60"})

	// 发送 SIGTERM
	if err := proc.SendSignal(syscall.SIGTERM); err != nil {
		t.Fatalf("SendSignal failed: %v", err)
	}

	// 等待结果
	select {
	case r := <-resultCh:
		if !r.signaled {
			t.Errorf("signaled = false, want true")
		}
		if r.sig != syscall.SIGTERM {
			t.Errorf("sig = %d, want SIGTERM", r.sig)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Wait goroutine did not return within timeout")
	}

	// Done channel 也应该已关闭
	select {
	case <-proc.Done():
		// 预期
	default:
		t.Error("Done channel should be closed after Wait returns")
	}
}

type waitResult struct {
	exitCode int
	signaled bool
	sig      syscall.Signal
}

// TestProcessManager_UnregisterIfMatch 验证 B-01-01 进程归属原子注销及 PID 文件保护。
func TestProcessManager_UnregisterIfMatch(t *testing.T) {
	var nilPM *ProcessManager
	if nilPM.UnregisterIfMatch("svc", &Process{}) {
		t.Fatal("nil ProcessManager.UnregisterIfMatch must return false")
	}

	tmpDir := t.TempDir()
	pm := NewProcessManager()
	pm.SetPIDFileDir(tmpDir)

	if pm.UnregisterIfMatch("svc", nil) {
		t.Fatal("UnregisterIfMatch with nil proc must return false")
	}
	if pm.UnregisterIfMatch("missing", &Process{}) {
		t.Fatal("UnregisterIfMatch on unregistered service must return false")
	}

	proc1, res1 := startAndWaitHelper(t, "pm-uim-1", []string{"sleep", "60"})
	defer func() {
		_ = proc1.KillProcessGroup()
		<-res1
	}()
	proc2, res2 := startAndWaitHelper(t, "pm-uim-2", []string{"sleep", "60"})
	defer func() {
		_ = proc2.KillProcessGroup()
		<-res2
	}()

	pm.Register("svc", proc1)
	pm.Register("svc", proc2)

	// 旧 proc1 尝试注销必须失败，且 proc2 与其 PID 文件完整保留
	if pm.UnregisterIfMatch("svc", proc1) {
		t.Fatal("UnregisterIfMatch(svc, proc1) returned true after proc2 replaced it")
	}
	got, ok := pm.Get("svc")
	if !ok || got != proc2 {
		t.Fatalf("Get(svc) = (%v, %v), want proc2", got, ok)
	}
	rawPID, err := os.ReadFile(pidFilePath(tmpDir, "svc"))
	if err != nil {
		t.Fatalf("proc2 PID file missing after stale UnregisterIfMatch: %v", err)
	}
	var rec pidFileRecord
	if err := json.Unmarshal(rawPID, &rec); err != nil {
		t.Fatalf("unmarshal pid file: %v", err)
	}
	if rec.PID != proc2.PID() {
		t.Fatalf("PID file pid=%d, want proc2 pid=%d", rec.PID, proc2.PID())
	}

	// 匹配的 proc2 必须注销成功并删除 PID 文件
	if !pm.UnregisterIfMatch("svc", proc2) {
		t.Fatal("UnregisterIfMatch(svc, proc2) returned false, want true")
	}
	if _, ok := pm.Get("svc"); ok {
		t.Fatal("Get(svc) should return false after matching UnregisterIfMatch")
	}
	if _, err := os.Stat(pidFilePath(tmpDir, "svc")); !os.IsNotExist(err) {
		t.Fatalf("PID file should be removed after matching UnregisterIfMatch, err=%v", err)
	}
}

// TestProcessManager_GetAlive 验证活跃进程、已退出进程及 done==nil 占位进程语义。
func TestProcessManager_GetAlive(t *testing.T) {
	var nilPM *ProcessManager
	if p, ok := nilPM.GetAlive("svc"); ok || p != nil {
		t.Fatalf("nil pm GetAlive = (%v, %v), want (nil, false)", p, ok)
	}

	pm := NewProcessManager()
	if p, ok := pm.GetAlive("missing"); ok || p != nil {
		t.Fatalf("missing GetAlive = (%v, %v), want (nil, false)", p, ok)
	}

	// 1. 活跃进程
	proc, resCh := startAndWaitHelper(t, "pm-alive", []string{"sleep", "60"})
	pm.Register("alive", proc)
	if got, ok := pm.GetAlive("alive"); !ok || got != proc {
		t.Fatalf("GetAlive(alive) = (%v, %v), want (%v, true)", got, ok, proc)
	}

	// 2. 进程退出并 Wait 完成后返回 (nil, false)
	_ = proc.KillProcessGroup()
	<-resCh
	if got, ok := pm.GetAlive("alive"); ok || got != nil {
		t.Fatalf("GetAlive after Wait() = (%v, %v), want (nil, false)", got, ok)
	}

	// 3. 兼容单测中 done == nil 的占位 *Process
	stub := &Process{name: "stub", pid: 424242}
	pm.Register("stub", stub)
	if got, ok := pm.GetAlive("stub"); !ok || got != stub {
		t.Fatalf("GetAlive(stub with nil done) = (%v, %v), want (%v, true)", got, ok, stub)
	}
}

// TestProcessManager_ActivePIDAndHasPIDIgnoreExited 验证 B-EX-01 与陷阱 6：
// ActivePID 与 HasPID 对活跃进程返回有效值，对已退出进程返回 0/false，并兼容 done==nil 占位进程。
func TestProcessManager_ActivePIDAndHasPIDIgnoreExited(t *testing.T) {
	var nilPM *ProcessManager
	if nilPM.ActivePID("svc") != 0 || nilPM.HasPID(12345) {
		t.Fatal("nil ProcessManager ActivePID/HasPID must return 0/false")
	}

	pm := NewProcessManager()
	proc, resCh := startAndWaitHelper(t, "pm-active-pid", []string{"sleep", "60"})
	pm.Register("alive", proc)

	if pid := pm.ActivePID("alive"); pid != proc.PID() {
		t.Fatalf("ActivePID(alive) = %d, want %d", pid, proc.PID())
	}
	if !pm.HasPID(proc.PID()) {
		t.Fatalf("HasPID(%d) = false, want true while alive", proc.PID())
	}

	// 退出并 Wait 后应返回 0 / false
	_ = proc.KillProcessGroup()
	<-resCh
	if pid := pm.ActivePID("alive"); pid != 0 {
		t.Fatalf("ActivePID after Wait() = %d, want 0", pid)
	}
	if pm.HasPID(proc.PID()) {
		t.Fatalf("HasPID(%d) after Wait() = true, want false", proc.PID())
	}

	// 兼容 done == nil 占位进程
	stub := &Process{name: "stub", pid: 515151}
	pm.Register("stub", stub)
	if pid := pm.ActivePID("stub"); pid != 515151 || !pm.HasPID(515151) {
		t.Fatalf("stub ActivePID=%d HasPID=%v, want 515151/true", pid, pm.HasPID(515151))
	}
}
