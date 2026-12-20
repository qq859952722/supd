package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/watch"
)

// TestExtensionProviderDiscoveryRace 验证 B-06-1：并发 SetDiscovery 与读/写操作无数据竞争
func TestExtensionProviderDiscoveryRace(t *testing.T) {
	baseDir := t.TempDir()
	extDir := filepath.Join(baseDir, "extensions", "demo-ext")
	if err := os.MkdirAll(extDir, 0755); err != nil {
		t.Fatal(err)
	}
	extYAML := "name: demo-ext\nversion: 1.0.0\nruntime: bash\nentry: run.sh\n"
	if err := os.WriteFile(filepath.Join(extDir, "extension.yaml"), []byte(extYAML), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "run.sh"), []byte("#!/bin/sh\necho ok\n"), 0755); err != nil {
		t.Fatal(err)
	}

	disc := watch.NewDiscovery(baseDir, filepath.Join(baseDir, "logs"))
	res := disc.Scan()
	provider := &CoreExtensionProvider{
		Discovery: res,
		BaseDir:   baseDir,
	}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				switch id % 3 {
				case 0:
					d := watch.NewDiscovery(baseDir, filepath.Join(baseDir, "logs"))
					provider.SetDiscovery(d.Scan())
				case 1:
					_ = provider.ListExtensions()
					_, _ = provider.GetExtension("demo-ext")
				case 2:
					_ = provider.UpdateExtension("demo-ext", &config.ExtensionMeta{
						Name:        "demo-ext",
						Version:     fmt.Sprintf("1.0.%d", j),
						Runtime:     "bash",
						Entry:       "run.sh",
						Concurrency: "replace",
					}, "")
				}
			}
		}(i)
	}
	wg.Wait()
}

// TestSettingsProviderConcurrentUpdateRace 验证 B-06-2：并发更新 Settings 与读取系统状态无数据竞争
func TestSettingsProviderConcurrentUpdateRace(t *testing.T) {
	baseDir := t.TempDir()
	cfgPath := filepath.Join(baseDir, "config.yaml")
	cfg := &config.Config{
		Settings: config.Settings{
			HTTPListen: "127.0.0.1:7979",
			AuthMode:   "none",
			LogLevel:   "info",
		},
	}
	config.SetDefaults(cfg)
	if err := os.WriteFile(cfgPath, []byte("settings:\n  http_listen: \"127.0.0.1:7979\"\n  auth_mode: none\n"), 0600); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(cfg)
	sp := &ConfigSettingsProvider{
		Config:  cfg,
		BaseDir: baseDir,
	}
	srv.SetProviders(nil, nil, nil, nil, nil, sp, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	h := srv.Router()

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 15; j++ {
				if id%2 == 0 {
					level := "info"
					if j%2 == 1 {
						level = "debug"
					}
					_ = sp.ApplySettingsJSON([]byte(fmt.Sprintf(`{"log_level":%q}`, level)))
				} else {
					_ = sp.GetSettings()
					req := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
					rr := httptest.NewRecorder()
					h.ServeHTTP(rr, req)
					if rr.Code != http.StatusOK {
						t.Errorf("GET /api/settings = %d, want 200", rr.Code)
					}
				}
			}
		}(i)
	}
	wg.Wait()
}
