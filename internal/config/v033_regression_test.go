package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidateOrphanIgnoreCommands_CompatAndStrict(t *testing.T) {
	cfg := &Config{
		Settings: Settings{
			AuthMode: "none",
			OrphanGuard: OrphanGuardConfig{
				IgnoreCommands: []string{"*"},
			},
		},
	}
	SetDefaults(cfg)
	// 启动期校验保持向后兼容（Warn 而非硬拒绝）
	if err := ValidateConfig(cfg); err != nil {
		t.Fatalf("ValidateConfig must not hard-reject legacy wildcard ignore_commands: %v", err)
	}
	// supd validate 严格校验应返回错误提示迁移
	if err := ValidateOrphanIgnoreCommands(&cfg.Settings.OrphanGuard); err == nil {
		t.Fatal("ValidateOrphanIgnoreCommands should reject wildcard '*'")
	}
}

func TestSafeUnmarshal_TrailingDocSeparator(t *testing.T) {
	var out map[string]any
	if err := SafeUnmarshal([]byte("name: demo\n---\n"), &out, DefaultSafeYAMLOptions); err != nil {
		t.Fatalf("trailing empty '---' should be allowed, got: %v", err)
	}
	if err := SafeUnmarshal([]byte("name: demo\n--- # comment\n"), &out, DefaultSafeYAMLOptions); err != nil {
		t.Fatalf("trailing comment-only '---' should be allowed, got: %v", err)
	}
	if err := SafeUnmarshal([]byte("name: demo\n---\nother: true\n"), &out, DefaultSafeYAMLOptions); err == nil {
		t.Fatal("real multi-document YAML must still be rejected")
	}
}

func TestClassifyRuntimeFile_ShebangNamedDotSo(t *testing.T) {
	p := filepath.Join(t.TempDir(), "legit.so")
	if err := os.WriteFile(p, []byte("#!/bin/sh\necho ok\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := ClassifyRuntimeFile(p); err != nil {
		t.Fatalf("executable shebang script named legit.so should not be rejected: %v", err)
	}
}

func TestLoadExtension_TimeoutOmittedFlag(t *testing.T) {
	dir := t.TempDir()
	omittedPath := filepath.Join(dir, "omitted.yaml")
	omittedYAML := "name: demo\nversion: 1.0.0\nentry: run.sh\nruntime: sh\n"
	if err := os.WriteFile(omittedPath, []byte(omittedYAML), 0644); err != nil {
		t.Fatal(err)
	}
	metaOmitted, err := LoadExtension(omittedPath)
	if err != nil {
		t.Fatalf("LoadExtension omitted failed: %v", err)
	}
	if !metaOmitted.TimeoutOmitted || metaOmitted.TimeoutSeconds != DefaultExtensionTimeoutSeconds {
		t.Fatalf("expected TimeoutOmitted=true and TimeoutSeconds=%d, got omitted=%v timeout=%d",
			DefaultExtensionTimeoutSeconds, metaOmitted.TimeoutOmitted, metaOmitted.TimeoutSeconds)
	}

	explicitPath := filepath.Join(dir, "explicit.yaml")
	explicitYAML := "name: demo\nversion: 1.0.0\nentry: run.sh\nruntime: sh\ntimeout_seconds: 120\n"
	if err := os.WriteFile(explicitPath, []byte(explicitYAML), 0644); err != nil {
		t.Fatal(err)
	}
	metaExplicit, err := LoadExtension(explicitPath)
	if err != nil {
		t.Fatalf("LoadExtension explicit failed: %v", err)
	}
	if metaExplicit.TimeoutOmitted || metaExplicit.TimeoutSeconds != 120 {
		t.Fatalf("expected TimeoutOmitted=false and TimeoutSeconds=120, got omitted=%v timeout=%d",
			metaExplicit.TimeoutOmitted, metaExplicit.TimeoutSeconds)
	}
}
