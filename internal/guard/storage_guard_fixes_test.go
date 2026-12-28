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

	// P3 回归：连续 3 个空闲 tick 不得清空活跃服务的缓存（lastScanTime 保持不变），
	// 而从 Discovery 中移除的服务必须从 5 张持久 map 中清理。
	goneDir := filepath.Join(baseDir, "services", "gone")
	if err := os.MkdirAll(goneDir, 0755); err != nil {
		t.Fatal(err)
	}
	activeServices := map[string]ServiceMeta{
		"bigdir": {
			Name:           "bigdir",
			ServiceDir:     filepath.Join(baseDir, "services", "bigdir"),
			State:          "up",
			PID:            os.Getpid(),
			MaxDirSizeMB:   1,
			OnDiskExceeded: "alert",
		},
		"gone": {
			Name:           "gone",
			ServiceDir:     filepath.Join(baseDir, "services", "gone"),
			State:          "down",
			MaxDirSizeMB:   1,
			OnDiskExceeded: "alert",
		},
	}
	sg.hooks.GetServices = func() map[string]ServiceMeta { return activeServices }
	sg.tickCheck(context.Background())
	// 显式确保 5 张持久 map 在删除前均有 "gone" 条目，避免恒真断言
	sg.mu.Lock()
	sg.lastWriteBytes["gone"] = 4096
	sg.accumWriteBytes["gone"] = 8192
	sg.quotaAlerted["gone"] = true
	sg.mu.Unlock()
	if _, ok := sg.entries["gone"]; !ok {
		t.Fatal("precondition failed: expected entries[gone] populated before prune")
	}
	// 记住 bigdir 扫描时间，再连续跑 3 个 tick
	before := sg.lastScanTime["bigdir"]
	delete(activeServices, "gone")
	for i := 0; i < 3; i++ {
		sg.tickCheck(context.Background())
	}
	if !sg.lastScanTime["bigdir"].Equal(before) {
		t.Fatalf("expected bigdir lastScanTime unchanged across 3 idle ticks (before=%v after=%v)", before, sg.lastScanTime["bigdir"])
	}
	if _, exists := sg.entries["gone"]; exists {
		t.Fatal("expected deleted service 'gone' pruned from entries")
	}
	if _, exists := sg.lastWriteBytes["gone"]; exists {
		t.Fatal("expected deleted service 'gone' pruned from lastWriteBytes")
	}
	if _, exists := sg.accumWriteBytes["gone"]; exists {
		t.Fatal("expected deleted service 'gone' pruned from accumWriteBytes")
	}
	if _, exists := sg.lastScanTime["gone"]; exists {
		t.Fatal("expected deleted service 'gone' pruned from lastScanTime")
	}
	if _, exists := sg.quotaAlerted["gone"]; exists {
		t.Fatal("expected deleted service 'gone' pruned from quotaAlerted")
	}
}

func TestStorageGuard_SymlinkRootAndTreeSymlink_A15_01(t *testing.T) {
	baseDir := t.TempDir()
	realSvcDir := filepath.Join(t.TempDir(), "real-svc")
	if err := os.MkdirAll(realSvcDir, 0755); err != nil {
		t.Fatal(err)
	}
	big := make([]byte, 2*1024*1024)
	if err := os.WriteFile(filepath.Join(realSvcDir, "data.bin"), big, 0644); err != nil {
		t.Fatal(err)
	}
	extBig := filepath.Join(t.TempDir(), "ext.bin")
	if err := os.WriteFile(extBig, make([]byte, 4*1024*1024), 0644); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(extBig, filepath.Join(realSvcDir, "link.bin"))

	svcDir := filepath.Join(baseDir, "services", "symsvc")
	if err := os.MkdirAll(filepath.Dir(svcDir), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realSvcDir, svcDir); err != nil {
		t.Fatal(err)
	}

	stopped := false
	sg := NewStorageGuard(baseDir, "", config.StorageGuardConfig{Enabled: boolPtr(true), DefaultServiceQuotaMB: 1}, nil, StorageGuardHooks{
		OnStopService: func(name string) error {
			if name == "symsvc" {
				stopped = true
			}
			return nil
		},
	})
	entry := sg.scanAndEvaluateServiceCtx(context.Background(), ServiceMeta{
		Name:           "symsvc",
		ServiceDir:     svcDir,
		State:          "up",
		PID:            os.Getpid(),
		MaxDirSizeMB:   1,
		OnDiskExceeded: "stop",
	}, true)
	if entry.NeverScanned || entry.AllocatedBytes < 1024*1024 {
		t.Fatalf("expected symlink service root scanned >=1MB, got %+v", entry)
	}
	if entry.AllocatedBytes >= 5*1024*1024 {
		t.Fatalf("tree-internal symlink must not be followed, got allocated=%d", entry.AllocatedBytes)
	}
	if !stopped {
		t.Fatalf("expected on_disk_exceeded: stop triggered for symlink service root")
	}
}

func TestStorageGuard_ScanErrorPreservesPreviousAndNeverWritesZero_A15_01(t *testing.T) {
	baseDir := t.TempDir()
	missingDir := filepath.Join(baseDir, "services", "missing")
	sg := NewStorageGuard(baseDir, "", config.StorageGuardConfig{Enabled: boolPtr(true), DefaultServiceQuotaMB: 1}, nil, StorageGuardHooks{})
	entry := sg.scanAndEvaluateServiceCtx(context.Background(), ServiceMeta{
		Name:       "missing",
		ServiceDir: missingDir,
		State:      "down",
	}, true)
	if !entry.NeverScanned {
		t.Fatalf("expected NeverScanned=true on missing root, got %+v", entry)
	}
	if _, ok := sg.entries["missing"]; ok {
		t.Fatalf("scan error must not insert zero entry into sg.entries")
	}
	prev := ServiceStorageEntry{ServiceName: "missing", DirPath: missingDir, AllocatedBytes: 4096, NeverScanned: false}
	sg.entries["missing"] = prev
	got := sg.scanAndEvaluateServiceCtx(context.Background(), ServiceMeta{
		Name:       "missing",
		ServiceDir: missingDir,
		State:      "down",
	}, true)
	if got.AllocatedBytes != 4096 || sg.entries["missing"].AllocatedBytes != 4096 {
		t.Fatalf("expected previous entry preserved, got %+v", got)
	}
}

func TestStorageGuard_LoadCacheDropsStaleWorkdir_R04_01(t *testing.T) {
	baseDir := t.TempDir()
	goodDir := filepath.Join(baseDir, "services", "good")
	if err := os.MkdirAll(goodDir, 0755); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(baseDir, ".supd")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}
	payload := `{"version":1,"services":{"good":{"service_name":"good","dir_path":` + `"` + filepath.ToSlash(goodDir) + `"` + `,"allocated_bytes":1024},"stale":{"service_name":"stale","dir_path":"/other/workdir/services/stale","allocated_bytes":2048}}}`
	if err := os.WriteFile(filepath.Join(cacheDir, "storage_cache.json"), []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	sg := NewStorageGuard(baseDir, "", config.StorageGuardConfig{Enabled: boolPtr(true)}, nil, StorageGuardHooks{})
	sg.loadCacheFromDisk()
	if _, ok := sg.entries["good"]; !ok {
		t.Fatalf("expected matching workdir cache entry kept")
	}
	if _, ok := sg.entries["stale"]; ok {
		t.Fatalf("expected stale workdir cache entry dropped")
	}
}

func TestStorageGuard_CrossRestartAccumAndAdaptiveTrigger(t *testing.T) {
	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "small")
	if err := os.MkdirAll(svcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "data.bin"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	sg := NewStorageGuard(baseDir, "", config.StorageGuardConfig{
		Enabled:          boolPtr(true),
		WriteTriggerMB:   1,
		MinRescanMinutes: 1,
	}, NewProcessSnapshotEngine(), StorageGuardHooks{
		GetServices: func() map[string]ServiceMeta {
			return map[string]ServiceMeta{
				"small": {Name: "small", ServiceDir: svcDir, State: "up", PID: os.Getpid()},
			}
		},
	})

	// 预置上次扫描已超过 MinRescanMinutes 且跨重启前已累计 1.2MB，调用真实 tickCheck 触发扫描
	sg.mu.Lock()
	sg.entries["small"] = ServiceStorageEntry{
		ServiceName:  "small",
		DirPath:      svcDir,
		NeverScanned: false,
	}
	sg.lastScanTime["small"] = time.Now().Add(-5 * time.Minute)
	sg.lastWriteBytes["small"] = 600 * 1024
	sg.accumWriteBytes["small"] = 1200 * 1024
	sg.mu.Unlock()

	sg.tickCheck(context.Background())

	sg.mu.Lock()
	entry := sg.entries["small"]
	sg.mu.Unlock()
	if entry.FileCount < 1 {
		t.Fatalf("expected tickCheck to scan svcDir and find data.bin, got FileCount=%d", entry.FileCount)
	}
}

func TestStorageGuard_RefreshServiceCtxFullRefreshReturnsCanceled(t *testing.T) {
	baseDir := t.TempDir()
	sg := NewStorageGuard(baseDir, "", config.StorageGuardConfig{
		Enabled: boolPtr(true),
	}, NewProcessSnapshotEngine(), StorageGuardHooks{
		GetServices: func() map[string]ServiceMeta {
			return map[string]ServiceMeta{
				"svc-a": {Name: "svc-a", ServiceDir: filepath.Join(baseDir, "services", "svc-a")},
			}
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := sg.RefreshServiceCtx(ctx, "")
	if err == nil {
		t.Fatal("expected full RefreshServiceCtx with canceled ctx to return error, got nil")
	}
}

func TestOrphanGuard_ShutdownSweepRespectsCanceledCtx(t *testing.T) {
	g := NewOrphanGuard(t.TempDir(), config.OrphanGuardConfig{Mode: "enabled"}, NewProcessSnapshotEngine(), OrphanGuardHooks{})
	g.mu.Lock()
	g.active = true
	g.mu.Unlock()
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
