package watch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/supdorg/supd/internal/config"
)

func TestDiscoverSystemsAndCrossReferences(t *testing.T) {
	baseDir := t.TempDir()

	// 有效虚拟系统
	sysDir := filepath.Join(baseDir, "systems", "debian12-node")
	if err := os.MkdirAll(filepath.Join(sysDir, "rootfs", "etc"), 0755); err != nil {
		t.Fatal(err)
	}
	sysYAML := "name: debian12-node\ndescription: Debian 12\nreadonly: false\nenv:\n  LANG: C.UTF-8\n"
	if err := os.WriteFile(filepath.Join(sysDir, "system.yaml"), []byte(sysYAML), 0644); err != nil {
		t.Fatal(err)
	}

	// .bak 备份目录应被跳过
	bakDir := filepath.Join(baseDir, "systems", "old-sys.bak.123")
	if err := os.MkdirAll(filepath.Join(bakDir, "rootfs"), 0755); err != nil {
		t.Fatal(err)
	}

	// 服务引用存在的虚拟系统
	svcGood := filepath.Join(baseDir, "services", "good-svc")
	if err := os.MkdirAll(svcGood, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcGood, "service.yaml"), []byte("name: good-svc\nversion: 1.0.0\ncommand: node app.js\nsystem: debian12-node\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 服务引用不存在的虚拟系统
	svcBad := filepath.Join(baseDir, "services", "bad-svc")
	if err := os.MkdirAll(svcBad, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcBad, "service.yaml"), []byte("name: bad-svc\nversion: 1.0.0\ncommand: node app.js\nsystem: missing-sys\n"), 0644); err != nil {
		t.Fatal(err)
	}

	res := NewDiscovery(baseDir, "").Scan()
	if len(res.Systems) != 1 {
		t.Fatalf("expected 1 system (skipping .bak), got %d", len(res.Systems))
	}
	if _, ok := res.Systems["debian12-node"]; !ok {
		t.Fatal("expected debian12-node in Systems")
	}
	foundMissingErr := false
	for _, e := range res.Errors {
		if filepath.Base(filepath.Dir(e.Path)) == "bad-svc" {
			foundMissingErr = true
		}
	}
	if !foundMissingErr {
		t.Fatalf("expected missing system cross-reference error for bad-svc, got errors: %+v", res.Errors)
	}
}

func TestWatcherSystemsWhitelistAndRootfsSkip(t *testing.T) {
	baseDir := t.TempDir()

	if !shouldWatchDir(baseDir, filepath.Join(baseDir, "systems")) {
		t.Fatal("systems/ container dir must be watched")
	}
	if !shouldWatchDir(baseDir, filepath.Join(baseDir, "systems", "debian12-node")) {
		t.Fatal("systems/<name>/ must be watched for system.yaml changes")
	}
	if !shouldSkipDir(baseDir, filepath.Join(baseDir, "systems", "debian12-node", "rootfs")) {
		t.Fatal("systems/<name>/rootfs must be skipped")
	}
	if shouldWatchDir(baseDir, filepath.Join(baseDir, "systems", "debian12-node", "rootfs")) {
		t.Fatal("systems/<name>/rootfs must not be watched")
	}
	if !shouldSkipDir(baseDir, filepath.Join(baseDir, "systems", "debian12-node", "rootfs", "usr", "lib")) {
		t.Fatal("nested rootfs subdirectories must be skipped")
	}
}

func TestClassifySystemAndServiceIsolationChanges(t *testing.T) {
	tr := true
	fl := false
	oldSys := &config.SystemConfig{Name: "deb", ReadOnly: false, InheritHostNetFiles: &tr, Env: map[string]string{"A": "1"}, Mounts: []string{"/a:/b:ro"}}
	newSys := &config.SystemConfig{Name: "deb", ReadOnly: true, InheritHostNetFiles: &fl, Env: map[string]string{"A": "2"}, Mounts: []string{"/a:/b:rw"}}

	changes := ClassifyChange("/etc/supd/systems/deb/system.yaml", oldSys, newSys)
	if len(changes) != 1 || changes[0].Category != CategoryNeedRestart || len(changes[0].Fields) != 4 {
		t.Fatalf("unexpected system.yaml classification: %+v", changes)
	}

	oldSvc := &config.ServiceConfig{Name: "app", Command: config.CommandArgs{"a"}, System: "deb", Mounts: []string{"./c:/etc/c"}}
	newSvc := &config.ServiceConfig{Name: "app", Command: config.CommandArgs{"a"}, System: "deb2", Mounts: []string{"./c:/etc/c:ro"}}
	svcChanges := ClassifyChange("/etc/supd/services/app/service.yaml", oldSvc, newSvc)
	if len(svcChanges) != 1 || svcChanges[0].Category != CategoryNeedRestart {
		t.Fatalf("unexpected service isolation classification: %+v", svcChanges)
	}
}

func TestDiscoverSystems_RejectsBrokenAndForbiddenRootFSSymlink_H0601(t *testing.T) {
	baseDir := t.TempDir()

	// 1. 断链 rootfs 软链：应先报软链解析失败（而非含糊的 missing rootfs directory）
	brokenDir := filepath.Join(baseDir, "systems", "broken-sys")
	if err := os.MkdirAll(brokenDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brokenDir, "system.yaml"), []byte("name: broken-sys\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/nonexistent-supd-h0601-target", filepath.Join(brokenDir, "rootfs")); err != nil {
		t.Fatal(err)
	}

	// 2. 指向 /etc 的叶软链：应拦截并报 forbidden
	etcDir := filepath.Join(baseDir, "systems", "etc-sys")
	if err := os.MkdirAll(etcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(etcDir, "system.yaml"), []byte("name: etc-sys\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(etcDir, "rootfs")); err != nil {
		t.Fatal(err)
	}

	// 3. 普通缺失 rootfs：仍应保持 "missing rootfs directory"
	missingDir := filepath.Join(baseDir, "systems", "missing-sys")
	if err := os.MkdirAll(missingDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(missingDir, "system.yaml"), []byte("name: missing-sys\n"), 0644); err != nil {
		t.Fatal(err)
	}

	res := NewDiscovery(baseDir, "").Scan()

	brokenSE := res.Systems["broken-sys"]
	if brokenSE == nil || brokenSE.ParseError == "" || brokenSE.ParseError == "missing rootfs directory" {
		t.Fatalf("broken-sys ParseError = %q, want specific invalid/symlink rootfs error", func() string {
			if brokenSE == nil {
				return "<nil>"
			}
			return brokenSE.ParseError
		}())
	}

	etcSE := res.Systems["etc-sys"]
	if etcSE == nil || !strings.Contains(etcSE.ParseError, "forbidden") {
		t.Fatalf("etc-sys ParseError = %q, want forbidden error", func() string {
			if etcSE == nil {
				return "<nil>"
			}
			return etcSE.ParseError
		}())
	}

	missingSE := res.Systems["missing-sys"]
	if missingSE == nil || missingSE.ParseError != "missing rootfs directory" {
		t.Fatalf("missing-sys ParseError = %q, want %q", func() string {
			if missingSE == nil {
				return "<nil>"
			}
			return missingSE.ParseError
		}(), "missing rootfs directory")
	}
}

// TestDiscoverSystems_ExtensionSystemReferences_K0501 验证 K-05-01：
// Discovery.validateSystemReferences 必须同步校验全局扩展与服务级扩展对虚拟系统的引用，
// 仅追加 DiscoveryError 而不清空 ext.Meta 或误写 ParseError。
func TestDiscoverSystems_ExtensionSystemReferences_K0501(t *testing.T) {
	baseDir := t.TempDir()

	// 有效虚拟系统 deb
	goodSysDir := filepath.Join(baseDir, "systems", "deb")
	if err := os.MkdirAll(filepath.Join(goodSysDir, "rootfs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goodSysDir, "system.yaml"), []byte("name: deb\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 损坏虚拟系统 bad-sys（缺少 rootfs）
	badSysDir := filepath.Join(baseDir, "systems", "bad-sys")
	if err := os.MkdirAll(badSysDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badSysDir, "system.yaml"), []byte("name: bad-sys\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 3 个全局扩展：g-ok（有效引用）、g-missing（不存在引用）、g-broken（损坏系统引用）
	writeGlobalExt := func(name, sys string) string {
		dir := filepath.Join(baseDir, "extensions", name)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "meta.yaml")
		content := "name: " + name + "\nversion: 1.0.0\nentry: run.sh\nsystem: " + sys + "\n"
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	gOkPath := writeGlobalExt("g-ok", "deb")
	gMissingPath := writeGlobalExt("g-missing", "missing-sys")
	gBrokenPath := writeGlobalExt("g-broken", "bad-sys")

	// 服务 app 及服务级扩展 s-missing（inherit_service_env: false + 显式引用 missing-sys）
	svcDir := filepath.Join(baseDir, "services", "app")
	sExtDir := filepath.Join(svcDir, "extensions", "s-missing")
	if err := os.MkdirAll(sExtDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte("name: app\nversion: 1.0.0\ncommand: [\"/bin/true\"]\n"), 0644); err != nil {
		t.Fatal(err)
	}
	sMissingPath := filepath.Join(sExtDir, "meta.yaml")
	if err := os.WriteFile(sMissingPath, []byte("name: s-missing\nversion: 1.0.0\nentry: run.sh\ninherit_service_env: false\nsystem: missing-sys\n"), 0644); err != nil {
		t.Fatal(err)
	}

	res := NewDiscovery(baseDir, "").Scan()

	findErr := func(path string) (string, bool) {
		for _, e := range res.Errors {
			if e.Path == path {
				return e.Message, true
			}
		}
		return "", false
	}

	if msg, found := findErr(gOkPath); found {
		t.Fatalf("g-ok referencing valid system must not error, got: %s", msg)
	}
	if msg, found := findErr(gMissingPath); !found || !strings.Contains(msg, "not found") {
		t.Fatalf("expected not found DiscoveryError for g-missing, found=%v msg=%q (all=%+v)", found, msg, res.Errors)
	}
	if msg, found := findErr(gBrokenPath); !found || !strings.Contains(msg, "is invalid") {
		t.Fatalf("expected is invalid DiscoveryError for g-broken, found=%v msg=%q (all=%+v)", found, msg, res.Errors)
	}
	if msg, found := findErr(sMissingPath); !found || !strings.Contains(msg, "not found") {
		t.Fatalf("expected not found DiscoveryError for service ext s-missing, found=%v msg=%q (all=%+v)", found, msg, res.Errors)
	}

	// 副作用反证：不得清空任何扩展的 Meta 或填充 ParseError
	for _, ext := range []*ExtensionEntry{
		res.GlobalExts["g-ok"],
		res.GlobalExts["g-missing"],
		res.GlobalExts["g-broken"],
		res.Services["app"].Extensions["s-missing"],
	} {
		if ext == nil || ext.Meta == nil || ext.ParseError != "" {
			t.Fatalf("validateSystemReferences must not clear Meta or set ParseError, got %+v", ext)
		}
	}
}
