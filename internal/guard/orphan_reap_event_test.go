package guard

import (
	"context"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
)

// C-03 / A-14-04 回归测试：孤儿自动清理与资源熔断时必须同步通过 OnEvent 发布 system_resource_warning 事件。
func TestOrphanGuard_EnforcePolicies_EmitsSystemResourceWarningEvent_C03(t *testing.T) {
	runCase := func(t *testing.T, name string, cfg config.OrphanGuardConfig, tree OrphanProcessTree, wantAction string) {
		t.Helper()

		cmd := exec.Command("sleep", "30")
		if err := cmd.Start(); err != nil {
			t.Fatalf("start dummy process: %v", err)
		}
		defer func() {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}()

		var mu sync.Mutex
		var events []map[string]any
		var notifies []string

		g := NewOrphanGuard(t.TempDir(), cfg, NewProcessSnapshotEngine(), OrphanGuardHooks{
			OnEvent: func(payload map[string]any) {
				mu.Lock()
				events = append(events, payload)
				mu.Unlock()
			},
			OnNotify: func(level, content string) {
				mu.Lock()
				notifies = append(notifies, level+":"+content)
				mu.Unlock()
			},
		})

		tree.PID = cmd.Process.Pid
		if tree.Comm == "" {
			tree.Comm = "sleep"
		}
		g.enforcePolicies(context.Background(), cfg, []OrphanProcessTree{tree})

		mu.Lock()
		defer mu.Unlock()
		if len(events) != 1 {
			t.Fatalf("%s: expected 1 OnEvent call, got %d", name, len(events))
		}
		ev := events[0]
		if ev["category"] != "orphan_guard" {
			t.Errorf("%s: expected category=orphan_guard, got %v", name, ev["category"])
		}
		if ev["action"] != wantAction {
			t.Errorf("%s: expected action=%q, got %v", name, wantAction, ev["action"])
		}
		if ev["pid"] != cmd.Process.Pid {
			t.Errorf("%s: expected pid=%d, got %v", name, cmd.Process.Pid, ev["pid"])
		}
		if len(notifies) != 1 {
			t.Errorf("%s: expected 1 OnNotify call, got %d", name, len(notifies))
		}
	}

	t.Run("reap_residual", func(t *testing.T) {
		cfg := config.OrphanGuardConfig{
			Mode:               "enabled",
			AutoAction:         "reap_residual",
			GracePeriodSeconds: 5,
			KillTimeoutSeconds: 2,
		}
		tree := OrphanProcessTree{
			OriginService: "demo-svc",
			RiskCategory:  RiskResidualStopped,
			AgeSeconds:    10,
			MemoryMB:      12.5,
		}
		runCase(t, "reap_residual", cfg, tree, "auto_reap")
	})

	t.Run("resource_fuse", func(t *testing.T) {
		cfg := config.OrphanGuardConfig{
			Mode:               "enabled",
			AutoAction:         "alert_only",
			MaxOrphanCount:     1,
			KillTimeoutSeconds: 2,
		}
		cmd := exec.Command("sleep", "30")
		if err := cmd.Start(); err != nil {
			t.Fatalf("start dummy process: %v", err)
		}
		defer func() {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}()

		var mu sync.Mutex
		var events []map[string]any
		g := NewOrphanGuard(t.TempDir(), cfg, NewProcessSnapshotEngine(), OrphanGuardHooks{
			OnEvent: func(payload map[string]any) {
				mu.Lock()
				events = append(events, payload)
				mu.Unlock()
			},
		})
		trees := []OrphanProcessTree{
			{PID: cmd.Process.Pid, Comm: "sleep", OriginService: "leaky-svc", RiskCategory: RiskResidualStopped, AgeSeconds: 100, MemoryMB: 25.0},
			{PID: 999999, Comm: "keep", OriginService: "other-svc", RiskCategory: RiskEscapedRunning, AgeSeconds: 1, MemoryMB: 1.0},
		}
		g.enforcePolicies(context.Background(), cfg, trees)
		mu.Lock()
		defer mu.Unlock()
		if len(events) != 1 || events[0]["action"] != "resource_fuse" || events[0]["category"] != "orphan_guard" {
			t.Fatalf("expected 1 resource_fuse orphan_guard event, got %+v", events)
		}
	})
}

// C-05 / A-14-05 回归测试：孤儿存活时长优先按内核真实启动时间计算，supd 重启后（firstSeen=now）不归零。
func TestComputeOrphanAgeSeconds_UsesKernelStartTime_C05(t *testing.T) {
	now := time.Now()
	// 模拟 supd 重启：firstSeen 为刚刚（now），但内核进程实际在 2 小时前启动
	startedAtMs := now.Add(-2 * time.Hour).UnixMilli()
	got := computeOrphanAgeSeconds(now, now, startedAtMs)
	if got < 7195 || got > 7205 {
		t.Fatalf("expected ~7200s from kernel start time, got %d", got)
	}

	// startedAtMs == 0 时回退至 firstSeen
	gotFallback := computeOrphanAgeSeconds(now, now.Add(-45*time.Second), 0)
	if gotFallback < 44 || gotFallback > 46 {
		t.Fatalf("expected ~45s fallback to firstSeen, got %d", gotFallback)
	}

	// 未来时间（时钟回拨）钳制为 0
	if gotClamp := computeOrphanAgeSeconds(now, now, now.Add(10*time.Second).UnixMilli()); gotClamp != 0 {
		t.Fatalf("expected 0 on future start time, got %d", gotClamp)
	}
}

// C-06 / A-14-02 回归测试：扩展进程的 Mount Namespace inode 登记后，四维血缘第 1 维可准确溯源至该扩展。
func TestOrphanGuard_RegisterMountNSOwner_ExtensionAttribution_C06(t *testing.T) {
	g := NewOrphanGuard(t.TempDir(), config.OrphanGuardConfig{Mode: "enabled"}, NewProcessSnapshotEngine(), OrphanGuardHooks{})
	myInode := ReadMountNSInode(os.Getpid())
	if myInode == 0 {
		t.Skip("cannot read /proc/self/ns/mnt in this environment")
	}
	// 模拟扩展处于独立 Mount Namespace（与 supd 自身不同）
	g.supdMountNS = myInode - 1
	g.RegisterMountNSOwner(myInode, MountNSOwner{
		Kind:        "extension",
		ServiceName: "demo-svc",
		ExtName:     "backup-ext",
		SystemName:  "debian12",
	})

	attr := g.attributeOrphanLocked(&RawProc{PID: os.Getpid()}, nil)
	if attr.source != "mount_ns" || attr.originKind != "extension" || attr.originService != "demo-svc" || attr.originExt != "backup-ext" || attr.virtualSystem != "debian12" {
		t.Fatalf("unexpected mount_ns extension attribution: %+v", attr)
	}
}
