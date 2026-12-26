package core

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/watch"
)

// A-07-1 回归测试：重启后状态转移被拒绝（例如服务已手动置为 down）时，
// 必须杀死新进程、排空关闭管道、回收僵尸进程并注销 managed PID，避免复活、僵尸与 fd 泄漏。
func TestDoRestartProcess_RejectedTransitionReapsAndCleansUp(t *testing.T) {
	svcDir := t.TempDir()
	svcEntry := &watch.ServiceEntry{
		Name:       "reject-restart-demo",
		ConfigPath: filepath.Join(svcDir, "service.yaml"),
		Config: &config.ServiceConfig{
			Name:    "reject-restart-demo",
			Command: []string{"/bin/sleep", "30"},
		},
	}

	sm := NewStateMachine()
	t.Cleanup(sm.Close)
	sm.ResetTo(StateDown)
	engine := NewRestartEngine(RestartOnFailure, 100, 1000, 2, 3, 60)

	beforeManaged := ListManagedPIDs()
	proc, checker, ok := doRestartProcess("reject-restart-demo", svcEntry, sm, engine, SupervisorCallbacks{}, nil)
	if ok || proc != nil || checker != nil {
		t.Fatalf("expected rejected restart to return (nil, nil, false), got (%v, %v, %v)", proc, checker, ok)
	}
	if sm.Current() != StateDown {
		t.Fatalf("state changed unexpectedly: got %s, want down", sm.Current())
	}

	// 等待异步 Wait() 回收子进程并注销 managed PID
	deadline := time.Now().Add(3 * time.Second)
	for {
		afterManaged := ListManagedPIDs()
		leaked := false
		for pid := range afterManaged {
			if _, existed := beforeManaged[pid]; !existed {
				leaked = true
				break
			}
		}
		if !leaked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("managed PID leaked after rejected restart: before=%v after=%v", beforeManaged, afterManaged)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 额外校验 /proc/self/fd 不随多次拒绝重启持续增长
	readFDCount := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Skipf("cannot read /proc/self/fd: %v", err)
		}
		return len(entries)
	}
	baseFD := readFDCount()
	for i := 0; i < 4; i++ {
		_, _, ok := doRestartProcess("reject-restart-demo", svcEntry, sm, engine, SupervisorCallbacks{}, nil)
		if ok {
			t.Fatalf("iteration %d: expected ok=false", i)
		}
	}
	fdDeadline := time.Now().Add(3 * time.Second)
	for {
		if readFDCount() <= baseFD+2 {
			break
		}
		if time.Now().After(fdDeadline) {
			t.Fatalf("fd count grew after rejected restarts: before=%d after=%d", baseFD, readFDCount())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A-07-1 回归测试（持锁复检分支）：验证 RunSupervisor 退避结束后、获取生命周期锁期间，
// 若服务已被外部置为 down 或旧 supervisor ctx 已被取消，持锁二次校验必须拦截并中止重启，
// 绝不进入 doRestartProcess 启动重复/复活进程。
func TestRunSupervisor_LockRecheckPreventsResurrection(t *testing.T) {
	runCase := func(t *testing.T, name string, mutateOnLock func(sm *StateMachine, cancel context.CancelFunc)) {
		t.Helper()
		svcDir := t.TempDir()
		svcEntry := &watch.ServiceEntry{
			Name:       name,
			ConfigPath: filepath.Join(svcDir, "service.yaml"),
			Config: &config.ServiceConfig{
				Name:    name,
				Command: []string{"/bin/sh", "-c", "exit 1"},
			},
		}

		sm := NewStateMachine()
		t.Cleanup(sm.Close)
		sm.ResetTo(StateUp)

		engine := NewRestartEngine(RestartOnFailure, 10, 50, 2, 3, 60)

		initialProc, err := StartServiceProcess(name, svcEntry.Config.Command, nil, svcDir, svcEntry.Config.ToCredentialSpec(), svcEntry.ConfigPath)
		if err != nil {
			t.Fatalf("StartServiceProcess failed: %v", err)
		}
		DrainProcessPipes(initialProc)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var lockAcquired atomic.Bool
		var buildEnvCalled atomic.Bool
		var restarted atomic.Bool
		var spawnedNext atomic.Bool

		cb := SupervisorCallbacks{
			Source: "test",
			AcquireLifecycleLock: func(string) func() {
				lockAcquired.Store(true)
				// 模拟在退避结束到拿到锁的窗口内，外部操作（手动停止或手动重启）变更了状态/取消了旧 ctx
				mutateOnLock(sm, cancel)
				return func() {}
			},
			BuildEnv: func(string) []string {
				buildEnvCalled.Store(true)
				return nil
			},
			OnCrashRestart: func(string) {
				restarted.Store(true)
			},
			SpawnNextSupervisor: func(string, *watch.ServiceEntry, *StateMachine, *Process, *RestartEngine) context.Context {
				spawnedNext.Store(true)
				return ctx
			},
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			RunSupervisor(ctx, name, svcEntry, sm, initialProc, engine, cb)
		}()

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("RunSupervisor did not exit in time")
		}

		if !lockAcquired.Load() {
			t.Fatal("expected AcquireLifecycleLock to be invoked before lock-recheck")
		}
		if buildEnvCalled.Load() {
			t.Fatal("lock-recheck failed: doRestartProcess (BuildEnv) was called despite state/ctx invalidation")
		}
		if restarted.Load() || spawnedNext.Load() {
			t.Fatalf("lock-recheck failed: service resurrected (restarted=%v spawnedNext=%v)", restarted.Load(), spawnedNext.Load())
		}
	}

	t.Run("state_changed_to_down_before_lock", func(t *testing.T) {
		runCase(t, "lock-recheck-down", func(sm *StateMachine, _ context.CancelFunc) {
			sm.ResetTo(StateDown)
		})
	})

	t.Run("ctx_canceled_while_state_starting", func(t *testing.T) {
		runCase(t, "lock-recheck-ctx-canceled", func(_ *StateMachine, cancel context.CancelFunc) {
			// 模拟手动重启：取消旧 supervisor ctx，但状态仍处于 starting
			cancel()
		})
	})
}
