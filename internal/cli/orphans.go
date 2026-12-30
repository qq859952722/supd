package cli

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"github.com/supdorg/supd/internal/guard"
)

var (
	orphansRefresh bool
	orphansForce   bool
	orphansAll     bool
	orphansYes     bool
)

var orphansCmd = &cobra.Command{
	Use:   "orphans",
	Short: "管理容器孤儿进程（list / kill / clean）",
	Long:    "查看、溯源并清理 Docker 容器内脱离受管进程组的孤儿进程树。通过 HTTP API 与运行中的 supd 通信。",
	Example: "  supd orphans list\n  supd orphans kill 12345\n  supd orphans clean --all --yes",
	RunE:  runOrphansList,
}

var orphansListCmd = &cobra.Command{
	Use:   "list",
	Short: "列出当前检测到的孤儿进程树",
	Args:  exactArgs(0),
	RunE:  runOrphansList,
}

var orphansKillCmd = &cobra.Command{
	Use:   "kill <pid>",
	Short: "终止指定 PID 对应的孤儿进程树",
	Long:  "终止指定 PID 及其整棵孤儿进程树。\n副作用：默认发送 SIGTERM，加 --force/-f 直接发送 SIGKILL 且不可恢复。",
	Args:  exactArgs(1),
	RunE:  runOrphansKill,
}

var orphansCleanCmd = &cobra.Command{
	Use:   "clean",
	Short: "批量清理孤儿进程（默认 scope=residual 仅清理已停服务残留，加 --all 即 scope=all 清理全部未豁免孤儿）",
	Long:  "批量终止容器内未豁免的孤儿进程树（对应 API POST /api/system/orphans/kill）。\n副作用：默认 scope=residual 仅清理已停服务残留；加 --all（scope=all）会清理所有关联运行中服务的脱管进程树，--force/-f 直接发送 SIGKILL。",
	Args:  exactArgs(0),
	RunE:  runOrphansClean,
}

func init() {
	orphansCmd.Flags().BoolVar(&orphansRefresh, "refresh", true, "强制触发一次即时扫描")
	orphansListCmd.Flags().BoolVar(&orphansRefresh, "refresh", true, "强制触发一次即时扫描")
	orphansKillCmd.Flags().BoolVarP(&orphansForce, "force", "f", false, "直接发送 SIGKILL 强制杀死")
	orphansCleanCmd.Flags().BoolVar(&orphansAll, "all", false, "清理全部未豁免孤儿（含关联运行中服务的脱管进程）")
	orphansCleanCmd.Flags().BoolVarP(&orphansForce, "force", "f", false, "直接发送 SIGKILL 强制杀死")
	orphansCleanCmd.Flags().BoolVarP(&orphansYes, "yes", "y", false, "配合 --all 使用时跳过二次确认")

	orphansCmd.AddCommand(orphansListCmd)
	orphansCmd.AddCommand(orphansKillCmd)
	orphansCmd.AddCommand(orphansCleanCmd)
}

func runOrphansList(cmd *cobra.Command, args []string) error {
	client := getAPIClient()
	if err := client.CheckSupdRunning(); err != nil {
		return err
	}
	path := "/api/system/orphans"
	if orphansRefresh {
		path += "?refresh=true"
	}
	var resp guard.OrphanOverviewResponse
	if err := client.GetJSON(path, &resp); err != nil {
		return fmt.Errorf("获取孤儿进程状态失败: %w", err)
	}

	status := "休眠"
	if resp.Active {
		status = fmt.Sprintf("运行中 (%s, %ds)", resp.AdaptiveStage, resp.CurrentIntervalSec)
	}
	fmt.Printf("环境: %s (PID=%d, PID1=%v) | 守护状态: %s | 策略: %s\n",
		resp.Env.Runtime, resp.Env.PID, resp.Env.IsPID1, status, resp.Config.AutoAction)
	if !resp.Active && resp.InactiveReason != "" {
		fmt.Printf("说明: %s\n", resp.InactiveReason)
	}
	if len(resp.Orphans) == 0 {
		fmt.Println("当前未检测到孤儿进程。")
		return nil
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "PID\t子进程\t风险分类\t来源服务\t虚拟系统\t内存(MB)\t存活(s)\t命令")
	for _, o := range resp.Orphans {
		svc := o.OriginService
		if svc == "" {
			svc = "-"
		}
		sys := o.VirtualSystem
		if sys == "" {
			sys = "-"
		}
		risk := o.RiskCategory
		if o.Ignored {
			risk = "ignored(" + o.IgnoreReason + ")"
		}
		cmdStr := o.Command
		if len(cmdStr) > 60 {
			cmdStr = cmdStr[:57] + "..."
		}
		fmt.Fprintf(w, "%d\t+%d\t%s\t%s\t%s\t%.1f\t%d\t%s\n",
			o.PID, o.ChildCount, risk, svc, sys, o.MemoryMB, o.AgeSeconds, cmdStr)
	}
	_ = w.Flush()
	return nil
}

func runOrphansKill(cmd *cobra.Command, args []string) error {
	pid, err := strconv.Atoi(args[0])
	if err != nil || pid <= 1 {
		return fmt.Errorf("无效 PID: %s", args[0])
	}
	client := getAPIClient()
	if err := client.CheckSupdRunning(); err != nil {
		return err
	}
	body := map[string]any{
		"targets": []map[string]any{{"pid": pid}},
		"force":   orphansForce,
	}
	var res guard.KillResult
	if err := client.PostJSON("/api/system/orphans/kill", body, &res); err != nil {
		return fmt.Errorf("终止孤儿进程失败: %w", err)
	}
	// P-02-03：单 PID 明确指定场景下，未命中当前孤儿列表应明确提示并返回非 0 退出码，便于脚本判断
	if res.Requested == 0 && len(res.Errors) == 0 {
		return fmt.Errorf("PID %d 不在当前孤儿进程列表中", pid)
	}
	fmt.Printf("已清理 %d/%d 个孤儿进程树（释放内存 %.1f MB）\n", res.Killed, res.Requested, res.ReleasedMemMB)
	for _, e := range res.Errors {
		fmt.Printf("  警告: %s\n", e)
	}
	if res.Killed == 0 && len(res.Errors) > 0 {
		return fmt.Errorf("终止孤儿进程 PID %d 失败: %s", pid, strings.Join(res.Errors, "; "))
	}
	return nil
}

func runOrphansClean(cmd *cobra.Command, args []string) error {
	scope := "residual"
	if orphansAll {
		scope = "all"
		// H-07-1：--all 会清理关联运行中服务的脱管孤儿，未传 --yes 时进行二次确认（不强制绑定 --force，保留优雅 SIGTERM）
		if !orphansYes {
			if _, ttyErr := unix.IoctlGetTermios(int(os.Stdin.Fd()), unix.TCGETS); ttyErr == nil {
				fmt.Fprint(os.Stderr, "警告：--all 将清理全部未豁免孤儿（含运行中服务的脱管进程）。确认继续？[y/N]: ")
				line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
				ans := strings.ToLower(strings.TrimSpace(line))
				if ans != "y" && ans != "yes" {
					return fmt.Errorf("已取消操作")
				}
			} else {
				return fmt.Errorf("--all 涉及运行中服务的脱管进程，非交互环境下请显式添加 --yes 确认")
			}
		}
	}
	client := getAPIClient()
	if err := client.CheckSupdRunning(); err != nil {
		return err
	}
	body := map[string]any{
		"scope": scope,
		"force": orphansForce,
	}
	var res guard.KillResult
	if err := client.PostJSON("/api/system/orphans/kill", body, &res); err != nil {
		return fmt.Errorf("批量清理孤儿进程失败: %w", err)
	}
	fmt.Printf("批量清理完成（范围: %s）：已清理 %d/%d 个孤儿进程树，释放内存 %.1f MB\n",
		scope, res.Killed, res.Requested, res.ReleasedMemMB)
	for _, e := range res.Errors {
		fmt.Printf("  警告: %s\n", e)
	}
	return nil
}
