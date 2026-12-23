package extension

import (
	"context"
	"testing"
	"time"
)

// L-01-001 / B-05-EX-07: 验证 MarkDraining 立即取消并清空 serialize pending 队列，
// 同时允许已运行任务正常完成且 WaitForAllRunning 准确等待并返回 0。
func TestConcurrencyManager_MarkDrainingAndWait(t *testing.T) {
	cm := NewConcurrencyManager()
	tracker := cm.GetTracker("svc-a", "ext-a", "act-a", PolicySerialize, 0)

	started := make(chan struct{})
	release := make(chan struct{})
	firstDone := make(chan *RunResult, 1)

	go func() {
		res, _ := tracker.Apply(context.Background(), "run-1", func(ctx context.Context) (*RunResult, error) {
			close(started)
			<-release
			return &RunResult{RunID: "run-1", State: TaskSuccess}, nil
		})
		firstDone <- res
	}()
	<-started

	pendingRan := false
	pendingDone := make(chan *RunResult, 1)
	go func() {
		res, _ := tracker.Apply(context.Background(), "run-2", func(ctx context.Context) (*RunResult, error) {
			pendingRan = true
			return &RunResult{RunID: "run-2", State: TaskSuccess}, nil
		})
		pendingDone <- res
	}()

	// 等待 run-2 进入 pendingRuns 队列
	deadline := time.Now().Add(2 * time.Second)
	for {
		busy, _ := cm.PeekSerializeState("svc-a", "ext-a", "act-a")
		tracker.mu.Lock()
		pendingCount := len(tracker.pendingRuns)
		tracker.mu.Unlock()
		if busy && pendingCount == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for pending run to enqueue")
		}
		time.Sleep(5 * time.Millisecond)
	}

	cm.MarkDraining()
	if !cm.IsDraining() {
		t.Fatalf("expected IsDraining() == true after MarkDraining")
	}

	// 在 run-1 尚未释放前，MarkDraining 必须立即取消 pending 队列中的 run-2
	select {
	case res := <-pendingDone:
		if res == nil || res.State != TaskCanceled {
			t.Fatalf("expected pending run to be canceled by MarkDraining, got: %+v", res)
		}
	case <-time.After(time.Second):
		t.Fatalf("pending run was not canceled by MarkDraining while running task still active")
	}
	if pendingRan {
		t.Fatalf("pending run should not have executed")
	}

	// 释放运行中的 run-1，WaitForAllRunning 应等待其结束并返回 0
	close(release)
	if rem := cm.WaitForAllRunning(2 * time.Second); rem != 0 {
		t.Fatalf("expected 0 remaining tasks, got %d", rem)
	}
	res1 := <-firstDone
	if res1 == nil || res1.State != TaskSuccess {
		t.Fatalf("expected running task to complete normally, got: %+v", res1)
	}
}
