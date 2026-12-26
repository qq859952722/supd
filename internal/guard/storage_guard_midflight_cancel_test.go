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

// R4-2 回归：StorageGuard 在扫描进行到一半时被 ctx 取消，绝不能把残缺扫描结果
// 提交到内存缓存（sg.entries / quotaAlerted）、写入磁盘缓存，或据此触发 OnStopService。
//
// 旧实现只在调用前检查 ctx，中途取消时 boundedScanDirWithBudgetCtx 提前返回极小的
// 部分字节数，随后仍照常写入 sg.entries 并落盘 —— 旧数据被污染、可能误停服务。
// 本测试用大量文件制造真实扫描过程，并在扫描中途取消，断言缓存与落盘均未被污染。
func TestStorageGuard_MidFlightCancelDoesNotCommitPartialScan(t *testing.T) {
	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "big")
	if err := os.MkdirAll(svcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// 制造足够大的工作量（30 个子目录 × 1000 文件），保证扫描耗时远超取消时点，
	// 使 cancel 确定落在扫描进行中（而非扫描之前的提前取消）。
	const subdirs, filesPerDir = 30, 1000
	payload := make([]byte, 4096)
	for d := 0; d < subdirs; d++ {
		sub := filepath.Join(svcDir, "d"+itoa(d))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < filesPerDir; i++ {
			if err := os.WriteFile(filepath.Join(sub, "f"+itoa(i)+".bin"), payload, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	var stopCalls atomic.Int32
	sg := NewStorageGuard(baseDir, "", config.StorageGuardConfig{
		Enabled:               boolPtr(true),
		DefaultServiceQuotaMB: 1, // 故意设小：若残缺结果被提交会判定"未超限"，而真实占用远超 1MB
	}, NewProcessSnapshotEngine(), StorageGuardHooks{
		GetServices: func() map[string]ServiceMeta {
			return map[string]ServiceMeta{
				"big": {Name: "big", ServiceDir: svcDir, State: "up", PID: os.Getpid(), MaxDirSizeMB: 1, OnDiskExceeded: "stop"},
			}
		},
		OnStopService: func(name string) error {
			stopCalls.Add(1)
			return nil
		},
	})

	// 预置一条既有"完整扫描"缓存作为污染对照基线
	baseline := ServiceStorageEntry{
		ServiceName:    "big",
		DirPath:        svcDir,
		AllocatedBytes: 12345678,
		AllocatedMB:    11.77,
		FileCount:      9999,
		QuotaMB:        1,
		QuotaExceeded:  true,
		NeverScanned:   false,
	}
	sg.mu.Lock()
	sg.entries["big"] = baseline
	sg.lastScanTime["big"] = time.Now()
	sg.quotaAlerted["big"] = true
	sg.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	// 在扫描真正进行中的某个时点取消（而不是调用前取消）
	go func() {
		time.Sleep(15 * time.Millisecond)
		cancel()
	}()

	entries, err := sg.RefreshServiceCtx(ctx, "big")
	if err == nil {
		t.Fatalf("expected mid-flight cancel to surface ctx.Err(), got nil (entries=%v)", entries)
	}
	if len(entries) != 0 {
		t.Fatalf("expected no entries returned on mid-flight cancel, got %d", len(entries))
	}

	// 1) 内存缓存不得被残缺结果覆盖（必须仍为基线完整值）
	sg.mu.Lock()
	got := sg.entries["big"]
	alerted := sg.quotaAlerted["big"]
	sg.mu.Unlock()
	if got.AllocatedBytes != baseline.AllocatedBytes || got.FileCount != baseline.FileCount {
		t.Fatalf("partial scan polluted in-memory cache: AllocatedBytes=%d FileCount=%d (want %d/%d)",
			got.AllocatedBytes, got.FileCount, baseline.AllocatedBytes, baseline.FileCount)
	}
	if !alerted {
		t.Fatal("partial scan cleared quotaAlerted flag (would cause duplicate alerts / wrong stop decisions)")
	}

	// 2) 磁盘缓存不得被改写（残缺小数字绝不能落盘）；完整扫描成功路径才落盘
	cachePath := filepath.Join(baseDir, ".supd", "storage_cache.json")
	if b, rerr := os.ReadFile(cachePath); rerr == nil {
		t.Fatalf("mid-flight cancel must not persist cache, but %s was written (%d bytes)", cachePath, len(b))
	}

	// 3) 绝不因残缺结果触发误停服
	if n := stopCalls.Load(); n != 0 {
		t.Fatalf("mid-flight cancel must not trigger OnStopService, got %d calls", n)
	}
}

// R4-2 对照：完整扫描成功时确实会提交并落盘（确保上面的断言不是因功能被整体禁用而通过）。
func TestStorageGuard_FullScanCommitsAndPersists(t *testing.T) {
	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "ok")
	if err := os.MkdirAll(svcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "data.bin"), make([]byte, 8192), 0o644); err != nil {
		t.Fatal(err)
	}
	sg := NewStorageGuard(baseDir, "", config.StorageGuardConfig{Enabled: boolPtr(true)},
		NewProcessSnapshotEngine(), StorageGuardHooks{
			GetServices: func() map[string]ServiceMeta {
				return map[string]ServiceMeta{
					"ok": {Name: "ok", ServiceDir: svcDir, State: "up", PID: os.Getpid()},
				}
			},
		})

	entries, err := sg.RefreshServiceCtx(context.Background(), "ok")
	if err != nil {
		t.Fatalf("full scan should succeed: %v", err)
	}
	if len(entries) != 1 || entries[0].FileCount < 1 {
		t.Fatalf("expected 1 scanned entry with files, got %+v", entries)
	}
	if _, rerr := os.Stat(filepath.Join(baseDir, ".supd", "storage_cache.json")); rerr != nil {
		t.Fatalf("full successful scan must persist cache: %v", rerr)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}
