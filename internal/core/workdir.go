package core

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/watch"
)

// ResolveWorkdir 将服务配置的 workdir 解析为绝对路径，供进程启动和 readiness 检查共用。
//
// 解析规则：
//   - workdir 为空 → 返回服务根目录（service.yaml 所在目录，即 filepath.Dir(svcEntry.ConfigPath)）
//   - workdir 为绝对路径 → filepath.Clean 后原样返回
//   - workdir 为相对路径 → 基于服务根目录拼接后 Clean
//
// 路径穿越安全性：filepath.Join/Clean 会规范化 ".." 但不阻止逃逸到服务根目录之外。
// 这是允许的——服务进程 CWD 即使逃逸也受 baseDir 边界约束（文件操作 API 有 baseDir 边界校验）。
// 此处只负责把 workdir 解析成可执行的绝对路径，不做安全策略。
//
// 此前 4 处重复实现（bootstrap.startService / supervisor.doRestartProcess /
// service_operator.startServiceLocked / RunReadiness 回调）行为一致，
// 统一抽取为单点函数避免逻辑漂移。
func ResolveWorkdir(svcConfig *config.ServiceConfig, svcEntry *watch.ServiceEntry) string {
	root := filepath.Dir(svcEntry.ConfigPath)
	if svcConfig.System != "" {
		root = "/opt/" + svcConfig.Name
	}
	if svcConfig.Workdir == "" {
		return root
	}
	if filepath.IsAbs(svcConfig.Workdir) {
		return filepath.Clean(svcConfig.Workdir)
	}
	return filepath.Join(root, svcConfig.Workdir)
}

// ResolveHostWorkdir 解析服务在宿主机 Mount Namespace 中对应的真实工作目录路径，
// 供宿主机侧磁盘分区统计（syscall.Statfs）等需要宿主机路径的调用方使用（G-06-01）。
//
// 与 ResolveWorkdir（进程执行视图）显式隔离：
//   - svcEntry 为空或 ConfigPath 为空 → 返回 ""
//   - svcConfig 为空 → 返回宿主机服务根目录 serviceRoot = filepath.Dir(svcEntry.ConfigPath)
//   - 启用虚拟系统（svcConfig.System != ""）：
//       * 服务根目录 serviceRoot 绑定挂载为容器内 /opt/<svc>；
//       * workdir 为空或容器内绝对路径（如 /app、/opt/<svc>）→ 统一返回 serviceRoot，绝不将容器内路径误作宿主机路径；
//       * workdir 为相对路径（如 ./data）→ 仅当 Clean 后仍位于 serviceRoot 之内且在宿主机存在时返回该子目录，
//         否则安全回退到 serviceRoot（兼顾独立挂载子目录数据盘，同时防止 ".." 逃逸或子目录未建导致 ENOENT）。
//   - 非虚拟系统（svcConfig.System == ""）：
//       * 复用 ResolveWorkdir(svcConfig, svcEntry)（天然为宿主机路径）。
func ResolveHostWorkdir(svcConfig *config.ServiceConfig, svcEntry *watch.ServiceEntry) string {
	if svcEntry == nil || svcEntry.ConfigPath == "" {
		return ""
	}
	serviceRoot := filepath.Dir(svcEntry.ConfigPath)
	if svcConfig == nil {
		return serviceRoot
	}
	if svcConfig.System == "" {
		return ResolveWorkdir(svcConfig, svcEntry)
	}
	if svcConfig.Workdir == "" || filepath.IsAbs(svcConfig.Workdir) {
		return serviceRoot
	}
	candidate := filepath.Join(serviceRoot, svcConfig.Workdir)
	rel, err := filepath.Rel(serviceRoot, candidate)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		if _, serr := os.Stat(candidate); serr == nil {
			return candidate
		}
	}
	return serviceRoot
}
