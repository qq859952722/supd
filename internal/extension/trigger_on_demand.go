package extension

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/identity"
	"github.com/supdorg/supd/internal/watch"
)

// OnDemandTrigger 手动触发器
// REQ-D-004: type: on_demand — 手动触发（CLI/API/WebUI按钮），支持 action 选择
type OnDemandTrigger struct {
	dispatcher *Dispatcher
}

// NewOnDemandTrigger 创建手动触发器
// REQ-D-004: 初始化 on_demand 触发器
func NewOnDemandTrigger(dispatcher *Dispatcher) *OnDemandTrigger {
	return &OnDemandTrigger{
		dispatcher: dispatcher,
	}
}

// Trigger 手动触发扩展执行
// REQ-D-004: 手动触发入口，在 DiscoveryResult 中找到对应扩展，
// 验证扩展有匹配的 on_demand trigger 和 action，直接执行
// triggerSource 区分调用来源（规格 §2.2.5）：webui / cli
func (t *OnDemandTrigger) Trigger(ctx context.Context, extName, actionID, triggerUser, triggerSource string, discovery *watch.DiscoveryResult) (*RunResult, error) {
	// REQ-D-004: 在 DiscoveryResult 中找到对应扩展
	extEntry, svcName, err := findExtensionByName(discovery, extName)
	if err != nil {
		return nil, err
	}

	// REQ-D-004: 验证扩展有 on_demand trigger
	// R-06 修复：Meta=nil（meta.yaml 解析失败）时拒绝触发并返回明确错误
	if extEntry.Meta == nil {
		return nil, fmt.Errorf("extension %s: meta.yaml parse failed, cannot trigger", extName)
	}
	if extEntry.Meta.Enabled != nil && !*extEntry.Meta.Enabled {
		return nil, fmt.Errorf("extension %s is disabled", extName)
	}
	if extEntry.Meta.Triggers.OnDemand == nil || !*extEntry.Meta.Triggers.OnDemand {
		return nil, fmt.Errorf("extension %s: on_demand trigger not enabled", extName)
	}

	// REQ-D-004: 验证 action 存在
	// triggers 中的 action 字段引用 actions 的 id，触发时使用对应 action
	resolvedActionID := FindActionByID(extEntry.Meta, actionID)
	if actionID != "" && resolvedActionID != actionID {
		return nil, fmt.Errorf("extension %s: action %s not found", extName, actionID)
	}

	// REQ-D-004: 精确触发指定扩展，直接执行
	return t.triggerDirect(ctx, extEntry, resolvedActionID, svcName, triggerUser, triggerSource, discovery)
}

// triggerDirect 直接执行指定扩展的 on_demand 触发
// REQ-D-004: 精确触发指定扩展，不经过 Dispatcher 的通用匹配逻辑
func (t *OnDemandTrigger) triggerDirect(ctx context.Context, extEntry *watch.ExtensionEntry, actionID string, svcName, triggerUser, triggerSource string, discovery *watch.DiscoveryResult) (*RunResult, error) {
	workDir := buildWorkDir(t.dispatcher.baseDir, extEntry)

	var serviceDir string
	var serviceSystem string
	var serviceMounts []string
	var serviceROHost bool
	var serviceSpec identity.CredentialSpec
	if svcName != "" {
		serviceDir = filepath.Join(t.dispatcher.baseDir, "services", svcName)
		if discovery != nil {
			if svcEntry, ok := discovery.Services[svcName]; ok && svcEntry.Config != nil {
				serviceSpec = svcEntry.Config.ToCredentialSpec()
				serviceSystem = svcEntry.Config.System
				serviceMounts = svcEntry.Config.Mounts
				serviceROHost = svcEntry.Config.ReadOnlyHostSystem
			}
		}
	}

	// A-05-001 修复：TriggerSource 使用调用方传入的值（webui/cli），不再硬编码 "on_demand"
	// "on_demand" 是 EventType 值，不是 TriggerSource（规格 §2.2.5）
	tc := TriggerContext{
		EventType:                 "on_demand",
		TriggerSource:             triggerSource,
		TriggerUser:               triggerUser,
		ActionID:                  actionID,
		ServiceName:               svcName,
		ServiceDir:                serviceDir,
		ServiceSystem:             serviceSystem,
		ServiceMounts:             serviceMounts,
		ServiceReadOnlyHostSystem: serviceROHost,
		ServiceSpec:               serviceSpec,
		WorkDir:                   workDir,
		ExtensionEnvPath:          extEntry.EnvPath,
		ServiceLevel:              extEntry.ServiceName != "",
	}

	// B-05-001 修复：通过 ConcurrencyManager 执行，应用 concurrency 策略
	result, err := t.dispatcher.executeWithConcurrency(ctx, extEntry.Meta, tc, actionID, nil)
	if err != nil {
		return result, err
	}

	return result, nil
}

// findExtensionByScope 按服务作用域确定性查找扩展（serviceName 非空时仅查找对应服务，否则回退 findExtensionByName）
func findExtensionByScope(discovery *watch.DiscoveryResult, serviceName, extName string) (*watch.ExtensionEntry, string, error) {
	if discovery == nil {
		return nil, "", fmt.Errorf("extension %s: discovery result is nil", extName)
	}
	if serviceName != "" {
		if svcEntry, ok := discovery.Services[serviceName]; ok && svcEntry != nil {
			if extEntry, ok := svcEntry.Extensions[extName]; ok {
				return extEntry, serviceName, nil
			}
		}
		return nil, "", fmt.Errorf("extension %s/%s: not found in discovery result", serviceName, extName)
	}
	return findExtensionByName(discovery, extName)
}

// findExtensionByName 在 DiscoveryResult 中按名称确定性查找扩展
// REQ-D-004: 先查全局扩展，再按服务名字母序查服务级扩展（避免 Go map 遍历随机性）
func findExtensionByName(discovery *watch.DiscoveryResult, extName string) (*watch.ExtensionEntry, string, error) {
	if discovery == nil {
		return nil, "", fmt.Errorf("extension %s: discovery result is nil", extName)
	}
	// 先查全局扩展
	if extEntry, ok := discovery.GlobalExts[extName]; ok {
		return extEntry, "", nil
	}

	// 再按字母序查服务级扩展，确保多服务同名扩展结果确定
	svcNames := make([]string, 0, len(discovery.Services))
	for svcName := range discovery.Services {
		svcNames = append(svcNames, svcName)
	}
	sort.Strings(svcNames)
	for _, svcName := range svcNames {
		if svcEntry := discovery.Services[svcName]; svcEntry != nil {
			if extEntry, ok := svcEntry.Extensions[extName]; ok {
				return extEntry, svcName, nil
			}
		}
	}

	return nil, "", fmt.Errorf("extension %s: not found in discovery result", extName)
}

// validateActionID 验证 actionID 在扩展的 actions 列表中存在
// REQ-D-004: triggers.action 引用不存在的 id → 配置错误
func validateActionID(meta *config.ExtensionMeta, actionID string) bool {
	if actionID == "" {
		// 空 actionID 将使用第一个 action，始终有效
		return len(meta.Actions) > 0
	}
	for _, a := range meta.Actions {
		if a.ID == actionID {
			return true
		}
	}
	return false
}
