package guard

import (
	"os"
	"os/exec"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
)

func TestMatchesIgnoreCommand_StrictExact(t *testing.T) {
	if matchesIgnoreCommand("sleep", "/bin/sleep 300", []string{"*"}) {
		t.Fatal("wildcard '*' must not match any command (A-14-2)")
	}
	if matchesIgnoreCommand("sleep", "/bin/sleep 300", []string{"slee?"}) {
		t.Fatal("wildcard '?' must not match")
	}
	if matchesIgnoreCommand("sleep", "/bin/sleep 300", []string{"/bin/sleep"}) {
		t.Fatal("path separator in ignore_commands must not match")
	}
	if !matchesIgnoreCommand("sleep", "/bin/sleep 300", []string{"sleep"}) {
		t.Fatal("exact command basename must match")
	}
	if matchesIgnoreCommand("other", "/usr/bin/other", []string{"sleep"}) {
		t.Fatal("unrelated command must not match")
	}
	// A-14-2 回归：argv[0] 伪造为白名单进程名时不可绕过（仅信 /proc/<pid>/stat comm）
	if matchesIgnoreCommand("evil-worker", "dbus-daemon --fake", []string{"dbus-daemon"}) {
		t.Fatal("spoofed argv[0] must not bypass orphan guard")
	}
}

func TestOrphanPolicyIgnore_CoversResidualStopped(t *testing.T) {
	snap := NewProcessSnapshotEngine()
	cfg := config.OrphanGuardConfig{
		Mode:               "enabled",
		ConfirmSeconds:     1,
		AutoAction:         "reap_residual",
		GracePeriodSeconds: 5,
		KillTimeoutSeconds: 2,
	}
	g := NewOrphanGuard(t.TempDir(), cfg, snap, OrphanGuardHooks{})
	now := time.Now()
	raw := &RawSnapshot{
		TakenAt: now,
		Procs: map[int]*RawProc{
			99999: {PID: 99999, PPID: 1, Comm: "worker", StartTimeTicks: 12345},
		},
		Children: map[int][]int{},
	}
	services := map[string]ServiceMeta{
		"ignored-svc": {Name: "ignored-svc", State: core.StateDown, OrphanPolicy: "ignore"},
		"normal-svc":  {Name: "normal-svc", State: core.StateDown, OrphanPolicy: "inherit"},
	}

	g.mu.Lock()
	g.attrCache[ProcKey{PID: 99999, StartTimeTicks: 12345}] = attrCacheEntry{
		originKind:    "service",
		originService: "ignored-svc",
		source:        "env",
	}
	treeIgnored := g.buildOrphanTreeLocked(raw, raw.Procs[99999], services, now, now.Add(-10*time.Second))
	g.attrCache[ProcKey{PID: 99999, StartTimeTicks: 12345}] = attrCacheEntry{
		originKind:    "service",
		originService: "normal-svc",
		source:        "env",
	}
	treeNormal := g.buildOrphanTreeLocked(raw, raw.Procs[99999], services, now, now.Add(-10*time.Second))
	g.mu.Unlock()

	if !treeIgnored.Ignored || treeIgnored.IgnoreReason != "service_policy" {
		t.Fatalf("expected residual_stopped tree from orphan_policy=ignore service to be ignored, got ignored=%v reason=%q",
			treeIgnored.Ignored, treeIgnored.IgnoreReason)
	}
	if treeIgnored.AutoReapInSeconds != nil {
		t.Fatalf("ignored tree must not schedule auto reap, got %v", *treeIgnored.AutoReapInSeconds)
	}
	if treeNormal.Ignored {
		t.Fatal("normal service residual_stopped tree should not be ignored")
	}

	// A-14-3 回归：服务被删除后，仍应通过 lastServicePolicy 快照保留 ignore 豁免
	g.mu.Lock()
	g.attrCache[ProcKey{PID: 99999, StartTimeTicks: 12345}] = attrCacheEntry{
		originKind:    "service",
		originService: "ignored-svc",
		source:        "env",
	}
	treeAfterDelete := g.buildOrphanTreeLocked(raw, raw.Procs[99999], map[string]ServiceMeta{}, now, now.Add(-10*time.Second))
	g.mu.Unlock()
	if !treeAfterDelete.Ignored || treeAfterDelete.IgnoreReason != "service_policy" {
		t.Fatalf("expected deleted ignored-svc orphan to stay ignored, got ignored=%v reason=%q",
			treeAfterDelete.Ignored, treeAfterDelete.IgnoreReason)
	}
}

func TestCalcCPUPercent_PreservesValueWithinShortDelta(t *testing.T) {
	e := NewProcessSnapshotEngine()
	e.clkTck = 100
	key := ProcKey{PID: 42, StartTimeTicks: 100}
	t0 := time.Now()
	if pct := e.calcCPUPercent(key, 100, t0); pct != 0 {
		t.Fatalf("first sample expected 0, got %v", pct)
	}
	t1 := t0.Add(1 * time.Second)
	pct1 := e.calcCPUPercent(key, 150, t1)
	if pct1 < 49 || pct1 > 51 {
		t.Fatalf("expected ~50%% CPU, got %v", pct1)
	}
	// Cached snapshot reuse (dt == 0 <= 0.05) must preserve pct1 instead of resetting to 0 (G-06-1)
	pctCached := e.calcCPUPercent(key, 150, t1)
	if pctCached != pct1 {
		t.Fatalf("expected cached CPU %v, got %v", pct1, pctCached)
	}
}

func TestOrphanGuard_TempIgnoreAndUnignore(t *testing.T) {
	snap := NewProcessSnapshotEngine()
	cfg := config.OrphanGuardConfig{
		Mode:               "enabled",
		ConfirmSeconds:     1,
		AutoAction:         "observe",
		GracePeriodSeconds: 30,
		KillTimeoutSeconds: 5,
	}
	g := NewOrphanGuard(t.TempDir(), cfg, snap, OrphanGuardHooks{})
	key := ProcKey{PID: 12345, StartTimeTicks: 999}
	g.mu.Lock()
	g.confirmed[key] = &trackedOrphanState{
		firstSeen: time.Now(),
		tree:      OrphanProcessTree{PID: 12345, StartTimeTicks: 999},
	}
	g.mu.Unlock()
	if err := g.IgnoreOrphan(12345, 999, "", true); err != nil {
		t.Fatalf("temp ignore failed: %v", err)
	}
	g.mu.Lock()
	_, ok := g.tempIgnored[ProcKey{PID: 12345, StartTimeTicks: 999}]
	g.mu.Unlock()
	if !ok {
		t.Fatal("expected PID 12345 to be in tempIgnored")
	}
	if err := g.UnignoreOrphan(12345, 999, ""); err != nil {
		t.Fatalf("unignore failed: %v", err)
	}
	g.mu.Lock()
	_, ok = g.tempIgnored[ProcKey{PID: 12345, StartTimeTicks: 999}]
	g.mu.Unlock()
	if ok {
		t.Fatal("expected PID 12345 to be removed from tempIgnored")
	}
}

// TestOrphanGuard_NoPID1SkipsSubreaper 验证 WP1-01：
// 在干净子进程中以 NoPID1=true 构造 OrphanGuard 时，内核 PR_GET_CHILD_SUBREAPER 必须保持为 0，
// 且软件标志 SubreaperEnabled=false，同时孤儿治理本身仍保持 active=true。
func TestOrphanGuard_NoPID1SkipsSubreaper(t *testing.T) {
	if os.Getenv("SUPD_TEST_NO_PID1_HELPER") == "1" {
		var before int32
		if err := unix.Prctl(unix.PR_GET_CHILD_SUBREAPER, uintptr(unsafe.Pointer(&before)), 0, 0, 0); err != nil {
			t.Fatalf("PR_GET_CHILD_SUBREAPER before failed: %v", err)
		}
		if before != 0 {
			t.Fatalf("expected fresh helper subreaper=0, got %d", before)
		}
		g := NewOrphanGuard(t.TempDir(), config.OrphanGuardConfig{Mode: "enabled"}, NewProcessSnapshotEngine(), OrphanGuardHooks{
			NoPID1: true,
		})
		var after int32
		if err := unix.Prctl(unix.PR_GET_CHILD_SUBREAPER, uintptr(unsafe.Pointer(&after)), 0, 0, 0); err != nil {
			t.Fatalf("PR_GET_CHILD_SUBREAPER after failed: %v", err)
		}
		if after != 0 {
			t.Fatalf("expected kernel subreaper=0 with NoPID1=true, got %d", after)
		}
		if g.env.SubreaperEnabled {
			t.Fatal("expected env.SubreaperEnabled=false with NoPID1=true")
		}
		if !g.IsActive() {
			t.Fatal("expected orphan guard to remain active with NoPID1=true")
		}
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestOrphanGuard_NoPID1SkipsSubreaper$")
	cmd.Env = append(os.Environ(), "SUPD_TEST_NO_PID1_HELPER=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper subprocess failed: %v\noutput:\n%s", err, string(out))
	}
}
