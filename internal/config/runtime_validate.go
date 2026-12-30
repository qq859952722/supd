package config

import (
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

func isEffectiveExecutable(path string) bool {
	return syscall.Access(path, 0x1) == nil
}

// ValidateRuntime 校验单个运行时的可用性。
// REQ-F-029: 绝对路径检查文件存在 + 可执行；PATH 查找用 exec.LookPath
// REQ-F-030: 运行时路径不注入 PATH，仅用于构造命令
func ValidateRuntime(entry *RuntimeEntry) {
	if filepath.IsAbs(entry.Path) {
		// 绝对路径：检查文件存在 + 是普通文件 + 可执行位
		validateAbsolutePath(entry)
	} else {
		// 非绝对路径：PATH 查找
		validatePathLookup(entry)
	}
}

// validateAbsolutePath 校验绝对路径运行时的可用性。
// REQ-F-029: 绝对路径的运行时：检查文件存在 + 可执行
func validateAbsolutePath(entry *RuntimeEntry) {
	info, err := os.Stat(entry.Path)
	if err != nil {
		entry.Available = false
		entry.UnavailableReason = "not_found"
		entry.AbsPath = entry.Path
		return
	}

	// 必须是普通文件
	if !info.Mode().IsRegular() {
		entry.Available = false
		entry.UnavailableReason = "not_executable"
		entry.AbsPath = entry.Path
		return
	}

	// 检查有效可执行权限（使用 unix.Access X_OK 替代粗糙的 Perm()&0111）
	if info.Mode().Perm()&0111 == 0 || !isEffectiveExecutable(entry.Path) {
		entry.Available = false
		entry.UnavailableReason = "not_executable"
		entry.AbsPath = entry.Path
		return
	}

	entry.Available = true
	entry.UnavailableReason = ""
	entry.AbsPath = entry.Path
}

// validatePathLookup 通过 PATH 查找运行时。
// REQ-F-029: PATH 查找的运行时（如 python3）：exec.LookPath 查找
func validatePathLookup(entry *RuntimeEntry) {
	absPath, err := exec.LookPath(entry.Path)
	if err != nil {
		entry.Available = false
		entry.UnavailableReason = "not_found"
		entry.AbsPath = entry.Path
		return
	}
	entry.Available = true
	entry.UnavailableReason = ""
	entry.AbsPath = absPath
}

// ValidateAll 校验注册表中所有运行时的可用性。
// REQ-F-029: 不可用的运行时标记 Available: false
// A-12-01: 严格三阶段执行——先完成基础校验与别名环检测以确定最终 Available/UnavailableReason，
// 再按最终状态统一收集 activeKeys、去重告警或恢复清理，最后裁剪当前 scope 过期去重键，
// 避免 alias_cycle 在每次轮询中被 pruneRuntimeWarnDedup / clearRuntimeWarn 清掉并重复刷屏。
func ValidateAll(registry *RuntimeRegistry) {
	if registry == nil {
		return
	}
	// Phase 1：先完成全部条目的基础校验与别名环检测，确定最终 Available / UnavailableReason。
	for _, entry := range registry.entries {
		ValidateRuntime(entry)
	}
	cycleNodes := detectAliasCycles(registry)

	// Phase 2：按最终状态统一收集 activeKeys、去重告警或恢复清理。
	scope := registry.scope
	activeKeys := make(map[string]bool, len(registry.entries))
	for _, entry := range registry.entries {
		if !entry.Available {
			activeKeys[runtimeWarnKey(entry)] = true
			// 运行时优化方案 §3.5：对同一不可用项去重，避免 API 轮询等高频路径
			// 反复打印同一条 WARN。
			if warnRuntimeOnce(scope, entry) {
				if entry.UnavailableReason == "alias_cycle" {
					slog.Warn("runtime alias cycle detected, please review runtime configuration",
						"alias", entry.Alias,
						"path", entry.Path,
						"cycle_node", cycleNodes[entry.Alias],
					)
				} else {
					slog.Warn("runtime is not available; users of this alias will fail to start",
						"alias", entry.Alias,
						"path", entry.Path,
						"source", string(entry.Source),
					)
				}
			}
		} else {
			// 恢复可用：清除去重记录，后续再不可用时可重新告警。
			clearRuntimeWarn(scope, entry)
		}
	}

	// Phase 3：统一裁剪当前 scope 下已不再活跃的去重记录（含已修复的 alias_cycle）。
	pruneRuntimeWarnDedup(scope, activeKeys)
}

// detectAliasCycles 检测运行时别名循环引用。
// 若 entry.Path 恰好等于另一个别名（或自身），则沿链追踪；形成环时标记
// entry.Available = false、entry.UnavailableReason = "alias_cycle"，并返回
// alias -> cycle_node 映射供 ValidateAll 统一去重告警（A-12-01）。
// 示例：runtimes: { node: "python", python: "node" } 会触发 node→python→node 循环标记。
// O-05-001 修复：跳过 builtin 来源的 entry，避免对内置 bash/sh 等产生误报
// （builtin entry 的 Path 是绝对路径如 /usr/bin/bash，不应被识别为别名引用）。
func detectAliasCycles(registry *RuntimeRegistry) map[string]string {
	if registry == nil {
		return nil
	}
	var cycleNodes map[string]string
	for alias, entry := range registry.entries {
		// 跳过 builtin 来源（路径是绝对路径，不会是别名引用）
		if entry.Source == RuntimeSourceBuiltin {
			continue
		}
		visited := map[string]bool{alias: true}
		cur := entry
		for {
			// A-12-2 修复：裸名指向自身（如 python3: python3）表示经由 PATH 查找，属于合法配置而非别名自环
			if cur.Path == cur.Alias && !filepath.IsAbs(cur.Path) {
				break
			}
			next, ok := registry.entries[cur.Path]
			if !ok {
				break // Path 不指向任何已知别名，非循环
			}
			// 跳过 builtin 作为下一跳（避免 builtin 路径被误识别为别名）
			if next.Source == RuntimeSourceBuiltin {
				break
			}
			// 若下一跳本身是裸名 PATH 查找（如 node -> python3 -> python3），链尾不是环
			if next.Path == next.Alias && !filepath.IsAbs(next.Path) {
				break
			}
			if visited[cur.Path] {
				// K-03-1 / A-12-01：纯状态标记，由 ValidateAll 统一去重告警
				entry.Available = false
				entry.UnavailableReason = "alias_cycle"
				if cycleNodes == nil {
					cycleNodes = make(map[string]string)
				}
				cycleNodes[alias] = cur.Path
				break
			}
			visited[cur.Path] = true
			cur = next
		}
	}
	return cycleNodes
}
