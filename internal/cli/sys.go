package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"

	"github.com/supdorg/supd/internal/api"
	"github.com/supdorg/supd/internal/archive"
	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/nsenter"
	"github.com/supdorg/supd/internal/watch"
)

var (
	sysRmForce      bool
	sysImportDesc   string
	sysNameRegexCLI = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

func isValidSystemNameCLI(name string) bool {
	return len(name) <= 64 && sysNameRegexCLI.MatchString(name)
}

var sysCmd = &cobra.Command{
	Use:   "sys",
	Short: "管理虚拟系统（systems/）",
	Long:    "管理持久化虚拟系统根文件系统（本地直操工作目录，离线可用，HD-12）：list / import / clone / rm / shell。",
	Example: "  supd sys list\n  supd sys import debian12 ./debian-rootfs.tar.xz --description \"Debian 12\"\n  supd sys shell debian12",
}

var sysListCmd = &cobra.Command{
	Use:   "list",
	Short: "列出所有虚拟系统",
	Args:  exactArgs(0),
	RunE:  runSysList,
}

var sysImportCmd = &cobra.Command{
	Use:   "import <name> <rootfs.tar|tar.gz|tar.xz|tar.zst>",
	Short: "从 rootfs 压缩包导入虚拟系统",
	Args:  exactArgs(2),
	RunE:  runSysImport,
}

var sysCloneCmd = &cobra.Command{
	Use:   "clone <src> <dst>",
	Short: "克隆已有虚拟系统",
	Args:  exactArgs(2),
	RunE:  runSysClone,
}

var sysRmCmd = &cobra.Command{
	Use:   "rm <name>",
	Short: "删除虚拟系统",
	Long:  "永久删除 systems/<name> 目录及其 rootfs 数据；若仍有服务引用该虚拟系统将拒绝删除。",
	Args:  exactArgs(1),
	RunE:  runSysRm,
}

var sysShellCmd = &cobra.Command{
	Use:   "shell <name>",
	Short: "进入虚拟系统交互式 Shell（用于 apt/pip/npm 等维护操作）",
	Args:  exactArgs(1),
	RunE:  runSysShell,
}

func init() {
	sysImportCmd.Flags().StringVar(&sysImportDesc, "description", "", "虚拟系统描述")
	sysRmCmd.Flags().BoolVarP(&sysRmForce, "force", "f", false, "强制删除（即使仍有服务引用）")

	sysCmd.AddCommand(sysListCmd)
	sysCmd.AddCommand(sysImportCmd)
	sysCmd.AddCommand(sysCloneCmd)
	sysCmd.AddCommand(sysRmCmd)
	sysCmd.AddCommand(sysShellCmd)
}

func runSysList(cmd *cobra.Command, args []string) error {
	baseDir := getWorkDir()
	disc := watch.NewDiscovery(baseDir, "").Scan()
	if len(disc.Systems) == 0 {
		infof("当前没有虚拟系统（目录：%s/systems/）", baseDir)
		return nil
	}

	bound := make(map[string][]string)
	for svcName, svc := range disc.Services {
		if svc.Config != nil && svc.Config.System != "" {
			bound[svc.Config.System] = append(bound[svc.Config.System], svcName)
		}
	}

	names := make([]string, 0, len(disc.Systems))
	for name := range disc.Systems {
		names = append(names, name)
	}
	sort.Strings(names)

	fmt.Printf("%-20s %-10s %-24s %s\n", "NAME", "READONLY", "BOUND SERVICES", "DESCRIPTION")
	for _, name := range names {
		se := disc.Systems[name]
		ro := "false"
		desc := ""
		if se.Config != nil {
			if se.Config.ReadOnly {
				ro = "true"
			}
			desc = se.Config.Description
		} else if se.ParseError != "" {
			desc = "[ERROR: " + se.ParseError + "]"
		}
		sort.Strings(bound[name])
		svcs := "-"
		if len(bound[name]) > 0 {
			svcs = strings.Join(bound[name], ",")
		}
		fmt.Printf("%-20s %-10s %-24s %s\n", name, ro, svcs, desc)
	}
	return nil
}

func runSysImport(cmd *cobra.Command, args []string) error {
	name := args[0]
	archivePath := args[1]

	if !isValidSystemNameCLI(name) {
		return fmt.Errorf("无效的虚拟系统名称 %q，需匹配 ^[a-z][a-z0-9-]*$ 且长度不超过 64 字符", name)
	}
	if _, err := os.Stat(archivePath); err != nil {
		return fmt.Errorf("无法读取归档文件 %q: %w", archivePath, err)
	}

	baseDir := getWorkDir()
	sysDir := filepath.Join(baseDir, "systems", name)
	rootfsDir := filepath.Join(sysDir, "rootfs")
	if _, err := os.Stat(sysDir); err == nil {
		return fmt.Errorf("虚拟系统 %q 已存在（%s）", name, sysDir)
	}
	// H-06-01: 创建目录前先校验祖先路径，防止 systems/ 被软链到禁区时误写宿主机核心目录
	if err := config.ValidateRootFSSymlink(rootfsDir); err != nil {
		return fmt.Errorf("虚拟系统 %q rootfs 校验失败: %w", name, err)
	}

	if err := os.MkdirAll(rootfsDir, 0755); err != nil {
		return fmt.Errorf("创建 rootfs 目录失败: %w", err)
	}

	if err := archive.ExtractRootFSArchive(archivePath, rootfsDir); err != nil {
		_ = os.RemoveAll(sysDir)
		return fmt.Errorf("解压 rootfs 失败: %w", err)
	}
	// H-06-01: 解压后写配置前复验 rootfs 安全性，与 API importSystemFromArchiveFile 对齐
	if err := config.ValidateRootFSSymlink(rootfsDir); err != nil {
		_ = os.RemoveAll(sysDir)
		return fmt.Errorf("虚拟系统 %q rootfs 校验失败: %w", name, err)
	}

	t := true
	sc := &config.SystemConfig{
		Name:                name,
		Description:         sysImportDesc,
		ReadOnly:            false,
		InheritHostNetFiles: &t,
		Env: map[string]string{
			"PATH": "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
			"LANG": "C.UTF-8",
		},
	}
	data, err := yaml.Marshal(sc)
	if err != nil {
		_ = os.RemoveAll(sysDir)
		return fmt.Errorf("生成 system.yaml 失败: %w", err)
	}
	if err := atomicWriteFileCLI(filepath.Join(sysDir, "system.yaml"), data, 0644); err != nil {
		_ = os.RemoveAll(sysDir)
		return fmt.Errorf("写入 system.yaml 失败: %w", err)
	}

	infof("虚拟系统 %q 导入成功：%s", name, sysDir)
	return nil
}

func runSysClone(cmd *cobra.Command, args []string) error {
	srcName, dstName := args[0], args[1]
	if !isValidSystemNameCLI(srcName) || !isValidSystemNameCLI(dstName) {
		return fmt.Errorf("无效的虚拟系统名称，需匹配 ^[a-z][a-z0-9-]*$ 且长度不超过 64 字符")
	}
	if srcName == dstName {
		return fmt.Errorf("目标名称不能与源名称相同")
	}

	baseDir := getWorkDir()
	srcDir := filepath.Join(baseDir, "systems", srcName)
	dstDir := filepath.Join(baseDir, "systems", dstName)
	if info, err := os.Stat(srcDir); err != nil || !info.IsDir() {
		return fmt.Errorf("源虚拟系统 %q 不存在", srcName)
	}
	if _, err := os.Stat(dstDir); err == nil {
		return fmt.Errorf("目标虚拟系统 %q 已存在", dstName)
	}

	srcCfg, err := config.LoadSystem(filepath.Join(srcDir, "system.yaml"), srcName)
	if err != nil {
		return fmt.Errorf("源虚拟系统配置无效: %w", err)
	}

	// H-06-01: 克隆前后均校验 rootfs 软链安全性，与 API CloneSystem 对齐
	if err := config.ValidateRootFSSymlink(filepath.Join(srcDir, "rootfs")); err != nil {
		return fmt.Errorf("源虚拟系统 %q rootfs 校验失败: %w", srcName, err)
	}

	if err := api.CopySystemDir(srcDir, dstDir); err != nil {
		_ = os.RemoveAll(dstDir)
		return fmt.Errorf("克隆虚拟系统失败: %w", err)
	}
	if err := config.ValidateRootFSSymlink(filepath.Join(dstDir, "rootfs")); err != nil {
		_ = os.RemoveAll(dstDir)
		return fmt.Errorf("目标虚拟系统 %q rootfs 校验失败: %w", dstName, err)
	}

	dstCfg := *srcCfg
	dstCfg.Name = dstName
	data, err := yaml.Marshal(&dstCfg)
	if err != nil {
		_ = os.RemoveAll(dstDir)
		return fmt.Errorf("生成 system.yaml 失败: %w", err)
	}
	if err := atomicWriteFileCLI(filepath.Join(dstDir, "system.yaml"), data, 0644); err != nil {
		_ = os.RemoveAll(dstDir)
		return fmt.Errorf("写入 system.yaml 失败: %w", err)
	}

	infof("虚拟系统 %q 已克隆至 %q", srcName, dstName)
	return nil
}

func atomicWriteFileCLI(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".system-*.yaml.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func runSysRm(cmd *cobra.Command, args []string) error {
	name := args[0]
	if !sysNameRegexCLI.MatchString(name) {
		return fmt.Errorf("无效的虚拟系统名称 %q", name)
	}

	baseDir := getWorkDir()
	sysDir := filepath.Join(baseDir, "systems", name)
	if _, err := os.Stat(sysDir); os.IsNotExist(err) {
		return fmt.Errorf("虚拟系统 %q 不存在", name)
	}

	if !sysRmForce {
		disc := watch.NewDiscovery(baseDir, "").Scan()
		var refs []string
		for svcName, svc := range disc.Services {
			if svc.Config != nil && svc.Config.System == name {
				refs = append(refs, svcName)
			}
		}
		if len(refs) > 0 {
			sort.Strings(refs)
			return fmt.Errorf("虚拟系统 %q 仍被服务引用：%s（请先解除绑定或使用 --force 强制删除）", name, strings.Join(refs, ", "))
		}
	}

	// C-07 / A-14-03：若本机运行中的 supd 指向同一 workdir，优先通过 DELETE /api/systems/{name} 删除，
	// 以联动运行态 OrphanGuard.CleanupForSystem 连带清扫残留孤儿；否则回退本地直操保持离线可用（HD-12）。
	handled, authHint, apiErr := tryDeleteSystemViaRunningSupd(baseDir, name, sysRmForce)
	if handled {
		if apiErr != nil {
			return apiErr
		}
		infof("虚拟系统 %q 已删除（已联动运行中 supd 清扫残留进程）", name)
		return nil
	}

	if err := os.RemoveAll(sysDir); err != nil {
		return fmt.Errorf("删除虚拟系统 %q 失败: %w", name, err)
	}
	infof("虚拟系统 %q 已删除", name)
	if authHint {
		infof("提示：检测到运行中的 supd 实例（需认证），若该虚拟系统有残留脱管进程请执行 \"supd orphans clean\"")
	}
	return nil
}

// tryDeleteSystemViaRunningSupd 探测本机运行中的 supd 是否管理同一 baseDir；
// 仅当 work_dir 严格一致时委托 DELETE /api/systems/{name} 执行，避免误删其他工作目录。
func tryDeleteSystemViaRunningSupd(baseDir, name string, force bool) (handled bool, authHint bool, err error) {
	client := getAPIClient()
	if client == nil {
		return false, false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	statusResp, err := client.GetWithContext(ctx, "/api/system/status")
	if err != nil {
		return false, false, nil
	}
	defer statusResp.Body.Close()

	if statusResp.StatusCode == http.StatusUnauthorized {
		return false, true, nil
	}
	if statusResp.StatusCode != http.StatusOK {
		return false, false, nil
	}
	var st struct {
		WorkDir string `json:"work_dir"`
	}
	if err := json.NewDecoder(statusResp.Body).Decode(&st); err != nil || st.WorkDir == "" {
		return false, false, nil
	}
	absLocal, err1 := filepath.Abs(baseDir)
	absRemote, err2 := filepath.Abs(st.WorkDir)
	if err1 != nil || err2 != nil || filepath.Clean(absLocal) != filepath.Clean(absRemote) {
		return false, false, nil
	}

	delPath := "/api/systems/" + url.PathEscape(name)
	if force {
		delPath += "?force=true"
	}
	delReq, err := http.NewRequestWithContext(ctx, http.MethodDelete, client.baseURL+delPath, nil)
	if err != nil {
		return false, false, nil
	}
	if client.token != "" {
		delReq.Header.Set("Authorization", "Bearer "+client.token)
	}
	delResp, err := client.httpClient.Do(delReq)
	if err != nil {
		return false, false, nil
	}
	defer delResp.Body.Close()

	if delResp.StatusCode == http.StatusOK || delResp.StatusCode == http.StatusNoContent {
		return true, false, nil
	}
	body, _ := io.ReadAll(delResp.Body)
	return true, false, parseAPIError(delResp.StatusCode, body)
}

func buildSysShellSpec(baseDir, name string) (nsenter.IsolationSpec, error) {
	sysDir := filepath.Join(baseDir, "systems", name)
	rootfsDir := filepath.Join(sysDir, "rootfs")
	// H-06-01: 进入可写维护 shell 前强制执行 Fail-Closed rootfs 校验并规范真实路径
	resolvedRootFS, err := config.ValidateRootFSPath(rootfsDir)
	if err != nil {
		if !errors.Is(err, config.ErrInvalidRootFS) && errors.Is(err, os.ErrNotExist) {
			return nsenter.IsolationSpec{}, fmt.Errorf("虚拟系统 %q 不存在或缺少 rootfs 目录", name)
		}
		return nsenter.IsolationSpec{}, fmt.Errorf("虚拟系统 %q rootfs 校验失败: %w", name, err)
	}

	sysCfg, err := config.LoadSystem(filepath.Join(sysDir, "system.yaml"), name)
	if err != nil {
		return nsenter.IsolationSpec{}, fmt.Errorf("加载 system.yaml 失败: %w", err)
	}

	var mounts []config.MountSpec
	if len(sysCfg.Mounts) > 0 {
		m, err := config.ResolveMountSpecs(sysDir, sysCfg.Mounts)
		if err != nil {
			return nsenter.IsolationSpec{}, fmt.Errorf("解析系统级 mounts 失败: %w", err)
		}
		mounts = m
	}

	shellBin := "/bin/sh"
	if _, err := os.Stat(filepath.Join(resolvedRootFS, "bin", "bash")); err == nil {
		shellBin = "/bin/bash"
	}

	env := core.BuildServiceProcessEnvWithSystem(baseDir, "", nil, sysCfg)
	env = append(env, "HOME=/root", "TERM="+os.Getenv("TERM"), "PS1=["+name+"] \\w# ")

	spec := nsenter.IsolationSpec{
		RootFS:              resolvedRootFS,
		ReadOnlyRoot:        false, // 维护模式强制可写
		InheritHostNetFiles: sysCfg.EffectiveInheritHostNetFiles(),
		TmpfsSizeMB:         sysCfg.EffectiveTmpfsSizeMB(), // A-11-02: 透传 system.yaml 配置的 tmpfs 大小
		Mounts:              mounts,
		Workdir:             "/root",
		Command:             []string{shellBin, "-l"},
		Env:                 env,
		Interactive:         true,
	}
	// 若 rootfs/root 不存在则回退到 /
	if info, err := os.Stat(filepath.Join(resolvedRootFS, "root")); err != nil || !info.IsDir() {
		spec.Workdir = "/"
	}
	return spec, nil
}

func runSysShell(cmd *cobra.Command, args []string) error {
	name := args[0]
	if !isValidSystemNameCLI(name) {
		return fmt.Errorf("无效的虚拟系统名称 %q，需匹配 ^[a-z][a-z0-9-]*$ 且长度不超过 64 字符", name)
	}
	if !nsenter.CheckCapSysAdmin() {
		return fmt.Errorf("进入虚拟系统需要 CAP_SYS_ADMIN 权限（请在 docker-compose.yml 中添加 cap_add: [SYS_ADMIN]）")
	}

	spec, err := buildSysShellSpec(getWorkDir(), name)
	if err != nil {
		return err
	}

	c, cleanup, err := core.BuildIsolatedCommandContext(context.Background(), spec)
	if err != nil {
		return err
	}
	defer cleanup()

	c.Stdin = os.Stdin
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr

	// 忽略父进程 SIGINT，由交互式子 shell 接收处理
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT)
	defer signal.Stop(sigCh)

	if err := c.Run(); err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			os.Exit(exitErr.ExitCode())
		}
		return err
	}
	return nil
}
