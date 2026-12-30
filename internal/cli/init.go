package cli

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
)

// REQ-F-039: init 命令 — 初始化目录结构
var (
	initForce  bool
	initDryRun bool
)

var initCmd = &cobra.Command{
	Use:   "init",
	Short: "初始化 supd 目录结构",
	Args:  maximumNArgs(0),
	Long: "初始化 supd 工作目录骨架（默认 /etc/supd），创建目录结构、默认 config.yaml（含随机生成的 auth_token）及 env/00-base.yaml；services/ 与 extensions/ 保持为空，教学示例见仓库 examples/。",
	Example: `  # 初始化默认工作目录（/etc/supd）
  supd init

  # 初始化指定工作目录
  supd --workdir /path/to/workdir init

  # 仅预览将要创建的内容，不实际创建
  supd init --dry-run

  # 强制覆盖已存在的配置文件
  supd init --force`,
	RunE: runInit,
}

func init() {
	initCmd.Flags().BoolVar(&initForce, "force", false, "强制覆盖已存在的文件")
	initCmd.Flags().BoolVar(&initDryRun, "dry-run", false, "仅打印将要创建的内容，不实际创建")
}

// runInit 执行 init 命令
// REQ-F-039: 创建完整目录结构 + 默认 config.yaml + 默认 env/00-base.yaml + 随机 auth_token
func runInit(cmd *cobra.Command, args []string) error {
	dir := getWorkDir()

	// 目录列表，按需求规格说明 1.6 节
	dirs := []string{
		filepath.Join(dir, "env"),
		filepath.Join(dir, "extensions"),
		filepath.Join(dir, "runtimes"),
		filepath.Join(dir, "systems"),
		filepath.Join(dir, "assets", "certs"),
		filepath.Join(dir, "assets", "templates"),
		filepath.Join(dir, "script_tmp"),
		filepath.Join(dir, "services"),
	}

	// 创建目录
	for _, d := range dirs {
		if initDryRun {
			infof("  会创建目录: %s", d)
			continue
		}
		if err := os.MkdirAll(d, 0755); err != nil {
			return fmt.Errorf("创建目录 %s 失败: %w", d, err)
		}
		verbosef("已创建目录: %s", d)
	}

	// 创建默认 config.yaml
	configPath := filepath.Join(dir, "config.yaml")
	if err := createDefaultConfig(configPath); err != nil {
		return err
	}

	// 创建默认 env/00-base.yaml
	envPath := filepath.Join(dir, "env", "00-base.yaml")
	if err := createDefaultEnv(envPath); err != nil {
		return err
	}

	// 默认初始化仅创建配置骨架；教学示例由用户从 examples/ 显式复制。
	if !initDryRun {
		infof("supd 工作目录已初始化: %s", dir)
		infof("  services/ 与 extensions/ 保持为空；教学示例见仓库 examples/")
	} else {
		infof("(dry-run) supd 工作目录将初始化于: %s", dir)
	}

	return nil
}

// createDefaultConfig 创建默认 config.yaml，含随机生成的 auth_token
// REQ-F-039: 随机生成 auth_token 并打印
func createDefaultConfig(path string) error {
	// 检查文件是否已存在
	if _, err := os.Stat(path); err == nil {
		if !initForce {
			infof("  跳过已存在的文件: %s (使用 --force 覆盖)", path)
			return nil
		}
	}

	// 生成随机 auth_token: 32 字节 hex
	// REQ-F-039: auth_token 使用 crypto/rand 生成
	token, err := generateAuthToken()
	if err != nil {
		return fmt.Errorf("生成 auth_token 失败: %w", err)
	}

	content := fmt.Sprintf(`# =============================================================================
# supd 全局主配置
# =============================================================================
# 本文件是 supd 进程监督器的全局配置，定义 HTTP API、认证、日志、扩展、
# 文件历史等行为。所有字段均由 `+"`supd init`"+` 生成默认值，可按需修改。
#
# 热重载（无需重启 supd）：
#   - 大部分字段支持 SIGHUP 信号或文件 watcher 自动热重载
#   - 标注【需重启】的字段必须重启 supd 才能生效
#   - 服务级配置（services/*/service.yaml）单独热重载
#
# 规格参考：docs/需求规格说明_v1.7.md §1.4（REQ-D-006）
# =============================================================================

# settings — supd 自身运行参数
settings:
  # HTTP API 监听地址
  # 格式：":<port>" 监听所有网卡；"127.0.0.1:<port>" 仅监听本地
  # 默认：":7979"
  # 【需重启】
  http_listen: ":7979"

  # API 认证模式
  # 可选值：
  #   none         不启用认证（仅内网完全可信场景）
  #   local_skip   本地/局域网免认证，外部需 token（推荐家庭 NAS）
  #   always_token 所有请求必须携带 token
  # 默认："local_skip"
  auth_mode: "local_skip"

  # API 认证 token（由 `+"`supd init`"+` 使用 crypto/rand 生成 32 字节 hex）
  # 在 always_token 模式下必填；local_skip 模式下仅外部请求校验
  # 命令：`+"`supd token verify <token>`"+` 验证，`+"`supd token generate`"+` 重新生成
  auth_token: "%s"

  # local_skip 模式下免认证的 CIDR 网段列表
  # 默认包含常见内网网段；可添加 IPv6（如 fc00::/7）
  local_networks:
    - "192.168.0.0/16"
    - "10.0.0.0/8"
    - "127.0.0.0/8"
    - "::1/128"
    - "172.16.0.0/12"

  # 日志级别：debug / info / warn / error
  # 默认："info"
  log_level: "info"

  # 单个日志文件最大体积（MB），超过后轮转
  # 默认：10
  log_max_size_mb: 10

  # 日志文件保留数量（轮转后旧文件数）
  # 默认：5
  log_max_files: 5

  # 优雅退出总预算（秒）
  # 包含：服务停止 + 扩展任务等待（最多 30s）+ HTTP 关闭
  # 超时后强制终止剩余进程
  # 默认：30
  shutdown_grace_seconds: 30

  # 扩展执行默认超时（秒）
  # meta.yaml 未指定 timeout_seconds 时使用此值
  # 默认：600（10 分钟）
  extension_default_timeout_seconds: 600

  # 扩展执行硬上限（秒）
  # 超过此值校验报错（配置非法）；仅单次运行覆盖值会被钳制
  # 规格 §2.2.8 数值锁定：1800
  extension_hard_limit_seconds: 1800

  # 扩展运行历史保留时长（秒），超过后自动清理（仅内存，重启清空）
  # 默认：604800（7 天）
  run_history_retention_seconds: 604800

  # 文件编辑历史保留版本数（PUT /api/files 修改时自动保留）
  # 规格 §2.3.1 数值锁定：50
  file_history_versions: 50

  # 文件上传大小上限（MB），适用于 /api/files/upload 和 /api/runtimes/upload
  # 规格 §2.12.6 数值锁定：100
  max_upload_size_mb: 100

# env_files — 全局环境变量文件列表
# 按文件名字母序加载，后加载的覆盖先加载的同名变量
# 路径相对于工作目录
env_files:
  - env/00-base.yaml

# extension_dirs — 全局扩展目录列表
# 每个子目录视为一个扩展（需含 meta.yaml + 入口脚本）
# 路径相对于工作目录
extension_dirs:
  - extensions/

# runtimes — 运行时映射
# key:   runtime 名称（meta.yaml 中 runtime 字段引用）
# value: 可执行文件绝对路径
# 内置：bash（默认）/ sh；其余别名（如 python3、node）需在此声明或放入 runtimes/ 由扫描发现
# 也可通过 `+"`supd runtimes install`"+` 安装自定义 runtime
#
# tjs（txiki.js）：官方 Docker 镜像内置的轻量 JavaScript 运行时（~3MB 静态二进制）
# 容器内路径 /usr/local/bin/tjs 为包装脚本，支持 `+"`tjs script.js`"+` 与 `+"`tjs run script.js`"+` 两种调用
# 本地非 Docker 环境若未安装 tjs，可删除此项或通过 `+"`supd runtimes install tjs`"+` 安装
runtimes:
  tjs: /usr/local/bin/tjs

# defaults — 全局默认值（服务可在 service.yaml 中覆盖）
defaults:
  # restart — 服务默认重启策略
  # policy 可选值：
  #   always      总是重启（无论退出码）
  #   on-failure  仅退出码非 0 时重启
  #   never       从不重启
  restart:
    policy: "always"            # 重启策略
    backoff_ms: 1000            # 初始退避时长（毫秒）
    max_backoff_ms: 30000       # 最大退避时长（毫秒）
    multiplier: 2               # 退避乘数（每次失败 backoff *= multiplier）
    max_retries: 0              # 最大重试次数（0 = 不限制）
    reset_after_seconds: 300    # 成功运行此时长后重置退避
`, token)

	if initDryRun {
		infof("  会创建文件: %s", path)
		infof("  auth_token: %s", token)
		return nil
	}

	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		return fmt.Errorf("写入 %s 失败: %w", path, err)
	}

	verbosef("已创建: %s", path)
	infof("  生成的 auth_token: %s", token)
	infof("  请妥善保存此 token，后续可通过 supd token show --reveal 查看")
	return nil
}

// createDefaultEnv 创建默认 env/00-base.yaml
func createDefaultEnv(path string) error {
	if _, err := os.Stat(path); err == nil {
		if !initForce {
			infof("  跳过已存在的文件: %s (使用 --force 覆盖)", path)
			return nil
		}
	}

	content := `# supd 默认环境变量
# 全局环境变量文件，按文件名字母序加载；config.yaml 的 env_files 需引用本文件
# 格式必须包含 env: 包装层，每个变量必须使用 value/enabled/hint 结构。
# 示例（取消注释后生效）：
# env:
#   ALLID:
#     value: "abd:1000:1000,claw:1001"
#     enabled: true
#     hint: "启动前创建或修正用户"
`

	if initDryRun {
		infof("  会创建文件: %s", path)
		return nil
	}

	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		return fmt.Errorf("写入 %s 失败: %w", path, err)
	}
	verbosef("已创建: %s", path)
	return nil
}

// generateAuthToken 使用 crypto/rand 生成 32 字节 hex 字符串
func generateAuthToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
