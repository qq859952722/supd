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
	var response struct {
		Services []map[string]any `json:"services"`
	}
	if err := client.GetJSON("/api/services", &response); err != nil {
		return fmt.Errorf("获取服务列表失败: %w", err)
	}

	services := response.Services
	var failed int
	for _, svc := range services {
		name, _ := svc["name"].(string)
		if name == "" {
			continue
		}
		// N-02-01 / F-07-01：API 返回 status 字段（而非 state），CLI stop --all 过滤已停止状态跳过
		if status, _ := svc["status"].(string); status == "down" || status == "failed" || status == "pending" {
			infof("  服务 %s 已停止（状态: %s），跳过", name, status)
			continue
		}
		if err := stopService(client, name); err != nil {
			failed++
			infof("  停止 %s 失败: %v", name, err)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d 个服务停止失败", failed)
	}
	return nil
}
