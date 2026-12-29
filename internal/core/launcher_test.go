package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/supdorg/supd/internal/config"
	supderr "github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/watch"
)

func TestBuildServiceIsolationSpec_MissingAndInvalidSystem(t *testing.T) {
	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "svc1")
	_ = os.MkdirAll(svcDir, 0755)
	entry := &watch.ServiceEntry{
		Name:       "svc1",
		ConfigPath: filepath.Join(svcDir, "service.yaml"),
		Config: &config.ServiceConfig{
			Name:    "svc1",
			Command: config.CommandArgs{"/bin/true"},
			System:  "nonexistent",
		},
	}

	if _, _, err := BuildServiceIsolationSpec(ServiceLaunchOptions{
		BaseDir:      baseDir,
		ServiceEntry: entry,
	}); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("expected missing system error, got %v", err)
	}

	// 无效 system（含 ParseError）
	if _, _, err := BuildServiceIsolationSpec(ServiceLaunchOptions{
		BaseDir:      baseDir,
		ServiceEntry: entry,
		Systems: map[string]*watch.SystemEntry{
			"nonexistent": {Name: "nonexistent", ParseError: "broken yaml"},
		},
	}); err == nil || !strings.Contains(err.Error(), "broken yaml") {
		t.Fatalf("expected invalid system error, got %v", err)
	}
}

func TestBuildServiceIsolationSpec_VirtualSystemAutoOptAndRelativeRwMkdir(t *testing.T) {
	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "myapp")
	_ = os.MkdirAll(svcDir, 0755)

	rootfsDir := filepath.Join(baseDir, "systems", "deb12", "rootfs")
	_ = os.MkdirAll(rootfsDir, 0755)

	entry := &watch.ServiceEntry{
		Name:       "myapp",
		ConfigPath: filepath.Join(svcDir, "service.yaml"),
		Config: &config.ServiceConfig{
			Name:    "myapp",
			Command: config.CommandArgs{"/bin/echo", "ok"},
			System:  "deb12",
			Mounts:  []string{"./data:/var/lib/myapp:rw"},
		},
	}
	sysEntry := &watch.SystemEntry{
		Name:       "deb12",
		RootFSPath: rootfsDir,
		Config: &config.SystemConfig{
			Name: "deb12",
			Env:  map[string]string{"SYS_ENV": "yes"},
		},
	}

	spec, env, err := BuildServiceIsolationSpec(ServiceLaunchOptions{
		BaseDir:      baseDir,
		ServiceEntry: entry,
		Systems:      map[string]*watch.SystemEntry{"deb12": sysEntry},
	})
	if err != nil {
		t.Fatalf("BuildServiceIsolationSpec failed: %v", err)
	}
	if spec.RootFS != rootfsDir {
		t.Fatalf("RootFS = %q, want %q", spec.RootFS, rootfsDir)
	}
	if spec.Workdir != "/opt/myapp" {
		t.Fatalf("Workdir = %q, want /opt/myapp", spec.Workdir)
	}
	// 确认相对 rw 源目录 ./data 已自动创建
	if fi, err := os.Stat(filepath.Join(svcDir, "data")); err != nil || !fi.IsDir() {
		t.Fatalf("expected relative rw mount source dir auto-created, got err=%v", err)
	}
	// 确认包含自动挂载 /opt/myapp 与业务挂载 /var/lib/myapp
	hasOpt, hasData := false, false
	for _, m := range spec.Mounts {
		if m.Target == "/opt/myapp" && m.Source == svcDir {
			hasOpt = true
		}
		if m.Target == "/var/lib/myapp" && !m.ReadOnly {
			hasData = true
		}
	}
	if !hasOpt || !hasData {
		t.Fatalf("expected both /opt/myapp and /var/lib/myapp mounts, got %+v", spec.Mounts)
	}
	// 确认虚拟系统环境变量 SYS_ENV 已注入
	hasSysEnv := false
	for _, kv := range env {
		if kv == "SYS_ENV=yes" {
			hasSysEnv = true
			break
		}
	}
	if !hasSysEnv {
		t.Fatalf("expected SYS_ENV=yes in env")
	}
}

func TestBuildServiceIsolationSpec_HostMountsOnly(t *testing.T) {
	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "hostsvc")
	cfgDir := filepath.Join(svcDir, "cfg")
	_ = os.MkdirAll(cfgDir, 0755)

	entry := &watch.ServiceEntry{
		Name:       "hostsvc",
		ConfigPath: filepath.Join(svcDir, "service.yaml"),
		Config: &config.ServiceConfig{
			Name:               "hostsvc",
			Command:            config.CommandArgs{"/bin/true"},
			ReadOnlyHostSystem: true,
			Mounts:             []string{"./cfg:/etc/hostsvc:ro"},
		},
	}

	spec, _, err := BuildServiceIsolationSpec(ServiceLaunchOptions{
		BaseDir:      baseDir,
		ServiceEntry: entry,
	})
	if err != nil {
		t.Fatalf("BuildServiceIsolationSpec host-only failed: %v", err)
	}
	if spec.RootFS != "" || !spec.ReadOnlyHostSystem {
		t.Fatalf("expected host-only readonly_host_system spec, got %+v", spec)
	}
	if len(spec.Mounts) != 1 || spec.Mounts[0].Target != "/etc/hostsvc" || !spec.Mounts[0].ReadOnly {
		t.Fatalf("unexpected mounts: %+v", spec.Mounts)
	}
}

func TestBuildServiceIsolationSpec_RelativeRwMountWithDotAndExt_A11_01(t *testing.T) {
	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "dotsvc")
	rootfsDir := filepath.Join(baseDir, "systems", "deb12", "rootfs")
	_ = os.MkdirAll(svcDir, 0755)
	_ = os.MkdirAll(rootfsDir, 0755)
	// rootfs 内存在常规文件，应跳过 MkdirAll
	_ = os.MkdirAll(filepath.Join(rootfsDir, "etc"), 0755)
	_ = os.WriteFile(filepath.Join(rootfsDir, "etc", "app.conf"), []byte("x"), 0644)

	entry := &watch.ServiceEntry{
		Name:       "dotsvc",
		ConfigPath: filepath.Join(svcDir, "service.yaml"),
		Config: &config.ServiceConfig{
			Name:    "dotsvc",
			Command: config.CommandArgs{"/bin/true"},
			System:  "deb12",
			Mounts: []string{
				"./data.v2:/var/lib/data.v2:rw",
				"./.config:/var/lib/dotcfg:rw",
				"./app.conf:/etc/app.conf:rw",
			},
		},
	}
	sysEntry := &watch.SystemEntry{Name: "deb12", RootFSPath: rootfsDir, Config: &config.SystemConfig{Name: "deb12"}}
	if _, _, err := BuildServiceIsolationSpec(ServiceLaunchOptions{
		BaseDir:      baseDir,
		ServiceEntry: entry,
		Systems:      map[string]*watch.SystemEntry{"deb12": sysEntry},
	}); err != nil {
		t.Fatalf("BuildServiceIsolationSpec failed: %v", err)
	}
	for _, rel := range []string{"data.v2", ".config"} {
		if fi, err := os.Stat(filepath.Join(svcDir, rel)); err != nil || !fi.IsDir() {
			t.Fatalf("expected %q auto-created as dir, got err=%v", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(svcDir, "app.conf")); !os.IsNotExist(err) {
		t.Fatalf("expected app.conf skipped when target is regular file, got err=%v", err)
	}
}

// TestBuildServiceIsolationSpec_RejectsForbiddenRootFSOnCachedSystem_H0601 验证缓存快照路径 TOCTOU 复验：
// 即使 opts.Systems 已缓存合法元数据，磁盘 rootfs 被篡改为指向 /etc 或断链软链时也必须拦截返回 ErrServiceConfigInvalid。
func TestBuildServiceIsolationSpec_RejectsForbiddenRootFSOnCachedSystem_H0601(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target string
	}{
		{"symlink_etc", "/etc"},
		{"broken_symlink", "/nonexistent-supd-h0601-target"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseDir := t.TempDir()
			svcDir := filepath.Join(baseDir, "services", "svc1")
			sysDir := filepath.Join(baseDir, "systems", "deb12")
			if err := os.MkdirAll(svcDir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(sysDir, 0755); err != nil {
				t.Fatal(err)
			}
			rootfsPath := filepath.Join(sysDir, "rootfs")
			if err := os.Symlink(tc.target, rootfsPath); err != nil {
				t.Fatal(err)
			}

			entry := &watch.ServiceEntry{
				Name:       "svc1",
				ConfigPath: filepath.Join(svcDir, "service.yaml"),
				Config: &config.ServiceConfig{
					Name:    "svc1",
					Command: config.CommandArgs{"/bin/true"},
					System:  "deb12",
				},
			}
			sysEntry := &watch.SystemEntry{
				Name:       "deb12",
				ConfigPath: filepath.Join(sysDir, "system.yaml"),
				RootFSPath: rootfsPath,
				Config:     &config.SystemConfig{Name: "deb12"},
			}

			_, _, err := BuildServiceIsolationSpec(ServiceLaunchOptions{
				BaseDir:      baseDir,
				ServiceEntry: entry,
				Systems:      map[string]*watch.SystemEntry{"deb12": sysEntry},
			})
			if err == nil {
				t.Fatalf("expected ErrServiceConfigInvalid for cached system with %s, got nil", tc.name)
			}
			var svcErr *supderr.ServiceError
			if !errors.As(err, &svcErr) || svcErr.Code != supderr.ErrServiceConfigInvalid {
				t.Fatalf("err = %v, want ServiceError with code %s", err, supderr.ErrServiceConfigInvalid)
			}
			if strings.Contains(err.Error(), baseDir) {
				t.Fatalf("BuildServiceIsolationSpec error leaks host BaseDir %q: %v", baseDir, err)
			}
		})
	}
}
