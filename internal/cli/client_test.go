package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestAPIClient_202_204_503 验证 WP7-001：PostJSON/PutJSON 正确处理 202/204/503
func TestAPIClient_202_204_503(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/accepted":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "accepted"})
		case "/api/nocontent":
			w.WriteHeader(http.StatusNoContent)
		case "/api/busy":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]string{
					"code":    "SERVICE_BUSY",
					"message": "too many requests",
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewAPIClient(srv.URL, "")

	// 1. PostJSON 202 Accepted
	var postRes map[string]string
	if err := client.PostJSON("/api/accepted", map[string]string{"a": "b"}, &postRes); err != nil {
		t.Fatalf("PostJSON 202 should succeed, got: %v", err)
	}
	if postRes["status"] != "accepted" {
		t.Errorf("PostJSON 202 body = %v, want status=accepted", postRes)
	}

	// 2. PutJSON 202 Accepted
	var putRes map[string]string
	if err := client.PutJSON("/api/accepted", map[string]string{"a": "b"}, &putRes); err != nil {
		t.Fatalf("PutJSON 202 should succeed, got: %v", err)
	}
	if putRes["status"] != "accepted" {
		t.Errorf("PutJSON 202 body = %v, want status=accepted", putRes)
	}

	// 3. PostJSON & PutJSON 204 No Content (must not fail JSON decode)
	var emptyRes map[string]string
	if err := client.PostJSON("/api/nocontent", nil, &emptyRes); err != nil {
		t.Fatalf("PostJSON 204 should succeed, got: %v", err)
	}
	if err := client.PutJSON("/api/nocontent", nil, &emptyRes); err != nil {
		t.Fatalf("PutJSON 204 should succeed, got: %v", err)
	}

	// 4. PutJSON 503 Service Unavailable
	err := client.PutJSON("/api/busy", map[string]string{"x": "y"}, nil)
	if err == nil {
		t.Fatal("PutJSON 503 should return error")
	}
	if !strings.Contains(err.Error(), "并发超限") && !strings.Contains(err.Error(), "暂不可用") && !strings.Contains(err.Error(), "too many requests") {
		t.Errorf("PutJSON 503 error = %q, want parsed 503 error", err.Error())
	}
}
