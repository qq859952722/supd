package api

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/extension"
	"github.com/supdorg/supd/internal/watch"
)

// TestParseHexIP_IPv6Loopback 验证 /proc/net/tcp6 中 ::1 等 IPv6 地址不再误映射为 "::"（F-02-001）。
func TestParseHexIP_IPv6Loopback(t *testing.T) {
	tests := []struct {
		hex  string
		want string
	}{
		{"00000000000000000000000000000000", "::"},
		{"00000000000000000000000001000000", "::1"},
		{"0000000000000000FFFF00000100007F", "127.0.0.1"},
	}
	for _, tt := range tests {
		if got := parseHexIP(tt.hex, "tcp6"); got != tt.want {
			t.Errorf("parseHexIP(%q, tcp6) = %q, want %q", tt.hex, got, tt.want)
		}
	}
}

// TestSaveHistory_NumericSortBeyond999 验证历史版本超过 999 后按整数版本淘汰，
// 不再因字典序 "v1000" < "v999" 误删最新快照（R-01-001）。
func TestSaveHistory_NumericSortBeyond999(t *testing.T) {
	base := t.TempDir()
	hist := t.TempDir()
	target := filepath.Join(base, "test.yaml")
	if err := os.WriteFile(target, []byte("cur: 1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	histDir := filepath.Join(hist, "test.yaml")
	if err := os.MkdirAll(histDir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, v := range []int{998, 999} {
		if err := os.WriteFile(filepath.Join(histDir, fmt.Sprintf("v%03d", v)), []byte("old"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	p := &OsFileProvider{
		BaseDir:     base,
		HistoryDir:  hist,
		MaxVersions: 2,
	}
	p.saveHistory(target)
	if _, err := os.Stat(filepath.Join(histDir, "v1000")); err != nil {
		t.Fatalf("expected v1000 to be retained after pruning, got err: %v", err)
	}
	if _, err := os.Stat(filepath.Join(histDir, "v998")); !os.IsNotExist(err) {
		t.Fatalf("expected oldest v998 to be pruned, got err: %v", err)
	}
}

// TestFileProvider_ValidateEnvRejectsBadKey 验证 K-05-001：file_provider 校验 env.yaml 拒绝含 '=' 键名。
func TestFileProvider_ValidateEnvRejectsBadKey(t *testing.T) {
	dir := t.TempDir()
	content := []byte("env:\n  \"BAD=KEY\":\n    value: \"1\"\n")
	if err := strictValidateByFileNameWithBase(dir, filepath.Join(dir, "services", "demo", "env.yaml"), content); err == nil {
		t.Fatal("expected ValidateEnv error for BAD=KEY in env.yaml, got nil")
	}
}

// TestFileProvider_MetaYmlSupported 验证 A-08-001：meta.yml 与 meta.yaml 同等参与校验和热重载判定。
func TestFileProvider_MetaYmlSupported(t *testing.T) {
	if !isReloadableConfigFile("/etc/supd/services/demo/extensions/ext-a/meta.yml") {
		t.Fatal("expected meta.yml to be reloadable")
	}
	dir := t.TempDir()
	badMeta := []byte("name: ext-a\nunknown_field: 1\n")
	if err := strictValidateByFileNameWithBase(dir, filepath.Join(dir, "extensions", "ext-a", "meta.yml"), badMeta); err == nil {
		t.Fatal("expected strict validation error for unknown_field in meta.yml")
	}
}

// TestCronProvider_ServiceExtensionNilEnabledIncluded 验证服务级扩展省略 enabled 时（nil 默认启用）仍出现在 cron 列表。
func TestCronProvider_ServiceExtensionNilEnabledIncluded(t *testing.T) {
	p := &CoreCronProvider{
		CronScheduler: extension.NewCronScheduler(nil),
		Discovery: &watch.DiscoveryResult{
			Services: map[string]*watch.ServiceEntry{
				"svc-a": {
					Name: "svc-a",
					Extensions: map[string]*watch.ExtensionEntry{
						"job-ext": {
							Name:        "job-ext",
							ServiceName: "svc-a",
							Meta: &config.ExtensionMeta{
								Name:    "job-ext",
								Enabled: nil,
								Triggers: config.Triggers{
									OnSchedule: []config.TriggerSchedule{
										{Cron: "*/5 * * * *", Action: "run"},
									},
								},
							},
						},
					},
				},
			},
		},
	}
	entries := p.ListCronEntries()
	if len(entries) != 1 || entries[0].Service != "svc-a" || entries[0].ExtensionName != "job-ext" {
		t.Fatalf("expected 1 cron entry for svc-a/job-ext with nil Enabled, got %+v", entries)
	}
}
