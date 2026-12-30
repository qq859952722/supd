package api

import (
	"bytes"
	"context"
	stderrors "errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/extension"
	"github.com/supdorg/supd/internal/guard"
	"github.com/supdorg/supd/internal/logging"
	"github.com/supdorg/supd/internal/watch"
)

// TestSaveHistory_RetentionLimit50 验证文件历史版本50上限淘汰逻辑。
// L-02-001: 规格§2.3.1 文件历史版本50个；覆盖 adapters.go:1425-1461 saveHistory 淘汰逻辑。
// 使用 SnapshotFile（直接调用 saveHistory）隔离测试淘汰行为。
func TestSaveHistory_RetentionLimit50(t *testing.T) {
	tests := []struct {
		name           string
		maxVersions    int
		saves          int
		wantVersions   int
		wantOldestGone bool // v001 是否应被淘汰
		wantOldestVer  int  // 期望的最旧版本号
		wantLatestVer  int  // 期望的最新版本号
	}{
		{"UnderLimit_49Saves", 50, 49, 49, false, 1, 49},
		{"AtLimit_50Saves", 50, 50, 50, false, 1, 50},
		{"OverLimit_51Saves_EvictsOldest", 50, 51, 50, true, 2, 51},
		{"DefaultMaxVersions50_WhenZero", 0, 51, 50, true, 2, 51},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			baseDir := t.TempDir()
			historyDir := filepath.Join(baseDir, "history")
			srcFile := filepath.Join(baseDir, "config.yaml")

			if err := os.WriteFile(srcFile, []byte("version: 1\n"), 0644); err != nil {
				t.Fatalf("setup: write source file: %v", err)
			}

			p := &OsFileProvider{
				BaseDir:       baseDir,
				PathValidator: NewPathValidator(baseDir),
				HistoryDir:    historyDir,
				MaxVersions:   tt.maxVersions,
			}

			for i := 0; i < tt.saves; i++ {
				if err := p.SnapshotFile(srcFile); err != nil {
					t.Fatalf("SnapshotFile %d: %v", i+1, err)
				}
			}

			versions, err := p.FileHistory(srcFile)
			if err != nil {
				t.Fatalf("FileHistory: %v", err)
			}

			if len(versions) != tt.wantVersions {
				t.Fatalf("got %d versions, want %d", len(versions), tt.wantVersions)
			}

			gotOldest := versions[0].Version
			gotLatest := versions[len(versions)-1].Version
			if gotOldest != tt.wantOldestVer {
				t.Errorf("oldest version = %d, want %d", gotOldest, tt.wantOldestVer)
			}
			if gotLatest != tt.wantLatestVer {
				t.Errorf("latest version = %d, want %d", gotLatest, tt.wantLatestVer)
			}

			if tt.wantOldestGone {
				for _, v := range versions {
					if v.Version == 1 {
						t.Errorf("v001 should have been evicted but is still present")
					}
				}
			}
		})
	}
}

// TestSaveHistory_NoHistoryDir 验证 HistoryDir 为空时 saveHistory 直接返回（无副作用）。
func TestSaveHistory_NoHistoryDir(t *testing.T) {
	baseDir := t.TempDir()
	srcFile := filepath.Join(baseDir, "config.yaml")
	if err := os.WriteFile(srcFile, []byte("x"), 0644); err != nil {
		t.Fatalf("setup: %v", err)
	}

	p := &OsFileProvider{
		BaseDir:       baseDir,
		PathValidator: NewPathValidator(baseDir),
		HistoryDir:    "", // 未配置历史目录
	}

	if err := p.SnapshotFile(srcFile); err != nil {
		t.Fatalf("SnapshotFile: %v", err)
	}

	versions, err := p.FileHistory(srcFile)
	if err != nil {
		t.Fatalf("FileHistory: %v", err)
	}
	if len(versions) != 0 {
		t.Errorf("expected 0 versions when HistoryDir empty, got %d", len(versions))
	}
}

// TestSaveHistory_CustomMaxVersions 验证自定义上限（非50）的淘汰行为。
func TestSaveHistory_CustomMaxVersions(t *testing.T) {
	tests := []struct {
		name          string
		maxVersions   int
		saves         int
		wantVersions  int
		wantOldestVer int
		wantLatestVer int
	}{
		{"Max3_AtLimit", 3, 3, 3, 1, 3},
		{"Max3_OverLimit_EvictsOldest", 3, 4, 3, 2, 4},
		{"Max1_OverLimit", 1, 2, 1, 2, 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			baseDir := t.TempDir()
			srcFile := filepath.Join(baseDir, "config.yaml")
			if err := os.WriteFile(srcFile, []byte("x"), 0644); err != nil {
				t.Fatalf("setup: %v", err)
			}

			p := &OsFileProvider{
				BaseDir:       baseDir,
				PathValidator: NewPathValidator(baseDir),
				HistoryDir:    filepath.Join(baseDir, "history"),
				MaxVersions:   tt.maxVersions,
			}

			for i := 0; i < tt.saves; i++ {
				if err := p.SnapshotFile(srcFile); err != nil {
					t.Fatalf("SnapshotFile %d: %v", i+1, err)
				}
			}

			versions, err := p.FileHistory(srcFile)
			if err != nil {
				t.Fatalf("FileHistory: %v", err)
			}
			if len(versions) != tt.wantVersions {
				t.Fatalf("got %d versions, want %d", len(versions), tt.wantVersions)
			}
			if got := versions[0].Version; got != tt.wantOldestVer {
				t.Errorf("oldest version = %d, want %d", got, tt.wantOldestVer)
			}
			if got := versions[len(versions)-1].Version; got != tt.wantLatestVer {
				t.Errorf("latest version = %d, want %d", got, tt.wantLatestVer)
			}
		})
	}
}

// =============================================================================
// adapters.go 单元测试补充
// L-01 修复：为 adapters.go 的 Provider/Operator 实现补充单元测试，目标覆盖率 60%+
// =============================================================================

// --- ServiceHistoryStore 测试 ---

// TestServiceHistoryStore_RecordAndGet 验证 RecordStart/RecordStop/RecordDeath 后
// GetHistory/GetDeaths 返回倒序（最新在前）的条目。
func TestServiceHistoryStore_RecordAndGet(t *testing.T) {
	s := NewServiceHistoryStore()

	// 1. 记录启动 → 停止 → 死亡
	s.RecordStart("svc1", 100)
	time.Sleep(5 * time.Millisecond) // 确保时间戳可区分
	s.RecordStop("svc1", 100, 0, 3600, "manual_stop")
	time.Sleep(5 * time.Millisecond)
	s.RecordStart("svc1", 200) // 重启
	s.RecordDeath("svc1", 200, 1, 100)

	// 2. GetHistory 返回倒序：最新启动在前
	history := s.GetHistory("svc1")
	if len(history) != 3 {
		t.Fatalf("GetHistory: expected 3 entries, got %d", len(history))
	}
	// 最新启动（PID=200）应在最前
	if history[0].PID != 200 {
		t.Errorf("GetHistory[0].PID = %d, want 200 (latest first)", history[0].PID)
	}
	if history[0].Reason != "started" {
		t.Errorf("GetHistory[0].Reason = %q, want 'started'", history[0].Reason)
	}
	// 第二条为停止记录
	if history[1].Reason != "manual_stop" {
		t.Errorf("GetHistory[1].Reason = %q, want 'manual_stop'", history[1].Reason)
	}
	if history[1].ExitCode != 0 || history[1].Duration != 3600 {
		t.Errorf("GetHistory[1] = %+v, want ExitCode=0 Duration=3600", history[1])
	}

	// 3. GetDeaths 返回倒序
	deaths := s.GetDeaths("svc1")
	if len(deaths) != 1 {
		t.Fatalf("GetDeaths: expected 1 entry, got %d", len(deaths))
	}
	if deaths[0].PID != 200 || deaths[0].ExitCode != 1 {
		t.Errorf("GetDeaths[0] = %+v, want PID=200 ExitCode=1", deaths[0])
	}
	if deaths[0].Reason != "crashed" {
		t.Errorf("GetDeaths[0].Reason = %q, want 'crashed'", deaths[0].Reason)
	}
}

// TestServiceHistoryStore_EmptyService 验证未记录的服务返回空切片（非 nil）。
func TestServiceHistoryStore_EmptyService(t *testing.T) {
	s := NewServiceHistoryStore()
	history := s.GetHistory("nonexistent")
	if history == nil {
		t.Errorf("GetHistory: expected non-nil empty slice, got nil")
	}
	if len(history) != 0 {
		t.Errorf("GetHistory: expected 0 entries, got %d", len(history))
	}
	deaths := s.GetDeaths("nonexistent")
	if deaths == nil {
		t.Errorf("GetDeaths: expected non-nil empty slice, got nil")
	}
	if len(deaths) != 0 {
		t.Errorf("GetDeaths: expected 0 entries, got %d", len(deaths))
	}
}

// TestServiceHistoryStore_RetentionLimit 验证 maxPerSvc 上限淘汰最旧条目。
func TestServiceHistoryStore_RetentionLimit(t *testing.T) {
	s := NewServiceHistoryStore()
	s.maxPerSvc = 3
	for i := 0; i < 5; i++ {
		s.RecordStart("svc1", 100+i)
	}
	history := s.GetHistory("svc1")
	if len(history) != 3 {
		t.Fatalf("expected 3 entries after trim, got %d", len(history))
	}
	// 最新启动在前：PID 104, 103, 102
	if history[0].PID != 104 {
		t.Errorf("history[0].PID = %d, want 104", history[0].PID)
	}
	if history[2].PID != 102 {
		t.Errorf("history[2].PID = %d, want 102", history[2].PID)
	}

	// 同样验证 deaths 淘汰
	for i := 0; i < 5; i++ {
		s.RecordDeath("svc1", 200+i, 1, 100)
	}
	deaths := s.GetDeaths("svc1")
	if len(deaths) != 3 {
		t.Fatalf("expected 3 deaths after trim, got %d", len(deaths))
	}
}

// --- CoreHistoryGetter 测试 ---

// TestCoreHistoryGetter_NilStore 验证 Store 为 nil 时返回空切片。
func TestCoreHistoryGetter_NilStore(t *testing.T) {
	g := &CoreHistoryGetter{}
	if h := g.GetServiceHistory("svc1"); len(h) != 0 {
		t.Errorf("nil Store: GetServiceHistory = %d entries, want 0", len(h))
	}
	if d := g.GetServiceDeaths("svc1"); len(d) != 0 {
		t.Errorf("nil Store: GetServiceDeaths = %d entries, want 0", len(d))
	}
}

// TestCoreHistoryGetter_WithStore 验证委托到 Store。
func TestCoreHistoryGetter_WithStore(t *testing.T) {
	store := NewServiceHistoryStore()
	store.RecordStart("svc1", 100)
	g := &CoreHistoryGetter{Store: store}
	if h := g.GetServiceHistory("svc1"); len(h) != 1 {
		t.Errorf("with Store: GetServiceHistory = %d entries, want 1", len(h))
	}
}

// --- CoreStateProvider 测试 ---

// TestCoreStateProvider_SetDiscovery_Nil 验证 nil receiver 和 nil 参数安全处理。
func TestCoreStateProvider_SetDiscovery_Nil(t *testing.T) {
	// nil 参数 → no-op
	p := &CoreStateProvider{
		StateMachines: map[string]*core.StateMachine{},
		Discovery:     &watch.DiscoveryResult{},
	}
	p.SetDiscovery(nil)
	if p.Discovery == nil {
		t.Errorf("SetDiscovery(nil) should be no-op, but Discovery was set to nil")
	}

	// nil receiver → no-op（不应 panic）
	var nilP *CoreStateProvider
	nilP.SetDiscovery(&watch.DiscoveryResult{})
}

// TestCoreStateProvider_SetDiscovery_AddsAndRemoves 验证 SetDiscovery 添加新服务
// 状态机，并移除已删除目录的非运行中服务状态机。
func TestCoreStateProvider_SetDiscovery_AddsAndRemoves(t *testing.T) {
	// 初始：已有 svc1（pending）和 svc2（up，运行中）
	sm1 := core.NewStateMachine()
	sm1.SetName("svc1")
	sm2 := core.NewStateMachine()
	sm2.SetName("svc2")
	// sm2 转移到 up 状态
	sm2.Transition(core.EventDependsReady)
	sm2.Transition(core.EventProcessStarted)
	if sm2.Current() != core.StateUp {
		t.Fatalf("setup: sm2.Current = %s, want up", sm2.Current())
	}

	p := &CoreStateProvider{
		StateMachines: map[string]*core.StateMachine{
			"svc1": sm1,
			"svc2": sm2,
		},
	}

	// 新 Discovery 只有 svc2（svc1 目录被删）和新增 svc3
	enabled := false
	newDisc := &watch.DiscoveryResult{
		Services: map[string]*watch.ServiceEntry{
			"svc2": {Name: "svc2", ConfigPath: "/svc2/service.yaml"},
			"svc3": {
				Name:       "svc3",
				ConfigPath: "/svc3/service.yaml",
				Config:     &config.ServiceConfig{Name: "svc3", Autostart: &enabled},
			},
		},
	}

	p.SetDiscovery(newDisc)

	// svc1（pending，非运行）应被移除
	if _, ok := p.StateMachines["svc1"]; ok {
		t.Errorf("svc1 should be removed (non-running + dir deleted)")
	}
	// svc2（up，运行中）应保留
	if _, ok := p.StateMachines["svc2"]; !ok {
		t.Errorf("svc2 should be retained (running)")
	}
	// svc3 应被新增
	sm3, ok := p.StateMachines["svc3"]
	if !ok {
		t.Fatalf("svc3 should be added as new state machine")
	}
	if sm3.Current() != core.StatePending {
		t.Errorf("svc3 initial state = %s, want pending", sm3.Current())
	}
}

// TestCoreStateProvider_ListServiceStates 验证 ListServiceStates 返回所有状态机的状态。
func TestCoreStateProvider_ListServiceStates(t *testing.T) {
	sm1 := core.NewStateMachine()
	sm1.SetName("svc1")
	sm2 := core.NewStateMachine()
	sm2.SetName("svc2")

	p := &CoreStateProvider{
		StateMachines: map[string]*core.StateMachine{
			"svc1": sm1,
			"svc2": sm2,
		},
		Discovery: &watch.DiscoveryResult{
			Services: map[string]*watch.ServiceEntry{
				"svc1": {Name: "svc1", ConfigPath: "/svc1.yaml"},
				"svc2": {Name: "svc2", ConfigPath: "/svc2.yaml"},
			},
		},
	}

	states := p.ListServiceStates()
	if len(states) != 2 {
		t.Fatalf("expected 2 states, got %d", len(states))
	}
	if _, ok := states["svc1"]; !ok {
		t.Errorf("states missing svc1")
	}
	if _, ok := states["svc2"]; !ok {
		t.Errorf("states missing svc2")
	}
	// 默认初始状态应为 pending
	if states["svc1"].State != core.StatePending {
		t.Errorf("svc1 state = %s, want pending", states["svc1"].State)
	}
	// Enabled 默认为 true（无 Autostart 配置）
	if !states["svc1"].Enabled {
		t.Errorf("svc1 Enabled = false, want true (default)")
	}
}

// --- ConfigAuthProvider 测试 ---

// TestConfigAuthProvider_VerifyToken 验证常量时间 token 比较。
func TestConfigAuthProvider_VerifyToken(t *testing.T) {
	tests := []struct {
		name   string
		stored string
		input  string
		want   bool
	}{
		{"Correct", "secret-token", "secret-token", true},
		{"Wrong", "secret-token", "wrong-token", false},
		{"Empty", "secret-token", "", false},
		{"BothEmpty", "", "", true},
		{"DifferentLength", "abc", "abcd", false},
		{"InputEmptyStoredSet", "abc", "", false},
		{"StoredEmptyInputSet", "", "abc", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &ConfigAuthProvider{AuthToken: tt.stored}
			if got := p.VerifyToken(tt.input); got != tt.want {
				t.Errorf("VerifyToken(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

// --- ConfigSettingsProvider 测试 ---

// TestConfigSettingsProvider_GetSettings 验证 GetSettings 返回配置中的 Settings 引用。
func TestConfigSettingsProvider_GetSettings(t *testing.T) {
	cfg := &config.Config{Settings: config.Settings{HTTPListen: ":7979", AuthMode: "none"}}
	p := &ConfigSettingsProvider{Config: cfg, BaseDir: t.TempDir()}
	s := p.GetSettings()
	if s.HTTPListen != ":7979" {
		t.Errorf("HTTPListen = %q, want ':7979'", s.HTTPListen)
	}
	if s.AuthMode != "none" {
		t.Errorf("AuthMode = %q, want 'none'", s.AuthMode)
	}
}

// TestConfigSettingsProvider_UpdateSettings_PreservesAuthToken 验证空 auth_token 被保留。
// F-06-001: 防止前端未传 auth_token 时被清空。
func TestConfigSettingsProvider_UpdateSettings_PreservesAuthToken(t *testing.T) {
	cfg := &config.Config{Settings: config.Settings{AuthToken: "old-token"}}
	p := &ConfigSettingsProvider{Config: cfg, BaseDir: t.TempDir()}

	// 新 settings 未设 AuthToken（空字符串）→ 应保留旧值
	newSettings := &config.Settings{HTTPListen: ":9090"}
	if err := p.UpdateSettings(newSettings); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	if p.Config.Settings.AuthToken != "old-token" {
		t.Errorf("AuthToken = %q, want 'old-token' (should be preserved)", p.Config.Settings.AuthToken)
	}
	if p.Config.Settings.HTTPListen != ":9090" {
		t.Errorf("HTTPListen = %q, want ':9090'", p.Config.Settings.HTTPListen)
	}

	// 显式设置新 AuthToken 应被覆盖
	newSettings2 := &config.Settings{AuthToken: "new-token"}
	if err := p.UpdateSettings(newSettings2); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	if p.Config.Settings.AuthToken != "new-token" {
		t.Errorf("AuthToken = %q, want 'new-token'", p.Config.Settings.AuthToken)
	}
}

// TestConfigSettingsProvider_UpdateSettings_Nil 验证 nil 参数安全返回。
func TestConfigSettingsProvider_UpdateSettings_Nil(t *testing.T) {
	cfg := &config.Config{}
	p := &ConfigSettingsProvider{Config: cfg, BaseDir: t.TempDir()}
	if err := p.UpdateSettings(nil); err != nil {
		t.Errorf("UpdateSettings(nil) error = %v, want nil", err)
	}
}

// TestConfigSettingsProvider_GetEnv_NoFile 验证 env 文件不存在时返回空对象。
func TestConfigSettingsProvider_GetEnv_NoFile(t *testing.T) {
	cfg := &config.Config{}
	p := &ConfigSettingsProvider{Config: cfg, BaseDir: t.TempDir()}
	env, err := p.GetEnv()
	if err != nil {
		t.Errorf("GetEnv error = %v, want nil (file not exist is OK)", err)
	}
	if env == nil {
		t.Fatalf("GetEnv returned nil env")
	}
	if env.Env == nil {
		t.Errorf("GetEnv returned nil Env map, want non-nil")
	}
}

// TestConfigSettingsProvider_UpdateAndGetEnv 验证 env 文件读写往返。
func TestConfigSettingsProvider_UpdateAndGetEnv(t *testing.T) {
	baseDir := t.TempDir()
	cfg := &config.Config{}
	p := &ConfigSettingsProvider{Config: cfg, BaseDir: baseDir}

	enabled := true
	envFile := &config.EnvFile{
		Env: map[string]config.EnvVar{
			"FOO": {Value: "bar", Enabled: &enabled},
			"BAZ": {Value: "qux"},
		},
	}
	if err := p.UpdateEnv(envFile); err != nil {
		t.Fatalf("UpdateEnv: %v", err)
	}

	// 验证文件确实写入
	envPath := filepath.Join(baseDir, "env", "00-base.yaml")
	if _, err := os.Stat(envPath); err != nil {
		t.Errorf("env file not written: %v", err)
	}

	// 读回应一致
	env, err := p.GetEnv()
	if err != nil {
		t.Fatalf("GetEnv after update: %v", err)
	}
	if env.Env["FOO"].Value != "bar" {
		t.Errorf("FOO value = %q, want 'bar'", env.Env["FOO"].Value)
	}
	if env.Env["BAZ"].Value != "qux" {
		t.Errorf("BAZ value = %q, want 'qux'", env.Env["BAZ"].Value)
	}
}

// TestConfigSettingsProvider_UpdateEnv_Nil 验证 nil 参数安全返回。
func TestConfigSettingsProvider_UpdateEnv_Nil(t *testing.T) {
	p := &ConfigSettingsProvider{Config: &config.Config{}, BaseDir: t.TempDir()}
	if err := p.UpdateEnv(nil); err != nil {
		t.Errorf("UpdateEnv(nil) error = %v, want nil", err)
	}
}

// TestConfigSettingsProvider_RuntimesConfig 验证 runtimes 读写。
func TestConfigSettingsProvider_RuntimesConfig(t *testing.T) {
	cfg := &config.Config{Runtimes: map[string]string{"python": "/usr/bin/python3"}}
	p := &ConfigSettingsProvider{Config: cfg, BaseDir: t.TempDir()}

	got := p.GetRuntimesConfig()
	if got["python"] != "/usr/bin/python3" {
		t.Errorf("GetRuntimesConfig[python] = %q, want '/usr/bin/python3'", got["python"])
	}

	newRT := map[string]string{"node": "/usr/bin/node"}
	if err := p.UpdateRuntimesConfig(newRT); err != nil {
		t.Fatalf("UpdateRuntimesConfig: %v", err)
	}
	if p.Config.Runtimes["node"] != "/usr/bin/node" {
		t.Errorf("after update: Runtimes[node] = %q, want '/usr/bin/node'", p.Config.Runtimes["node"])
	}
	if _, ok := p.Config.Runtimes["python"]; ok {
		t.Errorf("after update: Runtimes[python] should be gone")
	}
}

// TestConfigSettingsProvider_EnvFiles 验证 env_files 读写。
func TestConfigSettingsProvider_EnvFiles(t *testing.T) {
	cfg := &config.Config{EnvFiles: []string{"env/00-base.yaml"}}
	p := &ConfigSettingsProvider{Config: cfg, BaseDir: t.TempDir()}

	got := p.GetEnvFiles()
	if len(got) != 1 || got[0] != "env/00-base.yaml" {
		t.Errorf("GetEnvFiles = %v, want [env/00-base.yaml]", got)
	}

	if err := p.UpdateEnvFiles([]string{"env/01.yaml", "env/02.yaml"}); err != nil {
		t.Fatalf("UpdateEnvFiles: %v", err)
	}
	if len(p.Config.EnvFiles) != 2 {
		t.Errorf("after update: EnvFiles len = %d, want 2", len(p.Config.EnvFiles))
	}
}

// TestConfigSettingsProvider_ExtensionDirs 验证 extension_dirs 读写。
func TestConfigSettingsProvider_ExtensionDirs(t *testing.T) {
	cfg := &config.Config{ExtensionDirs: []string{"/etc/supd/extensions"}}
	p := &ConfigSettingsProvider{Config: cfg, BaseDir: t.TempDir()}

	got := p.GetExtensionDirs()
	if len(got) != 1 || got[0] != "/etc/supd/extensions" {
		t.Errorf("GetExtensionDirs = %v, want [/etc/supd/extensions]", got)
	}

	if err := p.UpdateExtensionDirs([]string{"/a", "/b"}); err != nil {
		t.Fatalf("UpdateExtensionDirs: %v", err)
	}
	if len(p.Config.ExtensionDirs) != 2 {
		t.Errorf("after update: ExtensionDirs len = %d, want 2", len(p.Config.ExtensionDirs))
	}
}

// TestConfigSettingsProvider_Defaults 验证 defaults 读写。
func TestConfigSettingsProvider_Defaults(t *testing.T) {
	cfg := &config.Config{Defaults: config.DefaultRestart{Restart: config.RestartConfig{Policy: "always", MaxRetries: config.IntPtr(3)}}}
	p := &ConfigSettingsProvider{Config: cfg, BaseDir: t.TempDir()}

	got := p.GetDefaults()
	if got.Restart.Policy != "always" {
		t.Errorf("GetDefaults.Policy = %q, want 'always'", got.Restart.Policy)
	}
	if got.Restart.MaxRetries == nil || *got.Restart.MaxRetries != 3 {
		t.Errorf("GetDefaults.MaxRetries = %v, want 3", got.Restart.MaxRetries)
	}

	newDefaults := config.DefaultRestart{Restart: config.RestartConfig{Policy: "never"}}
	if err := p.UpdateDefaults(newDefaults); err != nil {
		t.Fatalf("UpdateDefaults: %v", err)
	}
	if p.Config.Defaults.Restart.Policy != "never" {
		t.Errorf("after update: Policy = %q, want 'never'", p.Config.Defaults.Restart.Policy)
	}
}

// TestConfigSettingsProvider_MutateOrphanIgnoreCommands_Concurrent 验证 H-07-EX-01：
// 10 个并发白名单写入与并发 ApplySettingsJSON 同时落盘并经真实 Server.onSettingsCommitted 通知 OrphanGuard，
// 断言内存、磁盘 config.yaml 及 OrphanGuard 均零丢失且不发生旧通知回写倒退。
func TestConfigSettingsProvider_MutateOrphanIgnoreCommands_Concurrent(t *testing.T) {
	t.Cleanup(func() { logging.SetSupdLogLevel("info") })
	baseDir := t.TempDir()
	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"
	cfg.Settings.LogLevel = "info"
	cfg.Settings.OrphanGuard.Mode = "disabled"

	p := &ConfigSettingsProvider{Config: cfg, BaseDir: baseDir}
	srv := NewServer(cfg)
	og := guard.NewOrphanGuard(baseDir, cfg.Settings.OrphanGuard, guard.NewProcessSnapshotEngine(), guard.OrphanGuardHooks{NoPID1: true})
	srv.orphanGuard = og
	srv.SetProviders(nil, nil, nil, nil, nil, p, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	const n = 10
	start := make(chan struct{})
	errCh := make(chan error, n+1)
	var wg sync.WaitGroup

	for i := 0; i < n; i++ {
		cmd := fmt.Sprintf("worker-%d", i)
		wg.Add(1)
		go func(c string) {
			defer wg.Done()
			<-start
			if err := p.MutateOrphanIgnoreCommands(c, true); err != nil {
				errCh <- fmt.Errorf("mutate %s: %w", c, err)
			}
		}(cmd)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		if err := p.ApplySettingsJSON([]byte(`{"log_level":"debug"}`)); err != nil {
			errCh <- fmt.Errorf("ApplySettingsJSON: %w", err)
		}
	}()

	close(start)
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatal(err)
	}

	assertHasAll := func(where string, list []string) {
		t.Helper()
		got := make(map[string]bool, len(list))
		for _, item := range list {
			got[item] = true
		}
		for i := 0; i < n; i++ {
			want := fmt.Sprintf("worker-%d", i)
			if !got[want] {
				t.Fatalf("%s missing %q; got=%v", where, want, list)
			}
		}
	}

	memSettings := p.GetSettings()
	assertHasAll("memory GetSettings", memSettings.OrphanGuard.IgnoreCommands)
	if memSettings.LogLevel != "debug" {
		t.Fatalf("memory LogLevel = %q, want debug", memSettings.LogLevel)
	}

	diskCfg, err := config.LoadConfig(filepath.Join(baseDir, "config.yaml"))
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	assertHasAll("disk config.yaml", diskCfg.Settings.OrphanGuard.IgnoreCommands)
	if diskCfg.Settings.LogLevel != "debug" {
		t.Fatalf("disk LogLevel = %q, want debug", diskCfg.Settings.LogLevel)
	}

	ogOverview := og.GetOverview(false)
	assertHasAll("OrphanGuard overview", ogOverview.Config.IgnoreCommands)
}

// TestConfigSettingsProvider_MutateOrphanIgnoreCommands_RemoveAndValidation 验证 H-07-EX-01：
// 删除命令、幂等重复增删及非法通配符/路径/空串拦截。
func TestConfigSettingsProvider_MutateOrphanIgnoreCommands_RemoveAndValidation(t *testing.T) {
	baseDir := t.TempDir()
	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"
	p := &ConfigSettingsProvider{Config: cfg, BaseDir: baseDir}

	// 非法输入返回 ErrInvalidRequest
	for _, bad := range []string{"", "   ", "*", "/bin/sh"} {
		err := p.MutateOrphanIgnoreCommands(bad, true)
		var svcErr *errors.ServiceError
		if !stderrors.As(err, &svcErr) || svcErr.Code != errors.ErrInvalidRequest {
			t.Fatalf("MutateOrphanIgnoreCommands(%q, true) err = %v, want ErrInvalidRequest", bad, err)
		}
	}

	// 添加 + 幂等重复添加
	if err := p.MutateOrphanIgnoreCommands("redis-server", true); err != nil {
		t.Fatalf("add failed: %v", err)
	}
	if err := p.MutateOrphanIgnoreCommands("redis-server", true); err != nil {
		t.Fatalf("duplicate add failed: %v", err)
	}
	if got := p.GetSettings().OrphanGuard.IgnoreCommands; len(got) != 1 || got[0] != "redis-server" {
		t.Fatalf("after duplicate add got %v, want [redis-server]", got)
	}

	// 删除 + 幂等重复删除
	if err := p.MutateOrphanIgnoreCommands("redis-server", false); err != nil {
		t.Fatalf("remove failed: %v", err)
	}
	if err := p.MutateOrphanIgnoreCommands("redis-server", false); err != nil {
		t.Fatalf("duplicate remove failed: %v", err)
	}
	if got := p.GetSettings().OrphanGuard.IgnoreCommands; len(got) != 0 {
		t.Fatalf("after remove got %v, want empty", got)
	}
}

// TestConfigSettingsProvider_PointerDeepCopyAndNoRace_Y12AUD01 验证 Y12-AUD-01：
// 1) ApplySettingsJSON 校验失败返 400 时，不得原地改写已提交 p.Config 的 *bool 指针字段；
// 2) GetSettings / GetDefaults 返回的 *bool / *int 指针与内部 p.Config 隔离；
// 3) ApplySettingsJSON 与 StorageGuard.GetOverview 并发执行零 DATA RACE。
func TestConfigSettingsProvider_PointerDeepCopyAndNoRace_Y12AUD01(t *testing.T) {
	t.Run("failed_validation_does_not_pollute_committed_bool_ptrs", func(t *testing.T) {
		baseDir := t.TempDir()
		cfg := &config.Config{}
		config.SetDefaults(cfg)
		cfg.Settings.AuthMode = "none"
		p := &ConfigSettingsProvider{Config: cfg, BaseDir: baseDir}

		if !p.GetSettings().StorageGuard.EffectiveEnabled() || !p.GetSettings().OrphanGuard.EffectiveCleanupOnServiceStop() {
			t.Fatal("precondition: expected default true for StorageGuard.Enabled and OrphanGuard.CleanupOnServiceStop")
		}

		// disk_warn_percent=10 违反校验规则（须在 50..99），必须返回 400 且不得污染已提交的 *bool 字段
		err := p.ApplySettingsJSON([]byte(`{"storage_guard":{"enabled":false,"disk_warn_percent":10},"orphan_guard":{"cleanup_on_service_stop":false,"notify_on_action":false}}`))
		var svcErr *errors.ServiceError
		if !stderrors.As(err, &svcErr) || svcErr.Code != errors.ErrInvalidRequest {
			t.Fatalf("err = %v, want ErrInvalidRequest", err)
		}

		got := p.GetSettings()
		if !got.StorageGuard.EffectiveEnabled() {
			t.Fatal("StorageGuard.Enabled was polluted to false by rejected ApplySettingsJSON")
		}
		if !got.OrphanGuard.EffectiveCleanupOnServiceStop() {
			t.Fatal("OrphanGuard.CleanupOnServiceStop was polluted to false by rejected ApplySettingsJSON")
		}
		if !got.OrphanGuard.EffectiveNotifyOnAction() {
			t.Fatal("OrphanGuard.NotifyOnAction was polluted to false by rejected ApplySettingsJSON")
		}

		// 修改 GetSettings / GetDefaults 返回值中的指针不得影响内部 p.Config
		*got.StorageGuard.Enabled = false
		if !p.GetSettings().StorageGuard.EffectiveEnabled() {
			t.Fatal("mutating GetSettings().StorageGuard.Enabled polluted internal p.Config")
		}
		defs := p.GetDefaults()
		if defs.Restart.MaxRetries != nil {
			*defs.Restart.MaxRetries = 999
			if gotDefs := p.GetDefaults(); gotDefs.Restart.MaxRetries != nil && *gotDefs.Restart.MaxRetries == 999 {
				t.Fatal("mutating GetDefaults().Restart.MaxRetries polluted internal p.Config")
			}
		}
	})

	t.Run("concurrent_apply_and_storage_guard_no_race", func(t *testing.T) {
		baseDir := t.TempDir()
		cfg := &config.Config{}
		config.SetDefaults(cfg)
		cfg.Settings.AuthMode = "none"
		cfg.Settings.OrphanGuard.Mode = "disabled"

		p := &ConfigSettingsProvider{Config: cfg, BaseDir: baseDir}
		srv := NewServer(cfg)
		sg := guard.NewStorageGuard(baseDir, t.TempDir(), cfg.Settings.StorageGuard, guard.NewProcessSnapshotEngine(), guard.StorageGuardHooks{})
		srv.storageGuard = sg
		srv.SetProviders(nil, nil, nil, nil, nil, p, nil, nil, nil, nil, nil, nil, nil, nil, nil)

		var wg sync.WaitGroup
		stop := make(chan struct{})

		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if i%2 == 0 {
					_ = p.ApplySettingsJSON([]byte(`{"storage_guard":{"enabled":false}}`))
				} else {
					_ = p.ApplySettingsJSON([]byte(`{"storage_guard":{"enabled":true}}`))
				}
			}
			close(stop)
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = sg.GetOverview()
					_ = p.GetSettings().StorageGuard.EffectiveEnabled()
				}
			}
		}()

		wg.Wait()
	})
}

// --- FileLogProvider 测试 ---

// TestFileLogProvider_GetServiceLogs_NotExist 验证日志文件不存在时返回 (nil, 0, nil)。
func TestFileLogProvider_GetServiceLogs_NotExist(t *testing.T) {
	p := &FileLogProvider{LogDir: t.TempDir()}
	lines, pos, err := p.GetServiceLogs("nosvc", 0)
	if err != nil {
		t.Errorf("err = %v, want nil for not-exist", err)
	}
	if lines != nil {
		t.Errorf("lines = %v, want nil for not-exist", lines)
	}
	if pos != 0 {
		t.Errorf("pos = %d, want 0 for not-exist", pos)
	}
}

// TestFileLogProvider_GetServiceLogs_WithExtFilter 验证过滤 [ext:...] 行。
// REQ-F-010: 服务进程日志接口应仅返回进程输出，过滤扩展日志行。
func TestFileLogProvider_GetServiceLogs_WithExtFilter(t *testing.T) {
	logDir := t.TempDir()
	svcLogDir := filepath.Join(logDir, "services", "svc1")
	if err := os.MkdirAll(svcLogDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	content := "process line 1\n[ext:foo] ext log line\nprocess line 2\n[ext:bar] another ext\nprocess line 3\n"
	if err := os.WriteFile(filepath.Join(svcLogDir, "current"), []byte(content), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}

	p := &FileLogProvider{LogDir: logDir}
	lines, pos, err := p.GetServiceLogs("svc1", 0)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(lines) != 3 {
		t.Fatalf("expected 3 process lines (ext filtered), got %d: %v", len(lines), lines)
	}
	for _, l := range lines {
		if strings.Contains(l, "[ext:") {
			t.Errorf("ext line not filtered: %s", l)
		}
	}
	if pos != int64(len(content)) {
		t.Errorf("pos = %d, want %d", pos, len(content))
	}
}

// TestFileLogProvider_GetServiceLogs_WithSincePos 验证 sincePos 偏移读取。
func TestFileLogProvider_GetServiceLogs_WithSincePos(t *testing.T) {
	logDir := t.TempDir()
	svcLogDir := filepath.Join(logDir, "services", "svc1")
	if err := os.MkdirAll(svcLogDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	content := "line1\nline2\nline3\n"
	if err := os.WriteFile(filepath.Join(svcLogDir, "current"), []byte(content), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}

	p := &FileLogProvider{LogDir: logDir}
	// 从第6字节开始读取（跳过 "line1\n"）
	lines, pos, err := p.GetServiceLogs("svc1", 6)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines after seek, got %d: %v", len(lines), lines)
	}
	if lines[0] != "line2" {
		t.Errorf("lines[0] = %q, want 'line2'", lines[0])
	}
	if pos != int64(len(content)) {
		t.Errorf("pos = %d, want %d", pos, len(content))
	}
}

// TestFileLogProvider_SearchServiceLogs 验证日志搜索返回匹配行内容。
func TestFileLogProvider_SearchServiceLogs(t *testing.T) {
	logDir := t.TempDir()
	svcLogDir := filepath.Join(logDir, "services", "svc1")
	if err := os.MkdirAll(svcLogDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	content := "error: connection refused\ninfo: started\nerror: timeout\n"
	if err := os.WriteFile(filepath.Join(svcLogDir, "current"), []byte(content), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}

	p := &FileLogProvider{LogDir: logDir}
	lines, err := p.SearchServiceLogs("svc1", "error", 100)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(lines) != 2 {
		t.Fatalf("expected 2 matches, got %d: %v", len(lines), lines)
	}
}

// --- CoreWatchProvider 测试 ---

// TestCoreWatchProvider_SetDiscovery_Nil 验证 nil 参数与 nil receiver 安全。
func TestCoreWatchProvider_SetDiscovery_Nil(t *testing.T) {
	p := &CoreWatchProvider{Discovery: &watch.DiscoveryResult{}}
	p.SetDiscovery(nil)
	if p.Discovery == nil {
		t.Errorf("SetDiscovery(nil) should be no-op")
	}
	var nilP *CoreWatchProvider
	nilP.SetDiscovery(&watch.DiscoveryResult{}) // 不应 panic
}

// TestCoreWatchProvider_GetDiscovery_Nil 验证 Discovery 为 nil 时返回 nil。
func TestCoreWatchProvider_GetDiscovery_Nil(t *testing.T) {
	p := &CoreWatchProvider{}
	if d := p.GetDiscovery(); d != nil {
		t.Errorf("GetDiscovery with nil Discovery = %v, want nil", d)
	}
}

// TestCoreWatchProvider_GetDiscovery_WithServicesAndExts 验证映射服务与扩展条目。
func TestCoreWatchProvider_GetDiscovery_WithServicesAndExts(t *testing.T) {
	discovery := &watch.DiscoveryResult{
		Services: map[string]*watch.ServiceEntry{
			"web": {
				Name:       "web",
				ConfigPath: "/svc/web/service.yaml",
				Extensions: map[string]*watch.ExtensionEntry{
					"webext": {
						Name:        "webext",
						ConfigPath:  "/svc/web/extensions/webext/meta.yaml",
						ServiceName: "web",
					},
				},
			},
		},
		GlobalExts: map[string]*watch.ExtensionEntry{
			"gext": {
				Name:       "gext",
				ConfigPath: "/extensions/gext/meta.yaml",
			},
		},
	}
	p := &CoreWatchProvider{Discovery: discovery}
	d := p.GetDiscovery()
	if d == nil {
		t.Fatalf("GetDiscovery returned nil")
	}
	if len(d.Services) != 1 {
		t.Fatalf("Services count = %d, want 1", len(d.Services))
	}
	webInfo, ok := d.Services["web"]
	if !ok {
		t.Fatalf("missing 'web' in services")
	}
	if webInfo.ConfigPath != "/svc/web/service.yaml" {
		t.Errorf("web ConfigPath = %q, want '/svc/web/service.yaml'", webInfo.ConfigPath)
	}
	if len(webInfo.Extensions) != 1 {
		t.Errorf("web Extensions count = %d, want 1", len(webInfo.Extensions))
	}
	if webInfo.Extensions["webext"].ServiceName != "web" {
		t.Errorf("webext ServiceName = %q, want 'web'", webInfo.Extensions["webext"].ServiceName)
	}
	if len(d.GlobalExts) != 1 {
		t.Fatalf("GlobalExts count = %d, want 1", len(d.GlobalExts))
	}
	if d.GlobalExts["gext"].ConfigPath != "/extensions/gext/meta.yaml" {
		t.Errorf("gext ConfigPath = %q, want '/extensions/gext/meta.yaml'", d.GlobalExts["gext"].ConfigPath)
	}
	// 全局扩展的 ServiceName 应为空
	if d.GlobalExts["gext"].ServiceName != "" {
		t.Errorf("gext ServiceName = %q, want '' (global)", d.GlobalExts["gext"].ServiceName)
	}
}

// TestCoreWatchProvider_ReloadConfig 验证 ReloadConfig 触发新发现并更新 Discovery。
func TestCoreWatchProvider_ReloadConfig(t *testing.T) {
	baseDir := t.TempDir()
	logDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "svc1")
	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	svcYAML := "name: svc1\nversion: \"1\"\ncommand:\n  - sleep\n  - \"1\"\n"
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte(svcYAML), 0644); err != nil {
		t.Fatalf("write service.yaml: %v", err)
	}

	p := &CoreWatchProvider{BaseDir: baseDir, LogDir: logDir}
	if err := p.ReloadConfig(); err != nil {
		t.Fatalf("ReloadConfig: %v", err)
	}
	if p.Discovery == nil {
		t.Fatalf("Discovery not set after ReloadConfig")
	}
	if len(p.Discovery.Services) != 1 {
		t.Errorf("Services count = %d, want 1", len(p.Discovery.Services))
	}
}

// --- OsFileProvider 测试 ---

// TestOsFileProvider_FileTree 验证 FileTree 返回根目录下的文件和子目录节点。
func TestOsFileProvider_FileTree(t *testing.T) {
	baseDir := t.TempDir()
	servicesDir := filepath.Join(baseDir, "services")
	if err := os.MkdirAll(servicesDir, 0755); err != nil {
		t.Fatalf("mkdir services: %v", err)
	}
	if err := os.WriteFile(filepath.Join(servicesDir, "file1.txt"), []byte("hello"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	subDir := filepath.Join(servicesDir, "subdir")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "file2.txt"), []byte("world"), 0644); err != nil {
		t.Fatalf("write subdir: %v", err)
	}

	p := &OsFileProvider{BaseDir: baseDir, PathValidator: NewPathValidator(baseDir)}
	nodes, err := p.FileTree("services")
	if err != nil {
		t.Fatalf("FileTree: %v", err)
	}

	var foundFile, foundDir bool
	for _, n := range nodes {
		if n.Name == "file1.txt" {
			foundFile = true
			if n.IsDir {
				t.Errorf("file1.txt IsDir = true, want false")
			}
			if n.Size != 5 {
				t.Errorf("file1.txt Size = %d, want 5", n.Size)
			}
		}
		if n.Name == "subdir" {
			foundDir = true
			if !n.IsDir {
				t.Errorf("subdir IsDir = false, want true")
			}
			if len(n.Children) != 1 {
				t.Errorf("subdir Children count = %d, want 1", len(n.Children))
			}
		}
	}
	if !foundFile {
		t.Errorf("file1.txt not found in tree")
	}
	if !foundDir {
		t.Errorf("subdir not found in tree")
	}
}

// TestOsFileProvider_FileTree_InvalidPath 验证含 ".." 的路径被拒绝。
func TestOsFileProvider_FileTree_InvalidPath(t *testing.T) {
	baseDir := t.TempDir()
	p := &OsFileProvider{BaseDir: baseDir, PathValidator: NewPathValidator(baseDir)}
	_, err := p.FileTree("../etc")
	if err == nil {
		t.Errorf("expected error for '..' path, got nil")
	}
}

// TestOsFileProvider_FileTree_HidesForbiddenRoots 验证内部目录和根文件不进入文件树。
func TestOsFileProvider_FileTree_HidesForbiddenRoots(t *testing.T) {
	baseDir := t.TempDir()
	for _, name := range []string{"history", "script_tmp", ".supd"} {
		if err := os.MkdirAll(filepath.Join(baseDir, name), 0755); err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}
	}
	if err := os.WriteFile(filepath.Join(baseDir, "config.yaml"), []byte("settings: {}"), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(baseDir, "services"), 0755); err != nil {
		t.Fatalf("mkdir services: %v", err)
	}

	p := &OsFileProvider{BaseDir: baseDir, PathValidator: NewPathValidator(baseDir)}
	nodes, err := p.FileTree("")
	if err != nil {
		t.Fatalf("FileTree: %v", err)
	}
	if len(nodes) != 1 || nodes[0].Name != "services" {
		t.Fatalf("tree nodes = %+v, want only services", nodes)
	}
}

// TestOsFileProvider_ReadWriteCreateDeleteMove 覆盖文件操作 CRUD + 移动。
func TestOsFileProvider_ReadWriteCreateDeleteMove(t *testing.T) {
	baseDir := t.TempDir()
	p := &OsFileProvider{
		BaseDir:       baseDir,
		PathValidator: NewPathValidator(baseDir),
		HistoryDir:    filepath.Join(baseDir, "history"),
	}

	// WriteFile
	path := filepath.Join(baseDir, "file.txt")
	if err := p.WriteFile(path, []byte("content")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	// ReadFile
	data, err := p.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(data) != "content" {
		t.Errorf("ReadFile = %q, want 'content'", data)
	}
	// CreateFile in non-existing subdir (应自动创建父目录)
	newPath := filepath.Join(baseDir, "subdir", "new.txt")
	if err := p.CreateFile(newPath, []byte("new")); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	// CreateDir
	dirPath := filepath.Join(baseDir, "newdir")
	if err := p.CreateDir(dirPath); err != nil {
		t.Fatalf("CreateDir: %v", err)
	}
	if info, err := os.Stat(dirPath); err != nil || !info.IsDir() {
		t.Errorf("CreateDir did not create dir: %v", err)
	}
	// MoveFile
	movedPath := filepath.Join(baseDir, "moved.txt")
	if err := p.MoveFile(path, movedPath); err != nil {
		t.Fatalf("MoveFile: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("MoveFile: source still exists after move")
	}
	if _, err := os.Stat(movedPath); err != nil {
		t.Errorf("MoveFile: destination missing after move: %v", err)
	}
	// DeleteFile (file)
	if err := p.DeleteFile(movedPath); err != nil {
		t.Fatalf("DeleteFile (file): %v", err)
	}
	// DeleteFile (dir) → RemoveAll
	if err := p.DeleteFile(dirPath); err != nil {
		t.Fatalf("DeleteFile (dir): %v", err)
	}
	if _, err := os.Stat(dirPath); !os.IsNotExist(err) {
		t.Errorf("DeleteFile (dir): dir still exists")
	}
	// DeleteFile 不存在的路径
	if err := p.DeleteFile(filepath.Join(baseDir, "nope")); err == nil {
		t.Errorf("DeleteFile on missing path: expected error, got nil")
	}
}

// TestOsFileProvider_RollbackFile 验证回滚到历史版本。
func TestOsFileProvider_RollbackFile(t *testing.T) {
	baseDir := t.TempDir()
	p := &OsFileProvider{
		BaseDir:       baseDir,
		PathValidator: NewPathValidator(baseDir),
		HistoryDir:    filepath.Join(baseDir, "history"),
	}
	srcFile := filepath.Join(baseDir, "notes.txt")
	if err := os.WriteFile(srcFile, []byte("v1"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := p.SnapshotFile(srcFile); err != nil {
		t.Fatalf("SnapshotFile: %v", err)
	}
	// 修改后再写入
	if err := os.WriteFile(srcFile, []byte("v2"), 0644); err != nil {
		t.Fatalf("write v2: %v", err)
	}
	// 回滚到 v1
	if err := p.RollbackFile(srcFile, 1); err != nil {
		t.Fatalf("RollbackFile: %v", err)
	}
	data, err := p.ReadFile(srcFile)
	if err != nil {
		t.Fatalf("ReadFile after rollback: %v", err)
	}
	if string(data) != "v1" {
		t.Errorf("after rollback content = %q, want 'v1'", data)
	}
	// D-04-2: 回滚无效 config.yaml 应被校验拦截
	badCfg := filepath.Join(baseDir, "config.yaml")
	if err := os.WriteFile(badCfg, []byte("v1"), 0644); err != nil {
		t.Fatalf("write bad config: %v", err)
	}
	if err := p.SnapshotFile(badCfg); err != nil {
		t.Fatalf("SnapshotFile bad config: %v", err)
	}
	if err := p.RollbackFile(badCfg, 1); err == nil {
		t.Errorf("RollbackFile invalid config.yaml: expected validation error, got nil")
	}
	// 回滚不存在的版本 → 错误
	if err := p.RollbackFile(srcFile, 99); err == nil {
		t.Errorf("RollbackFile(99): expected error, got nil")
	}
	// HistoryDir 为空 → 错误
	p2 := &OsFileProvider{BaseDir: baseDir, PathValidator: NewPathValidator(baseDir), HistoryDir: ""}
	if err := p2.RollbackFile(srcFile, 1); err == nil {
		t.Errorf("RollbackFile with empty HistoryDir: expected error, got nil")
	}
}

// TestOsFileProvider_MoveFile_SyncHistory 验证 BUG-02 修复：
// MoveFile 同步移动 history 目录，使 move 后新文件仍能 rollback。
// 复现路径：snapshot → move → rollback 应能成功（原 bug 报 500 "history version not found"）。
func TestOsFileProvider_MoveFile_SyncHistory(t *testing.T) {
	baseDir := t.TempDir()
	p := &OsFileProvider{
		BaseDir:       baseDir,
		PathValidator: NewPathValidator(baseDir),
		HistoryDir:    filepath.Join(baseDir, "history"),
		MaxVersions:   50,
	}
	srcFile := filepath.Join(baseDir, "config.yaml")
	if err := os.WriteFile(srcFile, []byte("v1"), 0644); err != nil {
		t.Fatalf("write v1: %v", err)
	}
	if err := p.SnapshotFile(srcFile); err != nil {
		t.Fatalf("SnapshotFile: %v", err)
	}
	// 修改后再次 snapshot 产生 v2
	if err := os.WriteFile(srcFile, []byte("v2"), 0644); err != nil {
		t.Fatalf("write v2: %v", err)
	}
	if err := p.SnapshotFile(srcFile); err != nil {
		t.Fatalf("SnapshotFile v2: %v", err)
	}

	// 移动文件
	movedPath := filepath.Join(baseDir, "moved.yaml")
	if err := p.MoveFile(srcFile, movedPath); err != nil {
		t.Fatalf("MoveFile: %v", err)
	}

	// 修改 moved 后回滚到 v1（验证 history 目录已同步迁移）
	if err := os.WriteFile(movedPath, []byte("v3"), 0644); err != nil {
		t.Fatalf("write v3: %v", err)
	}
	if err := p.RollbackFile(movedPath, 1); err != nil {
		t.Fatalf("RollbackFile after move (BUG-02 not fixed): %v", err)
	}
	data, err := p.ReadFile(movedPath)
	if err != nil {
		t.Fatalf("ReadFile after rollback: %v", err)
	}
	if string(data) != "v1" {
		t.Errorf("after rollback content = %q, want 'v1'", data)
	}

	// 验证旧 history 目录已不存在（已被 rename 走）
	oldHistDir := filepath.Join(p.HistoryDir, "config.yaml")
	if _, err := os.Stat(oldHistDir); !os.IsNotExist(err) {
		t.Errorf("old history dir should be moved away, but still exists: %v", err)
	}
	// 新 history 目录应存在
	newHistDir := filepath.Join(p.HistoryDir, "moved.yaml")
	if _, err := os.Stat(newHistDir); err != nil {
		t.Errorf("new history dir should exist after move: %v", err)
	}
}

// TestOsFileProvider_ValidateFile 验证 YAML 文件校验。
func TestOsFileProvider_ValidateFile(t *testing.T) {
	baseDir := t.TempDir()
	p := &OsFileProvider{BaseDir: baseDir, PathValidator: NewPathValidator(baseDir)}

	tests := []struct {
		name     string
		path     string
		content  []byte
		wantErrs int
	}{
		{"ValidYAML", "/test.yaml", []byte("key: value\nlist:\n  - a\n  - b\n"), 0},
		{"InvalidYAML", "/test.yaml", []byte("key: [unclosed\n"), 1},
		{"NonYAML", "/test.txt", []byte("anything goes here"), 0},
		{"EmptyYAML", "/test.yaml", []byte(""), 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs, err := p.ValidateFile(tt.path, tt.content)
			if err != nil {
				t.Fatalf("ValidateFile err = %v, want nil", err)
			}
			if len(errs) != tt.wantErrs {
				t.Errorf("got %d errors, want %d: %v", len(errs), tt.wantErrs, errs)
			}
		})
	}
}

// TestOsFileProvider_ValidateFile_StrictUnknownField 验证 BUG-01 修复：
// 对已知配置文件（service.yaml/meta.yaml/env.yaml/config.yaml）能检测未知字段。
// 原实现对 map[string]any 调用 StrictUnmarshal，KnownFields 对 map 无效。
func TestOsFileProvider_ValidateFile_StrictUnknownField(t *testing.T) {
	baseDir := t.TempDir()
	p := &OsFileProvider{BaseDir: baseDir, PathValidator: NewPathValidator(baseDir)}

	tests := []struct {
		name     string
		path     string
		content  string
		wantErrs int
	}{
		{
			name:     "ServiceYAML_UnknownField",
			path:     "/services/demo/service.yaml",
			content:  "name: demo\nversion: \"1.0.0\"\nunknown_field_xyz: value\ncommand: [\"sleep\"]\n",
			wantErrs: 1,
		},
		{
			name:     "ServiceYAML_Valid",
			path:     "/services/demo/service.yaml",
			content:  "name: demo\nversion: \"1.0.0\"\ncommand: [\"sleep\"]\n",
			wantErrs: 0,
		},
		{
			name:     "MetaYAML_UnknownField",
			path:     "/extensions/demo/meta.yaml",
			content:  "name: demo\nversion: \"1.0\"\nentry: run.sh\nunknown_field: 123\n",
			wantErrs: 1,
		},
		{
			name:     "MetaYAML_Valid",
			path:     "/extensions/demo/meta.yaml",
			content:  "name: demo\nversion: \"1.0.0\"\nentry: run.sh\n",
			wantErrs: 0,
		},
		{
			name:     "EnvYAML_UnknownField",
			path:     "/services/demo/env.yaml",
			content:  "env:\n  FOO:\n    value: bar\nunknown_field: 1\n",
			wantErrs: 1,
		},
		{
			name:     "EnvYAML_Valid",
			path:     "/services/demo/env.yaml",
			content:  "env:\n  FOO:\n    value: bar\n",
			wantErrs: 0,
		},
		{
			name:     "ConfigYAML_UnknownField",
			path:     "/config.yaml",
			content:  "settings:\n  http_listen: \":8080\"\nunknown_field: 1\n",
			wantErrs: 1,
		},
		{
			name:     "ConfigYAML_Valid",
			path:     "/config.yaml",
			content:  "settings:\n  http_listen: \":8080\"\n  auth_mode: none\n",
			wantErrs: 0,
		},
		{
			name:     "OtherYAML_NoStrictCheck",
			path:     "/data/custom.yaml",
			content:  "any_field: value\nother_field: 123\n",
			wantErrs: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs, err := p.ValidateFile(tt.path, []byte(tt.content))
			if err != nil {
				t.Fatalf("ValidateFile err = %v, want nil", err)
			}
			if len(errs) != tt.wantErrs {
				t.Errorf("got %d errors, want %d: %v", len(errs), tt.wantErrs, errs)
			}
		})
	}
}

// --- ConfigRuntimeProvider 测试 ---

// TestConfigRuntimeProvider_UploadAndDelete 验证上传和删除运行时二进制文件。
func TestConfigRuntimeProvider_UploadAndDelete(t *testing.T) {
	baseDir := t.TempDir()
	p := &ConfigRuntimeProvider{Config: &config.Config{}, BaseDir: baseDir}

	data := []byte("#!/bin/sh\necho hello\n")
	if err := p.UploadRuntime("myrt", data); err != nil {
		t.Fatalf("UploadRuntime: %v", err)
	}
	// 验证文件存在
	rtPath := filepath.Join(baseDir, "runtimes", "myrt")
	if _, err := os.Stat(rtPath); err != nil {
		t.Errorf("runtime file not written: %v", err)
	}
	// 验证权限 0755
	info, _ := os.Stat(rtPath)
	if info.Mode().Perm() != 0755 {
		t.Errorf("runtime perm = %v, want 0755", info.Mode().Perm())
	}
	// 删除
	if err := p.DeleteRuntime("myrt"); err != nil {
		t.Fatalf("DeleteRuntime: %v", err)
	}
	if _, err := os.Stat(rtPath); !os.IsNotExist(err) {
		t.Errorf("runtime file still exists after delete")
	}
}

// TestConfigRuntimeProvider_DeleteRuntime_NotExist 验证删除不存在的运行时返回错误。
func TestConfigRuntimeProvider_DeleteRuntime_NotExist(t *testing.T) {
	p := &ConfigRuntimeProvider{Config: &config.Config{}, BaseDir: t.TempDir()}
	if err := p.DeleteRuntime("nonexistent"); err == nil {
		t.Errorf("DeleteRuntime on missing: expected error, got nil")
	}
}

// TestConfigRuntimeProvider_ListRuntimes 验证 ListRuntimes 返回发现的运行时列表。
func TestConfigRuntimeProvider_ListRuntimes(t *testing.T) {
	baseDir := t.TempDir()
	// 在 baseDir/runtimes 放置一个可执行文件
	rtDir := filepath.Join(baseDir, "runtimes")
	if err := os.MkdirAll(rtDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	rtPath := filepath.Join(rtDir, "myruntime")
	if err := os.WriteFile(rtPath, []byte("#!/bin/sh\necho hi\n"), 0755); err != nil {
		t.Fatalf("write: %v", err)
	}

	p := &ConfigRuntimeProvider{Config: &config.Config{Runtimes: map[string]string{"myruntime": rtPath}}, BaseDir: baseDir}
	runtimes := p.ListRuntimes()

	// 至少应包含 myruntime
	found := false
	for _, rt := range runtimes {
		if rt.Alias == "myruntime" {
			found = true
			if rt.Path == "" {
				t.Errorf("myruntime Path = empty, want non-empty")
			}
		}
	}
	if !found {
		t.Errorf("myruntime not in ListRuntimes result: %v", runtimes)
	}
}

// TestConfigRuntimeProvider_UploadRuntime_Invalid 验证非法内容上传失败且不污染目录。
func TestConfigRuntimeProvider_UploadRuntime_Invalid(t *testing.T) {
	baseDir := t.TempDir()
	p := &ConfigRuntimeProvider{Config: &config.Config{}, BaseDir: baseDir}

	// 非法 name（路径穿越）
	if err := p.UploadRuntime("../evil", []byte("#!/bin/sh\n")); err == nil {
		t.Error("expected error for path traversal name")
	}
	if _, err := os.Lstat(filepath.Join(baseDir, "evil")); !os.IsNotExist(err) {
		t.Error("path traversal should not create file outside runtimes/")
	}

	// 分类失败：文本
	if err := p.UploadRuntime("plain", []byte("just text\n")); err == nil {
		t.Error("expected error for plain text upload")
	}
	// 分类失败：wasm
	if err := p.UploadRuntime("x.wasm", []byte("\x00asm\x01\x00\x00\x00")); err == nil {
		t.Error("expected error for wasm upload")
	}
	// 均不应产生目标文件
	for _, n := range []string{"plain", "x.wasm"} {
		if _, err := os.Lstat(filepath.Join(baseDir, "runtimes", n)); !os.IsNotExist(err) {
			t.Errorf("%s should not exist after failed upload", n)
		}
	}
	// 无临时文件残留（点前缀文件应被清理）
	entries, _ := os.ReadDir(filepath.Join(baseDir, "runtimes"))
	for _, e := range entries {
		if len(e.Name()) > 0 && e.Name()[0] == '.' {
			t.Errorf("temp file %s should be cleaned up", e.Name())
		}
	}
}

// TestUploadRuntime_RejectsSharedObjectAndInvalidAlias_A1202 验证 A-12-02：
// 1) Provider Sink 拒绝非法别名（点前缀/-前缀/含空格/超64字符）且不空建 runtimes/ 目录；
// 2) Provider Sink 拒绝 ELF 共享库命名（libc.so.6 / libfoo.so），但放行名为 legit.so 的 shebang 脚本；
// 3) HTTP Handler 在读完大请求体前即快速拒绝非法别名，并返回 400 INVALID_REQUEST。
func TestUploadRuntime_RejectsSharedObjectAndInvalidAlias_A1202(t *testing.T) {
	baseDir := t.TempDir()
	p := &ConfigRuntimeProvider{Config: &config.Config{}, BaseDir: baseDir}
	shebang := []byte("#!/bin/sh\necho ok\n")

	// 1) 非法别名：Provider Sink 拒绝且不空建 runtimes/
	invalidNames := []string{".hidden", "-bad", "bad name", strings.Repeat("a", 65)}
	for _, name := range invalidNames {
		err := p.UploadRuntime(name, shebang)
		if err == nil {
			t.Fatalf("UploadRuntime(%q) expected error, got nil", name)
		}
		var svcErr *errors.ServiceError
		if !stderrors.As(err, &svcErr) || svcErr.Code != errors.ErrInvalidRequest {
			t.Fatalf("UploadRuntime(%q) err = %v, want ServiceError INVALID_REQUEST", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(baseDir, "runtimes")); !os.IsNotExist(err) {
		t.Fatalf("runtimes/ directory should not be created after failed uploads, stat err=%v", err)
	}

	// 2) 读取真实可执行 ELF 验证 .so/.so.* 命名拦截与正常别名放行
	shBin, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh binary not found in PATH")
	}
	elfData, err := os.ReadFile(shBin)
	if err != nil || !bytes.HasPrefix(elfData, []byte("\x7fELF")) {
		t.Skip("sh binary is not an ELF executable")
	}
	for _, soName := range []string{"libc.so.6", "libfoo.so"} {
		err := p.UploadRuntime(soName, elfData)
		if err == nil {
			t.Fatalf("UploadRuntime(%q, ELF) expected error, got nil", soName)
		}
		var svcErr *errors.ServiceError
		if !stderrors.As(err, &svcErr) || svcErr.Code != errors.ErrInvalidRequest {
			t.Fatalf("UploadRuntime(%q, ELF) err = %v, want INVALID_REQUEST", soName, err)
		}
		if _, serr := os.Stat(filepath.Join(baseDir, "runtimes", soName)); !os.IsNotExist(serr) {
			t.Fatalf("rejected %q must not be written to disk", soName)
		}
	}
	// 同名 legit.so 的 shebang 脚本必须允许（守住 v033 契约）
	if err := p.UploadRuntime("legit.so", shebang); err != nil {
		t.Fatalf("UploadRuntime(legit.so, shebang) unexpected error: %v", err)
	}

	// 3) HTTP Handler 层校验
	srv := NewServer(&config.Config{Settings: config.Settings{AuthMode: "none"}})
	srv.runtimeProvider = &ConfigRuntimeProvider{Config: &config.Config{}, BaseDir: t.TempDir()}
	for _, q := range []struct {
		query string
		body  []byte
	}{
		{"name=.hidden", shebang},
		{"name=-bad", shebang},
		{"name=bad%20name", shebang},
		{"name=" + strings.Repeat("a", 65), shebang},
		{"name=libc.so.6", elfData},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/runtimes/upload?"+q.query, bytes.NewReader(q.body))
		rr := httptest.NewRecorder()
		srv.router.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/runtimes/upload?%s status = %d, want 400 (body=%s)", q.query, rr.Code, rr.Body.String())
		}
		if !strings.Contains(rr.Body.String(), "INVALID_REQUEST") {
			t.Fatalf("POST /api/runtimes/upload?%s body = %s, want INVALID_REQUEST", q.query, rr.Body.String())
		}
	}
}

// TestConfigRuntimeProvider_UploadRuntime_AtomicReplace 验证原子替换：非法版本不破坏旧版本。
func TestConfigRuntimeProvider_UploadRuntime_AtomicReplace(t *testing.T) {
	baseDir := t.TempDir()
	p := &ConfigRuntimeProvider{Config: &config.Config{}, BaseDir: baseDir}

	good := []byte("#!/bin/sh\necho good\n")
	if err := p.UploadRuntime("rt", good); err != nil {
		t.Fatalf("initial upload: %v", err)
	}
	rtPath := filepath.Join(baseDir, "runtimes", "rt")

	// 非法覆盖：应失败并保留旧内容
	if err := p.UploadRuntime("rt", []byte("\x00asm\x01\x00\x00\x00")); err == nil {
		t.Error("expected error overriding with wasm")
	}
	got, _ := os.ReadFile(rtPath)
	if string(got) != string(good) {
		t.Errorf("old runtime content changed after failed override: %q", got)
	}

	// 合法覆盖：内容完整更新
	newContent := []byte("#!/bin/sh\necho new\n")
	if err := p.UploadRuntime("rt", newContent); err != nil {
		t.Fatalf("good override: %v", err)
	}
	got, _ = os.ReadFile(rtPath)
	if string(got) != string(newContent) {
		t.Errorf("runtime content not updated: %q", got)
	}
	info, _ := os.Stat(rtPath)
	if info.Mode().Perm() != 0755 {
		t.Errorf("runtime perm = %v, want 0755", info.Mode().Perm())
	}
}

// --- CoreExtensionProvider 测试 ---

// helper：构建一个带 Enabled=true 的 ExtensionMeta
func testBuildMeta(name string, withActions bool) *config.ExtensionMeta {
	enabled := true
	meta := &config.ExtensionMeta{
		Name:           name,
		Version:        "1.0.0",
		Enabled:        &enabled,
		Runtime:        "bash",
		Entry:          "main.sh",
		TimeoutSeconds: 600,
		Concurrency:    "replace",
	}
	if withActions {
		meta.Actions = []config.Action{{ID: "run", Label: "Run"}}
	}
	return meta
}

// TestCoreExtensionProvider_SetDiscovery_Nil 验证 nil 参数和 nil receiver 安全。
func TestCoreExtensionProvider_SetDiscovery_Nil(t *testing.T) {
	p := &CoreExtensionProvider{Discovery: &watch.DiscoveryResult{}}
	p.SetDiscovery(nil)
	if p.Discovery == nil {
		t.Errorf("SetDiscovery(nil) should be no-op")
	}
	var nilP *CoreExtensionProvider
	nilP.SetDiscovery(&watch.DiscoveryResult{}) // 不应 panic
}

// TestCoreExtensionProvider_ListExtensions_DiscoveryNil 验证 Discovery 为 nil 时返回空切片（JSON 序列化为 []）。
func TestCoreExtensionProvider_ListExtensions_DiscoveryNil(t *testing.T) {
	p := &CoreExtensionProvider{}
	exts := p.ListExtensions()
	if exts == nil || len(exts) != 0 {
		t.Errorf("ListExtensions with nil Discovery = %v, want empty non-nil slice", exts)
	}
}

// TestCoreExtensionProvider_ListExtensions_WithExts 验证混合全局+服务级扩展列表。
func TestCoreExtensionProvider_ListExtensions_WithExts(t *testing.T) {
	discovery := &watch.DiscoveryResult{
		GlobalExts: map[string]*watch.ExtensionEntry{
			"gext": {
				Name:       "gext",
				ConfigPath: "/extensions/gext/meta.yaml",
				Meta:       testBuildMeta("gext", true),
			},
		},
		Services: map[string]*watch.ServiceEntry{
			"web": {
				Name: "web",
				Extensions: map[string]*watch.ExtensionEntry{
					"webext": {
						Name:        "webext",
						ConfigPath:  "/svc/web/extensions/webext/meta.yaml",
						ServiceName: "web",
						Meta:        testBuildMeta("webext", true),
					},
				},
			},
		},
	}
	p := &CoreExtensionProvider{Discovery: discovery}
	exts := p.ListExtensions()
	if len(exts) != 2 {
		t.Fatalf("expected 2 extensions, got %d: %v", len(exts), exts)
	}

	// 验证字段映射（找 gext）
	var foundGlobal, foundService bool
	for _, e := range exts {
		if e.Name == "gext" {
			foundGlobal = true
			if e.Service != "" {
				t.Errorf("gext Service = %q, want '' (global)", e.Service)
			}
			if e.Version != "1.0.0" {
				t.Errorf("gext Version = %q, want '1.0.0'", e.Version)
			}
			if !e.Enabled {
				t.Errorf("gext Enabled = false, want true")
			}
			if e.DisplayState != "active" {
				t.Errorf("gext DisplayState = %q, want 'active'", e.DisplayState)
			}
			if e.TriggerType != "on_demand" {
				t.Errorf("gext TriggerType = %q, want 'on_demand'", e.TriggerType)
			}
		}
		if e.Name == "webext" {
			foundService = true
			if e.Service != "web" {
				t.Errorf("webext Service = %q, want 'web'", e.Service)
			}
		}
	}
	if !foundGlobal {
		t.Errorf("global 'gext' not found")
	}
	if !foundService {
		t.Errorf("service-level 'webext' not found")
	}
}

// TestCoreExtensionProvider_extEntryToInfo_NilMeta 验证 nil Meta 时返回最小化 info。
func TestCoreExtensionProvider_extEntryToInfo_NilMeta(t *testing.T) {
	p := &CoreExtensionProvider{}
	info := p.extEntryToInfo("ext1", &watch.ExtensionEntry{Name: "ext1"}, "svc1")
	if info.Name != "ext1" {
		t.Errorf("Name = %q, want 'ext1'", info.Name)
	}
	if info.Service != "svc1" {
		t.Errorf("Service = %q, want 'svc1'", info.Service)
	}
	if info.Enabled {
		t.Errorf("Enabled = true, want false (default for nil Meta)")
	}
}

// TestCoreExtensionProvider_extEntryToInfo_NilEntry 验证 nil extEntry 时返回最小化 info。
func TestCoreExtensionProvider_extEntryToInfo_NilEntry(t *testing.T) {
	p := &CoreExtensionProvider{}
	info := p.extEntryToInfo("ext1", nil, "svc1")
	if info.Name != "ext1" {
		t.Errorf("Name = %q, want 'ext1'", info.Name)
	}
	if info.Enabled {
		t.Errorf("Enabled = true, want false (default for nil entry)")
	}
}

// TestCoreExtensionProvider_extEntryToInfo_PreservedMetaWithParseError_Y21AUD01 验证 Y21-AUD-01：
// 1) 热重载 PreserveOldConfigOnError 保留旧 Meta（Meta != nil）同时填充 ParseError 时，
//    extEntryToInfo 必须将脱敏后的 ParseError 暴露到 ConfigErrors，并保留原 Meta 与 DisplayState；
// 2) Meta == nil && ParseError != "" 分支同样脱敏 BaseDir 前缀。
func TestCoreExtensionProvider_extEntryToInfo_PreservedMetaWithParseError_Y21AUD01(t *testing.T) {
	baseDir := t.TempDir()
	p := &CoreExtensionProvider{BaseDir: baseDir}

	rawErr := fmt.Sprintf("parse extension config %s/extensions/ext1/meta.yaml: invalid yaml", baseDir)
	entry := &watch.ExtensionEntry{
		Name:       "ext1",
		ConfigPath: filepath.Join(baseDir, "extensions", "ext1", "meta.yaml"),
		Meta:       testBuildMeta("ext1", true),
		ParseError: rawErr,
	}
	info := p.extEntryToInfo("ext1", entry, "")
	if info.Meta == nil || !info.Enabled {
		t.Fatalf("expected preserved Meta and Enabled=true, got Meta=%v Enabled=%v", info.Meta, info.Enabled)
	}
	if len(info.ConfigErrors) == 0 {
		t.Fatalf("expected preserved extension with ParseError to expose ConfigErrors, got empty")
	}
	joined := strings.Join(info.ConfigErrors, "\n")
	if !strings.Contains(joined, "extensions/ext1/meta.yaml: invalid yaml") {
		t.Fatalf("ConfigErrors = %v, want sanitized parse error", info.ConfigErrors)
	}
	if strings.Contains(joined, baseDir) {
		t.Fatalf("ConfigErrors leaked host BaseDir %q: %v", baseDir, info.ConfigErrors)
	}

	// Meta == nil 分支同样须脱敏 BaseDir
	nilMetaEntry := &watch.ExtensionEntry{
		Name:       "ext2",
		ConfigPath: filepath.Join(baseDir, "extensions", "ext2", "meta.yaml"),
		Meta:       nil,
		ParseError: fmt.Sprintf("parse extension config %s/extensions/ext2/meta.yaml: bad", baseDir),
	}
	infoNil := p.extEntryToInfo("ext2", nilMetaEntry, "")
	if len(infoNil.ConfigErrors) != 1 || strings.Contains(infoNil.ConfigErrors[0], baseDir) {
		t.Fatalf("nil-Meta ConfigErrors = %v, want 1 sanitized error without BaseDir", infoNil.ConfigErrors)
	}
}

// TestCoreExtensionProvider_extEntryToInfo_WithTaskMgr 验证 TaskMgr 聚合运行统计。
func TestCoreExtensionProvider_extEntryToInfo_WithTaskMgr(t *testing.T) {
	now := time.Now()
	tm := extension.NewTaskManager(7)
	// 记录 success / failed / running 各一次
	tm.RecordRun(&extension.RunResult{
		RunID: "r1", ExtensionName: "ext1", State: extension.TaskSuccess,
		StartedAt: now.Add(-2 * time.Hour),
	})
	tm.RecordRun(&extension.RunResult{
		RunID: "r2", ExtensionName: "ext1", State: extension.TaskFailed,
		StartedAt: now.Add(-1 * time.Hour),
	})
	tm.RecordRun(&extension.RunResult{
		RunID: "r3", ExtensionName: "ext1", State: extension.TaskRunning,
		StartedAt: now.Add(-1 * time.Minute),
	})

	p := &CoreExtensionProvider{TaskMgr: tm}
	entry := &watch.ExtensionEntry{
		Name:       "ext1",
		ConfigPath: "/ext1/meta.yaml",
		Meta:       testBuildMeta("ext1", true),
	}
	info := p.extEntryToInfo("ext1", entry, "")
	if info.RunCount != 3 {
		t.Errorf("RunCount = %d, want 3", info.RunCount)
	}
	if info.SuccessCount != 1 {
		t.Errorf("SuccessCount = %d, want 1", info.SuccessCount)
	}
	if info.FailCount != 1 {
		t.Errorf("FailCount = %d, want 1", info.FailCount)
	}
	// 最新（按 StartedAt）= r3 (running)
	if info.LastStatus != "running" {
		t.Errorf("LastStatus = %q, want 'running'", info.LastStatus)
	}
	if info.LastRunAt == "" {
		t.Errorf("LastRunAt = empty, want RFC3339 timestamp")
	}
}

// TestCoreExtensionProvider_GetExtension_NotFound 验证找不到扩展返回 false。
func TestCoreExtensionProvider_GetExtension_NotFound(t *testing.T) {
	p := &CoreExtensionProvider{
		Discovery: &watch.DiscoveryResult{
			GlobalExts: map[string]*watch.ExtensionEntry{},
			Services:   map[string]*watch.ServiceEntry{},
		},
	}
	if _, ok := p.GetExtension("nonexistent"); ok {
		t.Errorf("GetExtension(nonexistent) = true, want false")
	}
}

// TestCoreExtensionProvider_GetExtension_GlobalAndService 验证全局和服务级扩展查找。
func TestCoreExtensionProvider_GetExtension_GlobalAndService(t *testing.T) {
	discovery := &watch.DiscoveryResult{
		GlobalExts: map[string]*watch.ExtensionEntry{
			"gext": {
				Name:       "gext",
				ConfigPath: "/gext/meta.yaml",
				Meta:       testBuildMeta("gext", true),
			},
		},
		Services: map[string]*watch.ServiceEntry{
			"web": {
				Name: "web",
				Extensions: map[string]*watch.ExtensionEntry{
					"webext": {
						Name:        "webext",
						ConfigPath:  "/webext/meta.yaml",
						ServiceName: "web",
						Meta:        testBuildMeta("webext", true),
					},
				},
			},
		},
	}
	p := &CoreExtensionProvider{Discovery: discovery}

	// 全局扩展
	info, ok := p.GetExtension("gext")
	if !ok {
		t.Fatalf("GetExtension(gext) not found")
	}
	if info.Service != "" {
		t.Errorf("gext Service = %q, want '' (global)", info.Service)
	}

	// 服务级扩展
	info, ok = p.GetExtension("webext")
	if !ok {
		t.Fatalf("GetExtension(webext) not found")
	}
	if info.Service != "web" {
		t.Errorf("webext Service = %q, want 'web'", info.Service)
	}
}

// testBuildMultiSameNameDiscovery 构造"多服务同名扩展"的 Discovery：
// transmission 与 qbittorrent 两个服务下都存在名为 shared-ext 的服务级扩展，
// ConfigPath 指向各自独立目录，用于验证按服务作用域精确查找。
//
// 返回 (discovery, transmissionMetaPath, qbittorrentMetaPath)。
func testBuildMultiSameNameDiscovery(t *testing.T) (*watch.DiscoveryResult, string, string) {
	t.Helper()
	transDir := t.TempDir()
	transMetaPath := filepath.Join(transDir, "services", "transmission", "extensions", "shared-ext", "meta.yaml")
	qbDir := t.TempDir()
	qbMetaPath := filepath.Join(qbDir, "services", "qbittorrent", "extensions", "shared-ext", "meta.yaml")
	for _, p := range []string{transMetaPath, qbMetaPath} {
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
		}
	}
	discovery := &watch.DiscoveryResult{
		GlobalExts: map[string]*watch.ExtensionEntry{},
		Services: map[string]*watch.ServiceEntry{
			"transmission": {
				Name: "transmission",
				Extensions: map[string]*watch.ExtensionEntry{
					"shared-ext": {
						Name:        "shared-ext",
						ConfigPath:  transMetaPath,
						ServiceName: "transmission",
						Meta:        testBuildMeta("shared-ext", true),
					},
				},
			},
			"qbittorrent": {
				Name: "qbittorrent",
				Extensions: map[string]*watch.ExtensionEntry{
					"shared-ext": {
						Name:        "shared-ext",
						ConfigPath:  qbMetaPath,
						ServiceName: "qbittorrent",
						Meta:        testBuildMeta("shared-ext", true),
					},
				},
			},
		},
	}
	return discovery, transMetaPath, qbMetaPath
}

// TestCoreExtensionProvider_GetExtensionForService_MultipleSameName 验证多服务同名扩展时
// 按服务作用域精确查找返回正确服务的扩展，杜绝 GetExtension 的随机匹配。
func TestCoreExtensionProvider_GetExtensionForService_MultipleSameName(t *testing.T) {
	discovery, transMetaPath, qbMetaPath := testBuildMultiSameNameDiscovery(t)
	p := &CoreExtensionProvider{Discovery: discovery}

	// transmission 作用域 → 必须命中 transmission 的扩展
	info, ok := p.GetExtensionForService("transmission", "shared-ext")
	if !ok {
		t.Fatalf("GetExtensionForService(transmission, shared-ext) not found")
	}
	if info.Service != "transmission" {
		t.Errorf("Service = %q, want 'transmission'", info.Service)
	}
	if info.ConfigPath != transMetaPath {
		t.Errorf("ConfigPath = %q, want %q", info.ConfigPath, transMetaPath)
	}

	// qbittorrent 作用域 → 必须命中 qbittorrent 的扩展
	info, ok = p.GetExtensionForService("qbittorrent", "shared-ext")
	if !ok {
		t.Fatalf("GetExtensionForService(qbittorrent, shared-ext) not found")
	}
	if info.Service != "qbittorrent" {
		t.Errorf("Service = %q, want 'qbittorrent'", info.Service)
	}
	if info.ConfigPath != qbMetaPath {
		t.Errorf("ConfigPath = %q, want %q", info.ConfigPath, qbMetaPath)
	}
}

// TestCoreExtensionProvider_GetExtensionForService_Deterministic 验证多次调用结果稳定。
// 原缺陷：GetExtension 遍历 Go map（随机序），多次调用可能返回不同服务的同名扩展。
// 修复后 GetExtensionForService 直接 map 索引，结果确定。
func TestCoreExtensionProvider_GetExtensionForService_Deterministic(t *testing.T) {
	discovery, transMetaPath, _ := testBuildMultiSameNameDiscovery(t)
	p := &CoreExtensionProvider{Discovery: discovery}

	// 连续 50 次查找 transmission 作用域，每次都必须命中 transmission
	// （若回退到随机 map 遍历，大概率会出现命中 qbittorrent 的情况）
	for i := 0; i < 50; i++ {
		info, ok := p.GetExtensionForService("transmission", "shared-ext")
		if !ok {
			t.Fatalf("iter %d: not found", i)
		}
		if info.ConfigPath != transMetaPath {
			t.Fatalf("iter %d: ConfigPath = %q, want %q (随机匹配到错误服务)", i, info.ConfigPath, transMetaPath)
		}
	}
}

// TestCoreExtensionProvider_GetExtensionForService_NotFound 验证查找不存在场景。
func TestCoreExtensionProvider_GetExtensionForService_NotFound(t *testing.T) {
	discovery, _, _ := testBuildMultiSameNameDiscovery(t)
	p := &CoreExtensionProvider{Discovery: discovery}

	// 服务不存在
	if _, ok := p.GetExtensionForService("ghost-svc", "shared-ext"); ok {
		t.Errorf("GetExtensionForService(ghost-svc, shared-ext) = true, want false")
	}
	// 服务存在但扩展不存在
	if _, ok := p.GetExtensionForService("transmission", "ghost-ext"); ok {
		t.Errorf("GetExtensionForService(transmission, ghost-ext) = true, want false")
	}
	// Discovery 为 nil
	nilP := &CoreExtensionProvider{}
	if _, ok := nilP.GetExtensionForService("transmission", "shared-ext"); ok {
		t.Errorf("GetExtensionForService with nil Discovery = true, want false")
	}
}

// TestCoreExtensionProvider_GetExtensionForService_GlobalFallback 验证 service 为空时
// 退化为 GetExtension 语义（用于导入预览"任意作用域存在即可"的检查）。
func TestCoreExtensionProvider_GetExtensionForService_GlobalFallback(t *testing.T) {
	discovery, transMetaPath, _ := testBuildMultiSameNameDiscovery(t)
	p := &CoreExtensionProvider{Discovery: discovery}

	// service="" 退化为 GetExtension：应能在多服务同名中找到（任一即可，符合"存在性"语义）
	info, ok := p.GetExtensionForService("", "shared-ext")
	if !ok {
		t.Fatalf("GetExtensionForService('', shared-ext) not found (应退化到 GetExtension)")
	}
	// 命中 transmission 或 qbittorrent 任一即可（退化语义不保证确定性）
	if info.ConfigPath != transMetaPath && !strings.Contains(info.ConfigPath, "qbittorrent") {
		t.Errorf("ConfigPath = %q, 不在预期服务作用域内", info.ConfigPath)
	}
}

// TestCoreExtensionProvider_UpdateExtension_ServiceScoped 验证 UpdateExtension 在多服务
// 同名扩展时只写目标服务的 meta.yaml，不污染其他服务的同名扩展（数据损坏回归）。
func TestCoreExtensionProvider_UpdateExtension_ServiceScoped(t *testing.T) {
	discovery, transMetaPath, qbMetaPath := testBuildMultiSameNameDiscovery(t)
	// 写入初始 meta.yaml，便于后续断言"未被修改"
	origContent := []byte("name: shared-ext\nversion: \"1.0.0\"\nentry: run.sh\n")
	if err := os.WriteFile(transMetaPath, origContent, 0644); err != nil {
		t.Fatalf("write trans meta: %v", err)
	}
	if err := os.WriteFile(qbMetaPath, origContent, 0644); err != nil {
		t.Fatalf("write qb meta: %v", err)
	}
	p := &CoreExtensionProvider{Discovery: discovery}

	// 更新 transmission 的扩展，版本升到 2.0.0
	newMeta := testBuildMeta("shared-ext", true)
	newMeta.Version = "2.0.0"
	if err := p.UpdateExtension("shared-ext", newMeta, "transmission"); err != nil {
		t.Fatalf("UpdateExtension: %v", err)
	}

	// transmission 的 meta.yaml 应被更新为 2.0.0
	transData, err := os.ReadFile(transMetaPath)
	if err != nil {
		t.Fatalf("read trans meta: %v", err)
	}
	if !strings.Contains(string(transData), "2.0.0") {
		t.Errorf("transmission meta.yaml 未被更新为 2.0.0, 内容:\n%s", transData)
	}

	// qbittorrent 的 meta.yaml 必须保持原样（未被误写）
	qbData, err := os.ReadFile(qbMetaPath)
	if err != nil {
		t.Fatalf("read qb meta: %v", err)
	}
	if string(qbData) != string(origContent) {
		t.Errorf("qbittorrent meta.yaml 被误修改（数据损坏）:\n原: %s\n现: %s", origContent, qbData)
	}
}

// TestCoreExtensionProvider_DeleteExtension_ServiceScoped 验证 DeleteExtension 在多服务
// 同名扩展时只删除（备份）目标服务的扩展目录，不删除其他服务的同名扩展（数据丢失回归）。
func TestCoreExtensionProvider_DeleteExtension_ServiceScoped(t *testing.T) {
	discovery, transMetaPath, qbMetaPath := testBuildMultiSameNameDiscovery(t)
	// 写入初始 meta.yaml 文件（helper 只创建目录，文件需测试自行写入）
	origContent := []byte("name: shared-ext\nversion: \"1.0.0\"\nentry: run.sh\n")
	if err := os.WriteFile(transMetaPath, origContent, 0644); err != nil {
		t.Fatalf("write trans meta: %v", err)
	}
	if err := os.WriteFile(qbMetaPath, origContent, 0644); err != nil {
		t.Fatalf("write qb meta: %v", err)
	}
	p := &CoreExtensionProvider{Discovery: discovery}
	transDir := filepath.Dir(transMetaPath) // transmission/extensions/shared-ext
	qbDir := filepath.Dir(qbMetaPath)       // qbittorrent/extensions/shared-ext

	// 删除 qbittorrent 的 shared-ext
	if err := p.DeleteExtension("shared-ext", "qbittorrent"); err != nil {
		t.Fatalf("DeleteExtension: %v", err)
	}

	// qbittorrent 的扩展目录应被备份（重命名为 .bak.<timestamp>）
	qbParent := filepath.Dir(qbDir)
	entries, err := os.ReadDir(qbParent)
	if err != nil {
		t.Fatalf("read qb parent: %v", err)
	}
	bakCount := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "shared-ext.bak.") {
			bakCount++
		}
	}
	if bakCount == 0 {
		t.Errorf("qbittorrent shared-ext 未被备份删除（应为 .bak.* 目录）")
	}

	// transmission 的扩展目录必须原样存在（未被误删）
	if _, err := os.Stat(transDir); err != nil {
		t.Errorf("transmission shared-ext 目录被误删除（数据丢失）: %v", err)
	}
	if _, err := os.Stat(transMetaPath); err != nil {
		t.Errorf("transmission meta.yaml 被误删除（数据丢失）: %v", err)
	}
}

// TestCoreExtensionProvider_SaveExtensionEnv_ServiceScoped 验证 SaveExtensionEnv 在多服务
// 同名扩展时只写目标服务的 env.yaml，不污染其他服务（数据损坏回归）。
func TestCoreExtensionProvider_SaveExtensionEnv_ServiceScoped(t *testing.T) {
	discovery, transMetaPath, qbMetaPath := testBuildMultiSameNameDiscovery(t)
	// 显式设置 EnvPath 为各自目录下的 env.yaml
	transEnvPath := filepath.Join(filepath.Dir(transMetaPath), "env.yaml")
	qbEnvPath := filepath.Join(filepath.Dir(qbMetaPath), "env.yaml")
	discovery.Services["transmission"].Extensions["shared-ext"].EnvPath = transEnvPath
	discovery.Services["qbittorrent"].Extensions["shared-ext"].EnvPath = qbEnvPath
	p := &CoreExtensionProvider{Discovery: discovery}

	// 保存 transmission 的 env
	envData := &config.EnvFile{Env: map[string]config.EnvVar{"TOKEN": {Value: "trans-secret"}}}
	if err := p.SaveExtensionEnv("shared-ext", envData, "transmission"); err != nil {
		t.Fatalf("SaveExtensionEnv: %v", err)
	}

	// transmission 的 env.yaml 应被写入
	transData, err := os.ReadFile(transEnvPath)
	if err != nil {
		t.Fatalf("read trans env: %v", err)
	}
	if !strings.Contains(string(transData), "trans-secret") {
		t.Errorf("transmission env.yaml 未写入 TOKEN, 内容:\n%s", transData)
	}

	// qbittorrent 的 env.yaml 必须不存在（未被误写）
	if _, err := os.Stat(qbEnvPath); !os.IsNotExist(err) {
		t.Errorf("qbittorrent env.yaml 被误写入（数据污染）: exists=%v", err == nil)
	}
}

// TestCoreExtensionProvider_CreateExtension 验证创建扩展写入 meta.yaml。
func TestCoreExtensionProvider_CreateExtension(t *testing.T) {
	baseDir := t.TempDir()
	p := &CoreExtensionProvider{BaseDir: baseDir}

	t.Run("Global", func(t *testing.T) {
		meta := testBuildMeta("gext1", true)
		if err := p.CreateExtension(meta, ""); err != nil {
			t.Fatalf("CreateExtension: %v", err)
		}
		// 验证文件存在
		metaPath := filepath.Join(baseDir, "extensions", "gext1", "meta.yaml")
		if _, err := os.Stat(metaPath); err != nil {
			t.Errorf("global meta.yaml not written: %v", err)
		}
	})

	t.Run("Service", func(t *testing.T) {
		meta := testBuildMeta("webext", true)
		if err := p.CreateExtension(meta, "web"); err != nil {
			t.Fatalf("CreateExtension: %v", err)
		}
		// 验证文件存在
		metaPath := filepath.Join(baseDir, "services", "web", "extensions", "webext", "meta.yaml")
		if _, err := os.Stat(metaPath); err != nil {
			t.Errorf("service meta.yaml not written: %v", err)
		}
	})
}

// TestCoreExtensionProvider_UpdateExtension_NotFound 验证更新不存在的扩展返回 ErrExtensionNotFound（404 语义优先于 422）。
func TestCoreExtensionProvider_UpdateExtension_NotFound(t *testing.T) {
	p := &CoreExtensionProvider{
		Discovery: &watch.DiscoveryResult{
			GlobalExts: map[string]*watch.ExtensionEntry{},
			Services:   map[string]*watch.ServiceEntry{},
		},
	}
	err := p.UpdateExtension("nonexistent", &config.ExtensionMeta{}, "")
	if err == nil {
		t.Fatalf("UpdateExtension on missing: expected error, got nil")
	}
	var se *errors.ServiceError
	if !stderrors.As(err, &se) || se.Code != errors.ErrExtensionNotFound {
		t.Errorf("UpdateExtension on missing: want ServiceError(%s), got %T %v", errors.ErrExtensionNotFound, err, err)
	}
}

// TestCoreExtensionProvider_UpdateExtension_SinkValidation 验证 D-07-01 Sink 防线不可绕过：
// nil / 空 ConfigPath / name 不匹配 / 非法 meta / 作用域违规均返回 *ServiceError(ErrServiceConfigInvalid) 且不写盘。
func TestCoreExtensionProvider_UpdateExtension_SinkValidation(t *testing.T) {
	discovery, transMetaPath, _ := testBuildMultiSameNameDiscovery(t)
	globalDir := filepath.Join(t.TempDir(), "extensions", "gext")
	if err := os.MkdirAll(globalDir, 0755); err != nil {
		t.Fatal(err)
	}
	globalMetaPath := filepath.Join(globalDir, "meta.yaml")
	origGlobal := []byte("name: gext\nversion: \"1.0.0\"\nentry: run.sh\ntimeout_seconds: 600\nconcurrency: replace\n")
	if err := os.WriteFile(globalMetaPath, origGlobal, 0644); err != nil {
		t.Fatal(err)
	}
	origTrans := []byte("name: shared-ext\nversion: \"1.0.0\"\nentry: run.sh\ntimeout_seconds: 600\nconcurrency: replace\n")
	if err := os.WriteFile(transMetaPath, origTrans, 0644); err != nil {
		t.Fatal(err)
	}
	discovery.GlobalExts["gext"] = &watch.ExtensionEntry{
		Name:       "gext",
		ConfigPath: globalMetaPath,
		Meta:       testBuildMeta("gext", true),
	}
	discovery.GlobalExts["empty-path"] = &watch.ExtensionEntry{
		Name:       "empty-path",
		ConfigPath: "",
	}
	p := &CoreExtensionProvider{Discovery: discovery}

	assertConfigInvalid := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("expected error, got nil")
		}
		var se *errors.ServiceError
		if !stderrors.As(err, &se) || se.Code != errors.ErrServiceConfigInvalid {
			t.Fatalf("want *ServiceError(%s), got %T %v", errors.ErrServiceConfigInvalid, err, err)
		}
	}

	t.Run("NilMeta", func(t *testing.T) {
		assertConfigInvalid(t, p.UpdateExtension("gext", nil, ""))
	})

	t.Run("EmptyConfigPath", func(t *testing.T) {
		assertConfigInvalid(t, p.UpdateExtension("empty-path", testBuildMeta("empty-path", true), ""))
	})

	t.Run("NameMismatch", func(t *testing.T) {
		assertConfigInvalid(t, p.UpdateExtension("gext", testBuildMeta("other", true), ""))
	})

	t.Run("InvalidMeta", func(t *testing.T) {
		assertConfigInvalid(t, p.UpdateExtension("gext", &config.ExtensionMeta{Name: "gext"}, ""))
	})

	t.Run("GlobalScopeViolation", func(t *testing.T) {
		meta := testBuildMeta("gext", true)
		tr := true
		meta.InheritServiceEnv = &tr
		assertConfigInvalid(t, p.UpdateExtension("gext", meta, ""))
	})

	t.Run("ServiceScopeViolationEvenWithEmptyServiceArg", func(t *testing.T) {
		// 直调方传 service="" 时命中服务级扩展，仍须按 info.Service != "" 校验作用域
		meta := testBuildMeta("shared-ext", true)
		meta.Runtime = ""
		meta.System = "alpine"
		assertConfigInvalid(t, p.UpdateExtension("shared-ext", meta, ""))
	})

	// 所有被拒调用均不得修改磁盘原文件
	if got, err := os.ReadFile(globalMetaPath); err != nil || string(got) != string(origGlobal) {
		t.Errorf("global meta.yaml modified on rejected updates: got=%q err=%v", got, err)
	}
	if got, err := os.ReadFile(transMetaPath); err != nil || string(got) != string(origTrans) {
		t.Errorf("service meta.yaml modified on rejected updates: got=%q err=%v", got, err)
	}
}

// TestCoreExtensionProvider_DeleteExtension_NotFound 验证删除不存在的扩展返回错误。
func TestCoreExtensionProvider_DeleteExtension_NotFound(t *testing.T) {
	p := &CoreExtensionProvider{
		Discovery: &watch.DiscoveryResult{
			GlobalExts: map[string]*watch.ExtensionEntry{},
			Services:   map[string]*watch.ServiceEntry{},
		},
	}
	if err := p.DeleteExtension("nonexistent", ""); err == nil {
		t.Errorf("DeleteExtension on missing: expected error, got nil")
	}
}

// TestCoreExtensionProvider_SaveExtensionEnv_NotFound 验证保存不存在的扩展 env 返回错误。
func TestCoreExtensionProvider_SaveExtensionEnv_NotFound(t *testing.T) {
	p := &CoreExtensionProvider{
		Discovery: &watch.DiscoveryResult{
			GlobalExts: map[string]*watch.ExtensionEntry{},
			Services:   map[string]*watch.ServiceEntry{},
		},
	}
	if err := p.SaveExtensionEnv("nonexistent", &config.EnvFile{}, ""); err == nil {
		t.Errorf("SaveExtensionEnv on missing: expected error, got nil")
	}
}

// TestCoreExtensionProvider_RunExtension_NoExecutor 验证未配置 Executor 时返回错误。
func TestCoreExtensionProvider_RunExtension_NoExecutor(t *testing.T) {
	p := &CoreExtensionProvider{
		Discovery: &watch.DiscoveryResult{},
	}
	_, err := p.RunExtension(context.Background(), "ext1", "run", "", false, nil)
	if err == nil {
		t.Errorf("RunExtension with nil Executor: expected error, got nil")
	}
}

// TestCoreExtensionProvider_RunExtension_NotFound 验证扩展不存在时返回错误。
func TestCoreExtensionProvider_RunExtension_NotFound(t *testing.T) {
	p := &CoreExtensionProvider{
		Discovery: &watch.DiscoveryResult{
			GlobalExts: map[string]*watch.ExtensionEntry{},
			Services:   map[string]*watch.ServiceEntry{},
		},
		Executor: &extension.Executor{}, // 非 nil 占位
	}
	_, err := p.RunExtension(context.Background(), "nonexistent", "run", "", false, nil)
	if err == nil {
		t.Errorf("RunExtension on missing ext: expected error, got nil")
	}
}

// TestCoreExtensionProvider_RunExtension_DryRun 验证 dryRun=true 时不启动进程返回成功结果。
func TestCoreExtensionProvider_RunExtension_DryRun(t *testing.T) {
	discovery := &watch.DiscoveryResult{
		GlobalExts: map[string]*watch.ExtensionEntry{
			"ext1": {
				Name:       "ext1",
				ConfigPath: "/ext1/meta.yaml",
				Meta:       testBuildMeta("ext1", true),
			},
		},
	}
	taskMgr := extension.NewTaskManager(7)
	p := &CoreExtensionProvider{
		Discovery: discovery,
		Executor:  extension.NewExecutor(t.TempDir(), t.TempDir()),
		TaskMgr:   taskMgr,
	}
	result, err := p.RunExtension(context.Background(), "ext1", "run", "", true, nil)
	if err != nil {
		t.Fatalf("RunExtension dryRun: %v", err)
	}
	if result == nil {
		t.Fatalf("RunExtension dryRun result = nil")
	}
	// A-03-5: dry_run=true 按规格真实异步执行一次，返回 running 状态且不记入正式运行历史
	if result.State != extension.TaskRunning {
		t.Errorf("dryRun State = %q, want 'running'", result.State)
	}
	if result.ExtensionName != "ext1" {
		t.Errorf("dryRun ExtensionName = %q, want 'ext1'", result.ExtensionName)
	}
	if result.RunID == "" {
		t.Errorf("dryRun RunID = empty, want non-empty UUID")
	}
	if got := taskMgr.GetRun(result.RunID); got != nil {
		t.Errorf("dryRun run should not be recorded in official TaskMgr history, got %+v", got)
	}
}

// TestCoreExtensionProvider_RunExtension_DryRun_TempEnv_RN2 验证 R-N2：
// dry_run=true 绕过 ConcurrencyManager 时，仍保留 4 层 env 合并与临时 TempEnv 覆盖。
func TestCoreExtensionProvider_RunExtension_DryRun_TempEnv_RN2(t *testing.T) {
	baseDir := t.TempDir()
	extDir := filepath.Join(baseDir, "extensions", "trial-ext")
	if err := os.MkdirAll(extDir, 0755); err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(t.TempDir(), "out.txt")
	script := filepath.Join(extDir, "run.sh")
	body := "#!/bin/sh\nprintf '%s' \"$SUPD_TRIAL_MARK\" > \"" + outFile + "\"\n"
	if err := os.WriteFile(script, []byte(body), 0755); err != nil {
		t.Fatal(err)
	}
	meta := testBuildMeta("trial-ext", true)
	meta.Entry = "run.sh"
	meta.Runtime = ""
	discovery := &watch.DiscoveryResult{
		GlobalExts: map[string]*watch.ExtensionEntry{
			"trial-ext": {
				Name:       "trial-ext",
				ConfigPath: filepath.Join(extDir, "meta.yaml"),
				Meta:       meta,
			},
		},
	}
	logDir := t.TempDir()
	exec := extension.NewExecutor(logDir, baseDir)
	disp := extension.NewDispatcher(exec, baseDir, logDir, 60)
	p := &CoreExtensionProvider{
		Discovery:  discovery,
		Executor:   exec,
		Dispatcher: disp,
		TaskMgr:    extension.NewTaskManager(7),
	}
	_, err := p.RunExtension(context.Background(), "trial-ext", "run", "", true, map[string]string{
		"SUPD_TRIAL_MARK": "MARKER-123",
	})
	if err != nil {
		t.Fatalf("RunExtension dryRun failed: %v", err)
	}
	p.WaitRuns()
	got, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read dry_run output file: %v", err)
	}
	if string(got) != "MARKER-123" {
		t.Fatalf("dry_run SUPD_TRIAL_MARK = %q, want %q", string(got), "MARKER-123")
	}
}

// TestCoreExtensionProvider_GetExtensionStatus_NotFound 验证扩展不存在返回错误。
func TestCoreExtensionProvider_GetExtensionStatus_NotFound(t *testing.T) {
	p := &CoreExtensionProvider{
		Discovery: &watch.DiscoveryResult{
			GlobalExts: map[string]*watch.ExtensionEntry{},
			Services:   map[string]*watch.ServiceEntry{},
		},
	}
	_, err := p.GetExtensionStatus("nonexistent", "")
	if err == nil {
		t.Errorf("GetExtensionStatus on missing: expected error, got nil")
	}
}

// TestCoreExtensionProvider_GetExtensionStatus_OK 验证返回扩展状态映射。
func TestCoreExtensionProvider_GetExtensionStatus_OK(t *testing.T) {
	discovery := &watch.DiscoveryResult{
		GlobalExts: map[string]*watch.ExtensionEntry{
			"ext1": {
				Name:       "ext1",
				ConfigPath: "/ext1/meta.yaml",
				Meta:       testBuildMeta("ext1", true),
			},
		},
	}
	p := &CoreExtensionProvider{Discovery: discovery}
	status, err := p.GetExtensionStatus("ext1", "")
	if err != nil {
		t.Fatalf("GetExtensionStatus: %v", err)
	}
	if status["name"] != "ext1" {
		t.Errorf("status[name] = %v, want 'ext1'", status["name"])
	}
	if status["enabled"] != true {
		t.Errorf("status[enabled] = %v, want true", status["enabled"])
	}
	if status["display_state"] != "active" {
		t.Errorf("status[display_state] = %v, want 'active'", status["display_state"])
	}
}

// --- CoreTaskProvider 测试 ---

// TestCoreTaskProvider_NilTaskMgr 验证 TaskMgr 为 nil 时各方法安全处理。
func TestCoreTaskProvider_NilTaskMgr(t *testing.T) {
	p := &CoreTaskProvider{}

	if got := p.ListRuns(extension.RunFilter{}); got == nil || len(got) != 0 {
		t.Errorf("ListRuns with nil TaskMgr = %v, want empty non-nil slice", got)
	}
	if got := p.GetRun("any"); got != nil {
		t.Errorf("GetRun with nil TaskMgr = %v, want nil", got)
	}
	if err := p.CancelRun("any"); err == nil {
		t.Errorf("CancelRun with nil TaskMgr: expected error, got nil")
	}
}

// TestCoreTaskProvider_CancelRun_Errors 验证 CancelRun 各种错误路径。
func TestCoreTaskProvider_CancelRun_Errors(t *testing.T) {
	tm := extension.NewTaskManager(7)
	p := &CoreTaskProvider{TaskMgr: tm}

	// 1. run 不存在
	if err := p.CancelRun("nonexistent"); err == nil {
		t.Errorf("CancelRun(nonexistent): expected error, got nil")
	}

	// 2. 终态任务
	tm.RecordRun(&extension.RunResult{
		RunID: "r1", ExtensionName: "ext1", State: extension.TaskSuccess,
		StartedAt: time.Now(),
	})
	if err := p.CancelRun("r1"); err == nil {
		t.Errorf("CancelRun on terminal: expected error, got nil")
	}

	// 3. 运行中任务但 ConcurrencyManager 未注入 → "not found in concurrency manager"
	tm.RecordRun(&extension.RunResult{
		RunID: "r2", ExtensionName: "ext1", State: extension.TaskRunning,
		StartedAt: time.Now(),
	})
	err := p.CancelRun("r2")
	if err == nil {
		t.Errorf("CancelRun on running (no concMgr): expected error, got nil")
	}
}

// TestCoreTaskProvider_GetRunLogs_NotFound 验证 run 不存在返回错误。
func TestCoreTaskProvider_GetRunLogs_NotFound(t *testing.T) {
	p := &CoreTaskProvider{TaskMgr: extension.NewTaskManager(7), LogDir: t.TempDir()}
	lines, pos, err := p.GetRunLogs("nonexistent", 0)
	if err == nil {
		t.Errorf("GetRunLogs on missing run: expected error, got nil")
	}
	if lines != nil {
		t.Errorf("lines = %v, want nil", lines)
	}
	if pos != 0 {
		t.Errorf("pos = %d, want 0", pos)
	}
}

// TestCoreTaskProvider_GetRunLogs_NoLogFile 验证日志文件不存在时返回空切片。
func TestCoreTaskProvider_GetRunLogs_NoLogFile(t *testing.T) {
	tm := extension.NewTaskManager(7)
	tm.RecordRun(&extension.RunResult{
		RunID: "r1", ExtensionName: "ext1", State: extension.TaskSuccess,
		StartedAt: time.Now(),
	})
	p := &CoreTaskProvider{TaskMgr: tm, LogDir: t.TempDir()}
	lines, pos, err := p.GetRunLogs("r1", 0)
	if err != nil {
		t.Errorf("err = %v, want nil (missing file is OK)", err)
	}
	if len(lines) != 0 {
		t.Errorf("lines count = %d, want 0", len(lines))
	}
	if pos != 0 {
		t.Errorf("pos = %d, want 0", pos)
	}
}

// TestCoreTaskProvider_GetRunLogs_WithLogFile 验证读取真实日志文件并支持 sincePos。
func TestCoreTaskProvider_GetRunLogs_WithLogFile(t *testing.T) {
	logDir := t.TempDir()
	tm := extension.NewTaskManager(7)
	tm.RecordRun(&extension.RunResult{
		RunID: "r1", ExtensionName: "ext1", State: extension.TaskSuccess,
		StartedAt: time.Now(),
	})

	// 写入日志文件
	logPath := filepath.Join(logDir, "extensions", "ext1", "r1.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	content := "line1\nline2\nline3\n"
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("write log: %v", err)
	}

	p := &CoreTaskProvider{TaskMgr: tm, LogDir: logDir}
	// 全量读
	lines, pos, err := p.GetRunLogs("r1", 0)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(lines) != 3 {
		t.Fatalf("lines count = %d, want 3", len(lines))
	}
	if pos != int64(len(content)) {
		t.Errorf("pos = %d, want %d", pos, len(content))
	}
}

// TestCoreTaskProvider_DeleteRunLogs_NotFound 验证 run 不存在返回错误。
func TestCoreTaskProvider_DeleteRunLogs_NotFound(t *testing.T) {
	p := &CoreTaskProvider{TaskMgr: extension.NewTaskManager(7), LogDir: t.TempDir()}
	if err := p.DeleteRunLogs("nonexistent"); err == nil {
		t.Errorf("DeleteRunLogs on missing run: expected error, got nil")
	}
}

// TestCoreTaskProvider_DeleteRunLogs_OK 验证清空存在的日志文件。
func TestCoreTaskProvider_DeleteRunLogs_OK(t *testing.T) {
	logDir := t.TempDir()
	tm := extension.NewTaskManager(7)
	tm.RecordRun(&extension.RunResult{
		RunID: "r1", ExtensionName: "ext1", State: extension.TaskSuccess,
		StartedAt: time.Now(),
	})
	logPath := filepath.Join(logDir, "extensions", "ext1", "r1.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(logPath, []byte("content"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}

	p := &CoreTaskProvider{TaskMgr: tm, LogDir: logDir}
	if err := p.DeleteRunLogs("r1"); err != nil {
		t.Fatalf("DeleteRunLogs: %v", err)
	}
	// 文件应为空
	info, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("stat after delete: %v", err)
	}
	if info.Size() != 0 {
		t.Errorf("file size after delete = %d, want 0", info.Size())
	}
}

// TestCoreTaskProvider_ListRuns_WithTaskMgr 验证委托到 TaskMgr。
func TestCoreTaskProvider_ListRuns_WithTaskMgr(t *testing.T) {
	tm := extension.NewTaskManager(7)
	tm.RecordRun(&extension.RunResult{
		RunID: "r1", ExtensionName: "ext1", State: extension.TaskSuccess,
		StartedAt: time.Now(),
	})
	p := &CoreTaskProvider{TaskMgr: tm}
	runs := p.ListRuns(extension.RunFilter{ExtensionName: "ext1"})
	if len(runs) != 1 {
		t.Errorf("ListRuns = %d runs, want 1", len(runs))
	}
}

// TestCoreTaskProvider_GetRun_WithTaskMgr 验证委托到 TaskMgr。
func TestCoreTaskProvider_GetRun_WithTaskMgr(t *testing.T) {
	tm := extension.NewTaskManager(7)
	tm.RecordRun(&extension.RunResult{
		RunID: "r1", ExtensionName: "ext1", State: extension.TaskSuccess,
		StartedAt: time.Now(),
	})
	p := &CoreTaskProvider{TaskMgr: tm}
	run := p.GetRun("r1")
	if run == nil {
		t.Fatalf("GetRun = nil, want non-nil")
	}
	if run.RunID != "r1" {
		t.Errorf("GetRun RunID = %q, want 'r1'", run.RunID)
	}
}

// TestCoreTaskProvider_ClearRuns 验证清除匹配终态任务返回删除数。
func TestCoreTaskProvider_ClearRuns(t *testing.T) {
	tm := extension.NewTaskManager(7)
	tm.RecordRun(&extension.RunResult{RunID: "r1", ExtensionName: "ext1", State: extension.TaskSuccess, StartedAt: time.Now()})
	tm.RecordRun(&extension.RunResult{RunID: "r2", ExtensionName: "ext1", State: extension.TaskFailed, StartedAt: time.Now()})
	tm.RecordRun(&extension.RunResult{RunID: "r3", ExtensionName: "ext2", State: extension.TaskSuccess, StartedAt: time.Now()})

	p := &CoreTaskProvider{TaskMgr: tm}
	deleted := p.ClearRuns(extension.RunFilter{ExtensionName: "ext1"})
	if deleted != 2 {
		t.Errorf("ClearRuns(ext1) = %d, want 2", deleted)
	}
}

// --- CoreCronProvider 测试 ---

// TestCoreCronProvider_SetDiscovery_Nil 验证 nil 参数和 nil receiver 安全。
func TestCoreCronProvider_SetDiscovery_Nil(t *testing.T) {
	p := &CoreCronProvider{Discovery: &watch.DiscoveryResult{}}
	p.SetDiscovery(nil)
	if p.Discovery == nil {
		t.Errorf("SetDiscovery(nil) should be no-op")
	}
	var nilP *CoreCronProvider
	nilP.SetDiscovery(&watch.DiscoveryResult{})
}

// TestCoreCronProvider_ListCronEntries_Nil 验证 CronScheduler 或 Discovery 为 nil 时返回空切片（JSON 序列化为 []）。
func TestCoreCronProvider_ListCronEntries_Nil(t *testing.T) {
	// CronScheduler nil
	p1 := &CoreCronProvider{Discovery: &watch.DiscoveryResult{}}
	if got := p1.ListCronEntries(); got == nil || len(got) != 0 {
		t.Errorf("ListCronEntries with nil CronScheduler = %v, want empty non-nil slice", got)
	}
	// Discovery nil
	p2 := &CoreCronProvider{CronScheduler: extension.NewCronScheduler(nil)}
	if got := p2.ListCronEntries(); got == nil || len(got) != 0 {
		t.Errorf("ListCronEntries with nil Discovery = %v, want empty non-nil slice", got)
	}
}

// TestCoreCronProvider_ListCronEntries_WithEntries 验证遍历全局+服务级 on_schedule 触发器
// 并跳过 disabled 扩展。
func TestCoreCronProvider_ListCronEntries_WithEntries(t *testing.T) {
	// enabled = false 的全局扩展
	disabled := false
	enabled := true
	discovery := &watch.DiscoveryResult{
		GlobalExts: map[string]*watch.ExtensionEntry{
			"gext-disabled": {
				Name: "gext-disabled",
				Meta: &config.ExtensionMeta{
					Name:    "gext-disabled",
					Enabled: &disabled,
					Triggers: config.Triggers{
						OnSchedule: []config.TriggerSchedule{
							{Cron: "* * * * *", Action: "run"},
						},
					},
				},
			},
			"gext": {
				Name: "gext",
				Meta: &config.ExtensionMeta{
					Name:    "gext",
					Enabled: &enabled,
					Triggers: config.Triggers{
						OnSchedule: []config.TriggerSchedule{
							{Cron: "*/5 * * * *", Action: "run"},
						},
					},
				},
			},
		},
		Services: map[string]*watch.ServiceEntry{
			"web": {
				Name: "web",
				Extensions: map[string]*watch.ExtensionEntry{
					"webext": {
						Name:        "webext",
						ServiceName: "web",
						Meta: &config.ExtensionMeta{
							Name:    "webext",
							Enabled: &enabled,
							Triggers: config.Triggers{
								OnSchedule: []config.TriggerSchedule{
									{Cron: "0 * * * *", Action: "daily"},
								},
							},
						},
					},
				},
			},
		},
	}
	p := &CoreCronProvider{
		CronScheduler: extension.NewCronScheduler(nil),
		Discovery:     discovery,
	}
	entries := p.ListCronEntries()
	// 应有 2 条（gext + webext），跳过 gext-disabled
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries (disabled skipped), got %d: %v", len(entries), entries)
	}

	// 验证字段
	var foundGlobal, foundService bool
	for _, e := range entries {
		if e.ExtensionName == "gext" {
			foundGlobal = true
			if e.Schedule != "*/5 * * * *" {
				t.Errorf("gext Schedule = %q, want '*/5 * * * *'", e.Schedule)
			}
			if e.ActionID != "run" {
				t.Errorf("gext ActionID = %q, want 'run'", e.ActionID)
			}
			if e.Service != "" {
				t.Errorf("gext Service = %q, want '' (global)", e.Service)
			}
		}
		if e.ExtensionName == "webext" {
			foundService = true
			if e.Service != "web" {
				t.Errorf("webext Service = %q, want 'web'", e.Service)
			}
			if e.ActionID != "daily" {
				t.Errorf("webext ActionID = %q, want 'daily'", e.ActionID)
			}
		}
	}
	if !foundGlobal {
		t.Errorf("global 'gext' entry missing")
	}
	if !foundService {
		t.Errorf("service-level 'webext' entry missing")
	}
}

// TestCoreCronProvider_ListCronHistory_NilTaskMgr 验证 TaskMgr 为 nil 时返回空切片。
func TestCoreCronProvider_ListCronHistory_NilTaskMgr(t *testing.T) {
	p := &CoreCronProvider{}
	runs := p.ListCronHistory(extension.RunFilter{})
	if runs == nil {
		t.Errorf("ListCronHistory with nil TaskMgr = nil, want non-nil empty slice")
	}
	if len(runs) != 0 {
		t.Errorf("ListCronHistory with nil TaskMgr = %d runs, want 0", len(runs))
	}
}

// TestCoreCronProvider_ListCronHistory_WithTaskMgr 验证过滤 on_schedule 触发类型。
func TestCoreCronProvider_ListCronHistory_WithTaskMgr(t *testing.T) {
	tm := extension.NewTaskManager(7)
	tm.RecordRun(&extension.RunResult{
		RunID: "r1", ExtensionName: "ext1", State: extension.TaskSuccess,
		TriggerType: "on_schedule",
		StartedAt:   time.Now(),
	})
	tm.RecordRun(&extension.RunResult{
		RunID: "r2", ExtensionName: "ext1", State: extension.TaskSuccess,
		TriggerType: "on_demand", // 应被过滤掉
		StartedAt:   time.Now(),
	})

	p := &CoreCronProvider{TaskMgr: tm}
	runs := p.ListCronHistory(extension.RunFilter{})
	if len(runs) != 1 {
		t.Fatalf("expected 1 on_schedule run, got %d", len(runs))
	}
	if runs[0].RunID != "r1" {
		t.Errorf("runs[0].RunID = %q, want 'r1'", runs[0].RunID)
	}
}

// --- CoreServiceOperator 测试 ---

// TestCoreServiceOperator_SetCancelFuncs 验证多次调用合并而非覆盖。
func TestCoreServiceOperator_SetCancelFuncs(t *testing.T) {
	o := &CoreServiceOperator{}
	called := map[string]bool{}
	cf1 := map[string]context.CancelFunc{
		"svc1": func() { called["svc1"] = true },
	}
	cf2 := map[string]context.CancelFunc{
		"svc2": func() { called["svc2"] = true },
	}

	o.SetCancelFuncs(cf1)
	o.SetCancelFuncs(cf2)

	// 两者的 cancel 都应存在
	o.cancelFuncsMu.Lock()
	_, hasSvc1 := o.cancelFuncs["svc1"]
	_, hasSvc2 := o.cancelFuncs["svc2"]
	o.cancelFuncsMu.Unlock()

	if !hasSvc1 {
		t.Errorf("svc1 cancelFunc missing after second SetCancelFuncs (should be merged)")
	}
	if !hasSvc2 {
		t.Errorf("svc2 cancelFunc missing")
	}

	// 调用 svc1 的 cancel
	o.cancelFuncsMu.Lock()
	if fn, ok := o.cancelFuncs["svc1"]; ok {
		fn()
	}
	o.cancelFuncsMu.Unlock()
	if !called["svc1"] {
		t.Errorf("svc1 cancel not invoked")
	}
}

// TestCoreServiceOperator_SetDiscovery_Nil 验证 nil 参数与 nil receiver 安全。
func TestCoreServiceOperator_SetDiscovery_Nil(t *testing.T) {
	o := &CoreServiceOperator{Discovery: &watch.DiscoveryResult{}}
	o.SetDiscovery(nil)
	if o.Discovery == nil {
		t.Errorf("SetDiscovery(nil) should be no-op")
	}
	var nilO *CoreServiceOperator
	nilO.SetDiscovery(&watch.DiscoveryResult{})
}

// TestCoreServiceOperator_ClearFailedState_NotFound 验证状态机不存在返回错误。
func TestCoreServiceOperator_ClearFailedState_NotFound(t *testing.T) {
	o := &CoreServiceOperator{
		StateMachines: map[string]*core.StateMachine{},
	}
	if err := o.ClearFailedState("nonexistent"); err == nil {
		t.Errorf("ClearFailedState on missing: expected error, got nil")
	}
}

// TestCoreServiceOperator_ClearFailedState_NotFailed 验证非 failed 状态返回错误。
func TestCoreServiceOperator_ClearFailedState_NotFailed(t *testing.T) {
	sm := core.NewStateMachine()
	sm.SetName("svc1")
	// sm 默认状态 pending
	o := &CoreServiceOperator{
		StateMachines: map[string]*core.StateMachine{"svc1": sm},
	}
	err := o.ClearFailedState("svc1")
	if err == nil {
		t.Errorf("ClearFailedState on pending: expected error, got nil")
	}
}

// TestCoreServiceOperator_ClearFailedState_OK 验证 failed 状态被重置为 down。
func TestCoreServiceOperator_ClearFailedState_OK(t *testing.T) {
	sm := core.NewStateMachine()
	sm.SetName("svc1")
	// 转移到 failed：pending → starting → up → failed (via max_retries)
	sm.Transition(core.EventDependsReady)
	sm.Transition(core.EventProcessStarted)
	sm.Transition(core.EventMaxRetries)
	if sm.Current() != core.StateFailed {
		t.Fatalf("setup: current = %s, want failed", sm.Current())
	}

	o := &CoreServiceOperator{
		StateMachines: map[string]*core.StateMachine{"svc1": sm},
	}
	if err := o.ClearFailedState("svc1"); err != nil {
		t.Fatalf("ClearFailedState: %v", err)
	}
	if sm.Current() != core.StateDown {
		t.Errorf("after ClearFailedState: state = %s, want down", sm.Current())
	}
}

// TestCoreServiceOperator_RestartService_NotFound 验证服务不存在时 StartService 返回错误。
func TestCoreServiceOperator_RestartService_NotFound(t *testing.T) {
	o := &CoreServiceOperator{
		ProcessMgr:    core.NewProcessManager(),
		StateMachines: map[string]*core.StateMachine{},
		Discovery: &watch.DiscoveryResult{
			Services:   map[string]*watch.ServiceEntry{},
			GlobalExts: map[string]*watch.ExtensionEntry{},
		},
	}
	err := o.RestartService("nonexistent")
	if err == nil {
		t.Errorf("RestartService on missing: expected error, got nil")
	}
}

// TestCoreServiceOperator_ForceStopService_NoProcess 验证无进程时直接返回 nil。
func TestCoreServiceOperator_ForceStopService_NoProcess(t *testing.T) {
	o := &CoreServiceOperator{
		ProcessMgr:    core.NewProcessManager(),
		StateMachines: map[string]*core.StateMachine{},
	}
	// 服务无进程也无状态机 → 应安全返回 nil
	if err := o.ForceStopService("nonexistent"); err != nil {
		t.Errorf("ForceStopService on missing: err = %v, want nil", err)
	}
}

// TestCoreServiceOperator_StopService_NoProcess 验证无进程时直接返回 nil。
func TestCoreServiceOperator_StopService_NoProcess(t *testing.T) {
	o := &CoreServiceOperator{
		ProcessMgr:    core.NewProcessManager(),
		StateMachines: map[string]*core.StateMachine{},
	}
	if err := o.StopService("nonexistent"); err != nil {
		t.Errorf("StopService on missing: err = %v, want nil", err)
	}
}

// --- CoreSystemProvider 测试 ---

// TestCoreSystemProvider_GetSystemStatus 验证系统状态字段填充。
func TestCoreSystemProvider_GetSystemStatus(t *testing.T) {
	cfg := &config.Config{Settings: config.Settings{HTTPListen: ":7979", AuthMode: "none"}}
	p := &CoreSystemProvider{
		Config:    cfg,
		StartTime: time.Now().Add(-100 * time.Second),
		BaseDir:   t.TempDir(),
		Version:   "0.0.2-test",
	}

	info := p.GetSystemStatus()
	if info.Version != "0.0.2-test" {
		t.Errorf("Version = %q, want '0.0.2-test' (应透传 CoreSystemProvider.Version)", info.Version)
	}
	if info.HTTPListen != ":7979" {
		t.Errorf("HTTPListen = %q, want ':7979'", info.HTTPListen)
	}
	if info.AuthMode != "none" {
		t.Errorf("AuthMode = %q, want 'none'", info.AuthMode)
	}
	if info.Uptime < 99 || info.Uptime > 200 {
		t.Errorf("Uptime = %d, want roughly 100", info.Uptime)
	}
	if info.WorkDir == "" {
		t.Errorf("WorkDir = empty, want non-empty")
	}
	if info.MemoryMB <= 0 {
		t.Errorf("MemoryMB = %v, want > 0 (process has RSS)", info.MemoryMB)
	}
	if info.DiskTotalMB <= 0 {
		t.Errorf("DiskTotalMB = %v, want > 0 (BaseDir on real fs)", info.DiskTotalMB)
	}
	if info.DiskUsedMB < 0 || info.DiskUsedMB > info.DiskTotalMB {
		t.Errorf("DiskUsedMB = %v, want 0 <= used <= total (%v)", info.DiskUsedMB, info.DiskTotalMB)
	}
}

// TestCoreSystemProvider_GetSystemStatus_NoBaseDir 验证 BaseDir 为空时磁盘统计为 0。
func TestCoreSystemProvider_GetSystemStatus_NoBaseDir(t *testing.T) {
	cfg := &config.Config{Settings: config.Settings{}}
	p := &CoreSystemProvider{
		Config:    cfg,
		StartTime: time.Now(),
		BaseDir:   "", // 不查询磁盘
	}
	info := p.GetSystemStatus()
	if info.DiskTotalMB != 0 || info.DiskUsedMB != 0 {
		t.Errorf("Disk stats with empty BaseDir: total=%v used=%v, want 0/0",
			info.DiskTotalMB, info.DiskUsedMB)
	}
}

// --- G-04 / G-05 修复：Benchmark 基准数据 ---

// benchBuildDiscovery 构建测试用的 DiscoveryResult：
// numSvc 个服务，每个服务 numExtPerSvc 个服务级扩展，外加 numSvc 个全局扩展。
// 用于 ListExtensions / GetExtension 的性能基准测量。
func benchBuildDiscovery(numSvc, numExtPerSvc int) *watch.DiscoveryResult {
	globalExts := make(map[string]*watch.ExtensionEntry, numSvc)
	for i := 0; i < numSvc; i++ {
		name := fmt.Sprintf("gext-%d", i)
		globalExts[name] = &watch.ExtensionEntry{
			Name:       name,
			ConfigPath: fmt.Sprintf("/extensions/%s/meta.yaml", name),
			Meta:       testBuildMeta(name, true),
		}
	}

	services := make(map[string]*watch.ServiceEntry, numSvc)
	for i := 0; i < numSvc; i++ {
		svcName := fmt.Sprintf("svc-%d", i)
		exts := make(map[string]*watch.ExtensionEntry, numExtPerSvc)
		for j := 0; j < numExtPerSvc; j++ {
			extName := fmt.Sprintf("ext-%d-%d", i, j)
			exts[extName] = &watch.ExtensionEntry{
				Name:        extName,
				ConfigPath:  fmt.Sprintf("/services/%s/extensions/%s/meta.yaml", svcName, extName),
				ServiceName: svcName,
				Meta:        testBuildMeta(extName, true),
			}
		}
		services[svcName] = &watch.ServiceEntry{
			Name:       svcName,
			ConfigPath: fmt.Sprintf("/services/%s/service.yaml", svcName),
			Extensions: exts,
		}
	}

	return &watch.DiscoveryResult{
		Services:   services,
		GlobalExts: globalExts,
	}
}

// BenchmarkListExtensions 测量 ListExtensions 性能（10个服务×5扩展 + 10个全局扩展）。
// G-04 修复：建立 benchmark 基准数据
func BenchmarkListExtensions(b *testing.B) {
	// setup：10个服务×5扩展（含10个全局扩展），共 60 个扩展条目
	p := &CoreExtensionProvider{
		Discovery: benchBuildDiscovery(10, 5),
	}

	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		_ = p.ListExtensions()
	}
}

// BenchmarkGetExtension 测量 GetExtension 性能（服务级扩展查找，需遍历服务表）。
// G-04 修复：建立 benchmark 基准数据
func BenchmarkGetExtension(b *testing.B) {
	p := &CoreExtensionProvider{
		Discovery: benchBuildDiscovery(10, 5),
	}

	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		_, _ = p.GetExtension("ext-5-2")
	}
}

// BenchmarkListServiceStates 测量 ListServiceStates 性能（10个服务的状态聚合）。
// G-04 修复：建立 benchmark 基准数据
func BenchmarkListServiceStates(b *testing.B) {
	const numSvc = 10
	stateMachines := make(map[string]*core.StateMachine, numSvc)
	services := make(map[string]*watch.ServiceEntry, numSvc)
	for i := 0; i < numSvc; i++ {
		name := fmt.Sprintf("svc-%d", i)
		sm := core.NewStateMachine()
		sm.SetName(name)
		stateMachines[name] = sm
		services[name] = &watch.ServiceEntry{
			Name:       name,
			ConfigPath: fmt.Sprintf("/services/%s/service.yaml", name),
		}
	}
	p := &CoreStateProvider{
		StateMachines: stateMachines,
		Discovery: &watch.DiscoveryResult{
			Services: services,
		},
	}

	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		_ = p.ListServiceStates()
	}
}

// BenchmarkGetServiceLogs 测量日志读取性能（1000行，含扩展日志过滤）。
// G-04 修复：建立 benchmark 基准数据
func BenchmarkGetServiceLogs(b *testing.B) {
	logDir := b.TempDir()
	svcLogDir := filepath.Join(logDir, "services", "svc1")
	if err := os.MkdirAll(svcLogDir, 0755); err != nil {
		b.Fatalf("mkdir: %v", err)
	}
	// 构造 1000 行日志：每 5 行混入 1 行扩展日志，验证过滤路径
	var sb strings.Builder
	for i := 0; i < 1000; i++ {
		if i%5 == 0 {
			sb.WriteString(fmt.Sprintf("[ext:foo] extension log line %d\n", i))
		} else {
			sb.WriteString(fmt.Sprintf("2026-07-18T12:00:00Z process log line %d\n", i))
		}
	}
	if err := os.WriteFile(filepath.Join(svcLogDir, "current"), []byte(sb.String()), 0644); err != nil {
		b.Fatalf("write: %v", err)
	}

	p := &FileLogProvider{LogDir: logDir}

	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		_, _, _ = p.GetServiceLogs("svc1", 0)
	}
}
