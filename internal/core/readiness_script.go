package core

import (
	"context"
	"fmt"
	"os/exec"
	"syscall"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/nsenter"
)

// scriptChecker script类型readiness检查
// REQ-F-009: 执行校验脚本，exit 0判定ready，非0判定未ready
type scriptChecker struct {
	check     []string
	dir       string                 // 工作目录（服务目录），使 check 中的相对路径可解析
	env       []string               // 规格 §2.2.3: 继承服务进程的环境变量，使 check 脚本能访问服务 env
	isolation *nsenter.IsolationSpec // 可选：服务启用 system/mounts 时复用的隔离视图
}

func newScriptChecker(cfg *config.ReadinessConfig, dir string, env []string, serviceRoot ...string) (*scriptChecker, error) {
	root := dir
	if len(serviceRoot) > 0 && serviceRoot[0] != "" {
		root = serviceRoot[0]
	}
	return newScriptCheckerWithIsolation(cfg, dir, env, root, nil)
}

func newScriptCheckerWithIsolation(cfg *config.ReadinessConfig, dir string, env []string, serviceRoot string, isolation *nsenter.IsolationSpec) (*scriptChecker, error) {
	if len(cfg.Check) == 0 {
		return nil, fmt.Errorf("readiness script: check command is required")
	}
	var checkCmd []string
	if isolation != nil && isolation.RootFS != "" {
		// 启用虚拟系统时，脚本相对路径基于虚拟系统内 /opt/<svc> 解析，不拼接宿主机 serviceRoot
		checkCmd = make([]string, len(cfg.Check))
		copy(checkCmd, cfg.Check)
	} else {
		root := dir
		if serviceRoot != "" {
			root = serviceRoot
		}
		checkCmd = ResolveCommandPath(root, cfg.Check)
	}
	return &scriptChecker{
		check:     checkCmd,
		dir:       dir,
		env:       env,
		isolation: isolation,
	}, nil
}

// Check 执行单次脚本探测；重试间隔和总超时由调用方负责。
func (s *scriptChecker) Check(ctx context.Context) error {
	if s.isolation != nil {
		spec := *s.isolation
		spec.Command = s.check
		spec.Workdir = s.dir
		spec.Env = s.env
		spec.Interactive = false
		cmd, cleanup, err := BuildIsolatedCommandContext(ctx, spec)
		if err != nil {
			return err
		}
		defer cleanup()
		return RunManagedCommand(cmd)
	}
	cmd := exec.CommandContext(ctx, s.check[0], s.check[1:]...)
	// A-11-002 修复：设置独立进程组，超时取消时清理整个子进程组防止孙进程泄漏
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	// 与主服务命令一致，在服务目录下执行 check 脚本，使相对路径（如 check_ready.sh）可解析
	if s.dir != "" {
		cmd.Dir = s.dir
	}
	// 规格 §2.2.3: type=script 时继承服务的环境变量
	if len(s.env) > 0 {
		cmd.Env = s.env
	}
	return RunManagedCommand(cmd)
}

// Close script无需清理
func (s *scriptChecker) Close() error {
	return nil
}
