package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadExtension_ExplicitZeroTimeoutRejected_E01(t *testing.T) {
	dir := t.TempDir()

	// 1. 显式写入 timeout_seconds: 0 必须报错，不能静默改写为默认 600
	explicitZero := filepath.Join(dir, "explicit-zero.yaml")
	if err := os.WriteFile(explicitZero, []byte(`
name: test-ext
version: 1.0.0
entry: run.sh
timeout_seconds: 0
`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadExtension(explicitZero); err == nil || !strings.Contains(err.Error(), "timeout_seconds") {
		t.Fatalf("expected timeout_seconds error for explicit 0, got %v", err)
	}

	// 2. 省略 timeout_seconds 应正常走默认 600 且 TimeoutOmitted=true
	omitted := filepath.Join(dir, "omitted.yaml")
	if err := os.WriteFile(omitted, []byte(`
name: test-ext
version: 1.0.0
entry: run.sh
`), 0600); err != nil {
		t.Fatal(err)
	}
	meta, err := LoadExtension(omitted)
	if err != nil {
		t.Fatalf("expected omitted timeout_seconds to load, got %v", err)
	}
	if !meta.TimeoutOmitted || meta.TimeoutSeconds != DefaultExtensionTimeoutSeconds {
		t.Fatalf("expected TimeoutOmitted=true and TimeoutSeconds=%d, got omitted=%v timeout=%d",
			DefaultExtensionTimeoutSeconds, meta.TimeoutOmitted, meta.TimeoutSeconds)
	}
}

func TestValidateExplicitZeroGuardFieldsJSON_C01(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name:    "explicit zero orphan confirm_seconds",
			body:    `{"orphan_guard":{"confirm_seconds":0}}`,
			wantErr: "confirm_seconds",
		},
		{
			name:    "explicit zero storage disk_warn_percent",
			body:    `{"storage_guard":{"disk_warn_percent":0}}`,
			wantErr: "disk_warn_percent",
		},
		{
			name:    "omitted fields allowed",
			body:    `{"log_level":"info"}`,
			wantErr: "",
		},
		{
			name:    "positive values allowed",
			body:    `{"orphan_guard":{"confirm_seconds":3},"storage_guard":{"disk_warn_percent":85}}`,
			wantErr: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateExplicitZeroGuardFieldsJSON([]byte(tc.body))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected nil error, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

// C-09 / K-01-1 回归测试：service.yaml 与 meta.yaml 的 runtime 别名在配置加载/校验期即拦截非法格式。
func TestValidateServiceAndExtension_RuntimeAlias_C09(t *testing.T) {
	validAliases := []string{"bash", "python3", "node-20", "py_3.11"}
	for _, a := range validAliases {
		sc := &ServiceConfig{Name: "demo", Version: "1.0.0", Command: []string{"app.py"}, Runtime: a}
		if err := ValidateService(sc); err != nil {
			t.Errorf("expected valid service runtime %q, got %v", a, err)
		}
		em := &ExtensionMeta{Name: "ext", Version: "1.0.0", Entry: "run.sh", Runtime: a, TimeoutSeconds: 60}
		SetExtensionDefaults(em)
		if err := ValidateExtension(em); err != nil {
			t.Errorf("expected valid extension runtime %q, got %v", a, err)
		}
	}

	invalidAliases := []string{"/bin/bash", "../python", "bad alias", "-bad", "a/b"}
	for _, a := range invalidAliases {
		sc := &ServiceConfig{Name: "demo", Version: "1.0.0", Command: []string{"app.py"}, Runtime: a}
		if err := ValidateService(sc); err == nil || !strings.Contains(err.Error(), "runtime") {
			t.Errorf("expected invalid service runtime %q to fail, got %v", a, err)
		}
		em := &ExtensionMeta{Name: "ext", Version: "1.0.0", Entry: "run.sh", Runtime: a, TimeoutSeconds: 60}
		SetExtensionDefaults(em)
		if err := ValidateExtension(em); err == nil || !strings.Contains(err.Error(), "runtime") {
			t.Errorf("expected invalid extension runtime %q to fail, got %v", a, err)
		}
	}
}

// E-07 / A-12-2 回归测试：不同 baseDir 构建运行时注册表时，prune 互不删除对方的 WARN 去重记录。
func TestRuntimeWarnDedup_IsolatedByScope_E07(t *testing.T) {
	resetRuntimeWarnDedup()
	defer resetRuntimeWarnDedup()

	dirA := t.TempDir()
	dirB := t.TempDir()

	// dirA 有不可用 runtime，首次构建记录至 dirA 作用域
	BuildRegistryAt(dirA, map[string]string{"missing-rt": "/nonexistent/missing-rt"}, nil)
	// dirB 无不可用 runtime，其 prune 不应清除 dirA 的去重记录
	BuildRegistryAt(dirB, nil, nil)

	entry := &RuntimeEntry{
		Alias:             "missing-rt",
		Path:              "/nonexistent/missing-rt",
		Source:            RuntimeSourceConfig,
		UnavailableReason: "not_found",
	}
	if warnRuntimeOnce(filepath.Clean(dirA), entry) {
		t.Fatal("expected dirA dedup entry to survive dirB registry build")
	}
}
