package logging

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// CatchAllLogger 同时写文件和 stderr 的日志器
// REQ-F-010: supd 自身日志写入 /var/log/supd/supd.log，同时写 stderr（systemd journal 可见）
// 未配置独立 logger 的服务输出走 catch-all
// REQ-C-003: 文件写互斥为唯一允许的 mutex
type CatchAllLogger struct {
	mu     sync.Mutex
	writer *RotatingLogWriter
	stderr io.Writer
}

// NewCatchAllLogger 创建 CatchAllLogger，写到 path 和 stderr（G-01-2 修复：使用 RotatingLogWriter 支持轮转与磁盘满缓冲）
// REQ-F-010: supd 自身日志写入文件同时写 stderr
func NewCatchAllLogger(path string) (*CatchAllLogger, error) {
	return NewCatchAllLoggerWithRotation(path, 0, 0)
}

// NewCatchAllLoggerWithRotation 创建带轮转参数的 CatchAllLogger（G-01-2 修复）
func NewCatchAllLoggerWithRotation(path string, maxSizeMB, maxFiles int) (*CatchAllLogger, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}

	writer, err := NewRotatingLogWriter(path, maxSizeMB, maxFiles)
	if err != nil {
		return nil, err
	}

	return &CatchAllLogger{
		writer: writer,
		stderr: os.Stderr,
	}, nil
}

// Write 同时写文件和 stderr
// REQ-F-010: supd 自身日志写入文件同时写 stderr（systemd journal 可见）
// REQ-C-003: 文件写互斥
func (c *CatchAllLogger) Write(line []byte) (int, error) {
	// 如果写失败，先写 stderr 并返回 len(line), nil 避免 io.Writer 短写违约
	c.mu.Lock()
	if c.writer == nil {
		c.mu.Unlock()
		if _, err := c.stderr.Write(line); err != nil {
			stderrWarn("stderr write failed after close (ignored)", err)
		}
		return len(line), nil
	}
	n, err := c.writer.Write(line)
	c.mu.Unlock()
	if err != nil {
		return n, err
	}

	// 写 stderr 忽略错误（stderr 写入失败不应影响主流程）
	// C-01-001 修复：显式接收错误并记录到 stderr fallback（避免静默丢失诊断信息）
	if _, err := c.stderr.Write(line); err != nil {
		stderrWarn("stderr write failed (ignored)", err)
	}

	if n < len(line) {
		return len(line), nil
	}
	return n, nil
}

// Close 关闭日志文件
func (c *CatchAllLogger) Close() error {
	c.mu.Lock()
	w := c.writer
	c.writer = nil
	c.mu.Unlock()
	if w == nil {
		return nil
	}
	return w.Close()
}

// CloseSupdLogger 在优雅关机最末尾关闭全局 supdLogger 并排空最后 64KB 缓冲（A-07-EX-01）。
func CloseSupdLogger() error {
	supdLoggerMu.Lock()
	logger := supdLogger
	supdLogger = nil
	supdLoggerMu.Unlock()
	if logger == nil {
		return nil
	}
	return logger.Close()
}

// SetRotation 并发安全更新日志文件轮转参数（K-04-1 热重载立即生效）。
func (c *CatchAllLogger) SetRotation(maxSizeMB, maxFiles int) {
	if c == nil {
		return
	}
	c.mu.Lock()
	w := c.writer
	c.mu.Unlock()
	if w == nil {
		return
	}
	w.SetRotation(maxSizeMB, maxFiles)
}

// Path 返回日志文件路径
func (c *CatchAllLogger) Path() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	w := c.writer
	c.mu.Unlock()
	if w == nil {
		return ""
	}
	return w.Path()
}

// supdLogger 全局 supd 自身日志器与动态日志级别变量（K-04-1 热重载立即生效）
var (
	supdLoggerMu sync.RWMutex
	supdLogger   *CatchAllLogger
	supdLogLevel = new(slog.LevelVar)
)

func parseSlogLevel(logLevel string) slog.Level {
	switch logLevel {
	case "debug":
		return slog.LevelDebug
	case "info", "":
		return slog.LevelInfo
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// SetSupdLogLevel 动态更新全局 slog 日志级别（K-04-1 热重载立即生效）。
func SetSupdLogLevel(logLevel string) {
	supdLogLevel.Set(parseSlogLevel(logLevel))
}

// SetSupdLogRotation 动态更新 supd.log 轮转参数（K-04-1 热重载立即生效）。
func SetSupdLogRotation(maxSizeMB, maxFiles int) {
	supdLoggerMu.RLock()
	logger := supdLogger
	supdLoggerMu.RUnlock()
	if logger != nil {
		logger.SetRotation(maxSizeMB, maxFiles)
	}
}

// InitSupdLogger 初始化 supd 自身日志
// REQ-F-010: supd 自身日志写入 logDir/supd.log，同时写 stderr
// P-03-1/O-03-1/O-03-2 修复：同时配置 slog 默认 handler，使所有 slog 调用都写入 supd.log
func InitSupdLogger(logDir string) error {
	return InitSupdLoggerWithRotation(logDir, "info", 0, 0)
}

// InitSupdLoggerWithLevel 初始化 supd 自身日志并应用 log_level 配置
func InitSupdLoggerWithLevel(logDir, logLevel string) error {
	return InitSupdLoggerWithRotation(logDir, logLevel, 0, 0)
}

// InitSupdLoggerWithRotation 初始化 supd 自身日志并应用 log_level 及轮转参数（G-01-2 修复）
func InitSupdLoggerWithRotation(logDir, logLevel string, maxSizeMB, maxFiles int) error {
	path := filepath.Join(logDir, "supd.log")
	logger, err := NewCatchAllLoggerWithRotation(path, maxSizeMB, maxFiles)
	if err != nil {
		return err
	}
	supdLoggerMu.Lock()
	supdLogger = logger
	supdLoggerMu.Unlock()
	supdLogLevel.Set(parseSlogLevel(logLevel))

	handler := slog.NewTextHandler(logger, &slog.HandlerOptions{
		Level: supdLogLevel,
	})
	slog.SetDefault(slog.New(handler))
	return nil
}

// SupdLog 写入 supd 自身日志
// REQ-F-010: supd 自身日志写入 supd.log，格式 [ISO8601 时间戳] [级别] 消息
func SupdLog(msg string) {
	supdLoggerMu.RLock()
	logger := supdLogger
	supdLoggerMu.RUnlock()
	if logger == nil {
		return
	}

	timestamp := time.Now().Format(time.RFC3339Nano)
	line := fmt.Sprintf("[%s] [info] %s\n", timestamp, msg)
	// C-01-001 修复：显式接收错误并记录到 stderr fallback
	if _, err := logger.Write([]byte(line)); err != nil {
		stderrWarn("supd log write failed", err)
	}
}
