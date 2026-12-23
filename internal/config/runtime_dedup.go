package config

import (
	"strings"
	"sync"
)

// runtimeWarnDedup 对"运行时不可用"的 WARN 做进程内去重。
//
// 背景（运行时优化方案 §3.5）：BuildRegistry 在启动、API 列表轮询、服务启动、
// 扩展执行、热重载等路径都会被反复调用，每次 ValidateAll 都会对同一不可用
// runtime 输出一条 slog.Warn，导致日志刷屏。
//
// 规则：
//   - 以 source+alias+path+reason 为 key；同一 key 全进程只 WARN 一次；
//   - path/reason 变化 → 新 key，允许再次 WARN；
//   - 运行时恢复可用 → 清除该 runtime 的已记录 key，再次不可用时可重新 WARN；
//
// 仅影响日志输出，不改变 RuntimeEntry 的 Available 等字段与解析结果。
var runtimeWarnDedup = struct {
	mu   sync.Mutex
	seen map[string]bool
}{seen: make(map[string]bool)}

// runtimeWarnKey 构造去重 key。
func runtimeWarnKey(entry *RuntimeEntry) string {
	return string(entry.Source) + "|" + entry.Alias + "|" + entry.Path + "|" + entry.UnavailableReason
}

// warnRuntimeOnce 若该 key 尚未输出过 WARN 则返回 true（并标记已输出）。
// 当运行时恢复可用时由调用方调用 clearRuntimeWarn 清除记录。
func warnRuntimeOnce(entry *RuntimeEntry) bool {
	key := runtimeWarnKey(entry)
	runtimeWarnDedup.mu.Lock()
	defer runtimeWarnDedup.mu.Unlock()
	if runtimeWarnDedup.seen[key] {
		return false
	}
	runtimeWarnDedup.seen[key] = true
	return true
}

// clearRuntimeWarn 清除某运行时（按 source|alias|path 前缀）的已记录状态，
// 使其后续再不可用时能重新告警。按前缀匹配以便忽略 reason 差异。
func clearRuntimeWarn(entry *RuntimeEntry) {
	prefix := string(entry.Source) + "|" + entry.Alias + "|" + entry.Path + "|"
	runtimeWarnDedup.mu.Lock()
	for k := range runtimeWarnDedup.seen {
		if strings.HasPrefix(k, prefix) {
			delete(runtimeWarnDedup.seen, k)
		}
	}
	runtimeWarnDedup.mu.Unlock()
}

// pruneRuntimeWarnDedup 按本次活跃 runtime key 集合清理已删除/改名的去重记录（A-12-1）。
func pruneRuntimeWarnDedup(activeKeys map[string]bool) {
	runtimeWarnDedup.mu.Lock()
	for k := range runtimeWarnDedup.seen {
		if !activeKeys[k] {
			delete(runtimeWarnDedup.seen, k)
		}
	}
	runtimeWarnDedup.mu.Unlock()
}

// resetRuntimeWarnDedup 清空去重状态（测试辅助；也可用于进程内重置）。
func resetRuntimeWarnDedup() {
	runtimeWarnDedup.mu.Lock()
	runtimeWarnDedup.seen = make(map[string]bool)
	runtimeWarnDedup.mu.Unlock()
}