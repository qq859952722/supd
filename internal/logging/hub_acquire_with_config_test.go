package logging

import (
	"path/filepath"
	"testing"
)

// R4-11 回归：AcquireWithConfig 必须把配置原子地应用到「实际拿到引用的那个 slot」，
// 消除 SyncServiceConfig + Acquire 两步在并发 RemoveService 回收 slot 时的 TOCTOU
// （配置写到即将销毁的旧 slot，句柄却落在默认 enabled:true 的新 slot）。
//
// 这里直接在移除后重新获取，断言新 slot 拿到的是传入的配置而不是默认值。
func TestServiceLogHub_AcquireWithConfigAppliesToReturnedSlot(t *testing.T) {
	hub := NewServiceLogHub(filepath.Join(t.TempDir(), "services"))

	// 先创建槽位再移除，使后续 Acquire 走「回收后重建」路径
	h1 := hub.Acquire("svc")
	if h1 == nil || h1.slot == nil {
		t.Fatal("initial acquire failed")
	}
	_ = h1.Release()
	hub.RemoveService("svc")

	// 关键断言：enabled=false + 自定义轮转参数必须落在返回的 slot 上
	h2 := hub.AcquireWithConfig("svc", false, 3, 7)
	if h2 == nil || h2.slot == nil {
		t.Fatal("AcquireWithConfig returned no slot")
	}
	defer func() { _ = h2.Release() }()

	s := h2.slot
	s.mu.Lock()
	enabled := s.enabled
	maxSize := s.maxSizeMB
	maxFiles := s.maxFiles
	s.mu.Unlock()

	if enabled {
		t.Fatal("AcquireWithConfig failed to apply enabled=false to the returned slot (TOCTOU)")
	}
	if maxSize != 3 || maxFiles != 7 {
		t.Fatalf("AcquireWithConfig failed to apply rotation (got %d/%d, want 3/7)", maxSize, maxFiles)
	}
}

// R4-11 对照：默认归一化（<=0 → 10/5）在原子路径同样生效。
func TestServiceLogHub_AcquireWithConfigNormalizesRotation(t *testing.T) {
	hub := NewServiceLogHub(filepath.Join(t.TempDir(), "services"))
	h := hub.AcquireWithConfig("svc", true, 0, -5)
	if h == nil || h.slot == nil {
		t.Fatal("AcquireWithConfig returned no slot")
	}
	defer func() { _ = h.Release() }()
	s := h.slot
	s.mu.Lock()
	ms, mf := s.maxSizeMB, s.maxFiles
	s.mu.Unlock()
	if ms != DefaultLogMaxSizeMB || mf != DefaultLogMaxFiles {
		t.Fatalf("expected normalized defaults %d/%d, got %d/%d", DefaultLogMaxSizeMB, DefaultLogMaxFiles, ms, mf)
	}
}
