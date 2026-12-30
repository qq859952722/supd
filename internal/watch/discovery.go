package watch

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/supdorg/supd/internal/config"
)

// REQ-F-025: 文件发现规则
// 按需采集：服务、扩展、运行时通过目录扫描自动发现，不集中注册

// DiscoveryError 发现过程中的错误
type DiscoveryError struct {
	Path    string // 出错的文件/目录路径
	Message string // 错误信息
}

// REQ-F-025: 服务级扩展条目
type ExtensionEntry struct {
	Name        string                // 扩展名
	ConfigPath  string                // meta.yaml 路径
	EnvPath     string                // env.yaml 路径（可选）
	EnvContent  []byte                // env.yaml 扫描时刻内容快照（A-06-4）
	Meta        *config.ExtensionMeta // 解析后的配置（meta.yaml 解析失败时为 nil）
	ParseError  string                // meta.yaml 解析失败时的错误信息（Meta 为 nil 时填充）
	ServiceName string                // 服务级扩展所属的服务名，全局扩展为空
}

// REQ-F-025: 服务条目
type ServiceEntry struct {
	Name       string                     // 服务名
	ConfigPath string                     // service.yaml 路径
	EnvPath    string                     // env.yaml 路径（可选）
	EnvContent []byte                     // env.yaml 扫描时刻内容快照（A-06-001 修复）
	Config     *config.ServiceConfig      // 解析后的配置（解析失败时为 nil）
	ParseError string                     // N-04-1 修复：service.yaml 解析失败时的错误信息
	Extensions map[string]*ExtensionEntry // 服务级扩展
}

// SystemEntry 虚拟系统条目（systems/<name>/）
type SystemEntry struct {
	Name       string               // 虚拟系统名
	ConfigPath string               // system.yaml 路径
	RootFSPath string               // rootfs/ 目录路径
	Config     *config.SystemConfig // 解析后的配置（解析失败时为 nil）
	ParseError string               // system.yaml 解析失败或 rootfs 缺失时的错误信息
}

// REQ-F-025: 发现结果
type DiscoveryResult struct {
	Services    map[string]*ServiceEntry   // key=服务名
	GlobalExts  map[string]*ExtensionEntry // key=扩展名
	Runtimes    map[string]string          // key=运行时名, value=二进制路径
	Systems     map[string]*SystemEntry    // key=虚拟系统名
	Errors      []DiscoveryError           // 发现过程中的错误
	systemsMu   sync.RWMutex               // 保护运行期 Systems 与 pendingSeqs 引用并发读写
	pendingSeqs map[string]uint64          // A-06-02: 本快照对应时刻的各服务 PendingChange 代次（COW，只读共享）
}

// SystemsSnapshot 返回 Systems map 的并发安全引用快照（map 内容采用 COW 更新，不可原地修改）。
func (r *DiscoveryResult) SystemsSnapshot() map[string]*SystemEntry {
	if r == nil {
		return nil
	}
	r.systemsMu.RLock()
	defer r.systemsMu.RUnlock()
	return r.Systems
}

// SetSystems 并发安全地替换 Systems map 引用（COW）。
func (r *DiscoveryResult) SetSystems(next map[string]*SystemEntry) {
	if r == nil {
		return
	}
	r.systemsMu.Lock()
	r.Systems = next
	r.systemsMu.Unlock()
}

// SetPendingSeqs 为当前 Discovery 快照绑定对应时刻的各服务 PendingChange 代次（拷贝隔离，A-06-02）。
func (r *DiscoveryResult) SetPendingSeqs(seqs map[string]uint64) {
	if r == nil {
		return
	}
	var cp map[string]uint64
	if len(seqs) > 0 {
		cp = make(map[string]uint64, len(seqs))
		for k, v := range seqs {
			cp[k] = v
		}
	}
	r.systemsMu.Lock()
	r.pendingSeqs = cp
	r.systemsMu.Unlock()
}

// PendingSeq 返回该 Discovery 快照时刻指定服务的待生效变更代次（无或 nil 返回 0，A-06-02）。
func (r *DiscoveryResult) PendingSeq(serviceName string) uint64 {
	if r == nil {
		return 0
	}
	key := serviceName
	if key == "" {
		key = "global"
	}
	r.systemsMu.RLock()
	defer r.systemsMu.RUnlock()
	return r.pendingSeqs[key]
}

// PendingSeqsSnapshot 返回 pendingSeqs 的只读副本，供 COW 浅拷贝保留代次戳（A-06-02）。
func (r *DiscoveryResult) PendingSeqsSnapshot() map[string]uint64 {
	if r == nil {
		return nil
	}
	r.systemsMu.RLock()
	defer r.systemsMu.RUnlock()
	if len(r.pendingSeqs) == 0 {
		return nil
	}
	cp := make(map[string]uint64, len(r.pendingSeqs))
	for k, v := range r.pendingSeqs {
		cp[k] = v
	}
	return cp
}

// UsableServices 返回所有配置有效的服务条目（过滤 nil 与 ParseError/Config==nil 损坏条目，R-01-01）。
func (r *DiscoveryResult) UsableServices() map[string]*ServiceEntry {
	if r == nil || len(r.Services) == 0 {
		return nil
	}
	out := make(map[string]*ServiceEntry, len(r.Services))
	for name, entry := range r.Services {
		if entry == nil || entry.Config == nil {
			continue
		}
		out[name] = entry
	}
	return out
}

// REQ-F-025: 文件发现器
type Discovery struct {
	baseDir       string   // /etc/supd/
	logDir        string   // /var/log/supd/
	extensionDirs []string // 全局扩展目录；相对路径基于 baseDir
}

// NewDiscovery 创建文件发现器。
// extensionDirs 省略时扫描默认 extensions/；配置项同时支持绝对路径和相对路径。
func NewDiscovery(baseDir, logDir string, extensionDirs ...string) *Discovery {
	if len(extensionDirs) == 0 {
		extensionDirs = []string{"extensions/"}
	}
	return &Discovery{
		baseDir:       baseDir,
		logDir:        logDir,
		extensionDirs: extensionDirs,
	}
}

// depWarnDedup 按工作目录（filepath.Clean(baseDir)）隔离发现期缺失依赖 WARN 去重状态（A-06-03），
// 解决热重载与运行时列表轮询每次新建 Discovery 实例导致实例级去重失效的问题。
var depWarnDedup = struct {
	mu   sync.Mutex
	seen map[string]map[string]struct{} // scope -> key -> struct{}
}{seen: make(map[string]map[string]struct{})}

func resetDepWarnDedup() {
	depWarnDedup.mu.Lock()
	depWarnDedup.seen = make(map[string]map[string]struct{})
	depWarnDedup.mu.Unlock()
}

type missingDepWarn struct {
	key        string
	svcName    string
	dep        string
	configPath string
}

// IsBackupDir 判断目录名是否为删除扩展/服务时生成的备份目录。
// DeleteExtension 会将目录 rename 为 <name>.bak.<timestamp>，这类目录不应被扫描为有效扩展/服务，
// 否则会出现"删除扩展后列表里还有"的现象。
// 合法服务/扩展名只含 [a-z0-9-]（不含点），故含 ".bak" 的目录名一定是备份。
func IsBackupDir(name string) bool {
	return strings.Contains(name, ".bak")
}

func isBackupDir(name string) bool {
	return IsBackupDir(name)
}

// IsPreservedDataOnlyDir 判断服务目录是否仅包含删除服务后保留的 data/ 目录。
func IsPreservedDataOnlyDir(svcDir string) bool {
	entries, err := os.ReadDir(svcDir)
	if err != nil || len(entries) == 0 {
		return false
	}
	hasData := false
	for _, e := range entries {
		if e.Name() == "data" && e.IsDir() {
			hasData = true
			continue
		}
		return false
	}
	return hasData
}

func isPreservedDataOnlyDir(svcDir string) bool {
	return IsPreservedDataOnlyDir(svcDir)
}

// Scan 执行全部5种发现规则
// REQ-F-025: 单个服务/扩展解析失败不影响其他，记录到 Errors
func (d *Discovery) Scan() *DiscoveryResult {
	result := &DiscoveryResult{
		Services:   make(map[string]*ServiceEntry),
		GlobalExts: make(map[string]*ExtensionEntry),
		Runtimes:   make(map[string]string),
		Systems:    make(map[string]*SystemEntry),
	}

	d.discoverSystems(result)
	d.discoverServices(result)
	d.discoverGlobalExtensions(result)
	d.discoverRuntimes(result)
	d.validateSystemReferences(result)
	d.warnMissingDependencies(result)

	return result
}

// warnMissingDependencies 对 depends_on 引用不存在的服务输出 WARN（K-01-2，不记 DiscoveryError 以保持 reload 契约）。
// A-06-03：按 filepath.Clean(baseDir) 分桶的进程级去重，覆盖热重载与 API 轮询等每次新建 Discovery 实例的路径；
// 依赖恢复后自动摘除记录并在空桶时回收内存，且持锁零 I/O（释放锁后统一输出日志）。
func (d *Discovery) warnMissingDependencies(result *DiscoveryResult) {
	if result == nil {
		return
	}
	scope := ""
	if d.baseDir != "" {
		scope = filepath.Clean(d.baseDir)
	}

	active := make(map[string]missingDepWarn)
	for svcName, svc := range result.Services {
		if svc == nil || svc.Config == nil {
			continue
		}
		for _, dep := range svc.Config.DependsOn {
			if _, ok := result.Services[dep]; !ok {
				key := "dep:" + svcName + "->" + dep
				active[key] = missingDepWarn{
					key:        key,
					svcName:    svcName,
					dep:        dep,
					configPath: svc.ConfigPath,
				}
			}
		}
	}

	var toWarn []missingDepWarn
	depWarnDedup.mu.Lock()
	bucket := depWarnDedup.seen[scope]
	if len(active) > 0 && bucket == nil {
		bucket = make(map[string]struct{}, len(active))
		depWarnDedup.seen[scope] = bucket
	}
	for key, item := range active {
		if _, seen := bucket[key]; !seen {
			bucket[key] = struct{}{}
			toWarn = append(toWarn, item)
		}
	}
	if bucket != nil {
		for k := range bucket {
			if _, stillActive := active[k]; !stillActive {
				delete(bucket, k)
			}
		}
		if len(bucket) == 0 {
			delete(depWarnDedup.seen, scope)
		}
	}
	depWarnDedup.mu.Unlock()

	sort.Slice(toWarn, func(i, j int) bool {
		return toWarn[i].key < toWarn[j].key
	})
	for _, item := range toWarn {
		slog.Warn("service depends_on references non-existent service",
			"service", item.svcName, "dependency", item.dep, "config", item.configPath)
	}
}

// discoverSystems 扫描 baseDir/systems/ 发现虚拟系统。
// ResolveEntryDir 检查目录项是否为实体目录或工作区内的合法目录 symlink（A-08-1）。
// 返回 (resolvedPath, ok, err)：
// - ok == true: 可继续扫描的有效目录（实体目录或工作区/父扫描根内的目录 symlink）；
// - ok == false && err != nil: 悬空/循环/越界 symlink（调用方应记录错误）；
// - ok == false && err == nil: 普通文件或指向普通文件的 symlink（静默跳过）。
func ResolveEntryDir(baseDir, parentDir string, entry os.DirEntry) (string, bool, error) {
	if entry.IsDir() {
		return filepath.Join(parentDir, entry.Name()), true, nil
	}
	if entry.Type()&os.ModeSymlink == 0 {
		return "", false, nil
	}
	fullPath := filepath.Join(parentDir, entry.Name())
	resolved, err := filepath.EvalSymlinks(fullPath)
	if err != nil {
		return "", false, fmt.Errorf("invalid symlink directory: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", false, fmt.Errorf("stat symlink target failed: %w", err)
	}
	if !info.IsDir() {
		return "", false, nil
	}
	// 安全边界：仅允许跟随指向工作区或父扫描根内的目录 symlink，阻止逃逸
	allowedRoot := baseDir
	if baseAbs, bErr := filepath.EvalSymlinks(baseDir); bErr == nil && baseAbs != "" {
		allowedRoot = baseAbs
	}
	parentAbs := parentDir
	if pAbs, pErr := filepath.EvalSymlinks(parentDir); pErr == nil && pAbs != "" {
		parentAbs = pAbs
	}
	within := func(root, target string) bool {
		if root == "" {
			return false
		}
		rel, rErr := filepath.Rel(root, target)
		return rErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	if !within(allowedRoot, resolved) && !within(parentAbs, resolved) {
		return "", false, fmt.Errorf("symlink target escapes allowed workspace directory")
	}
	return fullPath, true, nil
}

// resolveEntryDir 检查目录项是否为实体目录或工作区内的合法目录 symlink（A-08-1）。
// 悬空/循环/越界 symlink 记入 result.Errors；指向普通文件的 symlink 静默跳过。
func (d *Discovery) resolveEntryDir(parentDir string, entry os.DirEntry, result *DiscoveryResult) (string, bool) {
	p, ok, err := ResolveEntryDir(d.baseDir, parentDir, entry)
	if err != nil {
		result.Errors = append(result.Errors, DiscoveryError{
			Path:    filepath.Join(parentDir, entry.Name()),
			Message: err.Error(),
		})
	}
	return p, ok
}

func (d *Discovery) discoverSystems(result *DiscoveryResult) {
	systemsDir := filepath.Join(d.baseDir, "systems")
	entries, err := os.ReadDir(systemsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		result.Errors = append(result.Errors, DiscoveryError{
			Path:    systemsDir,
			Message: err.Error(),
		})
		return
	}

	for _, entry := range entries {
		if _, ok := d.resolveEntryDir(systemsDir, entry, result); !ok {
			continue
		}
		sysName := entry.Name()
		if isBackupDir(sysName) || strings.HasPrefix(sysName, ".") {
			continue
		}
		sysDir := filepath.Join(systemsDir, sysName)
		configPath := filepath.Join(sysDir, "system.yaml")
		rootfsPath := filepath.Join(sysDir, "rootfs")

		se := &SystemEntry{
			Name:       sysName,
			ConfigPath: configPath,
			RootFSPath: rootfsPath,
		}

		if err := config.ValidateRootFSSymlink(rootfsPath); err != nil {
			se.ParseError = err.Error()
			result.Errors = append(result.Errors, DiscoveryError{
				Path:    rootfsPath,
				Message: se.ParseError,
			})
			result.Systems[sysName] = se
			continue
		}
		if info, err := os.Stat(rootfsPath); err != nil || !info.IsDir() {
			se.ParseError = "missing rootfs directory"
			result.Errors = append(result.Errors, DiscoveryError{
				Path:    rootfsPath,
				Message: se.ParseError,
			})
			result.Systems[sysName] = se
			continue
		}

		if _, err := os.Stat(configPath); err != nil {
			se.ParseError = "missing system.yaml"
			result.Errors = append(result.Errors, DiscoveryError{
				Path:    sysDir,
				Message: se.ParseError,
			})
			result.Systems[sysName] = se
			continue
		}

		cfg, err := config.LoadSystem(configPath, sysName)
		if err != nil {
			se.ParseError = err.Error()
			result.Errors = append(result.Errors, DiscoveryError{
				Path:    configPath,
				Message: err.Error(),
			})
			result.Systems[sysName] = se
			continue
		}

		se.Config = cfg
		result.Systems[sysName] = se
	}
}

// validateSystemReferences 交叉检查服务与扩展引用的虚拟系统是否存在且有效（K-05-01）。
// 仅追加 DiscoveryError，不修改 ext.Meta / ext.ParseError，避免触发误保留或破坏列表展示。
func (d *Discovery) validateSystemReferences(result *DiscoveryResult) {
	if result == nil {
		return
	}
	checkRef := func(configPath, sysName string) {
		if sysName == "" {
			return
		}
		se, ok := result.Systems[sysName]
		if !ok || se == nil {
			result.Errors = append(result.Errors, DiscoveryError{
				Path:    configPath,
				Message: "referenced virtual system " + sysName + " not found in systems/",
			})
		} else if se.ParseError != "" {
			result.Errors = append(result.Errors, DiscoveryError{
				Path:    configPath,
				Message: "referenced virtual system " + sysName + " is invalid: " + se.ParseError,
			})
		}
	}

	for _, svc := range result.Services {
		if svc == nil {
			continue
		}
		if svc.Config != nil && svc.Config.System != "" {
			checkRef(svc.ConfigPath, svc.Config.System)
		}
		for _, ext := range svc.Extensions {
			if ext != nil && ext.Meta != nil && ext.Meta.System != "" {
				checkRef(ext.ConfigPath, ext.Meta.System)
			}
		}
	}
	for _, ext := range result.GlobalExts {
		if ext != nil && ext.Meta != nil && ext.Meta.System != "" {
			checkRef(ext.ConfigPath, ext.Meta.System)
		}
	}
}

// discoverServices 服务发现
// REQ-F-025: 扫描 baseDir/services/ 目录，每个子目录对应一个服务，子目录名即服务名，必须包含 service.yaml
func (d *Discovery) discoverServices(result *DiscoveryResult) {
	servicesDir := filepath.Join(d.baseDir, "services")

	entries, err := os.ReadDir(servicesDir)
	if err != nil {
		// 目录不存在不视为错误，返回空结果
		if os.IsNotExist(err) {
			return
		}
		result.Errors = append(result.Errors, DiscoveryError{
			Path:    servicesDir,
			Message: err.Error(),
		})
		return
	}

	for _, entry := range entries {
		if _, ok := d.resolveEntryDir(servicesDir, entry, result); !ok {
			continue
		}

		svcName := entry.Name()
		// 跳过删除服务时生成的备份目录（<name>.bak.<timestamp>）与点前缀隐藏/staging 目录（E-04 / A-08-4，对齐 systems）
		if isBackupDir(svcName) || strings.HasPrefix(svcName, ".") {
			continue
		}
		svcDir := filepath.Join(servicesDir, svcName)
		configPath := filepath.Join(svcDir, "service.yaml")

		// REQ-F-025: 子目录中必须包含 service.yaml
		if _, err := os.Stat(configPath); err != nil {
			// N-04-001 修复：删除服务保留 data/ 后仅剩 data/ 子目录，属于合法残留数据目录，静默跳过避免 reload 永久报 partial
			if isPreservedDataOnlyDir(svcDir) {
				continue
			}
			result.Errors = append(result.Errors, DiscoveryError{
				Path:    svcDir,
				Message: "missing service.yaml",
			})
			continue
		}

		// REQ-F-025: 调用 config.LoadService() 解析并经单一真相源 ValidateServiceInDir 强校验
		cfg, err := config.LoadService(configPath)
		if err == nil {
			err = config.ValidateServiceInDir(cfg, svcName)
		}
		if err != nil {
			result.Errors = append(result.Errors, DiscoveryError{
				Path:    configPath,
				Message: err.Error(),
			})
			// N-04-1 修复：记录配置损坏的 ServiceEntry（Config=nil, ParseError 非空），
			// 使 API/WebUI 可展示服务"配置错误"状态，与 ExtensionEntry/SystemEntry 对齐。
			result.Services[svcName] = &ServiceEntry{
				Name:       svcName,
				ConfigPath: configPath,
				EnvPath:    filepath.Join(svcDir, "env.yaml"),
				ParseError: err.Error(),
				Extensions: make(map[string]*ExtensionEntry),
			}
			continue
		}

		svcEntry := &ServiceEntry{
			Name:       svcName,
			ConfigPath: configPath,
			Config:     cfg,
			Extensions: make(map[string]*ExtensionEntry),
		}

		// REQ-F-025: 检查 env.yaml 是否存在，区分 ENOENT 与真实读取错误（A-06-2）
		envPath := filepath.Join(svcDir, "env.yaml")
		if content, rerr := os.ReadFile(envPath); rerr == nil {
			svcEntry.EnvPath = envPath
			svcEntry.EnvContent = content
		} else if !os.IsNotExist(rerr) {
			svcEntry.EnvPath = envPath
			result.Errors = append(result.Errors, DiscoveryError{
				Path:    envPath,
				Message: fmt.Sprintf("read env.yaml failed: %v", rerr),
			})
		}

		// REQ-F-025: 服务级扩展发现
		d.discoverServiceExtensions(svcEntry, result)

		result.Services[svcName] = svcEntry
	}
}

// discoverGlobalExtensions 全局扩展发现
// REQ-F-025: 扫描 baseDir/extensions/ 目录，每个子目录对应一个全局扩展，必须包含 meta.yaml
func (d *Discovery) discoverGlobalExtensions(result *DiscoveryResult) {
	for _, configuredDir := range d.extensionDirs {
		if configuredDir == "" {
			continue
		}
		extDir := config.ResolvePath(d.baseDir, configuredDir)
		d.discoverGlobalExtensionsDir(extDir, result)
	}
}

func (d *Discovery) discoverGlobalExtensionsDir(extDir string, result *DiscoveryResult) {
	entries, err := os.ReadDir(extDir)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		result.Errors = append(result.Errors, DiscoveryError{
			Path:    extDir,
			Message: err.Error(),
		})
		return
	}

	for _, entry := range entries {
		if _, ok := d.resolveEntryDir(extDir, entry, result); !ok {
			continue
		}

		extName := entry.Name()
		// 跳过删除扩展时生成的备份目录（<name>.bak.<timestamp>）与点前缀隐藏/staging 目录（E-04 / A-08-4，对齐 systems）
		if isBackupDir(extName) || strings.HasPrefix(extName, ".") {
			continue
		}
		extSubDir := filepath.Join(extDir, extName)
		// REQ-F-025 / A-08-001: 子目录中必须包含 meta.yaml（兼容 meta.yml）
		metaPath, ok := config.ResolveExtensionMetaPath(extSubDir)
		if !ok {
			result.Errors = append(result.Errors, DiscoveryError{
				Path:    extSubDir,
				Message: "missing meta.yaml",
			})
			continue
		}
		if prev, dup := result.GlobalExts[extName]; dup && prev != nil && prev.ConfigPath != metaPath {
			slog.Warn("duplicate global extension name across extension_dirs, later entry overrides earlier",
				"extension", extName, "previous", prev.ConfigPath, "current", metaPath)
		}

		meta, err := config.LoadExtension(metaPath)
		if err == nil && meta.Name != "" && meta.Name != extName {
			// K-01-1 裁决 3A：meta.yaml name 与目录名强校验一致（对齐 system.yaml）
			err = fmt.Errorf("meta.yaml name %q does not match directory name %q", meta.Name, extName)
		}
		if err == nil {
			err = config.ValidateExtensionForScope(meta, false)
		}
		if err != nil {
			// R-06 修复：meta.yaml 解析失败时不丢弃扩展条目，保留 Entry（Meta=nil + ParseError）
			// 以便前端列表能看到该扩展并显示错误诊断，避免"扩展消失且无提示"的 UX 缺陷。
			// 同时仍记录到 DiscoveryResult.Errors 供扫描错误汇总。
			result.Errors = append(result.Errors, DiscoveryError{
				Path:    metaPath,
				Message: err.Error(),
			})
			extEntry := &ExtensionEntry{
				Name:       extName,
				ConfigPath: metaPath,
				Meta:       nil,
				ParseError: err.Error(),
			}
			// env.yaml 检查仍执行（解析失败也可能伴随 env.yaml，且不影响诊断）
			envPath := filepath.Join(extSubDir, "env.yaml")
			if _, err := os.Stat(envPath); err == nil {
				extEntry.EnvPath = envPath
			}
			result.GlobalExts[extName] = extEntry
			continue
		}

		extEntry := &ExtensionEntry{
			Name:       extName,
			ConfigPath: metaPath,
			Meta:       meta,
		}

		// REQ-F-025: 检查 env.yaml 是否存在，区分 ENOENT 与真实读取错误（A-06-2）
		envPath := filepath.Join(extSubDir, "env.yaml")
		if content, rerr := os.ReadFile(envPath); rerr == nil {
			extEntry.EnvPath = envPath
			extEntry.EnvContent = content
		} else if !os.IsNotExist(rerr) {
			extEntry.EnvPath = envPath
			result.Errors = append(result.Errors, DiscoveryError{
				Path:    envPath,
				Message: fmt.Sprintf("read env.yaml failed: %v", rerr),
			})
		}

		result.GlobalExts[extName] = extEntry
	}
}

// discoverRuntimes 运行时发现
// REQ-F-025: 扫描 baseDir/runtimes/ 目录，每个合法的直接子项视为运行时二进制
//
// 严格过滤（运行时优化方案 §3.3）：只有同时满足以下条件的顶层直接子项才被注册：
//   - 普通文件或指向普通文件的有效 symlink（目录/目录 symlink/悬空 symlink 等拒绝）；
//   - 具有执行位；
//   - Linux ELF 可执行文件或合法 shebang 脚本（经 config.ClassifyRuntimeFile 判定）；
//   - 非点前缀文件（.supd-tmp-*、.DS_Store 等临时/隐藏文件不参与）。
//
// WASM、shared object、普通数据文件等既不注册也不产生 WARN（至多 DEBUG），
// 从而避免误注册与误报运行时不可用警告。
func (d *Discovery) discoverRuntimes(result *DiscoveryResult) {
	runtimesDir := filepath.Join(d.baseDir, "runtimes")

	entries, err := os.ReadDir(runtimesDir)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		result.Errors = append(result.Errors, DiscoveryError{
			Path:    runtimesDir,
			Message: err.Error(),
		})
		return
	}

	for _, entry := range entries {
		// 目录不注册；点前缀文件（隐藏/临时文件）不注册
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}

		rtPath := filepath.Join(runtimesDir, entry.Name())
		// 严格分类：仅普通可执行文件 / ELF / 合法 shebang 才注册
		if err := config.ClassifyRuntimeFile(rtPath); err != nil {
			// 无效候选（wasm/.so/文本/不可执行等）静默跳过，不产生 WARN
			continue
		}

		result.Runtimes[entry.Name()] = rtPath
	}
}

// discoverServiceExtensions 服务级扩展发现
// REQ-F-025: 在服务目录的 extensions/ 子目录下扫描，每个子目录对应一个服务级扩展，必须包含 meta.yaml
func (d *Discovery) discoverServiceExtensions(svcEntry *ServiceEntry, result *DiscoveryResult) {
	svcExtDir := filepath.Join(filepath.Dir(svcEntry.ConfigPath), "extensions")

	entries, err := os.ReadDir(svcExtDir)
	if err != nil {
		// extensions/ 子目录不存在是正常的，不是错误
		if os.IsNotExist(err) {
			return
		}
		result.Errors = append(result.Errors, DiscoveryError{
			Path:    svcExtDir,
			Message: err.Error(),
		})
		return
	}

	for _, entry := range entries {
		if _, ok := d.resolveEntryDir(svcExtDir, entry, result); !ok {
			continue
		}

		extName := entry.Name()
		// 跳过删除扩展时生成的备份目录（<name>.bak.<timestamp>）与点前缀隐藏/staging 目录（E-04 / A-08-4，对齐 systems）
		if isBackupDir(extName) || strings.HasPrefix(extName, ".") {
			continue
		}
		extSubDir := filepath.Join(svcExtDir, extName)
		metaPath, ok := config.ResolveExtensionMetaPath(extSubDir)
		// REQ-F-025 / A-08-001: 必须包含 meta.yaml（兼容 meta.yml）
		if !ok {
			result.Errors = append(result.Errors, DiscoveryError{
				Path:    extSubDir,
				Message: "missing meta.yaml",
			})
			continue
		}

		meta, err := config.LoadExtension(metaPath)
		if err == nil && meta.Name != "" && meta.Name != extName {
			// K-01-1 裁决 3A：meta.yaml name 与目录名强校验一致（对齐 system.yaml）
			err = fmt.Errorf("meta.yaml name %q does not match directory name %q", meta.Name, extName)
		}
		if err == nil {
			err = config.ValidateExtensionForScope(meta, true)
		}
		if err != nil {
			// R-06 修复：同全局扩展，meta.yaml 解析失败时保留 Entry 供前端诊断
			result.Errors = append(result.Errors, DiscoveryError{
				Path:    metaPath,
				Message: err.Error(),
			})
			extEntry := &ExtensionEntry{
				Name:        extName,
				ConfigPath:  metaPath,
				Meta:        nil,
				ParseError:  err.Error(),
				ServiceName: svcEntry.Name,
			}
			envPath := filepath.Join(extSubDir, "env.yaml")
			if _, err := os.Stat(envPath); err == nil {
				extEntry.EnvPath = envPath
			}
			svcEntry.Extensions[extName] = extEntry
			continue
		}

		extEntry := &ExtensionEntry{
			Name:        extName,
			ConfigPath:  metaPath,
			Meta:        meta,
			ServiceName: svcEntry.Name,
		}

		// REQ-F-025: 检查 env.yaml 是否存在，区分 ENOENT 与真实读取错误（A-06-2）
		envPath := filepath.Join(extSubDir, "env.yaml")
		if content, rerr := os.ReadFile(envPath); rerr == nil {
			extEntry.EnvPath = envPath
			extEntry.EnvContent = content
		} else if !os.IsNotExist(rerr) {
			extEntry.EnvPath = envPath
			result.Errors = append(result.Errors, DiscoveryError{
				Path:    envPath,
				Message: fmt.Sprintf("read env.yaml failed: %v", rerr),
			})
		}

		svcEntry.Extensions[extName] = extEntry
	}
}
