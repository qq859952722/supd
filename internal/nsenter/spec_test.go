//go:build linux

package nsenter

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecureJoinInRoot_ConfinesAbsoluteSymlink(t *testing.T) {
	root := t.TempDir()
	// 创建指向宿主机 /etc/shadow 的恶意绝对符号链接
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/shadow", filepath.Join(root, "etc", "resolv.conf")); err != nil {
		t.Fatal(err)
	}

	got, err := secureJoinInRoot(root, "/etc/resolv.conf")
	if err != nil {
		t.Fatalf("secureJoinInRoot failed: %v", err)
	}
	want := filepath.Join(root, "etc", "shadow")
	if got != want {
		t.Fatalf("secureJoinInRoot got %q, want %q (must stay inside root)", got, want)
	}
	if !strings.HasPrefix(got, root+string(filepath.Separator)) {
		t.Fatalf("resolved path escaped rootfs: %q", got)
	}
}

func TestSecureJoinInRoot_DetectsSymlinkLoop(t *testing.T) {
	root := t.TempDir()
	_ = os.Symlink("/b", filepath.Join(root, "a"))
	_ = os.Symlink("/a", filepath.Join(root, "b"))
	if _, err := secureJoinInRoot(root, "/a"); err == nil {
		t.Fatalf("expected symlink loop error")
	}
}
