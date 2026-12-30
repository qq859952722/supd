package api

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/supdorg/supd/internal/config"
	supderrors "github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/watch"
)

// syncDir 打开目录并 fsync，确保 rename 元数据落盘（Linux 支持）。
// 失败仅返回错误，由调用方决定是否忽略。
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// --- RuntimeProvider 适配器 ---

type ConfigRuntimeProvider struct {
	mu      sync.RWMutex
	Config  *config.Config
	BaseDir string
}

// SetConfig 热重载后并发安全地更新 Config 引用。
func (p *ConfigRuntimeProvider) SetConfig(cfg *config.Config) {
	if cfg == nil {
		return
	}
	p.mu.Lock()
	p.Config = cfg
	p.mu.Unlock()
}

func (p *ConfigRuntimeProvider) ListRuntimes() []RuntimeInfo {
	var extensionDirs []string
	var configuredRuntimes map[string]string
	p.mu.RLock()
	cfg := p.Config
	if cfg != nil {
		extensionDirs = append([]string(nil), cfg.ExtensionDirs...)
		if cfg.Runtimes != nil {
			configuredRuntimes = make(map[string]string, len(cfg.Runtimes))
			for k, v := range cfg.Runtimes {
				configuredRuntimes[k] = v
			}
		}
	}
	p.mu.RUnlock()
	discovery := watch.NewDiscovery(p.BaseDir, "", extensionDirs...)
	discResult := discovery.Scan()

	registry := config.BuildRegistryAt(p.BaseDir, configuredRuntimes, discResult.Runtimes)
	entries := config.List(registry)

	result := make([]RuntimeInfo, 0, len(entries))
	for _, e := range entries {
		result = append(result, RuntimeInfo{
			Alias:     e.Alias,
			Path:      e.AbsPath,
			Source:    string(e.Source),
			Available: e.Available,
		})
	}
	return result
}

// UploadRuntime 原子上传运行时二进制。
//
// 运行时优化方案 §3.7：
//   - 校验 name 为简单文件名（拒绝路径穿越）；
//   - 严格格式分类（必须是 Linux ELF 可执行文件或合法 shebang，WASM/.so/文本拒绝）；
//   - 使用运行目录内 `.supd-tmp-*` 临时文件（0600，点前缀使并发发现不误注册），
//     写入 → 分类 → chmod 0755 → fsync → rename 原子替换 → 目录 fsync；
//   - 失败不破坏已存在的旧文件，并清理临时文件。
//
// 分类失败返回 INVALID_REQUEST（400）；服务端 I/O 错误返回 INTERNAL_ERROR。
func (p *ConfigRuntimeProvider) UploadRuntime(name string, data []byte) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return supderrors.NewServiceError(supderrors.ErrInvalidRequest,
			"invalid runtime name: must be a simple filename without path separators")
	}
	// A-12-02：Sink 终审防线——校验运行时别名格式（同步拦截 .hidden/-bad/空格/超64字符）
	if err := config.ValidateRuntimeAlias("name", name); err != nil {
		return supderrors.NewServiceError(supderrors.ErrInvalidRequest, err.Error())
	}

	// A-12-02：严格格式分类（ELF 分支同步拦截 *.so / *.so.*，shebang 放行；不要求执行位，后续统一 chmod 0755）
	if err := config.ClassifyRuntimeUpload(name, data); err != nil {
		return supderrors.NewServiceError(supderrors.ErrInvalidRequest,
			"uploaded content is not a startable runtime: "+err.Error())
	}

	// 全部校验通过后再创建 runtimes/ 目录，避免非法上传空建目录
	rtDir := filepath.Join(p.BaseDir, "runtimes")
	if err := os.MkdirAll(rtDir, 0755); err != nil {
		return fmt.Errorf("create runtimes dir: %w", err)
	}

	// 原子写：临时文件在运行目录内，避免写出 runtimes/ 且避免半成品被并发发现。
	tmp, err := os.CreateTemp(rtDir, ".supd-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp runtime file: %w", err)
	}
	tmpName := tmp.Name()
	// 失败清理临时文件
	commit := false
	defer func() {
		if !commit {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp runtime file: %w", err)
	}
	if err := tmp.Chmod(0755); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp runtime file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp runtime file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp runtime file: %w", err)
	}

	rtPath := filepath.Join(rtDir, name)
	if err := os.Rename(tmpName, rtPath); err != nil {
		return fmt.Errorf("rename runtime file: %w", err)
	}
	commit = true

	// 目录 fsync 确保 rename 元数据落盘（Linux 支持；失败仅记录）。
	_ = syncDir(rtDir)
	return nil
}

func (p *ConfigRuntimeProvider) DeleteRuntime(name string) error {
	rtPath := filepath.Join(p.BaseDir, "runtimes", name)
	return os.Remove(rtPath)
}
