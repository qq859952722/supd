package watch

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDiscovery_SkipsPreservedDataOnlyServiceDir 验证 N-04-001 修复：
// 删除服务保留 data/ 后，services/<name>/ 仅剩 data/ 时扫描不报 missing service.yaml。
func TestDiscovery_SkipsPreservedDataOnlyServiceDir(t *testing.T) {
	baseDir := t.TempDir()
	// 1. 已删除服务的保留 data/ 目录（应静默跳过）
	preservedData := filepath.Join(baseDir, "services", "deleted-svc", "data")
	if err := os.MkdirAll(preservedData, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(preservedData, "keep.txt"), []byte("ok"), 0644); err != nil {
		t.Fatal(err)
	}
	// 2. 真正损坏/缺失 service.yaml 的目录（应报错）
	brokenDir := filepath.Join(baseDir, "services", "broken-svc")
	if err := os.MkdirAll(brokenDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brokenDir, "README.md"), []byte("oops"), 0644); err != nil {
		t.Fatal(err)
	}

	res := NewDiscovery(baseDir, "").Scan()
	if len(res.Errors) != 1 {
		t.Fatalf("expected 1 discovery error (only broken-svc), got %d: %+v", len(res.Errors), res.Errors)
	}
	if res.Errors[0].Path != brokenDir {
		t.Fatalf("expected error on %s, got %s", brokenDir, res.Errors[0].Path)
	}
}
