package api

import (
	"sync"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/watch"
)

// --- StateProvider 适配器 ---

type CoreStateProvider struct {
	mu            sync.RWMutex
	// SharedMu 可选共享读写锁（EX-2 修复：与 CoreServiceOperator / run.go 共享同一把锁保护 StateMachines 与 RestartEngines）
	SharedMu      *sync.RWMutex
	StateMachines map[string]*core.StateMachine
	ProcessMgr    *core.ProcessManager
	Discovery     *watch.DiscoveryResult
	Config        *config.Config
	StartTime     time.Time
	// D-05-001 修复：从 RestartEngine 获取实际重启次数
	RestartEngines map[string]*core.RestartEngine
	// Runtime 非 nil 时由 ServiceRuntime 作为唯一权威来源（SetDiscovery 变为 no-op，消除双管理冲突）
	Runtime *core.ServiceRuntime
}

func (p *CoreStateProvider) rwMu() *sync.RWMutex {
	if p.SharedMu != nil {
		return p.SharedMu
	}
	return &p.mu
}

// SetDiscovery 热重载时更新 Discovery 引用并为新发现的服务创建状态机
// N-04-001 修复：providers 持有 Discovery 指针值拷贝，reload 后需要显式更新
// 修复：目录被删除的服务需从 StateMachines 中移除（§2.4.2: 服务目录被删→卸载该服务）
func (p *CoreStateProvider) SetDiscovery(d *watch.DiscoveryResult) {
	if p == nil || d == nil {
		return
	}
	if p.Runtime != nil {
		return
	}
	var closedSMs []*core.StateMachine
	p.rwMu().Lock()
	p.Discovery = d
	// 为新发现的服务创建状态机（已存在的保留运行状态）
	if d.Services != nil {
		for name, svc := range d.Services {
			if svc == nil || svc.Config == nil {
				continue
			}
			if _, ok := p.StateMachines[name]; !ok {
				sm := core.NewStateMachine()
				sm.SetName(name)
				if p.ProcessMgr != nil {
					svcName := name
					pm := p.ProcessMgr
					sm.SetPIDProvider(func() int {
						if proc, exists := pm.Get(svcName); exists && proc != nil {
							return proc.PID()
						}
						return 0
					})
				}
				p.StateMachines[name] = sm
			}
		}
		// 移除已删除目录的服务（不在新 Discovery 中且未运行的服务），锁外 Close（B-04-01）
		for name, sm := range p.StateMachines {
			if _, exists := d.Services[name]; !exists {
				state := sm.Current()
				if state != core.StateStarting && state != core.StateUp &&
					state != core.StateReady && state != core.StateStopping {
					delete(p.StateMachines, name)
					if sm != nil {
						closedSMs = append(closedSMs, sm)
					}
				}
			}
		}
	}
	p.rwMu().Unlock()
	for _, sm := range closedSMs {
		sm.Close()
	}
}

// SetConfig 热重载时并发安全更新全局配置引用。
func (p *CoreStateProvider) SetConfig(cfg *config.Config) {
	if p == nil || cfg == nil {
		return
	}
	p.rwMu().Lock()
	p.Config = cfg
	p.rwMu().Unlock()
}

func (p *CoreStateProvider) GetServiceState(name string) (ServiceStateInfo, bool) {
	var sm *core.StateMachine
	var ok bool
	var disc *watch.DiscoveryResult
	var engine *core.RestartEngine
	if p.Runtime != nil {
		sm, ok = p.Runtime.GetStateMachine(name)
		if snap := p.Runtime.Snapshot(); snap != nil {
			disc = snap.Discovery
		}
		engine, _ = p.Runtime.GetRestartEngine(name)
	} else {
		p.rwMu().RLock()
		sm, ok = p.StateMachines[name]
		disc = p.Discovery
		if p.RestartEngines != nil {
			engine = p.RestartEngines[name]
		}
		p.rwMu().RUnlock()
	}
	if !ok {
		// N-04-1 修复：配置损坏的服务无 StateMachine，但仍从 Discovery 暴露 config_errors
		if disc != nil {
			if svc, exists := disc.Services[name]; exists && svc != nil && svc.ParseError != "" {
				return ServiceStateInfo{
					Name:         name,
					State:        core.StateDown,
					ConfigPath:   svc.ConfigPath,
					Enabled:      false,
					ConfigErrors: []string{svc.ParseError},
				}, true
			}
		}
		return ServiceStateInfo{}, false
	}

	info := ServiceStateInfo{
		Name:    name,
		State:   sm.Current(),
		Enabled: true,
	}

	// 从 discovery 获取配置
	// D-05-01 修复：Discovery 为 nil 时跳过（热重载期间可能短暂为 nil）
	if disc != nil {
		if svc, ok := disc.Services[name]; ok {
			info.ConfigPath = svc.ConfigPath
			if svc.ParseError != "" {
				info.ConfigErrors = []string{svc.ParseError}
			}
			if svc.Config != nil {
				info.Config = svc.Config
				if svc.Config.Autostart != nil {
					info.Enabled = *svc.Config.Autostart
				}
			}
		}
	}

	// 从 ProcessMgr 获取 PID 和 Uptime（仅运行中状态）
	switch info.State {
	case core.StateStarting, core.StateUp, core.StateReady, core.StateStopping:
		if proc, ok := p.ProcessMgr.Get(name); ok {
			select {
			case <-proc.Done():
				// 进程已退出
			default:
				info.PID = proc.PID()
				info.Uptime = int64(time.Since(proc.StartTime()).Seconds())
			}
		}
	}

	// D-05-001 修复：从 RestartEngine 获取实际重启次数
	if engine != nil {
		info.RestartCount = engine.Retries()
	}

	return info, true
}

func (p *CoreStateProvider) ListServiceStates() map[string]ServiceStateInfo {
	var names []string
	if p.Runtime != nil {
		names = p.Runtime.ListServiceNames()
	} else {
		p.rwMu().RLock()
		seen := make(map[string]struct{}, len(p.StateMachines))
		names = make([]string, 0, len(p.StateMachines))
		for name := range p.StateMachines {
			seen[name] = struct{}{}
			names = append(names, name)
		}
		if p.Discovery != nil {
			for name, svc := range p.Discovery.Services {
				if svc != nil && svc.ParseError != "" {
					if _, exists := seen[name]; !exists {
						seen[name] = struct{}{}
						names = append(names, name)
					}
				}
			}
		}
		p.rwMu().RUnlock()
	}

	states := make(map[string]ServiceStateInfo, len(names))
	for _, name := range names {
		if info, ok := p.GetServiceState(name); ok {
			states[name] = info
		}
	}
	return states
}
