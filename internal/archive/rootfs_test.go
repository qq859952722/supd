package archive

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildTestTarGz(t *testing.T, entries []struct {
	hdr  tar.Header
	body string
}) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "rootfs.tar.gz")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	for _, e := range entries {
		h := e.hdr
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(e.body))
			if h.Mode == 0 {
				h.Mode = 0644
			}
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExtractRootFSArchive_NormalAndDetectOS(t *testing.T) {
	arc := buildTestTarGz(t, []struct {
		hdr  tar.Header
		body string
	}{
		{hdr: tar.Header{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0755}},
		{hdr: tar.Header{Name: "etc/os-release", Typeflag: tar.TypeReg, Mode: 0644}, body: "ID=debian\nPRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\n"},
		{hdr: tar.Header{Name: "bin/sh", Typeflag: tar.TypeSymlink, Linkname: "/usr/bin/dash"}},
	})
	dest := filepath.Join(t.TempDir(), "rootfs")
	if err := os.MkdirAll(dest, 0755); err != nil {
		t.Fatal(err)
	}
	if err := ExtractRootFSArchive(arc, dest); err != nil {
		t.Fatalf("ExtractRootFSArchive failed: %v", err)
	}
	id, pretty := DetectRootFSOS(dest)
	if id != "debian" || !strings.Contains(pretty, "Debian") {
		t.Fatalf("DetectRootFSOS got (%q, %q)", id, pretty)
	}
}

func TestExtractRootFSArchive_RejectsSymlinkParentEscape(t *testing.T) {
	outside := t.TempDir()
	arc := buildTestTarGz(t, []struct {
		hdr  tar.Header
		body string
	}{
		{hdr: tar.Header{Name: "escape", Typeflag: tar.TypeSymlink, Linkname: outside}},
		{hdr: tar.Header{Name: "escape/pwned.txt", Typeflag: tar.TypeReg, Mode: 0644}, body: "evil"},
	})
	dest := filepath.Join(t.TempDir(), "rootfs")
	_ = os.MkdirAll(dest, 0755)
	if err := ExtractRootFSArchive(arc, dest); err == nil {
		t.Fatalf("expected symlink parent write escape to be rejected")
	}
	if _, err := os.Stat(filepath.Join(outside, "pwned.txt")); err == nil {
		t.Fatalf("escaped file was written outside rootfs!")
	}
}

func TestExtractRootFSArchive_RejectsHardlinkEscape(t *testing.T) {
	arc := buildTestTarGz(t, []struct {
		hdr  tar.Header
		body string
	}{
		{hdr: tar.Header{Name: "evil_link", Typeflag: tar.TypeLink, Linkname: "../../etc/passwd"}},
	})
	dest := filepath.Join(t.TempDir(), "rootfs")
	_ = os.MkdirAll(dest, 0755)
	if err := ExtractRootFSArchive(arc, dest); err == nil {
		t.Fatalf("expected hardlink escape to be rejected")
	}
}

func TestDetectRootFSOS_BlocksIntermediateSymlinkEscape_H0301(t *testing.T) {
	t.Run("etc_symlink_to_host_etc_blocked", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Symlink("/etc", filepath.Join(root, "etc")); err != nil {
			t.Fatal(err)
		}
		if id, pretty := DetectRootFSOS(root); id != "" || pretty != "" {
			t.Fatalf("etc -> /etc escaped to host: got (%q, %q), want (\"\", \"\")", id, pretty)
		}
	})

	t.Run("etc_symlink_to_outside_dir_blocked", func(t *testing.T) {
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "os-release"), []byte("ID=hostleak\nPRETTY_NAME=\"Host Leak OS\"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(root, "etc")); err != nil {
			t.Fatal(err)
		}
		if id, pretty := DetectRootFSOS(root); id != "" || pretty != "" {
			t.Fatalf("etc -> outside escaped: got (%q, %q), want (\"\", \"\")", id, pretty)
		}
	})

	t.Run("relative_parent_escape_blocked", func(t *testing.T) {
		parent := t.TempDir()
		outside := filepath.Join(parent, "outside")
		if err := os.MkdirAll(outside, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outside, "os-release"), []byte("ID=relleak\nPRETTY_NAME=\"Rel Leak\"\n"), 0644); err != nil {
			t.Fatal(err)
		}

		root1 := filepath.Join(parent, "a", "root1")
		if err := os.MkdirAll(root1, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../../outside", filepath.Join(root1, "etc")); err != nil {
			t.Fatal(err)
		}
		if id, pretty := DetectRootFSOS(root1); id != "" || pretty != "" {
			t.Fatalf("etc -> ../../outside escaped: got (%q, %q)", id, pretty)
		}

		root2 := filepath.Join(parent, "a", "b", "root2")
		if err := os.MkdirAll(filepath.Join(root2, "usr"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../../../../outside", filepath.Join(root2, "usr", "lib")); err != nil {
			t.Fatal(err)
		}
		if id, pretty := DetectRootFSOS(root2); id != "" || pretty != "" {
			t.Fatalf("usr/lib -> ../../../../outside escaped: got (%q, %q)", id, pretty)
		}
	})

	t.Run("symlink_cycle_blocked", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Symlink("a", filepath.Join(root, "etc")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("etc", filepath.Join(root, "a")); err != nil {
			t.Fatal(err)
		}
		if id, pretty := DetectRootFSOS(root); id != "" || pretty != "" {
			t.Fatalf("cyclic symlink got (%q, %q), want empty", id, pretty)
		}
	})

	t.Run("directory_os_release_rejected", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "etc", "os-release"), 0755); err != nil {
			t.Fatal(err)
		}
		if id, pretty := DetectRootFSOS(root); id != "" || pretty != "" {
			t.Fatalf("directory os-release got (%q, %q), want empty", id, pretty)
		}
	})

	t.Run("legitimate_relative_leaf_symlink", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "etc"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, "usr", "lib"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "usr", "lib", "os-release"), []byte("ID=debian\nPRETTY_NAME=\"Debian 12\"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../usr/lib/os-release", filepath.Join(root, "etc", "os-release")); err != nil {
			t.Fatal(err)
		}
		if id, pretty := DetectRootFSOS(root); id != "debian" || pretty != "Debian 12" {
			t.Fatalf("relative leaf symlink got (%q, %q), want (debian, Debian 12)", id, pretty)
		}
	})

	t.Run("legitimate_abs_leaf_symlink_confined_in_root", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "etc"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, "usr", "lib"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "usr", "lib", "os-release"), []byte("ID=wolfi\nPRETTY_NAME=\"Wolfi\"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/usr/lib/os-release", filepath.Join(root, "etc", "os-release")); err != nil {
			t.Fatal(err)
		}
		if id, pretty := DetectRootFSOS(root); id != "wolfi" || pretty != "Wolfi" {
			t.Fatalf("abs leaf symlink got (%q, %q), want (wolfi, Wolfi)", id, pretty)
		}
	})

	t.Run("legitimate_in_root_intermediate_symlink", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "real-etc"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "real-etc", "os-release"), []byte("ID=alpine\nPRETTY_NAME=\"Alpine Linux\"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("real-etc", filepath.Join(root, "etc")); err != nil {
			t.Fatal(err)
		}
		if id, pretty := DetectRootFSOS(root); id != "alpine" || pretty != "Alpine Linux" {
			t.Fatalf("in-root intermediate symlink got (%q, %q), want (alpine, Alpine Linux)", id, pretty)
		}
	})
}
