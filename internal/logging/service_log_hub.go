package logging

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
)

// DefaultLogMaxSizeMB / DefaultLogMaxFiles 服务日志轮转默认值（与 config 校验保持一致）。
const (
	DefaultLogMaxSizeMB = 10
	DefaultLogMaxFiles  = 5
)

func normalizeRotation(maxSizeMB, maxFiles int) (int, int) {
	if maxSizeMB <= 0 {
		maxSizeMB = DefaultLogMaxSizeMB
	}
	if maxFiles <= 0 {
		maxFiles = DefaultLogMaxFiles
	}
	return maxSizeMB, maxFiles
}

// serviceLogSlot 管理单个服务的唯一 RotatingLogWriter、引用计数、关闭屏障与 post-flush 订阅通知。
// 锁序铁律：ServiceLogHub.mu -> slot.mu -> RotatingLogWriter.mu
// slot.notifyMu 为叶子锁：绝不在持有 notifyMu 时获取任何其他锁。
type serviceLogSlot struct {
	name        string
	dir         string
	currentPath string

	mu        sync.Mutex
	enabled   bool
	closed    bool
	removed   bool
	maxSizeMB int
	maxFiles  int
	refs      int
	writer    *RotatingLogWriter // enabled==false 或 refs==0 时恒为 nil
	closing   chan struct{}      // 非 nil 表示上一代 writer 正在锁外 Close()，新 Acquire 须等待 <-closing

	// 叶子锁区域：仅广播 post-flush 通知，绝不获取其他锁
	notifyMu sync.Mutex
	notifyCh chan struct{}
	waiters  atomic.Int32
}

func newServiceLogSlot(servicesLogDir, name string) *serviceLogSlot {
	dir := filepath.Join(servicesLogDir, name)
	return &serviceLogSlot{
		name:        name,
		dir:         dir,
		currentPath: filepath.Join(dir, "current"),
		enabled:     true,
		maxSizeMB:   DefaultLogMaxSizeMB,
		maxFiles:    DefaultLogMaxFiles,
		notifyCh:    make(chan struct{}),
	}
}

func (s *serviceLogSlot) broadcastFlushed() {
	s.notifyMu.Lock()
	ch := s.notifyCh
	s.notifyCh = make(chan struct{})
	s.notifyMu.Unlock()
	close(ch)
}

func (s *serviceLogSlot) subscribe() (<-chan struct{}, func()) {
	s.waiters.Add(1)
	s.notifyMu.Lock()
	ch := s.notifyCh
	s.notifyMu.Unlock()
	var once sync.Once
	cancel := func() {
		once.Do(func() {
			s.waiters.Add(-1)
		})
	}
	return ch, cancel
}

func (s *serviceLogSlot) ensureWriterLocked() *RotatingLogWriter {
	if !s.enabled || s.closed || s.removed {
		return nil
	}
	if s.writer != nil {
		return s.writer
	}
	if err := os.MkdirAll(s.dir, 0755); err != nil {
		stderrWarn("service log hub mkdir failed for "+s.name, err)
		return nil
	}
	rotator, err := NewRotatingLogWriter(s.currentPath, s.maxSizeMB, s.maxFiles)
	if err != nil {
		stderrWarn("service log hub open failed for "+s.name, err)
		return nil
	}
	rotator.setFlushHooks(s.broadcastFlushed, func() bool {
		return s.waiters.Load() > 0
	})
	s.writer = rotator
	return rotator
}

// ServiceLogHandle 每个持有者独占一个 handle，以 per-handle RWMutex 杜绝 Use-After-Release。
type ServiceLogHandle struct {
	mu       sync.RWMutex
	released bool
	slot     *serviceLogSlot
}

// Write 向受管服务日志写入字节（在 h.mu.RLock 保护下确保不会与 Release/Close 并发）。
func (h *ServiceLogHandle) Write(p []byte) (int, error) {
	if h == nil || h.slot == nil {
		return 0, nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.released {
		return 0, nil
	}
	s := h.slot
	s.mu.Lock()
	if !s.enabled {
		s.mu.Unlock()
		return 0, nil
	}
	w := s.ensureWriterLocked()
	s.mu.Unlock()
	if w == nil {
		return 0, nil
	}
	return w.Write(p)
}

// Release 释放一次引用；若 refs 归零，在锁外 Close writer 并解除 closing 屏障。
func (h *ServiceLogHandle) Release() error {
	if h == nil || h.slot == nil {
		return nil
	}
	h.mu.Lock()
	if h.released {
		h.mu.Unlock()
		return nil
	}
	h.released = true
	s := h.slot
	h.mu.Unlock()

	s.mu.Lock()
	if s.refs > 0 {
		s.refs--
	}
	if s.refs > 0 || s.writer == nil {
		s.mu.Unlock()
		return nil
	}
	w := s.writer
	s.writer = nil
	ch := make(chan struct{})
	s.closing = ch
	s.mu.Unlock()

	err := w.Close()

	s.mu.Lock()
	s.closing = nil
	s.mu.Unlock()
	close(ch)
	s.broadcastFlushed()
	return err
}

// LogPath 返回该 handle 对应的日志路径。
func (h *ServiceLogHandle) LogPath() string {
	if h == nil || h.slot == nil {
		return ""
	}
	return h.slot.currentPath
}

// Dropped 返回底层 writer 的磁盘满丢弃行数。
func (h *ServiceLogHandle) Dropped() int {
	if h == nil || h.slot == nil {
		return 0
	}
	s := h.slot
	s.mu.Lock()
	w := s.writer
	s.mu.Unlock()
	if w == nil {
		return 0
	}
	return w.Dropped()
}

// ServiceLogHub 是所有服务 current 日志文件的唯一 writer 所有者，
// 彻底消除 ServiceLogger / ExtensionLogger / writeServiceLog 三写者竞争（G-01-EX-01, A-13-EX-01）。
type ServiceLogHub struct {
	mu             sync.Mutex
	servicesLogDir string // 例如 <logDir>/services
	slots          map[string]*serviceLogSlot
	closed         bool
}

// NewServiceLogHub 创建服务日志中心；servicesLogDir 通常为 filepath.Join(logDir, "services")。
func NewServiceLogHub(servicesLogDir string) *ServiceLogHub {
	return &ServiceLogHub{
		servicesLogDir: servicesLogDir,
		slots:          make(map[string]*serviceLogSlot),
	}
}

func (h *ServiceLogHub) getOrCreateSlot(name string) *serviceLogSlot {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	s, ok := h.slots[name]
	if !ok {
		s = newServiceLogSlot(h.servicesLogDir, name)
		h.slots[name] = s
	}
	return s
}

func (h *ServiceLogHub) getSlot(name string) *serviceLogSlot {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.slots[name]
}

// Acquire 为指定服务获取一个独占引用句柄；若上一代 writer 正在锁外 Close()，会阻塞等待屏障解除。
func (h *ServiceLogHub) Acquire(name string) *ServiceLogHandle {
	for {
		s := h.getOrCreateSlot(name)
		if s == nil {
			return &ServiceLogHandle{released: true}
		}
		s.mu.Lock()
		ch := s.closing
		if ch != nil {
			s.mu.Unlock()
			<-ch
			continue
		}
		if s.closed {
			s.mu.Unlock()
			return &ServiceLogHandle{released: true}
		}
		if s.removed {
			s.mu.Unlock()
			continue
		}
		s.refs++
		s.mu.Unlock()
		return &ServiceLogHandle{slot: s}
	}
}

// AcquireWithConfig 原子地「获取句柄 + 应用配置」，消除 SyncServiceConfig 与 Acquire
// 之间的 TOCTOU：若并发 RemoveService 正在回收旧 slot，SyncServiceConfig 可能写到即将
// 销毁的旧 slot，随后 Acquire 重试拿到默认 enabled:true 的新 slot，导致 enabled=false
// 与轮转配置整体丢失。本方法在同一把 slot.mu 内完成配置写入与引用计数自增。
func (h *ServiceLogHub) AcquireWithConfig(name string, enabled bool, maxSizeMB, maxFiles int) *ServiceLogHandle {
	if h == nil {
		return &ServiceLogHandle{released: true}
	}
	ms, mf := normalizeRotation(maxSizeMB, maxFiles)
	for {
		s := h.getOrCreateSlot(name)
		if s == nil {
			return &ServiceLogHandle{released: true}
		}
		s.mu.Lock()
		ch := s.closing
		if ch != nil {
			s.mu.Unlock()
			<-ch
			continue
		}
		if s.closed {
			s.mu.Unlock()
			return &ServiceLogHandle{released: true}
		}
		if s.removed {
			s.mu.Unlock()
			continue
		}
		// 与 refs++ 同一临界区：配置一定落在本 handle 实际引用的 slot 上
		s.enabled = enabled
		s.maxSizeMB = ms
		s.maxFiles = mf
		w := s.writer
		s.refs++
		s.mu.Unlock()
		// writer 已存在时同步轮转参数（锁外调用，避免持 slot.mu 做文件 I/O）
		if w != nil {
			w.SetRotation(ms, mf)
		}
		return &ServiceLogHandle{slot: s}
	}
}

// SyncServiceConfig 并发安全同步服务的日志开关与轮转参数（<=0 自动归一化为默认值 10/5）。
// 注意：创建新 logger 时应优先使用 AcquireWithConfig，避免与 slot 回收竞态。
func (h *ServiceLogHub) SyncServiceConfig(name string, enabled bool, maxSizeMB, maxFiles int) {
	if h == nil {
		return
	}
	ms, mf := normalizeRotation(maxSizeMB, maxFiles)
	s := h.getOrCreateSlot(name)
	if s == nil {
		return
	}
	s.mu.Lock()
	s.enabled = enabled
	s.maxSizeMB = ms
	s.maxFiles = mf
	w := s.writer
	s.mu.Unlock()
	if w != nil {
		w.SetRotation(ms, mf)
	}
}

// WriteServiceLine 零星写入硬不变量（防 A-13-EX-01 fd/ticker 泄漏）：
// 若 enabled==false 立即返回 0 磁盘开销；否则短暂 Acquire → Write → defer Release，
// refs 归零时立即在锁外 Close writer 并释放 fd 与 flushLoop。
func (h *ServiceLogHub) WriteServiceLine(name string, line []byte) error {
	if h == nil || len(line) == 0 {
		return nil
	}
	s := h.getSlot(name)
	if s != nil {
		s.mu.Lock()
		en := s.enabled
		s.mu.Unlock()
		if !en {
			return nil
		}
	}
	handle := h.Acquire(name)
	defer func() {
		if cerr := handle.Release(); cerr != nil {
			stderrWarn("WriteServiceLine release failed for "+name, cerr)
		}
	}()
	_, err := handle.Write(line)
	return err
}

// Subscribe 订阅指定服务日志文件的 post-flush 唤醒信号；调用方须在退出前调用返回的 cancel。
func (h *ServiceLogHub) Subscribe(name string) (<-chan struct{}, func()) {
	if h == nil {
		return nil, func() {}
	}
	s := h.getOrCreateSlot(name)
	if s == nil {
		return nil, func() {}
	}
	return s.subscribe()
}

// RemoveService 删除已卸载服务的槽位（若仍有在途 writer 或 Release 关闭屏障，会在锁外等待并关闭）。
func (h *ServiceLogHub) RemoveService(name string) error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	s, ok := h.slots[name]
	h.mu.Unlock()
	if !ok {
		return nil
	}
	var (
		w  *RotatingLogWriter
		ch chan struct{}
	)
	for {
		s.mu.Lock()
		if s.closing != nil {
			waitCh := s.closing
			s.mu.Unlock()
			<-waitCh
			continue
		}
		if s.removed || s.closed {
			s.mu.Unlock()
			return nil
		}
		w = s.writer
		s.writer = nil
		s.enabled = false
		s.removed = true
		ch = make(chan struct{})
		s.closing = ch
		s.mu.Unlock()
		break
	}
	var err error
	if w != nil {
		err = w.Close()
	}
	// 先确保旧 writer 完全关闭后再从 h.slots 摘除，阻断并发重建服务同时打开同一 current 文件
	h.mu.Lock()
	if h.slots[name] == s {
		delete(h.slots, name)
	}
	h.mu.Unlock()
	s.mu.Lock()
	s.closing = nil
	s.mu.Unlock()
	close(ch)
	s.broadcastFlushed()
	return err
}

// CloseAll 在 supd 优雅关机末尾关闭全部服务日志槽并排空缓冲（等待在途 Release 屏障）。
func (h *ServiceLogHub) CloseAll() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	h.closed = true
	slots := make([]*serviceLogSlot, 0, len(h.slots))
	for _, s := range h.slots {
		slots = append(slots, s)
	}
	h.slots = make(map[string]*serviceLogSlot)
	h.mu.Unlock()

	var firstErr error
	for _, s := range slots {
		var (
			w  *RotatingLogWriter
			ch chan struct{}
		)
		for {
			s.mu.Lock()
			if s.closing != nil {
				waitCh := s.closing
				s.mu.Unlock()
				<-waitCh
				continue
			}
			w = s.writer
			s.writer = nil
			s.enabled = false
			s.closed = true
			ch = make(chan struct{})
			s.closing = ch
			s.mu.Unlock()
			break
		}
		if w != nil {
			if err := w.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		s.mu.Lock()
		s.closing = nil
		s.mu.Unlock()
		close(ch)
		s.broadcastFlushed()
	}
	return firstErr
}

// IsEnabled 查询服务当前是否启用日志落盘。
func (h *ServiceLogHub) IsEnabled(name string) bool {
	if h == nil {
		return true
	}
	s := h.getSlot(name)
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.enabled
}

// ServiceLogPath 返回服务日志路径。
func (h *ServiceLogHub) ServiceLogPath(name string) string {
	return filepath.Join(h.servicesLogDir, name, "current")
}

// --- RunLogHub（按 runID 索引的扩展任务日志 post-flush 唤醒中心，G-02-01）---

type runLogSlot struct {
	mu         sync.Mutex
	writer     *LogWriter
	registered bool // 仅在 h.mu 锁下读写
	notifyMu   sync.Mutex
	notifyCh   chan struct{}
	waiters    atomic.Int32
}

func (s *runLogSlot) broadcast() {
	s.notifyMu.Lock()
	ch := s.notifyCh
	s.notifyCh = make(chan struct{})
	s.notifyMu.Unlock()
	close(ch)
}

func (s *runLogSlot) subscribe() (<-chan struct{}, func()) {
	s.waiters.Add(1)
	s.notifyMu.Lock()
	ch := s.notifyCh
	s.notifyMu.Unlock()
	var once sync.Once
	cancel := func() {
		once.Do(func() {
			s.waiters.Add(-1)
		})
	}
	return ch, cancel
}

// RunLogHub 按 runID 管理扩展任务日志的长轮询 post-flush 唤醒（覆盖全局与服务级扩展）。
type RunLogHub struct {
	mu    sync.Mutex
	slots map[string]*runLogSlot
}

// NewRunLogHub 创建扩展任务日志唤醒中心。
func NewRunLogHub() *RunLogHub {
	return &RunLogHub{slots: make(map[string]*runLogSlot)}
}

func (h *RunLogHub) getOrCreateLocked(runID string) *runLogSlot {
	s, ok := h.slots[runID]
	if !ok {
		s = &runLogSlot{notifyCh: make(chan struct{})}
		h.slots[runID] = s
	}
	return s
}

// RegisterRun 注册一个运行中扩展任务的底层 LogWriter。
func (h *RunLogHub) RegisterRun(runID string, lw *LogWriter) {
	if h == nil || runID == "" || lw == nil {
		return
	}
	h.mu.Lock()
	s := h.getOrCreateLocked(runID)
	s.registered = true
	h.mu.Unlock()
	s.mu.Lock()
	s.writer = lw
	s.mu.Unlock()
	lw.setFlushHooks(s.broadcast, func() bool {
		return s.waiters.Load() > 0
	})
}

// UnregisterRun 注销已结束扩展任务并广播唤醒所有挂起的长轮询 waiter。
func (h *RunLogHub) UnregisterRun(runID string) {
	if h == nil || runID == "" {
		return
	}
	h.mu.Lock()
	s, ok := h.slots[runID]
	if ok {
		s.registered = false
		delete(h.slots, runID)
	}
	h.mu.Unlock()
	if !ok {
		return
	}
	s.mu.Lock()
	lw := s.writer
	s.writer = nil
	s.mu.Unlock()
	if lw != nil {
		lw.setFlushHooks(nil, nil)
	}
	s.broadcast()
}

// SubscribeRun 订阅指定 runID 的 post-flush 或结束唤醒信号。
// 若 runID 未注册（已结束或不存在），取消订阅时自动清理临时槽位，避免内存泄漏。
func (h *RunLogHub) SubscribeRun(runID string) (<-chan struct{}, func()) {
	if h == nil || runID == "" {
		return nil, func() {}
	}
	h.mu.Lock()
	s := h.getOrCreateLocked(runID)
	ch, innerCancel := s.subscribe()
	h.mu.Unlock()
	var once sync.Once
	cancel := func() {
		once.Do(func() {
			innerCancel()
			if s.waiters.Load() == 0 {
				h.mu.Lock()
				if cur, ok := h.slots[runID]; ok && cur == s && !s.registered && s.waiters.Load() == 0 {
					delete(h.slots, runID)
				}
				h.mu.Unlock()
			}
		})
	}
	return ch, cancel
}
