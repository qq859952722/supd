package api

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/supdorg/supd/internal/logging"
)

// --- LogProvider 适配器 ---

type FileLogProvider struct {
	LogDir string
}

func (p *FileLogProvider) GetServiceLogs(serviceName string, sincePos int64) ([]string, int64, error) {
	lines, pos, _, err := p.GetServiceLogsLimited(serviceName, sincePos, 0)
	return lines, pos, err
}

// GetServiceLogsLimited 按 limit 从头部截断读取并精确推进 nextPos（D-03-2 修复），避免尾部截断永久丢失最早的新日志行。
// limit <= 0 表示读取全部剩余行。
func (p *FileLogProvider) GetServiceLogsLimited(serviceName string, sincePos int64, limit int) ([]string, int64, bool, error) {
	logPath := filepath.Join(p.LogDir, "services", serviceName, "current")
	f, err := os.Open(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, false, nil
		}
		return nil, 0, false, err
	}
	defer f.Close()

	// D-04-1 修复：若日志轮转或截断导致 sincePos 超过当前文件大小，自动复位从头读取
	if info, statErr := f.Stat(); statErr == nil && sincePos > info.Size() {
		sincePos = 0
	}
	if sincePos > 0 {
		if _, err := f.Seek(sincePos, io.SeekStart); err != nil {
			return nil, sincePos, false, err
		}
	}

	// REQ-F-010: 服务级扩展日志也写入此文件（前缀 [ext:<name>]）
	// 进程日志接口应仅返回服务进程输出，过滤掉扩展日志行
	var lines []string
	reader := bufio.NewReader(f)
	offset := sincePos
	nextPos := sincePos
	hasMore := false
	for {
		raw, readErr := reader.ReadBytes('\n')
		if len(raw) > 0 {
			offset += int64(len(raw))
			line := strings.TrimRight(string(raw), "\r\n")
			// R-04-001 修复：仅过滤格式为 "[timestamp] [level] [ext:...]" 的真实扩展协议行，避免误过滤含 "[ext:" 的正常服务日志
			isExtLine := strings.HasPrefix(line, "[ext:") || (strings.HasPrefix(line, "[") && strings.Contains(line, "] [ext:"))
			if !isExtLine {
				if limit > 0 && len(lines) >= limit {
					hasMore = true
					break
				}
				lines = append(lines, line)
				nextPos = offset
			} else if limit <= 0 || len(lines) < limit {
				nextPos = offset
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return nil, sincePos, false, readErr
		}
	}

	if !hasMore {
		nextPos = offset
	}
	return lines, nextPos, hasMore, nil
}

func (p *FileLogProvider) SearchServiceLogs(serviceName string, pattern string, maxLines int) ([]string, error) {
	return p.SearchServiceLogsFiltered(serviceName, pattern, maxLines, nil)
}

// SearchServiceLogsFiltered 在流式扫描阶段前置执行 filter 后再按 maxLines 截断（G-01-01）。
func (p *FileLogProvider) SearchServiceLogsFiltered(serviceName string, pattern string, maxLines int, filter func(line string) bool) ([]string, error) {
	logDir := filepath.Join(p.LogDir, "services")
	result, err := logging.SearchLogs(logging.SearchParams{
		Pattern:     pattern,
		ServiceName: serviceName,
		LogDir:      logDir,
		MaxLines:    maxLines,
		LineFilter:  filter,
	})
	if err != nil {
		return nil, err
	}

	lines := make([]string, 0, len(result.Lines))
	for _, sl := range result.Lines {
		lines = append(lines, sl.Content)
	}
	return lines, nil
}
