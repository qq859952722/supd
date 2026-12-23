package logging

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// TestDiskFullBufferAdd 测试缓冲添加
// REQ-E-008: 磁盘满→内存缓冲1000行
func TestDiskFullBufferAdd(t *testing.T) {
	buf := NewDiskFullBuffer()

	// 添加少于容量的行
	for i := 0; i < 500; i++ {
		buf.Add("line")
	}
	if buf.Len() != 500 {
		t.Errorf("expected 500 lines, got %d", buf.Len())
	}
	if buf.Dropped() != 0 {
		t.Errorf("expected 0 dropped, got %d", buf.Dropped())
	}
}

// TestDiskFullBufferOverflow 缓冲溢出时丢弃最旧
// REQ-E-008: 缓冲满时丢弃最旧行
func TestDiskFullBufferOverflow(t *testing.T) {
	buf := NewDiskFullBuffer()

	// 添加超过容量的行
	for i := 0; i < diskFullBufferCapacity+500; i++ {
		buf.Add("line")
	}

	// 缓冲不应超过容量
	if buf.Len() > diskFullBufferCapacity {
		t.Errorf("buffer length %d exceeds capacity %d", buf.Len(), diskFullBufferCapacity)
	}

	// 应有丢弃计数
	if buf.Dropped() == 0 {
		t.Error("expected some dropped lines")
	}
}

// TestDiskFullBufferFlush 缓冲刷出
// REQ-E-008: 磁盘恢复后将缓冲内容写出
func TestDiskFullBufferFlush(t *testing.T) {
	buf := NewDiskFullBuffer()

	// 添加一些行
	for i := 0; i < 100; i++ {
		buf.Add("line")
	}

	// Flush
	var written []string
	flushed := buf.Flush(func(s string) {
		written = append(written, s)
	})

	if flushed != 100 {
		t.Errorf("expected 100 flushed, got %d", flushed)
	}
	if len(written) != 100 {
		t.Errorf("expected 100 written, got %d", len(written))
	}
	if buf.Len() != 0 {
		t.Errorf("expected 0 lines after flush, got %d", buf.Len())
	}
}

// TestDiskFullBufferFlushEmpty 空缓冲刷出
func TestDiskFullBufferFlushEmpty(t *testing.T) {
	buf := NewDiskFullBuffer()
	flushed := buf.Flush(func(s string) {})
	if flushed != 0 {
		t.Errorf("expected 0 flushed for empty buffer, got %d", flushed)
	}
}

// TestDiskFullBufferPreservesContent 缓冲保留内容正确性
func TestDiskFullBufferPreservesContent(t *testing.T) {
	buf := NewDiskFullBuffer()

	for i := 0; i < 5; i++ {
		buf.Add(string(rune('a' + i)))
	}

	var written []string
	buf.Flush(func(s string) {
		written = append(written, s)
	})

	expected := []string{"a", "b", "c", "d", "e"}
	for i, w := range written {
		if w != expected[i] {
			t.Errorf("line %d: expected %q, got %q", i, expected[i], w)
		}
	}
}

// TestDiskFullBufferCapacity 数值验证
// REQ-E-008: 缓冲容量1000行
func TestDiskFullBufferCapacity(t *testing.T) {
	if diskFullBufferCapacity != 1000 {
		t.Errorf("diskFullBufferCapacity = %d, want 1000", diskFullBufferCapacity)
	}
}

// TestIsDiskFull 磁盘满检测
// REQ-E-008: 检测磁盘满状态
func TestIsDiskFull(t *testing.T) {
	// 测试根目录（通常不会满）
	full := IsDiskFull("/")
	// 根目录一般不会满，但不做硬性断言，因为可能真满了
	t.Logf("IsDiskFull(\"/\") = %v", full)

	// 测试不存在的路径 → 应返回 true（无法获取信息假设满）
	full = IsDiskFull("/nonexistent/path/that/does/not/exist")
	if !full {
		t.Error("expected IsDiskFull to return true for nonexistent path")
	}
}

// TestTryWriteWithFallbackNormal 正常写入
func TestTryWriteWithFallbackNormal(t *testing.T) {
	tmpDir := t.TempDir()
	writer, err := NewLogWriter(tmpDir + "/test.log")
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	rotator, err := NewRotatingLogWriter(tmpDir+"/test.log", 10, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer rotator.Close()

	buf := NewDiskFullBuffer()
	line := []byte("test log line\n")

	err = TryWriteWithFallback(writer, rotator, buf, line)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestTryWriteWithFallbackDiskFull 磁盘满时缓冲
// REQ-E-008: 磁盘满→内存缓冲
func TestTryWriteWithFallbackDiskFull(t *testing.T) {
	tmpDir := t.TempDir()
	writer, err := NewLogWriter(tmpDir + "/test.log")
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	buf := NewDiskFullBuffer()

	// 使用不存在的路径模拟磁盘满
	line := []byte("test log line\n")
	// TryWriteWithFallback with nil rotator → dirPath="/"
	// 根目录通常不会满，所以这个测试主要验证流程
	err = TryWriteWithFallback(writer, nil, buf, line)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestCanWriteToDir 目录可写检查
// REQ-E-009: user.Lookup失败时的明确错误信息辅助
func TestCanWriteToDir(t *testing.T) {
	// 临时目录应该可写
	tmpDir := t.TempDir()
	if !CanWriteToDir(tmpDir) {
		t.Error("expected temp dir to be writable")
	}

	// 不存在的目录应该不可写
	if CanWriteToDir("/nonexistent/path/that/does/not/exist") {
		t.Error("expected nonexistent dir to be not writable")
	}
}

// TestDiskFullBufferAddLine 内容含换行符
func TestDiskFullBufferAddLine(t *testing.T) {
	buf := NewDiskFullBuffer()
	buf.Add("line with\nnewline")

	var written []string
	buf.Flush(func(s string) {
		written = append(written, s)
	})

	if len(written) != 1 {
		t.Fatalf("expected 1 line, got %d", len(written))
	}
	if !strings.Contains(written[0], "line with") {
		t.Errorf("unexpected content: %q", written[0])
	}
}

// TestDiskFullBufferFlushChecked_RetainsOnFailure 验证 G-01-01：
// 写失败时 FlushChecked 必须保留失败行及后续未写行，避免持续 ENOSPC 下静默丢弃。
func TestDiskFullBufferFlushChecked_RetainsOnFailure(t *testing.T) {
	buf := NewDiskFullBuffer()
	buf.Add("l1\n")
	buf.Add("l2\n")
	buf.Add("l3\n")

	// 场景 1：首行即失败 → 3 行全部保留
	flushed := buf.FlushChecked(func(string) error {
		return errors.New("no space left on device")
	})
	if flushed != 0 || buf.Len() != 3 {
		t.Fatalf("expected flushed=0 len=3 on immediate error, got flushed=%d len=%d", flushed, buf.Len())
	}

	// 场景 2：写成功 1 行后第 2 行失败 → 保留 l2, l3
	calls := 0
	flushed = buf.FlushChecked(func(s string) error {
		calls++
		if calls == 2 {
			return errors.New("no space left on device")
		}
		return nil
	})
	if flushed != 1 || buf.Len() != 2 {
		t.Fatalf("expected flushed=1 len=2 on partial error, got flushed=%d len=%d", flushed, buf.Len())
	}

	// 场景 3：恢复后全部按序写出，顺序应为 l2, l3
	var got []string
	flushed = buf.FlushChecked(func(s string) error {
		got = append(got, s)
		return nil
	})
	if flushed != 2 || buf.Len() != 0 {
		t.Fatalf("expected flushed=2 len=0 after recovery, got flushed=%d len=%d", flushed, buf.Len())
	}
	if len(got) != 2 || got[0] != "l2\n" || got[1] != "l3\n" {
		t.Fatalf("unexpected flush order: %v", got)
	}
}

// TestRotatingLogWriter_DevFullRetainsBuffer 真实 /dev/full ENOSPC 集成回归测试（G-01-01）。
// 验证高速持续写满 64KB bufio 后，DiskFullBuffer 持续保留 500..1000 行而非被误判清空。
func TestRotatingLogWriter_DevFullRetainsBuffer(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("/dev/full not available on this platform")
	}
	f, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skipf("cannot open /dev/full: %v", err)
	}
	defer f.Close()

	// 先用临时文件构造合法 RotatingLogWriter，再将底层 file 替换为 /dev/full
	tmpPath := t.TempDir() + "/test.log"
	r, err := NewRotatingLogWriter(tmpPath, 10, 5)
	if err != nil {
		t.Fatalf("NewRotatingLogWriter failed: %v", err)
	}
	defer r.Close()

	r.writer.mu.Lock()
	_ = r.writer.file.Close()
	r.writer.file = f
	r.writer.buf.Reset(f)
	r.writer.mu.Unlock()

	line := []byte(strings.Repeat("x", 1020) + "\n")
	for i := 0; i < 2000; i++ {
		if _, err := r.Write(line); err != nil {
			t.Fatalf("Write(%d) unexpectedly returned error: %v", i, err)
		}
	}

	r.mu.Lock()
	bufLen := r.diskBuffer.Len()
	dropped := r.diskBuffer.Dropped()
	r.mu.Unlock()

	if bufLen < 500 || bufLen > diskFullBufferCapacity {
		t.Fatalf("expected DiskFullBuffer to retain 500..%d lines under continuous ENOSPC, got len=%d dropped=%d",
			diskFullBufferCapacity, bufLen, dropped)
	}
	if dropped == 0 {
		t.Fatalf("expected buffer overflow to drop oldest lines after 2000 failing writes, got dropped=0 len=%d", bufLen)
	}
}

// TestRotatingLogWriter_CloseDrainsDiskBuffer 验证第六轮回归修复：
// 磁盘满缓冲 1000 行 → 磁盘恢复 → 无新写入直接 Close() 时，缓冲行必须完整落盘而非丢弃。
func TestRotatingLogWriter_CloseDrainsDiskBuffer(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("/dev/full not available on this platform")
	}
	fullFile, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skipf("cannot open /dev/full: %v", err)
	}

	tmpPath := t.TempDir() + "/close-drain.log"
	r, err := NewRotatingLogWriter(tmpPath, 10, 5)
	if err != nil {
		_ = fullFile.Close()
		t.Fatalf("NewRotatingLogWriter failed: %v", err)
	}

	// 1. 切换底层文件为 /dev/full，触发持续 ENOSPC 并填满 diskBuffer
	r.writer.mu.Lock()
	origFile := r.writer.file
	r.writer.file = fullFile
	r.writer.buf.Reset(fullFile)
	r.writer.mu.Unlock()

	for i := 0; i < 1500; i++ {
		line := []byte(strings.Repeat("a", 80) + "\n")
		if _, err := r.Write(line); err != nil {
			t.Fatalf("Write(%d) failed: %v", i, err)
		}
	}

	r.mu.Lock()
	bufferedBeforeClose := r.diskBuffer.Len()
	r.mu.Unlock()
	if bufferedBeforeClose < 500 {
		t.Fatalf("expected >=500 buffered lines before recovery, got %d", bufferedBeforeClose)
	}

	// 2. 模拟磁盘恢复：切回真实文件，不再调用 Write，直接 Close()
	r.writer.mu.Lock()
	r.writer.file = origFile
	r.writer.buf.Reset(origFile)
	r.writer.mu.Unlock()
	_ = fullFile.Close()

	if err := r.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	data, err := os.ReadFile(tmpPath)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	gotLines := strings.Count(string(data), "\n")
	if gotLines != bufferedBeforeClose {
		t.Fatalf("expected Close() to drain all %d buffered lines to disk, got %d lines", bufferedBeforeClose, gotLines)
	}
}

// TestRotatingLogWriter_QuietRecoveryTickDrainsDiskBuffer 验证第六轮回归修复：
// 磁盘满缓冲 → 磁盘恢复 → 长期无新日志写入（静默恢复）时，后台 tick 必须自动排空 diskBuffer。
func TestRotatingLogWriter_QuietRecoveryTickDrainsDiskBuffer(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("/dev/full not available on this platform")
	}
	fullFile, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skipf("cannot open /dev/full: %v", err)
	}

	tmpPath := t.TempDir() + "/quiet-drain.log"
	r, err := newRotatingLogWriterWithInterval(tmpPath, 10, 5, 40*time.Millisecond)
	if err != nil {
		_ = fullFile.Close()
		t.Fatalf("newRotatingLogWriterWithInterval failed: %v", err)
	}
	defer r.Close()

	// 1. 切换底层文件为 /dev/full 并写入，使 diskBuffer 积压
	r.writer.mu.Lock()
	origFile := r.writer.file
	r.writer.file = fullFile
	r.writer.buf.Reset(fullFile)
	r.writer.mu.Unlock()

	for i := 0; i < 1200; i++ {
		line := []byte(strings.Repeat("b", 80) + "\n")
		if _, err := r.Write(line); err != nil {
			t.Fatalf("Write(%d) failed: %v", i, err)
		}
	}

	r.mu.Lock()
	bufferedBeforeRecovery := r.diskBuffer.Len()
	r.mu.Unlock()
	if bufferedBeforeRecovery < 500 {
		t.Fatalf("expected >=500 buffered lines before recovery, got %d", bufferedBeforeRecovery)
	}

	// 2. 模拟磁盘恢复后保持静默（不调用 Write、不调用 Close），等待后台 tick 自动排空
	r.writer.mu.Lock()
	r.writer.file = origFile
	r.writer.buf.Reset(origFile)
	r.writer.mu.Unlock()
	_ = fullFile.Close()

	deadline := time.Now().Add(2 * time.Second)
	for {
		r.mu.Lock()
		remaining := r.diskBuffer.Len()
		r.mu.Unlock()
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected quiet recovery tick to drain diskBuffer, still remaining=%d", remaining)
		}
		time.Sleep(25 * time.Millisecond)
	}

	data, err := os.ReadFile(tmpPath)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	gotLines := strings.Count(string(data), "\n")
	if gotLines < bufferedBeforeRecovery {
		t.Fatalf("expected >= %d lines flushed by quiet recovery tick, got %d", bufferedBeforeRecovery, gotLines)
	}
}
