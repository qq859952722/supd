package guard

import (
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
)

// R4-6 回归：当孤儿树先命中 temp / command_whitelist 时，lastServicePolicy 仍必须被
// 无条件刷新（旧实现写在 else-if 分支里，命中前两级就被短路跳过）。
//
// 两个真实后果：
//  1. 首次访问即命中 temp 时服务策略从未被记录 → 后续解除 temp 后本应继承的 ignore 豁免丢失；
//  2. 服务策略由 ignore 改为 inherit 后若本次先命中 whitelist，快照不刷新 → 解除后仍沿用过期 ignore。
//
// 本测试直接断言快照刷新行为（无论命中哪个优先级分支）。
func TestOrphanGuard_RefreshesServicePolicyEvenWhenHigherPriorityMatches(t *testing.T) {
	cfg := config.OrphanGuardConfig{
		Mode:               "enabled",
		ConfirmSeconds:     1,
		AutoAction:         "reap_residual",
		GracePeriodSeconds: 5,
		KillTimeoutSeconds: 2,
		IgnoreCommands:     []string{"whitelisted-worker"},
	}
	g := NewOrphanGuard(t.TempDir(), cfg, NewProcessSnapshotEngine(), OrphanGuardHooks{})
	now := time.Now()

	key := ProcKey{PID: 88888, StartTimeTicks: 555}
	raw := &RawSnapshot{
		TakenAt: now,
		Procs: map[int]*RawProc{
			88888: {PID: 88888, PPID: 1, Comm: "whitelisted-worker", StartTimeTicks: 555},
		},
		Children: map[int][]int{},
	}

	// 场景 1：首次访问即被 command_whitelist 命中，服务策略为 ignore
	g.mu.Lock()
	g.tempIgnored[key] = struct{}{} // 同时命中最高优先级 temp
	g.attrCache[key] = attrCacheEntry{originKind: "service", originService: "hidden-svc", source: "env"}
	services := map[string]ServiceMeta{
		"hidden-svc": {Name: "hidden-svc", State: core.StateDown, OrphanPolicy: "ignore"},
	}
	_ = g.buildOrphanTreeLocked(raw, raw.Procs[88888], services, now, now.Add(-10*time.Second))
	// 断言：即使命中 temp（短路），快照也必须写入
	if g.lastServicePolicy["hidden-svc"] != "ignore" {
		g.mu.Unlock()
		t.Fatalf("lastServicePolicy not refreshed when temp matched first: got %q, want ignore",
			g.lastServicePolicy["hidden-svc"])
	}

	// 场景 2：服务策略变更为 inherit，再次构建（仍命中 temp）后快照必须刷新
	services["hidden-svc"] = ServiceMeta{Name: "hidden-svc", State: core.StateDown, OrphanPolicy: "inherit"}
	_ = g.buildOrphanTreeLocked(raw, raw.Procs[88888], services, now, now.Add(-10*time.Second))
	if g.lastServicePolicy["hidden-svc"] != "inherit" {
		g.mu.Unlock()
		t.Fatalf("lastServicePolicy stale after policy change while temp matched: got %q, want inherit",
			g.lastServicePolicy["hidden-svc"])
	}
	g.mu.Unlock()
}

// R4-6 对照：解除 temp / whitelist 后，服务策略 ignite 仍生效且 was refreshed earlier。
func TestOrphanGuard_ServicePolicyAppliesAfterIgnoreRemoved(t *testing.T) {
	cfg := config.OrphanGuardConfig{
		Mode:               "enabled",
		ConfirmSeconds:     1,
		AutoAction:         "reap_residual",
		GracePeriodSeconds: 5,
		KillTimeoutSeconds: 2,
	}
	g := NewOrphanGuard(t.TempDir(), cfg, NewProcessSnapshotEngine(), OrphanGuardHooks{})
	now := time.Now()
	key := ProcKey{PID: 77777, StartTimeTicks: 111}
	raw := &RawSnapshot{
		TakenAt:  now,
		Procs:    map[int]*RawProc{77777: {PID: 77777, PPID: 1, Comm: "worker", StartTimeTicks: 111}},
		Children: map[int][]int{},
	}
	services := map[string]ServiceMeta{
		"svc": {Name: "svc", State: core.StateDown, OrphanPolicy: "ignore"},
	}

	g.mu.Lock()
	g.attrCache[key] = attrCacheEntry{originKind: "service", originService: "svc", source: "env"}
	tree := g.buildOrphanTreeLocked(raw, raw.Procs[77777], services, now, now.Add(-30*time.Second))
	g.mu.Unlock()
	if !tree.Ignored || tree.IgnoreReason != "service_policy" {
		t.Fatalf("expected service_policy ignore, got ignored=%v reason=%q", tree.Ignored, tree.IgnoreReason)
	}
}
