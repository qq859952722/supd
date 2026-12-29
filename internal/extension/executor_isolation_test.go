package extension

import (
	"bufio"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/supdorg/supd/internal/config"
	supderr "github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/identity"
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

// TestBuildExecContext_RejectsForbiddenAndBrokenRootFSSymlink_H0601 验证隔离扩展入口预检：
// 危险叶软链、父目录软链、断链软链均返回 ErrServiceConfigInvalid；普通缺失 rootfs 仍返回 ErrSystemNotFound。
func TestBuildExecContext_RejectsForbiddenAndBrokenRootFSSymlink_H0601(t *testing.T) {
	setup := func(t *testing.T, sysName string, setupSys func(sysDir string)) (string, *Executor, *config.ExtensionMeta, TriggerContext) {
		t.Helper()
		baseDir := t.TempDir()
		sysDir := filepath.Join(baseDir, "systems", sysName)
		if err := os.MkdirAll(filepath.Dir(sysDir), 0755); err != nil {
			t.Fatal(err)
		}
		setupSys(sysDir)

		extDir := filepath.Join(baseDir, "extensions", "ext1")
		if err := os.MkdirAll(extDir, 0755); err != nil {
			t.Fatal(err)
		}
		exec := NewExecutor(t.TempDir(), baseDir)
		meta := &config.ExtensionMeta{
			Name:    "ext1",
			Version: "1.0.0",
			Entry:   "run.sh",
			System:  sysName,
		}
		config.SetExtensionDefaults(meta)
		tc := TriggerContext{
			EventType:     "on_demand",
			TriggerSource: "webui",
			WorkDir:       extDir,
			ActionID:      "run",
		}
		return baseDir, exec, meta, tc
	}

	invalidCases := []struct {
		name     string
		setupSys func(t *testing.T, sysDir string)
	}{
		{
			name: "leaf_symlink_root",
			setupSys: func(t *testing.T, sysDir string) {
				if err := os.MkdirAll(sysDir, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(sysDir, "system.yaml"), []byte("name: evil\n"), 0644); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("/", filepath.Join(sysDir, "rootfs")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "leaf_symlink_etc",
			setupSys: func(t *testing.T, sysDir string) {
				if err := os.MkdirAll(sysDir, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(sysDir, "system.yaml"), []byte("name: evil\n"), 0644); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("/etc", filepath.Join(sysDir, "rootfs")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "parent_symlink_etc",
			setupSys: func(t *testing.T, sysDir string) {
				if err := os.Symlink("/etc", sysDir); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "broken_leaf_symlink",
			setupSys: func(t *testing.T, sysDir string) {
				if err := os.MkdirAll(sysDir, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(sysDir, "system.yaml"), []byte("name: evil\n"), 0644); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("/nonexistent-supd-h0601-target", filepath.Join(sysDir, "rootfs")); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, c := range invalidCases {
		t.Run(c.name, func(t *testing.T) {
			baseDir, exec, meta, tc := setup(t, "evil", func(sysDir string) { c.setupSys(t, sysDir) })
			_, err := exec.buildExecContext("run-h0601", meta, tc, nil)
			if err == nil {
				t.Fatalf("buildExecContext succeeded for %s, want ErrServiceConfigInvalid", c.name)
			}
			var svcErr *supderr.ServiceError
			if !errors.As(err, &svcErr) || svcErr.Code != supderr.ErrServiceConfigInvalid {
				t.Fatalf("err = %v, want ServiceError with code %s", err, supderr.ErrServiceConfigInvalid)
			}
			if strings.Contains(err.Error(), baseDir) {
				t.Fatalf("buildExecContext error leaks host BaseDir %q: %v", baseDir, err)
			}
		})
	}

	t.Run("ordinary_missing_rootfs_returns_system_not_found", func(t *testing.T) {
		_, exec, meta, tc := setup(t, "missing", func(sysDir string) {
			if err := os.MkdirAll(sysDir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(sysDir, "system.yaml"), []byte("name: missing\n"), 0644); err != nil {
				t.Fatal(err)
			}
		})
		_, err := exec.buildExecContext("run-h0601", meta, tc, nil)
		if err == nil {
			t.Fatal("expected error for missing rootfs")
		}
		var svcErr *supderr.ServiceError
		if !errors.As(err, &svcErr) || svcErr.Code != supderr.ErrSystemNotFound {
			t.Fatalf("err = %v, want ServiceError with code %s", err, supderr.ErrSystemNotFound)
		}
	})
}

// TestBuildExecContext_IsolatedVirtualSystemUserDeferred_A0301 验证 A-03-01：
// 服务绑定虚拟系统并配置宿主机不存在的用户时，继承服务环境的服务级扩展不得在宿主机侧提前 user.Lookup 失败；
// root 进程透传 CredentialSpec 交由 nsenter 切根后解析；非 root 进程按 §2.2.13 宽松语义降级为 nil。
func TestBuildExecContext_IsolatedVirtualSystemUserDeferred_A0301(t *testing.T) {
	baseDir := t.TempDir()
	sysDir := filepath.Join(baseDir, "systems", "deb12")
	if err := os.MkdirAll(filepath.Join(sysDir, "rootfs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysDir, "system.yaml"), []byte("name: deb12\n"), 0644); err != nil {
		t.Fatal(err)
	}

	svcDir := filepath.Join(baseDir, "services", "web-app")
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
		ServiceName:   "web-app",
		ServiceDir:    svcDir,
		ServiceSystem: "deb12",
		ServiceSpec:   identity.CredentialSpec{User: "nonexistent-host-user-a0301", Group: "nonexistent-host-grp-a0301"},
		WorkDir:       extDir,
		ServiceLevel:  true,
		ActionID:      "run",
	}

	ec, err := exec.buildExecContext("run-a0301", meta, tc, nil)
	if err != nil {
		t.Fatalf("buildExecContext should not lookup virtual system user on host, got err: %v", err)
	}
	if ec.isolation == nil {
		t.Fatal("expected non-nil IsolationSpec")
	}
	if os.Getuid() == 0 {
		if ec.isolation.CredentialSpec == nil {
			t.Fatal("expected non-nil CredentialSpec for root to defer lookup to nsenter")
		}
		if ec.isolation.CredentialSpec.User != "nonexistent-host-user-a0301" || ec.isolation.CredentialSpec.Group != "nonexistent-host-grp-a0301" {
			t.Fatalf("CredentialSpec = %+v, want User=nonexistent-host-user-a0301 Group=nonexistent-host-grp-a0301", ec.isolation.CredentialSpec)
		}
	} else {
		if ec.isolation.CredentialSpec != nil {
			t.Fatalf("non-root should degrade CredentialSpec to nil per §2.2.13, got %+v", ec.isolation.CredentialSpec)
		}
	}
}

func findNonZeroHostGroup(t *testing.T) string {
	t.Helper()
	f, err := os.Open("/etc/group")
	if err != nil {
		t.Fatalf("open /etc/group: %v", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Split(sc.Text(), ":")
		if len(parts) < 3 || parts[0] == "" {
			continue
		}
		gid, perr := strconv.Atoi(parts[2])
		if perr != nil || gid <= 0 {
			continue
		}
		if _, lerr := user.LookupGroup(parts[0]); lerr == nil {
			return parts[0]
		}
	}
	t.Fatal("no non-zero host group found in /etc/group")
	return ""
}

// TestResolveIsolatedCredentialSpec_Matrix_A0301 覆盖虚拟系统与纯 mounts 隔离下 root/非 root 全分支决策矩阵。
func TestResolveIsolatedCredentialSpec_Matrix_A0301(t *testing.T) {
	nonZeroGroup := findNonZeroHostGroup(t)

	t.Run("virtual_root_inherits_service_user_and_group_deferred", func(t *testing.T) {
		cred, warn, err := resolveIsolatedCredentialSpec(
			identity.CredentialSpec{},
			identity.CredentialSpec{User: "nonexistent-host-user", Group: "virt-grp"},
			true, true, 0, 0,
		)
		if err != nil || warn != "" {
			t.Fatalf("unexpected err=%v warn=%q", err, warn)
		}
		if cred == nil || cred.User != "nonexistent-host-user" || cred.Group != "virt-grp" {
			t.Fatalf("cred = %+v, want User=nonexistent-host-user Group=virt-grp", cred)
		}
	})

	t.Run("virtual_root_run_as_service_inherits_for_service_level_and_nil_for_global", func(t *testing.T) {
		cred, warn, err := resolveIsolatedCredentialSpec(
			identity.CredentialSpec{User: "service"},
			identity.CredentialSpec{User: "www-data"},
			true, true, 0, 0,
		)
		if err != nil || warn != "" {
			t.Fatalf("service-level unexpected err=%v warn=%q", err, warn)
		}
		if cred == nil || cred.User != "www-data" {
			t.Fatalf("service-level cred = %+v, want www-data", cred)
		}

		credGlobal, warnGlobal, errGlobal := resolveIsolatedCredentialSpec(
			identity.CredentialSpec{User: "service"},
			identity.CredentialSpec{User: "www-data"},
			false, true, 0, 0,
		)
		if errGlobal != nil || warnGlobal != "" || credGlobal != nil {
			t.Fatalf("global run_as:service got cred=%+v warn=%q err=%v, want nil/empty/nil", credGlobal, warnGlobal, errGlobal)
		}
	})

	t.Run("virtual_root_empty_returns_nil_RN1", func(t *testing.T) {
		cred, warn, err := resolveIsolatedCredentialSpec(
			identity.CredentialSpec{}, identity.CredentialSpec{},
			true, true, 0, 0,
		)
		if err != nil || warn != "" || cred != nil {
			t.Fatalf("empty got cred=%+v warn=%q err=%v, want nil/empty/nil", cred, warn, err)
		}
	})

	t.Run("virtual_root_uid_mode_valid_deep_copies_groups_and_invalid_errors", func(t *testing.T) {
		origGroups := []int{27, 44}
		cred, warn, err := resolveIsolatedCredentialSpec(
			identity.CredentialSpec{UID: 1000, GID: 1000, Groups: origGroups},
			identity.CredentialSpec{},
			false, true, 0, 0,
		)
		if err != nil || warn != "" || cred == nil {
			t.Fatalf("uid mode got cred=%+v warn=%q err=%v", cred, warn, err)
		}
		origGroups[0] = 999
		if len(cred.Groups) != 2 || cred.Groups[0] != 27 || cred.Groups[1] != 44 {
			t.Fatalf("expected deep-copied Groups [27 44], got %v", cred.Groups)
		}

		if _, _, err := resolveIsolatedCredentialSpec(
			identity.CredentialSpec{UID: -1},
			identity.CredentialSpec{},
			false, true, 0, 0,
		); err == nil {
			t.Fatal("expected error for negative UID")
		}
	})

	t.Run("virtual_non_root_user_mode_warns_without_host_lookup", func(t *testing.T) {
		cred, warn, err := resolveIsolatedCredentialSpec(
			identity.CredentialSpec{User: "nonexistent-host-user-xyz"},
			identity.CredentialSpec{},
			false, true, 1000, 1000,
		)
		if err != nil {
			t.Fatalf("non-root virtual user mode must not fail on host lookup, got err=%v", err)
		}
		if cred != nil {
			t.Fatalf("expected nil cred for non-root downgrade, got %+v", cred)
		}
		if warn == "" || !strings.Contains(warn, "cannot switch to nonexistent-host-user-xyz") {
			t.Fatalf("expected non-empty warning mentioning target user, got %q", warn)
		}
	})

	t.Run("virtual_non_root_uid_mode_same_identity_no_warn_other_warns", func(t *testing.T) {
		cred, warn, err := resolveIsolatedCredentialSpec(
			identity.CredentialSpec{UID: 1000, GID: 1000},
			identity.CredentialSpec{},
			false, true, 1000, 1000,
		)
		if err != nil || warn != "" || cred != nil {
			t.Fatalf("same uid/gid got cred=%+v warn=%q err=%v, want nil/empty/nil", cred, warn, err)
		}

		credOther, warnOther, errOther := resolveIsolatedCredentialSpec(
			identity.CredentialSpec{UID: 2000},
			identity.CredentialSpec{},
			false, true, 1000, 1000,
		)
		if errOther != nil || credOther != nil || warnOther == "" {
			t.Fatalf("other uid got cred=%+v warn=%q err=%v, want nil/non-empty/nil", credOther, warnOther, errOther)
		}

		// UID 相同但附带补充组时，非 root 无法 setgroups，应宽松告警降级而非交由 nsenter 硬报错
		credGrp, warnGrp, errGrp := resolveIsolatedCredentialSpec(
			identity.CredentialSpec{UID: 1000, GID: 1000, Groups: []int{27}},
			identity.CredentialSpec{},
			false, true, 1000, 1000,
		)
		if errGrp != nil || credGrp != nil || warnGrp == "" {
			t.Fatalf("same uid with groups got cred=%+v warn=%q err=%v, want nil/non-empty/nil", credGrp, warnGrp, errGrp)
		}
	})

	t.Run("pure_mounts_same_identity_returns_nil", func(t *testing.T) {
		credRoot, warnRoot, errRoot := resolveIsolatedCredentialSpec(
			identity.CredentialSpec{User: "root"},
			identity.CredentialSpec{},
			false, false, 0, 0,
		)
		if errRoot != nil || warnRoot != "" || credRoot != nil {
			t.Fatalf("pure mounts root->root got cred=%+v warn=%q err=%v, want nil/empty/nil", credRoot, warnRoot, errRoot)
		}

		credUID, warnUID, errUID := resolveIsolatedCredentialSpec(
			identity.CredentialSpec{UID: 1000, GID: 1000},
			identity.CredentialSpec{},
			false, false, 1000, 1000,
		)
		if errUID != nil || warnUID != "" || credUID != nil {
			t.Fatalf("pure mounts same uid/gid got cred=%+v warn=%q err=%v, want nil/empty/nil", credUID, warnUID, errUID)
		}
	})

	t.Run("pure_mounts_root_with_nonzero_group_not_swallowed_by_IsEmpty", func(t *testing.T) {
		cred, warn, err := resolveIsolatedCredentialSpec(
			identity.CredentialSpec{},
			identity.CredentialSpec{User: "root", Group: nonZeroGroup},
			true, false, 0, 0,
		)
		if err != nil || warn != "" {
			t.Fatalf("unexpected err=%v warn=%q", err, warn)
		}
		if cred == nil {
			t.Fatal("expected non-nil CredentialSpec when root switches primary group")
		}
		if cred.IsEmpty() {
			t.Fatalf("CredentialSpec %+v must not report IsEmpty()==true", cred)
		}
		if cred.User != "root" || cred.Group != nonZeroGroup {
			t.Fatalf("cred = %+v, want User=root Group=%s", cred, nonZeroGroup)
		}
	})

	t.Run("pure_mounts_nonexistent_host_user_errors_and_non_root_warns", func(t *testing.T) {
		if _, _, err := resolveIsolatedCredentialSpec(
			identity.CredentialSpec{User: "nonexistent-host-user-mounts-xyz"},
			identity.CredentialSpec{},
			false, false, 0, 0,
		); err == nil {
			t.Fatal("expected error for nonexistent host user in pure mounts mode")
		}

		cred, warn, err := resolveIsolatedCredentialSpec(
			identity.CredentialSpec{User: "root"},
			identity.CredentialSpec{},
			false, false, 1000, 1000,
		)
		if err != nil || cred != nil || warn == "" {
			t.Fatalf("pure mounts non-root switch to root got cred=%+v warn=%q err=%v, want nil/non-empty/nil", cred, warn, err)
		}

		// 纯 mounts 下非 root 仅改 gid 也应宽松降级告警，避免 nsenter.applyCredential 硬报错
		credGid, warnGid, errGid := resolveIsolatedCredentialSpec(
			identity.CredentialSpec{UID: 1000, GID: 2000},
			identity.CredentialSpec{},
			false, false, 1000, 1000,
		)
		if errGid != nil || credGid != nil || warnGid == "" {
			t.Fatalf("pure mounts non-root switch gid got cred=%+v warn=%q err=%v, want nil/non-empty/nil", credGid, warnGid, errGid)
		}
	})
}
