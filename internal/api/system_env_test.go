package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/watch"
)

func TestPathValidatorSystemsBoundary(t *testing.T) {
	baseDir := t.TempDir()
	sysDir := filepath.Join(baseDir, "systems", "deb")
	if err := os.MkdirAll(filepath.Join(sysDir, "rootfs", "etc"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysDir, "system.yaml"), []byte("name: deb\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysDir, "rootfs", "etc", "passwd"), []byte("root:x:0:0::/root:/bin/sh\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// 创建指向 rootfs 的符号链接测试逃逸拦截
	if err := os.Symlink(filepath.Join(sysDir, "rootfs", "etc", "passwd"), filepath.Join(baseDir, "services-link")); err != nil {
		t.Fatal(err)
	}

	v := NewPathValidator(baseDir)

	if _, err := v.Validate("systems/deb/system.yaml"); err != nil {
		t.Fatalf("expected systems/deb/system.yaml read allowed, got: %v", err)
	}
	if _, err := v.ValidateWritePath("systems/deb/system.yaml"); err != nil {
		t.Fatalf("expected systems/deb/system.yaml write allowed, got: %v", err)
	}
	if _, err := v.Validate("systems/deb/rootfs/etc/passwd"); err == nil {
		t.Fatal("expected systems/deb/rootfs/etc/passwd to be forbidden")
	}
	if _, err := v.ValidateWritePath("systems/deb/rootfs/etc/passwd"); err == nil {
		t.Fatal("expected write to rootfs to be forbidden")
	}
	if _, err := v.Validate("systems"); err == nil {
		t.Fatal("expected systems/ root listing to be forbidden")
	}
}

func TestStrictValidateSystemYAML(t *testing.T) {
	valid := []byte("name: deb\ndescription: Debian 12\nreadonly: true\nmounts:\n  - /mnt/data:/data:ro\n")
	if err := strictValidateByFileName("/etc/supd/systems/deb/system.yaml", valid); err != nil {
		t.Fatalf("expected valid system.yaml, got: %v", err)
	}

	unknownField := []byte("name: deb\nunknown_magic: 123\n")
	if err := strictValidateByFileName("/etc/supd/systems/deb/system.yaml", unknownField); err == nil {
		t.Fatal("expected unknown field in system.yaml to fail strict validation")
	}

	badMount := []byte("name: deb\nmounts:\n  - /a:/proc:rw\n")
	if err := strictValidateByFileName("/etc/supd/systems/deb/system.yaml", badMount); err == nil {
		t.Fatal("expected forbidden mount target /proc to fail validation")
	}
}

func TestVirtualSystemHTTPAPI(t *testing.T) {
	baseDir := t.TempDir()
	sysDir := filepath.Join(baseDir, "systems", "deb")
	if err := os.MkdirAll(filepath.Join(sysDir, "rootfs", "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysDir, "rootfs", "bin", "hello"), []byte("1234567890"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysDir, "system.yaml"), []byte("name: deb\ndescription: Debian\n"), 0644); err != nil {
		t.Fatal(err)
	}
	svcDir := filepath.Join(baseDir, "services", "web")
	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte("name: web\nversion: 1.0.0\ncommand: /bin/hello\nsystem: deb\n"), 0644); err != nil {
		t.Fatal(err)
	}

	disc := watch.NewDiscovery(baseDir, "").Scan()
	cfg := &config.Config{Settings: config.Settings{AuthMode: "none"}}
	srv := NewServer(cfg)
	srv.SetVirtualSystemProvider(&CoreVirtualSystemProvider{BaseDir: baseDir, Discovery: disc})

	// 1. GET /api/systems
	req := httptest.NewRequest(http.MethodGet, "/api/systems", nil)
	rr := httptest.NewRecorder()
	srv.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/systems status = %d, body = %s", rr.Code, rr.Body.String())
	}
	var listResp struct {
		Systems []VirtualSystemItem `json:"systems"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Systems) != 1 || listResp.Systems[0].Name != "deb" || len(listResp.Systems[0].BoundServices) != 1 {
		t.Fatalf("unexpected list response: %+v", listResp.Systems)
	}

	// 2. DELETE /api/systems/deb while in use -> 409 SYSTEM_IN_USE
	req = httptest.NewRequest(http.MethodDelete, "/api/systems/deb", nil)
	rr = httptest.NewRecorder()
	srv.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusConflict {
		t.Fatalf("DELETE in-use system status = %d, want 409, body = %s", rr.Code, rr.Body.String())
	}

	// 3. POST /api/systems/deb/clone -> 201
	cloneBody := bytes.NewBufferString(`{"target_name":"deb-copy","description":"Cloned"}`)
	req = httptest.NewRequest(http.MethodPost, "/api/systems/deb/clone", cloneBody)
	rr = httptest.NewRecorder()
	srv.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("POST clone status = %d, want 201, body = %s", rr.Code, rr.Body.String())
	}

	// 4. PUT /api/systems/deb-copy -> 200
	putBody := bytes.NewBufferString(`{"description":"Updated","readonly":true,"inherit_host_net_files":true,"env":{"FOO":"BAR"},"mounts":[]}`)
	req = httptest.NewRequest(http.MethodPut, "/api/systems/deb-copy", putBody)
	rr = httptest.NewRecorder()
	srv.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT update status = %d, want 200, body = %s", rr.Code, rr.Body.String())
	}

	// 5. DELETE /api/systems/deb-copy (unused) -> 200
	req = httptest.NewRequest(http.MethodDelete, "/api/systems/deb-copy", nil)
	rr = httptest.NewRecorder()
	srv.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("DELETE unused clone status = %d, want 200, body = %s", rr.Code, rr.Body.String())
	}

	// 6. POST /api/systems/import (multipart tar.gz with /etc/os-release) -> 201 + OS detection
	var tarBuf bytes.Buffer
	gzw := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gzw)
	osRelease := []byte("ID=debian\nPRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\n")
	if err := tw.WriteHeader(&tar.Header{Name: "etc/os-release", Mode: 0644, Size: int64(len(osRelease))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(osRelease); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gzw.Close()

	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("name", "uploaded-deb")
	_ = mw.WriteField("description", "Uploaded Debian 12")
	fw, err := mw.CreateFormFile("file", "debian12-slim.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(tarBuf.Bytes())
	_ = mw.Close()

	req = httptest.NewRequest(http.MethodPost, "/api/systems/import", &mpBuf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rr = httptest.NewRecorder()
	srv.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("POST /api/systems/import status = %d, want 201, body = %s", rr.Code, rr.Body.String())
	}
	var imported VirtualSystemItem
	if err := json.Unmarshal(rr.Body.Bytes(), &imported); err != nil {
		t.Fatal(err)
	}
	if imported.Name != "uploaded-deb" || imported.OSID != "debian" || imported.OSName != "Debian GNU/Linux 12 (bookworm)" {
		t.Fatalf("unexpected imported system: %+v", imported)
	}
}

// TestVirtualSystem_RejectsNameOver64Chars_K0501 验证 K-05-01：
// API ImportSystem / CloneSystem / UpdateSystem 统一拒绝超过 64 字符的虚拟系统名（返回 400）。
func TestVirtualSystem_RejectsNameOver64Chars_K0501(t *testing.T) {
	baseDir := t.TempDir()
	sysDir := filepath.Join(baseDir, "systems", "deb")
	if err := os.MkdirAll(filepath.Join(sysDir, "rootfs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysDir, "system.yaml"), []byte("name: deb\n"), 0644); err != nil {
		t.Fatal(err)
	}

	disc := watch.NewDiscovery(baseDir, "").Scan()
	srv := NewServer(&config.Config{Settings: config.Settings{AuthMode: "none"}})
	srv.SetVirtualSystemProvider(&CoreVirtualSystemProvider{BaseDir: baseDir, Discovery: disc})

	longName := "a" + strings.Repeat("b", 64) // 65 chars

	// 1. CloneSystem -> 400
	cloneReq := httptest.NewRequest(http.MethodPost, "/api/systems/deb/clone", bytes.NewBufferString(`{"target_name":"`+longName+`"}`))
	rr := httptest.NewRecorder()
	srv.router.ServeHTTP(rr, cloneReq)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("POST clone with 65-char target_name: status=%d want 400 body=%s", rr.Code, rr.Body.String())
	}

	// 2. ImportSystem (raw body) -> 400
	impReq := httptest.NewRequest(http.MethodPost, "/api/systems/import?name="+longName, bytes.NewBufferString("dummy"))
	rr = httptest.NewRecorder()
	srv.router.ServeHTTP(rr, impReq)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("POST import with 65-char name: status=%d want 400 body=%s", rr.Code, rr.Body.String())
	}

	// 3. UpdateSystem -> 400
	updReq := httptest.NewRequest(http.MethodPut, "/api/systems/"+longName, bytes.NewBufferString(`{"description":"x"}`))
	rr = httptest.NewRecorder()
	srv.router.ServeHTTP(rr, updReq)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("PUT update with 65-char name: status=%d want 400 body=%s", rr.Code, rr.Body.String())
	}
}
