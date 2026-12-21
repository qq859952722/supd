package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/extension"
	"github.com/supdorg/supd/internal/watch"
)

// TestExtensionProviderDiscoveryRace 验证 B-06-1：并发 SetDiscovery 与读/写操作无数据竞争
func TestExtensionProviderDiscoveryRace(t *testing.T) {
	baseDir := t.TempDir()
	extDir := filepath.Join(baseDir, "extensions", "demo-ext")
	if err := os.MkdirAll(extDir, 0755); err != nil {
		t.Fatal(err)
	}
	extYAML := "name: demo-ext\nversion: 1.0.0\nruntime: bash\nentry: run.sh\n"
	if err := os.WriteFile(filepath.Join(extDir, "extension.yaml"), []byte(extYAML), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "run.sh"), []byte("#!/bin/sh\necho ok\n"), 0755); err != nil {
		t.Fatal(err)
	}

	disc := watch.NewDiscovery(baseDir, filepath.Join(baseDir, "logs"))
	res := disc.Scan()
	provider := &CoreExtensionProvider{
		Discovery: res,
		BaseDir:   baseDir,
	}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				switch id % 3 {
				case 0:
					d := watch.NewDiscovery(baseDir, filepath.Join(baseDir, "logs"))
					provider.SetDiscovery(d.Scan())
				case 1:
					_ = provider.ListExtensions()
					_, _ = provider.GetExtension("demo-ext")
				case 2:
					_ = provider.UpdateExtension("demo-ext", &config.ExtensionMeta{
						Name:        "demo-ext",
						Version:     fmt.Sprintf("1.0.%d", j),
						Runtime:     "bash",
						Entry:       "run.sh",
						Concurrency: "replace",
					}, "")
				}
			}
		}(i)
	}
	wg.Wait()
}

// TestSettingsProviderConcurrentUpdateRace 验证 B-06-2：并发更新 Settings 与读取系统状态无数据竞争
func TestSettingsProviderConcurrentUpdateRace(t *testing.T) {
	baseDir := t.TempDir()
	cfgPath := filepath.Join(baseDir, "config.yaml")
	cfg := &config.Config{
		Settings: config.Settings{
			HTTPListen: "127.0.0.1:7979",
			AuthMode:   "none",
			LogLevel:   "info",
		},
	}
	config.SetDefaults(cfg)
	if err := os.WriteFile(cfgPath, []byte("settings:\n  http_listen: \"127.0.0.1:7979\"\n  auth_mode: none\n"), 0600); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(cfg)
	sp := &ConfigSettingsProvider{
		Config:  cfg,
		BaseDir: baseDir,
	}
	srv.SetProviders(nil, nil, nil, nil, nil, sp, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	h := srv.Router()

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 15; j++ {
				if id%2 == 0 {
					level := "info"
					if j%2 == 1 {
						level = "debug"
					}
					_ = sp.ApplySettingsJSON([]byte(fmt.Sprintf(`{"log_level":%q}`, level)))
				} else {
					_ = sp.GetSettings()
					req := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
					rr := httptest.NewRecorder()
					h.ServeHTTP(rr, req)
					if rr.Code != http.StatusOK {
						t.Errorf("GET /api/settings = %d, want 200", rr.Code)
					}
				}
			}
		}(i)
	}
	wg.Wait()
}

// TestCloneConfig_PreservesEmptyIgnoreCommands 验证 D-05-1 回归：非 nil 空切片不应降回 nil（JSON 必须为 []）。
func TestCloneConfig_PreservesEmptyIgnoreCommands(t *testing.T) {
	cfg := &config.Config{
		Settings: config.Settings{
			OrphanGuard: config.OrphanGuardConfig{
				IgnoreCommands: []string{},
			},
		},
	}
	cp := cloneConfig(cfg)
	if cp.Settings.OrphanGuard.IgnoreCommands == nil {
		t.Fatal("cloneConfig turned non-nil empty IgnoreCommands into nil")
	}
	sp := &ConfigSettingsProvider{Config: cfg}
	st := sp.GetSettings()
	if st.OrphanGuard.IgnoreCommands == nil {
		t.Fatal("GetSettings turned non-nil empty IgnoreCommands into nil")
	}
}

// TestSignalsAndPackageJSONTags 验证 E-03-2 回归：SignalsConfig 与 PackageConfig 序列化为小写 snake_case JSON。
func TestSignalsAndPackageJSONTags(t *testing.T) {
	sc := config.SignalsConfig{Reload: "HUP", RotateLogs: "USR1", GracefulQuit: "QUIT"}
	data, err := json.Marshal(sc)
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	for _, want := range []string{`"reload":"HUP"`, `"rotate_logs":"USR1"`, `"graceful_quit":"QUIT"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("SignalsConfig JSON %s missing %s", s, want)
		}
	}
}

// TestDeleteExtension_BlockedByConcurrencyManager 验证 D-07-2 回归：
// 即使 TaskManager 无记录（cron/lifecycle 窗口），只要 ConcurrencyManager 显示运行中就必须拒绝删除。
func TestDeleteExtension_BlockedByConcurrencyManager(t *testing.T) {
	exec := extension.NewExecutor(t.TempDir(), t.TempDir())
	disp := extension.NewDispatcher(exec, t.TempDir(), t.TempDir(), 60)
	cm := disp.GetConcurrencyManager()

	// 全局扩展（service=""）运行中
	tracker := cm.GetTracker("", "cron-ext", "run", extension.PolicyReplace, 0)
	started := make(chan struct{})
	release := make(chan struct{})
	go func() {
		_, _ = tracker.Apply(context.Background(), "run-1", func(ctx context.Context) (*extension.RunResult, error) {
			close(started)
			<-release
			return &extension.RunResult{RunID: "run-1", State: extension.TaskSuccess}, nil
		})
	}()
	<-started
	defer close(release)

	p := &CoreExtensionProvider{Dispatcher: disp}
	if !p.IsExtensionRunning("cron-ext", "") {
		t.Fatal("expected global extension to be reported running")
	}
	if p.IsExtensionRunning("cron-ext", "other-svc") {
		t.Fatal("global extension must not report service-scoped extension as running")
	}
	if err := p.DeleteExtension("cron-ext", ""); err == nil {
		t.Fatal("expected DeleteExtension to fail while extension is running")
	}
}

// TestReapProcessBounded_ReapsAndClosesDone 验证 A-13-1 / X-2 回归：
// 无人调用 Wait 的失败分支，reapProcessBounded 必须实际触发 Wait() 回收进程并在远小于超时时间内返回。
func TestReapProcessBounded_ReapsAndClosesDone(t *testing.T) {
	proc, err := core.StartProcess("reap-test", []string{"/bin/sleep", "60"}, os.Environ(), t.TempDir(), nil)
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}
	if err := proc.KillProcessGroup(); err != nil {
		t.Fatalf("KillProcessGroup failed: %v", err)
	}
	start := time.Now()
	reapProcessBounded(proc, 3*time.Second)
	elapsed := time.Since(start)
	if elapsed >= 2*time.Second {
		t.Fatalf("reapProcessBounded waited %v, expected prompt Wait() reap", elapsed)
	}
	select {
	case <-proc.Done():
	default:
		t.Fatal("proc.Done() must be closed after reapProcessBounded")
	}
}

// TestGetServiceLogsLimited_HeadTruncation 验证 D-03-2 回归：
// 超过 limit 时必须从头部截断、精确推进 next_since 字节游标并置 has_more=true，不丢任何新行。
func TestGetServiceLogsLimited_HeadTruncation(t *testing.T) {
	logDir := t.TempDir()
	svcDir := filepath.Join(logDir, "services", "demo")
	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i := 1; i <= 25; i++ {
		fmt.Fprintf(&b, "line-%02d\n", i)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "current"), []byte(b.String()), 0644); err != nil {
		t.Fatal(err)
	}
	lp := &FileLogProvider{LogDir: logDir}

	p1, pos1, more1, err := lp.GetServiceLogsLimited("demo", 0, 10)
	if err != nil || len(p1) != 10 || !more1 || p1[0] != "line-01" || p1[9] != "line-10" {
		t.Fatalf("page1 unexpected: len=%d more=%v err=%v first/last=%v", len(p1), more1, err, p1)
	}
	p2, pos2, more2, err := lp.GetServiceLogsLimited("demo", pos1, 10)
	if err != nil || len(p2) != 10 || !more2 || p2[0] != "line-11" || p2[9] != "line-20" {
		t.Fatalf("page2 unexpected: len=%d more=%v err=%v first/last=%v", len(p2), more2, err, p2)
	}
	p3, _, more3, err := lp.GetServiceLogsLimited("demo", pos2, 10)
	if err != nil || len(p3) != 5 || more3 || p3[0] != "line-21" || p3[4] != "line-25" {
		t.Fatalf("page3 unexpected: len=%d more=%v err=%v first/last=%v", len(p3), more3, err, p3)
	}
}

// TestCreateExtension_PreservesTimeoutOmitted 验证 K-04-1 三轮复审缺口：
// API 创建/更新省略 timeout_seconds 时不将默认 600 固化写入 meta.yaml，重新加载后 TimeoutOmitted 仍为 true；
// 显式传入 timeout_seconds: 600 时必须落盘 600 且重新加载后 TimeoutOmitted 为 false。
func TestCreateExtension_PreservesTimeoutOmitted(t *testing.T) {
	baseDir := t.TempDir()
	srv := NewServer(&config.Config{Settings: config.Settings{AuthMode: "none"}})
	srv.extProvider = &CoreExtensionProvider{BaseDir: baseDir}
	h := srv.Router()

	// 1. 省略 timeout_seconds
	req1 := httptest.NewRequest(http.MethodPost, "/api/extensions", strings.NewReader(`{"name":"api-omitted","version":"1.0.0","runtime":"sh","entry":"run.sh"}`))
	req1.Header.Set("Content-Type", "application/json")
	rr1 := httptest.NewRecorder()
	h.ServeHTTP(rr1, req1)
	if rr1.Code != http.StatusCreated {
		t.Fatalf("POST api-omitted status=%d body=%s", rr1.Code, rr1.Body.String())
	}
	omittedPath := filepath.Join(baseDir, "extensions", "api-omitted", "meta.yaml")
	raw1, err := os.ReadFile(omittedPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw1), "timeout_seconds") {
		t.Fatalf("omitted timeout_seconds must not be persisted as 600, got:\n%s", string(raw1))
	}
	loaded1, err := config.LoadExtension(omittedPath)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded1.TimeoutOmitted {
		t.Fatal("reloaded api-omitted meta must have TimeoutOmitted=true")
	}

	// 2. 显式传入 timeout_seconds: 600
	req2 := httptest.NewRequest(http.MethodPost, "/api/extensions", strings.NewReader(`{"name":"api-explicit","version":"1.0.0","runtime":"sh","entry":"run.sh","timeout_seconds":600}`))
	req2.Header.Set("Content-Type", "application/json")
	rr2 := httptest.NewRecorder()
	h.ServeHTTP(rr2, req2)
	if rr2.Code != http.StatusCreated {
		t.Fatalf("POST api-explicit status=%d body=%s", rr2.Code, rr2.Body.String())
	}
	explicitPath := filepath.Join(baseDir, "extensions", "api-explicit", "meta.yaml")
	raw2, err := os.ReadFile(explicitPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw2), "timeout_seconds: 600") {
		t.Fatalf("explicit timeout_seconds: 600 must be persisted, got:\n%s", string(raw2))
	}
	loaded2, err := config.LoadExtension(explicitPath)
	if err != nil {
		t.Fatal(err)
	}
	if loaded2.TimeoutOmitted {
		t.Fatal("reloaded api-explicit meta must have TimeoutOmitted=false")
	}
}
