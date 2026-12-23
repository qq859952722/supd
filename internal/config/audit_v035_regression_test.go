package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// H-06-1 回归测试：父目录 symlink 指向外部且叶子不存在时，相对 source 必须被拒绝。
func TestResolveMountSpecs_ParentSymlinkMissingLeafRejected(t *testing.T) {
	outside := t.TempDir()
	owner := t.TempDir()
	linkPath := filepath.Join(owner, "escape")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Fatal(err)
	}
	_, err := ResolveMountSpecs(owner, []string{"escape/newleaf:/data"})
	if err == nil {
		t.Fatalf("expected error for relative mount source escaping via parent symlink")
	}
}

// K-02-1 回归测试：省略 timeout_seconds 时即使全局 hardLimit=400 仍应允许加载。
func TestLoadExtension_OmittedTimeoutWithLowerHardLimit(t *testing.T) {
	orig := getExtensionHardLimit()
	SetExtensionHardLimit(400)
	t.Cleanup(func() { SetExtensionHardLimit(orig) })

	dir := t.TempDir()
	metaPath := filepath.Join(dir, "meta.yaml")
	if err := os.WriteFile(metaPath, []byte("name: demo\nversion: 1.0.0\nentry: run.sh\n"), 0644); err != nil {
		t.Fatal(err)
	}
	meta, err := LoadExtension(metaPath)
	if err != nil {
		t.Fatalf("expected omitted timeout extension to load with hardLimit=400, got: %v", err)
	}
	if !meta.TimeoutOmitted {
		t.Fatalf("expected TimeoutOmitted=true")
	}
}

// HD-8 回归测试：http_listen 端口 0 必须被拒绝（构造有效基础配置避免被 auth_token 掩盖）。
func TestValidateConfig_RejectsPortZero(t *testing.T) {
	cfg := &Config{}
	SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"
	cfg.Settings.HTTPListen = ":8080"
	if err := ValidateConfig(cfg); err != nil {
		t.Fatalf("expected valid baseline config to pass, got: %v", err)
	}

	cfg.Settings.HTTPListen = ":0"
	err := ValidateConfig(cfg)
	if err == nil {
		t.Fatalf("expected port 0 to be rejected")
	}
	if !strings.Contains(err.Error(), "http_listen") {
		t.Fatalf("expected http_listen error, got: %v", err)
	}
}

// K-06-1 回归测试：显式 0 的正数守护阈值必须被 LoadConfig 的 validateExplicitZeroGuardFields 拒绝，
// 且未写该字段时能正常回填默认值并通过校验（避免被 auth_token 或其他校验掩盖）。
func TestLoadConfig_RejectsExplicitZeroGuardThresholds(t *testing.T) {
	dir := t.TempDir()
	okPath := filepath.Join(dir, "ok.yaml")
	if err := os.WriteFile(okPath, []byte("settings:\n  auth_mode: none\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(okPath); err != nil {
		t.Fatalf("expected baseline config without explicit zero to load, got: %v", err)
	}

	cfgPath := filepath.Join(dir, "config.yaml")
	raw := "settings:\n  auth_mode: none\n  storage_guard:\n    disk_warn_percent: 0\n"
	if err := os.WriteFile(cfgPath, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}
	_, err := LoadConfig(cfgPath)
	if err == nil {
		t.Fatalf("expected explicit zero disk_warn_percent to be rejected")
	}
	if !strings.Contains(err.Error(), "disk_warn_percent") || !strings.Contains(err.Error(), "got 0") {
		t.Fatalf("expected disk_warn_percent explicit zero error, got: %v", err)
	}
}
