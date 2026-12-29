package cli

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"github.com/supdorg/supd/internal/archive"
	"github.com/supdorg/supd/internal/config"
)

// REQ-F-039: import 命令 — 导入服务/扩展
var (
	importYes       bool
	importExtension bool
	importService   string
)

var importCmd = &cobra.Command{
	Use:   "import <path>",
	Short: "导入服务或扩展",
	Long:    "从 .tar.gz 归档文件导入服务或扩展的配置（通过 HTTP API 与运行中的 supd 通信）。支持自动识别归档类型或通过 --extension 显式指定。\n副作用：目标同名存在时会覆盖本地配置文件（服务导入会保留 data/ 目录）；--yes 将跳过交互确认直接执行覆盖。",
	Example: "  supd import nginx.tar.gz\n  supd import backup.tar.gz --extension --yes\n  supd import hook.tar.gz --extension --service nginx",
	Args:  exactArgs(1),
	RunE:  runImport,
}

func init() {
	importCmd.Flags().BoolVar(&importYes, "yes", false, "自动确认导入，不提示")
	importCmd.Flags().BoolVar(&importExtension, "extension", false, "作为扩展归档导入（未指定时自动嗅探 meta.yaml/service.yaml）")
	importCmd.Flags().StringVar(&importService, "service", "", "导入服务级扩展时的目标服务名（仅扩展导入有效）")
}

// detectArchiveIsExtension 嗅探 .tar.gz 归档是扩展包（含 meta.yaml 且无 service.yaml）还是服务包。
func detectArchiveIsExtension(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	targets := append([]string{"service.yaml"}, config.ExtensionMetaFileNames...)
	files, err := archive.FileContentFromArchive(f, targets)
	if err != nil {
		return false
	}
	hasService := false
	hasMeta := false
	for p := range files {
		base := filepath.Base(p)
		if base == "service.yaml" {
			hasService = true
		} else if config.IsExtensionMetaFileName(base) {
			hasMeta = true
		}
	}
	return hasMeta && !hasService
}

// runImport 执行 import 命令
// REQ-F-039: supd import <path> [--yes] [--extension] [--service <svc>]
func runImport(cmd *cobra.Command, args []string) error {
	client := getAPIClient()
	if err := client.CheckSupdRunning(); err != nil {
		return err
	}

	path := args[0]
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return fmt.Errorf("文件 %s 不存在", path)
	}

	isExt := importExtension || importService != "" || detectArchiveIsExtension(path)
	if isExt {
		return runImportExtension(cmd, client, path)
	}
	return runImportService(cmd, client, path)
}

func runImportExtension(cmd *cobra.Command, client *APIClient, path string) error {
	var preview struct {
		Name        string `json:"name"`
		ExistsLocal bool   `json:"exists_local"`
		ArchiveVer  string `json:"archive_version"`
		LocalVer    string `json:"local_version"`
	}
	if err := client.PostMultipartFile("/api/extensions/import", "file", path, nil, &preview); err != nil {
		return fmt.Errorf("扩展导入预览失败: %w", err)
	}
	if preview.Name == "" {
		return fmt.Errorf("归档中未找到有效的扩展名称")
	}
	// F-07-03 修复：无论是否指定 --yes 均输出版本对比信息，--yes 仅跳过交互确认
	if importService != "" {
		infof("即将导入服务级扩展: %s (目标服务: %s)", preview.Name, importService)
	} else {
		infof("即将导入扩展: %s", preview.Name)
	}
	if preview.ExistsLocal {
		infof("注意: 本地已存在同名扩展（本地版本: %s -> 归档版本: %s），确认后将备份并覆盖", preview.LocalVer, preview.ArchiveVer)
	}
	if !importYes {
		if !confirmImportPrompt(cmd) {
			infof("已取消导入")
			return nil
		}
	}
	fields := map[string]string{"name": preview.Name}
	if importService != "" {
		fields["service"] = importService
	}
	var result map[string]any
	if err := client.PostMultipartFile("/api/extensions/import/confirm", "file", path, fields, &result); err != nil {
		return fmt.Errorf("扩展导入确认失败: %w", err)
	}
	infof("导入成功: %s (扩展: %s)", path, preview.Name)
	return nil
}

func runImportService(cmd *cobra.Command, client *APIClient, path string) error {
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

	// F-07-03 修复：无论是否指定 --yes 均输出版本对比信息，--yes 仅跳过交互确认
	infof("即将导入服务: %s", svcName)
	if preview.ExistsLocal && preview.ServiceInfo != nil {
		infof("注意: 本地已存在同名服务（本地版本: %s -> 归档版本: %s），确认后将备份并覆盖", preview.ServiceInfo.LocalVer, preview.ServiceInfo.ArchiveVer)
	}
	if !importYes {
		if !confirmImportPrompt(cmd) {
			infof("已取消导入")
			return nil
		}
	}

	var result map[string]any
	if err := client.PostMultipartFile("/api/services/import/confirm", "file", path, map[string]string{"name": svcName}, &result); err != nil {
		return fmt.Errorf("导入确认失败: %w", err)
	}

	infof("导入成功: %s (服务: %s)", path, svcName)
	return nil
}

func confirmImportPrompt(cmd *cobra.Command) bool {
	fmt.Print("确认导入？[y/N]: ")
	var in io.Reader = os.Stdin
	if cmd != nil {
		in = cmd.InOrStdin()
	}
	reader := bufio.NewReader(in)
	answer, _ := reader.ReadString('\n')
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes"
}
