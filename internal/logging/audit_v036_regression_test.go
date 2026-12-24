package logging

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestRotatingLogWriter_RotateConcurrentNoDeadlock 验证 R1 重构后
// 高频写入触发轮转 + 后台 flushLoop 并发运行不发生 AB-BA 死锁（B-04-001）。
func TestRotatingLogWriter_RotateConcurrentNoDeadlock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "current")
	r, err := newRotatingLogWriterWithInterval(path, 1, 3, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("newRotatingLogWriterWithInterval: %v", err)
	}
	defer r.Close()

	line := []byte(strings.Repeat("x", 1024) + "\n")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 1500; i++ {
			_, _ = r.Write(line)
			if i%200 == 0 {
				r.mu.Lock()
				r.rotate()
				r.mu.Unlock()
			}
		}
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deadlock detected in RotatingLogWriter.rotate() with concurrent flushLoop")
	}
}

// TestRotatingLogWriter_RotateDiskFullPreservesBuffer 验证真实 /dev/full ENOSPC 场景下
// rotate() 关闭旧 writer 前将未落盘行转存至 diskBuffer，不发生静默丢日志。
func TestRotatingLogWriter_RotateDiskFullPreservesBuffer(t *testing.T) {
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skip("requires /dev/full")
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "current")
	r, err := newRotatingLogWriterWithInterval(path, 1, 3, 5*time.Second)
	if err != nil {
		_ = full.Close()
		t.Fatalf("newRotatingLogWriterWithInterval: %v", err)
	}
	defer r.Close()

	r.mu.Lock()
	r.writer.mu.Lock()
	_ = r.writer.file.Close()
	r.writer.file = full
	r.writer.buf.Reset(full)
	r.writer.mu.Unlock()
	r.mu.Unlock()

	if _, err := r.Write([]byte("line-before-full\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	r.mu.Lock()
	r.rotate()
	buffered := r.diskBuffer.Len()
	r.mu.Unlock()

	if buffered == 0 {
		t.Fatal("expected rotate() to preserve unflushed line in diskBuffer on ENOSPC")
	}
}

// TestSupdLifecycleLog_ConcurrentInitRace 验证 SupdLifecycleLog 与 InitSupdLoggerWithRotation
// 并发调用无数据竞态（B-06-002）。
func TestSupdLifecycleLog_ConcurrentInitRace(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			_ = InitSupdLoggerWithRotation(dir, "info", 1, 2)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			SupdLifecycleLog("ext-a", "msg", dir)
		}
	}()
	wg.Wait()
}
