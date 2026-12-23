package watch

import (
	"testing"
	"time"
)

// L-02-001: 锚定 fsnotify 防抖锁定常量为 500ms（规格 §2.4.2）。
func TestDefaultDebounceIntervalLocked(t *testing.T) {
	if DefaultDebounceInterval != 500*time.Millisecond {
		t.Fatalf("DefaultDebounceInterval = %v, want 500ms", DefaultDebounceInterval)
	}
}
