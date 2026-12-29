package extension

import (
	"context"
	"testing"
	"time"
)

// E-06 / A-04-01 回归测试：serialize 策略下后续任务实际入队时触发 onQueued 回调（可用于 cron/lifecycle/操作全路径记录 TaskPending）。
func TestActionTracker_ApplyWithQueuedHook_E06(t *testing.T) {
	cm := NewConcurrencyManager()
	tracker := cm.GetTracker("", "ser-ext", "run", PolicySerialize, 0)

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	firstDone := make(chan struct{})

	go func() {
		defer close(firstDone)
		_, _ = tracker.ApplyWithQueuedHook(context.Background(), "run-1", nil, func(ctx context.Context) (*RunResult, error) {
			close(firstStarted)
			<-releaseFirst
			return &RunResult{RunID: "run-1", State: TaskSuccess}, nil
		})
	}()

	<-firstStarted

	tm := NewTaskManager(7)
	queuedCh := make(chan struct{})
	secondDone := make(chan *RunResult, 1)
	go func() {
		res, _ := tracker.ApplyWithQueuedHook(context.Background(), "run-2", func() {
			tm.RecordRun(&RunResult{
				RunID:         "run-2",
				ExtensionName: "ser-ext",
				ActionID:      "run",
				State:         TaskPending,
				StartedAt:     time.Now(),
				TriggerType:   "on_schedule",
			})
			close(queuedCh)
		}, func(ctx context.Context) (*RunResult, error) {
			return &RunResult{RunID: "run-2", State: TaskSuccess}, nil
		})
		secondDone <- res
	}()

	select {
	case <-queuedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for onQueued callback")
	}

	got := tm.GetRun("run-2")
	if got == nil || got.State != TaskPending {
		t.Fatalf("expected run-2 to be recorded as TaskPending while queued, got %+v", got)
	}

	close(releaseFirst)
	<-firstDone
	res := <-secondDone
	if res == nil || res.State != TaskSuccess {
		t.Fatalf("expected run-2 to complete with TaskSuccess, got %+v", res)
	}
}
