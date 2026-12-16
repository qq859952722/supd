package guard

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// RuntimeEnvInfo 描述当前 supd 运行环境与容器探测诊断信息。
type RuntimeEnvInfo struct {
	InContainer         bool     `json:"in_container"`
	Runtime             string   `json:"runtime"` // docker | podman | lxc | container | host
	Signals             []string `json:"signals"`
	PID                 int      `json:"pid"`
	IsPID1              bool     `json:"is_pid1"`
	SubreaperEnabled    bool     `json:"subreaper_enabled"`
	HasCapSysPtrace     bool     `json:"has_cap_sys_ptrace"`
	HasCapSysAdmin      bool     `json:"has_cap_sys_admin"`
	CgroupVersion       int      `json:"cgroup_version"` // 2 | 1 | 0
	ShmSizeMB           int64    `json:"shm_size_mb"`
	ShmLowWarning       bool     `json:"shm_low_warning"`
	ContainerMemLimitMB float64  `json:"container_mem_limit_mb,omitempty"`
	ContainerMemUsedMB  float64  `json:"container_mem_used_mb,omitempty"`
	HostMemTotalMB      float64  `json:"host_mem_total_mb,omitempty"`
	HostMemUsedMB       float64  `json:"host_mem_used_mb,omitempty"`
}

// DetectRuntimeEnv 通过多信号融合探测容器运行环境、权限位、Cgroup 版本与 /dev/shm 大小。
func DetectRuntimeEnv() RuntimeEnvInfo {
	info := RuntimeEnvInfo{
		Runtime:         "host",
		Signals:         []string{},
		PID:             os.Getpid(),
		IsPID1:          os.Getpid() == 1,
		HasCapSysPtrace: hasCapBit(19), // CAP_SYS_PTRACE
		HasCapSysAdmin:  hasCapBit(21), // CAP_SYS_ADMIN
		CgroupVersion:   detectCgroupVersion(),
	}

	if _, err := os.Stat("/.dockerenv"); err == nil {
		info.InContainer = true
		info.Runtime = "docker"
		info.Signals = append(info.Signals, "/.dockerenv")
	}
	if _, err := os.Stat("/run/.containerenv"); err == nil {
		info.InContainer = true
		if info.Runtime == "host" {
			info.Runtime = "podman"
		}
		info.Signals = append(info.Signals, "/run/.containerenv")
	}
	if envVal := strings.TrimSpace(os.Getenv("container")); envVal != "" {
		info.InContainer = true
		if info.Runtime == "host" {
			info.Runtime = strings.ToLower(envVal)
		}
		info.Signals = append(info.Signals, "env:container="+envVal)
	}
	if cgRuntime := detectCgroupContainerRuntime(); cgRuntime != "" {
		info.InContainer = true
		if info.Runtime == "host" {
			info.Runtime = cgRuntime
		}
		info.Signals = append(info.Signals, "cgroup:"+cgRuntime)
	}
	if isOverlayRootMount() {
		if info.IsPID1 {
			info.InContainer = true
			if info.Runtime == "host" {
				info.Runtime = "container"
			}
		}
		info.Signals = append(info.Signals, "mount:overlay-root")
	}
	if info.IsPID1 {
		info.InContainer = true
		if info.Runtime == "host" {
			info.Runtime = "container"
		}
		info.Signals = append(info.Signals, "pid1")
	}

	// 检测 /dev/shm 容量（Docker 默认 64MB，复杂虚拟系统软件易 SIGBUS）
	var shmStat syscall.Statfs_t
	if err := syscall.Statfs("/dev/shm", &shmStat); err == nil && shmStat.Bsize > 0 {
		info.ShmSizeMB = int64(shmStat.Blocks*uint64(shmStat.Bsize)) / (1024 * 1024)
		if info.InContainer && info.ShmSizeMB > 0 && info.ShmSizeMB <= 64 {
			info.ShmLowWarning = true
		}
	}

	PopulateMemoryStats(&info)
	return info
}

// PopulateMemoryStats 填充宿主机与容器 Cgroup 内存统计（纯内核虚拟文件，零磁盘 I/O）。
func PopulateMemoryStats(info *RuntimeEnvInfo) {
	hostTotal, hostAvail := readHostMemInfo()
	if hostTotal > 0 {
		info.HostMemTotalMB = float64(hostTotal) / (1024 * 1024)
		if hostTotal >= hostAvail {
			info.HostMemUsedMB = float64(hostTotal-hostAvail) / (1024 * 1024)
		}
	}

	limit, used := readCgroupMemory(hostTotal)
	if limit > 0 {
		info.ContainerMemLimitMB = float64(limit) / (1024 * 1024)
	}
	if used > 0 {
		info.ContainerMemUsedMB = float64(used) / (1024 * 1024)
	}
}

func hasCapBit(bit uint) bool {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return false
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "CapEff:") {
			continue
		}
		hexStr := strings.TrimSpace(strings.TrimPrefix(line, "CapEff:"))
		val, err := strconv.ParseUint(hexStr, 16, 64)
		if err != nil {
			return false
		}
		return (val & (uint64(1) << bit)) != 0
	}
	return false
}

func detectCgroupVersion() int {
	if _, err := os.Stat("/sys/fs/cgroup/cgroup.controllers"); err == nil {
		return 2
	}
	if _, err := os.Stat("/sys/fs/cgroup/memory"); err == nil {
		return 1
	}
	return 0
}

func detectCgroupContainerRuntime() string {
	data, err := os.ReadFile("/proc/1/cgroup")
	if err != nil {
		return ""
	}
	lower := strings.ToLower(string(data))
	switch {
	case strings.Contains(lower, "docker"):
		return "docker"
	case strings.Contains(lower, "containerd"):
		return "docker"
	case strings.Contains(lower, "kubepods"):
		return "container"
	case strings.Contains(lower, "libpod"):
		return "podman"
	case strings.Contains(lower, "lxc"):
		return "lxc"
	default:
		return ""
	}
}

func isOverlayRootMount() bool {
	data, err := os.ReadFile("/proc/1/mountinfo")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		// mountinfo: id parent major:minor root mountpoint opts ... - fstype source superopts
		if len(fields) < 9 || fields[4] != "/" {
			continue
		}
		for i := 6; i < len(fields)-1; i++ {
			if fields[i] == "-" && i+1 < len(fields) {
				fsType := fields[i+1]
				return fsType == "overlay" || fsType == "overlayfs"
			}
		}
	}
	return false
}

func readHostMemInfo() (totalBytes, availBytes uint64) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "MemTotal:") {
			totalBytes = parseMemInfoKB(line) * 1024
		} else if strings.HasPrefix(line, "MemAvailable:") {
			availBytes = parseMemInfoKB(line) * 1024
		}
		if totalBytes > 0 && availBytes > 0 {
			break
		}
	}
	return totalBytes, availBytes
}

func parseMemInfoKB(line string) uint64 {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return 0
	}
	v, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func readCgroupMemory(hostTotal uint64) (limitBytes, usedBytes uint64) {
	// Cgroup v2
	if data, err := os.ReadFile("/sys/fs/cgroup/memory.current"); err == nil {
		usedBytes, _ = strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
		if maxData, err := os.ReadFile("/sys/fs/cgroup/memory.max"); err == nil {
			s := strings.TrimSpace(string(maxData))
			if s != "max" {
				if v, err := strconv.ParseUint(s, 10, 64); err == nil && (hostTotal == 0 || v < hostTotal) {
					limitBytes = v
				}
			}
		}
		return limitBytes, usedBytes
	}
	// Cgroup v1
	if data, err := os.ReadFile("/sys/fs/cgroup/memory/memory.usage_in_bytes"); err == nil {
		usedBytes, _ = strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
		if maxData, err := os.ReadFile("/sys/fs/cgroup/memory/memory.limit_in_bytes"); err == nil {
			if v, err := strconv.ParseUint(strings.TrimSpace(string(maxData)), 10, 64); err == nil && v < (1<<60) && (hostTotal == 0 || v < hostTotal) {
				limitBytes = v
			}
		}
	}
	return limitBytes, usedBytes
}
