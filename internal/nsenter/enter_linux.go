//go:build linux

package nsenter

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/identity"
)

const capSysAdminBit = 21

// CheckCapSysAdmin 检查当前进程有效能力集中是否包含 CAP_SYS_ADMIN（bit 21）。
func CheckCapSysAdmin() bool {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return false
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "CapEff:") {
			continue
		}
		hexStr := strings.TrimSpace(strings.TrimPrefix(line, "CapEff:"))
		val, err := strconv.ParseUint(hexStr, 16, 64)
		if err != nil {
			return false
		}
		return (val & (uint64(1) << capSysAdminBit)) != 0
	}
	return false
}

// Main 是 /proc/self/exe __enter-ns 的入口，执行隔离组装并原地 syscall.Exec 目标进程。
func Main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "supd __enter-ns: %v\n", err)
		os.Exit(126)
	}
}

func run() error {
	spec, err := readSpecFromEnv()
	if err != nil {
		return err
	}
	if len(spec.Command) == 0 {
		return fmt.Errorf("empty command in isolation spec")
	}

	// 1. 切断挂载传播，确保内部所有 mount/umount 不泄漏到外层容器/宿主机
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make root mount private: %w", err)
	}

	// 2. 按模式组装文件系统视图
	if spec.RootFS != "" {
		if err := setupVirtualSystemRoot(spec); err != nil {
			return err
		}
	} else {
		if err := setupHostMountsOnly(spec); err != nil {
			return err
		}
	}

	// 3. 切换工作目录
	if spec.Workdir != "" {
		if err := unix.Chdir(spec.Workdir); err != nil {
			return fmt.Errorf("chdir %q: %w", spec.Workdir, err)
		}
	}

	// 4. 延迟降权（此时已在最终根视图内，User 模式可正确查询虚拟系统 /etc/passwd）
	if spec.CredentialSpec != nil && !spec.CredentialSpec.IsEmpty() {
		if err := applyCredential(*spec.CredentialSpec); err != nil {
			return err
		}
	}

	// 5. 解析可执行文件路径并原地替换进程映像
	binPath, err := resolveExecBinary(spec.Command[0], spec.Env)
	if err != nil {
		return err
	}

	if err := syscall.Exec(binPath, spec.Command, spec.Env); err != nil {
		return fmt.Errorf("exec %q: %w", binPath, err)
	}
	return nil
}

func readSpecFromEnv() (*IsolationSpec, error) {
	fdStr := os.Getenv(EnvSpecFD)
	if fdStr == "" {
		return nil, fmt.Errorf("missing %s environment variable", EnvSpecFD)
	}
	_ = os.Unsetenv(EnvSpecFD)

	fd, err := strconv.Atoi(fdStr)
	if err != nil || fd < 3 {
		return nil, fmt.Errorf("invalid %s=%q", EnvSpecFD, fdStr)
	}

	f := os.NewFile(uintptr(fd), "ns-spec")
	if f == nil {
		return nil, fmt.Errorf("failed to open spec fd %d", fd)
	}
	defer f.Close()

	var spec IsolationSpec
	if err := json.NewDecoder(f).Decode(&spec); err != nil {
		return nil, fmt.Errorf("decode isolation spec: %w", err)
	}
	return &spec, nil
}

func setupVirtualSystemRoot(spec *IsolationSpec) error {
	newRoot := filepath.Clean(spec.RootFS)
	info, err := os.Stat(newRoot)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("invalid rootfs %q: %v", newRoot, err)
	}

	// 使 newRoot 成为独立挂载点（pivot_root 前提）
	if err := unix.Mount(newRoot, newRoot, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("bind mount rootfs %q: %w", newRoot, err)
	}

	// 绑定基础伪文件系统：/proc、/dev、/tmp
	procTarget := filepath.Join(newRoot, "proc")
	if err := os.MkdirAll(procTarget, 0755); err != nil {
		return fmt.Errorf("mkdir /proc in rootfs: %w", err)
	}
	if err := unix.Mount("/proc", procTarget, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("bind mount /proc: %w", err)
	}

	devTarget := filepath.Join(newRoot, "dev")
	if err := os.MkdirAll(devTarget, 0755); err != nil {
		return fmt.Errorf("mkdir /dev in rootfs: %w", err)
	}
	if err := unix.Mount("/dev", devTarget, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("bind mount /dev: %w", err)
	}

	tmpTarget := filepath.Join(newRoot, "tmp")
	if err := os.MkdirAll(tmpTarget, 01777); err != nil {
		return fmt.Errorf("mkdir /tmp in rootfs: %w", err)
	}
	if err := unix.Mount("tmpfs", tmpTarget, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=1777"); err != nil {
		return fmt.Errorf("mount tmpfs /tmp: %w", err)
	}

	// 按需只读继承宿主机网络配置文件
	if spec.InheritHostNetFiles {
		for _, netFile := range []string{"/etc/resolv.conf", "/etc/hosts", "/etc/localtime"} {
			if _, err := os.Stat(netFile); err != nil {
				continue
			}
			dst := filepath.Join(newRoot, netFile)
			if err := bindMountSingle(netFile, dst, true); err != nil {
				return fmt.Errorf("bind host net file %s: %w", netFile, err)
			}
		}
	}

	// 叠加业务 mounts（已按 系统级 < 默认 /opt/<svc> < 服务级 合并）
	for _, m := range spec.Mounts {
		dst := filepath.Join(newRoot, m.Target)
		if err := bindMountSingle(m.Source, dst, m.ReadOnly); err != nil {
			return fmt.Errorf("mount %s -> %s: %w", m.Source, m.Target, err)
		}
	}

	// 若开启 rootfs 只读（非交互维护模式），仅将根挂载点本身 remount 为只读，
	// 已挂载的读写子挂载点（/tmp、/opt/<svc>、rw mounts）保持可写。
	if spec.ReadOnlyRoot && !spec.Interactive {
		if err := remountReadOnly(newRoot); err != nil {
			return fmt.Errorf("remount rootfs read-only: %w", err)
		}
	}

	// 无目录污染 pivot_root(".", ".")
	if err := unix.Chdir(newRoot); err != nil {
		return fmt.Errorf("chdir newRoot %q: %w", newRoot, err)
	}
	if err := unix.PivotRoot(".", "."); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	if err := unix.Unmount(".", unix.MNT_DETACH); err != nil {
		return fmt.Errorf("unmount old root: %w", err)
	}
	if err := unix.Chdir("/"); err != nil {
		return fmt.Errorf("chdir /: %w", err)
	}
	return nil
}

func setupHostMountsOnly(spec *IsolationSpec) error {
	// 1. 先为所有业务 mount 确保目标挂载点存在（避免 host system 目录只读后无法创建）
	for _, m := range spec.Mounts {
		if err := ensureMountTarget(m.Source, m.Target); err != nil {
			return fmt.Errorf("prepare mount target %s: %w", m.Target, err)
		}
	}

	// 2. 若开启 readonly_host_system，将外层真实系统目录（跳过符号链接）自绑定并只读 remount
	if spec.ReadOnlyHostSystem {
		hostSystemDirs := []string{"/bin", "/sbin", "/lib", "/lib64", "/usr", "/etc", "/opt"}
		for _, dir := range hostSystemDirs {
			linfo, err := os.Lstat(dir)
			if err != nil || !linfo.IsDir() || (linfo.Mode()&os.ModeSymlink != 0) {
				continue
			}
			if err := unix.Mount(dir, dir, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
				return fmt.Errorf("bind host system dir %s: %w", dir, err)
			}
			if err := remountReadOnly(dir); err != nil {
				return fmt.Errorf("remount host system dir %s read-only: %w", dir, err)
			}
		}
	}

	// 3. 叠加业务 mounts（独立挂载点，保留各自的 rw/ro 权限）
	for _, m := range spec.Mounts {
		if err := bindMountSingle(m.Source, m.Target, m.ReadOnly); err != nil {
			return fmt.Errorf("mount %s -> %s: %w", m.Source, m.Target, err)
		}
	}
	return nil
}

func ensureMountTarget(src, dst string) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("stat source %q: %w", src, err)
	}
	if srcInfo.IsDir() {
		if err := os.MkdirAll(dst, 0755); err != nil {
			return fmt.Errorf("mkdir target %q: %w", dst, err)
		}
		return nil
	}
	// 单文件挂载：确保父目录存在并创建空占位文件
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return fmt.Errorf("mkdir parent for %q: %w", dst, err)
	}
	if _, err := os.Lstat(dst); errors.Is(err, os.ErrNotExist) {
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_RDONLY, 0644)
		if err != nil {
			return fmt.Errorf("create mount placeholder file %q: %w", dst, err)
		}
		_ = f.Close()
	}
	return nil
}

func bindMountSingle(src, dst string, readOnly bool) error {
	if err := ensureMountTarget(src, dst); err != nil {
		return err
	}
	if err := unix.Mount(src, dst, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("bind mount %q -> %q: %w", src, dst, err)
	}
	if readOnly {
		if err := remountReadOnly(dst); err != nil {
			return fmt.Errorf("remount %q read-only: %w", dst, err)
		}
	}
	return nil
}

// remountReadOnly 将已存在的 bind mount 重新挂载为只读，同时保留既有挂载标志
// 以兼容容器与非特权 user namespace 下的内核标志检查。
func remountReadOnly(target string) error {
	var flags uintptr = unix.MS_BIND | unix.MS_REMOUNT | unix.MS_RDONLY
	var st unix.Statfs_t
	if err := unix.Statfs(target, &st); err == nil {
		const preserveMask = unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC | unix.MS_NOATIME | unix.MS_NODIRATIME | unix.MS_RELATIME
		flags |= uintptr(st.Flags) & preserveMask
	}
	return unix.Mount("", target, "", flags, "")
}

func applyCredential(spec identity.CredentialSpec) error {
	uid, gid, groups, err := identity.ResolveSpec(spec)
	if err != nil {
		return fmt.Errorf("resolve credential: %w", err)
	}

	// 如果目标与当前有效身份完全一致，无需切换
	if int(uid) == os.Geteuid() && int(gid) == os.Getegid() && len(groups) == 0 {
		return nil
	}

	cred := identity.BuildCredential(uid, gid, groups)
	gids := make([]int, len(cred.Groups))
	for i, g := range cred.Groups {
		gids[i] = int(g)
	}
	if err := unix.Setgroups(gids); err != nil {
		// 非特权 userns 中 /proc/self/setgroups=deny 时若仅单组等于当前 gid，允许跳过
		if !errors.Is(err, unix.EPERM) || int(cred.Gid) != os.Getegid() {
			return fmt.Errorf("setgroups %v: %w", gids, err)
		}
	}
	if err := unix.Setgid(int(cred.Gid)); err != nil {
		return fmt.Errorf("setgid %d: %w", cred.Gid, err)
	}
	if err := unix.Setuid(int(cred.Uid)); err != nil {
		return fmt.Errorf("setuid %d: %w", cred.Uid, err)
	}
	return nil
}

func resolveExecBinary(cmd0 string, env []string) (string, error) {
	if strings.Contains(cmd0, "/") {
		return cmd0, nil
	}
	pathVal := ""
	for _, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			pathVal = strings.TrimPrefix(kv, "PATH=")
			break
		}
	}
	if pathVal == "" {
		pathVal = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	}
	for _, dir := range filepath.SplitList(pathVal) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, cmd0)
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		if info.Mode()&0111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("executable %q not found in PATH (%s)", cmd0, pathVal)
}

// Unused import guard when config.MountSpec is referenced via IsolationSpec.
var _ = config.MountSpec{}
