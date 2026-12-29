package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/supdorg/supd/internal/api"
	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
)

// TestBuildGuardServices_FiltersExitedAndInactiveProcesses_B0102 验证 B-01-02：
// 1. 活跃服务（StateUp + 存活进程）填充 PID/PGID；
// 2. 终态服务（StateFailed/StateDown/StatePending）即使 ProcessMgr 仍滞留进程条目或 st.PID>0，也输出 PID==0/PGID==0；
// 3. 退避服务（StateStarting + 已退出进程）输出 PID==0/PGID==0，避免死 PGID 注入 OrphanGuard.activePGIDs。
func TestBuildGuardServices_FiltersExitedAndInactiveProcesses_B0102(t *testing.T) {
	baseDir := t.TempDir()
	pm := core.NewProcessManager()

	// 1. 活跃进程
	aliveProc, err := core.StartProcess("alive-svc", []string{"/bin/sleep", "60"}, os.Environ(), baseDir, nil)
	if err != nil {
		t.Fatalf("start aliveProc: %v", err)
	}
	defer func() {
		_ = aliveProc.KillProcessGroup()
		core.DrainProcessPipes(aliveProc)
		_, _, _ = aliveProc.Wait()
	}()
	pm.Register("alive-svc", aliveProc)

	// 2. 已退出进程（滞留在 ProcessMgr 中模拟竞态窗口）
	exitedProc, err := core.StartProcess("backoff-svc", []string{"/bin/sh", "-c", "exit 1"}, os.Environ(), baseDir, nil)
	if err != nil {
		t.Fatalf("start exitedProc: %v", err)
	}
	core.DrainProcessPipes(exitedProc)
	_, _, _ = exitedProc.Wait()
	pm.Register("backoff-svc", exitedProc)
	pm.Register("failed-svc", exitedProc)
	pm.Register("down-svc", aliveProc) // 即使存在存活句柄，down 终态也不得视为活跃受管服务

	states := map[string]api.ServiceStateInfo{
		"alive-svc": {
			Name:       "alive-svc",
			State:      core.StateUp,
			PID:        aliveProc.PID(),
			ConfigPath: filepath.Join(baseDir, "services", "alive-svc", "service.yaml"),
			Config:     &config.ServiceConfig{Name: "alive-svc", MaxDirSizeMB: 100, OnDiskExceeded: "alert"},
		},
		"backoff-svc": {
			Name:       "backoff-svc",
			State:      core.StateStarting,
			PID:        exitedProc.PID(),
			ConfigPath: filepath.Join(baseDir, "services", "backoff-svc", "service.yaml"),
		},
		"failed-svc": {
			Name:       "failed-svc",
			State:      core.StateFailed,
			PID:        exitedProc.PID(),
			ConfigPath: filepath.Join(baseDir, "services", "failed-svc", "service.yaml"),
		},
		"down-svc": {
			Name:       "down-svc",
			State:      core.StateDown,
			PID:        aliveProc.PID(),
			ConfigPath: filepath.Join(baseDir, "services", "down-svc", "service.yaml"),
		},
		"pending-svc": {
			Name:  "pending-svc",
			State: core.StatePending,
			PID:   99999,
		},
	}

	got := buildGuardServices(baseDir, pm, states)

	// 活跃服务必须保留 PID/PGID 与存储配置元数据
	aliveMeta := got["alive-svc"]
	if aliveMeta.PID != aliveProc.PID() || aliveMeta.PGID != aliveProc.PGID() {
		t.Fatalf("alive-svc meta = %+v, want PID=%d PGID=%d", aliveMeta, aliveProc.PID(), aliveProc.PGID())
	}
	if aliveMeta.MaxDirSizeMB != 100 || aliveMeta.OnDiskExceeded != "alert" {
		t.Fatalf("alive-svc storage metadata lost: %+v", aliveMeta)
	}

	// 退避期已退进程与全部非活跃终态必须清零 PID/PGID
	for _, name := range []string{"backoff-svc", "failed-svc", "down-svc", "pending-svc"} {
		m := got[name]
		if m.PID != 0 || m.PGID != 0 {
			t.Fatalf("%s should have PID=0 PGID=0, got PID=%d PGID=%d (state=%s)", name, m.PID, m.PGID, m.State)
		}
	}
}
