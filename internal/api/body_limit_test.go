package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/guard"
	"github.com/supdorg/supd/internal/store"
	"github.com/supdorg/supd/internal/watch"
)

type stubOperationProviderD0601 struct{}

func (s *stubOperationProviderD0601) ListOperations(context.Context) ([]OperationCard, error) {
	return nil, nil
}
func (s *stubOperationProviderD0601) GetOperation(context.Context, string) (*OperationDetail, bool) {
	return nil, false
}
func (s *stubOperationProviderD0601) RunOperation(_ context.Context, _ string, _ []byte, _ string) (*RunOperationResult, error) {
	return &RunOperationResult{ExecutionID: "exec-1"}, nil
}
func (s *stubOperationProviderD0601) ListExecutions(context.Context, int, int) ([]store.ExecutionDetail, error) {
	return nil, nil
}
func (s *stubOperationProviderD0601) GetExecution(context.Context, string) (*store.ExecutionDetail, bool) {
	return nil, false
}
func (s *stubOperationProviderD0601) DeleteExecution(context.Context, string) (bool, error) {
	return false, nil
}
func (s *stubOperationProviderD0601) DeleteAllExecutions(context.Context) error { return nil }

func newBodyLimitTestServer(t *testing.T, maxUploadMB int) (*Server, string) {
	t.Helper()
	baseDir := t.TempDir()

	// 创建服务 svc-a 与系统 deb 及可写文件目录，保证路由/存在性预检均通过，真正落到 body 解码层
	svcDir := filepath.Join(baseDir, "services", "svc-a")
	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte("name: svc-a\nversion: 1.0.0\ncommand: [\"/bin/true\"]\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "note.txt"), []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}

	sysDir := filepath.Join(baseDir, "systems", "deb")
	if err := os.MkdirAll(filepath.Join(sysDir, "rootfs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysDir, "system.yaml"), []byte("name: deb\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"
	cfg.Settings.MaxUploadSizeMB = maxUploadMB

	srv := NewServer(cfg)
	pv := NewPathValidator(baseDir)
	fp := &OsFileProvider{BaseDir: baseDir, PathValidator: pv}
	disc := watch.NewDiscovery(baseDir, "").Scan()

	stateProv := &fakeStateProvider{
		states: map[string]ServiceStateInfo{
			"svc-a": {
				Name:       "svc-a",
				State:      core.StateReady,
				ConfigPath: filepath.Join(svcDir, "service.yaml"),
			},
		},
	}
	svcOp := &fakeServiceOperator{}
	extProv := &fakeExtensionProvider{
		exts: map[string]*ExtensionInfo{
			"ext-g": {
				Name:    "ext-g",
				Enabled: true,
				Meta:    testBuildMeta("ext-g", true),
			},
			"ext-s": {
				Name:    "ext-s",
				Service: "svc-a",
				Enabled: true,
				Meta:    testBuildMeta("ext-s", true),
			},
		},
	}
	settingsProv := &fakeSettingsProvider{
		settings: &cfg.Settings,
	}

	srv.stateProvider = stateProv
	srv.serviceOperator = svcOp
	srv.extProvider = extProv
	srv.settingsProvider = settingsProv
	srv.fileProvider = fp
	srv.pathValidator = pv
	srv.virtualSystemProvider = &CoreVirtualSystemProvider{BaseDir: baseDir, Discovery: disc}
	srv.operationProvider = &stubOperationProviderD0601{}
	srv.storageGuard = guard.NewStorageGuard(baseDir, "", config.StorageGuardConfig{}, nil, guard.StorageGuardHooks{
		GetServices: func() map[string]guard.ServiceMeta {
			return map[string]guard.ServiceMeta{}
		},
	})
	return srv, baseDir
}

// TestJSONBodyLimit_OversizeReturns413_D0601 验证 D-06-01：
// 1) 全仓所有 JSON 端点（含原缺限流 6 处、原缺 413 映射 6 处、旧 decodeJSONBody* 9 处）超限均返回 413 FILE_TOO_LARGE；
// 2) POST /api/files 在 MaxUploadSizeMB=2 时可成功创建 >1MB（1.2MB）的文件（根治 1MB 隐形截断 Bug）；
// 3) allowEmpty=true 端点空 body 与纯空白合法通过、超限纯空白返回 413；
// 4) allowEmpty=false 端点空 body 与 r.Body==nil 返回 400 + "请求体不能为空"，畸形 JSON 返回 400。
func TestJSONBodyLimit_OversizeReturns413_D0601(t *testing.T) {
	srv, _ := newBodyLimitTestServer(t, 1) // 文件类上限 1MB，便于高效测试超限

	oversize1MB := `{"payload":"` + strings.Repeat("a", MaxConfigSize+64) + `"}`
	oversize64KB := `{"params":{"k":"` + strings.Repeat("a", maxRunBodyBytes+64) + `"}}`
	oversize256KB := `{"service":"` + strings.Repeat("a", guardMaxBodyBytes+64) + `"}`

	// 1) 全量超限测试：均必须返回 413 FILE_TOO_LARGE
	oversizeCases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		// 6 处原缺限流
		{"run_global_ext", http.MethodPost, "/api/extensions/ext-g/run", oversize1MB},
		{"run_service_ext", http.MethodPost, "/api/services/svc-a/extensions/ext-s/run", oversize1MB},
		{"rollback_file", http.MethodPost, "/api/files/rollback?path=services/svc-a/note.txt", oversize1MB},
		{"signal_service", http.MethodPost, "/api/services/svc-a/signal", oversize1MB},
		{"update_system", http.MethodPut, "/api/systems/deb", oversize1MB},
		{"clone_system", http.MethodPost, "/api/systems/deb/clone", oversize1MB},
		// 6 处原缺 413 映射
		{"write_file", http.MethodPut, "/api/files?path=services/svc-a/note.txt", oversize1MB},
		{"validate_file", http.MethodPost, "/api/files/validate?path=services/svc-a/note.txt", oversize1MB},
		{"update_service_config", http.MethodPut, "/api/services/svc-a/config", oversize1MB},
		{"update_settings", http.MethodPut, "/api/settings", oversize1MB},
		{"update_env", http.MethodPut, "/api/settings/env", oversize1MB},
		{"update_runtimes", http.MethodPut, "/api/settings/runtimes", oversize1MB},
		// 9 处旧 decodeJSONBody / decodeJSONBodyWithRaw
		{"auth_verify", http.MethodPost, "/api/auth/verify", oversize1MB},
		{"create_ext", http.MethodPost, "/api/extensions", oversize1MB},
		{"save_ext_env", http.MethodPut, "/api/extensions/ext-g/env", oversize1MB},
		{"create_svc_ext", http.MethodPost, "/api/services/svc-a/extensions", oversize1MB},
		{"update_svc_ext", http.MethodPut, "/api/services/svc-a/extensions/ext-s", oversize1MB},
		{"save_svc_ext_env", http.MethodPut, "/api/services/svc-a/extensions/ext-s/env", oversize1MB},
		{"create_file", http.MethodPost, "/api/files?path=services/svc-a/new.txt", oversize1MB},
		{"move_file", http.MethodPost, "/api/files/move?path=services/svc-a/note.txt", oversize1MB},
		{"create_service", http.MethodPost, "/api/services", oversize1MB},
		// 其余已收敛端点回归
		{"update_ext", http.MethodPut, "/api/extensions/ext-g", oversize1MB},
		{"save_svc_env", http.MethodPut, "/api/services/svc-a/env", oversize1MB},
		{"run_operation", http.MethodPost, "/api/operations/demo/run", oversize64KB},
		{"refresh_storage", http.MethodPost, "/api/system/storage/refresh", oversize256KB},
	}

	for _, tc := range oversizeCases {
		t.Run("oversize_"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			srv.Router().ServeHTTP(rec, req)
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("%s %s: expected 413, got %d (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "FILE_TOO_LARGE") {
				t.Fatalf("%s %s: expected FILE_TOO_LARGE, got body=%s", tc.method, tc.path, rec.Body.String())
			}
		})
	}

	// 2) POST /api/files 根治 1MB 隐形截断：MaxUploadSizeMB=2 时创建 1.2MB 文件必须成功
	t.Run("create_file_over_1mb_succeeds_under_2mb_limit", func(t *testing.T) {
		srv2, baseDir2 := newBodyLimitTestServer(t, 2)
		payload := strings.Repeat("x", 1200*1024) // ~1.2MB (> MaxConfigSize=1MB, < 2MB)
		body := `{"content":"` + payload + `"}`
		req := httptest.NewRequest(http.MethodPost, "/api/files?path=services/svc-a/big.txt", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv2.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /api/files (1.2MB under 2MB limit): expected 201, got %d (body=%s)", rec.Code, rec.Body.String())
		}
		written, err := os.ReadFile(filepath.Join(baseDir2, "services", "svc-a", "big.txt"))
		if err != nil {
			t.Fatalf("read created file: %v", err)
		}
		if len(written) != len(payload) {
			t.Fatalf("created file size = %d, want %d", len(written), len(payload))
		}
	})

	// 3) allowEmpty=true 端点：空 body / 纯空白合法通过，超限纯空白必须返回 413（不被误判为合法空请求）
	allowEmptyCases := []struct {
		name     string
		path     string
		maxBytes int64
	}{
		{"run_global_ext", "/api/extensions/ext-g/run", MaxConfigSize},
		{"run_service_ext", "/api/services/svc-a/extensions/ext-s/run", MaxConfigSize},
		{"run_operation", "/api/operations/demo/run", maxRunBodyBytes},
		{"refresh_storage", "/api/system/storage/refresh", guardMaxBodyBytes},
	}
	for _, tc := range allowEmptyCases {
		t.Run("allowEmpty_"+tc.name, func(t *testing.T) {
			for _, label := range []string{"empty", "whitespace"} {
				var body string
				if label == "whitespace" {
					body = "   \n\t  "
				}
				req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(body))
				rec := httptest.NewRecorder()
				srv.Router().ServeHTTP(rec, req)
				if rec.Code == http.StatusBadRequest || rec.Code == http.StatusRequestEntityTooLarge {
					t.Fatalf("%s (%s body): expected accepted, got %d (body=%s)", tc.path, label, rec.Code, rec.Body.String())
				}
			}
			// 超限纯空白必须返回 413 FILE_TOO_LARGE
			hugeSpaces := bytes.Repeat([]byte(" "), int(tc.maxBytes)+64)
			req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(hugeSpaces))
			rec := httptest.NewRecorder()
			srv.Router().ServeHTTP(rec, req)
			if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "FILE_TOO_LARGE") {
				t.Fatalf("%s (oversize whitespace): expected 413 FILE_TOO_LARGE, got %d (body=%s)", tc.path, rec.Code, rec.Body.String())
			}
		})
	}

	// 4) allowEmpty=false 端点：空 body、r.Body == nil 返回 400 + "请求体不能为空"；畸形 JSON 返回 400
	disallowEmptyCases := []struct {
		name   string
		method string
		path   string
	}{
		{"create_service", http.MethodPost, "/api/services"},
		{"update_settings", http.MethodPut, "/api/settings"},
		{"auth_verify", http.MethodPost, "/api/auth/verify"},
		{"signal_service", http.MethodPost, "/api/services/svc-a/signal"},
	}
	for _, tc := range disallowEmptyCases {
		t.Run("disallowEmpty_"+tc.name, func(t *testing.T) {
			// 空字符串 body
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(""))
			rec := httptest.NewRecorder()
			srv.Router().ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "请求体不能为空") {
				t.Fatalf("%s %s (empty): expected 400 + 请求体不能为空, got %d (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
			}

			// r.Body == nil
			reqNil := httptest.NewRequest(tc.method, tc.path, nil)
			reqNil.Body = nil
			recNil := httptest.NewRecorder()
			srv.Router().ServeHTTP(recNil, reqNil)
			if recNil.Code != http.StatusBadRequest || !strings.Contains(recNil.Body.String(), "请求体不能为空") {
				t.Fatalf("%s %s (nil body): expected 400 + 请求体不能为空, got %d (body=%s)", tc.method, tc.path, recNil.Code, recNil.Body.String())
			}

			// 畸形 JSON
			reqBad := httptest.NewRequest(tc.method, tc.path, strings.NewReader("{bad"))
			recBad := httptest.NewRecorder()
			srv.Router().ServeHTTP(recBad, reqBad)
			if recBad.Code != http.StatusBadRequest {
				t.Fatalf("%s %s (malformed): expected 400, got %d (body=%s)", tc.method, tc.path, recBad.Code, recBad.Body.String())
			}
		})
	}
}
