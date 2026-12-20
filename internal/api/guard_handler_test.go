package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/guard"
)

func newGuardTestServer(t *testing.T, withEngines bool) *Server {
	t.Helper()
	baseDir := t.TempDir()
	cfg := &config.Config{
		Settings: config.Settings{
			AuthMode:   "none",
			HTTPListen: "127.0.0.1:0",
		},
	}
	config.SetDefaults(cfg)
	srv := NewServer(cfg)

	if withEngines {
		snap := guard.NewProcessSnapshotEngine()
		og := guard.NewOrphanGuard(baseDir, cfg.Settings.OrphanGuard, snap, guard.OrphanGuardHooks{})
		svcDir := filepath.Join(baseDir, "services", "demo")
		_ = os.MkdirAll(svcDir, 0755)
		_ = os.WriteFile(filepath.Join(svcDir, "data.bin"), []byte("hello"), 0644)
		sg := guard.NewStorageGuard(baseDir, filepath.Join(baseDir, "logs"), cfg.Settings.StorageGuard, snap, guard.StorageGuardHooks{
			GetServices: func() map[string]guard.ServiceMeta {
				return map[string]guard.ServiceMeta{
					"demo": {
						Name:       "demo",
						ServiceDir: svcDir,
					},
				}
			},
		})
		srv.SetGuardEngines(snap, og, sg)
	}
	return srv
}

func TestGuardHandlers_NilEngines(t *testing.T) {
	srv := newGuardTestServer(t, false)
	h := srv.Router()

	// GET /api/system/orphans — returns 200 dormant overview even when nil
	req := httptest.NewRequest(http.MethodGet, "/api/system/orphans", nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/system/orphans nil engine = %d, want 200", rr.Code)
	}

	// GET /api/system/storage — returns 200 disabled overview when nil
	req = httptest.NewRequest(http.MethodGet, "/api/system/storage", nil)
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/system/storage nil engine = %d, want 200", rr.Code)
	}

	// POST endpoints return 500 when engine is nil
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/system/orphans/kill"},
		{http.MethodPost, "/api/system/orphans/ignore"},
		{http.MethodDelete, "/api/system/orphans/ignore?pid=1"},
		{http.MethodPost, "/api/system/storage/refresh"},
	} {
		req = httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(`{}`))
		rr = httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusInternalServerError {
			t.Errorf("%s %s nil engine = %d, want 500", tc.method, tc.path, rr.Code)
		}
	}
}

func TestGuardHandlers_AllSixEndpoints(t *testing.T) {
	srv := newGuardTestServer(t, true)
	h := srv.Router()

	// 1. GET /api/system/orphans?refresh=true
	req := httptest.NewRequest(http.MethodGet, "/api/system/orphans?refresh=true", nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/system/orphans = %d, want 200", rr.Code)
	}

	// 2. POST /api/system/orphans/kill — validation error then valid scope
	req = httptest.NewRequest(http.MethodPost, "/api/system/orphans/kill", bytes.NewBufferString(`{"scope":"invalid"}`))
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("POST kill invalid scope = %d, want 400", rr.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/system/orphans/kill", bytes.NewBufferString(`{"scope":"residual"}`))
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("POST kill residual = %d, want 200: %s", rr.Code, rr.Body.String())
	}

	// 3. POST /api/system/orphans/ignore — validation error then temporary ignore
	req = httptest.NewRequest(http.MethodPost, "/api/system/orphans/ignore", bytes.NewBufferString(`{"temporary":true,"pid":0}`))
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("POST ignore missing pid = %d, want 400", rr.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/system/orphans/ignore", bytes.NewBufferString(`{"temporary":false,"command":"dbus-daemon"}`))
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("POST ignore command whitelist = %d, want 200: %s", rr.Code, rr.Body.String())
	}

	// 4. DELETE /api/system/orphans/ignore — validation error then valid unignore
	req = httptest.NewRequest(http.MethodDelete, "/api/system/orphans/ignore", nil)
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("DELETE ignore missing params = %d, want 400", rr.Code)
	}

	req = httptest.NewRequest(http.MethodDelete, "/api/system/orphans/ignore?command=dbus-daemon", nil)
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("DELETE ignore valid = %d, want 200: %s", rr.Code, rr.Body.String())
	}

	// 5. GET /api/system/storage
	req = httptest.NewRequest(http.MethodGet, "/api/system/storage", nil)
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/system/storage = %d, want 200", rr.Code)
	}

	// 6. POST /api/system/storage/refresh — valid and unknown service
	req = httptest.NewRequest(http.MethodPost, "/api/system/storage/refresh", bytes.NewBufferString(`{"service":"demo"}`))
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /api/system/storage/refresh demo = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	var refreshResp struct {
		Refreshed int `json:"refreshed"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&refreshResp); err != nil || refreshResp.Refreshed != 1 {
		t.Errorf("expected refreshed=1, got %+v err=%v", refreshResp, err)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/system/storage/refresh", bytes.NewBufferString(`{"service":"nonexistent"}`))
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Errorf("POST /api/system/storage/refresh nonexistent = %d, want 404", rr.Code)
	}
}
