package nsenter

import (
	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/identity"
)

const (
	// ReexecArg 是 /proc/self/exe 自举进入隔离环境时的首参数标记。
	ReexecArg = "__enter-ns"

	// EnvSpecFD 传递 IsolationSpec JSON 只读管道的文件描述符编号。
	EnvSpecFD = "_SUPD_NS_SPEC_FD"
	// DefaultTmpfsSizeMB 虚拟系统内 /tmp tmpfs 默认容量上限（512MB，防止无界吃光物理内存 OOM）。
	DefaultTmpfsSizeMB = 512
)

// IsolationSpec 描述进入 Mount Namespace 后的完整隔离与执行规格。
// 通过匿名管道以 JSON 形式从外层 supd 传递给 __enter-ns 子进程。
type IsolationSpec struct {
	// RootFS 虚拟系统根文件系统绝对路径（systems/<name>/rootfs）；为空表示“仅虚拟路径”模式。
	RootFS string `json:"root_fs,omitempty"`
	// ReadOnlyRoot 启用 RootFS 时是否将根文件系统 remount 为只读（shell 维护模式强制为 false）。
	ReadOnlyRoot bool `json:"read_only_root,omitempty"`
	// ReadOnlyHostSystem 仅虚拟路径模式下是否将外层系统目录 remount 为只读。
	ReadOnlyHostSystem bool `json:"read_only_host_system,omitempty"`
	// InheritHostNetFiles 启用 RootFS 时是否自动只读绑定 /etc/resolv.conf、/etc/hosts、/etc/localtime。
	InheritHostNetFiles bool `json:"inherit_host_net_files,omitempty"`
	// TmpfsSizeMB 启用 RootFS 时隔离 /tmp tmpfs 的容量上限（MB）；<=0 时使用 DefaultTmpfsSizeMB (512MB)。
	TmpfsSizeMB int `json:"tmpfs_size_mb,omitempty"`
	// Mounts 已按层级合并且解析为绝对源路径的挂载列表。
	Mounts []config.MountSpec `json:"mounts,omitempty"`
	// Workdir 隔离视图内的进程工作目录。
	Workdir string `json:"workdir,omitempty"`
	// Command 最终执行的完整命令与参数（argv[0] 原样保留）。
	Command []string `json:"command"`
	// Env 最终注入目标进程的环境变量列表（KEY=VAL）。
	Env []string `json:"env,omitempty"`
	// CredentialSpec 延迟降权配置（切根后解析 User/UID 模式并 Setgroups/Setgid/Setuid）。
	CredentialSpec *identity.CredentialSpec `json:"credential_spec,omitempty"`
	// Interactive 是否为交互式终端模式（supd sys shell）。
	Interactive bool `json:"interactive,omitempty"`
}
