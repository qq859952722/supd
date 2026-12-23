package extension

import (
	"reflect"
	"strings"
	"testing"

	"github.com/supdorg/supd/internal/config"
)

// A-03-EX-06 回归测试：扩展执行环境变量按 last-wins 去重，确保后注入的同名变量覆盖前者。
func TestDedupEnvLastWins(t *testing.T) {
	in := []string{
		"PATH=/usr/bin",
		"FOO=old",
		"SUPD_SERVICE=svc-a",
		"FOO=new",
		"BAR=1",
		"PATH=/custom/bin:/usr/bin",
	}
	got := dedupEnvLastWins(in)
	want := []string{
		"SUPD_SERVICE=svc-a",
		"FOO=new",
		"BAR=1",
		"PATH=/custom/bin:/usr/bin",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dedupEnvLastWins() = %v, want %v", got, want)
	}
}

// A-03-EX-06 调用接入守护：验证 buildExecContext 真实执行路径对重复 env 键（含 SUPD_ORIGIN）做 last-wins 去重，
// 若删除 executor.go 中的 dedupEnvLastWins 调用，本测试必失败。
func TestBuildExecContext_DeduplicatesEnvLastWins(t *testing.T) {
	t.Setenv("A03_DUP_KEY", "from_os")
	t.Setenv("SUPD_ORIGIN", "service:old-svc")

	baseDir := t.TempDir()
	exec := NewExecutor(t.TempDir(), baseDir)
	meta := &config.ExtensionMeta{
		Name:  "demo-ext",
		Entry: "run.sh",
	}
	tc := TriggerContext{
		WorkDir: baseDir,
	}
	ec, err := exec.buildExecContext("run-1", meta, tc, []string{
		"A03_DUP_KEY=from_merged",
		"SUPD_ORIGIN=service:merged-svc",
	})
	if err != nil {
		t.Fatalf("buildExecContext failed: %v", err)
	}

	var dupVals, originVals []string
	for _, kv := range ec.envSlice {
		if strings.HasPrefix(kv, "A03_DUP_KEY=") {
			dupVals = append(dupVals, kv)
		}
		if strings.HasPrefix(kv, "SUPD_ORIGIN=") {
			originVals = append(originVals, kv)
		}
	}
	if !reflect.DeepEqual(dupVals, []string{"A03_DUP_KEY=from_merged"}) {
		t.Fatalf("A03_DUP_KEY entries = %v, want single [A03_DUP_KEY=from_merged]", dupVals)
	}
	if !reflect.DeepEqual(originVals, []string{"SUPD_ORIGIN=extension:demo-ext"}) {
		t.Fatalf("SUPD_ORIGIN entries = %v, want single [SUPD_ORIGIN=extension:demo-ext]", originVals)
	}
}
