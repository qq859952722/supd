package extension

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/supdorg/supd/internal/config"
)

func TestExecutorBuildExecContextVirtualSystemInheritance(t *testing.T) {
	baseDir := t.TempDir()
	sysDir := filepath.Join(baseDir, "systems", "deb12")
	if err := os.MkdirAll(filepath.Join(sysDir, "rootfs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysDir, "system.yaml"), []byte("name: deb12\nenv:\n  SYS_FLAG: enabled\n"), 0644); err != nil {
		t.Fatal(err)
	}

	svcDir := filepath.Join(baseDir, "services", "my-app")
	extDir := filepath.Join(svcDir, "extensions", "backup")
	if err := os.MkdirAll(extDir, 0755); err != nil {
		t.Fatal(err)
	}

	exec := NewExecutor(t.TempDir(), baseDir)

	meta := &config.ExtensionMeta{
		Name:    "backup",
		Version: "1.0.0",
		Entry:   "run.sh",
	}
	config.SetExtensionDefaults(meta)

	tc := TriggerContext{
		EventType:     "on_demand",
		TriggerSource: "webui",
		ServiceName:   "my-app",
		ServiceDir:    svcDir,
		ServiceSystem: "deb12",
		ServiceMounts: []string{"./data:/var/lib/my-app:rw"},
		WorkDir:       extDir,
		ServiceLevel:  true,
		ActionID:      "run",
	}

	ec, err := exec.buildExecContext("run-12345678", meta, tc, nil)
	if err != nil {
		t.Fatalf("buildExecContext failed: %v", err)
	}
	if ec.isolation == nil {
		t.Fatal("expected non-nil IsolationSpec when inheriting service virtual system")
	}
	if ec.workDir != "/opt/my-app/extensions/backup" {
		t.Fatalf("workDir = %q, want /opt/my-app/extensions/backup", ec.workDir)
	}
	if len(ec.command) != 1 || ec.command[0] != "/opt/my-app/extensions/backup/run.sh" {
		t.Fatalf("command = %#v, want [/opt/my-app/extensions/backup/run.sh]", ec.command)
	}

	foundSvcDir := false
	foundSysFlag := false
	for _, kv := range ec.envSlice {
		if kv == "SUPD_SERVICE_DIR=/opt/my-app" {
			foundSvcDir = true
		}
		if kv == "SYS_FLAG=enabled" {
			foundSysFlag = true
		}
	}
	if !foundSvcDir {
		t.Fatalf("expected SUPD_SERVICE_DIR=/opt/my-app in envSlice")
	}
	if !foundSysFlag {
		t.Fatalf("expected SYS_FLAG=enabled from system.yaml in envSlice")
	}

	// 外层 runtime 与继承的虚拟系统冲突时应报错
	metaWithRuntime := &config.ExtensionMeta{
		Name:    "backup",
		Version: "1.0.0",
		Entry:   "run.sh",
		Runtime: "tjs",
	}
	config.SetExtensionDefaults(metaWithRuntime)
	if _, err := exec.buildExecContext("run-12345678", metaWithRuntime, tc, nil); err == nil || !strings.Contains(err.Error(), "inherit_service_env: false") {
		t.Fatalf("expected outer runtime conflict error with inherit_service_env hint, got: %v", err)
	}

	// 显式设置 inherit_service_env: false 时应退回外层原生执行
	fl := false
	metaOptOut := &config.ExtensionMeta{
		Name:              "backup",
		Version:           "1.0.0",
		Entry:             "run.sh",
		InheritServiceEnv: &fl,
	}
	config.SetExtensionDefaults(metaOptOut)
	ecOut, err := exec.buildExecContext("run-12345678", metaOptOut, tc, nil)
	if err != nil {
		t.Fatalf("opt-out buildExecContext failed: %v", err)
	}
	if ecOut.isolation != nil {
		t.Fatal("expected nil IsolationSpec when inherit_service_env is false")
	}
	if ecOut.workDir != extDir {
		t.Fatalf("expected host extDir %q, got %q", extDir, ecOut.workDir)
	}
}

// TestExecutorBuildExecContext_ImplicitCurrentUserNoCredentialSpec_RN1 验证 R-N1：
// 隔离扩展在无 run_as（隐式当前用户，即使存在补充组）时不设置 CredentialSpec，避免非 root 无法启动。
func TestExecutorBuildExecContext_ImplicitCurrentUserNoCredentialSpec_RN1(t *testing.T) {
	baseDir := t.TempDir()
	extDir := filepath.Join(baseDir, "extensions", "iso-ext")
	mountSrc := filepath.Join(extDir, "data")
	mountDst := filepath.Join(t.TempDir(), "mnt-data")
	if err := os.MkdirAll(mountSrc, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mountDst, 0755); err != nil {
		t.Fatal(err)
	}

	exec := NewExecutor(t.TempDir(), baseDir)
	meta := &config.ExtensionMeta{
		Name:    "iso-ext",
		Version: "1.0.0",
		Entry:   "run.sh",
		Mounts:  []string{"./data:" + mountDst + ":rw"},
	}
	config.SetExtensionDefaults(meta)

	tc := TriggerContext{
		EventType:     "on_demand",
		TriggerSource: "webui",
		WorkDir:       extDir,
		ActionID:      "run",
	}

	ec, err := exec.buildExecContext("run-rn1", meta, tc, nil)
	if err != nil {
		t.Fatalf("buildExecContext failed: %v", err)
	}
	if ec.isolation == nil {
		t.Fatal("expected non-nil IsolationSpec when mounts is set")
	}
	if ec.isolation.CredentialSpec != nil {
		t.Fatalf("expected nil CredentialSpec for implicit current user, got %+v", ec.isolation.CredentialSpec)
	}
}
