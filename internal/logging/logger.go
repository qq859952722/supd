package logging

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/supdorg/supd/internal/notification"
	"github.com/supdorg/supd/internal/stream"
)

// ServiceLogger 每服务一个 logger goroutine，底层通过 ServiceLogHub 独占引用句柄落盘。
// 独立调用 NewServiceLogger/NewServiceLoggerWithEnabled 时自动包装私有单服务 Hub。
type ServiceLogger struct {
	name         string
	baseDir      string // e.g. /var/log/supd/services/<svc>/
	currentPath  string
	hub          *ServiceLogHub
	ownsHub      bool
	handle       *ServiceLogHandle
	done         chan struct{}
	wg           sync.WaitGroup
	started      atomic.Bool
	pipeMu       sync.Mutex
	stdoutCloser io.Closer
	stderrCloser io.Closer
	enabled      atomic.Bool // K-04-2：支持运行期无重启热切换 logging.enabled

	// notifySink 通知接收点（未注入时通知不落库）。
	notifySink notification.NotifySink
}

// notifyLineLimit 服务 stdout/stderr 单行读取字节上限（协议窗口 8KB）。
const notifyLineLimit = 8192

// SetNotifySink 注入通知接收点。服务 stdout 中合法的 ::notify:: 行将会
// 写入日志并尝试非阻塞入队；nil 或队列满时被忽略，不影响日志与服务状态。
func (l *ServiceLogger) SetNotifySink(sink notification.NotifySink) {
	l.notifySink = sink
}

// SetEnabled 并发安全切换是否落盘写入日志（K-04-2 热重载立即生效，不关闭管道）。
func (l *ServiceLogger) SetEnabled(enabled bool) {
	l.enabled.Store(enabled)
	if l.hub != nil {
		if slot := l.hub.getOrCreateSlot(l.name); slot != nil {
			slot.mu.Lock()
			slot.enabled = enabled
			slot.mu.Unlock()
		}
	}
}

// IsEnabled 返回当前是否启用落盘日志写入。
func (l *ServiceLogger) IsEnabled() bool {
	return l.enabled.Load()
}

// SetRotation 并发安全更新服务日志轮转参数（<=0 自动恢复默认值 10/5，K-04-2 热重载立即生效）。
func (l *ServiceLogger) SetRotation(maxSizeMB, maxFiles int) {
	if l.hub != nil {
		l.hub.SyncServiceConfig(l.name, l.enabled.Load(), maxSizeMB, maxFiles)
	}
}

// Dropped 返回底层 writer 因磁盘满内存缓冲溢出而丢弃的日志行数（G-01-02）。
func (l *ServiceLogger) Dropped() int {
	if l.handle == nil {
		return 0
	}
	return l.handle.Dropped()
}

// NewServiceLogger 创建默认启用的服务日志器（立即创建日志目录与 current 文件）。
func NewServiceLogger(name string, baseDir string, maxSizeMB, maxFiles int) (*ServiceLogger, error) {
	return NewServiceLoggerWithEnabled(name, baseDir, maxSizeMB, maxFiles, true)
}

// NewServiceLoggerWithEnabled 创建独立服务日志器（内部包装私有单服务 Hub，兼容既有调用与单测）。
func NewServiceLoggerWithEnabled(name string, baseDir string, maxSizeMB, maxFiles int, enabled bool) (*ServiceLogger, error) {
	hub := NewServiceLogHub(baseDir)
	l, err := NewServiceLoggerWithHub(hub, name, maxSizeMB, maxFiles, enabled)
	if err != nil {
		_ = hub.CloseAll()
		return nil, err
	}
	l.ownsHub = true
	return l, nil
}

// NewServiceLoggerWithHub 基于共享 ServiceLogHub 创建服务日志器，保证同一服务 current 仅有一个 RotatingLogWriter。
func NewServiceLoggerWithHub(hub *ServiceLogHub, name string, maxSizeMB, maxFiles int, enabled bool) (*ServiceLogger, error) {
	if hub == nil {
		return nil, errors.New("service log hub is required")
	}
	// 原子获取句柄并应用配置：避免 SyncServiceConfig + Acquire 两步在被 RemoveService
	// 回收 slot 时把配置写到旧 slot、句柄却落在新 slot（enabled=false 与轮转参数丢失）。
	handle := hub.AcquireWithConfig(name, enabled, maxSizeMB, maxFiles)
	if handle == nil || handle.slot == nil {
		return nil, fmt.Errorf("service log hub closed for %s", name)
	}
	dir := filepath.Join(hub.servicesLogDir, name)
	currentPath := filepath.Join(dir, "current")

	// enabled=true 时维持原有“立即可见 current 文件”语义（OBS-01），直接复用 handle.slot 杜绝二次查找错配泄漏
	if enabled {
		slot := handle.slot
		slot.mu.Lock()
		w := slot.ensureWriterLocked()
		slot.mu.Unlock()
		if w == nil {
			_ = handle.Release()
			return nil, fmt.Errorf("failed to open service log for %s at %s", name, currentPath)
		}
	}

	l := &ServiceLogger{
		name:        name,
		baseDir:     dir,
		currentPath: currentPath,
		hub:         hub,
		handle:      handle,
		done:        make(chan struct{}),
	}
	l.enabled.Store(enabled)
	return l, nil
}

// Start 启动 logger goroutine，从 pipe 读取日志行写入文件。
func (l *ServiceLogger) Start(stdout, stderr io.Reader) {
	l.started.Store(true)
	l.pipeMu.Lock()
	if c, ok := stdout.(io.Closer); ok {
		l.stdoutCloser = c
	}
	if c, ok := stderr.(io.Closer); ok {
		l.stderrCloser = c
	}
	l.pipeMu.Unlock()

	if stdout != nil {
		l.wg.Add(1)
		go l.readStdout(stdout)
	}
	if stderr != nil {
		l.wg.Add(1)
		go l.readStderr(stderr)
	}

	go func() {
		l.wg.Wait()
		close(l.done)
	}()
}

// CloseWriteEnd 保留兼容接口。
func (l *ServiceLogger) CloseWriteEnd() {}

// Wait 等待 logger goroutine 退出。
func (l *ServiceLogger) Wait() {
	<-l.done
}

// Done 返回 logger 退出通知 channel，供调用方做有界等待（A-14-1）。
func (l *ServiceLogger) Done() <-chan struct{} {
	return l.done
}

func (l *ServiceLogger) closePipes() {
	l.pipeMu.Lock()
	sc, ec := l.stdoutCloser, l.stderrCloser
	l.stdoutCloser, l.stderrCloser = nil, nil
	l.pipeMu.Unlock()
	if sc != nil {
		_ = sc.Close()
	}
	if ec != nil {
		_ = ec.Close()
	}
}

// Close 先等待自然 EOF 排空内核 64KB 尾行（最多 250ms），仅超时才强关管道读端再等 500ms；
// 无论自然 EOF 还是超时均保证关闭管道读端 FD（零 FD 泄漏），最后释放 Hub 引用句柄。
func (l *ServiceLogger) Close() error {
	if l.started.Load() {
		select {
		case <-l.done:
		case <-time.After(250 * time.Millisecond):
			l.closePipes()
			select {
			case <-l.done:
			case <-time.After(500 * time.Millisecond):
			}
		}
	}
	// 正常 EOF、未启动或超时路径均统一关闭残留管道读端（幂等）
	l.closePipes()

	var err error
	if l.handle != nil {
		err = l.handle.Release()
	}
	if l.ownsHub && l.hub != nil {
		if herr := l.hub.CloseAll(); err == nil {
			err = herr
		}
	}
	return err
}

// WriteLine 向服务日志写入自定义行（如启动失败原因）。
func (l *ServiceLogger) WriteLine(level, message string) {
	if !l.enabled.Load() || l.handle == nil {
		return
	}
	timestamp := time.Now().Format(time.RFC3339Nano)
	line := fmt.Sprintf("[%s] [%s] %s\n", timestamp, level, message)
	if _, err := l.handle.Write([]byte(line)); err != nil {
		stderrWarn("service log WriteLine failed (ignored)", err)
	}
}

// LogPath 返回日志文件路径（供诊断与测试读取）。
func (l *ServiceLogger) LogPath() string {
	return l.currentPath
}

func (l *ServiceLogger) readStdout(r io.Reader) {
	defer l.wg.Done()

	err := stream.ReadLines(r, notifyLineLimit, func(line string) {
		l.writeLogLine(line)

		parsed, isProto := notification.ParseNotifyLine(line)
		if !isProto {
			return
		}
		if parsed == nil {
			l.WriteLine("warn", "invalid ::notify:: line, treated as log: "+line)
			return
		}
		l.enqueueNotify(parsed)
	})
	if err != nil && !isBenignPipeErr(err) {
		stderrWarn(fmt.Sprintf("service %s stdout read error", l.name), err)
	}
}

func (l *ServiceLogger) readStderr(r io.Reader) {
	defer l.wg.Done()

	err := stream.ReadLines(r, notifyLineLimit, func(line string) {
		l.writeLogLine(line)
	})
	if err != nil && !isBenignPipeErr(err) {
		stderrWarn(fmt.Sprintf("service %s stderr read error", l.name), err)
	}
}

func isBenignPipeErr(err error) bool {
	return errors.Is(err, os.ErrClosed) || errors.Is(err, os.ErrInvalid) || errors.Is(err, io.ErrClosedPipe)
}

func (l *ServiceLogger) writeLogLine(line string) {
	if !l.enabled.Load() || l.handle == nil {
		return
	}
	formatted := formatLine(line)
	if _, err := l.handle.Write([]byte(formatted + "\n")); err != nil {
		stderrWarn("service log readPipe write failed (ignored)", err)
	}
}

func (l *ServiceLogger) enqueueNotify(parsed *notification.ParsedNotify) {
	if l.notifySink == nil {
		return
	}
	l.notifySink.TryEnqueue(notification.PendingNotification{
		Level:       parsed.Level,
		Content:     parsed.Content,
		ServiceName: l.name,
	})
}

func formatLine(line string) string {
	level := detectLevel(line)
	timestamp := time.Now().Format(time.RFC3339Nano)
	return fmt.Sprintf("[%s] [%s] %s", timestamp, level, line)
}

func detectLevel(line string) string {
	lower := strings.ToLower(line)
	if strings.Contains(lower, "error") {
		return "error"
	}
	if strings.Contains(lower, "warn") {
		return "warn"
	}
	return "info"
}
