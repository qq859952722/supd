package cli

import (
	"fmt"
	"net/url"

	"github.com/spf13/cobra"
)

// REQ-F-039: stop 命令 — 停止服务
var (
	stopAll bool
)

var stopCmd = &cobra.Command{
	Use:   "stop <name>",
	Short: "停止服务",
	Long:  "停止指定服务或所有服务。通过 HTTP API 与运行中的 supd 通信。\n副作用：向服务进程组发送 SIGTERM（超时后升级 SIGKILL），使用 --all 会停止所有运行中服务并跳过 down/failed/pending 状态。",
	Example: `  # 停止单个服务
  supd stop web-demo

  # 停止所有服务
  supd stop --all`,
	RunE: runStop,
}

func init() {
	stopCmd.Flags().BoolVar(&stopAll, "all", false, "停止所有服务")
}

// runStop 执行 stop 命令
// REQ-F-039: supd stop <name> / supd stop --all
func runStop(cmd *cobra.Command, args []string) error {
	if stopAll && len(args) > 0 {
		return fmt.Errorf("--all 不能与服务名称同时使用")
	}
	if !stopAll && len(args) == 0 {
		return fmt.Errorf("请指定服务名称或使用 --all")
	}
	if len(args) > 1 {
		return fmt.Errorf("最多指定 1 个服务名称，实际传入 %d 个", len(args))
	}

	client := getAPIClient()
	if err := client.CheckSupdRunning(); err != nil {
		return err
	}

	if stopAll {
		return stopAllServices(client)
	}

	return stopService(client, args[0])
}

func stopService(client *APIClient, name string) error {
	var result map[string]any
	if err := client.PostJSON("/api/services/"+url.PathEscape(name)+"/stop", nil, &result); err != nil {
		return fmt.Errorf("停止服务 %s 失败: %w", name, err)
	}
	infof("服务 %s 已停止", name)
	return nil
}

func stopAllServices(client *APIClient) error {
	// F-07-EX-01：直接调用批量停止端点 POST /api/services/stop，与 start --all 及 WebUI 语义统一（自动跳过 down/failed/pending）
	var response struct {
		Stopped int `json:"stopped"`
		Failed  int `json:"failed"`
		Skipped int `json:"skipped"`
	}
	if err := client.PostJSON("/api/services/stop", nil, &response); err != nil {
		return fmt.Errorf("批量停止服务失败: %w", err)
	}
	infof("批量停止完成：已停止 %d，跳过 %d（未运行），失败 %d", response.Stopped, response.Skipped, response.Failed)
	if response.Failed > 0 {
		return fmt.Errorf("%d 个服务停止失败", response.Failed)
	}
	return nil
}
