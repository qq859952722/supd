//go:build linux

package extension

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/nsenter"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == nsenter.ReexecArg {
		nsenter.Main()
		return
	}
	os.Exit(m.Run())
}

// TestExecutorPivotRootServiceDirE2E 在真实 pivot_root 隔离环境下端到端断言
// 服务级扩展收到的 SUPD_SERVICE_DIR=/opt/<svc> 与工作目录 /opt/<svc>/extensions/<ext>（L-05-P1）。
func TestExecutorPivotRootServiceDirE2E(t *testing.T) {
	if !nsenter.CheckCapSysAdmin() {
		t.Skip("requires CAP_SYS_ADMIN (run inside unshare -rm or privileged container)")
	}

	// 编译静态 helper 作为扩展入口
	helperDir := t.TempDir()
	srcPath := filepath.Join(helperDir, "main.go")
	binPath := filepath.Join(helperDir, "ext-bin")
	src := `package main
import (
	"fmt"
	"os"
)
func main() {
	cwd, _ := os.Getwd()
	fmt.Printf("PWD=%s\nSUPD_SERVICE_DIR=%s\n", cwd, os.Getenv("SUPD_SERVICE_DIR"))
}
`
	if err := os.WriteFile(srcPath, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	buildCmd := exec.Command("go", "build", "-o", binPath, srcPath)
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build static extension helper failed: %v\n%s", err, out)
	}

	baseDir := t.TempDir()
	sysDir := filepath.Join(baseDir, "systems", "mini-sys")
	rootfs := filepath.Join(sysDir, "rootfs")
	if err := os.MkdirAll(filepath.Join(rootfs, "opt", "my-app"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysDir, "system.yaml"), []byte("name: mini-sys\ninherit_host_net_files: false\n"), 0644); err != nil {
		t.Fatal(err)
	}

	svcDir := filepath.Join(baseDir, "services", "my-app")
	extDir := filepath.Join(svcDir, "extensions", "backup")
	if err := os.MkdirAll(extDir, 0755); err != nil {
		t.Fatal(err)
	}
	binBytes, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "ext-bin"), binBytes, 0755); err != nil {
		t.Fatal(err)
	}

	logDir := t.TempDir()
	executor := NewExecutor(logDir, baseDir)
	meta := &config.ExtensionMeta{
		Name:    "backup",
		Version: "1.0.0",
		Entry:   "ext-bin",
	}
	config.SetExtensionDefaults(meta)
	tc := TriggerContext{
		EventType:     "on_demand",
		TriggerSource: "webui",
		ServiceName:   "my-app",
		ServiceDir:    svcDir,
		ServiceSystem: "mini-sys",
		WorkDir:       extDir,
		ServiceLevel:  true,
		ActionID:      "run",
	}

	res, err := executor.Execute(context.Background(), meta, tc, nil, 60, nil)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if res.State != TaskSuccess {
		var logs []string
		_ = filepath.WalkDir(logDir, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				b, _ := os.ReadFile(p)
				logs = append(logs, p+": "+string(b))
			}
			return nil
		})
		t.Fatalf("expected TaskSuccess, got %s (msg=%q logs=%v)", res.State, res.ResultMsg, logs)
	}
	var allLogs strings.Builder
	_ = filepath.WalkDir(logDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			allLogs.Write(b)
		}
		return nil
	})
	logText := allLogs.String()
	if !strings.Contains(logText, "SUPD_SERVICE_DIR=/opt/my-app") {
		t.Fatalf("expected SUPD_SERVICE_DIR=/opt/my-app in pivot_root output, got %q", logText)
	}
	if !strings.Contains(logText, "PWD=/opt/my-app/extensions/backup") {
		t.Fatalf("expected PWD=/opt/my-app/extensions/backup in pivot_root output, got %q", logText)
	}
}
