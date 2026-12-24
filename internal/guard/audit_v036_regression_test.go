package guard

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
)

// TestOrphanGuard_ConcurrentStopAndBurstNoRace 验证 B-05-001 根治：
// 并发调用 Stop() 与 burst 回调调度/退出之间无 WaitGroup 竞态、无双关 panic。
func TestOrphanGuard_ConcurrentStopAndBurstNoRace(t *testing.T) {
	for i := 0; i < 20; i++ {
		g := NewOrphanGuard(t.TempDir(), config.OrphanGuardConfig{Mode: "off"}, nil, OrphanGuardHooks{})
		ctx, cancel := context.WithCancel(context.Background())
		g.Start(ctx)

		var wg sync.WaitGroup
		for j := 0; j < 6; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				g.runBurstScan(ctx)
			}()
		}
		for j := 0; j < 6; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				g.Stop()
			}()
		}
		wg.Wait()
		cancel()
	}
}

// TestOrphanGuard_RunBurstScanAfterStopIsNoOp 验证 Stop() 后 runBurstScan 立即返回。
func TestOrphanGuard_RunBurstScanAfterStopIsNoOp(t *testing.T) {
	g := NewOrphanGuard(t.TempDir(), config.OrphanGuardConfig{Mode: "off"}, nil, OrphanGuardHooks{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g.Start(ctx)
	g.Stop()

	done := make(chan struct{})
	go func() {
		defer close(done)
		g.runBurstScan(ctx)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("runBurstScan blocked after Stop()")
	}
}
