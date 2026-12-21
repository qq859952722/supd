package logging

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func BenchmarkSearchLogs(b *testing.B) {
	dir := b.TempDir()
	svcDir := filepath.Join(dir, "bench-svc")
	if err := os.MkdirAll(svcDir, 0755); err != nil {
		b.Fatal(err)
	}
	logPath := filepath.Join(svcDir, "current")
	line := "[2026-12-21T07:00:00+08:00] [info] service request processed status=200 latency=12ms\n"
	content := strings.Repeat(line, 2000)
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := SearchLogs(SearchParams{Pattern: "status=200", LogDir: dir, MaxLines: 100})
		if err != nil {
			b.Fatal(err)
		}
		if len(res.Lines) != 100 {
			b.Fatalf("expected 100 matched lines, got %d", len(res.Lines))
		}
	}
}
