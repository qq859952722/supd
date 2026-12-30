package watch

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

// createTestDir 创建临时测试目录结构
func createTestDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "supd-discovery-test-")
	if err != nil {
		t.Fatalf("create temp dir: %v", err)
	}
	return dir
}

// validServiceYAML 返回一个合法的 service.yaml 内容
func validServiceYAML(name string) string {
	return "name: " + name + "\nversion: \"1.0.0\"\ncommand: [\"/usr/bin/echo\", \"hello\"]\n"
}

// validExtensionYAML 返回一个合法的 meta.yaml 内容
func validExtensionYAML(name string) string {
	return "name: " + name + "\nversion: \"1.0.0\"\nentry: run.sh\n"
}

// validEnvYAML 返回一个合法的 env.yaml 内容
func validEnvYAML() string {
	return "env:\n  FOO:\n    value: bar\n"
}

func TestScan_EmptyDirectory(t *testing.T) {
	// REQ-F-025: 空目录扫描返回空结果
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	if len(result.Services) != 0 {
		t.Errorf("expected 0 services, got %d", len(result.Services))
	}
	if len(result.GlobalExts) != 0 {
		t.Errorf("expected 0 global extensions, got %d", len(result.GlobalExts))
	}
	if len(result.Runtimes) != 0 {
		t.Errorf("expected 0 runtimes, got %d", len(result.Runtimes))
	}
	if len(result.Errors) != 0 {
		t.Errorf("expected 0 errors, got %d", len(result.Errors))
	}
}

func TestScan_NonexistentBaseDir(t *testing.T) {
	// REQ-F-025: 基础目录不存在时返回空结果
	d := NewDiscovery("/nonexistent/supd", "/nonexistent/log")
	result := d.Scan()

	if len(result.Services) != 0 {
		t.Errorf("expected 0 services, got %d", len(result.Services))
	}
	if len(result.GlobalExts) != 0 {
		t.Errorf("expected 0 global extensions, got %d", len(result.GlobalExts))
	}
	if len(result.Runtimes) != 0 {
		t.Errorf("expected 0 runtimes, got %d", len(result.Runtimes))
	}
	if len(result.Errors) != 0 {
		t.Errorf("expected 0 errors, got %d", len(result.Errors))
	}
}

func TestDiscoverServices_Normal(t *testing.T) {
	// REQ-F-025: 正常服务发现（3个服务）
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	servicesDir := filepath.Join(dir, "services")
	for _, name := range []string{"web", "api", "db"} {
		svcDir := filepath.Join(servicesDir, name)
		if err := os.MkdirAll(svcDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte(validServiceYAML(name)), 0644); err != nil {
			t.Fatal(err)
		}
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	if len(result.Services) != 3 {
		t.Fatalf("expected 3 services, got %d", len(result.Services))
	}

	for _, name := range []string{"web", "api", "db"} {
		svc, ok := result.Services[name]
		if !ok {
			t.Errorf("service %q not found", name)
			continue
		}
		if svc.Name != name {
			t.Errorf("expected name %q, got %q", name, svc.Name)
		}
		if svc.ConfigPath != filepath.Join(dir, "services", name, "service.yaml") {
			t.Errorf("unexpected ConfigPath: %s", svc.ConfigPath)
		}
		if svc.Config == nil {
			t.Errorf("service %q Config is nil", name)
		}
		if svc.Config.Name != name {
			t.Errorf("expected config name %q, got %q", name, svc.Config.Name)
		}
	}
}

func TestDiscoverServices_MissingServiceYAML(t *testing.T) {
	// REQ-F-025: 缺少 service.yaml 的目录被跳过并记录错误
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	servicesDir := filepath.Join(dir, "services")

	// 正常服务
	goodDir := filepath.Join(servicesDir, "good")
	if err := os.MkdirAll(goodDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goodDir, "service.yaml"), []byte(validServiceYAML("good")), 0644); err != nil {
		t.Fatal(err)
	}

	// 缺少 service.yaml 的目录
	badDir := filepath.Join(servicesDir, "bad")
	if err := os.MkdirAll(badDir, 0755); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	if len(result.Services) != 1 {
		t.Errorf("expected 1 service, got %d", len(result.Services))
	}
	if _, ok := result.Services["good"]; !ok {
		t.Error("service 'good' not found")
	}

	// 应该有1个错误
	found := false
	for _, e := range result.Errors {
		if e.Path == badDir && e.Message == "missing service.yaml" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected error for missing service.yaml in %s, got errors: %+v", badDir, result.Errors)
	}
}

func TestDiscoverServices_InvalidServiceYAML(t *testing.T) {
	// REQ-F-025: 解析失败的配置记录到 Errors
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	servicesDir := filepath.Join(dir, "services")
	svcDir := filepath.Join(servicesDir, "broken")
	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatal(err)
	}
	// 无效 YAML 内容（缺少必填字段）
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte("invalid: yaml\n"), 0644); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	// N-04-1: 配置损坏的服务应保留在 Services 中（Config == nil 且 ParseError 非空），供 API/WebUI 展示
	if len(result.Services) != 1 {
		t.Errorf("expected 1 broken service entry, got %d", len(result.Services))
	} else if broken, ok := result.Services["broken"]; !ok || broken.Config != nil || broken.ParseError == "" {
		t.Errorf("expected broken service entry with Config=nil and ParseError!=empty, got %+v", broken)
	}
	if len(result.Errors) == 0 {
		t.Error("expected at least one error for invalid service.yaml")
	}
}

func TestDiscoverServices_WithEnvYAML(t *testing.T) {
	// REQ-F-025: env.yaml 可选（不强制要求）
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	servicesDir := filepath.Join(dir, "services")

	// 服务带 env.yaml
	withEnv := filepath.Join(servicesDir, "withenv")
	if err := os.MkdirAll(withEnv, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(withEnv, "service.yaml"), []byte(validServiceYAML("withenv")), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(withEnv, "env.yaml"), []byte(validEnvYAML()), 0644); err != nil {
		t.Fatal(err)
	}

	// 服务不带 env.yaml
	withoutEnv := filepath.Join(servicesDir, "withoutenv")
	if err := os.MkdirAll(withoutEnv, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(withoutEnv, "service.yaml"), []byte(validServiceYAML("withoutenv")), 0644); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	if len(result.Services) != 2 {
		t.Fatalf("expected 2 services, got %d", len(result.Services))
	}

	svcWith := result.Services["withenv"]
	if svcWith.EnvPath == "" {
		t.Error("expected EnvPath to be set for 'withenv'")
	}

	svcWithout := result.Services["withoutenv"]
	if svcWithout.EnvPath != "" {
		t.Errorf("expected EnvPath to be empty for 'withoutenv', got %q", svcWithout.EnvPath)
	}
}

func TestDiscoverServices_FilesInServicesDir(t *testing.T) {
	// REQ-F-025: services/ 下的普通文件应被忽略，只扫描子目录
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	servicesDir := filepath.Join(dir, "services")
	if err := os.MkdirAll(servicesDir, 0755); err != nil {
		t.Fatal(err)
	}
	// 在 services/ 下创建一个普通文件
	if err := os.WriteFile(filepath.Join(servicesDir, "README.md"), []byte("ignore me"), 0644); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	if len(result.Services) != 0 {
		t.Errorf("expected 0 services (files should be ignored), got %d", len(result.Services))
	}
	if len(result.Errors) != 0 {
		t.Errorf("expected 0 errors, got %d", len(result.Errors))
	}
}

func TestDiscoverGlobalExtensions_Normal(t *testing.T) {
	// REQ-F-025: 全局扩展发现
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	extDir := filepath.Join(dir, "extensions")
	for _, name := range []string{"backup", "cleanup"} {
		subDir := filepath.Join(extDir, name)
		if err := os.MkdirAll(subDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(subDir, "meta.yaml"), []byte(validExtensionYAML(name)), 0644); err != nil {
			t.Fatal(err)
		}
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	if len(result.GlobalExts) != 2 {
		t.Fatalf("expected 2 global extensions, got %d", len(result.GlobalExts))
	}

	for _, name := range []string{"backup", "cleanup"} {
		ext, ok := result.GlobalExts[name]
		if !ok {
			t.Errorf("extension %q not found", name)
			continue
		}
		if ext.Name != name {
			t.Errorf("expected name %q, got %q", name, ext.Name)
		}
		if ext.ServiceName != "" {
			t.Errorf("global extension should have empty ServiceName, got %q", ext.ServiceName)
		}
		if ext.Meta == nil {
			t.Errorf("extension %q Meta is nil", name)
		}
	}
}

func TestDiscoverGlobalExtensions_MissingMetaYAML(t *testing.T) {
	// REQ-F-025: 缺少 meta.yaml 的扩展目录被跳过
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	extDir := filepath.Join(dir, "extensions")

	// 正常扩展
	goodDir := filepath.Join(extDir, "good-ext")
	if err := os.MkdirAll(goodDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goodDir, "meta.yaml"), []byte(validExtensionYAML("good-ext")), 0644); err != nil {
		t.Fatal(err)
	}

	// 缺少 meta.yaml
	badDir := filepath.Join(extDir, "bad-ext")
	if err := os.MkdirAll(badDir, 0755); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	if len(result.GlobalExts) != 1 {
		t.Errorf("expected 1 global extension, got %d", len(result.GlobalExts))
	}

	found := false
	for _, e := range result.Errors {
		if e.Path == badDir && e.Message == "missing meta.yaml" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected error for missing meta.yaml in %s", badDir)
	}
}

func TestDiscoverGlobalExtensions_InvalidMetaYAML(t *testing.T) {
	// R-06 修复：meta.yaml 解析失败的全局扩展仍保留在列表中（Meta=nil + ParseError）
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	extDir := filepath.Join(dir, "extensions")
	brokenDir := filepath.Join(extDir, "broken")
	if err := os.MkdirAll(brokenDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brokenDir, "meta.yaml"), []byte("invalid: yaml\n"), 0644); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	// 解析失败的扩展仍保留在 GlobalExts 中以便前端诊断
	if len(result.GlobalExts) != 1 {
		t.Fatalf("expected 1 broken global extension retained for diagnosis, got %d", len(result.GlobalExts))
	}
	brokenExt, ok := result.GlobalExts["broken"]
	if !ok {
		t.Fatal("expected 'broken' global extension to be retained in list")
	}
	if brokenExt.Meta != nil {
		t.Errorf("expected Meta=nil for parse failure, got non-nil")
	}
	if brokenExt.ParseError == "" {
		t.Errorf("expected ParseError to be populated, got empty")
	}

	if len(result.Errors) == 0 {
		t.Error("expected at least one error for invalid meta.yaml")
	}
}

func TestDiscoverGlobalExtensions_WithEnvYAML(t *testing.T) {
	// REQ-F-025: 扩展级 env.yaml 可选
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	extDir := filepath.Join(dir, "extensions")

	withEnv := filepath.Join(extDir, "with-env")
	if err := os.MkdirAll(withEnv, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(withEnv, "meta.yaml"), []byte(validExtensionYAML("with-env")), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(withEnv, "env.yaml"), []byte(validEnvYAML()), 0644); err != nil {
		t.Fatal(err)
	}

	withoutEnv := filepath.Join(extDir, "without-env")
	if err := os.MkdirAll(withoutEnv, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(withoutEnv, "meta.yaml"), []byte(validExtensionYAML("without-env")), 0644); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	if len(result.GlobalExts) != 2 {
		t.Fatalf("expected 2 extensions, got %d", len(result.GlobalExts))
	}

	extWith := result.GlobalExts["with-env"]
	if extWith.EnvPath == "" {
		t.Error("expected EnvPath to be set")
	}

	extWithout := result.GlobalExts["without-env"]
	if extWithout.EnvPath != "" {
		t.Errorf("expected EnvPath to be empty, got %q", extWithout.EnvPath)
	}
}

func TestDiscoverRuntimes_Normal(t *testing.T) {
	// REQ-F-025: 运行时发现（文件和非文件混合）
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	runtimesDir := filepath.Join(dir, "runtimes")
	if err := os.MkdirAll(runtimesDir, 0755); err != nil {
		t.Fatal(err)
	}

	// 创建运行时文件
	if err := os.WriteFile(filepath.Join(runtimesDir, "bun"), []byte("#!/bin/sh"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimesDir, "deno"), []byte("#!/bin/sh"), 0755); err != nil {
		t.Fatal(err)
	}
	// 创建一个子目录（应被忽略）
	if err := os.MkdirAll(filepath.Join(runtimesDir, "not-a-runtime"), 0755); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	if len(result.Runtimes) != 2 {
		t.Fatalf("expected 2 runtimes, got %d", len(result.Runtimes))
	}

	expected := map[string]string{
		"bun":  filepath.Join(runtimesDir, "bun"),
		"deno": filepath.Join(runtimesDir, "deno"),
	}
	for name, expPath := range expected {
		got, ok := result.Runtimes[name]
		if !ok {
			t.Errorf("runtime %q not found", name)
			continue
		}
		if got != expPath {
			t.Errorf("runtime %q: expected path %q, got %q", name, expPath, got)
		}
	}

	// 目录不应出现在 runtimes 中
	if _, ok := result.Runtimes["not-a-runtime"]; ok {
		t.Error("directories should not appear as runtimes")
	}
}

// TestDiscoverRuntimes_StrictFilter 验证严格过滤：wasm/.so/文本/不可执行/点前缀均不注册
func TestDiscoverRuntimes_StrictFilter(t *testing.T) {
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	runtimesDir := filepath.Join(dir, "runtimes")
	if err := os.MkdirAll(runtimesDir, 0755); err != nil {
		t.Fatal(err)
	}

	// 合法 shebang：应注册
	if err := os.WriteFile(filepath.Join(runtimesDir, "ok-sh"), []byte("#!/bin/sh\necho hi\n"), 0755); err != nil {
		t.Fatal(err)
	}
	// 无执行位：不注册
	if err := os.WriteFile(filepath.Join(runtimesDir, "noexec"), []byte("#!/bin/sh\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// 普通文本：不注册
	if err := os.WriteFile(filepath.Join(runtimesDir, "plain.txt"), []byte("hello\n"), 0755); err != nil {
		t.Fatal(err)
	}
	// WASM magic：不注册
	if err := os.WriteFile(filepath.Join(runtimesDir, "z.wasm"), []byte("\x00asm\x01\x00\x00\x00"), 0755); err != nil {
		t.Fatal(err)
	}
	// 点前缀：不注册
	if err := os.WriteFile(filepath.Join(runtimesDir, ".DS_Store"), []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimesDir, ".supd-tmp-x"), []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	if len(result.Runtimes) != 1 {
		t.Fatalf("expected exactly 1 runtime, got %d (%v)", len(result.Runtimes), result.Runtimes)
	}
	if _, ok := result.Runtimes["ok-sh"]; !ok {
		t.Error("ok-sh should be registered")
	}
	for _, bad := range []string{"noexec", "plain.txt", "z.wasm", ".DS_Store", ".supd-tmp-x"} {
		if _, ok := result.Runtimes[bad]; ok {
			t.Errorf("invalid runtime %q should not be registered", bad)
		}
	}
}

// TestDiscoverRuntimes_FileAndDirSymlink 验证文件 symlink 注册、目录/悬空 symlink 拒绝
func TestDiscoverRuntimes_FileAndDirSymlink(t *testing.T) {
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	runtimesDir := filepath.Join(dir, "runtimes")
	if err := os.MkdirAll(runtimesDir, 0755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(runtimesDir, "real")
	if err := os.WriteFile(target, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	// 文件 symlink：注册（alias=symlink 名）
	if err := os.Symlink(target, filepath.Join(runtimesDir, "link-rt")); err != nil {
		t.Fatal(err)
	}
	// 目录 symlink：拒绝
	sub := filepath.Join(dir, "pkg")
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sub, filepath.Join(runtimesDir, "dir-link")); err != nil {
		t.Fatal(err)
	}
	// 悬空 symlink：拒绝
	if err := os.Symlink(filepath.Join(runtimesDir, "nonexistent"), filepath.Join(runtimesDir, "broken")); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	if _, ok := result.Runtimes["link-rt"]; !ok {
		t.Error("file symlink should be registered")
	}
	for _, bad := range []string{"dir-link", "broken"} {
		if _, ok := result.Runtimes[bad]; ok {
			t.Errorf("invalid symlink %q should not be registered", bad)
		}
	}
}

func TestDiscoverServiceExtensions_Normal(t *testing.T) {
	// REQ-F-025: 服务级扩展发现
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	servicesDir := filepath.Join(dir, "services")
	svcDir := filepath.Join(servicesDir, "web")
	svcExtDir := filepath.Join(svcDir, "extensions")

	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte(validServiceYAML("web")), 0644); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"logger", "monitor"} {
		extSubDir := filepath.Join(svcExtDir, name)
		if err := os.MkdirAll(extSubDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(extSubDir, "meta.yaml"), []byte(validExtensionYAML(name)), 0644); err != nil {
			t.Fatal(err)
		}
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	if len(result.Services) != 1 {
		t.Fatalf("expected 1 service, got %d", len(result.Services))
	}
	svc := result.Services["web"]
	if len(svc.Extensions) != 2 {
		t.Fatalf("expected 2 service extensions, got %d", len(svc.Extensions))
	}

	for _, name := range []string{"logger", "monitor"} {
		ext, ok := svc.Extensions[name]
		if !ok {
			t.Errorf("extension %q not found", name)
			continue
		}
		if ext.ServiceName != "web" {
			t.Errorf("expected ServiceName 'web', got %q", ext.ServiceName)
		}
		if ext.Meta == nil {
			t.Errorf("extension %q Meta is nil", name)
		}
	}
}

func TestDiscoverServiceExtensions_MissingMetaYAML(t *testing.T) {
	// REQ-F-025: 缺少 meta.yaml 的服务级扩展目录被跳过
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	servicesDir := filepath.Join(dir, "services")
	svcDir := filepath.Join(servicesDir, "web")
	svcExtDir := filepath.Join(svcDir, "extensions")

	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte(validServiceYAML("web")), 0644); err != nil {
		t.Fatal(err)
	}

	// 正常扩展
	goodExtDir := filepath.Join(svcExtDir, "good")
	if err := os.MkdirAll(goodExtDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goodExtDir, "meta.yaml"), []byte(validExtensionYAML("good")), 0644); err != nil {
		t.Fatal(err)
	}

	// 缺少 meta.yaml
	badExtDir := filepath.Join(svcExtDir, "bad")
	if err := os.MkdirAll(badExtDir, 0755); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	svc := result.Services["web"]
	if len(svc.Extensions) != 1 {
		t.Errorf("expected 1 service extension, got %d", len(svc.Extensions))
	}

	found := false
	for _, e := range result.Errors {
		if e.Path == badExtDir && e.Message == "missing meta.yaml" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected error for missing meta.yaml in %s", badExtDir)
	}
}

func TestDiscoverServiceExtensions_WithEnvYAML(t *testing.T) {
	// REQ-F-025: 服务级扩展的 env.yaml 可选
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	servicesDir := filepath.Join(dir, "services")
	svcDir := filepath.Join(servicesDir, "web")
	svcExtDir := filepath.Join(svcDir, "extensions")

	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte(validServiceYAML("web")), 0644); err != nil {
		t.Fatal(err)
	}

	// 带 env.yaml 的扩展
	withEnv := filepath.Join(svcExtDir, "with-env")
	if err := os.MkdirAll(withEnv, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(withEnv, "meta.yaml"), []byte(validExtensionYAML("with-env")), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(withEnv, "env.yaml"), []byte(validEnvYAML()), 0644); err != nil {
		t.Fatal(err)
	}

	// 不带 env.yaml 的扩展
	withoutEnv := filepath.Join(svcExtDir, "without-env")
	if err := os.MkdirAll(withoutEnv, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(withoutEnv, "meta.yaml"), []byte(validExtensionYAML("without-env")), 0644); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	svc := result.Services["web"]
	if len(svc.Extensions) != 2 {
		t.Fatalf("expected 2 extensions, got %d", len(svc.Extensions))
	}

	extWith := svc.Extensions["with-env"]
	if extWith.EnvPath == "" {
		t.Error("expected EnvPath to be set for 'with-env'")
	}

	extWithout := svc.Extensions["without-env"]
	if extWithout.EnvPath != "" {
		t.Errorf("expected EnvPath to be empty for 'without-env', got %q", extWithout.EnvPath)
	}
}

func TestDiscoverServiceExtensions_InvalidMetaYAML(t *testing.T) {
	// REQ-F-025: 解析失败的扩展配置记录到 Errors
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	servicesDir := filepath.Join(dir, "services")
	svcDir := filepath.Join(servicesDir, "web")
	svcExtDir := filepath.Join(svcDir, "extensions")

	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte(validServiceYAML("web")), 0644); err != nil {
		t.Fatal(err)
	}

	// 无效的 meta.yaml
	brokenDir := filepath.Join(svcExtDir, "broken")
	if err := os.MkdirAll(brokenDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brokenDir, "meta.yaml"), []byte("invalid: yaml\n"), 0644); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	svc := result.Services["web"]
	// R-06 修复：meta.yaml 解析失败时扩展仍保留在列表中（Meta=nil + ParseError），
	// 以便前端展示错误诊断。原 expected 0 extensions 行为已废弃。
	if len(svc.Extensions) != 1 {
		t.Fatalf("expected 1 broken extension retained for diagnosis, got %d", len(svc.Extensions))
	}
	brokenExt, ok := svc.Extensions["broken"]
	if !ok {
		t.Fatal("expected 'broken' extension to be retained in list")
	}
	if brokenExt.Meta != nil {
		t.Errorf("expected Meta=nil for parse failure, got non-nil")
	}
	if brokenExt.ParseError == "" {
		t.Errorf("expected ParseError to be populated, got empty")
	}

	if len(result.Errors) == 0 {
		t.Error("expected at least one error for invalid meta.yaml")
	}
}

func TestScan_FullDiscovery(t *testing.T) {
	// REQ-F-025: 全量扫描测试（所有5种发现规则组合）
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	// 创建服务
	servicesDir := filepath.Join(dir, "services")
	for _, name := range []string{"web", "api"} {
		svcDir := filepath.Join(servicesDir, name)
		if err := os.MkdirAll(svcDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte(validServiceYAML(name)), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// 服务级扩展
	webExtDir := filepath.Join(servicesDir, "web", "extensions", "logger")
	if err := os.MkdirAll(webExtDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webExtDir, "meta.yaml"), []byte(validExtensionYAML("logger")), 0644); err != nil {
		t.Fatal(err)
	}

	// 全局扩展
	extDir := filepath.Join(dir, "extensions", "backup")
	if err := os.MkdirAll(extDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "meta.yaml"), []byte(validExtensionYAML("backup")), 0644); err != nil {
		t.Fatal(err)
	}

	// 运行时
	runtimesDir := filepath.Join(dir, "runtimes")
	if err := os.MkdirAll(runtimesDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimesDir, "bun"), []byte("#!/bin/sh"), 0755); err != nil {
		t.Fatal(err)
	}

	// 环境变量
	envDir := filepath.Join(dir, "env")
	if err := os.MkdirAll(envDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(envDir, "00-base.yaml"), []byte(validEnvYAML()), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(envDir, "01-extra.yaml"), []byte(validEnvYAML()), 0644); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	// 验证服务
	if len(result.Services) != 2 {
		t.Errorf("expected 2 services, got %d", len(result.Services))
	}

	// 验证服务级扩展
	webSvc := result.Services["web"]
	if len(webSvc.Extensions) != 1 {
		t.Errorf("expected 1 extension for 'web', got %d", len(webSvc.Extensions))
	}
	if ext, ok := webSvc.Extensions["logger"]; !ok {
		t.Error("extension 'logger' not found in web service")
	} else if ext.ServiceName != "web" {
		t.Errorf("expected ServiceName 'web', got %q", ext.ServiceName)
	}

	// 验证全局扩展
	if len(result.GlobalExts) != 1 {
		t.Errorf("expected 1 global extension, got %d", len(result.GlobalExts))
	}
	if ext, ok := result.GlobalExts["backup"]; !ok {
		t.Error("global extension 'backup' not found")
	} else if ext.ServiceName != "" {
		t.Errorf("global extension should have empty ServiceName, got %q", ext.ServiceName)
	}

	// 验证运行时
	if len(result.Runtimes) != 1 {
		t.Errorf("expected 1 runtime, got %d", len(result.Runtimes))
	}
	_ = envDir
}

// E-04 / A-08-4 回归测试：services / extensions / service-extensions 均静默跳过点前缀隐藏/staging 目录，不产生瞬时假错误。
func TestDiscovery_SkipsHiddenStagingDirs_E04(t *testing.T) {
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	// 正常服务 + 隐藏 staging 目录
	svcDir := filepath.Join(dir, "services", "demo")
	if err := os.MkdirAll(filepath.Join(svcDir, "extensions", ".staging-ext"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte(validServiceYAML("demo")), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "services", ".staging-svc"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "extensions", ".staging-global"), 0755); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	res := d.Scan()
	if len(res.Errors) != 0 {
		t.Fatalf("expected 0 errors when hidden staging dirs exist, got %+v", res.Errors)
	}
	if _, ok := res.Services["demo"]; !ok {
		t.Fatal("expected valid service demo to be discovered")
	}
}

type countWarnHandler struct {
	count *atomic.Int64
}

func (h countWarnHandler) Enabled(_ context.Context, lvl slog.Level) bool { return lvl >= slog.LevelWarn }
func (h countWarnHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn {
		h.count.Add(1)
	}
	return nil
}
func (h countWarnHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h countWarnHandler) WithGroup(string) slog.Handler      { return h }

// E-05 / WP4-EX-4 回归测试：发现期 depends_on 缺失 WARN 去重，且依赖恢复后再次缺失时可重新告警。
func TestDiscovery_WarnMissingDependenciesDedup_E05(t *testing.T) {
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	svcDir := filepath.Join(dir, "services", "app")
	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte(`
name: app
version: 1.0.0
command: ["/bin/true"]
depends_on: ["db"]
`), 0644); err != nil {
		t.Fatal(err)
	}

	var warns atomic.Int64
	prev := slog.Default()
	slog.SetDefault(slog.New(countWarnHandler{count: &warns}))
	defer slog.SetDefault(prev)

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	d.Scan()
	d.Scan()
	if got := warns.Load(); got != 1 {
		t.Fatalf("expected 1 deduplicated WARN across 2 scans, got %d", got)
	}

	// 补齐 db 后再删除 db，应重新告警 1 次
	dbDir := filepath.Join(dir, "services", "db")
	if err := os.MkdirAll(dbDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dbDir, "service.yaml"), []byte(validServiceYAML("db")), 0644); err != nil {
		t.Fatal(err)
	}
	d.Scan()
	_ = os.RemoveAll(dbDir)
	d.Scan()
	if got := warns.Load(); got != 2 {
		t.Fatalf("expected WARN to re-fire after recovery+regression, got %d", got)
	}
}

func TestScan_PartialFailure(t *testing.T) {
	// REQ-F-025: 单个服务/扩展解析失败不影响其他
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	servicesDir := filepath.Join(dir, "services")

	// 正常服务
	goodDir := filepath.Join(servicesDir, "good")
	if err := os.MkdirAll(goodDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goodDir, "service.yaml"), []byte(validServiceYAML("good")), 0644); err != nil {
		t.Fatal(err)
	}

	// 缺少 service.yaml
	missingDir := filepath.Join(servicesDir, "missing")
	if err := os.MkdirAll(missingDir, 0755); err != nil {
		t.Fatal(err)
	}

	// 无效 service.yaml
	brokenDir := filepath.Join(servicesDir, "broken")
	if err := os.MkdirAll(brokenDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brokenDir, "service.yaml"), []byte("bad: data\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 全局扩展——正常
	extDir := filepath.Join(dir, "extensions", "ok-ext")
	if err := os.MkdirAll(extDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "meta.yaml"), []byte(validExtensionYAML("ok-ext")), 0644); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	// N-04-1: good 服务正常（Config != nil），broken 服务保留错误条目（Config == nil, ParseError != ""）
	if len(result.Services) != 2 {
		t.Errorf("expected 2 service entries (1 valid + 1 broken), got %d", len(result.Services))
	}
	if good, ok := result.Services["good"]; !ok || good.Config == nil {
		t.Error("service 'good' not found or Config is nil")
	}
	if broken, ok := result.Services["broken"]; !ok || broken.Config != nil || broken.ParseError == "" {
		t.Errorf("expected broken service entry with ParseError, got %+v", broken)
	}

	// 全局扩展不受影响
	if len(result.GlobalExts) != 1 {
		t.Errorf("expected 1 global extension, got %d", len(result.GlobalExts))
	}

	// 应该有2个错误（missing + broken）
	if len(result.Errors) < 2 {
		t.Errorf("expected at least 2 errors, got %d: %+v", len(result.Errors), result.Errors)
	}
}

func TestScan_ServiceWithoutExtensionsDir(t *testing.T) {
	// REQ-F-025: 服务目录下没有 extensions/ 子目录是正常的
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	servicesDir := filepath.Join(dir, "services")
	svcDir := filepath.Join(servicesDir, "simple")
	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte(validServiceYAML("simple")), 0644); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	if len(result.Services) != 1 {
		t.Errorf("expected 1 service, got %d", len(result.Services))
	}
	svc := result.Services["simple"]
	if len(svc.Extensions) != 0 {
		t.Errorf("expected 0 extensions, got %d", len(svc.Extensions))
	}
	if len(result.Errors) != 0 {
		t.Errorf("expected 0 errors, got %d: %+v", len(result.Errors), result.Errors)
	}
}

// TestIsBackupDir 验证 isBackupDir 对各种目录名的判断
// BUG 修复：删除扩展/服务时生成 .bak.<timestamp> 备份目录，扫描时应跳过
func TestIsBackupDir(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"foo.bak.20260723-100440", true},     // 标准备份名
		{"foo.bak.bak.20260723-100426", true}, // 双重备份（重复删除）
		{"qbittorrent-updater", false},        // 合法扩展名
		{"supd-startup-hook", false},          // 合法扩展名
		{"", false},                           // 空字符串
		{"mybak", false},                      // 含 bak 子串但不含点
		{"a.b.c", false},                      // 含点但不含 bak
	}
	for _, c := range cases {
		if got := isBackupDir(c.name); got != c.want {
			t.Errorf("isBackupDir(%q) = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestDiscoverGlobalExtensions_SkipsBackupDirs 验证全局扩展扫描跳过 .bak 备份目录
// BUG：DeleteExtension 把目录 rename 为 .bak.<timestamp>，扫描器不过滤会重复显示已删扩展
func TestDiscoverGlobalExtensions_SkipsBackupDirs(t *testing.T) {
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	extDir := filepath.Join(dir, "extensions")
	// 正常扩展 + 备份目录（两者 meta.yaml 都合法，模拟真实删除场景）
	for _, dirName := range []string{"my-ext", "my-ext.bak.20260723-100440"} {
		subDir := filepath.Join(extDir, dirName)
		if err := os.MkdirAll(subDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(subDir, "meta.yaml"), []byte(validExtensionYAML("my-ext")), 0644); err != nil {
			t.Fatal(err)
		}
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	if len(result.GlobalExts) != 1 {
		t.Fatalf("expected 1 global extension (backup should be skipped), got %d", len(result.GlobalExts))
	}
	if _, ok := result.GlobalExts["my-ext"]; !ok {
		t.Errorf("normal extension my-ext not found")
	}
	if _, ok := result.GlobalExts["my-ext.bak.20260723-100440"]; ok {
		t.Errorf("backup directory should not be scanned as extension")
	}
}

// TestDiscoverServiceExtensions_SkipsBackupDirs 验证服务级扩展扫描跳过 .bak 备份目录
func TestDiscoverServiceExtensions_SkipsBackupDirs(t *testing.T) {
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	svcExtDir := filepath.Join(dir, "services", "foo", "extensions")
	for _, dirName := range []string{"svc-ext", "svc-ext.bak.20260723-100440"} {
		subDir := filepath.Join(svcExtDir, dirName)
		if err := os.MkdirAll(subDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(subDir, "meta.yaml"), []byte(validExtensionYAML("svc-ext")), 0644); err != nil {
			t.Fatal(err)
		}
	}
	// 服务本身
	svcDir := filepath.Join(dir, "services", "foo")
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte(validServiceYAML("foo")), 0644); err != nil {
		t.Fatal(err)
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	svc, ok := result.Services["foo"]
	if !ok {
		t.Fatalf("service foo not found")
	}
	if len(svc.Extensions) != 1 {
		t.Fatalf("expected 1 service extension (backup should be skipped), got %d", len(svc.Extensions))
	}
	if _, ok := svc.Extensions["svc-ext"]; !ok {
		t.Errorf("normal service extension svc-ext not found")
	}
	if _, ok := svc.Extensions["svc-ext.bak.20260723-100440"]; ok {
		t.Errorf("backup directory should not be scanned as service extension")
	}
}

func TestDiscoverGlobalExtensionsConfiguredDirs(t *testing.T) {
	baseDir := t.TempDir()
	absoluteRoot := t.TempDir()
	for root, name := range map[string]string{
		filepath.Join(baseDir, "custom-extensions"): "relative-ext",
		absoluteRoot: "absolute-ext",
	} {
		extDir := filepath.Join(root, name)
		if err := os.MkdirAll(extDir, 0755); err != nil {
			t.Fatal(err)
		}
		meta := "name: " + name + "\nversion: \"1.0.0\"\nentry: /bin/true\n"
		if err := os.WriteFile(filepath.Join(extDir, "meta.yaml"), []byte(meta), 0644); err != nil {
			t.Fatal(err)
		}
	}

	result := NewDiscovery(baseDir, "", "custom-extensions", absoluteRoot).Scan()
	if len(result.Errors) != 0 {
		t.Fatalf("discovery errors: %v", result.Errors)
	}
	for _, name := range []string{"relative-ext", "absolute-ext"} {
		if _, ok := result.GlobalExts[name]; !ok {
			t.Errorf("extension %s not discovered", name)
		}
	}
}

// TestDiscoverServices_SkipsBackupDirs 验证服务扫描跳过 .bak 备份目录
func TestDiscoverServices_SkipsBackupDirs(t *testing.T) {
	dir := createTestDir(t)
	defer os.RemoveAll(dir)

	servicesDir := filepath.Join(dir, "services")
	for _, dirName := range []string{"real-svc", "real-svc.bak.20260723-100440"} {
		svcDir := filepath.Join(servicesDir, dirName)
		if err := os.MkdirAll(svcDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte(validServiceYAML("real-svc")), 0644); err != nil {
			t.Fatal(err)
		}
	}

	d := NewDiscovery(dir, filepath.Join(dir, "log"))
	result := d.Scan()

	if len(result.Services) != 1 {
		t.Fatalf("expected 1 service (backup should be skipped), got %d", len(result.Services))
	}
	if _, ok := result.Services["real-svc"]; !ok {
		t.Errorf("normal service real-svc not found")
	}
	if _, ok := result.Services["real-svc.bak.20260723-100440"]; ok {
		t.Errorf("backup directory should not be scanned as service")
	}
}

// TestDiscovery_WarnMissingDependencies_DedupAcrossInstances_A0603 验证 A-06-03：
// 1) 同一 baseDir 跨新 Discovery 实例（含尾斜杠差异）去重；
// 2) 不同 baseDir 互不干扰；
// 3) 依赖恢复后再次缺失能重新告警；
// 4) 并发新建 Discovery 实例扫描无竞态且仅告警 1 次。
func TestDiscovery_WarnMissingDependencies_DedupAcrossInstances_A0603(t *testing.T) {
	resetDepWarnDedup()
	t.Cleanup(resetDepWarnDedup)
	dirA := t.TempDir()
	dirB := t.TempDir()
	dirC := t.TempDir()

	writeAppWithMissingDep := func(baseDir string) {
		svcDir := filepath.Join(baseDir, "services", "app")
		if err := os.MkdirAll(svcDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte("name: app\nversion: 1.0.0\ncommand: [\"/bin/true\"]\ndepends_on: [\"db\"]\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	writeAppWithMissingDep(dirA)
	writeAppWithMissingDep(dirC)

	var warns atomic.Int64
	prev := slog.Default()
	slog.SetDefault(slog.New(countWarnHandler{count: &warns}))
	defer slog.SetDefault(prev)

	// 1) 同一 baseDir（不带与带尾斜杠）使用两个全新 Discovery 实例扫描 → 仅告警 1 次
	NewDiscovery(dirA, "").Scan()
	NewDiscovery(dirA+string(filepath.Separator), "").Scan()
	if got := warns.Load(); got != 1 {
		t.Fatalf("expected 1 deduplicated WARN across new Discovery instances for dirA, got %d", got)
	}

	// 2) 独立目录 dirB（无悬空依赖）扫描不得清掉 dirA 的去重状态
	NewDiscovery(dirB, "").Scan()
	NewDiscovery(dirA, "").Scan()
	if got := warns.Load(); got != 1 {
		t.Fatalf("scanning unrelated dirB must not clear dirA dedup state, got %d warns", got)
	}

	// 3) 补建 db 服务后扫描（清掉记录），再删除 db 重新扫描 → 应重新触发 1 次告警
	dbDir := filepath.Join(dirA, "services", "db")
	if err := os.MkdirAll(dbDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dbDir, "service.yaml"), []byte(validServiceYAML("db")), 0644); err != nil {
		t.Fatal(err)
	}
	NewDiscovery(dirA, "").Scan()
	if err := os.RemoveAll(dbDir); err != nil {
		t.Fatal(err)
	}
	NewDiscovery(dirA, "").Scan()
	if got := warns.Load(); got != 2 {
		t.Fatalf("expected re-warn after recovery and re-break (total 2), got %d", got)
	}

	// 4) 8 goroutine 并发新建 Discovery 实例扫描 dirC → 仅新增 1 次告警（total=3）且无竞态
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			NewDiscovery(dirC, "").Scan()
		}()
	}
	wg.Wait()
	if got := warns.Load(); got != 3 {
		t.Fatalf("expected exactly 1 WARN across 8 concurrent scans on dirC (total 3), got %d", got)
	}
}
