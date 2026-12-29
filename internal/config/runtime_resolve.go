package config

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/supdorg/supd/internal/errors"
)

// RegisterBuiltin 注册内置默认运行时。
// REQ-F-028: 内置默认 — bash=/bin/bash, sh=/bin/sh
// 优先级最低，被 config 和 scan 覆盖
//
// 变更（运行时优化方案 §3.1）：移除内置 python3/node（极简容器不预装它们，
// 每次校验会误报 WARN）；如需使用，请经 config.yaml.runtimes 显式声明或放入
// <baseDir>/runtimes/ 由扫描发现。
func RegisterBuiltin(registry *RuntimeRegistry) {
	builtins := map[string]string{
		"bash": "/bin/bash",
		"sh":   "/bin/sh",
	}
	for alias, path := range builtins {
		// 内置优先级最低，如果已存在更高优先级的条目则跳过
		if _, exists := registry.entries[alias]; exists {
			continue
		}
		registry.entries[alias] = &RuntimeEntry{
			Alias:  alias,
			Path:   path,
			Source: RuntimeSourceBuiltin,
		}
	}
}

// RegisterFromConfig 从 config.yaml 的 runtimes 配置注册运行时。
// REQ-F-028: config 来源优先级最高，覆盖同名内置和 scan 条目
func RegisterFromConfig(registry *RuntimeRegistry, runtimes map[string]string) {
	for alias, path := range runtimes {
		registry.entries[alias] = &RuntimeEntry{
			Alias:  alias,
			Path:   path,
			Source: RuntimeSourceConfig,
		}
	}
}

// RegisterFromScan 从 runtimes/ 目录扫描结果注册运行时。
// REQ-F-028: scan 来源优先级2，覆盖内置但不覆盖 config
func RegisterFromScan(registry *RuntimeRegistry, runtimes map[string]string) {
	for alias, path := range runtimes {
		// scan 不覆盖 config 来源的条目
		if existing, ok := registry.entries[alias]; ok && existing.Source == RuntimeSourceConfig {
			continue
		}
		registry.entries[alias] = &RuntimeEntry{
			Alias:  alias,
			Path:   path,
			Source: RuntimeSourceScan,
		}
	}
}

// Resolve 解析运行时别名，返回对应的运行时条目。
// REQ-F-028: 查找 entries[alias]
// REQ-F-029: 不可用的运行时返回 RUNTIME_NOT_FOUND 错误
//
// K-03-001 说明：本函数不递归解析 Path 字段。
// 即使用户配置 runtimes: { node: "python", python: "node" }（互相引用），
// Resolve("node") 也只会返回 Path="python" 的条目，不会递归调用 Resolve("python")，
// 因此不会发生栈溢出。扩展执行时 entry.Path 作为命令名直接传给 exec.Command，
// 由 exec 在 PATH 中查找可执行文件；若未找到则启动失败，不会循环。
//
// 循环引用检测在 ValidateAll 中执行（detectAliasCycles），
// 配置加载阶段就会输出警告，便于用户修正错误配置。
func Resolve(registry *RuntimeRegistry, alias string) (*RuntimeEntry, error) {
	entry, ok := registry.entries[alias]
	if !ok {
		return nil, errors.NewServiceError(
			errors.ErrRuntimeNotFound,
			fmt.Sprintf("runtime %q not found in registry", alias),
		).WithDetails(map[string]any{"alias": alias})
	}
	if !entry.Available {
		code := errors.ErrRuntimeNotFound
		if entry.UnavailableReason == "not_executable" {
			code = errors.ErrRuntimeNotExecutable
		}
		return nil, errors.NewServiceError(
			code,
			fmt.Sprintf("runtime %q is not available (path: %s)", alias, entry.Path),
		).WithDetails(map[string]any{
			"alias":  alias,
			"path":   entry.Path,
			"source": string(entry.Source),
			"reason": entry.UnavailableReason,
		})
	}
	return entry, nil
}

// List 列出所有已注册运行时，按别名排序。
// REQ-F-028: 前端下拉选项展示所有已注册运行时
func List(registry *RuntimeRegistry) []*RuntimeEntry {
	result := make([]*RuntimeEntry, 0, len(registry.entries))
	for _, entry := range registry.entries {
		result = append(result, entry)
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].Alias < result[j].Alias
	})
	return result
}

// BuildRegistryAt 按三层优先级构建运行时注册表，并将 config 来源的相对路径基于 baseDir 解析。
// 裸命令或别名引用（不含路径分隔符）保留原值，交由 PATH 查找或别名解析器处理。
func BuildRegistryAt(baseDir string, configRuntimes map[string]string, scanRuntimes map[string]string) *RuntimeRegistry {
	resolved := make(map[string]string, len(configRuntimes))
	for alias, path := range configRuntimes {
		if strings.Contains(path, "/") || strings.Contains(path, string(filepath.Separator)) {
			resolved[alias] = ResolvePath(baseDir, path)
		} else {
			resolved[alias] = path
		}
	}
	scope := ""
	if baseDir != "" {
		scope = filepath.Clean(baseDir)
	}
	return buildRegistryWithScope(scope, resolved, scanRuntimes)
}

// BuildRegistry 便捷函数：按三层优先级构建完整的运行时注册表。
// REQ-F-028: 优先级 config > scan > builtin
// REQ-F-029: 构建完成后校验所有运行时可用性
func BuildRegistry(configRuntimes map[string]string, scanRuntimes map[string]string) *RuntimeRegistry {
	return buildRegistryWithScope("", configRuntimes, scanRuntimes)
}

func buildRegistryWithScope(scope string, configRuntimes map[string]string, scanRuntimes map[string]string) *RuntimeRegistry {
	registry := NewRuntimeRegistry()
	registry.scope = scope

	// 第1层：注册内置默认（最低优先级）
	RegisterBuiltin(registry)

	// 第2层：注册 scan 来源（覆盖内置，不覆盖 config）
	RegisterFromScan(registry, scanRuntimes)

	// 第3层：注册 config 来源（最高优先级，覆盖一切）
	RegisterFromConfig(registry, configRuntimes)

	// 校验所有运行时可用性
	ValidateAll(registry)

	return registry
}
