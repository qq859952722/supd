package api

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/extension"
	"github.com/supdorg/supd/internal/watch"
)

// TestStartService_PreservesConcurrentReloadPendingChange_A0602 端到端验证 A-06-02：
// 服务基于旧 Discovery(v1) 启动期间（OnPreStart 阻塞窗口），并发热重载提交了该服务的新 PendingChange(v2) 并发布新 Discovery(v2)：
//   1. v1 启动完成尾部不得误清并发到达的 v2 PendingChange；
//   2. 随后 RestartService 读取 v2 快照重启后，必须准确清除该 PendingChange。
func TestStartService_PreservesConcurrentReloadPendingChange_A0602(t *testing.T) {
	baseDir := t.TempDir()
	logDir := t.TempDir()

	svcDir := filepath.Join(baseDir, "services", "svc")
	extDir := filepath.Join(svcDir, "extensions", "gate")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	enteredFile := filepath.Join(t.TempDir(), "entered")
	releaseFile := filepath.Join(t.TempDir(), "release")

	hookScript := "#!/bin/sh\n" +
		"touch '" + enteredFile + "'\n" +
		"i=0\n" +
		"while [ ! -f '" + releaseFile + "' ] && [ $i -lt 250 ]; do\n" +
		"  sleep 0.02\n" +
		"  i=$((i+1))\n" +
		"done\n"
	if err := os.WriteFile(filepath.Join(extDir, "hook.sh"), []byte(hookScript), 0o755); err != nil {
		t.Fatal(err)
	}

	hookMeta := &config.ExtensionMeta{
		Name:           "gate",
		Version:        "1.0.0",
		Entry:          "hook.sh",
		TimeoutSeconds: 30,
		Triggers: config.Triggers{
			ServiceLifecycle: []config.TriggerServiceLifecycle{{Event: "pre_start", Action: "run"}},
		},
		Actions: []config.Action{{ID: "run", Label: "Run"}},
	}
	config.SetExtensionDefaults(hookMeta)

	svcCfgPath := filepath.Join(svcDir, "service.yaml")
	makeDisc := func(cmd []string) *watch.DiscoveryResult {
		svcCfg := &config.ServiceConfig{
			Name:    "svc",
			Command: cmd,
			Workdir: svcDir,
			Stop:    &config.StopConfig{GraceSeconds: 1, TimeoutSeconds: 3},
		}
		return &watch.DiscoveryResult{
			Services: map[string]*watch.ServiceEntry{
				"svc": {
					Name:       "svc",
					ConfigPath: svcCfgPath,
					Config:     svcCfg,
					Extensions: map[string]*watch.ExtensionEntry{
						"gate": {
							Name:        "gate",
							ConfigPath:  filepath.Join(extDir, "meta.yaml"),
							Meta:        hookMeta,
							ServiceName: "svc",
						},
					},
				},
			},
			GlobalExts: map[string]*watch.ExtensionEntry{},
			Systems:    map[string]*watch.SystemEntry{},
		}
	}

	discV1 := makeDisc([]string{"/bin/sleep", "30"})
	discV2 := makeDisc([]string{"/bin/sleep", "60"})

	rm := watch.NewReloadManager(watch.NewDiscovery(baseDir, logDir))
	sm := core.NewStateMachine()
	pm := core.NewProcessManager()
	exec := extension.NewExecutor(logDir, baseDir)
	disp := extension.NewDispatcher(exec, baseDir, logDir, 600)
	trigger := extension.NewServiceLifecycleTrigger(disp, discV1)

	op := &CoreServiceOperator{
		ProcessMgr:              pm,
		StateMachines:           map[string]*core.StateMachine{"svc": sm},
		Discovery:               discV1,
		Config:                  &config.Config{},
		BaseDir:                 baseDir,
		LogDir:                  logDir,
		ServiceLifecycleTrigger: trigger,
		LifecycleLocks:          core.NewLifecycleLocks(),
		RestartEngines:          map[string]*core.RestartEngine{"svc": core.BuildRestartEngine(nil, discV1.Services["svc"].Config)},
		ReloadManager:           rm,
	}
	t.Cleanup(func() {
		_ = os.WriteFile(releaseFile, []byte("ok"), 0o644)
		_ = op.StopService("svc")
	})

	startDone := make(chan error, 1)
	go func() {
		startDone <- op.StartService("svc")
	}()

	// 等待 StartService 进入 OnPreStart（此时已读完 discV1 并释放 smMu）
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(enteredFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timeout waiting for pre_start hook to enter")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 并发热重载：提交 v2 command 变更并发布 discV2
	rm.Reload(discV1, discV2)
	if !rm.HasPendingChanges("svc") {
		t.Fatal("expected pending change for svc after concurrent reload")
	}
	op.SetDiscovery(discV2)
	trigger.SetDiscovery(discV2)

	// 放行 OnPreStart，等待基于 v1 的 StartService 完成
	if err := os.WriteFile(releaseFile, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-startDone; err != nil {
		t.Fatalf("StartService(v1) failed: %v", err)
	}

	// 核心不变量：基于 v1 的启动完成后，并发热重载到达的 v2 PendingChange 必须保留
	if !rm.HasPendingChanges("svc") {
		t.Fatal("A-06-02 regression: StartService(v1) wiped concurrent v2 PendingChange")
	}

	// 二次重启读取 discV2 并应用 v2 后，必须准确清除 PendingChange
	if err := op.RestartService("svc"); err != nil {
		t.Fatalf("RestartService(v2) failed: %v", err)
	}
	if rm.HasPendingChanges("svc") {
		t.Fatal("expected PendingChange for svc to be cleared after RestartService(v2)")
	}
}

// TestServiceRuntimeMutateSystems_PreservesPendingSeqs_A0602 验证 COW 浅拷贝点（MutateSystems 与
// CoreExtensionProvider.refreshDiscoveryMeta）不会擦除 DiscoveryResult 上的 pendingSeqs 代次戳。
func TestServiceRuntimeMutateSystems_PreservesPendingSeqs_A0602(t *testing.T) {
	disc := &watch.DiscoveryResult{
		Services: map[string]*watch.ServiceEntry{
			"svc": {
				Name:       "svc",
				ConfigPath: "/tmp/svc/service.yaml",
				Config:     &config.ServiceConfig{Name: "svc"},
				Extensions: map[string]*watch.ExtensionEntry{
					"ext1": {
						Name:       "ext1",
						ConfigPath: "/tmp/svc/extensions/ext1/meta.yaml",
						Meta:       &config.ExtensionMeta{Name: "ext1"},
					},
				},
			},
		},
		Systems: map[string]*watch.SystemEntry{},
	}
	disc.SetPendingSeqs(map[string]uint64{"svc": 7})

	rt := core.NewServiceRuntime(t.TempDir(), t.TempDir(), nil, nil, nil, core.RuntimeHooks{})
	rt.CommitSnapshot(&core.RuntimeSnapshot{Discovery: disc})
	mutated := rt.MutateSystems(func(cur map[string]*watch.SystemEntry) map[string]*watch.SystemEntry {
		next := make(map[string]*watch.SystemEntry, len(cur)+1)
		for k, v := range cur {
			next[k] = v
		}
		next["deb12"] = &watch.SystemEntry{Name: "deb12"}
		return next
	})
	if mutated == nil || mutated.PendingSeq("svc") != 7 {
		t.Fatalf("MutateSystems lost PendingSeq: got %d, want 7", mutated.PendingSeq("svc"))
	}

	ep := &CoreExtensionProvider{Discovery: disc}
	ep.refreshDiscoveryMeta("svc", "ext1", &config.ExtensionMeta{Name: "ext1", Version: "2.0.0"})
	if ep.Discovery.PendingSeq("svc") != 7 {
		t.Fatalf("refreshDiscoveryMeta lost PendingSeq: got %d, want 7", ep.Discovery.PendingSeq("svc"))
	}
}
