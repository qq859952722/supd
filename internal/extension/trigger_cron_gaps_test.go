package extension

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/watch"
)

// TestResolveScheduleActionID 解析 on_schedule 的 actionID 回退规则
func TestResolveScheduleActionID(t *testing.T) {
	meta := &config.ExtensionMeta{
		Actions: []config.Action{{ID: "run"}, {ID: "check"}},
	}
	if got := resolveScheduleActionID(meta, "check"); got != "check" {
		t.Errorf("explicit action: want check, got %s", got)
	}
	if got := resolveScheduleActionID(meta, ""); got != "run" {
		t.Errorf("empty action: want first action run, got %s", got)
	}

	// 无 actions 的 meta：返回默认 "run"
	empty := &config.ExtensionMeta{}
	if got := resolveScheduleActionID(empty, ""); got != "run" {
		t.Errorf("no actions: want default run, got %s", got)
	}
	// 显式指定的 action 即使无对应 actions 也原样返回（校验在 RegisterSchedule 做）
	if got := resolveScheduleActionID(empty, "custom"); got != "custom" {
		t.Errorf("explicit custom: want custom, got %s", got)
	}
}

// TestCronTrigger_ClearRetryState 验证清理重试计数
func TestCronTrigger_ClearRetryState(t *testing.T) {
	disp := NewDispatcher(nil, "", "", 0)
	sched := NewCronScheduler(disp)
	ct := NewCronTrigger(sched)

	ct.retryAttempts["ext:run"] = 5
	ct.ClearRetryState()

	if ct.GetRetryAttempts("ext", "run") != 0 {
		t.Error("expected retry attempts cleared to 0")
	}
}

// TestCronTrigger_HandleResult_Nil 验证 nil 结果安全返回
func TestCronTrigger_HandleResult_Nil(t *testing.T) {
	disp := NewDispatcher(nil, "", "", 0)
	sched := NewCronScheduler(disp)
	ct := NewCronTrigger(sched)

	ct.HandleResult(context.Background(), nil, &RetryConfig{MaxRetries: 3}, &watch.DiscoveryResult{})
	// 无 panic 即通过
}

// TestCronTrigger_HandleResult_SchedulesRetry 验证 ShouldRetry 为真时调度重试 goroutine
// 使用超大 IntervalMinutes，重试 goroutine 在测试期间不会真正触发执行（安全）
func TestCronTrigger_HandleResult_SchedulesRetry(t *testing.T) {
	disp := NewDispatcher(nil, "", "", 0)
	sched := NewCronScheduler(disp)
	ct := NewCronTrigger(sched)

	disc := &watch.DiscoveryResult{}
	retry := &RetryConfig{MaxRetries: 3, IntervalMinutes: 100000}
	res := &RunResult{ExtensionName: "ext", ActionID: "run", State: TaskFailed}

	ct.HandleResult(context.Background(), res, retry, disc)

	// ShouldRetry 返回 true → 重试计数 +1（调度了一个沉睡中的 goroutine）
	if got := ct.GetRetryAttempts("ext", "run"); got != 1 {
		t.Fatalf("expected 1 scheduled retry attempt, got %d", got)
	}
}

// TestCronTrigger_HandleResultForSchedule_ResetsAndIsolates_A05_01 验证 A-05-01 / A-05-03：
// 同一扩展的两个 schedule 重试预算相互独立，且某 schedule 成功后重置其计数不影响另一 schedule。
func TestCronTrigger_HandleResultForSchedule_ResetsAndIsolates_A05_01(t *testing.T) {
	disp := NewDispatcher(nil, "", "", 0)
	sched := NewCronScheduler(disp)
	ct := NewCronTrigger(sched)
	defer ct.ClearRetryState()

	disc := &watch.DiscoveryResult{}
	retry := &RetryConfig{MaxRetries: 3, IntervalMinutes: 100000}
	failRes := &RunResult{ExtensionName: "ext", ActionID: "run", State: TaskFailed}
	okRes := &RunResult{ExtensionName: "ext", ActionID: "run", State: TaskSuccess}

	ct.HandleResultForSchedule(context.Background(), "*/5 * * * *", failRes, retry, disc)
	ct.HandleResultForSchedule(context.Background(), "0 * * * *", failRes, retry, disc)

	k1 := cronJobKey("", "ext", "run") + "@*/5 * * * *"
	k2 := cronJobKey("", "ext", "run") + "@0 * * * *"
	ct.mu.Lock()
	a1, a2 := ct.retryAttempts[k1], ct.retryAttempts[k2]
	ct.mu.Unlock()
	if a1 != 1 || a2 != 1 {
		t.Fatalf("expected isolated counts (1, 1), got (%d, %d)", a1, a2)
	}

	// schedule 1 成功 → 仅重置 k1
	ct.HandleResultForSchedule(context.Background(), "*/5 * * * *", okRes, retry, disc)
	ct.mu.Lock()
	a1, a2 = ct.retryAttempts[k1], ct.retryAttempts[k2]
	ct.mu.Unlock()
	if a1 != 0 || a2 != 1 {
		t.Fatalf("expected (0, 1) after schedule 1 success, got (%d, %d)", a1, a2)
	}
}

// TestCronTrigger_UnregisterScheduleCleansScheduleKeys_A0501 验证 A-05-01：
// UnregisterSchedule 必须同时清除裸键与所有 @schedule 维度重试计数，避免残留泄漏。
func TestCronTrigger_UnregisterScheduleCleansScheduleKeys_A0501(t *testing.T) {
	disp := NewDispatcher(nil, "", "", 0)
	sched := NewCronScheduler(disp)
	ct := NewCronTrigger(sched)
	defer ct.ClearRetryState()

	meta := &config.ExtensionMeta{
		Name:    "demo",
		Version: "1.0.0",
		Entry:   "run.sh",
		Actions: []config.Action{{ID: "run", Label: "Run"}},
		Triggers: config.Triggers{
			OnSchedule: []config.TriggerSchedule{
				{Cron: "*/5 * * * *", Action: "run"},
				{Cron: "0 * * * *", Action: "run"},
			},
		},
	}
	extEntry := &watch.ExtensionEntry{
		Name:        "demo",
		ServiceName: "web",
		Meta:        meta,
	}

	base := cronJobKey("web", "demo", "run")
	k1 := base + "@*/5 * * * *"
	k2 := base + "@0 * * * *"
	ct.mu.Lock()
	ct.retryAttempts[base] = 1
	ct.retryAttempts[k1] = 2
	ct.retryAttempts[k2] = 1
	ct.mu.Unlock()

	ct.UnregisterSchedule(extEntry)

	ct.mu.Lock()
	gotBase, got1, got2 := ct.retryAttempts[base], ct.retryAttempts[k1], ct.retryAttempts[k2]
	ct.mu.Unlock()
	if gotBase != 0 || got1 != 0 || got2 != 0 {
		t.Fatalf("UnregisterSchedule leaked retryAttempts: base=%d k1=%d k2=%d, want 0/0/0", gotBase, got1, got2)
	}
}

func setupCronRetryTestHarness(t *testing.T, extName, scriptBody string) (*CronTrigger, *TaskManager, *watch.DiscoveryResult) {
	t.Helper()
	baseDir := t.TempDir()
	logDir := t.TempDir()
	extDir := filepath.Join(baseDir, "extensions", extName)
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "run.sh"), []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}
	meta := &config.ExtensionMeta{
		Name:        extName,
		Version:     "1.0.0",
		Entry:       "run.sh",
		Concurrency: "parallel",
		Actions:     []config.Action{{ID: "run", Label: "Run"}},
	}
	config.SetExtensionDefaults(meta)
	disc := &watch.DiscoveryResult{
		GlobalExts: map[string]*watch.ExtensionEntry{
			extName: {Name: extName, ConfigPath: filepath.Join(extDir, "meta.yaml"), Meta: meta},
		},
	}

	exec := NewExecutor(logDir, baseDir)
	disp := NewDispatcher(exec, baseDir, logDir, 60)
	tm := NewTaskManager(7 * 24 * 3600)
	sched := NewCronScheduler(disp)
	sched.SetTaskManager(tm)
	ct := NewCronTrigger(sched)
	ct.retryDelayFn = func(_ *RetryConfig) time.Duration { return 5 * time.Millisecond }
	sched.SetCronTrigger(ct)
	t.Cleanup(func() { ct.ClearRetryState() })
	return ct, tm, disc
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", desc)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestCronTrigger_ScheduleRetryChainRespectsMaxRetries_A0501 验证 A-05-01：
// 带 schedule 的失败重试链在 max_retries=2 时严格重试恰好 2 次（RetryAttempt=[1, 2]，绝非 [1, 1, 2]），
// 耗尽后自动清理 @schedule 键与裸键。
func TestCronTrigger_ScheduleRetryChainRespectsMaxRetries_A0501(t *testing.T) {
	ct, tm, disc := setupCronRetryTestHarness(t, "fail-ext", "#!/bin/sh\nexit 1\n")

	const schedExpr = "*/5 * * * *"
	retryCfg := &RetryConfig{MaxRetries: 2, IntervalMinutes: 1}
	initialFail := &RunResult{
		RunID:         "init-fail-1",
		ExtensionName: "fail-ext",
		ActionID:      "run",
		State:         TaskFailed,
	}

	ct.HandleResultForSchedule(context.Background(), schedExpr, initialFail, retryCfg, disc)

	waitForCondition(t, 3*time.Second, "retry chain exhausted and count cleared", func() bool {
		runs := tm.ListRuns(RunFilter{ExtensionName: "fail-ext"})
		return len(runs) >= 2 && ct.GetRetryAttemptsForSchedule("", "fail-ext", "run", schedExpr) == 0
	})
	// 短暂观察确保不会再调度第 3 次（max_retries+1 回归）
	time.Sleep(100 * time.Millisecond)

	runs := tm.ListRuns(RunFilter{ExtensionName: "fail-ext"})
	if len(runs) != 2 {
		t.Fatalf("expected exactly 2 retries for max_retries=2, got %d runs", len(runs))
	}
	attempts := make([]int, 0, len(runs))
	for _, r := range runs {
		attempts = append(attempts, r.RetryAttempt)
	}
	sort.Ints(attempts)
	if !reflect.DeepEqual(attempts, []int{1, 2}) {
		t.Fatalf("RetryAttempt sequence = %v, want [1 2]", attempts)
	}
	if got := ct.GetRetryAttemptsForSchedule("", "fail-ext", "run", schedExpr); got != 0 {
		t.Fatalf("expected @schedule retryAttempts cleared to 0, got %d", got)
	}
	if got := ct.GetRetryAttempts("fail-ext", "run"); got != 0 {
		t.Fatalf("expected bare retryAttempts to remain 0, got %d", got)
	}
}

// TestCronTrigger_ScheduleRetrySuccessResetsCount_A0501 验证 A-05-01：
// 第 1 次重试成功后必须归零原 @schedule 重试计数；下次新失败从 attempt=1 重新起步。
func TestCronTrigger_ScheduleRetrySuccessResetsCount_A0501(t *testing.T) {
	flagFile := filepath.Join(t.TempDir(), "succeed-once")
	// 首次重试（flagFile 不存在）时创建 flagFile 并返回 0（成功）；再次调用直接返回 0
	script := "#!/bin/sh\ntouch '" + flagFile + "'\nexit 0\n"
	ct, tm, disc := setupCronRetryTestHarness(t, "ok-ext", script)

	const schedExpr = "*/5 * * * *"
	retryCfg := &RetryConfig{MaxRetries: 2, IntervalMinutes: 1}
	initialFail := &RunResult{
		RunID:         "init-fail-ok",
		ExtensionName: "ok-ext",
		ActionID:      "run",
		State:         TaskFailed,
	}

	ct.HandleResultForSchedule(context.Background(), schedExpr, initialFail, retryCfg, disc)

	waitForCondition(t, 3*time.Second, "first retry success and count reset", func() bool {
		runs := tm.ListRuns(RunFilter{ExtensionName: "ok-ext"})
		return len(runs) >= 1 && runs[0].State == TaskSuccess && ct.GetRetryAttemptsForSchedule("", "ok-ext", "run", schedExpr) == 0
	})
	if got := ct.GetRetryAttemptsForSchedule("", "ok-ext", "run", schedExpr); got != 0 {
		t.Fatalf("after successful retry, @schedule retryAttempts = %d, want 0", got)
	}

	// 换用大间隔验证再次喂入失败时，计数从 1 重新起步而非跳到 2
	ct.mu.Lock()
	ct.retryDelayFn = func(_ *RetryConfig) time.Duration { return time.Hour }
	ct.mu.Unlock()
	ct.HandleResultForSchedule(context.Background(), schedExpr, initialFail, retryCfg, disc)
	if got := ct.GetRetryAttemptsForSchedule("", "ok-ext", "run", schedExpr); got != 1 {
		t.Fatalf("new failure after previous retry success should start at attempt 1, got %d", got)
	}
}

// TestCronTrigger_MultiScheduleRetryChainIsolation_A0501 验证 A-05-01：
// 同一 (ext, action) 两条不同 schedule 并发失败时各自独立重试 max_retries=2 次（合计 4 次），不互相串扰。
func TestCronTrigger_MultiScheduleRetryChainIsolation_A0501(t *testing.T) {
	ct, tm, disc := setupCronRetryTestHarness(t, "multi-ext", "#!/bin/sh\nexit 1\n")

	const s1 = "*/5 * * * *"
	const s2 = "0 * * * *"
	retryCfg := &RetryConfig{MaxRetries: 2, IntervalMinutes: 1}
	fail1 := &RunResult{RunID: "f1", ExtensionName: "multi-ext", ActionID: "run", State: TaskFailed}
	fail2 := &RunResult{RunID: "f2", ExtensionName: "multi-ext", ActionID: "run", State: TaskFailed}

	ct.HandleResultForSchedule(context.Background(), s1, fail1, retryCfg, disc)
	ct.HandleResultForSchedule(context.Background(), s2, fail2, retryCfg, disc)

	waitForCondition(t, 4*time.Second, "both schedules finish 2 retries each", func() bool {
		runs := tm.ListRuns(RunFilter{ExtensionName: "multi-ext"})
		return len(runs) >= 4 &&
			ct.GetRetryAttemptsForSchedule("", "multi-ext", "run", s1) == 0 &&
			ct.GetRetryAttemptsForSchedule("", "multi-ext", "run", s2) == 0
	})
	time.Sleep(100 * time.Millisecond)

	runs := tm.ListRuns(RunFilter{ExtensionName: "multi-ext"})
	if len(runs) != 4 {
		t.Fatalf("expected 4 total retries across 2 schedules (2 each), got %d", len(runs))
	}
	attempts := make([]int, 0, len(runs))
	for _, r := range runs {
		attempts = append(attempts, r.RetryAttempt)
	}
	sort.Ints(attempts)
	if !reflect.DeepEqual(attempts, []int{1, 1, 2, 2}) {
		t.Fatalf("RetryAttempt sequence across 2 schedules = %v, want [1 1 2 2]", attempts)
	}
}

// TestCronTrigger_ClearRetryStatePreventsStaleRetryResurrection_A0501 验证 A-05-01 世代防复活：
// 1) 在途 executeRetry 运行期间调用 ClearRetryState() 后，旧重试返回失败不得在新世代复活僵尸重试链；
// 2) 旧世代（expectedGen 过期）返回成功不得误清热重载后新世代的 retryAttempts 计数。
func TestCronTrigger_ClearRetryStatePreventsStaleRetryResurrection_A0501(t *testing.T) {
	entered := filepath.Join(t.TempDir(), "entered")
	release := filepath.Join(t.TempDir(), "release")
	script := "#!/bin/sh\n" +
		"touch '" + entered + "'\n" +
		"i=0\n" +
		"while [ ! -f '" + release + "' ] && [ $i -lt 250 ]; do\n" +
		"  sleep 0.02\n" +
		"  i=$((i+1))\n" +
		"done\n" +
		"exit 1\n"
	ct, tm, disc := setupCronRetryTestHarness(t, "stale-ext", script)

	const schedExpr = "*/5 * * * *"
	retryCfg := &RetryConfig{MaxRetries: 3, IntervalMinutes: 1}
	initialFail := &RunResult{RunID: "init-stale", ExtensionName: "stale-ext", ActionID: "run", State: TaskFailed}

	ct.mu.Lock()
	oldGen := ct.retryGen
	ct.mu.Unlock()

	ct.HandleResultForSchedule(context.Background(), schedExpr, initialFail, retryCfg, disc)
	waitForCondition(t, 3*time.Second, "stale retry script entered", func() bool {
		_, err := os.Stat(entered)
		return err == nil
	})

	// 模拟热重载：ClearRetryState 递增 retryGen 并取消旧 retryCtx，同时在新世代写入 retryAttempts=1
	ct.ClearRetryState()
	ct.mu.Lock()
	ct.retryAttempts[cronRetryKey("", "stale-ext", "run", schedExpr)] = 1
	ct.mu.Unlock()

	// 放行旧脚本退出并等待短暂窗口，验证旧失败不会复活新重试、也不破坏新世代计数
	_ = os.WriteFile(release, []byte("go"), 0o644)
	time.Sleep(150 * time.Millisecond)

	if got := ct.GetRetryAttemptsForSchedule("", "stale-ext", "run", schedExpr); got != 1 {
		t.Fatalf("new generation retryAttempts = %d, want preserved 1", got)
	}
	runsAfterClear := len(tm.ListRuns(RunFilter{ExtensionName: "stale-ext"}))

	// 即使旧世代以未取消的 ctx 直接回调 handleResultForSchedule（模拟取消前一瞬已退出），
	// retryGen 世代校验也必须拦截：① 旧失败不续调；② 旧成功不误清新世代计数。
	ct.handleResultForSchedule(context.Background(), schedExpr, &RunResult{
		ExtensionName: "stale-ext", ActionID: "run", State: TaskFailed,
	}, retryCfg, disc, true, oldGen)
	ct.handleResultForSchedule(context.Background(), schedExpr, &RunResult{
		ExtensionName: "stale-ext", ActionID: "run", State: TaskSuccess,
	}, retryCfg, disc, true, oldGen)
	time.Sleep(80 * time.Millisecond)

	if got := ct.GetRetryAttemptsForSchedule("", "stale-ext", "run", schedExpr); got != 1 {
		t.Fatalf("stale generation callback corrupted new gen retryAttempts: got %d, want 1", got)
	}
	if gotRuns := len(tm.ListRuns(RunFilter{ExtensionName: "stale-ext"})); gotRuns != runsAfterClear {
		t.Fatalf("stale generation resurrected retry chain: runs grew from %d to %d", runsAfterClear, gotRuns)
	}
}

// TestCronScheduler_FirstRunJobFuncRespectsRetryGenAfterClearAllJobs_A0501 验证首次 cron jobFunc 在途遇热重载：
// ClearAllJobs() 后旧 jobFunc 结束返回失败，不得携旧 discovery 在新世代调度僵尸重试。
func TestCronScheduler_FirstRunJobFuncRespectsRetryGenAfterClearAllJobs_A0501(t *testing.T) {
	entered := filepath.Join(t.TempDir(), "entered")
	release := filepath.Join(t.TempDir(), "release")
	script := "#!/bin/sh\n" +
		"touch '" + entered + "'\n" +
		"i=0\n" +
		"while [ ! -f '" + release + "' ] && [ $i -lt 250 ]; do\n" +
		"  sleep 0.02\n" +
		"  i=$((i+1))\n" +
		"done\n" +
		"exit 1\n"
	ct, tm, disc := setupCronRetryTestHarness(t, "first-stale", script)

	const schedExpr = "*/5 * * * *"
	retryCfg := &RetryConfig{MaxRetries: 2, IntervalMinutes: 1}
	if err := ct.scheduler.AddJobForService("", "first-stale", "run", schedExpr, retryCfg, disc); err != nil {
		t.Fatalf("AddJobForService failed: %v", err)
	}
	entries := ct.scheduler.cron.Entries()
	if len(entries) != 1 {
		t.Fatalf("expected 1 cron entry, got %d", len(entries))
	}

	jobDone := make(chan struct{})
	go func() {
		defer close(jobDone)
		entries[0].Job.Run()
	}()

	waitForCondition(t, 3*time.Second, "first-run cron jobFunc entered", func() bool {
		_, err := os.Stat(entered)
		return err == nil
	})

	// 模拟热重载：ClearAllJobs 清除旧任务并触发 ClearRetryState (retryGen++)
	ct.scheduler.ClearAllJobs()

	// 放行旧 jobFunc 使其以失败结束
	if err := os.WriteFile(release, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case <-jobDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for stale first-run jobFunc to exit")
	}

	// 短暂等待确认不会在新世代触发重试执行
	time.Sleep(100 * time.Millisecond)
	if got := ct.GetRetryAttemptsForSchedule("", "first-stale", "run", schedExpr); got != 0 {
		t.Fatalf("stale first-run jobFunc scheduled retry in new generation: retryAttempts=%d, want 0", got)
	}
	if runs := tm.ListRuns(RunFilter{ExtensionName: "first-stale"}); len(runs) != 1 {
		t.Fatalf("stale first-run jobFunc resurrected retry chain: got %d runs, want 1 (initial run only)", len(runs))
	}
}
