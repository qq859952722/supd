package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// C-07 / A-14-03 回归测试：supd sys rm 在运行中 supd 指向同一 workdir 时委托 DELETE /api/systems/{name} 联动清扫孤儿；
// 指向不同 workdir 或 supd 离线时安全回退本地删除。
func TestRunSysRm_LinkageWithRunningSupd_C07(t *testing.T) {
	t.Run("same workdir delegates to running supd API", func(t *testing.T) {
		wd := t.TempDir()
		sysDir := filepath.Join(wd, "systems", "debian12")
		if err := os.MkdirAll(filepath.Join(sysDir, "rootfs"), 0755); err != nil {
			t.Fatal(err)
		}

		deleteCalled := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/system/status":
				_ = json.NewEncoder(w).Encode(map[string]any{"work_dir": wd})
			case r.Method == http.MethodDelete && r.URL.Path == "/api/systems/debian12":
				deleteCalled = true
				_ = os.RemoveAll(sysDir)
				w.WriteHeader(http.StatusNoContent)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		origClient := getAPIClient
		origWorkDir := workDir
		origForce := sysRmForce
		t.Cleanup(func() {
			getAPIClient = origClient
			workDir = origWorkDir
			sysRmForce = origForce
		})
		getAPIClient = func() *APIClient { return NewAPIClient(srv.URL, "") }
		workDir = wd
		sysRmForce = false

		if err := runSysRm(nil, []string{"debian12"}); err != nil {
			t.Fatalf("runSysRm failed: %v", err)
		}
		if !deleteCalled {
			t.Fatal("expected DELETE /api/systems/debian12 to be called for matching workdir")
		}
	})

	t.Run("different workdir falls back to local delete without touching remote", func(t *testing.T) {
		wd := t.TempDir()
		otherWD := t.TempDir()
		sysDir := filepath.Join(wd, "systems", "alpine")
		if err := os.MkdirAll(filepath.Join(sysDir, "rootfs"), 0755); err != nil {
			t.Fatal(err)
		}

		deleteCalled := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/system/status":
				_ = json.NewEncoder(w).Encode(map[string]any{"work_dir": otherWD})
			case r.Method == http.MethodDelete:
				deleteCalled = true
				w.WriteHeader(http.StatusNoContent)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		origClient := getAPIClient
		origWorkDir := workDir
		origForce := sysRmForce
		t.Cleanup(func() {
			getAPIClient = origClient
			workDir = origWorkDir
			sysRmForce = origForce
		})
		getAPIClient = func() *APIClient { return NewAPIClient(srv.URL, "") }
		workDir = wd
		sysRmForce = false

		if err := runSysRm(nil, []string{"alpine"}); err != nil {
			t.Fatalf("runSysRm failed: %v", err)
		}
		if deleteCalled {
			t.Fatal("must NOT call remote DELETE when workdir differs")
		}
		if _, err := os.Stat(sysDir); !os.IsNotExist(err) {
			t.Fatalf("expected local sysDir to be removed, err=%v", err)
		}
	})
}

// C-08 / P-02-01 回归测试：supd validate 无参校验工作目录时，CheckedFiles 列出所有被校验的配置文件。
func TestValidateServicesAndExtensions_ListsCheckedFiles_C08(t *testing.T) {
	wd := t.TempDir()
	svcDir := filepath.Join(wd, "services", "demo")
	extDir := filepath.Join(wd, "extensions", "hello")
	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(extDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte("name: demo\nversion: 1.0.0\ncommand: [\"/bin/true\"]\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "meta.yaml"), []byte("name: hello\nversion: 1.0.0\nentry: run.sh\n"), 0644); err != nil {
		t.Fatal(err)
	}

	res := ValidateResult{File: filepath.Join(wd, "config.yaml"), Valid: true}
	n := validateServicesAndExtensionsAt(wd, nil, &res)
	if n != 2 || len(res.CheckedFiles) != 2 {
		t.Fatalf("expected 2 checked files, got n=%d checked=%v errors=%v", n, res.CheckedFiles, res.Errors)
	}
	if res.CheckedFiles[0] != "services/demo/service.yaml" || res.CheckedFiles[1] != "extensions/hello/meta.yaml" {
		t.Fatalf("unexpected checked_files: %v", res.CheckedFiles)
	}
}
