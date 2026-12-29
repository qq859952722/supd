package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/logging"
	"github.com/supdorg/supd/internal/watch"
)

// T1: DecideRestart — max_retries reached → RestartActionFailed
func TestDecideRestart_MaxRetries(t *testing.T) {
	engine := NewRestartEngine(RestartAlways, 100, 1000, 2, 3, 0)
	// Increment to reach max retries
	engine.IncrementRetries()
	engine.IncrementRetries()
	engine.IncrementRetries()

	sm := NewStateMachine()
	sm.Transition(EventDependsReady)   // pending → starting
	sm.Transition(EventProcessStarted) // starting → up

	action := DecideRestart(engine, sm, 1, false, syscall.SIGTERM)
	if action != RestartActionFailed {
		t.Errorf("expected RestartActionFailed, got %v", action)
	}
}

// T2: DecideRestart — never policy → RestartActionFailed
func TestDecideRestart_NeverPolicy(t *testing.T) {
	sm := NewStateMachine()
	sm.Transition(EventDependsReady)
	sm.Transition(EventProcessStarted)

	for _, exitCode := range []int{0, 1, 127} {
		engine := NewRestartEngine(RestartNever, 100, 1000, 2, 3, 0)
		action := DecideRestart(engine, sm, exitCode, false, syscall.SIGTERM)
		if action != RestartActionFailed {
			t.Errorf("exitCode=%d: expected RestartActionFailed, got %v", exitCode, action)
		}
	}
}

// T3: DecideRestart — on-failure + exit 0 → RestartActionDown
func TestDecideRestart_OnFailure_ExitZero(t *testing.T) {
	engine := NewRestartEngine(RestartOnFailure, 100, 1000, 2, 5, 0)

	sm := NewStateMachine()
	sm.Transition(EventDependsReady)
	sm.Transition(EventProcessStarted)

	action := DecideRestart(engine, sm, 0, false, syscall.SIGTERM)
	if action != RestartActionDown {
		t.Errorf("expected RestartActionDown for on-failure + exit 0, got %v", action)
	}
}

// T4: DecideRestart — always policy + exit 1 → RestartActionWait
// P3 修复：需要 StateMachine 处于 StateUp 状态
func TestDecideRestart_AllowRestart(t *testing.T) {
	engine := NewRestartEngine(RestartAlways, 100, 1000, 2, 5, 0)

	sm := NewStateMachine()
	sm.Transition(EventDependsReady)   // pending → starting
	sm.Transition(EventProcessStarted) // starting → up

	action := DecideRestart(engine, sm, 1, false, syscall.SIGTERM)
	if action != RestartActionWait {
		t.Errorf("expected RestartActionWait, got %v", action)
	}
	if engine.Retries() != 1 {
		t.Errorf("expected retries=1 after DecideRestart, got %d", engine.Retries())
	}
}

// T5: doBackoff — context cancel → return false + state down
func TestDoBackoff_ContextCancel(t *testing.T) {
	sm := NewStateMachine()
	sm.Transition(EventDependsReady)   // pending → starting
	sm.Transition(EventRestartAllowed) // starting → starting (restart allowed)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // immediately cancel

	result := doBackoff(ctx, sm, "test-service", 10*time.Second)
	if result {
		t.Error("expected doBackoff to return false on ctx cancel")
	}
	if sm.Current() != StateDown {
		t.Errorf("expected state Down after backoff abort, got %v", sm.Current())
	}
}

type syncEventCapture struct {
	mu     sync.Mutex
	events []map[string]any
}

func (c *syncEventCapture) Publish(eventType string, payload any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := map[string]any{"_type": eventType}
	if m, ok := payload.(map[string]any); ok {
		for k, v := range m {
			cp[k] = v
		}
	}
	c.events = append(c.events, cp)
}

func (c *syncEventCapture) snapshot() []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]map[string]any, len(c.events))
	copy(out, c.events)
	return out
}

// TestRunSupervisor_UnregistersProcessOnTerminalExitAndBackoff 验证 B-01-02 + B-EX-01：
// 1. policy=never 退出 → StateFailed、ProcessMgr 注销、PID 文件删除、logger 关闭、service_state(to=failed) pid==0；
// 2. max_retries 耗尽 → 同上；
// 3. on-failure + exit 0 → StateDown、同上；
// 4. always + 长退避 → 进入退避期前立即注销死进程、删 PID 文件、关旧 logger，取消 ctx 后干净退出。
func TestRunSupervisor_UnregistersProcessOnTerminalExitAndBackoff(t *testing.T) {
	runTerminalCase := func(t *testing.T, svcName string, cmd []string, engine *RestartEngine, wantState ServiceState) {
		t.Helper()
		baseDir := t.TempDir()
		logDir := t.TempDir()
		hub := logging.NewServiceLogHub(filepath.Join(logDir, "services"))
		defer hub.CloseAll()

		pm := NewProcessManager()
		pm.SetPIDFileDir(baseDir)
		locks := NewLifecycleLocks()
		rt := NewServiceRuntime(baseDir, logDir, locks, pm, hub, RuntimeHooks{})

		pub := &syncEventCapture{}
		sm := NewStateMachine()
		defer sm.Close()
		sm.SetName(svcName)
		sm.SetPublisher(pub)
		sm.SetPIDProvider(func() int { return pm.ActivePID(svcName) })
		sm.ResetTo(StateUp)

		proc, err := StartProcess(svcName, cmd, os.Environ(), baseDir, nil)
		if err != nil {
			t.Fatalf("StartProcess: %v", err)
		}
		logger, err := logging.NewServiceLoggerWithHub(hub, svcName, 0, 0, true)
		if err != nil {
			t.Fatalf("NewServiceLoggerWithHub: %v", err)
		}
		logger.Start(proc.StdoutPipe(), proc.StderrPipe())
		rt.SetLogger(svcName, logger)
		pm.Register(svcName, proc)

		svcEntry := &watch.ServiceEntry{
			Name:       svcName,
			ConfigPath: filepath.Join(baseDir, "services", svcName, "service.yaml"),
			Config:     &config.ServiceConfig{Name: svcName, Command: cmd},
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			RunSupervisor(context.Background(), svcName, svcEntry, sm, proc, engine, SupervisorCallbacks{
				AcquireLifecycleLock: locks.Lock,
				GetProcess:           pm.Get,
				UnregisterProcess:    pm.UnregisterIfMatch,
				DetachLogger: func(n string) func() {
					l := rt.DetachLogger(n)
					return func() {
						if l != nil {
							_ = l.Close()
						}
					}
				},
				Source: "test",
			})
		}()

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("RunSupervisor did not exit in time")
		}

		if st := sm.Current(); st != wantState {
			t.Fatalf("final state = %s, want %s", st, wantState)
		}
		if p, ok := pm.Get(svcName); ok {
			t.Fatalf("dead process still in ProcessMgr after terminal exit: pid=%d", p.PID())
		}
		if _, err := os.Stat(pidFilePath(baseDir, svcName)); !os.IsNotExist(err) {
			t.Fatalf("PID file still exists after terminal exit, err=%v", err)
		}
		select {
		case <-logger.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("logger was not closed after terminal exit")
		}
		if rt.GetLogger(svcName) != nil {
			t.Fatal("logger still registered in Runtime after terminal exit")
		}

		var foundTerminalEv bool
		for _, ev := range pub.snapshot() {
			if ev["_type"] == "service_state" && ev["to"] == string(wantState) {
				foundTerminalEv = true
				if ev["pid"] != 0 {
					t.Fatalf("service_state(to=%s) carried stale pid=%v, want 0", wantState, ev["pid"])
				}
			}
		}
		if !foundTerminalEv {
			t.Fatalf("expected service_state(to=%s) event, got %+v", wantState, pub.snapshot())
		}
	}

	t.Run("policy_never_failed", func(t *testing.T) {
		runTerminalCase(t, "never-svc", []string{"/bin/sh", "-c", "exit 1"}, NewRestartEngine(RestartNever, 50, 100, 2, 0, 60), StateFailed)
	})

	t.Run("max_retries_exhausted_failed", func(t *testing.T) {
		eng := NewRestartEngine(RestartAlways, 50, 100, 2, 1, 60)
		eng.IncrementRetries() // 已用尽 1/1 次重试
		runTerminalCase(t, "maxretry-svc", []string{"/bin/sh", "-c", "exit 1"}, eng, StateFailed)
	})

	t.Run("on_failure_exit_zero_down", func(t *testing.T) {
		runTerminalCase(t, "normal-exit-svc", []string{"/bin/sh", "-c", "exit 0"}, NewRestartEngine(RestartOnFailure, 50, 100, 2, 3, 60), StateDown)
	})

	t.Run("always_unregisters_before_backoff", func(t *testing.T) {
		baseDir := t.TempDir()
		logDir := t.TempDir()
		hub := logging.NewServiceLogHub(filepath.Join(logDir, "services"))
		defer hub.CloseAll()

		pm := NewProcessManager()
		pm.SetPIDFileDir(baseDir)
		locks := NewLifecycleLocks()
		rt := NewServiceRuntime(baseDir, logDir, locks, pm, hub, RuntimeHooks{})

		sm := NewStateMachine()
		defer sm.Close()
		sm.ResetTo(StateUp)

		proc, err := StartProcess("backoff-core", []string{"/bin/sh", "-c", "exit 1"}, os.Environ(), baseDir, nil)
		if err != nil {
			t.Fatalf("StartProcess: %v", err)
		}
		logger, err := logging.NewServiceLoggerWithHub(hub, "backoff-core", 0, 0, true)
		if err != nil {
			t.Fatalf("NewServiceLoggerWithHub: %v", err)
		}
		logger.Start(proc.StdoutPipe(), proc.StderrPipe())
		rt.SetLogger("backoff-core", logger)
		pm.Register("backoff-core", proc)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		svcEntry := &watch.ServiceEntry{
			Name:       "backoff-core",
			ConfigPath: filepath.Join(baseDir, "services", "backoff-core", "service.yaml"),
			Config:     &config.ServiceConfig{Name: "backoff-core", Command: []string{"/bin/sh", "-c", "exit 1"}},
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			RunSupervisor(ctx, "backoff-core", svcEntry, sm, proc, NewRestartEngine(RestartAlways, 5000, 5000, 2, 3, 60), SupervisorCallbacks{
				AcquireLifecycleLock: locks.Lock,
				GetProcess:           pm.Get,
				UnregisterProcess:    pm.UnregisterIfMatch,
				DetachLogger: func(n string) func() {
					l := rt.DetachLogger(n)
					return func() {
						if l != nil {
							_ = l.Close()
						}
					}
				},
				Source: "test",
			})
		}()

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if sm.Current() == StateStarting {
				if _, ok := pm.Get("backoff-core"); !ok && rt.GetLogger("backoff-core") == nil {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		if sm.Current() != StateStarting {
			t.Fatalf("expected starting during backoff, got %s", sm.Current())
		}
		if p, ok := pm.Get("backoff-core"); ok {
			t.Fatalf("dead process still registered during backoff: pid=%d", p.PID())
		}
		if _, err := os.Stat(pidFilePath(baseDir, "backoff-core")); !os.IsNotExist(err) {
			t.Fatalf("PID file still exists during backoff, err=%v", err)
		}
		select {
		case <-logger.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("old logger was not closed before backoff")
		}

		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("RunSupervisor did not abort backoff on ctx cancel")
		}
		if sm.Current() != StateDown {
			t.Fatalf("state after backoff cancel = %s, want down", sm.Current())
		}
	})
}

// TestRunSupervisor_TerminalExitDoesNotClobberNewerProcess 验证 B-01-02 并发归属守卫：
// proc1 退出准备进入 cleanupTerminalExit 时若已被 proc2 + logger2 替换，
// 不得注销 proc2、删其 PID 文件、关闭 logger2 或将 sm 改写为 StateFailed。
func TestRunSupervisor_TerminalExitDoesNotClobberNewerProcess(t *testing.T) {
	baseDir := t.TempDir()
	logDir := t.TempDir()
	hub := logging.NewServiceLogHub(filepath.Join(logDir, "services"))
	defer hub.CloseAll()

	pm := NewProcessManager()
	pm.SetPIDFileDir(baseDir)
	locks := NewLifecycleLocks()
	rt := NewServiceRuntime(baseDir, logDir, locks, pm, hub, RuntimeHooks{})

	proc1, err := StartProcess("race-svc", []string{"/bin/sh", "-c", "exit 1"}, os.Environ(), baseDir, nil)
	if err != nil {
		t.Fatalf("start proc1: %v", err)
	}
	DrainProcessPipes(proc1)
	_, _, _ = proc1.Wait()

	proc2, err := StartProcess("race-svc", []string{"/bin/sleep", "60"}, os.Environ(), baseDir, nil)
	if err != nil {
		t.Fatalf("start proc2: %v", err)
	}
	defer func() {
		_ = proc2.KillProcessGroup()
		DrainProcessPipes(proc2)
		_, _, _ = proc2.Wait()
	}()
	logger2, err := logging.NewServiceLoggerWithHub(hub, "race-svc", 0, 0, true)
	if err != nil {
		t.Fatalf("create logger2: %v", err)
	}
	logger2.Start(proc2.StdoutPipe(), proc2.StderrPipe())
	rt.SetLogger("race-svc", logger2)
	defer rt.CloseLogger("race-svc")
	pm.Register("race-svc", proc2)

	sm := NewStateMachine()
	defer sm.Close()
	sm.ResetTo(StateUp)

	// 旧世代 proc1 触发 cleanupTerminalExit
	cleanupTerminalExit(context.Background(), "race-svc", proc1, sm, EventMaxRetries, SupervisorCallbacks{
		AcquireLifecycleLock: locks.Lock,
		GetProcess:           pm.Get,
		UnregisterProcess:    pm.UnregisterIfMatch,
		DetachLogger: func(n string) func() {
			l := rt.DetachLogger(n)
			return func() {
				if l != nil {
					_ = l.Close()
				}
			}
		},
	})

	got, ok := pm.Get("race-svc")
	if !ok || got != proc2 {
		t.Fatalf("ProcessMgr clobbered: got=(%v, %v), want proc2", got, ok)
	}
	raw, err := os.ReadFile(pidFilePath(baseDir, "race-svc"))
	if err != nil {
		t.Fatalf("proc2 PID file removed: %v", err)
	}
	var rec pidFileRecord
	if err := json.Unmarshal(raw, &rec); err != nil || rec.PID != proc2.PID() {
		t.Fatalf("PID file corrupted: rec=%+v err=%v", rec, err)
	}
	if rt.GetLogger("race-svc") != logger2 {
		t.Fatal("logger2 was detached by stale cleanupTerminalExit")
	}
	select {
	case <-logger2.Done():
		t.Fatal("logger2 was closed by stale cleanupTerminalExit")
	default:
	}
	if sm.Current() != StateUp {
		t.Fatalf("sm state mutated by stale cleanupTerminalExit: got %s, want up", sm.Current())
	}
}

// TestRunSupervisor_PanicAfterBackoffDetachStillTransitionsFailed_B32AUD02 验证 B32-AUD-02：
// cleanupBeforeBackoff 已注销旧进程后，若在退避结束进入 doRestartProcess 注册新进程前发生 panic，
// recover 必须识别 activeProc==nil 且无新世代接管，仍将状态机收口至 StateFailed（不卡死在 StateStarting）。
func TestRunSupervisor_PanicAfterBackoffDetachStillTransitionsFailed_B32AUD02(t *testing.T) {
	baseDir := t.TempDir()
	pm := NewProcessManager()
	locks := NewLifecycleLocks()

	proc, err := StartProcess("panic-backoff", []string{"/bin/sh", "-c", "exit 1"}, os.Environ(), baseDir, nil)
	if err != nil {
		t.Fatalf("StartProcess: %v", err)
	}
	DrainProcessPipes(proc)
	pm.Register("panic-backoff", proc)

	sm := NewStateMachine()
	defer sm.Close()
	sm.ResetTo(StateUp)

	svcEntry := &watch.ServiceEntry{
		Name:       "panic-backoff",
		ConfigPath: filepath.Join(baseDir, "services", "panic-backoff", "service.yaml"),
		Config:     &config.ServiceConfig{Name: "panic-backoff", Command: []string{"/bin/sleep", "60"}},
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		RunSupervisor(context.Background(), "panic-backoff", svcEntry, sm, proc, NewRestartEngine(RestartAlways, 10, 20, 2, 3, 60), SupervisorCallbacks{
			AcquireLifecycleLock: locks.Lock,
			GetProcess:           pm.Get,
			UnregisterProcess:    pm.UnregisterIfMatch,
			GetLaunchContext: func() ([]string, *config.RuntimeRegistry, map[string]*watch.SystemEntry) {
				panic("simulated panic after backoff detach before RegisterProcess")
			},
			Source: "test",
		})
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunSupervisor did not exit after recovered panic")
	}

	if st := sm.Current(); st != StateFailed {
		t.Fatalf("state after panic during restart = %s, want failed (stuck in starting?)", st)
	}
}
