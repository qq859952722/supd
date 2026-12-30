package config

import (
	"encoding/json"
	"errors"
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

func TestValidateRootFSSymlink_H0601(t *testing.T) {
	tmp := t.TempDir()

	// 1. 合法实体目录、合法外部目录软链、普通尚未创建的目录
	realRootFS := filepath.Join(tmp, "systems", "deb", "rootfs")
	if err := os.MkdirAll(realRootFS, 0755); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRootFSSymlink(realRootFS); err != nil {
		t.Fatalf("valid real rootfs rejected: %v", err)
	}

	sharedTarget := filepath.Join(tmp, "volume1", "shared-rootfs")
	if err := os.MkdirAll(sharedTarget, 0755); err != nil {
		t.Fatal(err)
	}
	validLink := filepath.Join(tmp, "systems", "linked", "rootfs")
	if err := os.MkdirAll(filepath.Dir(validLink), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sharedTarget, validLink); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRootFSSymlink(validLink); err != nil {
		t.Fatalf("valid external rootfs symlink rejected: %v", err)
	}

	// 普通尚未创建的 rootfs 在配置校验层应放行
	missingOrdinary := filepath.Join(tmp, "systems", "not-created", "rootfs")
	if err := ValidateRootFSSymlink(missingOrdinary); err != nil {
		t.Fatalf("ordinary missing rootfs should be allowed by ValidateRootFSSymlink, got: %v", err)
	}

	// /etc/supd/... 同构子路径不应被误杀（仅精确禁止 /etc，禁止 /etc/* 子树会误杀默认工作目录 /etc/supd）
	if err := ValidateRootFSSymlink("/etc/supd/systems/nonexistent-h0601-test/rootfs"); err != nil {
		t.Fatalf("/etc/supd subtree must not be forbidden, got: %v", err)
	}

	// 2. 直接传入核心系统目录（非软链）必须拒绝
	for _, forbidden := range []string{"/", "/etc", "/proc", "/proc/self", "/sys", "/dev"} {
		if err := ValidateRootFSSymlink(forbidden); err == nil {
			t.Errorf("ValidateRootFSSymlink(%q) = nil, want error", forbidden)
		}
	}

	// 3. 叶软链指向核心目录（含相对路径软链）必须拒绝
	for i, target := range []string{"/", "/etc", "/proc", "/sys", "/dev"} {
		linkDir := filepath.Join(tmp, "leaf-forbidden", string(rune('a'+i)))
		if err := os.MkdirAll(linkDir, 0755); err != nil {
			t.Fatal(err)
		}
		linkPath := filepath.Join(linkDir, "rootfs")
		if err := os.Symlink(target, linkPath); err != nil {
			t.Fatal(err)
		}
		if err := ValidateRootFSSymlink(linkPath); err == nil {
			t.Errorf("leaf symlink -> %q returned nil, want error", target)
		}
	}
	relDir := filepath.Join(tmp, "leaf-rel")
	if err := os.MkdirAll(relDir, 0755); err != nil {
		t.Fatal(err)
	}
	relToRoot, err := filepath.Rel(relDir, "/")
	if err != nil {
		t.Fatal(err)
	}
	relLink := filepath.Join(relDir, "rootfs")
	if err := os.Symlink(relToRoot, relLink); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRootFSSymlink(relLink); err == nil {
		t.Errorf("relative leaf symlink -> / returned nil, want error")
	}

	// 4. 父目录软链指向核心目录（无论子路径 rootfs 是否存在）必须拒绝
	for i, target := range []string{"/", "/etc", "/proc"} {
		parentLink := filepath.Join(tmp, "parent-evil-"+string(rune('a'+i)))
		if err := os.Symlink(target, parentLink); err != nil {
			t.Fatal(err)
		}
		if err := ValidateRootFSSymlink(filepath.Join(parentLink, "rootfs")); err == nil {
			t.Errorf("parent symlink -> %q with child rootfs returned nil, want error", target)
		}
	}

	// 5. 断链软链（叶断链、父断链）与循环软链必须 Fail-Closed 拒绝
	brokenLeaf := filepath.Join(tmp, "broken-leaf-rootfs")
	if err := os.Symlink(filepath.Join(tmp, "no-such-target"), brokenLeaf); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRootFSSymlink(brokenLeaf); err == nil {
		t.Errorf("broken leaf symlink returned nil, want error")
	}

	brokenParent := filepath.Join(tmp, "broken-parent")
	if err := os.Symlink(filepath.Join(tmp, "no-such-parent"), brokenParent); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRootFSSymlink(filepath.Join(brokenParent, "rootfs")); err == nil {
		t.Errorf("broken parent symlink returned nil, want error")
	}

	loopA := filepath.Join(tmp, "loop-a")
	loopB := filepath.Join(tmp, "loop-b")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRootFSSymlink(loopA); err == nil {
		t.Errorf("cyclic symlink returned nil, want error")
	}

	// 6. 非目录普通文件 rootfs 必须拒绝
	regFile := filepath.Join(tmp, "file-rootfs")
	if err := os.WriteFile(regFile, []byte("not a dir"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRootFSSymlink(regFile); err == nil {
		t.Errorf("regular file rootfs returned nil, want error")
	}
}

func TestValidateRootFSPath_H0601(t *testing.T) {
	tmp := t.TempDir()
	realTmp, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatal(err)
	}

	// 合法实体目录返回规范绝对路径
	realRootFS := filepath.Join(tmp, "systems", "deb", "rootfs")
	if err := os.MkdirAll(realRootFS, 0755); err != nil {
		t.Fatal(err)
	}
	got, err := ValidateRootFSPath(realRootFS)
	if err != nil {
		t.Fatalf("ValidateRootFSPath(realRootFS) failed: %v", err)
	}
	wantReal := filepath.Join(realTmp, "systems", "deb", "rootfs")
	if got != wantReal {
		t.Fatalf("ValidateRootFSPath(realRootFS) = %q, want %q", got, wantReal)
	}

	// 合法外部目录软链返回解析后的真实目录
	sharedTarget := filepath.Join(tmp, "volume1", "shared-rootfs")
	if err := os.MkdirAll(sharedTarget, 0755); err != nil {
		t.Fatal(err)
	}
	validLink := filepath.Join(tmp, "systems", "linked", "rootfs")
	if err := os.MkdirAll(filepath.Dir(validLink), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sharedTarget, validLink); err != nil {
		t.Fatal(err)
	}
	gotLink, err := ValidateRootFSPath(validLink)
	if err != nil {
		t.Fatalf("ValidateRootFSPath(validLink) failed: %v", err)
	}
	wantShared := filepath.Join(realTmp, "volume1", "shared-rootfs")
	if gotLink != wantShared {
		t.Fatalf("ValidateRootFSPath(validLink) = %q, want %q", gotLink, wantShared)
	}

	// 普通不存在路径：返回 os.ErrNotExist 且不包含 ErrInvalidRootFS
	missing := filepath.Join(tmp, "systems", "not-exist", "rootfs")
	if _, err := ValidateRootFSPath(missing); !errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrInvalidRootFS) {
		t.Fatalf("ValidateRootFSPath(missing) err = %v, want os.ErrNotExist without ErrInvalidRootFS", err)
	}

	// 非法路径一律包装 ErrInvalidRootFS
	brokenLeaf := filepath.Join(tmp, "broken-leaf")
	if err := os.Symlink(filepath.Join(tmp, "nope"), brokenLeaf); err != nil {
		t.Fatal(err)
	}
	parentEtc := filepath.Join(tmp, "parent-etc")
	if err := os.Symlink("/etc", parentEtc); err != nil {
		t.Fatal(err)
	}
	regFile := filepath.Join(tmp, "reg-file")
	if err := os.WriteFile(regFile, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}

	for _, bad := range []string{
		"",
		"   ",
		"/",
		"/etc",
		"/proc",
		"/proc/nonexistent-h0601",
		"/sys",
		"/dev",
		brokenLeaf,
		filepath.Join(parentEtc, "rootfs"),
		filepath.Join(parentEtc, "ssl", "rootfs"),
		regFile,
	} {
		if _, err := ValidateRootFSPath(bad); !errors.Is(err, ErrInvalidRootFS) {
			t.Errorf("ValidateRootFSPath(%q) err = %v, want ErrInvalidRootFS", bad, err)
		}
	}
}

func TestSanitizeBaseDir_RelativeAndSymlink_H0601(t *testing.T) {
	t.Run("relative_baseDir_strips_full_abs_path_first", func(t *testing.T) {
		parent := t.TempDir()
		relName := "test_workdir"
		wd := filepath.Join(parent, relName)
		if err := os.MkdirAll(wd, 0755); err != nil {
			t.Fatal(err)
		}
		oldWD, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Chdir(oldWD) }()
		if err := os.Chdir(parent); err != nil {
			t.Fatal(err)
		}

		msg := `invalid virtual system rootfs: resolve rootfs "` + filepath.Join(wd, "systems", "evil", "rootfs") + `": no such file`
		got := SanitizeBaseDir(relName, msg)
		if strings.Contains(got, parent) {
			t.Fatalf("SanitizeBaseDir(relative) leaked host parent %q: %s", parent, got)
		}
		want := `invalid virtual system rootfs: resolve rootfs "systems/evil/rootfs": no such file`
		if got != want {
			t.Fatalf("SanitizeBaseDir(relative) = %q, want %q", got, want)
		}
	})

	t.Run("symlink_baseDir_strips_physical_target_path", func(t *testing.T) {
		tmp := t.TempDir()
		realBase := filepath.Join(tmp, "vol1", "supd-real")
		if err := os.MkdirAll(realBase, 0755); err != nil {
			t.Fatal(err)
		}
		linkBase := filepath.Join(tmp, "supd-link")
		if err := os.Symlink(realBase, linkBase); err != nil {
			t.Fatal(err)
		}
		realResolved, err := filepath.EvalSymlinks(realBase)
		if err != nil {
			t.Fatal(err)
		}

		msg := `invalid virtual system rootfs: rootfs "` + filepath.Join(realResolved, "systems", "evil", "rootfs") + `" is not a directory`
		got := SanitizeBaseDir(linkBase, msg)
		if strings.Contains(got, tmp) || strings.Contains(got, "supd-real") {
			t.Fatalf("SanitizeBaseDir(symlink) leaked physical path: %s", got)
		}
		want := `invalid virtual system rootfs: rootfs "systems/evil/rootfs" is not a directory`
		if got != want {
			t.Fatalf("SanitizeBaseDir(symlink) = %q, want %q", got, want)
		}
	})
}

// TestValidateSystem_NameLengthAndEnvKeys_K0501 验证 K-05-01：
// 1) ValidateSystem 强限 Name <= 64 字符，并拒绝空白键、含 '=' 或 NUL 的 env 键值；
// 2) ValidateService / ValidateExtension 同步强限 System 引用 <= 64 字符。
func TestValidateSystem_NameLengthAndEnvKeys_K0501(t *testing.T) {
	name64 := "a" + strings.Repeat("b", 63)
	name65 := "a" + strings.Repeat("b", 64)

	if err := ValidateSystem(&SystemConfig{Name: name64}, name64); err != nil {
		t.Fatalf("ValidateSystem(64 chars) unexpected error: %v", err)
	}
	if err := ValidateSystem(&SystemConfig{Name: name65}, name65); err == nil {
		t.Fatal("ValidateSystem(65 chars) expected error, got nil")
	}

	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{"blank_spaces", map[string]string{"   ": "1"}},
		{"contains_equals", map[string]string{"A=B": "1"}},
		{"empty_key", map[string]string{"": "1"}},
		{"nul_in_key", map[string]string{"A\x00B": "1"}},
		{"nul_in_val", map[string]string{"A": "v\x00"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateSystem(&SystemConfig{Name: "deb", Env: tc.env}, "deb"); err == nil {
				t.Fatalf("ValidateSystem with invalid env %s expected error, got nil", tc.name)
			}
		})
	}

	// ValidateService.System 64 字符边界
	svcOK := &ServiceConfig{Name: "app", Version: "1.0.0", Command: CommandArgs{"/bin/true"}, System: name64}
	if err := ValidateService(svcOK); err != nil {
		t.Fatalf("ValidateService(system 64 chars) unexpected error: %v", err)
	}
	svcTooLong := &ServiceConfig{Name: "app", Version: "1.0.0", Command: CommandArgs{"/bin/true"}, System: name65}
	if err := ValidateService(svcTooLong); err == nil {
		t.Fatal("ValidateService(system 65 chars) expected error, got nil")
	}

	// ValidateExtension.System 64 字符边界
	fl := false
	extOK := &ExtensionMeta{Name: "ext", Version: "1.0.0", Entry: "run.sh", System: name64, InheritServiceEnv: &fl}
	SetExtensionDefaults(extOK)
	if err := ValidateExtension(extOK); err != nil {
		t.Fatalf("ValidateExtension(system 64 chars) unexpected error: %v", err)
	}
	extTooLong := &ExtensionMeta{Name: "ext", Version: "1.0.0", Entry: "run.sh", System: name65, InheritServiceEnv: &fl}
	SetExtensionDefaults(extTooLong)
	if err := ValidateExtension(extTooLong); err == nil {
		t.Fatal("ValidateExtension(system 65 chars) expected error, got nil")
	}
}
