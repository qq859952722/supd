package guard

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
)

func TestOrphanGuard_ScanInternal_InactiveAndCanceled(t *testing.T) {
	g := NewOrphanGuard(t.TempDir(), config.OrphanGuardConfig{
		Mode:           "enabled",
		ConfirmSeconds: 1,
	}, NewProcessSnapshotEngine(), OrphanGuardHooks{
		GetServices: func() map[string]ServiceMeta { return map[string]ServiceMeta{} },
	})
	// 未激活时应直接返回 nil
	g.mu.Lock()
	g.active = false
	g.mu.Unlock()
	if got := g.scanInternal(context.Background(), false, false); got != nil {
		t.Fatalf("expected nil when inactive, got %v", got)
	}
	// ctx 已取消时应直接返回 nil
	g.mu.Lock()
	g.active = true
	g.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := g.scanInternal(ctx, false, false); got != nil {
		t.Fatalf("expected nil when ctx canceled, got %v", got)
	}
}

func TestOrphanGuard_ScanInternal_NoCrashOnReadOnlyScan(t *testing.T) {
	g := NewOrphanGuard(t.TempDir(), config.OrphanGuardConfig{
		Mode:           "enabled",
		ConfirmSeconds: 1,
		AutoAction:     "observe",
	}, NewProcessSnapshotEngine(), OrphanGuardHooks{
		GetServices: func() map[string]ServiceMeta {
			return map[string]ServiceMeta{
				"svc-a": {Name: "svc-a", State: "up", PID: os.Getpid()},
			}
		},
	})
	g.mu.Lock()
	g.active = true
	g.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// 确认 ScanOnly / scanInternal(enforce=false) 可完整执行且返回非 nil 切片，无 panic/竞态
	trees := g.scanInternal(ctx, true, false)
	if trees == nil {
		t.Fatal("expected non-nil slice from active scanInternal")
	}
}

func TestOrphanGuard_IgnoreAndUnignoreMatchesCommAndClearsAutoReap(t *testing.T) {
	g := NewOrphanGuard(t.TempDir(), config.OrphanGuardConfig{
		Mode:           "enabled",
		ConfirmSeconds: 1,
		AutoAction:     "reap_residual",
	}, NewProcessSnapshotEngine(), OrphanGuardHooks{})

	key := ProcKey{PID: 5566, StartTimeTicks: 999}
	reapSec := int64(30)
	g.mu.Lock()
	g.confirmed[key] = &trackedOrphanState{
		firstSeen: time.Now().Add(-10 * time.Second),
		tree: OrphanProcessTree{
			PID:               5566,
			StartTimeTicks:    999,
			Comm:              "tmux",
			Command:           "/usr/bin/tmux new-session -d",
			RiskCategory:      "residual_stopped",
			AutoReapInSeconds: &reapSec,
		},
	}
	g.mu.Unlock()

	// 1. 永久白名单按 Comm("tmux") 匹配带参数进程，设置 command_whitelist 并清空 AutoReapInSeconds
	if err := g.IgnoreOrphan(0, 0, "tmux", false); err != nil {
		t.Fatalf("IgnoreOrphan failed: %v", err)
	}
	g.mu.Lock()
	st := g.confirmed[key]
	if !st.tree.Ignored || st.tree.IgnoreReason != ignoreReasonCommandWhitelist || st.tree.AutoReapInSeconds != nil {
		g.mu.Unlock()
		t.Fatalf("expected command_whitelist + nil AutoReapInSeconds, got ignored=%v reason=%q autoReap=%v",
			st.tree.Ignored, st.tree.IgnoreReason, st.tree.AutoReapInSeconds)
	}
	g.mu.Unlock()

	// 2. 临时忽略后再按 PID 取消临时忽略，必须重新评估永久白名单（仍保持 command_whitelist）
	if err := g.IgnoreOrphan(5566, 999, "", true); err != nil {
		t.Fatalf("temp IgnoreOrphan failed: %v", err)
	}
	if err := g.UnignoreOrphan(5566, 999, ""); err != nil {
		t.Fatalf("temp UnignoreOrphan failed: %v", err)
	}
	g.mu.Lock()
	if !st.tree.Ignored || st.tree.IgnoreReason != ignoreReasonCommandWhitelist {
		g.mu.Unlock()
		t.Fatalf("expected persistent command_whitelist to remain after temp unignore, got ignored=%v reason=%q",
			st.tree.Ignored, st.tree.IgnoreReason)
	}
	g.mu.Unlock()

	// 3. 按命令移除永久白名单，必须即时解除 command_whitelist 忽略状态
	if err := g.UnignoreOrphan(0, 0, "tmux"); err != nil {
		t.Fatalf("UnignoreOrphan command failed: %v", err)
	}
	g.mu.Lock()
	if st.tree.Ignored || st.tree.IgnoreReason != "" {
		g.mu.Unlock()
		t.Fatalf("expected unignored after removing tmux whitelist, got ignored=%v reason=%q",
			st.tree.Ignored, st.tree.IgnoreReason)
	}

	// 4. 对 orphan_policy=ignore 的服务孤儿执行临时忽略再取消，必须恢复 service_policy 而非丢失豁免
	st.tree.OriginService = "svc-ignored"
	st.tree.Ignored = true
	st.tree.IgnoreReason = "service_policy"
	g.lastServicePolicy["svc-ignored"] = "ignore"
	g.mu.Unlock()

	if err := g.IgnoreOrphan(5566, 999, "", true); err != nil {
		t.Fatalf("temp IgnoreOrphan on service_policy orphan failed: %v", err)
	}
	if err := g.UnignoreOrphan(5566, 999, ""); err != nil {
		t.Fatalf("temp UnignoreOrphan on service_policy orphan failed: %v", err)
	}
	g.mu.Lock()
	if !st.tree.Ignored || st.tree.IgnoreReason != "service_policy" {
		g.mu.Unlock()
		t.Fatalf("expected service_policy restored after temp unignore, got ignored=%v reason=%q",
			st.tree.Ignored, st.tree.IgnoreReason)
	}
	g.mu.Unlock()
}

// TestOrphanGuard_IgnoresDeadServiceMetaInActivePGIDs_B0102 验证 B-01-02 终审 sink：
// 处于 failed/down/pending 终态的 ServiceMeta 即使仍携带非零 PID/PGID，
// isServiceMetaActive 必须返回 false，不计入 activePGIDs 与 managedRoots，
// 同时兼容单测中未填 State（""）与活跃态。
func TestOrphanGuard_IgnoresDeadServiceMetaInActivePGIDs_B0102(t *testing.T) {
	inactiveCases := []ServiceMeta{
		{Name: "failed-svc", State: core.StateFailed, PID: 12345, PGID: 12345},
		{Name: "down-svc", State: core.StateDown, PID: 12345, PGID: 12345},
		{Name: "pending-svc", State: core.StatePending, PID: 12345, PGID: 12345},
		{Name: "zero-pid", State: core.StateUp, PID: 0, PGID: 12345},
	}
	for _, sm := range inactiveCases {
		if isServiceMetaActive(sm) {
			t.Fatalf("isServiceMetaActive(%+v) = true, want false", sm)
		}
	}

	activeCases := []ServiceMeta{
		{Name: "up-svc", State: core.StateUp, PID: 12345, PGID: 12345},
		{Name: "ready-svc", State: core.StateReady, PID: 12345, PGID: 12345},
		{Name: "starting-svc", State: core.StateStarting, PID: 12345, PGID: 12345},
		{Name: "stopping-svc", State: core.StateStopping, PID: 12345, PGID: 12345},
		{Name: "compat-empty-state", State: "", PID: 12345, PGID: 12345},
	}
	for _, sm := range activeCases {
		if !isServiceMetaActive(sm) {
			t.Fatalf("isServiceMetaActive(%+v) = false, want true", sm)
		}
	}

	// 端到端 sink 验证：将自身进程挂到 StateFailed 的 ServiceMeta 下，scanInternal 不得将其视为活跃受管进程（不写入 mountNSOwners）
	g := NewOrphanGuard(t.TempDir(), config.OrphanGuardConfig{
		Mode:           "enabled",
		ConfirmSeconds: 1,
		AutoAction:     "observe",
	}, NewProcessSnapshotEngine(), OrphanGuardHooks{
		GetServices: func() map[string]ServiceMeta {
			return map[string]ServiceMeta{
				"dead-iso": {
					Name:         "dead-iso",
					State:        core.StateFailed,
					PID:          os.Getpid(),
					PGID:         os.Getpid(),
					MountNSInode: 999888777,
				},
			}
		},
	})
	g.mu.Lock()
	g.active = true
	g.mu.Unlock()

	_ = g.scanInternal(context.Background(), true, false)

	g.mu.Lock()
	_, registered := g.mountNSOwners[999888777]
	g.mu.Unlock()
	if registered {
		t.Fatal("failed ServiceMeta must not register MountNSOwner or enter active managed set")
	}
}
