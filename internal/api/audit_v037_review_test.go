package api

import (
	"bytes"
	"context"
	"encoding/json"
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/extension"
	"github.com/supdorg/supd/internal/logging"
	"github.com/supdorg/supd/internal/watch"
)

type stubBoundSysProvider struct {
	VirtualSystemProvider
	item *VirtualSystemItem
}

func (s *stubBoundSysProvider) GetSystem(name string) (*VirtualSystemItem, error) {
	return s.item, nil
}

func TestFileGate_DeleteBoundSystemDirReturns409(t *testing.T) {
	baseDir := t.TempDir()
	sysDir := filepath.Join(baseDir, "systems", "alpine")
	if err := os.MkdirAll(filepath.Join(sysDir, "rootfs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysDir, "system.yaml"), []byte("name: alpine\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"
	srv := NewServer(cfg)
	pv := NewPathValidator(baseDir)
	fp := &OsFileProvider{BaseDir: baseDir, PathValidator: pv}
	srv.SetProviders(nil, nil, nil, nil, nil, nil, nil, nil, fp, nil, nil, nil, nil, nil, pv)
	srv.SetVirtualSystemProvider(&stubBoundSysProvider{
		item: &VirtualSystemItem{Name: "alpine", BoundServices: []string{"svc-a"}},
	})

	req := httptest.NewRequest(http.MethodDelete, "/api/files?path=systems/alpine", nil)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	// 外层 PathValidator 已对 systems/ 返回 403（纵深防御第一层）
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 from PathValidator for systems/alpine, got %d (body=%s)", rec.Code, rec.Body.String())
	}
	// 直接验证 file_gate 纵深防御第二层：即便路径允许进入，删除被引用虚拟系统根目录也返回 ErrSystemInUse (409)
	if _, gerr := srv.authorizeFileMutation(mutationDelete, filepath.Join(baseDir, "systems", "alpine"), nil, false); gerr == nil {
		t.Fatal("expected ErrSystemInUse from authorizeFileMutation for bound system dir")
	} else if !strings.Contains(gerr.Error(), "still referenced") {
		t.Fatalf("expected bound-system error, got: %v", gerr)
	}
}

func TestFileGate_DeleteServiceExtensionsDirWhileRunningReturns409(t *testing.T) {
	baseDir := t.TempDir()
	extDir := filepath.Join(baseDir, "services", "svc-a", "extensions", "ext-1")
	if err := os.MkdirAll(extDir, 0755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"
	srv := NewServer(cfg)
	pv := NewPathValidator(baseDir)
	fp := &OsFileProvider{BaseDir: baseDir, PathValidator: pv}
	cm := extension.NewConcurrencyManager()
	// Use fake TaskProvider with a running run for svc-a
	tp := &fakeTaskProviderForGate{
		runs: []*extension.RunResult{{RunID: "r1", ServiceName: "svc-a", ExtensionName: "ext-1", State: extension.TaskRunning}},
	}
	op := &CoreServiceOperator{BaseDir: baseDir, ConcurrencyMgr: cm, TaskProvider: tp}
	srv.SetProviders(nil, op, nil, tp, nil, nil, nil, nil, fp, nil, nil, nil, nil, nil, pv)

	req := httptest.NewRequest(http.MethodDelete, "/api/files?path=services/svc-a/extensions", nil)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 when deleting extensions dir with active run, got %d (body=%s)", rec.Code, rec.Body.String())
	}
}

type fakeTaskProviderForGate struct {
	TaskProvider
	runs []*extension.RunResult
}

func (f *fakeTaskProviderForGate) ListRuns(filter extension.RunFilter) []*extension.RunResult {
	return f.runs
}

func TestMoveFile_DirectoryOntoManagedConfigRejected(t *testing.T) {
	baseDir := t.TempDir()
	srcDir := filepath.Join(baseDir, "services", "svc-a", "tmp-dir")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"
	srv := NewServer(cfg)
	pv := NewPathValidator(baseDir)
	fp := &OsFileProvider{BaseDir: baseDir, PathValidator: pv}
	srv.SetProviders(nil, nil, nil, nil, nil, nil, nil, nil, fp, nil, nil, nil, nil, nil, pv)

	body := bytes.NewBufferString(`{"destination":"services/svc-a/service.yaml"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/files/move?path=services/svc-a/tmp-dir", body)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when moving directory onto managed service.yaml, got %d (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestUpdateService_OversizeReturns413(t *testing.T) {
	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "svc-a")
	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte("name: svc-a\ncommand: ['/bin/true']\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"
	srv := NewServer(cfg)
	srv.SetProviders(&fakeStateProvider{states: map[string]ServiceStateInfo{
		"svc-a": {Name: "svc-a", State: "down", ConfigPath: filepath.Join(svcDir, "service.yaml")},
	}}, nil, nil, nil, nil, nil, nil, nil, &OsFileProvider{BaseDir: baseDir, PathValidator: NewPathValidator(baseDir)}, nil, nil, nil, nil, nil, nil)

	huge := `{"description":"` + strings.Repeat("a", MaxConfigSize+10) + `"}`
	req := httptest.NewRequest(http.MethodPut, "/api/services/svc-a", strings.NewReader(huge))
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversize PUT /api/services, got %d (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestMergeServiceYAMLAST_EmptyObjectAndWhitespaceAndUIDClear(t *testing.T) {
	existing := []byte("name: svc-a\ncommand:\n  - /bin/true\nstop:\n  grace_seconds: 15\nuid: 1000\ngid: 1000\ngroups:\n  - 10\n")
	raw := []byte(`{"stop": {}, "uid": 0, "gid": 0, "description": "  null  "}`)
	var req CreateServiceRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}
	rawFields := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &rawFields); err != nil {
		t.Fatal(err)
	}
	merged, err := mergeServiceYAMLAST(existing, req, rawFields)
	if err != nil {
		t.Fatal(err)
	}
	out := string(merged)
	if strings.Contains(out, "grace_seconds") {
		t.Fatalf("expected stop block deleted when passing {}, got:\n%s", out)
	}
	if strings.Contains(out, "groups:") {
		t.Fatalf("expected groups deleted when clearing uid/gid and omitting groups, got:\n%s", out)
	}
}

func TestMergeServiceYAMLAST_WhitespaceNull(t *testing.T) {
	existing := []byte("name: svc-a\ncommand:\n  - /bin/true\ndescription: old\n")
	rawFields := map[string]json.RawMessage{"description": json.RawMessage(" null ")}
	merged, err := mergeServiceYAMLAST(existing, CreateServiceRequest{}, rawFields)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(merged), "description") {
		t.Fatalf("expected description deleted on whitespace-padded null, got:\n%s", string(merged))
	}
}

func TestUpdateSystem_RejectsDangerousSymlinkBeforeWrite(t *testing.T) {
	baseDir := t.TempDir()
	sysDir := filepath.Join(baseDir, "systems", "bad")
	if err := os.MkdirAll(sysDir, 0755); err != nil {
		t.Fatal(err)
	}
	orig := "name: bad\ndescription: original\n"
	cfgPath := filepath.Join(sysDir, "system.yaml")
	if err := os.WriteFile(cfgPath, []byte(orig), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(sysDir, "rootfs")); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	p := &CoreVirtualSystemProvider{BaseDir: baseDir, Discovery: &watch.DiscoveryResult{}}
	_, err := p.UpdateSystem("bad", UpdateVirtualSystemRequest{Description: "mutated"})
	if err == nil {
		t.Fatal("expected error when rootfs symlink points to /etc")
	}
	if strings.Contains(err.Error(), baseDir) {
		t.Fatalf("UpdateSystem error leaks host BaseDir %q: %v", baseDir, err)
	}
	after, _ := os.ReadFile(cfgPath)
	if string(after) != orig {
		t.Fatalf("system.yaml must not be mutated before symlink check fails, got:\n%s", string(after))
	}
}

func TestReload_ExposesPendingRestartFields(t *testing.T) {
	baseDir := t.TempDir()
	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"
	srv := NewServer(cfg)
	rm := watch.NewReloadManager(watch.NewDiscovery(baseDir, t.TempDir()))
	rm.CommitPendingChanges(nil, []string{"http_listen"})
	srv.SetReloadManager(rm)
	srv.watchProvider = &CoreWatchProvider{BaseDir: baseDir, LogDir: t.TempDir()}

	req := httptest.NewRequest(http.MethodPost, "/api/reload", nil)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (body=%s)", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	fields, ok := resp["pending_restart_fields"].([]any)
	if !ok || len(fields) != 1 || fields[0] != "http_listen" {
		t.Fatalf("expected pending_restart_fields=[http_listen], got %#v", resp["pending_restart_fields"])
	}
}

func TestGetRunLogs_ReportsTruncatedFlag(t *testing.T) {
	logDir := t.TempDir()
	extLogDir := filepath.Join(logDir, "extensions", "my-ext")
	if err := os.MkdirAll(extLogDir, 0755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(extLogDir, "run-1.log")
	if err := os.WriteFile(logFile, []byte("hello\n"+logging.ExtensionLogTruncateMarker), 0644); err != nil {
		t.Fatal(err)
	}
	tm := extension.NewTaskManager(7)
	now := time.Now()
	tm.RecordRun(&extension.RunResult{RunID: "run-1", ExtensionName: "my-ext", State: extension.TaskSuccess, StartedAt: now, FinishedAt: now})
	tp := &CoreTaskProvider{TaskMgr: tm, LogDir: logDir}

	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"
	srv := NewServer(cfg)
	srv.SetProviders(nil, nil, nil, tp, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/extensions/runs/run-1/logs", nil)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (body=%s)", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["truncated"] != true {
		t.Fatalf("expected truncated=true, got %#v", resp["truncated"])
	}
}

func TestForceStopService_CancelsRuntimeCancelFunc(t *testing.T) {
	locks := core.NewLifecycleLocks()
	pm := core.NewProcessManager()
	rt := core.NewServiceRuntime("", "", locks, pm, nil, core.RuntimeHooks{})
	var canceled atomic.Bool
	rt.SetCancelFunc("svc-a", func() { canceled.Store(true) })

	// 启动真实隔离进程组（Setpgid=true）供 ForceStopService 杀进程组与回收
	proc, err := core.StartProcess("svc-a", []string{"sleep", "30"}, nil, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("start sleep process failed: %v", err)
	}
	core.DrainProcessPipes(proc)
	pm.Register("svc-a", proc)

	op := &CoreServiceOperator{
		Runtime:        rt,
		ProcessMgr:     pm,
		LifecycleLocks: locks,
		StateMachines:  map[string]*core.StateMachine{},
		cancelFuncs:    map[string]context.CancelFunc{},
	}
	_ = op.ForceStopService("svc-a")
	if !canceled.Load() {
		t.Fatal("expected ForceStopService to cancel cancelFunc stored in Runtime")
	}
}

func TestFileEndpoints_InvalidPathReturns400Not403(t *testing.T) {
	baseDir := t.TempDir()
	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"
	pv := NewPathValidator(baseDir)
	fp := &OsFileProvider{BaseDir: baseDir, PathValidator: pv}
	srv := NewServer(cfg)
	srv.SetProviders(nil, nil, nil, nil, nil, nil, nil, nil, fp, nil, nil, nil, nil, nil, nil)
	srv.pathValidator = pv

	cases := []struct {
		name string
		url  string
		body string
	}{
		{"validate", "/api/files/validate?path=../escape.yaml", `{"content":"a: 1"}`},
		{"snapshot", "/api/files/snapshot?path=../escape.yaml", `{}`},
		{"upload", "/api/files/upload?path=../escape", ``},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost, tc.url, strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: expected 400 for '..' path, got %d (body=%s)", tc.name, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "INVALID_REQUEST: ") {
			t.Errorf("%s: message should not embed duplicate code prefix: %s", tc.name, rec.Body.String())
		}
	}
}

func TestMergeServiceYAMLAST_ExplicitZeroNestedBlockDeletesBlock(t *testing.T) {
	existing := []byte("name: demo\ncommand:\n  - ./app\nstop:\n  grace_seconds: 15\n")
	rawBody := []byte(`{"stop":{"grace_seconds":0}}`)
	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &rawFields); err != nil {
		t.Fatal(err)
	}
	var req CreateServiceRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		t.Fatal(err)
	}
	req.Name = "demo"
	merged, err := mergeServiceYAMLAST(existing, req, rawFields)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(merged), "stop:") {
		t.Fatalf("expected stop block deleted when explicit zero-only object passed, got:\n%s", string(merged))
	}
}

func TestMergeServiceYAMLAST_SimultaneousConflictKeptForValidation(t *testing.T) {
	existing := []byte("name: demo\ncommand:\n  - ./app\n")
	rawBody := []byte(`{"user":"alice","gid":100}`)
	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &rawFields); err != nil {
		t.Fatal(err)
	}
	var req CreateServiceRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		t.Fatal(err)
	}
	req.Name = "demo"
	merged, err := mergeServiceYAMLAST(existing, req, rawFields)
	if err != nil {
		t.Fatal(err)
	}
	var parsed config.ServiceConfig
	if err := config.StrictUnmarshal(merged, &parsed, config.DefaultSafeYAMLOptions); err != nil {
		t.Fatal(err)
	}
	if err := config.ValidateService(&parsed); err == nil {
		t.Fatalf("expected ValidateService to reject simultaneous user+gid, merged:\n%s", string(merged))
	}
}

func TestCloneSystem_RejectsDangerousSymlink(t *testing.T) {
	baseDir := t.TempDir()
	srcDir := filepath.Join(baseDir, "systems", "srcsys")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "system.yaml"), []byte("name: srcsys\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(srcDir, "rootfs")); err != nil {
		t.Fatal(err)
	}
	p := &CoreVirtualSystemProvider{BaseDir: baseDir}
	_, err := p.CloneSystem("srcsys", CloneVirtualSystemRequest{TargetName: "dstsys"})
	if err == nil {
		t.Fatal("expected CloneSystem to reject rootfs symlink pointing to /etc")
	}
	if strings.Contains(err.Error(), baseDir) || strings.Contains(err.Error(), ".staging") {
		t.Fatalf("CloneSystem error leaks host BaseDir or staging path: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(baseDir, "systems", "dstsys")); !os.IsNotExist(statErr) {
		t.Fatal("expected dstsys directory to be cleaned up on rejection")
	}
}

func TestImportSystem_RejectsForbiddenSystemsSymlinkBeforeMkdir_H0601(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target string
	}{
		{"systems_symlink_etc", "/etc"},
		{"systems_broken_symlink", "/nonexistent-supd-h0601-systems"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseDir := t.TempDir()
			if err := os.Symlink(tc.target, filepath.Join(baseDir, "systems")); err != nil {
				t.Fatal(err)
			}
			dummyArchive := filepath.Join(baseDir, "dummy.tar")
			if err := os.WriteFile(dummyArchive, []byte("not-a-tar"), 0644); err != nil {
				t.Fatal(err)
			}

			p := &CoreVirtualSystemProvider{BaseDir: baseDir}
			_, err := p.importSystemFromArchiveFile("demo-h0601", "test", dummyArchive)
			if err == nil {
				t.Fatalf("importSystemFromArchiveFile succeeded for %s, want ErrInvalidRequest", tc.name)
			}
			var svcErr *errors.ServiceError
			if !stderrors.As(err, &svcErr) || svcErr.Code != errors.ErrInvalidRequest {
				t.Fatalf("err = %v, want ServiceError with code %s (rejected before MkdirAll/extract)", err, errors.ErrInvalidRequest)
			}
			if strings.Contains(err.Error(), baseDir) || strings.Contains(err.Error(), ".staging") {
				t.Fatalf("importSystemFromArchiveFile error leaks host BaseDir %q: %v", baseDir, err)
			}
		})
	}
}

func TestVirtualSystemProvider_SanitizeRelativeStagingAndBuildItemParseError_H0601(t *testing.T) {
	t.Run("sanitizeSystemErr_relative_baseDir_and_stagingDir", func(t *testing.T) {
		parent := t.TempDir()
		relBase := "wd_rel"
		absBase := filepath.Join(parent, relBase)
		stagingRel := filepath.Join(relBase, "systems", ".staging-clone-999")
		stagingAbs := filepath.Join(absBase, "systems", ".staging-clone-999")
		if err := os.MkdirAll(stagingAbs, 0755); err != nil {
			t.Fatal(err)
		}
		oldWD, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Chdir(oldWD) }()
		if err := os.Chdir(parent); err != nil {
			t.Fatal(err)
		}

		p := &CoreVirtualSystemProvider{BaseDir: relBase}
		rawErr := stderrors.New(`invalid virtual system rootfs: resolve rootfs "` + filepath.Join(stagingAbs, "rootfs") + `": no such file`)
		got := p.sanitizeSystemErr(rawErr, [2]string{stagingRel, "<staging>"})
		if strings.Contains(got, parent) || strings.Contains(got, ".staging-clone-999") {
			t.Fatalf("sanitizeSystemErr leaked parent or staging path: %s", got)
		}
		want := `invalid virtual system rootfs: resolve rootfs "<staging>/rootfs": no such file`
		if got != want {
			t.Fatalf("sanitizeSystemErr = %q, want %q", got, want)
		}
	})

	t.Run("buildItem_sanitizes_parse_error_baseDir", func(t *testing.T) {
		baseDir := t.TempDir()
		rootfsPath := filepath.Join(baseDir, "systems", "broken", "rootfs")
		p := &CoreVirtualSystemProvider{
			BaseDir: baseDir,
			Discovery: &watch.DiscoveryResult{
				Systems: map[string]*watch.SystemEntry{
					"broken": {
						Name:       "broken",
						RootFSPath: rootfsPath,
						ParseError: `invalid virtual system rootfs: resolve rootfs "` + rootfsPath + `": no such file`,
					},
				},
			},
		}
		items := p.ListSystems()
		if len(items) != 1 {
			t.Fatalf("expected 1 system, got %d", len(items))
		}
		if strings.Contains(items[0].ParseError, baseDir) {
			t.Fatalf("ListSystems ParseError leaked host BaseDir %q: %s", baseDir, items[0].ParseError)
		}
		if !strings.Contains(items[0].ParseError, "systems/broken/rootfs") {
			t.Fatalf("expected relative path preserved in ParseError, got: %s", items[0].ParseError)
		}
	})
}

func TestMergeServiceYAMLAST_ZeroValuesClearConflictingIdentity(t *testing.T) {
	// 场景 1：旧配置为 uid:1000, gid:1000；表单切换 User 模式发送 {"user":"www","gid":0,"groups":[]}
	oldUID := []byte("name: app\nversion: \"1.0\"\ncommand: [\"./run\"]\nuid: 1000\ngid: 1000\n")
	raw1 := map[string]json.RawMessage{
		"user":   json.RawMessage(`"www"`),
		"gid":    json.RawMessage(`0`),
		"groups": json.RawMessage(`[]`),
	}
	zeroGID := 0
	req1 := CreateServiceRequest{Name: "app", User: "www", GID: &zeroGID, Groups: []int{}}
	merged1, err := mergeServiceYAMLAST(oldUID, req1, raw1)
	if err != nil {
		t.Fatalf("mergeServiceYAMLAST user switch failed: %v", err)
	}
	var parsed1 config.ServiceConfig
	if err := config.StrictUnmarshal(merged1, &parsed1, config.DefaultSafeYAMLOptions); err != nil {
		t.Fatalf("unmarshal merged1 failed: %v", err)
	}
	if err := config.ValidateService(&parsed1); err != nil {
		t.Fatalf("expected valid config after switching to user with zero gid/empty groups, got %v\n%s", err, string(merged1))
	}

	// 场景 2：旧配置为 user:www, group:www；表单切换 UID 模式发送 {"uid":1000,"group":""}
	oldUser := []byte("name: app\nversion: \"1.0\"\ncommand: [\"./run\"]\nuser: www\ngroup: www\n")
	raw2 := map[string]json.RawMessage{
		"uid":   json.RawMessage(`1000`),
		"group": json.RawMessage(`""`),
	}
	uid1000 := 1000
	req2 := CreateServiceRequest{Name: "app", UID: &uid1000, Group: ""}
	merged2, err := mergeServiceYAMLAST(oldUser, req2, raw2)
	if err != nil {
		t.Fatalf("mergeServiceYAMLAST uid switch failed: %v", err)
	}
	var parsed2 config.ServiceConfig
	if err := config.StrictUnmarshal(merged2, &parsed2, config.DefaultSafeYAMLOptions); err != nil {
		t.Fatalf("unmarshal merged2 failed: %v", err)
	}
	if err := config.ValidateService(&parsed2); err != nil {
		t.Fatalf("expected valid config after switching to uid with empty group, got %v\n%s", err, string(merged2))
	}
}

func TestDeleteFiles_ServicesRegularFileAndMissingPath(t *testing.T) {
	baseDir := t.TempDir()
	servicesDir := filepath.Join(baseDir, "services")
	if err := os.MkdirAll(servicesDir, 0755); err != nil {
		t.Fatal(err)
	}
	readmePath := filepath.Join(servicesDir, "README.md")
	if err := os.WriteFile(readmePath, []byte("notes"), 0644); err != nil {
		t.Fatal(err)
	}
	pv := NewPathValidator(baseDir)
	srv := NewServer(&config.Config{})
	srv.pathValidator = pv
	srv.fileProvider = &OsFileProvider{BaseDir: baseDir}
	srv.serviceOperator = &CoreServiceOperator{BaseDir: baseDir}

	// 1. 删除 services/README.md 普通文件应返回 204 并实际删除，不得报 400/500
	req1 := httptest.NewRequest(http.MethodDelete, "/api/files?path=services/README.md", nil)
	rec1 := httptest.NewRecorder()
	srv.handleDeleteFile(rec1, req1)
	if rec1.Code != http.StatusNoContent {
		t.Fatalf("expected 204 deleting services/README.md, got %d body=%s", rec1.Code, rec1.Body.String())
	}
	if _, serr := os.Stat(readmePath); !os.IsNotExist(serr) {
		t.Fatal("expected services/README.md to be deleted")
	}

	// 2. 删除不存在的 services/missing-svc 应返回 404，不得误返 204
	req2 := httptest.NewRequest(http.MethodDelete, "/api/files?path=services/missing-svc", nil)
	rec2 := httptest.NewRecorder()
	srv.handleDeleteFile(rec2, req2)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("expected 404 deleting nonexistent services/missing-svc, got %d body=%s", rec2.Code, rec2.Body.String())
	}
}

func TestCloneSystem_Permissions0755AndConflict409(t *testing.T) {
	baseDir := t.TempDir()
	srcDir := filepath.Join(baseDir, "systems", "base-sys")
	if err := os.MkdirAll(filepath.Join(srcDir, "rootfs", "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	srcCfg := "name: base-sys\ndescription: base\n"
	if err := os.WriteFile(filepath.Join(srcDir, "system.yaml"), []byte(srcCfg), 0644); err != nil {
		t.Fatal(err)
	}
	p := &CoreVirtualSystemProvider{BaseDir: baseDir}
	if _, err := p.CloneSystem("base-sys", CloneVirtualSystemRequest{TargetName: "cloned-sys"}); err != nil {
		t.Fatalf("CloneSystem failed: %v", err)
	}
	info, err := os.Stat(filepath.Join(baseDir, "systems", "cloned-sys"))
	if err != nil {
		t.Fatalf("stat cloned-sys: %v", err)
	}
	if perm := info.Mode().Perm(); perm&0o055 != 0o055 {
		t.Fatalf("expected cloned system dir traversable (0755), got %04o", perm)
	}
	// 再次克隆到同名目标应返回 409 ErrSystemExists（显式断言错误码，而非仅判非 nil）
	if _, err := p.CloneSystem("base-sys", CloneVirtualSystemRequest{TargetName: "cloned-sys"}); err == nil {
		t.Fatal("expected conflict error cloning to existing target")
	} else {
		var svcErr *errors.ServiceError
		if !stderrors.As(err, &svcErr) {
			t.Fatalf("expected *errors.ServiceError, got %T: %v", err, err)
		}
		if svcErr.Code != errors.ErrSystemExists {
			t.Fatalf("expected code %s, got %s (message: %s)", errors.ErrSystemExists, svcErr.Code, svcErr.Message)
		}
	}
}

func TestMergeYAMLAST_RejectsUnsafeExistingYAML_H0101(t *testing.T) {
	// 构造深度 120 层的恶意既有 YAML（超过 DefaultSafeYAMLOptions.MaxDepth=100）
	// 头部注入 # KEEP-IF-MERGED 注释：若误用裸 yaml.Unmarshal 走合并分支会保留该注释；
	// 经 SafeParseNode 拒绝后回退干净重建则不保留该注释。
	var deepBuf strings.Builder
	deepBuf.WriteString("# KEEP-IF-MERGED\nname: demo\nsettings:\n  log_level: warn\n")
	for i := 0; i < 120; i++ {
		deepBuf.WriteString(strings.Repeat("  ", i) + "deep_evil:\n")
	}
	deepBuf.WriteString(strings.Repeat("  ", 120) + "leaf: boom\n")
	deepYAML := []byte(deepBuf.String())

	// 构造 YAML bomb（指数别名展开）
	bombYAML := []byte(`# KEEP-IF-MERGED
name: demo
settings:
  log_level: warn
a: &a ["x", "x", "x", "x", "x", "x", "x", "x", "x", "x"]
b: &b [*a, *a, *a, *a, *a, *a, *a, *a, *a, *a]
c: &c [*b, *b, *b, *b, *b, *b, *b, *b, *b, *b]
d: &d [*c, *c, *c, *c, *c, *c, *c, *c, *c, *c]
e: &e [*d, *d, *d, *d, *d, *d, *d, *d, *d, *d]
f: &f [*e, *e, *e, *e, *e, *e, *e, *e, *e, *e]
`)

	req := CreateServiceRequest{
		Name:    "demo",
		Command: config.CommandArgs{"/bin/true"},
	}
	rawFields := map[string]json.RawMessage{
		"name":    json.RawMessage(`"demo"`),
		"command": json.RawMessage(`["/bin/true"]`),
	}
	cfg := &config.Config{Settings: config.Settings{LogLevel: "info"}}

	for _, tc := range []struct {
		name string
		data []byte
		bad  string
	}{
		{"deep_nested_120", deepYAML, "deep_evil"},
		{"yaml_bomb", bombYAML, "&f"},
	} {
		t.Run("service_"+tc.name, func(t *testing.T) {
			out, err := mergeServiceYAMLAST(tc.data, req, rawFields)
			if err != nil {
				t.Fatalf("mergeServiceYAMLAST failed: %v", err)
			}
			if strings.Contains(string(out), tc.bad) || strings.Contains(string(out), "KEEP-IF-MERGED") {
				t.Fatalf("mergeServiceYAMLAST accepted unsafe existing YAML (%s) instead of falling back to clean rebuild", tc.name)
			}
		})
		t.Run("config_"+tc.name, func(t *testing.T) {
			out, err := mergeConfigYAMLAST(tc.data, cfg)
			if err != nil {
				t.Fatalf("mergeConfigYAMLAST failed: %v", err)
			}
			if strings.Contains(string(out), tc.bad) || strings.Contains(string(out), "KEEP-IF-MERGED") {
				t.Fatalf("mergeConfigYAMLAST accepted unsafe existing YAML (%s) instead of falling back to clean rebuild", tc.name)
			}
		})
	}
}
