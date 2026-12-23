package watch

import (
	"strings"
	"testing"

	"github.com/supdorg/supd/internal/config"
)

// A-06-1 回归测试：热重载保留损坏配置时，服务/扩展/虚拟系统各自输出准确语义的错误文案，
// 不得把扩展或虚拟系统错误套用 "service \"extension:...\"" 模板。
func TestReload_PreservedErrorMessagesByKind(t *testing.T) {
	svcCfgPath := "/tmp/services/web/service.yaml"
	oldRes := &DiscoveryResult{
		Services: map[string]*ServiceEntry{
			"web": {
				Name:       "web",
				ConfigPath: svcCfgPath,
				Config:     &config.ServiceConfig{Name: "web", Command: []string{"/bin/true"}},
			},
			"api": {
				Name:   "api",
				Config: &config.ServiceConfig{Name: "api", Command: []string{"/bin/true"}},
				Extensions: map[string]*ExtensionEntry{
					"svc-ext": {Name: "svc-ext", Meta: &config.ExtensionMeta{Name: "svc-ext", Entry: "run.sh"}},
				},
			},
		},
		GlobalExts: map[string]*ExtensionEntry{
			"global-ext": {Name: "global-ext", Meta: &config.ExtensionMeta{Name: "global-ext", Entry: "run.sh"}},
		},
		Systems: map[string]*SystemEntry{
			"alpine-sys": {Name: "alpine-sys", Config: &config.SystemConfig{Name: "alpine-sys"}},
		},
	}
	newRes := &DiscoveryResult{
		Services: map[string]*ServiceEntry{
			"web": {
				Name:       "web",
				ConfigPath: svcCfgPath,
				Config:     nil,
				ParseError: "yaml syntax error",
			},
			"api": {
				Name:   "api",
				Config: &config.ServiceConfig{Name: "api", Command: []string{"/bin/true"}},
				Extensions: map[string]*ExtensionEntry{
					"svc-ext": {Name: "svc-ext", Meta: nil, ParseError: "meta syntax error"},
				},
			},
		},
		GlobalExts: map[string]*ExtensionEntry{
			"global-ext": {Name: "global-ext", Meta: nil, ParseError: "meta syntax error"},
		},
		Systems: map[string]*SystemEntry{
			"alpine-sys": {Name: "alpine-sys", Config: nil, ParseError: "system syntax error"},
		},
		Errors: []DiscoveryError{
			{Path: svcCfgPath, Message: "yaml syntax error"},
		},
	}

	rm := NewReloadManager(nil)
	reloadRes := rm.Reload(oldRes, newRes)

	var msgs []string
	for _, err := range reloadRes.Errors {
		msgs = append(msgs, err.Error())
	}
	joined := strings.Join(msgs, "\n")

	wantSubstrings := []string{
		`service "web" config load failed, using old config`,
		`extension "global-ext" meta.yaml load failed, using old config`,
		`extension "api/svc-ext" meta.yaml load failed, using old config`,
		`system "alpine-sys" config load failed, using old config`,
	}
	for _, want := range wantSubstrings {
		if !strings.Contains(joined, want) {
			t.Errorf("missing expected error %q in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, `service "extension:`) || strings.Contains(joined, `service "system:`) {
		t.Errorf("unexpected mislabeled service error in:\n%s", joined)
	}
}
