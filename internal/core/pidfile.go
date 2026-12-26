package core

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// PID 文件机制：记录 supd 管理的子进程，下次启动时识别并清理孤儿进程。
//
// 使用场景：supd 被 SIGKILL 强杀时，graceful shutdown 无机会执行，
// 子进程（在独立进程组中）成为孤儿继续运行。下次 supd 启动时
// 通过扫描 PID 文件识别这些孤儿并 SIGKILL，避免端口/锁文件冲突。
//
// PID 文件位置：<baseDir>/.supd/pids/<service_name>.pid
// 文件格式：JSON，含 PID/PGID/Command/StartTime

// pidFileRecord PID 文件记录
type pidFileRecord struct {
	Name               string   `json:"name"`
	PID                int      `json:"pid"`
	PGID               int      `json:"pgid"`
	Command            []string `json:"command"`
	StartTime          int64    `json:"start_time"`                      // Unix 时间戳（秒）
	StartTimeTicks     int64    `json:"start_time_ticks,omitempty"`      // /proc/<pid>/stat 字段 22（A-13-3 防 PID 复用）
	SupdPID            int      `json:"supd_pid,omitempty"`              // 写入该 PID 文件的 supd 主进程 PID（A-13-EX-1 防双实例误杀）
	SupdStartTimeTicks int64    `json:"supd_start_time_ticks,omitempty"` // supd 主进程启动时钟滴答数
}

// AcquireInstanceLock 在 <baseDir>/.supd/supd.pid 上获取非阻塞排他文件锁（flock），
// 防止同一工作目录被两个 supd 实例并发运行而互相误杀受管服务或争抢资源。
func AcquireInstanceLock(baseDir string) (func(), error) {
	dir := filepath.Join(baseDir, ".supd")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("create instance lock dir: %w", err)
	}
	lockPath := filepath.Join(dir, "supd.pid")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return nil, fmt.Errorf("open instance lock file %s: %w", lockPath, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("another supd instance is already running for workdir %s (lock %s busy): %w", baseDir, lockPath, err)
	}
	_ = f.Truncate(0)
	_, _ = f.Seek(0, 0)
	_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
	_ = f.Sync()
	release := func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
	return release, nil
}

// readProcStartTimeTicks 读取 /proc/<pid>/stat 第 22 字段（进程启动时钟滴答数）。
func readProcStartTimeTicks(pid int) (int64, bool) {
	if pid <= 0 {
		return 0, false
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, false
	}
	raw := string(data)
	rparen := strings.LastIndexByte(raw, ')')
	if rparen < 0 || rparen+2 >= len(raw) {
		return 0, false
	}
	// ')' 之后第 1 个字段是 state（stat 第 3 字段），第 22 字段对应下标 19
	fields := strings.Fields(raw[rparen+2:])
	if len(fields) < 20 {
		return 0, false
	}
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil || ticks <= 0 {
		return 0, false
	}
	return ticks, true
}

// pidFilePath 返回服务的 PID 文件路径
func pidFilePath(baseDir, name string) string {
	return filepath.Join(baseDir, ".supd", "pids", name+".pid")
}

// writePIDFile 写入服务的 PID 文件（原子写入）
func writePIDFile(baseDir, name string, proc *Process) error {
	dir := filepath.Dir(pidFilePath(baseDir, name))
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create pidfile dir: %w", err)
	}

	ticks, ok := readProcStartTimeTicks(proc.PID())
	if !ok {
		slog.Warn("pidfile: failed to read process starttime ticks", "service", name, "pid", proc.PID())
	}
	supdPID := os.Getpid()
	supdTicks, ok := readProcStartTimeTicks(supdPID)
	if !ok {
		slog.Warn("pidfile: failed to read supd starttime ticks", "pid", supdPID)
	}
	rec := pidFileRecord{
		Name:               name,
		PID:                proc.PID(),
		PGID:               proc.PGID(),
		Command:            proc.Command(),
		StartTime:          proc.StartTime().Unix(),
		StartTimeTicks:     ticks,
		SupdPID:            supdPID,
		SupdStartTimeTicks: supdTicks,
	}

	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("marshal pidfile: %w", err)
	}

	path := pidFilePath(baseDir, name)
	// A-13-002 修复：使用 CreateTemp 唯一临时文件 + fsync + 失败清理，避免固定 .tmp 竞态或断电撕裂
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+name+".pid-*")
	if err != nil {
		return fmt.Errorf("create pidfile temp: %w", err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := func() { _ = os.Remove(tmpPath) }
	if err := tmp.Chmod(0644); err != nil {
		_ = tmp.Close()
		cleanupTmp()
		return fmt.Errorf("chmod pidfile temp: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanupTmp()
		return fmt.Errorf("write pidfile: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanupTmp()
		return fmt.Errorf("sync pidfile: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanupTmp()
		return fmt.Errorf("close pidfile: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		cleanupTmp()
		return fmt.Errorf("rename pidfile: %w", err)
	}
	return nil
}

// removePIDFile 删除服务的 PID 文件
func removePIDFile(baseDir, name string) {
	_ = os.Remove(pidFilePath(baseDir, name))
}

// ReapOrphans 扫描 PID 文件目录，清理上次 supd 异常退出后遗留的孤儿进程。
// 对仍存活的孤儿进程发送 SIGKILL 到整个进程组，然后删除 PID 文件。
// 返回被清理的服务名列表。
func ReapOrphans(baseDir string) []string {
	dir := filepath.Join(baseDir, ".supd", "pids")
	entries, err := os.ReadDir(dir)
	if err != nil {
		// 目录不存在或无权限，无孤儿可清理
		return nil
	}

	var reaped []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".pid") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".pid")
		path := filepath.Join(dir, entry.Name())

		data, err := os.ReadFile(path)
		if err != nil {
			_ = os.Remove(path)
			continue
		}

		var rec pidFileRecord
		if err := json.Unmarshal(data, &rec); err != nil {
			_ = os.Remove(path)
			continue
		}

		// 检查进程是否存活
		if !processAlive(rec.PID) {
			// 进程已退出，清理过期 PID 文件
			_ = os.Remove(path)
			continue
		}

		// A-13-EX-1 修复：若记录了所属 supd PID 且该 supd 实例仍然存活，绝不可误杀其受管服务
		if rec.SupdPID > 0 && rec.SupdPID != os.Getpid() && processAlive(rec.SupdPID) {
			if rec.SupdStartTimeTicks <= 0 {
				slog.Warn("PID 文件所属 supd 进程仍存活，跳过孤儿清理",
					"service", name, "supd_pid", rec.SupdPID, "pid", rec.PID)
				continue
			}
			if curSupdTicks, ok := readProcStartTimeTicks(rec.SupdPID); !ok || curSupdTicks == rec.SupdStartTimeTicks {
				slog.Warn("PID 文件所属 supd 进程仍存活，跳过孤儿清理",
					"service", name, "supd_pid", rec.SupdPID, "pid", rec.PID)
				continue
			}
		}

		// 验证启动时间戳 ticks（A-13-3 / EX-3 防 PID 复用：无法确认 ticks 一致时宁可漏杀不误杀）
		if rec.StartTimeTicks > 0 {
			curTicks, ok := readProcStartTimeTicks(rec.PID)
			if !ok {
				slog.Warn("无法读取进程启动 ticks，跳过孤儿清理以防误杀",
					"service", name, "pid", rec.PID)
				continue
			}
			if curTicks != rec.StartTimeTicks {
				_ = os.Remove(path)
				continue
			}
		}

		// 验证命令行匹配（防止 PID 复用）
		if !commandMatches(rec.PID, rec.Command) {
			// PID 已被其他进程复用，不是我们的孤儿
			_ = os.Remove(path)
			continue
		}

		// H-07-3 修复：显式排除 PID<=1、自身 PID 与自身 PGID，确保绝不误杀自身进程组
		if rec.PID <= 1 || rec.PID == os.Getpid() {
			slog.Warn("跳过受保护 PID 清理", "service", name, "pid", rec.PID)
			_ = os.Remove(path)
			continue
		}
		// 确认是孤儿进程，SIGKILL 整个进程组（守卫 PGID > 1 && != 自身进程组，且校验 PGID 仍属于该 PID）
		slog.Warn("检测到孤儿进程，正在清理",
			"service", name, "pid", rec.PID, "pgid", rec.PGID)
		actualPGID, pgidErr := syscall.Getpgid(rec.PID)
		if rec.PGID > 1 && rec.PGID != syscall.Getpgrp() && pgidErr == nil && actualPGID == rec.PGID {
			if err := syscall.Kill(-rec.PGID, syscall.SIGKILL); err != nil {
				// 进程组可能已不存在，尝试 kill 单个 PID
				_ = syscall.Kill(rec.PID, syscall.SIGKILL)
			}
		} else {
			_ = syscall.Kill(rec.PID, syscall.SIGKILL)
		}
		reaped = append(reaped, name)
		_ = os.Remove(path)
	}

	return reaped
}

// processAlive 检查 PID 是否存活
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	// kill(pid, 0) 不实际发信号，只检查进程是否存在
	return syscall.Kill(pid, 0) == nil
}

// commandMatches 读取 /proc/<pid>/cmdline 验证命令行是否匹配
// 防止 PID 复用导致误杀无关进程
func commandMatches(pid int, expected []string) bool {
	if len(expected) == 0 {
		return false
	}
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}
	// /proc/<pid>/cmdline 用 \0 分隔参数
	actual := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
	if len(actual) != len(expected) {
		return false
	}
	for i, arg := range expected {
		if actual[i] != arg {
			return false
		}
	}
	return true
}
