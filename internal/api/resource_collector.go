package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

// procEntry 缓存条目：Process 对象 + CPUPercent 基线建立时间
// 用于识别"首次采样返回 ~0"的情况并做二次采样补偿
type procEntry struct {
	mu          sync.Mutex // B-06-003 修复：保护 gopsutil Process.CPUPercent() 非并发安全内部状态
	proc        *process.Process
	baselineSet time.Time // CPUPercent() 第一次调用（建立基线）的时间
}

func (pe *procEntry) cpuPercent() (float64, error) {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	return pe.proc.CPUPercent()
}

var procCache sync.Map // map[int32]*procEntry

// G-06-001 修复：cleanupProcCache 限流，避免每次 API 调用都全量扫描
// 30 秒清理一次失效条目，高频 API 下显著减少 /proc 读 syscall
// N-G-02 修复：使用 atomic 访问 lastCleanupTime，避免 race detector 警告
var (
	lastCleanupTime atomic.Int64 // unix nano
	cleanupInterval = int64(30 * time.Second)
)

// getProcess 从缓存获取或创建 Process 对象
func getProcess(pid int32) (*process.Process, error) {
	if cached, ok := procCache.Load(pid); ok {
		pe := cached.(*procEntry)
		// 验证进程是否仍存在
		if _, err := pe.proc.Status(); err != nil {
			procCache.Delete(pid)
		} else {
			return pe.proc, nil
		}
	}
	p, err := process.NewProcess(pid)
	if err != nil {
		return nil, err
	}
	// 预热：建立 CPU 基线
	pe := &procEntry{proc: p, baselineSet: time.Now()}
	_, _ = pe.cpuPercent()
	procCache.Store(pid, pe)
	return p, nil
}

// getProcessWithBaseline 从缓存获取或创建 Process 对象，同时返回基线建立时间
// 用于 collectProcessResources 的 CPU 首次采样补偿
func getProcessWithBaseline(pid int32) (*procEntry, time.Time, error) {
	if cached, ok := procCache.Load(pid); ok {
		pe := cached.(*procEntry)
		if _, err := pe.proc.Status(); err != nil {
			procCache.Delete(pid)
		} else {
			return pe, pe.baselineSet, nil
		}
	}
	p, err := process.NewProcess(pid)
	if err != nil {
		return nil, time.Time{}, err
	}
	now := time.Now()
	pe := &procEntry{proc: p, baselineSet: now}
	_, _ = pe.cpuPercent()
	procCache.Store(pid, pe)
	return pe, now, nil
}

// cleanupProcCache 清理已失效的进程缓存条目
// G-06-001 修复：限流清理，30 秒一次，避免高频 API 下 syscall 风暴
// 防止 PID 复用导致的数据混淆
// G-04-002 修复：使用真正的 CompareAndSwap，避免多 goroutine 同时进入重复扫描
func cleanupProcCache() {
	now := time.Now().UnixNano()
	last := lastCleanupTime.Load()
	if now-last < cleanupInterval {
		// 30 秒内已清理过，跳过
		return
	}
	// 真正的 CAS：仅当 lastCleanupTime 仍为 last 时才更新为 now
	// 若其他 goroutine 已抢先更新，则当前 goroutine 跳过扫描
	if !lastCleanupTime.CompareAndSwap(last, now) {
		return
	}

	procCache.Range(func(key, value any) bool {
		pe := value.(*procEntry)
		if _, err := pe.proc.Status(); err != nil {
			procCache.Delete(key)
		}
		return true
	})
}

// collectProcessResources 按需采集进程资源使用情况
// REQ-I-006: 使用gopsutil采集数据
// G-06-003 修复：添加 5 秒 context 超时保护，避免 /proc 读取阻塞
// G-06-001 修复：调用前清理失效缓存条目，防止 PID 复用数据混淆
// CPU 冷采样说明（G-06-EX-01）：不阻塞等待 200ms，首次请求建立基线，后续轮询返回真实差值
func collectProcessResources(pid int) (*ResourceResponse, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// G-06-001: 清理已失效的进程缓存，防止 PID 复用导致数据混淆
	cleanupProcCache()

	pe, _, err := getProcessWithBaseline(int32(pid))
	if err != nil {
		return nil, fmt.Errorf("process %d not found: %w", pid, err)
	}
	p := pe.proc

	// G-06-01 修复：移除 HTTP handler 内的同步 time.Sleep(200ms)，避免冷采样阻塞请求线程；
	// 首次请求建立基线（返回当前值），后续轮询即返回真实 CPU 差值。
	cpuPercent, _ := pe.cpuPercent()

	memInfo, _ := p.MemoryInfo()
	memPercent, _ := p.MemoryPercent()

	// G-06-003: 检查超时
	if ctx.Err() != nil {
		return nil, fmt.Errorf("collect process resources timeout: %w", ctx.Err())
	}

	// 统计子进程数
	children, _ := p.Children()
	processCount := 1 + len(children)

	// 统计FD数
	fdCount := 0
	if fds, err := p.NumFDs(); err == nil {
		fdCount = int(fds)
	}

	memMB := 0.0
	if memInfo != nil {
		memMB = float64(memInfo.RSS) / 1024 / 1024
	}

	return &ResourceResponse{
		CPUPercent:    cpuPercent,
		MemoryMB:      memMB,
		MemoryRSSMB:   memMB,
		MemoryMetric:  "rss",
		MemoryPercent: float64(memPercent),
		ProcessCount:  processCount,
		FDCount:       fdCount,
	}, nil
}

// collectProcessTree 获取服务进程及其所有子孙进程信息（深度递归）
// REQ-I-006: 使用gopsutil采集进程树
// G-06-003 修复：添加 5 秒 context 超时保护，避免 /proc 读取阻塞
// 优化：从原来的"主进程+直接子进程"改为"一次扫描 /proc 建立 PPID 映射 + DFS 递归遍历"
func collectProcessTree(pid int) ([]ProcessInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 一次扫描 /proc 构建 PPID→子进程映射，避免逐进程递归扫描的重复开销
	ppidMap := buildPPIDMap()

	var processes []ProcessInfo
	visited := make(map[int]bool)
	collectTreeDFS(pid, &processes, ppidMap, ctx, 0, visited)

	if processes == nil {
		processes = []ProcessInfo{}
	}
	return processes, nil
}

// buildPPIDMap 一次扫描 /proc 构建所有进程的父子关系映射
// 返回 map[ppid] → []childPID，用于递归遍历进程树
func buildPPIDMap() map[int][]int {
	result := make(map[int][]int)
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return result
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}

		statPath := filepath.Join("/proc", entry.Name(), "stat")
		// G-06-02 修复：/proc/<pid>/stat 为内核内存虚拟文件，直接同步读取避免每进程起 goroutine + time.After(2s)
		data, err := os.ReadFile(statPath)
		if err != nil {
			continue
		}

		content := string(data)
		idx := strings.LastIndex(content, ")")
		if idx < 0 {
			continue
		}
		fields := strings.Fields(content[idx+1:])
		if len(fields) < 2 {
			continue
		}
		ppid, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}
		result[ppid] = append(result[ppid], pid)
	}

	return result
}

// collectTreeDFS 深度优先遍历收集进程树信息
// 优先使用 gopsutil 获取丰富数据（CPU、内存），降级时从 /proc 读取基本信息
// depth 限制最大递归深度为 10，防止极端情况下的无限递归
func collectTreeDFS(pid int, processes *[]ProcessInfo, ppidMap map[int][]int, ctx context.Context, depth int, visited map[int]bool) {
	// 深度限制与 visited 环防护（G-06-001 修复）
	if depth > 10 || visited[pid] {
		return
	}
	visited[pid] = true
	if ctx.Err() != nil {
		return
	}

	// 优先使用 gopsutil 获取丰富数据（CPU、内存等）
	p, err := getProcess(int32(pid))
	if err == nil {
		info, err := processToInfo(p)
		if err == nil {
			*processes = append(*processes, *info)
		}
	} else {
		// 降级：从 /proc 读取基本信息
		info, err := readProcessInfoFromProc(pid)
		if err == nil {
			*processes = append(*processes, *info)
		}
	}

	// 递归遍历子进程
	for _, childPID := range ppidMap[pid] {
		collectTreeDFS(childPID, processes, ppidMap, ctx, depth+1, visited)
	}
}

// processToInfo 将 gopsutil Process 转换为 ProcessInfo
func processToInfo(p *process.Process) (*ProcessInfo, error) {
	pid := int(p.Pid)
	ppid := 0
	if pp, err := p.Ppid(); err == nil {
		ppid = int(pp)
	}

	username, _ := p.Username()
	cpuPercent, _ := p.CPUPercent()

	// 获取 UID/GID（Uids/Gids 返回 [real, effective, saved, fs]，取 real 即第一个）
	uid := 0
	if uids, err := p.Uids(); err == nil && len(uids) > 0 {
		uid = int(uids[0])
	}
	gid := 0
	if gids, err := p.Gids(); err == nil && len(gids) > 0 {
		gid = int(gids[0])
	}

	// 获取组名：通过 UID 反查 /etc/passwd 获取 GID，再查 /etc/group
	groupName := lookupGroupByGID(gid)

	memMB := 0.0
	if memInfo, err := p.MemoryInfo(); err == nil && memInfo != nil {
		memMB = float64(memInfo.RSS) / 1024 / 1024
	}

	status := ""
	if s, err := p.Status(); err == nil && len(s) > 0 {
		status = s[0]
	}

	threadCount := 0
	if n, err := p.NumThreads(); err == nil {
		threadCount = int(n)
	}

	cmdline, _ := p.Cmdline()

	// CreateTime 返回进程创建时间（毫秒，自 epoch 起）
	var startedAt int64
	if ct, err := p.CreateTime(); err == nil {
		startedAt = ct
	}

	return &ProcessInfo{
		PID:         pid,
		PPID:        ppid,
		User:        username,
		UID:         uid,
		Group:       groupName,
		GID:         gid,
		CPUPercent:  cpuPercent,
		MemoryMB:    memMB,
		Status:      status,
		ThreadCount: threadCount,
		Command:     cmdline,
		StartedAt:   startedAt,
	}, nil
}

// readProcessInfoFromProc 从 /proc 读取进程信息（降级方案）
func readProcessInfoFromProc(pid int) (*ProcessInfo, error) {
	statPath := filepath.Join("/proc", strconv.Itoa(pid), "stat")
	data, err := os.ReadFile(statPath)
	if err != nil {
		return nil, err
	}

	content := string(data)
	idx := strings.LastIndex(content, ")")
	if idx < 0 {
		return nil, fmt.Errorf("invalid stat format")
	}

	fields := strings.Fields(content[idx+1:])
	if len(fields) < 2 {
		return nil, fmt.Errorf("invalid stat format")
	}

	ppid, _ := strconv.Atoi(fields[1])

	// 获取命令行
	cmdlinePath := filepath.Join("/proc", strconv.Itoa(pid), "cmdline")
	cmdData, err := os.ReadFile(cmdlinePath)
	if err != nil {
		cmdData = []byte{}
	}
	cmdline := strings.ReplaceAll(string(cmdData), "\x00", " ")

	// 获取状态
	status := ""
	if len(fields) > 0 {
		status = strings.Trim(fields[0], " ")
	}

	// 启动时间：fields[19] 为 starttime（自开机以来的时钟滴答数，USER_HZ=100）
	// started_at_ms = (btime_seconds + starttime/100) * 1000
	var startedAt int64
	if len(fields) > 19 {
		if startTicks, err := strconv.ParseInt(fields[19], 10, 64); err == nil {
			if bootTime := readBootTime(); bootTime > 0 {
				startedAt = (bootTime + startTicks/100) * 1000
			}
		}
	}

	// 从 /proc/<pid>/status 获取 UID/GID 和用户名/组名
	uid, gid, username, groupName := readProcessIdentityFromStatus(pid)

	return &ProcessInfo{
		PID:       pid,
		PPID:      ppid,
		User:      username,
		UID:       uid,
		Group:     groupName,
		GID:       gid,
		Status:    status,
		Command:   strings.TrimSpace(cmdline),
		StartedAt: startedAt,
	}, nil
}

// readBootTime 从 /proc/stat 读取系统启动时间（秒，自 epoch 起）
func readBootTime() int64 {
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

// uidNameCache 缓存 UID→用户名 和 GID→组名 的映射
// 容器环境中 /etc/passwd 和 /etc/group 不会运行时变化，读一次后终生有效
var (
	uidNameCache sync.Map // map[int]string
	gidNameCache sync.Map // map[int]string
)

// lookupGroupByGID 通过 GID 查找组名
// 读取 /etc/group 文件，格式: group_name:x:gid:members
// 结果缓存于 gidNameCache，文件不会运行时变化
func lookupGroupByGID(gid int) string {
	if gid == 0 {
		return "root"
	}
	if cached, ok := gidNameCache.Load(gid); ok {
		return cached.(string)
	}

	name := readEtcGroupByGID(gid)
	if name != "" {
		gidNameCache.Store(gid, name)
	}
	return name
}

// readEtcGroupByGID 从 /etc/group 读取 GID→组名 映射
func readEtcGroupByGID(gid int) string {
	data, err := os.ReadFile("/etc/group")
	if err != nil {
		return ""
	}
	gidStr := strconv.Itoa(gid)
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.SplitN(line, ":", 4)
		if len(parts) >= 3 && parts[2] == gidStr {
			return parts[0]
		}
	}
	return ""
}

// lookupUserByUID 通过 UID 查找用户名
// 读取 /etc/passwd 文件，格式: username:x:uid:gid:gecos:home:shell
// 结果缓存于 uidNameCache，文件不会运行时变化
func lookupUserByUID(uid int) string {
	if uid == 0 {
		return "root"
	}
	if cached, ok := uidNameCache.Load(uid); ok {
		return cached.(string)
	}

	name := readEtcPasswdByUID(uid)
	if name != "" {
		uidNameCache.Store(uid, name)
	}
	return name
}

// readEtcPasswdByUID 从 /etc/passwd 读取 UID→用户名 映射
func readEtcPasswdByUID(uid int) string {
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return ""
	}
	uidStr := strconv.Itoa(uid)
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.SplitN(line, ":", 7)
		if len(parts) >= 3 && parts[2] == uidStr {
			return parts[0]
		}
	}
	return ""
}

// readUIDGIDFromStatus 从 /proc/<pid>/status 读取进程的 real UID 和 real GID
// /proc/<pid>/status 不受 Yama ptrace_scope 限制
// 返回 uid, gid，读取失败时返回 -1, -1
func readUIDGIDFromStatus(pid int) (int, int) {
	statusPath := filepath.Join("/proc", strconv.Itoa(pid), "status")
	data, err := os.ReadFile(statusPath)
	if err != nil {
		return -1, -1
	}

	uid, gid := -1, -1
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "Uid:") {
			fields := strings.Fields(strings.TrimPrefix(line, "Uid:"))
			if len(fields) >= 1 {
				if v, err := strconv.Atoi(fields[0]); err == nil {
					uid = v
				}
			}
		} else if strings.HasPrefix(line, "Gid:") {
			fields := strings.Fields(strings.TrimPrefix(line, "Gid:"))
			if len(fields) >= 1 {
				if v, err := strconv.Atoi(fields[0]); err == nil {
					gid = v
				}
			}
		}
	}

	return uid, gid
}

// readProcessIdentityFromStatus 从 /proc/<pid>/status 读取进程完整身份信息
// 返回 uid, gid, username, groupName
func readProcessIdentityFromStatus(pid int) (int, int, string, string) {
	uid, gid := readUIDGIDFromStatus(pid)
	if uid < 0 {
		uid = 0
	}
	if gid < 0 {
		gid = 0
	}

	username := lookupUserByUID(uid)
	groupName := lookupGroupByGID(gid)

	return uid, gid, username, groupName
}

type commandProcessCandidate struct {
	hostPID      int
	namespacePID int
	cmdline      string
}

func parseNSpid(status []byte) (int, bool) {
	for _, line := range strings.Split(string(status), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "NSpid:" {
			continue
		}
		pid, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil {
			return 0, false
		}
		return pid, true
	}
	return 0, false
}

func selectCommandProcessCandidate(candidates []commandProcessCandidate, namespacePID int) (commandProcessCandidate, bool) {
	var exact []commandProcessCandidate
	for _, candidate := range candidates {
		if candidate.hostPID == namespacePID || candidate.namespacePID == namespacePID {
			exact = append(exact, candidate)
		}
	}
	if len(exact) == 1 {
		return exact[0], true
	}
	if len(exact) > 1 || len(candidates) != 1 {
		return commandProcessCandidate{}, false
	}
	return candidates[0], true
}

// collectProcessTreeByCommand 通过命令行匹配 /proc 查找进程（PID命名空间降级方案）
// 当 gopsutil 因 PID 命名空间不一致无法找到进程时使用；仅在唯一候选匹配时返回（G-06-EX-01）
func collectProcessTreeByCommand(namespacePID int, cmdPattern string) []ProcessInfo {
	// 提取命令的基础名（如 ./bin/qbittorrent-nox → qbittorrent-nox）
	cmdBase := filepath.Base(cmdPattern)
	if cmdBase == "." || cmdBase == "/" || cmdBase == "" {
		cmdBase = cmdPattern
	}

	// 一次扫描 /proc 构建父子关系映射（用于递归遍历）
	ppidMap := buildPPIDMap()

	entries, err := os.ReadDir("/proc")
	if err != nil {
		return []ProcessInfo{}
	}

	var candidates []commandProcessCandidate
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		hostPID, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		cmdData, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			continue
		}
		cmdline := strings.TrimSpace(strings.ReplaceAll(string(cmdData), "\x00", " "))
		if cmdline == "" || (cmdPattern != "" && !strings.Contains(cmdline, cmdBase)) {
			continue
		}

		candidate := commandProcessCandidate{hostPID: hostPID, cmdline: cmdline}
		if status, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "status")); err == nil {
			candidate.namespacePID, _ = parseNSpid(status)
		}
		candidates = append(candidates, candidate)
	}

	main, ok := selectCommandProcessCandidate(candidates, namespacePID)
	if !ok {
		return []ProcessInfo{}
	}

	hostPIDs := []int{main.hostPID}
	collectTreeHostPIDs(main.hostPID, ppidMap, 0, &hostPIDs)
	gopsutilProcesses := make(map[int]*process.Process, len(hostPIDs))
	for _, hostPID := range hostPIDs {
		if p, err := getProcess(int32(hostPID)); err == nil {
			gopsutilProcesses[hostPID] = p
		}
	}

	processes := make([]ProcessInfo, 0, len(hostPIDs))
	for _, hostPID := range hostPIDs {
		info, err := processInfoWithProcFallback(hostPID, gopsutilProcesses[hostPID])
		if err != nil {
			continue
		}
		if hostPID == main.hostPID {
			info.PID = namespacePID
			info.Command = main.cmdline
		}
		processes = append(processes, *info)
	}
	return processes
}

func collectTreeHostPIDs(parentPID int, ppidMap map[int][]int, depth int, pids *[]int) {
	if depth > 10 {
		return
	}
	for _, childPID := range ppidMap[parentPID] {
		*pids = append(*pids, childPID)
		collectTreeHostPIDs(childPID, ppidMap, depth+1, pids)
	}
}

func processInfoWithProcFallback(pid int, p *process.Process) (*ProcessInfo, error) {
	procInfo, procErr := readProcessInfoFromProc(pid)
	if procErr == nil {
		if statm, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "statm")); err == nil {
			fields := strings.Fields(string(statm))
			if len(fields) >= 2 {
				if rssPages, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
					procInfo.MemoryMB = float64(rssPages) * float64(os.Getpagesize()) / 1024 / 1024
				}
			}
		}
		if tasks, err := os.ReadDir(filepath.Join("/proc", strconv.Itoa(pid), "task")); err == nil {
			procInfo.ThreadCount = len(tasks)
		}
	}

	if p != nil {
		if info, err := processToInfo(p); err == nil {
			if procInfo != nil {
				if info.MemoryMB == 0 {
					info.MemoryMB = procInfo.MemoryMB
				}
				if info.Command == "" {
					info.Command = procInfo.Command
				}
			}
			return info, nil
		}
	}
	return procInfo, procErr
}
