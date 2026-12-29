package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/supdorg/supd/internal/config"
)

func TestPutSettings_RejectsExplicitZeroGuardFields_C01(t *testing.T) {
	baseDir := t.TempDir()
	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"

	sp := &ConfigSettingsProvider{
		Config:  cfg,
		BaseDir: baseDir,
	}
	server := NewServer(nil)
	server.settingsProvider = sp

	req := httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewBufferString(`{"orphan_guard":{"confirm_seconds":0}}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	server.Router().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for explicit confirm_seconds=0, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "confirm_seconds") {
		t.Fatalf("expected error body to mention confirm_seconds, got %s", rec.Body.String())
	}

	// 文件校验路径（validateFileContent config.yaml）同步拦截显式 0
	yamlContent := []byte("settings:\n  auth_mode: none\n  storage_guard:\n    disk_warn_percent: 0\n")
	if err := strictValidateByFileNameWithBase(baseDir, "config.yaml", yamlContent); err == nil || !strings.Contains(err.Error(), "disk_warn_percent") {
		t.Fatalf("expected validateFileContent to reject disk_warn_percent=0, got %v", err)
	}
}

func TestCreateExtension_RejectsExplicitZeroTimeout_E01(t *testing.T) {
	baseDir := t.TempDir()
	ep := &CoreExtensionProvider{BaseDir: baseDir}
	server := NewServer(nil)
	server.extProvider = ep

	// 1. JSON API 显式传 timeout_seconds: 0 必须返回 422
	body := `{"name":"zero-ext","version":"1.0.0","entry":"run.sh","timeout_seconds":0}`
	req := httptest.NewRequest(http.MethodPost, "/api/extensions", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	server.Router().ServeHTTP(rec, req)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for explicit timeout_seconds=0, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "timeout_seconds") {
		t.Fatalf("expected error body to mention timeout_seconds, got %s", rec.Body.String())
	}

	// 2. 文件校验路径 meta.yaml 显式写 timeout_seconds: 0 同样拦截
	metaYAML := []byte("name: zero-ext\nversion: 1.0.0\nentry: run.sh\ntimeout_seconds: 0\n")
	if err := strictValidateByFileNameWithBase(baseDir, "extensions/zero-ext/meta.yaml", metaYAML); err == nil || !strings.Contains(err.Error(), "timeout_seconds") {
		t.Fatalf("expected validateFileContent to reject explicit timeout_seconds=0, got %v", err)
	}
}
