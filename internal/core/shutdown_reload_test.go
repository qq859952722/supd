package core

import (
	"context"
	"testing"
	"time"
)

// TestShutdownCoordinator_StopsRuntimeAddedService 验证 R-01-001 修复：
// 运行期新增且未在启动期 DepGraph 中的受管服务，优雅关机时仍能被兜底停止，不留孤儿进程。
func TestShutdownCoordinator_StopsRuntimeAddedService(t *testing.T) {
	pm := NewProcessManager()
	dg := NewDependencyGraph()
	sms := make(map[string]*StateMachine)
	stopCfgs := make(map[string]StopConfig)

	// 启动期没有任何服务
	sc := NewShutdownCoordinator(pm, dg, sms, stopCfgs, 10)

	// 运行期新建并启动一个服务，仅注册到 ProcessManager（模拟未及时同步 DepGraph）
	proc, err := StartProcess("runtime-svc", []string{"/bin/sleep", "30"}, nil, "", nil)
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}
	pm.Register("runtime-svc", proc)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sc.GracefulShutdown(ctx); err != nil {
		t.Fatalf("GracefulShutdown failed: %v", err)
	}

	if _, exists := pm.Get("runtime-svc"); exists {
		t.Fatal("runtime-added service was not unregistered during shutdown")
	}
	select {
	case <-proc.Done():
	case <-time.After(1 * time.Second):
		_ = proc.KillProcessGroup()
		t.Fatal("runtime-added service process is still alive after shutdown")
	}
}
