package api

import (
	stderrors "errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/errors"
)

// R4-7 回归：isManagedYAMLFile 必须覆盖扩展 env.yaml、自定义 extension_dirs 与
// services/<svc>/extensions 的 mutationMoveDst（三处旧绕过）。
func TestIsManagedYAMLFile_ExtensionEnvYamlIsManaged(t *testing.T) {
	baseDir := t.TempDir()
	cfg := &config.Config{}
	config.SetDefaults(cfg)
	srv := NewServer(cfg)
	pv := NewPathValidator(baseDir)
	fp := &OsFileProvider{BaseDir: baseDir, PathValidator: pv}
	srv.SetProviders(nil, nil, nil, nil, nil, nil, nil, nil, fp, nil, nil, nil, nil, nil, pv)

	cases := []struct {
		path string
		want bool
	}{
		// 全局扩展 env.yaml（R3 重写时只匹配 meta.yaml/meta.yml，漏掉 env.yaml）
		{filepath.Join(baseDir, "extensions", "ext-1", "env.yaml"), true},
		{filepath.Join(baseDir, "extensions", "ext-1", "meta.yaml"), true},
		{filepath.Join(baseDir, "extensions", "ext-1", "meta.yml"), true},
		// 服务级扩展 env.yaml
		{filepath.Join(baseDir, "services", "svc-a", "extensions", "ext-2", "env.yaml"), true},
		{filepath.Join(baseDir, "services", "svc-a", "extensions", "ext-2", "meta.yaml"), true},
		// 服务/系统受管配置（既有行为不回归）
		{filepath.Join(baseDir, "services", "svc-a", "service.yaml"), true},
		{filepath.Join(baseDir, "services", "svc-a", "env.yaml"), true},
		{filepath.Join(baseDir, "systems", "sys-a", "system.yaml"), true},
		// 非受管文件不得误判
		{filepath.Join(baseDir, "extensions", "ext-1", "run.sh"), false},
		{filepath.Join(baseDir, "services", "svc-a", "config.yaml"), false},
		{filepath.Join(baseDir, "notes.txt"), false},
	}
	for _, c := range cases {
		if got := srv.isManagedYAMLFile(c.path); got != c.want {
			t.Errorf("isManagedYAMLFile(%q) = %v, want %v", c.path, got, c.want)
		}
	}
}

// R4-7 回归：自定义 extension_dirs 下的扩展 env.yaml / meta.yaml 必须视为受管配置。
func TestIsManagedYAMLFile_CustomExtensionDirs(t *testing.T) {
	baseDir := t.TempDir()
	customDir := filepath.Join(baseDir, "my-exts")
	if err := os.MkdirAll(filepath.Join(customDir, "ext-9"), 0755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.ExtensionDirs = []string{"my-exts/"}
	srv := NewServer(cfg)
	pv := NewPathValidator(baseDir)
	fp := &OsFileProvider{BaseDir: baseDir, PathValidator: pv}
	srv.SetProviders(nil, nil, nil, nil, nil, nil, nil, nil, fp, nil, nil, nil, nil, nil, pv)

	for _, name := range []string{"meta.yaml", "meta.yml", "env.yaml"} {
		p := filepath.Join(customDir, "ext-9", name)
		if !srv.isManagedYAMLFile(p) {
			t.Errorf("custom extension_dirs file %q must be treated as managed YAML", p)
		}
	}
	// my-exts/other 本身即扩展目录（extension_dirs 的下一层），其 meta.yaml 属受管配置。
	// 真正不受管的是更深的嵌套（扩展目录内部子目录下的同名文件），以及 extension_dirs 根之外的路径。
	if !srv.isManagedYAMLFile(filepath.Join(baseDir, "my-exts", "other", "meta.yaml")) {
		t.Error("meta.yaml directly under an extension dir should be managed")
	}
	if srv.isManagedYAMLFile(filepath.Join(baseDir, "my-exts", "other", "sub", "meta.yaml")) {
		t.Error("meta.yaml nested deeper inside an extension dir should not be managed")
	}
	if srv.isManagedYAMLFile(filepath.Join(baseDir, "elsewhere", "ext-9", "meta.yaml")) {
		t.Error("meta.yaml outside configured extension_dirs should not be managed")
	}
}

// R4-7 回归：向 services/<svc>/extensions 整目录 move 目标必须被拦截（旧实现只拦 delete/move-src）。
func TestFileGate_MoveIntoServiceExtensionsDirIsDenied(t *testing.T) {
	baseDir := t.TempDir()
	dst := filepath.Join(baseDir, "services", "svc-a", "extensions")
	if err := os.MkdirAll(dst, 0755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"
	srv := NewServer(cfg)
	pv := NewPathValidator(baseDir)
	srv.pathValidator = pv

	_, _, err := srv.authorizeFileMutationWithErrs(mutationMoveDst, dst, nil, false)
	if err == nil {
		t.Fatal("expected move-into services/<svc>/extensions to be denied")
	}
	var svcErr *errors.ServiceError
	stderrors.As(err, &svcErr)
	if svcErr == nil || svcErr.Code != errors.ErrFileAccessDenied {
		t.Fatalf("expected ErrFileAccessDenied, got %v", err)
	}
}

type stubRunningExtProvider struct {
	ExtensionProvider
	running map[string]bool
}

func (s *stubRunningExtProvider) IsExtensionRunning(name, service string) bool {
	return service == "" && s.running[name]
}

// R5-2 回归：自定义 extension_dirs 必须与默认 extensions/ 享有完全对等的门禁保护
// （拦截运行中扩展的删除/移出，拦截向扩展根或扩展目录的 moveDst/moveSrc）。
func TestFileGate_CustomExtensionDirsSymmetricProtection(t *testing.T) {
	baseDir := t.TempDir()
	customDir := filepath.Join(baseDir, "my-exts")
	extDir := filepath.Join(customDir, "running-ext")
	if err := os.MkdirAll(extDir, 0755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.ExtensionDirs = []string{"my-exts/"}
	srv := NewServer(cfg)
	pv := NewPathValidator(baseDir)
	srv.pathValidator = pv
	srv.extProvider = &stubRunningExtProvider{running: map[string]bool{"running-ext": true}}

	// 1. 禁止整目录移入自定义扩展根目录或其直接子扩展目录
	for _, dst := range []string{customDir, extDir, filepath.Join(customDir, "evil-ext")} {
		_, _, err := srv.authorizeFileMutationWithErrs(mutationMoveDst, dst, nil, false)
		var svcErr *errors.ServiceError
		if !stderrors.As(err, &svcErr) || svcErr.Code != errors.ErrFileAccessDenied {
			t.Fatalf("moveDst(%q): expected ErrFileAccessDenied, got %v", dst, err)
		}
	}

	// 2. 禁止移出自定义扩展根目录下的扩展目录
	_, _, err := srv.authorizeFileMutationWithErrs(mutationMoveSrc, extDir, nil, false)
	var svcErr *errors.ServiceError
	if !stderrors.As(err, &svcErr) || svcErr.Code != errors.ErrFileAccessDenied {
		t.Fatalf("moveSrc(%q): expected ErrFileAccessDenied, got %v", extDir, err)
	}

	// 3. 运行中的自定义扩展目录及其 meta.yaml/meta.yml 禁止删除/移出
	for _, target := range []string{extDir, filepath.Join(extDir, "meta.yaml"), filepath.Join(extDir, "meta.yml")} {
		_, _, derr := srv.authorizeFileMutationWithErrs(mutationDelete, target, nil, false)
		var runningErr *errors.ServiceError
		if !stderrors.As(derr, &runningErr) || runningErr.Code != errors.ErrServiceRunning {
			t.Fatalf("delete(%q): expected ErrServiceRunning, got %v", target, derr)
		}
	}

	// 4. 自定义扩展根目录本身禁止删除/移出
	for _, kind := range []fileMutationKind{mutationDelete, mutationMoveSrc, mutationMoveDst} {
		_, _, err := srv.authorizeFileMutationWithErrs(kind, customDir, nil, false)
		var rootErr *errors.ServiceError
		if !stderrors.As(err, &rootErr) || rootErr.Code != errors.ErrFileAccessDenied {
			t.Fatalf("kind=%d on customDir: expected ErrFileAccessDenied, got %v", kind, err)
		}
	}
}

// R5-R2 回归：软链自定义 extension_dirs、嵌套祖先目录、最长前缀（extensions/sub）与 services/ 下自定义扩展目录均不得绕过门禁。
func TestFileGate_ExtensionDirsSymlinkAncestorAndLongestPrefix(t *testing.T) {
	baseDir := t.TempDir()
	realExts := filepath.Join(baseDir, "assets", "real-exts")
	linkExts := filepath.Join(baseDir, "assets", "ext-link")
	nestedExts := filepath.Join(baseDir, "assets", "a", "b", "exts")
	subExts := filepath.Join(baseDir, "extensions", "sub")
	svcSharedExts := filepath.Join(baseDir, "services", "shared-exts")
	for _, d := range []string{
		filepath.Join(realExts, "ext-s"),
		filepath.Join(nestedExts, "ext-n"),
		filepath.Join(subExts, "ext-sub"),
		filepath.Join(svcSharedExts, "ext-svc"),
	} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(realExts, linkExts); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.ExtensionDirs = []string{
		"assets/ext-link",
		"assets/a/b/exts",
		"extensions/sub",
		"services/shared-exts",
	}
	srv := NewServer(cfg)
	pv := NewPathValidator(baseDir)
	srv.pathValidator = pv
	srv.extProvider = &stubRunningExtProvider{running: map[string]bool{
		"ext-s":   true,
		"ext-sub": true,
		"ext-svc": true,
	}}

	// 1. 软链归一化后真实路径（assets/real-exts/ext-s/meta.yaml）必须命中受管 YAML 且拦运行中删除
	realMeta := filepath.Join(realExts, "ext-s", "meta.yaml")
	if !srv.isManagedYAMLFile(realMeta) {
		t.Fatalf("symlink-resolved custom extension meta.yaml %q must be managed", realMeta)
	}
	if _, _, err := srv.authorizeFileMutationWithErrs(mutationDelete, realMeta, nil, false); err == nil {
		t.Fatalf("deleting running symlink-resolved extension meta.yaml must be denied")
	}

	// 2. 嵌套扩展根目录的严格祖先（assets/a, assets/a/b）禁止删/移/覆盖
	for _, anc := range []string{filepath.Join(baseDir, "assets", "a"), filepath.Join(baseDir, "assets", "a", "b")} {
		for _, kind := range []fileMutationKind{mutationDelete, mutationMoveSrc, mutationMoveDst} {
			_, _, err := srv.authorizeFileMutationWithErrs(kind, anc, nil, false)
			var svcErr *errors.ServiceError
			if !stderrors.As(err, &svcErr) || svcErr.Code != errors.ErrFileAccessDenied {
				t.Fatalf("ancestor %q kind=%d: expected ErrFileAccessDenied, got %v", anc, kind, err)
			}
		}
	}

	// 3. 最长前缀匹配：extensions/sub/ext-sub/meta.yaml 不被 extensions/ 遮蔽
	subMeta := filepath.Join(subExts, "ext-sub", "meta.yaml")
	if !srv.isManagedYAMLFile(subMeta) {
		t.Fatalf("nested extensions/sub meta.yaml %q must be managed (longest-prefix)", subMeta)
	}
	if _, _, err := srv.authorizeFileMutationWithErrs(mutationDelete, subMeta, nil, false); err == nil {
		t.Fatalf("deleting running extensions/sub/ext-sub/meta.yaml must be denied")
	}

	// 4. services/shared-exts 不被 switch parts[0] == "services" 遮蔽
	svcExtMeta := filepath.Join(svcSharedExts, "ext-svc", "meta.yaml")
	if !srv.isManagedYAMLFile(svcExtMeta) {
		t.Fatalf("services/shared-exts meta.yaml must be managed")
	}
	if _, _, err := srv.authorizeFileMutationWithErrs(mutationDelete, svcExtMeta, nil, false); err == nil {
		t.Fatalf("deleting running services/shared-exts/ext-svc/meta.yaml must be denied")
	}
}
