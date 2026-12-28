//go:build linux

package core

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/nsenter"
	"github.com/supdorg/supd/internal/watch"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == nsenter.ReexecArg {
		nsenter.Main()
		return
	}
	os.Exit(m.Run())
}

// buildStaticHelper 编译零依赖静态测试辅助程序，用于在最小 rootfs 的 pivot_root 环境中执行验证。
func buildStaticHelper(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := `package main

import (
	"fmt"
	"os"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		os.Exit(2)
	}
	switch os.Args[1] {
	case "inspect":
		cwd, _ := os.Getwd()
		fmt.Printf("PWD=%s\n", cwd)
		fmt.Printf("SYS_VAR=%s\n", os.Getenv("SYS_VAR"))
		if len(os.Args) >= 3 && os.Args[2] != "" {
			if err := os.WriteFile(os.Args[2], []byte("ok-from-ns"), 0644); err != nil {
				fmt.Printf("WRITE_ERR=%v\n", err)
				os.Exit(1)
			}
		}
		if len(os.Args) >= 4 && os.Args[3] != "" {
			err := os.WriteFile(os.Args[3], []byte("should-fail"), 0644)
			fmt.Printf("RO_BLOCKED=%v\n", err != nil)
		}
	case "notify":
		f := os.NewFile(3, "fd-notify")
		if f != nil {
			_, _ = f.WriteString("READY=1\n")
			_ = f.Close()
		}
		time.Sleep(30 * time.Second)
	case "sleep":
		time.Sleep(10 * time.Second)
	case "ok":
		os.Exit(0)
	}
}
`
	srcPath := filepath.Join(dir, "main.go")
	binPath := filepath.Join(dir, "helper")
	if err := os.WriteFile(srcPath, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-o", binPath, srcPath)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile static helper failed: %v\n%s", err, out)
	}
	return binPath
}

func copyBinary(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0755); err != nil {
		t.Fatal(err)
	}
}

func TestIsolationMountsOnly(t *testing.T) {
	if !nsenter.CheckCapSysAdmin() {
		t.Skip("requires CAP_SYS_ADMIN (run inside unshare -rm or privileged container)")
	}
	helperBin := buildStaticHelper(t)

	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "mounts-svc")
	cfgSrc := filepath.Join(svcDir, "config")
	targetDir := filepath.Join(t.TempDir(), "virtual-etc-app")
	if err := os.MkdirAll(cfgSrc, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		t.Fatal(err)
	}

	svcEntry := &watch.ServiceEntry{
		Name:       "mounts-svc",
		ConfigPath: filepath.Join(svcDir, "service.yaml"),
		Config: &config.ServiceConfig{
			Name:    "mounts-svc",
			Version: "1.0.0",
			Command: config.CommandArgs{helperBin, "inspect", filepath.Join(targetDir, "written.txt")},
			Mounts:  []string{"./config:" + targetDir + ":rw"},
		},
	}

	res, err := LaunchServiceProcess(ServiceLaunchOptions{
		BaseDir:      baseDir,
		ServiceEntry: svcEntry,
	})
	if err != nil {
		t.Fatalf("LaunchServiceProcess mounts-only failed: %v", err)
	}
	outBytes, _ := io.ReadAll(res.Process.StdoutPipe())
	errBytes, _ := io.ReadAll(res.Process.StderrPipe())
	exitCode, _, _ := res.Process.Wait()
	if exitCode != 0 {
		t.Fatalf("mounts-only exit=%d stdout=%q stderr=%q", exitCode, outBytes, errBytes)
	}

	// 写入应落盘在 services/mounts-svc/config/written.txt，而非原 targetDir
	data, err := os.ReadFile(filepath.Join(cfgSrc, "written.txt"))
	if err != nil || string(data) != "ok-from-ns" {
		t.Fatalf("expected file persisted in ./config, got data=%q err=%v", data, err)
	}
	if _, err := os.Stat(filepath.Join(targetDir, "written.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected host targetDir untouched, stat err=%v", err)
	}
}

func TestIsolationVirtualSystemOverlayAndReadOnly(t *testing.T) {
	if !nsenter.CheckCapSysAdmin() {
		t.Skip("requires CAP_SYS_ADMIN (run inside unshare -rm or privileged container)")
	}
	helperBin := buildStaticHelper(t)

	baseDir := t.TempDir()
	sysDir := filepath.Join(baseDir, "systems", "mini-linux")
	rootfs := filepath.Join(sysDir, "rootfs")
	if err := os.MkdirAll(filepath.Join(rootfs, "etc"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(rootfs, "var", "lib", "myapp"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(rootfs, "opt", "myapp"), 0755); err != nil {
		t.Fatal(err)
	}

	svcDir := filepath.Join(baseDir, "services", "myapp")
	svcDataDir := filepath.Join(svcDir, "data")
	if err := os.MkdirAll(svcDataDir, 0755); err != nil {
		t.Fatal(err)
	}
	// 把二进制直接放在服务目录中，验证自动 /opt/myapp 挂载与默认 workdir=/opt/myapp
	copyBinary(t, helperBin, filepath.Join(svcDir, "local-helper"))

	sysCfg := &config.SystemConfig{
		Name:     "mini-linux",
		ReadOnly: true,
		Env:      map[string]string{"SYS_VAR": "from-system-yaml"},
	}
	config.SetSystemDefaults(sysCfg)
	// 不继承宿主 net files，避免最小 rootfs 缺少 /etc 占位冲突
	fl := false
	sysCfg.InheritHostNetFiles = &fl

	systems := map[string]*watch.SystemEntry{
		"mini-linux": {
			Name:       "mini-linux",
			ConfigPath: filepath.Join(sysDir, "system.yaml"),
			RootFSPath: rootfs,
			Config:     sysCfg,
		},
	}

	svcEntry := &watch.ServiceEntry{
		Name:       "myapp",
		ConfigPath: filepath.Join(svcDir, "service.yaml"),
		Config: &config.ServiceConfig{
			Name:    "myapp",
			Version: "1.0.0",
			System:  "mini-linux",
			Command: config.CommandArgs{"./local-helper", "inspect", "/var/lib/myapp/state.txt", "/unmapped-ro.txt"},
			Mounts:  []string{"./data:/var/lib/myapp:rw"},
		},
	}

	res, err := LaunchServiceProcess(ServiceLaunchOptions{
		BaseDir:      baseDir,
		ServiceEntry: svcEntry,
		Systems:      systems,
	})
	if err != nil {
		t.Fatalf("LaunchServiceProcess virtual system failed: %v", err)
	}
	outBytes, _ := io.ReadAll(res.Process.StdoutPipe())
	errBytes, _ := io.ReadAll(res.Process.StderrPipe())
	exitCode, _, _ := res.Process.Wait()
	stdout := string(outBytes)
	if exitCode != 0 {
		t.Fatalf("virtual system exit=%d stdout=%q stderr=%q", exitCode, stdout, errBytes)
	}

	if !strings.Contains(stdout, "PWD=/opt/myapp") {
		t.Fatalf("expected default workdir /opt/myapp, got stdout: %q", stdout)
	}
	if !strings.Contains(stdout, "SYS_VAR=from-system-yaml") {
		t.Fatalf("expected system.yaml env SYS_VAR, got stdout: %q", stdout)
	}
	if !strings.Contains(stdout, "RO_BLOCKED=true") {
		t.Fatalf("expected readonly rootfs to block write to /unmapped-ro.txt, got stdout: %q", stdout)
	}

	// 验证叠加挂载写入落盘在 services/myapp/data/state.txt
	data, err := os.ReadFile(filepath.Join(svcDataDir, "state.txt"))
	if err != nil || string(data) != "ok-from-ns" {
		t.Fatalf("expected /var/lib/myapp/state.txt persisted in ./data, got data=%q err=%v", data, err)
	}
}

func TestIsolationFdNotifyPidfileKillAndReadinessScript(t *testing.T) {
	if !nsenter.CheckCapSysAdmin() {
		t.Skip("requires CAP_SYS_ADMIN (run inside unshare -rm or privileged container)")
	}
	helperBin := buildStaticHelper(t)

	baseDir := t.TempDir()
	sysDir := filepath.Join(baseDir, "systems", "mini-sys")
	rootfs := filepath.Join(sysDir, "rootfs")
	if err := os.MkdirAll(filepath.Join(rootfs, "opt", "notify-svc"), 0755); err != nil {
		t.Fatal(err)
	}

	svcDir := filepath.Join(baseDir, "services", "notify-svc")
	copyBinary(t, helperBin, filepath.Join(svcDir, "app"))

	fl := false
	sysCfg := &config.SystemConfig{Name: "mini-sys", InheritHostNetFiles: &fl}
	systems := map[string]*watch.SystemEntry{
		"mini-sys": {
			Name:       "mini-sys",
			ConfigPath: filepath.Join(sysDir, "system.yaml"),
			RootFSPath: rootfs,
			Config:     sysCfg,
		},
	}

	svcEntry := &watch.ServiceEntry{
		Name:       "notify-svc",
		ConfigPath: filepath.Join(svcDir, "service.yaml"),
		Config: &config.ServiceConfig{
			Name:    "notify-svc",
			Version: "1.0.0",
			System:  "mini-sys",
			Command: config.CommandArgs{"./app", "notify"},
			Readiness: &config.ReadinessConfig{
				Type:            "fd_notify",
				Fd:              3,
				TimeoutSeconds:  5,
				IntervalSeconds: 1,
			},
		},
	}

	nc, err := NewNotifyChecker(svcEntry.Config.Readiness)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()

	res, err := LaunchServiceProcess(ServiceLaunchOptions{
		BaseDir:      baseDir,
		ServiceEntry: svcEntry,
		Systems:      systems,
		ExtraFiles:   []*os.File{nc.WriterFd()},
	})
	if err != nil {
		t.Fatalf("LaunchServiceProcess fd_notify failed: %v", err)
	}
	_ = nc.CloseWriter()

	// 1. 验证 fd_notify 跨 __enter-ns 正常就绪
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := nc.Check(ctx); err != nil {
		t.Fatalf("fd_notify Check failed across __enter-ns: %v", err)
	}

	// 2. 验证 pidfile + commandMatches 与真实 /proc/<pid>/cmdline 匹配
	if !commandMatches(res.Process.PID(), res.Process.Command()) {
		cmdline, _ := os.ReadFile(filepath.Join("/proc", string(rune(res.Process.PID())), "cmdline"))
		t.Fatalf("commandMatches failed for isolated pid=%d expected=%v cmdline=%q", res.Process.PID(), res.Process.Command(), cmdline)
	}

	// 3. 验证 KillProcessGroup(-pgid) 正常强杀隔离进程
	if err := res.Process.KillProcessGroup(); err != nil {
		t.Fatalf("KillProcessGroup failed: %v", err)
	}
	_, signaled, _ := res.Process.Wait()
	if !signaled {
		t.Fatal("expected isolated process to terminate via signal")
	}

	// 4. 验证 script readiness 在隔离视图内执行与超时强杀
	okChecker, err := NewReadinessCheckerWithIsolation(&config.ReadinessConfig{
		Type:  "script",
		Check: config.CommandArgs{"./app", "ok"},
	}, "/opt/notify-svc", res.Env, svcDir, res.Isolation)
	if err != nil {
		t.Fatal(err)
	}
	if err := okChecker.Check(context.Background()); err != nil {
		t.Fatalf("isolated script readiness ok failed: %v", err)
	}

	slowChecker, err := NewReadinessCheckerWithIsolation(&config.ReadinessConfig{
		Type:  "script",
		Check: config.CommandArgs{"./app", "sleep"},
	}, "/opt/notify-svc", res.Env, svcDir, res.Isolation)
	if err != nil {
		t.Fatal(err)
	}
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer shortCancel()
	if err := slowChecker.Check(shortCtx); err == nil {
		t.Fatal("expected isolated script readiness timeout error, got nil")
	}
}

// TestIsolationReadOnlyHostSystem 验证 A11-01：ReadOnlyHostSystem 模式下服务自身目录可写，宿主系统目录只读
func TestIsolationReadOnlyHostSystem(t *testing.T) {
	if !nsenter.CheckCapSysAdmin() {
		t.Skip("requires CAP_SYS_ADMIN (run inside unshare -rm or privileged container)")
	}
	helperBin := buildStaticHelper(t)

	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "ro-host-svc")
	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatal(err)
	}
	svcWriteTarget := filepath.Join(svcDir, "writable.txt")
	hostROTarget := "/etc/supd-ro-host-test-should-fail"
	extraMountSrc := t.TempDir()
	extraMountTarget := t.TempDir()

	svcEntry := &watch.ServiceEntry{
		Name:       "ro-host-svc",
		ConfigPath: filepath.Join(svcDir, "service.yaml"),
		Config: &config.ServiceConfig{
			Name:               "ro-host-svc",
			Version:            "1.0.0",
			Command:            config.CommandArgs{helperBin, "inspect", svcWriteTarget, hostROTarget},
			ReadOnlyHostSystem: true,
			Mounts:             []string{extraMountSrc + ":" + extraMountTarget + ":ro"},
		},
	}

	res, err := LaunchServiceProcess(ServiceLaunchOptions{
		BaseDir:      baseDir,
		ServiceEntry: svcEntry,
	})
	if err != nil {
		t.Fatalf("LaunchServiceProcess ReadOnlyHostSystem failed: %v", err)
	}
	outBytes, _ := io.ReadAll(res.Process.StdoutPipe())
	errBytes, _ := io.ReadAll(res.Process.StderrPipe())
	exitCode, _, _ := res.Process.Wait()
	if exitCode != 0 {
		t.Fatalf("ReadOnlyHostSystem exit=%d stdout=%q stderr=%q", exitCode, outBytes, errBytes)
	}
	if !strings.Contains(string(outBytes), "RO_BLOCKED=true") {
		t.Errorf("expected RO_BLOCKED=true in stdout, got %q", outBytes)
	}
	if data, err := os.ReadFile(svcWriteTarget); err != nil || string(data) != "ok-from-ns" {
		t.Errorf("expected service dir writable, got data=%q err=%v", data, err)
	}
}

// TestIsolationReadOnlyMountWithNestedSubmount 验证 H-06-01：
// :ro 绑定挂载源目录内存在嵌套子挂载时，顶层与嵌套子挂载在容器内均必须为只读。
func TestIsolationReadOnlyMountWithNestedSubmount(t *testing.T) {
	if !nsenter.CheckCapSysAdmin() {
		t.Skip("requires CAP_SYS_ADMIN (run inside unshare -rm or privileged container)")
	}
	helperBin := buildStaticHelper(t)

	srcDir := t.TempDir()
	nestedDir := filepath.Join(srcDir, "nested")
	if err := os.MkdirAll(nestedDir, 0755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("mount", "-t", "tmpfs", "tmpfs", nestedDir).CombinedOutput(); err != nil {
		t.Skipf("cannot mount nested tmpfs in current environment: %v (%s)", err, out)
	}
	t.Cleanup(func() {
		_ = exec.Command("umount", nestedDir).Run()
	})

	targetDir := t.TempDir()
	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "ro-nested-svc")
	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatal(err)
	}

	svcEntry := &watch.ServiceEntry{
		Name:       "ro-nested-svc",
		ConfigPath: filepath.Join(svcDir, "service.yaml"),
		Config: &config.ServiceConfig{
			Name:    "ro-nested-svc",
			Version: "1.0.0",
			Command: config.CommandArgs{
				helperBin, "inspect", "", filepath.Join(targetDir, "nested", "should-fail"),
			},
			Mounts: []string{srcDir + ":" + targetDir + ":ro"},
		},
	}

	res, err := LaunchServiceProcess(ServiceLaunchOptions{
		BaseDir:      baseDir,
		ServiceEntry: svcEntry,
	})
	if err != nil {
		t.Fatalf("LaunchServiceProcess nested ro mount failed: %v", err)
	}
	outBytes, _ := io.ReadAll(res.Process.StdoutPipe())
	errBytes, _ := io.ReadAll(res.Process.StderrPipe())
	exitCode, _, _ := res.Process.Wait()
	if exitCode != 0 {
		t.Fatalf("nested ro exit=%d stdout=%q stderr=%q", exitCode, outBytes, errBytes)
	}
	if !strings.Contains(string(outBytes), "RO_BLOCKED=true") {
		t.Fatalf("expected nested submount write blocked (RO_BLOCKED=true), got %q", outBytes)
	}
}
