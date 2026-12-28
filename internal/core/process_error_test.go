package core

import (
	"errors"
	"testing"
)

// TestStartProcess_WorkdirVsExecutableSentinel 验证 workdir 不存在与可执行文件不存在
// 分别包装为不同哨兵错误，防止 API 层误将 workdir 缺失报为 executable not found（C-02-01）。
func TestStartProcess_WorkdirVsExecutableSentinel(t *testing.T) {
	_, err := StartProcess("bad-wd", []string{"/bin/true"}, nil, "/nonexistent/supd-workdir-check", nil)
	if err == nil {
		t.Fatal("expected error for nonexistent workdir")
	}
	if !errors.Is(err, ErrWorkdirNotFound) {
		t.Fatalf("expected ErrWorkdirNotFound, got: %v", err)
	}
	if errors.Is(err, ErrExecutableNotFound) {
		t.Fatalf("nonexistent workdir must NOT match ErrExecutableNotFound, got: %v", err)
	}

	_, err = StartProcess("bad-bin", []string{"/nonexistent/supd-binary-check"}, nil, t.TempDir(), nil)
	if err == nil {
		t.Fatal("expected error for nonexistent executable")
	}
	if !errors.Is(err, ErrExecutableNotFound) {
		t.Fatalf("expected ErrExecutableNotFound, got: %v", err)
	}
	if errors.Is(err, ErrWorkdirNotFound) {
		t.Fatalf("nonexistent executable must NOT match ErrWorkdirNotFound, got: %v", err)
	}
}
