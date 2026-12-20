package logging

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func BenchmarkSearchLogs(b *testing.B) {
	dir := b.TempDir()
	logPath := filepath.Join(dir, "bench.log")
	line := "[2026-12-21T07:00:00+08:00] [info] service request processed status=200 latency=12ms\n"
	content := strings.Repeat(line, 2000)
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := SearchLogs(SearchParams{Pattern: "status=200", LogDir: dir, MaxLines: 100}); err != nil {
			b.Fatal(err)
		}
	}
}
