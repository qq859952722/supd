package core

import (
	"sync"
	"testing"
)

// TestManagedPIDRegistry_LifecycleAndConcurrency 验证 A-13-001 修复：
// StartProcess 启动的子进程自动登记到受管 PID 集合，Wait 回收后自动注销，并发安全。
func TestManagedPIDRegistry_LifecycleAndConcurrency(t *testing.T) {
	proc, err := StartProcess("managed-pid-test", []string{"/bin/sh", "-c", "sleep 0.05"}, nil, "", nil)
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}
	pid := proc.PID()
	if !IsManagedPID(pid) {
		t.Fatalf("expected pid %d to be registered as managed while running", pid)
	}
	code, _, _ := proc.Wait()
	if code != 0 {
		t.Fatalf("expected exit 0, got %d", code)
	}
	if IsManagedPID(pid) {
		t.Fatalf("expected pid %d to be unregistered after Wait()", pid)
	}

	var wg sync.WaitGroup
	for i := 1; i <= 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			fakePID := 900000 + id
			for j := 0; j < 50; j++ {
				RegisterManagedPID(fakePID)
				_ = IsManagedPID(fakePID)
				UnregisterManagedPID(fakePID)
			}
		}(i)
	}
	wg.Wait()
}

// TestStateMachine_ResetToAndDoubleCloseSafe 验证 B-EX-001 修复：
// ResetTo 走串行通道与 Transition 并发安全，且重复 Close() 不 panic。
func TestStateMachine_ResetToAndDoubleCloseSafe(t *testing.T) {
	sm := NewStateMachine()
	sm.SetName("test-sm")
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			sm.Transition(EventDependsReady)
			sm.Transition(EventProcessStarted)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			sm.ResetTo(StateDown)
		}
	}()
	wg.Wait()
	sm.Close()
	sm.Close() // 不得 panic
}
