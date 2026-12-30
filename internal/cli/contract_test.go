package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/supdorg/supd/internal/api"
	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/extension"
	"github.com/supdorg/supd/internal/guard"
	"github.com/supdorg/supd/internal/watch"
)

type contractMockOperator struct {
	started []string
	stopped []string
}

func (m *contractMockOperator) StartService(name string) error                  { m.started = append(m.started, name); return nil }
func (m *contractMockOperator) StopService(name string) error                   { m.stopped = append(m.stopped, name); return nil }
func (m *contractMockOperator) RestartService(name string) error                { return nil }
func (m *contractMockOperator) SendSignal(name string, sig syscall.Signal) error { return nil }
func (m *contractMockOperator) ForceStopService(name string) error              { return nil }
func (m *contractMockOperator) ClearFailedState(name string) error              { return nil }

type contractMockLogProvider struct{}

func (m *contractMockLogProvider) GetServiceLogs(serviceName string, sincePos int64) ([]string, int64, error) {
	if sincePos > 0 {
		return []string{}, sincePos, nil
	}
	return []string{"line-1", "line-2"}, 14, nil
}
func (m *contractMockLogProvider) SearchServiceLogs(serviceName, pattern string, maxLines int) ([]string, error) {
	return nil, nil
}

type contractMockExtProvider struct {
	api.ExtensionProvider
}

func (m *contractMockExtProvider) GetExtension(name string) (*api.ExtensionInfo, bool) {
	if name == "demo-ext" {
		return &api.ExtensionInfo{
			Name:    "demo-ext",
			Enabled: true,
			Meta: &config.ExtensionMeta{
				Name:    "demo-ext",
				Actions: []config.Action{{ID: "run", Label: "Run"}},
			},
		}, true
	}
	return nil, false
}

func (m *contractMockExtProvider) RunExtension(ctx context.Context, name, actionID, service string, dryRun bool, env map[string]string) (*extension.RunResult, error) {
	return &extension.RunResult{
		RunID:         "run-contract-1",
		ExtensionName: name,
		ActionID:      actionID,
		State:         extension.TaskRunning,
	}, nil
}

// TestCLIContract_RealAPIServer 验证 CLI 对真实 api.NewServer JSON 契约的兼容性（L-04 / F-07-01 / F-07-02 / P-01-01）
func TestCLIContract_RealAPIServer(t *testing.T) {
	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"

	smUp := core.NewStateMachine()
	smUp.SetName("svc-up")
	_, _ = smUp.Transition(core.EventDependsReady)
	_, _ = smUp.Transition(core.EventProcessStarted)

	smDown := core.NewStateMachine()
	smDown.SetName("svc-down")
	smDown.ResetTo(core.StateDown)

	smFailed := core.NewStateMachine()
	smFailed.SetName("svc-failed")
	smFailed.ResetTo(core.StateFailed)

	smPending := core.NewStateMachine()
	smPending.SetName("svc-pending")

	autoFalse := false
	disc := &watch.DiscoveryResult{
		Services: map[string]*watch.ServiceEntry{
			"svc-up": {
				Name:   "svc-up",
				Config: &config.ServiceConfig{Name: "svc-up", Command: []string{"/bin/true"}},
			},
			"svc-down": {
				Name:   "svc-down",
				Config: &config.ServiceConfig{Name: "svc-down", Command: []string{"/bin/true"}, Autostart: &autoFalse},
			},
			"svc-failed": {
				Name:   "svc-failed",
				Config: &config.ServiceConfig{Name: "svc-failed", Command: []string{"/bin/true"}, Autostart: &autoFalse},
			},
			"svc-pending": {
				Name:   "svc-pending",
				Config: &config.ServiceConfig{Name: "svc-pending", Command: []string{"/bin/true"}, Autostart: &autoFalse},
			},
		},
	}

	stateProvider := &api.CoreStateProvider{
		StateMachines: map[string]*core.StateMachine{
			"svc-up":      smUp,
			"svc-down":    smDown,
			"svc-failed":  smFailed,
			"svc-pending": smPending,
		},
		ProcessMgr: core.NewProcessManager(),
		Discovery:  disc,
		Config:     cfg,
		StartTime:  time.Now(),
	}
	op := &contractMockOperator{}

	srv := api.NewServer(cfg)
	srv.SetProviders(
		stateProvider,
		op,
		&contractMockExtProvider{},
		nil, nil, nil, nil, nil, nil, nil,
		&contractMockLogProvider{},
		nil, nil,
		api.NewEventRingBuffer(200),
		nil,
	)

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()

	client := NewAPIClient(ts.URL, "")

	// 1. status 单服务 & 全部服务都能正确消费真实 JSON（status 字段 + float64 uptime）并校验渲染输出
	var singleOut bytes.Buffer
	singleCmd := &cobra.Command{}
	singleCmd.SetOut(&singleOut)
	if err := showServiceStatusWithFormat(client, "svc-up", OutputJSON, singleCmd); err != nil {
		t.Fatalf("showServiceStatusWithFormat(svc-up) failed: %v", err)
	}
	if !strings.Contains(singleOut.String(), `"svc-up"`) || !strings.Contains(singleOut.String(), `"up"`) {
		t.Fatalf("expected rendered status output to include svc-up and up, got: %s", singleOut.String())
	}
	var allOut bytes.Buffer
	allCmd := &cobra.Command{}
	allCmd.SetOut(&allOut)
	if err := showAllServicesStatusWithFormat(client, OutputJSON, allCmd); err != nil {
		t.Fatalf("showAllServicesStatusWithFormat failed: %v", err)
	}
	if !strings.Contains(allOut.String(), `"svc-up"`) || !strings.Contains(allOut.String(), `"svc-down"`) {
		t.Fatalf("expected rendered all-services status output to include svc-up and svc-down, got: %s", allOut.String())
	}

	// 2. stop --all 必须基于真实 status 字段跳过 svc-down，仅停止 svc-up
	if err := stopAllServices(client); err != nil {
		t.Fatalf("stopAllServices failed: %v", err)
	}
	if len(op.stopped) != 1 || op.stopped[0] != "svc-up" {
		t.Fatalf("expected only svc-up stopped via real API contract, got %v", op.stopped)
	}

	// 3. start --all 真实批量启动端点契约（自动跳过 autostart:false）
	if err := startAllServices(client); err != nil {
		t.Fatalf("startAllServices failed: %v", err)
	}
	if len(op.started) == 0 {
		t.Fatalf("expected startAllServices to invoke start on eligible services, got %v", op.started)
	}
	for _, s := range op.started {
		if s == "svc-down" {
			t.Fatalf("expected startAllServices to skip autostart:false svc-down, got started=%v", op.started)
		}
	}

	// 4. logs 真实 JSON 响应契约（data 数组，每项含 content）
	pages, _, err := fetchLogTailPages(client, "svc-up", time.Time{}, 10)
	if err != nil {
		t.Fatalf("fetchLogTailPages failed: %v", err)
	}
	if len(pages) != 2 || !strings.Contains(pages[0], "line-1") || !strings.Contains(pages[1], "line-2") {
		t.Fatalf("expected log lines [line-1, line-2] from fetchLogTailPages, got %#v", pages)
	}

	// 5. ext run 真实 CLI 函数 runExtRun 端到端契约验证（含 run_id 与 state 解码）
	prevGetClient := getAPIClient
	prevAction, prevService, prevEnv := extAction, extService, extEnv
	getAPIClient = func() *APIClient { return NewAPIClient(ts.URL, "") }
	extAction = "run"
	extService = ""
	extEnv = nil
	defer func() {
		getAPIClient = prevGetClient
		extAction, extService, extEnv = prevAction, prevService, prevEnv
	}()
	if err := runExtRun(extRunCmd, []string{"demo-ext"}); err != nil {
		t.Fatalf("runExtRun(demo-ext) failed: %v", err)
	}
}

func makeTestExtTarGz(t *testing.T, name, version string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name+".tar.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create archive: %v", err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	files := map[string]string{
		"meta.yaml": "name: " + name + "\nversion: \"" + version + "\"\nentry: run.sh\n",
		"run.sh":    "#!/bin/sh\necho ok\n",
	}
	for fname, body := range files {
		hdr := &tar.Header{Name: fname, Mode: 0644, Size: int64(len(body))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header: %v", err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatalf("tar write: %v", err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("file close: %v", err)
	}
	return path
}

func readFileFromTarGz(t *testing.T, archivePath, targetBase string) string {
	t.Helper()
	f, err := os.Open(archivePath)
	if err != nil {
		t.Fatalf("open exported archive: %v", err)
	}
	defer f.Close()
	gr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer gr.Close()
	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		if filepath.Base(hdr.Name) == targetBase {
			data, err := io.ReadAll(tr)
			if err != nil {
				t.Fatalf("read tar entry: %v", err)
			}
			return string(data)
		}
	}
	t.Fatalf("entry %s not found in %s", targetBase, archivePath)
	return ""
}

// TestCLIContract_ImportExportExtensionScope_F0701_F0702 经真实 api.NewServer + CoreExtensionProvider
// 端到端验证多服务同名扩展的导入预览作用域与精确导出（F-07-01 / F-07-02）。
func TestCLIContract_ImportExportExtensionScope_F0701_F0702(t *testing.T) {
	resetCommandGlobals(t)
	baseDir := t.TempDir()

	// 创建 svc-a/shared-ext (v1.0.0) 与 svc-b/shared-ext (v2.0.0) 及 svc-c（无该扩展）
	for _, item := range []struct {
		svc string
		ver string
	}{
		{"svc-a", "1.0.0"},
		{"svc-b", "2.0.0"},
	} {
		dir := filepath.Join(baseDir, "services", item.svc, "extensions", "shared-ext")
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		meta := "name: shared-ext\nversion: \"" + item.ver + "\"\nentry: run.sh\n"
		if err := os.WriteFile(filepath.Join(dir, "meta.yaml"), []byte(meta), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "run.sh"), []byte("#!/bin/sh\necho "+item.svc+"\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}

	disc := &watch.DiscoveryResult{
		GlobalExts: map[string]*watch.ExtensionEntry{},
		Services: map[string]*watch.ServiceEntry{
			"svc-a": {
				Name: "svc-a",
				Extensions: map[string]*watch.ExtensionEntry{
					"shared-ext": {
						Name:       "shared-ext",
						ConfigPath: filepath.Join(baseDir, "services", "svc-a", "extensions", "shared-ext", "meta.yaml"),
						Meta:       &config.ExtensionMeta{Name: "shared-ext", Version: "1.0.0", Entry: "run.sh"},
					},
				},
			},
			"svc-b": {
				Name: "svc-b",
				Extensions: map[string]*watch.ExtensionEntry{
					"shared-ext": {
						Name:       "shared-ext",
						ConfigPath: filepath.Join(baseDir, "services", "svc-b", "extensions", "shared-ext", "meta.yaml"),
						Meta:       &config.ExtensionMeta{Name: "shared-ext", Version: "2.0.0", Entry: "run.sh"},
					},
				},
			},
			"svc-c": {
				Name:       "svc-c",
				Extensions: map[string]*watch.ExtensionEntry{},
			},
		},
	}

	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"
	srv := api.NewServer(cfg)
	srv.SetProviders(
		nil, nil,
		&api.CoreExtensionProvider{Discovery: disc, BaseDir: baseDir},
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		api.NewEventRingBuffer(200),
		api.NewPathValidator(baseDir),
	)

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()

	prevGetClient := getAPIClient
	getAPIClient = func() *APIClient { return NewAPIClient(ts.URL, "") }
	t.Cleanup(func() { getAPIClient = prevGetClient })

	// 1. F-07-02：supd export --extension shared-ext -s svc-b -o <out> 精确导出 svc-b (v2.0.0)
	if exportCmd.Flags().Lookup("service") == nil {
		t.Fatalf("exportCmd 未注册 -s/--service 标志")
	}
	outPath := filepath.Join(t.TempDir(), "exported.tar.gz")
	exportExtension = true
	exportOutput = outPath
	if err := exportCmd.Flags().Set("service", "svc-b"); err != nil {
		t.Fatalf("set --service: %v", err)
	}
	t.Cleanup(func() { _ = exportCmd.Flags().Set("service", "") })

	if err := runExport(exportCmd, []string{"shared-ext"}); err != nil {
		t.Fatalf("runExport --extension -s svc-b failed: %v", err)
	}
	exportedMeta := readFileFromTarGz(t, outPath, "meta.yaml")
	if !strings.Contains(exportedMeta, `version: "2.0.0"`) {
		t.Fatalf("expected exported meta.yaml from svc-b (v2.0.0), got:\n%s", exportedMeta)
	}

	// 2. F-07-01：runImportExtension 经真实 API 预览 svc-a（存在 v1.0.0）与 svc-c（不存在），并实际落盘确认
	arcPath := makeTestExtTarGz(t, "shared-ext", "9.0.0")
	client := NewAPIClient(ts.URL, "")

	var prevA api.ExtensionImportPreviewResponse
	if err := client.PostMultipartFile("/api/extensions/import", "file", arcPath, map[string]string{"service": "svc-a"}, &prevA); err != nil {
		t.Fatalf("preview svc-a: %v", err)
	}
	if !prevA.ExistsLocal || prevA.LocalVer != "1.0.0" || prevA.Service != "svc-a" {
		t.Fatalf("preview svc-a = %+v, want ExistsLocal=true LocalVer=1.0.0 Service=svc-a", prevA)
	}

	var prevC api.ExtensionImportPreviewResponse
	if err := client.PostMultipartFile("/api/extensions/import", "file", arcPath, map[string]string{"service": "svc-c"}, &prevC); err != nil {
		t.Fatalf("preview svc-c: %v", err)
	}
	if prevC.ExistsLocal || prevC.LocalVer != "" || prevC.Service != "svc-c" {
		t.Fatalf("preview svc-c = %+v, want ExistsLocal=false LocalVer='' Service=svc-c", prevC)
	}

	// 3. 经 runImportExtension + --service svc-c 真正导入落盘至 services/svc-c/extensions/shared-ext
	importExtension = true
	importService = "svc-c"
	importYes = true
	if err := runImportExtension(nil, client, arcPath); err != nil {
		t.Fatalf("runImportExtension svc-c failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(baseDir, "services", "svc-c", "extensions", "shared-ext", "meta.yaml")); err != nil {
		t.Fatalf("expected imported meta.yaml in svc-c: %v", err)
	}
}

func captureOrphansStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe failed: %v", err)
	}
	os.Stdout = w
	defer func() {
		os.Stdout = origStdout
	}()
	runErr := fn()
	_ = w.Close()
	os.Stdout = origStdout
	outBytes, _ := io.ReadAll(r)
	_ = r.Close()
	return string(outBytes), runErr
}

// TestCLIContract_OrphansRealAPIServer_L0101 验证 cli/orphans.go 对接真实 api.NewServer + guard.OrphanGuard 的端到端契约。
func TestCLIContract_OrphansRealAPIServer_L0101(t *testing.T) {
	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"

	snap := guard.NewProcessSnapshotEngine()
	// 使用 mode: "disabled" 确保无论宿主机还是容器 CI 环境，守护状态都确定性处于休眠态
	og := guard.NewOrphanGuard(t.TempDir(), config.OrphanGuardConfig{
		Mode:       "disabled",
		AutoAction: "notify",
	}, snap, guard.OrphanGuardHooks{NoPID1: true})

	srv := api.NewServer(cfg)
	srv.SetGuardEngines(snap, og, nil)
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()

	resetCommandGlobals(t)
	prevGetClient := getAPIClient
	getAPIClient = func() *APIClient { return NewAPIClient(ts.URL, "") }
	t.Cleanup(func() { getAPIClient = prevGetClient })

	// 1. runOrphansList（refresh=true 与 refresh=false 均正常对接真实 /api/system/orphans）
	for _, refresh := range []bool{true, false} {
		orphansRefresh = refresh
		out, err := captureOrphansStdout(t, func() error {
			return runOrphansList(orphansListCmd, nil)
		})
		if err != nil {
			t.Fatalf("runOrphansList(refresh=%v) failed: %v", refresh, err)
		}
		for _, want := range []string{"环境:", "守护状态: 休眠", "说明:", "当前未检测到孤儿进程。"} {
			if !strings.Contains(out, want) {
				t.Fatalf("runOrphansList(refresh=%v) stdout missing %q, got:\n%s", refresh, want, out)
			}
		}
	}

	// 2. runOrphansKill 离线非法 PID 校验（不触发网络请求）
	for _, badPID := range []string{"abc", "0", "1", "-5"} {
		err := runOrphansKill(orphansKillCmd, []string{badPID})
		if err == nil || !strings.Contains(err.Error(), "无效 PID") {
			t.Fatalf("runOrphansKill(%q) err = %v, want '无效 PID'", badPID, err)
		}
	}

	// 3. runOrphansKill 对接真实 /api/system/orphans/kill：未命中当前孤儿列表返回明确非 nil 错误（P-02-03）
	orphansForce = false
	if _, err := captureOrphansStdout(t, func() error {
		return runOrphansKill(orphansKillCmd, []string{"999999"})
	}); err == nil || !strings.Contains(err.Error(), "PID 999999 不在当前孤儿进程列表中") {
		t.Fatalf("runOrphansKill(999999) err = %v, want 'PID 999999 不在当前孤儿进程列表中'", err)
	}

	// 4. runOrphansClean 默认 scope=residual 对接真实后端
	orphansAll = false
	orphansYes = false
	orphansForce = false
	out, err := captureOrphansStdout(t, func() error {
		return runOrphansClean(orphansCleanCmd, nil)
	})
	if err != nil {
		t.Fatalf("runOrphansClean(residual) failed: %v", err)
	}
	if !strings.Contains(out, "批量清理完成（范围: residual）") {
		t.Fatalf("runOrphansClean(residual) stdout = %q, want residual summary", out)
	}

	// 5. runOrphansClean --all 无 --yes 在非 TTY 环境下必须本地拒绝
	origStdin := os.Stdin
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe for stdin failed: %v", err)
	}
	os.Stdin = pr
	t.Cleanup(func() {
		os.Stdin = origStdin
		_ = pr.Close()
		_ = pw.Close()
	})
	orphansAll = true
	orphansYes = false
	if err := runOrphansClean(orphansCleanCmd, nil); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("runOrphansClean(--all without --yes on non-TTY) err = %v, want '--yes' hint", err)
	}

	// 6. runOrphansClean --all --yes --force 对接真实后端成功返回
	orphansAll = true
	orphansYes = true
	orphansForce = true
	out, err = captureOrphansStdout(t, func() error {
		return runOrphansClean(orphansCleanCmd, nil)
	})
	if err != nil {
		t.Fatalf("runOrphansClean(--all --yes --force) failed: %v", err)
	}
	if !strings.Contains(out, "批量清理完成（范围: all）") {
		t.Fatalf("runOrphansClean(--all --yes --force) stdout = %q, want all summary", out)
	}
}

// TestRunOrphansList_TableFormattingAndErrors_L0101 覆盖非空孤儿表格渲染（截断/空字段/ignored）与 HTTP 错误分支。
func TestRunOrphansList_TableFormattingAndErrors_L0101(t *testing.T) {
	resetCommandGlobals(t)

	longCmd := strings.Repeat("x", 80)
	wantTruncated := strings.Repeat("x", 57) + "..."
	var lastQuery string
	failList := false
	failKill := false

	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("/api/system/orphans", func(w http.ResponseWriter, r *http.Request) {
		lastQuery = r.URL.RawQuery
		if failList {
			http.Error(w, `{"code":"INTERNAL_ERROR","message":"boom"}`, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(guard.OrphanOverviewResponse{
			Env:                guard.RuntimeEnvInfo{Runtime: "docker", PID: 1, IsPID1: true},
			Active:             true,
			AdaptiveStage:      "normal",
			CurrentIntervalSec: 30,
			Config:             config.OrphanGuardConfig{AutoAction: "reap_residual"},
			Orphans: []guard.OrphanProcessTree{
				{
					PID:           1234,
					ChildCount:    2,
					RiskCategory:  guard.RiskResidualStopped,
					OriginService: "web",
					VirtualSystem: "deb12",
					MemoryMB:      42.5,
					AgeSeconds:    120,
					Command:       longCmd,
				},
				{
					PID:           5678,
					ChildCount:    0,
					RiskCategory:  guard.RiskUnattributed,
					OriginService: "",
					VirtualSystem: "",
					MemoryMB:      1.0,
					AgeSeconds:    15,
					Ignored:       true,
					IgnoreReason:  "whitelist",
					Command:       "tail -f /dev/null",
				},
			},
		})
	})
	mux.HandleFunc("/api/system/orphans/kill", func(w http.ResponseWriter, r *http.Request) {
		if failKill {
			http.Error(w, `{"code":"INTERNAL_ERROR","message":"kill boom"}`, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(guard.KillResult{
			Requested:     1,
			Killed:        0,
			ReleasedMemMB: 0,
			Errors:        []string{"PID 5678: protected"},
		})
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()
	prevGetClient := getAPIClient
	getAPIClient = func() *APIClient { return NewAPIClient(ts.URL, "") }
	t.Cleanup(func() { getAPIClient = prevGetClient })

	// 1. 活跃态 + 表格渲染（长命令 57+"..." 截断 + 空服务/系统渲染为 "-" + ignored(whitelist)）
	orphansRefresh = true
	out, err := captureOrphansStdout(t, func() error {
		return runOrphansList(orphansListCmd, nil)
	})
	if err != nil {
		t.Fatalf("runOrphansList(active) failed: %v", err)
	}
	if lastQuery != "refresh=true" {
		t.Fatalf("query = %q, want refresh=true", lastQuery)
	}
	for _, want := range []string{
		"运行中 (normal, 30s)",
		"1234",
		"+2",
		"residual_stopped",
		"web",
		"deb12",
		wantTruncated,
		"5678",
		"ignored(whitelist)",
		"tail -f /dev/null",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("table output missing %q, got:\n%s", want, out)
		}
	}
	if strings.Contains(out, longCmd) {
		t.Fatalf("expected 80-char command to be truncated, got:\n%s", out)
	}
	// 验证第 2 条记录缺失 OriginService / VirtualSystem 时按列渲染为 "-"
	foundRow5678 := false
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "5678") {
			foundRow5678 = true
			fields := strings.Fields(line)
			if len(fields) < 5 || fields[3] != "-" || fields[4] != "-" {
				t.Fatalf("expected '-' placeholders for empty service/system, got fields=%q", fields)
			}
		}
	}
	if !foundRow5678 {
		t.Fatalf("row for PID 5678 not found in output:\n%s", out)
	}

	// 2. orphansRefresh=false 时不附加 refresh=true
	orphansRefresh = false
	if _, err := captureOrphansStdout(t, func() error {
		return runOrphansList(orphansListCmd, nil)
	}); err != nil {
		t.Fatalf("runOrphansList(refresh=false) failed: %v", err)
	}
	if lastQuery != "" {
		t.Fatalf("query = %q when refresh=false, want empty", lastQuery)
	}

	// 3. runOrphansClean 返回警告列表时输出警告行
	orphansAll = false
	out, err = captureOrphansStdout(t, func() error {
		return runOrphansClean(orphansCleanCmd, nil)
	})
	if err != nil {
		t.Fatalf("runOrphansClean with warnings failed: %v", err)
	}
	if !strings.Contains(out, "警告: PID 5678: protected") {
		t.Fatalf("expected warning line in stdout, got:\n%s", out)
	}

	// 4. HTTP 500 异常路径（list / kill / clean）
	failList = true
	if _, err := captureOrphansStdout(t, func() error {
		return runOrphansList(orphansListCmd, nil)
	}); err == nil || !strings.Contains(err.Error(), "获取孤儿进程状态失败") {
		t.Fatalf("runOrphansList(500) err = %v, want '获取孤儿进程状态失败'", err)
	}
	failList = false

	failKill = true
	if _, err := captureOrphansStdout(t, func() error {
		return runOrphansKill(orphansKillCmd, []string{"1234"})
	}); err == nil || !strings.Contains(err.Error(), "终止孤儿进程失败") {
		t.Fatalf("runOrphansKill(500) err = %v, want '终止孤儿进程失败'", err)
	}
	if _, err := captureOrphansStdout(t, func() error {
		return runOrphansClean(orphansCleanCmd, nil)
	}); err == nil || !strings.Contains(err.Error(), "批量清理孤儿进程失败") {
		t.Fatalf("runOrphansClean(500) err = %v, want '批量清理孤儿进程失败'", err)
	}
}
