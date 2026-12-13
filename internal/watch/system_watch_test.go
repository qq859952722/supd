package watch

import (
	"os"
	"path/filepath"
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
