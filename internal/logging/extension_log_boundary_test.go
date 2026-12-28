package logging

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBoundedTruncatingWriter_Exact10MBBoundary 验证恰好 10MB 不触发截断，
// 超出 1 字节才写入截断标记并停止落盘（L-02-P1）。
func TestBoundedTruncatingWriter_Exact10MBBoundary(t *testing.T) {
	t.Run("exact_10MB_not_truncated", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "exact.log")
		bw, err := newBoundedTruncatingWriter(logPath, extensionLogMaxBytes)
		if err != nil {
			t.Fatalf("newBoundedTruncatingWriter: %v", err)
		}
		chunk := bytes.Repeat([]byte("a"), 1024*1024)
		for i := 0; i < 10; i++ {
			if n, err := bw.Write(chunk); err != nil || n != len(chunk) {
				t.Fatalf("write chunk %d: n=%d err=%v", i, n, err)
			}
		}
		if bw.truncated {
			t.Fatal("exact 10MB write must NOT trigger truncation")
		}
		if err := bw.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("read log: %v", err)
		}
		if int64(len(data)) != extensionLogMaxBytes {
			t.Fatalf("exact 10MB file size = %d, want %d", len(data), extensionLogMaxBytes)
		}
		if strings.Contains(string(data), ExtensionLogTruncateMarker) {
			t.Fatal("exact 10MB file must not contain truncation marker")
		}
	})

	t.Run("over_10MB_by_1_byte_truncated", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "over.log")
		bw, err := newBoundedTruncatingWriter(logPath, extensionLogMaxBytes)
		if err != nil {
			t.Fatalf("newBoundedTruncatingWriter: %v", err)
		}
		chunk := bytes.Repeat([]byte("a"), 1024*1024)
		for i := 0; i < 10; i++ {
			if n, err := bw.Write(chunk); err != nil || n != len(chunk) {
				t.Fatalf("write chunk %d: n=%d err=%v", i, n, err)
			}
		}
		if n, err := bw.Write([]byte("X")); err != nil || n != 1 {
			t.Fatalf("overflow write: n=%d err=%v", n, err)
		}
		if !bw.truncated {
			t.Fatal("10MB + 1 byte write must trigger truncation")
		}
		if err := bw.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("read log: %v", err)
		}
		if !strings.HasSuffix(string(data), ExtensionLogTruncateMarker) {
			t.Fatalf("expected truncation marker suffix, tail=%q", string(data[len(data)-64:]))
		}
	})
}
