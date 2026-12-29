//go:build linux

package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"

	supderr "github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/nsenter"
)

func TestIsBenignPipeErr_C04(t *testing.T) {
	for _, err := range []error{io.EOF, syscall.EPIPE, os.ErrClosed} {
		if !isBenignPipeErr(err) {
			t.Errorf("expected %v to be benign pipe err", err)
		}
	}
	if isBenignPipeErr(nil) || isBenignPipeErr(syscall.EINVAL) {
		t.Errorf("unexpected benign classification")
	}
}

func TestIsolatedProcessGuards_C04(t *testing.T) {
	if _, err := StartIsolatedProcess("svc", nsenter.IsolationSpec{}); err == nil || !strings.Contains(err.Error(), "command is empty") {
		t.Fatalf("expected empty command error, got %v", err)
	}
	if _, cleanup, err := BuildIsolatedCommandContext(context.Background(), nsenter.IsolationSpec{}); err == nil || !strings.Contains(err.Error(), "empty") {
		cleanup()
		t.Fatalf("expected empty command error, got %v", err)
	}

	if !nsenter.CheckCapSysAdmin() {
		spec := nsenter.IsolationSpec{Command: []string{"/bin/true"}}
		var se *supderr.ServiceError
		if _, err := StartIsolatedProcess("svc", spec); err == nil || !errors.As(err, &se) || se.Code != supderr.ErrIsolationUnsupported {
			t.Fatalf("expected ErrIsolationUnsupported without CAP_SYS_ADMIN, got %v", err)
		}
		se = nil
		if _, cleanup, err := BuildIsolatedCommandContext(context.Background(), spec); err == nil || !errors.As(err, &se) || se.Code != supderr.ErrIsolationUnsupported {
			cleanup()
			t.Fatalf("expected ErrIsolationUnsupported without CAP_SYS_ADMIN, got %v", err)
		}
	}
}

func TestBuildIsolatedCmd_SpecPipeAndAttrs_C04(t *testing.T) {
	notifyR, notifyW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer notifyR.Close()
	defer notifyW.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	spec := nsenter.IsolationSpec{
		Command: []string{"/bin/echo", "hello"},
		Workdir: "/opt/demo",
	}
	cmd, closeSpec, err := buildIsolatedCmd(ctx, spec, notifyW)
	if err != nil {
		t.Fatalf("buildIsolatedCmd failed: %v", err)
	}
	defer closeSpec()

	if cmd.Path != "/proc/self/exe" || len(cmd.Args) < 2 || cmd.Args[1] != nsenter.ReexecArg {
		t.Fatalf("unexpected cmd: path=%q args=%v", cmd.Path, cmd.Args)
	}
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.Cloneflags&syscall.CLONE_NEWNS == 0 {
		t.Fatalf("expected CLONE_NEWNS in SysProcAttr, got %+v", cmd.SysProcAttr)
	}
	if !cmd.SysProcAttr.Setpgid {
		t.Fatal("expected Setpgid=true for non-interactive spec")
	}
	if cmd.Cancel == nil {
		t.Fatal("expected cmd.Cancel to be set when ctx is cancellable and non-interactive")
	}
	// extraFiles[0] = notifyW (fd=3), extraFiles[1] = spec pipe (fd=4)
	if len(cmd.ExtraFiles) != 2 {
		t.Fatalf("expected 2 ExtraFiles, got %d", len(cmd.ExtraFiles))
	}
	wantEnv := nsenter.EnvSpecFD + "=" + strconv.Itoa(4)
	foundEnv := false
	for _, kv := range cmd.Env {
		if kv == wantEnv {
			foundEnv = true
			break
		}
	}
	if !foundEnv {
		t.Fatalf("expected %q in cmd.Env", wantEnv)
	}
	// 从 spec 管道完整读回 JSON 验证
	raw, err := io.ReadAll(cmd.ExtraFiles[1])
	if err != nil {
		t.Fatalf("read spec pipe failed: %v", err)
	}
	var decoded nsenter.IsolationSpec
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal spec pipe failed: %v", err)
	}
	if len(decoded.Command) != 2 || decoded.Workdir != "/opt/demo" {
		t.Fatalf("decoded spec mismatch: %+v", decoded)
	}

	// Interactive 模式下不应设置 Setpgid；非可取消 ctx 时 cmd.Cancel 必须为 nil（防 Start() 报错）
	interactiveCmd, closeInt, err := buildIsolatedCmd(context.Background(), nsenter.IsolationSpec{
		Command:     []string{"/bin/sh"},
		Interactive: true,
	})
	if err != nil {
		t.Fatalf("buildIsolatedCmd interactive failed: %v", err)
	}
	defer closeInt()
	if interactiveCmd.SysProcAttr.Setpgid {
		t.Fatal("expected Setpgid=false for interactive spec")
	}
	if interactiveCmd.Cancel != nil {
		t.Fatal("expected cmd.Cancel=nil for non-cancellable context")
	}
}
