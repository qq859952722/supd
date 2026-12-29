package core

import (
	"context"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/identity"
	"github.com/supdorg/supd/internal/watch"
)

func TestServiceRuntime_CommitSnapshot_NoDoubleCleanupDuringUnload(t *testing.T) {
	var unloadCalls atomic.Int32
	rt := NewServiceRuntime("", "", nil, nil, nil, RuntimeHooks{
		OnServiceUnloaded: func(name string) {
			unloadCalls.Add(1)
		},
	})
	sm := NewStateMachine()
	sm.SetName("victim")
	// 模拟异步卸载刚开始、状态已被置为 down 但 rt.unloading["victim"] 尚未删除
	rt.stateMu.Lock()
	rt.stateMachines["victim"] = sm
	rt.restartEngines["victim"] = BuildRestartEngine(&config.Config{}, nil)
	rt.unloading["victim"] = true
	rt.stateMu.Unlock()

	rt.CommitSnapshot(&RuntimeSnapshot{
		Config:    &config.Config{},
		Discovery: &watch.DiscoveryResult{Services: map[string]*watch.ServiceEntry{}},
	})

	if got := unloadCalls.Load(); got != 0 {
		t.Fatalf("expected 0 OnServiceUnloaded calls while unloading[victim]==true, got %d", got)
	}
	rt.stateMu.RLock()
	_, stillThere := rt.stateMachines["victim"]
	rt.stateMu.RUnlock()
	if !stillThere {
		t.Fatal("expected CommitSnapshot not to delete victim SM while unloading[victim]==true")
	}
	sm.Close()
}

func TestHandleProcessExit_CallsRecordDeathHistory(t *testing.T) {
	sm := NewStateMachine()
	sm.SetName("crasher")
	sm.Transition(EventDependsReady)
	sm.Transition(EventProcessStarted)

	var called atomic.Bool
	var gotPID, gotCode int
	var gotDur int64
	proc := &Process{pid: 4321, startTime: time.Now().Add(-2 * time.Second)}
	cb := SupervisorCallbacks{
		RecordDeathHistory: func(name string, pid int, exitCode int, duration int64) {
			called.Store(true)
			gotPID = pid
			gotCode = exitCode
			gotDur = duration
		},
	}
	handleProcessExit(context.Background(), "crasher", 1, true, syscall.SIGSEGV, sm, BuildRestartEngine(&config.Config{}, nil), proc, cb)
	if !called.Load() {
		t.Fatal("expected RecordDeathHistory to be called on unexpected signaled exit")
	}
	if gotPID != 4321 || gotCode != 1 {
		t.Fatalf("unexpected RecordDeathHistory args: pid=%d exitCode=%d", gotPID, gotCode)
	}
	if gotDur < 1 || gotDur > 10 {
		t.Fatalf("expected duration in seconds (around 2s), got %d (possible ms/s unit bug)", gotDur)
	}
	sm.Close()
}

type captureEventPublisher struct {
	events []map[string]any
}

func (c *captureEventPublisher) Publish(eventType string, data any) {
	cp := map[string]any{"_type": eventType}
	if details, ok := data.(map[string]any); ok {
		for k, v := range details {
			cp[k] = v
		}
	}
	c.events = append(c.events, cp)
}

func TestServiceRuntime_CommitSnapshotNewServicePublishesEventsWithPID(t *testing.T) {
	pub := &captureEventPublisher{}
	pm := NewProcessManager()
	pm.Register("hot-svc", &Process{pid: 8899})
	rt := NewServiceRuntime(t.TempDir(), t.TempDir(), nil, pm, nil, RuntimeHooks{
		OnPublishEvent: pub,
	})
	rt.CommitSnapshot(&RuntimeSnapshot{
		Config: &config.Config{},
		Discovery: &watch.DiscoveryResult{
			Services: map[string]*watch.ServiceEntry{
				"hot-svc": {Name: "hot-svc", Config: &config.ServiceConfig{Name: "hot-svc"}},
			},
		},
	})
	sm, ok := rt.GetStateMachine("hot-svc")
	if !ok || sm == nil {
		t.Fatal("expected CommitSnapshot to create SM for hot-svc")
	}
	defer sm.Close()
	sm.Transition(EventDependsReady)
	if len(pub.events) == 0 {
		t.Fatal("expected hot-reloaded service SM to publish service_state event")
	}
	ev := pub.events[0]
	if ev["_type"] != "service_state" || ev["from"] != "pending" || ev["to"] != "starting" || ev["pid"] != 8899 {
		t.Fatalf("unexpected service_state payload: %+v", ev)
	}
}

type stubHistoryRecorder struct {
	stops []string
}

func (s *stubHistoryRecorder) RecordStart(name string, pid int) {}
func (s *stubHistoryRecorder) RecordStop(name string, pid int, exitCode int, duration int64, reason string) {
	s.stops = append(s.stops, name+":"+reason)
}
func (s *stubHistoryRecorder) RecordDeath(name string, pid int, exitCode int, duration int64) {}

func TestShutdownCoordinator_DelegatesToRuntimeStopServiceLocked(t *testing.T) {
	pm := NewProcessManager()
	rt := NewServiceRuntime(t.TempDir(), t.TempDir(), nil, pm, nil, RuntimeHooks{})
	hist := &stubHistoryRecorder{}
	rt.History = hist

	proc, err := StartServiceProcess("svc-a", []string{"/bin/sleep", "30"}, nil, t.TempDir(), identity.CredentialSpec{}, "")
	if err != nil {
		t.Fatalf("StartServiceProcess failed: %v", err)
	}
	pm.Register("svc-a", proc)

	sm := NewStateMachine()
	defer sm.Close()
	sm.Transition(EventDependsReady)
	sm.Transition(EventProcessStarted)

	var canceled atomic.Bool
	rt.SeedFromBootstrap(
		&RuntimeSnapshot{Config: &config.Config{}, Discovery: &watch.DiscoveryResult{Services: map[string]*watch.ServiceEntry{}}},
		map[string]*StateMachine{"svc-a": sm},
		nil,
		map[string]context.CancelFunc{"svc-a": func() { canceled.Store(true) }},
	)
	sc := NewShutdownCoordinator(pm, nil, rt.StateMachinesMap(), nil, 5)
	sc.SetRuntime(rt)
	sc.SetLifecycleLockAcquirer(rt.LifecycleLocks.Lock)

	if err := sc.stopSingleService(context.Background(), "svc-a"); err != nil {
		t.Fatalf("stopSingleService failed: %v", err)
	}
	if !canceled.Load() {
		t.Fatal("expected ShutdownCoordinator to cancel runtime supervisor ctx via StopServiceLocked")
	}
	if sm.Current() != StateDown {
		t.Fatalf("expected svc-a state down after shutdown, got %s", sm.Current())
	}
	if len(hist.stops) != 1 || hist.stops[0] != "svc-a:shutdown" {
		t.Fatalf("expected shutdown history recorded [svc-a:shutdown], got %v", hist.stops)
	}
}

func TestDoRestartProcess_RegistersNewPIDBeforeProcessStartedEvent(t *testing.T) {
	pm := NewProcessManager()
	// 预先模拟上一次崩溃的旧进程 PID，确保 starting→up 事件不会发布旧 PID
	pm.Register("restarted-svc", &Process{pid: 999999})

	pub := &captureEventPublisher{}
	sm := NewStateMachine()
	defer sm.Close()
	sm.SetName("restarted-svc")
	sm.SetPublisher(pub)
	sm.SetPIDProvider(func() int {
		if p, ok := pm.Get("restarted-svc"); ok && p != nil {
			return p.PID()
		}
		return 0
	})
	sm.Transition(EventDependsReady)

	dir := t.TempDir()
	entry := &watch.ServiceEntry{
		Name:       "restarted-svc",
		ConfigPath: dir + "/service.yaml",
		Config: &config.ServiceConfig{
			Name:    "restarted-svc",
			Command: []string{"/bin/sleep", "30"},
		},
	}
	proc, _, ok := doRestartProcess("restarted-svc", entry, sm, BuildRestartEngine(&config.Config{}, entry.Config), SupervisorCallbacks{
		RegisterProcess:   pm.Register,
		UnregisterProcess: pm.UnregisterIfMatch,
	}, nil)
	if !ok || proc == nil {
		t.Fatal("expected doRestartProcess to succeed")
	}
	defer func() {
		_ = proc.KillProcessGroup()
		DrainProcessPipes(proc)
		_, _, _ = proc.Wait()
	}()

	var foundUp bool
	for _, ev := range pub.events {
		if ev["_type"] == "service_state" && ev["to"] == "up" {
			foundUp = true
			if ev["pid"] != proc.PID() {
				t.Fatalf("expected service_state(to=up) pid=%d (new proc), got %v", proc.PID(), ev["pid"])
			}
		}
	}
	if !foundUp {
		t.Fatalf("expected service_state(to=up) event, got %+v", pub.events)
	}
}

func TestShutdownCoordinator_RecoversExecutePanic(t *testing.T) {
	sc := NewShutdownCoordinator(NewProcessManager(), nil, nil, nil, 5)
	sc.SetPreShutdownHook(func(ctx context.Context) error {
		panic("boom in pre_shutdown")
	})
	err := sc.GracefulShutdown(context.Background())
	if err == nil {
		t.Fatal("expected error from recovered panic in executeShutdown")
	}
}
