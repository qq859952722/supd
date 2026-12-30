package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

// REQ-F-039: logs 命令 — 查看日志
var (
	logsFollow bool
	logsLines  int
	logsSince  string
)

var logsCmd = &cobra.Command{
	Use:   "logs <name>",
	Short: "查看服务日志",
	Long:    "查看指定服务的运行日志。通过 HTTP API 与运行中的 supd 通信。",
	Example: "  supd logs nginx -n 50\n  supd logs nginx -f --since 10m",
	Args:  exactArgs(1),
	RunE:  runLogs,
}

func init() {
	logsCmd.Flags().BoolVarP(&logsFollow, "follow", "f", false, "实时跟踪日志输出")
	logsCmd.Flags().IntVarP(&logsLines, "lines", "n", 100, "显示最近 N 行日志 (默认 100)")
	logsCmd.Flags().StringVar(&logsSince, "since", "", "仅显示指定时间之后的日志 (如 1h, 30m，本地按日志时间戳过滤)")
}

// flexString 兼容后端 LongPollResponse 返回的 string 游标以及旧版数值游标
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*f = flexString(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err == nil {
		*f = flexString(n.String())
		return nil
	}
	return fmt.Errorf("cannot unmarshal %s into cursor", string(b))
}

type serviceLogPollResp struct {
	Data []struct {
		Content string `json:"content"`
	} `json:"data"`
	NextSince flexString `json:"next_since"`
	HasMore   bool       `json:"has_more"`
}

// fetchLogTailPages 循环按 next_since + limit=1000 翻页读取直至 !has_more（F-07-01），
// 本地仅保留尾部 maxLines 行以防大日志 OOM，同时返回最终游标供 follow 续读。
func fetchLogTailPages(client *APIClient, name string, cutoff time.Time, maxLines int) ([]string, string, error) {
	cursor := "0"
	var tail []string
	const pageLimit = 1000
	for {
		pollResp, err := fetchLogPoll(client, fmt.Sprintf("/api/services/%s/logs?since=%s&limit=%d", url.PathEscape(name), url.QueryEscape(cursor), pageLimit))
		if err != nil {
			return nil, cursor, err
		}
		pageLines := filterLogLines(pollResp, cutoff)
		if len(pageLines) > 0 {
			tail = append(tail, pageLines...)
			if maxLines > 0 && len(tail) > maxLines {
				tail = tail[len(tail)-maxLines:]
			}
		}
		nextCursor := string(pollResp.NextSince)
		if nextCursor != "" {
			cursor = nextCursor
		}
		if !pollResp.HasMore || nextCursor == "" {
			break
		}
		if len(pollResp.Data) == 0 {
			break
		}
	}
	return tail, cursor, nil
}

// runLogs 执行 logs 命令
// REQ-F-039 / WP7-003 修复：统一解码 LongPollResponse 逐行输出，-f 使用 API 原生 since=<next_since>&wait=true 长轮询。
func runLogs(cmd *cobra.Command, args []string) error {
	// P-02-02：本地参数校验前置于连通性检查
	name := args[0]
	if logsLines <= 0 {
		return fmt.Errorf("无效的 -n/--lines 值 %d：必须为正整数", logsLines)
	}
	var cutoff time.Time
	if logsSince != "" {
		duration, err := parseDuration(logsSince)
		if err != nil {
			return fmt.Errorf("无效的 --since 值 %q: %w", logsSince, err)
		}
		cutoff = time.Now().Add(-duration)
	}

	client := getAPIClient()
	if err := client.CheckSupdRunning(); err != nil {
		return err
	}

	if logsFollow {
		return followLogs(client, name, cutoff, logsLines)
	}

	lines, _, err := fetchLogTailPages(client, name, cutoff, logsLines)
	if err != nil {
		return err
	}
	for _, line := range lines {
		fmt.Println(line)
	}
	return nil
}

func fetchLogs(client *APIClient, path string) error {
	pollResp, err := fetchLogPoll(client, path)
	if err != nil {
		return err
	}
	for _, item := range pollResp.Data {
		fmt.Println(item.Content)
	}
	return nil
}

func fetchLogPoll(client *APIClient, path string) (*serviceLogPollResp, error) {
	return fetchLogPollContext(context.Background(), client, path)
}

func fetchLogPollContext(ctx context.Context, client *APIClient, path string) (*serviceLogPollResp, error) {
	resp, err := client.GetWithContext(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("获取日志失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, parseAPIError(resp.StatusCode, body)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("读取日志响应失败: %w", err)
	}
	trimmed := strings.TrimSpace(string(body))
	var out serviceLogPollResp
	if strings.HasPrefix(trimmed, "{") {
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, fmt.Errorf("解析日志响应失败: %w", err)
		}
		return &out, nil
	}
	// 兼容纯文本日志响应
	if trimmed != "" {
		for _, line := range strings.Split(strings.TrimRight(string(body), "\n"), "\n") {
			out.Data = append(out.Data, struct {
				Content string `json:"content"`
			}{Content: line})
		}
	}
	return &out, nil
}

func filterLogLines(pollResp *serviceLogPollResp, cutoff time.Time) []string {
	if pollResp == nil {
		return nil
	}
	lines := make([]string, 0, len(pollResp.Data))
	for _, item := range pollResp.Data {
		if !cutoff.IsZero() && strings.HasPrefix(item.Content, "[") {
			if idx := strings.IndexByte(item.Content, ']'); idx > 1 {
				if ts, err := time.Parse(time.RFC3339Nano, item.Content[1:idx]); err == nil && ts.Before(cutoff) {
					continue
				}
			}
		}
		lines = append(lines, item.Content)
	}
	return lines
}

// followLogs 实时跟踪日志输出，使用后端原生 since=<cursor>&wait=true 长轮询协议（WP7-003）。
func followLogs(client *APIClient, name string, cutoff time.Time, initialLines int) error {
	lines, cursor, err := fetchLogTailPages(client, name, cutoff, initialLines)
	if err != nil {
		return err
	}
	for _, line := range lines {
		fmt.Println(line)
	}
	if cursor == "" {
		cursor = "0"
	}

	// EX-3 修复：使用 signal.NotifyContext 传入长轮询请求，Ctrl-C 立即中断阻塞
	pollCtx, stopSig := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSig()

	backoff := 2 * time.Second
	const maxBackoff = 30 * time.Second
	for {
		if pollCtx.Err() != nil {
			return nil
		}
		nextResp, err := fetchLogPollContext(pollCtx, client, fmt.Sprintf("/api/services/%s/logs?since=%s&wait=true", url.PathEscape(name), url.QueryEscape(cursor)))
		if err != nil {
			if pollCtx.Err() != nil {
				return nil
			}
			fmt.Fprintf(os.Stderr, "获取日志失败: %v\n", err)
			select {
			case <-pollCtx.Done():
				return nil
			case <-time.After(backoff):
				backoff *= 2
				if backoff > maxBackoff {
					backoff = maxBackoff
				}
				continue
			}
		}
		backoff = 2 * time.Second
		for _, line := range filterLogLines(nextResp, cutoff) {
			fmt.Println(line)
		}
		if nextResp.NextSince != "" {
			cursor = string(nextResp.NextSince)
		}
	}
}

const maxDurationDays = int(math.MaxInt64 / (24 * time.Hour))

// parseDuration 解析人类友好的正时长字符串（支持 Nd 及 Go time.ParseDuration 格式）。
// P-02-02：严格拒绝 <= 0 的时长、畸形天数字面量与溢出值。
func parseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if len(s) == 0 {
		return 0, fmt.Errorf("empty duration")
	}
	if strings.HasSuffix(s, "d") {
		numStr := strings.TrimSuffix(s, "d")
		days, err := strconv.Atoi(numStr)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		if days <= 0 {
			return 0, fmt.Errorf("duration must be positive: %q", s)
		}
		if days > maxDurationDays {
			return 0, fmt.Errorf("duration overflow: %q", s)
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return 0, fmt.Errorf("duration must be positive: %q", s)
	}
	return d, nil
}
