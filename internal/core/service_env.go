package core

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/supdorg/supd/internal/config"
)

// BuildServiceProcessEnv 构建服务进程的环境变量切片。
//
// 规格 §2.2.4 环境变量层级合并 — 服务进程使用前 3 层（扩展私有 env 仅扩展执行时注入）：
//  1. supd 自身环境变量（os.Environ()，作为底层不被清除）
//  2. 全局 env 文件（按 cfg.EnvFiles 顺序加载，后者覆盖前者）
//  3. 服务 env（services/<svc>/env.yaml）
//
// enabled:false 的变量不注入；同名变量后者覆盖前者（包括 enabled 状态）。
//
// REQ-D-006: env_files 不影响已运行服务；新启动的服务用新 env
// REQ-F-027: env.yaml（服务）→ 需重启服务生效
//
// 公开供 api 包（CoreServiceOperator）在 API 启动/重启服务时复用同一 env 构造逻辑。
func BuildServiceProcessEnv(baseDir, serviceName string, envFiles []string) []string {
	return BuildServiceProcessEnvWithSystem(baseDir, serviceName, envFiles, nil)
}

// BuildServiceProcessEnvWithSystem 构建服务进程的环境变量切片（支持虚拟系统 4 层合并）。
//
// 合并优先级（低 -> 高）：
//  1. supd 自身环境变量（启用 sysCfg 时剥离外层 PATH，防止外层 Alpine/runtimes 路径混入虚拟系统）
//  2. 虚拟系统 system.yaml 的 env（若未显式声明 PATH，兜底注入标准系统 PATH）
//  3. 全局 env 文件（按 cfg.EnvFiles 顺序加载，后者覆盖前者）
//  4. 服务 env（services/<svc>/env.yaml）
func BuildServiceProcessEnvWithSystem(baseDir, serviceName string, envFiles []string, sysCfg *config.SystemConfig) []string {
	rawEnv := os.Environ()
	var env []string
	if sysCfg != nil {
		env = make([]string, 0, len(rawEnv)+len(sysCfg.Env)+1)
		for _, kv := range rawEnv {
			if strings.HasPrefix(kv, "PATH=") {
				continue
			}
			env = append(env, kv)
		}
		existingIdx := make(map[string]int, len(env))
		for i, kv := range env {
			if k, _, ok := strings.Cut(kv, "="); ok {
				existingIdx[k] = i
			}
		}
		hasPath := false
		for k, v := range sysCfg.Env {
			if k == "PATH" {
				hasPath = true
			}
			kv := k + "=" + v
			if i, ok := existingIdx[k]; ok {
				env[i] = kv
			} else {
				existingIdx[k] = len(env)
				env = append(env, kv)
			}
		}
		if !hasPath {
			env = append(env, "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
		}
	} else {
		env = rawEnv
	}

	// 收集 env.yaml 层（全局 + 服务）
	var layers []*config.EnvFile

	// Layer 2: 全局 env 文件（按 cfg.EnvFiles 顺序加载，后者覆盖前者）
	for _, relPath := range envFiles {
		if relPath == "" {
			continue
		}
		p := config.ResolvePath(baseDir, relPath)
		ef, err := config.LoadEnv(p)
		if err != nil {
			// 文件不存在是正常情况（用户可能未创建该 env 文件），静默跳过
			// 解析失败等其他错误记录警告，便于用户诊断
			if !errors.Is(err, os.ErrNotExist) {
				slog.Warn("load global env file failed", "path", p, "error", err)
			}
			continue
		}
		layers = append(layers, ef)
	}

	// Layer 3: 服务 env（services/<svc>/env.yaml）
	if serviceName != "" {
		svcEnvPath := filepath.Join(baseDir, "services", serviceName, "env.yaml")
		ef, err := config.LoadEnv(svcEnvPath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				slog.Warn("load service env file failed",
					"path", svcEnvPath, "service", serviceName, "error", err)
			}
		} else {
			layers = append(layers, ef)
		}
	}

	// 合并 env.yaml 层，注入 enabled 变量
	if len(layers) > 0 {
		merged := config.MergeEnv(layers...)
		injected := config.ToInjectEnv(merged)
		if len(injected) > 0 {
			existingIdx := make(map[string]int, len(env))
			for i, kv := range env {
				if k, _, ok := strings.Cut(kv, "="); ok {
					existingIdx[k] = i
				}
			}
			for k, v := range injected {
				kv := k + "=" + v
				if i, ok := existingIdx[k]; ok {
					env[i] = kv
				} else {
					env = append(env, kv)
				}
			}
		}
	}

	// 注入只读血缘溯源环境变量（供容器孤儿治理器与资源引擎精确归因）
	if serviceName != "" {
		env = setOrAppendEnv(env, "SUPD_ORIGIN", "service:"+serviceName)
	}
	if sysCfg != nil && sysCfg.Name != "" {
		env = setOrAppendEnv(env, "SUPD_VIRTUAL_SYSTEM", sysCfg.Name)
	}

	return env
}

func setOrAppendEnv(env []string, key, val string) []string {
	prefix := key + "="
	kv := prefix + val
	for i, existing := range env {
		if strings.HasPrefix(existing, prefix) {
			env[i] = kv
			return env
		}
	}
	return append(env, kv)
}
