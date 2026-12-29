package api

import (
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"go.yaml.in/yaml/v4"

	"github.com/supdorg/supd/internal/archive"
	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/watch"
)

const maxRootFSUploadBytes int64 = 1024 << 20 // 1GB 虚拟系统压缩包流式上传上限

var validSystemNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// VirtualSystemItem 虚拟系统 API 响应条目（仅元数据与生命周期，不暴露命令执行接口）。
type VirtualSystemItem struct {
	Name                string            `json:"name"`
	Description         string            `json:"description"`
	OSID                string            `json:"os_id,omitempty"`
	OSName              string            `json:"os_name,omitempty"`
	ReadOnly            bool              `json:"readonly"`
	InheritHostNetFiles bool              `json:"inherit_host_net_files"`
	TmpfsSizeMB         int               `json:"tmpfs_size_mb"`
	Env                 map[string]string `json:"env"`
	Mounts              []string          `json:"mounts"`
	BoundServices       []string          `json:"bound_services"`
	OrphanCount         int               `json:"orphan_count,omitempty"`
	DiskUsageBytes      int64             `json:"disk_usage_bytes"`
	ParseError          string            `json:"parse_error,omitempty"`
}

// UpdateVirtualSystemRequest 更新 system.yaml 的请求体。
type UpdateVirtualSystemRequest struct {
	Description         string            `json:"description"`
	ReadOnly            bool              `json:"readonly"`
	InheritHostNetFiles *bool             `json:"inherit_host_net_files,omitempty"`
	TmpfsSizeMB         int               `json:"tmpfs_size_mb,omitempty"`
	Env                 map[string]string `json:"env"`
	Mounts              []string          `json:"mounts"`
}

// CloneVirtualSystemRequest 克隆虚拟系统的请求体。
type CloneVirtualSystemRequest struct {
	TargetName  string `json:"target_name"`
	Description string `json:"description,omitempty"`
}

// VirtualSystemProvider 虚拟系统管理接口。
type VirtualSystemProvider interface {
	ListSystems() []VirtualSystemItem
	GetSystem(name string) (*VirtualSystemItem, error)
	UpdateSystem(name string, req UpdateVirtualSystemRequest) (*VirtualSystemItem, error)
	CloneSystem(srcName string, req CloneVirtualSystemRequest) (*VirtualSystemItem, error)
	ImportSystem(name, description, filename string, r io.Reader) (*VirtualSystemItem, error)
	DeleteSystem(name string, force bool) error
}

// CoreVirtualSystemProvider 基于本地工作目录 systems/ 的虚拟系统管理实现。
type CoreVirtualSystemProvider struct {
	BaseDir   string
	Discovery *watch.DiscoveryResult
	mu        sync.RWMutex

	// G-06-001 修复：磁盘占用缓存（60s TTL），避免持 RLock 遍历 rootfs/
	sizeMu    sync.Mutex
	sizeCache map[string]cachedDirSize

	// v0.3.0 孤儿治理联动：删除虚拟系统前清扫残留孤儿 + 卡片透出关联孤儿数
	OnBeforeSystemDelete func(systemName string)
	GetOrphanCounts      func() map[string]int

	// Phase 1B（M-b）：统一经 ServiceRuntime 读写 Systems 快照并与 applyReload 串行化
	Runtime           *core.ServiceRuntime
	ReloadMu          *sync.Mutex
	OnUpdateDiscovery func(d *watch.DiscoveryResult)
}

func (p *CoreVirtualSystemProvider) currentDiscoveryLocked() *watch.DiscoveryResult {
	if p.Runtime != nil {
		if snap := p.Runtime.Snapshot(); snap != nil && snap.Discovery != nil {
			return snap.Discovery
		}
	}
	return p.Discovery
}

func (p *CoreVirtualSystemProvider) mutateSystems(fn func(cur map[string]*watch.SystemEntry) map[string]*watch.SystemEntry) {
	if p.Runtime != nil {
		if p.ReloadMu != nil {
			p.ReloadMu.Lock()
			defer p.ReloadMu.Unlock()
		}
		newDisc := p.Runtime.MutateSystems(fn)
		if newDisc != nil {
			p.mu.Lock()
			p.Discovery = newDisc
			p.mu.Unlock()
			if p.OnUpdateDiscovery != nil {
				p.OnUpdateDiscovery(newDisc)
			}
		}
		return
	}
	p.mu.Lock()
	if p.Discovery != nil {
		p.Discovery.SetSystems(fn(p.Discovery.SystemsSnapshot()))
	}
	p.mu.Unlock()
}

type cachedDirSize struct {
	bytes     int64
	updatedAt time.Time
}

const dirSizeCacheTTL = 60 * time.Second

func (p *CoreVirtualSystemProvider) getCachedDirSize(name, rootfsPath string) int64 {
	p.sizeMu.Lock()
	if entry, ok := p.sizeCache[name]; ok && time.Since(entry.updatedAt) < dirSizeCacheTTL {
		p.sizeMu.Unlock()
		return entry.bytes
	}
	p.sizeMu.Unlock()

	sz := estimateDirSize(rootfsPath)
	p.sizeMu.Lock()
	if p.sizeCache == nil {
		p.sizeCache = make(map[string]cachedDirSize)
	}
	p.sizeCache[name] = cachedDirSize{bytes: sz, updatedAt: time.Now()}
	p.sizeMu.Unlock()
	return sz
}

func (p *CoreVirtualSystemProvider) invalidateDirSize(name string) {
	p.sizeMu.Lock()
	delete(p.sizeCache, name)
	p.sizeMu.Unlock()
}

// SetDiscovery 热重载后更新 Discovery 引用。
func (p *CoreVirtualSystemProvider) SetDiscovery(d *watch.DiscoveryResult) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Discovery = d
}

func (p *CoreVirtualSystemProvider) boundServicesMapLocked() map[string][]string {
	bound := make(map[string][]string)
	disc := p.currentDiscoveryLocked()
	if disc == nil {
		return bound
	}
	for svcName, svc := range disc.Services {
		if svc.Config != nil && svc.Config.System != "" {
			bound[svc.Config.System] = append(bound[svc.Config.System], svcName)
		}
	}
	for k := range bound {
		sort.Strings(bound[k])
	}
	return bound
}

func (p *CoreVirtualSystemProvider) buildItem(se *watch.SystemEntry, boundServices []string) VirtualSystemItem {
	if boundServices == nil {
		boundServices = []string{}
	}
	osID, osName := archive.DetectRootFSOS(se.RootFSPath)
	item := VirtualSystemItem{
		Name:                se.Name,
		OSID:                osID,
		OSName:              osName,
		InheritHostNetFiles: true,
		TmpfsSizeMB:         512,
		Env:                 map[string]string{},
		Mounts:              []string{},
		BoundServices:       boundServices,
		DiskUsageBytes:      p.getCachedDirSize(se.Name, se.RootFSPath),
		ParseError:          config.SanitizeBaseDir(p.BaseDir, se.ParseError),
	}
	if p.GetOrphanCounts != nil {
		item.OrphanCount = p.GetOrphanCounts()[se.Name]
	}
	if se.Config != nil {
		item.Description = se.Config.Description
		item.ReadOnly = se.Config.ReadOnly
		item.InheritHostNetFiles = se.Config.EffectiveInheritHostNetFiles()
		item.TmpfsSizeMB = se.Config.EffectiveTmpfsSizeMB()
		if se.Config.Env != nil {
			item.Env = se.Config.Env
		}
		if se.Config.Mounts != nil {
			item.Mounts = se.Config.Mounts
		}
	}
	return item
}

func (p *CoreVirtualSystemProvider) ListSystems() []VirtualSystemItem {
	p.mu.RLock()
	disc := p.currentDiscoveryLocked()
	systems := disc.SystemsSnapshot()
	if len(systems) == 0 {
		p.mu.RUnlock()
		return []VirtualSystemItem{}
	}
	bound := p.boundServicesMapLocked()
	names := make([]string, 0, len(systems))
	entries := make(map[string]*watch.SystemEntry, len(systems))
	for name, se := range systems {
		names = append(names, name)
		entries[name] = se
	}
	p.mu.RUnlock()

	sort.Strings(names)
	items := make([]VirtualSystemItem, 0, len(names))
	for _, name := range names {
		items = append(items, p.buildItem(entries[name], bound[name]))
	}
	return items
}

func (p *CoreVirtualSystemProvider) GetSystem(name string) (*VirtualSystemItem, error) {
	p.mu.RLock()
	disc := p.currentDiscoveryLocked()
	systems := disc.SystemsSnapshot()
	if systems == nil {
		p.mu.RUnlock()
		return nil, errors.NewServiceError(errors.ErrSystemNotFound, fmt.Sprintf("virtual system %q not found", name))
	}
	se, ok := systems[name]
	if !ok {
		p.mu.RUnlock()
		return nil, errors.NewServiceError(errors.ErrSystemNotFound, fmt.Sprintf("virtual system %q not found", name))
	}
	bound := p.boundServicesMapLocked()
	p.mu.RUnlock()

	item := p.buildItem(se, bound[name])
	return &item, nil
}

func (p *CoreVirtualSystemProvider) UpdateSystem(name string, req UpdateVirtualSystemRequest) (*VirtualSystemItem, error) {
	if !validSystemNameRe.MatchString(name) {
		return nil, errors.NewServiceError(errors.ErrInvalidRequest, fmt.Sprintf("invalid system name %q", name))
	}
	sysDir := filepath.Join(p.BaseDir, "systems", name)
	if info, err := os.Stat(sysDir); err != nil || !info.IsDir() {
		return nil, errors.NewServiceError(errors.ErrSystemNotFound, fmt.Sprintf("virtual system %q not found", name))
	}

	sc := &config.SystemConfig{
		Name:                name,
		Description:         req.Description,
		ReadOnly:            req.ReadOnly,
		InheritHostNetFiles: req.InheritHostNetFiles,
		TmpfsSizeMB:         req.TmpfsSizeMB,
		Env:                 req.Env,
		Mounts:              req.Mounts,
	}
	if err := config.ValidateSystem(sc, name); err != nil {
		return nil, errors.NewServiceError(errors.ErrInvalidRequest, err.Error())
	}
	if err := config.ValidateRootFSSymlink(filepath.Join(sysDir, "rootfs")); err != nil {
		return nil, errors.NewServiceError(errors.ErrInvalidRequest, p.sanitizeSystemErr(err))
	}

	data, err := yaml.Marshal(sc)
	if err != nil {
		return nil, errors.NewServiceError(errors.ErrInternal, fmt.Sprintf("marshal system.yaml: %v", err))
	}

	cfgPath := filepath.Join(sysDir, "system.yaml")
	if err := atomicWriteFile(cfgPath, data, 0644); err != nil {
		return nil, errors.NewServiceError(errors.ErrInternal, fmt.Sprintf("write system.yaml: %v", err))
	}
	// 并发安全：经 mutateSystems（COW + 与 applyReload 串行）更新快照
	p.mutateSystems(func(curSystems map[string]*watch.SystemEntry) map[string]*watch.SystemEntry {
		nextSystems := make(map[string]*watch.SystemEntry, len(curSystems)+1)
		for k, v := range curSystems {
			nextSystems[k] = v
		}
		nextSystems[name] = &watch.SystemEntry{
			Name:       name,
			ConfigPath: cfgPath,
			RootFSPath: filepath.Join(sysDir, "rootfs"),
			Config:     sc,
		}
		return nextSystems
	})
	p.mu.RLock()
	bound := p.boundServicesMapLocked()
	item := p.buildItem(&watch.SystemEntry{
		Name:       name,
		ConfigPath: cfgPath,
		RootFSPath: filepath.Join(sysDir, "rootfs"),
		Config:     sc,
	}, bound[name])
	p.mu.RUnlock()

	return &item, nil
}

func (p *CoreVirtualSystemProvider) CloneSystem(srcName string, req CloneVirtualSystemRequest) (*VirtualSystemItem, error) {
	dstName := req.TargetName
	if !validSystemNameRe.MatchString(srcName) || !validSystemNameRe.MatchString(dstName) {
		return nil, errors.NewServiceError(errors.ErrInvalidRequest, "invalid system name, must match ^[a-z][a-z0-9-]*$")
	}
	if srcName == dstName {
		return nil, errors.NewServiceError(errors.ErrInvalidRequest, "target_name must differ from source name")
	}

	srcDir := filepath.Join(p.BaseDir, "systems", srcName)
	dstDir := filepath.Join(p.BaseDir, "systems", dstName)
	if info, err := os.Stat(srcDir); err != nil || !info.IsDir() {
		return nil, errors.NewServiceError(errors.ErrSystemNotFound, fmt.Sprintf("virtual system %q not found", srcName))
	}
	if _, err := os.Stat(dstDir); err == nil {
		return nil, errors.NewServiceError(errors.ErrSystemExists, fmt.Sprintf("virtual system %q already exists", dstName))
	}

	srcCfg, err := config.LoadSystem(filepath.Join(srcDir, "system.yaml"), srcName)
	if err != nil {
		return nil, errors.NewServiceError(errors.ErrInvalidRequest, fmt.Sprintf("source system config invalid: %v", err))
	}

	// A-11-01：克隆前先校验源 rootfs 软链安全性，再拷贝至 staging 目录并原子重命名，消除 fsnotify 暴露窗与无效 I/O
	if err := config.ValidateRootFSSymlink(filepath.Join(srcDir, "rootfs")); err != nil {
		return nil, errors.NewServiceError(errors.ErrInvalidRequest, p.sanitizeSystemErr(err))
	}

	systemsRoot := filepath.Join(p.BaseDir, "systems")
	stagingDir, err := os.MkdirTemp(systemsRoot, ".staging-clone-*")
	if err != nil {
		return nil, errors.NewServiceError(errors.ErrInternal, fmt.Sprintf("create clone staging dir failed: %v", err))
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(stagingDir)
		}
	}()

	if err := CopySystemDir(srcDir, stagingDir); err != nil {
		return nil, errors.NewServiceError(errors.ErrInternal, fmt.Sprintf("clone system failed: %v", err))
	}
	if err := config.ValidateRootFSSymlink(filepath.Join(stagingDir, "rootfs")); err != nil {
		return nil, errors.NewServiceError(errors.ErrInvalidRequest, p.sanitizeSystemErr(err, [2]string{stagingDir, "<staging>"}))
	}

	dstCfg := *srcCfg
	dstCfg.Name = dstName
	if req.Description != "" {
		dstCfg.Description = req.Description
	}
	data, err := yaml.Marshal(&dstCfg)
	if err != nil {
		return nil, errors.NewServiceError(errors.ErrInternal, fmt.Sprintf("marshal cloned system.yaml: %v", err))
	}
	stagingCfgPath := filepath.Join(stagingDir, "system.yaml")
	if err := atomicWriteFile(stagingCfgPath, data, 0644); err != nil {
		return nil, errors.NewServiceError(errors.ErrInternal, fmt.Sprintf("write cloned system.yaml: %v", err))
	}
	// os.MkdirTemp 默认 0700，提交前显式改为 0755 以免非 root 服务/扩展无法遍历克隆目录
	if err := os.Chmod(stagingDir, 0755); err != nil {
		return nil, errors.NewServiceError(errors.ErrInternal, fmt.Sprintf("chmod cloned system dir failed: %v", err))
	}
	if err := os.Rename(stagingDir, dstDir); err != nil {
		if os.IsExist(err) {
			return nil, errors.NewServiceError(errors.ErrSystemExists, fmt.Sprintf("system %q already exists", dstName))
		}
		// 悬空软链（目标不存在）os.Stat 会失败但目录项确实占用目标名，必须用 os.Lstat 判定冲突，
		// 否则误报 500 且错误信息回显服务端绝对路径。
		if _, statErr := os.Lstat(dstDir); statErr == nil {
			return nil, errors.NewServiceError(errors.ErrSystemExists, fmt.Sprintf("system %q already exists", dstName))
		}
		errMsg := p.sanitizeSystemErr(err, [2]string{stagingDir, "<staging>"}, [2]string{dstDir, "<target>"})
		return nil, errors.NewServiceError(errors.ErrInternal, fmt.Sprintf("commit cloned system failed: %s", errMsg))
	}
	committed = true
	cfgPath := filepath.Join(dstDir, "system.yaml")

	se := &watch.SystemEntry{
		Name:       dstName,
		ConfigPath: cfgPath,
		RootFSPath: filepath.Join(dstDir, "rootfs"),
		Config:     &dstCfg,
	}
	p.mutateSystems(func(curSystems map[string]*watch.SystemEntry) map[string]*watch.SystemEntry {
		nextSystems := make(map[string]*watch.SystemEntry, len(curSystems)+1)
		for k, v := range curSystems {
			nextSystems[k] = v
		}
		nextSystems[dstName] = se
		return nextSystems
	})
	p.invalidateDirSize(dstName)

	item := p.buildItem(se, []string{})
	return &item, nil
}

func (p *CoreVirtualSystemProvider) ImportSystem(name, description, filename string, r io.Reader) (*VirtualSystemItem, error) {
	if !validSystemNameRe.MatchString(name) {
		return nil, errors.NewServiceError(errors.ErrInvalidRequest, fmt.Sprintf("invalid system name %q, must match ^[a-z][a-z0-9-]*$", name))
	}
	ext := detectArchiveExt(filename)
	tmpFile, err := os.CreateTemp("", "supd-rootfs-*"+ext)
	if err != nil {
		return nil, errors.NewServiceError(errors.ErrInternal, fmt.Sprintf("create temp archive: %v", err))
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	if _, err := io.Copy(tmpFile, r); err != nil {
		_ = tmpFile.Close()
		var maxErr *http.MaxBytesError
		if stderrors.As(err, &maxErr) {
			return nil, errors.NewServiceError(errors.ErrFileTooLarge, "uploaded archive exceeds size limit")
		}
		return nil, errors.NewServiceError(errors.ErrInvalidRequest, fmt.Sprintf("read uploaded archive: %v", err))
	}
	if err := tmpFile.Close(); err != nil {
		return nil, errors.NewServiceError(errors.ErrInternal, fmt.Sprintf("close temp archive: %v", err))
	}
	return p.importSystemFromArchiveFile(name, description, tmpPath)
}

// sanitizeSystemErr 脱敏对外错误消息中的临时/staging 绝对与物理路径及宿主机 BaseDir 前缀。
// 所有替换项（原值、Abs、EvalSymlinks）按模式长度降序替换，避免短相对路径先破坏完整绝对路径前缀。
func (p *CoreVirtualSystemProvider) sanitizeSystemErr(err error, replacements ...[2]string) string {
	if err == nil {
		return ""
	}
	type repItem struct {
		pattern     string
		placeholder string
	}
	seen := make(map[string]struct{}, len(replacements)*3)
	items := make([]repItem, 0, len(replacements)*3)
	add := func(pat, placeholder string) {
		clean := filepath.Clean(pat)
		if clean == "" || clean == "/" || clean == "." {
			return
		}
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		items = append(items, repItem{pattern: clean, placeholder: placeholder})
	}
	for _, pair := range replacements {
		if pair[0] == "" {
			continue
		}
		add(pair[0], pair[1])
		if absPat, aerr := filepath.Abs(pair[0]); aerr == nil {
			add(absPat, pair[1])
			if realPat, rerr := filepath.EvalSymlinks(absPat); rerr == nil {
				add(realPat, pair[1])
			}
		} else if realPat, rerr := filepath.EvalSymlinks(pair[0]); rerr == nil {
			add(realPat, pair[1])
		}
	}
	sort.Slice(items, func(i, j int) bool {
		return len(items[i].pattern) > len(items[j].pattern)
	})
	msg := err.Error()
	for _, item := range items {
		msg = strings.ReplaceAll(msg, item.pattern, item.placeholder)
	}
	return config.SanitizeBaseDir(p.BaseDir, msg)
}

func detectArchiveExt(filename string) string {
	lower := strings.ToLower(filename)
	for _, candidate := range []string{".tar.gz", ".tgz", ".tar.xz", ".txz", ".tar.zst", ".tzst", ".tar"} {
		if strings.HasSuffix(lower, candidate) {
			return candidate
		}
	}
	return ".tar.gz"
}

func (p *CoreVirtualSystemProvider) importSystemFromArchiveFile(name, description, tmpPath string) (*VirtualSystemItem, error) {
	if !validSystemNameRe.MatchString(name) {
		return nil, errors.NewServiceError(errors.ErrInvalidRequest, fmt.Sprintf("invalid system name %q, must match ^[a-z][a-z0-9-]*$", name))
	}
	sysDir := filepath.Join(p.BaseDir, "systems", name)
	rootfsDir := filepath.Join(sysDir, "rootfs")
	// H-06-01: 创建目录与解压前先校验目标 rootfs 祖先路径安全性，与 CLI runSysImport 对齐，
	// 防止 systems/ 被软链到核心目录禁区或断链时误向宿主机目录写入 staging 文件。
	if err := config.ValidateRootFSSymlink(rootfsDir); err != nil {
		return nil, errors.NewServiceError(errors.ErrInvalidRequest, p.sanitizeSystemErr(err))
	}
	systemsRoot := filepath.Dir(sysDir)
	if err := os.MkdirAll(systemsRoot, 0755); err != nil {
		return nil, errors.NewServiceError(errors.ErrInternal, "prepare systems directory failed")
	}
	if _, err := os.Stat(sysDir); err == nil {
		return nil, errors.NewServiceError(errors.ErrSystemExists, fmt.Sprintf("virtual system %q already exists", name))
	} else if !os.IsNotExist(err) {
		return nil, errors.NewServiceError(errors.ErrInternal, "check system directory failed")
	}
	// R-02-001 修复：先在隐藏 staging 目录完成解压与 system.yaml 写入，最后原子 rename 至正式目录，
	// 防止 SIGKILL/断电残留无 system.yaml 的半成品目录阻断后续重导（409）。
	stagingDir := filepath.Join(systemsRoot, fmt.Sprintf(".staging-%s-%d", name, time.Now().UnixNano()))
	stagingRootfs := filepath.Join(stagingDir, "rootfs")
	if err := os.MkdirAll(stagingRootfs, 0755); err != nil {
		_ = os.RemoveAll(stagingDir)
		return nil, errors.NewServiceError(errors.ErrInternal, "create staging rootfs directory failed")
	}
	if err := archive.ExtractRootFSArchive(tmpPath, stagingRootfs); err != nil {
		_ = os.RemoveAll(stagingDir)
		slog.Warn("extract rootfs archive failed", "system", name, "error", err)
		errMsg := p.sanitizeSystemErr(err,
			[2]string{tmpPath, "<upload>"},
			[2]string{stagingRootfs, "<rootfs>"},
			[2]string{stagingDir, "<staging>"},
		)
		return nil, errors.NewServiceError(errors.ErrInvalidRequest, fmt.Sprintf("extract rootfs archive failed: %s", errMsg))
	}

	t := true
	sc := &config.SystemConfig{
		Name:                name,
		Description:         strings.TrimSpace(description),
		ReadOnly:            false,
		InheritHostNetFiles: &t,
		Env: map[string]string{
			"PATH": "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
			"LANG": "C.UTF-8",
		},
	}
	data, err := yaml.Marshal(sc)
	if err != nil {
		_ = os.RemoveAll(stagingDir)
		return nil, errors.NewServiceError(errors.ErrInternal, fmt.Sprintf("marshal system.yaml: %v", err))
	}
	stagingCfgPath := filepath.Join(stagingDir, "system.yaml")
	if err := atomicWriteFile(stagingCfgPath, data, 0644); err != nil {
		_ = os.RemoveAll(stagingDir)
		return nil, errors.NewServiceError(errors.ErrInternal, fmt.Sprintf("write system.yaml: %v", err))
	}
	// A-11-01：在原子 rename 进入 systems/ 之前先校验 staging rootfs 软链安全性
	if err := config.ValidateRootFSSymlink(filepath.Join(stagingDir, "rootfs")); err != nil {
		_ = os.RemoveAll(stagingDir)
		return nil, errors.NewServiceError(errors.ErrInvalidRequest, p.sanitizeSystemErr(err,
			[2]string{stagingRootfs, "<rootfs>"},
			[2]string{stagingDir, "<staging>"},
		))
	}
	if err := os.Rename(stagingDir, sysDir); err != nil {
		_ = os.RemoveAll(stagingDir)
		if os.IsExist(err) {
			return nil, errors.NewServiceError(errors.ErrSystemExists, fmt.Sprintf("virtual system %q already exists", name))
		}
		// Linux 上目标目录非空时 rename 可能返回 ENOTEMPTY/EEXIST，二次检查是否已存在
		if _, statErr := os.Stat(sysDir); statErr == nil {
			return nil, errors.NewServiceError(errors.ErrSystemExists, fmt.Sprintf("virtual system %q already exists", name))
		}
		return nil, errors.NewServiceError(errors.ErrInternal, "commit virtual system directory failed")
	}
	cfgPath := filepath.Join(sysDir, "system.yaml")

	se := &watch.SystemEntry{
		Name:       name,
		ConfigPath: cfgPath,
		RootFSPath: rootfsDir,
		Config:     sc,
	}
	p.mutateSystems(func(curSystems map[string]*watch.SystemEntry) map[string]*watch.SystemEntry {
		nextSystems := make(map[string]*watch.SystemEntry, len(curSystems)+1)
		for k, v := range curSystems {
			nextSystems[k] = v
		}
		nextSystems[name] = se
		return nextSystems
	})
	p.invalidateDirSize(name)

	item := p.buildItem(se, []string{})
	return &item, nil
}

func (p *CoreVirtualSystemProvider) DeleteSystem(name string, force bool) error {
	if !validSystemNameRe.MatchString(name) {
		return errors.NewServiceError(errors.ErrInvalidRequest, fmt.Sprintf("invalid system name %q", name))
	}
	sysDir := filepath.Join(p.BaseDir, "systems", name)
	if _, err := os.Stat(sysDir); os.IsNotExist(err) {
		return errors.NewServiceError(errors.ErrSystemNotFound, fmt.Sprintf("virtual system %q not found", name))
	}

	p.mu.Lock()
	bound := p.boundServicesMapLocked()
	if !force && len(bound[name]) > 0 {
		p.mu.Unlock()
		return errors.NewServiceError(errors.ErrSystemInUse,
			fmt.Sprintf("virtual system %q is still referenced by services: %v", name, bound[name]))
	}
	p.mu.Unlock()

	if p.OnBeforeSystemDelete != nil {
		p.OnBeforeSystemDelete(name)
	}
	if err := os.RemoveAll(sysDir); err != nil {
		return errors.NewServiceError(errors.ErrInternal, fmt.Sprintf("remove virtual system %q: %v", name, err))
	}

	p.mutateSystems(func(curSystems map[string]*watch.SystemEntry) map[string]*watch.SystemEntry {
		if curSystems == nil {
			return nil
		}
		nextSystems := make(map[string]*watch.SystemEntry, len(curSystems))
		for k, v := range curSystems {
			if k != name {
				nextSystems[k] = v
			}
		}
		return nextSystems
	})
	p.invalidateDirSize(name)
	return nil
}

// CopySystemDir 递归复制虚拟系统目录，保留符号链接与文件权限（供 API clone 与 CLI clone 共用）。
func CopySystemDir(srcDir, dstDir string) error {
	return filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		mode := info.Mode()
		switch {
		case mode&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case info.IsDir():
			return os.MkdirAll(target, mode.Perm())
		case mode.IsRegular():
			return copyFileWithMode(path, target, mode.Perm())
		default:
			// 跳过特殊设备节点/管道/socket
			return nil
		}
	})
}

func copyFileWithMode(src, dst string, perm fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func estimateDirSize(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// --- HTTP Handlers ---

func (s *Server) handleListVirtualSystems(w http.ResponseWriter, r *http.Request) {
	if s.virtualSystemProvider == nil {
		respondJSON(w, http.StatusOK, map[string]any{"systems": []VirtualSystemItem{}})
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"systems": s.virtualSystemProvider.ListSystems(),
	})
}

func (s *Server) handleGetVirtualSystem(w http.ResponseWriter, r *http.Request) {
	if s.virtualSystemProvider == nil {
		respondError(w, errors.ErrSystemNotFound, "virtual system provider not configured")
		return
	}
	name := chi.URLParam(r, "name")
	item, err := s.virtualSystemProvider.GetSystem(name)
	if err != nil {
		respondProviderError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, item)
}

func (s *Server) handleUpdateVirtualSystem(w http.ResponseWriter, r *http.Request) {
	if s.virtualSystemProvider == nil {
		respondError(w, errors.ErrInternal, "virtual system provider not configured")
		return
	}
	name := chi.URLParam(r, "name")
	var req UpdateVirtualSystemRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, errors.ErrInvalidRequest, "invalid request body: "+err.Error())
		return
	}
	item, err := s.virtualSystemProvider.UpdateSystem(name, req)
	if err != nil {
		respondProviderError(w, err)
		return
	}
	s.triggerReload()
	respondJSON(w, http.StatusOK, item)
}

// handleCloneVirtualSystem 处理 POST /api/systems/{name}/clone 克隆虚拟系统（Q-01-001）。
// 前置条件：请求体为有效 CloneVirtualSystemRequest，源系统存在且无冲突。
// 副作用：复制系统目录与 system.yaml 并触发配置热重载。
func (s *Server) handleCloneVirtualSystem(w http.ResponseWriter, r *http.Request) {
	if s.virtualSystemProvider == nil {
		respondError(w, errors.ErrInternal, "virtual system provider not configured")
		return
	}
	srcName := chi.URLParam(r, "name")
	var req CloneVirtualSystemRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, errors.ErrInvalidRequest, "invalid request body: "+err.Error())
		return
	}
	item, err := s.virtualSystemProvider.CloneSystem(srcName, req)
	if err != nil {
		respondProviderError(w, err)
		return
	}
	s.triggerReload()
	respondJSON(w, http.StatusCreated, item)
}

func (s *Server) handleImportVirtualSystem(w http.ResponseWriter, r *http.Request) {
	if s.virtualSystemProvider == nil {
		respondError(w, errors.ErrInternal, "virtual system provider not configured")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRootFSUploadBytes)

	contentType := r.Header.Get("Content-Type")
	var (
		name        string
		description string
		filename    string
	)
	if strings.HasPrefix(contentType, "multipart/form-data") {
		mr, err := r.MultipartReader()
		if err != nil {
			respondError(w, errors.ErrInvalidRequest, "invalid multipart form: "+err.Error())
			return
		}
		// 支持任意字段顺序（即使 file 排在 name/description 之前）：流式落盘临时文件后统一校验导入
		name = strings.TrimSpace(r.URL.Query().Get("name"))
		description = strings.TrimSpace(r.URL.Query().Get("description"))
		// D-06-01: 使用切片追踪全部已创建临时文件并在 defer 全量清理；重复 file 分部直接 400 拒绝。
		var tmpPath string
		var tmpPaths []string
		defer func() {
			for _, tp := range tmpPaths {
				_ = os.Remove(tp)
			}
		}()

		for {
			part, err := mr.NextPart()
			if stderrors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				var maxBytesErr *http.MaxBytesError
				if stderrors.As(err, &maxBytesErr) {
					respondError(w, errors.ErrFileTooLarge, "uploaded archive exceeds maximum allowed size")
					return
				}
				respondError(w, errors.ErrInvalidRequest, "read multipart part failed: "+err.Error())
				return
			}
			switch part.FormName() {
			case "name":
				b, _ := io.ReadAll(io.LimitReader(part, 256))
				if v := strings.TrimSpace(string(b)); v != "" {
					name = v
				}
				_ = part.Close()
			case "description":
				b, _ := io.ReadAll(io.LimitReader(part, 1024))
				description = strings.TrimSpace(string(b))
				_ = part.Close()
			case "file":
				if tmpPath != "" {
					_ = part.Close()
					respondError(w, errors.ErrInvalidRequest, "multiple file parts are not allowed")
					return
				}
				filename = part.FileName()
				tmpFile, cerr := os.CreateTemp("", "supd-rootfs-*"+detectArchiveExt(filename))
				if cerr != nil {
					_ = part.Close()
					respondError(w, errors.ErrInternal, "create temp archive: "+cerr.Error())
					return
				}
				tmpPath = tmpFile.Name()
				tmpPaths = append(tmpPaths, tmpPath)
				_, copyErr := io.Copy(tmpFile, part)
				_ = part.Close()
				closeErr := tmpFile.Close()
				if copyErr != nil {
					var maxBytesErr *http.MaxBytesError
					if stderrors.As(copyErr, &maxBytesErr) {
						respondError(w, errors.ErrFileTooLarge, "uploaded archive exceeds maximum allowed size")
						return
					}
					respondError(w, errors.ErrInvalidRequest, "read uploaded archive: "+copyErr.Error())
					return
				}
				if closeErr != nil {
					respondError(w, errors.ErrInternal, "close temp archive: "+closeErr.Error())
					return
				}
			default:
				_ = part.Close()
			}
		}
		if tmpPath == "" {
			respondError(w, errors.ErrInvalidRequest, "missing file part in multipart upload")
			return
		}
		// R-03-001 修复：直接复用已落盘的 tmpPath 导入，避免在 /tmp 二次拷贝整包
		var item *VirtualSystemItem
		var impErr error
		if coreProv, ok := s.virtualSystemProvider.(*CoreVirtualSystemProvider); ok {
			item, impErr = coreProv.importSystemFromArchiveFile(name, description, tmpPath)
		} else {
			f, ferr := os.Open(tmpPath)
			if ferr != nil {
				respondError(w, errors.ErrInternal, "open temp archive: "+ferr.Error())
				return
			}
			defer f.Close()
			item, impErr = s.virtualSystemProvider.ImportSystem(name, description, filename, f)
		}
		if impErr != nil {
			respondProviderError(w, impErr)
			return
		}
		s.triggerReload()
		respondJSON(w, http.StatusCreated, item)
		return
	}

	// Raw body 上传模式
	name = strings.TrimSpace(r.URL.Query().Get("name"))
	description = strings.TrimSpace(r.URL.Query().Get("description"))
	filename = strings.TrimSpace(r.URL.Query().Get("filename"))
	if filename == "" {
		filename = "rootfs.tar.gz"
	}
	item, err := s.virtualSystemProvider.ImportSystem(name, description, filename, r.Body)
	if err != nil {
		respondProviderError(w, err)
		return
	}
	// D-07-001 修复：Raw body 上传成功后同样触发热重载
	s.triggerReload()
	respondJSON(w, http.StatusCreated, item)
}

func (s *Server) handleDeleteVirtualSystem(w http.ResponseWriter, r *http.Request) {
	if s.virtualSystemProvider == nil {
		respondError(w, errors.ErrInternal, "virtual system provider not configured")
		return
	}
	name := chi.URLParam(r, "name")
	force := r.URL.Query().Get("force") == "true"
	if err := s.virtualSystemProvider.DeleteSystem(name, force); err != nil {
		respondProviderError(w, err)
		return
	}
	s.triggerReload()
	respondJSON(w, http.StatusOK, map[string]any{"deleted": name})
}
