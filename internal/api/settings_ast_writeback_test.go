package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/supdorg/supd/internal/config"
)

// C-02 / DEV-033 回归测试：config.yaml 写回保留用户手写头注释、段注释、行内注释与键顺序，同时准确反映修改与删除。
func TestConfigSettingsProvider_ASTWritebackPreservesComments_C02(t *testing.T) {
	baseDir := t.TempDir()
	cfgPath := filepath.Join(baseDir, "config.yaml")
	initial := `# 文件顶部的手写注释
settings:
  # 监听端口说明
  http_listen: ":7979" # 行内端口注释
  auth_mode: none
  log_level: info # 行内日志级别注释
  orphan_guard:
    confirm_seconds: 3 # 确认窗口注释
runtimes:
  # 自定义运行时段注释
  keep-rt: /bin/sh
  drop-rt: /bin/bash
`
	if err := os.WriteFile(cfgPath, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig initial failed: %v", err)
	}

	sp := &ConfigSettingsProvider{
		Config:  loaded,
		BaseDir: baseDir,
	}

	// 1. 修改 log_level 与 confirm_seconds
	if err := sp.ApplySettingsJSON([]byte(`{"log_level":"debug","orphan_guard":{"confirm_seconds":5}}`)); err != nil {
		t.Fatalf("ApplySettingsJSON failed: %v", err)
	}
	// 2. 删除一个 runtime
	if err := sp.UpdateRuntimesConfig(map[string]string{"keep-rt": "/bin/sh"}); err != nil {
		t.Fatalf("UpdateRuntimesConfig failed: %v", err)
	}

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	for _, wantComment := range []string{
		"# 文件顶部的手写注释",
		"# 监听端口说明",
		"# 行内端口注释",
		"# 行内日志级别注释",
		"# 确认窗口注释",
		"# 自定义运行时段注释",
	} {
		if !strings.Contains(content, wantComment) {
			t.Errorf("expected comment %q to be preserved in config.yaml:\n%s", wantComment, content)
		}
	}
	if strings.Contains(content, "drop-rt") {
		t.Errorf("expected deleted runtime drop-rt to be removed:\n%s", content)
	}

	// 3. 重新 LoadConfig 校验落盘内容完全合法且值已生效
	reloaded, err := config.LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig after AST writeback failed: %v\n%s", err, content)
	}
	if reloaded.Settings.LogLevel != "debug" {
		t.Errorf("expected log_level=debug, got %q", reloaded.Settings.LogLevel)
	}
	if reloaded.Settings.OrphanGuard.ConfirmSeconds != 5 {
		t.Errorf("expected confirm_seconds=5, got %d", reloaded.Settings.OrphanGuard.ConfirmSeconds)
	}
	if _, exists := reloaded.Runtimes["drop-rt"]; exists {
		t.Errorf("expected drop-rt removed after reload")
	}
	if reloaded.Runtimes["keep-rt"] != "/bin/sh" {
		t.Errorf("expected keep-rt preserved, got %q", reloaded.Runtimes["keep-rt"])
	}
}
