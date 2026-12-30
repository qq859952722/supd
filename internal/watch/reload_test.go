package watch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/supdorg/supd/internal/config"
)

// REQ-F-027: ClassifyChange 对 service.yaml 各字段正确分类

func TestClassifyServiceChange_Command(t *testing.T) {
	// REQ-F-027: command → NeedRestart
	old := &config.ServiceConfig{Command: []string{"old"}}
	new_ := &config.ServiceConfig{Command: []string{"new"}}

	changes := ClassifyChange("/etc/supd/services/myapp/service.yaml", old, new_)
	if len(changes) == 0 {
		t.Fatal("expected changes for command modification")
	}

	found := false
	for _, c := range changes {
		if c.Category == CategoryNeedRestart {
			for _, f := range c.Fields {
				if f == "command" {
					found = true
					if c.Detail != "重启服务后生效" {
						t.Errorf("expected detail '重启服务后生效', got '%s'", c.Detail)
					}
				}
			}
		}
	}
	if !found {
		t.Error("command change should be classified as NeedRestart")
	}
}

func TestClassifyServiceChange_User(t *testing.T) {
	// REQ-F-027: user → NeedRestart
	old := &config.ServiceConfig{User: "olduser"}
	new_ := &config.ServiceConfig{User: "newuser"}

	changes := ClassifyChange("/etc/supd/services/myapp/service.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryNeedRestart, "user")
}

func TestClassifyServiceChange_Group(t *testing.T) {
	// REQ-F-027: group → NeedRestart
	old := &config.ServiceConfig{Group: "oldgroup"}
	new_ := &config.ServiceConfig{Group: "newgroup"}

	changes := ClassifyChange("/etc/supd/services/myapp/service.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryNeedRestart, "group")
}

func TestClassifyServiceChange_Workdir(t *testing.T) {
	// REQ-F-027: workdir → NeedRestart
	old := &config.ServiceConfig{Workdir: "/old"}
	new_ := &config.ServiceConfig{Workdir: "/new"}

	changes := ClassifyChange("/etc/supd/services/myapp/service.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryNeedRestart, "workdir")
}

func TestClassifyServiceChange_DependsOn(t *testing.T) {
	// REQ-F-027: depends_on → NextStart
	old := &config.ServiceConfig{DependsOn: []string{"svc1"}}
	new_ := &config.ServiceConfig{DependsOn: []string{"svc2"}}

	changes := ClassifyChange("/etc/supd/services/myapp/service.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryNextStart, "depends_on")
}

func TestClassifyServiceChange_Readiness(t *testing.T) {
	// REQ-F-027: readiness → NextStart
	old := &config.ServiceConfig{Readiness: &config.ReadinessConfig{Type: "fd_notify"}}
	new_ := &config.ServiceConfig{Readiness: &config.ReadinessConfig{Type: "tcp_check", Port: 8080}}

	changes := ClassifyChange("/etc/supd/services/myapp/service.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryNextStart, "readiness")
}

func TestClassifyServiceChange_Restart(t *testing.T) {
	// REQ-F-027: restart → Immediate
	old := &config.ServiceConfig{Restart: &config.RestartConfig{Policy: "always"}}
	new_ := &config.ServiceConfig{Restart: &config.RestartConfig{Policy: "never"}}

	changes := ClassifyChange("/etc/supd/services/myapp/service.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "restart")
}

func TestClassifyServiceChange_Logging(t *testing.T) {
	// REQ-F-027: logging → Immediate
	enabled := true
	old := &config.ServiceConfig{Logging: &config.LoggingConfig{Enabled: &enabled, MaxSizeMB: 10}}
	newMaxMB := 20
	new_ := &config.ServiceConfig{Logging: &config.LoggingConfig{Enabled: &enabled, MaxSizeMB: newMaxMB}}

	changes := ClassifyChange("/etc/supd/services/myapp/service.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "logging")
}

func TestClassifyServiceChange_Tags(t *testing.T) {
	// REQ-F-027: tags → Immediate
	old := &config.ServiceConfig{Tags: []string{"old"}}
	new_ := &config.ServiceConfig{Tags: []string{"new"}}

	changes := ClassifyChange("/etc/supd/services/myapp/service.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "tags")
}

func TestClassifyServiceChange_Stop(t *testing.T) {
	// REQ-F-027: stop → Immediate
	old := &config.ServiceConfig{Stop: &config.StopConfig{GraceSeconds: 10}}
	new_ := &config.ServiceConfig{Stop: &config.StopConfig{GraceSeconds: 20}}

	changes := ClassifyChange("/etc/supd/services/myapp/service.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "stop")
}

func TestClassifyServiceChange_Signals(t *testing.T) {
	// REQ-F-027: signals → Immediate
	old := &config.ServiceConfig{Signals: &config.SignalsConfig{Reload: "SIGHUP"}}
	new_ := &config.ServiceConfig{Signals: &config.SignalsConfig{Reload: "SIGUSR1"}}

	changes := ClassifyChange("/etc/supd/services/myapp/service.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "signals")
}

func TestClassifyServiceChange_Package(t *testing.T) {
	// REQ-F-027: package → Immediate
	old := &config.ServiceConfig{Package: &config.PackageConfig{Default: "exclude"}}
	new_ := &config.ServiceConfig{Package: &config.PackageConfig{Default: "include"}}

	changes := ClassifyChange("/etc/supd/services/myapp/service.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "package")
}

func TestClassifyServiceChange_NoChange(t *testing.T) {
	// REQ-F-027: 无变更时返回空结果
	svc := &config.ServiceConfig{Command: []string{"run"}, User: "root"}
	changes := ClassifyChange("/etc/supd/services/myapp/service.yaml", svc, svc)
	if len(changes) != 0 {
		t.Errorf("expected no changes for identical configs, got %d", len(changes))
	}
}

func TestClassifyServiceChange_MultipleCategories(t *testing.T) {
	// REQ-F-027: 同一文件不同字段的变更应分属不同类别
	old := &config.ServiceConfig{
		Command:  []string{"old"},
		DependsOn: []string{"svc1"},
		Tags:     []string{"v1"},
	}
	new_ := &config.ServiceConfig{
		Command:  []string{"new"},
		DependsOn: []string{"svc2"},
		Tags:     []string{"v2"},
	}

	changes := ClassifyChange("/etc/supd/services/myapp/service.yaml", old, new_)

	categories := make(map[ChangeCategory][]string)
	for _, c := range changes {
		categories[c.Category] = append(categories[c.Category], c.Fields...)
	}

	if _, ok := categories[CategoryNeedRestart]; !ok {
		t.Error("expected NeedRestart category for command change")
	}
	if _, ok := categories[CategoryNextStart]; !ok {
		t.Error("expected NextStart category for depends_on change")
	}
	if _, ok := categories[CategoryImmediate]; !ok {
		t.Error("expected Immediate category for tags change")
	}
}

// REQ-F-027: ClassifyChange 对 meta.yaml 各字段正确分类

func TestClassifyExtensionChange_Triggers(t *testing.T) {
	// REQ-F-027: triggers → Immediate
	onDemand := true
	old := &config.ExtensionMeta{Triggers: config.Triggers{OnDemand: &onDemand}}
	onDemand2 := false
	new_ := &config.ExtensionMeta{Triggers: config.Triggers{OnDemand: &onDemand2}}

	changes := ClassifyChange("/etc/supd/extensions/myext/meta.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "triggers")
}

func TestClassifyExtensionChange_Actions(t *testing.T) {
	// REQ-F-027: actions → Immediate
	old := &config.ExtensionMeta{Actions: []config.Action{{ID: "act1", Label: "Act1"}}}
	new_ := &config.ExtensionMeta{Actions: []config.Action{{ID: "act2", Label: "Act2"}}}

	changes := ClassifyChange("/etc/supd/extensions/myext/meta.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "actions")
}

func TestClassifyExtensionChange_Concurrency(t *testing.T) {
	// REQ-F-027: concurrency → Immediate
	old := &config.ExtensionMeta{Concurrency: "serialize"}
	new_ := &config.ExtensionMeta{Concurrency: "parallel"}

	changes := ClassifyChange("/etc/supd/extensions/myext/meta.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "concurrency")
}

func TestClassifyExtensionChange_Timeout(t *testing.T) {
	// REQ-F-027: timeout → NextRun
	old := &config.ExtensionMeta{TimeoutSeconds: 600}
	new_ := &config.ExtensionMeta{TimeoutSeconds: 1200}

	changes := ClassifyChange("/etc/supd/extensions/myext/meta.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryNextRun, "timeout")
}

func TestClassifyExtensionChange_RunAs(t *testing.T) {
	// REQ-F-027: run_as → NextRun
	old := &config.ExtensionMeta{RunAs: "root"}
	new_ := &config.ExtensionMeta{RunAs: "nobody"}

	changes := ClassifyChange("/etc/supd/extensions/myext/meta.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryNextRun, "run_as")
}

func TestClassifyExtensionChange_NoChange(t *testing.T) {
	// REQ-F-027: 无变更时返回空
	ext := &config.ExtensionMeta{Concurrency: "serialize", TimeoutSeconds: 600}
	changes := ClassifyChange("/etc/supd/extensions/myext/meta.yaml", ext, ext)
	if len(changes) != 0 {
		t.Errorf("expected no changes for identical extension configs, got %d", len(changes))
	}
}

// TestClassifyExtensionChange_NilMeta_R06Regression 验证 R-06 修复的回归问题：
// 当 meta.yaml 解析失败导致 old 或 new 的 Meta 为 nil 时，热重载对比不应 panic，
// 而是归类为 Immediate 变更（解析状态转换）。
// 复现路径：discovery 保留 Meta=nil + ParseError 的 ExtensionEntry，
// 修复 meta.yaml 后 watcher 触发 Reload → compareGlobalExtensions → ClassifyChange。
// 注意：discovery 传入的是 (*config.ExtensionMeta)(nil)（typed nil），类型断言成功但指针为 nil。
func TestClassifyExtensionChange_NilMeta_R06Regression(t *testing.T) {
	// 用 typed nil 模拟 discovery 中 Meta=nil 的 ExtensionEntry 传入 ClassifyChange 的实际场景
	var nilMeta (*config.ExtensionMeta) = nil

	// 场景 1：old=nil（解析失败）→ new=有效 Meta（修复后）
	validMeta := &config.ExtensionMeta{
		Concurrency:    "serialize",
		TimeoutSeconds: 600,
	}
	changes := ClassifyChange("/etc/supd/extensions/broken/meta.yaml", nilMeta, validMeta)
	if len(changes) == 0 {
		t.Fatalf("expected Immediate change when meta.yaml recovers from parse failure, got 0")
	}
	if changes[0].Category != CategoryImmediate {
		t.Errorf("expected CategoryImmediate for nil→valid transition, got %s", changes[0].Category)
	}

	// 场景 2：old=有效 Meta → new=nil（破坏后）
	changes = ClassifyChange("/etc/supd/extensions/broken/meta.yaml", validMeta, nilMeta)
	if len(changes) == 0 {
		t.Fatalf("expected Immediate change when meta.yaml becomes invalid, got 0")
	}
	if changes[0].Category != CategoryImmediate {
		t.Errorf("expected CategoryImmediate for valid→nil transition, got %s", changes[0].Category)
	}

	// 场景 3：双 nil（持续解析失败，不应 panic 且不误报变更，与 classifyServiceChange 对齐，A-06-04）
	changes = ClassifyChange("/etc/supd/extensions/broken/meta.yaml", nilMeta, nilMeta)
	if len(changes) != 0 {
		t.Fatalf("expected 0 changes for nil→nil, got %v", changes)
	}
}

// TestClassifyServiceChange_NilConfig_NoPanic 验证 v0.3.3 回归修复：
// 服务 service.yaml 解析失败（Config == nil）时 ClassifyChange 与 Reload 均不可 panic。
func TestClassifyServiceChange_NilConfig_NoPanic(t *testing.T) {
	var nilCfg *config.ServiceConfig
	validCfg := &config.ServiceConfig{
		Name:    "svc",
		Command: config.CommandArgs{"/bin/true"},
	}

	if got := ClassifyChange("/etc/supd/services/bad/service.yaml", nilCfg, validCfg); len(got) != 1 || got[0].Category != CategoryImmediate {
		t.Fatalf("expected immediate change for nil->valid service config, got %v", got)
	}
	if got := ClassifyChange("/etc/supd/services/bad/service.yaml", validCfg, nilCfg); len(got) != 1 || got[0].Category != CategoryImmediate {
		t.Fatalf("expected immediate change for valid->nil service config, got %v", got)
	}
	if got := ClassifyChange("/etc/supd/services/bad/service.yaml", nilCfg, nilCfg); got != nil {
		t.Fatalf("expected nil for nil->nil service config, got %v", got)
	}

	oldDisc := &DiscoveryResult{
		Services: map[string]*ServiceEntry{
			"bad": {Name: "bad", ConfigPath: "/etc/supd/services/bad/service.yaml", Config: nil, ParseError: "bad yaml"},
		},
	}
	newDisc := &DiscoveryResult{
		Services: map[string]*ServiceEntry{
			"bad": {Name: "bad", ConfigPath: "/etc/supd/services/bad/service.yaml", Config: validCfg},
		},
	}
	rm := NewReloadManager(nil)
	_ = rm.Reload(oldDisc, newDisc)
	_ = rm.Reload(newDisc, oldDisc)
	_ = rm.Reload(oldDisc, oldDisc)
}

// REQ-F-027: ClassifyChange 对 config.yaml 各字段正确分类

func TestClassifyConfigChange_HTTPListen(t *testing.T) {
	// REQ-F-027: http_listen → NeedSupdRestart
	old := &config.Config{Settings: config.Settings{HTTPListen: ":8080"}}
	new_ := &config.Config{Settings: config.Settings{HTTPListen: ":9090"}}

	changes := ClassifyChange("/etc/supd/config.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryNeedSupdRestart, "settings.http_listen")
}

func TestClassifyConfigChange_AuthMode(t *testing.T) {
	// A-06-002: DynamicAuthMiddleware 已支持 auth_mode 运行期立即生效
	old := &config.Config{Settings: config.Settings{AuthMode: "local_skip"}}
	new_ := &config.Config{Settings: config.Settings{AuthMode: "always_token"}}

	changes := ClassifyChange("/etc/supd/config.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "settings.auth_mode")
}

func TestClassifyConfigChange_AuthToken(t *testing.T) {
	// A-06-002: DynamicAuthMiddleware + ConfigAuthProvider 已支持 auth_token 运行期立即生效
	old := &config.Config{Settings: config.Settings{AuthToken: "old-token"}}
	new_ := &config.Config{Settings: config.Settings{AuthToken: "new-token"}}

	changes := ClassifyChange("/etc/supd/config.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "settings.auth_token")
}

func TestClassifyConfigChange_LocalNetworks(t *testing.T) {
	// A-06-002: DynamicAuthMiddleware 已支持 local_networks 运行期立即生效
	old := &config.Config{Settings: config.Settings{LocalNetworks: []string{"10.0.0.0/8"}}}
	new_ := &config.Config{Settings: config.Settings{LocalNetworks: []string{"172.16.0.0/12"}}}

	changes := ClassifyChange("/etc/supd/config.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "settings.local_networks")
}

func TestClassifyConfigChange_LogLevel(t *testing.T) {
	// REQ-F-027: log_level → Immediate
	old := &config.Config{Settings: config.Settings{LogLevel: "info"}}
	new_ := &config.Config{Settings: config.Settings{LogLevel: "debug"}}

	changes := ClassifyChange("/etc/supd/config.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "settings.log_level")
}

func TestClassifyConfigChange_LogMaxSizeMB(t *testing.T) {
	// REQ-F-027: log_max_size_mb → Immediate
	old := &config.Config{Settings: config.Settings{LogMaxSizeMB: 10}}
	new_ := &config.Config{Settings: config.Settings{LogMaxSizeMB: 20}}

	changes := ClassifyChange("/etc/supd/config.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "settings.log_max_size_mb")
}

func TestClassifyConfigChange_ShutdownGraceSeconds(t *testing.T) {
	// REQ-F-027: shutdown_grace_seconds → Immediate
	old := &config.Config{Settings: config.Settings{ShutdownGraceSeconds: 30}}
	new_ := &config.Config{Settings: config.Settings{ShutdownGraceSeconds: 60}}

	changes := ClassifyChange("/etc/supd/config.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "settings.shutdown_grace_seconds")
}

func TestClassifyConfigChange_ExtensionDefaultTimeoutSeconds(t *testing.T) {
	// REQ-F-027: extension_default_timeout_seconds → Immediate
	old := &config.Config{Settings: config.Settings{ExtensionDefaultTimeoutSeconds: 600}}
	new_ := &config.Config{Settings: config.Settings{ExtensionDefaultTimeoutSeconds: 900}}

	changes := ClassifyChange("/etc/supd/config.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "settings.extension_default_timeout_seconds")
}

func TestClassifyConfigChange_MaxUploadSizeMB(t *testing.T) {
	// REQ-F-027: max_upload_size_mb → Immediate
	old := &config.Config{Settings: config.Settings{MaxUploadSizeMB: 100}}
	new_ := &config.Config{Settings: config.Settings{MaxUploadSizeMB: 200}}

	changes := ClassifyChange("/etc/supd/config.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "settings.max_upload_size_mb")
}

func TestClassifyConfigChange_DefaultsRestart(t *testing.T) {
	// REQ-F-027: defaults.restart → Immediate
	old := &config.Config{Defaults: config.DefaultRestart{Restart: config.RestartConfig{Policy: "always"}}}
	new_ := &config.Config{Defaults: config.DefaultRestart{Restart: config.RestartConfig{Policy: "never"}}}

	changes := ClassifyChange("/etc/supd/config.yaml", old, new_)
	assertCategoryForField(t, changes, CategoryImmediate, "defaults.restart")
}

func TestClassifyConfigChange_NoChange(t *testing.T) {
	// REQ-F-027: 无变更时返回空
	cfg := &config.Config{Settings: config.Settings{HTTPListen: ":8080"}}
	changes := ClassifyChange("/etc/supd/config.yaml", cfg, cfg)
	if len(changes) != 0 {
		t.Errorf("expected no changes for identical configs, got %d", len(changes))
	}
}

// REQ-F-027: ClassifyChange 对 env.yaml 正确分类

func TestClassifyChange_ServiceEnv(t *testing.T) {
	// REQ-F-027: env.yaml（服务）→ NeedRestart
	changes := ClassifyChange("/etc/supd/services/myapp/env.yaml", nil, nil)
	if len(changes) != 1 {
		t.Fatalf("expected 1 change, got %d", len(changes))
	}
	if changes[0].Category != CategoryNeedRestart {
		t.Errorf("expected CategoryNeedRestart, got %s", changes[0].Category)
	}
	if changes[0].Detail != "重启服务后生效" {
		t.Errorf("expected '重启服务后生效', got '%s'", changes[0].Detail)
	}
}

func TestClassifyChange_ExtensionEnv(t *testing.T) {
	// REQ-F-027: env.yaml（扩展）→ NextRun
	changes := ClassifyChange("/etc/supd/extensions/myext/env.yaml", nil, nil)
	if len(changes) != 1 {
		t.Fatalf("expected 1 change, got %d", len(changes))
	}
	if changes[0].Category != CategoryNextRun {
		t.Errorf("expected CategoryNextRun, got %s", changes[0].Category)
	}
	if changes[0].Detail != "下次运行生效" {
		t.Errorf("expected '下次运行生效', got '%s'", changes[0].Detail)
	}
}

func TestClassifyChange_GlobalEnv(t *testing.T) {
	// REQ-F-027: env/*.yaml（全局）→ NoImpact
	changes := ClassifyChange("/etc/supd/env/00-base.yaml", nil, nil)
	if len(changes) != 1 {
		t.Fatalf("expected 1 change, got %d", len(changes))
	}
	if changes[0].Category != CategoryNoImpact {
		t.Errorf("expected CategoryNoImpact, got %s", changes[0].Category)
	}
}

func TestClassifyChange_ServiceExtensionEnv(t *testing.T) {
	// REQ-F-027: 服务级扩展的 env.yaml → NextRun
	changes := ClassifyChange("/etc/supd/services/myapp/extensions/myext/env.yaml", nil, nil)
	if len(changes) != 1 {
		t.Fatalf("expected 1 change, got %d", len(changes))
	}
	if changes[0].Category != CategoryNextRun {
		t.Errorf("expected CategoryNextRun, got %s", changes[0].Category)
	}
}

func TestClassifyChange_UnknownFile(t *testing.T) {
	// 未知文件类型返回 nil
	changes := ClassifyChange("/etc/supd/unknown.txt", nil, nil)
	if len(changes) != 0 {
		t.Errorf("expected no changes for unknown file type, got %d", len(changes))
	}
}

// REQ-F-027: ReloadManager.Reload 生成正确的 ReloadResult

func TestReloadManager_ReloadWithServiceChanges(t *testing.T) {
	d := NewDiscovery("/etc/supd", "/var/log/supd")
	rm := NewReloadManager(d)

	oldResult := &DiscoveryResult{
		Services: map[string]*ServiceEntry{
			"myapp": {
				Name:       "myapp",
				ConfigPath: "/etc/supd/services/myapp/service.yaml",
				Config:     &config.ServiceConfig{Command: []string{"old"}, Tags: []string{"v1"}},
			},
		},
	}

	newResult := &DiscoveryResult{
		Services: map[string]*ServiceEntry{
			"myapp": {
				Name:       "myapp",
				ConfigPath: "/etc/supd/services/myapp/service.yaml",
				Config:     &config.ServiceConfig{Command: []string{"new"}, Tags: []string{"v2"}},
			},
		},
	}

	result := rm.Reload(oldResult, newResult)

	// command 变更 → NeedRestart → PendingChange
	// tags 变更 → Immediate → ImmediateChanges
	if len(result.ImmediateChanges) == 0 {
		t.Error("expected immediate changes for tags modification")
	}
	if len(result.PendingChanges) == 0 {
		t.Error("expected pending changes for command modification")
	}
}

// REQ-F-027: 立即生效变更和待生效变更正确分离

func TestReloadManager_ImmediateAndPendingSeparation(t *testing.T) {
	d := NewDiscovery("/etc/supd", "/var/log/supd")
	rm := NewReloadManager(d)

	oldResult := &DiscoveryResult{
		Services: map[string]*ServiceEntry{
			"myapp": {
				Name:       "myapp",
				ConfigPath: "/etc/supd/services/myapp/service.yaml",
				Config: &config.ServiceConfig{
					Command: []string{"old"},
					Tags:    []string{"v1"},
				},
			},
		},
	}

	newResult := &DiscoveryResult{
		Services: map[string]*ServiceEntry{
			"myapp": {
				Name:       "myapp",
				ConfigPath: "/etc/supd/services/myapp/service.yaml",
				Config: &config.ServiceConfig{
					Command: []string{"new"},
					Tags:    []string{"v2"},
				},
			},
		},
	}

	result := rm.Reload(oldResult, newResult)

	// tags → Immediate
	foundImmediate := false
	for _, c := range result.ImmediateChanges {
		for _, f := range c.Fields {
			if f == "tags" {
				foundImmediate = true
			}
		}
	}
	if !foundImmediate {
		t.Error("tags should be in immediate changes")
	}

	// command → NeedRestart → Pending
	foundPending := false
	for _, pc := range result.PendingChanges {
		for _, c := range pc.Changes {
			for _, f := range c.Fields {
				if f == "command" {
					foundPending = true
					if c.Category != CategoryNeedRestart {
						t.Errorf("command should be NeedRestart, got %s", c.Category)
					}
				}
			}
		}
	}
	if !foundPending {
		t.Error("command should be in pending changes")
	}
}

// REQ-F-027: GetPendingChanges 返回正确结果

func TestReloadManager_GetPendingChanges(t *testing.T) {
	d := NewDiscovery("/etc/supd", "/var/log/supd")
	rm := NewReloadManager(d)

	// 初始为空
	pending := rm.GetPendingChanges("myapp")
	if len(pending) != 0 {
		t.Error("expected no pending changes initially")
	}

	// 触发一次重载
	oldResult := &DiscoveryResult{
		Services: map[string]*ServiceEntry{
			"myapp": {
				Name:       "myapp",
				ConfigPath: "/etc/supd/services/myapp/service.yaml",
				Config:     &config.ServiceConfig{Command: []string{"old"}},
			},
		},
	}
	newResult := &DiscoveryResult{
		Services: map[string]*ServiceEntry{
			"myapp": {
				Name:       "myapp",
				ConfigPath: "/etc/supd/services/myapp/service.yaml",
				Config:     &config.ServiceConfig{Command: []string{"new"}},
			},
		},
	}

	rm.Reload(oldResult, newResult)

	// 应该有待生效变更
	pending = rm.GetPendingChanges("myapp")
	if len(pending) == 0 {
		t.Error("expected pending changes after reload")
	}
	if pending[0].ServiceName != "myapp" {
		t.Errorf("expected service name 'myapp', got '%s'", pending[0].ServiceName)
	}

	// 不存在的服务应该返回空
	pending = rm.GetPendingChanges("nonexist")
	if len(pending) != 0 {
		t.Error("expected no pending changes for non-existent service")
	}
}

// REQ-F-027: ClearPendingChanges 清除后为空

func TestReloadManager_ClearPendingChanges(t *testing.T) {
	d := NewDiscovery("/etc/supd", "/var/log/supd")
	rm := NewReloadManager(d)

	// 触发重载产生待生效变更
	oldResult := &DiscoveryResult{
		Services: map[string]*ServiceEntry{
			"myapp": {
				Name:       "myapp",
				ConfigPath: "/etc/supd/services/myapp/service.yaml",
				Config:     &config.ServiceConfig{Command: []string{"old"}},
			},
		},
	}
	newResult := &DiscoveryResult{
		Services: map[string]*ServiceEntry{
			"myapp": {
				Name:       "myapp",
				ConfigPath: "/etc/supd/services/myapp/service.yaml",
				Config:     &config.ServiceConfig{Command: []string{"new"}},
			},
		},
	}

	rm.Reload(oldResult, newResult)

	// 确认有待生效变更
	if !rm.HasPendingChanges("myapp") {
		t.Error("expected pending changes")
	}

	// 清除
	rm.ClearPendingChanges("myapp")

	// 清除后应该为空
	if rm.HasPendingChanges("myapp") {
		t.Error("expected no pending changes after clear")
	}
	pending := rm.GetPendingChanges("myapp")
	if len(pending) != 0 {
		t.Error("expected empty pending changes after clear")
	}
}

// REQ-F-027: 无变更时返回空结果

func TestReloadManager_NoChanges(t *testing.T) {
	d := NewDiscovery("/etc/supd", "/var/log/supd")
	rm := NewReloadManager(d)

	svc := &ServiceEntry{
		Name:       "myapp",
		ConfigPath: "/etc/supd/services/myapp/service.yaml",
		Config:     &config.ServiceConfig{Command: []string{"run"}},
	}
	result := &DiscoveryResult{
		Services: map[string]*ServiceEntry{"myapp": svc},
	}

	reloadResult := rm.Reload(result, result)

	if len(reloadResult.ImmediateChanges) != 0 {
		t.Errorf("expected no immediate changes, got %d", len(reloadResult.ImmediateChanges))
	}
	if len(reloadResult.PendingChanges) != 0 {
		t.Errorf("expected no pending changes, got %d", len(reloadResult.PendingChanges))
	}
}

// REQ-F-027: ReloadConfig 便捷方法

func TestReloadManager_ReloadConfig(t *testing.T) {
	d := NewDiscovery("/etc/supd", "/var/log/supd")
	rm := NewReloadManager(d)

	oldCfg := &config.Config{Settings: config.Settings{HTTPListen: ":8080"}}
	newCfg := &config.Config{Settings: config.Settings{HTTPListen: ":9090"}}

	result := rm.ReloadConfig("/etc/supd/config.yaml", oldCfg, newCfg)

	// http_listen → NeedSupdRestart → PendingChanges
	if len(result.PendingChanges) == 0 {
		t.Error("expected pending changes for http_listen modification")
	}
}

// REQ-F-027: ReloadServiceEnv 便捷方法

func TestReloadManager_ReloadServiceEnv(t *testing.T) {
	d := NewDiscovery("/etc/supd", "/var/log/supd")
	rm := NewReloadManager(d)

	result := rm.ReloadServiceEnv("/etc/supd/services/myapp/env.yaml", "myapp")

	// 服务 env → NeedRestart → PendingChanges
	if len(result.PendingChanges) == 0 {
		t.Error("expected pending changes for service env modification")
	}
	if result.PendingChanges[0].ServiceName != "myapp" {
		t.Errorf("expected service name 'myapp', got '%s'", result.PendingChanges[0].ServiceName)
	}
}

// REQ-F-027: 全局扩展变更正确分类

func TestReloadManager_GlobalExtensionChanges(t *testing.T) {
	d := NewDiscovery("/etc/supd", "/var/log/supd")
	rm := NewReloadManager(d)

	oldResult := &DiscoveryResult{
		GlobalExts: map[string]*ExtensionEntry{
			"myext": {
				Name:       "myext",
				ConfigPath: "/etc/supd/extensions/myext/meta.yaml",
				Meta:       &config.ExtensionMeta{Concurrency: "serialize"},
			},
		},
	}
	newResult := &DiscoveryResult{
		GlobalExts: map[string]*ExtensionEntry{
			"myext": {
				Name:       "myext",
				ConfigPath: "/etc/supd/extensions/myext/meta.yaml",
				Meta:       &config.ExtensionMeta{Concurrency: "parallel"},
			},
		},
	}

	result := rm.Reload(oldResult, newResult)

	// concurrency → Immediate
	if len(result.ImmediateChanges) == 0 {
		t.Error("expected immediate changes for concurrency modification")
	}
}

// REQ-F-027: 服务级扩展变更正确分类

func TestReloadManager_ServiceExtensionChanges(t *testing.T) {
	d := NewDiscovery("/etc/supd", "/var/log/supd")
	rm := NewReloadManager(d)

	oldResult := &DiscoveryResult{
		Services: map[string]*ServiceEntry{
			"myapp": {
				Name:       "myapp",
				ConfigPath: "/etc/supd/services/myapp/service.yaml",
				Config:     &config.ServiceConfig{Command: []string{"run"}},
				Extensions: map[string]*ExtensionEntry{
					"myext": {
						Name:        "myext",
						ConfigPath:  "/etc/supd/services/myapp/extensions/myext/meta.yaml",
						Meta:        &config.ExtensionMeta{TimeoutSeconds: 600},
						ServiceName: "myapp",
					},
				},
			},
		},
	}
	newResult := &DiscoveryResult{
		Services: map[string]*ServiceEntry{
			"myapp": {
				Name:       "myapp",
				ConfigPath: "/etc/supd/services/myapp/service.yaml",
				Config:     &config.ServiceConfig{Command: []string{"run"}},
				Extensions: map[string]*ExtensionEntry{
					"myext": {
						Name:        "myext",
						ConfigPath:  "/etc/supd/services/myapp/extensions/myext/meta.yaml",
						Meta:        &config.ExtensionMeta{TimeoutSeconds: 1200},
						ServiceName: "myapp",
					},
				},
			},
		},
	}

	result := rm.Reload(oldResult, newResult)

	// timeout → NextRun → PendingChanges
	if len(result.PendingChanges) == 0 {
		t.Error("expected pending changes for extension timeout modification")
	}
	found := false
	for _, pc := range result.PendingChanges {
		if pc.ServiceName == "myapp" {
			for _, c := range pc.Changes {
				for _, f := range c.Fields {
					if f == "timeout" {
						found = true
						if c.Category != CategoryNextRun {
							t.Errorf("timeout should be NextRun, got %s", c.Category)
						}
					}
				}
			}
		}
	}
	if !found {
		t.Error("timeout change should be found in pending changes for myapp")
	}
}

// REQ-F-027: HasPendingChanges 正确工作

func TestReloadManager_HasPendingChanges(t *testing.T) {
	d := NewDiscovery("/etc/supd", "/var/log/supd")
	rm := NewReloadManager(d)

	if rm.HasPendingChanges("myapp") {
		t.Error("expected no pending changes initially")
	}

	// 通过 ReloadConfig 产生全局待生效变更
	oldCfg := &config.Config{Settings: config.Settings{HTTPListen: ":8080"}}
	newCfg := &config.Config{Settings: config.Settings{HTTPListen: ":9090"}}
	rm.ReloadConfig("/etc/supd/config.yaml", oldCfg, newCfg)

	// 全局待生效变更用空字符串或 "global" 查询
	if !rm.HasPendingChanges("global") {
		t.Error("expected pending changes for global after config change")
	}
}

// REQ-F-027: GetAllPendingChanges 返回所有待生效变更

func TestReloadManager_GetAllPendingChanges(t *testing.T) {
	d := NewDiscovery("/etc/supd", "/var/log/supd")
	rm := NewReloadManager(d)

	// 触发两个服务的变更
	oldResult := &DiscoveryResult{
		Services: map[string]*ServiceEntry{
			"app1": {
				Name:       "app1",
				ConfigPath: "/etc/supd/services/app1/service.yaml",
				Config:     &config.ServiceConfig{Command: []string{"old1"}},
			},
			"app2": {
				Name:       "app2",
				ConfigPath: "/etc/supd/services/app2/service.yaml",
				Config:     &config.ServiceConfig{Command: []string{"old2"}},
			},
		},
	}
	newResult := &DiscoveryResult{
		Services: map[string]*ServiceEntry{
			"app1": {
				Name:       "app1",
				ConfigPath: "/etc/supd/services/app1/service.yaml",
				Config:     &config.ServiceConfig{Command: []string{"new1"}},
			},
			"app2": {
				Name:       "app2",
				ConfigPath: "/etc/supd/services/app2/service.yaml",
				Config:     &config.ServiceConfig{Command: []string{"new2"}},
			},
		},
	}

	rm.Reload(oldResult, newResult)

	all := rm.GetAllPendingChanges()
	if len(all) != 2 {
		t.Errorf("expected 2 pending change groups, got %d", len(all))
	}
}

// REQ-F-027: FormatPendingMessage 正确格式化

func TestFormatPendingMessage_Service(t *testing.T) {
	pc := PendingChange{
		ServiceName: "myapp",
		Changes: []ClassifiedChange{
			{Fields: []string{"command", "user"}, Category: CategoryNeedRestart},
		},
	}
	msg := FormatPendingMessage(pc)
	expected := "服务 myapp 配置已更新（command, user），重启服务后生效"
	if msg != expected {
		t.Errorf("expected '%s', got '%s'", expected, msg)
	}
}

func TestFormatPendingMessage_Global(t *testing.T) {
	pc := PendingChange{
		ServiceName: "global",
		Changes: []ClassifiedChange{
			{Fields: []string{"settings.http_listen"}, Category: CategoryNeedSupdRestart},
		},
	}
	msg := FormatPendingMessage(pc)
	expected := "全局配置已更新（settings.http_listen），需重启后生效"
	if msg != expected {
		t.Errorf("expected '%s', got '%s'", expected, msg)
	}
}

func TestFormatPendingMessage_Empty(t *testing.T) {
	pc := PendingChange{ServiceName: "myapp"}
	msg := FormatPendingMessage(pc)
	if msg != "" {
		t.Errorf("expected empty message, got '%s'", msg)
	}
}

// REQ-F-027: detectFileType 测试

func TestDetectFileType(t *testing.T) {
	tests := []struct {
		path     string
		expected string
	}{
		{"/etc/supd/services/myapp/service.yaml", "service"},
		{"/etc/supd/extensions/myext/meta.yaml", "extension"},
		{"/etc/supd/config.yaml", "config"},
		{"/etc/supd/services/myapp/env.yaml", "service_env"},
		{"/etc/supd/extensions/myext/env.yaml", "extension_env"},
		{"/etc/supd/services/myapp/extensions/ext1/env.yaml", "extension_env"},
		{"/etc/supd/env/00-base.yaml", "global_env"},
		{"/etc/supd/unknown.txt", ""},
	}

	for _, tt := range tests {
		result := detectFileType(tt.path)
		if result != tt.expected {
			t.Errorf("detectFileType(%q) = %q, want %q", tt.path, result, tt.expected)
		}
	}
}

// --- 辅助函数 ---

func assertCategoryForField(t *testing.T, changes []ClassifiedChange, expectedCategory ChangeCategory, expectedField string) {
	t.Helper()
	found := false
	for _, c := range changes {
		if c.Category == expectedCategory {
			for _, f := range c.Fields {
				if f == expectedField {
					found = true
				}
			}
		}
	}
	if !found {
		t.Errorf("field %q not found with category %s in changes: %+v", expectedField, expectedCategory, changes)
	}
}

// TestClassifyChange_GuardFieldsUIEnvSystemDescription A-06-1/2/3/4 & WP4-EX-3
func TestClassifyChange_GuardFieldsUIEnvSystemDescription(t *testing.T) {
	// Service guard fields
	oldSvc := &config.ServiceConfig{Name: "s", MaxDirSizeMB: 100, OnDiskExceeded: "alert", OrphanPolicy: "inherit"}
	newSvc := &config.ServiceConfig{Name: "s", MaxDirSizeMB: 200, OnDiskExceeded: "stop", OrphanPolicy: "ignore"}
	svcChanges := ClassifyChange("/etc/supd/services/s/service.yaml", oldSvc, newSvc)
	if len(svcChanges) == 0 {
		t.Fatal("expected guard fields change for service.yaml")
	}

	// Extension ui.*
	f := false
	oldExt := &config.ExtensionMeta{Name: "e", UI: config.UIConfig{Icon: "a"}}
	newExt := &config.ExtensionMeta{Name: "e", UI: config.UIConfig{Icon: "b", ShowLogs: &f, ButtonStyle: "danger"}}
	extChanges := ClassifyChange("/etc/supd/extensions/e/meta.yaml", oldExt, newExt)
	assertCategoryForField(t, extChanges, CategoryImmediate, "ui")

	// Config env_files, runtimes, orphan_guard, storage_guard
	oldCfg := &config.Config{EnvFiles: []string{"env/a.yaml"}, Runtimes: map[string]string{"r": "/bin/sh"}}
	newCfg := &config.Config{
		EnvFiles: []string{"env/b.yaml"},
		Runtimes: map[string]string{"r": "/bin/bash"},
		Settings: config.Settings{
			OrphanGuard:  config.OrphanGuardConfig{Mode: "enabled"},
			StorageGuard: config.StorageGuardConfig{WriteTriggerMB: 200},
		},
	}
	cfgChanges := ClassifyChange("/etc/supd/config.yaml", oldCfg, newCfg)
	assertCategoryForField(t, cfgChanges, CategoryNoImpact, "env_files")
	assertCategoryForField(t, cfgChanges, CategoryNoImpact, "runtimes")
	assertCategoryForField(t, cfgChanges, CategoryImmediate, "settings.orphan_guard")
	assertCategoryForField(t, cfgChanges, CategoryImmediate, "settings.storage_guard")

	// System description -> CategoryImmediate (never NeedRestart)
	oldSys := &config.SystemConfig{Name: "deb", Description: "old"}
	newSys := &config.SystemConfig{Name: "deb", Description: "new"}
	sysChanges := ClassifyChange("/etc/supd/systems/deb/system.yaml", oldSys, newSys)
	assertCategoryForField(t, sysChanges, CategoryImmediate, "description")
	for _, c := range sysChanges {
		if c.Category == CategoryNeedRestart {
			t.Fatalf("system description change must not trigger NeedRestart: %+v", sysChanges)
		}
	}

	// Custom extension_dirs env.yaml with sibling meta.yaml -> extension_env
	tmpDir := t.TempDir()
	extDir := filepath.Join(tmpDir, "custom-ext", "hello")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "meta.yaml"), []byte("name: hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := detectFileType(filepath.Join(extDir, "env.yaml")); got != "extension_env" {
		t.Fatalf("expected extension_env for custom extension dir env.yaml, got %q", got)
	}
}

// TestClassifyChange_MetaYml_A0601 验证 A-06-01：
// meta.yml 的全局/服务级扩展变更必须与 meta.yaml 同等分类；
// 自定义 extension_dirs（路径不含 extensions 分量）下仅含 meta.yml 时，同级 env.yaml 必须识别为 extension_env（CategoryNextRun）。
func TestClassifyChange_MetaYml_A0601(t *testing.T) {
	oldMeta := &config.ExtensionMeta{
		Name:           "demo",
		Description:    "old",
		TimeoutSeconds: 60,
		Entry:          "run.sh",
		Actions:        []config.Action{{ID: "a", Label: "A"}},
	}
	newMeta := &config.ExtensionMeta{
		Name:           "demo",
		Description:    "new",
		TimeoutSeconds: 120,
		Entry:          "run2.sh",
		Actions:        []config.Action{{ID: "a", Label: "A"}, {ID: "b", Label: "B"}},
	}

	for _, metaPath := range []string{
		"/etc/supd/extensions/demo/meta.yml",
		"/etc/supd/services/web/extensions/demo/meta.yml",
	} {
		changes := ClassifyChange(metaPath, oldMeta, newMeta)
		if len(changes) == 0 {
			t.Fatalf("%s: expected classified changes for meta.yml, got nil", metaPath)
		}
		assertCategoryForField(t, changes, CategoryImmediate, "description")
		assertCategoryForField(t, changes, CategoryImmediate, "actions")
		assertCategoryForField(t, changes, CategoryNextRun, "timeout")
		assertCategoryForField(t, changes, CategoryNextRun, "entry")
	}

	// 自定义 extension_dirs（不含 extensions 路径分量）下仅有 meta.yml 时，同级 env.yaml 归类为 extension_env
	tmpDir := t.TempDir()
	extDir := filepath.Join(tmpDir, "custom-plugins", "demo")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "meta.yml"), []byte("name: demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(extDir, "env.yaml")
	if got := detectFileType(envPath); got != "extension_env" {
		t.Fatalf("detectFileType(%q) = %q, want extension_env", envPath, got)
	}
	envChanges := ClassifyChange(envPath, nil, nil)
	assertCategoryForField(t, envChanges, CategoryNextRun, "env")

	// 自定义 extension_dirs 下扩展目录恰名为 "env" 且含 meta.yml 时，其同级 env.yaml 仍识别为 extension_env；
	// 全局 env/ 目录（无 meta 文件）仍识别为 global_env。
	envNamedExtDir := filepath.Join(tmpDir, "custom-plugins", "env")
	if err := os.MkdirAll(envNamedExtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(envNamedExtDir, "meta.yml"), []byte("name: env\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := detectFileType(filepath.Join(envNamedExtDir, "env.yaml")); got != "extension_env" {
		t.Fatalf("env-named custom extension dir env.yaml = %q, want extension_env", got)
	}
	globalEnvDir := filepath.Join(tmpDir, "env")
	if err := os.MkdirAll(globalEnvDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := detectFileType(filepath.Join(globalEnvDir, "env.yaml")); got != "global_env" {
		t.Fatalf("global env dir env.yaml = %q, want global_env", got)
	}
}

// TestReloadManager_ClearPendingChangesIfOlderThan_A0602 验证 A-06-02 单元不变量：
//   - 连续两次修改同一字段（mergeUniqueChanges 去重后长度不变）也必须递增 Seq；
//   - ClearPendingChangesIfOlderThan(svc, oldSeq) 返回 false 且保留新变更，传 newSeq 返回 true 并清除；
//   - Reload 2 未改动 svcA（仅改 svcB 即时字段或 svcB 待生效字段）时，快照仍完整携带 svcA 代次，且清除互不干扰。
func TestReloadManager_ClearPendingChangesIfOlderThan_A0602(t *testing.T) {
	rm := NewReloadManager(NewDiscovery("/etc/supd", "/var/log/supd"))

	makeSvcDisc := func(cmdA, cmdB, descB string) *DiscoveryResult {
		return &DiscoveryResult{
			Services: map[string]*ServiceEntry{
				"svcA": {
					Name:       "svcA",
					ConfigPath: "/etc/supd/services/svcA/service.yaml",
					Config:     &config.ServiceConfig{Name: "svcA", Command: []string{cmdA}},
				},
				"svcB": {
					Name:       "svcB",
					ConfigPath: "/etc/supd/services/svcB/service.yaml",
					Config:     &config.ServiceConfig{Name: "svcB", Command: []string{cmdB}, Description: descB},
				},
			},
		}
	}

	d1 := makeSvcDisc("v1", "b1", "old")
	d2 := makeSvcDisc("v2", "b1", "old")
	d3 := makeSvcDisc("v3", "b1", "old")
	d4 := makeSvcDisc("v3", "b1", "new-desc-only")
	d5 := makeSvcDisc("v3", "b2", "new-desc-only")

	// 1) Reload 1: svcA command v1->v2 => Seq=1
	rm.Reload(d1, d2)
	seq1 := rm.GetPendingSeq("svcA")
	if seq1 != 1 || d2.PendingSeq("svcA") != 1 {
		t.Fatalf("after Reload 1: rm.GetPendingSeq=%d d2.PendingSeq=%d, want 1", seq1, d2.PendingSeq("svcA"))
	}
	// 初始快照 d1.PendingSeq==0 绝不可误清 Seq=1
	if cleared := rm.ClearPendingChangesIfOlderThan("svcA", d1.PendingSeq("svcA")); cleared || !rm.HasPendingChanges("svcA") {
		t.Fatalf("ClearPendingChangesIfOlderThan(0) must preserve Seq=1, cleared=%v has=%v", cleared, rm.HasPendingChanges("svcA"))
	}

	// 2) Reload 2: 再次修改 svcA 同一字段 command v2->v3 => Seq 必须递增为 2
	rm.Reload(d2, d3)
	seq2 := rm.GetPendingSeq("svcA")
	if seq2 <= seq1 || d3.PendingSeq("svcA") != seq2 {
		t.Fatalf("same-field repeated edit must increment Seq: seq1=%d seq2=%d d3.Seq=%d", seq1, seq2, d3.PendingSeq("svcA"))
	}
	// 旧快照 d2 (seq1) 不可清除 seq2
	if cleared := rm.ClearPendingChangesIfOlderThan("svcA", d2.PendingSeq("svcA")); cleared || !rm.HasPendingChanges("svcA") {
		t.Fatalf("d2(seq=%d) must not clear seq=%d", seq1, seq2)
	}

	// 3) Reload 3: 仅修改 svcB 即时字段（本次 allPending 为空），d4 仍须携带 svcA 的 seq2（Trap 2）
	rm.Reload(d3, d4)
	if d4.PendingSeq("svcA") != seq2 {
		t.Fatalf("d4.PendingSeq(svcA) = %d, want preserved %d when Reload 3 has no new pending", d4.PendingSeq("svcA"), seq2)
	}

	// 4) Reload 4: 修改 svcB command（svcA 未动），d5 同时携带 svcA:seq2 与 svcB:seq3
	rm.Reload(d4, d5)
	seqB := rm.GetPendingSeq("svcB")
	if seqB <= seq2 || d5.PendingSeq("svcA") != seq2 || d5.PendingSeq("svcB") != seqB {
		t.Fatalf("d5 seqs mismatch: svcA=%d(want %d) svcB=%d(want %d)", d5.PendingSeq("svcA"), seq2, d5.PendingSeq("svcB"), seqB)
	}
	if snap := rm.SnapshotPendingSeqs(); snap["svcA"] != seq2 || snap["svcB"] != seqB {
		t.Fatalf("SnapshotPendingSeqs = %v, want svcA:%d svcB:%d", snap, seq2, seqB)
	}

	// 按 d5 快照清除 svcA：必须成功清除 svcA 且不影响 svcB
	if cleared := rm.ClearPendingChangesIfOlderThan("svcA", d5.PendingSeq("svcA")); !cleared {
		t.Fatal("expected ClearPendingChangesIfOlderThan(svcA, seq2) to succeed")
	}
	if rm.HasPendingChanges("svcA") {
		t.Fatal("expected svcA pending change cleared")
	}
	if !rm.HasPendingChanges("svcB") {
		t.Fatal("clearing svcA must not affect svcB pending change")
	}
	// 对已无待生效记录的服务调用应幂等返回 true
	if cleared := rm.ClearPendingChangesIfOlderThan("svcA", 0); !cleared {
		t.Fatal("expected idempotent true when no pending change exists")
	}
	// GetPendingChanges 返回的副本应携带 Seq
	if pcs := rm.GetPendingChanges("svcB"); len(pcs) != 1 || pcs[0].Seq != seqB {
		t.Fatalf("GetPendingChanges(svcB) = %+v, want Seq=%d", pcs, seqB)
	}
}

// TestClassifyChange_NilGuards_A0604 验证 A-06-04 Part A：
// 四类 classify*Change 均具备完备 nil 守卫，双侧 nil 不误报变更、config.yaml 任一侧 nil 不 panic。
func TestClassifyChange_NilGuards_A0604(t *testing.T) {
	var nilExt *config.ExtensionMeta
	var nilSys *config.SystemConfig
	var nilCfg *config.Config
	validExt := &config.ExtensionMeta{Name: "demo", Version: "1.0.0", Entry: "run.sh"}
	validSys := &config.SystemConfig{Name: "deb"}
	validCfg := &config.Config{}

	// 双侧 typed nil：全部返回空且无 panic
	for _, tc := range []struct {
		name string
		path string
		old  interface{}
		new_ interface{}
	}{
		{"meta.yaml nil-nil", "/etc/supd/extensions/demo/meta.yaml", nilExt, nilExt},
		{"meta.yml nil-nil", "/etc/supd/extensions/demo/meta.yml", nilExt, nilExt},
		{"system.yaml nil-nil", "/etc/supd/systems/deb/system.yaml", nilSys, nilSys},
		{"config.yaml nil-nil", "/etc/supd/config.yaml", nilCfg, nilCfg},
		{"config.yaml nil-valid", "/etc/supd/config.yaml", nilCfg, validCfg},
		{"config.yaml valid-nil", "/etc/supd/config.yaml", validCfg, nilCfg},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyChange(tc.path, tc.old, tc.new_); len(got) != 0 {
				t.Fatalf("ClassifyChange(%s) = %+v, want empty", tc.path, got)
			}
		})
	}

	// 单侧 nil：meta.yaml / system.yaml 仍保留“解析状态变更”语义
	if got := ClassifyChange("/etc/supd/extensions/demo/meta.yaml", nilExt, validExt); len(got) != 1 || got[0].Category != CategoryImmediate {
		t.Fatalf("meta.yaml nil->valid = %+v, want 1 CategoryImmediate", got)
	}
	if got := ClassifyChange("/etc/supd/extensions/demo/meta.yaml", validExt, nilExt); len(got) != 1 || got[0].Category != CategoryImmediate {
		t.Fatalf("meta.yaml valid->nil = %+v, want 1 CategoryImmediate", got)
	}
	if got := ClassifyChange("/etc/supd/systems/deb/system.yaml", nilSys, validSys); len(got) != 1 || got[0].Category != CategoryNeedRestart {
		t.Fatalf("system.yaml nil->valid = %+v, want 1 CategoryNeedRestart", got)
	}
	if got := ClassifyChange("/etc/supd/systems/deb/system.yaml", validSys, nilSys); len(got) != 1 || got[0].Category != CategoryNeedRestart {
		t.Fatalf("system.yaml valid->nil = %+v, want 1 CategoryNeedRestart", got)
	}

	// 端到端 ComputeReload：持续损坏的扩展（oldExt.Meta == nil && newExt.Meta == nil）不得产生虚变更
	oldDisc := &DiscoveryResult{
		GlobalExts: map[string]*ExtensionEntry{
			"broken": {Name: "broken", ConfigPath: "/etc/supd/extensions/broken/meta.yaml", Meta: nil, ParseError: "bad yaml"},
		},
	}
	newDisc := &DiscoveryResult{
		GlobalExts: map[string]*ExtensionEntry{
			"broken": {Name: "broken", ConfigPath: "/etc/supd/extensions/broken/meta.yaml", Meta: nil, ParseError: "bad yaml"},
		},
	}
	rm := NewReloadManager(nil)
	res, pending := rm.ComputeReload(oldDisc, newDisc)
	if len(res.ImmediateChanges) != 0 || len(res.PendingChanges) != 0 || len(pending) != 0 {
		t.Fatalf("persistent broken extension must not emit spurious changes: imm=%+v pend=%+v", res.ImmediateChanges, pending)
	}
}

// TestPreserveOldConfigOnError_DeletedExtensionMeta_A0604 验证 A-06-04 Part B：
// 1) 仅删除全局扩展（meta.yaml / meta.yml）或服务级扩展的 meta 文件而目录仍在时，保留旧 Meta、填充 ParseError 并上报错误，不污染 oldResult；
// 2) 删除整个扩展目录时正常卸载，不误保留；
// 3) newResult.GlobalExts / newSvc.Extensions 为 nil map 时回填不 panic。
func TestPreserveOldConfigOnError_DeletedExtensionMeta_A0604(t *testing.T) {
	baseDir := t.TempDir()

	// 创建全局扩展 g-yaml (meta.yaml) 与 g-yml (meta.yml)
	gYamlDir := filepath.Join(baseDir, "extensions", "g-yaml")
	gYmlDir := filepath.Join(baseDir, "extensions", "g-yml")
	for _, d := range []string{gYamlDir, gYmlDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(gYamlDir, "meta.yaml"), []byte("name: g-yaml\nversion: 1.0.0\nentry: run.sh\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gYmlDir, "meta.yml"), []byte("name: g-yml\nversion: 1.0.0\nentry: run.sh\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 创建服务 app 及其服务级扩展 s-ext
	svcDir := filepath.Join(baseDir, "services", "app")
	sExtDir := filepath.Join(svcDir, "extensions", "s-ext")
	if err := os.MkdirAll(sExtDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte("name: app\nversion: 1.0.0\ncommand: [\"/bin/true\"]\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sExtDir, "meta.yaml"), []byte("name: s-ext\nversion: 1.0.0\nentry: run.sh\n"), 0644); err != nil {
		t.Fatal(err)
	}

	oldDisc := NewDiscovery(baseDir, "").Scan()
	if oldDisc.GlobalExts["g-yaml"] == nil || oldDisc.GlobalExts["g-yml"] == nil || oldDisc.Services["app"].Extensions["s-ext"] == nil {
		t.Fatalf("initial discovery missing extensions: %+v", oldDisc.Errors)
	}

	// 场景 1：仅删除 meta.yaml / meta.yml（目录仍在）
	if err := os.Remove(filepath.Join(gYamlDir, "meta.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(gYmlDir, "meta.yml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(sExtDir, "meta.yaml")); err != nil {
		t.Fatal(err)
	}

	newDisc := NewDiscovery(baseDir, "").Scan()
	rm := NewReloadManager(nil)
	res := rm.Reload(oldDisc, newDisc)

	for _, name := range []string{"g-yaml", "g-yml"} {
		ext := newDisc.GlobalExts[name]
		if ext == nil || ext.Meta == nil {
			t.Fatalf("expected global extension %q preserved with old Meta, got %+v", name, ext)
		}
		if ext.ParseError != "missing meta.yaml" {
			t.Fatalf("global extension %q ParseError = %q, want %q", name, ext.ParseError, "missing meta.yaml")
		}
		if oldDisc.GlobalExts[name].ParseError != "" {
			t.Fatalf("oldResult global extension %q ParseError mutated: %q", name, oldDisc.GlobalExts[name].ParseError)
		}
	}
	sExt := newDisc.Services["app"].Extensions["s-ext"]
	if sExt == nil || sExt.Meta == nil {
		t.Fatalf("expected service extension s-ext preserved with old Meta, got %+v", sExt)
	}
	if sExt.ParseError != "missing meta.yaml" {
		t.Fatalf("service extension s-ext ParseError = %q, want %q", sExt.ParseError, "missing meta.yaml")
	}
	if oldDisc.Services["app"].Extensions["s-ext"].ParseError != "" {
		t.Fatalf("oldResult service extension ParseError mutated: %q", oldDisc.Services["app"].Extensions["s-ext"].ParseError)
	}

	// 检查 reloadResult.Errors 覆盖全部 3 个保留项
	joinedErrs := make([]string, 0, len(res.Errors))
	for _, e := range res.Errors {
		joinedErrs = append(joinedErrs, e.Error())
	}
	allErrText := strings.Join(joinedErrs, "\n")
	for _, wantSub := range []string{
		`extension "g-yaml" meta.yaml load failed, using old config`,
		`extension "g-yml" meta.yaml load failed, using old config`,
		`extension "app/s-ext" meta.yaml load failed, using old config`,
	} {
		if !strings.Contains(allErrText, wantSub) {
			t.Fatalf("expected reload error containing %q, got:\n%s", wantSub, allErrText)
		}
	}

	// 场景 2：真正删除整个扩展目录 → 不得被误保留
	if err := os.RemoveAll(gYamlDir); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(gYmlDir); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(sExtDir); err != nil {
		t.Fatal(err)
	}
	removedDisc := NewDiscovery(baseDir, "").Scan()
	resRemoved := rm.Reload(oldDisc, removedDisc)
	if len(removedDisc.GlobalExts) != 0 {
		t.Fatalf("deleted global extension dirs must not be preserved, got %+v", removedDisc.GlobalExts)
	}
	if len(removedDisc.Services["app"].Extensions) != 0 {
		t.Fatalf("deleted service extension dir must not be preserved, got %+v", removedDisc.Services["app"].Extensions)
	}
	if len(resRemoved.Errors) != 0 {
		t.Fatalf("deleting entire extension dirs should yield 0 reload errors, got %+v", resRemoved.Errors)
	}

	// 场景 3：newResult.GlobalExts 与 newSvc.Extensions 为 nil map 时回填不 panic
	nilMapNew := &DiscoveryResult{
		Services: map[string]*ServiceEntry{
			"app": {Name: "app", ConfigPath: oldDisc.Services["app"].ConfigPath, Config: oldDisc.Services["app"].Config, Extensions: nil},
		},
		GlobalExts: nil,
		Errors: []DiscoveryError{
			{Path: gYamlDir, Message: "missing meta.yaml"},
			{Path: sExtDir, Message: "missing meta.yaml"},
		},
	}
	preserved := PreserveOldConfigOnError(oldDisc, nilMapNew)
	if len(preserved) != 2 || nilMapNew.GlobalExts["g-yaml"] == nil || nilMapNew.Services["app"].Extensions["s-ext"] == nil {
		t.Fatalf("nil-map backfill failed: preserved=%v global=%+v svcExt=%+v", preserved, nilMapNew.GlobalExts, nilMapNew.Services["app"].Extensions)
	}
}
