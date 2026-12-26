package safego

import (
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync/atomic"
)

var panicCount atomic.Int64

// PanicCount 返回进程生命周期内捕获的后台 panic 总次数（供诊断与测试断言）。
func PanicCount() int64 {
	return panicCount.Load()
}

// Run 在当前 goroutine 内执行 fn，捕获任意 panic 并记录完整堆栈后返回 recovered 值。
func Run(name string, fn func()) (recovered any) {
	if fn == nil {
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			recovered = r
			panicCount.Add(1)
			slog.Error("background panic recovered",
				"goroutine", name,
				"panic", fmt.Sprint(r),
				"stack", string(debug.Stack()),
			)
		}
	}()
	fn()
	return nil
}

// Go 在新 goroutine 中执行 fn，确保 panic 不会导致整个 supd 进程崩溃。
func Go(name string, fn func()) {
	if fn == nil {
		return
	}
	go func() {
		Run(name, fn)
	}()
}
