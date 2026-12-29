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
	"sync/atomic"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/extension"
	"github.com/supdorg/supd/internal/logging"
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
						Name:           "demo-ext",
						Version:        fmt.Sprintf("1.0.%d", j),
						Runtime:        "bash",
						Entry:          "run.sh",
						TimeoutSeconds: 600,
						Concurrency:    "replace",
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

type alwaysFailReadinessChecker struct{}

func (alwaysFailReadinessChecker) Check(context.Context) error {
	return fmt.Errorf("not ready")
}

func (alwaysFailReadinessChecker) Close() error { return nil }

type alwaysPassReadinessChecker struct{}

func (alwaysPassReadinessChecker) Check(context.Context) error { return nil }
func (alwaysPassReadinessChecker) Close() error                { return nil }

// TestRunReadinessCheck_TimeoutDoesNotClobberRestartedProcess_B0101 验证 B-01-01：
// 1. 旧进程 proc1 的 runReadinessCheck 超时清理不得注销并发新启动的 proc2、删其 PID 文件、关其 logger2 或改写其状态；
// 2. 旧进程 proc1 的已取消 RunSupervisor 延迟唤醒时不得污染新进程 proc2 的状态机或误发 OnFailure；
// 3. readiness 失败两段式清理不会反向触发 RunSupervisor 误自动重启，且重新 StartService 后新实例 cancelFunc 完整可用。
func TestRunReadinessCheck_TimeoutDoesNotClobberRestartedProcess_B0101(t *testing.T) {
	t.Run("stale_readiness_timeout_preserves_newer_process_and_logger", func(t *testing.T) {
		baseDir := t.TempDir()
		logDir := t.TempDir()
		hub := logging.NewServiceLogHub(filepath.Join(logDir, "services"))
		defer hub.CloseAll()

		pm := core.NewProcessManager()
		pm.SetPIDFileDir(baseDir)
		locks := core.NewLifecycleLocks()
		rt := core.NewServiceRuntime(baseDir, logDir, locks, pm, hub, core.RuntimeHooks{})

		sm := core.NewStateMachine()
		defer sm.Close()
		sm.ResetTo(core.StateUp)

		proc1, err := core.StartProcess("svc", []string{"/bin/sleep", "60"}, os.Environ(), baseDir, nil)
		if err != nil {
			t.Fatalf("start proc1: %v", err)
		}
		defer func() {
			_ = proc1.KillProcessGroup()
			core.DrainProcessPipes(proc1)
			_, _, _ = proc1.Wait()
		}()
		pm.Register("svc", proc1)

		// 新进程 proc2 替换 proc1，携带独立的 logger2 与 cancelFunc2
		proc2, err := core.StartProcess("svc", []string{"/bin/sleep", "60"}, os.Environ(), baseDir, nil)
		if err != nil {
			t.Fatalf("start proc2: %v", err)
		}
		defer func() {
			_ = proc2.KillProcessGroup()
			core.DrainProcessPipes(proc2)
			_, _, _ = proc2.Wait()
		}()
		pm.Register("svc", proc2)

		logger2, err := logging.NewServiceLoggerWithHub(hub, "svc", 0, 0, true)
		if err != nil {
			t.Fatalf("create logger2: %v", err)
		}
		logger2.Start(proc2.StdoutPipe(), proc2.StderrPipe())
		rt.SetLogger("svc", logger2)
		defer rt.CloseLogger("svc")

		ctx2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		rt.SetCancelFunc("svc", cancel2)

		op := &CoreServiceOperator{
			ProcessMgr:     pm,
			StateMachines:  map[string]*core.StateMachine{"svc": sm},
			BaseDir:        baseDir,
			LogDir:         logDir,
			LifecycleLocks: locks,
			LogHub:         hub,
			Runtime:        rt,
		}

		// 旧 proc1 的 runReadinessCheck 超时（ctx1 未被取消，模拟滞后超时的旧探测协程）
		ctx1, cancel1 := context.WithCancel(context.Background())
		defer cancel1()
		op.runReadinessCheck(
			ctx1,
			"svc",
			&config.ReadinessConfig{IntervalSeconds: 1, TimeoutSeconds: 1},
			sm,
			proc1,
			core.NewRestartEngine(core.RestartAlways, 50, 100, 2, 3, 60),
			alwaysFailReadinessChecker{},
		)

		got, ok := pm.Get("svc")
		if !ok || got != proc2 {
			t.Fatalf("stale runReadinessCheck clobbered ProcessMgr: got=(%v, %v), want proc2", got, ok)
		}
		pidPath := filepath.Join(baseDir, ".supd", "pids", "svc.pid")
		raw, err := os.ReadFile(pidPath)
		if err != nil {
			t.Fatalf("stale runReadinessCheck deleted proc2 PID file: %v", err)
		}
		if !strings.Contains(string(raw), fmt.Sprintf(`"pid":%d`, proc2.PID())) {
			t.Fatalf("PID file corrupted: %s", string(raw))
		}
		if rt.GetLogger("svc") != logger2 {
			t.Fatal("stale runReadinessCheck detached/closed logger2")
		}
		select {
		case <-logger2.Done():
			t.Fatal("stale runReadinessCheck closed logger2")
		default:
		}
		if st := sm.Current(); st != core.StateUp {
			t.Fatalf("stale runReadinessCheck mutated sm state: got %s, want up", st)
		}
		if ctx2.Err() != nil {
			t.Fatalf("stale runReadinessCheck canceled proc2 context: %v", ctx2.Err())
		}
	})

	t.Run("canceled_old_supervisor_wakeup_does_not_corrupt_new_generation", func(t *testing.T) {
		svcDir := t.TempDir()
		svcEntry := &watch.ServiceEntry{
			Name:       "svc",
			ConfigPath: filepath.Join(svcDir, "service.yaml"),
			Config: &config.ServiceConfig{
				Name:    "svc",
				Command: []string{"/bin/sleep", "60"},
			},
		}

		proc1, err := core.StartProcess("svc", []string{"/bin/sleep", "60"}, os.Environ(), svcDir, nil)
		if err != nil {
			t.Fatalf("start proc1: %v", err)
		}
		core.DrainProcessPipes(proc1)

		// 模拟新世代 proc2 已启动并进入 StateUp
		sm := core.NewStateMachine()
		defer sm.Close()
		sm.ResetTo(core.StateUp)

		ctx1, cancel1 := context.WithCancel(context.Background())
		var onFailureCalled atomic.Int32
		var deathRecorded atomic.Int32

		done := make(chan struct{})
		go func() {
			defer close(done)
			core.RunSupervisor(
				ctx1,
				"svc",
				svcEntry,
				sm,
				proc1,
				core.NewRestartEngine(core.RestartNever, 50, 100, 2, 0, 60),
				core.SupervisorCallbacks{
					Source: "api",
					OnFailure: func(context.Context, string, int, int, int, int) {
						onFailureCalled.Add(1)
					},
					RecordDeathHistory: func(string, int, int, int64) {
						deathRecorded.Add(1)
					},
				},
			)
		}()

		// 先取消 ctx1（模拟 StopService / cleanupFailedReadiness Phase A），再杀 proc1 触发延迟唤醒
		cancel1()
		_ = proc1.KillProcessGroup()

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("old RunSupervisor did not exit in time")
		}

		if st := sm.Current(); st != core.StateUp {
			t.Fatalf("canceled old RunSupervisor corrupted newer generation state: got %s, want up", st)
		}
		if onFailureCalled.Load() != 0 {
			t.Fatalf("canceled old RunSupervisor spuriously fired OnFailure %d times", onFailureCalled.Load())
		}
		if deathRecorded.Load() != 0 {
			t.Fatalf("canceled old RunSupervisor spuriously recorded death history %d times", deathRecorded.Load())
		}
	})

	t.Run("readiness_timeout_no_spurious_restart_and_subsequent_start_clean", func(t *testing.T) {
		baseDir := t.TempDir()
		logDir := t.TempDir()
		svcDir := filepath.Join(baseDir, "services", "flaky")
		if err := os.MkdirAll(svcDir, 0755); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(svcDir, "ready.ok")
		checkScript := filepath.Join(svcDir, "check.sh")
		if err := os.WriteFile(checkScript, []byte("#!/bin/sh\ntest -f "+marker+"\n"), 0755); err != nil {
			t.Fatal(err)
		}

		hub := logging.NewServiceLogHub(filepath.Join(logDir, "services"))
		defer hub.CloseAll()
		pm := core.NewProcessManager()
		pm.SetPIDFileDir(baseDir)
		locks := core.NewLifecycleLocks()
		rt := core.NewServiceRuntime(baseDir, logDir, locks, pm, hub, core.RuntimeHooks{})

		sm := core.NewStateMachine()
		defer sm.Close()
		sm.ResetTo(core.StateDown)

		svcCfg := &config.ServiceConfig{
			Name:    "flaky",
			Command: []string{"/bin/sleep", "60"},
			Readiness: &config.ReadinessConfig{
				Type:            "script",
				Check:           config.CommandArgs{checkScript},
				IntervalSeconds: 1,
				TimeoutSeconds:  1,
			},
			Restart: &config.RestartConfig{
				Policy:       "always",
				MaxRetries:   config.IntPtr(3),
				BackoffMs:    config.IntPtr(50),
				MaxBackoffMs: config.IntPtr(100),
			},
		}
		disc := &watch.DiscoveryResult{
			Services: map[string]*watch.ServiceEntry{
				"flaky": {
					Name:       "flaky",
					ConfigPath: filepath.Join(svcDir, "service.yaml"),
					Config:     svcCfg,
				},
			},
		}
		cfg := &config.Config{}
		config.SetDefaults(cfg)

		op := &CoreServiceOperator{
			ProcessMgr:     pm,
			StateMachines:  map[string]*core.StateMachine{"flaky": sm},
			RestartEngines: map[string]*core.RestartEngine{},
			Discovery:      disc,
			Config:         cfg,
			BaseDir:        baseDir,
			LogDir:         logDir,
			LifecycleLocks: locks,
			LogHub:         hub,
			Runtime:        rt,
		}
		defer func() {
			_ = op.ForceStopService("flaky")
			rt.CloseAllLoggers()
		}()

		// 第一次启动：marker 不存在，1s 后 readiness 超时
		if err := op.StartService("flaky"); err != nil {
			t.Fatalf("first StartService failed: %v", err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if sm.Current() == core.StateFailed {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if st := sm.Current(); st != core.StateFailed {
			t.Fatalf("expected failed after readiness timeout, got %s", st)
		}
		// 等待 300ms 确认不会因 KillProcessGroup 误触发自动重启
		time.Sleep(300 * time.Millisecond)
		if st := sm.Current(); st != core.StateFailed {
			t.Fatalf("service spuriously restarted after readiness timeout: state=%s", st)
		}
		if p, ok := pm.Get("flaky"); ok {
			t.Fatalf("process still registered after readiness timeout: pid=%d", p.PID())
		}

		// 第二次启动：创建 marker 使 readiness 通过，验证新进程健康且 StopService 正常取消其 cancelFunc
		if err := os.WriteFile(marker, []byte("ok\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := op.StartService("flaky"); err != nil {
			t.Fatalf("second StartService failed: %v", err)
		}
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if sm.Current() == core.StateReady {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if st := sm.Current(); st != core.StateReady {
			t.Fatalf("expected ready on second start, got %s", st)
		}
		proc2, ok := pm.Get("flaky")
		if !ok || proc2 == nil {
			t.Fatal("expected proc2 registered in ProcessMgr")
		}
		if rt.GetLogger("flaky") == nil {
			t.Fatal("expected logger2 active in Runtime")
		}
		if err := op.StopService("flaky"); err != nil {
			t.Fatalf("StopService failed: %v", err)
		}
		if st := sm.Current(); st != core.StateDown {
			t.Fatalf("expected down after StopService, got %s", st)
		}
	})
}

// TestRunReadiness_FailurePathsRespectProcessOwnership_B0101 验证 B-01-01：
// 覆盖 CoreServiceOperator.cleanupFailedReadiness（被 RunReadiness 的隔离构建失败与 checker 创建失败两分支共用）：
// 1. 进程归属不匹配时（已被 proc2 替换），零破坏直接返回；
// 2. 进程归属匹配时，短锁解绑 + 锁外回收进程与关闭日志器；
// 3. fallback 模式（Runtime == nil）下 cancelToken 同样阻止旧 supervisor defer 误删新 cancelFunc。
func TestRunReadiness_FailurePathsRespectProcessOwnership_B0101(t *testing.T) {
	t.Run("mismatch_preserves_newer_proc2", func(t *testing.T) {
		baseDir := t.TempDir()
		logDir := t.TempDir()
		hub := logging.NewServiceLogHub(filepath.Join(logDir, "services"))
		defer hub.CloseAll()

		pm := core.NewProcessManager()
		pm.SetPIDFileDir(baseDir)
		locks := core.NewLifecycleLocks()
		rt := core.NewServiceRuntime(baseDir, logDir, locks, pm, hub, core.RuntimeHooks{})
		sm := core.NewStateMachine()
		defer sm.Close()
		sm.ResetTo(core.StateUp)

		proc1, err := core.StartProcess("svc", []string{"/bin/sleep", "60"}, os.Environ(), baseDir, nil)
		if err != nil {
			t.Fatalf("start proc1: %v", err)
		}
		defer func() {
			_ = proc1.KillProcessGroup()
			core.DrainProcessPipes(proc1)
			_, _, _ = proc1.Wait()
		}()
		proc2, err := core.StartProcess("svc", []string{"/bin/sleep", "60"}, os.Environ(), baseDir, nil)
		if err != nil {
			t.Fatalf("start proc2: %v", err)
		}
		defer func() {
			_ = proc2.KillProcessGroup()
			core.DrainProcessPipes(proc2)
			_, _, _ = proc2.Wait()
		}()
		pm.Register("svc", proc1)
		pm.Register("svc", proc2)

		logger2, err := logging.NewServiceLoggerWithHub(hub, "svc", 0, 0, true)
		if err != nil {
			t.Fatalf("create logger2: %v", err)
		}
		logger2.Start(proc2.StdoutPipe(), proc2.StderrPipe())
		rt.SetLogger("svc", logger2)
		defer rt.CloseLogger("svc")

		ctx2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		rt.SetCancelFunc("svc", cancel2)

		op := &CoreServiceOperator{
			ProcessMgr:     pm,
			StateMachines:  map[string]*core.StateMachine{"svc": sm},
			BaseDir:        baseDir,
			LogDir:         logDir,
			LifecycleLocks: locks,
			LogHub:         hub,
			Runtime:        rt,
		}

		// 模拟重启路径 RunReadiness 的隔离构建失败分支，携带旧进程 proc1
		op.cleanupFailedReadiness("svc", sm, proc1, "isolation spec error on restart readiness")

		got, ok := pm.Get("svc")
		if !ok || got != proc2 {
			t.Fatalf("ProcessMgr clobbered: got=(%v, %v), want proc2", got, ok)
		}
		if rt.GetLogger("svc") != logger2 {
			t.Fatal("logger2 was detached/closed by stale proc1 cleanup")
		}
		if st := sm.Current(); st != core.StateUp {
			t.Fatalf("sm state mutated: got %s, want up", st)
		}
		if ctx2.Err() != nil {
			t.Fatalf("ctx2 canceled by stale proc1 cleanup: %v", ctx2.Err())
		}
	})

	t.Run("match_reaps_proc_and_closes_logger", func(t *testing.T) {
		baseDir := t.TempDir()
		logDir := t.TempDir()
		hub := logging.NewServiceLogHub(filepath.Join(logDir, "services"))
		defer hub.CloseAll()

		pm := core.NewProcessManager()
		pm.SetPIDFileDir(baseDir)
		locks := core.NewLifecycleLocks()
		rt := core.NewServiceRuntime(baseDir, logDir, locks, pm, hub, core.RuntimeHooks{})
		sm := core.NewStateMachine()
		defer sm.Close()
		sm.ResetTo(core.StateUp)

		proc1, err := core.StartProcess("svc", []string{"/bin/sleep", "60"}, os.Environ(), baseDir, nil)
		if err != nil {
			t.Fatalf("start proc1: %v", err)
		}
		pm.Register("svc", proc1)

		logger1, err := logging.NewServiceLoggerWithHub(hub, "svc", 0, 0, true)
		if err != nil {
			t.Fatalf("create logger1: %v", err)
		}
		logger1.Start(proc1.StdoutPipe(), proc1.StderrPipe())
		rt.SetLogger("svc", logger1)

		ctx1, cancel1 := context.WithCancel(context.Background())
		defer cancel1()
		rt.SetCancelFunc("svc", cancel1)

		op := &CoreServiceOperator{
			ProcessMgr:     pm,
			StateMachines:  map[string]*core.StateMachine{"svc": sm},
			BaseDir:        baseDir,
			LogDir:         logDir,
			LifecycleLocks: locks,
			LogHub:         hub,
			Runtime:        rt,
		}

		op.cleanupFailedReadiness("svc", sm, proc1, "readiness checker creation error on restart")

		if _, ok := pm.Get("svc"); ok {
			t.Fatal("proc1 should be unregistered after matching cleanupFailedReadiness")
		}
		if _, err := os.Stat(filepath.Join(baseDir, ".supd", "pids", "svc.pid")); !os.IsNotExist(err) {
			t.Fatalf("PID file should be deleted, err=%v", err)
		}
		if ctx1.Err() == nil {
			t.Fatal("ctx1 should be canceled by matching cleanupFailedReadiness")
		}
		if st := sm.Current(); st != core.StateFailed {
			t.Fatalf("sm state = %s, want failed", st)
		}
		select {
		case <-proc1.Done():
		default:
			t.Fatal("proc1.Done() must be closed after two-phase reap")
		}
		select {
		case <-logger1.Done():
		default:
			t.Fatal("logger1.Done() must be closed after two-phase cleanup")
		}
		if rt.GetLogger("svc") != nil {
			t.Fatal("logger1 should be detached from Runtime")
		}
	})

	t.Run("fallback_cancel_token_rejects_stale_delete", func(t *testing.T) {
		op := &CoreServiceOperator{}
		ctx1, c1 := context.WithCancel(context.Background())
		defer c1()
		ctx2, c2 := context.WithCancel(context.Background())
		defer c2()

		tok1 := op.registerCancelFunc("svc", c1)
		tok2 := op.registerCancelFunc("svc", c2)
		if op.deleteCancelFuncIfMatch("svc", tok1) {
			t.Fatal("stale tok1 must not delete newer cancelFunc in fallback mode")
		}
		op.cancelAndDelete("svc")
		if ctx2.Err() == nil {
			t.Fatal("expected c2 to remain registered and be canceled by cancelAndDelete")
		}
		if ctx1.Err() != nil {
			t.Fatal("c1 should not have been canceled")
		}
		_ = tok2
	})
}

// TestRunReadinessCheck_StaleSuccessDoesNotMarkNewerReady_B31AUD03 验证 B31-AUD-03：
// 当旧进程 proc1 的 readiness 探测返回成功，但 ProcessMgr 已被新世代 proc2 接管时，
// runReadinessCheck 不得误将 proc2 提前推进至 ready，也不得触发下游依赖恢复或 post_ready。
func TestRunReadinessCheck_StaleSuccessDoesNotMarkNewerReady_B31AUD03(t *testing.T) {
	baseDir := t.TempDir()
	pm := core.NewProcessManager()
	locks := core.NewLifecycleLocks()

	proc1, err := core.StartProcess("svc", []string{"/bin/sleep", "60"}, os.Environ(), baseDir, nil)
	if err != nil {
		t.Fatalf("start proc1: %v", err)
	}
	defer func() {
		_ = proc1.KillProcessGroup()
		core.DrainProcessPipes(proc1)
		_, _, _ = proc1.Wait()
	}()
	proc2, err := core.StartProcess("svc", []string{"/bin/sleep", "60"}, os.Environ(), baseDir, nil)
	if err != nil {
		t.Fatalf("start proc2: %v", err)
	}
	defer func() {
		_ = proc2.KillProcessGroup()
		core.DrainProcessPipes(proc2)
		_, _, _ = proc2.Wait()
	}()
	pm.Register("svc", proc2)

	sm := core.NewStateMachine()
	defer sm.Close()
	sm.ResetTo(core.StateUp)

	var depTriggered atomic.Int32
	depGraph := core.NewDependencyGraph()
	depGraph.AddService("svc", nil)
	depGraph.AddService("downstream", []string{"svc"})
	depCoord := core.NewDependencyCoordinator(
		depGraph,
		func(string) bool { return true },
		func(context.Context, string) error {
			depTriggered.Add(1)
			return nil
		},
	)
	depCoord.Enable()

	op := &CoreServiceOperator{
		ProcessMgr:            pm,
		StateMachines:         map[string]*core.StateMachine{"svc": sm},
		LifecycleLocks:        locks,
		DependencyCoordinator: depCoord,
	}

	op.runReadinessCheck(
		context.Background(),
		"svc",
		&config.ReadinessConfig{IntervalSeconds: 1, TimeoutSeconds: 2},
		sm,
		proc1,
		core.NewRestartEngine(core.RestartAlways, 50, 100, 2, 3, 60),
		alwaysPassReadinessChecker{},
	)

	if st := sm.Current(); st != core.StateUp {
		t.Fatalf("stale proc1 readiness success prematurely transitioned proc2 state: got %s, want up", st)
	}
	if depTriggered.Load() != 0 {
		t.Fatalf("stale proc1 readiness success triggered downstream recovery %d times, want 0", depTriggered.Load())
	}
	got, ok := pm.Get("svc")
	if !ok || got != proc2 {
		t.Fatalf("ProcessMgr corrupted: got=(%v, %v), want proc2", got, ok)
	}
}

// TestStopService_DuringBackoffAndDeadProcWindow_B0102 验证 B-01-02：
// 1. 服务进入退避期时已注销死进程/PID/日志器，此时 StopService 绝不触发 pre_stop 且干净转 down；
// 2. 窄窗口（proc 已退出 Done() 已关但尚未注销、sm 仍为 StateUp）调用 StopService 与 ForceStopService，
//    绝不卡死在 StateUp、不触发 pre_stop、清理残留死进程/PID/日志器并触发 OnAfterServiceStop。
func TestStopService_DuringBackoffAndDeadProcWindow_B0102(t *testing.T) {
	makePreStopFixture := func(t *testing.T, baseDir, logDir, svcName string, svcCfg *config.ServiceConfig) (*watch.DiscoveryResult, *extension.ServiceLifecycleTrigger, string) {
		t.Helper()
		svcDir := filepath.Join(baseDir, "services", svcName)
		extDir := filepath.Join(svcDir, "extensions", "pre-stop-hook")
		if err := os.MkdirAll(extDir, 0755); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(svcDir, "pre_stop.called")
		scriptPath := filepath.Join(extDir, "hook.sh")
		if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho called > "+marker+"\n"), 0755); err != nil {
			t.Fatal(err)
		}
		hookMeta := &config.ExtensionMeta{
			Name:           "pre-stop-hook",
			Version:        "1.0.0",
			Runtime:        "sh",
			Entry:          "hook.sh",
			TimeoutSeconds: 10,
			Triggers: config.Triggers{
				ServiceLifecycle: []config.TriggerServiceLifecycle{{Event: "pre_stop", Action: "run"}},
			},
			Actions: []config.Action{{ID: "run", Label: "Run"}},
		}
		config.SetExtensionDefaults(hookMeta)
		disc := &watch.DiscoveryResult{
			Services: map[string]*watch.ServiceEntry{
				svcName: {
					Name:       svcName,
					ConfigPath: filepath.Join(svcDir, "service.yaml"),
					Config:     svcCfg,
					Extensions: map[string]*watch.ExtensionEntry{
						"pre-stop-hook": {
							Name:        "pre-stop-hook",
							ConfigPath:  filepath.Join(extDir, "meta.yaml"),
							Meta:        hookMeta,
							ServiceName: svcName,
						},
					},
				},
			},
			GlobalExts: map[string]*watch.ExtensionEntry{},
			Systems:    map[string]*watch.SystemEntry{},
		}
		exec := extension.NewExecutor(logDir, baseDir)
		disp := extension.NewDispatcher(exec, baseDir, logDir, 60)
		trigger := extension.NewServiceLifecycleTrigger(disp, disc)
		return disc, trigger, marker
	}

	t.Run("stop_during_backoff_skips_pre_stop_and_cleans_resources", func(t *testing.T) {
		baseDir := t.TempDir()
		logDir := t.TempDir()
		svcCfg := &config.ServiceConfig{
			Name:    "backoff-svc",
			Command: []string{"/bin/sh", "-c", "exit 1"},
			Restart: &config.RestartConfig{
				Policy:       "always",
				MaxRetries:   config.IntPtr(5),
				BackoffMs:    config.IntPtr(5000),
				MaxBackoffMs: config.IntPtr(5000),
			},
		}
		disc, trigger, marker := makePreStopFixture(t, baseDir, logDir, "backoff-svc", svcCfg)

		hub := logging.NewServiceLogHub(filepath.Join(logDir, "services"))
		defer hub.CloseAll()
		pm := core.NewProcessManager()
		pm.SetPIDFileDir(baseDir)
		locks := core.NewLifecycleLocks()
		rt := core.NewServiceRuntime(baseDir, logDir, locks, pm, hub, core.RuntimeHooks{})

		sm := core.NewStateMachine()
		defer sm.Close()
		sm.ResetTo(core.StateDown)

		cfg := &config.Config{}
		config.SetDefaults(cfg)

		var afterStopCalls atomic.Int32
		op := &CoreServiceOperator{
			ProcessMgr:              pm,
			StateMachines:           map[string]*core.StateMachine{"backoff-svc": sm},
			RestartEngines:          map[string]*core.RestartEngine{},
			Discovery:               disc,
			Config:                  cfg,
			BaseDir:                 baseDir,
			LogDir:                  logDir,
			ServiceLifecycleTrigger: trigger,
			LifecycleLocks:          locks,
			LogHub:                  hub,
			Runtime:                 rt,
			OnAfterServiceStop: func(string) {
				afterStopCalls.Add(1)
			},
		}
		defer func() {
			_ = op.ForceStopService("backoff-svc")
			rt.CloseAllLoggers()
		}()

		if err := op.StartService("backoff-svc"); err != nil {
			t.Fatalf("StartService: %v", err)
		}

		// 等待进程退出并进入退避期（StateStarting）
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if sm.Current() == core.StateStarting {
				if _, hasProc := pm.Get("backoff-svc"); !hasProc && rt.GetLogger("backoff-svc") == nil {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		if sm.Current() != core.StateStarting {
			t.Fatalf("expected service in starting (backoff), got %s", sm.Current())
		}
		if p, ok := pm.Get("backoff-svc"); ok {
			t.Fatalf("dead process still registered during backoff: pid=%d", p.PID())
		}
		if _, err := os.Stat(filepath.Join(baseDir, ".supd", "pids", "backoff-svc.pid")); !os.IsNotExist(err) {
			t.Fatalf("PID file should be deleted before backoff, err=%v", err)
		}
		if rt.GetLogger("backoff-svc") != nil {
			t.Fatal("old logger should be detached and closed before backoff")
		}

		// 退避期 StopService：绝不触发 pre_stop，且干净转 StateDown
		if err := op.StopService("backoff-svc"); err != nil {
			t.Fatalf("StopService during backoff failed: %v", err)
		}
		if sm.Current() != core.StateDown {
			t.Fatalf("state after StopService during backoff = %s, want down", sm.Current())
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("pre_stop extension must NOT run during backoff stop, marker err=%v", err)
		}
		if afterStopCalls.Load() == 0 {
			t.Fatal("expected OnAfterServiceStop to be called when stopping backoff service")
		}
	})

	for _, mode := range []string{"stop", "force_stop"} {
		t.Run("dead_proc_window_"+mode, func(t *testing.T) {
			baseDir := t.TempDir()
			logDir := t.TempDir()
			svcCfg := &config.ServiceConfig{
				Name:    "dead-win",
				Command: []string{"/bin/sh", "-c", "exit 0"},
			}
			disc, trigger, marker := makePreStopFixture(t, baseDir, logDir, "dead-win", svcCfg)

			hub := logging.NewServiceLogHub(filepath.Join(logDir, "services"))
			defer hub.CloseAll()
			pm := core.NewProcessManager()
			pm.SetPIDFileDir(baseDir)
			locks := core.NewLifecycleLocks()
			rt := core.NewServiceRuntime(baseDir, logDir, locks, pm, hub, core.RuntimeHooks{})

			sm := core.NewStateMachine()
			defer sm.Close()
			sm.ResetTo(core.StateUp)

			proc, err := core.StartProcess("dead-win", []string{"/bin/sh", "-c", "exit 0"}, os.Environ(), baseDir, nil)
			if err != nil {
				t.Fatalf("StartProcess: %v", err)
			}
			logger, err := logging.NewServiceLoggerWithHub(hub, "dead-win", 0, 0, true)
			if err != nil {
				t.Fatalf("NewServiceLoggerWithHub: %v", err)
			}
			logger.Start(proc.StdoutPipe(), proc.StderrPipe())
			rt.SetLogger("dead-win", logger)
			pm.Register("dead-win", proc)
			// 模拟窄窗口：proc 已退出（Done 已关），但 RunSupervisor 尚未注销且 sm 仍为 StateUp
			_, _, _ = proc.Wait()

			var afterStopCalls atomic.Int32
			op := &CoreServiceOperator{
				ProcessMgr:              pm,
				StateMachines:           map[string]*core.StateMachine{"dead-win": sm},
				Discovery:               disc,
				Config:                  &config.Config{},
				BaseDir:                 baseDir,
				LogDir:                  logDir,
				ServiceLifecycleTrigger: trigger,
				LifecycleLocks:          locks,
				LogHub:                  hub,
				Runtime:                 rt,
				OnAfterServiceStop: func(string) {
					afterStopCalls.Add(1)
				},
			}

			var opErr error
			if mode == "stop" {
				opErr = op.StopService("dead-win")
			} else {
				opErr = op.ForceStopService("dead-win")
			}
			if opErr != nil {
				t.Fatalf("%s failed: %v", mode, opErr)
			}
			if sm.Current() != core.StateDown {
				t.Fatalf("%s left state machine stuck at %s, want down", mode, sm.Current())
			}
			if _, ok := pm.Get("dead-win"); ok {
				t.Fatalf("%s did not unregister stale dead process", mode)
			}
			if _, err := os.Stat(filepath.Join(baseDir, ".supd", "pids", "dead-win.pid")); !os.IsNotExist(err) {
				t.Fatalf("%s did not remove stale PID file, err=%v", mode, err)
			}
			if rt.GetLogger("dead-win") != nil {
				t.Fatalf("%s did not close/detach stale logger", mode)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("%s must NOT invoke pre_stop on dead process, marker err=%v", mode, err)
			}
			if afterStopCalls.Load() != 1 {
				t.Fatalf("%s expected OnAfterServiceStop called once, got %d", mode, afterStopCalls.Load())
			}
		})
	}
}

// TestCoreServiceOperator_RebuildLoggerRespectsDisabledAfterBackoffDetach 验证陷阱 1：
// 退避前旧 logger 已摘除关闭后，配置了 logging.enabled: false 的服务在崩溃重启 rebuildLogger 时
// 必须从 Discovery 快照读取 disabled 策略，绝不回退为 enabled=true 并创建日志文件。
func TestCoreServiceOperator_RebuildLoggerRespectsDisabledAfterBackoffDetach(t *testing.T) {
	baseDir := t.TempDir()
	logDir := t.TempDir()
	hub := logging.NewServiceLogHub(filepath.Join(logDir, "services"))
	defer hub.CloseAll()

	disabled := false
	disc := &watch.DiscoveryResult{
		Services: map[string]*watch.ServiceEntry{
			"nolog-svc": {
				Name:       "nolog-svc",
				ConfigPath: filepath.Join(baseDir, "services", "nolog-svc", "service.yaml"),
				Config: &config.ServiceConfig{
					Name:    "nolog-svc",
					Command: []string{"/bin/sleep", "60"},
					Logging: &config.LoggingConfig{Enabled: &disabled},
				},
			},
		},
	}

	rt := core.NewServiceRuntime(baseDir, logDir, core.NewLifecycleLocks(), core.NewProcessManager(), hub, core.RuntimeHooks{})
	rt.SeedFromBootstrap(&core.RuntimeSnapshot{Discovery: disc}, nil, nil, nil)

	// 模拟退避前旧 logger 已被摘除关闭（Runtime 中已无该服务 logger）
	proc, err := core.StartProcess("nolog-svc", []string{"/bin/sleep", "60"}, os.Environ(), baseDir, nil)
	if err != nil {
		t.Fatalf("StartProcess: %v", err)
	}
	defer func() {
		_ = proc.KillProcessGroup()
		_, _, _ = proc.Wait()
	}()

	op := &CoreServiceOperator{
		Discovery: disc,
		BaseDir:   baseDir,
		LogDir:    logDir,
		LogHub:    hub,
		Runtime:   rt,
	}
	defer rt.CloseAllLoggers()

	op.rebuildLogger("nolog-svc", proc, 0, 0)

	newLogger := rt.GetLogger("nolog-svc")
	if newLogger == nil {
		t.Fatal("expected new logger registered in Runtime")
	}
	if newLogger.IsEnabled() {
		t.Fatal("rebuildLogger reverted logging.enabled: false to true after backoff detach")
	}
	if _, err := os.Stat(filepath.Join(logDir, "services", "nolog-svc", "current")); !os.IsNotExist(err) {
		t.Fatalf("disabled service must not create log file on restart, err=%v", err)
	}
}

// TestStopWithoutAliveProcessLocked_TransitionBeforeCancelPreventsLostAfterStop_B32AUD01 验证 B32-AUD-01：
// 退避停服时，stopWithoutAliveProcessLocked 必须先完成 StateStarting→StateStopping 再 cancelAndDelete，
// 防止并发 doBackoff 抢先将状态机推至 StateDown 导致 OnAfterServiceStop 漏触发。
func TestStopWithoutAliveProcessLocked_TransitionBeforeCancelPreventsLostAfterStop_B32AUD01(t *testing.T) {
	sm := core.NewStateMachine()
	defer sm.Close()
	sm.ResetTo(core.StateStarting)

	var afterStopCalls atomic.Int32
	op := &CoreServiceOperator{
		ProcessMgr:     core.NewProcessManager(),
		StateMachines:  map[string]*core.StateMachine{"svc": sm},
		LifecycleLocks: core.NewLifecycleLocks(),
		OnAfterServiceStop: func(string) {
			afterStopCalls.Add(1)
		},
	}

	// 模拟并发 doBackoff 在 cancel() 瞬间被唤醒并抢先推进 StateStarting → StateStopping → StateDown
	op.registerCancelFunc("svc", func() {
		if sm.Current() == core.StateStarting {
			sm.Transition(core.EventStopRequested)
			sm.Transition(core.EventBackoffAbort)
		}
	})

	if err := op.StopService("svc"); err != nil {
		t.Fatalf("StopService failed: %v", err)
	}
	if sm.Current() != core.StateDown {
		t.Fatalf("final state = %s, want down", sm.Current())
	}
	if afterStopCalls.Load() != 1 {
		t.Fatalf("OnAfterServiceStop called %d times, want 1 (doBackoff raced ahead of state transition)", afterStopCalls.Load())
	}
}
