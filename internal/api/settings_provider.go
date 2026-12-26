package api

import (
	"encoding/json"
	stderrors "errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"go.yaml.in/yaml/v4"

	"github.com/supdorg/supd/internal/config"
	svcerr "github.com/supdorg/supd/internal/errors"
)

// --- SettingsProvider 适配器 ---

type ConfigSettingsProvider struct {
	mu              sync.RWMutex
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

func cloneConfig(src *config.Config) *config.Config {
	if src == nil {
		return &config.Config{}
	}
	cp := *src
	cp.Settings.LocalNetworks = cloneStringSlice(src.Settings.LocalNetworks)
	cp.Settings.OrphanGuard.IgnoreCommands = cloneStringSlice(src.Settings.OrphanGuard.IgnoreCommands)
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

func (p *ConfigSettingsProvider) notifyUpdated(cfg *config.Config) {
	if cfg != nil && p.OnConfigUpdated != nil {
		p.OnConfigUpdated(cfg)
	}
}

func (p *ConfigSettingsProvider) GetSettings() *config.Settings {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.Config == nil {
		return &config.Settings{}
	}
	cp := p.Config.Settings
	cp.LocalNetworks = cloneStringSlice(p.Config.Settings.LocalNetworks)
	cp.OrphanGuard.IgnoreCommands = cloneStringSlice(p.Config.Settings.OrphanGuard.IgnoreCommands)
	return &cp
}

func (p *ConfigSettingsProvider) UpdateSettings(settings *config.Settings) error {
	if settings == nil {
		return nil
	}
	p.mu.Lock()
	candidate := cloneConfig(p.Config)
	// F-06-001 修复：保留原 auth_token，防止前端未传该字段时被清空
	next := *settings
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
	p.Config = cfg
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
	return p.Config.Defaults
}

// UpdateDefaults 更新全局默认重启策略
// REQ-2.4.6: defaults.restart 立即生效
func (p *ConfigSettingsProvider) UpdateDefaults(defaults config.DefaultRestart) error {
	if err := config.ValidateRestartDefaults(&defaults.Restart); err != nil {
		return svcerr.NewServiceError(svcerr.ErrInvalidRequest, err.Error())
	}
	p.mu.Lock()
	candidate := cloneConfig(p.Config)
	candidate.Defaults = defaults
	committed, err := p.commitCandidateLocked(candidate, false)
	p.mu.Unlock()
	if err != nil {
		return err
	}
	p.notifyUpdated(committed)
	return nil
}

func (p *ConfigSettingsProvider) writeConfigFileLocked(cfg *config.Config) error {
	configPath := filepath.Join(p.BaseDir, "config.yaml")
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	// H-05-001 + H07-01 修复：.supd-tmp-* 原子写入 + 强制 0600 权限，零窗口收紧既有权限并防崩溃截断
	return atomicWriteFile(configPath, data, 0600)
}
