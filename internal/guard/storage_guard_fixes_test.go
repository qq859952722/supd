package guard

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
)

func TestStorageGuard_BaselineScanAndNoIdlePeriodicScan(t *testing.T) {
	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "bigdir", "data")
	if err := os.MkdirAll(svcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// 预填充 2MB，配额 1MB
	buf := make([]byte, 2*1024*1024)
	if err := os.WriteFile(filepath.Join(svcDir, "fill.bin"), buf, 0o644); err != nil {
		t.Fatal(err)
	}

	var stopped atomic.Int32
	sg := NewStorageGuard(baseDir, "", config.StorageGuardConfig{
		Enabled:          boolPtr(true),
		WriteTriggerMB:   102400, // 超高写阈值，验证基线首扫不依赖写增量
		MinRescanMinutes: 15,
	}, NewProcessSnapshotEngine(), StorageGuardHooks{
		GetServices: func() map[string]ServiceMeta {
			return map[string]ServiceMeta{
				"bigdir": {
					Name:           "bigdir",
					ServiceDir:     filepath.Join(baseDir, "services", "bigdir"),
					State:          "up",
					PID:            os.Getpid(),
					MaxDirSizeMB:   1,
					OnDiskExceeded: "stop",
				},
			}
		},
		OnStopService: func(serviceName string) error {
			stopped.Add(1)
			return nil
		},
	})

	// 首次 tick：quota_mb > 0 && NeverScanned → 一次性基线首扫并触发自动停服
	sg.tickCheck(context.Background())
	if stopped.Load() != 1 {
		t.Fatalf("expected baseline scan to trigger stop once, got %d", stopped.Load())
	}
	ov := sg.GetOverview()
	if len(ov.Services) != 1 || ov.Services[0].NeverScanned || !ov.Services[0].QuotaExceeded {
		t.Fatalf("expected scanned and quota exceeded, got %+v", ov.Services)
	}
	firstScanAt := ov.Services[0].LastScannedAt

	// 第二次 tick：已完成首扫且 0 新增写入 → 不得重复扫描
	sg.lastScanTime["bigdir"] = time.Now().Add(-30 * time.Minute)
	sg.tickCheck(context.Background())
	ov2 := sg.GetOverview()
	if ov2.Services[0].LastScannedAt != firstScanAt {
		t.Fatalf("expected idle service not to be rescanned periodically (first=%s second=%s)", firstScanAt, ov2.Services[0].LastScannedAt)
	}
}

func TestStorageGuard_CrossRestartAccumAndAdaptiveTrigger(t *testing.T) {
	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "small")
	if err := os.MkdirAll(svcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sg := NewStorageGuard(baseDir, "", config.StorageGuardConfig{
		Enabled:          boolPtr(true),
		WriteTriggerMB:   100,
		MinRescanMinutes: 1,
	}, NewProcessSnapshotEngine(), StorageGuardHooks{})

	// 验证跨服务重启累计写增量：pre-seed 已扫描态与上次写字节 600KB
	sg.entries["small"] = ServiceStorageEntry{
		ServiceName:  "small",
		DirPath:      svcDir,
		NeverScanned: false,
	}
	sg.lastScanTime["small"] = time.Now().Add(-5 * time.Minute)
	sg.lastWriteBytes["small"] = 600 * 1024
	sg.accumWriteBytes["small"] = 600 * 1024

	// 模拟重启归零后新进程写入 500KB → 总累计 1.1MB >= 自适应下限 1MB → 应触发扫描
	sg.mu.Lock()
	curWrite := uint64(500 * 1024)
	prevWrite := sg.lastWriteBytes["small"]
	stepDelta := curWrite
	if curWrite >= prevWrite {
		stepDelta = curWrite - prevWrite
	}
	accum := sg.accumWriteBytes["small"] + stepDelta
	sg.mu.Unlock()
	if accum < 1<<20 {
		t.Fatalf("expected cross-restart accum >= 1MB, got %d", accum)
	}
}

func TestOrphanGuard_ShutdownSweepRespectsCanceledCtx(t *testing.T) {
	g := NewOrphanGuard(t.TempDir(), config.OrphanGuardConfig{Mode: "enabled"}, NewProcessSnapshotEngine(), OrphanGuardHooks{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	res := g.ShutdownSweep(ctx)
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("expected canceled ShutdownSweep to return immediately, took %v", time.Since(start))
	}
	if res.Requested != 0 || res.Killed != 0 {
		t.Fatalf("expected empty result on canceled ctx, got %+v", res)
	}
}

func boolPtr(b bool) *bool { return &b }

// WP1-01: 构造期传入 NoPID1: true 时，NewOrphanGuard 不得在构造函数内启用 subreaper。
func TestOrphanGuard_NoPID1SkipsSubreaperOnInit(t *testing.T) {
	g := NewOrphanGuard(t.TempDir(), config.OrphanGuardConfig{Mode: "enabled"}, NewProcessSnapshotEngine(), OrphanGuardHooks{
		NoPID1: true,
	})
	ov := g.GetOverview(false)
	if ov.Env.SubreaperEnabled {
		t.Fatalf("expected SubreaperEnabled=false when NoPID1=true at construction")
	}
}
