package guard

import (
	"context"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
)

// TestExecuteBatchKillCtx_ConcurrentKillingCountsAsSkipped 验证当同一孤儿树根已在
// killingPIDs 互斥表中时，重复批次应计入 Skipped 而非虚假 Killed/双计内存（H-07-01）。
func TestExecuteBatchKillCtx_ConcurrentKillingCountsAsSkipped(t *testing.T) {
	g := &OrphanGuard{
		supdPID:     1,
		killingPIDs: map[int]bool{99999: true},
	}
	tree := OrphanProcessTree{
		PID:      99999,
		Command:  "sleep",
		MemoryMB: 42.5,
	}
	res := g.executeBatchKillCtx(context.Background(), []OrphanProcessTree{tree}, true, time.Second, "manual_kill", "test")
	if res.Requested != 1 || res.Skipped != 1 || res.Killed != 0 {
		t.Fatalf("expected Requested=1 Skipped=1 Killed=0, got %+v", res)
	}
	if res.ReleasedMemMB != 0 {
		t.Fatalf("expected ReleasedMemMB=0, got %v", res.ReleasedMemMB)
	}
	if len(res.Errors) != 0 {
		t.Fatalf("expected no errors for concurrent skip, got %v", res.Errors)
	}
	if len(g.auditLog) != 0 {
		t.Fatalf("expected no duplicate audit log for concurrent skip, got %d entries", len(g.auditLog))
	}
}

func startTermIgnoringChild(t *testing.T, extraEnv ...string) (<-chan struct{}, OrphanProcessTree) {
	t.Helper()
	cmd := exec.Command("sh", "-c", "trap '' TERM; sleep 30")
	// 独立进程组，确保 t.Cleanup 强杀整组（含孙进程 sleep 30），杜绝跨用例孤儿污染
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = append(os.Environ(), extraEnv...)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start term-ignoring child failed: %v", err)
	}
	// 唯一回收协程：测试体与 t.Cleanup 均可安全监听 <-exited，零双重 cmd.Wait() 竞态
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		<-exited
	})
	// 等待 trap '' TERM 生效
	time.Sleep(100 * time.Millisecond)

	eng := NewProcessSnapshotEngine()
	rp, err := parseProcStat(cmd.Process.Pid, eng.pageSize)
	if err != nil {
		t.Fatalf("parseProcStat(%d) failed: %v", cmd.Process.Pid, err)
	}
	tree := OrphanProcessTree{
		PID:            cmd.Process.Pid,
		StartTimeTicks: rp.StartTimeTicks,
		Comm:           rp.Comm,
		Command:        "sh -c trap '' TERM; sleep 30",
		OriginService:  "stopped-svc-a1401",
		RiskCategory:   RiskResidualStopped,
		AgeSeconds:     120,
		MemoryMB:       1.0,
	}
	return exited, tree
}

// TestOrphanGuard_EnforcePolicies_RespectsCtxCancel_A1401 验证 A-14-01：
// 后台 enforcePolicies 正在优雅等待忽略 SIGTERM 的孤儿时，若关机取消 ctx：
//   1. 必须在 < 1.5s 内中断返回（绝不阻塞满 30s KillTimeoutSeconds）；
//   2. 不写入虚假失败审计日志、不触发 OnEvent/OnNotify；
//   3. 立即释放 killingPIDs，后续 ShutdownSweep（新 ctx）可正常接手强杀该孤儿。
func TestOrphanGuard_EnforcePolicies_RespectsCtxCancel_A1401(t *testing.T) {
	_, tree := startTermIgnoringChild(t)

	var eventCalls, notifyCalls atomic.Int32
	notifyTrue := true
	cfg := config.OrphanGuardConfig{
		Mode:               "enabled",
		AutoAction:         "reap_residual",
		GracePeriodSeconds: 1,
		KillTimeoutSeconds: 30,
		NotifyOnAction:     &notifyTrue,
	}
	eng := NewProcessSnapshotEngine()
	g := NewOrphanGuard(t.TempDir(), cfg, eng, OrphanGuardHooks{
		OnEvent:  func(payload map[string]any) { eventCalls.Add(1) },
		OnNotify: func(level, msg string) { notifyCalls.Add(1) },
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.enforcePolicies(ctx, cfg, []OrphanProcessTree{tree})
	}()

	// 等待 enforcePolicies 进入 killSingleOrphanTreeCtx 的 30s 优雅等待
	deadline := time.Now().Add(2 * time.Second)
	for {
		g.mu.Lock()
		inKilling := g.killingPIDs[tree.PID]
		g.mu.Unlock()
		if inKilling {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("timeout waiting for enforcePolicies to enter killSingleOrphanTreeCtx")
		}
		time.Sleep(15 * time.Millisecond)
	}

	cancelStart := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(1500 * time.Millisecond):
		t.Fatalf("A-14-01 regression: enforcePolicies ignored ctx cancel and blocked >1.5s")
	}
	if elapsed := time.Since(cancelStart); elapsed >= 1500*time.Millisecond {
		t.Fatalf("enforcePolicies took %v after cancel, want < 1.5s", elapsed)
	}

	g.mu.Lock()
	stillKilling := g.killingPIDs[tree.PID]
	auditLen := len(g.auditLog)
	g.mu.Unlock()
	if stillKilling {
		t.Fatalf("killingPIDs[%d] was not released after ctx cancel", tree.PID)
	}
	if auditLen != 0 {
		t.Fatalf("expected 0 audit entries on ctx cancel, got %d", auditLen)
	}
	if eventCalls.Load() != 0 || notifyCalls.Load() != 0 {
		t.Fatalf("expected 0 events/notifications on ctx cancel, got events=%d notifies=%d", eventCalls.Load(), notifyCalls.Load())
	}

	// 模拟紧接着的 ShutdownSweep：新 ctx 强杀必须成功且不被占锁阻塞
	if err := g.killSingleOrphanTreeCtx(context.Background(), tree, true, time.Second); err != nil {
		t.Fatalf("ShutdownSweep takeover killSingleOrphanTreeCtx failed: %v", err)
	}
}

// TestOrphanGuard_StopCancelsInFlightBurstEnforce_A1401 验证 A-14-01：
// 即使外部 Start(context.Background()) 未取消 ctx，调用 g.Stop() 也能在 < 1.5s 内取消在途 runBurstScan/enforcePolicies。
func TestOrphanGuard_StopCancelsInFlightBurstEnforce_A1401(t *testing.T) {
	_, tree := startTermIgnoringChild(t, "SUPD_ORIGIN=service:stopped-svc-a1401")

	cfg := config.OrphanGuardConfig{
		Mode:               "enabled",
		ConfirmSeconds:     1,
		AutoAction:         "reap_residual",
		GracePeriodSeconds: 0,
		KillTimeoutSeconds: 30,
	}
	eng := NewProcessSnapshotEngine()
	g := NewOrphanGuard(t.TempDir(), cfg, eng, OrphanGuardHooks{
		GetServices: func() map[string]ServiceMeta { return map[string]ServiceMeta{} },
	})
	// 预置 suspected 超出 ConfirmSeconds，让单次 runBurstScan 直接进入确认与 enforcePolicies
	pk := ProcKey{PID: tree.PID, StartTimeTicks: tree.StartTimeTicks}
	g.mu.Lock()
	g.suspected[pk] = time.Now().Add(-10 * time.Second)
	g.mu.Unlock()

	g.Start(context.Background())
	go g.runBurstScan(context.Background())

	deadline := time.Now().Add(3 * time.Second)
	for {
		g.mu.Lock()
		inKilling := g.killingPIDs[tree.PID]
		g.mu.Unlock()
		if inKilling {
			break
		}
		if time.Now().After(deadline) {
			g.Stop()
			t.Fatal("timeout waiting for runBurstScan to enter killSingleOrphanTreeCtx")
		}
		time.Sleep(15 * time.Millisecond)
	}

	stopDone := make(chan struct{})
	go func() {
		defer close(stopDone)
		g.Stop()
	}()
	select {
	case <-stopDone:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("A-14-01 regression: OrphanGuard.Stop() did not cancel in-flight burst enforcePolicies within 1.5s")
	}
}

// TestOrphanGuard_EnforcePolicies_SkipsAlreadyKillingWithoutAudit_A1401 验证并发路径已占 killingPIDs 时，
// enforcePolicies 静默跳过不写虚假失败审计、不发事件/通知。
func TestOrphanGuard_EnforcePolicies_SkipsAlreadyKillingWithoutAudit_A1401(t *testing.T) {
	var eventCalls, notifyCalls atomic.Int32
	notifyTrue := true
	cfg := config.OrphanGuardConfig{
		Mode:               "enabled",
		AutoAction:         "reap_residual",
		GracePeriodSeconds: 1,
		KillTimeoutSeconds: 5,
		NotifyOnAction:     &notifyTrue,
	}
	g := NewOrphanGuard(t.TempDir(), cfg, NewProcessSnapshotEngine(), OrphanGuardHooks{
		OnEvent:  func(payload map[string]any) { eventCalls.Add(1) },
		OnNotify: func(level, msg string) { notifyCalls.Add(1) },
	})
	g.mu.Lock()
	g.killingPIDs = map[int]bool{99998: true}
	g.mu.Unlock()

	tree := OrphanProcessTree{
		PID:           99998,
		Command:       "sleep 10",
		OriginService: "stopped-svc",
		RiskCategory:  RiskResidualStopped,
		AgeSeconds:    60,
	}
	g.enforcePolicies(context.Background(), cfg, []OrphanProcessTree{tree})

	g.mu.Lock()
	auditLen := len(g.auditLog)
	g.mu.Unlock()
	if auditLen != 0 || eventCalls.Load() != 0 || notifyCalls.Load() != 0 {
		t.Fatalf("expected silent skip for errOrphanAlreadyKilling, got audit=%d events=%d notifies=%d",
			auditLen, eventCalls.Load(), notifyCalls.Load())
	}
}

// TestOrphanGuard_KillByRequestContext_RespectsCancel_A14EX01 验证 A-14-EX-01：
// 已取消或中途取消的 HTTP/调用方 ctx 能及时中断 KillByRequestContext，不阻塞满 KillTimeoutSeconds 且不写虚假失败审计。
func TestOrphanGuard_KillByRequestContext_RespectsCancel_A14EX01(t *testing.T) {
	_, tree := startTermIgnoringChild(t)

	cfg := config.OrphanGuardConfig{
		Mode:               "enabled",
		KillTimeoutSeconds: 30,
	}
	g := NewOrphanGuard(t.TempDir(), cfg, NewProcessSnapshotEngine(), OrphanGuardHooks{})
	pk := ProcKey{PID: tree.PID, StartTimeTicks: tree.StartTimeTicks}
	g.mu.Lock()
	g.confirmed[pk] = &trackedOrphanState{tree: tree}
	g.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan KillResult, 1)
	go func() {
		done <- g.KillByRequestContext(ctx, []ProcKey{pk}, "", false)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for {
		g.mu.Lock()
		inKilling := g.killingPIDs[tree.PID]
		g.mu.Unlock()
		if inKilling {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("timeout waiting for KillByRequestContext to enter killSingleOrphanTreeCtx")
		}
		time.Sleep(15 * time.Millisecond)
	}

	cancel()
	select {
	case res := <-done:
		if res.Killed != 0 {
			t.Fatalf("expected Killed=0 after cancel, got %+v", res)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("KillByRequestContext ignored ctx cancel and blocked >1.5s")
	}

	g.mu.Lock()
	auditLen := len(g.auditLog)
	stillKilling := g.killingPIDs[tree.PID]
	g.mu.Unlock()
	if auditLen != 0 || stillKilling {
		t.Fatalf("expected 0 audit entries and released killingPIDs, got audit=%d killing=%v", auditLen, stillKilling)
	}
}

// TestOrphanGuard_ShutdownSweep_TightDeadlineStillEscalatesToSIGKILL_A1401 验证 ShutdownSweep 紧迫预算（rem < 2s）：
//   1. 多棵忽略 SIGTERM 孤儿树（3 棵）在 900ms 预算内并发共享优雅等待并统一升级 SIGKILL 全部退出；
//   2. 剩余预算 <= killMargin（300ms）时直接进入 force=true 强制 SIGKILL，2 棵孤儿全部退出。
func TestOrphanGuard_ShutdownSweep_TightDeadlineStillEscalatesToSIGKILL_A1401(t *testing.T) {
	cases := []struct {
		name     string
		count    int
		deadline time.Duration
	}{
		{name: "multi_orphans_900ms_concurrent_grace_then_sigkill", count: 3, deadline: 900 * time.Millisecond},
		{name: "rem_under_killMargin_300ms_immediate_force_sigkill", count: 2, deadline: 300 * time.Millisecond},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exitedChs := make([]<-chan struct{}, 0, tc.count)
			pids := make([]int, 0, tc.count)
			for i := 0; i < tc.count; i++ {
				exited, tree := startTermIgnoringChild(t, "SUPD_ORIGIN=service:stopped-svc-sweep")
				exitedChs = append(exitedChs, exited)
				pids = append(pids, tree.PID)
			}

			cfg := config.OrphanGuardConfig{
				Mode:               "enabled",
				AutoAction:         "reap_residual",
				KillTimeoutSeconds: 5,
			}
			eng := NewProcessSnapshotEngine()
			g := NewOrphanGuard(t.TempDir(), cfg, eng, OrphanGuardHooks{
				GetServices: func() map[string]ServiceMeta { return map[string]ServiceMeta{} },
			})

			ctx, cancel := context.WithTimeout(context.Background(), tc.deadline)
			defer cancel()

			res := g.ShutdownSweep(ctx)
			if res.Killed < tc.count {
				t.Fatalf("ShutdownSweep(%v) for %d orphans: Killed=%d, want >=%d (res=%+v)", tc.deadline, tc.count, res.Killed, tc.count, res)
			}
			for i, exited := range exitedChs {
				select {
				case <-exited:
				case <-time.After(1 * time.Second):
					t.Fatalf("term-ignoring child #%d (PID %d) is still alive after ShutdownSweep", i, pids[i])
				}
			}
		})
	}
}
