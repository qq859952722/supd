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
