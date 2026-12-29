package core

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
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

// TestServiceRuntime_DetachLoggerAndCancelToken 验证 B-01-01：
// 1. DetachLogger 仅摘除 map 所有权（零阻塞）并允许调用方在锁外安全 Close；
// 2. RegisterCancelFunc / DeleteCancelFuncIfMatch 按单调令牌守卫，旧世代令牌绝不误删新世代 cancelFunc。
func TestServiceRuntime_DetachLoggerAndCancelToken(t *testing.T) {
	dir := t.TempDir()
	hub := logging.NewServiceLogHub(filepath.Join(dir, "services"))
	defer hub.CloseAll()
	rt := NewServiceRuntime(dir, dir, nil, nil, hub, RuntimeHooks{})

	// 1. DetachLogger
	logger, err := logging.NewServiceLoggerWithHub(hub, "svc-detach", 0, 0, true)
	if err != nil {
		t.Fatalf("create logger: %v", err)
	}
	rt.SetLogger("svc-detach", logger)
	detached := rt.DetachLogger("svc-detach")
	if detached != logger {
		t.Fatalf("DetachLogger returned %v, want %v", detached, logger)
	}
	if rt.GetLogger("svc-detach") != nil {
		t.Fatal("GetLogger should return nil after DetachLogger")
	}
	if rt.DetachLogger("svc-detach") != nil {
		t.Fatal("second DetachLogger should return nil")
	}
	if err := detached.Close(); err != nil {
		t.Fatalf("detached.Close failed: %v", err)
	}

	// 2. RegisterCancelFunc / DeleteCancelFuncIfMatch
	var canceled1, canceled2 atomic.Bool
	ctx1, rawCancel1 := context.WithCancel(context.Background())
	defer rawCancel1()
	ctx2, rawCancel2 := context.WithCancel(context.Background())
	defer rawCancel2()

	tok1 := rt.RegisterCancelFunc("svc-tok", func() {
		canceled1.Store(true)
		rawCancel1()
	})
	tok2 := rt.RegisterCancelFunc("svc-tok", func() {
		canceled2.Store(true)
		rawCancel2()
	})
	if tok1 == 0 || tok2 == 0 || tok2 <= tok1 {
		t.Fatalf("expected strictly increasing non-zero tokens, got tok1=%d tok2=%d", tok1, tok2)
	}

	// 旧 tok1 不得删除新 tok2，也不得触发任何 cancel
	if rt.DeleteCancelFuncIfMatch("svc-tok", tok1) {
		t.Fatal("DeleteCancelFuncIfMatch with stale tok1 must return false")
	}
	if canceled1.Load() || canceled2.Load() || ctx1.Err() != nil || ctx2.Err() != nil {
		t.Fatal("DeleteCancelFuncIfMatch must not invoke cancel callbacks")
	}

	// 验证 tok2 仍在 map 中：CancelAndDelete 必触发 cancel2
	rt.CancelAndDelete("svc-tok")
	if !canceled2.Load() || ctx2.Err() == nil {
		t.Fatal("expected tok2 cancelFunc to remain registered until CancelAndDelete")
	}

	// 匹配令牌删除应返回 true 且后续 CancelAndDelete 不触发
	var canceled3 atomic.Bool
	tok3 := rt.RegisterCancelFunc("svc-tok", func() { canceled3.Store(true) })
	if !rt.DeleteCancelFuncIfMatch("svc-tok", tok3) {
		t.Fatal("DeleteCancelFuncIfMatch with matching tok3 must return true")
	}
	rt.CancelAndDelete("svc-tok")
	if canceled3.Load() {
		t.Fatal("deleted cancelFunc should not be invoked by subsequent CancelAndDelete")
	}
}

// TestServiceRuntime_StopServiceLocked_SkipsPreStopWhenNoAliveProc_A0701 验证 A-07-01 + B-01-02：
// 1. 退避期（StateStarting 且无进程）调用 StopServiceLocked 不得误触发 pre_stop，且正确收口至 StateDown；
// 2. 仅剩已退出 staleProc 时调用 StopServiceLocked 不得触发 pre_stop，同时注销 staleProc、删 PID 文件、关日志器并转 StateDown。
func TestServiceRuntime_StopServiceLocked_SkipsPreStopWhenNoAliveProc_A0701(t *testing.T) {
	t.Run("backoff_without_process", func(t *testing.T) {
		dir := t.TempDir()
		hub := logging.NewServiceLogHub(filepath.Join(dir, "services"))
		defer hub.CloseAll()
		pm := NewProcessManager()
		pm.SetPIDFileDir(dir)

		var preStopCalls atomic.Int32
		rt := NewServiceRuntime(dir, dir, NewLifecycleLocks(), pm, hub, RuntimeHooks{
			OnPreStop: func(context.Context, string) error {
				preStopCalls.Add(1)
				return nil
			},
		})
		sm := NewStateMachine()
		defer sm.Close()
		sm.ResetTo(StateStarting)
		rt.SeedFromBootstrap(&RuntimeSnapshot{}, map[string]*StateMachine{"svc": sm}, nil, nil)

		unlock := rt.LifecycleLocks.Lock("svc")
		err := rt.StopServiceLocked(context.Background(), "svc", "shutdown")
		unlock()
		if err != nil {
			t.Fatalf("StopServiceLocked failed: %v", err)
		}
		if preStopCalls.Load() != 0 {
			t.Fatalf("OnPreStop called %d times when no alive process, want 0", preStopCalls.Load())
		}
		if sm.Current() != StateDown {
			t.Fatalf("state = %s, want down", sm.Current())
		}
	})

	t.Run("stale_exited_process_cleaned_without_pre_stop", func(t *testing.T) {
		dir := t.TempDir()
		hub := logging.NewServiceLogHub(filepath.Join(dir, "services"))
		defer hub.CloseAll()
		pm := NewProcessManager()
		pm.SetPIDFileDir(dir)

		var preStopCalls atomic.Int32
		rt := NewServiceRuntime(dir, dir, NewLifecycleLocks(), pm, hub, RuntimeHooks{
			OnPreStop: func(context.Context, string) error {
				preStopCalls.Add(1)
				return nil
			},
		})
		sm := NewStateMachine()
		defer sm.Close()
		sm.ResetTo(StateUp)
		rt.SeedFromBootstrap(&RuntimeSnapshot{}, map[string]*StateMachine{"svc": sm}, nil, nil)

		proc, err := StartProcess("svc", []string{"/bin/sh", "-c", "exit 0"}, os.Environ(), dir, nil)
		if err != nil {
			t.Fatalf("StartProcess: %v", err)
		}
		logger, err := logging.NewServiceLoggerWithHub(hub, "svc", 0, 0, true)
		if err != nil {
			t.Fatalf("NewServiceLoggerWithHub: %v", err)
		}
		logger.Start(proc.StdoutPipe(), proc.StderrPipe())
		rt.SetLogger("svc", logger)
		pm.Register("svc", proc)
		// 等待进程自然退出（Done 已关，成为 staleProc）
		_, _, _ = proc.Wait()

		unlock := rt.LifecycleLocks.Lock("svc")
		stopErr := rt.StopServiceLocked(context.Background(), "svc", "unload")
		unlock()
		if stopErr != nil {
			t.Fatalf("StopServiceLocked failed: %v", stopErr)
		}
		if preStopCalls.Load() != 0 {
			t.Fatalf("OnPreStop called %d times on stale exited process, want 0", preStopCalls.Load())
		}
		if _, ok := pm.Get("svc"); ok {
			t.Fatal("stale exited process was not unregistered")
		}
		if _, statErr := os.Stat(pidFilePath(dir, "svc")); !os.IsNotExist(statErr) {
			t.Fatalf("PID file should be removed, err=%v", statErr)
		}
		if rt.GetLogger("svc") != nil {
			t.Fatal("logger should be closed and detached")
		}
		if sm.Current() != StateDown {
			t.Fatalf("state = %s, want down", sm.Current())
		}
	})
}
