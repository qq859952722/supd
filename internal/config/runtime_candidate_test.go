package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// execLookPathForTest 通过 PATH 查找命令绝对路径。
func execLookPathForTest(name string) (string, error) {
	return exec.LookPath(name)
}

// lookupSharedObjectForTest 返回一个系统共享库的绝对路径（用于拒绝测试）。
// 必须挑选"无 PT_INTERP" 的普通 .so：glibc libc.so.6 带 INTERP 且可作为
// 程序执行，不适合作为拒绝样本。此处选用本机存在的普通动态库。
func lookupSharedObjectForTest() (string, error) {
	candidates := []string{
		"/opt/intel/oneapi/umf/1.1/lib/libumf.so.1.1.0",
		"/lib/x86_64-linux-gnu/libz.so.1",
		"/usr/lib/libz.so.1",
		"/lib/aarch64-linux-gnu/libz.so.1",
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c, nil
		}
	}
	return "", os.ErrNotExist
}

// mkShebang 在 dir 下创建名为 name 的 shebang 脚本并返回路径。
func mkShebang(t *testing.T, dir, name, content string, perm os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), perm); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	return p
}

// --- ClassifyRuntimeFile：文件系统层 ---

func TestClassifyRuntimeFile_Shebang(t *testing.T) {
	dir := t.TempDir()
	p := mkShebang(t, dir, "rt", "#!/bin/sh\necho hi\n", 0755)
	if err := ClassifyRuntimeFile(p); err != nil {
		t.Errorf("expected accept shebang, got %v", err)
	}
}

func TestClassifyRuntimeFile_EnvShebang(t *testing.T) {
	dir := t.TempDir()
	p := mkShebang(t, dir, "rt", "#!/usr/bin/env bash\necho hi\n", 0755)
	if err := ClassifyRuntimeFile(p); err != nil {
		t.Errorf("expected accept /usr/bin/env shebang, got %v", err)
	}
}

func TestClassifyRuntimeFile_ShebangWithFlag(t *testing.T) {
	dir := t.TempDir()
	p := mkShebang(t, dir, "rt", "#!/usr/bin/python3 -u\nprint(1)\n", 0755)
	if err := ClassifyRuntimeFile(p); err != nil {
		t.Errorf("expected accept shebang with flag, got %v", err)
	}
}

func TestClassifyRuntimeFile_CrlfShebang(t *testing.T) {
	dir := t.TempDir()
	p := mkShebang(t, dir, "rt", "#!/bin/sh\r\necho hi\r\n", 0755)
	if err := ClassifyRuntimeFile(p); err != nil {
		t.Errorf("expected accept CRLF shebang, got %v", err)
	}
}

func TestClassifyRuntimeFile_ExecutableRealBinary(t *testing.T) {
	// 用系统中真实存在的可执行 ELF 验证（在不依赖环境的情况下跳过）。
	p, err := execLookPathForTest("sh")
	if err != nil {
		t.Skipf("sh not found: %v", err)
	}
	if err := ClassifyRuntimeFile(p); err != nil {
		t.Errorf("expected accept real shell binary %q, got %v", p, err)
	}
}

// --- ClassifyRuntimeFile：拒绝路径 ---

func TestClassifyRuntimeFile_NotExecutable(t *testing.T) {
	dir := t.TempDir()
	p := mkShebang(t, dir, "rt", "#!/bin/sh\necho hi\n", 0644)
	if err := ClassifyRuntimeFile(p); err == nil {
		t.Error("expected reject non-executable, got nil")
	}
}

func TestClassifyRuntimeFile_NoShebangText(t *testing.T) {
	dir := t.TempDir()
	p := mkShebang(t, dir, "rt", "just plain text, no shebang\n", 0755)
	if err := ClassifyRuntimeFile(p); err == nil {
		t.Error("expected reject plain text, got nil")
	}
}

func TestClassifyRuntimeFile_Wasm(t *testing.T) {
	dir := t.TempDir()
	p := mkShebang(t, dir, "rt", "\x00asm\x01\x00\x00\x00", 0755)
	if err := ClassifyRuntimeFile(p); err == nil {
		t.Error("expected reject wasm, got nil")
	}
}

func TestClassifyRuntimeFile_WasmExecutable(t *testing.T) {
	dir := t.TempDir()
	p := mkShebang(t, dir, "rt", "fake wasm\n", 0755)
	// 非 ELF、非 shebang（第一字节 f 非 #）→ 拒绝
	if err := ClassifyRuntimeFile(p); err == nil {
		t.Error("expected reject fake wasm text, got nil")
	}
}

func TestClassifyRuntimeFile_Directory(t *testing.T) {
	dir := t.TempDir()
	if err := ClassifyRuntimeFile(dir); err == nil {
		t.Error("expected reject directory, got nil")
	}
}

func TestClassifyRuntimeFile_Missing(t *testing.T) {
	if err := ClassifyRuntimeFile(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Error("expected reject missing file, got nil")
	}
}

func TestClassifyRuntimeFile_SecondLineShebang(t *testing.T) {
	// 第一字节不是 # → 拒绝（第二行才出现 #! 不算）。
	dir := t.TempDir()
	p := mkShebang(t, dir, "rt", "\nt#!/bin/sh\necho hi\n", 0755)
	if err := ClassifyRuntimeFile(p); err == nil {
		t.Error("expected reject shebang not at first byte, got nil")
	}
}

func TestClassifyRuntimeFile_EmptyInterp(t *testing.T) {
	dir := t.TempDir()
	p := mkShebang(t, dir, "rt", "#!\n", 0755)
	if err := ClassifyRuntimeFile(p); err == nil {
		t.Error("expected reject empty interpreter, got nil")
	}
}

func TestClassifyRuntimeFile_ShebangOnlyWhitespace(t *testing.T) {
	dir := t.TempDir()
	p := mkShebang(t, dir, "rt", "#!   \n", 0755)
	if err := ClassifyRuntimeFile(p); err == nil {
		t.Error("expected reject whitespace-only interpreter, got nil")
	}
}

func TestClassifyRuntimeFile_ShebangTooLong(t *testing.T) {
	dir := t.TempDir()
	interp := "#!" + strings.Repeat("x", MaxShebangLineLen+10) + "\n"
	p := mkShebang(t, dir, "rt", interp, 0755)
	if err := ClassifyRuntimeFile(p); err == nil {
		t.Error("expected reject over-long shebang, got nil")
	}
}

func TestClassifyRuntimeFile_ShebangNullByte(t *testing.T) {
	dir := t.TempDir()
	p := mkShebang(t, dir, "rt", "#!/bin/sh\x00\necho hi\n", 0755)
	if err := ClassifyRuntimeFile(p); err == nil {
		t.Error("expected reject shebang with NUL, got nil")
	}
}

// --- 上传层内容分类 ---

func TestClassifyRuntimeContent_Basic(t *testing.T) {
	cases := []struct {
		name    string
		data    string
		wantNil bool
	}{
		{"shebang", "#!/bin/sh\n", true},
		{"env shebang", "#!/usr/bin/env python3\n", true},
		{"plain text", "hello world\n", false},
		{"wasm", "\x00asm\x01\x00\x00\x00", false},
		{"empty", "", false},
		{"second line shebang", "\n#!/bin/sh\n", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := classifyRuntimeContent("", []byte(c.data))
			if (err == nil) != c.wantNil {
				t.Errorf("wantNil=%v, got err=%v", c.wantNil, err)
			}
		})
	}
}

// --- symlink 处理 ---

func TestClassifyRuntimeFile_FileSymlink(t *testing.T) {
	dir := t.TempDir()
	target := mkShebang(t, dir, "target", "#!/bin/sh\necho hi\n", 0755)
	link := filepath.Join(dir, "rt")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if err := ClassifyRuntimeFile(link); err != nil {
		t.Errorf("expected accept file symlink, got %v", err)
	}
}

func TestClassifyRuntimeFile_DirSymlink(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "rt")
	if err := os.Symlink(sub, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if err := ClassifyRuntimeFile(link); err == nil {
		t.Error("expected reject dir symlink, got nil")
	}
}

func TestClassifyRuntimeFile_BrokenSymlink(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "rt")
	if err := os.Symlink(filepath.Join(dir, "nonexistent"), link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if err := ClassifyRuntimeFile(link); err == nil {
		t.Error("expected reject broken symlink, got nil")
	}
}

// --- shared object / ET_DYN ---

func TestClassifyRuntimeFile_SharedObject(t *testing.T) {
	// 用系统存在的共享库验证（找不到则跳过）。
	lib, err := lookupSharedObjectForTest()
	if err != nil {
		t.Skipf("no shared object found: %v", err)
	}
	if err := ClassifyRuntimeFile(lib); err == nil {
		t.Errorf("expected reject shared object %q, got nil", lib)
	}
}

func TestClassifyRuntimeFile_SharedObjectRenamed(t *testing.T) {
	// 共享库即使改名无扩展名也应被拒绝（不依赖文件名）。
	lib, err := lookupSharedObjectForTest()
	if err != nil {
		t.Skipf("no shared object found: %v", err)
	}
	data, err := os.ReadFile(lib)
	if err != nil {
		t.Fatalf("read %s: %v", lib, err)
	}
	dir := t.TempDir()
	renamed := filepath.Join(dir, "rt")
	if err := os.WriteFile(renamed, data, 0755); err != nil {
		t.Fatal(err)
	}
	if err := ClassifyRuntimeFile(renamed); err == nil {
		t.Error("expected reject renamed shared object, got nil")
	}
}

// TestClassifyRuntimeUpload_SharedObjectAndShebang_A1202 验证 A-12-02：
// ELF 分支拦截 *.so / *.so.*，同 ELF 合法名称放行；名为 legit.so 的 shebang 脚本不被误拒。
func TestClassifyRuntimeUpload_SharedObjectAndShebang_A1202(t *testing.T) {
	shBin, err := execLookPathForTest("sh")
	if err != nil {
		t.Skip("sh binary not found")
	}
	elfData, err := os.ReadFile(shBin)
	if err != nil {
		t.Fatalf("read %s: %v", shBin, err)
	}
	if err := ClassifyRuntimeUpload("libc.so.6", elfData); err == nil {
		t.Error("expected ClassifyRuntimeUpload to reject ELF named libc.so.6")
	}
	if err := ClassifyRuntimeUpload("libfoo.so", elfData); err == nil {
		t.Error("expected ClassifyRuntimeUpload to reject ELF named libfoo.so")
	}
	if err := ClassifyRuntimeUpload("my-rt", elfData); err != nil {
		t.Errorf("expected ClassifyRuntimeUpload to accept ELF named my-rt, got %v", err)
	}
	if err := ClassifyRuntimeUpload("legit.so", []byte("#!/bin/sh\necho ok\n")); err != nil {
		t.Errorf("expected ClassifyRuntimeUpload to accept shebang named legit.so, got %v", err)
	}
}
