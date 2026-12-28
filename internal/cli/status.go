package cli

import (
	"fmt"
	"io"
	"net/url"
	"os"

	"github.com/spf13/cobra"
)

// REQ-F-039: status 命令 — 查询服务状态
var (
	statusOutputFormat = string(OutputTable)
	statusOutputJSON   bool // 测试兼容；CLI 使用 statusOutputFormat
)

var statusCmd = &cobra.Command{
	Use:   "status [name]",
	Short: "查询服务状态",
	Long:  "查询所有服务或指定服务的状态，通过 HTTP API 与运行中的 supd 通信。",
	Example: `  # 查询所有服务状态
  supd status

  # 查询单个服务详情
  supd status web-demo

  # 以 JSON 格式输出（便于脚本处理）
  supd status -o json`,
	Args: maximumNArgs(1),
	RunE: runStatus,
}

func init() {
	statusCmd.Flags().StringVarP(&statusOutputFormat, "output", "o", string(OutputTable), "输出格式 (table|json)")
}

// runStatus 执行 status 命令
// REQ-F-039: 通过 HTTP API 查询服务状态
func runStatus(cmd *cobra.Command, args []string) error {
	formatValue := statusOutputFormat
	if statusOutputJSON {
		formatValue = string(OutputJSON)
	}
	format, err := parseOutputFormat(formatValue)
	if err != nil {
		return err
	}
	client := getAPIClient()
	if err := client.CheckSupdRunning(); err != nil {
		return err
	}

	if len(args) > 0 {
		// 单服务状态
		return showServiceStatusWithFormat(client, args[0], format, cmd)
	}

	// 全部服务状态
	return showAllServicesStatusWithFormat(client, format, cmd)
}

func outputWriter(cmd *cobra.Command) io.Writer {
	if cmd == nil {
		return os.Stdout
	}
	return cmd.OutOrStdout()
}

func showServiceStatus(client *APIClient, name string) error {
	format := OutputTable
	if statusOutputJSON {
		format = OutputJSON
	}
	return showServiceStatusWithFormat(client, name, format, nil)
}

func showServiceStatusWithFormat(client *APIClient, name string, format OutputFormat, cmd *cobra.Command) error {
	var result map[string]any
	if err := client.GetJSON("/api/services/"+url.PathEscape(name), &result); err != nil {
		return fmt.Errorf("查询服务 %s 状态失败: %w", name, err)
	}

	if format == OutputJSON {
		return writeJSON(outputWriter(cmd), result)
	}

	// 表格输出（单服务展示详情：名称/状态/PID/运行时长/重启次数）
	printServiceStatusDetail(result)
	return nil
}

func showAllServicesStatus(client *APIClient) error {
	format := OutputTable
	if statusOutputJSON {
		format = OutputJSON
	}
	return showAllServicesStatusWithFormat(client, format, nil)
}

func showAllServicesStatusWithFormat(client *APIClient, format OutputFormat, cmd *cobra.Command) error {
	var response struct {
		Services []map[string]any `json:"services"`
	}
	if err := client.GetJSON("/api/services", &response); err != nil {
		return fmt.Errorf("查询服务状态失败: %w", err)
	}

	result := response.Services
	if format == OutputJSON {
		return writeJSON(outputWriter(cmd), result)
	}

	if len(result) == 0 {
		infof("没有已配置的服务")
		return nil
	}
	// N-06-01: 表格模式顶部显示当前 CLI 版本与监听地址
	infof("supd 版本: %s | 地址: %s", Version, client.baseURL)

	for _, svc := range result {
		printServiceStatus(svc)
	}
	return nil
}

func printServiceStatus(svc map[string]any) {
	name, _ := svc["name"].(string)
	status, _ := svc["status"].(string)
	if status == "" {
		status, _ = svc["state"].(string)
	}
	fmt.Printf("%-30s %s\n", name, status)
}

func printServiceStatusDetail(svc map[string]any) {
	name, _ := svc["name"].(string)
	status, _ := svc["status"].(string)
	if status == "" {
		status, _ = svc["state"].(string)
	}
	fmt.Printf("%-30s %s", name, status)
	if pid, ok := svc["pid"].(float64); ok && pid > 0 {
		fmt.Printf("  pid=%d", int(pid))
	}
	if uptime, ok := svc["uptime"].(string); ok && uptime != "" {
		fmt.Printf("  uptime=%s", uptime)
	} else if uptimeSec, ok := svc["uptime"].(float64); ok && uptimeSec > 0 {
		fmt.Printf("  uptime=%.0fs", uptimeSec)
	} else if uptimeSec, ok := svc["uptime_seconds"].(float64); ok && uptimeSec > 0 {
		fmt.Printf("  uptime=%.0fs", uptimeSec)
	}
	if restarts, ok := svc["restart_count"].(float64); ok {
		fmt.Printf("  restarts=%d", int(restarts))
	}
	fmt.Println()
}
