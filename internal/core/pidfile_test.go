package core

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestPIDFilePath 验证 PID 文件路径拼接
func TestPIDFilePath(t *testing.T) {
	p := pidFilePath("/base", "svc1")
	want := filepath.Join("/base", ".supd", "pids", "svc1.pid")
	if p != want {
		t.Fatalf("pidFilePath = %s, want %s", p, want)
	}
}

// TestProcessAlive 验证进程存活判定
func TestProcessAlive(t *testing.T) {
	if processAlive(0) {
		t.Error("pid<=0 should be not alive")
	}
	if processAlive(-5) {
		t.Error("negative pid should be not alive")
	}
	if !processAlive(os.Getpid()) {
		t.Error("current process should be alive")
	}
}

// TestCommandMatches 验证命令行匹配（仅错误路径，不依赖 /proc 真实进程）
func TestCommandMatches(t *testing.T) {
	// 空 expected → false
	if commandMatches(12345, nil) {
		t.Error("empty expected should be false")
	}
	// 不存在的 pid → false（/proc 读取失败）
	if commandMatches(999999, []string{"/bin/true"}) {
		t.Error("nonexistent pid should be false")
	}
}

// TestWriteAndRemovePIDFile 验证 PID 文件原子写入与删除
func TestWriteAndRemovePIDFile(t *testing.T) {
	dir := t.TempDir()
	proc := &Process{
		pid:       12345,
		pgid:      12345,
		cmd:       &exec.Cmd{Args: []string{"/bin/true", "a"}},
		startTime: time.Now(),
	}
	writePIDFile(dir, "svc1", proc)

	p := pidFilePath(dir, "svc1")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("pid file not written: %v", err)
	}
	data, err := os.ReadFile(p)
	if err != nil || len(data) == 0 {
		t.Fatalf("pid file empty or unreadable: %v", err)
	}

	removePIDFile(dir, "svc1")
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("pid file should be removed")
	}
}

// TestReapOrphans_DirNotExist 目录不存在应安全返回 nil
func TestReapOrphans_DirNotExist(t *testing.T) {
	reaped := ReapOrphans(filepath.Join(t.TempDir(), "nope"))
	if reaped != nil {
		t.Errorf("expected nil, got %v", reaped)
	}
}

// TestReapOrphans_InvalidJSONRemoved 非法 JSON 的 pid 文件应被删除且不 kill
func TestReapOrphans_InvalidJSONRemoved(t *testing.T) {
	dir := t.TempDir()
	pidsDir := filepath.Join(dir, ".supd", "pids")
	os.MkdirAll(pidsDir, 0755)
	os.WriteFile(filepath.Join(pidsDir, "bad.pid"), []byte("not json"), 0644)

	reaped := ReapOrphans(dir)
	if reaped != nil {
		t.Errorf("expected nil reaped (no kill), got %v", reaped)
	}
	if _, err := os.Stat(filepath.Join(pidsDir, "bad.pid")); !os.IsNotExist(err) {
		t.Error("invalid pid file should be removed")
	}
}

// TestReapOrphans_DeadPIDRemoved 指向已退出 PID 的合法记录应被清理且不 kill
func TestReapOrphans_DeadPIDRemoved(t *testing.T) {
	dir := t.TempDir()
	pidsDir := filepath.Join(dir, ".supd", "pids")
	os.MkdirAll(pidsDir, 0755)
	rec := pidFileRecord{
		Name:      "dead",
		PID:       999999,
		PGID:      999999,
		Command:   []string{"/bin/true"},
		StartTime: time.Now().Unix(),
	}
	data, _ := json.Marshal(rec)
	os.WriteFile(filepath.Join(pidsDir, "dead.pid"), data, 0644)

	reaped := ReapOrphans(dir)
	if reaped != nil {
		t.Errorf("expected nil reaped for dead pid (no kill), got %v", reaped)
	}
	if _, err := os.Stat(filepath.Join(pidsDir, "dead.pid")); !os.IsNotExist(err) {
		t.Error("dead pid file should be removed")
	}
}

func readTestArgv(pid int) []string {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return nil
	}
	var out []string
	for _, p := range strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00") {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func writePIDTestRec(t *testing.T, baseDir, name string, rec pidFileRecord) {
	t.Helper()
	dir := filepath.Join(baseDir, ".supd", "pids")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		t.Fatalf("write pid file: %v", err)
	}
}

// TestReapOrphans_SkipsWhenOwnerSupdAlive WP1-02：所属 supd 仍存活时必须跳过，绝不误杀。
func TestReapOrphans_SkipsWhenOwnerSupdAlive(t *testing.T) {
	dir := t.TempDir()
	child := exec.Command("/bin/sh", "-c", "sleep 30")
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := child.Start(); err != nil {
		t.Skipf("cannot spawn child: %v", err)
	}
	defer func() {
		_ = syscall.Kill(-child.Process.Pid, syscall.SIGKILL)
		_, _ = child.Process.Wait()
	}()

	childTicks, ok := readProcStartTimeTicks(child.Process.Pid)
	if !ok {
		t.Skip("cannot read child start ticks")
	}
	ownerPID := os.Getppid()
	ownerTicks, ok2 := readProcStartTimeTicks(ownerPID)
	if !ok2 || ownerPID == os.Getpid() {
		t.Skip("cannot obtain live owner pid")
	}

	writePIDTestRec(t, dir, "svc.pid", pidFileRecord{
		Name:               "svc",
		PID:                child.Process.Pid,
		PGID:               child.Process.Pid,
		Command:            readTestArgv(child.Process.Pid),
		StartTimeTicks:     childTicks,
		SupdPID:            ownerPID,
		SupdStartTimeTicks: ownerTicks,
	})

	if reaped := ReapOrphans(dir); len(reaped) != 0 {
		t.Fatalf("owner supd alive: must skip reap, got %v", reaped)
	}
	if _, err := os.Stat(filepath.Join(dir, ".supd", "pids", "svc.pid")); err != nil {
		t.Fatalf("pid file should be preserved, err=%v", err)
	}
	if !processAlive(child.Process.Pid) {
		t.Fatalf("child must still be alive")
	}
}

// TestReapOrphans_KillsConfirmedOrphan WP1-02：确认孤儿（ticks 与 argv 匹配）必须 SIGKILL 并删除 pid 文件。
func TestReapOrphans_KillsConfirmedOrphan(t *testing.T) {
	dir := t.TempDir()
	child := exec.Command("/bin/sh", "-c", "sleep 30")
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := child.Start(); err != nil {
		t.Skipf("cannot spawn child: %v", err)
	}
	defer func() {
		_ = syscall.Kill(-child.Process.Pid, syscall.SIGKILL)
		_, _ = child.Process.Wait()
	}()

	ticks, ok := readProcStartTimeTicks(child.Process.Pid)
	if !ok {
		t.Skip("cannot read child start ticks")
	}
	var argv []string
	for i := 0; i < 50; i++ {
		if argv = readTestArgv(child.Process.Pid); len(argv) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(argv) == 0 {
		t.Skip("cannot read child argv")
	}

	writePIDTestRec(t, dir, "orphan.pid", pidFileRecord{
		Name:           "orphan",
		PID:            child.Process.Pid,
		PGID:           child.Process.Pid,
		Command:        argv,
		StartTimeTicks: ticks,
	})

	reaped := ReapOrphans(dir)
	if len(reaped) != 1 || reaped[0] != "orphan" {
		t.Fatalf("expected reaped=[orphan], got %v", reaped)
	}
	if _, err := os.Stat(filepath.Join(dir, ".supd", "pids", "orphan.pid")); !os.IsNotExist(err) {
		t.Fatalf("pid file should be removed after reap, err=%v", err)
	}
	done := make(chan struct{})
	go func() { _, _ = child.Process.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("orphan child was not killed")
	}
}

// TestReapOrphans_SkipsWhenStartTicksMismatch WP1-02：PID 复用（start ticks 不一致）不得误杀。
func TestReapOrphans_SkipsWhenStartTicksMismatch(t *testing.T) {
	dir := t.TempDir()
	child := exec.Command("/bin/sh", "-c", "sleep 30")
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := child.Start(); err != nil {
		t.Skipf("cannot spawn child: %v", err)
	}
	defer func() {
		_ = syscall.Kill(-child.Process.Pid, syscall.SIGKILL)
		_, _ = child.Process.Wait()
	}()

	ticks, ok := readProcStartTimeTicks(child.Process.Pid)
	if !ok {
		t.Skip("cannot read child start ticks")
	}
	writePIDTestRec(t, dir, "reused.pid", pidFileRecord{
		Name:           "reused",
		PID:            child.Process.Pid,
		PGID:           child.Process.Pid,
		Command:        readTestArgv(child.Process.Pid),
		StartTimeTicks: ticks + 9999,
	})

	if reaped := ReapOrphans(dir); len(reaped) != 0 {
		t.Fatalf("start ticks mismatch: must skip reap, got %v", reaped)
	}
	if !processAlive(child.Process.Pid) {
		t.Fatalf("reused pid process must not be killed")
	}
}
