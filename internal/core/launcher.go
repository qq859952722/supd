package core

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/supdorg/supd/internal/config"
	supderr "github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/nsenter"
	"github.com/supdorg/supd/internal/watch"
)

// ServiceLaunchOptions 封装统一的服务进程启动参数。
// 由 bootstrap.startService、supervisor.doRestartProcess、api.startServiceLocked 共用，
// 避免隔离/环境/挂载逻辑在三条启动路径上漂移。
type ServiceLaunchOptions struct {
	BaseDir         string
	ServiceEntry    *watch.ServiceEntry
	EnvFiles        []string
	RuntimeRegistry *config.RuntimeRegistry
	Systems         map[string]*watch.SystemEntry
	ExtraFiles      []*os.File
}

// ServiceLaunchResult 包含启动后的进程及供 readiness 检查复用的上下文。
type ServiceLaunchResult struct {
	Process     *Process
	Env         []string
	Workdir     string
	ServiceRoot string
	Isolation   *nsenter.IsolationSpec // 仅启用 system 或 mounts 时非 nil
}

// LaunchServiceProcess 统一执行服务进程启动（支持原生 / 仅虚拟路径 / 仅虚拟系统 / 叠加模式）。
func LaunchServiceProcess(opts ServiceLaunchOptions) (*ServiceLaunchResult, error) {
	if opts.ServiceEntry == nil || opts.ServiceEntry.Config == nil {
		return nil, fmt.Errorf("service entry or config is nil")
	}

	svcEntry := opts.ServiceEntry
	svcConfig := svcEntry.Config
	name := svcEntry.Name
	if name == "" {
		name = svcConfig.Name
	}
	serviceRoot := filepath.Dir(svcEntry.ConfigPath)
	workdir := ResolveWorkdir(svcConfig, svcEntry)

	// 1. 原生模式：未配置 system 且未配置 mounts，保持零额外开销的直接 fork+exec
	if svcConfig.System == "" && len(svcConfig.Mounts) == 0 {
		command := ResolveCommandPath(serviceRoot, svcConfig.Command)
		if svcConfig.Runtime != "" {
			rt, err := config.Resolve(opts.RuntimeRegistry, svcConfig.Runtime)
			if err != nil {
				return nil, fmt.Errorf("service %s runtime %q: %w", name, svcConfig.Runtime, err)
			}
			command = append([]string{rt.AbsPath}, command...)
		}
		env := BuildServiceProcessEnv(opts.BaseDir, name, opts.EnvFiles)
		proc, err := StartServiceProcess(name, command, env, workdir, svcConfig.ToCredentialSpec(), svcEntry.ConfigPath, opts.ExtraFiles...)
		if err != nil {
			return nil, err
		}
		return &ServiceLaunchResult{
			Process:     proc,
			Env:         env,
			Workdir:     workdir,
			ServiceRoot: serviceRoot,
		}, nil
	}

	// 2. 隔离模式（仅虚拟路径 / 仅虚拟系统 / 叠加模式）
	spec, env, err := BuildServiceIsolationSpec(opts)
	if err != nil {
		return nil, err
	}

	proc, err := StartIsolatedProcess(name, *spec, opts.ExtraFiles...)
	if err != nil {
		return nil, err
	}

	return &ServiceLaunchResult{
		Process:     proc,
		Env:         env,
		Workdir:     workdir,
		ServiceRoot: serviceRoot,
		Isolation:   spec,
	}, nil
}

// BuildServiceIsolationSpec 为启用了 system 或 mounts 的服务构造隔离规格与最终环境变量。
func BuildServiceIsolationSpec(opts ServiceLaunchOptions) (*nsenter.IsolationSpec, []string, error) {
	svcEntry := opts.ServiceEntry
	svcConfig := svcEntry.Config
	name := svcEntry.Name
	if name == "" {
		name = svcConfig.Name
	}
	serviceRoot := filepath.Dir(svcEntry.ConfigPath)
	workdir := ResolveWorkdir(svcConfig, svcEntry)

	var sysEntry *watch.SystemEntry
	var sysCfg *config.SystemConfig
	var resolvedRootFS string
	var mountLayers [][]config.MountSpec

	if svcConfig.System != "" {
		if opts.Systems != nil {
			sysEntry = opts.Systems[svcConfig.System]
		}
		if sysEntry == nil {
			// 回退：尝试从 baseDir/systems/<name> 直接加载（兼容单测或未携带 Systems 的调用方）
			sysDir := filepath.Join(opts.BaseDir, "systems", svcConfig.System)
			cfgPath := filepath.Join(sysDir, "system.yaml")
			rootfsPath := filepath.Join(sysDir, "rootfs")
			if loaded, err := config.LoadSystem(cfgPath, svcConfig.System); err == nil {
				sysEntry = &watch.SystemEntry{
					Name:       svcConfig.System,
					ConfigPath: cfgPath,
					RootFSPath: rootfsPath,
					Config:     loaded,
				}
			}
		}
		if sysEntry == nil {
			return nil, nil, supderr.NewServiceError(supderr.ErrSystemNotFound,
				fmt.Sprintf("service %s references virtual system %q which does not exist", name, svcConfig.System))
		}
		if sysEntry.ParseError != "" || sysEntry.Config == nil {
			return nil, nil, supderr.NewServiceError(supderr.ErrServiceConfigInvalid,
				fmt.Sprintf("service %s references invalid virtual system %q: %s", name, svcConfig.System, config.SanitizeBaseDir(opts.BaseDir, sysEntry.ParseError)))
		}
		// H-06-01: 统一终检 rootfs 真实路径合法性（覆盖 opts.Systems 缓存快照与回退加载双路径，消除 TOCTOU）
		var rerr error
		resolvedRootFS, rerr = config.ValidateRootFSPath(sysEntry.RootFSPath)
		if rerr != nil {
			if !errors.Is(rerr, config.ErrInvalidRootFS) && errors.Is(rerr, os.ErrNotExist) {
				return nil, nil, supderr.NewServiceError(supderr.ErrSystemNotFound,
					fmt.Sprintf("service %s references virtual system %q whose rootfs does not exist", name, svcConfig.System))
			}
			return nil, nil, supderr.NewServiceError(supderr.ErrServiceConfigInvalid,
				fmt.Sprintf("service %s virtual system %q rootfs invalid: %s", name, svcConfig.System, config.SanitizeBaseDir(opts.BaseDir, rerr.Error())))
		}
		sysCfg = sysEntry.Config

		// 检查 rootfs/opt/<svc> 是否已存在且非空，输出温和警告避免无意遮盖系统软件
		optTarget := filepath.Join(resolvedRootFS, "opt", name)
		if entries, err := os.ReadDir(optTarget); err == nil && len(entries) > 0 {
			slog.Warn("virtual system already has non-empty /opt/<service> directory; default service mount will shadow it",
				"service", name, "system", svcConfig.System, "path", optTarget)
		}

		// Layer 1: 系统级 mounts
		if len(sysCfg.Mounts) > 0 {
			sysDir := filepath.Dir(sysEntry.ConfigPath)
			sysMounts, err := config.ResolveMountSpecs(sysDir, sysCfg.Mounts)
			if err != nil {
				return nil, nil, fmt.Errorf("system %s mounts: %w", svcConfig.System, err)
			}
			mountLayers = append(mountLayers, sysMounts)
		}

		// Layer 2: 自动默认服务目录挂载 services/<svc> -> /opt/<svc>:rw
		absSvcRoot, err := filepath.Abs(serviceRoot)
		if err != nil {
			return nil, nil, fmt.Errorf("resolve service root %q: %w", serviceRoot, err)
		}
		mountLayers = append(mountLayers, []config.MountSpec{{
			Source:   absSvcRoot,
			Target:   "/opt/" + name,
			ReadOnly: false,
		}})
	}

	// Layer 3: 服务私有 mounts（覆盖系统级与默认 /opt/<svc>）
	if len(svcConfig.Mounts) > 0 {
		svcMounts, err := config.ResolveMountSpecs(serviceRoot, svcConfig.Mounts)
		if err != nil {
			return nil, nil, fmt.Errorf("service %s mounts: %w", name, err)
		}
		// 对相对服务目录的可写目录源路径（如 ./config、./data.v2、./.config），若尚未创建则自动创建目录，避免首次启动 ENOENT；
		// A-11-01: 移除 filepath.Ext 猜测，仅在 rootfs 内目标已为常规文件时跳过 MkdirAll。
		for i, raw := range svcConfig.Mounts {
			if parsed, perr := config.ParseMountSpec(raw); perr == nil && !filepath.IsAbs(parsed.Source) && !svcMounts[i].ReadOnly {
				if _, serr := os.Stat(svcMounts[i].Source); os.IsNotExist(serr) {
					skipMkdir := false
					if resolvedRootFS != "" {
						targetInRoot := filepath.Join(resolvedRootFS, strings.TrimPrefix(parsed.Target, "/"))
						if tInfo, tErr := os.Stat(targetInRoot); tErr == nil && !tInfo.IsDir() {
							skipMkdir = true
						}
					}
					if !skipMkdir {
						if mkErr := os.MkdirAll(svcMounts[i].Source, 0755); mkErr != nil {
							return nil, nil, fmt.Errorf("service %s create writable mount source %q: %w", name, svcMounts[i].Source, mkErr)
						}
					}
				}
			}
		}
		mountLayers = append(mountLayers, svcMounts)
	}

	mergedMounts := config.MergeMounts(mountLayers...)
	env := BuildServiceProcessEnvWithSystem(opts.BaseDir, name, opts.EnvFiles, sysCfg)

	var command []string
	if svcConfig.System != "" {
		// 启用虚拟系统时，命令路径在虚拟系统内解析，不拼接宿主机 serviceRoot
		command = make([]string, len(svcConfig.Command))
		copy(command, svcConfig.Command)
	} else {
		command = ResolveCommandPath(serviceRoot, svcConfig.Command)
		if svcConfig.Runtime != "" {
			rt, err := config.Resolve(opts.RuntimeRegistry, svcConfig.Runtime)
			if err != nil {
				return nil, nil, fmt.Errorf("service %s runtime %q: %w", name, svcConfig.Runtime, err)
			}
			command = append([]string{rt.AbsPath}, command...)
		}
	}

	spec := &nsenter.IsolationSpec{
		ReadOnlyHostSystem: svcConfig.ReadOnlyHostSystem,
		Mounts:             mergedMounts,
		Workdir:            workdir,
		Command:            command,
		Env:                env,
	}
	if sysEntry != nil {
		spec.RootFS = resolvedRootFS
		spec.ReadOnlyRoot = sysCfg.ReadOnly
		spec.InheritHostNetFiles = sysCfg.EffectiveInheritHostNetFiles()
		spec.TmpfsSizeMB = sysCfg.EffectiveTmpfsSizeMB()
	}

	credSpec := svcConfig.ToCredentialSpec()
	if !credSpec.IsEmpty() {
		spec.CredentialSpec = &credSpec
	}

	return spec, env, nil
}
