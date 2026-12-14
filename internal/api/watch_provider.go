package api

import (
	"sync"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/watch"
)

// --- WatchProvider 适配器 ---

type CoreWatchProvider struct {
	mu        sync.RWMutex
	Watcher   *watch.Watcher
	Discovery *watch.DiscoveryResult
	BaseDir   string
	LogDir    string
	Config    *config.Config
}

// SetDiscovery 热重载时更新 Discovery 引用
// N-04-001 修复：providers 持有 Discovery 指针值拷贝，reload 后需要显式更新
func (p *CoreWatchProvider) SetDiscovery(d *watch.DiscoveryResult) {
	if p == nil || d == nil {
		return
	}
	p.mu.Lock()
	p.Discovery = d
	p.mu.Unlock()
}

// SetConfig 热重载时并发安全更新全局配置引用。
func (p *CoreWatchProvider) SetConfig(cfg *config.Config) {
	if p == nil || cfg == nil {
		return
	}
	p.mu.Lock()
	p.Config = cfg
	p.mu.Unlock()
}

// snapshot 返回当前 Discovery 与 Config 的一致快照。
func (p *CoreWatchProvider) snapshot() (*watch.DiscoveryResult, *config.Config) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.Discovery, p.Config
}

// Enabled 返回运行期热重载是否可用（watcher 未被运行时错误禁用）。
func (p *CoreWatchProvider) Enabled() bool {
	return p != nil && p.Watcher != nil && p.Watcher.Enabled()
}

// Reason 返回 watcher 被禁用的原因，供 /api/system/diagnostic 展示降级状态。
func (p *CoreWatchProvider) Reason() string {
	if p == nil || p.Watcher == nil {
		return "watcher unavailable"
	}
	return p.Watcher.Reason()
}

func (p *CoreWatchProvider) ReloadConfig() error {
	_, cfg := p.snapshot()
	var extensionDirs []string
	if cfg != nil {
		extensionDirs = cfg.ExtensionDirs
	}
	disc := watch.NewDiscovery(p.BaseDir, p.LogDir, extensionDirs...)
	newDiscovery := disc.Scan()
	p.SetDiscovery(newDiscovery)
	return nil
}

func (p *CoreWatchProvider) GetDiscovery() *DiscoveryResultInfo {
	disc, _ := p.snapshot()
	if disc == nil {
		return nil
	}

	result := &DiscoveryResultInfo{
		Services:   make(map[string]ServiceDiscoveryInfo),
		GlobalExts: make(map[string]ExtensionDiscoveryInfo),
	}

	for name, svc := range disc.Services {
		sdi := ServiceDiscoveryInfo{
			Name:       name,
			ConfigPath: svc.ConfigPath,
			Extensions: make(map[string]ExtensionDiscoveryInfo),
		}
		for extName, ext := range svc.Extensions {
			sdi.Extensions[extName] = ExtensionDiscoveryInfo{
				Name:        extName,
				ConfigPath:  ext.ConfigPath,
				ServiceName: name,
			}
		}
		result.Services[name] = sdi
	}

	for name, ext := range disc.GlobalExts {
		result.GlobalExts[name] = ExtensionDiscoveryInfo{
			Name:       name,
			ConfigPath: ext.ConfigPath,
		}
	}

	return result
}
