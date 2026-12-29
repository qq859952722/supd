package api

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/errors"
)

// --- FileProvider 适配器 ---

type OsFileProvider struct {
	mu            sync.RWMutex
	histMu        sync.Mutex // R-01-001 修复：串行化文件历史快照编号与淘汰
	BaseDir       string
	PathValidator *PathValidator
	HistoryDir    string // /var/lib/supd/history
	// MaxVersions 文件历史版本上限
	// O-05-002 修复：从 config.Settings.FileHistoryVersions 读取，替代硬编码 50
	MaxVersions int
	// EnvFilesGetter 动态返回全局 env_files 列表（覆盖默认 env/00-base.yaml 等非 env.yaml 命名文件，M4+）
	EnvFilesGetter func() []string
}

// SetConfig 实现 configUpdater 接口，热重载时同步更新 FileHistoryVersions（K-04-1 修复）。
func (p *OsFileProvider) SetConfig(cfg *config.Config) {
	if p == nil || cfg == nil {
		return
	}
	if cfg.Settings.FileHistoryVersions > 0 {
		p.mu.Lock()
		p.MaxVersions = cfg.Settings.FileHistoryVersions
		p.mu.Unlock()
	}
}

func (p *OsFileProvider) FileTree(basePath string) ([]FileTreeNode, error) {
	var rootPath string
	if basePath == "" {
		rootPath = p.BaseDir
	} else {
		validated, err := p.PathValidator.Validate(basePath)
		if err != nil {
			return nil, err
		}
		rootPath = validated
	}

	nodes, err := p.buildTree(rootPath)
	if err != nil {
		return nil, err
	}

	return nodes, nil
}

func (p *OsFileProvider) buildTree(dir string) ([]FileTreeNode, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	nodes := make([]FileTreeNode, 0, len(entries))
	for _, entry := range entries {
		entryPath := filepath.Join(dir, entry.Name())
		if p.PathValidator != nil {
			if p.PathValidator.tierOf(entryPath) == tierForbidden {
				continue
			}
			// D-07-01: 对 symlink 条目校验解析后的目标路径，落在禁止区的条目不展示
			if entry.Type()&os.ModeSymlink != 0 {
				if resolved, err := filepath.EvalSymlinks(entryPath); err == nil && p.PathValidator.tierOf(resolved) == tierForbidden {
					continue
				}
			}
		}
		node := FileTreeNode{
			Name:  entry.Name(),
			Path:  entryPath,
			IsDir: entry.IsDir(),
		}
		if entry.IsDir() {
			children, err := p.buildTree(filepath.Join(dir, entry.Name()))
			if err != nil {
				children = nil
			}
			node.Children = children
		} else {
			// 获取文件大小
			if info, err := entry.Info(); err == nil {
				node.Size = info.Size()
			}
		}
		nodes = append(nodes, node)
	}
	return nodes, nil
}

func (p *OsFileProvider) ReadFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func (p *OsFileProvider) WriteFile(path string, content []byte) error {
	return p.atomicWrite(path, content)
}

func (p *OsFileProvider) CreateFile(path string, content []byte) error {
	return p.atomicWrite(path, content)
}

// atomicWrite 原子写文件：先写临时文件再 rename 替换目标。
// 避免写盘中途崩溃导致配置文件（service.yaml/meta.yaml/env.yaml）半截损坏，
// 保证 fsnotify 观察到的是完整 rename 事件而非多次 write 抖动。
// 步骤：保留原权限 → 临时文件写入+fsync → rename → 目录 fsync。
func (p *OsFileProvider) atomicWrite(path string, content []byte) error {
	// 保留目标文件原有权限（新建文件默认 0644）；config.yaml 含明文 auth_token 强制收紧为 0600
	perm := os.FileMode(0644)
	if info, err := os.Stat(path); err == nil {
		perm = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat target file: %w", err)
	}
	if p.BaseDir != "" && filepath.Clean(path) == filepath.Clean(filepath.Join(p.BaseDir, "config.yaml")) {
		perm = 0600
	}
	return atomicWriteFile(path, content, perm)
}

func (p *OsFileProvider) CreateDir(path string) error {
	return os.MkdirAll(path, 0755)
}

func (p *OsFileProvider) DeleteFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return os.RemoveAll(path)
	}
	return os.Remove(path)
}

func (p *OsFileProvider) MoveFile(oldPath, newPath string) error {
	if err := os.Rename(oldPath, newPath); err != nil {
		return err
	}
	// BUG-02 修复：同步移动 history 目录，使 move 后新文件仍能 rollback。
	// history 目录路径为 <HistoryDir>/<relPath>，move 后 relPath 改变，需要同步重命名。
	// 如果旧 history 目录不存在（文件从未 snapshot），静默跳过。
	if p.HistoryDir == "" || p.BaseDir == "" {
		return nil
	}
	oldRel, err := filepath.Rel(p.BaseDir, oldPath)
	if err != nil {
		return nil // 不影响主操作
	}
	newRel, err := filepath.Rel(p.BaseDir, newPath)
	if err != nil {
		return nil
	}
	oldHistDir := filepath.Join(p.HistoryDir, oldRel)
	newHistDir := filepath.Join(p.HistoryDir, newRel)
	// 仅在旧 history 存在且新 history 不存在时移动（避免覆盖）
	if _, statErr := os.Stat(oldHistDir); statErr == nil {
		// 确保新父目录存在
		if mkErr := os.MkdirAll(filepath.Dir(newHistDir), 0755); mkErr != nil {
			slog.Warn("create new history parent dir failed", "dir", filepath.Dir(newHistDir), "error", mkErr)
			return nil
		}
		// 如果新 history 已存在（罕见：覆盖现有文件），先删除旧的
		// C-01-002 修复：RemoveAll 错误记录日志，便于诊断文件历史迁移失败
		if _, statErr := os.Stat(newHistDir); statErr == nil {
			if rmErr := os.RemoveAll(newHistDir); rmErr != nil {
				slog.Warn("remove existing history dir failed", "dir", newHistDir, "error", rmErr)
			}
		}
		if renameErr := os.Rename(oldHistDir, newHistDir); renameErr != nil {
			slog.Warn("move history dir failed", "from", oldHistDir, "to", newHistDir, "error", renameErr)
		}
	}
	return nil
}

func (p *OsFileProvider) FileHistory(path string) ([]FileVersion, error) {
	if p.HistoryDir == "" {
		return []FileVersion{}, nil
	}

	relPath, err := filepath.Rel(p.BaseDir, path)
	if err != nil {
		return nil, err
	}
	histDir := filepath.Join(p.HistoryDir, relPath)

	entries, err := os.ReadDir(histDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []FileVersion{}, nil
		}
		return nil, err
	}

	versions := make([]FileVersion, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			continue
		}
		// 文件名格式: v001
		name := entry.Name()
		var ver int
		if n, err := fmt.Sscanf(name, "v%d", &ver); err != nil || n != 1 {
			slog.Warn("parse file version failed, skipping", "name", name, "err", err)
			continue
		}
		versions = append(versions, FileVersion{
			Version:   ver,
			Timestamp: info.ModTime(),
			Size:      info.Size(),
		})
	}

	sort.Slice(versions, func(i, j int) bool {
		return versions[i].Version < versions[j].Version
	})

	return versions, nil
}

// ReadHistoryVersion 读取指定历史版本原始字节（供 handleRollbackFile 经实体门禁校验，D-04-01）。
func (p *OsFileProvider) ReadHistoryVersion(path string, version int) ([]byte, error) {
	if p.HistoryDir == "" {
		return nil, fmt.Errorf("history not configured")
	}
	relPath, err := filepath.Rel(p.BaseDir, path)
	if err != nil {
		return nil, err
	}
	histFile := filepath.Join(p.HistoryDir, relPath, fmt.Sprintf("v%03d", version))
	data, err := os.ReadFile(histFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, errors.NewServiceError(errors.ErrFileNotFound, fmt.Sprintf("history version %d not found", version))
		}
		return nil, fmt.Errorf("history version %d read failed: %w", version, err)
	}
	return data, nil
}

func (p *OsFileProvider) RollbackFile(path string, version int) error {
	if p.HistoryDir == "" {
		return fmt.Errorf("history not configured")
	}

	relPath, err := filepath.Rel(p.BaseDir, path)
	if err != nil {
		return err
	}
	histDir := filepath.Join(p.HistoryDir, relPath)
	histFile := filepath.Join(histDir, fmt.Sprintf("v%03d", version))

	data, err := os.ReadFile(histFile)
	if err != nil {
		if os.IsNotExist(err) {
			return errors.NewServiceError(errors.ErrFileNotFound, fmt.Sprintf("history version %d not found", version))
		}
		return fmt.Errorf("history version %d read failed: %w", version, err)
	}

	// D-04-2 修复：回滚前校验历史内容合法性，防止把损坏的 YAML 写回线上配置（不再吞掉 vErr）
	validationErrors, vErr := p.ValidateFile(path, data)
	if vErr != nil {
		return fmt.Errorf("history version %d validation error: %w", version, vErr)
	}
	if len(validationErrors) > 0 {
		return errors.NewServiceError(errors.ErrInvalidRequest,
			fmt.Sprintf("history version %d failed validation: %s", version, validationErrors[0].Message))
	}

	return p.atomicWrite(path, data)
}

// extractYAMLErrorPos 从 yaml 错误信息中提取行号与列号（兼容 "yaml: line 5: ..." 与 go-yaml v4 "at L5.C4"）。
func extractYAMLErrorPos(msg string) (line, col int) {
	if idx := strings.Index(msg, "at L"); idx >= 0 {
		rest := msg[idx+4:]
		if _, err := fmt.Sscanf(rest, "%d.C%d", &line, &col); err == nil && line > 0 {
			if col < 0 {
				col = 0
			}
			return line, col
		}
	}
	for _, prefix := range []string{"line ", "at L"} {
		idx := strings.Index(msg, prefix)
		if idx < 0 {
			continue
		}
		rest := msg[idx+len(prefix):]
		end := 0
		for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
			end++
		}
		if end == 0 {
			continue
		}
		if _, err := fmt.Sscanf(rest[:end], "%d", &line); err == nil && line > 0 {
			return line, 0
		}
	}
	return 0, 0
}

func extractValidationField(msg string) string {
	idx := strings.Index(msg, ":")
	if idx <= 0 || idx > 64 {
		return ""
	}
	candidate := strings.TrimSpace(msg[:idx])
	if candidate == "" || strings.ContainsAny(candidate, " \t\n") || candidate == "yaml" {
		return ""
	}
	return candidate
}

func (p *OsFileProvider) ValidateFile(path string, content []byte) ([]ValidationError, error) {
	var errs []ValidationError

	// 根据文件扩展名选择校验方式
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".yaml", ".yml":
		// Safe parse check
		var raw any
		if err := config.SafeUnmarshal(content, &raw, config.DefaultSafeYAMLOptions); err != nil {
			line, col := extractYAMLErrorPos(err.Error())
			errs = append(errs, ValidationError{Line: line, Column: col, Message: err.Error()})
		}
		if len(errs) == 0 {
			var envFiles []string
			if p.EnvFilesGetter != nil {
				envFiles = p.EnvFilesGetter()
			}
			if strictErr := strictValidateByFileNameWithEnvFiles(p.BaseDir, path, content, envFiles); strictErr != nil {
				line, col := extractYAMLErrorPos(strictErr.Error())
				errs = append(errs, ValidationError{
					Line:    line,
					Column:  col,
					Field:   extractValidationField(strictErr.Error()),
					Message: strictErr.Error(),
				})
			}
		}
	default:
		// 非 YAML 文件不做校验
	}

	return errs, nil
}

// isServiceLevelExtensionPath 判断 meta.yaml 是否位于 services/<svc>/extensions/<ext>/ 层级下（K-02-1）。
func isServiceLevelExtensionPath(path string) bool {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(path)), "/")
	for i := 0; i+3 < len(parts); i++ {
		if parts[i] == "services" && parts[i+2] == "extensions" {
			return true
		}
	}
	return false
}

// strictValidateByFileName 根据文件 basename 推断配置类型，对已知配置文件用对应
// struct 严格校验未知字段。未知类型（非 service.yaml/meta.yaml/env.yaml/config.yaml）
// 只做语法校验，不做字段校验。
func strictValidateByFileName(path string, content []byte) error {
	return strictValidateByFileNameWithBase("", path, content)
}

func isGlobalEnvFile(baseDir, targetPath string, envFiles []string) bool {
	if len(envFiles) == 0 || baseDir == "" {
		return false
	}
	norm := func(p string) string {
		if !filepath.IsAbs(p) {
			p = filepath.Join(baseDir, p)
		}
		p = filepath.Clean(p)
		if realP, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Clean(realP)
		}
		return p
	}
	targetNorm := norm(targetPath)
	for _, ef := range envFiles {
		if ef != "" && norm(ef) == targetNorm {
			return true
		}
	}
	return false
}

func strictValidateByFileNameWithBase(baseDir, path string, content []byte) error {
	return strictValidateByFileNameWithEnvFiles(baseDir, path, content, nil)
}

func strictValidateByFileNameWithEnvFiles(baseDir, path string, content []byte, envFiles []string) error {
	base := strings.ToLower(filepath.Base(path))
	if base != "env.yaml" && isGlobalEnvFile(baseDir, path, envFiles) {
		var ef config.EnvFile
		if err := config.StrictUnmarshal(content, &ef, config.DefaultSafeYAMLOptions); err != nil {
			return err
		}
		return config.ValidateEnv(&ef)
	}
	switch {
	case base == "service.yaml":
		var sc config.ServiceConfig
		if err := config.StrictUnmarshal(content, &sc, config.DefaultSafeYAMLOptions); err != nil {
			return err
		}
		expectedName := filepath.Base(filepath.Dir(path))
		if expectedName != "." && expectedName != string(filepath.Separator) && expectedName != "services" {
			return config.ValidateServiceInDir(&sc, expectedName)
		}
		return config.ValidateService(&sc)
	case config.IsExtensionMetaFileName(base):
		var em config.ExtensionMeta
		if err := config.StrictUnmarshal(content, &em, config.DefaultSafeYAMLOptions); err != nil {
			return err
		}
		if err := config.ApplyTimeoutPresenceYAML(content, &em); err != nil {
			return err
		}
		config.SetExtensionDefaults(&em)
		if err := config.ValidateExtension(&em); err != nil {
			return err
		}
		expectedName := filepath.Base(filepath.Dir(path))
		if expectedName != "." && expectedName != string(filepath.Separator) && expectedName != "extensions" && em.Name != expectedName {
			return fmt.Errorf("name: must match directory name %q, got %q", expectedName, em.Name)
		}
		// K-02-1 修复：文件编辑器与 validate 入口同步执行扩展作用域校验
		return config.ValidateExtensionForScope(&em, isServiceLevelExtensionPath(path))
	case base == "env.yaml":
		var ef config.EnvFile
		if err := config.StrictUnmarshal(content, &ef, config.DefaultSafeYAMLOptions); err != nil {
			return err
		}
		return config.ValidateEnv(&ef)
	case base == "config.yaml":
		// K-04-3：仅对根 config.yaml（及单测传入的 "/config.yaml"/"config.yaml"）按主配置校验，
		// 避免 services/extensions/env/assets/systems 业务子目录中的同名 config.yaml 被误当主配置校验
		if baseDir != "" {
			cleanPath := filepath.Clean(path)
			cleanRoot := filepath.Clean(filepath.Join(baseDir, "config.yaml"))
			if !strings.EqualFold(cleanPath, cleanRoot) && !strings.EqualFold(cleanPath, "config.yaml") && !strings.EqualFold(cleanPath, "/config.yaml") {
				return nil
			}
		}
		var cfg config.Config
		if err := config.StrictUnmarshal(content, &cfg, config.DefaultSafeYAMLOptions); err != nil {
			return err
		}
		if err := config.ValidateExplicitZeroGuardFieldsYAML(content); err != nil {
			return err
		}
		config.SetDefaults(&cfg)
		if err := config.ValidateConfig(&cfg); err != nil {
			return err
		}
		// K-06-1：增量写入/校验入口严格拒绝非法 ignore_commands
		return config.ValidateOrphanIgnoreCommands(&cfg.Settings.OrphanGuard)
	case base == "system.yaml":
		var sc config.SystemConfig
		if err := config.StrictUnmarshal(content, &sc, config.DefaultSafeYAMLOptions); err != nil {
			return err
		}
		expectedName := filepath.Base(filepath.Dir(path))
		if expectedName == "." || expectedName == string(filepath.Separator) || expectedName == "systems" {
			expectedName = ""
		}
		return config.ValidateSystem(&sc, expectedName)
	}
	return nil
}

func (p *OsFileProvider) SnapshotFile(path string) error {
	p.saveHistory(path)
	return nil
}

func (p *OsFileProvider) saveHistory(path string) {
	if p.HistoryDir == "" {
		return
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return
	}

	relPath, err := filepath.Rel(p.BaseDir, path)
	if err != nil {
		return
	}
	histDir := filepath.Join(p.HistoryDir, relPath)
	// R-01-001 修复：串行化版本号递增与旧版本淘汰，防止并发碰撞覆写
	p.histMu.Lock()
	defer p.histMu.Unlock()
	if err := os.MkdirAll(histDir, 0755); err != nil {
		slog.Warn("create history dir failed", "dir", histDir, "err", err)
		return
	}

	// 找到下一个版本号（基于已分配的最大版本号，而非文件数，避免淘汰后版本号冲突）
	entries, _ := os.ReadDir(histDir)
	maxVer := 0
	for _, e := range entries {
		var ver int
		if _, err := fmt.Sscanf(e.Name(), "v%d", &ver); err == nil && ver > maxVer {
			maxVer = ver
		}
	}
	nextVer := maxVer + 1
	histFile := filepath.Join(histDir, fmt.Sprintf("v%03d", nextVer))
	if err := atomicWriteFile(histFile, data, 0644); err != nil {
		slog.Warn("write history file failed", "file", histFile, "error", err)
	}

	// REQ-2.3.1: 文件历史版本上限（默认50，可通过 config.Settings.file_history_versions 配置）
	// O-05-002 修复：读取配置替代硬编码 50
	p.mu.RLock()
	maxVersions := p.MaxVersions
	p.mu.RUnlock()
	if maxVersions <= 0 {
		maxVersions = config.DefaultFileHistoryVersions
	}
	// 重新读取目录（含刚写入的新版本），超限时按整数版本号升序删除最旧版本（避免 "v1000" < "v999" 误删最新）
	if entries, err := os.ReadDir(histDir); err == nil && len(entries) > maxVersions {
		parseHistVer := func(name string) (int, bool) {
			var ver int
			if _, err := fmt.Sscanf(name, "v%d", &ver); err == nil {
				return ver, true
			}
			return 0, false
		}
		sort.Slice(entries, func(i, j int) bool {
			vi, oki := parseHistVer(entries[i].Name())
			vj, okj := parseHistVer(entries[j].Name())
			if oki && okj && vi != vj {
				return vi < vj
			}
			return entries[i].Name() < entries[j].Name()
		})
		// 删除最旧的 (len - maxVersions) 个版本
		// C-01-006/I-03-002 修复：Remove 错误记录日志，便于诊断历史版本清理失败
		for i := 0; i < len(entries)-maxVersions; i++ {
			if rmErr := os.Remove(filepath.Join(histDir, entries[i].Name())); rmErr != nil {
				slog.Warn("remove old history version failed", "file", entries[i].Name(), "error", rmErr)
			}
		}
	}
}
