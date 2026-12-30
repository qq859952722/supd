package api

import (
	"bytes"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"go.yaml.in/yaml/v4"

	"github.com/supdorg/supd/internal/config"
	svcerr "github.com/supdorg/supd/internal/errors"
)

// --- SettingsProvider 适配器 ---

type ConfigSettingsProvider struct {
	mu              sync.RWMutex
	notifyMu        sync.Mutex // 串行化对外广播，锁序恒为 notifyMu -> mu
	Config          *config.Config
	BaseDir         string
	OnConfigUpdated func(*config.Config)
}

func cloneStringSlice(src []string) []string {
	if src == nil {
		return nil
	}
	cp := make([]string, len(src))
	copy(cp, src)
	return cp
}

func cloneBoolPtr(src *bool) *bool {
	if src == nil {
		return nil
	}
	v := *src
	return &v
}

func cloneIntPtr(src *int) *int {
	if src == nil {
		return nil
	}
	v := *src
	return &v
}

func cloneSettings(src config.Settings) config.Settings {
	cp := src
	cp.LocalNetworks = cloneStringSlice(src.LocalNetworks)
	cp.OrphanGuard.IgnoreCommands = cloneStringSlice(src.OrphanGuard.IgnoreCommands)
	cp.OrphanGuard.CleanupOnServiceStop = cloneBoolPtr(src.OrphanGuard.CleanupOnServiceStop)
	cp.OrphanGuard.NotifyOnAction = cloneBoolPtr(src.OrphanGuard.NotifyOnAction)
	cp.StorageGuard.Enabled = cloneBoolPtr(src.StorageGuard.Enabled)
	return cp
}

func cloneDefaultRestart(src config.DefaultRestart) config.DefaultRestart {
	cp := src
	cp.Restart.BackoffMs = cloneIntPtr(src.Restart.BackoffMs)
	cp.Restart.MaxBackoffMs = cloneIntPtr(src.Restart.MaxBackoffMs)
	cp.Restart.Multiplier = cloneIntPtr(src.Restart.Multiplier)
	cp.Restart.MaxRetries = cloneIntPtr(src.Restart.MaxRetries)
	cp.Restart.ResetAfterSeconds = cloneIntPtr(src.Restart.ResetAfterSeconds)
	return cp
}

func cloneConfig(src *config.Config) *config.Config {
	if src == nil {
		return &config.Config{}
	}
	cp := *src
	cp.Settings = cloneSettings(src.Settings)
	cp.Defaults = cloneDefaultRestart(src.Defaults)
	if src.Runtimes != nil {
		cp.Runtimes = make(map[string]string, len(src.Runtimes))
		for k, v := range src.Runtimes {
			cp.Runtimes[k] = v
		}
	}
	cp.EnvFiles = cloneStringSlice(src.EnvFiles)
	cp.ExtensionDirs = cloneStringSlice(src.ExtensionDirs)
	return &cp
}

func (p *ConfigSettingsProvider) commitCandidateLocked(candidate *config.Config, validateSettings bool) (*config.Config, error) {
	if validateSettings {
		config.SetDefaults(candidate)
		if err := config.ValidateConfig(candidate); err != nil {
			return nil, svcerr.NewServiceError(svcerr.ErrInvalidRequest, fmt.Sprintf("invalid settings: %v", err))
		}
		// K-06-1：写入口对 orphan_guard.ignore_commands 执行严格校验（存量启动宽容、增量写入严管）
		if err := config.ValidateOrphanIgnoreCommands(&candidate.Settings.OrphanGuard); err != nil {
			return nil, svcerr.NewServiceError(svcerr.ErrInvalidRequest, fmt.Sprintf("invalid settings: %v", err))
		}
	}
	if err := p.writeConfigFileLocked(candidate); err != nil {
		return nil, err
	}
	// 先原子落盘成功再替换不可变 *config.Config 指针与进程级扩展硬上限（K-04-3），杜绝失败提前污染
	p.Config = candidate
	if candidate != nil && candidate.Settings.ExtensionHardLimitSeconds > 0 {
		config.SetExtensionHardLimit(candidate.Settings.ExtensionHardLimitSeconds)
	}
	return candidate, nil
}

// notifyUpdated 串行化对外广播最新已提交配置快照，避免并发写操作在锁外乱序通知
// 导致下游 Server/OrphanGuard/StorageGuard 被旧快照倒退覆盖（H-07-EX-01）。
func (p *ConfigSettingsProvider) notifyUpdated(cfg *config.Config) {
	if cfg == nil || p.OnConfigUpdated == nil {
		return
	}
	p.notifyMu.Lock()
	defer p.notifyMu.Unlock()
	p.mu.RLock()
	latest := p.Config
	p.mu.RUnlock()
	if latest == nil {
		latest = cfg
	}
	p.OnConfigUpdated(cloneConfig(latest))
}

// MutateOrphanIgnoreCommands 在单一临界区内原子增删 orphan_guard.ignore_commands 并落盘（H-07-EX-01），
// 消除 OnPersistIgnoreCommand 回调锁外 GetSettings→mutate→UpdateSettings 的 TOCTOU 丢失更新。
func (p *ConfigSettingsProvider) MutateOrphanIgnoreCommands(cmd string, add bool) error {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return svcerr.NewServiceError(svcerr.ErrInvalidRequest, "command is required")
	}
	if add {
		if err := config.ValidateOrphanIgnoreCommands(&config.OrphanGuardConfig{IgnoreCommands: []string{cmd}}); err != nil {
			return svcerr.NewServiceError(svcerr.ErrInvalidRequest, fmt.Sprintf("invalid settings: %v", err))
		}
	}
	p.mu.Lock()
	candidate := cloneConfig(p.Config)
	list := candidate.Settings.OrphanGuard.IgnoreCommands
	changed := false
	if add {
		exists := false
		for _, item := range list {
			if item == cmd {
				exists = true
				break
			}
		}
		if !exists {
			list = append(list, cmd)
			changed = true
		}
	} else {
		filtered := make([]string, 0, len(list))
		for _, item := range list {
			if item == cmd {
				changed = true
				continue
			}
			filtered = append(filtered, item)
		}
		list = filtered
	}
	if !changed {
		p.mu.Unlock()
		return nil
	}
	candidate.Settings.OrphanGuard.IgnoreCommands = list
	committed, err := p.commitCandidateLocked(candidate, true)
	p.mu.Unlock()
	if err != nil {
		return err
	}
	p.notifyUpdated(committed)
	return nil
}

func (p *ConfigSettingsProvider) GetSettings() *config.Settings {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.Config == nil {
		return &config.Settings{}
	}
	cp := cloneSettings(p.Config.Settings)
	return &cp
}

func (p *ConfigSettingsProvider) UpdateSettings(settings *config.Settings) error {
	if settings == nil {
		return nil
	}
	p.mu.Lock()
	candidate := cloneConfig(p.Config)
	// F-06-001 修复：保留原 auth_token，防止前端未传该字段时被清空
	next := cloneSettings(*settings)
	if next.AuthToken == "" {
		next.AuthToken = candidate.Settings.AuthToken
	}
	if next.AuthMode == "" && candidate.Settings.AuthMode != "" {
		next.AuthMode = candidate.Settings.AuthMode
	}
	candidate.Settings = next
	committed, err := p.commitCandidateLocked(candidate, true)
	p.mu.Unlock()
	if err != nil {
		return err
	}
	p.notifyUpdated(committed)
	return nil
}

// ApplySettingsJSON 在单一临界区内对当前配置深拷贝执行部分 JSON 更新并一次原子落盘（B-06-2/H-EX-01）。
func (p *ConfigSettingsProvider) ApplySettingsJSON(body []byte) error {
	p.mu.Lock()
	candidate := cloneConfig(p.Config)
	origToken := candidate.Settings.AuthToken
	origMode := candidate.Settings.AuthMode

	req := SettingsUpdateRequest{
		Settings: candidate.Settings,
	}
	if err := json.Unmarshal(body, &req); err != nil {
		p.mu.Unlock()
		return svcerr.NewServiceError(svcerr.ErrInvalidRequest, "invalid request body: "+err.Error())
	}
	// C-01 / K-06-1：在 SetDefaults 之前拦截显式传入 0 的正数守护阈值，与 config.yaml 启动加载口径一致
	if err := config.ValidateExplicitZeroGuardFieldsJSON(body); err != nil {
		p.mu.Unlock()
		return svcerr.NewServiceError(svcerr.ErrInvalidRequest, fmt.Sprintf("invalid settings: %v", err))
	}
	if req.Settings.AuthToken == "" {
		req.Settings.AuthToken = origToken
	}
	if req.Settings.AuthMode == "" && origMode != "" {
		req.Settings.AuthMode = origMode
	}
	candidate.Settings = req.Settings
	if req.EnvFiles != nil {
		candidate.EnvFiles = req.EnvFiles
	}
	if req.ExtensionDirs != nil {
		candidate.ExtensionDirs = req.ExtensionDirs
	}
	if req.Defaults != nil {
		candidate.Defaults = *req.Defaults
	}

	committed, err := p.commitCandidateLocked(candidate, true)
	p.mu.Unlock()
	if err != nil {
		return err
	}
	p.notifyUpdated(committed)
	return nil
}

func (p *ConfigSettingsProvider) GetEnv() (*config.EnvFile, error) {
	envPath := filepath.Join(p.BaseDir, "env", "00-base.yaml")
	env, err := config.LoadEnv(envPath)
	if err != nil {
		if stderrors.Is(err, os.ErrNotExist) {
			return &config.EnvFile{Env: make(map[string]config.EnvVar)}, nil
		}
		slog.Warn("failed to load global base env file", "path", envPath, "error", err)
		return nil, svcerr.NewServiceError(svcerr.ErrInternal, fmt.Sprintf("load env file failed: %v", err))
	}
	return env, nil
}

func (p *ConfigSettingsProvider) UpdateEnv(envFile *config.EnvFile) error {
	if envFile == nil {
		return nil
	}
	if err := config.ValidateEnv(envFile); err != nil {
		return svcerr.NewServiceError(svcerr.ErrInvalidRequest, err.Error())
	}
	envPath := filepath.Join(p.BaseDir, "env", "00-base.yaml")
	data, err := yaml.Marshal(envFile)
	if err != nil {
		return fmt.Errorf("marshal env file: %w", err)
	}
	return atomicWriteFile(envPath, data, 0644)
}

func (p *ConfigSettingsProvider) SetConfig(cfg *config.Config) {
	if cfg == nil {
		return
	}
	p.mu.Lock()
	p.Config = cloneConfig(cfg)
	p.mu.Unlock()
}

func (p *ConfigSettingsProvider) GetRuntimesConfig() map[string]string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.Config == nil || p.Config.Runtimes == nil {
		return nil
	}
	cp := make(map[string]string, len(p.Config.Runtimes))
	for k, v := range p.Config.Runtimes {
		cp[k] = v
	}
	return cp
}

func (p *ConfigSettingsProvider) UpdateRuntimesConfig(runtimes map[string]string) error {
	if err := config.ValidateRuntimes(runtimes); err != nil {
		return svcerr.NewServiceError(svcerr.ErrInvalidRequest, err.Error())
	}
	p.mu.Lock()
	candidate := cloneConfig(p.Config)
	candidate.Runtimes = runtimes
	committed, err := p.commitCandidateLocked(candidate, false)
	p.mu.Unlock()
	if err != nil {
		return err
	}
	p.notifyUpdated(committed)
	return nil
}

// GetEnvFiles 返回全局环境变量文件列表
func (p *ConfigSettingsProvider) GetEnvFiles() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.Config == nil {
		return nil
	}
	return append([]string(nil), p.Config.EnvFiles...)
}

// UpdateEnvFiles 更新全局环境变量文件加载顺序
// REQ-D-006: env_files 不影响已运行服务；新启动的服务用新 env
func (p *ConfigSettingsProvider) UpdateEnvFiles(files []string) error {
	if err := config.ValidatePathList("env_files", files); err != nil {
		return svcerr.NewServiceError(svcerr.ErrInvalidRequest, err.Error())
	}
	p.mu.Lock()
	candidate := cloneConfig(p.Config)
	candidate.EnvFiles = files
	committed, err := p.commitCandidateLocked(candidate, false)
	p.mu.Unlock()
	if err != nil {
		return err
	}
	p.notifyUpdated(committed)
	return nil
}

// GetExtensionDirs 返回全局扩展目录列表
func (p *ConfigSettingsProvider) GetExtensionDirs() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.Config == nil {
		return nil
	}
	return append([]string(nil), p.Config.ExtensionDirs...)
}

// UpdateExtensionDirs 更新全局扩展目录
// 注意：更改后需要重新扫描扩展，扩展列表会变化
func (p *ConfigSettingsProvider) UpdateExtensionDirs(dirs []string) error {
	if err := config.ValidatePathList("extension_dirs", dirs); err != nil {
		return svcerr.NewServiceError(svcerr.ErrInvalidRequest, err.Error())
	}
	p.mu.Lock()
	candidate := cloneConfig(p.Config)
	candidate.ExtensionDirs = dirs
	committed, err := p.commitCandidateLocked(candidate, false)
	p.mu.Unlock()
	if err != nil {
		return err
	}
	p.notifyUpdated(committed)
	return nil
}

// GetDefaults 返回全局默认重启策略
func (p *ConfigSettingsProvider) GetDefaults() config.DefaultRestart {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.Config == nil {
		return config.DefaultRestart{}
	}
	return cloneDefaultRestart(p.Config.Defaults)
}

// UpdateDefaults 更新全局默认重启策略
// REQ-2.4.6: defaults.restart 立即生效
func (p *ConfigSettingsProvider) UpdateDefaults(defaults config.DefaultRestart) error {
	if err := config.ValidateRestartDefaults(&defaults.Restart); err != nil {
		return svcerr.NewServiceError(svcerr.ErrInvalidRequest, err.Error())
	}
	p.mu.Lock()
	candidate := cloneConfig(p.Config)
	candidate.Defaults = cloneDefaultRestart(defaults)
	committed, err := p.commitCandidateLocked(candidate, false)
	p.mu.Unlock()
	if err != nil {
		return err
	}
	p.notifyUpdated(committed)
	return nil
}

// mergeYAMLMappingPreserveComments 递归将 src 映射节点合并入 dst，保留原有键顺序、段注释与行内注释，
// 同时移除 dst 中已不存在于 src 的键，确保删除操作（如移除 runtime/可选字段）准确落盘。
func mergeYAMLMappingPreserveComments(dst, src *yaml.Node) {
	if dst == nil || src == nil || dst.Kind != yaml.MappingNode || src.Kind != yaml.MappingNode {
		return
	}

	srcKeys := make(map[string]struct{}, len(src.Content)/2)
	for i := 0; i+1 < len(src.Content); i += 2 {
		srcKeys[src.Content[i].Value] = struct{}{}
	}

	// 删除 src 中已不存在的键
	filtered := make([]*yaml.Node, 0, len(dst.Content))
	for i := 0; i+1 < len(dst.Content); i += 2 {
		if _, keep := srcKeys[dst.Content[i].Value]; keep {
			filtered = append(filtered, dst.Content[i], dst.Content[i+1])
		}
	}
	dst.Content = filtered

	// 按 src 更新或追加键
	for i := 0; i+1 < len(src.Content); i += 2 {
		key := src.Content[i].Value
		srcVal := src.Content[i+1]
		idx, dstVal := yamlMapGet(dst, key)
		if idx < 0 {
			dst.Content = append(dst.Content, src.Content[i], srcVal)
			continue
		}
		if dstVal.Kind == yaml.MappingNode && srcVal.Kind == yaml.MappingNode {
			mergeYAMLMappingPreserveComments(dstVal, srcVal)
			continue
		}
		// 标量/序列直接替换值节点，但保留原有注释
		if srcVal.HeadComment == "" {
			srcVal.HeadComment = dstVal.HeadComment
		}
		if srcVal.LineComment == "" {
			srcVal.LineComment = dstVal.LineComment
		}
		if srcVal.FootComment == "" {
			srcVal.FootComment = dstVal.FootComment
		}
		dst.Content[idx+1] = srcVal
	}
}

// mergeConfigYAMLAST 将新配置以 YAML AST 局部写回方式合入现有 config.yaml，保留手写注释与键顺序（C-02 / DEV-033）。
func mergeConfigYAMLAST(existingYAML []byte, cfg *config.Config) ([]byte, error) {
	srcRoot, err := marshalToYAMLNode(cfg)
	if err != nil {
		return nil, fmt.Errorf("marshal config: %w", err)
	}
	if len(bytes.TrimSpace(existingYAML)) == 0 {
		return yaml.Marshal(cfg)
	}
	dstDoc, err := config.SafeParseNode(existingYAML, config.DefaultSafeYAMLOptions)
	if err != nil || dstDoc == nil || dstDoc.Kind != yaml.DocumentNode || len(dstDoc.Content) == 0 || dstDoc.Content[0].Kind != yaml.MappingNode {
		return yaml.Marshal(cfg)
	}
	mergeYAMLMappingPreserveComments(dstDoc.Content[0], srcRoot)

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(dstDoc); err != nil {
		_ = enc.Close()
		return nil, fmt.Errorf("encode merged config yaml: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("close yaml encoder: %w", err)
	}
	return buf.Bytes(), nil
}

func (p *ConfigSettingsProvider) writeConfigFileLocked(cfg *config.Config) error {
	configPath := filepath.Join(p.BaseDir, "config.yaml")
	existing, _ := os.ReadFile(configPath)
	data, err := mergeConfigYAMLAST(existing, cfg)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	// H-05-001 + H07-01 修复：.supd-tmp-* 原子写入 + 强制 0600 权限，零窗口收紧既有权限并防崩溃截断
	return atomicWriteFile(configPath, data, 0600)
}
