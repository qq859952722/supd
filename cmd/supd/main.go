package main

// REQ-C-015: 版本注入通过 ldflags
// Build with: go build -ldflags "-X main.version=v1.0.0 -X main.buildTime=$(date -u +%Y%m%d)"

import (
	"fmt"
	"os"

	"github.com/supdorg/supd/internal/cli"
	"github.com/supdorg/supd/internal/nsenter"
)

var (
	version   = "dev"
	buildTime = "unknown"
)

func main() {
	// __enter-ns 自举入口：完全跳过 Cobra 与日志初始化，直接进入 Mount Namespace 组装并 Exec
	if len(os.Args) > 1 && os.Args[1] == nsenter.ReexecArg {
		nsenter.Main()
		return
	}

	// REQ-F-039: CLI 入口
	// 将版本信息注入 CLI 包
	cli.SetVersionInfo(version, buildTime)

	if err := cli.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "错误: %v\n", err)
		os.Exit(1)
	}
}
