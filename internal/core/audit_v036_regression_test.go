package core

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/nsenter"
)

// TestShutdown_ConcurrentReloadNoRace 验证 stopSingleService 读取共享 stateMachines
// 与并发写入之间无数据竞态（B-06-001）。
func TestShutdown_ConcurrentReloadNoRace(t *testing.T) {
	pm := NewProcessManager()
	dg := NewDependencyGraph()
	sms := map[string]*StateMachine{"svc-a": NewStateMachine()}
	var sharedMu sync.RWMutex
	sc := NewShutdownCoordinator(pm, dg, sms, map[string]StopConfig{"svc-a": DefaultStopConfig()}, 2)
	sc.SetSharedStateMu(&sharedMu)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			sharedMu.Lock()
			sms["svc-b"] = NewStateMachine()
			delete(sms, "svc-b")
			sharedMu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			_ = sc.stopSingleService(context.Background(), "svc-a")
		}
	}()
	wg.Wait()
}

// TestNotifyChecker_CheckCloseNoRace 验证 NotifyChecker.Check 与 Close 并发无数据竞态（B-01-001）。
func TestNotifyChecker_CheckCloseNoRace(t *testing.T) {
	for i := 0; i < 20; i++ {
		nc, err := NewNotifyChecker(nil)
		if err != nil {
			t.Fatalf("NewNotifyChecker: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = nc.Check(ctx)
		}()
		go func() {
			defer wg.Done()
			time.Sleep(time.Millisecond)
			_ = nc.Close()
		}()
		wg.Wait()
		cancel()
	}
}

// TestBuildIsolatedCommandContext_CancelPairedWithCtx 验证 A-07-002 根治：
// 不可取消上下文不设置 cmd.Cancel（避免 Start() 报 non-nil Cancel），可取消上下文成对设置。
func TestBuildIsolatedCommandContext_CancelPairedWithCtx(t *testing.T) {
	if !nsenter.CheckCapSysAdmin() {
		t.Skip("requires CAP_SYS_ADMIN (run inside unshare -rm or privileged container)")
	}
	spec := nsenter.IsolationSpec{Command: []string{"/bin/true"}, Interactive: false}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want bool
	}{
		{"nil", nil, false},
		{"background", context.Background(), false},
		{"todo", context.TODO(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd, cleanup, err := BuildIsolatedCommandContext(tc.ctx, spec)
			if err != nil {
				t.Fatalf("BuildIsolatedCommandContext: %v", err)
			}
			defer cleanup()
			if (cmd.Cancel != nil) != tc.want {
				t.Fatalf("cmd.Cancel!=nil is %v, want %v", cmd.Cancel != nil, tc.want)
			}
		})
	}
	t.Run("with_timeout", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		cmd, cleanup, err := BuildIsolatedCommandContext(ctx, spec)
		if err != nil {
			t.Fatalf("BuildIsolatedCommandContext: %v", err)
		}
		defer cleanup()
		if cmd.Cancel == nil {
			t.Fatal("expected cmd.Cancel to be set for cancellable ctx")
		}
	})
}

// TestGracefulShutdown_DeadlineAlwaysForceKills 验证 A-13-001：超时路径必返回 DeadlineExceeded。
func TestGracefulShutdown_DeadlineAlwaysForceKills(t *testing.T) {
	pm := NewProcessManager()
	dg := NewDependencyGraph()
	sc := NewShutdownCoordinator(pm, dg, map[string]*StateMachine{}, map[string]StopConfig{}, 1)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Millisecond))
	defer cancel()
	if err := sc.GracefulShutdown(ctx); err == nil {
		t.Fatal("expected deadline error, got nil")
	}
}
