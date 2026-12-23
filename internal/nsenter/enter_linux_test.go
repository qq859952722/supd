//go:build linux

package nsenter

import (
	"reflect"
	"testing"
)

// A-03-EX-06 回归测试：nsenter syscall.Exec 前环境变量按 last-wins 去重，避免重复键导致子进程读取旧值。
func TestDedupEnvLastWins(t *testing.T) {
	in := []string{
		"SUPD_SERVICE_DIR=/host/path",
		"FOO=1",
		"SUPD_SERVICE_DIR=/virtual/path",
		"FOO=2",
		"BAZ=3",
	}
	got := dedupEnvLastWins(in)
	want := []string{
		"SUPD_SERVICE_DIR=/virtual/path",
		"FOO=2",
		"BAZ=3",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dedupEnvLastWins() = %v, want %v", got, want)
	}
}
