package api

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/extension"
	"github.com/supdorg/supd/internal/logging"
)

// --- TaskProvider 适配器 ---

type CoreTaskProvider struct {
	TaskMgr *extension.TaskManager
	LogDir  string
}

func (p *CoreTaskProvider) ListRuns(filter extension.RunFilter) []*extension.RunResult {
	if p.TaskMgr == nil {
		return []*extension.RunResult{}
	}
	runs := p.TaskMgr.ListRuns(filter)
	if runs == nil {
		return []*extension.RunResult{}
	}
	return runs
}

func (p *CoreTaskProvider) GetRun(runID string) *extension.RunResult {
	if p.TaskMgr == nil {
		return nil
	}
	return p.TaskMgr.GetRun(runID)
}

func (p *CoreTaskProvider) CancelRun(runID string) error {
	if p.TaskMgr == nil {
		return fmt.Errorf("task manager not configured")
	}
	run := p.TaskMgr.GetRun(runID)
	if run == nil {
		return errors.NewServiceError(errors.ErrRunNotFound, fmt.Sprintf("run %s not found", runID))
	}
	if run.IsTerminal() {
		return errors.NewServiceError(errors.ErrRunAlreadyDone, fmt.Sprintf("run %s already in terminal state: %s", runID, run.State))
	}
	// N-03-001 修复：实际调用 ConcurrencyManager.CancelRun 终止进程
	if !p.TaskMgr.CancelRun(runID) {
		return errors.NewServiceError(errors.ErrRunAlreadyDone, fmt.Sprintf("run %s not found in concurrency manager (may have already completed)", runID))
	}
	return nil
}

func (p *CoreTaskProvider) GetRunLogs(runID string, sincePos int64) ([]string, int64, error) {
	run := p.GetRun(runID)
	if run == nil {
		return nil, 0, errors.NewServiceError(errors.ErrRunNotFound, fmt.Sprintf("run %s not found", runID))
	}

	// 全局扩展和服务级扩展现在都写入独立日志文件：
	// /var/log/supd/extensions/<ext-name>/<run_id>.log
	logPath := filepath.Join(p.LogDir, "extensions", run.ExtensionName, run.RunID+".log")
	f, err := os.Open(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, 0, nil
		}
		return nil, 0, err
	}
	defer f.Close()

	// D-04-1 修复：若日志被清空/截断导致 sincePos > 文件大小，自动复位从头读取
	if info, statErr := f.Stat(); statErr == nil && sincePos > info.Size() {
		sincePos = 0
	}
	if sincePos > 0 {
		if _, err := f.Seek(sincePos, io.SeekStart); err != nil {
			return nil, sincePos, err
		}
	}

	// G-02-01: 单次读取上限 1MB，防止整文件瞬时内存放大，调用方通过 pos 续读
	const maxRunLogChunkBytes = 1024 * 1024
	limited := io.LimitReader(f, maxRunLogChunkBytes)
	lines := []string{}
	scanner := bufio.NewScanner(limited)
	// G-04-001 修复：提升扩展日志行缓冲至 1MB，避免超长行报 ErrTooLong
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}

	pos, _ := f.Seek(0, io.SeekCurrent)
	return lines, pos, scanner.Err()
}

// IsRunLogTruncated 检查扩展运行日志是否已触发 10MB 硬上限截断标记（N-03-01）。
func (p *CoreTaskProvider) IsRunLogTruncated(runID string) bool {
	run := p.GetRun(runID)
	if run == nil {
		return false
	}
	logPath := filepath.Join(p.LogDir, "extensions", run.ExtensionName, run.RunID+".log")
	f, err := os.Open(logPath)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return false
	}
	const tailWindow int64 = 256
	start := info.Size() - tailWindow
	if start < 0 {
		start = 0
	}
	buf := make([]byte, info.Size()-start)
	if _, err := f.ReadAt(buf, start); err != nil && err != io.EOF {
		return false
	}
	marker := strings.TrimSpace(logging.ExtensionLogTruncateMarker)
	return strings.Contains(string(buf), marker)
}

// DeleteRunLogs 清空指定运行的日志文件
func (p *CoreTaskProvider) DeleteRunLogs(runID string) error {
	run := p.GetRun(runID)
	if run == nil {
		return errors.NewServiceError(errors.ErrRunNotFound, fmt.Sprintf("run %s not found", runID))
	}

	logPath := filepath.Join(p.LogDir, "extensions", run.ExtensionName, run.RunID+".log")
	if err := os.Truncate(logPath, 0); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// ClearRuns 清除匹配过滤条件的终态任务记录
func (p *CoreTaskProvider) ClearRuns(filter extension.RunFilter) int {
	return p.TaskMgr.ClearRuns(filter)
}
