package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCommandArgsYAMLAndJSON(t *testing.T) {
	t.Run("yaml string with quotes and escapes", func(t *testing.T) {
		raw := `
name: my-app
version: 1.0.0
command: ./my-binary --port 8080 --title "Hello World" --tag 'a b' --path foo\ bar
readiness:
  type: script
  check: curl -fsS "http://127.0.0.1:8080/health"
`
		var sc ServiceConfig
		if err := SafeUnmarshal([]byte(raw), &sc, DefaultSafeYAMLOptions); err != nil {
			t.Fatalf("SafeUnmarshal failed: %v", err)
		}
		if err := ValidateService(&sc); err != nil {
			t.Fatalf("ValidateService failed: %v", err)
		}
		wantCmd := CommandArgs{"./my-binary", "--port", "8080", "--title", "Hello World", "--tag", "a b", "--path", "foo bar"}
		if !reflect.DeepEqual(sc.Command, wantCmd) {
			t.Fatalf("Command = %#v, want %#v", sc.Command, wantCmd)
		}
		wantCheck := CommandArgs{"curl", "-fsS", "http://127.0.0.1:8080/health"}
		if !reflect.DeepEqual(sc.Readiness.Check, wantCheck) {
			t.Fatalf("Readiness.Check = %#v, want %#v", sc.Readiness.Check, wantCheck)
		}
	})

	t.Run("yaml sequence compatibility", func(t *testing.T) {
		raw := `
name: my-app
version: 1.0.0
command: ["bun", "run", "server.ts"]
`
		var sc ServiceConfig
		if err := SafeUnmarshal([]byte(raw), &sc, DefaultSafeYAMLOptions); err != nil {
			t.Fatalf("SafeUnmarshal failed: %v", err)
		}
		want := CommandArgs{"bun", "run", "server.ts"}
		if !reflect.DeepEqual(sc.Command, want) {
			t.Fatalf("Command = %#v, want %#v", sc.Command, want)
		}
	})

	t.Run("unterminated quotes fail", func(t *testing.T) {
		cases := []string{
			`command: "unterminated`,
			`command: 'unterminated`,
			`command: trailing\`,
		}
		for _, c := range cases {
			var sc ServiceConfig
			if err := SafeUnmarshal([]byte("name: a\nversion: 1.0.0\n"+c+"\n"), &sc, DefaultSafeYAMLOptions); err == nil {
				t.Errorf("expected error for %q, got nil", c)
			}
		}
	})

	t.Run("json string and array roundtrip", func(t *testing.T) {
		var fromStr CommandArgs
		if err := json.Unmarshal([]byte(`"bun run \"my app.ts\""`), &fromStr); err != nil {
			t.Fatalf("UnmarshalJSON string failed: %v", err)
		}
		want := CommandArgs{"bun", "run", "my app.ts"}
		if !reflect.DeepEqual(fromStr, want) {
			t.Fatalf("fromStr = %#v, want %#v", fromStr, want)
		}

		encoded, err := json.Marshal(fromStr)
		if err != nil {
			t.Fatalf("MarshalJSON failed: %v", err)
		}
		if string(encoded) != `["bun","run","my app.ts"]` {
			t.Fatalf("MarshalJSON = %s, want array", encoded)
		}

		var fromArr CommandArgs
		if err := json.Unmarshal(encoded, &fromArr); err != nil {
			t.Fatalf("UnmarshalJSON array failed: %v", err)
		}
		if !reflect.DeepEqual(fromArr, want) {
			t.Fatalf("fromArr = %#v, want %#v", fromArr, want)
		}
	})
}

func TestMountSpecParsingAndMerge(t *testing.T) {
	spec, err := ParseMountSpec("./config:/etc/my-app:ro")
	if err != nil {
		t.Fatalf("ParseMountSpec valid failed: %v", err)
	}
	if spec.Source != "./config" || spec.Target != "/etc/my-app" || !spec.ReadOnly {
		t.Fatalf("unexpected spec: %+v", spec)
	}

	specRW, err := ParseMountSpec("/mnt/media:/media")
	if err != nil {
		t.Fatalf("ParseMountSpec default rw failed: %v", err)
	}
	if specRW.ReadOnly {
		t.Fatalf("expected default rw, got ro")
	}

	badCases := []string{
		"",
		"onlyone",
		"a:b:c:d",
		":/etc/app",
		"./src:",
		"./src:relative/target",
		"./src:/",
		"./src:/proc",
		"./src:/proc/self",
		"./src:/dev",
		"./src:/dev/null",
		"./src:/sys/fs",
		"../escape:/etc/app",
		"./src:/etc/app:invalid",
	}
	for _, raw := range badCases {
		if _, err := ParseMountSpec(raw); err == nil {
			t.Errorf("expected error for mount %q, got nil", raw)
		}
	}

	if _, err := ValidateMountList("mounts", []string{"./a:/etc/app", "./b:/etc/app:ro"}); err == nil {
		t.Fatal("expected duplicate target error")
	}

	tmpDir := t.TempDir()
	resolved, err := ResolveMountSpecs(tmpDir, []string{"./data:/var/lib/app:rw", "/mnt/nas:/media:ro"})
	if err != nil {
		t.Fatalf("ResolveMountSpecs failed: %v", err)
	}
	if resolved[0].Source != filepath.Join(tmpDir, "data") || resolved[1].Source != "/mnt/nas" {
		t.Fatalf("unexpected resolved specs: %+v", resolved)
	}

	merged := MergeMounts(
		[]MountSpec{{Source: "/sys/shared", Target: "/opt/app", ReadOnly: true}, {Source: "/mnt/a", Target: "/media", ReadOnly: true}},
		[]MountSpec{{Source: "/svc/app", Target: "/opt/app", ReadOnly: false}},
		[]MountSpec{{Source: "/svc/override", Target: "/opt/app", ReadOnly: true}},
	)
	if len(merged) != 2 {
		t.Fatalf("expected 2 merged mounts, got %d", len(merged))
	}
	if merged[0].Source != "/svc/override" || !merged[0].ReadOnly {
		t.Fatalf("expected service layer override, got %+v", merged[0])
	}
}

func TestSystemConfigAndServiceExtensionValidation(t *testing.T) {
	dir := t.TempDir()
	sysFile := filepath.Join(dir, "system.yaml")
	content := `
name: debian12-node
description: "Debian 12 + Node"
readonly: true
env:
  LANG: "C.UTF-8"
mounts:
  - "/etc/supd/shared/bun:/opt/bun:ro"
`
	if err := os.WriteFile(sysFile, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	sc, err := LoadSystem(sysFile, "debian12-node")
	if err != nil {
		t.Fatalf("LoadSystem failed: %v", err)
	}
	if !sc.EffectiveInheritHostNetFiles() {
		t.Fatal("expected InheritHostNetFiles default true")
	}
	if _, err := LoadSystem(sysFile, "other-name"); err == nil {
		t.Fatal("expected directory name mismatch error")
	}

	// Service: system and runtime mutually exclusive
	svc := &ServiceConfig{
		Name:    "app",
		Version: "1.0.0",
		Command: CommandArgs{"node", "index.js"},
		System:  "debian12-node",
		Runtime: "tjs",
	}
	if err := ValidateService(svc); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("expected system/runtime mutual exclusion error, got: %v", err)
	}

	// Service: readonly_host_system + system rejected
	svc.Runtime = ""
	svc.ReadOnlyHostSystem = true
	if err := ValidateService(svc); err == nil {
		t.Fatal("expected readonly_host_system + system error")
	}

	// Extension: inherit_service_env default true, global cannot set true, service override requires false
	ext := &ExtensionMeta{
		Name:    "backup",
		Version: "1.0.0",
		Entry:   "backup.sh",
	}
	SetExtensionDefaults(ext)
	if !ext.EffectiveInheritServiceEnv() {
		t.Fatal("expected EffectiveInheritServiceEnv default true")
	}
	tr := true
	ext.InheritServiceEnv = &tr
	if err := ValidateExtensionForScope(ext, false); err == nil {
		t.Fatal("expected error when global extension sets inherit_service_env: true")
	}
	ext.InheritServiceEnv = nil
	ext.System = "debian12-node"
	if err := ValidateExtensionForScope(ext, true); err == nil {
		t.Fatal("expected error when service extension sets system without inherit_service_env: false")
	}
	fl := false
	ext.InheritServiceEnv = &fl
	if err := ValidateExtensionForScope(ext, true); err != nil {
		t.Fatalf("expected valid service extension override, got: %v", err)
	}
}
