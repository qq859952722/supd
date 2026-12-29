package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/supdorg/supd/internal/config"
)

// R4-12 回归：supd validate 必须跳过 `.bak.<ts>` 备份目录（且不因目录名 != meta.Name 误报），
// 与 watch/discovery.go 的 isBackupDir 规则一致（旧实现会误报名称不匹配）。
func TestValidateServicesAndExtensions_SkipsBackupDirs(t *testing.T) {
	baseDir := t.TempDir()
	extRoot := filepath.Join(baseDir, "extensions")

	// 正常扩展
	good := filepath.Join(extRoot, "good-ext")
	if err := os.MkdirAll(good, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(good, "meta.yaml"), []byte("name: good-ext\nversion: \"1.0.0\"\nentry: run.sh\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// 删除遗留的备份目录（名字里含 .bak，meta 的 name 与目录名不同）
	bak := filepath.Join(extRoot, "good-ext.bak.20261226010101")
	if err := os.MkdirAll(bak, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bak, "meta.yaml"), []byte("name: good-ext\nversion: \"1.0.0\"\nentry: run.sh\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var r ValidateResult
	count := validateServicesAndExtensionsAt(baseDir, nil, &r)
	if count != 1 {
		t.Fatalf("expected only 1 valid extension (backup dir skipped), got %d", count)
	}
	for _, e := range r.Errors {
		if strings.Contains(e, "does not match directory name") {
			t.Fatalf("backup dir must be skipped, but got name-mismatch error: %s", e)
		}
	}
}

// R4-12 回归：仅有 data/ 残留的服务目录静默跳过；缺失 service.yaml 的非残留目录必须报错
// （与 discovery.go 的 isPreservedDataOnlyDir / REQ-F-025 一致，避免 validate 静默漏报）。
func TestValidateServicesAndExtensions_DataOnlyVsMissingManifest(t *testing.T) {
	baseDir := t.TempDir()
	servicesRoot := filepath.Join(baseDir, "services")

	// 删除服务后仅剩 data/ 的合法残留目录
	dataOnly := filepath.Join(servicesRoot, "data-only")
	if err := os.MkdirAll(filepath.Join(dataOnly, "data"), 0755); err != nil {
		t.Fatal(err)
	}
	// 缺失 service.yaml 且非仅 data/ → 必须报错
	broken := filepath.Join(servicesRoot, "broken-svc")
	if err := os.MkdirAll(filepath.Join(broken, "etc"), 0755); err != nil {
		t.Fatal(err)
	}

	var r ValidateResult
	count := validateServicesAndExtensionsAt(baseDir, nil, &r)
	if count != 0 {
		t.Fatalf("expected 0 valid configs (both dirs invalid/residual), got %d", count)
	}
	foundMissing := false
	for _, e := range r.Errors {
		if strings.Contains(e, "broken-svc") && strings.Contains(e, "missing service.yaml") {
			foundMissing = true
		}
		if strings.Contains(e, "data-only") {
			t.Fatalf("data-only residual dir must be skipped silently, but got error: %s", e)
		}
	}
	if !foundMissing {
		t.Fatalf("expected 'missing service.yaml' error for broken-svc, got errors: %v", r.Errors)
	}
}

// R4-13 回归：单文件模式相对路径必须正确解析（旧实现 filepath.Dir("system.yaml")=="." 必败）。
func TestRunValidate_RelativeSingleFile(t *testing.T) {
	baseDir := t.TempDir()
	sysDir := filepath.Join(baseDir, "systems", "rel-sys")
	if err := os.MkdirAll(filepath.Join(sysDir, "rootfs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysDir, "system.yaml"), []byte("name: rel-sys\n"), 0644); err != nil {
		t.Fatal(err)
	}

	oldWD, _ := os.Getwd()
	defer func() { _ = os.Chdir(oldWD) }()
	if err := os.Chdir(baseDir); err != nil {
		t.Fatal(err)
	}
	rel := filepath.Join("systems", "rel-sys", "system.yaml")

	// 直接调用真实 runValidate 入口（使用相对路径），验证单文件模式不退化为 "."
	oldType := validateType
	oldFmt := validateOutputFormat
	oldJSON := validateOutputJSON
	defer func() {
		validateType = oldType
		validateOutputFormat = oldFmt
		validateOutputJSON = oldJSON
	}()
	validateType = ""
	validateOutputFormat = string(OutputJSON)
	validateOutputJSON = false

	if err := runValidate(nil, []string{rel}); err != nil {
		t.Fatalf("runValidate(%q) failed: %v", rel, err)
	}

	// R5-4 回归：单文件模式 service.yaml / meta.yaml 也必须校验 name == dirName
	svcDir := filepath.Join(baseDir, "services", "svc-real")
	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatal(err)
	}
	badSvc := filepath.Join(svcDir, "service.yaml")
	if err := os.WriteFile(badSvc, []byte("name: wrong-name\ncommand: [\"/bin/true\"]\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := runValidate(nil, []string{filepath.Join("services", "svc-real", "service.yaml")}); err == nil {
		t.Fatal("expected single-file service.yaml with mismatched dir name to fail")
	}

	extDir := filepath.Join(baseDir, "extensions", "ext-real")
	if err := os.MkdirAll(extDir, 0755); err != nil {
		t.Fatal(err)
	}
	badExt := filepath.Join(extDir, "meta.yaml")
	if err := os.WriteFile(badExt, []byte("name: wrong-ext\nversion: \"1.0.0\"\nentry: run.sh\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := runValidate(nil, []string{filepath.Join("extensions", "ext-real", "meta.yaml")}); err == nil {
		t.Fatal("expected single-file meta.yaml with mismatched dir name to fail")
	}

	// 保持 config import 使用
	_ = config.GetExtensionHardLimit()
}

// R5-4 回归：systems/ 与 services/*/extensions/ 统一经由 watch.IsBackupDir / watch.ResolveEntryDir，
// 跳过 `.bak` 备份目录并拦截越界 symlink 目录（不因 Glob 绕过）。
func TestValidateServicesAndExtensions_SystemsBackupAndEscapingSymlink(t *testing.T) {
	baseDir := t.TempDir()
	outsideDir := t.TempDir()

	// 合法虚拟系统 + .bak 备份目录（不应误报名称不匹配）
	goodSys := filepath.Join(baseDir, "systems", "alpine")
	if err := os.MkdirAll(filepath.Join(goodSys, "rootfs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goodSys, "system.yaml"), []byte("name: alpine\n"), 0644); err != nil {
		t.Fatal(err)
	}
	bakSys := filepath.Join(baseDir, "systems", "alpine.bak.20261226")
	if err := os.MkdirAll(filepath.Join(bakSys, "rootfs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bakSys, "system.yaml"), []byte("name: alpine\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 越界 symlink 虚拟系统 → 必须报错
	outsideSys := filepath.Join(outsideDir, "evil-sys")
	if err := os.MkdirAll(filepath.Join(outsideSys, "rootfs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideSys, "system.yaml"), []byte("name: evil-sys\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideSys, filepath.Join(baseDir, "systems", "evil-sys")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	var r ValidateResult
	count := validateServicesAndExtensionsAt(baseDir, nil, &r)
	if count != 1 {
		t.Fatalf("expected 1 valid system (bak skipped, escaping symlink rejected), got %d (errors=%v)", count, r.Errors)
	}
	foundEscape := false
	for _, e := range r.Errors {
		if strings.Contains(e, "evil-sys") && strings.Contains(e, "escapes") {
			foundEscape = true
		}
		if strings.Contains(e, "alpine.bak") {
			t.Fatalf("systems backup dir must be skipped, got error: %s", e)
		}
	}
	if !foundEscape {
		t.Fatalf("expected escaping symlink error for systems/evil-sys, got: %v", r.Errors)
	}
}

// H-06-01 回归：supd validate 目录模式中，断链 rootfs 软链应优先报精确软链解析错误（而非含糊的 missing rootfs directory），
// 而普通缺失 rootfs 目录继续报 missing rootfs directory。
func TestValidateServicesAndExtensions_BrokenRootFSSymlink_H0601(t *testing.T) {
	baseDir := t.TempDir()

	brokenSys := filepath.Join(baseDir, "systems", "broken-sys")
	if err := os.MkdirAll(brokenSys, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brokenSys, "system.yaml"), []byte("name: broken-sys\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/nonexistent-supd-h0601-validate-target", filepath.Join(brokenSys, "rootfs")); err != nil {
		t.Fatal(err)
	}

	missingSys := filepath.Join(baseDir, "systems", "missing-sys")
	if err := os.MkdirAll(missingSys, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(missingSys, "system.yaml"), []byte("name: missing-sys\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var r ValidateResult
	count := validateServicesAndExtensionsAt(baseDir, nil, &r)
	if count != 0 {
		t.Fatalf("expected 0 valid systems, got %d", count)
	}

	var brokenErr, missingErr string
	for _, e := range r.Errors {
		if strings.Contains(e, "broken-sys") {
			brokenErr = e
		}
		if strings.Contains(e, "missing-sys") {
			missingErr = e
		}
	}
	if brokenErr == "" || strings.Contains(brokenErr, "missing rootfs directory") || !strings.Contains(brokenErr, "invalid virtual system rootfs") {
		t.Fatalf("broken-sys error = %q, want specific invalid rootfs symlink error (not 'missing rootfs directory')", brokenErr)
	}
	if missingErr == "" || !strings.Contains(missingErr, "missing rootfs directory") {
		t.Fatalf("missing-sys error = %q, want 'missing rootfs directory'", missingErr)
	}
}
