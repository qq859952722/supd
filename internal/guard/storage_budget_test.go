package guard

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// L-02-001: 验证 boundedScanDirWithBudget 预算耗尽时准确置位 truncated 标志并提前停止遍历。
func TestBoundedScanDirWithBudget_Truncated(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 300; i++ {
		name := filepath.Join(dir, fmt.Sprintf("f-%03d", i))
		if err := os.WriteFile(name, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	remain := 10
	_, _, fileCount, truncated, _ := boundedScanDirWithBudget(dir, time.Now().Add(5*time.Second), &remain)
	if !truncated {
		t.Fatalf("expected truncated=true when inode budget exhausted")
	}
	if fileCount >= 300 {
		t.Fatalf("expected scan to stop early before visiting all 300 files, visited %d", fileCount)
	}
}
