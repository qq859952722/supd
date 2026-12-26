package logging

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// RotatingLogWriter 带轮转功能的日志写入器
// REQ-F-010: 单文件超过 max_size_mb 触发轮转，归档文件超过 max_files 删除最旧
// REQ-C-003: 文件写互斥为唯一允许的 mutex（继承 LogWriter 的 mu）
type RotatingLogWriter struct {
	mu        sync.Mutex
	writer    *LogWriter
	maxSizeMB int
	maxFiles  int
	dirPath   string
	// G-01-2 修复：内存计数器累计已写字节数，避免每条日志 os.Stat syscall
	// 每 1MB 校准一次（防止计数器漂移），轮转后归零
	currentSize int64
	// G-01-001: 磁盘满降级内存缓冲（REQ-E-008: 磁盘满→内存缓冲1000行）
	// 写入失败时降级到内存缓冲，写入成功后尝试 flush 缓冲内容
	diskBuffer    *DiskFullBuffer
	lastWarnTime  time.Time
	currentPath   string
	flushInterval time.Duration
	stopCh        chan struct{}
	flushDone     chan struct{}
	flushReqCh    chan struct{}
	hookMu        sync.RWMutex
	onFlushed     func()
	hasWaiters    func() bool
	stopOnce      sync.Once
	closed        bool
}

func (r *RotatingLogWriter) setFlushHooks(onFlushed func(), hasWaiters func() bool) {
	r.hookMu.Lock()
	r.onFlushed = onFlushed
	r.hasWaiters = hasWaiters
	r.hookMu.Unlock()
}

func (r *RotatingLogWriter) notifyFlushed() {
	r.hookMu.RLock()
	fn := r.onFlushed
	r.hookMu.RUnlock()
	if fn != nil {
		fn()
	}
}

func (r *RotatingLogWriter) requestFlushIfWaited() {
	if r.flushReqCh == nil {
		return
	}
	r.hookMu.RLock()
	hw := r.hasWaiters
	r.hookMu.RUnlock()
	if hw == nil || !hw() {
		return
	}
	select {
	case r.flushReqCh <- struct{}{}:
	default:
	}
}

// Dropped 返回因磁盘满内存缓冲溢出而丢弃的日志行数（G-01-02）。
func (r *RotatingLogWriter) Dropped() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.diskBuffer == nil {
		return 0
	}
	return r.diskBuffer.Dropped()
}

// NewRotatingLogWriter 创建带轮转功能的日志写入器
// REQ-F-010: max_size_mb 默认 10，max_files 默认 5（0 自动应用默认值）
func NewRotatingLogWriter(path string, maxSizeMB, maxFiles int) (*RotatingLogWriter, error) {
	return newRotatingLogWriterWithInterval(path, maxSizeMB, maxFiles, 5*time.Second)
}

func newRotatingLogWriterWithInterval(path string, maxSizeMB, maxFiles int, flushInterval time.Duration) (*RotatingLogWriter, error) {
	// 应用默认值（与 config.validateLogging 一致）
	if maxSizeMB <= 0 {
		maxSizeMB = 10
	}
	if maxFiles <= 0 {
		maxFiles = 5
	}
	if flushInterval <= 0 {
		flushInterval = 5 * time.Second
	}

	dirPath := filepath.Dir(path)

	r := &RotatingLogWriter{
		maxSizeMB:     maxSizeMB,
		maxFiles:      maxFiles,
		dirPath:       dirPath,
		diskBuffer:    NewDiskFullBuffer(), // G-01-001: 初始化磁盘满降级缓冲
		currentPath:   path,
		flushInterval: flushInterval,
		stopCh:        make(chan struct{}),
		flushDone:     make(chan struct{}),
		flushReqCh:    make(chan struct{}, 1),
	}

	writer, err := r.openWriter(path)
	if err != nil {
		return nil, err
	}
	r.writer = writer

	// G-01-2 修复：初始化时获取当前文件大小作为基线
	if info, err := os.Stat(path); err == nil {
		r.currentSize = info.Size()
	}

	// B-04-001 根治：后台刷盘循环由 RotatingLogWriter 独占持有（r.mu 恒为外层锁），
	// 底层 LogWriter 采用 noLoop 模式且无反向回调，从结构上消除 AB-BA 死锁。
	go r.flushLoop()

	return r, nil
}

// openWriter 创建无独立后台协程的底层 LogWriter，由 RotatingLogWriter.flushLoop 统一驱动刷盘。
func (r *RotatingLogWriter) openWriter(path string) (*LogWriter, error) {
	return newLogWriterNoLoop(path)
}

func (r *RotatingLogWriter) stopFlushLoop() {
	r.stopOnce.Do(func() {
		close(r.stopCh)
		<-r.flushDone
	})
}

// flushLoop 定期持 r.mu 刷盘：失败时转存未落盘行至 diskBuffer，成功后按序排空静默恢复缓冲。
func (r *RotatingLogWriter) flushLoop() {
	defer close(r.flushDone)
	ticker := time.NewTicker(r.flushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			r.flushOnce()
		case <-r.flushReqCh:
			// 有长轮询等待者时 50ms 合并防抖刷盘（G-02-01）
			timer := time.NewTimer(50 * time.Millisecond)
			select {
			case <-timer.C:
			case <-r.stopCh:
				timer.Stop()
				return
			}
			r.flushOnce()
		case <-r.stopCh:
			return
		}
	}
}

// bufferFailedBytesLocked 将未落盘的原始字节按行转存至 diskBuffer（须持 r.mu 调用）。
func (r *RotatingLogWriter) bufferFailedBytesLocked(failed []byte) {
	if len(failed) == 0 {
		return
	}
	for _, rawLine := range strings.SplitAfter(string(failed), "\n") {
		if rawLine != "" {
			r.diskBuffer.Add(rawLine)
		}
	}
}

// flushAndBufferLocked 刷新底层 bufio 缓冲；失败时转存未落盘行至 diskBuffer 并限频告警。
func (r *RotatingLogWriter) flushAndBufferLocked() bool {
	if r.writer == nil {
		return false
	}
	failed, err := r.writer.flushWithPending()
	if err != nil {
		r.bufferFailedBytesLocked(failed)
		if time.Since(r.lastWarnTime) >= 30*time.Second {
			r.lastWarnTime = time.Now()
			stderrWarn(fmt.Sprintf("log flush failed (%s), buffered=%d", r.currentPath, r.diskBuffer.Len()), err)
		}
		return false
	}
	return true
}

func (r *RotatingLogWriter) flushOnce() {
	r.mu.Lock()
	if r.closed || r.writer == nil {
		r.mu.Unlock()
		return
	}
	if !r.flushAndBufferLocked() {
		r.mu.Unlock()
		return
	}
	if r.diskBuffer.Len() > 0 {
		if n := r.drainDiskBufferLocked(); n > 0 {
			r.rotateIfNeeded(n)
		}
	}
	r.mu.Unlock()
	r.notifyFlushed()
}

// drainDiskBufferLocked 在持锁状态下尽力将 diskBuffer 按序直写落盘，返回本次写出的字节数。
func (r *RotatingLogWriter) drainDiskBufferLocked() int {
	if r.writer == nil || r.diskBuffer.Len() == 0 {
		return 0
	}
	var pendingFromBuf []byte
	writtenBytes := 0
	r.diskBuffer.FlushChecked(func(s string) error {
		failed, err := r.writer.writeDirect([]byte(s))
		if err != nil {
			if len(failed) > 0 {
				pendingFromBuf = failed
			}
			if time.Since(r.lastWarnTime) >= 30*time.Second {
				r.lastWarnTime = time.Now()
				stderrWarn("disk buffer flush write failed (retained)", err)
			}
			return err
		}
		writtenBytes += len(s)
		return nil
	})
	if len(pendingFromBuf) > 0 {
		r.bufferFailedBytesLocked(pendingFromBuf)
	}
	return writtenBytes
}

// Write 写入日志行，写入后检查文件大小，超过 maxSizeMB 触发轮转
// REQ-F-010: 单文件超过 max_size_mb 触发轮转
// G-01-2 修复：用内存计数器替代每条日志 os.Stat，校准阈值 1MB
// G-01-001: 写入失败降级到内存缓冲（REQ-E-008），写入成功后 flush 缓冲
func (r *RotatingLogWriter) Write(line []byte) (int, error) {
	var autoFlushed bool
	r.mu.Lock()

	if r.closed {
		r.mu.Unlock()
		return 0, nil
	}

	if r.writer == nil {
		// G-EX-01 修复：轮转重开失败后尝试恢复打开，避免保留已关闭 writer 静默吞数据
		if w, err := r.openWriter(r.currentPath); err == nil {
			r.writer = w
		} else {
			r.diskBuffer.Add(string(line))
			if time.Since(r.lastWarnTime) >= 30*time.Second {
				r.lastWarnTime = time.Now()
				stderrWarn(fmt.Sprintf("log writer unavailable after rotate, buffered=%d dropped=%d", r.diskBuffer.Len(), r.diskBuffer.Dropped()), err)
			}
			r.mu.Unlock()
			return 0, nil
		}
	}

	// G-01-01: 若缓冲中已有待落盘行（说明此前发生过写/刷盘失败），先直写底层文件尝试恢复，
	// 严禁先写入 bufio 造成顺序错乱或把“入缓冲”误判为“已落盘”。
	if r.diskBuffer.Len() > 0 {
		if drainedBytes := r.drainDiskBufferLocked(); drainedBytes > 0 {
			r.rotateIfNeeded(drainedBytes)
			autoFlushed = true
		}
		if r.diskBuffer.Len() > 0 {
			// 磁盘仍不可写：当前行直接入缓冲，保持时间顺序且保留最近 1000 行
			r.diskBuffer.Add(string(line))
			r.mu.Unlock()
			return 0, nil
		}
		if r.writer == nil {
			r.diskBuffer.Add(string(line))
			r.mu.Unlock()
			return 0, nil
		}
	}

	n, failedPending, err := r.writer.writeWithPending(line)
	if err != nil {
		// G-01-001 / G-01-01 / G-01-02: 写入或自动刷盘失败（可能磁盘满），先补存未落盘历史缓冲，再存当前行
		r.bufferFailedBytesLocked(failedPending)
		r.diskBuffer.Add(string(line))
		if time.Since(r.lastWarnTime) >= 30*time.Second {
			r.lastWarnTime = time.Now()
			stderrWarn(fmt.Sprintf("log write failed (%s), buffered=%d dropped=%d", r.currentPath, r.diskBuffer.Len(), r.diskBuffer.Dropped()), err)
		}
		r.mu.Unlock()
		return 0, nil
	}

	if r.writer.buf.Buffered() == 0 {
		autoFlushed = true
	}
	r.rotateIfNeeded(n)
	r.mu.Unlock()

	if autoFlushed {
		r.notifyFlushed()
	} else {
		r.requestFlushIfWaited()
	}

	return n, nil
}

// SetRotation 并发安全更新轮转参数（<=0 自动恢复默认值 10/5，消除删配额后粘滞）。
func (r *RotatingLogWriter) SetRotation(maxSizeMB, maxFiles int) {
	ms, mf := normalizeRotation(maxSizeMB, maxFiles)
	r.mu.Lock()
	r.maxSizeMB = ms
	r.maxFiles = mf
	r.mu.Unlock()
}

// Close 关闭日志写入器（加锁并判空，防止轮转失败后二次 Close panic；关闭前尽力排空磁盘满缓冲）
func (r *RotatingLogWriter) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	r.mu.Unlock()

	// 先在锁外停止后台 flushLoop（r.mu 恒为外层锁，无死锁），确保在途刷盘完成再统一排空。
	r.stopFlushLoop()

	r.mu.Lock()
	var bufErr error
	if r.writer != nil {
		r.drainDiskBufferLocked()
	}
	if rem := r.diskBuffer.Len(); rem > 0 {
		bufErr = fmt.Errorf("log close (%s): %d buffered lines not flushed to disk (dropped=%d)", r.currentPath, rem, r.diskBuffer.Dropped())
		stderrWarn("disk buffer still non-empty on close", bufErr)
	}
	if r.writer == nil {
		r.mu.Unlock()
		return bufErr
	}
	closeErr := r.writer.Close()
	r.writer = nil
	r.mu.Unlock()
	r.notifyFlushed()
	return errors.Join(bufErr, closeErr)
}

// Path 返回当前日志文件路径
func (r *RotatingLogWriter) Path() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.writer != nil {
		return r.writer.Path()
	}
	return r.currentPath
}

// rotateIfNeeded 检查文件大小，超过 maxSizeMB 触发轮转
// REQ-F-010: 单文件超过 max_size_mb 触发轮转
// G-01-2 修复：优先用内存计数器判断；每 1MB 校准一次防止漂移
// bytesWritten=0 时强制 os.Stat 校准（降级路径使用）
func (r *RotatingLogWriter) rotateIfNeeded(bytesWritten int) {
	maxBytes := int64(r.maxSizeMB) * 1024 * 1024

	// 降级路径（disk_check.go 调用，bytesWritten=0）：直接 os.Stat
	if bytesWritten == 0 {
		info, err := os.Stat(r.writer.Path())
		if err != nil {
			return
		}
		r.currentSize = info.Size()
		if info.Size() >= maxBytes {
			r.rotate()
		}
		return
	}

	// 主路径：内存计数器累加
	r.currentSize += int64(bytesWritten)

	// 快速路径：计数器未达阈值，无需 os.Stat
	if r.currentSize < maxBytes {
		// 每 1MB 校准一次计数器，防止 O_APPEND 模式下其他写入者导致漂移
		// 用当前写之前的值判断是否跨越 1MB 边界
		prevSize := r.currentSize - int64(bytesWritten)
		if prevSize/int64(1024*1024) != r.currentSize/int64(1024*1024) {
			if info, err := os.Stat(r.writer.Path()); err == nil {
				r.currentSize = info.Size()
			}
		}
		return
	}

	// 慢速路径：计数器达阈值，os.Stat 校准确认后触发轮转
	info, err := os.Stat(r.writer.Path())
	if err != nil {
		return
	}
	if info.Size() >= maxBytes {
		r.rotate()
	} else {
		// 计数器漂移，重置为真实值
		r.currentSize = info.Size()
	}
}

// rotate 执行轮转：重命名 current→@ISO8601.s，同秒冲突追加序号，超过 max_files 删除最旧
// REQ-F-010: current 重命名为 @<ISO8601>.s，归档文件超过 max_files 删除最旧
func (r *RotatingLogWriter) rotate() {
	currentPath := r.writer.Path()

	// 先刷盘并在磁盘满/I/O 错误时将未落盘行统一转存至 diskBuffer，避免 Close() 直接丢弃缓冲。
	r.flushAndBufferLocked()

	// 先关闭当前文件
	// C-01-001 修复：Close 失败记录到 stderr fallback（不阻塞轮转流程，重命名会处理 fd）
	if err := r.writer.Close(); err != nil {
		stderrWarn("rotate: close old writer failed", err)
	}

	// 生成归档文件名（解决同秒冲突）
	archiveName := r.archiveName()
	fullArchivePath := r.resolveConflict(r.dirPath, archiveName)

	// 重命名 current → 归档文件
	if err := os.Rename(currentPath, fullArchivePath); err != nil {
		// 重命名失败，重新打开 current 继续写
		writer, err2 := r.openWriter(currentPath)
		if err2 == nil {
			r.writer = writer
		} else {
			r.writer = nil
		}
		return
	}

	// 创建新的 current 文件
	writer, err := r.openWriter(currentPath)
	if err != nil {
		r.writer = nil
		return
	}
	r.writer = writer
	// G-01-2: 轮转后重置计数器
	r.currentSize = 0

	// 清理超出 max_files 的归档文件
	r.cleanOldArchives(r.dirPath, r.maxFiles)
}

// archiveName 生成归档文件名：@<ISO8601>.s
// REQ-F-010: 归档文件名用 ISO8601 格式，冒号替换为连字符
func (r *RotatingLogWriter) archiveName() string {
	// REQ-F-010: ISO8601 格式，去除冒号用连字符，如 @2026-07-06T15-30-00.s
	ts := time.Now().Format("2006-01-02T15-04-05")
	return fmt.Sprintf("@%s.s", ts)
}

// resolveConflict 解决同秒冲突：同一秒内多次轮转时追加序号
// REQ-F-010: 同秒内多次轮转追加序号，如 @2026-07-06T15-30-00-1.s
func (r *RotatingLogWriter) resolveConflict(dir string, baseName string) string {
	// 基础路径（不带序号）
	basePath := filepath.Join(dir, baseName)

	// 如果基础路径不存在，直接使用
	if _, err := os.Stat(basePath); os.IsNotExist(err) {
		return basePath
	}

	// 同秒冲突：追加序号 -1, -2, ...
	// baseName 格式为 @2026-07-06T15-30-00.s
	// 去掉 .s 后缀，追加 -N，再加回 .s
	ext := filepath.Ext(baseName)  // .s
	nameWithoutExt := strings.TrimSuffix(baseName, ext) // @2026-07-06T15-30-00

	seq := 1
	for {
		conflictPath := filepath.Join(dir, fmt.Sprintf("%s-%d%s", nameWithoutExt, seq, ext))
		if _, err := os.Stat(conflictPath); os.IsNotExist(err) {
			return conflictPath
		}
		seq++
	}
}

// cleanOldArchives 删除超过 maxFiles 的最旧归档文件
// REQ-F-010: 归档文件数超过 max_files 时删除最旧的
func (r *RotatingLogWriter) cleanOldArchives(dir string, maxFiles int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}

	// 筛选归档文件（以 @ 开头，以 .s 结尾）
	var archives []os.DirEntry
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "@") && strings.HasSuffix(name, ".s") {
			archives = append(archives, entry)
		}
	}

	// 如果归档文件数不超过 maxFiles，无需删除
	if len(archives) <= maxFiles {
		return
	}

	// 按名称排序（ISO8601 时间戳字符串排序 = 时间排序，同秒序号也在名称中递增）
	sort.Slice(archives, func(i, j int) bool {
		return archives[i].Name() < archives[j].Name()
	})

	// 删除最旧的文件，直到剩余 maxFiles 个
	toDelete := len(archives) - maxFiles
	for i := 0; i < toDelete; i++ {
		path := filepath.Join(dir, archives[i].Name())
		// C-01-001 修复：删除失败不影响主流程，仅记录到 stderr fallback
		if err := os.Remove(path); err != nil {
			stderrWarn("clean old archive remove failed (ignored)", err)
		}
	}
}

// listArchiveFiles 列出目录中的归档文件（供测试使用）
func listArchiveFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}

	var result []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "@") && strings.HasSuffix(name, ".s") {
			result = append(result, name)
		}
	}

	sort.Strings(result)
	return result
}
