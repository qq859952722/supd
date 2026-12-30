package config

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"sync"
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
	t.Cleanup(resetRuntimeWarnDedup)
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

type msgCountHandler struct {
	mu      sync.Mutex
	records map[string]int // msg -> count
}

func (h *msgCountHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *msgCountHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.records == nil {
		h.records = make(map[string]int)
	}
	h.records[r.Message]++
	return nil
}
func (h *msgCountHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *msgCountHandler) WithGroup(string) slog.Handler      { return h }
func (h *msgCountHandler) count(msg string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.records[msg]
}

// TestValidateAll_AliasCycleWarnDedup_A1201 验证 A-12-01：
// 1) 不存在二进制名环（a->b, b->a）仅告警 1 次/条目且不叠打 not_found WARN；
// 2) 命中 PATH 二进制名环（sh->bash, bash->sh）同样仅告警 1 次/条目且标记 alias_cycle；
// 3) 环修复后重新成环可再次告警；
// 4) 不同 baseDir 的构建互不影响 alias_cycle 去重状态。
func TestValidateAll_AliasCycleWarnDedup_A1201(t *testing.T) {
	const (
		cycleMsg    = "runtime alias cycle detected, please review runtime configuration"
		notFoundMsg = "runtime is not available; users of this alias will fail to start"
	)

	resetRuntimeWarnDedup()
	t.Cleanup(resetRuntimeWarnDedup)
	prev := slog.Default()
	h := &msgCountHandler{}
	slog.SetDefault(slog.New(h))
	defer slog.SetDefault(prev)

	dirA := t.TempDir()
	dirB := t.TempDir()

	// 场景 1：不存在二进制名环 a -> b, b -> a
	cycleCfg := map[string]string{"a": "b", "b": "a"}
	r1 := BuildRegistryAt(dirA, cycleCfg, nil)
	r2 := BuildRegistryAt(dirA, cycleCfg, nil)
	for _, alias := range []string{"a", "b"} {
		for _, r := range []*RuntimeRegistry{r1, r2} {
			e := r.entries[alias]
			if e == nil || e.Available || e.UnavailableReason != "alias_cycle" {
				t.Fatalf("alias %q expected Available=false, reason=alias_cycle, got %+v", alias, e)
			}
		}
	}
	if got := h.count(cycleMsg); got != 2 {
		t.Fatalf("expected exactly 2 alias_cycle WARNs (1 per alias) across 2 builds, got %d", got)
	}
	if got := h.count(notFoundMsg); got != 0 {
		t.Fatalf("alias_cycle entries must not double-warn as not_found, got %d not_found WARNs", got)
	}

	// 场景 4（交叉校验）：dirB 构建空注册表不影响 dirA 的 alias_cycle 去重状态
	BuildRegistryAt(dirB, nil, nil)
	BuildRegistryAt(dirA, cycleCfg, nil)
	if got := h.count(cycleMsg); got != 2 {
		t.Fatalf("dirB build must not clear dirA alias_cycle dedup state, got %d WARNs", got)
	}

	// 场景 3：修复环 → 再制造环 → 重新告警 1 次/条目（total=4）
	BuildRegistryAt(dirA, nil, nil)
	BuildRegistryAt(dirA, cycleCfg, nil)
	if got := h.count(cycleMsg); got != 4 {
		t.Fatalf("expected re-warn after cycle fixed and reintroduced (total 4), got %d", got)
	}

	// 场景 2：命中系统 PATH 二进制名的环（sh -> bash, bash -> sh）
	if _, err1 := exec.LookPath("sh"); err1 == nil {
		if _, err2 := exec.LookPath("bash"); err2 == nil {
			dirC := t.TempDir()
			pathCycle := map[string]string{"sh": "bash", "bash": "sh"}
			before := h.count(cycleMsg)
			rc1 := BuildRegistryAt(dirC, pathCycle, nil)
			rc2 := BuildRegistryAt(dirC, pathCycle, nil)
			for _, alias := range []string{"sh", "bash"} {
				for _, r := range []*RuntimeRegistry{rc1, rc2} {
					e := r.entries[alias]
					if e == nil || e.Available || e.UnavailableReason != "alias_cycle" {
						t.Fatalf("PATH cycle alias %q expected alias_cycle, got %+v", alias, e)
					}
				}
			}
			if got := h.count(cycleMsg) - before; got != 2 {
				t.Fatalf("expected 2 alias_cycle WARNs across 2 builds for PATH cycle, got %d", got)
			}
		}
	}
}