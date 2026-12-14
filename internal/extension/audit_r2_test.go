package extension

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
)

// TestActionTracker_UpdatePolicyReleasesDebouncePending 验证 B-05-001 修复：
// 热重载切走 debounce 策略时，等待中的 debouncePending 收到 TaskCanceled 立即退出不泄漏。
func TestActionTracker_UpdatePolicyReleasesDebouncePending(t *testing.T) {
	tracker := NewActionTracker(PolicyDebounce, 5000)

	done := make(chan *RunResult, 1)
	go func() {
		res, _ := tracker.Apply(context.Background(), "run-debounce-1", func(ctx context.Context) (*RunResult, error) {
			return &RunResult{RunID: "run-debounce-1", State: TaskSuccess}, nil
		})
		done <- res
	}()

	// 等待 goroutine 进入 debouncePending
	time.Sleep(30 * time.Millisecond)

	// 热重载切为 replace
	tracker.UpdatePolicy(PolicyReplace, 0)

	select {
	case res := <-done:
		if res == nil || res.State != TaskCanceled {
			t.Fatalf("expected TaskCanceled, got %+v", res)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("debounce waiter goroutine leaked after UpdatePolicy")
	}
}

// TestExecutor_SetRuntimesConcurrentRace 验证 B-04-001 修复：
// 并发调用 SetRuntimes 与 buildExecContext 零竞态。
func TestExecutor_SetRuntimesConcurrentRace(t *testing.T) {
	exec := NewExecutor(t.TempDir(), t.TempDir())
	meta := &config.ExtensionMeta{
		Name:    "race-ext",
		Version: "1.0.0",
		Entry:   "run.sh",
		Runtime: "sh",
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 30; j++ {
				exec.SetRuntimes(map[string]string{"sh": "/bin/sh"}, map[string]string{})
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 30; j++ {
				_, _ = exec.buildExecContext("short", meta, TriggerContext{EventType: "on_demand"}, nil)
			}
		}()
	}
	wg.Wait()
}

// TestActionTracker_DebouncePolicySwitchNoPanic 验证 B-05-001 修复：
// 并发调用 Apply 与 UpdatePolicy 在 debounce <-> replace 间高频切换不发生 nil pointer panic 或竞态。
func TestActionTracker_DebouncePolicySwitchNoPanic(t *testing.T) {
	tracker := NewActionTracker(PolicyDebounce, 50)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
				_, _ = tracker.Apply(ctx, "run-sw", func(ctx context.Context) (*RunResult, error) {
					return &RunResult{RunID: "run-sw", State: TaskSuccess}, nil
				})
				cancel()
			}
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 40; j++ {
			if j%2 == 0 {
				tracker.UpdatePolicy(PolicyReplace, 0)
			} else {
				tracker.UpdatePolicy(PolicyDebounce, 50)
			}
			time.Sleep(time.Millisecond)
		}
	}()
	wg.Wait()
	tracker.Stop()
}

// TestDispatcher_SetGlobalEnvFilesConcurrentRace 验证 B-06-001 修复：
// 并发调用 SetGlobalEnvFiles 与 buildMergedEnv 零竞态。
func TestDispatcher_SetGlobalEnvFilesConcurrentRace(t *testing.T) {
	baseDir := t.TempDir()
	d := NewDispatcher(NewExecutor(t.TempDir(), baseDir), baseDir, t.TempDir(), 60)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				d.SetGlobalEnvFiles([]string{"env/a.yaml", "env/b.yaml"})
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_ = d.buildMergedEnv(TriggerContext{EventType: "on_demand"})
			}
		}()
	}
	wg.Wait()
}
