package extension

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ConcurrencyPolicy 并发策略类型
// REQ-F-018, 2.2.7: 4种并发策略，锁定不可新增
type ConcurrencyPolicy string

// maxSerializeQueue serialize 策略有界 FIFO 队列上限。
// 超过此值的新触发直接返回 TaskFailed，防止高频触发下 pending 无限堆积导致内存溢出。
// 数值选取：兼顾突发流量缓冲与资源占用，16 足以覆盖正常运维场景的排队需求。
const maxSerializeQueue = 16

const (
	// PolicyReplace 取消前任务，启动新任务（默认）
	PolicyReplace ConcurrencyPolicy = "replace"
	// PolicySerialize 排队，前任务完成后才跑新的
	PolicySerialize ConcurrencyPolicy = "serialize"
	// PolicyParallel 并行跑，不限数量
	PolicyParallel ConcurrencyPolicy = "parallel"
	// PolicyDebounce trailing debounce
	PolicyDebounce ConcurrencyPolicy = "debounce"
)

// ConcurrencyConfig 并发配置
// REQ-F-018, 2.2.7: concurrency 字段的解析结果
type ConcurrencyConfig struct {
	Policy     ConcurrencyPolicy
	DebounceMs int // 仅 debounce 时有效，如 5000 表示 5 秒
}

// ParseConcurrency 解析 concurrency 字符串为 ConcurrencyConfig
// REQ-F-018, 2.2.7: replace | serialize | parallel | debounce:Ns
// N 为 1-3600 的整数，单位秒；其他格式返回错误（由调用方处理）
func ParseConcurrency(s string) (ConcurrencyConfig, error) {
	switch s {
	case "", "replace":
		return ConcurrencyConfig{Policy: PolicyReplace}, nil
	case "serialize":
		return ConcurrencyConfig{Policy: PolicySerialize}, nil
	case "parallel":
		return ConcurrencyConfig{Policy: PolicyParallel}, nil
	}

	if strings.HasPrefix(s, "debounce:") {
		suffix := strings.TrimPrefix(s, "debounce:")
		// 仅支持 "Ns" 格式（规格 §2.2.7: N 为 1-3600 的整数，单位秒）
		if !strings.HasSuffix(suffix, "s") {
			return ConcurrencyConfig{Policy: PolicyReplace}, fmt.Errorf("concurrency: invalid debounce format %q, expected debounce:Ns", s)
		}
		numStr := strings.TrimSuffix(suffix, "s")
		n, err := strconv.Atoi(numStr)
		if err != nil {
			return ConcurrencyConfig{Policy: PolicyReplace}, fmt.Errorf("concurrency: invalid debounce format %q, N must be an integer", s)
		}
		// A-04-002: REQ-2.2.7 规定 N 为 1-3600 的整数
		if n < 1 || n > 3600 {
			return ConcurrencyConfig{Policy: PolicyReplace}, fmt.Errorf("concurrency: invalid debounce format %q, N must be 1-3600", s)
		}
		return ConcurrencyConfig{Policy: PolicyDebounce, DebounceMs: n * 1000}, nil
	}

	// 未知格式默认 replace（向后兼容）
	return ConcurrencyConfig{Policy: PolicyReplace}, nil
}

// runningTaskInfo 运行中任务的追踪信息
type runningTaskInfo struct {
	cancel    context.CancelFunc
	done      chan struct{}
	closeOnce sync.Once
}

// markDone 安全地关闭 done 通道（仅关闭一次）
func (i *runningTaskInfo) markDone() {
	i.closeOnce.Do(func() {
		close(i.done)
	})
}

// pendingRunInfo serialize 排队任务信息
type pendingRunInfo struct {
	runID     string
	parentCtx context.Context // 存储 Apply 调用时的父 context，确保取消传播
	execute   func(ctx context.Context) (*RunResult, error)
	resultCh  chan applyResult
}

// debouncePendingInfo debounce 待执行任务信息
type debouncePendingInfo struct {
	runID     string
	parentCtx context.Context // 绑定本次 Apply 的父 context，避免旧定时器误用过期 ctx
	execute   func(ctx context.Context) (*RunResult, error)
	resultCh  chan applyResult
}

// applyResult 执行结果
type applyResult struct {
	result *RunResult
	err    error
}

// ActionTracker 跟踪单个 action 的并发状态
// REQ-F-018, 2.2.7: 每个 action 独立跟踪并发状态
type ActionTracker struct {
	policy          ConcurrencyPolicy
	debounceMs      int
	runningRuns     map[string]*runningTaskInfo // 正在运行的 run_id → 任务信息
	pendingRuns     []*pendingRunInfo           // serialize 时的有界 FIFO 队列
	debouncePending *debouncePendingInfo        // debounce 时的待执行任务
	debouncer       *Debouncer                  // debounce 时的定时器
	retired         bool                        // 热重载删除扩展后标记为退役，拒收新任务
	onRetiredIdle   func()                      // 退役且无在途任务时回调清理 map 条目
	mu              sync.Mutex
}

// NewActionTracker 创建 ActionTracker
// REQ-F-018, 2.2.7: 根据 concurrency 策略创建追踪器
func NewActionTracker(policy ConcurrencyPolicy, debounceMs int) *ActionTracker {
	t := &ActionTracker{
		policy:      policy,
		debounceMs:  debounceMs,
		runningRuns: make(map[string]*runningTaskInfo),
	}
	if policy == PolicyDebounce {
		t.debouncer = NewDebouncer(time.Duration(debounceMs) * time.Millisecond)
	}
	return t
}

// Apply 根据 concurrency 策略执行任务
// REQ-F-018, 2.2.7: 同一 action 多次触发的行为由 concurrency 字段控制
// parentCtx: 父 context，取消时会传播到任务 context
func (t *ActionTracker) Apply(parentCtx context.Context, runID string, execute func(ctx context.Context) (*RunResult, error)) (*RunResult, error) {
	return t.ApplyWithQueuedHook(parentCtx, runID, nil, execute)
}

// ApplyWithQueuedHook 执行并发策略；当 serialize 策略将任务实际入队等待时在锁外触发 onQueued（E-06 / A-04-01）。
func (t *ActionTracker) ApplyWithQueuedHook(parentCtx context.Context, runID string, onQueued func(), execute func(ctx context.Context) (*RunResult, error)) (*RunResult, error) {
	t.mu.Lock()
	if t.retired {
		t.mu.Unlock()
		return &RunResult{RunID: runID, State: TaskCanceled, ResultLevel: "warning", ResultMsg: "extension retired"}, nil
	}
	policy := t.policy
	t.mu.Unlock()
	switch policy {
	case PolicyReplace:
		return t.applyReplace(parentCtx, runID, execute)
	case PolicySerialize:
		return t.applySerialize(parentCtx, runID, onQueued, execute)
	case PolicyParallel:
		return t.applyParallel(parentCtx, runID, execute)
	case PolicyDebounce:
		return t.applyDebounce(parentCtx, runID, execute)
	default:
		return t.applyReplace(parentCtx, runID, execute)
	}
}

// applyReplace 取消前任务，启动新任务
// REQ-F-018, 2.2.7: replace — 取消前任务（SIGTERM → 5 秒 → SIGKILL），启动新任务
// A-04-001/C-05-01 修复：executor.go 的 ctx.Done 路径已实现 SIGTERM→5s→SIGKILL 流程
// - Step 1: cancel context（executor 监听 ctx.Done() 后先发 SIGTERM，5s 不退再 SIGKILL）
// - Step 2: 等待旧任务退出，最多 5 秒（使用单一 deadline，总等待不超过 5s）
// - Step 3: 5 秒后仍未退出则不再等待，旧 goroutine 在进程退出后自行结束
func (t *ActionTracker) applyReplace(parentCtx context.Context, runID string, execute func(ctx context.Context) (*RunResult, error)) (*RunResult, error) {
	t.mu.Lock()
	if t.retired {
		t.mu.Unlock()
		return &RunResult{RunID: runID, State: TaskCanceled, ResultLevel: "warning", ResultMsg: "extension retired"}, nil
	}

	// Step 1: 取消所有运行中任务的 context
	// executor.go 监听 ctx.Done() 后先发 SIGTERM，5s 不退再 SIGKILL（C-05-01 修复）
	var dones []chan struct{}
	for rid, info := range t.runningRuns {
		info.cancel()
		dones = append(dones, info.done)
		delete(t.runningRuns, rid)
	}

	// 创建新任务的 context（派生自 parentCtx，确保父 context 取消时传播）
	ctx, cancel := context.WithCancel(parentCtx)
	info := &runningTaskInfo{
		cancel: cancel,
		done:   make(chan struct{}),
	}
	t.runningRuns[runID] = info

	t.mu.Unlock()

	// Step 2: 等待被取消的任务退出，最多 5 秒（规格 §2.2.7: SIGTERM → 5s → SIGKILL）
	// A-04-001: 使用单一 deadline 确保总等待时间不超过 5 秒（替代原先每任务各自 5s 的串行等待）
	if len(dones) > 0 {
		waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
		for _, done := range dones {
			select {
			case <-done:
				// 任务已正常退出
			case <-waitCtx.Done():
				// Step 3: 5 秒超时，不再等待剩余任务，继续执行新任务
				// 旧任务的 goroutine 会在进程退出后自行结束
			}
		}
		waitCancel()
	}

	// 执行新任务
	result, err := execute(ctx)

	// 清理
	info.markDone()
	t.mu.Lock()
	idleCb := t.releaseRunLocked(runID)
	t.mu.Unlock()
	if idleCb != nil {
		idleCb()
	}

	return result, err
}

// applySerialize 排队执行
// REQ-F-018, 2.2.7: serialize — 排队，前任务完成后才跑新的
func (t *ActionTracker) applySerialize(parentCtx context.Context, runID string, onQueued func(), execute func(ctx context.Context) (*RunResult, error)) (*RunResult, error) {
	resultCh := make(chan applyResult, 1)

	t.mu.Lock()
	if t.retired {
		t.mu.Unlock()
		return &RunResult{RunID: runID, State: TaskCanceled, ResultLevel: "warning", ResultMsg: "extension retired"}, nil
	}

	if len(t.runningRuns) == 0 {
		// 无运行中任务，直接执行
		ctx, cancel := context.WithCancel(parentCtx)
		info := &runningTaskInfo{
			cancel: cancel,
			done:   make(chan struct{}),
		}
		t.runningRuns[runID] = info
		t.mu.Unlock()

		result, err := execute(ctx)

		info.markDone()
		t.mu.Lock()
		delete(t.runningRuns, runID)
		// 检查是否有排队任务
		t.startPendingRunLocked()
		idleCb := t.takeRetiredIdleLocked()
		t.mu.Unlock()
		if idleCb != nil {
			idleCb()
		}

		return result, err
	}

	// 有运行中的任务，按到达顺序进入有界 FIFO。
	if len(t.pendingRuns) >= maxSerializeQueue {
		t.mu.Unlock()
		return &RunResult{RunID: runID, State: TaskFailed, ResultLevel: "error", ResultMsg: "serialize queue full"}, fmt.Errorf("serialize queue full")
	}
	pending := &pendingRunInfo{
		runID:     runID,
		parentCtx: parentCtx,
		execute:   execute,
		resultCh:  resultCh,
	}
	t.pendingRuns = append(t.pendingRuns, pending)
	t.mu.Unlock()
	if onQueued != nil {
		onQueued()
	}

	// 父 context 在执行前取消时，从队列移除并返回 canceled。
	select {
	case ar := <-resultCh:
		return ar.result, ar.err
	case <-parentCtx.Done():
		if t.cancelPendingRun(pending) {
			return &RunResult{RunID: runID, State: TaskCanceled}, nil
		}
		ar := <-resultCh
		return ar.result, ar.err
	}
}

// applyParallel 并行执行
// REQ-F-018, 2.2.7: parallel — 并行跑，不限数量
func (t *ActionTracker) applyParallel(parentCtx context.Context, runID string, execute func(ctx context.Context) (*RunResult, error)) (*RunResult, error) {
	t.mu.Lock()
	if t.retired {
		t.mu.Unlock()
		return &RunResult{RunID: runID, State: TaskCanceled, ResultLevel: "warning", ResultMsg: "extension retired"}, nil
	}

	ctx, cancel := context.WithCancel(parentCtx)
	info := &runningTaskInfo{
		cancel: cancel,
		done:   make(chan struct{}),
	}
	t.runningRuns[runID] = info

	t.mu.Unlock()

	result, err := execute(ctx)

	info.markDone()
	t.mu.Lock()
	idleCb := t.releaseRunLocked(runID)
	t.mu.Unlock()
	if idleCb != nil {
		idleCb()
	}

	return result, err
}

// applyDebounce trailing debounce 执行
// REQ-F-018, 2.2.7: debounce — trailing debounce，每次触发重设计时器，
// N秒内无新触发后执行最后一次触发的 action
func (t *ActionTracker) applyDebounce(parentCtx context.Context, runID string, execute func(ctx context.Context) (*RunResult, error)) (*RunResult, error) {
	resultCh := make(chan applyResult, 1)

	t.mu.Lock()
	if t.retired {
		t.mu.Unlock()
		return &RunResult{RunID: runID, State: TaskCanceled, ResultLevel: "warning", ResultMsg: "extension retired"}, nil
	}

	// B-05-001 修复：持锁复查策略与 debouncer 是否在热重载切换策略时变为 nil，避免 TOCTOU nil pointer panic
	if t.policy != PolicyDebounce || t.debouncer == nil {
		policy := t.policy
		t.mu.Unlock()
		switch policy {
		case PolicySerialize:
			return t.applySerialize(parentCtx, runID, nil, execute)
		case PolicyParallel:
			return t.applyParallel(parentCtx, runID, execute)
		default:
			return t.applyReplace(parentCtx, runID, execute)
		}
	}

	// 如果有之前的 debounce 待执行任务，取消它
	if t.debouncePending != nil {
		t.debouncePending.resultCh <- applyResult{
			result: &RunResult{
				RunID: t.debouncePending.runID,
				State: TaskCanceled,
			},
		}
	}

	// 设置新的 debounce 待执行任务
	pending := &debouncePendingInfo{
		runID:     runID,
		parentCtx: parentCtx,
		execute:   execute,
		resultCh:  resultCh,
	}
	t.debouncePending = pending

	// 重置 debounce 定时器（绑定 pending 实例指针，防止旧定时器跨代误吞新任务）
	t.debouncer.Reset(func() {
		t.executeDebouncePending(pending)
	})

	t.mu.Unlock()

	// 等待结果或响应父 context 取消（B-05-01）：
	// - 若仍在防抖等待期（t.debouncePending == pending），原子摘除并停表后立即返回 TaskCanceled；
	// - 否则说明已被替换/外部取消/已出队启动执行，阻塞等待 <-resultCh 获取真实终态（对齐 applySerialize）。
	select {
	case ar := <-resultCh:
		return ar.result, ar.err
	case <-parentCtx.Done():
		t.mu.Lock()
		removed := false
		if t.debouncePending == pending {
			t.debouncePending = nil
			if t.debouncer != nil {
				t.debouncer.Stop()
			}
			removed = true
		}
		t.mu.Unlock()
		if removed {
			return &RunResult{
				RunID: runID,
				State: TaskCanceled,
			}, parentCtx.Err()
		}
		ar := <-resultCh
		return ar.result, ar.err
	}
}

// executeDebouncePending 执行 debounce 待执行任务
// REQ-F-018, 2.2.7: debounce 计时到期触发执行时，
// 如有运行中的同 action 任务，按该扩展的 concurrency 策略处理（默认 replace）
func (t *ActionTracker) executeDebouncePending(target *debouncePendingInfo) {
	t.mu.Lock()
	if target == nil || t.debouncePending != target {
		t.mu.Unlock()
		return
	}

	pending := t.debouncePending
	t.debouncePending = nil

	// 如有运行中的任务，按 replace 策略取消
	// REQ-F-018, 2.2.7: debounce 到期时如有运行中任务按 concurrency 策略处理（默认 replace）
	var dones []chan struct{}
	for rid, info := range t.runningRuns {
		info.cancel()
		dones = append(dones, info.done)
		delete(t.runningRuns, rid)
	}

	// 创建新任务的 context（派生自 pending.parentCtx）
	ctx, cancel := context.WithCancel(pending.parentCtx)
	info := &runningTaskInfo{
		cancel: cancel,
		done:   make(chan struct{}),
	}
	t.runningRuns[pending.runID] = info

	t.mu.Unlock()
	defer cancel()

	// 等待被取消的任务退出，最多 5 秒
	// A-04-001 修复：使用单一 deadline 确保总等待时间不超过 5 秒（规格 §2.2.7: SIGTERM → 5s → SIGKILL）
	if len(dones) > 0 {
		waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
		for _, done := range dones {
			select {
			case <-done:
			case <-waitCtx.Done():
				// 5 秒超时，不再等待剩余任务
			}
		}
		waitCancel()
	}

	// 执行任务
	result, err := pending.execute(ctx)

	// 清理
	info.markDone()
	t.mu.Lock()
	idleCb := t.releaseRunLocked(pending.runID)
	t.mu.Unlock()
	if idleCb != nil {
		idleCb()
	}

	// 发送结果
	pending.resultCh <- applyResult{result: result, err: err}
}

// cancelPendingRun 在任务尚未执行时从 FIFO 队列移除。
func (t *ActionTracker) cancelPendingRun(target *pendingRunInfo) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i, pending := range t.pendingRuns {
		if pending == target {
			t.pendingRuns = append(t.pendingRuns[:i], t.pendingRuns[i+1:]...)
			return true
		}
	}
	return false
}

// startPendingRunLocked 从 FIFO 队首启动下一个 serialize 任务。
// 必须在持有 t.mu 的情况下调用。
func (t *ActionTracker) startPendingRunLocked() {
	if len(t.pendingRuns) == 0 || len(t.runningRuns) > 0 {
		return
	}

	pending := t.pendingRuns[0]
	t.pendingRuns = t.pendingRuns[1:]

	// 从排队任务存储的 parentCtx 派生 context（而非 context.Background()）
	ctx, cancel := context.WithCancel(pending.parentCtx)
	info := &runningTaskInfo{
		cancel: cancel,
		done:   make(chan struct{}),
	}
	t.runningRuns[pending.runID] = info

	// 在新 goroutine 中执行排队任务
	go func() {
		result, err := pending.execute(ctx)

		info.markDone()
		t.mu.Lock()
		delete(t.runningRuns, pending.runID)
		// 递归检查是否有更多排队任务
		t.startPendingRunLocked()
		idleCb := t.takeRetiredIdleLocked()
		t.mu.Unlock()
		if idleCb != nil {
			idleCb()
		}

		pending.resultCh <- applyResult{result: result, err: err}
	}()
}

// RunCompleted 标记任务完成
// REQ-F-018: 任务完成后从 runningRuns 中移除；
// serialize 时检查是否有 pendingRun，有则执行
func (t *ActionTracker) RunCompleted(runID string, result *RunResult) {
	t.mu.Lock()

	info, ok := t.runningRuns[runID]
	if !ok {
		t.mu.Unlock()
		return
	}

	info.markDone()
	delete(t.runningRuns, runID)

	// serialize 时检查是否有排队任务
	if t.policy == PolicySerialize {
		t.startPendingRunLocked()
	}
	idleCb := t.takeRetiredIdleLocked()
	t.mu.Unlock()
	if idleCb != nil {
		idleCb()
	}
}

// CancelRunning 取消指定运行（含 serialize/debounce 排队中的任务，A-04-02）
// REQ-F-018: 取消运行中或排队中的任务
// 返回 true 表示找到并取消了对应任务，false 表示未找到
func (t *ActionTracker) CancelRunning(runID string) bool {
	t.mu.Lock()
	if info, ok := t.runningRuns[runID]; ok {
		info.cancel()
		t.mu.Unlock()
		<-info.done
		return true
	}

	// A-04-02：检查 serialize 排队队列
	for i, pending := range t.pendingRuns {
		if pending.runID == runID {
			t.pendingRuns = append(t.pendingRuns[:i], t.pendingRuns[i+1:]...)
			t.mu.Unlock()
			pending.resultCh <- applyResult{
				result: &RunResult{RunID: runID, State: TaskCanceled},
			}
			return true
		}
	}

	// A-04-02：检查 debounce 等待中的任务
	if t.debouncePending != nil && t.debouncePending.runID == runID {
		pending := t.debouncePending
		t.debouncePending = nil
		if t.debouncer != nil {
			t.debouncer.Stop()
		}
		t.mu.Unlock()
		pending.resultCh <- applyResult{
			result: &RunResult{RunID: runID, State: TaskCanceled},
		}
		return true
	}

	t.mu.Unlock()
	return false
}

// releaseRunLocked 移除 runID 并检查是否已退役且空闲。须在持有 t.mu 时调用。
func (t *ActionTracker) releaseRunLocked(runID string) func() {
	delete(t.runningRuns, runID)
	return t.takeRetiredIdleLocked()
}

// takeRetiredIdleLocked 若 tracker 已退役且无运行/排队任务，取出并清空 onRetiredIdle 回调。
func (t *ActionTracker) takeRetiredIdleLocked() func() {
	if !t.retired || len(t.runningRuns) > 0 || len(t.pendingRuns) > 0 || t.debouncePending != nil {
		return nil
	}
	cb := t.onRetiredIdle
	t.onRetiredIdle = nil
	return cb
}

// IsRetired 返回 tracker 是否已被热重载标记为退役。
func (t *ActionTracker) IsRetired() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.retired
}

// MarkRetired 将 tracker 标记为退役：停止 debounce、取消 pending、拒收新任务。
// 若当前无运行中任务则立即返回 true；否则登记 onIdle 回调并在末任务退出后触发，返回 false。
func (t *ActionTracker) MarkRetired(onIdle func()) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.retired = true
	t.stopPendingLocked()
	if len(t.runningRuns) == 0 {
		return true
	}
	if onIdle != nil {
		t.onRetiredIdle = onIdle
	}
	return false
}

// stopPendingLocked 停止 debounce timer 并取消所有排队/防抖待执行任务。须持 t.mu。
func (t *ActionTracker) stopPendingLocked() {
	if t.debouncer != nil {
		t.debouncer.Stop()
	}
	for _, pending := range t.pendingRuns {
		pending.resultCh <- applyResult{
			result: &RunResult{RunID: pending.runID, State: TaskCanceled},
		}
	}
	t.pendingRuns = nil
	if t.debouncePending != nil {
		t.debouncePending.resultCh <- applyResult{
			result: &RunResult{
				RunID: t.debouncePending.runID,
				State: TaskCanceled,
			},
		}
		t.debouncePending = nil
	}
}

// Stop 停止 tracker，取消 debounce timer 和 pending 任务
// B-05-002: 热重载删除扩展时调用，避免 tracker 残留
// 注意：不取消运行中任务（让它们自然完成），符合"热重载不影响运行中服务"原则
func (t *ActionTracker) Stop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stopPendingLocked()
}

// HasRunning 是否有运行中的任务
// REQ-F-018: 检查是否有运行中的任务
func (t *ActionTracker) HasRunning() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	// A-04-001 修复：同时检查排队中的 serialize 任务与待触发的 debounce 任务
	return len(t.runningRuns) > 0 || len(t.pendingRuns) > 0 || t.debouncePending != nil
}

// trackerKey 唯一标识一个并发控制单元。
// 必须包含 service 维度：不同服务的同名扩展（同一 extension_name + action_id）
// 不得互相 replace/serialize/debounce（设计稿 Phase 0.1）。
type trackerKey struct {
	ServiceName   string
	ExtensionName string
	ActionID      string
}

// ConcurrencyManager 管理所有扩展的 action 追踪器
// REQ-F-018, 2.2.7: 多 action 之间互不阻塞，每个 action 独立跟踪并发状态
type ConcurrencyManager struct {
	trackers map[trackerKey]*ActionTracker // key = {serviceName, extName, actionID}
	mu       sync.RWMutex
	draining bool
}

// NewConcurrencyManager 创建 ConcurrencyManager
func NewConcurrencyManager() *ConcurrencyManager {
	return &ConcurrencyManager{
		trackers: make(map[trackerKey]*ActionTracker),
	}
}

// GetTracker 获取或创建指定扩展 action 的追踪器
// REQ-F-018, 2.2.7: 多 action 之间互不阻塞
// serviceName 为服务级扩展的服务名；全局扩展传空字符串 ""（设计稿 Phase 0.1 哨兵值）
func (m *ConcurrencyManager) GetTracker(serviceName, extName, actionID string, policy ConcurrencyPolicy, debounceMs int) *ActionTracker {
	key := trackerKey{ServiceName: serviceName, ExtensionName: extName, ActionID: actionID}

	m.mu.RLock()
	tracker, ok := m.trackers[key]
	m.mu.RUnlock()

	if ok && !tracker.IsRetired() {
		// A-04-001 修复：热重载修改 concurrency 策略或 debounce 秒数时同步刷新已有 tracker
		tracker.UpdatePolicy(policy, debounceMs)
		return tracker
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// Double-check after acquiring write lock
	tracker, ok = m.trackers[key]
	if ok && !tracker.IsRetired() {
		tracker.UpdatePolicy(policy, debounceMs)
		return tracker
	}

	tracker = NewActionTracker(policy, debounceMs)
	m.trackers[key] = tracker
	return tracker
}

// UpdatePolicy 并发安全地更新已有 tracker 的并发策略与防抖时长
func (t *ActionTracker) UpdatePolicy(policy ConcurrencyPolicy, debounceMs int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.policy = policy
	// A-04-1 修复：从 serialize 切换为其他策略时，取消并清空排队中的 pendingRuns，防止调用方永久阻塞
	if policy != PolicySerialize && len(t.pendingRuns) > 0 {
		for _, pr := range t.pendingRuns {
			pr.resultCh <- applyResult{
				result: &RunResult{
					RunID: pr.runID,
					State: TaskCanceled,
				},
			}
		}
		t.pendingRuns = nil
	}
	if policy == PolicyDebounce && debounceMs <= 0 {
		debounceMs = 1000
	}
	if debounceMs != t.debounceMs || (policy == PolicyDebounce && t.debouncer == nil) {
		t.debounceMs = debounceMs
		if t.debouncer != nil {
			t.debouncer.Stop()
		}
		// B-05-001 修复：停用旧 debouncer 时释放等待中的 debouncePending，防止调用方 goroutine 永久悬挂
		if t.debouncePending != nil {
			t.debouncePending.resultCh <- applyResult{
				result: &RunResult{
					RunID: t.debouncePending.runID,
					State: TaskCanceled,
				},
			}
			t.debouncePending = nil
		}
		if policy == PolicyDebounce && debounceMs > 0 {
			t.debouncer = NewDebouncer(time.Duration(debounceMs) * time.Millisecond)
		} else {
			t.debouncer = nil
		}
	}
}

// MarkDraining 标记关机阶段，并取消/清空尚未启动的 serialize/debounce pending 任务（B-05-EX-07）。
// 调用方应在提交新扩展任务前检查 IsDraining。
func (m *ConcurrencyManager) MarkDraining() {
	m.mu.Lock()
	m.draining = true
	trackers := make([]*ActionTracker, 0, len(m.trackers))
	for _, t := range m.trackers {
		trackers = append(trackers, t)
	}
	m.mu.Unlock()

	for _, t := range trackers {
		t.cancelPendingOnly()
	}
}

func (t *ActionTracker) cancelPendingOnly() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.debouncer != nil {
		t.debouncer.Stop()
	}
	for _, pending := range t.pendingRuns {
		select {
		case pending.resultCh <- applyResult{result: &RunResult{RunID: pending.runID, State: TaskCanceled}}:
		default:
		}
	}
	t.pendingRuns = nil
	if t.debouncePending != nil {
		select {
		case t.debouncePending.resultCh <- applyResult{result: &RunResult{RunID: t.debouncePending.runID, State: TaskCanceled}}:
		default:
		}
		t.debouncePending = nil
	}
}

// IsDraining 返回是否已进入关机阶段。
func (m *ConcurrencyManager) IsDraining() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.draining
}

// CancelRun 取消指定 runID 的运行任务
// N-03-001 修复：遍历所有 tracker 调用 CancelRunning，runID 全局唯一（UUID）
// B-05-001 修复：先在锁内获取 tracker 引用快照，释放锁后再等待 <-info.done，
// 避免持 RLock 阻塞 GetTracker 的写路径（创建新 tracker）
func (m *ConcurrencyManager) CancelRun(runID string) bool {
	m.mu.RLock()
	trackers := make([]*ActionTracker, 0, len(m.trackers))
	for _, tracker := range m.trackers {
		trackers = append(trackers, tracker)
	}
	m.mu.RUnlock()

	for _, tracker := range trackers {
		if tracker.CancelRunning(runID) {
			return true
		}
	}
	return false
}

// HasAnyRunning 检查是否存在运行中的任务
// B-04-002 修复：关机流程需判断是否有扩展任务在跑
func (m *ConcurrencyManager) HasAnyRunning() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, tracker := range m.trackers {
		if tracker.HasRunning() {
			return true
		}
	}
	return false
}

// HasRunningAndQueueFull 原子检查 tracker 是否正忙以及 serialize 队列是否已满（供 WP2-02/WP2-16 预检）。
func (t *ActionTracker) HasRunningAndQueueFull() (busy bool, queueFull bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	busy = len(t.runningRuns) > 0
	queueFull = t.policy == PolicySerialize && busy && len(t.pendingRuns) >= maxSerializeQueue
	return busy, queueFull
}

// PeekSerializeState 供 on_demand API 预检 serialize 忙碌与队列满状态（无副作用不创建 tracker）。
func (m *ConcurrencyManager) PeekSerializeState(serviceName, extName, actionID string) (busy bool, queueFull bool) {
	key := trackerKey{ServiceName: serviceName, ExtensionName: extName, ActionID: actionID}
	m.mu.RLock()
	tracker, ok := m.trackers[key]
	m.mu.RUnlock()
	if !ok {
		return false, false
	}
	return tracker.HasRunningAndQueueFull()
}

// IsExtensionRunning 检查指定扩展（按服务/全局作用域）当前是否有正在运行或排队等待的任务（D-07-2 修复）。
// serviceName == "" 表示全局扩展；serviceName != "" 表示服务级扩展。
func (m *ConcurrencyManager) IsExtensionRunning(serviceName, extName string) bool {
	m.mu.RLock()
	var trackers []*ActionTracker
	for key, tracker := range m.trackers {
		if key.ServiceName == serviceName && key.ExtensionName == extName {
			trackers = append(trackers, tracker)
		}
	}
	m.mu.RUnlock()
	for _, tracker := range trackers {
		if tracker.HasRunning() {
			return true
		}
	}
	return false
}

// HasRunningExtensionForService 检查指定服务下是否有任何服务级扩展正在运行或排队等待（D-04-01）。
func (m *ConcurrencyManager) HasRunningExtensionForService(serviceName string) bool {
	if m == nil || serviceName == "" {
		return false
	}
	m.mu.RLock()
	var trackers []*ActionTracker
	for key, tracker := range m.trackers {
		if key.ServiceName == serviceName {
			trackers = append(trackers, tracker)
		}
	}
	m.mu.RUnlock()
	for _, tracker := range trackers {
		if tracker.HasRunning() {
			return true
		}
	}
	return false
}

// RemoveExtension 移除指定服务下指定扩展的所有 tracker（热重载删除扩展时调用）
// B-05-002: 清理 trackers map 中指定扩展的条目，避免内存泄漏
// B-05-01 / R-N4: 若 tracker 仍有运行中任务，调用 MarkRetired 拒收新任务、停止 debounce，
// 并保留在 map 中直至末任务退出后自动摘除（校验指针相等避免误删同名新扩展）。
func (m *ConcurrencyManager) RemoveExtension(serviceName, extName string) {
	m.mu.Lock()
	for key, tracker := range m.trackers {
		if key.ServiceName == serviceName && key.ExtensionName == extName {
			k := key
			tr := tracker
			if tr.MarkRetired(func() {
				m.mu.Lock()
				if m.trackers[k] == tr {
					delete(m.trackers, k)
				}
				m.mu.Unlock()
			}) {
				delete(m.trackers, k)
			}
		}
	}
	m.mu.Unlock()
}

// WaitForAllRunning 等待所有运行中任务结束，最多等待 timeout
// B-04-002 / B-05-EX-07 修复：循环收集直到无运行中任务或 deadline 到期，防止遗漏快照后被提升的任务。
func (m *ConcurrencyManager) WaitForAllRunning(timeout time.Duration) int {
	deadlineTimer := time.NewTimer(timeout)
	defer deadlineTimer.Stop()
	for {
		m.mu.RLock()
		var dones []chan struct{}
		for _, tracker := range m.trackers {
			dones = append(dones, tracker.collectDones()...)
		}
		m.mu.RUnlock()

		if len(dones) == 0 {
			return 0
		}

		remaining := len(dones)
		for _, done := range dones {
			select {
			case <-done:
				remaining--
			case <-deadlineTimer.C:
				return remaining
			}
		}
	}
}

// collectDones 收集本 tracker 所有运行中任务的 done 通道（用于关机等待）
// B-04-002: 供 ConcurrencyManager.WaitForAllRunning 使用
func (t *ActionTracker) collectDones() []chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	dones := make([]chan struct{}, 0, len(t.runningRuns))
	for _, info := range t.runningRuns {
		dones = append(dones, info.done)
	}
	return dones
}
