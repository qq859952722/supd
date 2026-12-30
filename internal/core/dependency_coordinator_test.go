package core

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDependencyCoordinatorStartsEligibleDependentOnce(t *testing.T) {
	graph := NewDependencyGraph()
	graph.AddService("db", nil)
	graph.AddService("api", []string{"db"})

	var eligible atomic.Bool
	var starts atomic.Int32
	started := make(chan struct{}, 1)
	coordinator := NewDependencyCoordinator(graph, func(name string) bool {
		return name == "api" && eligible.Load()
	}, func(_ context.Context, name string) error {
		starts.Add(1)
		started <- struct{}{}
		time.Sleep(20 * time.Millisecond)
		return nil
	})
	coordinator.Enable()

	coordinator.OnServiceDependable(context.Background(), "db")
	select {
	case <-started:
		t.Fatal("ineligible dependent was started")
	case <-time.After(20 * time.Millisecond):
	}

	eligible.Store(true)
	coordinator.OnServiceDependable(context.Background(), "db")
	coordinator.OnServiceDependable(context.Background(), "db")
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("eligible dependent was not started")
	}
	time.Sleep(30 * time.Millisecond)
	if got := starts.Load(); got != 1 {
		t.Fatalf("start count = %d, want 1", got)
	}
}

func TestDependencyCoordinatorDisabledDuringBootstrap(t *testing.T) {
	graph := NewDependencyGraph()
	graph.AddService("db", nil)
	graph.AddService("api", []string{"db"})
	var starts atomic.Int32
	coordinator := NewDependencyCoordinator(graph, func(string) bool { return true }, func(context.Context, string) error {
		starts.Add(1)
		return nil
	})
	coordinator.OnServiceDependable(context.Background(), "db")
	time.Sleep(20 * time.Millisecond)
	if got := starts.Load(); got != 0 {
		t.Fatalf("disabled coordinator start count = %d, want 0", got)
	}
}

func TestDependencyCoordinator_UpdateGraphTriggersNewDependents_G0501(t *testing.T) {
	// 1. nil 接收者防御：UpdateGraph / Enable / OnServiceDependable 均不得 panic
	var nilCoord *DependencyCoordinator
	nilCoord.UpdateGraph(NewDependencyGraph())
	nilCoord.Enable()
	nilCoord.OnServiceDependable(context.Background(), "db")

	// 2. 热重载切换依赖图：db -> api 切换为 db -> worker
	g1 := NewDependencyGraph()
	g1.AddService("db", nil)
	g1.AddService("api", []string{"db"})

	var apiStarts atomic.Int32
	var workerStarts atomic.Int32
	startedCh := make(chan string, 16)

	coordinator := NewDependencyCoordinator(g1, func(string) bool { return true }, func(_ context.Context, name string) error {
		switch name {
		case "api":
			apiStarts.Add(1)
		case "worker":
			workerStarts.Add(1)
		}
		startedCh <- name
		if name == "worker" {
			return errors.New("simulated start error")
		}
		return nil
	})
	coordinator.Enable()

	g2 := NewDependencyGraph()
	g2.AddService("db", nil)
	g2.AddService("worker", []string{"db"})
	coordinator.UpdateGraph(g2)

	// 同时验证 nil ctx 兜底归一化与 start 返回 error 分支不崩溃
	var nilCtx context.Context
	coordinator.OnServiceDependable(nilCtx, "db")

	select {
	case got := <-startedCh:
		if got != "worker" {
			t.Fatalf("started service = %q, want %q", got, "worker")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for worker to start after UpdateGraph")
	}

	if got := apiStarts.Load(); got != 0 {
		t.Fatalf("old dependent api start count = %d, want 0", got)
	}
	if got := workerStarts.Load(); got != 1 {
		t.Fatalf("new dependent worker start count = %d, want 1", got)
	}

	// 3. 已取消的 ctx 不触发 start
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	var canceledStarts atomic.Int32
	canceledCoord := NewDependencyCoordinator(g2, func(string) bool { return true }, func(_ context.Context, _ string) error {
		canceledStarts.Add(1)
		return nil
	})
	canceledCoord.Enable()
	canceledCoord.OnServiceDependable(canceledCtx, "db")
	// 等待 goroutine 退出（通过轮询 starting 清空）
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		canceledCoord.mu.Lock()
		n := len(canceledCoord.starting)
		canceledCoord.mu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if got := canceledStarts.Load(); got != 0 {
		t.Fatalf("canceled ctx should not call start, got %d", got)
	}

	// 4. 更新为 nil 图后调用不 panic 且不触发启动
	coordinator.UpdateGraph(nil)
	coordinator.OnServiceDependable(context.Background(), "db")
	select {
	case got := <-startedCh:
		t.Fatalf("nil graph should not start any service, got %q", got)
	case <-time.After(30 * time.Millisecond):
	}

	// 5. 并发 -race 安全：并发交替 UpdateGraph 与 OnServiceDependable
	raceCtx, raceCancel := context.WithCancel(context.Background())
	t.Cleanup(raceCancel)
	raceCoord := NewDependencyCoordinator(g1, func(string) bool { return true }, func(context.Context, string) error {
		return nil
	})
	raceCoord.Enable()

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if (id+j)%2 == 0 {
					raceCoord.UpdateGraph(g1)
				} else {
					raceCoord.UpdateGraph(g2)
				}
				raceCoord.OnServiceDependable(raceCtx, "db")
			}
		}(i)
	}
	wg.Wait()
	// 等待所有异步 tryStart goroutine 收尾，避免残留
	waitDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitDeadline) {
		raceCoord.mu.Lock()
		remaining := len(raceCoord.starting)
		raceCoord.mu.Unlock()
		if remaining == 0 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestBootstrap_SetOnServiceDependable_G0501(t *testing.T) {
	b := NewBootstrap(BootstrapConfig{})

	// 1. 回调为空时不 panic
	b.notifyDependable("db")

	// 2. 注入 fn1
	var mu sync.Mutex
	var got1, got2 []string
	b.SetOnServiceDependable(func(name string) {
		mu.Lock()
		got1 = append(got1, name)
		mu.Unlock()
	})
	b.notifyDependable("db")
	if len(got1) != 1 || got1[0] != "db" {
		t.Fatalf("got1 = %v, want [db]", got1)
	}

	// 3. 替换为 fn2，fn1 不再被调用
	b.SetOnServiceDependable(func(name string) {
		mu.Lock()
		got2 = append(got2, name)
		mu.Unlock()
	})
	b.notifyDependable("redis")
	if len(got1) != 1 || len(got2) != 1 || got2[0] != "redis" {
		t.Fatalf("got1=%v got2=%v, want got1=[db] got2=[redis]", got1, got2)
	}

	// 4. 重置为 nil 不 panic 且 fn2 不再被调用
	b.SetOnServiceDependable(nil)
	b.notifyDependable("redis")
	if len(got2) != 1 {
		t.Fatalf("got2 = %v after nil reset, want len 1", got2)
	}

	// 5. 并发 -race 安全：2 写 + 4 读并发执行 100 轮
	var calls atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				if (id+i)%2 == 0 {
					b.SetOnServiceDependable(func(string) { calls.Add(1) })
				} else {
					b.SetOnServiceDependable(nil)
				}
			}
		}(w)
	}
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				b.notifyDependable("svc")
			}
		}()
	}
	wg.Wait()
}

func TestBootstrap_DependableCallbackDrivesCoordinatorAfterUpdateGraph_G0501(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	g1 := NewDependencyGraph()
	g1.AddService("db", nil)

	startedCh := make(chan string, 4)
	coordinator := NewDependencyCoordinator(g1, func(string) bool { return true }, func(_ context.Context, name string) error {
		startedCh <- name
		return nil
	})
	coordinator.Enable()

	b := NewBootstrap(BootstrapConfig{})
	b.SetOnServiceDependable(func(name string) {
		coordinator.OnServiceDependable(ctx, name)
	})

	// 初始图无下游依赖：不触发任何启动
	b.notifyDependable("db")
	select {
	case got := <-startedCh:
		t.Fatalf("unexpected start before UpdateGraph: %q", got)
	case <-time.After(30 * time.Millisecond):
	}

	// 模拟热重载：新增 app -> db 依赖，注入新图后再次触发 db 可依赖通知
	g2 := NewDependencyGraph()
	g2.AddService("db", nil)
	g2.AddService("app", []string{"db"})
	coordinator.UpdateGraph(g2)

	b.notifyDependable("db")
	select {
	case got := <-startedCh:
		if got != "app" {
			t.Fatalf("started service = %q, want %q", got, "app")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for app to be started via Bootstrap -> DependencyCoordinator")
	}
}
