package watch

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/supdorg/supd/internal/config"
)

// DefaultDebounceInterval fsnotify 事件防抖间隔
// REQ-2.4.2: 数值锁定 500ms
const DefaultDebounceInterval = 500 * time.Millisecond

// REQ-F-026: fsnotify 监听器，监听 /etc/supd/ 下所有子目录
// 防抖500ms，按文件路径去重，原子写关注 rename 事件
type Watcher struct {
	fswatcher      *fsnotify.Watcher // fsnotify 实例
	debouncer      *Debouncer        // 500ms 防抖器
	baseDir        string            // 默认工作目录
	extensionRoots []string          // 已解析的全局扩展目录
	done           chan struct{}     // 停止信号
	stopOnce       sync.Once         // A-08-001: 保护 Stop 仅执行一次，避免重复 close panic

	// A-08-001 修复：运行时 fd 耗尽检测
	// 连续 addWatch 失败计数，超过阈值时发出警告（疑似 fd 耗尽）
	// 成功添加监控时计数清零
	consecutiveAddFailures int
	addFailMu              sync.Mutex
	disabled               atomic.Bool
	disableMu              sync.RWMutex
	disableReason          string
	onDisable              func(reason string) // A-08-2: 禁用时回调（用于发布 system_resource_warning 事件）
	// disableCh 在 disable() 时关闭，通知 forwardEvents goroutine 退出。
	// 不能复用 done（done 由 Stop 经 stopOnce 关闭，重复 close 会 panic）。
	// disable() 已有 CAS 守卫保证只执行一次，故 disableCh 也只会被关闭一次。
	disableCh chan struct{}
}

// A-08-001 修复：连续 addWatch 失败阈值
// 超过此阈值时判定为疑似 fd 耗尽（EMFILE/ENFILE），发出 slog.Warn
// 阈值选取依据：正常情况下 addWatch 不应连续失败，5 次连续失败几乎可以确认是系统级资源问题
const consecutiveAddFailureThreshold = 5

// NewWatcher 创建 fsnotify 监听器
// REQ-F-026: baseDir 为 supd 基础目录（如 /etc/supd/），
// 递归添加 baseDir 下所有子目录到监控，防抖间隔 500ms
func NewWatcher(baseDir string, extensionDirs ...string) (*Watcher, error) {
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("REQ-F-026: create fsnotify watcher: %w", err)
	}

	// REQ-F-026: 防抖间隔 500ms（数值锁定）
	debouncer := NewDebouncer(DefaultDebounceInterval)
	if len(extensionDirs) == 0 {
		extensionDirs = []string{"extensions/"}
	}
	extensionRoots := make([]string, 0, len(extensionDirs))
	for _, dir := range extensionDirs {
		if dir != "" {
			extensionRoots = append(extensionRoots, config.ResolvePath(baseDir, dir))
		}
	}

	w := &Watcher{
		fswatcher:      fsw,
		debouncer:      debouncer,
		baseDir:        baseDir,
		extensionRoots: extensionRoots,
		done:           make(chan struct{}),
		disableCh:      make(chan struct{}),
	}

	// REQ-F-026: 初始目录监控必须完整建立，否则拒绝启动。
	if err := w.walkAndWatch(); err != nil {
		_ = fsw.Close()
		return nil, err
	}

	return w, nil
}

// Start 启动监控
// REQ-F-026: 启动 debouncer 和事件转发 goroutine
func (w *Watcher) Start() {
	w.debouncer.Start()
	go w.forwardEvents()
}

// Stop 停止监控
// REQ-F-026: 关闭 fsnotify.Watcher，停止 debouncer
// A-08-001: 使用 sync.Once 保护，避免重复调用导致 close panic
func (w *Watcher) Stop() {
	w.stopOnce.Do(func() {
		close(w.done)
		w.fswatcher.Close()
		w.debouncer.Stop()
	})
}

// Events 获取去重后的事件批次通道
// REQ-F-026: 返回 debouncer 的去重事件批次
func (w *Watcher) Events() <-chan []ChangeEvent {
	return w.debouncer.Events()
}

// Enabled 返回运行期热重载是否可用。
func (w *Watcher) Enabled() bool {
	return w != nil && !w.disabled.Load()
}

// Reason 返回 watcher 被禁用的原因。
func (w *Watcher) Reason() string {
	if w == nil {
		return "watcher unavailable"
	}
	w.disableMu.RLock()
	defer w.disableMu.RUnlock()
	return w.disableReason
}

// SetOnDisable 设置 watcher 被禁用（如 inotify/FD 耗尽）时的通知回调（A-08-2）。
func (w *Watcher) SetOnDisable(fn func(reason string)) {
	w.disableMu.Lock()
	w.onDisable = fn
	w.disableMu.Unlock()
}

func (w *Watcher) disable(reason string) {
	if !w.disabled.CompareAndSwap(false, true) {
		return
	}
	w.disableMu.Lock()
	w.disableReason = reason
	cb := w.onDisable
	w.disableMu.Unlock()
	slog.Error("watcher disabled; automatic reload is unavailable", "reason", reason)
	// 关闭 disableCh 通知 forwardEvents goroutine 退出。
	// 若不退出，forwardEvents 会继续向已停止的 debouncer.Push 写入，
	// 当 debouncer 的 events 通道（容量 64）填满后 goroutine 永久阻塞 → 泄漏。
	close(w.disableCh)
	w.debouncer.Stop()
	// WP4-EX-2: 关闭 fsnotify 实例释放 inotify FD
	if w.fswatcher != nil {
		_ = w.fswatcher.Close()
	}
	if cb != nil {
		cb(reason)
	}
}

// forwardEvents 事件转发 goroutine
// REQ-F-026: fsnotify events → ChangeEvent → debouncer.Push()
// fsnotify 事件映射：Create→"create", Write→"write", Rename→"rename", Remove→"remove"
// 新建子目录时自动添加监控
func (w *Watcher) forwardEvents() {
	for {
		select {
		case <-w.done:
			return

		case <-w.disableCh:
			// watcher 运行期被禁用（fsnotify 错误或 addWatch 失败），退出转发 goroutine。
			// disable() 已停止 debouncer，继续转发只会向已关闭的 debouncer 堆积事件。
			return

		case event, ok := <-w.fswatcher.Events:
			if !ok {
				return
			}
			if w.disabled.Load() {
				// 防御：disable 与收到事件可能并发，已禁用时不再向 debouncer 推送。
				return
			}
			if strings.HasPrefix(filepath.Base(event.Name), ".supd-tmp-") {
				continue
			}
			ce := ChangeEvent{
				Path:      event.Name,
				Timestamp: time.Now(),
			}

			// REQ-F-026: fsnotify 事件映射
			switch {
			case event.Has(fsnotify.Create):
				ce.Operation = "create"
				// REQ-F-026: 新建子目录时自动添加监控
				w.handleNewDir(event.Name)
			case event.Has(fsnotify.Write):
				ce.Operation = "write"
			case event.Has(fsnotify.Rename):
				// REQ-F-026: 原子写关注 rename 事件
				ce.Operation = "rename"
			case event.Has(fsnotify.Remove):
				// REQ-F-026: 删除事件不报错，服务/扩展目录被删→卸载该服务/扩展
				ce.Operation = "remove"
			default:
				continue
			}

			w.debouncer.Push(ce)

		case err, ok := <-w.fswatcher.Errors:
			if !ok {
				return
			}
			w.disable(fmt.Sprintf("fsnotify runtime error: %v", err))
			return
		}
	}
}

// handleNewDir 检查新建路径是否为目录，如果是则按其归属的监听根递归添加监控（A-08-01）。
// REQ-F-026: 新建子目录时自动添加监控（仅白名单目录）
func (w *Watcher) handleNewDir(path string) {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return
	}
	matchedRoot, isExtRoot, ok := w.matchWatchRoot(path)
	if !ok {
		return
	}
	var shouldWatch, skipDir func(string) bool
	if isExtRoot {
		shouldWatch = func(p string) bool { return shouldWatchExtRootDir(matchedRoot, p) }
		skipDir = func(p string) bool { return shouldSkipExtRootDir(matchedRoot, p) }
	} else {
		shouldWatch = func(p string) bool { return shouldWatchDir(matchedRoot, p) }
		skipDir = func(p string) bool { return shouldSkipDir(matchedRoot, p) }
	}
	// 白名单过滤：只监控配置目录
	if !shouldWatch(path) {
		return
	}
	// 递归添加该目录及其子目录（支持 symlink 目录递归监听 + visited 防环 + 根边界校验 + skipDir 剪枝）
	visited := make(map[string]struct{})
	if err := w.walkDirRecursive(path, matchedRoot, path, shouldWatch, skipDir, visited); err != nil {
		slog.Warn("walk new dir failed", "path", path, "err", err)
	}
}

// walkDirRecursive 递归遍历目录及目录符号链接，执行 visited realpath 防环、root 边界校验与 skipDir 剪枝。
func (w *Watcher) walkDirRecursive(logicalDir, root, startDir string, shouldWatch, skipDir func(string) bool, visited map[string]struct{}) error {
	realDir := logicalDir
	if resolved, err := filepath.EvalSymlinks(logicalDir); err == nil && resolved != "" {
		realDir = resolved
	}
	if root != "" {
		realRoot := root
		if rr, err := filepath.EvalSymlinks(root); err == nil && rr != "" {
			realRoot = rr
		}
		rel, err := filepath.Rel(realRoot, realDir)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil
		}
	}
	if _, seen := visited[realDir]; seen {
		return nil
	}
	visited[realDir] = struct{}{}

	if logicalDir != startDir && skipDir != nil && skipDir(logicalDir) {
		return nil
	}
	if shouldWatch(logicalDir) {
		if err := w.addWatch(realDir); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				slog.Debug("ignore transient vanished dir during watch add", "path", realDir, "err", err)
				return nil
			}
			if errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) || errors.Is(err, syscall.ENOSPC) {
				w.disable(err.Error())
				return err
			}
			slog.Warn("non-fatal addWatch failure for dir, continuing", "path", realDir, "err", err)
			return nil
		}
	}

	entries, err := os.ReadDir(realDir)
	if err != nil {
		slog.Warn("read dir error during watch init", "path", realDir, "err", err)
		return nil
	}
	for _, entry := range entries {
		childLogical := filepath.Join(logicalDir, entry.Name())
		if entry.IsDir() {
			if err := w.walkDirRecursive(childLogical, root, startDir, shouldWatch, skipDir, visited); err != nil {
				return err
			}
		} else if entry.Type()&os.ModeSymlink != 0 {
			childReal, symErr := filepath.EvalSymlinks(childLogical)
			if symErr != nil {
				continue
			}
			info, stErr := os.Stat(childReal)
			if stErr != nil || !info.IsDir() {
				continue
			}
			if err := w.walkDirRecursive(childLogical, root, startDir, shouldWatch, skipDir, visited); err != nil {
				return err
			}
		}
	}
	return nil
}

// addWatch 添加监控路径，记录错误不 panic
// REQ-F-026: 监听 /etc/supd/ 下所有子目录
//
// A-08-001 修复：运行时 fd 耗尽检测
// 通过追踪连续 addWatch 失败次数，识别运行时 fd 耗尽（EMFILE/ENFILE）
// 超过阈值时发出 slog.Warn，提示用户检查系统 inotify/max_user_watches 或 fd ulimit
// 注意：此处不切换到 FallbackWatcher 模式（已监控的目录仍生效），仅发出警告
func (w *Watcher) addWatch(path string) error {
	if err := w.fswatcher.Add(path); err != nil {
		// REQ-F-026: 添加监控失败不 panic，通过 slog 统一记录结构化日志（O-03-001 修复）
		slog.Warn("add fsnotify watch failed", "path", path, "error", err)

		// A-08-001: 连续失败计数 + 阈值检测
		w.addFailMu.Lock()
		w.consecutiveAddFailures++
		count := w.consecutiveAddFailures
		w.addFailMu.Unlock()

		if count == consecutiveAddFailureThreshold {
			// 仅在首次达到阈值时发出警告，避免日志刷屏
			// 后续仍会继续尝试 addWatch（已有 watcher 实例仍在工作）
			slog.Warn("consecutive addWatch failures reached threshold, possible fd exhaustion",
				"threshold", consecutiveAddFailureThreshold,
				"hint", "check /proc/sys/fs/inotify/max_user_watches and ulimit -n",
				"last_error", err)
		}
		return fmt.Errorf("add watch %s: %w", path, err)
	}

	// 成功添加监控，清零连续失败计数
	w.addFailMu.Lock()
	w.consecutiveAddFailures = 0
	w.addFailMu.Unlock()
	return nil
}

// walkAndWatch 递归添加 baseDir 与自定义 extension_dirs 下白名单子目录到监控
// REQ-F-026: 监听 /etc/supd/ 下配置文件目录
func (w *Watcher) walkAndWatch() error {
	if err := w.walkRoot(
		w.baseDir,
		func(path string) bool { return shouldWatchDir(w.baseDir, path) },
		func(path string) bool { return shouldSkipDir(w.baseDir, path) },
	); err != nil {
		return err
	}
	for _, root := range w.extensionRoots {
		if w.isDefaultExtRoot(root) {
			continue
		}
		if _, err := os.Stat(root); os.IsNotExist(err) {
			continue
		}
		extRoot := root
		if err := w.walkRoot(
			extRoot,
			func(path string) bool { return shouldWatchExtRootDir(extRoot, path) },
			func(path string) bool { return shouldSkipExtRootDir(extRoot, path) },
		); err != nil {
			return err
		}
	}
	return nil
}

func (w *Watcher) walkRoot(root string, shouldWatch, skipDir func(string) bool) error {
	// A-08-1 修复：统一走带 realpath visited 防环、边界校验与 symlink 子目录递归的 walkDirRecursive
	visited := make(map[string]struct{})
	if err := w.walkDirRecursive(root, root, root, shouldWatch, skipDir, visited); err != nil {
		return fmt.Errorf("initialize watcher for %s: %w", root, err)
	}
	return nil
}

// shouldSkipDir 判断目录是否应该跳过遍历
// 用于性能优化，避免遍历运行时数据目录（如 data/bin/logs 等）
// 注意：返回 true 表示跳过该目录及其所有子目录
func shouldSkipDir(baseDir, path string) bool {
	if path == baseDir {
		return false
	}
	base := filepath.Base(path)
	// 跳过隐藏目录（.supd, .git 等）
	if strings.HasPrefix(base, ".") {
		return true
	}
	// 跳过已知运行时数据目录（A-08-1：豁免实体目录本身，避免误伤名为 data/logs/bin 等的合法服务/扩展/系统）
	if rel, err := filepath.Rel(baseDir, path); err == nil {
		parts := strings.Split(rel, string(filepath.Separator))
		// 严格跳过 systems/<name>/rootfs 整个子树，防止数千个发行版目录耗尽 inotify watch
		if len(parts) >= 3 && parts[0] == "systems" && parts[2] == "rootfs" {
			return true
		}
		// 实体目录白名单层级：services/<name>、extensions/<name>、systems/<name>、services/<svc>/extensions/<name>
		isEntityDir := (len(parts) == 2 && (parts[0] == "services" || parts[0] == "extensions" || parts[0] == "systems")) ||
			(len(parts) == 4 && parts[0] == "services" && parts[2] == "extensions")
		if isEntityDir {
			return false
		}
	}
	switch base {
	case "data", "bin", "logs", "history", "cache", "tmp", "temp", "run", "script_tmp":
		return true
	}
	return false
}

func pathCandidates(root string) []string {
	clean := filepath.Clean(root)
	out := []string{clean}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != "" {
		resolvedClean := filepath.Clean(resolved)
		if resolvedClean != clean {
			out = append(out, resolvedClean)
		}
	}
	return out
}

func isPathUnderRoot(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// shouldWatchExtRootDir 判断自定义 extension_dirs 根或其一级非隐藏扩展子目录是否应被监控（A-08-01）。
func shouldWatchExtRootDir(root, path string) bool {
	cleanPath := filepath.Clean(path)
	for _, cand := range pathCandidates(root) {
		rel, err := filepath.Rel(cand, cleanPath)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if rel == "." {
			return true
		}
		parts := strings.Split(rel, string(filepath.Separator))
		if len(parts) == 1 && !strings.HasPrefix(parts[0], ".") {
			return true
		}
	}
	return false
}

// shouldSkipExtRootDir 判断自定义 extension_dirs 下目录是否应跳过遍历（A-08-01）：
// 仅跳过一级隐藏目录与深度 >= 2 的内部子目录，绝不误伤名为 data/logs/bin 的合法扩展。
func shouldSkipExtRootDir(extRoot, path string) bool {
	cleanPath := filepath.Clean(path)
	for _, cand := range pathCandidates(extRoot) {
		rel, err := filepath.Rel(cand, cleanPath)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if rel == "." {
			return false
		}
		parts := strings.Split(rel, string(filepath.Separator))
		if len(parts) == 1 {
			return strings.HasPrefix(parts[0], ".")
		}
		return true
	}
	return true
}

// isDefaultExtRoot 判断给定扩展目录是否已被 walkRoot(w.baseDir) 实际覆盖。
// 仅当默认目录 <baseDir>/extensions 的规范真实路径严格等于 filepath.Join(realBaseDir, "extensions")
// （未被软链重定向至外部或 baseDir 内其他目录）且 root 亦指向该目录时返回 true；
// 若 <baseDir>/extensions 是指向外部目录的符号链接，walkRoot(w.baseDir) 因越界跳过，此处必须返回 false
// 以交由 extensionRoots 独立建立启动期与运行期监听。
func (w *Watcher) isDefaultExtRoot(root string) bool {
	realBase := filepath.Clean(w.baseDir)
	if rb, err := filepath.EvalSymlinks(realBase); err == nil && rb != "" {
		realBase = filepath.Clean(rb)
	}
	canonicalDefault := filepath.Join(realBase, "extensions")

	defaultExt := filepath.Clean(filepath.Join(w.baseDir, "extensions"))
	realDefault := defaultExt
	if rd, err := filepath.EvalSymlinks(defaultExt); err == nil && rd != "" {
		realDefault = filepath.Clean(rd)
	}
	if realDefault != canonicalDefault {
		return false
	}

	cleanRoot := filepath.Clean(root)
	if cleanRoot == defaultExt || cleanRoot == canonicalDefault {
		return true
	}
	if rr, err := filepath.EvalSymlinks(cleanRoot); err == nil && filepath.Clean(rr) == canonicalDefault {
		return true
	}
	return false
}

// matchWatchRoot 按全局最长路径前缀匹配 path 归属的监听根（先匹配 baseDir 再匹配自定义 extension_dirs，
// 确保 extension_dirs 误配为 "." 或 baseDir 父目录时不遮蔽 baseDir/services 等目录，而真正的子目录扩展根长度严格更长仍优先命中），
// 同时支持 root / baseDir 为符号链接时的真实路径归一（A-08-01）。
func (w *Watcher) matchWatchRoot(path string) (matchedRoot string, isExtRoot bool, ok bool) {
	cleanPath := filepath.Clean(path)
	bestLen := -1
	for _, cand := range pathCandidates(w.baseDir) {
		if isPathUnderRoot(cand, cleanPath) && len(cand) > bestLen {
			bestLen = len(cand)
			matchedRoot = cand
			isExtRoot = false
			ok = true
		}
	}
	for _, root := range w.extensionRoots {
		if w.isDefaultExtRoot(root) {
			continue
		}
		for _, cand := range pathCandidates(root) {
			if isPathUnderRoot(cand, cleanPath) && len(cand) > bestLen {
				bestLen = len(cand)
				matchedRoot = cand
				isExtRoot = true
				ok = true
			}
		}
	}
	return matchedRoot, isExtRoot, ok
}

func (w *Watcher) shouldWatchDir(path string) bool {
	matchedRoot, isExtRoot, ok := w.matchWatchRoot(path)
	if !ok {
		return false
	}
	if isExtRoot {
		return shouldWatchExtRootDir(matchedRoot, path)
	}
	return shouldWatchDir(matchedRoot, path)
}

// shouldWatchDir 判断目录是否应该被监控
// 白名单策略：只监控配置文件（service.yaml/meta.yaml/config.yaml/env.yaml）所在目录、
// 其父目录（容器目录）、以及 env/ 目录
// 这样可以避免监控服务运行时数据目录（如 qbittorrent 的 data/qbittorrent/qBittorrent/config/）
func shouldWatchDir(baseDir, path string) bool {
	// 根目录监控（config.yaml）
	if path == baseDir {
		return true
	}
	// 跳过隐藏目录和运行时数据目录
	if shouldSkipDir(baseDir, path) {
		return false
	}
	// 计算相对路径
	rel, err := filepath.Rel(baseDir, path)
	if err != nil {
		return false
	}
	parts := strings.Split(rel, string(filepath.Separator))
	// 容器目录监控（捕获新服务/扩展/runtime/虚拟系统创建）
	if len(parts) == 1 {
		switch parts[0] {
		case "env", "services", "extensions", "runtimes", "systems":
			return true
		}
	}
	// systems/<name>/ 监控（system.yaml；rootfs/ 已由 shouldSkipDir 彻底跳过）
	if len(parts) == 2 && parts[0] == "systems" {
		return true
	}
	// services/<name>/ 监控（service.yaml, env.yaml）
	if len(parts) == 2 && parts[0] == "services" {
		return true
	}
	// services/<name>/extensions/ 容器目录监控
	if len(parts) == 3 && parts[0] == "services" && parts[2] == "extensions" {
		return true
	}
	// services/<name>/extensions/<ext>/ 监控（meta.yaml）
	if len(parts) == 4 && parts[0] == "services" && parts[2] == "extensions" {
		return true
	}
	// extensions/<name>/ 监控（meta.yaml）
	if len(parts) == 2 && parts[0] == "extensions" {
		return true
	}
	return false
}
