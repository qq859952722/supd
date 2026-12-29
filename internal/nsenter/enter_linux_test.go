//go:build linux

package nsenter

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/supdorg/supd/internal/identity"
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

func TestCheckCapSysAdmin_DoesNotPanic(t *testing.T) {
	_ = CheckCapSysAdmin()
}

func TestReadSpecFromEnv_C04(t *testing.T) {
	t.Run("missing env", func(t *testing.T) {
		t.Setenv(EnvSpecFD, "")
		if _, err := readSpecFromEnv(); err == nil {
			t.Fatal("expected error when EnvSpecFD is empty")
		}
	})

	t.Run("invalid fd string", func(t *testing.T) {
		t.Setenv(EnvSpecFD, "not-a-number")
		if _, err := readSpecFromEnv(); err == nil {
			t.Fatal("expected error for invalid fd string")
		}
	})

	t.Run("valid spec via pipe", func(t *testing.T) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		want := IsolationSpec{
			Command: []string{"/bin/echo", "hi"},
			Workdir: "/opt/demo",
		}
		data, _ := json.Marshal(want)
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
		_ = w.Close()

		t.Setenv(EnvSpecFD, strconv.Itoa(int(r.Fd())))
		got, err := readSpecFromEnv()
		if err != nil {
			t.Fatalf("readSpecFromEnv failed: %v", err)
		}
		if !reflect.DeepEqual(got.Command, want.Command) || got.Workdir != want.Workdir {
			t.Fatalf("spec mismatch: got %+v, want %+v", got, want)
		}
		if os.Getenv(EnvSpecFD) != "" {
			t.Errorf("expected %s to be unset after read", EnvSpecFD)
		}
	})

	t.Run("corrupt json via pipe", func(t *testing.T) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte("{bad-json"))
		_ = w.Close()

		t.Setenv(EnvSpecFD, strconv.Itoa(int(r.Fd())))
		if _, err := readSpecFromEnv(); err == nil {
			t.Fatal("expected error for corrupt JSON")
		}
	})
}

func TestSecureJoinInRoot_C04(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "opt", "svc"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0755); err != nil {
		t.Fatal(err)
	}
	// 绝对符号链接指向 /etc，应被限制在 root/etc 而非宿主机 /etc
	if err := os.Symlink("/etc", filepath.Join(root, "opt", "abs-link")); err != nil {
		t.Fatal(err)
	}
	// 相对符号链接指向 ../etc
	if err := os.Symlink("../etc", filepath.Join(root, "opt", "rel-link")); err != nil {
		t.Fatal(err)
	}
	// 循环符号链接
	if err := os.Symlink("loop-b", filepath.Join(root, "loop-a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("loop-a", filepath.Join(root, "loop-b")); err != nil {
		t.Fatal(err)
	}

	got, err := secureJoinInRoot(root, "/opt/svc/data")
	if err != nil || got != filepath.Join(root, "opt", "svc", "data") {
		t.Fatalf("normal join = (%q, %v)", got, err)
	}

	got, err = secureJoinInRoot(root, "/opt/../../../etc/passwd")
	if err != nil || got != filepath.Join(root, "etc", "passwd") {
		t.Fatalf("dotdot clamp = (%q, %v)", got, err)
	}

	got, err = secureJoinInRoot(root, "/opt/abs-link/hosts")
	if err != nil || got != filepath.Join(root, "etc", "hosts") {
		t.Fatalf("abs symlink confinement = (%q, %v)", got, err)
	}

	got, err = secureJoinInRoot(root, "/opt/rel-link/hosts")
	if err != nil || got != filepath.Join(root, "etc", "hosts") {
		t.Fatalf("rel symlink confinement = (%q, %v)", got, err)
	}

	if _, err := secureJoinInRoot(root, "/loop-a"); err == nil || !strings.Contains(err.Error(), "symlink loop") {
		t.Fatalf("expected symlink loop error, got %v", err)
	}
}

func TestEnsureMountTarget_C04(t *testing.T) {
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "src-dir")
	srcFile := filepath.Join(tmp, "src-file")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcFile, []byte("ok"), 0644); err != nil {
		t.Fatal(err)
	}

	dstDir := filepath.Join(tmp, "dst", "dir")
	if err := ensureMountTarget(srcDir, dstDir); err != nil {
		t.Fatalf("ensureMountTarget dir failed: %v", err)
	}
	if fi, err := os.Stat(dstDir); err != nil || !fi.IsDir() {
		t.Fatalf("expected dstDir to be directory, err=%v", err)
	}

	dstFile := filepath.Join(tmp, "dst", "nested", "file")
	if err := ensureMountTarget(srcFile, dstFile); err != nil {
		t.Fatalf("ensureMountTarget file failed: %v", err)
	}
	if fi, err := os.Stat(dstFile); err != nil || fi.IsDir() {
		t.Fatalf("expected dstFile to be regular file, err=%v", err)
	}

	if err := ensureMountTarget(filepath.Join(tmp, "nonexistent"), filepath.Join(tmp, "dst2")); err == nil {
		t.Fatal("expected error for nonexistent source")
	}
}

func TestIsVirtualFSTypeAndUnescapeMountInfoPath_C04(t *testing.T) {
	if !isVirtualFSType("/proc") {
		t.Errorf("expected /proc to be virtual fs")
	}
	if !isVirtualFSType("/sys") {
		t.Errorf("expected /sys to be virtual fs")
	}
	if isVirtualFSType("/nonexistent-supd-vfs-path-xyz") {
		t.Errorf("expected nonexistent path to return false")
	}

	if got := unescapeMountInfoPath(`/mnt/my\040dir/a\011b\134c`); got != "/mnt/my dir/a\tb\\c" {
		t.Fatalf("unescapeMountInfoPath() = %q", got)
	}
	if got := unescapeMountInfoPath("/plain/path"); got != "/plain/path" {
		t.Fatalf("unescapeMountInfoPath plain = %q", got)
	}

	subs := listSubmounts("/")
	if len(subs) == 0 {
		t.Fatal("expected listSubmounts(\"/\") to return mounts on Linux")
	}
	if empty := listSubmounts("/nonexistent-supd-mount-path-xyz"); len(empty) != 0 {
		t.Fatalf("expected empty submounts for nonexistent path, got %v", empty)
	}
}

func TestApplyCredentialAndResolveExecBinary_C04(t *testing.T) {
	// 与当前有效 uid/gid 相同且无 groups 时应直接成功返回
	curSpec := identity.CredentialSpec{
		UID: os.Geteuid(),
		GID: os.Getegid(),
	}
	if err := applyCredential(curSpec); err != nil {
		t.Fatalf("applyCredential(current uid/gid) failed: %v", err)
	}

	// 非 root 时切换到其他 uid 必须被拒绝
	if os.Getuid() != 0 {
		otherSpec := identity.CredentialSpec{
			UID: os.Geteuid() + 1,
			GID: os.Getegid(),
		}
		if err := applyCredential(otherSpec); err == nil {
			t.Fatal("expected non-root applyCredential to other uid to fail")
		}
	}

	// resolveExecBinary: 含 / 直接返回；裸名按 PATH 查找可执行文件
	if got, err := resolveExecBinary("/bin/sh", nil); err != nil || got != "/bin/sh" {
		t.Fatalf("resolveExecBinary abs = (%q, %v)", got, err)
	}
	binDir := t.TempDir()
	execFile := filepath.Join(binDir, "my-tool")
	nonExec := filepath.Join(binDir, "not-exec")
	if err := os.WriteFile(execFile, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nonExec, []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	got, err := resolveExecBinary("my-tool", []string{"PATH=" + binDir})
	if err != nil || got != execFile {
		t.Fatalf("resolveExecBinary PATH = (%q, %v), want %q", got, err, execFile)
	}
	if _, err := resolveExecBinary("not-exec", []string{"PATH=" + binDir}); err == nil {
		t.Fatal("expected non-executable file to be skipped")
	}
	if _, err := resolveExecBinary("no-such-binary-xyz", []string{"PATH=" + binDir}); err == nil {
		t.Fatal("expected missing binary to fail")
	}
}

// TestResolveExecBinary_DuplicatePATHLastWins_A1101 验证 A-11-01：
// 环境变量含多个 PATH= 条目时，resolveExecBinary 必须按 last-wins 语义查找（与 dedupEnvLastWins / os/exec 一致）。
func TestResolveExecBinary_DuplicatePATHLastWins_A1101(t *testing.T) {
	dirOld := t.TempDir()
	dirNew := t.TempDir()
	oldBin := filepath.Join(dirOld, "dup-tool")
	newBin := filepath.Join(dirNew, "dup-tool")
	if err := os.WriteFile(oldBin, []byte("#!/bin/sh\necho old\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newBin, []byte("#!/bin/sh\necho new\n"), 0755); err != nil {
		t.Fatal(err)
	}

	got, err := resolveExecBinary("dup-tool", []string{
		"PATH=" + dirOld,
		"FOO=bar",
		"PATH=" + dirNew,
	})
	if err != nil {
		t.Fatalf("resolveExecBinary failed: %v", err)
	}
	if got != newBin {
		t.Fatalf("resolveExecBinary = %q, want last-wins %q (not %q)", got, newBin, oldBin)
	}

	// 最后一个 PATH= 为空时应回退默认系统 PATH，而非命中被覆盖的旧 dirOld
	if gotEmpty, err := resolveExecBinary("dup-tool", []string{"PATH=" + dirOld, "PATH="}); err == nil {
		t.Fatalf("expected dup-tool not found after empty PATH override, got %q", gotEmpty)
	}
}

// TestSetupVirtualSystemRoot_RejectsForbiddenAndBrokenRootFS_H0601 验证 nsenter 终审落点（Sink）：
// 在触发任何 unix.Mount 内核操作之前，Fail-Closed 拒绝核心目录禁区、危险软链、父目录软链、断链、非目录及缺失路径。
func TestSetupVirtualSystemRoot_RejectsForbiddenAndBrokenRootFS_H0601(t *testing.T) {
	tmp := t.TempDir()

	leafEtc := filepath.Join(tmp, "leaf-etc")
	if err := os.Symlink("/etc", leafEtc); err != nil {
		t.Fatal(err)
	}
	parentEtc := filepath.Join(tmp, "parent-etc")
	if err := os.Symlink("/etc", parentEtc); err != nil {
		t.Fatal(err)
	}
	brokenLink := filepath.Join(tmp, "broken-rootfs")
	if err := os.Symlink(filepath.Join(tmp, "does-not-exist"), brokenLink); err != nil {
		t.Fatal(err)
	}
	regFile := filepath.Join(tmp, "reg-file")
	if err := os.WriteFile(regFile, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		rootfs string
	}{
		{"empty", ""},
		{"direct_root", "/"},
		{"direct_etc", "/etc"},
		{"direct_proc", "/proc"},
		{"leaf_symlink_etc", leafEtc},
		{"parent_symlink_etc", filepath.Join(parentEtc, "rootfs")},
		{"broken_symlink", brokenLink},
		{"regular_file", regFile},
		{"missing_dir", filepath.Join(tmp, "missing-rootfs")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := setupVirtualSystemRoot(&IsolationSpec{RootFS: tc.rootfs})
			if err == nil {
				t.Fatalf("setupVirtualSystemRoot(%q) = nil, want error", tc.rootfs)
			}
			if !strings.Contains(err.Error(), "invalid rootfs") {
				t.Fatalf("setupVirtualSystemRoot(%q) err = %v, want rejection before mount ('invalid rootfs')", tc.rootfs, err)
			}
		})
	}
}
