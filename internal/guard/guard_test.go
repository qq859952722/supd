package guard

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
)

func TestDetectRuntimeEnv_Basic(t *testing.T) {
	env := DetectRuntimeEnv()
	if env.PID != os.Getpid() {
		t.Fatalf("PID = %d, want %d", env.PID, os.Getpid())
	}
	if env.HostMemTotalMB <= 0 {
		t.Errorf("HostMemTotalMB should be > 0 on Linux, got %f", env.HostMemTotalMB)
	}
}

func TestProcessSnapshotEngine_CollectSelf(t *testing.T) {
	eng := NewProcessSnapshotEngine()
	snap := eng.Snapshot(true)
	myPID := os.Getpid()
	if snap.Procs[myPID] == nil {
		t.Fatalf("current PID %d not found in snapshot", myPID)
	}
	res := eng.CollectServiceResources(snap, myPID, 0, 4096)
	if res.ProcessCount < 1 {
		t.Fatalf("ProcessCount = %d, want >= 1", res.ProcessCount)
	}
	if res.MemoryMB <= 0 {
		t.Errorf("MemoryMB = %f, want > 0", res.MemoryMB)
	}
	if res.ThreadCount < 1 {
		t.Errorf("ThreadCount = %d, want >= 1", res.ThreadCount)
	}
	if res.MemoryMetric != "pss" && res.MemoryMetric != "rss" {
		t.Errorf("unexpected MemoryMetric: %q", res.MemoryMetric)
	}
}

func TestMatchesIgnoreCommand(t *testing.T) {
	cases := []struct {
		comm     string
		cmdline  string
		patterns []string
		want     bool
	}{
		{"dbus-daemon", "/usr/bin/dbus-daemon --system", []string{"dbus-daemon"}, true},
		{"gpg-agent", "/usr/bin/gpg-agent --daemon", []string{"gpg-agent"}, true},
		{"gpg-agent", "/usr/bin/gpg-agent --daemon", []string{"gpg-*"}, false}, // A-14-2: 禁止通配符
		{"python3", "/usr/bin/python3 worker.py", []string{"dbus-daemon"}, false},
		{"ffmpeg", "/usr/bin/ffmpeg -i a.mp4", []string{"*"}, false}, // A-14-2: 禁止 "*" 全量豁免
	}
	for _, tc := range cases {
		if got := matchesIgnoreCommand(tc.comm, tc.cmdline, tc.patterns); got != tc.want {
			t.Errorf("matchesIgnoreCommand(%q, %q, %v) = %v, want %v", tc.comm, tc.cmdline, tc.patterns, got, tc.want)
		}
	}
}

func TestOrphanGuard_ProtectedPIDsRefused(t *testing.T) {
	eng := NewProcessSnapshotEngine()
	cfg := config.OrphanGuardConfig{
		Mode:               "disabled",
		ConfirmSeconds:     3,
		AutoAction:         "reap_residual",
		GracePeriodSeconds: 30,
		KillTimeoutSeconds: 5,
	}
	g := NewOrphanGuard(t.TempDir(), cfg, eng, OrphanGuardHooks{})
	if g.active {
		t.Fatalf("expected inactive when mode=disabled")
	}

	// 验证不能查杀 PID 1 或自身 PID
	if err := g.killSingleOrphanTreeCtx(context.Background(), OrphanProcessTree{PID: 1}, false, time.Second); err == nil {
		t.Errorf("expected error refusing to kill PID 1")
	}
	if err := g.killSingleOrphanTreeCtx(context.Background(), OrphanProcessTree{PID: os.Getpid()}, false, time.Second); err == nil {
		t.Errorf("expected error refusing to kill self PID")
	}

	// 验证 UpdateConfig 动态切换生效
	cfg.Mode = "enabled"
	g.UpdateConfig(cfg)
	ov := g.GetOverview(false)
	if !ov.Active {
		t.Errorf("expected active after UpdateConfig(mode=enabled)")
	}
}

func TestStorageGuard_BoundedScanAndQuotaStop(t *testing.T) {
	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "demo-svc")
	dataDir := filepath.Join(svcDir, "data")
	cacheDir := filepath.Join(svcDir, "cache")
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}

	// 写入 2MB 实际数据到 data/big.bin 与 200KB 到 cache/small.bin
	bigBuf := make([]byte, 2*1024*1024)
	if err := os.WriteFile(filepath.Join(dataDir, "big.bin"), bigBuf, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "small.bin"), make([]byte, 200*1024), 0644); err != nil {
		t.Fatal(err)
	}

	// 放一个软链验证不会被跟随统计
	_ = os.Symlink(filepath.Join(dataDir, "big.bin"), filepath.Join(svcDir, "link.bin"))

	stoppedSvc := ""
	notified := false
	eng := NewProcessSnapshotEngine()
	enabled := true
	sg := NewStorageGuard(baseDir, "", config.StorageGuardConfig{
		Enabled:             &enabled,
		DiskWarnPercent:     85,
		DiskCriticalPercent: 95,
		WriteTriggerMB:      100,
		MinRescanMinutes:    15,
	}, eng, StorageGuardHooks{
		GetServices: func() map[string]ServiceMeta {
			return map[string]ServiceMeta{
				"demo-svc": {
					Name:           "demo-svc",
					State:          core.StateReady,
					MaxDirSizeMB:   1, // 1MB 配额，2MB 数据应触发超限
					OnDiskExceeded: "stop",
					ServiceDir:     svcDir,
				},
			}
		},
		OnStopService: func(name string) error {
			stoppedSvc = name
			return nil
		},
		OnNotify: func(level, content string) {
			notified = true
		},
	})

	// 启动前不自动扫盘，overview 标记 NeverScanned
	ov0 := sg.GetOverview()
	if len(ov0.Services) != 1 || !ov0.Services[0].NeverScanned {
		t.Fatalf("expected 1 never-scanned service before refresh, got %+v", ov0.Services)
	}

	// 手动刷新触发有界扫描 + 配额超限自动停服
	entries, err := sg.RefreshService("demo-svc")
	if err != nil {
		t.Fatalf("RefreshService failed: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	e := entries[0]
	if e.AllocatedMB < 2.0 {
		t.Errorf("AllocatedMB = %.2f, want >= 2.0", e.AllocatedMB)
	}
	if !e.QuotaExceeded {
		t.Errorf("expected QuotaExceeded=true for %.2fMB > 1MB", e.AllocatedMB)
	}
	if len(e.TopSubdirs) < 2 || e.TopSubdirs[0].Name != "data" {
		t.Errorf("expected top subdir 'data', got %+v", e.TopSubdirs)
	}
	if stoppedSvc != "demo-svc" {
		t.Errorf("expected OnStopService('demo-svc') to be called, got %q", stoppedSvc)
	}
	if !notified {
		t.Errorf("expected OnNotify to be called on quota breach")
	}

	// 重建实例应直接从磁盘缓存加载，无需重新扫描
	sg2 := NewStorageGuard(baseDir, "", config.StorageGuardConfig{Enabled: &enabled}, eng, StorageGuardHooks{
		GetServices: func() map[string]ServiceMeta {
			return map[string]ServiceMeta{"demo-svc": {Name: "demo-svc", ServiceDir: svcDir}}
		},
	})
	ov2 := sg2.GetOverview()
	if len(ov2.Services) != 1 || ov2.Services[0].NeverScanned || ov2.Services[0].AllocatedMB < 2.0 {
		t.Fatalf("expected cached storage entry after restart, got %+v", ov2.Services)
	}

	ctx, cancel := context.WithCancel(context.Background())
	sg2.Start(ctx)
	cancel()
	sg2.Stop()
}
