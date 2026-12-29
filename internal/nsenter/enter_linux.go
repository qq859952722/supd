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

	// 5. 按 last-wins 去重环境变量（与 os/exec 一致），再基于最终 PATH 解析可执行文件并原地替换进程映像（A-03-EX-06 / A-11-01）
	execEnv := dedupEnvLastWins(spec.Env)
	binPath, err := resolveExecBinary(spec.Command[0], execEnv)
	if err != nil {
		return err
	}
	if err := syscall.Exec(binPath, spec.Command, execEnv); err != nil {
		return fmt.Errorf("exec %q: %w", binPath, err)
	}
	return nil
}

func dedupEnvLastWins(env []string) []string {
	if len(env) <= 1 {
		return env
	}
	lastIdx := make(map[string]int, len(env))
	for i, kv := range env {
		if eq := strings.IndexByte(kv, '='); eq > 0 {
			lastIdx[kv[:eq]] = i
		}
	}
	out := make([]string, 0, len(lastIdx))
	for i, kv := range env {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			out = append(out, kv)
			continue
		}
		if lastIdx[kv[:eq]] == i {
			out = append(out, kv)
		}
	}
	return out
}

// readSpecFromEnv 从 EnvSpecFD 指定的继承管道读取并反序列化 IsolationSpec（Q-01-001）。
// 前置条件：仅在 nsenter 子进程启动阶段调用一次，立即 Unsetenv 避免泄入业务进程。
// 副作用：读取完成后关闭 spec FD。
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
	// H-06-01 终审落点（不可绕过）：Fail-Closed 校验 rootfs 真实路径非核心目录禁区、非断链且为有效目录。
	// 同时将 newRoot 规范化为无软链的真实绝对路径，确保后续 bind mount 与 /proc/self/mountinfo 路径严格一致。
	newRoot, err := config.ValidateRootFSPath(spec.RootFS)
	if err != nil {
		return fmt.Errorf("invalid rootfs %q: %w", spec.RootFS, err)
	}

	// 使 newRoot 成为独立挂载点（pivot_root 前提）
	if err := unix.Mount(newRoot, newRoot, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("bind mount rootfs %q: %w", newRoot, err)
	}

	// 绑定基础伪文件系统：/proc、/dev、/tmp（统一经 secureJoinInRoot 防止 rootfs 内符号链接逃逸）
	procTarget, err := secureJoinInRoot(newRoot, "/proc")
	if err != nil {
		return fmt.Errorf("resolve /proc in rootfs: %w", err)
	}
	if err := os.MkdirAll(procTarget, 0755); err != nil {
		return fmt.Errorf("mkdir /proc in rootfs: %w", err)
	}
	if err := unix.Mount("/proc", procTarget, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("bind mount /proc: %w", err)
	}

	devTarget, err := secureJoinInRoot(newRoot, "/dev")
	if err != nil {
		return fmt.Errorf("resolve /dev in rootfs: %w", err)
	}
	if err := os.MkdirAll(devTarget, 0755); err != nil {
		return fmt.Errorf("mkdir /dev in rootfs: %w", err)
	}
	if err := unix.Mount("/dev", devTarget, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("bind mount /dev: %w", err)
	}

	tmpTarget, err := secureJoinInRoot(newRoot, "/tmp")
	if err != nil {
		return fmt.Errorf("resolve /tmp in rootfs: %w", err)
	}
	if err := os.MkdirAll(tmpTarget, 01777); err != nil {
		return fmt.Errorf("mkdir /tmp in rootfs: %w", err)
	}
	tmpfsMB := spec.TmpfsSizeMB
	if tmpfsMB <= 0 {
		tmpfsMB = DefaultTmpfsSizeMB
	}
	tmpfsOpts := fmt.Sprintf("mode=1777,size=%dm", tmpfsMB)
	if err := unix.Mount("tmpfs", tmpTarget, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, tmpfsOpts); err != nil {
		return fmt.Errorf("mount tmpfs /tmp: %w", err)
	}

	// 按需只读继承宿主机网络配置文件（严格限制在 newRoot 内解析，禁止跟随宿主机逃逸符号链接）
	if spec.InheritHostNetFiles {
		for _, netFile := range []string{"/etc/resolv.conf", "/etc/hosts", "/etc/localtime"} {
			if _, err := os.Stat(netFile); err != nil {
				continue
			}
			dst, err := secureJoinInRoot(newRoot, netFile)
			if err != nil {
				return fmt.Errorf("resolve host net file target %s in rootfs: %w", netFile, err)
			}
			if err := bindMountSingle(netFile, dst, true); err != nil {
				return fmt.Errorf("bind host net file %s: %w", netFile, err)
			}
		}
	}

	// 叠加业务 mounts（已按 系统级 < 默认 /opt/<svc> < 服务级 合并）
	for _, m := range spec.Mounts {
		dst, err := secureJoinInRoot(newRoot, m.Target)
		if err != nil {
			return fmt.Errorf("resolve mount target %s in rootfs: %w", m.Target, err)
		}
		// H-06-1 修复：解析符号链接后的虚拟根内路径再次校验禁区，防止 symlink 指向 /proc、/dev、/sys
		if relDst, relErr := filepath.Rel(newRoot, dst); relErr == nil {
			virtDst := "/" + strings.TrimPrefix(filepath.ToSlash(relDst), "/")
			if virtDst == "/." {
				virtDst = "/"
			}
			if config.IsForbiddenMountTarget(virtDst) {
				return fmt.Errorf("mount target %q resolves to forbidden path %q", m.Target, virtDst)
			}
		}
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
	// H-06-1 修复：先对每个挂载目标解析符号链接并二次校验禁区，防止 target symlink 绕过 /proc、/dev、/sys 禁区
	resolvedTargets := make([]string, len(spec.Mounts))
	for i, m := range spec.Mounts {
		resolved, err := secureJoinInRoot("/", m.Target)
		if err != nil {
			return fmt.Errorf("resolve mount target %s: %w", m.Target, err)
		}
		if config.IsForbiddenMountTarget(resolved) {
			return fmt.Errorf("mount target %q resolves to forbidden path %q", m.Target, resolved)
		}
		resolvedTargets[i] = resolved
	}

	// 1. 先为所有业务 mount 确保目标挂载点存在（避免 host system 目录只读后无法创建）
	for i, m := range spec.Mounts {
		if err := ensureMountTarget(m.Source, resolvedTargets[i]); err != nil {
			return fmt.Errorf("prepare mount target %s: %w", m.Target, err)
		}
	}

	// 2. 若开启 readonly_host_system，将外层真实系统目录（跳过符号链接）自绑定并递归只读 remount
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
			if err := remountReadOnlyRecursive(dir); err != nil {
				return fmt.Errorf("remount host system dir %s read-only: %w", dir, err)
			}
		}
	}

	// 3. 叠加业务 mounts（独立挂载点，保留各自的 rw/ro 权限）
	for i, m := range spec.Mounts {
		if err := bindMountSingle(m.Source, resolvedTargets[i], m.ReadOnly); err != nil {
			return fmt.Errorf("mount %s -> %s: %w", m.Source, m.Target, err)
		}
	}
	return nil
}

// secureJoinInRoot 在 pivot_root 之前将虚拟根内路径安全解析到 root 下，
// 任何符号链接（含绝对符号链接）均被限制在 root 内部解析，防止写入或挂载逃逸到宿主机文件系统。
func secureJoinInRoot(root, unsafePath string) (string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	const maxSymlinkHops = 40
	hops := 0

	// 使用栈逐段解析路径分量
	rel := strings.TrimPrefix(filepath.Clean("/"+unsafePath), "/")
	parts := []string{}
	if rel != "" && rel != "." {
		parts = strings.Split(rel, string(filepath.Separator))
	}

	resolved := make([]string, 0, len(parts))
	for i := 0; i < len(parts); i++ {
		seg := parts[i]
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			if len(resolved) > 0 {
				resolved = resolved[:len(resolved)-1]
			}
			continue
		}
		candidate := filepath.Join(append([]string{absRoot}, append(resolved, seg)...)...)
		fi, err := os.Lstat(candidate)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				resolved = append(resolved, seg)
				continue
			}
			return "", err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			hops++
			if hops > maxSymlinkHops {
				return "", fmt.Errorf("symlink loop detected while resolving %q", unsafePath)
			}
			linkTarget, err := os.Readlink(candidate)
			if err != nil {
				return "", err
			}
			var linkParts []string
			if filepath.IsAbs(linkTarget) {
				// 绝对符号链接必须在虚拟根内重新定位，绝不能指向宿主机 /
				resolved = resolved[:0]
				cleaned := strings.TrimPrefix(filepath.Clean(linkTarget), "/")
				if cleaned != "" && cleaned != "." {
					linkParts = strings.Split(cleaned, string(filepath.Separator))
				}
			} else {
				linkParts = strings.Split(linkTarget, string(filepath.Separator))
			}
			// 将符号链接目标分量插入当前剩余路径前部
			rest := parts[i+1:]
			nextParts := make([]string, 0, len(linkParts)+len(rest))
			nextParts = append(nextParts, linkParts...)
			nextParts = append(nextParts, rest...)
			parts = nextParts
			i = -1
			continue
		}
		resolved = append(resolved, seg)
	}

	finalPath := filepath.Join(append([]string{absRoot}, resolved...)...)
	checkRel, err := filepath.Rel(absRoot, finalPath)
	if err != nil || checkRel == ".." || strings.HasPrefix(checkRel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("resolved path %q escapes rootfs %q", finalPath, absRoot)
	}
	return finalPath, nil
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
		// H-06-01: Linux mount(2) 对 MS_REMOUNT 忽略 MS_REC，必须递归 remount 子挂载点，
		// 否则嵌套在源目录下的 submount 仍保持可写。
		if err := remountReadOnlyRecursive(dst); err != nil {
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

// remountReadOnlyRecursive 将目标挂载点及其下所有嵌套子挂载点全部重新挂载为只读。
// H-06-2 修复：Linux mount(2) 对 MS_REMOUNT 忽略 MS_REC，仅 remount 顶层目录会导致
// 容器内 /etc/hosts、/etc/resolv.conf 等子挂载保持可写，因此须枚举 /proc/self/mountinfo 逐一 remount。
func remountReadOnlyRecursive(dir string) error {
	if err := remountReadOnly(dir); err != nil {
		return err
	}
	submounts := listSubmounts(dir)
	for _, sub := range submounts {
		if err := remountReadOnly(sub); err != nil {
			if errors.Is(err, syscall.ENOENT) {
				continue
			}
			// A-11-1：非特权 user namespace 下部分子挂载可能返回 EPERM/EINVAL
			// 先确认目标是否已为只读；仍可写时仅对内核虚拟文件系统告警放行，严防常规可写 bind mount 逃逸（H-06-2）
			if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EINVAL) {
				var st unix.Statfs_t
				if sErr := unix.Statfs(sub, &st); sErr == nil && st.Flags&unix.ST_RDONLY != 0 {
					continue
				}
				if isVirtualFSType(sub) {
					fmt.Fprintf(os.Stderr, "supd nsenter: warn: skip read-only remount for virtual submount %s: %v\n", sub, err)
					continue
				}
			}
			return fmt.Errorf("remount submount %s read-only: %w", sub, err)
		}
	}
	return nil
}

func isVirtualFSType(target string) bool {
	var st unix.Statfs_t
	if err := unix.Statfs(target, &st); err != nil {
		return false
	}
	switch uint64(st.Type) {
	case unix.PROC_SUPER_MAGIC, unix.SYSFS_MAGIC, unix.CGROUP_SUPER_MAGIC, unix.CGROUP2_SUPER_MAGIC, unix.DEVPTS_SUPER_MAGIC, unix.TMPFS_MAGIC:
		return true
	}
	return false
}

// listSubmounts 从 /proc/self/mountinfo 提取位于 dir 下的所有去重子挂载点路径。
func listSubmounts(dir string) []string {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil
	}
	defer f.Close()

	prefix := strings.TrimRight(filepath.Clean(dir), "/") + "/"
	seen := make(map[string]struct{})
	var result []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 5 {
			continue
		}
		mp := unescapeMountInfoPath(fields[4])
		if strings.HasPrefix(mp, prefix) {
			if _, ok := seen[mp]; !ok {
				seen[mp] = struct{}{}
				result = append(result, mp)
			}
		}
	}
	return result
}

// unescapeMountInfoPath 还原 /proc/self/mountinfo 中的八进制转义（如 \040 空格）。
func unescapeMountInfoPath(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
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

	// A-13-2 修复：非 root 进程严格拒绝切换到其他身份（与原生路径 ResolveServiceCredential 对齐）
	if os.Getuid() != 0 {
		return fmt.Errorf("non-root supd (uid=%d) cannot switch service identity to uid=%d gid=%d", os.Getuid(), uid, gid)
	}

	cred := identity.BuildCredential(uid, gid, groups)
	gids := make([]int, len(cred.Groups))
	for i, g := range cred.Groups {
		gids[i] = int(g)
	}
	if err := unix.Setgroups(gids); err != nil {
		// 非特权 userns 中 /proc/self/setgroups=deny 时若仅单组等于当前 gid，允许跳过
		if !errors.Is(err, unix.EPERM) || len(cred.Groups) > 1 || int(cred.Gid) != os.Getegid() {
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
