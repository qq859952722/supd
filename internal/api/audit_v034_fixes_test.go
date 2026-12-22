package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/extension"
	"github.com/supdorg/supd/internal/watch"
)

// C-04 / WP1-EX-01: 热重载新建损坏服务不建状态机，启动返回 422 SERVICE_CONFIG_INVALID 且零 panic。
func TestBrokenNewService_NoStateMachineAndStart422(t *testing.T) {
	var sharedMu sync.RWMutex
	disc := &watch.DiscoveryResult{
		Services: map[string]*watch.ServiceEntry{
			"brokensvc": {
				Name:       "brokensvc",
				ConfigPath: "/tmp/wd/services/brokensvc/service.yaml",
				Config:     nil,
				ParseError: "parse /tmp/wd/services/brokensvc/service.yaml: invalid yaml",
			},
		},
	}
	sp := &CoreStateProvider{
		SharedMu:      &sharedMu,
		StateMachines: map[string]*core.StateMachine{},
		ProcessMgr:    core.NewProcessManager(),
	}
	sp.SetDiscovery(disc)
	if _, hasSM := sp.StateMachines["brokensvc"]; hasSM {
		t.Fatal("broken service with nil Config must not have a state machine created")
	}

	op := &CoreServiceOperator{
		SharedMu:       &sharedMu,
		StateMachines:  sp.StateMachines,
		Discovery:      disc,
		LifecycleLocks: core.NewLifecycleLocks(),
		ProcessMgr:     core.NewProcessManager(),
		BaseDir:        "/tmp/wd",
	}
	err := op.StartService("brokensvc")
	if err == nil {
		t.Fatal("expected error starting broken service")
	}
	se, ok := err.(*errors.ServiceError)
	if !ok || se.Code != errors.ErrServiceConfigInvalid {
		t.Fatalf("expected ErrServiceConfigInvalid, got %T %v", err, err)
	}
	if bytes.Contains([]byte(se.Message), []byte("/tmp/wd")) {
		t.Fatalf("expected workdir prefix to be stripped from error message, got %q", se.Message)
	}
}

// B-06-1: SetSystems 与 SystemsSnapshot 并发读写零竞态。
func TestSystemsSnapshot_ConcurrentRaceFree(t *testing.T) {
	disc := &watch.DiscoveryResult{
		Systems: map[string]*watch.SystemEntry{"a": {Name: "a"}},
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				disc.SetSystems(map[string]*watch.SystemEntry{"a": {Name: "a"}, "b": {Name: "b"}})
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				_ = disc.SystemsSnapshot()["a"]
			}
		}()
	}
	wg.Wait()
}

// D-04-1: DELETE/MOVE 顶层目录返回 403，单服务目录仍允许删除。
func TestFileAPI_ProtectTopLevelDirs(t *testing.T) {
	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "demo")
	if err := os.MkdirAll(svcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(baseDir, "extensions"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(&config.Config{Settings: config.Settings{AuthMode: "none"}})
	srv.fileProvider = &OsFileProvider{BaseDir: baseDir}
	srv.pathValidator = NewPathValidator(baseDir)

	for _, top := range []string{"services", "extensions"} {
		req := httptest.NewRequest(http.MethodDelete, "/api/files?path="+top, nil)
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("DELETE /api/files?path=%s expected 403, got %d (%s)", top, w.Code, w.Body.String())
		}

		mvBody := bytes.NewBufferString(`{"destination":"` + top + `-moved"}`)
		mvReq := httptest.NewRequest(http.MethodPost, "/api/files/move?path="+top, mvBody)
		mvW := httptest.NewRecorder()
		srv.router.ServeHTTP(mvW, mvReq)
		if mvW.Code != http.StatusForbidden {
			t.Fatalf("MOVE /api/files/move?path=%s expected 403, got %d (%s)", top, mvW.Code, mvW.Body.String())
		}
	}

	// 单服务目录仍允许按用户裁决删除
	delSvc := httptest.NewRequest(http.MethodDelete, "/api/files?path=services/demo", nil)
	delW := httptest.NewRecorder()
	srv.router.ServeHTTP(delW, delSvc)
	if delW.Code != http.StatusNoContent {
		t.Fatalf("DELETE single service dir expected 204, got %d (%s)", delW.Code, delW.Body.String())
	}
}

// WP2-01: enabled: false 扩展不可经 RunExtension 执行（返回 INVALID_REQUEST）。
func TestExtensionProvider_DisabledRejected(t *testing.T) {
	disabled := false
	disc := &watch.DiscoveryResult{
		GlobalExts: map[string]*watch.ExtensionEntry{
			"off-ext": {
				Name:       "off-ext",
				ConfigPath: "/tmp/ext/off-ext/meta.yaml",
				Meta: &config.ExtensionMeta{
					Name:     "off-ext",
					Enabled:  &disabled,
					Triggers: config.Triggers{OnDemand: boolPtr(true)},
				},
			},
		},
	}
	ep := &CoreExtensionProvider{
		Discovery: disc,
		Executor:  extension.NewExecutor(t.TempDir(), t.TempDir()),
	}
	_, err := ep.RunExtension(context.Background(), "off-ext", "", "", false, nil)
	se, ok := err.(*errors.ServiceError)
	if !ok || se.Code != errors.ErrInvalidRequest {
		t.Fatalf("expected ErrInvalidRequest for disabled extension, got %T %v", err, err)
	}
}

type fakeOpTriggerer struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeOpTriggerer) StartExecution(_ context.Context, opID string, _ []byte) (*extension.TriggerOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, opID)
	return &extension.TriggerOutcome{ExecutionID: "exec-" + opID + "-" + string(rune('0'+len(f.calls))), TopicID: "topic-" + opID}, nil
}

// WP2-08: 同一 Idempotency-Key 跨不同操作不得互吞或覆盖。
func TestOperationProvider_IdempotencyScopedByOperation(t *testing.T) {
	trig := &fakeOpTriggerer{}
	prov := NewCoreOperationProvider(nil, trig, nil)
	r1, err := prov.RunOperation(context.Background(), "op-a", nil, "shared-key")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := prov.RunOperation(context.Background(), "op-b", nil, "shared-key")
	if err != nil {
		t.Fatal(err)
	}
	if r1.ExecutionID == r2.ExecutionID {
		t.Fatalf("cross-operation idempotency key collided: %+v vs %+v", r1, r2)
	}
	// op-a 重放仍命中原结果（未被 op-b 覆盖）
	r1Replay, err := prov.RunOperation(context.Background(), "op-a", nil, "shared-key")
	if err != nil {
		t.Fatal(err)
	}
	if r1Replay.ExecutionID != r1.ExecutionID {
		t.Fatalf("op-a replay lost original entry: %s vs %s", r1Replay.ExecutionID, r1.ExecutionID)
	}
}

// K-04-3: ValidateFile 对子目录 config.yaml 校验不得污染进程级全局扩展硬上限。
func TestValidateFile_DoesNotPolluteHardLimit(t *testing.T) {
	baseDir := t.TempDir()
	orig := config.ExtensionHardLimitSeconds
	config.SetExtensionHardLimit(orig)
	t.Cleanup(func() { config.SetExtensionHardLimit(orig) })

	fp := &OsFileProvider{BaseDir: baseDir}
	badLimitYAML := []byte("settings:\n  extension_hard_limit_seconds: 601\n")
	if _, err := fp.ValidateFile(filepath.Join(baseDir, "extensions", "zz", "config.yaml"), badLimitYAML); err != nil {
		t.Fatal(err)
	}
	metaYAML := []byte("name: test-ext\nversion: 1.0.0\nentry: run.sh\ntimeout_seconds: 900\n")
	errs, err := fp.ValidateFile(filepath.Join(baseDir, "extensions", "zz", "meta.yaml"), metaYAML)
	if err != nil {
		t.Fatal(err)
	}
	if len(errs) != 0 {
		t.Fatalf("expected meta.yaml timeout=900 to remain valid, got %+v", errs)
	}
}

// D-03-1 & D-05-1: changesWaitMax == 60; 空诊断接口数组均为 [] 而非 null。
func TestChangesWaitMaxAndDiagnosticEmptyArrays(t *testing.T) {
	if changesWaitMax != 60 {
		t.Fatalf("expected changesWaitMax=60, got %d", changesWaitMax)
	}
	srv := NewServer(&config.Config{Settings: config.Settings{AuthMode: "none"}})
	req := httptest.NewRequest(http.MethodGet, "/api/system/diagnostic", nil)
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"services", "extensions", "recent_runs", "recent_events", "cron_jobs", "runtimes"} {
		arr, ok := raw[field].([]any)
		if !ok || arr == nil {
			t.Fatalf("diagnostic field %q expected non-null JSON array, got %#v", field, raw[field])
		}
	}
}

func boolPtr(b bool) *bool { return &b }

// NEW-03: MOVE 目标为顶层目录时同样返回 403。
func TestFileAPI_MoveDestinationTopLevelRejected(t *testing.T) {
	baseDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(baseDir, "services", "foo"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(&config.Config{Settings: config.Settings{AuthMode: "none"}})
	srv.fileProvider = &OsFileProvider{BaseDir: baseDir}
	srv.pathValidator = NewPathValidator(baseDir)

	mvReq := httptest.NewRequest(http.MethodPost, "/api/files/move?path=services/foo", bytes.NewBufferString(`{"destination":"services"}`))
	mvW := httptest.NewRecorder()
	srv.router.ServeHTTP(mvW, mvReq)
	if mvW.Code != http.StatusForbidden {
		t.Fatalf("MOVE to top-level dir expected 403, got %d (%s)", mvW.Code, mvW.Body.String())
	}
}

// WP2-04: 服务级端点 handleRunServiceExtension 同样校验 timeout_seconds 范围并识别禁用扩展 400。
func TestServiceExtensionRun_TimeoutAndDisabled(t *testing.T) {
	disabled := false
	disc := &watch.DiscoveryResult{
		Services: map[string]*watch.ServiceEntry{
			"svc1": {
				Name: "svc1",
				Extensions: map[string]*watch.ExtensionEntry{
					"svc-off": {
						Name:        "svc-off",
						ServiceName: "svc1",
						ConfigPath:  "/tmp/wd/services/svc1/extensions/svc-off/meta.yaml",
						Meta: &config.ExtensionMeta{
							Name:     "svc-off",
							Enabled:  &disabled,
							Triggers: config.Triggers{OnDemand: boolPtr(true)},
						},
					},
				},
			},
		},
	}
	ep := &CoreExtensionProvider{
		Discovery: disc,
		Executor:  extension.NewExecutor(t.TempDir(), t.TempDir()),
	}
	srv := NewServer(&config.Config{Settings: config.Settings{AuthMode: "none", ExtensionHardLimitSeconds: 1800}})
	srv.extProvider = ep

	// 1. timeout_seconds 超硬上限 -> 400
	req := httptest.NewRequest(http.MethodPost, "/api/services/svc1/extensions/svc-off/run", bytes.NewBufferString(`{"timeout_seconds":99999}`))
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("service ext timeout>hardLimit expected 400, got %d (%s)", w.Code, w.Body.String())
	}

	// 2. enabled: false -> 400 INVALID_REQUEST（而非 200 EXTENSION_FAILED）
	req2 := httptest.NewRequest(http.MethodPost, "/api/services/svc1/extensions/svc-off/run", bytes.NewBufferString(`{}`))
	w2 := httptest.NewRecorder()
	srv.router.ServeHTTP(w2, req2)
	if w2.Code != http.StatusBadRequest {
		t.Fatalf("service ext disabled expected 400, got %d (%s)", w2.Code, w2.Body.String())
	}
}
