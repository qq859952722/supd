package logging

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// LogWriter 日志文件写入器
// 自动创建目录、文件写互斥
// REQ-C-003: 日志文件写互斥为唯一允许的 mutex
// G-01-001 修复：添加 bufio 缓冲，减少 write syscall，定期 Flush
type LogWriter struct {
	mu            sync.Mutex
	file          *os.File
	buf           *bufio.Writer
	path          string
	pending       []byte
	flushInterval time.Duration
	noLoop        bool
	stopCh        chan struct{}
	flushDone     chan struct{}
	flushReqCh    chan struct{}
	hookMu        sync.RWMutex
	onFlushed     func()
	hasWaiters    func() bool
	stopOnce      sync.Once
	closeOnce     sync.Once
}

func (w *LogWriter) setFlushHooks(onFlushed func(), hasWaiters func() bool) {
	w.hookMu.Lock()
	w.onFlushed = onFlushed
	w.hasWaiters = hasWaiters
	w.hookMu.Unlock()
}

func (w *LogWriter) notifyFlushed() {
	w.hookMu.RLock()
	fn := w.onFlushed
	w.hookMu.RUnlock()
	if fn != nil {
		fn()
	}
}

func (w *LogWriter) requestFlushIfWaited() {
	if w.flushReqCh == nil {
		return
	}
	w.hookMu.RLock()
	hw := w.hasWaiters
	w.hookMu.RUnlock()
	if hw == nil || !hw() {
		return
	}
	select {
	case w.flushReqCh <- struct{}{}:
	default:
	}
}

// stopFlushLoop 幂等停止后台 flushLoop goroutine（noLoop 模式为空操作）。
func (w *LogWriter) stopFlushLoop() {
	if w.noLoop {
		return
	}
	w.stopOnce.Do(func() {
		close(w.stopCh)
		<-w.flushDone
	})
}

// NewLogWriter 创建日志写入器，自动创建目录
func NewLogWriter(path string) (*LogWriter, error) {
	return newLogWriterWithInterval(path, 5*time.Second)
}

func newLogWriterNoLoop(path string) (*LogWriter, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return nil, err
	}
	return &LogWriter{
		file:   f,
		buf:    bufio.NewWriterSize(f, 64*1024), // G-01-001: 64KB 缓冲区
		path:   path,
		noLoop: true,
	}, nil
}

func newLogWriterWithInterval(path string, flushInterval time.Duration) (*LogWriter, error) {
	if flushInterval <= 0 {
		flushInterval = 5 * time.Second
	}
	w, err := newLogWriterNoLoop(path)
	if err != nil {
		return nil, err
	}
	w.noLoop = false
	w.flushInterval = flushInterval
	w.stopCh = make(chan struct{})
	w.flushDone = make(chan struct{})
	w.flushReqCh = make(chan struct{}, 1)
	// G-01-001: 启动定期 Flush goroutine（默认每 5 秒）
	go w.flushLoop()
	return w, nil
}

// flushWithPending 刷新缓冲区；失败时重置 bufio.Writer 并返回尚未落盘的历史字节副本。
func (w *LogWriter) flushWithPending() ([]byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.buf.Flush(); err != nil {
		var failed []byte
		if len(w.pending) > 0 {
			failed = make([]byte, len(w.pending))
			copy(failed, w.pending)
		}
		w.pending = w.pending[:0]
		// 不通过 log/slog 避免递归；重置 bufio.Writer 清除粘性错误
		w.buf.Reset(w.file)
		return failed, err
	}
	w.pending = w.pending[:0]
	return nil, nil
}

// flushLoop 定期刷新缓冲区到文件
// G-01-001 修复：减少 write syscall，定期 Flush 确保日志不丢失
// C-01-002 修复：Flush 失败时写入 stderr（最后手段，不通过 log 包避免递归）
func (w *LogWriter) flushLoop() {
	defer close(w.flushDone)
	interval := w.flushInterval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if _, err := w.flushWithPending(); err != nil {
				fmt.Fprintf(os.Stderr, "supd: log flush failed for %s: %v\n", w.path, err)
			} else {
				w.notifyFlushed()
			}
		case <-w.flushReqCh:
			// 有长轮询等待者时 50ms 合并防抖刷盘（G-02-01）
			timer := time.NewTimer(50 * time.Millisecond)
			select {
			case <-timer.C:
			case <-w.stopCh:
				timer.Stop()
				return
			}
			if _, err := w.flushWithPending(); err != nil {
				fmt.Fprintf(os.Stderr, "supd: log flush failed for %s: %v\n", w.path, err)
			} else {
				w.notifyFlushed()
			}
		case <-w.stopCh:
			return
		}
	}
}

// Write 写入一行日志（互斥保护）
// REQ-C-003: 日志文件写互斥
// G-01-001: 写入 bufio 缓冲区，由定期 Flush 或缓冲区满时自动刷入文件
func (w *LogWriter) Write(line []byte) (int, error) {
	n, _, err := w.writeWithPending(line)
	return n, err
}

// writeWithPending 写入缓冲；若触发自动刷盘失败，返回尚未落盘的历史缓冲副本供上层转存（避免回调重入死锁）。
func (w *LogWriter) writeWithPending(line []byte) (int, []byte, error) {
	var failed []byte
	w.mu.Lock()
	n, err := w.buf.Write(line)
	if err != nil {
		// G-01-01 修复：先保留缓冲中未落盘的历史数据，再清除 bufio.Writer 粘性错误。
		if len(w.pending) > 0 {
			failed = make([]byte, len(w.pending))
			copy(failed, w.pending)
		}
		w.pending = w.pending[:0]
		w.buf.Reset(w.file)
		w.mu.Unlock()
		return n, failed, err
	}
	buffered := w.buf.Buffered()
	autoFlushed := false
	if buffered == 0 {
		w.pending = w.pending[:0]
		autoFlushed = true
	} else {
		total := len(w.pending) + len(line)
		if buffered >= total {
			w.pending = append(w.pending, line...)
		} else {
			combined := make([]byte, total)
			copy(combined, w.pending)
			copy(combined[len(w.pending):], line)
			w.pending = append(w.pending[:0], combined[total-buffered:]...)
			autoFlushed = true
		}
	}
	w.mu.Unlock()
	if autoFlushed {
		w.notifyFlushed()
	} else {
		w.requestFlushIfWaited()
	}
	return n, nil, nil
}

// writeDirect 穿透 bufio 直写底层文件（供磁盘满恢复阶段 FlushChecked 使用，避免误判入缓冲为落盘成功）。
// 若此前 bufio 尚有未刷出字节，会先尝试 Flush；失败时返回未落盘的 pending 副本及错误。
func (w *LogWriter) writeDirect(line []byte) ([]byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf.Buffered() > 0 {
		if err := w.buf.Flush(); err != nil {
			var failed []byte
			if len(w.pending) > 0 {
				failed = make([]byte, len(w.pending))
				copy(failed, w.pending)
			}
			w.pending = w.pending[:0]
			w.buf.Reset(w.file)
			return failed, err
		}
		w.pending = w.pending[:0]
	}
	_, err := w.file.Write(line)
	return nil, err
}

// Close 关闭日志文件
// G-01-001: 停止定期 Flush goroutine，Flush 剩余缓冲数据后关闭文件
// C-01-002 修复：检查 Flush 错误，避免丢失最后一批日志行（最多 64KB）
func (w *LogWriter) Close() error {
	var closeErr error
	w.closeOnce.Do(func() {
		// 先停止定期 Flush goroutine（不持有 mutex，避免死锁）
		w.stopFlushLoop()

		w.mu.Lock()
		defer w.mu.Unlock()
		// Flush 剩余缓冲数据，失败时优先返回 Flush 错误（文件仍尝试关闭）
		if err := w.buf.Flush(); err != nil {
			// C-01-001 修复：文件 Close 失败记录到 stderr fallback
			if cerr := w.file.Close(); cerr != nil {
				stderrWarn("log writer close after flush failed failed", cerr)
			}
			closeErr = fmt.Errorf("flush log buffer: %w", err)
			return
		}
		closeErr = w.file.Close()
	})
	w.notifyFlushed()
	return closeErr
}

// Sync 刷盘
// G-01-001: 先 Flush bufio 缓冲区，再 Sync 文件
func (w *LogWriter) Sync() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.buf.Flush(); err != nil {
		return err
	}
	return w.file.Sync()
}

// Path 返回日志文件路径
func (w *LogWriter) Path() string {
	return w.path
}

// stderrWarn 是 logging 包内部的错误记录函数。
// C-01-001 修复：logging 包内部不应调用 slog（slog.Default handler 可能写入 supdLogger，
// 导致 Write → slog.Warn → Write 递归）。直接写 stderr 是最后手段。
// 调用方应在错误不影响主流程时使用（仅用于诊断），不改变原有控制流。
func stderrWarn(msg string, err error) {
	fmt.Fprintf(os.Stderr, "supd: logging internal: %s: %v\n", msg, err)
}
