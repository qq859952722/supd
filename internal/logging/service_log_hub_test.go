package logging

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestServiceLogHub_SingleWriterWithExtensionLogger(t *testing.T) {
	dir := t.TempDir()
	hub := NewServiceLogHub(filepath.Join(dir, "services"))
	defer hub.CloseAll()

	svcLogger, err := NewServiceLoggerWithHub(hub, "app", 1, 2, true)
	if err != nil {
		t.Fatalf("NewServiceLoggerWithHub failed: %v", err)
	}
	extLogger, err := NewExtensionLogger(ExtensionLogConfig{
		ExtName:        "hook",
		IsServiceLevel: true,
		ServiceName:    "app",
		RunID:          "run1",
		LogRootDir:     dir,
		ServiceLogHub:  hub,
	})
	if err != nil {
		t.Fatalf("NewExtensionLogger failed: %v", err)
	}

	svcLogger.WriteLine("info", "service started")
	if _, err := extLogger.Write([]byte("ext line 1")); err != nil {
		t.Fatalf("extLogger.Write failed: %v", err)
	}

	slot := hub.getSlot("app")
	if slot == nil {
		t.Fatal("expected slot for app")
	}
	slot.mu.Lock()
	refs := slot.refs
	slot.mu.Unlock()
	if refs != 2 {
		t.Fatalf("expected refs=2, got %d", refs)
	}

	if err := extLogger.Close(); err != nil {
		t.Fatalf("extLogger.Close failed: %v", err)
	}
	if err := svcLogger.Close(); err != nil {
		t.Fatalf("svcLogger.Close failed: %v", err)
	}

	slot.mu.Lock()
	afterRefs, afterWriter := slot.refs, slot.writer
	slot.mu.Unlock()
	if afterRefs != 0 || afterWriter != nil {
		t.Fatalf("expected refs=0 and writer=nil after both close, got refs=%d writer=%v", afterRefs, afterWriter)
	}

	content, err := os.ReadFile(filepath.Join(dir, "services", "app", "current"))
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	text := string(content)
	if !strings.Contains(text, "service started") || !strings.Contains(text, "[ext:hook] ext line 1") {
		t.Fatalf("expected both service and extension lines, got %q", text)
	}
}

func TestExtensionLogger_NilHubDoesNotCreateServiceLog(t *testing.T) {
	dir := t.TempDir()
	logger, err := NewExtensionLogger(ExtensionLogConfig{
		ExtName:        "pre-start",
		IsServiceLevel: true,
		ServiceName:    "svc-nil-hub",
		RunID:          "r1",
		LogRootDir:     dir,
		ServiceLogHub:  nil,
	})
	if err != nil {
		t.Fatalf("NewExtensionLogger failed: %v", err)
	}
	_, _ = logger.Write([]byte("hello"))
	_ = logger.Close()

	svcPath := filepath.Join(dir, "services", "svc-nil-hub", "current")
	if _, err := os.Stat(svcPath); !os.IsNotExist(err) {
		t.Fatalf("expected no service log file when ServiceLogHub is nil, stat err=%v", err)
	}
}

func TestServiceLogHub_WriteServiceLineReleasesWriterImmediately(t *testing.T) {
	dir := t.TempDir()
	hub := NewServiceLogHub(filepath.Join(dir, "services"))
	defer hub.CloseAll()

	baseG := runtime.NumGoroutine()
	if err := hub.WriteServiceLine("ephemeral", []byte("[2026-01-01T00:00:00Z] [error] boot failed\n")); err != nil {
		t.Fatalf("WriteServiceLine failed: %v", err)
	}

	slot := hub.getSlot("ephemeral")
	if slot == nil {
		t.Fatal("expected slot")
	}
	slot.mu.Lock()
	refs, w := slot.refs, slot.writer
	slot.mu.Unlock()
	if refs != 0 || w != nil {
		t.Fatalf("WriteServiceLine must release writer immediately (refs=0, writer=nil), got refs=%d writer=%v", refs, w)
	}

	// Disabled service creates no file
	hub.SyncServiceConfig("disabled", false, 0, 0)
	if err := hub.WriteServiceLine("disabled", []byte("ignored\n")); err != nil {
		t.Fatalf("WriteServiceLine(disabled) failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "services", "disabled", "current")); !os.IsNotExist(err) {
		t.Fatalf("expected no log file for disabled service, err=%v", err)
	}

	deadline := time.Now().Add(500 * time.Millisecond)
	for runtime.NumGoroutine() > baseG && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if g := runtime.NumGoroutine(); g > baseG {
		t.Fatalf("goroutine leak after WriteServiceLine: before=%d after=%d", baseG, g)
	}
}

func TestRotatingLogWriter_SetRotationResetsZeroToDefaults(t *testing.T) {
	dir := t.TempDir()
	r, err := NewRotatingLogWriter(filepath.Join(dir, "a.log"), 50, 20)
	if err != nil {
		t.Fatalf("NewRotatingLogWriter failed: %v", err)
	}
	defer r.Close()

	r.SetRotation(0, 0)
	r.mu.Lock()
	ms, mf := r.maxSizeMB, r.maxFiles
	r.mu.Unlock()
	if ms != DefaultLogMaxSizeMB || mf != DefaultLogMaxFiles {
		t.Fatalf("expected defaults (%d, %d), got (%d, %d)", DefaultLogMaxSizeMB, DefaultLogMaxFiles, ms, mf)
	}
}

func TestRotatingLogWriter_CloseErrorWhenDiskBufferUnflushed(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("/dev/full not available")
	}
	fullFile, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skipf("open /dev/full: %v", err)
	}
	defer fullFile.Close()

	r, err := NewRotatingLogWriter(filepath.Join(t.TempDir(), "full.log"), 10, 5)
	if err != nil {
		t.Fatalf("NewRotatingLogWriter: %v", err)
	}
	r.writer.mu.Lock()
	origFile := r.writer.file
	r.writer.file = fullFile
	r.writer.buf.Reset(fullFile)
	r.writer.mu.Unlock()
	_ = origFile.Close()

	for i := 0; i < 1200; i++ {
		_, _ = r.Write([]byte(strings.Repeat("z", 80) + "\n"))
	}
	if r.Dropped() == 0 {
		t.Fatalf("expected Dropped() > 0 under /dev/full overflow")
	}
	if err := r.Close(); err == nil {
		t.Fatalf("expected Close() to return error when diskBuffer remains unflushed")
	}
}

func TestRunLogHub_UnregisterWakesWaiter(t *testing.T) {
	hub := NewRunLogHub()
	ch, cancel := hub.SubscribeRun("run-xyz")
	defer cancel()

	go func() {
		time.Sleep(20 * time.Millisecond)
		hub.UnregisterRun("run-xyz")
	}()

	select {
	case <-ch:
	case <-time.After(1 * time.Second):
		t.Fatal("expected UnregisterRun to wake subscriber")
	}
}

func TestCloseSupdLogger_WriteAfterCloseReturnsFullLen(t *testing.T) {
	dir := t.TempDir()
	if err := InitSupdLoggerWithRotation(dir, "info", 1, 2); err != nil {
		t.Fatalf("InitSupdLoggerWithRotation failed: %v", err)
	}
	supdLoggerMu.RLock()
	logger := supdLogger
	supdLoggerMu.RUnlock()
	if err := CloseSupdLogger(); err != nil {
		t.Fatalf("CloseSupdLogger failed: %v", err)
	}
	msg := []byte("after close line\n")
	n, err := logger.Write(msg)
	if err != nil || n != len(msg) {
		t.Fatalf("expected (%d, nil) after close, got (%d, %v)", len(msg), n, err)
	}
}
