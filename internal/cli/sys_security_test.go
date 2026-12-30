package cli

import (
	"archive/tar"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/supdorg/supd/internal/config"
)

// TestRunSysClone_RejectsForbiddenRootFS_H0601 验证离线 CLI supd sys clone
// 拦截指向核心目录或断链的源 rootfs 软链，且不残留目标目录。
func TestRunSysClone_RejectsForbiddenRootFS_H0601(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target string
	}{
		{"symlink_etc", "/etc"},
		{"broken_symlink", "/nonexistent-supd-h0601-target"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wd := t.TempDir()
			srcDir := filepath.Join(wd, "systems", "evil")
			if err := os.MkdirAll(srcDir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(srcDir, "system.yaml"), []byte("name: evil\n"), 0644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(tc.target, filepath.Join(srcDir, "rootfs")); err != nil {
				t.Fatal(err)
			}

			origWorkDir := workDir
			t.Cleanup(func() { workDir = origWorkDir })
			workDir = wd

			if err := runSysClone(nil, []string{"evil", "cloned"}); err == nil {
				t.Fatalf("runSysClone succeeded for %s, want error", tc.name)
			}
			dstDir := filepath.Join(wd, "systems", "cloned")
			if _, err := os.Lstat(dstDir); !os.IsNotExist(err) {
				t.Fatalf("expected target dir %q not to exist after rejected clone, lstat err=%v", dstDir, err)
			}
		})
	}
}

// TestBuildSysShellSpec_RejectsForbiddenRootFS_H0601 验证 supd sys shell 入口预检：
// 拒绝指向核心目录的叶软链、父目录软链和断链，合法 rootfs 返回规范化 IsolationSpec。
func TestBuildSysShellSpec_RejectsForbiddenRootFS_H0601(t *testing.T) {
	t.Run("valid_rootfs_builds_spec", func(t *testing.T) {
		wd := t.TempDir()
		sysDir := filepath.Join(wd, "systems", "deb12")
		rootfsDir := filepath.Join(sysDir, "rootfs")
		if err := os.MkdirAll(filepath.Join(rootfsDir, "root"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sysDir, "system.yaml"), []byte("name: deb12\n"), 0644); err != nil {
			t.Fatal(err)
		}

		spec, err := buildSysShellSpec(wd, "deb12")
		if err != nil {
			t.Fatalf("buildSysShellSpec valid failed: %v", err)
		}
		wantRoot, _ := filepath.EvalSymlinks(rootfsDir)
		if spec.RootFS != wantRoot {
			t.Fatalf("spec.RootFS = %q, want %q", spec.RootFS, wantRoot)
		}
		if spec.ReadOnlyRoot || !spec.Interactive || spec.Workdir != "/root" {
			t.Fatalf("unexpected spec: %+v", spec)
		}
	})

	for _, tc := range []struct {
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			wd := t.TempDir()
			sysDir := filepath.Join(wd, "systems", "evil")
			if err := os.MkdirAll(filepath.Dir(sysDir), 0755); err != nil {
				t.Fatal(err)
			}
			tc.setupSys(t, sysDir)

			_, err := buildSysShellSpec(wd, "evil")
			if err == nil {
				t.Fatalf("buildSysShellSpec succeeded for %s, want error", tc.name)
			}
			if !errors.Is(err, config.ErrInvalidRootFS) {
				t.Fatalf("buildSysShellSpec(%s) err = %v, want wrapped ErrInvalidRootFS", tc.name, err)
			}
		})
	}
}

// TestRunSysImport_RejectsForbiddenSystemsSymlink_H0601 验证离线 CLI supd sys import
// 当 systems/ 目录本身被软链指向核心目录禁区时，在 MkdirAll 前即 Fail-Closed 拦截。
func TestRunSysImport_RejectsForbiddenSystemsSymlink_H0601(t *testing.T) {
	wd := t.TempDir()
	if err := os.Symlink("/etc", filepath.Join(wd, "systems")); err != nil {
		t.Fatal(err)
	}
	dummyArchive := filepath.Join(wd, "dummy.tar")
	if err := os.WriteFile(dummyArchive, []byte("not-used"), 0644); err != nil {
		t.Fatal(err)
	}

	origWorkDir := workDir
	t.Cleanup(func() { workDir = origWorkDir })
	workDir = wd

	err := runSysImport(nil, []string{"demo-import-h0601", dummyArchive})
	if err == nil {
		t.Fatal("runSysImport succeeded when systems/ points to /etc, want error")
	}
	if !errors.Is(err, config.ErrInvalidRootFS) {
		t.Fatalf("runSysImport err = %v, want wrapped ErrInvalidRootFS", err)
	}
}

// TestRunSysImport_RealTarArchive_H0601 覆盖真实 tar 归档走完 runSysImport 全链路
// （含解压后 ValidateRootFSSymlink 复验与 system.yaml 写入），以及逃逸 tar 失败后清理 sysDir。
func TestRunSysImport_RealTarArchive_H0601(t *testing.T) {
	writeTar := func(t *testing.T, dst string, entries []struct {
		hdr  *tar.Header
		body string
	}) {
		t.Helper()
		f, err := os.Create(dst)
		if err != nil {
			t.Fatal(err)
		}
		tw := tar.NewWriter(f)
		for _, e := range entries {
			if err := tw.WriteHeader(e.hdr); err != nil {
				t.Fatal(err)
			}
			if e.body != "" {
				if _, err := tw.Write([]byte(e.body)); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("valid_tar_succeeds", func(t *testing.T) {
		wd := t.TempDir()
		tarPath := filepath.Join(wd, "good.tar")
		writeTar(t, tarPath, []struct {
			hdr  *tar.Header
			body string
		}{
			{hdr: &tar.Header{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0755}},
			{hdr: &tar.Header{Name: "etc/os-release", Typeflag: tar.TypeReg, Mode: 0644, Size: int64(len("ID=alpine\n"))}, body: "ID=alpine\n"},
		})

		origWorkDir := workDir
		origDesc := sysImportDesc
		t.Cleanup(func() {
			workDir = origWorkDir
			sysImportDesc = origDesc
		})
		workDir = wd
		sysImportDesc = "h0601-test"

		if err := runSysImport(nil, []string{"alpine-ok", tarPath}); err != nil {
			t.Fatalf("runSysImport valid tar failed: %v", err)
		}
		if _, err := os.Stat(filepath.Join(wd, "systems", "alpine-ok", "system.yaml")); err != nil {
			t.Fatalf("expected system.yaml to be created: %v", err)
		}
		if _, err := os.Stat(filepath.Join(wd, "systems", "alpine-ok", "rootfs", "etc", "os-release")); err != nil {
			t.Fatalf("expected extracted file in rootfs: %v", err)
		}
	})

	t.Run("escaping_tar_rejected_and_cleaned", func(t *testing.T) {
		wd := t.TempDir()
		tarPath := filepath.Join(wd, "evil.tar")
		writeTar(t, tarPath, []struct {
			hdr  *tar.Header
			body string
		}{
			{hdr: &tar.Header{Name: "escape", Typeflag: tar.TypeSymlink, Linkname: "/etc"}},
			{hdr: &tar.Header{Name: "escape/pwn", Typeflag: tar.TypeReg, Mode: 0644, Size: 3}, body: "bad"},
		})

		origWorkDir := workDir
		t.Cleanup(func() { workDir = origWorkDir })
		workDir = wd

		if err := runSysImport(nil, []string{"alpine-evil", tarPath}); err == nil {
			t.Fatal("expected escaping tar to be rejected")
		}
		if _, err := os.Lstat(filepath.Join(wd, "systems", "alpine-evil")); !os.IsNotExist(err) {
			t.Fatalf("expected failed import dir to be cleaned up, lstat err=%v", err)
		}
	})
}

// TestRunSysImportAndClone_RejectNameOver64Chars_K0501 验证 K-05-01：
// 离线 CLI supd sys import / clone 统一拒绝超过 64 字符的虚拟系统名。
func TestRunSysImportAndClone_RejectNameOver64Chars_K0501(t *testing.T) {
	longName := "a" + strings.Repeat("b", 64) // 65 chars
	if err := runSysImport(nil, []string{longName, "/nonexistent.tar"}); err == nil || !strings.Contains(err.Error(), "64") {
		t.Fatalf("runSysImport(65 chars) err = %v, want 64-char limit error", err)
	}
	if err := runSysClone(nil, []string{"src", longName}); err == nil || !strings.Contains(err.Error(), "64") {
		t.Fatalf("runSysClone(dst 65 chars) err = %v, want 64-char limit error", err)
	}
	if err := runSysClone(nil, []string{longName, "dst"}); err == nil || !strings.Contains(err.Error(), "64") {
		t.Fatalf("runSysClone(src 65 chars) err = %v, want 64-char limit error", err)
	}
	if err := runSysShell(nil, []string{longName}); err == nil || !strings.Contains(err.Error(), "64") {
		t.Fatalf("runSysShell(65 chars) err = %v, want 64-char limit error", err)
	}
}
