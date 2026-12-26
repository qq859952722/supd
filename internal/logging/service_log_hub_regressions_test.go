package logging

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestServiceLogHub_CloseAllPreventsWriterResurrection(t *testing.T) {
	hub := NewServiceLogHub(t.TempDir())
	h := hub.Acquire("svc-a")
	if _, err := h.Write([]byte("before-close\n")); err != nil {
		t.Fatalf("write before CloseAll failed: %v", err)
	}
	if err := hub.CloseAll(); err != nil {
		t.Fatalf("CloseAll failed: %v", err)
	}
	// 活跃句柄在 CloseAll 后继续 Write 不得复活 writer 或新建 flushLoop
	if _, err := h.Write([]byte("after-close\n")); err != nil {
		t.Fatalf("write after CloseAll returned error: %v", err)
	}
	h.slot.mu.Lock()
	w := h.slot.writer
	h.slot.mu.Unlock()
	if w != nil {
		t.Fatal("expected writer to remain nil after CloseAll")
	}
	_ = h.Release()
}

func TestServiceLogHub_RemoveServicePreventsAcquireResurrection(t *testing.T) {
	hub := NewServiceLogHub(t.TempDir())
	h := hub.Acquire("svc-b")
	if _, err := h.Write([]byte("line-1\n")); err != nil {
		t.Fatal(err)
	}
	if err := hub.RemoveService("svc-b"); err != nil {
		t.Fatal(err)
	}
	// 已移除槽位的旧句柄写入不得复活 writer
	if _, err := h.Write([]byte("line-2\n")); err != nil {
		t.Fatal(err)
	}
	h.slot.mu.Lock()
	w := h.slot.writer
	h.slot.mu.Unlock()
	if w != nil {
		t.Fatal("expected removed slot writer to stay nil")
	}
	_ = h.Release()

	// 同名服务重建后再次 Acquire 应获得全新 slot 且可正常写入
	h2 := hub.Acquire("svc-b")
	if h2 == nil || h2.slot == nil || h2.slot == h.slot {
		t.Fatalf("expected fresh slot after RemoveService, got %+v", h2)
	}
	if _, err := h2.Write([]byte("line-recreated\n")); err != nil {
		t.Fatalf("write on recreated slot failed: %v", err)
	}
	_ = h2.Release()
}

func TestCatchAllLogger_ConcurrentSetRotationPathClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "supd.log")
	c, err := NewCatchAllLogger(path)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			c.SetRotation(5, 3)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			_ = c.Path()
		}
	}()
	go func() {
		defer wg.Done()
		_ = c.Close()
	}()
	wg.Wait()
	// Close 之后 Write 仍返回 len(line), nil，不违约 io.Writer 短写契约
	msg := []byte("after-close-msg\n")
	n, werr := c.Write(msg)
	if werr != nil || n != len(msg) {
		t.Fatalf("expected (%d, nil) after close, got (%d, %v)", len(msg), n, werr)
	}
}

func TestRotatingLogWriter_CloseWithNilWriterReportsBufferedLines(t *testing.T) {
	r := &RotatingLogWriter{
		currentPath: filepath.Join(t.TempDir(), "current"),
		diskBuffer:  NewDiskFullBuffer(),
		stopCh:      make(chan struct{}),
		flushDone:   make(chan struct{}),
	}
	close(r.flushDone)
	r.diskBuffer.Add("buffered-line-1\n")
	err := r.Close()
	if err == nil || !strings.Contains(err.Error(), "not flushed") {
		t.Fatalf("expected non-flushed buffer error when writer is nil, got: %v", err)
	}
}

func TestNewServiceLoggerWithHub_AfterCloseAllNoPanic(t *testing.T) {
	hub := NewServiceLogHub(t.TempDir())
	if err := hub.CloseAll(); err != nil {
		t.Fatalf("CloseAll failed: %v", err)
	}
	for _, enabled := range []bool{true, false} {
		l, err := NewServiceLoggerWithHub(hub, "svc-closed", 0, 0, enabled)
		if err == nil || l != nil {
			t.Fatalf("enabled=%v: expected error after hub.CloseAll, got logger=%v err=%v", enabled, l, err)
		}
	}
}

func TestServiceLogger_CloseZeroFDLeakOnNormalEOF(t *testing.T) {
	hub := NewServiceLogHub(t.TempDir())
	defer hub.CloseAll()

	countFDs := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Skipf("cannot inspect /proc/self/fd: %v", err)
		}
		return len(entries)
	}

	// 预热一次，确保 hub 内部日志文件和目录已打开，避免基线受日志 writer FD 干扰
	warm, err := NewServiceLoggerWithHub(hub, "svc-fd", 0, 0, true)
	if err != nil {
		t.Fatalf("warmup logger failed: %v", err)
	}
	_ = warm.Close()

	before := countFDs()
	for i := 0; i < 10; i++ {
		outR, outW, err := os.Pipe()
		if err != nil {
			t.Fatalf("stdout pipe: %v", err)
		}
		errR, errW, err := os.Pipe()
		if err != nil {
			_ = outR.Close()
			_ = outW.Close()
			t.Fatalf("stderr pipe: %v", err)
		}
		l, err := NewServiceLoggerWithHub(hub, "svc-fd", 0, 0, true)
		if err != nil {
			t.Fatalf("NewServiceLoggerWithHub: %v", err)
		}
		l.Start(outR, errR)
		_, _ = outW.Write([]byte("hello stdout\n"))
		_, _ = errW.Write([]byte("hello stderr\n"))
		_ = outW.Close()
		_ = errW.Close()
		// 正常 EOF 路径关闭：必须同时关闭 outR / errR，不得泄漏 20 个 FD
		if cerr := l.Close(); cerr != nil {
			t.Fatalf("logger.Close: %v", cerr)
		}
	}
	after := countFDs()
	if after > before+2 {
		t.Fatalf("pipe FD leak on normal EOF Close: before=%d after=%d (leaked %d FDs)", before, after, after-before)
	}
}

func TestRunLogHub_SubscribeRunNoLeakForUnknownOrFinishedRun(t *testing.T) {
	hub := NewRunLogHub()
	// 1. 订阅不存在的 runID，取消后 slots 必须归零
	_, cancel1 := hub.SubscribeRun("nonexistent-run")
	cancel1()

	// 2. 注册并注销后再订阅，取消后 slots 必须归零
	lw, err := NewLogWriter(filepath.Join(t.TempDir(), "run.log"))
	if err != nil {
		t.Fatalf("NewLogWriter: %v", err)
	}
	hub.RegisterRun("finished-run", lw)
	hub.UnregisterRun("finished-run")
	_ = lw.Close()

	_, cancel2 := hub.SubscribeRun("finished-run")
	cancel2()

	hub.mu.Lock()
	remaining := len(hub.slots)
	hub.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected 0 leaked slots in RunLogHub, got %d", remaining)
	}
}
