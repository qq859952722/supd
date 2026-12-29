package api

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"testing"
	"time"
)

type stubSystemProvider struct{}

func (stubSystemProvider) GetSystemStatus() SystemStatusInfo {
	return SystemStatusInfo{
		StartTime:  time.Now().Add(-time.Minute),
		Version:    "test",
		Uptime:     60,
		HTTPListen: ":7979",
		AuthMode:   "none",
	}
}

func TestHandleSystemStatus_IncludesLoadAverage(t *testing.T) {
	server := NewServer(nil)
	server.systemProvider = stubSystemProvider{}

	req := httptest.NewRequest(http.MethodGet, "/api/system/status", nil)
	rec := httptest.NewRecorder()
	server.Router().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp SystemStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response failed: %v", err)
	}

	if runtime.GOOS == "linux" {
		if len(resp.LoadAverage) != 3 {
			t.Fatalf("expected 3 load_average values on linux, got %v", resp.LoadAverage)
		}
		for i, v := range resp.LoadAverage {
			if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
				t.Errorf("load_average[%d] invalid: %v", i, v)
			}
			// 保留两位小数精度
			if math.Abs(v*100-math.Round(v*100)) > 1e-9 {
				t.Errorf("load_average[%d] not rounded to 2 decimals: %v", i, v)
			}
		}
	}
}

// E-08 / G-06-02 回归测试：fallback 资源采集（collectProcessResources）必须显式标记 MemoryMetric="rss"，
// 防止前端 ?? 'pss' 回退误将 RSS 显示为 PSS。
func TestCollectProcessResources_SetsMemoryMetricRSS_E08(t *testing.T) {
	res, err := collectProcessResources(os.Getpid())
	if err != nil {
		t.Fatalf("collectProcessResources(self) failed: %v", err)
	}
	if res.MemoryMetric != "rss" {
		t.Fatalf("expected MemoryMetric=%q, got %q", "rss", res.MemoryMetric)
	}
	if res.MemoryRSSMB != res.MemoryMB {
		t.Errorf("expected MemoryRSSMB == MemoryMB, got rss=%v mb=%v", res.MemoryRSSMB, res.MemoryMB)
	}
}
