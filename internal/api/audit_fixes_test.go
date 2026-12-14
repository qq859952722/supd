package api

import (
	"bytes"
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/supdorg/supd/internal/config"
)

// TestAuditFixes_DeleteServicePreservesData 验证 D-EX-001 修复：删除服务后 data/ 目录完好保留
func TestAuditFixes_DeleteServicePreservesData(t *testing.T) {
	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "demo")
	dataDir := filepath.Join(svcDir, "data")
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte("name: demo\ncommand: [sleep, '1']\n"), 0644); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(dataDir, "important.db")
	if err := os.WriteFile(sentinel, []byte("precious-user-data"), 0644); err != nil {
		t.Fatal(err)
	}

	s := NewServer(&config.Config{})
	s.pathValidator = NewPathValidator(baseDir)
	s.stateProvider = &mockStateProvider{
		states: map[string]ServiceStateInfo{
			"demo": {Name: "demo", State: "down", ConfigPath: filepath.Join(svcDir, "service.yaml")},
		},
	}

	req := httptest.NewRequest(http.MethodDelete, "/api/services/demo", nil)
	rec := httptest.NewRecorder()
	s.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/services/demo status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	// service.yaml 应已删除，但 data/important.db 必须完好保留
	if _, err := os.Stat(filepath.Join(svcDir, "service.yaml")); !os.IsNotExist(err) {
		t.Fatalf("expected service.yaml to be deleted")
	}
	got, err := os.ReadFile(sentinel)
	if err != nil || string(got) != "precious-user-data" {
		t.Fatalf("expected data/important.db preserved, got (%q, %v)", string(got), err)
	}
}

// TestAuditFixes_AlwaysTokenAllowsStaticAndDynamicUpdate 验证 D-02-001 与 D-02-002 修复
func TestAuditFixes_AlwaysTokenAllowsStaticAndDynamicUpdate(t *testing.T) {
	baseDir := t.TempDir()
	cfg := &config.Config{
		Settings: config.Settings{
			AuthMode:  "always_token",
			AuthToken: "secret-1",
		},
	}
	config.SetDefaults(cfg)
	sp := &ConfigSettingsProvider{Config: cfg, BaseDir: baseDir}
	s := NewServer(cfg)
	s.settingsProvider = sp

	// 1. 非 /api/ 静态路径在 always_token 模式下不得返回 401
	reqRoot := httptest.NewRequest(http.MethodGet, "/", nil)
	recRoot := httptest.NewRecorder()
	s.Router().ServeHTTP(recRoot, reqRoot)
	if recRoot.Code == http.StatusUnauthorized {
		t.Fatalf("GET / returned 401 in always_token mode, Web UI would be inaccessible")
	}

	// 2. 运行期更新 token 后立即生效
	if err := sp.UpdateSettings(&config.Settings{AuthMode: "always_token", AuthToken: "secret-2"}); err != nil {
		t.Fatalf("UpdateSettings failed: %v", err)
	}
	reqOld := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	reqOld.Header.Set("Authorization", "Bearer secret-1")
	recOld := httptest.NewRecorder()
	s.Router().ServeHTTP(recOld, reqOld)
	if recOld.Code != http.StatusUnauthorized {
		t.Fatalf("old token should be rejected with 401, got %d", recOld.Code)
	}

	reqNew := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	reqNew.Header.Set("Authorization", "Bearer secret-2")
	recNew := httptest.NewRecorder()
	s.Router().ServeHTTP(recNew, reqNew)
	if recNew.Code != http.StatusOK {
		t.Fatalf("new token should succeed with 200, got %d (body: %s)", recNew.Code, recNew.Body.String())
	}
}

// TestAuditFixes_CreateServiceExtensionRejectsInvalidName 验证 H-03-002 修复
func TestAuditFixes_CreateServiceExtensionRejectsInvalidName(t *testing.T) {
	s := NewServer(&config.Config{})
	s.extProvider = &CoreExtensionProvider{BaseDir: t.TempDir()}
	body := bytes.NewBufferString(`{"name":"ext1","version":"1.0.0","entry":"run.sh","actions":[{"id":"run","label":"Run"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/api/services/..evil/extensions", body)
	rec := httptest.NewRecorder()
	s.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid service name, got %d (body: %s)", rec.Code, rec.Body.String())
	}
}

// TestAuditFixes_DynamicAuthAlwaysMounted 验证 D-02-001 修复：
// 即使初始 AuthMode 为空，运行期切换为 always_token 也立即生效。
func TestAuditFixes_DynamicAuthAlwaysMounted(t *testing.T) {
	baseDir := t.TempDir()
	cfg := &config.Config{} // AuthMode 为空
	sp := &ConfigSettingsProvider{Config: cfg, BaseDir: baseDir}
	s := NewServer(cfg)
	s.settingsProvider = sp

	if err := sp.UpdateSettings(&config.Settings{AuthMode: "always_token", AuthToken: "tok-new"}); err != nil {
		t.Fatalf("UpdateSettings failed: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	rec := httptest.NewRecorder()
	s.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after enabling always_token dynamically, got %d", rec.Code)
	}
}

// TestAuditFixes_RespondProviderErrorHidesInternalDetails 验证 C-02-001 修复：
// 非 ServiceError 的底层错误不向客户端泄露内部路径。
func TestAuditFixes_RespondProviderErrorHidesInternalDetails(t *testing.T) {
	rec := httptest.NewRecorder()
	respondProviderError(rec, stderrors.New("open /etc/supd/secret/internal.db: permission denied"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "/etc/supd/secret") {
		t.Fatalf("internal path leaked in 500 response: %s", rec.Body.String())
	}
}

// TestAuditFixes_AuthVerifyReflectsRotatedToken 验证 D-02-001 修复：
// 运行期通过 PUT /api/settings 轮换 auth_token 后，POST /api/auth/verify 立即校验新 Token 并拒绝旧 Token。
func TestAuditFixes_AuthVerifyReflectsRotatedToken(t *testing.T) {
	baseDir := t.TempDir()
	cfg := &config.Config{
		Settings: config.Settings{
			AuthMode:  "always_token",
			AuthToken: "tok-old",
		},
	}
	sp := &ConfigSettingsProvider{Config: cfg, BaseDir: baseDir}
	ap := &ConfigAuthProvider{AuthToken: "tok-old"}
	s := NewServer(cfg)
	s.settingsProvider = sp
	s.authProvider = ap

	if err := sp.UpdateSettings(&config.Settings{AuthMode: "always_token", AuthToken: "tok-new"}); err != nil {
		t.Fatalf("UpdateSettings failed: %v", err)
	}

	// 新 token 应返回 valid: true
	reqNew := httptest.NewRequest(http.MethodPost, "/api/auth/verify", bytes.NewBufferString(`{"token":"tok-new"}`))
	recNew := httptest.NewRecorder()
	s.Router().ServeHTTP(recNew, reqNew)
	if recNew.Code != http.StatusOK || !strings.Contains(recNew.Body.String(), `"valid":true`) {
		t.Fatalf("expected valid:true for rotated token, got %d %s", recNew.Code, recNew.Body.String())
	}

	// 旧 token 应返回 valid: false
	reqOld := httptest.NewRequest(http.MethodPost, "/api/auth/verify", bytes.NewBufferString(`{"token":"tok-old"}`))
	recOld := httptest.NewRecorder()
	s.Router().ServeHTTP(recOld, reqOld)
	if recOld.Code != http.StatusOK || !strings.Contains(recOld.Body.String(), `"valid":false`) {
		t.Fatalf("expected valid:false for old token, got %d %s", recOld.Code, recOld.Body.String())
	}
}

// TestAuditFixes_ReloadEmptyErrorDetailsIsArray 验证 N-04-001 修复：
// POST /api/reload 无扫描错误时 error_details 序列化为 [] 而非 null。
func TestAuditFixes_ReloadEmptyErrorDetailsIsArray(t *testing.T) {
	baseDir := t.TempDir()
	s := NewServer(&config.Config{})
	s.watchProvider = &CoreWatchProvider{
		BaseDir: baseDir,
		LogDir:  t.TempDir(),
		Config:  &config.Config{},
	}
	req := httptest.NewRequest(http.MethodPost, "/api/reload", nil)
	rec := httptest.NewRecorder()
	s.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"error_details":null`) {
		t.Fatalf("expected error_details:[], got %s", rec.Body.String())
	}
}
