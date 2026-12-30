package cli

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

// REQ-F-039: ext 子命令组 — 扩展操作
var (
	extAction       string
	extEnv          []string
	extService      string
	extOutputFormat = string(OutputTable)
)

var extCmd = &cobra.Command{
	Use:   "ext",
	Short: "扩展操作",
	Long:    "管理全局或服务级扩展（通过 HTTP API 与运行中的 supd 通信）：列出、查看详情、运行、查看状态。",
	Example: "  supd ext list\n  supd ext run backup --action start\n  supd ext run sync -s nginx --action reload",
}

var extListCmd = &cobra.Command{
	Use:   "list",
	Short: "列出所有扩展",
	RunE:  runExtList,
}

var extShowCmd = &cobra.Command{
	Use:   "show <name>",
	Short: "显示扩展详情",
	Args:  exactArgs(1),
	RunE:  runExtShow,
}

var extRunCmd = &cobra.Command{
	Use:   "run <name>",
	Short: "运行扩展",
	Long:  "运行指定扩展的某个 action。必须指定 --action 参数。",
	Args:  exactArgs(1),
	RunE:  runExtRun,
}

var extStatusCmd = &cobra.Command{
	Use:   "status <name>",
	Short: "查看扩展运行状态",
	Args:  exactArgs(1),
	RunE:  runExtStatus,
}

func init() {
	extCmd.PersistentFlags().StringVarP(&extService, "service", "s", "", "目标服务名（操作服务级扩展时指定）")
	extListCmd.Flags().StringVarP(&extOutputFormat, "output", "o", string(OutputTable), "输出格式 (table|json)")
	extShowCmd.Flags().StringVarP(&extOutputFormat, "output", "o", string(OutputTable), "输出格式 (table|json)")
	extRunCmd.Flags().StringVar(&extAction, "action", "", "要运行的 action ID (必填)")
	extRunCmd.Flags().StringArrayVar(&extEnv, "env", nil, "环境变量 KEY=value")

	extCmd.AddCommand(extListCmd)
	extCmd.AddCommand(extShowCmd)
	extCmd.AddCommand(extRunCmd)
	extCmd.AddCommand(extStatusCmd)
}

func extServiceQuery() string {
	if extService == "" {
		return ""
	}
	return "?service=" + url.QueryEscape(extService)
}

// REQ-F-039: supd ext list
func runExtList(cmd *cobra.Command, args []string) error {
	// P-02-02：本地输出格式校验前置于连通性检查
	format, err := parseOutputFormat(extOutputFormat)
	if err != nil {
		return err
	}

	client := getAPIClient()
	if err := client.CheckSupdRunning(); err != nil {
		return err
	}

	var result []map[string]any
	if err := client.GetJSON("/api/extensions", &result); err != nil {
		return fmt.Errorf("列出扩展失败: %w", err)
	}

	if len(result) == 0 {
		if format == OutputJSON {
			fmt.Println("[]")
			return nil
		}
		infof("没有已配置的扩展")
		return nil
	}

	if format == OutputJSON {
		data, _ := json.MarshalIndent(result, "", "  ")
		fmt.Println(string(data))
		return nil
	}
	tw := tabwriter.NewWriter(outputWriter(cmd), 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSCOPE\tSTATE\tTRIGGER\tVERSION")
	for _, item := range result {
		name, _ := item["name"].(string)
		svc, _ := item["service"].(string)
		scope := "global"
		if svc != "" {
			scope = "service:" + svc
		}
		state, _ := item["display_state"].(string)
		if state == "" {
			if enabled, ok := item["enabled"].(bool); ok && !enabled {
				state = "disabled"
			} else {
				state = "enabled"
			}
		}
		trigger, _ := item["trigger_type"].(string)
		version, _ := item["version"].(string)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", name, scope, state, trigger, version)
	}
	_ = tw.Flush()
	return nil
}

// REQ-F-039: supd ext show <name>
func runExtShow(cmd *cobra.Command, args []string) error {
	// P-02-02：本地输出格式校验前置于连通性检查
	format, err := parseOutputFormat(extOutputFormat)
	if err != nil {
		return err
	}

	client := getAPIClient()
	if err := client.CheckSupdRunning(); err != nil {
		return err
	}

	name := args[0]
	var result map[string]any
	if err := client.GetJSON("/api/extensions/"+url.PathEscape(name)+extServiceQuery(), &result); err != nil {
		return fmt.Errorf("查看扩展 %s 失败: %w", name, err)
	}

	if format == OutputJSON {
		data, _ := json.MarshalIndent(result, "", "  ")
		fmt.Println(string(data))
		return nil
	}
	tw := tabwriter.NewWriter(outputWriter(cmd), 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "名称:\t%v\n", result["name"])
	if svc, _ := result["service"].(string); svc != "" {
		fmt.Fprintf(tw, "作用域:\tservice:%s\n", svc)
	} else {
		fmt.Fprintln(tw, "作用域:\tglobal")
	}
	fmt.Fprintf(tw, "版本:\t%v\n", result["version"])
	fmt.Fprintf(tw, "状态:\t%v\n", result["display_state"])
	fmt.Fprintf(tw, "触发:\t%v\n", result["trigger_type"])
	if desc, _ := result["description"].(string); desc != "" {
		fmt.Fprintf(tw, "描述:\t%s\n", desc)
	}
	_ = tw.Flush()
	return nil
}

// REQ-F-039: supd ext run <name> --action <id> [--env KEY=value]
func runExtRun(cmd *cobra.Command, args []string) error {
	// P-02-02：本地必填参数与 --env 格式校验前置于连通性检查
	if strings.TrimSpace(extAction) == "" {
		return fmt.Errorf("必须指定 --action 参数")
	}

	name := args[0]
	body := map[string]any{
		"action": extAction,
	}
	if len(extEnv) > 0 {
		envMap := make(map[string]string)
		for _, e := range extEnv {
			parts := splitEnvVar(e)
			if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" {
				return fmt.Errorf("无效的 --env 参数 %q：必须为 KEY=VALUE 格式", e)
			}
			envMap[parts[0]] = parts[1]
		}
		body["env"] = envMap
	}

	client := getAPIClient()
	if err := client.CheckSupdRunning(); err != nil {
		return err
	}

	var result map[string]any
	// A-05-1 修复：传递 CLI 触发来源与当前系统用户名，使扩展能准确获取 SUPD_TRIGGER_SOURCE=cli / SUPD_TRIGGER_USER
	client.SetHeader("X-Supd-Trigger-Source", "cli")
	if u := os.Getenv("USER"); u != "" {
		client.SetHeader("X-Supd-Trigger-User", u)
	}
	runURL := "/api/extensions/" + url.PathEscape(name) + "/run"
	if extService != "" {
		runURL = fmt.Sprintf("/api/services/%s/extensions/%s/run", url.PathEscape(extService), url.PathEscape(name))
	}
	if err := client.PostJSON(runURL, body, &result); err != nil {
		return fmt.Errorf("运行扩展 %s 失败: %w", name, err)
	}

	runID, _ := result["run_id"].(string)
	state, _ := result["state"].(string)
	if runID != "" {
		statusCmd := fmt.Sprintf("supd ext status %s", name)
		if extService != "" {
			statusCmd += fmt.Sprintf(" -s %s", extService)
		}
		if state == "" {
			state = "pending"
		}
		infof("扩展 %s 的 action %s 已触发（run_id=%s, 状态=%s）", name, extAction, runID, state)
		infof("查询状态: %s", statusCmd)
	} else {
		infof("扩展 %s 的 action %s 已触发", name, extAction)
	}
	return nil
}

// REQ-F-039: supd ext status <name>
func runExtStatus(cmd *cobra.Command, args []string) error {
	client := getAPIClient()
	if err := client.CheckSupdRunning(); err != nil {
		return err
	}

	name := args[0]
	var result map[string]any
	if err := client.GetJSON("/api/extensions/"+url.PathEscape(name)+"/status"+extServiceQuery(), &result); err != nil {
		return fmt.Errorf("查看扩展 %s 状态失败: %w", name, err)
	}

	data, _ := json.MarshalIndent(result, "", "  ")
	fmt.Println(string(data))
	return nil
}

// splitEnvVar 拆分 KEY=value 格式的环境变量
func splitEnvVar(s string) []string {
	for i := 0; i < len(s); i++ {
		if s[i] == '=' {
			return []string{s[:i], s[i+1:]}
		}
	}
	return []string{s}
}
