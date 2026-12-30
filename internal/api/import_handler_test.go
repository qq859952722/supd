package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/archive"
	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/extension"
	"github.com/supdorg/supd/internal/watch"
)

// 本文件覆盖 §2.12.5 扩展两阶段导入流程（handleImportExtension / handleImportExtensionConfirm）：
//   - 正常导入流程（预览 → 确认 → 验证目录创建）
//   - 路径穿越防护（归档含 ../ 恶意条目）
//   - zip slip 防护（归档含 ../../etc/passwd 条目）
//   - 扩展已存在的冲突提示（预览返回 exists_local + local_version）
//   - 预览/确认阶段的错误场景（table-driven）

// --- mock ---

// mockExtensionProvider 导入测试用的 ExtensionProvider mock
type mockExtensionProvider struct {
	exts map[string]*ExtensionInfo
}

func (m *mockExtensionProvider) ListExtensions() []ExtensionInfo {
	out := make([]ExtensionInfo, 0, len(m.exts))
	for _, e := range m.exts {
		out = append(out, *e)
	}
	return out
}

func (m *mockExtensionProvider) GetExtension(name string) (*ExtensionInfo, bool) {
	e, ok := m.exts[name]
	if !ok {
		return nil, false
	}
	return e, true
}

// GetExtensionForService 按服务作用域精确查找。
// service 为空时退化为 GetExtension（导入预览检查"任意作用域存在即可"使用此路径）；
// service 非空时校验 exts[name].Service 是否等于 service。导入测试仅用单实例，
// 多服务同名场景由 adapters_test.go 中真实 CoreExtensionProvider 测试覆盖。
func (m *mockExtensionProvider) GetExtensionForService(service, name string) (*ExtensionInfo, bool) {
	if service == "" {
		return m.GetExtension(name)
	}
	e, ok := m.exts[name]
	if !ok {
		return nil, false
	}
	if e.Service != service {
		return nil, false
	}
	return e, true
}

func (m *mockExtensionProvider) CreateExtension(meta *config.ExtensionMeta, service string) error {
	return nil
}

func (m *mockExtensionProvider) UpdateExtension(name string, meta *config.ExtensionMeta, service string) error {
	return nil
}

func (m *mockExtensionProvider) DeleteExtension(name string, service string) error {
	return nil
}

func (m *mockExtensionProvider) SaveExtensionEnv(name string, envData *config.EnvFile, service string) error {
	return nil
}

func (m *mockExtensionProvider) RunExtension(ctx context.Context, name, actionID, service string, dryRun bool, env map[string]string) (*extension.RunResult, error) {
	return &extension.RunResult{}, nil
}

func (m *mockExtensionProvider) GetExtensionStatus(name, service string) (map[string]any, error) {
	return map[string]any{}, nil
}

// --- helpers ---

// validMetaYAML 合法的 meta.yaml 内容（通过 SetExtensionDefaults + ValidateExtension）
const validMetaYAML = `name: test-ext
version: "1.0.0"
entry: run.sh
runtime: shell
timeout_seconds: 60
concurrency: replace
`

// buildTarGz 构建 tar.gz 归档，files 为 文件名→内容 映射
func buildTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for name, content := range files {
		hdr := &tar.Header{Name: name, Mode: 0644, Size: int64(len(content))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header %q: %v", name, err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("write tar body %q: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar writer: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("close gzip writer: %v", err)
	}
	return buf.Bytes()
}

// newMultipartRequest 构建 multipart 上传请求；archive 为 nil 时不添加 file 字段
func newMultipartRequest(t *testing.T, url string, archive []byte, fields map[string]string) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("write field %q: %v", k, err)
		}
	}
	if archive != nil {
		part, err := mw.CreateFormFile("file", "archive.tar.gz")
		if err != nil {
			t.Fatalf("create form file: %v", err)
		}
		if _, err := part.Write(archive); err != nil {
			t.Fatalf("write archive: %v", err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, url, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

// createImportTestServer 创建带 mock extProvider 和临时 baseDir 的测试服务器
func createImportTestServer(t *testing.T) (*Server, *mockExtensionProvider, string) {
	t.Helper()
	baseDir := t.TempDir()
	s := NewServer(nil)
	prov := &mockExtensionProvider{exts: make(map[string]*ExtensionInfo)}
	s.extProvider = prov
	s.pathValidator = NewPathValidator(baseDir)
	return s, prov, baseDir
}

// --- 正常导入流程 ---

func TestImportTransactionPreservesLocalDataAndBacksUpTarget(t *testing.T) {
	baseDir := t.TempDir()
	targetDir := filepath.Join(baseDir, "services", "svc")
	if err := os.MkdirAll(filepath.Join(targetDir, "data"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "old.txt"), []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "data", "state"), []byte("local"), 0644); err != nil {
		t.Fatal(err)
	}
	archive := buildTarGz(t, map[string]string{"new.txt": "new"})
	backupDir, err := executeImportTransaction(importTransactionConfig{
		TargetDir: targetDir,
		Reader:    bytes.NewReader(archive),
		Name:      "svc",
		KeepData:  true,
	})
	if err != nil {
		t.Fatalf("executeImportTransaction: %v", err)
	}
	if backupDir == "" {
		t.Fatal("expected complete backup directory")
	}
	if data, err := os.ReadFile(filepath.Join(backupDir, "old.txt")); err != nil || string(data) != "old" {
		t.Fatalf("backup old content = %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(targetDir, "data", "state")); err != nil || string(data) != "local" {
		t.Fatalf("preserved data = %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(targetDir, "old.txt")); !os.IsNotExist(err) {
		t.Fatalf("old file should only remain in backup, stat err=%v", err)
	}
}

func TestImportTransactionValidationFailureLeavesTargetUntouched(t *testing.T) {
	baseDir := t.TempDir()
	targetDir := filepath.Join(baseDir, "extensions", "ext")
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "old.txt"), []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	archive := buildTarGz(t, map[string]string{"new.txt": "new"})
	_, err := executeImportTransaction(importTransactionConfig{
		TargetDir: targetDir,
		Reader:    bytes.NewReader(archive),
		Name:      "ext",
		Validator: func(string) error { return fmt.Errorf("invalid") },
	})
	if err == nil {
		t.Fatal("expected validation failure")
	}
	if data, readErr := os.ReadFile(filepath.Join(targetDir, "old.txt")); readErr != nil || string(data) != "old" {
		t.Fatalf("target changed after validation failure: %q, %v", data, readErr)
	}
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(targetDir), ".ext.staging-*"))
	if len(matches) != 0 {
		t.Fatalf("staging directories not cleaned: %v", matches)
	}
}

func TestCleanupImportBackupsRemovesOnlyExpired(t *testing.T) {
	baseDir := t.TempDir()
	targetDir := filepath.Join(baseDir, "services", "svc")
	oldBackup := targetDir + ".bak.old"
	recentBackup := targetDir + ".bak.recent"
	for _, dir := range []string{oldBackup, recentBackup} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	oldTime := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(oldBackup, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	cleanupImportBackups(targetDir, 7*24*time.Hour)
	if _, err := os.Stat(oldBackup); !os.IsNotExist(err) {
		t.Fatalf("expired backup still exists: %v", err)
	}
	if _, err := os.Stat(recentBackup); err != nil {
		t.Fatalf("recent backup removed: %v", err)
	}
}

func TestRecoverInterruptedImportsRestoresBackup(t *testing.T) {
	baseDir := t.TempDir()
	parentDir := filepath.Join(baseDir, "services")
	targetDir := filepath.Join(parentDir, "svc")
	backupDir := targetDir + ".bak.test"
	stagingDir := filepath.Join(parentDir, ".svc.staging-test")
	if err := os.MkdirAll(backupDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupDir, "old.txt"), []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingDir, 0755); err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(parentDir, ".svc.importing")
	if err := writeImportMarker(markerPath, importTransactionMarker{
		TargetDir: targetDir, StagingDir: stagingDir, BackupDir: backupDir, Phase: "backup_moved",
	}); err != nil {
		t.Fatal(err)
	}

	RecoverInterruptedImports(baseDir)
	if data, err := os.ReadFile(filepath.Join(targetDir, "old.txt")); err != nil || string(data) != "old" {
		t.Fatalf("backup not restored: %q, %v", data, err)
	}
	for _, path := range []string{stagingDir, markerPath, backupDir} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("recovery artifact still exists %s: %v", path, err)
		}
	}
}

// TestImportExtension_FullFlow 正常两阶段导入：预览 → 确认 → 验证扩展目录已创建
func TestImportExtension_FullFlow(t *testing.T) {
	s, _, baseDir := createImportTestServer(t)
	archive := buildTarGz(t, map[string]string{
		"meta.yaml": validMetaYAML,
		"run.sh":    "#!/bin/sh\necho hello\n",
	})

	// 阶段1：预览
	previewReq := newMultipartRequest(t, "/api/extensions/import", archive, nil)
	pw := httptest.NewRecorder()
	s.router.ServeHTTP(pw, previewReq)
	if pw.Code != http.StatusOK {
		t.Fatalf("preview: expected 200, got %d (body=%s)", pw.Code, pw.Body.String())
	}
	var preview ExtensionImportPreviewResponse
	if err := json.NewDecoder(pw.Body).Decode(&preview); err != nil {
		t.Fatalf("decode preview response: %v", err)
	}
	if preview.Name != "test-ext" {
		t.Errorf("preview name = %q, want test-ext", preview.Name)
	}
	if preview.ArchiveVer != "1.0.0" {
		t.Errorf("preview archive_version = %q, want 1.0.0", preview.ArchiveVer)
	}
	if preview.ExistsLocal {
		t.Errorf("preview exists_local = true, want false (extension should not exist yet)")
	}

	// 阶段2：确认导入
	confirmReq := newMultipartRequest(t, "/api/extensions/import/confirm", archive, map[string]string{"name": "test-ext"})
	cw := httptest.NewRecorder()
	s.router.ServeHTTP(cw, confirmReq)
	if cw.Code != http.StatusCreated {
		t.Fatalf("confirm: expected 201, got %d (body=%s)", cw.Code, cw.Body.String())
	}

	// 阶段3：验证扩展目录与文件已创建
	extDir := filepath.Join(baseDir, "extensions", "test-ext")
	metaPath := filepath.Join(extDir, "meta.yaml")
	data, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("read imported meta.yaml: %v", err)
	}
	if !strings.Contains(string(data), "name: test-ext") {
		t.Errorf("imported meta.yaml content mismatch: %s", data)
	}
	if _, err := os.Stat(filepath.Join(extDir, "run.sh")); err != nil {
		t.Errorf("imported run.sh not found: %v", err)
	}
}

// --- 扩展已存在 ---

// TestImportExtensionPreview_ExistingExtension 扩展已存在时预览返回冲突提示
// §2.12.5: 预览阶段应返回 exists_local=true 及本地版本号
func TestImportExtensionPreview_ExistingExtension(t *testing.T) {
	s, prov, _ := createImportTestServer(t)
	// 预置已存在的本地扩展（版本 0.9.0）
	prov.exts["test-ext"] = &ExtensionInfo{Name: "test-ext", Version: "0.9.0"}

	archive := buildTarGz(t, map[string]string{"meta.yaml": validMetaYAML})
	req := newMultipartRequest(t, "/api/extensions/import", archive, nil)
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (body=%s)", w.Code, w.Body.String())
	}
	var resp ExtensionImportPreviewResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !resp.ExistsLocal {
		t.Error("expected exists_local=true, got false")
	}
	if resp.LocalVer != "0.9.0" {
		t.Errorf("local_version = %q, want 0.9.0", resp.LocalVer)
	}
	if resp.ArchiveVer != "1.0.0" {
		t.Errorf("archive_version = %q, want 1.0.0", resp.ArchiveVer)
	}
}

// --- 路径穿越防护 ---

// TestImportExtensionConfirm_PathTraversalArchive 路径穿越防护：归档含 ../ 恶意条目被拒绝
// H-03-002: zip slip / 路径穿越返回 403 而非 500
func TestImportExtensionConfirm_PathTraversalArchive(t *testing.T) {
	s, _, baseDir := createImportTestServer(t)
	// 构造含 ../malicious.txt 条目的归档（单级路径穿越）
	archive := buildTarGz(t, map[string]string{"../malicious.txt": "malicious content"})
	req := newMultipartRequest(t, "/api/extensions/import/confirm", archive, map[string]string{"name": "test-ext"})
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)

	if w.Code != http.StatusForbidden {
		t.Errorf("expected 403 for path traversal archive, got %d (body=%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "path traversal") {
		t.Errorf("expected 'path traversal' in error body, got: %s", w.Body.String())
	}
	// 验证目标目录已被回滚清理（UnpackDir 失败后 handler 执行 RemoveAll 回滚）
	targetDir := filepath.Join(baseDir, "extensions", "test-ext")
	if _, err := os.Stat(targetDir); err == nil {
		t.Error("target directory should have been removed after rollback")
	}
}

// --- zip slip 防护 ---

// TestImportExtensionConfirm_ZipSlip zip slip 防护：归档含 ../../etc/passwd 条目被拒绝
// 经典 zip slip 攻击：多级 ../ 试图逃逸到目标目录外
func TestImportExtensionConfirm_ZipSlip(t *testing.T) {
	s, _, baseDir := createImportTestServer(t)
	archive := buildTarGz(t, map[string]string{"../../etc/passwd": "root:x:0:0:root:/root:/bin/sh\n"})
	req := newMultipartRequest(t, "/api/extensions/import/confirm", archive, map[string]string{"name": "test-ext"})
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)

	if w.Code != http.StatusForbidden {
		t.Errorf("expected 403 for zip slip archive, got %d (body=%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "path traversal") {
		t.Errorf("expected 'path traversal' in error body, got: %s", w.Body.String())
	}
	// 验证目标目录已被回滚清理
	targetDir := filepath.Join(baseDir, "extensions", "test-ext")
	if _, err := os.Stat(targetDir); err == nil {
		t.Error("target directory should have been removed after rollback")
	}
}

// --- 预览阶段错误场景（table-driven） ---

// TestImportExtensionPreview_ErrorCases 预览阶段错误场景
func TestImportExtensionPreview_ErrorCases(t *testing.T) {
	tests := []struct {
		name       string
		buildReq   func(t *testing.T) *http.Request
		wantStatus int
	}{
		{
			name: "missing_file_field",
			buildReq: func(t *testing.T) *http.Request {
				return newMultipartRequest(t, "/api/extensions/import", nil, nil)
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "invalid_archive_not_targz",
			buildReq: func(t *testing.T) *http.Request {
				return newMultipartRequest(t, "/api/extensions/import", []byte("not a tar.gz file"), nil)
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "no_meta_yaml_in_archive",
			buildReq: func(t *testing.T) *http.Request {
				return newMultipartRequest(t, "/api/extensions/import",
					buildTarGz(t, map[string]string{"run.sh": "echo hi"}), nil)
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "invalid_meta_yaml_missing_entry",
			buildReq: func(t *testing.T) *http.Request {
				// meta.yaml 缺少必填字段 entry，ValidateExtension 应失败
				return newMultipartRequest(t, "/api/extensions/import",
					buildTarGz(t, map[string]string{"meta.yaml": "name: bad-ext\nversion: \"1.0.0\"\n"}), nil)
			},
			wantStatus: http.StatusUnprocessableEntity, // ErrServiceConfigInvalid → 422
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _, _ := createImportTestServer(t)
			req := tt.buildReq(t)
			w := httptest.NewRecorder()
			s.router.ServeHTTP(w, req)
			if w.Code != tt.wantStatus {
				t.Errorf("expected %d, got %d (body=%s)", tt.wantStatus, w.Code, w.Body.String())
			}
		})
	}
}

// --- 确认阶段错误场景（table-driven） ---

// TestImportExtensionConfirm_ErrorCases 确认阶段错误场景
func TestImportExtensionConfirm_ErrorCases(t *testing.T) {
	validArchive := buildTarGz(t, map[string]string{"meta.yaml": validMetaYAML})
	tests := []struct {
		name       string
		buildReq   func(t *testing.T) *http.Request
		wantStatus int
	}{
		{
			name: "missing_name_field",
			buildReq: func(t *testing.T) *http.Request {
				return newMultipartRequest(t, "/api/extensions/import/confirm", validArchive, nil)
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "missing_file_field",
			buildReq: func(t *testing.T) *http.Request {
				return newMultipartRequest(t, "/api/extensions/import/confirm", nil, map[string]string{"name": "test-ext"})
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "invalid_name_uppercase",
			buildReq: func(t *testing.T) *http.Request {
				// 不匹配 ^[a-z][a-z0-9-]*$
				return newMultipartRequest(t, "/api/extensions/import/confirm", validArchive, map[string]string{"name": "TestExt"})
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "path_traversal_in_name",
			buildReq: func(t *testing.T) *http.Request {
				// name 含 ../，SanitizeFilename 清理后 != 原值 → 拒绝
				return newMultipartRequest(t, "/api/extensions/import/confirm", validArchive, map[string]string{"name": "../etc"})
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "name_with_path_separator",
			buildReq: func(t *testing.T) *http.Request {
				// name 含路径分隔符，SanitizeFilename 清理后 != 原值 → 拒绝
				return newMultipartRequest(t, "/api/extensions/import/confirm", validArchive, map[string]string{"name": "a/b"})
			},
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _, _ := createImportTestServer(t)
			req := tt.buildReq(t)
			w := httptest.NewRecorder()
			s.router.ServeHTTP(w, req)
			if w.Code != tt.wantStatus {
				t.Errorf("expected %d, got %d (body=%s)", tt.wantStatus, w.Code, w.Body.String())
			}
		})
	}
}

// TestImportExtensionPreview_MetaYmlSupported_A0601 验证 A-06-01 兄弟入口：
// 仅含 meta.yml（无 meta.yaml）的扩展归档在导入预览阶段必须正常解析返回 200；
// 若同深度同时存在 meta.yaml 与 meta.yml，则优先选择 meta.yaml（确定性无 map 抖动）。
func TestImportExtensionPreview_MetaYmlSupported_A0601(t *testing.T) {
	s, _, _ := createImportTestServer(t)

	metaYmlContent := `name: yml-ext
version: "2.3.4"
entry: run.sh
runtime: shell
timeout_seconds: 60
concurrency: replace
`
	archiveBytes := buildTarGz(t, map[string]string{
		"yml-ext/meta.yml": metaYmlContent,
		"yml-ext/run.sh":   "#!/bin/sh\necho ok\n",
	})
	req := newMultipartRequest(t, "/api/extensions/import", archiveBytes, nil)
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("preview meta.yml archive: expected 200, got %d (body=%s)", w.Code, w.Body.String())
	}
	var resp ExtensionImportPreviewResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode preview response: %v", err)
	}
	if resp.Name != "yml-ext" || resp.ArchiveVer != "2.3.4" {
		t.Fatalf("preview resp = %+v, want Name=yml-ext ArchiveVer=2.3.4", resp)
	}

	// 同深度同时存在 meta.yaml 与 meta.yml 时，必须稳定优先选择 meta.yaml
	bothArchive := buildTarGz(t, map[string]string{
		"meta.yaml": validMetaYAML,
		"meta.yml":  metaYmlContent,
		"run.sh":    "#!/bin/sh\necho ok\n",
	})
	for i := 0; i < 5; i++ {
		reqBoth := newMultipartRequest(t, "/api/extensions/import", bothArchive, nil)
		wBoth := httptest.NewRecorder()
		s.router.ServeHTTP(wBoth, reqBoth)
		if wBoth.Code != http.StatusOK {
			t.Fatalf("preview both archive: expected 200, got %d (body=%s)", wBoth.Code, wBoth.Body.String())
		}
		var got ExtensionImportPreviewResponse
		if err := json.Unmarshal(wBoth.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode both preview response: %v", err)
		}
		if got.Name != "test-ext" || got.ArchiveVer != "1.0.0" {
			t.Fatalf("iter %d: expected meta.yaml priority (test-ext/1.0.0), got %+v", i, got)
		}
	}
}

// TestImportServiceConfirm_RejectsInvalidEnvYAML_D0702 验证 D-07-02：
// 服务导入确认阶段校验服务根 env.yaml 与内嵌扩展 env.yaml；非法时返回 422、不泄露 staging 绝对路径且不覆写目标目录；
// 合法 env.yaml 与空 env.yaml 正常导入成功。
func TestImportServiceConfirm_RejectsInvalidEnvYAML_D0702(t *testing.T) {
	s, _, baseDir := createImportTestServer(t)

	// 预置目标服务目录哨兵文件，确认失败导入一字未改
	svcDir := filepath.Join(baseDir, "services", "demo")
	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatal(err)
	}
	sentinelPath := filepath.Join(svcDir, "sentinel.txt")
	if err := os.WriteFile(sentinelPath, []byte("original-service"), 0644); err != nil {
		t.Fatal(err)
	}

	validSvcYAML := "name: demo\nversion: \"1.0.0\"\ncommand: [\"/bin/true\"]\n"
	validSubMeta := "name: sub\nversion: \"1.0.0\"\nentry: run.sh\nruntime: shell\n"

	rejectCases := []struct {
		name      string
		files     map[string]string
		wantSub   string
	}{
		{
			name: "service_env_unknown_field",
			files: map[string]string{
				"service.yaml": validSvcYAML,
				"env.yaml":     "env:\n  FOO:\n    value: \"1\"\nunknown_key: true\n",
			},
			wantSub: "env.yaml",
		},
		{
			name: "service_env_invalid_key_equals",
			files: map[string]string{
				"service.yaml": validSvcYAML,
				"env.yaml":     "env:\n  \"BAD=KEY\":\n    value: \"1\"\n",
			},
			wantSub: "env.yaml",
		},
		{
			name: "embedded_ext_env_invalid_key_equals",
			files: map[string]string{
				"service.yaml":            validSvcYAML,
				"extensions/sub/meta.yaml": validSubMeta,
				"extensions/sub/run.sh":    "#!/bin/sh\necho ok\n",
				"extensions/sub/env.yaml":  "env:\n  \"BAD=KEY\":\n    value: \"1\"\n",
			},
			wantSub: "extension sub:",
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			arc := buildTarGz(t, tc.files)
			req := newMultipartRequest(t, "/api/services/import/confirm", arc, map[string]string{"name": "demo"})
			w := httptest.NewRecorder()
			s.router.ServeHTTP(w, req)
			if w.Code != http.StatusUnprocessableEntity {
				t.Fatalf("expected 422, got %d (body=%s)", w.Code, w.Body.String())
			}
			body := w.Body.String()
			if !strings.Contains(body, "SERVICE_CONFIG_INVALID") {
				t.Fatalf("expected SERVICE_CONFIG_INVALID, body=%s", body)
			}
			if !strings.Contains(body, tc.wantSub) {
				t.Fatalf("expected error containing %q, body=%s", tc.wantSub, body)
			}
			if strings.Contains(body, baseDir) || strings.Contains(body, ".staging-") {
				t.Fatalf("error message leaked staging/baseDir path: %s", body)
			}
			gotSentinel, err := os.ReadFile(sentinelPath)
			if err != nil || string(gotSentinel) != "original-service" {
				t.Fatalf("target service dir modified after rejected import: err=%v content=%q", err, string(gotSentinel))
			}
		})
	}

	// 合法 env.yaml 与空 env.yaml 应导入成功
	for _, tc := range []struct {
		name    string
		svcName string
		envYAML string
	}{
		{"valid_env", "demo-valid", "env:\n  APP_PORT:\n    value: \"8080\"\n"},
		{"empty_env", "demo-empty", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arc := buildTarGz(t, map[string]string{
				"service.yaml": "name: " + tc.svcName + "\nversion: \"1.0.0\"\ncommand: [\"/bin/true\"]\n",
				"env.yaml":     tc.envYAML,
			})
			req := newMultipartRequest(t, "/api/services/import/confirm", arc, map[string]string{"name": tc.svcName})
			w := httptest.NewRecorder()
			s.router.ServeHTTP(w, req)
			if w.Code != http.StatusCreated {
				t.Fatalf("expected 201 for %s, got %d (body=%s)", tc.name, w.Code, w.Body.String())
			}
		})
	}
}

// TestImportExtensionConfirm_RejectsInvalidEnvKey_D0702 验证 D-07-02：
// 1) 扩展导入确认遇到含非法键名（BAD=KEY）的 env.yaml 返回 422 SERVICE_CONFIG_INVALID 且不覆写目标扩展目录；
// 2) 扩展导出遇到磁盘含非法键名（BAD=KEY）的 env.yaml 返回 422 SERVICE_CONFIG_INVALID。
func TestImportExtensionConfirm_RejectsInvalidEnvKey_D0702(t *testing.T) {
	s, mockExt, baseDir := createImportTestServer(t)

	// 预置目标扩展目录与哨兵文件
	extDir := filepath.Join(baseDir, "extensions", "test-ext")
	if err := os.MkdirAll(extDir, 0755); err != nil {
		t.Fatal(err)
	}
	sentinelPath := filepath.Join(extDir, "sentinel.txt")
	if err := os.WriteFile(sentinelPath, []byte("original-ext"), 0644); err != nil {
		t.Fatal(err)
	}

	badExtArc := buildTarGz(t, map[string]string{
		"meta.yaml": validMetaYAML,
		"run.sh":    "#!/bin/sh\necho ok\n",
		"env.yaml":  "env:\n  \"BAD=KEY\":\n    value: \"1\"\n",
	})
	req := newMultipartRequest(t, "/api/extensions/import/confirm", badExtArc, map[string]string{"name": "test-ext"})
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("import confirm bad env.yaml: expected 422, got %d (body=%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "SERVICE_CONFIG_INVALID") {
		t.Fatalf("expected SERVICE_CONFIG_INVALID, body=%s", w.Body.String())
	}
	gotSentinel, err := os.ReadFile(sentinelPath)
	if err != nil || string(gotSentinel) != "original-ext" {
		t.Fatalf("target ext dir modified after rejected import: err=%v content=%q", err, string(gotSentinel))
	}

	// 扩展导出遇到磁盘含非法键名的 env.yaml → 返回 422
	metaPath := filepath.Join(extDir, "meta.yaml")
	if err := os.WriteFile(metaPath, []byte(validMetaYAML), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "run.sh"), []byte("#!/bin/sh\necho ok\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "env.yaml"), []byte("env:\n  \"BAD=KEY\":\n    value: \"1\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mockExt.exts = map[string]*ExtensionInfo{
		"test-ext": {
			Name:       "test-ext",
			ConfigPath: metaPath,
			Meta:       &config.ExtensionMeta{Name: "test-ext", Version: "1.0.0", Entry: "run.sh"},
		},
	}
	expReq := httptest.NewRequest(http.MethodGet, "/api/extensions/test-ext/export", nil)
	expW := httptest.NewRecorder()
	s.router.ServeHTTP(expW, expReq)
	if expW.Code != http.StatusUnprocessableEntity {
		t.Fatalf("export ext with invalid env.yaml: expected 422, got %d (body=%s)", expW.Code, expW.Body.String())
	}
}

// TestHandleImportExtension_ServiceScopeIsolation_F0701 验证扩展导入预览按精确作用域查重：
//   - service 非空时仅比对目标服务命名空间并回填 service 字段
//   - service 为空时仅比对全局扩展命名空间，不被其他服务的同名扩展误判
//   - 非法 service 名返回 400 INVALID_REQUEST
//   - 含 inherit_service_env: true 的服务级扩展在 WebUI 预览期（未传 service）仍可正常通过
func TestHandleImportExtension_ServiceScopeIsolation_F0701(t *testing.T) {
	baseDir := t.TempDir()
	disc := &watch.DiscoveryResult{
		GlobalExts: map[string]*watch.ExtensionEntry{
			"shared-ext": {
				Name:       "shared-ext",
				ConfigPath: filepath.Join(baseDir, "extensions", "shared-ext", "meta.yaml"),
				Meta:       &config.ExtensionMeta{Name: "shared-ext", Version: "1.0.0", Entry: "run.sh"},
			},
		},
		Services: map[string]*watch.ServiceEntry{
			"svc-a": {
				Name: "svc-a",
				Extensions: map[string]*watch.ExtensionEntry{
					"shared-ext": {
						Name:       "shared-ext",
						ConfigPath: filepath.Join(baseDir, "services", "svc-a", "extensions", "shared-ext", "meta.yaml"),
						Meta:       &config.ExtensionMeta{Name: "shared-ext", Version: "2.0.0", Entry: "run.sh"},
					},
					"only-svc": {
						Name:       "only-svc",
						ConfigPath: filepath.Join(baseDir, "services", "svc-a", "extensions", "only-svc", "meta.yaml"),
						Meta:       &config.ExtensionMeta{Name: "only-svc", Version: "3.0.0", Entry: "run.sh"},
					},
				},
			},
			"svc-b": {
				Name:       "svc-b",
				Extensions: map[string]*watch.ExtensionEntry{},
			},
		},
	}

	cfg := &config.Config{Settings: config.Settings{AuthMode: "none"}}
	config.SetDefaults(cfg)
	s := NewServer(cfg)
	s.extProvider = &CoreExtensionProvider{
		Discovery: disc,
		BaseDir:   baseDir,
	}
	s.pathValidator = NewPathValidator(baseDir)

	sharedArc := buildTarGz(t, map[string]string{
		"meta.yaml": "name: shared-ext\nversion: \"9.0.0\"\nentry: run.sh\n",
		"run.sh":    "#!/bin/sh\necho ok\n",
	})
	onlySvcArc := buildTarGz(t, map[string]string{
		"meta.yaml": "name: only-svc\nversion: \"9.0.0\"\nentry: run.sh\n",
		"run.sh":    "#!/bin/sh\necho ok\n",
	})
	inheritArc := buildTarGz(t, map[string]string{
		"meta.yaml": "name: svc-hook\nversion: \"1.0.0\"\nentry: run.sh\ninherit_service_env: true\n",
		"run.sh":    "#!/bin/sh\necho ok\n",
	})

	// 1. 预览 shared-ext + service=svc-a → 命中 svc-a (v2.0.0)
	req := newMultipartRequest(t, "/api/extensions/import", sharedArc, map[string]string{"service": "svc-a"})
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("svc-a preview: expected 200, got %d (body=%s)", w.Code, w.Body.String())
	}
	var got ExtensionImportPreviewResponse
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
		t.Fatalf("decode svc-a preview: %v", err)
	}
	if !got.ExistsLocal || got.LocalVer != "2.0.0" || got.Service != "svc-a" {
		t.Errorf("svc-a preview = %+v, want ExistsLocal=true LocalVer=2.0.0 Service=svc-a", got)
	}

	// 2. 预览 shared-ext + service=svc-b → svc-b 无该扩展，不被全局或 svc-a 污染
	req = newMultipartRequest(t, "/api/extensions/import", sharedArc, map[string]string{"service": "svc-b"})
	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("svc-b preview: expected 200, got %d (body=%s)", w.Code, w.Body.String())
	}
	got = ExtensionImportPreviewResponse{}
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
		t.Fatalf("decode svc-b preview: %v", err)
	}
	if got.ExistsLocal || got.LocalVer != "" || got.Service != "svc-b" {
		t.Errorf("svc-b preview = %+v, want ExistsLocal=false LocalVer='' Service=svc-b", got)
	}

	// 3. 预览 shared-ext（不传 service，目标全局）→ 命中全局 (v1.0.0)
	req = newMultipartRequest(t, "/api/extensions/import", sharedArc, nil)
	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("global shared-ext preview: expected 200, got %d (body=%s)", w.Code, w.Body.String())
	}
	got = ExtensionImportPreviewResponse{}
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
		t.Fatalf("decode global preview: %v", err)
	}
	if !got.ExistsLocal || got.LocalVer != "1.0.0" || got.Service != "" {
		t.Errorf("global shared-ext preview = %+v, want ExistsLocal=true LocalVer=1.0.0 Service=''", got)
	}

	// 4. 预览 only-svc（不传 service，目标全局）→ 全局不存在，绝不被 svc-a/only-svc 误判！
	req = newMultipartRequest(t, "/api/extensions/import", onlySvcArc, nil)
	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("global only-svc preview: expected 200, got %d (body=%s)", w.Code, w.Body.String())
	}
	got = ExtensionImportPreviewResponse{}
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
		t.Fatalf("decode only-svc preview: %v", err)
	}
	if got.ExistsLocal || got.LocalVer != "" || got.Service != "" {
		t.Errorf("global only-svc preview = %+v, want ExistsLocal=false LocalVer='' Service=''", got)
	}

	// 5. service 带前后空白 → TrimSpace 后正常命中 svc-a
	req = newMultipartRequest(t, "/api/extensions/import", sharedArc, map[string]string{"service": "  svc-a  "})
	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("trimmed svc-a preview: expected 200, got %d (body=%s)", w.Code, w.Body.String())
	}
	got = ExtensionImportPreviewResponse{}
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
		t.Fatalf("decode trimmed preview: %v", err)
	}
	if !got.ExistsLocal || got.LocalVer != "2.0.0" || got.Service != "svc-a" {
		t.Errorf("trimmed svc-a preview = %+v, want ExistsLocal=true LocalVer=2.0.0 Service=svc-a", got)
	}

	// 6. 非法 service 名 → 400 INVALID_REQUEST
	req = newMultipartRequest(t, "/api/extensions/import", sharedArc, map[string]string{"service": "../bad"})
	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "INVALID_REQUEST") {
		t.Errorf("invalid service preview: expected 400 INVALID_REQUEST, got %d (body=%s)", w.Code, w.Body.String())
	}

	// 7. WebUI 先上传后选服务流程：含 inherit_service_env: true 且预览期不传 service 仍须放行返回 200
	req = newMultipartRequest(t, "/api/extensions/import", inheritArc, nil)
	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("WebUI inherit_service_env preview without service: expected 200, got %d (body=%s)", w.Code, w.Body.String())
	}
}

// TestHandleImportService_BundledExtensionScopeIsolation_F0701 同模式验证 POST /api/services/import
// 预览服务包内嵌扩展时按目标服务作用域查重，避免被全局或其他服务同名扩展污染。
func TestHandleImportService_BundledExtensionScopeIsolation_F0701(t *testing.T) {
	baseDir := t.TempDir()
	disc := &watch.DiscoveryResult{
		GlobalExts: map[string]*watch.ExtensionEntry{
			"shared-ext": {
				Name:       "shared-ext",
				ConfigPath: filepath.Join(baseDir, "extensions", "shared-ext", "meta.yaml"),
				Meta:       &config.ExtensionMeta{Name: "shared-ext", Version: "1.0", Entry: "run.sh"},
			},
		},
		Services: map[string]*watch.ServiceEntry{
			"svc-a": {
				Name: "svc-a",
				Extensions: map[string]*watch.ExtensionEntry{
					"shared-ext": {
						Name:       "shared-ext",
						ConfigPath: filepath.Join(baseDir, "services", "svc-a", "extensions", "shared-ext", "meta.yaml"),
						Meta:       &config.ExtensionMeta{Name: "shared-ext", Version: "2.0", Entry: "run.sh"},
					},
				},
			},
			"svc-b": {
				Name:       "svc-b",
				Extensions: map[string]*watch.ExtensionEntry{},
			},
		},
	}

	cfg := &config.Config{Settings: config.Settings{AuthMode: "none"}}
	config.SetDefaults(cfg)
	s := NewServer(cfg)
	s.extProvider = &CoreExtensionProvider{
		Discovery: disc,
		BaseDir:   baseDir,
	}
	s.pathValidator = NewPathValidator(baseDir)

	// 1. 导入 svc-a：内嵌 shared-ext 应命中 svc-a (v2.0)，而非全局 (v1.0)
	svcAArc := buildTarGz(t, map[string]string{
		"service.yaml":                   "name: svc-a\nversion: \"1.0\"\ncommand: [\"/bin/true\"]\n",
		"extensions/shared-ext/meta.yaml": "name: shared-ext\nversion: \"9.0\"\nentry: run.sh\n",
	})
	req := newMultipartRequest(t, "/api/services/import", svcAArc, nil)
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("svc-a import preview: expected 200, got %d (body=%s)", w.Code, w.Body.String())
	}
	var resp ImportPreviewResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode svc-a import preview: %v", err)
	}
	if len(resp.Extensions) != 1 || !resp.Extensions[0].ExistsLocal || resp.Extensions[0].LocalVer != "2.0" {
		t.Errorf("svc-a bundled ext = %+v, want ExistsLocal=true LocalVer=2.0", resp.Extensions)
	}

	// 2. 导入 svc-b：svc-b 下无 shared-ext，不得被全局或 svc-a 误判为已存在
	svcBArc := buildTarGz(t, map[string]string{
		"service.yaml":                   "name: svc-b\nversion: \"1.0\"\ncommand: [\"/bin/true\"]\n",
		"extensions/shared-ext/meta.yaml": "name: shared-ext\nversion: \"9.0\"\nentry: run.sh\n",
	})
	req = newMultipartRequest(t, "/api/services/import", svcBArc, nil)
	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("svc-b import preview: expected 200, got %d (body=%s)", w.Code, w.Body.String())
	}
	resp = ImportPreviewResponse{}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode svc-b import preview: %v", err)
	}
	if len(resp.Extensions) != 1 || resp.Extensions[0].ExistsLocal || resp.Extensions[0].LocalVer != "" {
		t.Errorf("svc-b bundled ext = %+v, want ExistsLocal=false LocalVer=''", resp.Extensions)
	}
}

// mockImportStateProvider 最小 StateProvider mock，供服务导入/导出覆盖与状态拦截单测使用
type mockImportStateProvider struct {
	states map[string]ServiceStateInfo
}

func (m *mockImportStateProvider) GetServiceState(name string) (ServiceStateInfo, bool) {
	info, ok := m.states[name]
	return info, ok
}

func (m *mockImportStateProvider) ListServiceStates() map[string]ServiceStateInfo {
	out := make(map[string]ServiceStateInfo, len(m.states))
	for k, v := range m.states {
		out[k] = v
	}
	return out
}

// TestImportTransaction_FailureRollbackAndPreserveSymlink_L0101 覆盖 executeImportTransaction、
// copyImportDir（含 symlink）、importErrorCode 及 RecoverInterruptedImports 的多作用域恢复路径。
func TestImportTransaction_FailureRollbackAndPreserveSymlink_L0101(t *testing.T) {
	t.Run("keep_data_preserves_nested_dir_and_symlink", func(t *testing.T) {
		baseDir := t.TempDir()
		targetDir := filepath.Join(baseDir, "services", "svc")
		subDir := filepath.Join(targetDir, "data", "sub")
		if err := os.MkdirAll(subDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(subDir, "state.json"), []byte(`{"ok":true}`), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("sub/state.json", filepath.Join(targetDir, "data", "latest")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(targetDir, "old.txt"), []byte("old-root"), 0644); err != nil {
			t.Fatal(err)
		}

		arc := buildTarGz(t, map[string]string{
			"service.yaml": "name: svc\ncommand: [\"/bin/true\"]\n",
		})
		backupDir, err := executeImportTransaction(importTransactionConfig{
			TargetDir: targetDir,
			Reader:    bytes.NewReader(arc),
			Name:      "svc",
			KeepData:  true,
		})
		if err != nil {
			t.Fatalf("executeImportTransaction failed: %v", err)
		}
		if backupDir == "" {
			t.Fatal("expected non-empty backupDir")
		}

		// 验证 data/sub/state.json 保留
		gotState, err := os.ReadFile(filepath.Join(targetDir, "data", "sub", "state.json"))
		if err != nil || string(gotState) != `{"ok":true}` {
			t.Fatalf("preserved state.json = %q (err=%v), want {\"ok\":true}", string(gotState), err)
		}
		// 验证 symlink 保留且目标未失真
		linkPath := filepath.Join(targetDir, "data", "latest")
		fi, err := os.Lstat(linkPath)
		if err != nil {
			t.Fatalf("Lstat preserved symlink: %v", err)
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected %s to remain a symlink, got mode %v", linkPath, fi.Mode())
		}
		linkTarget, err := os.Readlink(linkPath)
		if err != nil || linkTarget != "sub/state.json" {
			t.Fatalf("Readlink = %q (err=%v), want %q", linkTarget, err, "sub/state.json")
		}
		// 验证旧根目录文件已移至 backupDir 且不在新 targetDir 中
		if _, err := os.Stat(filepath.Join(targetDir, "old.txt")); !os.IsNotExist(err) {
			t.Fatalf("expected old.txt removed from new targetDir, stat err=%v", err)
		}
		if oldData, err := os.ReadFile(filepath.Join(backupDir, "old.txt")); err != nil || string(oldData) != "old-root" {
			t.Fatalf("backup old.txt = %q (err=%v), want old-root", string(oldData), err)
		}
	})

	t.Run("corrupt_archive_unpack_failure_leaves_target_intact", func(t *testing.T) {
		baseDir := t.TempDir()
		parentDir := filepath.Join(baseDir, "services")
		targetDir := filepath.Join(parentDir, "svc")
		if err := os.MkdirAll(targetDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(targetDir, "old.txt"), []byte("intact"), 0644); err != nil {
			t.Fatal(err)
		}

		_, err := executeImportTransaction(importTransactionConfig{
			TargetDir: targetDir,
			Reader:    bytes.NewReader([]byte("not-a-gzip")),
			Name:      "svc",
			KeepData:  true,
		})
		if err == nil {
			t.Fatal("expected error for corrupt tar.gz")
		}
		if code := importErrorCode(err); code != errors.ErrInternal {
			t.Fatalf("importErrorCode = %q, want %q", code, errors.ErrInternal)
		}
		got, readErr := os.ReadFile(filepath.Join(targetDir, "old.txt"))
		if readErr != nil || string(got) != "intact" {
			t.Fatalf("target old.txt = %q (err=%v), want intact", string(got), readErr)
		}
		if matches, _ := filepath.Glob(filepath.Join(parentDir, ".svc.staging-*")); len(matches) != 0 {
			t.Fatalf("unexpected leftover staging dirs: %v", matches)
		}
		if _, err := os.Stat(filepath.Join(parentDir, ".svc.importing")); !os.IsNotExist(err) {
			t.Fatalf("unexpected leftover marker file: err=%v", err)
		}
	})

	t.Run("path_traversal_archive_maps_to_file_access_denied", func(t *testing.T) {
		baseDir := t.TempDir()
		targetDir := filepath.Join(baseDir, "services", "svc")
		if err := os.MkdirAll(targetDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(targetDir, "old.txt"), []byte("safe"), 0644); err != nil {
			t.Fatal(err)
		}

		evilArc := buildTarGz(t, map[string]string{
			"../escape.txt": "pwned",
		})
		_, err := executeImportTransaction(importTransactionConfig{
			TargetDir: targetDir,
			Reader:    bytes.NewReader(evilArc),
			Name:      "svc",
			KeepData:  true,
		})
		if err == nil {
			t.Fatal("expected error for path traversal archive")
		}
		if !stderrors.Is(err, archive.ErrPathTraversal) {
			t.Fatalf("expected errors.Is(err, archive.ErrPathTraversal), got %v", err)
		}
		if code := importErrorCode(err); code != errors.ErrFileAccessDenied {
			t.Fatalf("importErrorCode = %q, want %q", code, errors.ErrFileAccessDenied)
		}
		if got, readErr := os.ReadFile(filepath.Join(targetDir, "old.txt")); readErr != nil || string(got) != "safe" {
			t.Fatalf("target old.txt = %q (err=%v), want safe", string(got), readErr)
		}
	})

	t.Run("recover_interrupted_imports_service_ext_and_corrupt_marker", func(t *testing.T) {
		baseDir := t.TempDir()
		svcParent := filepath.Join(baseDir, "services")
		svcExtParent := filepath.Join(baseDir, "services", "svc-a", "extensions")
		if err := os.MkdirAll(svcExtParent, 0755); err != nil {
			t.Fatal(err)
		}

		// 1. 在 services/ 下写入损坏 JSON marker，验证不会 panic 或阻断后续恢复
		badMarkerPath := filepath.Join(svcParent, ".bad.importing")
		if err := os.WriteFile(badMarkerPath, []byte("{corrupt-json"), 0644); err != nil {
			t.Fatal(err)
		}

		// 2. 在 services/svc-a/extensions/ 下制造中断导入现场：target 缺失、backup 存在、staging 残留
		extTarget := filepath.Join(svcExtParent, "ext-a")
		extBackup := extTarget + ".bak.20261230T120000.000000000"
		extStaging := filepath.Join(svcExtParent, ".ext-a.staging-leftover")
		if err := os.MkdirAll(extBackup, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(extBackup, "meta.yaml"), []byte(validMetaYAML), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(extStaging, 0755); err != nil {
			t.Fatal(err)
		}
		extMarkerPath := filepath.Join(svcExtParent, ".ext-a.importing")
		if err := writeImportMarker(extMarkerPath, importTransactionMarker{
			TargetDir:  extTarget,
			StagingDir: extStaging,
			BackupDir:  extBackup,
			Phase:      "backup_moved",
		}); err != nil {
			t.Fatal(err)
		}

		RecoverInterruptedImports(baseDir)

		// 验证服务级扩展已从备份恢复，marker 与 staging 均已清理
		restored, err := os.ReadFile(filepath.Join(extTarget, "meta.yaml"))
		if err != nil || !strings.Contains(string(restored), "name: test-ext") {
			t.Fatalf("restored service extension meta.yaml = %q (err=%v)", string(restored), err)
		}
		if _, err := os.Stat(extMarkerPath); !os.IsNotExist(err) {
			t.Fatalf("expected ext marker removed, stat err=%v", err)
		}
		if _, err := os.Stat(extStaging); !os.IsNotExist(err) {
			t.Fatalf("expected ext staging removed, stat err=%v", err)
		}
	})
}

// TestHandleImportConfirm_SuccessConflictAndRollback_L0101 覆盖 POST /api/services/import/confirm
// 的运行态冲突拦截、非运行态覆盖 + 保留 data/ + reload + 虚拟系统缺失 warning、严格校验回滚及 400/413 边界。
func TestHandleImportConfirm_SuccessConflictAndRollback_L0101(t *testing.T) {
	newServiceImportServer := func(t *testing.T, states map[string]ServiceStateInfo, maxUploadMB int) (*Server, string) {
		t.Helper()
		baseDir := t.TempDir()
		cfg := &config.Config{}
		config.SetDefaults(cfg)
		cfg.Settings.AuthMode = "none"
		if maxUploadMB > 0 {
			cfg.Settings.MaxUploadSizeMB = maxUploadMB
		}
		s := NewServer(cfg)
		s.pathValidator = NewPathValidator(baseDir)
		if states != nil {
			s.stateProvider = &mockImportStateProvider{states: states}
		}
		return s, baseDir
	}

	t.Run("running_service_rejected_with_409", func(t *testing.T) {
		s, baseDir := newServiceImportServer(t, map[string]ServiceStateInfo{
			"demo": {Name: "demo", State: core.StateUp},
		}, 0)
		svcDir := filepath.Join(baseDir, "services", "demo")
		if err := os.MkdirAll(svcDir, 0755); err != nil {
			t.Fatal(err)
		}
		origYAML := "name: demo\ncommand: [\"/bin/true\"]\n"
		if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte(origYAML), 0644); err != nil {
			t.Fatal(err)
		}

		arc := buildTarGz(t, map[string]string{
			"service.yaml": "name: demo\nversion: \"2.0.0\"\ncommand: [\"/bin/true\"]\n",
		})
		req := newMultipartRequest(t, "/api/services/import/confirm", arc, map[string]string{"name": "demo"})
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, req)

		if w.Code != http.StatusConflict {
			t.Fatalf("expected 409, got %d (body=%s)", w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), string(errors.ErrServiceRunning)) {
			t.Fatalf("expected error code %s, got body=%s", errors.ErrServiceRunning, w.Body.String())
		}
		got, _ := os.ReadFile(filepath.Join(svcDir, "service.yaml"))
		if string(got) != origYAML {
			t.Fatalf("running service should remain unchanged, got %q", string(got))
		}
	})

	t.Run("down_service_overwrite_preserves_data_triggers_reload_and_warns_missing_system", func(t *testing.T) {
		s, baseDir := newServiceImportServer(t, map[string]ServiceStateInfo{
			"demo": {Name: "demo", State: core.StateDown},
		}, 0)
		svcDir := filepath.Join(baseDir, "services", "demo")
		if err := os.MkdirAll(filepath.Join(svcDir, "data"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(svcDir, "data", "keep.txt"), []byte("keep-me"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(svcDir, "old.yaml"), []byte("legacy: true\n"), 0644); err != nil {
			t.Fatal(err)
		}

		reloadCalls := 0
		s.SetReloadCallback(func(source string) *ReloadCallbackResult {
			reloadCalls++
			return &ReloadCallbackResult{
				Discovery: &watch.DiscoveryResult{
					Services: map[string]*watch.ServiceEntry{
						"demo": {
							Name:   "demo",
							Config: &config.ServiceConfig{Name: "demo", Command: []string{"/bin/true"}, System: "missing-sys"},
						},
					},
					GlobalExts: map[string]*watch.ExtensionEntry{},
					Systems:    map[string]*watch.SystemEntry{},
				},
				ErrorCount:   1,
				ErrorDetails: []map[string]string{{"path": "services/other/service.yaml", "message": "warn"}},
			}
		})

		arc := buildTarGz(t, map[string]string{
			"service.yaml": "name: demo\nversion: \"2.0.0\"\ncommand: [\"/bin/true\"]\nsystem: missing-sys\n",
		})
		req := newMultipartRequest(t, "/api/services/import/confirm", arc, map[string]string{"name": "demo"})
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, req)

		if w.Code != http.StatusCreated {
			t.Fatalf("expected 201, got %d (body=%s)", w.Code, w.Body.String())
		}
		if reloadCalls != 1 {
			t.Fatalf("reloadCalls = %d, want 1", reloadCalls)
		}
		var resp map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		if resp["name"] != "demo" {
			t.Fatalf("resp.name = %v, want demo", resp["name"])
		}
		backupRel, _ := resp["backup_dir"].(string)
		if backupRel == "" || strings.HasPrefix(backupRel, baseDir) {
			t.Fatalf("expected baseDir-stripped backup_dir, got %q", backupRel)
		}
		warnings, _ := resp["warnings"].([]any)
		if len(warnings) == 0 || !strings.Contains(fmt.Sprint(warnings[0]), "missing-sys") {
			t.Fatalf("expected missing-sys warning, got %v", resp["warnings"])
		}
		if got, err := os.ReadFile(filepath.Join(svcDir, "data", "keep.txt")); err != nil || string(got) != "keep-me" {
			t.Fatalf("data/keep.txt = %q (err=%v), want keep-me", string(got), err)
		}
		if _, err := os.Stat(filepath.Join(svcDir, "old.yaml")); !os.IsNotExist(err) {
			t.Fatalf("expected old.yaml moved out of svcDir, stat err=%v", err)
		}
		backupFull := filepath.Join(baseDir, backupRel)
		if got, err := os.ReadFile(filepath.Join(backupFull, "old.yaml")); err != nil || string(got) != "legacy: true\n" {
			t.Fatalf("backup old.yaml = %q (err=%v)", string(got), err)
		}
	})

	t.Run("strict_validation_failures_return_422_and_leave_original_untouched", func(t *testing.T) {
		cases := []struct {
			name          string
			files         map[string]string
			wantErrSubstr string
		}{
			{
				name: "unknown_field_in_service_yaml",
				files: map[string]string{
					"service.yaml": "name: demo\nversion: \"1.0.0\"\ncommand: [\"/bin/true\"]\nunknown_field: 1\n",
				},
				wantErrSubstr: "unknown_field",
			},
			{
				name: "service_name_mismatch",
				files: map[string]string{
					"service.yaml": "name: other-name\nversion: \"1.0.0\"\ncommand: [\"/bin/true\"]\n",
				},
				wantErrSubstr: "must match directory name",
			},
			{
				name: "bundled_extension_missing_meta_yaml",
				files: map[string]string{
					"service.yaml":                 "name: demo\nversion: \"1.0.0\"\ncommand: [\"/bin/true\"]\n",
					"extensions/sub-ext/README.md": "missing meta",
				},
				wantErrSubstr: "missing meta.yaml",
			},
			{
				name: "bundled_extension_name_mismatch",
				files: map[string]string{
					"service.yaml":                 "name: demo\nversion: \"1.0.0\"\ncommand: [\"/bin/true\"]\n",
					"extensions/sub-ext/meta.yaml": "name: wrong-ext\nversion: \"1.0.0\"\nentry: run.sh\nruntime: shell\ntimeout_seconds: 60\nconcurrency: replace\n",
					"extensions/sub-ext/run.sh":    "#!/bin/sh\nexit 0\n",
				},
				wantErrSubstr: "directory/name mismatch",
			},
			{
				name: "bundled_extension_invalid_service_scope",
				files: map[string]string{
					"service.yaml":                 "name: demo\nversion: \"1.0.0\"\ncommand: [\"/bin/true\"]\n",
					"extensions/sub-ext/meta.yaml": "name: sub-ext\nversion: \"1.0.0\"\nentry: run.sh\ntimeout_seconds: 60\nconcurrency: replace\nsystem: deb12\n",
					"extensions/sub-ext/run.sh":    "#!/bin/sh\nexit 0\n",
				},
				wantErrSubstr: "inherit_service_env: false",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				s, baseDir := newServiceImportServer(t, map[string]ServiceStateInfo{
					"demo": {Name: "demo", State: core.StateFailed},
				}, 0)
				svcDir := filepath.Join(baseDir, "services", "demo")
				if err := os.MkdirAll(svcDir, 0755); err != nil {
					t.Fatal(err)
				}
				origContent := "name: demo\nversion: \"1.0.0\"\ncommand: [\"/bin/true\"]\n"
				if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte(origContent), 0644); err != nil {
					t.Fatal(err)
				}

				arc := buildTarGz(t, tc.files)
				req := newMultipartRequest(t, "/api/services/import/confirm", arc, map[string]string{"name": "demo"})
				w := httptest.NewRecorder()
				s.router.ServeHTTP(w, req)

				if w.Code != http.StatusUnprocessableEntity {
					t.Fatalf("expected 422, got %d (body=%s)", w.Code, w.Body.String())
				}
				if !strings.Contains(w.Body.String(), string(errors.ErrServiceConfigInvalid)) {
					t.Fatalf("expected %s in body, got %s", errors.ErrServiceConfigInvalid, w.Body.String())
				}
				if !strings.Contains(w.Body.String(), tc.wantErrSubstr) {
					t.Fatalf("expected error body to contain %q, got %s", tc.wantErrSubstr, w.Body.String())
				}
				got, err := os.ReadFile(filepath.Join(svcDir, "service.yaml"))
				if err != nil || string(got) != origContent {
					t.Fatalf("service.yaml modified on failed import: got=%q err=%v", string(got), err)
				}
				if matches, _ := filepath.Glob(filepath.Join(baseDir, "services", ".demo.staging-*")); len(matches) != 0 {
					t.Fatalf("leftover staging dirs: %v", matches)
				}
			})
		}
	})

	t.Run("input_validation_400_and_upload_limit_413", func(t *testing.T) {
		s, _ := newServiceImportServer(t, nil, 1) // 1MB 上限

		// 1. 非 multipart Content-Type -> 400
		req := httptest.NewRequest(http.MethodPost, "/api/services/import/confirm", strings.NewReader("plain"))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("non-multipart: expected 400, got %d", w.Code)
		}

		// 2. 缺 file -> 400
		req = newMultipartRequest(t, "/api/services/import/confirm", nil, map[string]string{"name": "demo"})
		w = httptest.NewRecorder()
		s.router.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("missing file: expected 400, got %d", w.Code)
		}

		// 3. 缺 name -> 400
		validArc := buildTarGz(t, map[string]string{"service.yaml": "name: demo\ncommand: [\"/bin/true\"]\n"})
		req = newMultipartRequest(t, "/api/services/import/confirm", validArc, nil)
		w = httptest.NewRecorder()
		s.router.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("missing name: expected 400, got %d", w.Code)
		}

		// 4. 非法 name ("../evil") -> 400
		req = newMultipartRequest(t, "/api/services/import/confirm", validArc, map[string]string{"name": "../evil"})
		w = httptest.NewRecorder()
		s.router.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid name: expected 400, got %d", w.Code)
		}

		// 5. 超出 1MB 上传上限 -> 413 FILE_TOO_LARGE
		oversized := bytes.Repeat([]byte("A"), 1100*1024)
		req = newMultipartRequest(t, "/api/services/import/confirm", oversized, map[string]string{"name": "demo"})
		w = httptest.NewRecorder()
		s.router.ServeHTTP(w, req)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized upload: expected 413, got %d (body=%s)", w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), string(errors.ErrFileTooLarge)) {
			t.Fatalf("expected %s in 413 response, got %s", errors.ErrFileTooLarge, w.Body.String())
		}
	})
}

// TestHandleExportService_AndProfiles_L0101 覆盖 GET /api/services/{name}/export 与 /export-profiles。
func TestHandleExportService_AndProfiles_L0101(t *testing.T) {
	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "demo")
	if err := os.MkdirAll(filepath.Join(svcDir, "data"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte("name: demo\nversion: \"1.2.3\"\ncommand: [\"/bin/true\"]\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "run.sh"), []byte("#!/bin/sh\necho hi\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "data", "secret.db"), []byte("secret"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "package.full.yaml"), []byte("default: include\ninclude:\n  - \"**\"\nexclude: []\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 无版本号服务，用于校验回退文件名 <name>.tar.gz
	noVerDir := filepath.Join(baseDir, "services", "nover")
	if err := os.MkdirAll(noVerDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noVerDir, "service.yaml"), []byte("name: nover\ncommand: [\"/bin/true\"]\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"
	s := NewServer(cfg)
	s.pathValidator = NewPathValidator(baseDir)
	s.stateProvider = &mockImportStateProvider{
		states: map[string]ServiceStateInfo{
			"demo":  {Name: "demo", State: core.StateDown},
			"nover": {Name: "nover", State: core.StateDown},
		},
	}

	// 1. GET /api/services/demo/export-profiles -> 含 default(has_file=false) 与 full(has_file=true)
	req := httptest.NewRequest(http.MethodGet, "/api/services/demo/export-profiles", nil)
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("export-profiles: expected 200, got %d (body=%s)", w.Code, w.Body.String())
	}
	var profiles []ExportProfileInfo
	if err := json.Unmarshal(w.Body.Bytes(), &profiles); err != nil {
		t.Fatalf("decode profiles: %v", err)
	}
	foundDefault, foundFull := false, false
	for _, p := range profiles {
		if p.Name == "default" && !p.HasFile {
			foundDefault = true
		}
		if p.Name == "full" && p.HasFile {
			foundFull = true
		}
	}
	if !foundDefault || !foundFull {
		t.Fatalf("unexpected profiles: %+v", profiles)
	}

	// 2. GET /api/services/demo/export（默认 profile：排除 data/，带 -v1.2.3 文件名）
	req = httptest.NewRequest(http.MethodGet, "/api/services/demo/export", nil)
	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("export default: expected 200, got %d (body=%s)", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/gzip" {
		t.Fatalf("Content-Type = %q, want application/gzip", ct)
	}
	if cd := w.Header().Get("Content-Disposition"); !strings.Contains(cd, "demo-v1.2.3.tar.gz") {
		t.Fatalf("Content-Disposition = %q, want demo-v1.2.3.tar.gz", cd)
	}
	entries := listTarGzEntries(t, w.Body.Bytes())
	if !entries["service.yaml"] || !entries["run.sh"] {
		t.Fatalf("default export missing expected files: %v", entries)
	}
	if entries["data/secret.db"] {
		t.Fatalf("default export should exclude data/secret.db, got entries: %v", entries)
	}

	// 3. GET /api/services/demo/export?profile=full（包含 data/secret.db）
	req = httptest.NewRequest(http.MethodGet, "/api/services/demo/export?profile=full", nil)
	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("export full: expected 200, got %d (body=%s)", w.Code, w.Body.String())
	}
	fullEntries := listTarGzEntries(t, w.Body.Bytes())
	if !fullEntries["data/secret.db"] {
		t.Fatalf("full profile export should include data/secret.db, got entries: %v", fullEntries)
	}

	// 4. GET /api/services/nover/export（无 version 时回退 nover.tar.gz）
	req = httptest.NewRequest(http.MethodGet, "/api/services/nover/export", nil)
	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("export nover: expected 200, got %d", w.Code)
	}
	if cd := w.Header().Get("Content-Disposition"); !strings.Contains(cd, "filename=nover.tar.gz") {
		t.Fatalf("Content-Disposition = %q, want filename=nover.tar.gz", cd)
	}

	// 5. 不存在的 profile -> 404 FILE_NOT_FOUND
	req = httptest.NewRequest(http.MethodGet, "/api/services/demo/export?profile=nonexistent", nil)
	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), string(errors.ErrFileNotFound)) {
		t.Fatalf("nonexistent profile: expected 404 %s, got %d %s", errors.ErrFileNotFound, w.Code, w.Body.String())
	}

	// 6. 不存在的服务 -> 404 SERVICE_NOT_FOUND（export 与 export-profiles）
	for _, url := range []string{"/api/services/not-exists/export", "/api/services/not-exists/export-profiles"} {
		req = httptest.NewRequest(http.MethodGet, url, nil)
		w = httptest.NewRecorder()
		s.router.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), string(errors.ErrServiceNotFound)) {
			t.Fatalf("%s: expected 404 %s, got %d %s", url, errors.ErrServiceNotFound, w.Code, w.Body.String())
		}
	}
}

func listTarGzEntries(t *testing.T, data []byte) map[string]bool {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer gr.Close()
	tr := tar.NewReader(gr)
	out := make(map[string]bool)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar.Next: %v", err)
		}
		out[strings.TrimPrefix(hdr.Name, "./")] = true
	}
	return out
}
