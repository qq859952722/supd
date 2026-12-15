package cli

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// REQ-F-039: import 命令 — 导入服务/扩展
var (
	importYes bool
)

var importCmd = &cobra.Command{
	Use:   "import <path>",
	Short: "导入服务或扩展",
	Long:  "从 .tar.gz 归档文件导入服务或扩展的配置。通过 HTTP API 与运行中的 supd 通信。",
	Args:  exactArgs(1),
	RunE:  runImport,
}

func init() {
	importCmd.Flags().BoolVar(&importYes, "yes", false, "自动确认导入，不提示")
}

// runImport 执行 import 命令
// REQ-F-039: supd import <path> [--yes]
// R-04-1 / P-02-03 修复：使用 multipart/form-data 上传归档文件，按后端契约预览并携带 name 确认导入。
func runImport(cmd *cobra.Command, args []string) error {
	client := getAPIClient()
	if err := client.CheckSupdRunning(); err != nil {
		return err
	}

	path := args[0]
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return fmt.Errorf("文件 %s 不存在", path)
	}

	// 1. 上传 tar.gz 到 /api/services/import 预览
	var preview struct {
		ServiceName string `json:"service_name"`
		ExistsLocal bool   `json:"exists_local"`
		ServiceInfo *struct {
			Name       string `json:"name"`
			ArchiveVer string `json:"archive_version"`
			LocalVer   string `json:"local_version"`
		} `json:"service_info"`
	}
	if err := client.PostMultipartFile("/api/services/import", "file", path, nil, &preview); err != nil {
		return fmt.Errorf("导入预览失败: %w", err)
	}

	svcName := preview.ServiceName
	if svcName == "" && preview.ServiceInfo != nil {
		svcName = preview.ServiceInfo.Name
	}
	if svcName == "" {
		return fmt.Errorf("归档中未找到有效的服务名称")
	}

	if !importYes {
		infof("即将导入服务: %s", svcName)
		if preview.ExistsLocal && preview.ServiceInfo != nil {
			infof("注意: 本地已存在同名服务（本地版本: %s -> 归档版本: %s），确认后将备份并覆盖", preview.ServiceInfo.LocalVer, preview.ServiceInfo.ArchiveVer)
		}
		fmt.Print("确认导入？[y/N]: ")
		var in io.Reader = os.Stdin
		if cmd != nil {
			in = cmd.InOrStdin()
		}
		reader := bufio.NewReader(in)
		answer, _ := reader.ReadString('\n')
		answer = strings.ToLower(strings.TrimSpace(answer))
		if answer != "y" && answer != "yes" {
			infof("已取消导入")
			return nil
		}
	}

	// 2. 携带 file 与 name 调用 /api/services/import/confirm 确认导入
	var result map[string]any
	if err := client.PostMultipartFile("/api/services/import/confirm", "file", path, map[string]string{"name": svcName}, &result); err != nil {
		return fmt.Errorf("导入确认失败: %w", err)
	}

	infof("导入成功: %s (服务: %s)", path, svcName)
	return nil
}
