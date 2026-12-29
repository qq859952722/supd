package config

import (
	"context"
	"log/slog"
	"os"
	"testing"
)

// captureHandler 捕获指定 key 出现的告警次数。
type captureHandler struct {
	attrs map[string]string
	count int
}

func (h *captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *captureHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Message != "runtime is not available; users of this alias will fail to start" {
		return nil
	}
	var alias, path string
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "alias" {
			alias, _ = a.Value.Any().(string)
		}
		if a.Key == "path" {
			path, _ = a.Value.Any().(string)
		}
		return true
	})
	if h.attrs["alias"] == alias && h.attrs["path"] == path {
		h.count++
	}
	return nil
}

func (h *captureHandler) WithAttrs(attrs []slog.Attr) slog.Handler { return h }
func (h *captureHandler) WithGroup(string) slog.Handler            { return h }

// TestValidateAll_WarnDedup 验证同一不可用 runtime 多次校验只告警一次，
// 且恢复可用后重新不可用可再次告警。
func TestValidateAll_WarnDedup(t *testing.T) {
	resetRuntimeWarnDedup()
	prev := slog.Default()
	handler := &captureHandler{attrs: map[string]string{"alias": "missing", "path": "/nonexistent/path"}}
	slog.SetDefault(slog.New(handler))
	defer slog.SetDefault(prev)

	configRT := map[string]string{"missing": "/nonexistent/path"}

	// 两次构建相同配置 → 只告警 1 次
	BuildRegistry(configRT, nil)
	BuildRegistry(configRT, nil)
	if handler.count != 1 {
		t.Errorf("dedup failed: expected 1 warning, got %d", handler.count)
	}

	// 路径变化 → 新 key → 允许再告警
	configRT2 := map[string]string{"missing": "/another/nonexistent"}
	handler2 := &captureHandler{attrs: map[string]string{"alias": "missing", "path": "/another/nonexistent"}}
	slog.SetDefault(slog.New(handler2))
	BuildRegistry(configRT2, nil)
	if handler2.count != 1 {
		t.Errorf("path change should re-warn: expected 1, got %d", handler2.count)
	}

	// 恢复可用（同一路径）→ 清除记录；再不可用（同一路径）→ 可重新告警。
	// 使用临时文件模拟同一路径的存在/缺失切换。
	tmpFile := t.TempDir() + "/flip"
	BuildRegistry(map[string]string{"missing": tmpFile}, nil) // 缺失：记录 key 但不用于本段断言
	slog.SetDefault(slog.New(&captureHandler{}))
	if err := os.WriteFile(tmpFile, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatalf("write tmp: %v", err)
	}
	flip := &captureHandler{attrs: map[string]string{"alias": "missing", "path": tmpFile}}
	slog.SetDefault(slog.New(flip))
	BuildRegistry(map[string]string{"missing": tmpFile}, nil) // 存在：恢复可用，清除
	if flip.count != 0 {
		t.Errorf("available should not warn: expected 0, got %d", flip.count)
	}
	if err := os.Remove(tmpFile); err != nil {
		t.Fatalf("remove tmp: %v", err)
	}
	slog.SetDefault(slog.New(flip))
	BuildRegistry(map[string]string{"missing": tmpFile}, nil) // 再缺失：重新告警
	if flip.count != 1 {
		t.Errorf("re-broken same path should re-warn: expected 1, got %d", flip.count)
	}
}

// TestRuntimeWarnDedup_Unit 去重原语语义。
func TestRuntimeWarnDedup_Unit(t *testing.T) {
	resetRuntimeWarnDedup()
	e := &RuntimeEntry{Alias: "a", Path: "p", Source: RuntimeSourceConfig, UnavailableReason: "not_found"}
	if !warnRuntimeOnce("", e) {
		t.Fatal("first warn should return true")
	}
	if warnRuntimeOnce("", e) {
		t.Fatal("second same-key warn should return false (dedup)")
	}
	e.UnavailableReason = "not_executable"
	if !warnRuntimeOnce("", e) {
		t.Fatal("reason change should allow re-warn")
	}
	// 恢复可用清除后，同一 key 可再告警
	clearRuntimeWarn("", &RuntimeEntry{Alias: "a", Path: "p", Source: RuntimeSourceConfig, UnavailableReason: "not_found"})
	if !warnRuntimeOnce("", &RuntimeEntry{Alias: "a", Path: "p", Source: RuntimeSourceConfig, UnavailableReason: "not_found"}) {
		t.Fatal("cleared key should allow re-warn")
	}
}