package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

// REQ-F-039: runtimes 子命令组 — 运行时管理
var runtimesCmd = &cobra.Command{
	Use:   "runtimes",
	Short: "运行时管理",
	Long:    "管理运行时（如 bun、deno，通过 HTTP API 与运行中的 supd 通信）：列出、安装、移除。",
	Example: "  supd runtimes list\n  supd runtimes install bun /usr/local/bin/bun\n  supd runtimes remove bun",
}

var runtimesListCmd = &cobra.Command{
	Use:   "list",
	Short: "列出所有运行时",
	RunE:  runRuntimesList,
}

var runtimesInstallCmd = &cobra.Command{
	Use:   "install <name> <path>",
	Short: "安装运行时",
	Long:  "将可执行文件注册为运行时别名。path 支持绝对路径或相对默认工作目录的路径。",
	Args:  exactArgs(2),
	RunE:  runRuntimesInstall,
}

var runtimesRemoveCmd = &cobra.Command{
	Use:   "remove <name>",
	Short: "移除运行时",
	Long:  "从运行时注册表中移除指定别名；依赖该别名的服务或扩展在下次启动/重检时将不可用。",
	Args:  exactArgs(1),
	RunE:  runRuntimesRemove,
}

func init() {
	runtimesCmd.AddCommand(runtimesListCmd)
	runtimesCmd.AddCommand(runtimesInstallCmd)
	runtimesCmd.AddCommand(runtimesRemoveCmd)
}

// REQ-F-039: supd runtimes list
// BUG-05 修复：原代码调用 /api/settings/runtimes（返回 map）却按 {"runtimes":{...}} 解析，
// 导致永远显示"没有已配置的运行时"。改为调用 /api/runtimes 获取完整运行时列表（含 source/available）。
func runRuntimesList(cmd *cobra.Command, args []string) error {
	client := getAPIClient()
	if err := client.CheckSupdRunning(); err != nil {
		return err
	}

	var resp struct {
		Runtimes []struct {
			Alias     string `json:"alias"`
			Path      string `json:"path"`
			Source    string `json:"source"`
			Available bool   `json:"available"`
		} `json:"runtimes"`
		Default string `json:"default"`
	}
	if err := client.GetJSON("/api/runtimes", &resp); err != nil {
		return fmt.Errorf("获取运行时列表失败: %w", err)
	}

	if len(resp.Runtimes) == 0 {
		infof("没有已配置的运行时")
		return nil
	}

	for _, rt := range resp.Runtimes {
		status := ""
		if !rt.Available {
			status = " [unavailable]"
		}
		fmt.Printf("%-20s %-40s %s%s\n", rt.Alias, rt.Path, rt.Source, status)
	}
	return nil
}

// REQ-F-039: supd runtimes install <name> <path>
func runRuntimesInstall(cmd *cobra.Command, args []string) error {
	name := args[0]
	execPath := args[1]
	if execPath == "" {
		return fmt.Errorf("运行时路径不能为空")
	}

	client := getAPIClient()
	if err := client.CheckSupdRunning(); err != nil {
		return err
	}

	// P-02-02 / WP7-008 修复：GET 失败必须中止，禁止置空 map 后 PUT 覆盖清空已有 runtimes
	runtimesMap := make(map[string]string)
	if err := client.GetJSON("/api/settings/runtimes", &runtimesMap); err != nil {
		return fmt.Errorf("获取当前运行时配置失败: %w", err)
	}
	if runtimesMap == nil {
		runtimesMap = make(map[string]string)
	}
	runtimesMap[name] = execPath

	var result map[string]any
	if err := client.PutJSON("/api/settings/runtimes", runtimesMap, &result); err != nil {
		return fmt.Errorf("安装运行时 %s 失败: %w", name, err)
	}

	infof("运行时 %s 已安装: %s", name, execPath)
	return nil
}

// REQ-F-039: supd runtimes remove <name>
func runRuntimesRemove(cmd *cobra.Command, args []string) error {
	name := args[0]

	client := getAPIClient()
	if err := client.CheckSupdRunning(); err != nil {
		return err
	}

	// P-02-02 修复：从 /api/settings/runtimes 获取并移除指定键（扁平 map[string]string）
	runtimesMap := make(map[string]string)
	if err := client.GetJSON("/api/settings/runtimes", &runtimesMap); err != nil {
		return fmt.Errorf("获取当前运行时配置失败: %w", err)
	}
	if runtimesMap == nil {
		runtimesMap = make(map[string]string)
	}
	// F-07-002 修复：移除不存在的运行时别名时返回明确错误
	if _, exists := runtimesMap[name]; !exists {
		return fmt.Errorf("运行时 %s 不存在", name)
	}
	delete(runtimesMap, name)

	var result map[string]any
	if err := client.PutJSON("/api/settings/runtimes", runtimesMap, &result); err != nil {
		return fmt.Errorf("移除运行时 %s 失败: %w", name, err)
	}

	infof("运行时 %s 已移除", name)
	return nil
}
