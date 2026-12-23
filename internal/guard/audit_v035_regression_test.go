package guard

import (
	"context"
	"os"
	"os/exec"
	"syscall"
	"testing"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
)

// H-07-1 回归测试：CleanupForSystem 必须跳过已豁免（Ignored=true）的孤儿进程树，
// 仅清扫同一虚拟系统下未豁免的孤儿进程。
func TestCleanupForSystem_SkipsIgnoredOrphans(t *testing.T) {
	// 启动两个直接由当前测试进程（作为 supdPID）拉起的子进程，不加入 managedSet
	ignoredCmd := exec.Command("/bin/sleep", "30")
	ignoredCmd.Env = append(os.Environ(), "SUPD_ORIGIN=service:svc-ignored")
	if err := ignoredCmd.Start(); err != nil {
		t.Fatalf("start ignored child: %v", err)
	}
	t.Cleanup(func() {
		_ = ignoredCmd.Process.Kill()
		_, _ = ignoredCmd.Process.Wait()
	})

	targetCmd := exec.Command("/bin/sleep", "30")
	targetCmd.Env = append(os.Environ(), "SUPD_ORIGIN=service:svc-target")
	if err := targetCmd.Start(); err != nil {
		t.Fatalf("start target child: %v", err)
	}
	t.Cleanup(func() {
		_ = targetCmd.Process.Kill()
		_, _ = targetCmd.Process.Wait()
	})

	g := NewOrphanGuard(t.TempDir(), config.OrphanGuardConfig{
		Mode:               "enabled",
		KillTimeoutSeconds: 2,
	}, NewProcessSnapshotEngine(), OrphanGuardHooks{
		NoPID1: true,
		GetServices: func() map[string]ServiceMeta {
			return map[string]ServiceMeta{
				"svc-ignored": {
					Name:         "svc-ignored",
					State:        core.StateDown,
					SystemName:   "sys-a",
					OrphanPolicy: "ignore",
				},
				"svc-target": {
					Name:         "svc-target",
					State:        core.StateDown,
					SystemName:   "sys-a",
					OrphanPolicy: "",
				},
			}
		},
	})

	res := g.CleanupForSystem(context.Background(), "sys-a")
	if res.Killed != 1 {
		t.Fatalf("expected CleanupForSystem to kill exactly 1 non-ignored orphan, got killed=%d errors=%v", res.Killed, res.Errors)
	}

	// 已豁免进程必须仍然存活
	if err := syscall.Kill(ignoredCmd.Process.Pid, 0); err != nil {
		t.Fatalf("ignored orphan pid %d should still be alive, got kill(0) err: %v", ignoredCmd.Process.Pid, err)
	}
	// 未豁免进程应已被终止
	_ = targetCmd.Wait()
	if err := syscall.Kill(targetCmd.Process.Pid, 0); err == nil {
		t.Fatalf("non-ignored orphan pid %d should have been killed", targetCmd.Process.Pid)
	}
}
