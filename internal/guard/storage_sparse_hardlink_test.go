package guard

import (
	"os"
	"path/filepath"
	"testing"
)

// A-15-1 / A-15-2 回归测试：稀疏文件按物理块计费、硬链接按 (dev,ino) 去重。
func TestBoundedScanDir_SparseAndHardlink(t *testing.T) {
	// 1. 稀疏文件（100 MiB 逻辑大小，0 物理块）
	sparseDir := t.TempDir()
	sparsePath := filepath.Join(sparseDir, "sparse.bin")
	f, err := os.Create(sparsePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(100 << 20); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	alloc, logical, files, _, _ := boundedScanDir(sparseDir)
	if files != 1 || logical != 100<<20 {
		t.Fatalf("unexpected sparse stats: files=%d logical=%d", files, logical)
	}
	if alloc >= 1<<20 {
		t.Fatalf("expected sparse alloc < 1 MiB, got %d", alloc)
	}

	// 2. 硬链接去重
	hlDir := t.TempDir()
	orig := filepath.Join(hlDir, "orig.bin")
	link := filepath.Join(hlDir, "link.bin")
	data := make([]byte, 512<<10)
	if err := os.WriteFile(orig, data, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(orig, link); err != nil {
		t.Fatal(err)
	}
	hlAlloc, _, hlFiles, _, _ := boundedScanDir(hlDir)
	if hlFiles != 2 {
		t.Fatalf("expected 2 files, got %d", hlFiles)
	}
	if hlAlloc >= 900<<10 {
		t.Fatalf("expected hardlink alloc deduplicated (< 900 KiB), got %d", hlAlloc)
	}
}
