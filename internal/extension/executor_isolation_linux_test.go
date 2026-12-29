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
	"github.com/supdorg/supd/internal/identity"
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

// TestExecutorPivotRootDeferredUserLookupE2E_A0301 在真实 pivot_root 隔离环境下端到端验证 A-03-01：
// 1. 仅存在于虚拟系统 /etc/passwd & /etc/group 的用户/组（宿主机不存在），服务级扩展继承后可切根解析并执行成功；
// 2. 虚拟系统与宿主机均不存在的用户名，buildExecContext 不提前在宿主机拦截，而是透传至 nsenter 切根后报 resolve credential 失败。
func TestExecutorPivotRootDeferredUserLookupE2E_A0301(t *testing.T) {
	if !nsenter.CheckCapSysAdmin() {
		t.Skip("requires CAP_SYS_ADMIN (run inside unshare -rm or privileged container)")
	}
	if os.Getuid() != 0 {
		t.Skip("requires root in namespace (run inside unshare -rm)")
	}

	helperDir := t.TempDir()
	srcPath := filepath.Join(helperDir, "main.go")
	binPath := filepath.Join(helperDir, "ext-bin")
	src := `package main
import (
	"fmt"
	"os"
)
func main() {
	fmt.Printf("UID=%d GID=%d\n", os.Getuid(), os.Getgid())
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
	if err := os.MkdirAll(filepath.Join(rootfs, "etc"), 0755); err != nil {
		t.Fatal(err)
	}
	// 写入宿主机绝对不存在的虚拟系统用户/组，映射到 0:0 以适配 unshare -rm 单 UID 映射
	if err := os.WriteFile(filepath.Join(rootfs, "etc", "passwd"), []byte("supd_virt_only:x:0:0:virt:/root:/bin/sh\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootfs, "etc", "group"), []byte("supd_virt_grp:x:0:\n"), 0644); err != nil {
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

	readAllLogs := func(dir string) string {
		var sb strings.Builder
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				b, _ := os.ReadFile(p)
				sb.Write(b)
			}
			return nil
		})
		return sb.String()
	}

	t.Run("virtual_system_only_user_succeeds", func(t *testing.T) {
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
			ServiceSpec:   identity.CredentialSpec{User: "supd_virt_only", Group: "supd_virt_grp"},
			WorkDir:       extDir,
			ServiceLevel:  true,
			ActionID:      "run",
		}

		res, err := executor.Execute(context.Background(), meta, tc, nil, 60, nil)
		if err != nil {
			t.Fatalf("Execute failed: %v", err)
		}
		logText := readAllLogs(logDir)
		if res.State != TaskSuccess {
			t.Fatalf("expected TaskSuccess, got %s (msg=%q logs=%q)", res.State, res.ResultMsg, logText)
		}
		if !strings.Contains(logText, "UID=0 GID=0") {
			t.Fatalf("expected UID=0 GID=0 in output, got %q", logText)
		}
	})

	t.Run("missing_virtual_system_user_fails_inside_nsenter", func(t *testing.T) {
		logDir := t.TempDir()
		executor := NewExecutor(logDir, baseDir)
		meta := &config.ExtensionMeta{
			Name:    "backup",
			Version: "1.0.0",
			Entry:   "ext-bin",
			RunAs:   "ghost_virt_only_xyz",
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

		ec, err := executor.buildExecContext("run-ghost", meta, tc, nil)
		if err != nil {
			t.Fatalf("buildExecContext should defer virtual user lookup to nsenter, got err: %v", err)
		}
		if ec.isolation == nil || ec.isolation.CredentialSpec == nil || ec.isolation.CredentialSpec.User != "ghost_virt_only_xyz" {
			t.Fatalf("expected CredentialSpec.User=ghost_virt_only_xyz, got %+v", ec.isolation)
		}

		res, err := executor.Execute(context.Background(), meta, tc, nil, 60, nil)
		if err != nil {
			t.Fatalf("Execute returned unexpected top-level error (should run and fail inside nsenter): %v", err)
		}
		logText := readAllLogs(logDir)
		if res.State != TaskFailed {
			t.Fatalf("expected TaskFailed for unknown virtual system user, got %s (logs=%q)", res.State, logText)
		}
		if !strings.Contains(logText, "resolve credential") {
			t.Fatalf("expected nsenter log to contain 'resolve credential', got %q", logText)
		}
	})
}
