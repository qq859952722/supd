package api

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"go.yaml.in/yaml/v4"

	"github.com/supdorg/supd/internal/config"
)

// --- SettingsProvider 适配器 ---

type ConfigSettingsProvider struct {
	mu      sync.RWMutex
	Config  *config.Config
	BaseDir string
}

func (p *ConfigSettingsProvider) GetSettings() *config.Settings {
	p.mu.RLock()
	defer p.mu.RUnlock()
	cp := p.Config.Settings
	if p.Config.Settings.LocalNetworks != nil {
		cp.LocalNetworks = append([]string(nil), p.Config.Settings.LocalNetworks...)
	}
	if p.Config.Settings.OrphanGuard.IgnoreCommands != nil {
		cp.OrphanGuard.IgnoreCommands = append([]string(nil), p.Config.Settings.OrphanGuard.IgnoreCommands...)
	}
	return &cp
}

func (p *ConfigSettingsProvider) UpdateSettings(settings *config.Settings) error {
	if settings == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	// F-06-001 修复：保留原 auth_token，防止前端未传该字段时被清空
	next := *settings
	if next.AuthToken == "" {
		next.AuthToken = p.Config.Settings.AuthToken
	}
	if next.AuthMode == "" && p.Config.Settings.AuthMode != "" {
		next.AuthMode = p.Config.Settings.AuthMode
	}
	candidate := *p.Config
	candidate.Settings = next
	config.SetDefaults(&candidate)
	if err := config.ValidateConfig(&candidate); err != nil {
		return fmt.Errorf("invalid settings: %w", err)
	}
	p.Config.Settings = candidate.Settings
	return p.writeConfigFileLocked()
}

func (p *ConfigSettingsProvider) GetEnv() (*config.EnvFile, error) {
	envPath := filepath.Join(p.BaseDir, "env", "00-base.yaml")
	env, err := config.LoadEnv(envPath)
	if err != nil {
		// env 文件不存在时返回空对象而非错误
		return &config.EnvFile{Env: make(map[string]config.EnvVar)}, nil
	}
	return env, nil
}

func (p *ConfigSettingsProvider) UpdateEnv(envFile *config.EnvFile) error {
	if envFile == nil {
		return nil
	}
	envPath := filepath.Join(p.BaseDir, "env", "00-base.yaml")
	if err := os.MkdirAll(filepath.Dir(envPath), 0755); err != nil {
		return fmt.Errorf("create env dir: %w", err)
	}
	data, err := yaml.Marshal(envFile)
	if err != nil {
		return fmt.Errorf("marshal env file: %w", err)
	}
	return os.WriteFile(envPath, data, 0644)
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
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Config.Runtimes = runtimes
	return p.writeConfigFileLocked()
}

// GetEnvFiles 返回全局环境变量文件列表
func (p *ConfigSettingsProvider) GetEnvFiles() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return append([]string(nil), p.Config.EnvFiles...)
}

// UpdateEnvFiles 更新全局环境变量文件加载顺序
// REQ-D-006: env_files 不影响已运行服务；新启动的服务用新 env
func (p *ConfigSettingsProvider) UpdateEnvFiles(files []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Config.EnvFiles = files
	return p.writeConfigFileLocked()
}

// GetExtensionDirs 返回全局扩展目录列表
func (p *ConfigSettingsProvider) GetExtensionDirs() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return append([]string(nil), p.Config.ExtensionDirs...)
}

// UpdateExtensionDirs 更新全局扩展目录
// 注意：更改后需要重新扫描扩展，扩展列表会变化
func (p *ConfigSettingsProvider) UpdateExtensionDirs(dirs []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Config.ExtensionDirs = dirs
	return p.writeConfigFileLocked()
}

// GetDefaults 返回全局默认重启策略
func (p *ConfigSettingsProvider) GetDefaults() config.DefaultRestart {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.Config.Defaults
}

// UpdateDefaults 更新全局默认重启策略
// REQ-2.4.6: defaults.restart 立即生效
func (p *ConfigSettingsProvider) UpdateDefaults(defaults config.DefaultRestart) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Config.Defaults = defaults
	return p.writeConfigFileLocked()
}

func (p *ConfigSettingsProvider) writeConfigFileLocked() error {
	configPath := filepath.Join(p.BaseDir, "config.yaml")
	data, err := yaml.Marshal(p.Config)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	// H-05-001 修复：config.yaml 含明文 auth_token，以 0600 落盘防止同机非特权进程读取
	return os.WriteFile(configPath, data, 0600)
}
