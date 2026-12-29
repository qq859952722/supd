package watch

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// REQ-F-026: 创建临时目录，启动 Watcher，创建文件验证收到事件
func TestWatcher_CreateFile(t *testing.T) {
	tmpDir := t.TempDir()
	// 创建基础子目录结构
	if err := os.MkdirAll(filepath.Join(tmpDir, "services"), 0755); err != nil {
		t.Fatal(err)
	}

	w, err := NewWatcher(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	defer w.Stop()

	// 创建文件
	testFile := filepath.Join(tmpDir, "services", "test.yaml")
	if err := os.WriteFile(testFile, []byte("test: true"), 0644); err != nil {
		t.Fatal(err)
	}

	// 等待防抖窗口 + 额外余量
	// REQ-F-026: Linux 上 os.WriteFile 可能触发 write 而非 create 事件，两者都可接受
	select {
	case batch := <-w.Events():
		found := false
		for _, e := range batch {
			if e.Path == testFile && (e.Operation == "create" || e.Operation == "write") {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected create/write event for %s, got batch: %+v", testFile, batch)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for file create event")
	}
}

// REQ-F-026: 创建子目录，验证自动添加监控并在新目录中创建文件能收到事件
// 白名单策略：新目录必须在 services/ 或 extensions/ 容器目录下才会被监控
func TestWatcher_NewSubDirWatched(t *testing.T) {
	tmpDir := t.TempDir()
	// 创建 services 容器目录（白名单目录）
	if err := os.MkdirAll(filepath.Join(tmpDir, "services"), 0755); err != nil {
		t.Fatal(err)
	}

	w, err := NewWatcher(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	defer w.Stop()

	// 在 services/ 下创建新的服务目录（符合白名单规则：services/<name>/）
	newDir := filepath.Join(tmpDir, "services", "newservice")
	if err := os.Mkdir(newDir, 0755); err != nil {
		t.Fatal(err)
	}

	// 等待 create 目录事件
	select {
	case batch := <-w.Events():
		found := false
		for _, e := range batch {
			if e.Path == newDir && e.Operation == "create" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected create event for new dir %s, got batch: %+v", newDir, batch)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for new dir create event")
	}

	// 在新目录中创建文件，验证能收到事件
	time.Sleep(600 * time.Millisecond) // 等待防抖窗口过期
	testFile := filepath.Join(newDir, "service.yaml")
	if err := os.WriteFile(testFile, []byte("name: test"), 0644); err != nil {
		t.Fatal(err)
	}

	select {
	case batch := <-w.Events():
		found := false
		for _, e := range batch {
			if e.Path == testFile {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected event for file in new dir %s, got batch: %+v", testFile, batch)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for file event in new subdirectory")
	}
}

func TestWatcher_CustomExtensionDirNewChild(t *testing.T) {
	baseDir := t.TempDir()
	extRoot := filepath.Join(baseDir, "custom-exts")
	if err := os.MkdirAll(extRoot, 0755); err != nil {
		t.Fatal(err)
	}
	w, err := NewWatcher(baseDir, "custom-exts")
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	defer w.Stop()

	extDir := filepath.Join(extRoot, "new-ext")
	if err := os.Mkdir(extDir, 0755); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.Events():
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for custom extension directory event")
	}

	time.Sleep(600 * time.Millisecond)
	metaPath := filepath.Join(extDir, "meta.yaml")
	if err := os.WriteFile(metaPath, []byte("name: new-ext"), 0644); err != nil {
		t.Fatal(err)
	}
	select {
	case batch := <-w.Events():
		for _, event := range batch {
			if event.Path == metaPath {
				return
			}
		}
		t.Fatalf("expected event for %s, got %+v", metaPath, batch)
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for custom extension meta event")
	}
}

// REQ-F-026: 删除文件，验证收到 remove 事件
func TestWatcher_RemoveFile(t *testing.T) {
	tmpDir := t.TempDir()

	// 先创建文件
	testFile := filepath.Join(tmpDir, "test.yaml")
	if err := os.WriteFile(testFile, []byte("test: true"), 0644); err != nil {
		t.Fatal(err)
	}

	w, err := NewWatcher(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	defer w.Stop()

	// 删除文件
	if err := os.Remove(testFile); err != nil {
		t.Fatal(err)
	}

	select {
	case batch := <-w.Events():
		found := false
		for _, e := range batch {
			if e.Path == testFile && e.Operation == "remove" {
				found = true
				break
			}
		}
		if !found {
			// 有些系统可能先报告 rename 再 remove
			t.Logf("batch: %+v", batch)
			for _, e := range batch {
				if e.Path == testFile {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected remove event for %s", testFile)
			}
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for file remove event")
	}
}

// REQ-F-026: 重命名文件，验证收到 rename 事件
func TestWatcher_RenameFile(t *testing.T) {
	tmpDir := t.TempDir()

	// 先创建文件
	srcFile := filepath.Join(tmpDir, "old.yaml")
	if err := os.WriteFile(srcFile, []byte("test: true"), 0644); err != nil {
		t.Fatal(err)
	}

	w, err := NewWatcher(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	defer w.Stop()

	// 重命名文件
	dstFile := filepath.Join(tmpDir, "new.yaml")
	if err := os.Rename(srcFile, dstFile); err != nil {
		t.Fatal(err)
	}

	select {
	case batch := <-w.Events():
		// rename 操作会产生 rename 源文件和 create 目标文件两个事件
		hasRename := false
		for _, e := range batch {
			if e.Path == srcFile && e.Operation == "rename" {
				hasRename = true
			}
		}
		if !hasRename {
			// 某些平台可能以不同方式报告 rename
			t.Logf("batch (looking for rename): %+v", batch)
		}
		// 只要能收到事件就说明 rename 被监听到了
		if len(batch) == 0 {
			t.Fatal("expected at least one event for rename operation")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for file rename event")
	}
}

// REQ-F-026: Stop 正常退出
func TestWatcher_Stop(t *testing.T) {
	tmpDir := t.TempDir()

	w, err := NewWatcher(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()

	// Stop 应正常退出
	w.Stop()

	// Events 通道应已关闭
	_, ok := <-w.Events()
	if ok {
		t.Fatal("expected events channel to be closed after Stop")
	}
}

// REQ-F-026: 写入文件收到 write 事件
func TestWatcher_WriteFile(t *testing.T) {
	tmpDir := t.TempDir()

	// 先创建文件
	testFile := filepath.Join(tmpDir, "test.yaml")
	if err := os.WriteFile(testFile, []byte("test: true"), 0644); err != nil {
		t.Fatal(err)
	}

	w, err := NewWatcher(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	defer w.Stop()

	// 修改文件
	if err := os.WriteFile(testFile, []byte("test: updated"), 0644); err != nil {
		t.Fatal(err)
	}

	select {
	case batch := <-w.Events():
		found := slices.ContainsFunc(batch, func(e ChangeEvent) bool {
			return e.Path == testFile && e.Operation == "write"
		})
		if !found {
			t.Fatalf("expected write event for %s, got batch: %+v", testFile, batch)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for file write event")
	}
}

// REQ-F-026: 删除目录不报错
func TestWatcher_RemoveDir(t *testing.T) {
	tmpDir := t.TempDir()

	// 创建子目录
	subDir := filepath.Join(tmpDir, "svc1")
	if err := os.Mkdir(subDir, 0755); err != nil {
		t.Fatal(err)
	}

	w, err := NewWatcher(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	defer w.Stop()

	// 删除子目录
	if err := os.RemoveAll(subDir); err != nil {
		t.Fatal(err)
	}

	// 应收到 remove 事件且不 panic
	select {
	case batch := <-w.Events():
		// 只要收到事件就说明删除事件不报错
		if len(batch) == 0 {
			t.Fatal("expected at least one event for directory removal")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for directory remove event")
	}
}

// TestShouldWatchDir_Whitelist 白名单策略单元测试
// 验证只有配置文件目录及其父目录被监控，运行时数据目录被排除
func TestShouldWatchDir_Whitelist(t *testing.T) {
	baseDir := "/etc/supd"

	tests := []struct {
		name string
		path string
		want bool
	}{
		// 根目录 - 监控（config.yaml）
		{"root dir", baseDir, true},

		// 容器目录 - 监控（捕获新服务/扩展/runtime 创建）
		{"env container", baseDir + "/env", true},
		{"services container", baseDir + "/services", true},
		{"extensions container", baseDir + "/extensions", true},
		{"runtimes container", baseDir + "/runtimes", true},

		// 服务目录 - 监控（service.yaml, env.yaml）
		{"service dir", baseDir + "/services/web-demo", true},

		// 服务级扩展容器目录 - 监控
		{"service extensions container", baseDir + "/services/web-demo/extensions", true},

		// 服务级扩展目录 - 监控（meta.yaml）
		{"service extension dir", baseDir + "/services/web-demo/extensions/demo-action", true},

		// 全局扩展目录 - 监控（meta.yaml）
		{"global extension dir", baseDir + "/extensions/debounce-demo", true},

		// 运行时数据目录 - 不监控
		{"service data dir", baseDir + "/services/qbittorrent/data", false},
		{"qbittorrent config dir", baseDir + "/services/qbittorrent/data/qbittorrent/qBittorrent/config", false},
		{"service bin dir", baseDir + "/services/web-demo/bin", false},

		// 系统目录 - 不监控
		{"supd pids dir", baseDir + "/.supd/pids", false},
		{"logs dir", baseDir + "/logs", false},
		{"history dir", baseDir + "/history", false},

		// 未知顶层目录 - 不监控
		{"unknown top dir", baseDir + "/unknown", false},

		// 深层非配置目录 - 不监控
		{"deep non-config dir", baseDir + "/services/web-demo/subdir/deep", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldWatchDir(baseDir, tt.path); got != tt.want {
				t.Errorf("shouldWatchDir(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

// TestShouldSkipDir_Performance 验证运行时数据目录被跳过遍历
func TestShouldSkipDir_Performance(t *testing.T) {
	baseDir := "/etc/supd"

	skipTests := []struct {
		name string
		path string
		want bool
	}{
		{"root dir", baseDir, false},
		{"services dir", baseDir + "/services", false},
		{"data dir", baseDir + "/services/qbittorrent/data", true},
		{"bin dir", baseDir + "/services/web-demo/bin", true},
		{"logs dir", baseDir + "/logs", true},
		{"history dir", baseDir + "/history", true},
		{"hidden dir", baseDir + "/.supd", true},
		{"cache dir", baseDir + "/services/web-demo/cache", true},
		{"tmp dir", baseDir + "/services/web-demo/tmp", true},
	}

	for _, tt := range skipTests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldSkipDir(baseDir, tt.path); got != tt.want {
				t.Errorf("shouldSkipDir(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

// TestWatcher_QbittorrentDataNotWatched 集成测试：
// 验证 qbittorrent 的 data 目录不会被监控，避免原子写配置时产生警告日志
func TestWatcher_QbittorrentDataNotWatched(t *testing.T) {
	tmpDir := t.TempDir()
	// 模拟 qbittorrent 的目录结构
	qbtConfigDir := filepath.Join(tmpDir, "services", "qbittorrent", "data", "qBittorrent", "config")
	if err := os.MkdirAll(qbtConfigDir, 0755); err != nil {
		t.Fatal(err)
	}
	// 创建 service.yaml 使 qbittorrent 目录被监控
	if err := os.WriteFile(filepath.Join(tmpDir, "services", "qbittorrent", "service.yaml"), []byte("name: qbittorrent"), 0644); err != nil {
		t.Fatal(err)
	}

	w, err := NewWatcher(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	defer w.Stop()

	// 等待 watcher 初始化
	time.Sleep(200 * time.Millisecond)

	// 在 qbittorrent data 目录下创建临时文件（模拟原子写）
	tempFile := filepath.Join(qbtConfigDir, ".vlmdoX")
	if err := os.WriteFile(tempFile, []byte("temp"), 0644); err != nil {
		t.Fatal(err)
	}
	// 立即删除（模拟 rename 后临时文件消失）
	os.Remove(tempFile)

	// 等待一段时间，确保不会收到 qbittorrent data 目录的事件
	select {
	case batch := <-w.Events():
		// 检查是否有来自 data 目录的事件
		for _, e := range batch {
			if strings.Contains(e.Path, "/data/qBittorrent/config/") {
				t.Fatalf("should not receive event from qbittorrent data dir, but got: %+v", e)
			}
		}
		// 其他事件可以接受
	case <-time.After(1 * time.Second):
		// 没有事件是预期的（data 目录不被监控）
	}
}

// TestWatcher_DisableExitsForwardEvents 验证 disable() 后 forwardEvents goroutine 退出，
// 不会因向已停止的 debouncer 持续 Push（events 通道容量 64 填满后阻塞）而泄漏。
//
// 判据：disable 后产生大量文件事件（远超 64），若 forwardEvents 未退出，
// debouncer.events 缓冲会被填满至 64（debouncer.run 已退出不再消费）；
// 修复后 forwardEvents 在 disableCh 关闭时立即退出，events 缓冲不会填满。
func TestWatcher_DisableExitsForwardEvents(t *testing.T) {
	tmpDir := t.TempDir()

	w, err := NewWatcher(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	defer w.Stop()

	// 主动禁用 watcher（模拟 fsnotify 运行期错误或 addWatch 失败）
	w.disable("test: simulate runtime disable")
	if !w.disabled.Load() {
		t.Fatal("expected watcher to be disabled")
	}

	// disableCh 应已关闭（forwardEvents select 据此退出）
	select {
	case <-w.disableCh:
	default:
		t.Fatal("expected disableCh to be closed after disable")
	}

	// disable 后产生远超 debouncer.events 容量（64）的文件事件。
	// forwardEvents 若已退出（修复），不会向 debouncer.events 推送，缓冲不会增长。
	// forwardEvents 若未退出（缺陷），会持续 Push 直至 64 填满后永久阻塞。
	for i := 0; i < 150; i++ {
		f := filepath.Join(tmpDir, fmt.Sprintf("evt-%d.yaml", i))
		if err := os.WriteFile(f, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// 等待 fsnotify 投递事件 + forwardEvents 处理（若有缺陷会在此期间 Push）
	time.Sleep(500 * time.Millisecond)

	// 判据：events 缓冲未填满（< 64）说明 forwardEvents 已退出，未向已停止的
	// debouncer 堆积事件。若 == 64 则 forwardEvents 仍在 Push 且已阻塞。
	if got := len(w.debouncer.events); got >= 64 {
		t.Errorf("forwardEvents did not exit after disable: debouncer.events buffer full (%d/64), goroutine likely blocked on Push (leak)", got)
	}
}

// TestWatcher_DisableThenStop 验证 disable 后仍可正常 Stop（不 panic、不 double-close）。
func TestWatcher_DisableThenStop(t *testing.T) {
	tmpDir := t.TempDir()

	w, err := NewWatcher(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()

	w.disable("test: disable before stop")
	// Stop 在 disable 之后调用，不应 panic（done 与 disableCh 是独立通道）
	w.Stop()
}

// TestWatcher_SymlinkBaseDirAndTransientVanishedDir 验证 A-08-1（符号链接根路径新建子目录）
// 与 A-08-4（包装的 ENOENT 不可永久禁用 watcher）。
func TestWatcher_SymlinkBaseDirAndTransientVanishedDir(t *testing.T) {
	realDir := t.TempDir()
	linkParent := t.TempDir()
	linkDir := filepath.Join(linkParent, "link-workdir")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatalf("symlink failed: %v", err)
	}
	w, err := NewWatcher(linkDir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()

	realSvcDir := filepath.Join(realDir, "services", "demo")
	if !w.shouldWatchDir(realSvcDir) {
		t.Fatalf("shouldWatchDir(%q) = false for symlinked baseDir %q", realSvcDir, linkDir)
	}

	// handleNewDir 对不存在目录（被瞬时删除）不应禁用 watcher
	w.handleNewDir(filepath.Join(realDir, "services", "vanished"))
	select {
	case <-w.disableCh:
		t.Fatal("transient vanished dir must not disable watcher")
	default:
	}
}

// TestWatcher_DisableInvokesOnDisable_A08_2 验证 A-08-2：
// watcher 被禁用时仅触发一次 onDisable 回调（供上层发布 system_resource_warning 事件）。
func TestWatcher_DisableInvokesOnDisable_A08_2(t *testing.T) {
	w, err := NewWatcher(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	defer w.Stop()

	calls := 0
	var gotReason string
	w.SetOnDisable(func(reason string) {
		calls++
		gotReason = reason
	})

	w.disable("ENOSPC: no space left on device")
	w.disable("duplicate call ignored")

	if calls != 1 {
		t.Fatalf("expected onDisable called once, got %d", calls)
	}
	if !strings.Contains(gotReason, "ENOSPC") {
		t.Fatalf("expected reason to contain ENOSPC, got %q", gotReason)
	}
}

// TestWatcher_ExternalExtensionDirNewChild_A0801 验证 A-08-01：
// extension_dirs 位于 baseDir 外部时，运行期新建扩展子目录必须被自动 addWatch，写入 meta.yaml 可收到事件。
func TestWatcher_ExternalExtensionDirNewChild_A0801(t *testing.T) {
	baseDir := t.TempDir()
	extRoot := t.TempDir() // 完全独立于 baseDir 之外

	w, err := NewWatcher(baseDir, extRoot)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	defer w.Stop()

	extDir := filepath.Join(extRoot, "new-ext")
	if err := os.Mkdir(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.Events():
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for external extension dir creation event")
	}

	time.Sleep(600 * time.Millisecond)
	metaPath := filepath.Join(extDir, "meta.yaml")
	if err := os.WriteFile(metaPath, []byte("name: new-ext\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case batch := <-w.Events():
		for _, ev := range batch {
			if ev.Path == metaPath {
				return
			}
		}
		t.Fatalf("expected event for %s, got batch: %+v", metaPath, batch)
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for meta.yaml event inside newly created external extension dir")
	}
}

// TestWatcher_ExternalExtensionDirEdgeCases_A0801 覆盖外部 extension_dirs 边界场景：
// 1. 符号链接形式的外部 extRoot 运行期新建子目录并写入 meta.yml 能收到事件；
// 2. 隐藏目录（.staging）不被 watch；
// 3. 指向 extRoot 外部的符号链接子目录被边界校验拦截；
// 4. 名为 data 的合法外部扩展被正常监听，而其深度 >=2 子目录不被监听。
func TestWatcher_ExternalExtensionDirEdgeCases_A0801(t *testing.T) {
	t.Run("symlink_external_ext_root_and_hidden_and_escape_and_data_named_ext", func(t *testing.T) {
		baseDir := t.TempDir()
		realExtRoot := t.TempDir()
		outsideDir := t.TempDir()
		linkParent := t.TempDir()
		linkExtRoot := filepath.Join(linkParent, "ext-link")
		if err := os.Symlink(realExtRoot, linkExtRoot); err != nil {
			t.Fatal(err)
		}

		// 启动期已存在名为 data 的合法外部扩展及其深层子目录 data/sub
		dataExtDir := filepath.Join(realExtRoot, "data")
		dataSubDir := filepath.Join(dataExtDir, "sub")
		if err := os.MkdirAll(dataSubDir, 0o755); err != nil {
			t.Fatal(err)
		}

		w, err := NewWatcher(baseDir, linkExtRoot)
		if err != nil {
			t.Fatal(err)
		}
		w.Start()
		defer w.Stop()

		// 1) 名为 data 的合法外部扩展在启动期即已监控
		dataMeta := filepath.Join(dataExtDir, "meta.yaml")
		if err := os.WriteFile(dataMeta, []byte("name: data\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		waitForEventPath := func(target string, timeout time.Duration) bool {
			deadline := time.After(timeout)
			for {
				select {
				case batch := <-w.Events():
					for _, ev := range batch {
						if ev.Path == target {
							return true
						}
					}
				case <-deadline:
					return false
				}
			}
		}
		if !waitForEventPath(dataMeta, 3*time.Second) {
			t.Fatalf("expected event for data-named external extension %s", dataMeta)
		}

		// 2) data/sub (深度 >=2) 不应被监听
		deepFile := filepath.Join(dataSubDir, "noise.txt")
		if err := os.WriteFile(deepFile, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if waitForEventPath(deepFile, 800*time.Millisecond) {
			t.Fatalf("unexpected event for depth>=2 file %s", deepFile)
		}

		// 3) 符号链接外部 extRoot 下运行期新建子目录并写 meta.yml 应收到事件
		newExt := filepath.Join(linkExtRoot, "dyn-ext")
		if err := os.Mkdir(newExt, 0o755); err != nil {
			t.Fatal(err)
		}
		realDynDir := filepath.Join(realExtRoot, "dyn-ext")
		_ = waitForEventPath(realDynDir, 3*time.Second)
		time.Sleep(600 * time.Millisecond)

		metaYml := filepath.Join(realDynDir, "meta.yml")
		if err := os.WriteFile(metaYml, []byte("name: dyn-ext\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if !waitForEventPath(metaYml, 3*time.Second) {
			t.Fatalf("expected event for meta.yml in new child under symlinked extRoot: %s", metaYml)
		}

		// 4) 隐藏目录 .staging 不应被 watch
		stagingDir := filepath.Join(realExtRoot, ".staging")
		if err := os.Mkdir(stagingDir, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = waitForEventPath(stagingDir, 1500*time.Millisecond)
		stagingFile := filepath.Join(stagingDir, "meta.yaml")
		if err := os.WriteFile(stagingFile, []byte("name: hidden\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if waitForEventPath(stagingFile, 800*time.Millisecond) {
			t.Fatalf("unexpected event inside hidden dir %s", stagingFile)
		}

		// 5) 指向 extRoot 外部的符号链接子目录必须被边界校验拦截
		escapeLink := filepath.Join(realExtRoot, "escape-ext")
		if err := os.Symlink(outsideDir, escapeLink); err != nil {
			t.Fatal(err)
		}
		_ = waitForEventPath(escapeLink, 1500*time.Millisecond)
		outsideFile := filepath.Join(outsideDir, "meta.yaml")
		if err := os.WriteFile(outsideFile, []byte("name: escape\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if waitForEventPath(outsideFile, 800*time.Millisecond) {
			t.Fatalf("escape symlink target %s must not be watched", outsideFile)
		}
	})

	t.Run("matchWatchRoot_longest_prefix_protects_baseDir_under_parent_extRoot", func(t *testing.T) {
		parentDir := t.TempDir()
		baseDir := filepath.Join(parentDir, "supd")
		svcDir := filepath.Join(baseDir, "services", "web")
		if err := os.MkdirAll(svcDir, 0o755); err != nil {
			t.Fatal(err)
		}
		w := &Watcher{
			baseDir:        baseDir,
			extensionRoots: []string{parentDir},
		}
		matched, isExt, ok := w.matchWatchRoot(svcDir)
		if !ok || isExt || matched != baseDir {
			t.Fatalf("matchWatchRoot(%q) = (%q, isExt=%v, ok=%v), want (%q, false, true)", svcDir, matched, isExt, ok, baseDir)
		}
		if !w.shouldWatchDir(svcDir) {
			t.Fatalf("expected baseDir service dir %q to remain watched when parentDir is an extRoot", svcDir)
		}
	})

	t.Run("matchWatchRoot_equal_length_baseDir_tie_break", func(t *testing.T) {
		baseDir := t.TempDir()
		svcDir := filepath.Join(baseDir, "services", "web")
		if err := os.MkdirAll(svcDir, 0o755); err != nil {
			t.Fatal(err)
		}
		w := &Watcher{
			baseDir:        baseDir,
			extensionRoots: []string{baseDir},
		}
		matched, isExt, ok := w.matchWatchRoot(svcDir)
		if !ok || isExt || matched != baseDir {
			t.Fatalf("matchWatchRoot(%q) = (%q, isExt=%v, ok=%v), want (%q, false, true)", svcDir, matched, isExt, ok, baseDir)
		}
		if !w.shouldWatchDir(svcDir) {
			t.Fatalf("expected baseDir service dir %q to remain watched when extension_dirs equals baseDir", svcDir)
		}
	})

	t.Run("symlinked_default_extensions_dir_external_target", func(t *testing.T) {
		for _, mode := range []string{"explicit_external_root", "default_extensions_dir"} {
			t.Run(mode, func(t *testing.T) {
				baseDir := t.TempDir()
				extTarget := t.TempDir()
				existingExt := filepath.Join(extTarget, "existing-ext")
				if err := os.MkdirAll(existingExt, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(extTarget, filepath.Join(baseDir, "extensions")); err != nil {
					t.Fatal(err)
				}

				var (
					w   *Watcher
					err error
				)
				if mode == "explicit_external_root" {
					w, err = NewWatcher(baseDir, extTarget)
				} else {
					w, err = NewWatcher(baseDir)
				}
				if err != nil {
					t.Fatal(err)
				}
				w.Start()
				defer w.Stop()

				waitForPath := func(target string, timeout time.Duration) bool {
					deadline := time.After(timeout)
					for {
						select {
						case batch := <-w.Events():
							for _, ev := range batch {
								if ev.Path == target {
									return true
								}
							}
						case <-deadline:
							return false
						}
					}
				}

				// 启动期已有扩展目录修改 meta.yaml 应触发事件
				existingMeta := filepath.Join(existingExt, "meta.yaml")
				if err := os.WriteFile(existingMeta, []byte("name: existing-ext\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if !waitForPath(existingMeta, 3*time.Second) {
					t.Fatalf("%s: expected startup watch event for %s", mode, existingMeta)
				}

				// 运行期新建扩展目录并写入 meta.yml 应触发事件
				dynExt := filepath.Join(extTarget, "dyn-ext")
				if err := os.Mkdir(dynExt, 0o755); err != nil {
					t.Fatal(err)
				}
				_ = waitForPath(dynExt, 3*time.Second)
				time.Sleep(600 * time.Millisecond)

				dynMeta := filepath.Join(dynExt, "meta.yml")
				if err := os.WriteFile(dynMeta, []byte("name: dyn-ext\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if !waitForPath(dynMeta, 3*time.Second) {
					t.Fatalf("%s: expected runtime watch event for %s", mode, dynMeta)
				}
			})
		}
	})
}
