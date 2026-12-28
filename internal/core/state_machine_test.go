package core

import (
	"sync"
	"testing"
)

// fakePublisher 记录发布的事件，用于验证状态转移时的事件发布
// EventPublisher 接口签名为 Publish(string, any)
type fakePublisher struct {
	mu       sync.Mutex
	events   []string
	payloads []any
}

func (f *fakePublisher) Publish(event string, payload any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, event)
	f.payloads = append(f.payloads, payload)
}

func (f *fakePublisher) count(event string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, e := range f.events {
		if e == event {
			n++
		}
	}
	return n
}

// TestStateMachine_ResetToPublishes 验证 ResetTo 在设置 publisher 后发布 admin_reset 事件
// 补齐 state_test.go 未覆盖的 ResetTo 发布分支（state_machine.go:147-154）
func TestStateMachine_ResetToPublishes(t *testing.T) {
	sm := NewStateMachine()
	defer sm.Close()
	pub := &fakePublisher{}
	sm.SetPublisher(pub)
	sm.SetName("svc1")

	sm.ResetTo(StateDown)
	if pub.count("service_state") != 1 {
		t.Fatalf("expected 1 service_state publish, got %d", pub.count("service_state"))
	}
	if sm.Current() != StateDown {
		t.Fatalf("expected state down after ResetTo, got %s", sm.Current())
	}
	// 校验 payload 内容
	pub.mu.Lock()
	last := pub.payloads[len(pub.payloads)-1].(map[string]any)
	pub.mu.Unlock()
	if last["event"] != "admin_reset" || last["new_state"] != string(StateDown) {
		t.Fatalf("unexpected admin_reset payload: %+v", last)
	}
}

// TestStateMachine_PublishesReadyAndFailed 验证到达 ready/failed 时发布 service_ready/service_failed
// 补齐 state_test.go 未覆盖的 run() 循环发布分支（state_machine.go:219-238）
func TestStateMachine_PublishesReadyAndFailed(t *testing.T) {
	sm := NewStateMachine()
	defer sm.Close()
	pub := &fakePublisher{}
	sm.SetPublisher(pub)
	sm.SetName("svc1")

	// pending -> starting -> up -> ready
	sm.Transition(EventDependsReady)
	sm.Transition(EventProcessStarted)
	sm.Transition(EventReadinessPassed)
	if sm.Current() != StateReady {
		t.Fatalf("expected ready, got %s", sm.Current())
	}
	if pub.count("service_ready") != 1 {
		t.Fatalf("expected 1 service_ready event, got %d", pub.count("service_ready"))
	}

	// down -> starting -> up -> failed
	sm.ResetTo(StateDown)
	sm.Transition(EventManualStart)
	sm.Transition(EventProcessStarted)
	sm.Transition(EventMaxRetries)
	if sm.Current() != StateFailed {
		t.Fatalf("expected failed, got %s", sm.Current())
	}
	if pub.count("service_failed") != 1 {
		t.Fatalf("expected 1 service_failed event, got %d", pub.count("service_failed"))
	}
}

// TestStateMachine_PublishesServiceStateOnEachTransition 验证每次合法转移都会发布 service_state
func TestStateMachine_PublishesServiceStateOnEachTransition(t *testing.T) {
	sm := NewStateMachine()
	defer sm.Close()
	pub := &fakePublisher{}
	sm.SetPublisher(pub)
	sm.SetName("svc1")

	sm.Transition(EventDependsReady)
	sm.Transition(EventProcessStarted)
	sm.Transition(EventReadinessPassed)
	sm.Transition(EventStopRequested)
	sm.Transition(EventProcessExited)

	// 5 次合法转移 → 5 次 service_state 发布
	if pub.count("service_state") != 5 {
		t.Fatalf("expected 5 service_state events, got %d", pub.count("service_state"))
	}
}

// TestStateMachine_StartingToStoppingAndFailedPaths_A01_2 验证 starting→stopping 与 failed 进入路径。
func TestStateMachine_StartingToStoppingAndFailedPaths_A01_2(t *testing.T) {
	sm := NewStateMachine()
	defer sm.Close()

	// pending -> starting -> stopping -> down
	if _, ok := sm.Transition(EventDependsReady); !ok {
		t.Fatal("expected pending -> starting")
	}
	if _, ok := sm.Transition(EventStopRequested); !ok || sm.Current() != StateStopping {
		t.Fatalf("expected starting -> stopping, got state=%s ok=%v", sm.Current(), ok)
	}
	if _, ok := sm.Transition(EventProcessExited); !ok || sm.Current() != StateDown {
		t.Fatalf("expected stopping -> down, got state=%s ok=%v", sm.Current(), ok)
	}

	// down -> starting -> up -> failed (readiness timeout)
	if _, ok := sm.Transition(EventManualStart); !ok {
		t.Fatal("expected down -> starting")
	}
	if _, ok := sm.Transition(EventProcessStarted); !ok {
		t.Fatal("expected starting -> up")
	}
	if _, ok := sm.Transition(EventReadinessTimeout); !ok || sm.Current() != StateFailed {
		t.Fatalf("expected up -> failed on readiness timeout, got state=%s ok=%v", sm.Current(), ok)
	}
}

// TestCompleteReadiness_RejectedSkipsSideEffects_A01_1 验证转移被拒时不执行任何副作用回调。
func TestCompleteReadiness_RejectedSkipsSideEffects_A01_1(t *testing.T) {
	sm := NewStateMachine()
	defer sm.Close()
	// 当前为 pending（非 up），readiness_passed 必须被拒
	called := 0
	ok := CompleteReadiness(sm, nil, func() { called++ }, func() { called++ })
	if ok {
		t.Fatal("expected CompleteReadiness rejected from pending state")
	}
	if called != 0 {
		t.Fatalf("expected zero side effects when transition rejected, got %d", called)
	}

	// 进入 up 后再调用，必须成功且两侧副作用各触发一次
	sm.Transition(EventDependsReady)
	sm.Transition(EventProcessStarted)
	ok = CompleteReadiness(sm, nil, func() { called++ }, func() { called++ })
	if !ok || sm.Current() != StateReady || called != 2 {
		t.Fatalf("expected CompleteReadiness success (state=%s ok=%v called=%d)", sm.Current(), ok, called)
	}
}
