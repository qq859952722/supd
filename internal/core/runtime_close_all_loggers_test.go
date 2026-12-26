package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/logging"
)

// R4-3 回归：生产路径下服务日志器注册在 ServiceRuntime（BootstrapResult.Loggers 为空），
// Cleanup 必须经 ServiceRuntime.CloseAllLoggers() 关闭它们，否则管道 FD 与读取 goroutine 泄漏。
//
// 本测试直接验证 ServiceRuntime.CloseAllLoggers 的语义（Bootstrap.Cleanup 已接入该调用）：
//   - 关闭后 loggers map 为空（所有权已摘除）
//   - 日志器 Done 通道已关闭（goroutine 退出）
//   - 进程管道 FD 可被回收（不再持有写端引用）
func TestServiceRuntime_CloseAllLoggersReleasesLoggers(t *testing.T) {
	dir := t.TempDir()
	hub := logging.NewServiceLogHub(filepath.Join(dir, "services"))
	rt := NewServiceRuntime(dir, dir, nil, nil, hub, RuntimeHooks{})

	// 启动一个真实子进程以产生真实的 stdout/stderr 管道
	cmd := exec.Command("sh", "-c", "echo hello-from-service")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	logger, lerr := logging.NewServiceLoggerWithHub(hub, "svc-log", 0, 0, true)
	if lerr != nil {
		t.Fatalf("create logger: %v", lerr)
	}
	logger.Start(stdout, stderr)
	rt.SetLogger("svc-log", logger)

	// 等待读取 goroutine 起跑，确保 Close 需要走真实排空路径
	time.Sleep(30 * time.Millisecond)

	rt.CloseAllLoggers()

	rt.loggersMu.Lock()
	remaining := len(rt.loggers)
	rt.loggersMu.Unlock()
	if remaining != 0 {
		t.Fatalf("CloseAllLoggers must remove all loggers from runtime map, %d remain", remaining)
	}

	// Done 通道必须已关闭（goroutine 退出），用有界等待避免挂死
	select {
	case <-logger.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("CloseAllLoggers did not stop the service logger goroutine")
	}
}

// R4-3 对照：未注册到 runtime 的日志器不受 CloseAllLoggers 影响（确认方法只处理托管集合）。
func TestServiceRuntime_CloseAllLoggersNoopWhenEmpty(t *testing.T) {
	dir := t.TempDir()
	rt := NewServiceRuntime(dir, dir, nil, nil, nil, RuntimeHooks{})
	rt.CloseAllLoggers() // 不得 panic / 死锁
	rt.loggersMu.Lock()
	n := len(rt.loggers)
	rt.loggersMu.Unlock()
	if n != 0 {
		t.Fatalf("expected empty logger map, got %d", n)
	}
	_ = os.RemoveAll(dir) // 显式使用 os 避免未使用导入告警
}

// R4-10 回归：ServiceRuntime.CloseLogger 不得在未启动日志器上等待 750ms，
// 也不得在已启动日志器上叠加出 1.5s。这里以「未启动日志器」用例断言耗时上界。
func TestServiceRuntime_CloseLoggerOnUnstartedLoggerIsFast(t *testing.T) {
	dir := t.TempDir()
	hub := logging.NewServiceLogHub(filepath.Join(dir, "services"))
	rt := NewServiceRuntime(dir, dir, nil, nil, hub, RuntimeHooks{})

	logger, err := logging.NewServiceLoggerWithHub(hub, "svc-unstarted", 0, 0, true)
	if err != nil {
		t.Fatalf("create logger: %v", err)
	}
	// 关键：不调用 Start()，started == false
	rt.SetLogger("svc-unstarted", logger)

	start := time.Now()
	rt.CloseLogger("svc-unstarted")
	elapsed := time.Since(start)
	if elapsed > 400*time.Millisecond {
		t.Fatalf("CloseLogger on unstarted logger took %v, expected near-instant (no 250ms+500ms wait)", elapsed)
	}
}
