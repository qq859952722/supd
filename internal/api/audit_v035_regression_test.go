package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/logging"
)

// B-02-01 回归测试：当系统时钟回拨或同纳秒写入（now.Sub(refWall) <= lastNano）时，
// EventRingBuffer.Add 仍强制单调递增游标（lastNano+1），回滚钳制逻辑时本用例必失败。
func TestEventRingBuffer_MonotonicNano(t *testing.T) {
	ring := NewEventRingBuffer(DefaultEventRingCapacity)
	futureNano := time.Since(ring.refWall).Nanoseconds() + int64(time.Hour)
	ring.mu.Lock()
	ring.lastNano = futureNano
	ring.mu.Unlock()

	for i := 0; i < 5; i++ {
		ring.Add("service_state_changed", map[string]int{"i": i})
	}
	evts, _ := ring.Since(0, 100)
	if len(evts) != 5 {
		t.Fatalf("expected 5 events, got %d", len(evts))
	}
	for i := 0; i < len(evts); i++ {
		want := futureNano + int64(i+1)
		if evts[i].Nano != want {
			t.Fatalf("event[%d].Nano = %d, want %d (clamping failed)", i, evts[i].Nano, want)
		}
	}
}

// D-07-01 回归测试：PUT /api/services/{name}/config 中 service.yaml 的 name 与路径名不一致时必须返回 422 SERVICE_CONFIG_INVALID 且不落盘。
func TestUpdateServiceConfig_RejectsNameMismatch(t *testing.T) {
	baseDir := t.TempDir()
	cfgDir := filepath.Join(baseDir, "services", "svc-a")
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	cfgPath := filepath.Join(cfgDir, "service.yaml")
	orig := "name: svc-a\nversion: \"1.0\"\ncommand: [sleep, 1]\n"
	if err := os.WriteFile(cfgPath, []byte(orig), 0644); err != nil {
		t.Fatalf("write orig: %v", err)
	}

	server := NewServer(&config.Config{Settings: config.Settings{AuthMode: "none"}})
	server.stateProvider = &fakeStateProvider{
		states: map[string]ServiceStateInfo{
			"svc-a": {Name: "svc-a", State: core.ServiceState("down"), ConfigPath: cfgPath},
		},
	}
	server.pathValidator = NewPathValidator(baseDir)

	body, _ := json.Marshal(map[string]string{
		"content": "name: other-svc\nversion: \"1.0\"\ncommand: [sleep, 2]\n",
	})
	resp := doAPICall(t, server, http.MethodPut, "/api/services/svc-a/config", body)
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d (body: %s)", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "SERVICE_CONFIG_INVALID") || !strings.Contains(resp.Body.String(), "must match directory name") {
		t.Fatalf("unexpected error body: %s", resp.Body.String())
	}
	got, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if string(got) != orig {
		t.Fatalf("config file was modified on rejected request: got %q, want %q", string(got), orig)
	}
}

// P-03-01 回归测试：EventRingBuffer 绑定 RotatingLogWriter 后，事件必须以 {time,type,payload} JSON 行落盘至 events.log。
func TestEventRingBuffer_PersistsEventsLog(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "events.log")
	w, err := logging.NewRotatingLogWriter(logPath, 10, 3)
	if err != nil {
		t.Fatalf("NewRotatingLogWriter: %v", err)
	}

	ring := NewEventRingBuffer(DefaultEventRingCapacity)
	ring.SetEventLogger(w)
	ring.Add("service_state_changed", map[string]string{"service": "demo", "state": "up"})
	if err := w.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read events.log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 json line in events.log, got %d: %q", len(lines), string(data))
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("unmarshal events.log line: %v", err)
	}
	if rec["type"] != "service_state_changed" {
		t.Fatalf("type = %v, want service_state_changed", rec["type"])
	}
	if _, ok := rec["time"].(string); !ok || rec["time"] == "" {
		t.Fatalf("expected non-empty time field, got %v", rec["time"])
	}
	payload, ok := rec["payload"].(map[string]any)
	if !ok || payload["service"] != "demo" {
		t.Fatalf("unexpected payload: %v", rec["payload"])
	}
}
