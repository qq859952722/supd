package guard

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ProcKey 唯一标识一个进程实例（防 PID 复用误判）。
type ProcKey struct {
	PID            int   `json:"pid"`
	StartTimeTicks int64 `json:"start_time_ticks"`
}

// RawProc 单次 /proc 扫描得到的轻量进程基础信息。
type RawProc struct {
	PID            int
	PPID           int
	PGID           int
	SID            int
	Comm           string
	State          string
	StartTimeTicks int64
	CPUTicks       uint64 // utime + stime
	Threads        int
	RSSBytes       uint64
}

// RawSnapshot 单遍 /proc 扫描快照。
type RawSnapshot struct {
	TakenAt  time.Time
	BootTime int64
	Procs    map[int]*RawProc
	Children map[int][]int // ppid -> []childPID
}

// ProcDetail 供 API 与 UI 展示的增强进程详情（含 PSS/RSS、CPU%、FD、用户等）。
type ProcDetail struct {
	PID            int     `json:"pid"`
	PPID           int     `json:"ppid"`
	PGID           int     `json:"pgid"`
	StartTimeTicks int64   `json:"start_time_ticks"`
	User           string  `json:"user"`
	UID            int     `json:"uid"`
	Group          string  `json:"group"`
	GID            int     `json:"gid"`
	Command        string  `json:"command"`
	Comm           string  `json:"comm"`
	State          string  `json:"status"`
	CPUPercent     float64 `json:"cpu_percent"`
	MemoryMB       float64 `json:"memory_mb"`     // 优先 PSS，不可读时回退 RSS
	MemoryRSSMB    float64 `json:"memory_rss_mb"` // 原始 RSS
	MemoryMetric   string  `json:"memory_metric"` // "pss" | "rss"
	ThreadCount    int     `json:"thread_count"`
	FDCount        int     `json:"fd_count"`
	StartedAt      int64   `json:"started_at"` // Unix 毫秒时间戳
}

// ServiceResourceSummary 多进程整树聚合后的服务资源占用摘要。
type ServiceResourceSummary struct {
	CPUPercent         float64      `json:"cpu_percent"`
	MemoryMB           float64      `json:"memory_mb"`     // 整树 PSS（优先）或 RSS
	MemoryRSSMB        float64      `json:"memory_rss_mb"` // 整树 RSS 合计
	MemoryMetric       string       `json:"memory_metric"` // "pss" | "rss"
	MemoryPercent      float64      `json:"memory_percent"`
	ProcessCount       int          `json:"process_count"`
	ThreadCount        int          `json:"thread_count"`
	ZombieCount        int          `json:"zombie_count"`
	FDCount            int          `json:"fd_count"`
	NoFileLimit        uint64       `json:"nofile_limit,omitempty"`
	WriteBytes         uint64       `json:"write_bytes,omitempty"`
	DeletedOpenMB      float64      `json:"deleted_open_mb,omitempty"`
	DeletedOpenFiles   []string     `json:"deleted_open_files,omitempty"`
	EscapedOrphanCount int          `json:"escaped_orphan_count,omitempty"`
	EscapedOrphanMemMB float64      `json:"escaped_orphan_mem_mb,omitempty"`
	Processes          []ProcDetail `json:"-"`
}

// DeletedFileLeak 描述被活进程持有句柄的已删除大文件（du 看不到但 df 占满空间）。
type DeletedFileLeak struct {
	PID         int     `json:"pid"`
	Comm        string  `json:"comm"`
	ServiceName string  `json:"service_name,omitempty"`
	IsOrphan    bool    `json:"is_orphan"`
	Path        string  `json:"path"`
	SizeMB      float64 `json:"size_mb"`
}

type cpuSample struct {
	ticks uint64
	at    time.Time
	pct   float64
}

type pssSample struct {
	bytes uint64
	at    time.Time
}

// ProcessSnapshotEngine 统一单遍 /proc 拓扑与资源快照引擎（2s 热缓存 + 5s PSS 缓存 + CPU 差值计算）。
type ProcessSnapshotEngine struct {
	mu           sync.Mutex
	lastSnap     *RawSnapshot
	inFlight     chan struct{} // G06-01：single-flight 在途扫描完成通知
	snapTTL      time.Duration
	bootTime     int64
	pageSize     uint64
	clkTck       float64
	cpuPrev      map[ProcKey]cpuSample
	pssCache     map[ProcKey]pssSample
	uidNameCache map[int]string
	gidNameCache map[int]string
}

// NewProcessSnapshotEngine 创建进程快照引擎。
func NewProcessSnapshotEngine() *ProcessSnapshotEngine {
	return &ProcessSnapshotEngine{
		snapTTL:      2 * time.Second,
		bootTime:     readBootTimeSec(),
		pageSize:     uint64(os.Getpagesize()),
		clkTck:       100.0, // Linux USER_HZ=100
		cpuPrev:      make(map[ProcKey]cpuSample),
		pssCache:     make(map[ProcKey]pssSample),
		uidNameCache: make(map[int]string),
		gidNameCache: make(map[int]string),
	}
}

// Snapshot 获取最新的单遍 /proc 进程拓扑快照（2s 内命中缓存，force=true 强制重扫）。
// G06-01：对 force=false 复用在途 single-flight 扫描；force=true 必须等待在途扫描完成后另起新扫描，
// 守住 SIGSTOP 冻结后捕获新 fork 子进程的因果时序。
func (e *ProcessSnapshotEngine) Snapshot(force bool) *RawSnapshot {
	for {
		e.mu.Lock()
		if !force && e.lastSnap != nil && time.Since(e.lastSnap.TakenAt) < e.snapTTL {
			snap := e.lastSnap
			e.mu.Unlock()
			return snap
		}
		if e.inFlight != nil {
			waitCh := e.inFlight
			e.mu.Unlock()
			<-waitCh
			if !force {
				e.mu.Lock()
				if e.lastSnap != nil {
					snap := e.lastSnap
					e.mu.Unlock()
					return snap
				}
				e.mu.Unlock()
			}
			continue
		}
		doneCh := make(chan struct{})
		e.inFlight = doneCh
		bootTime := e.bootTime
		pageSize := e.pageSize
		e.mu.Unlock()

		snap := scanProcOnce(bootTime, pageSize)

		e.mu.Lock()
		e.lastSnap = snap
		// 清理已退出进程的旧缓存条目，防止 map 长期增长
		if len(e.cpuPrev) > len(snap.Procs)*2+64 {
			alive := make(map[ProcKey]struct{}, len(snap.Procs))
			for _, p := range snap.Procs {
				alive[ProcKey{PID: p.PID, StartTimeTicks: p.StartTimeTicks}] = struct{}{}
			}
			for k := range e.cpuPrev {
				if _, ok := alive[k]; !ok {
					delete(e.cpuPrev, k)
				}
			}
			for k := range e.pssCache {
				if _, ok := alive[k]; !ok {
					delete(e.pssCache, k)
				}
			}
		}
		e.inFlight = nil
		close(doneCh)
		e.mu.Unlock()
		return snap
	}
}

// CollectServiceTreePIDs 收集受管服务 PID 对应的整棵进程树（PPID 递归后代 ∪ 同活跃 PGID 进程）。
func CollectServiceTreePIDs(snap *RawSnapshot, rootPID, pgid int) []int {
	if snap == nil || rootPID <= 0 {
		return nil
	}
	visited := make(map[int]bool)
	var ordered []int

	var walk func(pid, depth int)
	walk = func(pid, depth int) {
		if depth > 32 || visited[pid] {
			return
		}
		if _, exists := snap.Procs[pid]; !exists {
			return
		}
		visited[pid] = true
		ordered = append(ordered, pid)
		for _, child := range snap.Children[pid] {
			walk(child, depth+1)
		}
	}
	walk(rootPID, 0)

	// 补充同 PGID 的受管进程（如中间父进程退出过继给 PID 1 但未 setsid 逃逸的同组 worker）
	if pgid > 0 {
		for pid, p := range snap.Procs {
			if p.PGID == pgid && !visited[pid] {
				walk(pid, 0)
			}
		}
	}
	return ordered
}

// CollectServiceResources 计算服务整棵进程树的真实聚合资源（CPU 差值、PSS/RSS、线程/僵尸/FD/写入量/已删句柄）。
func (e *ProcessSnapshotEngine) CollectServiceResources(snap *RawSnapshot, rootPID, pgid int, totalMemMB float64) *ServiceResourceSummary {
	pids := CollectServiceTreePIDs(snap, rootPID, pgid)
	if len(pids) == 0 {
		return &ServiceResourceSummary{MemoryMetric: "pss", Processes: []ProcDetail{}}
	}

	res := &ServiceResourceSummary{
		Processes: make([]ProcDetail, 0, len(pids)),
	}
	pssSuccess := 0
	var totalDeletedBytes uint64

	for _, pid := range pids {
		rp := snap.Procs[pid]
		if rp == nil {
			continue
		}
		detail := e.buildProcDetail(rp, snap.TakenAt, snap.BootTime, false)
		// G06-03 优化：单遍读取 /proc/<pid>/fd 同时统计 FD 数与已删未释放句柄，避免二次 ReadDir
		fdCount, delBytes, delFiles := scanProcFDsAndDeletedOpenFiles(pid, 10<<20)
		detail.FDCount = fdCount
		res.Processes = append(res.Processes, detail)
		res.CPUPercent += detail.CPUPercent
		res.MemoryMB += detail.MemoryMB
		res.MemoryRSSMB += detail.MemoryRSSMB
		res.ProcessCount++
		res.ThreadCount += detail.ThreadCount
		res.FDCount += detail.FDCount
		if detail.MemoryMetric == "pss" {
			pssSuccess++
		}
		if rp.State == "Z" {
			res.ZombieCount++
		}
		res.WriteBytes += readProcWriteBytes(pid)

		if delBytes > 0 {
			totalDeletedBytes += delBytes
			res.DeletedOpenFiles = append(res.DeletedOpenFiles, delFiles...)
		}
	}

	// G06-04 修复：整树全部进程均读取到 smaps_rollup 才标 "pss"，部分回退时保守标 "rss"（不新增枚举）
	if res.ProcessCount > 0 && pssSuccess == res.ProcessCount {
		res.MemoryMetric = "pss"
	} else {
		res.MemoryMetric = "rss"
	}
	if totalMemMB > 0 {
		res.MemoryPercent = (res.MemoryMB / totalMemMB) * 100
	}
	res.NoFileLimit = readProcNoFileSoftLimit(rootPID)
	if totalDeletedBytes > 0 {
		res.DeletedOpenMB = float64(totalDeletedBytes) / (1024 * 1024)
	}
	return res
}

// BuildProcDetail 为单个进程填充 CPU%、PSS/RSS、命令行、身份与 FD 数。
func (e *ProcessSnapshotEngine) BuildProcDetail(rp *RawProc, now time.Time, bootTime int64) ProcDetail {
	return e.buildProcDetail(rp, now, bootTime, true)
}

func (e *ProcessSnapshotEngine) buildProcDetail(rp *RawProc, now time.Time, bootTime int64, countFDs bool) ProcDetail {
	key := ProcKey{PID: rp.PID, StartTimeTicks: rp.StartTimeTicks}
	cpuPct := e.calcCPUPercent(key, rp.CPUTicks, now)
	pssBytes, hasPSS := e.readPSSCached(key, now)

	rssMB := float64(rp.RSSBytes) / (1024 * 1024)
	memMB := rssMB
	metric := "rss"
	if hasPSS {
		memMB = float64(pssBytes) / (1024 * 1024)
		metric = "pss"
	}

	uid, gid := readUIDGIDFromProc(rp.PID)
	user, group := e.lookupUserGroup(uid, gid)
	cmdline := readCmdlineFromProc(rp.PID)
	if cmdline == "" {
		cmdline = rp.Comm
	}
	var startedAt int64
	if bootTime > 0 && rp.StartTimeTicks > 0 {
		startedAt = (bootTime + rp.StartTimeTicks/100) * 1000
	}

	return ProcDetail{
		PID:            rp.PID,
		PPID:           rp.PPID,
		PGID:           rp.PGID,
		StartTimeTicks: rp.StartTimeTicks,
		User:           user,
		UID:            uid,
		Group:          group,
		GID:            gid,
		Command:        cmdline,
		Comm:           rp.Comm,
		State:          rp.State,
		CPUPercent:     cpuPct,
		MemoryMB:       memMB,
		MemoryRSSMB:    rssMB,
		MemoryMetric:   metric,
		ThreadCount:    rp.Threads,
		FDCount: func() int {
			if !countFDs {
				return 0
			}
			return countProcFDs(rp.PID)
		}(),
		StartedAt: startedAt,
	}
}

func (e *ProcessSnapshotEngine) calcCPUPercent(key ProcKey, ticks uint64, now time.Time) float64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	prev, ok := e.cpuPrev[key]
	if !ok || ticks < prev.ticks {
		e.cpuPrev[key] = cpuSample{ticks: ticks, at: now, pct: 0}
		return 0
	}
	dt := now.Sub(prev.at).Seconds()
	// G-06-1 修复：2s 快照缓存复用导致 dt<=0.05 时返回上次有效 CPU%，且不覆盖 prev 采样点
	if dt <= 0.05 {
		return prev.pct
	}
	cpuSec := float64(ticks-prev.ticks) / e.clkTck
	pct := (cpuSec / dt) * 100.0
	if pct < 0 {
		pct = 0
	}
	e.cpuPrev[key] = cpuSample{ticks: ticks, at: now, pct: pct}
	return pct
}

func (e *ProcessSnapshotEngine) readPSSCached(key ProcKey, now time.Time) (uint64, bool) {
	e.mu.Lock()
	if cached, ok := e.pssCache[key]; ok && now.Sub(cached.at) < 5*time.Second {
		e.mu.Unlock()
		return cached.bytes, true
	}
	e.mu.Unlock()

	pss, ok := readProcPSSBytes(key.PID)
	if !ok {
		return 0, false
	}
	e.mu.Lock()
	e.pssCache[key] = pssSample{bytes: pss, at: now}
	e.mu.Unlock()
	return pss, true
}

func (e *ProcessSnapshotEngine) lookupUserGroup(uid, gid int) (string, string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	user := e.uidNameCache[uid]
	if user == "" {
		if uid == 0 {
			user = "root"
		} else {
			user = lookupEtcFile("/etc/passwd", uid)
		}
		if user != "" {
			e.uidNameCache[uid] = user
		}
	}
	group := e.gidNameCache[gid]
	if group == "" {
		if gid == 0 {
			group = "root"
		} else {
			group = lookupEtcFile("/etc/group", gid)
		}
		if group != "" {
			e.gidNameCache[gid] = group
		}
	}
	return user, group
}

// --- /proc 解析底层工具 ---

func scanProcOnce(bootTime int64, pageSize uint64) *RawSnapshot {
	snap := &RawSnapshot{
		TakenAt:  time.Now(),
		BootTime: bootTime,
		Procs:    make(map[int]*RawProc, 64),
		Children: make(map[int][]int, 64),
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return snap
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		rp, err := parseProcStat(pid, pageSize)
		if err != nil {
			continue
		}
		snap.Procs[pid] = rp
		snap.Children[rp.PPID] = append(snap.Children[rp.PPID], pid)
	}
	return snap
}

// parseProcStat 解析 /proc/<pid>/stat，字段严格按 Linux proc(5) 规范。
func parseProcStat(pid int, pageSize uint64) (*RawProc, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil, err
	}
	raw := string(data)
	lparen := strings.IndexByte(raw, '(')
	rparen := strings.LastIndexByte(raw, ')')
	if lparen < 0 || rparen <= lparen || rparen+2 >= len(raw) {
		return nil, fmt.Errorf("malformed stat")
	}
	comm := raw[lparen+1 : rparen]
	fields := strings.Fields(raw[rparen+2:])
	// fields[0]=state, [1]=ppid, [2]=pgrp, [3]=session, [11]=utime, [12]=stime, [17]=num_threads, [19]=starttime, [21]=rss(pages)
	if len(fields) < 22 {
		return nil, fmt.Errorf("short stat fields")
	}
	ppid, _ := strconv.Atoi(fields[1])
	pgid, _ := strconv.Atoi(fields[2])
	sid, _ := strconv.Atoi(fields[3])
	utime, _ := strconv.ParseUint(fields[11], 10, 64)
	stime, _ := strconv.ParseUint(fields[12], 10, 64)
	threads, _ := strconv.Atoi(fields[17])
	startTicks, _ := strconv.ParseInt(fields[19], 10, 64)
	rssPages, _ := strconv.ParseInt(fields[21], 10, 64)
	if rssPages < 0 {
		rssPages = 0
	}
	return &RawProc{
		PID:            pid,
		PPID:           ppid,
		PGID:           pgid,
		SID:            sid,
		Comm:           comm,
		State:          fields[0],
		StartTimeTicks: startTicks,
		CPUTicks:       utime + stime,
		Threads:        threads,
		RSSBytes:       uint64(rssPages) * pageSize,
	}, nil
}

// readProcPSSBytes 从 /proc/<pid>/smaps_rollup 读取进程 PSS（物理分摊内存，字节）。
func readProcPSSBytes(pid int) (uint64, bool) {
	f, err := os.Open(fmt.Sprintf("/proc/%d/smaps_rollup", pid))
	if err != nil {
		return 0, false
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "Pss:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, err := strconv.ParseUint(fields[1], 10, 64)
				if err == nil {
					return kb * 1024, true
				}
			}
			break
		}
	}
	return 0, false
}

// readProcWriteBytes 从 /proc/<pid>/io 读取进程净磁盘写入字节数（write_bytes - cancelled_write_bytes）。
func readProcWriteBytes(pid int) uint64 {
	f, err := os.Open(fmt.Sprintf("/proc/%d/io", pid))
	if err != nil {
		return 0
	}
	defer f.Close()
	var writeBytes, cancelled uint64
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "write_bytes:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				writeBytes, _ = strconv.ParseUint(fields[1], 10, 64)
			}
		} else if strings.HasPrefix(line, "cancelled_write_bytes:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				cancelled, _ = strconv.ParseUint(fields[1], 10, 64)
			}
		}
	}
	if writeBytes > cancelled {
		return writeBytes - cancelled
	}
	return 0
}

func readProcNoFileSoftLimit(pid int) uint64 {
	f, err := os.Open(fmt.Sprintf("/proc/%d/limits", pid))
	if err != nil {
		return 0
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "Max open files") {
			rest := strings.TrimSpace(strings.TrimPrefix(line, "Max open files"))
			fields := strings.Fields(rest)
			if len(fields) >= 1 {
				v, err := strconv.ParseUint(fields[0], 10, 64)
				if err == nil {
					return v
				}
			}
			break
		}
	}
	return 0
}

func countProcFDs(pid int) int {
	entries, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	if err != nil {
		return 0
	}
	return len(entries)
}

// scanProcDeletedOpenFiles 扫描进程打开但已被删除的文件句柄（大于 minBytes 才计入，防误报临时小文件）。
func scanProcDeletedOpenFiles(pid int, minBytes uint64) (uint64, []string) {
	_, total, paths := scanProcFDsAndDeletedOpenFiles(pid, minBytes)
	return total, paths
}

// scanProcFDsAndDeletedOpenFiles 单遍扫描 /proc/<pid>/fd，同时返回 FD 数量与已删未释放文件信息（G06-03）。
func scanProcFDsAndDeletedOpenFiles(pid int, minBytes uint64) (int, uint64, []string) {
	fdDir := fmt.Sprintf("/proc/%d/fd", pid)
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		return 0, 0, nil
	}
	fdCount := len(entries)
	seenInode := make(map[uint64]bool)
	var total uint64
	var paths []string
	for _, entry := range entries {
		fdPath := filepath.Join(fdDir, entry.Name())
		target, err := os.Readlink(fdPath)
		if err != nil || !strings.HasSuffix(target, " (deleted)") {
			continue
		}
		// 跳过匿名内存文件（memfd / /dev/shm / pipe / anon_inode）
		if strings.HasPrefix(target, "/memfd:") || strings.HasPrefix(target, "anon_inode:") || strings.HasPrefix(target, "/dev/shm/") {
			continue
		}
		fi, err := os.Stat(fdPath)
		if err != nil || fi.IsDir() {
			continue
		}
		var alloc uint64
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			if seenInode[st.Ino] {
				continue
			}
			seenInode[st.Ino] = true
			alloc = uint64(st.Blocks) * 512
		} else {
			alloc = uint64(fi.Size())
		}
		if alloc >= minBytes {
			total += alloc
			cleanPath := strings.TrimSuffix(target, " (deleted)")
			paths = append(paths, fmt.Sprintf("%s (%.1f MB)", cleanPath, float64(alloc)/(1024*1024)))
		}
	}
	return fdCount, total, paths
}

func readCmdlineFromProc(pid int) string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil || len(data) == 0 {
		return ""
	}
	return strings.TrimSpace(strings.ReplaceAll(string(data), "\x00", " "))
}

func readUIDGIDFromProc(pid int) (int, int) {
	f, err := os.Open(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	uid, gid := 0, 0
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "Uid:") {
			if fields := strings.Fields(line); len(fields) >= 2 {
				uid, _ = strconv.Atoi(fields[1])
			}
		} else if strings.HasPrefix(line, "Gid:") {
			if fields := strings.Fields(line); len(fields) >= 2 {
				gid, _ = strconv.Atoi(fields[1])
			}
		}
	}
	return uid, gid
}

func readBootTimeSec() int64 {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "btime ") {
			if v, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "btime ")), 10, 64); err == nil {
				return v
			}
		}
	}
	return 0
}

func lookupEtcFile(path string, targetID int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	idStr := strconv.Itoa(targetID)
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.SplitN(line, ":", 4)
		if len(parts) >= 3 && parts[2] == idStr {
			return parts[0]
		}
	}
	return ""
}

// ReadMountNSInode 读取指定 PID 的 /proc/<pid>/ns/mnt 命名空间 inode 号。
func ReadMountNSInode(pid int) uint64 {
	if pid <= 0 {
		return 0
	}
	link, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/mnt", pid))
	if err != nil {
		return 0
	}
	const prefix = "mnt:["
	if strings.HasPrefix(link, prefix) && strings.HasSuffix(link, "]") {
		v, err := strconv.ParseUint(link[len(prefix):len(link)-1], 10, 64)
		if err == nil {
			return v
		}
	}
	return 0
}
