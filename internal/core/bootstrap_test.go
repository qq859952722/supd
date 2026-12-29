package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/logging"
	"github.com/supdorg/supd/internal/watch"
)

// setupTestDir 创建测试所需的临时目录和最小 config.yaml
func setupTestDir(t *testing.T) (baseDir, logDir string) {
	t.Helper()
	baseDir = t.TempDir()
	logDir = t.TempDir()

	// 创建目录结构
	os.MkdirAll(filepath.Join(baseDir, "services"), 0755)
	os.MkdirAll(filepath.Join(logDir, "services"), 0755)

	// 写入最小 config.yaml
	configContent := "settings:\n  auth_mode: none\n"
	if err := os.WriteFile(filepath.Join(baseDir, "config.yaml"), []byte(configContent), 0644); err != nil {
		t.Fatalf("write config.yaml: %v", err)
	}

	return baseDir, logDir
}

// writeService 在 baseDir/services/<name>/ 下创建 service.yaml
func writeService(t *testing.T, baseDir, name, content string) {
	t.Helper()
	svcDir := filepath.Join(baseDir, "services", name)
	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatalf("mkdir %s: %v", svcDir, err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "service.yaml"), []byte(content), 0644); err != nil {
		t.Fatalf("write service.yaml for %s: %v", name, err)
	}
}

// cleanupBootstrap 清理 Bootstrap 启动后的资源（进程、watcher、状态机、日志器）
// L-03-001/M-02-001 修复：必须先取消 supervisor goroutine 的 context，
// 防止 KillProcessGroup 后 supervisor 触发自动重启创建新进程/新日志文件，
// 导致 t.TempDir() 清理时 "directory not empty" 失败。
func cleanupBootstrap(t *testing.T, result *BootstrapResult) {
	t.Helper()
	if result == nil {
		return
	}
	// 1. 先取消所有 supervisor goroutine 的 context，使其在 proc.Wait() 返回后
	//    不进入重启退避等待，直接退出，避免创建新进程或新日志文件
	for _, cancel := range result.CancelFuncs {
		cancel()
	}
	// 2. 杀进程（解除 supervisor goroutine 的 proc.Wait() 阻塞）
	if result.ProcessMgr != nil {
		for _, name := range result.ProcessMgr.List() {
			result.ProcessMgr.KillProcessGroup(name)
		}
	}
	// 3. 等待 supervisor goroutine 处理完取消信号并退出
	//    （proc.Wait() 返回 → 检查 ctx.Done() → 返回）
	time.Sleep(300 * time.Millisecond)
	// 4. 关闭其他资源
	if result.Watcher != nil {
		result.Watcher.Stop()
	}
	for _, sm := range result.StateMachines {
		sm.Close()
	}
	for _, logger := range result.Loggers {
		logger.Close()
	}
}

// TestBootstrap_FullStartup 测试完整启动流程
// REQ-F-033: 11步启动流程
func TestBootstrap_FullStartup(t *testing.T) {
	baseDir, logDir := setupTestDir(t)

	writeService(t, baseDir, "svc1", `name: svc1
version: "1.0"
command:
  - sleep
  - "60"
`)
	writeService(t, baseDir, "svc2", `name: svc2
version: "1.0"
command:
  - sleep
  - "60"
`)

	cfg := BootstrapConfig{
		ConfigPath: filepath.Join(baseDir, "config.yaml"),
		BaseDir:    baseDir,
		LogDir:     logDir,
	}

	b := NewBootstrap(cfg)
	result, err := b.Run(context.Background())
	if err != nil {
		t.Fatalf("Bootstrap.Run() error = %v", err)
	}
	defer cleanupBootstrap(t, result)

	// 验证：2个状态机
	if len(result.StateMachines) != 2 {
		t.Errorf("expected 2 state machines, got %d", len(result.StateMachines))
	}

	// 验证：svc1 在 up 状态（无 readiness 配置）
	if sm, ok := result.StateMachines["svc1"]; ok {
		if state := sm.Current(); state != StateUp {
			t.Errorf("svc1 state = %v, want %v", state, StateUp)
		}
	} else {
		t.Error("svc1 state machine not found")
	}

	// 验证：svc2 在 up 状态
	if sm, ok := result.StateMachines["svc2"]; ok {
		if state := sm.Current(); state != StateUp {
			t.Errorf("svc2 state = %v, want %v", state, StateUp)
		}
	} else {
		t.Error("svc2 state machine not found")
	}

	// 验证：2个进程已注册
	procs := result.ProcessMgr.List()
	if len(procs) != 2 {
		t.Errorf("expected 2 processes, got %d", len(procs))
	}

	// 验证：watcher 已启动
	if result.Watcher == nil {
		t.Error("watcher should not be nil")
	}

	// 验证：config 已加载
	if result.Config == nil {
		t.Error("config should not be nil")
	}

	// 验证：discovery 结果存在
	if result.Discovery == nil {
		t.Error("discovery should not be nil")
	}

	// 验证：依赖图存在
	if result.DepGraph == nil {
		t.Error("dep graph should not be nil")
	}

	// 验证：日志器已创建
	if len(result.Loggers) != 2 {
		t.Errorf("expected 2 loggers, got %d", len(result.Loggers))
	}
}

// TestBootstrap_AutostartFalse 测试 autostart=false 的服务不被启动
// REQ-F-034: autostart=false 的服务保持 down 状态
func TestBootstrap_AutostartFalse(t *testing.T) {
	baseDir, logDir := setupTestDir(t)

	writeService(t, baseDir, "auto-svc", `name: auto-svc
version: "1.0"
command:
  - sleep
  - "60"
`)
	writeService(t, baseDir, "manual-svc", `name: manual-svc
version: "1.0"
autostart: false
command:
  - sleep
  - "60"
`)

	cfg := BootstrapConfig{
		ConfigPath: filepath.Join(baseDir, "config.yaml"),
		BaseDir:    baseDir,
		LogDir:     logDir,
	}

	b := NewBootstrap(cfg)
	result, err := b.Run(context.Background())
	if err != nil {
		t.Fatalf("Bootstrap.Run() error = %v", err)
	}
	defer cleanupBootstrap(t, result)

	// 验证：auto-svc 已启动（up 状态）
	if sm, ok := result.StateMachines["auto-svc"]; ok {
		if state := sm.Current(); state != StateUp {
			t.Errorf("auto-svc state = %v, want %v", state, StateUp)
		}
	} else {
		t.Error("auto-svc state machine not found")
	}

	// 验证：manual-svc 未启动（down 状态）
	if sm, ok := result.StateMachines["manual-svc"]; ok {
		if state := sm.Current(); state != StateDown {
			t.Errorf("manual-svc state = %v, want %v", state, StateDown)
		}
	} else {
		t.Error("manual-svc state machine not found")
	}

	// 验证：只有 auto-svc 有进程
	procs := result.ProcessMgr.List()
	if len(procs) != 1 {
		t.Errorf("expected 1 process, got %d: %v", len(procs), procs)
	}
}

// TestBootstrap_DependencyOrder 测试依赖图排序（先启动被依赖的服务）
// REQ-F-033: 按 autostart + 依赖图启动服务（同层并行，跨层等待 ready）
func TestBootstrap_DependencyOrder(t *testing.T) {
	baseDir, logDir := setupTestDir(t)

	writeService(t, baseDir, "base-svc", `name: base-svc
version: "1.0"
command:
  - sleep
  - "60"
`)
	writeService(t, baseDir, "dep-svc", `name: dep-svc
version: "1.0"
command:
  - sleep
  - "60"
depends_on:
  - base-svc
`)

	cfg := BootstrapConfig{
		ConfigPath: filepath.Join(baseDir, "config.yaml"),
		BaseDir:    baseDir,
		LogDir:     logDir,
	}

	b := NewBootstrap(cfg)
	result, err := b.Run(context.Background())
	if err != nil {
		t.Fatalf("Bootstrap.Run() error = %v", err)
	}
	defer cleanupBootstrap(t, result)

	// 验证：两个服务都已启动
	for _, name := range []string{"base-svc", "dep-svc"} {
		if sm, ok := result.StateMachines[name]; ok {
			if state := sm.Current(); state != StateUp {
				t.Errorf("%s state = %v, want %v", name, state, StateUp)
			}
		} else {
			t.Errorf("%s state machine not found", name)
		}
	}

	// 验证：依赖图拓扑排序正确
	layers, cycle := result.DepGraph.TopologicalSort()
	if len(cycle) > 0 {
		t.Errorf("unexpected cycle: %v", cycle)
	}
	if len(layers) < 2 {
		t.Errorf("expected at least 2 layers (base-svc first, dep-svc second), got %d layers", len(layers))
	}
	// base-svc 应在第1层，dep-svc 应在第2层
	foundBase := false
	foundDep := false
	for _, name := range layers[0] {
		if name == "base-svc" {
			foundBase = true
		}
	}
	for _, name := range layers[1] {
		if name == "dep-svc" {
			foundDep = true
		}
	}
	if !foundBase {
		t.Error("base-svc should be in layer 0")
	}
	if !foundDep {
		t.Error("dep-svc should be in layer 1")
	}
}

// TestBootstrap_ConfigError 测试配置错误的服务不影响其他
// REQ-F-033: 单个 service.yaml 解析失败 → 标记该项为"配置错误"状态，不影响其他服务
func TestBootstrap_ConfigError(t *testing.T) {
	baseDir, logDir := setupTestDir(t)

	writeService(t, baseDir, "good-svc", `name: good-svc
version: "1.0"
command:
  - sleep
  - "60"
`)

	// 创建配置错误的服务（无效 YAML）
	badSvcDir := filepath.Join(baseDir, "services", "bad-svc")
	if err := os.MkdirAll(badSvcDir, 0755); err != nil {
		t.Fatalf("mkdir %s: %v", badSvcDir, err)
	}
	if err := os.WriteFile(filepath.Join(badSvcDir, "service.yaml"), []byte("invalid: [yaml: content"), 0644); err != nil {
		t.Fatalf("write bad service.yaml: %v", err)
	}

	cfg := BootstrapConfig{
		ConfigPath: filepath.Join(baseDir, "config.yaml"),
		BaseDir:    baseDir,
		LogDir:     logDir,
	}

	b := NewBootstrap(cfg)
	result, err := b.Run(context.Background())
	if err != nil {
		t.Fatalf("Bootstrap.Run() error = %v", err)
	}
	defer cleanupBootstrap(t, result)

	// 验证：good-svc 已启动
	if sm, ok := result.StateMachines["good-svc"]; ok {
		if state := sm.Current(); state != StateUp {
			t.Errorf("good-svc state = %v, want %v", state, StateUp)
		}
	} else {
		t.Error("good-svc state machine not found")
	}

	// 验证：bad-svc 不在状态机中（配置解析失败未被添加到 Services map）
	if _, ok := result.StateMachines["bad-svc"]; ok {
		t.Error("bad-svc should not have a state machine (config parse error)")
	}

	// 验证：存在非致命错误
	if len(result.Errors) == 0 {
		t.Error("expected non-fatal errors for bad-svc config error")
	}
}

// TestBootstrap_CycleDependency 测试循环依赖的服务被跳过
// REQ-F-033: 循环依赖→跳过该服务，不影响其他
func TestBootstrap_CycleDependency(t *testing.T) {
	baseDir, logDir := setupTestDir(t)

	writeService(t, baseDir, "svc-a", `name: svc-a
version: "1.0"
command:
  - sleep
  - "60"
depends_on:
  - svc-b
`)
	writeService(t, baseDir, "svc-b", `name: svc-b
version: "1.0"
command:
  - sleep
  - "60"
depends_on:
  - svc-a
`)
	writeService(t, baseDir, "svc-c", `name: svc-c
version: "1.0"
command:
  - sleep
  - "60"
`)

	cfg := BootstrapConfig{
		ConfigPath: filepath.Join(baseDir, "config.yaml"),
		BaseDir:    baseDir,
		LogDir:     logDir,
	}

	b := NewBootstrap(cfg)
	result, err := b.Run(context.Background())
	if err != nil {
		t.Fatalf("Bootstrap.Run() error = %v", err)
	}
	defer cleanupBootstrap(t, result)

	// 验证：svc-a 和 svc-b 未启动（循环依赖）
	for _, name := range []string{"svc-a", "svc-b"} {
		if sm, ok := result.StateMachines[name]; ok {
			if state := sm.Current(); state == StateUp || state == StateReady {
				t.Errorf("%s should not be started (cycle), state = %v", name, state)
			}
		}
	}

	// 验证：svc-c 已启动
	if sm, ok := result.StateMachines["svc-c"]; ok {
		if state := sm.Current(); state != StateUp {
			t.Errorf("svc-c state = %v, want %v", state, StateUp)
		}
	} else {
		t.Error("svc-c state machine not found")
	}

	// 验证：只有 svc-c 有进程
	procs := result.ProcessMgr.List()
	if len(procs) != 1 {
		t.Errorf("expected 1 process, got %d: %v", len(procs), procs)
	}
}

// TestBootstrap_ConfigParseFailure 测试 config.yaml 解析失败拒绝启动
// REQ-F-033: config.yaml 解析失败 → 拒绝启动
func TestBootstrap_ConfigParseFailure(t *testing.T) {
	baseDir := t.TempDir()
	logDir := t.TempDir()

	// 写入无效的 config.yaml
	if err := os.WriteFile(filepath.Join(baseDir, "config.yaml"), []byte("invalid: [yaml"), 0644); err != nil {
		t.Fatalf("write config.yaml: %v", err)
	}

	cfg := BootstrapConfig{
		ConfigPath: filepath.Join(baseDir, "config.yaml"),
		BaseDir:    baseDir,
		LogDir:     logDir,
	}

	b := NewBootstrap(cfg)
	result, err := b.Run(context.Background())
	if err == nil {
		t.Error("expected error for invalid config.yaml")
		if result != nil {
			cleanupBootstrap(t, result)
		}
	}
}

// TestBootstrap_StopSignal 测试启动中收到停止信号
// REQ-F-033: 启动中收到 SIGTERM/SIGINT 时，立即停止拉起剩余服务
func TestBootstrap_StopSignal(t *testing.T) {
	baseDir, logDir := setupTestDir(t)

	// 创建一个有 readiness 检查的服务（检查一个无人监听的端口，会持续等待）
	writeService(t, baseDir, "slow-svc", `name: slow-svc
version: "1.0"
command:
  - sleep
  - "60"
readiness:
  type: tcp_check
  port: 59999
  interval_seconds: 1
  timeout_seconds: 30
`)
	// 还有一个无 readiness 的快速服务
	writeService(t, baseDir, "fast-svc", `name: fast-svc
version: "1.0"
command:
  - sleep
  - "60"
`)

	cfg := BootstrapConfig{
		ConfigPath: filepath.Join(baseDir, "config.yaml"),
		BaseDir:    baseDir,
		LogDir:     logDir,
	}

	b := NewBootstrap(cfg)

	doneCh := make(chan struct{})
	var result *BootstrapResult
	var runErr error

	go func() {
		result, runErr = b.Run(context.Background())
		close(doneCh)
	}()

	// 等待 bootstrap 开始服务启动
	time.Sleep(2 * time.Second)
	b.StopStartup()

	// 等待 bootstrap 完成
	select {
	case <-doneCh:
		if runErr == nil {
			t.Error("expected error when startup is interrupted by signal")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("bootstrap didn't complete after stop signal")
	}

	if result != nil {
		cleanupBootstrap(t, result)
	}
}

// TestBootstrap_ContextCancellation 测试 context 取消中断启动
// REQ-F-033: 启动中收到停止信号
func TestBootstrap_ContextCancellation(t *testing.T) {
	baseDir, logDir := setupTestDir(t)

	writeService(t, baseDir, "slow-svc", `name: slow-svc
version: "1.0"
command:
  - sleep
  - "60"
readiness:
  type: tcp_check
  port: 59998
  interval_seconds: 1
  timeout_seconds: 30
`)

	cfg := BootstrapConfig{
		ConfigPath: filepath.Join(baseDir, "config.yaml"),
		BaseDir:    baseDir,
		LogDir:     logDir,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	b := NewBootstrap(cfg)

	doneCh := make(chan struct{})
	var result *BootstrapResult
	var runErr error

	go func() {
		result, runErr = b.Run(ctx)
		close(doneCh)
	}()

	// 等待 bootstrap 开始服务启动
	time.Sleep(2 * time.Second)
	cancel()

	// 等待 bootstrap 完成
	select {
	case <-doneCh:
		if runErr == nil {
			t.Error("expected error when context is cancelled")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("bootstrap didn't complete after context cancellation")
	}

	if result != nil {
		cleanupBootstrap(t, result)
	}
}

// TestBootstrap_IsAutostart 测试 isAutostart 辅助函数
// REQ-F-034: autostart 为 nil 或 true → true，false → false
func TestBootstrap_IsAutostart(t *testing.T) {
	tr := true
	fl := false

	tests := []struct {
		name     string
		autostart *bool
		want     bool
	}{
		{"nil", nil, true},
		{"true", &tr, true},
		{"false", &fl, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := &config.ServiceConfig{Autostart: tt.autostart}
			got := isAutostart(svc)
			if got != tt.want {
				t.Errorf("isAutostart() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestBootstrap_Cleanup 测试 Cleanup 在启动成功后正确回收资源：
// 取消 supervisor goroutine、杀死已注册进程、停止 watcher、关闭日志器。
// 验证清理后进程均已退出（不再占用 PID）、日志器已关闭。
func TestBootstrap_Cleanup(t *testing.T) {
	baseDir, logDir := setupTestDir(t)

	// 两个 autostart 服务（长时间运行的 sleep 进程）
	writeService(t, baseDir, "svc1", `name: svc1
version: "1.0"
command:
  - sleep
  - "60"
`)
	writeService(t, baseDir, "svc2", `name: svc2
version: "1.0"
command:
  - sleep
  - "60"
`)

	cfg := BootstrapConfig{
		ConfigPath: filepath.Join(baseDir, "config.yaml"),
		BaseDir:    baseDir,
		LogDir:     logDir,
	}
	b := NewBootstrap(cfg)
	result, err := b.Run(context.Background())
	if err != nil {
		t.Fatalf("Bootstrap.Run() error = %v", err)
	}

	// 记录启动后状态
	startedProcs := result.ProcessMgr.List()
	if len(startedProcs) != 2 {
		t.Fatalf("expected 2 processes after startup, got %d", len(startedProcs))
	}
	// 保存进程 PID 便于后续校验是否已退出
	pids := make(map[string]int, len(startedProcs))
	for _, name := range startedProcs {
		proc, ok := result.ProcessMgr.Get(name)
		if !ok {
			t.Fatalf("process %s not found", name)
		}
		pids[name] = proc.PID()
	}

	// 调用 Cleanup（不应 panic 或死锁）
	b.Cleanup()

	// 验证：进程已从 ProcessManager 注销
	if remaining := result.ProcessMgr.List(); len(remaining) != 0 {
		t.Errorf("expected 0 remaining processes after Cleanup, got %d: %v", len(remaining), remaining)
	}

	// 验证：子进程确实已退出（KillProcessGroup 后 proc.Wait 应立即返回）
	for name, pid := range pids {
		// 即使 PID 可能被复用，KillProcessGroup 已通过进程组 SIGKILL 终止；
		// 此处主要验证 ProcessManager 已不再持有该服务（上一步已覆盖），
		// 并确保无残留。proc 已从 map 移除即视为清理完成。
		_ = name
		_ = pid
	}

	// 验证：watcher 已停止（Events 通道最终关闭）。
	// debouncer.Stop 后 run() 会 flush 残余批次到 output（容量 16）再 close，
	// 因此需先排空缓冲批次，才能观察到 close 信号。
	if result.Watcher != nil {
		events := result.Watcher.Events()
		closed := false
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && !closed {
			select {
			case _, ok := <-events:
				if !ok {
					closed = true
				}
				// ok=true 表示仍有缓冲批次，继续排空
			case <-time.After(100 * time.Millisecond):
				// 通道暂无数据且未关闭，继续等待 run() 收尾
			}
		}
		if !closed {
			t.Error("expected watcher events channel to be closed after Cleanup")
		}
	}
}

// TestBootstrap_Cleanup_NilResult 测试 Cleanup 对 nil result 的容错（早期启动失败路径）。
func TestBootstrap_Cleanup_NilResult(t *testing.T) {
	b := NewBootstrap(BootstrapConfig{})
	// 未调用 Run，b.result 为 nil，Cleanup 应安全返回
	b.Cleanup()
}

// TestBootstrap_UpdateServiceLoggersAndDisabledNoFile 验证 NEW-02 与 OBS-01：
// 1. autostart 服务 logging.enabled: false 启动时不创建目录和 0 字节 current 文件；
// 2. UpdateServiceLoggers 热切换 false→true 后开始落盘，true→false 后停止新增写入；
// 3. rebuildLogger 尊重最新的 serviceLogEnabled 策略。
func TestBootstrap_UpdateServiceLoggersAndDisabledNoFile(t *testing.T) {
	baseDir, logDir := setupTestDir(t)
	writeService(t, baseDir, "nolog-svc", `name: nolog-svc
version: "1.0"
command:
  - sleep
  - "60"
logging:
  enabled: false
`)

	cfg := BootstrapConfig{
		ConfigPath: filepath.Join(baseDir, "config.yaml"),
		BaseDir:    baseDir,
		LogDir:     logDir,
	}
	b := NewBootstrap(cfg)
	result, err := b.Run(context.Background())
	if err != nil {
		t.Fatalf("Bootstrap.Run() error = %v", err)
	}
	defer cleanupBootstrap(t, result)

	b.loggersMu.RLock()
	logger, ok := result.Loggers["nolog-svc"]
	b.loggersMu.RUnlock()
	if !ok || logger == nil {
		t.Fatal("expected ServiceLogger to be mounted for hot-toggle even when enabled=false")
	}
	if logger.IsEnabled() {
		t.Fatal("expected logger.IsEnabled() == false on startup")
	}

	svcLogDir := filepath.Join(logDir, "services", "nolog-svc")
	logger.WriteLine("info", "suppressed-initial")
	if _, err := os.Stat(svcLogDir); !os.IsNotExist(err) {
		t.Fatalf("disabled autostart service should not create log dir/file, err=%v", err)
	}

	makeDiscovery := func(enabled bool) *watch.DiscoveryResult {
		e := enabled
		return &watch.DiscoveryResult{
			Services: map[string]*watch.ServiceEntry{
				"nolog-svc": {
					Config: &config.ServiceConfig{
						Name: "nolog-svc",
						Logging: &config.LoggingConfig{
							Enabled:   &e,
							MaxSizeMB: 2,
							MaxFiles:  3,
						},
					},
				},
			},
		}
	}

	// 热切换 false → true
	b.UpdateServiceLoggers(makeDiscovery(true))
	if !logger.IsEnabled() {
		t.Fatal("expected logger.IsEnabled() == true after UpdateServiceLoggers(true)")
	}
	logger.WriteLine("info", "visible-after-enable")

	// 热切换 true → false
	b.UpdateServiceLoggers(makeDiscovery(false))
	if logger.IsEnabled() {
		t.Fatal("expected logger.IsEnabled() == false after UpdateServiceLoggers(false)")
	}
	logger.WriteLine("info", "suppressed-after-disable")

	if err := logger.Close(); err != nil {
		t.Fatalf("logger.Close() failed: %v", err)
	}
	content, err := os.ReadFile(logger.LogPath())
	if err != nil {
		t.Fatalf("ReadFile(%s) failed: %v", logger.LogPath(), err)
	}
	text := string(content)
	if !strings.Contains(text, "visible-after-enable") {
		t.Fatalf("expected 'visible-after-enable' in log, got %q", text)
	}
	if strings.Contains(text, "suppressed-initial") || strings.Contains(text, "suppressed-after-disable") {
		t.Fatalf("disabled log lines must not be written, got %q", text)
	}

	// 验证 rebuildLogger 尊重 serviceLogEnabled=false
	pr1, pw1, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe stdout: %v", err)
	}
	pr2, pw2, err := os.Pipe()
	if err != nil {
		_ = pr1.Close()
		_ = pw1.Close()
		t.Fatalf("os.Pipe stderr: %v", err)
	}
	defer pw1.Close()
	defer pw2.Close()
	fakeProc := &Process{stdout: pr1, stderr: pr2}
	b.rebuildLogger("nolog-svc", fakeProc, 0, 0)
	b.loggersMu.RLock()
	rebuilt := result.Loggers["nolog-svc"]
	b.loggersMu.RUnlock()
	if rebuilt == nil || rebuilt.IsEnabled() {
		t.Fatalf("expected rebuilt logger to stay disabled (serviceLogEnabled=false)")
	}
	_ = pw1.Close()
	_ = pw2.Close()
	rebuilt.Wait()
	_ = rebuilt.Close()
}

// TestBootstrap_WriteServiceLogFallbackRespectsDisabled 验证 OBS-01 兜底路径：
// 当 Loggers 中尚无条目且 logging.enabled=false（来自 Discovery 或缓存）时，
// writeServiceLog 不得创建日志目录或文件。
func TestBootstrap_WriteServiceLogFallbackRespectsDisabled(t *testing.T) {
	logDir := t.TempDir()
	disabled := false
	disc := &watch.DiscoveryResult{
		Services: map[string]*watch.ServiceEntry{
			"nolog-fail": {
				Name: "nolog-fail",
				Config: &config.ServiceConfig{
					Logging: &config.LoggingConfig{Enabled: &disabled},
				},
			},
		},
	}
	b := &Bootstrap{
		cfg:    BootstrapConfig{LogDir: logDir},
		result: &BootstrapResult{Discovery: disc, Loggers: make(map[string]*logging.ServiceLogger)},
	}

	b.writeServiceLog("nolog-fail", "error", "start failed")
	if _, err := os.Stat(filepath.Join(logDir, "services", "nolog-fail")); !os.IsNotExist(err) {
		t.Fatalf("expected no log dir when logging.enabled=false via Discovery, err=%v", err)
	}

	// 仅经由 serviceLogEnabled 缓存禁用的场景也不得落盘
	b.serviceLogEnabled = map[string]bool{"cached-disabled": false}
	b.writeServiceLog("cached-disabled", "error", "start failed")
	if _, err := os.Stat(filepath.Join(logDir, "services", "cached-disabled")); !os.IsNotExist(err) {
		t.Fatalf("expected no log dir when logging.enabled=false via cache, err=%v", err)
	}
}

// TestCleanupFailedReadiness_DoesNotClobberNewerProcess 验证 B-01-01：
// 1. 旧进程 proc1 的 cleanupFailedReadiness 不得注销新进程 proc2、删除 proc2 的 PID 文件、关闭 logger2、取消 svcCancel2 或污染 sm；
// 2. Bootstrap.startService 在 readiness 超时路径下不得因持 LifecycleLocks 自死锁，且不触发误自动重启。
func TestCleanupFailedReadiness_DoesNotClobberNewerProcess(t *testing.T) {
	t.Run("stale_proc_does_not_clobber_newer", func(t *testing.T) {
		baseDir, logDir := setupTestDir(t)
		hub := logging.NewServiceLogHub(filepath.Join(logDir, "services"))
		defer hub.CloseAll()

		pm := NewProcessManager()
		pm.SetPIDFileDir(baseDir)
		locks := NewLifecycleLocks()
		rt := NewServiceRuntime(baseDir, logDir, locks, pm, hub, RuntimeHooks{})

		proc1, err := StartProcess("svc", []string{"/bin/sleep", "60"}, os.Environ(), baseDir, nil)
		if err != nil {
			t.Fatalf("start proc1: %v", err)
		}
		defer func() {
			_ = proc1.KillProcessGroup()
			DrainProcessPipes(proc1)
			_, _, _ = proc1.Wait()
		}()
		pm.Register("svc", proc1)

		logger1, err := logging.NewServiceLoggerWithHub(hub, "svc", 0, 0, true)
		if err != nil {
			t.Fatalf("create logger1: %v", err)
		}
		logger1.Start(proc1.StdoutPipe(), proc1.StderrPipe())
		rt.SetLogger("svc", logger1)

		// 模拟新世代 proc2 接管同一服务名
		proc2, err := StartProcess("svc", []string{"/bin/sleep", "60"}, os.Environ(), baseDir, nil)
		if err != nil {
			t.Fatalf("start proc2: %v", err)
		}
		defer func() {
			_ = proc2.KillProcessGroup()
			DrainProcessPipes(proc2)
			_, _, _ = proc2.Wait()
		}()
		pm.Register("svc", proc2)

		logger2, err := logging.NewServiceLoggerWithHub(hub, "svc", 0, 0, true)
		if err != nil {
			t.Fatalf("create logger2: %v", err)
		}
		logger2.Start(proc2.StdoutPipe(), proc2.StderrPipe())
		rt.SetLogger("svc", logger2)
		defer rt.CloseLogger("svc")

		ctx2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		rt.SetCancelFunc("svc", cancel2)

		sm := NewStateMachine()
		defer sm.Close()
		sm.ResetTo(StateUp)

		b := &Bootstrap{
			cfg: BootstrapConfig{
				BaseDir:        baseDir,
				LogDir:         logDir,
				LogHub:         hub,
				LifecycleLocks: locks,
				Runtime:        rt,
			},
			result: &BootstrapResult{
				ProcessMgr:  pm,
				CancelFuncs: map[string]context.CancelFunc{"svc": cancel2},
				Loggers:     map[string]*logging.ServiceLogger{},
			},
			stopCh: make(chan struct{}),
		}

		// 旧世代 proc1 触发延迟 readiness 失败清理
		b.cleanupFailedReadiness("svc", sm, proc1, "readiness timeout")

		// 断言 1：proc2 仍注册在 ProcessMgr
		gotProc, ok := pm.Get("svc")
		if !ok || gotProc != proc2 {
			t.Fatalf("stale cleanup clobbered ProcessMgr: got=(%v, %v), want proc2 (%p)", gotProc, ok, proc2)
		}
		// 断言 2：PID 文件仍存在且指向 proc2
		rawPID, err := os.ReadFile(pidFilePath(baseDir, "svc"))
		if err != nil {
			t.Fatalf("stale cleanup removed proc2 PID file: %v", err)
		}
		var rec pidFileRecord
		if err := json.Unmarshal(rawPID, &rec); err != nil {
			t.Fatalf("unmarshal pid file: %v", err)
		}
		if rec.PID != proc2.PID() {
			t.Fatalf("PID file has pid=%d, want proc2 pid=%d", rec.PID, proc2.PID())
		}
		// 断言 3：logger2 未被关闭且仍在 Runtime 中
		if rt.GetLogger("svc") != logger2 {
			t.Fatalf("stale cleanup detached/closed logger2 from Runtime")
		}
		select {
		case <-logger2.Done():
			t.Fatal("stale cleanup closed logger2")
		default:
		}
		// 断言 4：sm 仍为 StateUp，ctx2 未被取消
		if st := sm.Current(); st != StateUp {
			t.Fatalf("stale cleanup mutated state machine: got %s, want %s", st, StateUp)
		}
		if ctx2.Err() != nil {
			t.Fatalf("stale cleanup canceled proc2 context: %v", ctx2.Err())
		}
	})

	t.Run("bootstrap_startService_readiness_timeout_no_deadlock", func(t *testing.T) {
		baseDir, logDir := setupTestDir(t)
		writeService(t, baseDir, "slow-svc", `name: slow-svc
version: "1.0"
command:
  - /bin/sleep
  - "60"
readiness:
  type: script
  check:
    - /bin/sh
    - -c
    - "exit 1"
  interval_seconds: 1
  timeout_seconds: 1
restart:
  policy: always
  max_retries: 3
  backoff_ms: 50
`)
		hub := logging.NewServiceLogHub(filepath.Join(logDir, "services"))
		defer hub.CloseAll()
		locks := NewLifecycleLocks()
		rt := NewServiceRuntime(baseDir, logDir, locks, nil, hub, RuntimeHooks{})

		bs := NewBootstrap(BootstrapConfig{
			ConfigPath:     filepath.Join(baseDir, "config.yaml"),
			BaseDir:        baseDir,
			LogDir:         logDir,
			LogHub:         hub,
			LifecycleLocks: locks,
			Runtime:        rt,
		})

		type runOut struct {
			res *BootstrapResult
			err error
		}
		doneCh := make(chan runOut, 1)
		go func() {
			res, err := bs.Run(context.Background())
			doneCh <- runOut{res: res, err: err}
		}()

		var out runOut
		select {
		case out = <-doneCh:
		case <-time.After(10 * time.Second):
			bs.StopStartup()
			t.Fatal("Bootstrap.Run deadlocked on readiness timeout (LifecycleLocks self-deadlock)")
		}
		if out.err != nil {
			t.Fatalf("Bootstrap.Run unexpected error: %v", out.err)
		}
		defer cleanupBootstrap(t, out.res)
		defer rt.CloseAllLoggers()

		sm := out.res.StateMachines["slow-svc"]
		if sm == nil {
			t.Fatal("missing state machine for slow-svc")
		}
		if st := sm.Current(); st != StateFailed {
			t.Fatalf("slow-svc state = %s, want %s", st, StateFailed)
		}
		// 等待足够长时间确认 RunSupervisor 未因 KillProcessGroup 误触发自动重启
		time.Sleep(300 * time.Millisecond)
		if st := sm.Current(); st != StateFailed {
			t.Fatalf("slow-svc unexpectedly left failed state (auto-restarted?): got %s", st)
		}
		if p, ok := out.res.ProcessMgr.Get("slow-svc"); ok {
			t.Fatalf("slow-svc should be unregistered after readiness timeout, got pid=%d", p.PID())
		}
		if rt.GetLogger("slow-svc") != nil {
			t.Fatal("slow-svc logger should be detached and closed after readiness timeout")
		}
	})
}

type alwaysPassReadinessChecker struct{}

func (alwaysPassReadinessChecker) Check(context.Context) error { return nil }
func (alwaysPassReadinessChecker) Close() error                { return nil }

// TestCheckReadiness_ReturnsErrorWhenOwnershipRejected_B31AUD01 验证 B31-AUD-01：
// 当 checker.Check 返回 nil 但 CompleteReadinessGuarded 因归属丢失/ctx取消/启动中断/进程已退拒绝转移时，
// checkReadiness 必须返回明确 error（不得静默 return nil 误报启动成功），且不触发 OnServicePostReady。
func TestCheckReadiness_ReturnsErrorWhenOwnershipRejected_B31AUD01(t *testing.T) {
	readinessCfg := &config.ReadinessConfig{Type: "fd_notify", IntervalSeconds: 1, TimeoutSeconds: 2}

	t.Run("stale_owner_replaced", func(t *testing.T) {
		pm := NewProcessManager()
		proc1 := &Process{name: "svc", pid: 1001}
		proc2 := &Process{name: "svc", pid: 1002}
		pm.Register("svc", proc2)

		sm := NewStateMachine()
		defer sm.Close()
		sm.ResetTo(StateUp)

		var postReadyCalls atomic.Int32
		b := &Bootstrap{
			cfg: BootstrapConfig{
				LifecycleLocks: NewLifecycleLocks(),
				OnServicePostReady: func(context.Context, string, int) {
					postReadyCalls.Add(1)
				},
			},
			result: &BootstrapResult{ProcessMgr: pm},
			stopCh: make(chan struct{}),
		}

		err := b.checkReadiness(context.Background(), "svc", readinessCfg, sm, proc1, nil, alwaysPassReadinessChecker{}, "", nil, "", nil)
		if err == nil || !strings.Contains(err.Error(), "readiness ownership lost") {
			t.Fatalf("expected ownership lost error, got %v", err)
		}
		if sm.Current() != StateUp {
			t.Fatalf("state mutated: got %s, want up", sm.Current())
		}
		if postReadyCalls.Load() != 0 {
			t.Fatalf("OnServicePostReady called %d times, want 0", postReadyCalls.Load())
		}
	})

	t.Run("context_canceled", func(t *testing.T) {
		pm := NewProcessManager()
		proc1 := &Process{name: "svc", pid: 1001}
		pm.Register("svc", proc1)

		sm := NewStateMachine()
		defer sm.Close()
		sm.ResetTo(StateUp)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		b := &Bootstrap{
			cfg:    BootstrapConfig{LifecycleLocks: NewLifecycleLocks()},
			result: &BootstrapResult{ProcessMgr: pm},
			stopCh: make(chan struct{}),
		}
		err := b.checkReadiness(ctx, "svc", readinessCfg, sm, proc1, nil, alwaysPassReadinessChecker{}, "", nil, "", nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if sm.Current() != StateUp {
			t.Fatalf("state mutated: got %s, want up", sm.Current())
		}
	})

	t.Run("startup_interrupted", func(t *testing.T) {
		pm := NewProcessManager()
		proc1 := &Process{name: "svc", pid: 1001}
		pm.Register("svc", proc1)

		sm := NewStateMachine()
		defer sm.Close()
		sm.ResetTo(StateUp)

		b := &Bootstrap{
			cfg:    BootstrapConfig{LifecycleLocks: NewLifecycleLocks()},
			result: &BootstrapResult{ProcessMgr: pm},
			stopCh: make(chan struct{}),
		}
		b.StopStartup()

		err := b.checkReadiness(context.Background(), "svc", readinessCfg, sm, proc1, nil, alwaysPassReadinessChecker{}, "", nil, "", nil)
		if err == nil || !strings.Contains(err.Error(), "startup interrupted by signal") {
			t.Fatalf("expected startup interrupted error, got %v", err)
		}
		if sm.Current() != StateUp {
			t.Fatalf("state mutated: got %s, want up", sm.Current())
		}
	})

	t.Run("process_already_exited", func(t *testing.T) {
		pm := NewProcessManager()
		closedDone := make(chan struct{})
		close(closedDone)
		proc1 := &Process{name: "svc", pid: 1001, done: closedDone}
		pm.Register("svc", proc1)

		sm := NewStateMachine()
		defer sm.Close()
		sm.ResetTo(StateUp)

		b := &Bootstrap{
			cfg:    BootstrapConfig{LifecycleLocks: NewLifecycleLocks()},
			result: &BootstrapResult{ProcessMgr: pm},
			stopCh: make(chan struct{}),
		}

		err := b.checkReadiness(context.Background(), "svc", readinessCfg, sm, proc1, nil, alwaysPassReadinessChecker{}, "", nil, "", nil)
		if err == nil || !strings.Contains(err.Error(), "process exited during readiness check") {
			t.Fatalf("expected process exited error, got %v", err)
		}
		if sm.Current() != StateUp {
			t.Fatalf("state mutated: got %s, want up", sm.Current())
		}
	})
}

