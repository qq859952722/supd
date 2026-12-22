package api

import (
	"fmt"
	"net/http"
	"path/filepath"
	"syscall"

	"github.com/go-chi/chi/v5"
	"github.com/shirou/gopsutil/v4/mem"

	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/guard"
	"github.com/supdorg/supd/internal/watch"
)

// REQ-I-006: 资源查询 API

// ResourceResponse 资源使用响应（v0.3.0 升级多进程整树 PSS 聚合 + FD/僵尸/目录空间防爆盘）
type ResourceResponse struct {
	CPUPercent         float64             `json:"cpu_percent"`
	MemoryMB           float64             `json:"memory_mb"`
	MemoryRSSMB        float64             `json:"memory_rss_mb,omitempty"`
	MemoryMetric       string              `json:"memory_metric,omitempty"` // "pss" | "rss"
	MemoryPercent      float64             `json:"memory_percent"`
	ProcessCount       int                 `json:"process_count"`
	ThreadCount        int                 `json:"thread_count,omitempty"`
	ZombieCount        int                 `json:"zombie_count,omitempty"`
	FDCount            int                 `json:"fd_count"`
	NoFileLimit        uint64              `json:"nofile_limit,omitempty"`
	DeletedOpenMB      float64             `json:"deleted_open_mb,omitempty"`
	DeletedOpenFiles   []string            `json:"deleted_open_files,omitempty"`
	EscapedOrphanCount int                 `json:"escaped_orphan_count,omitempty"`
	EscapedOrphanMemMB float64             `json:"escaped_orphan_mem_mb,omitempty"`
	DiskTotalMB        float64             `json:"disk_total_mb,omitempty"`
	DiskUsedMB         float64             `json:"disk_used_mb,omitempty"`
	DirAllocatedMB     float64             `json:"dir_allocated_mb,omitempty"`
	DirQuotaMB         int                 `json:"dir_quota_mb,omitempty"`
	DirQuotaExceeded   bool                `json:"dir_quota_exceeded,omitempty"`
	DirTopSubdirs      []guard.SubdirUsage `json:"dir_top_subdirs,omitempty"`
	DirLastScannedAt   string              `json:"dir_last_scanned_at,omitempty"`
	Ports              []PortInfo          `json:"ports,omitempty"`
}

// ProcessInfo 进程信息
type ProcessInfo struct {
	PID          int     `json:"pid"`
	PPID         int     `json:"ppid"`
	User         string  `json:"user"`
	UID          int     `json:"uid"`
	Group        string  `json:"group"`
	GID          int     `json:"gid"`
	CPUPercent   float64 `json:"cpu_percent"`
	MemoryMB     float64 `json:"memory_mb"`
	MemoryRSSMB  float64 `json:"memory_rss_mb,omitempty"`
	MemoryMetric string  `json:"memory_metric,omitempty"`
	Status       string  `json:"status"`
	ThreadCount  int     `json:"thread_count"`
	Command      string  `json:"command"`
	// StartedAt 进程启动时间（Unix 毫秒时间戳，与 gopsutil CreateTime 一致）
	StartedAt int64 `json:"started_at"`
}

// ProcessListResponse 进程列表响应（含关联脱离进程组的孤儿进程树）
type ProcessListResponse struct {
	Processes      []ProcessInfo             `json:"processes"`
	EscapedOrphans []guard.OrphanProcessTree `json:"escaped_orphans"`
}

func summarizeProcesses(processes []ProcessInfo, totalMemoryBytes uint64) *ResourceResponse {
	resources := &ResourceResponse{ProcessCount: len(processes)}
	for _, process := range processes {
		resources.CPUPercent += process.CPUPercent
		resources.MemoryMB += process.MemoryMB
	}
	if totalMemoryBytes > 0 {
		resources.MemoryPercent = resources.MemoryMB * 1024 * 1024 / float64(totalMemoryBytes) * 100
	}
	return resources
}

func summarizeProcessesWithSystemMemory(processes []ProcessInfo) *ResourceResponse {
	var totalMemory uint64
	if memory, err := mem.VirtualMemory(); err == nil {
		totalMemory = memory.Total
	}
	return summarizeProcesses(processes, totalMemory)
}

// handleServiceResources GET /api/services/{name}/resources
// REQ-I-006: 按需采集服务资源使用情况
func (s *Server) handleServiceResources(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if name == "" {
		respondError(w, errors.ErrInvalidRequest, "service name is required")
		return
	}

	if s.stateProvider == nil {
		respondError(w, errors.ErrInternal, "state provider not configured")
		return
	}
	info, exists := s.stateProvider.GetServiceState(name)
	if !exists {
		respondError(w, errors.ErrServiceNotFound, fmt.Sprintf("service %s not found", name))
		return
	}
	if info.PID == 0 {
		resp := ResourceResponse{Ports: []PortInfo{}}
		if s.orphanGuard != nil {
			for _, o := range s.orphanGuard.EscapedOrphansForService(name) {
				if !o.Ignored {
					resp.EscapedOrphanCount += 1 + o.ChildCount
					resp.EscapedOrphanMemMB += o.MemoryMB
				}
			}
		}
		if s.storageGuard != nil {
			if se := s.storageGuard.GetServiceEntry(name); se != nil && !se.NeverScanned {
				resp.DirAllocatedMB = se.AllocatedMB
				resp.DirQuotaMB = se.QuotaMB
				resp.DirQuotaExceeded = se.QuotaExceeded
				resp.DirTopSubdirs = se.TopSubdirs
				resp.DirLastScannedAt = se.LastScannedAt
			}
		}
		var workdir string
		if info.Config != nil && info.ConfigPath != "" {
			workdir = core.ResolveWorkdir(info.Config, &watch.ServiceEntry{ConfigPath: info.ConfigPath})
		} else if info.ConfigPath != "" {
			workdir = filepath.Dir(info.ConfigPath)
		}
		if workdir != "" {
			var stat syscall.Statfs_t
			if err := syscall.Statfs(workdir, &stat); err == nil && stat.Bsize > 0 {
				totalBytes := stat.Blocks * uint64(stat.Bsize)
				freeBytes := stat.Bavail * uint64(stat.Bsize)
				resp.DiskTotalMB = float64(totalBytes) / 1024 / 1024
				resp.DiskUsedMB = float64(totalBytes-freeBytes) / 1024 / 1024
			}
		}
		respondJSON(w, http.StatusOK, resp)
		return
	}

	var resources *ResourceResponse
	var treePIDs []int
	if s.snapEngine != nil {
		snap := s.snapEngine.Snapshot(false)
		env := guard.DetectRuntimeEnv()
		totalMemMB := env.HostMemTotalMB
		if env.ContainerMemLimitMB > 0 {
			totalMemMB = env.ContainerMemLimitMB
		}
		agg := s.snapEngine.CollectServiceResources(snap, info.PID, info.PID, totalMemMB)
		if agg.ProcessCount > 0 {
			treePIDs = make([]int, 0, len(agg.Processes))
			for _, p := range agg.Processes {
				treePIDs = append(treePIDs, p.PID)
			}
			resources = &ResourceResponse{
				CPUPercent:       agg.CPUPercent,
				MemoryMB:         agg.MemoryMB,
				MemoryRSSMB:      agg.MemoryRSSMB,
				MemoryMetric:     agg.MemoryMetric,
				MemoryPercent:    agg.MemoryPercent,
				ProcessCount:     agg.ProcessCount,
				ThreadCount:      agg.ThreadCount,
				ZombieCount:      agg.ZombieCount,
				FDCount:          agg.FDCount,
				NoFileLimit:      agg.NoFileLimit,
				DeletedOpenMB:    agg.DeletedOpenMB,
				DeletedOpenFiles: agg.DeletedOpenFiles,
			}
		}
	}
	if resources == nil {
		var err error
		resources, err = collectProcessResources(info.PID)
		if err != nil {
			// 降级方案：PID命名空间不一致时，通过命令行匹配 /proc 获取资源
			cmdPattern := ""
			if info.Config != nil && len(info.Config.Command) > 0 {
				cmdPattern = info.Config.Command[0]
			}
			procs := collectProcessTreeByCommand(info.PID, cmdPattern)
			resources = summarizeProcessesWithSystemMemory(procs)
		}
	}
	if len(treePIDs) > 0 {
		resources.Ports = collectProcessPortsForPIDs(treePIDs)
	} else {
		resources.Ports = collectProcessPorts(info.PID)
	}
	if s.orphanGuard != nil {
		escaped := s.orphanGuard.EscapedOrphansForService(name)
		for _, o := range escaped {
			if !o.Ignored {
				resources.EscapedOrphanCount += 1 + o.ChildCount
				resources.EscapedOrphanMemMB += o.MemoryMB
			}
		}
	}
	if s.storageGuard != nil {
		if se := s.storageGuard.GetServiceEntry(name); se != nil && !se.NeverScanned {
			resources.DirAllocatedMB = se.AllocatedMB
			resources.DirQuotaMB = se.QuotaMB
			resources.DirQuotaExceeded = se.QuotaExceeded
			resources.DirTopSubdirs = se.TopSubdirs
			resources.DirLastScannedAt = se.LastScannedAt
		}
	}

	// 计算服务所在文件夹的磁盘分区占用
	// 通过 ResolveWorkdir 统一解析 workdir（支持相对路径，基于服务根目录解析）
	// 与启动路径（bootstrap/supervisor/service_operator）保持一致，避免相对 workdir 在此降级路径下未解析导致 Statfs 失败
	var workdir string
	if info.Config != nil && info.ConfigPath != "" {
		workdir = core.ResolveWorkdir(info.Config, &watch.ServiceEntry{ConfigPath: info.ConfigPath})
	} else if info.ConfigPath != "" {
		// info.Config 为 nil 的兜底（理论上不应出现，但保持防御）
		workdir = filepath.Dir(info.ConfigPath)
	}
	if workdir != "" {
		var stat syscall.Statfs_t
		if err := syscall.Statfs(workdir, &stat); err == nil {
			totalBytes := stat.Blocks * uint64(stat.Bsize)
			freeBytes := stat.Bavail * uint64(stat.Bsize)
			resources.DiskTotalMB = float64(totalBytes) / 1024 / 1024
			resources.DiskUsedMB = float64(totalBytes-freeBytes) / 1024 / 1024
		}
	}

	respondJSON(w, http.StatusOK, resources)
}

// handleServiceProcesses GET /api/services/{name}/processes
// REQ-I-006: 获取服务进程树
func (s *Server) handleServiceProcesses(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if name == "" {
		respondError(w, errors.ErrInvalidRequest, "service name is required")
		return
	}

	if s.stateProvider == nil {
		respondError(w, errors.ErrInternal, "state provider not configured")
		return
	}
	info, exists := s.stateProvider.GetServiceState(name)
	if !exists {
		respondError(w, errors.ErrServiceNotFound, fmt.Sprintf("service %s not found", name))
		return
	}
	escaped := []guard.OrphanProcessTree{}
	if s.orphanGuard != nil {
		if got := s.orphanGuard.EscapedOrphansForService(name); got != nil {
			escaped = got
		}
	}
	if info.PID == 0 {
		respondJSON(w, http.StatusOK, ProcessListResponse{Processes: []ProcessInfo{}, EscapedOrphans: escaped})
		return
	}

	var processes []ProcessInfo
	if s.snapEngine != nil {
		snap := s.snapEngine.Snapshot(false)
		agg := s.snapEngine.CollectServiceResources(snap, info.PID, info.PID, 0)
		if len(agg.Processes) > 0 {
			processes = make([]ProcessInfo, 0, len(agg.Processes))
			for _, pd := range agg.Processes {
				processes = append(processes, ProcessInfo{
					PID:          pd.PID,
					PPID:         pd.PPID,
					User:         pd.User,
					UID:          pd.UID,
					Group:        pd.Group,
					GID:          pd.GID,
					CPUPercent:   pd.CPUPercent,
					MemoryMB:     pd.MemoryMB,
					MemoryRSSMB:  pd.MemoryRSSMB,
					MemoryMetric: pd.MemoryMetric,
					Status:       pd.State,
					ThreadCount:  pd.ThreadCount,
					Command:      pd.Command,
					StartedAt:    pd.StartedAt,
				})
			}
		}
	}
	if len(processes) == 0 {
		var err error
		processes, err = collectProcessTree(info.PID)
		if err != nil || len(processes) == 0 {
			// 降级方案：PID命名空间不一致时（如sandbox环境），通过命令行匹配 /proc
			cmdPattern := ""
			if info.Config != nil && len(info.Config.Command) > 0 {
				cmdPattern = info.Config.Command[0]
			}
			processes = collectProcessTreeByCommand(info.PID, cmdPattern)
		}
	}

	if processes == nil {
		processes = []ProcessInfo{}
	}
	respondJSON(w, http.StatusOK, ProcessListResponse{Processes: processes, EscapedOrphans: escaped})
}
