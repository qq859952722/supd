package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/watch"
)

// REQ-F-039: validate 命令 — 校验配置
var (
	validateOutputFormat = string(OutputTable)
	validateOutputJSON   bool // 测试兼容；CLI 使用 validateOutputFormat
	validateType         string
)

var validateCmd = &cobra.Command{
	Use:   "validate [path]",
	Short: "校验配置文件",
	Long:  "校验 supd 配置文件（含 config.yaml、服务、扩展及虚拟系统/MountSpec 隔离规则）的语法和语义正确性。不连接运行中的 supd 实例。",
	Example: `  # 校验默认工作目录下的 config.yaml
  supd validate

  # 校验指定路径的配置文件
  supd validate /path/to/config.yaml

  # 以 JSON 格式输出（便于脚本处理）
  supd validate -o json`,
	Args: maximumNArgs(1),
	RunE: runValidate,
}

func init() {
	validateCmd.Flags().StringVarP(&validateOutputFormat, "output", "o", string(OutputTable), "输出格式 (table|json)")
	validateCmd.Flags().StringVar(&validateType, "type", "", "显式指定配置文件类型 (config|service|extension|system)，默认按文件名推断")
}

// ValidateResult 校验结果结构
type ValidateResult struct {
	Valid        bool     `json:"valid"`
	File         string   `json:"file"`
	CheckedFiles []string `json:"checked_files,omitempty"`
	Errors       []string `json:"errors,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
}

// runValidate 执行 validate 命令
// REQ-F-039: supd validate / supd validate <path> / supd validate -o json
func runValidate(cmd *cobra.Command, args []string) error {
	formatValue := validateOutputFormat
	if validateOutputJSON {
		formatValue = string(OutputJSON)
	}
	format, err := parseOutputFormat(formatValue)
	if err != nil {
		return err
	}
	var cfgPath string

	if len(args) > 0 {
		cfgPath = args[0]
	} else {
		cfgPath = getConfigPath()
	}
	// 统一转为绝对路径：单文件模式下 filepath.Dir("system.yaml") == "." 会让目录名恒为 "."
	// 而必然校验失败；同时相对 services/.../meta.yaml 也不含前导 "/" 导致 scope 判定失效。
	if abs, aerr := filepath.Abs(cfgPath); aerr == nil {
		cfgPath = abs
	}

	// WP7-010 / M-08 修复：支持 --type 显式指定类型，默认按文件名分流校验
	var result ValidateResult
	var extraCount int
	targetType := strings.ToLower(strings.TrimSpace(validateType))
	if targetType == "" {
		base := strings.ToLower(filepath.Base(cfgPath))
		switch {
		case base == "service.yaml":
			targetType = "service"
		case config.IsExtensionMetaFileName(base):
			targetType = "extension"
		case base == "system.yaml":
			targetType = "system"
		default:
			targetType = "config"
		}
	}
	switch targetType {
	case "service":
		result = ValidateResult{File: cfgPath, Valid: true}
		sc, loadErr := config.LoadService(cfgPath)
		if loadErr != nil {
			result.Valid = false
			result.Errors = append(result.Errors, loadErr.Error())
		} else {
			dirName := filepath.Base(filepath.Dir(cfgPath))
			if dirName != "." && dirName != string(filepath.Separator) && dirName != "services" {
				if verr := config.ValidateServiceInDir(sc, dirName); verr != nil {
					result.Valid = false
					result.Errors = append(result.Errors, verr.Error())
				}
			}
		}
	case "extension":
		result = ValidateResult{File: cfgPath, Valid: true}
		meta, loadErr := config.LoadExtension(cfgPath)
		if loadErr != nil {
			result.Valid = false
			result.Errors = append(result.Errors, loadErr.Error())
		} else {
			dirName := filepath.Base(filepath.Dir(cfgPath))
			if dirName != "." && dirName != string(filepath.Separator) && dirName != "extensions" && meta.Name != dirName {
				result.Valid = false
				result.Errors = append(result.Errors, fmt.Sprintf("extension name %q does not match directory name %q", meta.Name, dirName))
			}
			// 路径段匹配（不再依赖前导 "/"）：兼容绝对路径与相对路径
			isSvcLevel := isServiceScopedExtensionPath(cfgPath)
			if scopeErr := config.ValidateExtensionForScope(meta, isSvcLevel); scopeErr != nil {
				result.Valid = false
				result.Errors = append(result.Errors, scopeErr.Error())
			}
		}
	case "system":
		result = ValidateResult{File: cfgPath, Valid: true}
		expectedName := filepath.Base(filepath.Dir(cfgPath))
		if _, loadErr := config.LoadSystem(cfgPath, expectedName); loadErr != nil {
			result.Valid = false
			result.Errors = append(result.Errors, loadErr.Error())
		} else if rerr := config.ValidateRootFSSymlink(filepath.Join(filepath.Dir(cfgPath), "rootfs")); rerr != nil {
			result.Valid = false
			result.Errors = append(result.Errors, rerr.Error())
		}
	case "config":
		result = doValidate(cfgPath)

		// P-02-02: 校验 services 和 extensions 配置文件
		workDir := filepath.Dir(cfgPath)
		var extensionDirs []string
		// NEW-01 修复：supd validate 在加载主配置后显式同步 extension_hard_limit_seconds，
		// 确保后续校验 extensions/*/meta.yaml 与运行期一致（退出函数前恢复原值避免污染进程内单测）。
		prevHardLimit := config.GetExtensionHardLimit()
		defer config.SetExtensionHardLimit(prevHardLimit)
		if cfg, loadErr := config.LoadConfig(cfgPath); loadErr == nil {
			extensionDirs = cfg.ExtensionDirs
			if cfg.Settings.ExtensionHardLimitSeconds > 0 {
				config.SetExtensionHardLimit(cfg.Settings.ExtensionHardLimitSeconds)
			}
		}
		extraCount = validateServicesAndExtensionsAt(workDir, extensionDirs, &result)
		result.Valid = len(result.Errors) == 0
	default:
		return fmt.Errorf("未知的 --type 值 %q（可选：config|service|extension|system）", validateType)
	}

	if format == OutputJSON {
		if err := writeJSON(outputWriter(cmd), result); err != nil {
			return err
		}
	} else {
		if result.Valid {
			infof("%s: 校验通过", result.File)
			if extraCount > 0 {
				infof("  (另校验 %d 个服务/扩展/虚拟系统配置文件均通过)", extraCount)
				for _, f := range result.CheckedFiles {
					infof("    - %s", f)
				}
			}
		} else {
			for _, e := range result.Errors {
				fmt.Fprintf(os.Stderr, "  错误: %s\n", e)
			}
			fmt.Fprintf(os.Stderr, "%s: 校验失败\n", result.File)
		}
		for _, w := range result.Warnings {
			infof("  警告: %s", w)
		}
	}

	// P-02-001 修复：校验失败时返回非零退出码
	if !result.Valid {
		return fmt.Errorf("校验失败")
	}
	return nil
}

// doValidate 执行实际的配置校验
// REQ-D-006: 配置校验规则
func doValidate(path string) ValidateResult {
	result := ValidateResult{File: path}

	data, err := readFile(path)
	if err != nil {
		// P-02-002: 路径不存在返回中文友好错误，避免暴露 Go 内部错误
		if os.IsNotExist(err) {
			result.Errors = append(result.Errors, fmt.Sprintf("路径不存在: %s", path))
		} else {
			result.Errors = append(result.Errors, fmt.Sprintf("读取文件: %v", err))
		}
		return result
	}

	// YAML 解析
	var raw any
	if err := config.SafeUnmarshal([]byte(data), &raw, config.DefaultSafeYAMLOptions); err != nil {
		result.Errors = append(result.Errors, fmt.Sprintf("YAML 解析: %v", err))
		return result
	}

	// yaml.v4 解析为 map[string]interface{}
	cfgMap, ok := raw.(map[string]interface{})
	if !ok {
		result.Errors = append(result.Errors, "配置根节点必须是映射 (dict)")
		return result
	}

	// 校验 settings 字段
	settings, ok := cfgMap["settings"].(map[string]interface{})
	if ok {
		validateSettingsV2(settings, &result)
	} else {
		result.Warnings = append(result.Warnings, "缺少 settings 字段")
	}

	// 校验 env_files
	if envFiles, ok := cfgMap["env_files"].([]interface{}); ok {
		validateStringSliceV2(envFiles, "env_files", &result)
	}

	// 校验 extension_dirs
	if extDirs, ok := cfgMap["extension_dirs"].([]interface{}); ok {
		validateStringSliceV2(extDirs, "extension_dirs", &result)
	}

	// K-06-1 修复：复用权威 config.LoadConfig/ValidateConfig 校验（覆盖 orphan_guard/storage_guard 等全量规则），
	// 消除与运行期启动校验的漂移；并对 ignore_commands 通配符/路径/空格执行严格校验（A-14-2 迁移检查）。
	if loadedCfg, err := config.LoadConfig(path); err != nil {
		result.Errors = append(result.Errors, fmt.Sprintf("配置校验: %v", err))
	} else if err := config.ValidateOrphanIgnoreCommands(&loadedCfg.Settings.OrphanGuard); err != nil {
		result.Errors = append(result.Errors, fmt.Sprintf("配置校验: %v", err))
	}

	result.Valid = len(result.Errors) == 0
	return result
}

// validateServicesAndExtensions 遍历 workdir 下的服务与扩展配置文件并校验
// P-02-02: 补充校验 services/*/service.yaml、extensions/*/meta.yaml
// 以及服务级扩展 services/*/extensions/*/meta.yaml
// 返回成功校验的文件数（不含 config.yaml）
func validateServicesAndExtensions(workDir string, result *ValidateResult) int {
	return validateServicesAndExtensionsAt(workDir, nil, result)
}

func validateServicesAndExtensionsAt(workDir string, extensionDirs []string, result *ValidateResult) int {
	count := 0

	// systems/*/system.yaml（虚拟系统）
	// 与 discovery.go 对齐：使用 os.ReadDir + watch.ResolveEntryDir，跳过点前缀/`.bak`备份并拦截悬空/越界 symlink。
	validSystems := make(map[string]string) // name -> rootfsPath
	systemsRoot := filepath.Join(workDir, "systems")
	sysEntries, _ := os.ReadDir(systemsRoot)
	for _, entry := range sysEntries {
		sysName := entry.Name()
		if shouldSkipManagedEntry(workDir, systemsRoot, sysName, entry, result) {
			continue
		}
		sysDir := filepath.Join(systemsRoot, sysName)
		sysPath := filepath.Join(sysDir, "system.yaml")
		if _, serr := os.Stat(sysPath); serr != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("%s: missing system.yaml", sysDir))
			continue
		}
		rootfsPath := filepath.Join(sysDir, "rootfs")
		sc, err := config.LoadSystem(sysPath, sysName)
		if err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", sysPath, err))
			continue
		}
		if rerr := config.ValidateRootFSSymlink(rootfsPath); rerr != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", sysPath, rerr))
			continue
		}
		if info, serr := os.Stat(rootfsPath); serr != nil || !info.IsDir() {
			result.Errors = append(result.Errors, fmt.Sprintf("%s: missing rootfs directory at %s", sysPath, rootfsPath))
			continue
		}
		warnSingleFileRWMounts(sysPath, sysDir, sc.Mounts, result)
		validSystems[sysName] = rootfsPath
		recordCheckedFile(workDir, sysPath, result)
		count++
	}

	// services/*/service.yaml
	// 与 discovery.go 对齐：先解析目录项（拒绝悬空/越界 symlink），再跳过点前缀与 `.bak.<ts>` 备份目录。
	servicesRoot := filepath.Join(workDir, "services")
	serviceEntries, _ := os.ReadDir(servicesRoot)
	serviceMap := make(map[string]*config.ServiceConfig)
	validServiceDirs := make([]string, 0, len(serviceEntries))
	for _, entry := range serviceEntries {
		dirName := entry.Name()
		if shouldSkipManagedEntry(workDir, servicesRoot, dirName, entry, result) {
			continue
		}
		validServiceDirs = append(validServiceDirs, dirName)
		svcDir := filepath.Join(servicesRoot, dirName)
		svcPath := filepath.Join(svcDir, "service.yaml")
		// REQ-F-025 / N-04-001：缺失 service.yaml 视为错误；仅含 data/ 的删除残留目录静默跳过
		// （直接复用 watch.IsPreservedDataOnlyDir，与 discovery.go 单一真相源）
		if _, serr := os.Stat(svcPath); serr != nil {
			if watch.IsPreservedDataOnlyDir(svcDir) {
				continue
			}
			result.Errors = append(result.Errors, fmt.Sprintf("%s: missing service.yaml", svcDir))
			continue
		}
		sc, err := config.LoadService(svcPath)
		if err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", svcPath, err))
			continue
		}
		if verr := config.ValidateServiceInDir(sc, dirName); verr != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", svcPath, verr))
			continue
		}
		serviceMap[sc.Name] = sc
		warnSingleFileRWMounts(svcPath, svcDir, sc.Mounts, result)
		if sc.System != "" {
			rootfsPath, ok := validSystems[sc.System]
			if !ok {
				result.Errors = append(result.Errors, fmt.Sprintf("%s: referenced virtual system %q not found in systems/", svcPath, sc.System))
			} else {
				optConflict := filepath.Join(rootfsPath, "opt", sc.Name)
				if entries, rerr := os.ReadDir(optConflict); rerr == nil && len(entries) > 0 {
					result.Warnings = append(result.Warnings, fmt.Sprintf("%s: virtual system %q already has non-empty /opt/%s; default service mount will shadow it", svcPath, sc.System, sc.Name))
				}
			}
		}
		recordCheckedFile(workDir, svcPath, result)
		count++
	}

	// extension_dirs/*/meta.yaml（全局扩展）
	if len(extensionDirs) == 0 {
		extensionDirs = []string{"extensions/"}
	}
	seen := make(map[string]struct{})
	for _, configuredDir := range extensionDirs {
		resolvedBase := config.ResolvePath(workDir, configuredDir)
		entries, err := os.ReadDir(resolvedBase)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if shouldSkipManagedEntry(workDir, resolvedBase, entry.Name(), entry, result) {
				continue
			}
			extDir := filepath.Join(resolvedBase, entry.Name())
			metaPath, ok := config.ResolveExtensionMetaPath(extDir)
			if !ok {
				result.Errors = append(result.Errors, fmt.Sprintf("%s: missing meta.yaml", extDir))
				continue
			}
			if _, dup := seen[metaPath]; dup {
				continue
			}
			seen[metaPath] = struct{}{}
			meta, err := config.LoadExtension(metaPath)
			if err != nil {
				result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", metaPath, err))
				continue
			}
			if meta.Name != entry.Name() {
				result.Errors = append(result.Errors, fmt.Sprintf("%s: extension name %q does not match directory name %q", metaPath, meta.Name, entry.Name()))
				continue
			}
			if err := config.ValidateExtensionForScope(meta, false); err != nil {
				result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", metaPath, err))
				continue
			}
			if meta.System != "" {
				if _, ok := validSystems[meta.System]; !ok {
					result.Errors = append(result.Errors, fmt.Sprintf("%s: referenced virtual system %q not found in systems/", metaPath, meta.System))
				}
			}
			warnSingleFileRWMounts(metaPath, filepath.Dir(metaPath), meta.Mounts, result)
			recordCheckedFile(workDir, metaPath, result)
			count++
		}
	}

	// services/*/extensions/*/(meta.yaml|meta.yml)（服务级扩展）
	// 直接基于已通过 shouldSkipManagedEntry 校验的 validServiceDirs 遍历，
	// 杜绝父服务目录为 `.bak`/点前缀/越界 symlink 时被 Glob 绕过。
	for _, svcName := range validServiceDirs {
		extParent := filepath.Join(servicesRoot, svcName, "extensions")
		entries, derr := os.ReadDir(extParent)
		if derr != nil {
			continue
		}
		for _, entry := range entries {
			extDir := filepath.Join(extParent, entry.Name())
			if shouldSkipManagedEntry(workDir, extParent, entry.Name(), entry, result) {
				continue
			}
			metaPath, ok := config.ResolveExtensionMetaPath(extDir)
			if !ok {
				result.Errors = append(result.Errors, fmt.Sprintf("%s: missing meta.yaml", extDir))
				continue
			}
			meta, err := config.LoadExtension(metaPath)
			if err != nil {
				result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", metaPath, err))
				continue
			}
			if extDirName := entry.Name(); meta.Name != extDirName {
				result.Errors = append(result.Errors, fmt.Sprintf("%s: extension name %q does not match directory name %q", metaPath, meta.Name, extDirName))
				continue
			}
			if err := config.ValidateExtensionForScope(meta, true); err != nil {
				result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", metaPath, err))
				continue
			}
			svcName := filepath.Base(filepath.Dir(extParent))
			effectiveSys := meta.System
			if meta.EffectiveInheritServiceEnv() {
				if svcCfg, ok := serviceMap[svcName]; ok {
					effectiveSys = svcCfg.System
				}
			} else if meta.System != "" {
				if _, ok := validSystems[meta.System]; !ok {
					result.Errors = append(result.Errors, fmt.Sprintf("%s: referenced virtual system %q not found in systems/", metaPath, meta.System))
				}
			}
			if effectiveSys != "" && meta.Runtime != "" {
				result.Errors = append(result.Errors, fmt.Sprintf("%s: extension runs inside virtual system %q and cannot use outer runtime %q (set inherit_service_env: false if outer runtime is needed)", metaPath, effectiveSys, meta.Runtime))
			}
			warnSingleFileRWMounts(metaPath, filepath.Dir(metaPath), meta.Mounts, result)
			recordCheckedFile(workDir, metaPath, result)
			count++
		}
	}

	return count
}

func recordCheckedFile(workDir, fullPath string, result *ValidateResult) {
	if rel, err := filepath.Rel(workDir, fullPath); err == nil && !strings.HasPrefix(rel, "..") {
		result.CheckedFiles = append(result.CheckedFiles, filepath.ToSlash(rel))
		return
	}
	result.CheckedFiles = append(result.CheckedFiles, fullPath)
}

// shouldSkipManagedEntry 直接委托 watch.ResolveEntryDir / watch.IsBackupDir，
// 先校验 symlink（与 discovery.go 检查顺序一致，避免悬空/越界 symlink 因点前缀或 .bak 逃逸），
// 再跳过点前缀与备份目录。
func shouldSkipManagedEntry(workDir, parentDir, name string, entry os.DirEntry, result *ValidateResult) bool {
	_, ok, err := watch.ResolveEntryDir(workDir, parentDir, entry)
	if err != nil {
		result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", filepath.Join(parentDir, name), err))
		return true
	}
	if !ok {
		return true
	}
	if strings.HasPrefix(name, ".") || watch.IsBackupDir(name) {
		return true
	}
	return false
}

// isServiceScopedExtensionPath 判断路径是否为服务级扩展（路径段含 services/<svc>/extensions/...）。
// 与 file_provider.go 的路径段匹配方式一致，不依赖前导 "/"，绝对/相对路径均正确。
func isServiceScopedExtensionPath(p string) bool {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(p)), "/")
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == "services" && parts[i+2] == "extensions" {
			return true
		}
	}
	return false
}

func warnSingleFileRWMounts(cfgPath, ownerDir string, rawMounts []string, result *ValidateResult) {
	specs, err := config.ResolveMountSpecs(ownerDir, rawMounts)
	if err != nil {
		return
	}
	for _, m := range specs {
		if m.ReadOnly {
			continue
		}
		if info, err := os.Stat(m.Source); err == nil && info.Mode().IsRegular() {
			result.Warnings = append(result.Warnings, fmt.Sprintf("%s: mount %s -> %s is a writable single-file bind mount; atomic rename() may fail with EBUSY, consider mounting the parent directory instead", cfgPath, m.Source, m.Target))
		}
	}
}

// validateSettingsV2 校验 settings 块
// REQ-D-006: 校验规则
func validateSettingsV2(s map[string]interface{}, r *ValidateResult) {
	// http_listen
	if hl, ok := s["http_listen"].(string); ok && hl == "" {
		r.Warnings = append(r.Warnings, "settings.http_listen 为空字符串")
	}

	// auth_mode — REQ-2.7.1: none | local_skip | always_token
	authModes := map[string]bool{"none": true, "local_skip": true, "always_token": true}
	if am, ok := s["auth_mode"].(string); ok && !authModes[am] {
		r.Errors = append(r.Errors, fmt.Sprintf("settings.auth_mode=%q 无效，必须是 none/local_skip/always_token", am))
	}

	// log_level
	logLevels := map[string]bool{"debug": true, "info": true, "warn": true, "error": true}
	if ll, ok := s["log_level"].(string); ok && !logLevels[ll] {
		r.Errors = append(r.Errors, fmt.Sprintf("settings.log_level=%q 无效，必须是 debug/info/warn/error", ll))
	}

	// 数值字段
	checkPositiveIntV2(s, "log_max_size_mb", r)
	checkPositiveIntV2(s, "log_max_files", r)
	checkPositiveIntV2(s, "shutdown_grace_seconds", r)
	checkPositiveIntV2(s, "extension_default_timeout_seconds", r)
	checkPositiveIntV2(s, "extension_hard_limit_seconds", r)
	checkPositiveIntV2(s, "run_history_retention_seconds", r)
	checkPositiveIntV2(s, "file_history_versions", r)
	checkPositiveIntV2(s, "max_upload_size_mb", r)
}

func checkPositiveIntV2(m map[string]interface{}, key string, r *ValidateResult) {
	v, ok := m[key]
	if !ok {
		return
	}
	switch n := v.(type) {
	case int:
		if n <= 0 {
			r.Errors = append(r.Errors, fmt.Sprintf("settings.%s 必须 > 0，得到 %d", key, n))
		}
	case int64:
		if n <= 0 {
			r.Errors = append(r.Errors, fmt.Sprintf("settings.%s 必须 > 0，得到 %d", key, n))
		}
	case float64:
		if n <= 0 {
			r.Errors = append(r.Errors, fmt.Sprintf("settings.%s 必须 > 0，得到 %.0f", key, n))
		}
	}
}

func validateStringSliceV2(slice []interface{}, fieldName string, r *ValidateResult) {
	for i, item := range slice {
		if _, ok := item.(string); !ok {
			r.Errors = append(r.Errors, fmt.Sprintf("%s[%d]: 不是字符串", fieldName, i))
		}
	}
}
