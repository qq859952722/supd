package cli

import (
	"fmt"
	"net/url"

	"github.com/spf13/cobra"
)

// REQ-F-039: start 命令 — 启动服务
var (
	startAll bool
)

var startCmd = &cobra.Command{
	Use:   "start <name>",
	Short: "启动服务",
	Long:  "启动指定服务或所有服务。通过 HTTP API 与运行中的 supd 通信。",
	Example: `  # 启动单个服务
  supd start web-demo

  # 启动所有服务
  supd start --all`,
	RunE: runStart,
}

func init() {
	startCmd.Flags().BoolVar(&startAll, "all", false, "启动所有服务")
}

// runStart 执行 start 命令
// REQ-F-039: supd start <name> / supd start --all
func runStart(cmd *cobra.Command, args []string) error {
	if startAll && len(args) > 0 {
		return fmt.Errorf("--all 不能与服务名称同时使用")
	}
	if !startAll && len(args) == 0 {
		return fmt.Errorf("请指定服务名称或使用 --all")
	}
	if len(args) > 1 {
		return fmt.Errorf("最多指定 1 个服务名称，实际传入 %d 个", len(args))
	}

	client := getAPIClient()
	if err := client.CheckSupdRunning(); err != nil {
		return err
	}

	if startAll {
		return startAllServices(client)
	}

	return startService(client, args[0])
}

func startService(client *APIClient, name string) error {
	var result map[string]any
	if err := client.PostJSON("/api/services/"+url.PathEscape(name)+"/start", nil, &result); err != nil {
		return fmt.Errorf("启动服务 %s 失败: %w", name, err)
	}
	infof("服务 %s 已启动", name)
	return nil
}

func startAllServices(client *APIClient) error {
	// M-01：直接调用批量启动端点 POST /api/services/start，与 WebUI/API 语义统一（自动跳过 autostart: false）
	var response struct {
		Started int `json:"started"`
		Failed  int `json:"failed"`
		Skipped int `json:"skipped"`
	}
	if err := client.PostJSON("/api/services/start", nil, &response); err != nil {
		return fmt.Errorf("批量启动服务失败: %w", err)
	}
	infof("批量启动完成：已启动 %d，跳过 %d（autostart: false），失败 %d", response.Started, response.Skipped, response.Failed)
	if response.Failed > 0 {
		return fmt.Errorf("%d 个服务启动失败", response.Failed)
	}
	return nil
}
