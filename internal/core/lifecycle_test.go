package core

import "testing"

// TestCompleteReadinessGuarded_RejectsStaleOwner 验证 B-01-01：
// 1. verifyOwner 返回 false 时，不转移状态、不调用 RecordStart/onDependable/onPostReady；
// 2. verifyOwner 返回 true 时，短锁内原子转移 up->ready，解锁后再执行 onDependable 与 onPostReady
//    （在两个回调内部 TryLock 必成功，证明绝不持 LifecycleLocks 调外部回调）。
func TestCompleteReadinessGuarded_RejectsStaleOwner(t *testing.T) {
	locks := NewLifecycleLocks()

	t.Run("stale_owner_rejected", func(t *testing.T) {
		sm := NewStateMachine()
		defer sm.Close()
		sm.ResetTo(StateUp)
		engine := NewRestartEngine(RestartAlways, 100, 1000, 2, 3, 60)

		dependableCalled := false
		postReadyCalled := false
		ok := CompleteReadinessGuarded(
			func() func() { return locks.Lock("svc") },
			func() bool { return false },
			sm,
			engine,
			func() { dependableCalled = true },
			func() { postReadyCalled = true },
		)
		if ok {
			t.Fatal("CompleteReadinessGuarded must return false when verifyOwner rejects")
		}
		if sm.Current() != StateUp {
			t.Fatalf("state mutated on stale owner: got %s, want up", sm.Current())
		}
		if dependableCalled || postReadyCalled {
			t.Fatalf("side effects invoked on stale owner: dependable=%v postReady=%v", dependableCalled, postReadyCalled)
		}
		// 确保锁已释放
		unlock, acquired := locks.TryLock("svc")
		if !acquired {
			t.Fatal("LifecycleLocks remained locked after stale-owner rejection")
		}
		unlock()
	})

	t.Run("valid_owner_callbacks_run_outside_lock", func(t *testing.T) {
		sm := NewStateMachine()
		defer sm.Close()
		sm.ResetTo(StateUp)
		engine := NewRestartEngine(RestartAlways, 100, 1000, 2, 3, 60)

		dependableCalled := false
		postReadyCalled := false
		ok := CompleteReadinessGuarded(
			func() func() { return locks.Lock("svc") },
			func() bool { return true },
			sm,
			engine,
			func() {
				dependableCalled = true
				unlock, acquired := locks.TryLock("svc")
				if !acquired {
					t.Error("onDependable ran while LifecycleLocks was still held")
					return
				}
				unlock()
			},
			func() {
				postReadyCalled = true
				unlock, acquired := locks.TryLock("svc")
				if !acquired {
					t.Error("onPostReady ran while LifecycleLocks was still held")
					return
				}
				unlock()
			},
		)
		if !ok {
			t.Fatal("CompleteReadinessGuarded returned false for valid owner")
		}
		if sm.Current() != StateReady {
			t.Fatalf("state = %s, want ready", sm.Current())
		}
		if !dependableCalled || !postReadyCalled {
			t.Fatalf("callbacks not called: dependable=%v postReady=%v", dependableCalled, postReadyCalled)
		}
	})
}
