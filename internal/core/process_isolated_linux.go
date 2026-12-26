//go:build linux

package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	supderr "github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/nsenter"
)

func isBenignPipeErr(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, syscall.EPIPE) || errors.Is(err, os.ErrClosed)
}

// StartIsolatedProcess 通过 /proc/self/exe __enter-ns + CLONE_NEWNS 启动隔离进程。
// extraFiles 排在规格管道之前，确保 fd_notify 保持 fd=3；spec 管道排在其后并在 Exec 前关闭。
func StartIsolatedProcess(name string, spec nsenter.IsolationSpec, extraFiles ...*os.File) (*Process, error) {
	if len(spec.Command) == 0 {
		return nil, fmt.Errorf("process %s: command is empty", name)
	}
	if !nsenter.CheckCapSysAdmin() {
		return nil, supderr.NewServiceError(supderr.ErrIsolationUnsupported,
			fmt.Sprintf("service %s requires CAP_SYS_ADMIN for mount namespace isolation; add cap_add: [SYS_ADMIN] in docker-compose.yml", name))
	}

	cmd, closeSpecRead, err := buildIsolatedCmd(context.Background(), spec, extraFiles...)
	if err != nil {
		return nil, fmt.Errorf("process %s: %w", name, err)
	}
	defer closeSpecRead()

	cmd.Stdin = nil
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("process %s: stdout pipe: %w", name, err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, fmt.Errorf("process %s: stderr pipe: %w", name, err)
	}
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW

	managedSpawnMu.RLock()
	if err := cmd.Start(); err != nil {
		managedSpawnMu.RUnlock()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		_ = stderrR.Close()
		_ = stderrW.Close()
		return nil, fmt.Errorf("process %s: start isolated failed: %w", name, err)
	}
	RegisterManagedPID(cmd.Process.Pid)
	managedSpawnMu.RUnlock()
	_ = stdoutW.Close()
	_ = stderrW.Close()

	displayCmd := make([]string, len(spec.Command))
	copy(displayCmd, spec.Command)

	ticks, _ := readProcStartTimeTicks(cmd.Process.Pid)
	return &Process{
		name:           name,
		cmd:            cmd,
		displayCommand: displayCmd,
		pid:            cmd.Process.Pid,
		pgid:           cmd.Process.Pid,
		mountNSInode:   readMountNSInode(cmd.Process.Pid),
		startTime:      time.Now(),
		startTimeTicks: ticks,
		done:           make(chan struct{}),
		stdout:         stdoutR,
		stderr:         stderrR,
	}, nil
}

// BuildIsolatedCommandContext 构造受 context 超时控制的隔离命令，供 readiness script 与 CLI shell 复用。
// 调用方必须在命令启动后或结束时调用返回的 cleanup 函数释放管道读端。
func BuildIsolatedCommandContext(ctx context.Context, spec nsenter.IsolationSpec, extraFiles ...*os.File) (*exec.Cmd, func(), error) {
	if len(spec.Command) == 0 {
		return nil, func() {}, fmt.Errorf("isolated command is empty")
	}
	if !nsenter.CheckCapSysAdmin() {
		return nil, func() {}, supderr.NewServiceError(supderr.ErrIsolationUnsupported,
			"mount namespace isolation requires CAP_SYS_ADMIN; add cap_add: [SYS_ADMIN] in docker-compose.yml")
	}
	return buildIsolatedCmd(ctx, spec, extraFiles...)
}

func buildIsolatedCmd(ctx context.Context, spec nsenter.IsolationSpec, extraFiles ...*os.File) (*exec.Cmd, func(), error) {
	payload, err := json.Marshal(&spec)
	if err != nil {
		return nil, func() {}, fmt.Errorf("marshal isolation spec: %w", err)
	}

	r, w, err := os.Pipe()
	if err != nil {
		return nil, func() {}, fmt.Errorf("create spec pipe: %w", err)
	}

	// 异步写入规格并关闭写端，避免规格超过内核管道缓冲时阻塞
	go func() {
		if _, werr := w.Write(payload); werr != nil && !isBenignPipeErr(werr) {
			slog.Debug("write isolation spec pipe failed", "error", werr)
		}
		_ = w.Close()
	}()

	// extraFiles 排在前（fd=3 为 fd_notify 保留），spec 读端排在其后
	allExtra := make([]*os.File, 0, len(extraFiles)+1)
	allExtra = append(allExtra, extraFiles...)
	allExtra = append(allExtra, r)
	specFD := 3 + len(extraFiles)

	var cmd *exec.Cmd
	if ctx != nil && ctx.Done() != nil {
		cmd = exec.CommandContext(ctx, "/proc/self/exe", nsenter.ReexecArg)
		if !spec.Interactive {
			// A-07-002 根治：与 exec.CommandContext 及 Setpgid:!spec.Interactive 严格成对绑定，
			// 杜绝调用方在非 CommandContext 的 Cmd 上赋 cmd.Cancel 导致 Start() 报错。
			cmd.Cancel = func() error {
				if cmd.Process != nil && cmd.Process.Pid > 0 {
					return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				}
				return nil
			}
		}
	} else {
		cmd = exec.Command("/proc/self/exe", nsenter.ReexecArg)
	}
	cmd.Env = []string{nsenter.EnvSpecFD + "=" + strconv.Itoa(specFD)}
	cmd.ExtraFiles = allExtra
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid:    !spec.Interactive,
		Cloneflags: syscall.CLONE_NEWNS,
	}

	closed := false
	cleanup := func() {
		if !closed {
			closed = true
			_ = r.Close()
		}
	}
	return cmd, cleanup, nil
}
