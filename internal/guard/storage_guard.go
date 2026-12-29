package guard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/safego"
)

const (
	maxDirScanInodes   = 100_000
	maxDirScanDuration = 3 * time.Second
)

// ErrServicesProviderUnavailable 当 StorageGuard 未注入服务列表 provider 时返回。
var ErrServicesProviderUnavailable = errors.New("services provider unavailable")

// SubdirUsage 服务目录下占用最高的子目录摘要。
type SubdirUsage struct {
	Name       string  `json:"name"`
	SizeBytes  int64   `json:"size_bytes"`
	SizeMB     float64 `json:"size_mb"`
	FileCount  int     `json:"file_count"`
}

// ServiceStorageEntry 单个服务目录空间占用统计缓存项。
type ServiceStorageEntry struct {
	ServiceName      string        `json:"service_name"`
	DirPath          string        `json:"dir_path"`
	AllocatedBytes   int64         `json:"allocated_bytes"` // 真实物理块占用（Blocks*512），防稀疏文件误报
	AllocatedMB      float64       `json:"allocated_mb"`
	LogicalBytes     int64         `json:"logical_bytes"`
	FileCount        int           `json:"file_count"`
	Truncated        bool          `json:"truncated"` // 达到 10 万 inode 或 3s 上限时置 true
	QuotaMB          int           `json:"quota_mb"`
	OnDiskExceeded   string        `json:"on_disk_exceeded,omitempty"` // alert | stop
	QuotaPercent     float64       `json:"quota_percent,omitempty"`
	QuotaExceeded    bool          `json:"quota_exceeded"`
	RecentWriteMB    float64       `json:"recent_write_mb,omitempty"` // /proc/<pid>/io 观测到的累计增量
	TopSubdirs       []SubdirUsage `json:"top_subdirs"`
	LastScannedAt    string        `json:"last_scanned_at,omitempty"`
	ScanDurationMs   int64         `json:"scan_duration_ms,omitempty"`
	NeverScanned     bool          `json:"never_scanned"`
}

// PartitionStorageStatus 工作目录所在分区零 I/O 水位快照。
type PartitionStorageStatus struct {
	Path            string  `json:"path"`
	TotalMB         float64 `json:"total_mb"`
	UsedMB          float64 `json:"used_mb"`
	FreeMB          float64 `json:"free_mb"`
	UsedPercent     float64 `json:"used_percent"`
	Level           string  `json:"level"` // ok | warning | critical
	WarnPercent     int     `json:"warn_percent"`
	CriticalPercent int     `json:"critical_percent"`
}

// StorageOverviewResponse GET /api/system/storage 完整响应。
type StorageOverviewResponse struct {
	Enabled   bool                      `json:"enabled"`
	Config    config.StorageGuardConfig `json:"config"`
	Partition PartitionStorageStatus    `json:"partition"`
	Services  []ServiceStorageEntry     `json:"services"`
	TotalMB   float64                   `json:"total_services_mb"`
}

const storageCacheVersion = 1

type persistedStorageCache struct {
	Version   int                            `json:"version"`
	UpdatedAt string                         `json:"updated_at"`
	Services  map[string]ServiceStorageEntry `json:"services"`
}

// StorageGuardHooks 外部回调，解耦 core/api/store。
type StorageGuardHooks struct {
	GetServices   func() map[string]ServiceMeta
	OnStopService func(serviceName string) error
	OnNotify      func(level, content string)
	OnEvent       func(payload map[string]any)
}

// StorageGuard 零空转唤醒的服务目录空间统计与防爆盘引擎。
type StorageGuard struct {
	mu           sync.Mutex
	scanMu       sync.Mutex // singleflight 串行化后台目录扫描，防止并发 IOPS 抖动
	baseDir      string
	logDir       string
	cfg          config.StorageGuardConfig
	snapEngine   *ProcessSnapshotEngine
	hooks        StorageGuardHooks

	entries          map[string]ServiceStorageEntry
	lastWriteBytes   map[string]uint64
	accumWriteBytes  map[string]uint64 // 跨服务重启累计写增量（防止重启归零丢失慢速写入）
	lastScanTime     map[string]time.Time
	quotaAlerted     map[string]bool
	stopping         map[string]bool // A15-01/02：防爆盘停服防重入标记
	lastPartFreeMB   float64
	partAlertLevel   string

	stopCh   chan struct{}
	wakeCh   chan struct{} // A-15-01: 配置/配额变更即时唤醒（容量 1，永不阻塞）
	stopped  chan struct{}
	stopOnce sync.Once
	started  bool
}

// NewStorageGuard 创建低唤醒目录空间防爆盘引擎（启动时仅加载持久化缓存，0 次全盘扫描）。
func NewStorageGuard(baseDir, logDir string, cfg config.StorageGuardConfig, snapEngine *ProcessSnapshotEngine, hooks StorageGuardHooks) *StorageGuard {
	sg := &StorageGuard{
		baseDir:         baseDir,
		logDir:          logDir,
		cfg:             cfg,
		snapEngine:      snapEngine,
		hooks:           hooks,
		entries:         make(map[string]ServiceStorageEntry),
		lastWriteBytes:  make(map[string]uint64),
		accumWriteBytes: make(map[string]uint64),
		lastScanTime:    make(map[string]time.Time),
		quotaAlerted:    make(map[string]bool),
		stopping:        make(map[string]bool),
		partAlertLevel:  "ok",
		stopCh:          make(chan struct{}),
		wakeCh:          make(chan struct{}, 1),
		stopped:         make(chan struct{}),
	}
	sg.loadCacheFromDisk()
	return sg
}

// NotifyPolicyChanged 非阻塞唤醒 runLoop 即时重评策略/配额变更（A-15-01）。
func (sg *StorageGuard) NotifyPolicyChanged() {
	if sg == nil || sg.wakeCh == nil {
		return
	}
	select {
	case sg.wakeCh <- struct{}{}:
	default:
	}
}

// Start 启动 60s 零磁盘 I/O 水位哨兵。
func (sg *StorageGuard) Start(ctx context.Context) {
	sg.mu.Lock()
	if sg.started {
		sg.mu.Unlock()
		return
	}
	sg.started = true
	sg.mu.Unlock()

	go sg.runLoop(ctx)
}

// Stop 停止哨兵协程。
func (sg *StorageGuard) Stop() {
	sg.mu.Lock()
	if !sg.started {
		sg.mu.Unlock()
		return
	}
	sg.mu.Unlock()
	sg.stopOnce.Do(func() {
		close(sg.stopCh)
	})
	<-sg.stopped
}

// UpdateConfig 运行期热更新配置并唤醒策略重评（A-15-01）。
func (sg *StorageGuard) UpdateConfig(cfg config.StorageGuardConfig) {
	sg.mu.Lock()
	sg.cfg = cfg
	sg.mu.Unlock()
	sg.NotifyPolicyChanged()
}

// ForgetService 删除服务后精准清理 5 张持久 map（绝不动在途防重入标记 sg.stopping，A-15-02）。
func (sg *StorageGuard) ForgetService(name string) {
	if sg == nil || name == "" {
		return
	}
	sg.mu.Lock()
	delete(sg.entries, name)
	delete(sg.lastWriteBytes, name)
	delete(sg.accumWriteBytes, name)
	delete(sg.lastScanTime, name)
	delete(sg.quotaAlerted, name)
	sg.mu.Unlock()
}

func (sg *StorageGuard) runLoop(ctx context.Context) {
	defer close(sg.stopped)
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-sg.stopCh:
			return
		case <-sg.wakeCh:
			safego.Run("storage-guard-wake", func() {
				sg.reevaluatePoliciesOnWake(ctx)
			})
		case <-ticker.C:
			sg.mu.Lock()
			enabled := sg.cfg.EffectiveEnabled()
			sg.mu.Unlock()
			if !enabled {
				continue
			}
			safego.Run("storage-guard-tick", func() {
				sg.tickCheck(ctx)
			})
		}
	}
}

// reevaluatePoliciesOnWake 在单次 sg.mu 临界区内零 I/O 重评缓存，仅对拟停服或未首扫服务定向重扫（A-15-01 / DEV-011）。
func (sg *StorageGuard) reevaluatePoliciesOnWake(ctx context.Context) {
	sg.mu.Lock()
	cfg := sg.cfg
	enabled := cfg.EffectiveEnabled()
	sg.mu.Unlock()
	if !enabled || sg.hooks.GetServices == nil {
		return
	}
	services := sg.hooks.GetServices()

	type alertItem struct {
		msg   string
		level string
	}
	var toScan []ServiceMeta
	var alerts []alertItem

	sg.mu.Lock()
	for name, sm := range services {
		entry, exists := sg.entries[name]
		projected := projectServiceEntry(name, sm, entry, exists, sg.baseDir, sg.cfg)
		if projected.QuotaMB > 0 && projected.NeverScanned {
			toScan = append(toScan, sm)
			continue
		}
		if exists {
			entry.QuotaMB = projected.QuotaMB
			entry.OnDiskExceeded = projected.OnDiskExceeded
			entry.QuotaPercent = projected.QuotaPercent
			entry.QuotaExceeded = projected.QuotaExceeded
			if !projected.QuotaExceeded {
				delete(sg.quotaAlerted, name)
				sg.entries[name] = entry
				continue
			}
			sg.entries[name] = entry
			isRunning := isServiceMetaActive(sm) || sm.State == "starting" || sm.State == "up" || sm.State == "ready"
			if projected.OnDiskExceeded == "stop" && isRunning {
				toScan = append(toScan, sm)
				continue
			}
			if !sg.quotaAlerted[name] {
				sg.quotaAlerted[name] = true
				msg := fmt.Sprintf("服务 %s 目录占用 %.1f MB 已超配额 %d MB（策略：%s）",
					name, projected.AllocatedMB, projected.QuotaMB, projected.OnDiskExceeded)
				alerts = append(alerts, alertItem{level: "warning", msg: msg})
			}
		}
	}
	sg.mu.Unlock()

	for _, a := range alerts {
		if sg.hooks.OnNotify != nil {
			sg.hooks.OnNotify(a.level, a.msg)
		}
	}
	for _, sm := range toScan {
		if ctx.Err() != nil {
			return
		}
		sg.scanAndEvaluateServiceCtx(ctx, sm, true)
	}
}

// tickCheck 仅使用纯内存 Statfs + /proc/<pid>/io write_bytes 判定是否需要定向扫描活跃写入服务。
func (sg *StorageGuard) tickCheck(ctx context.Context) {
	part := sg.ReadPartitionStatus()

	sg.mu.Lock()
	cfg := sg.cfg
	prevFree := sg.lastPartFreeMB
	sg.lastPartFreeMB = part.FreeMB
	prevLevel := sg.partAlertLevel
	sg.partAlertLevel = part.Level
	sg.mu.Unlock()

	// 分区水位跃升告警
	if part.Level != "ok" && part.Level != prevLevel {
		level := "warning"
		if part.Level == "critical" {
			level = "error"
		}
		msg := fmt.Sprintf("工作目录所在分区空间紧张：已用 %.1f%%（剩余 %.1f MB / 总计 %.1f MB）",
			part.UsedPercent, part.FreeMB, part.TotalMB)
		if sg.hooks.OnNotify != nil {
			sg.hooks.OnNotify(level, msg)
		}
		if sg.hooks.OnEvent != nil {
			sg.hooks.OnEvent(map[string]any{
				"category":     "storage_guard",
				"level":        part.Level,
				"used_percent": part.UsedPercent,
				"free_mb":      part.FreeMB,
				"message":      msg,
			})
		}
	}

	// 判断是否发生分区骤降（> 1GB）或处于紧急水位
	urgentPartition := part.Level != "ok" || (prevFree > 0 && prevFree-part.FreeMB > 1024)

	if sg.hooks.GetServices == nil {
		return
	}
	services := sg.hooks.GetServices()
	snap := sg.snapEngine.Snapshot(false)

	triggerBytes := uint64(cfg.WriteTriggerMB) * 1024 * 1024
	if triggerBytes == 0 {
		triggerBytes = 100 << 20
	}
	cooldown := time.Duration(cfg.MinRescanMinutes) * time.Minute
	if cooldown <= 0 {
		cooldown = 15 * time.Minute
	}

	// A15-03 修复：先在锁外读取各进程 /proc/<pid>/io 写字节数，避免持 sg.mu 做磁盘/proc I/O
	curWrites := make(map[string]uint64, len(services))
	for name, sm := range services {
		var curWrite uint64
		if isServiceMetaActive(sm) {
			for _, pid := range CollectServiceTreePIDs(snap, sm.PID, sm.PGID) {
				curWrite += readProcWriteBytes(pid)
			}
		}
		curWrites[name] = curWrite
	}

	var toScan []ServiceMeta
	now := time.Now()
	sg.mu.Lock()
	for name, sm := range services {
		curWrite := curWrites[name]
		prevWrite := sg.lastWriteBytes[name]
		var stepDelta uint64
		if curWrite >= prevWrite {
			stepDelta = curWrite - prevWrite
		} else {
			// 服务重启后 /proc/<pid>/io write_bytes 归零，累加新进程写入量避免丢失历史累计
			stepDelta = curWrite
		}
		sg.lastWriteBytes[name] = curWrite
		accum := sg.accumWriteBytes[name] + stepDelta
		sg.accumWriteBytes[name] = accum

		entry, hasEntry := sg.entries[name]
		neverScanned := !hasEntry || entry.NeverScanned
		// 更新展示用最近写入增量
		if hasEntry {
			entry.RecentWriteMB = float64(accum) / (1024 * 1024)
			sg.entries[name] = entry
		}

		quotaMB := sm.MaxDirSizeMB
		if quotaMB == 0 {
			quotaMB = cfg.DefaultServiceQuotaMB
		}
		effectiveTrigger := triggerBytes
		if quotaMB > 0 {
			// 小配额服务按配额 10%（下限 1MB）自适应触发，避免 1MB 配额需写满 100MB 才核验
			adaptive := uint64(quotaMB) * 1024 * 1024 / 10
			if adaptive < (1 << 20) {
				adaptive = 1 << 20
			}
			if adaptive < effectiveTrigger {
				effectiveTrigger = adaptive
			}
		}

		lastAt := sg.lastScanTime[name]
		// A-15-1：对显式/默认配额 >0 且从未扫描过的服务执行一次性基线首扫（绝不周期扫空闲盘，保 NAS 休眠）
		needBaselineScan := quotaMB > 0 && neverScanned
		needWriteScan := accum >= effectiveTrigger && now.Sub(lastAt) >= cooldown
		needUrgentScan := urgentPartition && now.Sub(lastAt) >= cooldown
		if needBaselineScan || needWriteScan || needUrgentScan {
			toScan = append(toScan, sm)
			sg.accumWriteBytes[name] = 0
		}
	}
	// P3 / A-15-02：仅清理不在当前 GetServices() 返回集合中的已删除服务的 5 张持久 map，
	// 绝不触碰活跃服务缓存（守住 DEV-011 低唤醒）且绝不清理在途 sg.stopping。
	for name := range sg.entries {
		if _, alive := services[name]; !alive {
			delete(sg.entries, name)
			delete(sg.lastWriteBytes, name)
			delete(sg.accumWriteBytes, name)
			delete(sg.lastScanTime, name)
			delete(sg.quotaAlerted, name)
		}
	}
	for name := range sg.lastWriteBytes {
		if _, alive := services[name]; !alive {
			delete(sg.lastWriteBytes, name)
			delete(sg.accumWriteBytes, name)
			delete(sg.lastScanTime, name)
			delete(sg.quotaAlerted, name)
		}
	}
	for name := range sg.accumWriteBytes {
		if _, alive := services[name]; !alive {
			delete(sg.accumWriteBytes, name)
			delete(sg.lastScanTime, name)
			delete(sg.quotaAlerted, name)
		}
	}
	for name := range sg.lastScanTime {
		if _, alive := services[name]; !alive {
			delete(sg.lastScanTime, name)
			delete(sg.quotaAlerted, name)
		}
	}
	for name := range sg.quotaAlerted {
		if _, alive := services[name]; !alive {
			delete(sg.quotaAlerted, name)
		}
	}
	sg.mu.Unlock()

	for _, sm := range toScan {
		if ctx.Err() != nil {
			return
		}
		sg.scanAndEvaluateServiceCtx(ctx, sm, true)
	}
}

// ReadPartitionStatus 纯内存读取工作目录所在分区水位（0 次物理寻道）。
func (sg *StorageGuard) ReadPartitionStatus() PartitionStorageStatus {
	sg.mu.Lock()
	warnPct := sg.cfg.DiskWarnPercent
	critPct := sg.cfg.DiskCriticalPercent
	sg.mu.Unlock()
	if warnPct <= 0 {
		warnPct = 85
	}
	if critPct <= warnPct {
		critPct = 95
	}

	st := PartitionStorageStatus{
		Path:            sg.baseDir,
		WarnPercent:     warnPct,
		CriticalPercent: critPct,
		Level:           "ok",
	}
	var stat syscall.Statfs_t
	if sg.baseDir != "" {
		if err := syscall.Statfs(sg.baseDir, &stat); err == nil && stat.Blocks > 0 && stat.Bsize > 0 {
			total := float64(stat.Blocks*uint64(stat.Bsize)) / (1024 * 1024)
			free := float64(stat.Bavail*uint64(stat.Bsize)) / (1024 * 1024)
			used := total - free
			if used < 0 {
				used = 0
			}
			pct := (used / total) * 100
			st.TotalMB = total
			st.UsedMB = used
			st.FreeMB = free
			st.UsedPercent = pct
			if pct >= float64(critPct) || free < 2048 {
				st.Level = "critical"
			} else if pct >= float64(warnPct) {
				st.Level = "warning"
			}
		}
	}
	return st
}

func projectServiceEntry(name string, sm ServiceMeta, entry ServiceStorageEntry, exists bool, baseDir string, cfg config.StorageGuardConfig) ServiceStorageEntry {
	if !exists {
		dir := sm.ServiceDir
		if dir == "" {
			dir = filepath.Join(baseDir, "services", name)
		}
		entry = ServiceStorageEntry{
			ServiceName:  name,
			DirPath:      dir,
			TopSubdirs:   []SubdirUsage{},
			NeverScanned: true,
		}
	}
	quota := sm.MaxDirSizeMB
	if quota == 0 {
		quota = cfg.DefaultServiceQuotaMB
	}
	entry.QuotaMB = quota
	entry.OnDiskExceeded = sm.OnDiskExceeded
	if entry.OnDiskExceeded == "" {
		entry.OnDiskExceeded = "alert"
	}
	if quota > 0 && !entry.NeverScanned {
		entry.QuotaPercent = (entry.AllocatedMB / float64(quota)) * 100
		entry.QuotaExceeded = entry.AllocatedMB >= float64(quota)
	} else {
		entry.QuotaPercent = 0
		entry.QuotaExceeded = false
	}
	return entry
}

// GetServiceEntries 批量返回所有服务实时投影视图（锁外仅调 1 次 GetServices，消除 O(N²) 与锁序倒置）。
func (sg *StorageGuard) GetServiceEntries() map[string]ServiceStorageEntry {
	services := map[string]ServiceMeta{}
	if sg.hooks.GetServices != nil {
		services = sg.hooks.GetServices()
	}
	sg.mu.Lock()
	defer sg.mu.Unlock()
	out := make(map[string]ServiceStorageEntry, len(services))
	for name, sm := range services {
		entry, exists := sg.entries[name]
		out[name] = projectServiceEntry(name, sm, entry, exists, sg.baseDir, sg.cfg)
	}
	return out
}

// GetOverview 返回所有服务的目录空间占用缓存快照（绝不触发隐式磁盘遍历）。
func (sg *StorageGuard) GetOverview() StorageOverviewResponse {
	part := sg.ReadPartitionStatus()
	services := map[string]ServiceMeta{}
	if sg.hooks.GetServices != nil {
		services = sg.hooks.GetServices()
	}

	sg.mu.Lock()
	cfg := sg.cfg
	out := make([]ServiceStorageEntry, 0, len(services))
	var totalMB float64
	for name, sm := range services {
		entry, ok := sg.entries[name]
		entry = projectServiceEntry(name, sm, entry, ok, sg.baseDir, cfg)
		totalMB += entry.AllocatedMB
		out = append(out, entry)
	}
	sg.mu.Unlock()

	sort.Slice(out, func(i, j int) bool {
		if out[i].AllocatedBytes != out[j].AllocatedBytes {
			return out[i].AllocatedBytes > out[j].AllocatedBytes
		}
		return out[i].ServiceName < out[j].ServiceName
	})

	return StorageOverviewResponse{
		Enabled:   cfg.EffectiveEnabled(),
		Config:    cfg,
		Partition: part,
		Services:  out,
		TotalMB:   totalMB,
	}
}

// GetServiceEntry 获取单个服务的最新实时投影（先在 sg.mu 外读取 hooks.GetServices，杜绝锁序倒置）。
func (sg *StorageGuard) GetServiceEntry(serviceName string) *ServiceStorageEntry {
	var sm ServiceMeta
	var hasSM bool
	if sg.hooks.GetServices != nil {
		services := sg.hooks.GetServices()
		sm, hasSM = services[serviceName]
	}
	sg.mu.Lock()
	defer sg.mu.Unlock()
	e, ok := sg.entries[serviceName]
	if !ok && !hasSM {
		return nil
	}
	if !hasSM {
		cp := e
		return &cp
	}
	projected := projectServiceEntry(serviceName, sm, e, ok, sg.baseDir, sg.cfg)
	return &projected
}

// RefreshService 用户手动点击刷新指定服务目录占用（或全部服务当 serviceName == ""）。
func (sg *StorageGuard) RefreshService(serviceName string) ([]ServiceStorageEntry, error) {
	return sg.RefreshServiceCtx(context.Background(), serviceName)
}

// RefreshServiceCtx 支持上下文取消与全量刷新预算（A-15-03）。
func (sg *StorageGuard) RefreshServiceCtx(ctx context.Context, serviceName string) ([]ServiceStorageEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if sg.hooks.GetServices == nil {
		return nil, ErrServicesProviderUnavailable
	}
	services := sg.hooks.GetServices()
	if serviceName != "" {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		sm, ok := services[serviceName]
		if !ok {
			return nil, fmt.Errorf("service %q not found", serviceName)
		}
		entry := sg.scanAndEvaluateServiceCtx(ctx, sm, true)
		// 中途取消：scanAndEvaluateServiceCtx 已确保不提交残缺结果；此处不落盘直接返回错误。
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return []ServiceStorageEntry{entry}, nil
	}
	res := make([]ServiceStorageEntry, 0, len(services))
	for _, sm := range services {
		if ctx.Err() != nil {
			// 取消路径不写盘：避免把部分服务的残缺扫描结果覆盖到持久化缓存
			return nil, ctx.Err()
		}
		entry := sg.scanAndEvaluateServiceCtx(ctx, sm, false)
		if ctx.Err() != nil {
			// 单个服务扫描中途被取消：丢弃该服务结果且不落盘
			return nil, ctx.Err()
		}
		res = append(res, entry)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// 全部服务均完整扫描成功后才落盘（单次写入，避免逐服务重复 I/O）
	sg.saveCacheToDisk()
	return res, nil
}

// scanAndEvaluateServiceCtx 在时间与 inode 双预算内扫描服务目录及日志目录占用并评估配额策略（alert/stop）。
// ctx 取消时绝不提交残缺扫描结果（不写 sg.entries/quotaAlerted、不落盘、不停服）。
func (sg *StorageGuard) scanAndEvaluateServiceCtx(ctx context.Context, sm ServiceMeta, persist bool) ServiceStorageEntry {
	sg.scanMu.Lock()

	dir := sm.ServiceDir
	if dir == "" {
		dir = filepath.Join(sg.baseDir, "services", sm.Name)
	}

	start := time.Now()
	// A-15-4 修复：服务目录与日志目录共享同一时间/inode 预算并合并 truncated 标志，同时尊重调用方 ctx 取消。
	deadline := start.Add(maxDirScanDuration)
	remainInodes := maxDirScanInodes
	allocBytes, logicalBytes, fileCount, truncated, topSubdirs, scanErr := boundedScanDirWithBudgetCtx(ctx, dir, deadline, &remainInodes)
	if scanErr != nil {
		// A-15-01: 扫描根不可用（权限不足/IO 错误/无效链接等）时严禁把 0 当成合法结果
		// 写入 sg.entries 或 storage_cache.json，也绝不触发 OnStopService。
		slog.Warn("service directory scan failed, preserving previous cache entry",
			"service", sm.Name, "dir", dir, "error", scanErr)
		sg.mu.Lock()
		prev, hasPrev := sg.entries[sm.Name]
		sg.mu.Unlock()
		sg.scanMu.Unlock()
		if hasPrev {
			return prev
		}
		return ServiceStorageEntry{ServiceName: sm.Name, DirPath: dir, NeverScanned: true}
	}
	// 同时统计该服务在 logDir 下的日志占用（日志目录不存在属正常情况）
	if sg.logDir != "" && remainInodes > 0 && time.Now().Before(deadline) && (ctx == nil || ctx.Err() == nil) {
		svcLogDir := filepath.Join(sg.logDir, "services", sm.Name)
		lAlloc, lLogical, lFiles, lTrunc, _, lErr := boundedScanDirWithBudgetCtx(ctx, svcLogDir, deadline, &remainInodes)
		if lErr != nil {
			if !os.IsNotExist(lErr) {
				truncated = true
				slog.Warn("service log directory scan failed", "service", sm.Name, "dir", svcLogDir, "error", lErr)
			}
		} else {
			if lTrunc {
				truncated = true
			}
			if lAlloc > 0 {
				allocBytes += lAlloc
				logicalBytes += lLogical
				fileCount += lFiles
				topSubdirs = append(topSubdirs, SubdirUsage{
					Name:      "(logs)",
					SizeBytes: lAlloc,
					SizeMB:    float64(lAlloc) / (1024 * 1024),
					FileCount: lFiles,
				})
				sort.Slice(topSubdirs, func(i, j int) bool { return topSubdirs[i].SizeBytes > topSubdirs[j].SizeBytes })
				if len(topSubdirs) > 3 {
					topSubdirs = topSubdirs[:3]
				}
			}
		}
	}

	sg.mu.Lock()
	// 中途取消（扫描被 ctx 打断）时，dir/log 统计是残缺的：绝不能写入 sg.entries、
	// 清零/置位 quotaAlerted、落盘缓存或触发 OnStopService，否则会污染内存与磁盘缓存
	// 并可能基于错误数据误停服务。此处直接返回空 entry（调用方会转成 ctx.Err()）。
	if ctx != nil && ctx.Err() != nil {
		sg.mu.Unlock()
		sg.scanMu.Unlock()
		return ServiceStorageEntry{ServiceName: sm.Name, DirPath: dir, NeverScanned: true}
	}
	quota := sm.MaxDirSizeMB
	if quota == 0 {
		quota = sg.cfg.DefaultServiceQuotaMB
	}
	action := sm.OnDiskExceeded
	if action == "" {
		action = "alert"
	}
	allocMB := float64(allocBytes) / (1024 * 1024)
	exceeded := quota > 0 && allocMB >= float64(quota)
	var quotaPct float64
	if quota > 0 {
		quotaPct = (allocMB / float64(quota)) * 100
	}

	entry := ServiceStorageEntry{
		ServiceName:    sm.Name,
		DirPath:        dir,
		AllocatedBytes: allocBytes,
		AllocatedMB:    allocMB,
		LogicalBytes:   logicalBytes,
		FileCount:      fileCount,
		Truncated:      truncated,
		QuotaMB:        quota,
		OnDiskExceeded: action,
		QuotaPercent:   quotaPct,
		QuotaExceeded:  exceeded,
		TopSubdirs:     topSubdirs,
		LastScannedAt:  time.Now().Format(time.RFC3339),
		ScanDurationMs: time.Since(start).Milliseconds(),
		NeverScanned:   false,
	}
	sg.entries[sm.Name] = entry
	sg.lastScanTime[sm.Name] = time.Now()
	alreadyAlerted := sg.quotaAlerted[sm.Name]
	if exceeded {
		sg.quotaAlerted[sm.Name] = true
	} else {
		delete(sg.quotaAlerted, sm.Name)
	}
	// A15-01 修复：将停服执行与告警去重解耦——只要超限且配置 stop 且服务处于运行态即触发停服（per-service stopping 防重入）
	isRunning := isServiceMetaActive(sm) || sm.State == "starting" || sm.State == "up" || sm.State == "ready"
	shouldStop := exceeded && action == "stop" && sg.hooks.OnStopService != nil && isRunning && !sg.stopping[sm.Name]
	if shouldStop {
		sg.stopping[sm.Name] = true
	}
	sg.mu.Unlock()

	if persist {
		sg.saveCacheToDisk()
	}
	// A15-02 修复：释放 scanMu 后再执行耗时的 OnStopService，避免停服阻塞其他目录扫描与刷新 API
	sg.scanMu.Unlock()

	var stopErr error
	if shouldStop {
		defer func() {
			sg.mu.Lock()
			delete(sg.stopping, sm.Name)
			sg.mu.Unlock()
		}()
		stopErr = sg.hooks.OnStopService(sm.Name)
		if stopErr != nil {
			slog.Warn("防爆盘自动停服失败", "service", sm.Name, "error", stopErr)
		}
	}

	// 超配额通知与事件（首次超限或新触发了自动停服时发送）
	if exceeded && (!alreadyAlerted || shouldStop) {
		topDesc := ""
		if len(topSubdirs) > 0 {
			topDesc = fmt.Sprintf("，最大目录: %s (%.1f MB)", topSubdirs[0].Name, topSubdirs[0].SizeMB)
		}
		msg := fmt.Sprintf("服务 %s 目录空间超限：已用 %.1f MB / 配额 %d MB%s", sm.Name, allocMB, quota, topDesc)
		if shouldStop {
			if stopErr != nil {
				msg += fmt.Sprintf("（自动停服失败: %v）", stopErr)
			} else {
				msg += "（已按 on_disk_exceeded=stop 自动优雅停服止血）"
			}
		}
		if sg.hooks.OnNotify != nil {
			sg.hooks.OnNotify("warning", msg)
		}
		if sg.hooks.OnEvent != nil {
			sg.hooks.OnEvent(map[string]any{
				"category": "storage_guard",
				"service":  sm.Name,
				"used_mb":  allocMB,
				"quota_mb": quota,
				"action":   action,
				"message":  msg,
			})
		}
	}
	return entry
}

// boundedScanDir 有界同设备物理块目录扫描器：
// 1. 严格 st_dev 同文件系统守卫（不跨进外挂大容量影视盘）
// 2. 不跟随软链接
// 3. 使用 Blocks*512 真实分配块（免疫 BT 稀疏文件误报）
// 4. 上限 100,000 文件条目或 3 秒耗时，每 256 项检查预算并微让步防 IOPS 抖动
func boundedScanDir(root string) (allocBytes, logicalBytes int64, fileCount int, truncated bool, topSubdirs []SubdirUsage) {
	remain := maxDirScanInodes
	return boundedScanDirWithBudget(root, time.Now().Add(maxDirScanDuration), &remain)
}

func boundedScanDirWithBudget(root string, deadline time.Time, remainInodes *int) (allocBytes, logicalBytes int64, fileCount int, truncated bool, topSubdirs []SubdirUsage) {
	allocBytes, logicalBytes, fileCount, truncated, topSubdirs, _ = boundedScanDirWithBudgetCtx(context.Background(), root, deadline, remainInodes)
	return
}

func boundedScanDirWithBudgetCtx(ctx context.Context, root string, deadline time.Time, remainInodes *int) (allocBytes, logicalBytes int64, fileCount int, truncated bool, topSubdirs []SubdirUsage, err error) {
	if ctx != nil && ctx.Err() != nil {
		return 0, 0, 0, true, []SubdirUsage{}, ctx.Err()
	}
	// A-15-01: 解析顶层服务目录（支持合法 symlink 服务目录），树内仍保持不跟随 symlink（§2.17.3 Blocks*512）。
	resolvedRoot, evalErr := filepath.EvalSymlinks(root)
	if evalErr != nil {
		return 0, 0, 0, false, []SubdirUsage{}, evalErr
	}
	rootInfo, statErr := os.Stat(resolvedRoot)
	if statErr != nil {
		return 0, 0, 0, false, []SubdirUsage{}, statErr
	}
	if !rootInfo.IsDir() {
		return 0, 0, 0, false, []SubdirUsage{}, fmt.Errorf("scan root is not a directory: %s", root)
	}
	var rootDev uint64
	if st, ok := rootInfo.Sys().(*syscall.Stat_t); ok {
		rootDev = uint64(st.Dev)
	}
	// A-15-3 修复：收集 root 下子挂载点（防同设备 bind mount 被跨入扫描）
	subMounts := listChildMountPoints(resolvedRoot)

	subdirSizes := make(map[string]*SubdirUsage)
	seenHardlinks := make(map[[2]uint64]struct{})
	inodes := 0
	errStop := fmt.Errorf("bounded_stop")
	var rootWalkErr error

	_ = filepath.WalkDir(resolvedRoot, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			if path == resolvedRoot {
				rootWalkErr = werr
				return werr
			}
			truncated = true
			slog.Warn("storage scan skipped unreadable entry", "path", path, "error", werr)
			return nil
		}
		inodes++
		if remainInodes != nil {
			*remainInodes--
			if *remainInodes <= 0 {
				truncated = true
				return errStop
			}
		}
		if inodes%64 == 0 {
			runtime.Gosched()
			if (ctx != nil && ctx.Err() != nil) || time.Now().After(deadline) {
				truncated = true
				return errStop
			}
		}
		if d.IsDir() && path != resolvedRoot {
			if _, isMount := subMounts[filepath.Clean(path)]; isMount {
				return filepath.SkipDir
			}
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			truncated = true
			slog.Warn("storage scan failed to stat entry", "path", path, "error", ierr)
			return nil
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && rootDev != 0 && uint64(st.Dev) != rootDev {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}

		// A-15-1 修复：稀疏文件按物理块 Blocks*512 计费（不再在 Blocks==0 时回退逻辑大小）。
		// A-15-2 修复：对 Nlink>1 的硬链接按 (dev, ino) 去重，避免重复计费。
		var aBytes int64
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			aBytes = st.Blocks * 512
			if st.Nlink > 1 {
				key := [2]uint64{uint64(st.Dev), uint64(st.Ino)}
				if _, seen := seenHardlinks[key]; seen {
					aBytes = 0
				} else {
					seenHardlinks[key] = struct{}{}
				}
			}
		} else {
			aBytes = info.Size()
		}
		allocBytes += aBytes
		logicalBytes += info.Size()
		fileCount++

		if rel, rerr := filepath.Rel(resolvedRoot, path); rerr == nil && rel != "." {
			topName := rel
			if idx := indexSep(rel); idx > 0 {
				topName = rel[:idx]
			} else {
				topName = "(根目录文件)"
			}
			su := subdirSizes[topName]
			if su == nil {
				su = &SubdirUsage{Name: topName}
				subdirSizes[topName] = su
			}
			su.SizeBytes += aBytes
			su.FileCount++
		}
		return nil
	})

	topSubdirs = make([]SubdirUsage, 0, len(subdirSizes))
	for _, su := range subdirSizes {
		su.SizeMB = float64(su.SizeBytes) / (1024 * 1024)
		topSubdirs = append(topSubdirs, *su)
	}
	sort.Slice(topSubdirs, func(i, j int) bool { return topSubdirs[i].SizeBytes > topSubdirs[j].SizeBytes })
	if len(topSubdirs) > 3 {
		topSubdirs = topSubdirs[:3]
	}
	return allocBytes, logicalBytes, fileCount, truncated, topSubdirs, rootWalkErr
}

func indexSep(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] == filepath.Separator {
			return i
		}
	}
	return -1
}

// listChildMountPoints 解析 /proc/self/mountinfo，返回严格位于 root 下的子挂载点路径（A-15-3）。
func listChildMountPoints(root string) map[string]struct{} {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil
	}
	cleanRoot := filepath.Clean(root)
	prefix := cleanRoot + string(filepath.Separator)
	out := make(map[string]struct{})
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		mp := strings.NewReplacer(
			`\040`, " ",
			`\011`, "\t",
			`\012`, "\n",
			`\134`, `\`,
		).Replace(fields[4])
		mp = filepath.Clean(mp)
		if strings.HasPrefix(mp, prefix) {
			out[mp] = struct{}{}
		}
	}
	return out
}

func (sg *StorageGuard) cachePath() string {
	return filepath.Join(sg.baseDir, ".supd", "storage_cache.json")
}

func (sg *StorageGuard) loadCacheFromDisk() {
	if sg.baseDir == "" {
		return
	}
	data, err := os.ReadFile(sg.cachePath())
	if err != nil {
		if !os.IsNotExist(err) {
			slog.Warn("read storage cache failed", "path", sg.cachePath(), "error", err)
		}
		return
	}
	var c persistedStorageCache
	if err := json.Unmarshal(data, &c); err != nil || c.Services == nil {
		if err != nil {
			slog.Warn("parse storage cache failed", "path", sg.cachePath(), "error", err)
		}
		return
	}
	// A-15-5：兼容旧版无 version 字段（0），拒绝未知新/不兼容缓存版本避免误读结构
	if c.Version != 0 && c.Version != storageCacheVersion {
		slog.Warn("storage cache version mismatch, ignoring cache", "path", sg.cachePath(), "got", c.Version, "want", storageCacheVersion)
		return
	}
	for k, v := range c.Services {
		// R-04-01: 校验缓存条目 DirPath 属于当前 baseDir/services/<k>，丢弃跨 workdir 拷贝的过期条目
		if v.DirPath != "" {
			expected := filepath.Clean(filepath.Join(sg.baseDir, "services", k))
			gotClean := filepath.Clean(v.DirPath)
			resolvedExpected, errE := filepath.EvalSymlinks(expected)
			resolvedGot, errG := filepath.EvalSymlinks(gotClean)
			match := gotClean == expected || (errE == nil && errG == nil && resolvedGot == resolvedExpected)
			if !match {
				slog.Warn("ignoring stale storage cache entry from different workdir",
					"service", k, "cached_dir", v.DirPath, "expected_dir", expected)
				continue
			}
		}
		sg.entries[k] = v
		if t, err := time.Parse(time.RFC3339, v.LastScannedAt); err == nil {
			sg.lastScanTime[k] = t
		}
	}
}

func (sg *StorageGuard) saveCacheToDisk() {
	if sg.baseDir == "" {
		return
	}
	sg.mu.Lock()
	cp := make(map[string]ServiceStorageEntry, len(sg.entries))
	for k, v := range sg.entries {
		cp[k] = v
	}
	sg.mu.Unlock()

	payload, err := json.Marshal(persistedStorageCache{
		Version:   storageCacheVersion,
		UpdatedAt: time.Now().Format(time.RFC3339),
		Services:  cp,
	})
	if err != nil {
		slog.Warn("marshal storage cache failed", "error", err)
		return
	}
	p := sg.cachePath()
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		slog.Warn("mkdir storage cache dir failed", "dir", filepath.Dir(p), "error", err)
		return
	}
	// A-15-001 修复：使用 CreateTemp 唯一临时文件替代固定 .tmp，消除并发 RefreshService 写入冲突
	f, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".tmp-*")
	if err != nil {
		slog.Warn("open storage cache tmp failed", "dir", filepath.Dir(p), "error", err)
		return
	}
	tmp := f.Name()
	if err := f.Chmod(0644); err != nil {
		slog.Warn("chmod storage cache tmp failed", "path", tmp, "error", err)
	}
	if _, err := f.Write(payload); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		slog.Warn("write storage cache tmp failed", "path", tmp, "error", err)
		return
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		slog.Warn("fsync storage cache tmp failed", "path", tmp, "error", err)
		return
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		slog.Warn("close storage cache tmp failed", "path", tmp, "error", err)
		return
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		slog.Warn("rename storage cache failed", "path", p, "error", err)
	}
}
