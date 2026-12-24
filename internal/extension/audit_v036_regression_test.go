package extension

import (
	"testing"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/watch"
)

// TestExtensionMeta_IsEnabledConsistency 验证 A-03-003 根治：
// meta.Enabled == nil 在 RunGateway、CronTrigger.RegisterSchedule、dispatcher 中均视为启用。
func TestExtensionMeta_IsEnabledConsistency(t *testing.T) {
	entry := &watch.ExtensionEntry{
		Name: "nil-enabled-ext",
		Meta: &config.ExtensionMeta{
			Name:    "nil-enabled-ext",
			Enabled: nil,
			Actions: []config.Action{{ID: "run"}},
			Triggers: config.Triggers{
				OnSchedule: []config.TriggerSchedule{{Cron: "* * * * *", Action: "run"}},
			},
		},
	}

	if !entry.Meta.IsEnabled() {
		t.Fatal("expected IsEnabled()==true when Enabled==nil")
	}

	ct := NewCronTrigger(NewCronScheduler(nil))
	if err := ct.RegisterSchedule(entry, &watch.DiscoveryResult{}); err != nil {
		t.Fatalf("RegisterSchedule failed: %v", err)
	}
	if !ct.scheduler.HasJob("nil-enabled-ext", "run") {
		t.Fatal("expected CronTrigger.RegisterSchedule to register job when Enabled==nil")
	}

	gw := NewRunGateway(NewDispatcher(NewExecutor(t.TempDir(), t.TempDir()), t.TempDir(), t.TempDir(), 60), nil, &watch.DiscoveryResult{
		GlobalExts: map[string]*watch.ExtensionEntry{"nil-enabled-ext": entry},
	})
	_, err := gw.SubmitRun(RunSpec{ExtensionName: "nil-enabled-ext", ActionID: "run"}, "is-enabled-probe")
	if err != nil && err.Error() == "extension nil-enabled-ext is disabled" {
		t.Fatalf("RunGateway.SubmitRun treated Enabled==nil as disabled: %v", err)
	}
}

// TestCronTrigger_RetryAttemptsScoped 验证 A-05-002 根治：
// 全局扩展的重试计数不会泄漏到同名服务级扩展。
func TestCronTrigger_RetryAttemptsScoped(t *testing.T) {
	ct := NewCronTrigger(NewCronScheduler(nil))
	ct.mu.Lock()
	ct.retryAttempts[cronJobKey("", "my-ext", "run")] = 3
	ct.mu.Unlock()

	if got := ct.GetRetryAttemptsForService("svc-a", "my-ext", "run"); got != 0 {
		t.Fatalf("GetRetryAttemptsForService(svc-a, my-ext, run) = %d, want 0", got)
	}
	if got := ct.GetRetryAttemptsForService("", "my-ext", "run"); got != 3 {
		t.Fatalf("GetRetryAttemptsForService('', my-ext, run) = %d, want 3", got)
	}
}
