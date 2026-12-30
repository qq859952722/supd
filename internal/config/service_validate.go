package config

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// serviceNameRegex 服务名正则
// REQ-D-007: ^[a-z][a-z0-9-]*$
var serviceNameRegex = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// versionRegex 扩展使用三段数字版本格式；服务版本兼容 1 / 1.0 / 1.0.0 以保持向后兼容。
var versionRegex = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
var serviceVersionRegex = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,2}([a-zA-Z0-9._+-]*)?$`)

// allowedSignals 允许的自定义信号
var allowedSignals = map[string]bool{
	"HUP": true, "INT": true, "QUIT": true, "USR1": true,
	"USR2": true, "PIPE": true, "ALRM": true, "CHLD": true,
}

// forbiddenSignals 禁止使用的信号
var forbiddenSignals = map[string]bool{
	"TERM": true, "KILL": true, "STOP": true, "CONT": true,
	"SEGV": true, "ABRT": true, "BUS": true, "FPE": true, "ILL": true,
}

// validReadinessTypes 有效的 readiness 类型
// REQ-F-009: 4种类型
var validReadinessTypes = map[string]bool{
	"fd_notify": true, "tcp_check": true, "http_check": true, "script": true,
}

// validRestartPolicies 有效的重启策略
var validRestartPolicies = map[string]bool{
	"always": true, "on-failure": true, "never": true,
}

// setServiceDefaults 为服务配置填充默认值
func setServiceDefaults(sc *ServiceConfig) {
	if sc.Autostart == nil {
		t := true
		sc.Autostart = &t
	}
	if sc.Icon == "" {
		sc.Icon = "box"
	}

	if sc.Readiness != nil {
		if sc.Readiness.ExpectedStatus == 0 {
			sc.Readiness.ExpectedStatus = 200
		}
		if sc.Readiness.IntervalSeconds == 0 {
			sc.Readiness.IntervalSeconds = 1
		}
		if sc.Readiness.TimeoutSeconds == 0 {
			sc.Readiness.TimeoutSeconds = 5
		}
	}

	if sc.Stop != nil {
		if sc.Stop.GraceSeconds == 0 {
			sc.Stop.GraceSeconds = DefaultStopGraceSeconds
		}
		if sc.Stop.TimeoutSeconds == 0 {
			sc.Stop.TimeoutSeconds = DefaultStopTimeoutSeconds
		}
	}

	if sc.Logging != nil {
		if sc.Logging.Enabled == nil {
			t := true
			sc.Logging.Enabled = &t
		}
		if sc.Logging.MaxSizeMB == 0 {
			sc.Logging.MaxSizeMB = 10
		}
		if sc.Logging.MaxFiles == 0 {
			sc.Logging.MaxFiles = 5
		}
	}
}

// ValidateService 填充默认值并校验服务配置，供文件保存等内存校验路径复用。
func ValidateService(sc *ServiceConfig) error {
	setServiceDefaults(sc)
	return validateService(sc)
}

// ValidateServiceInDir 统一校验服务配置且强校验 name == dirName（S-01 收口 4 处重复校验）。
func ValidateServiceInDir(sc *ServiceConfig, dirName string) error {
	if err := ValidateService(sc); err != nil {
		return err
	}
	if dirName != "" && sc.Name != dirName {
		return fmt.Errorf("name: service name %q must match directory name %q", sc.Name, dirName)
	}
	return nil
}

// validateService 校验服务配置的合法性
func validateService(sc *ServiceConfig) error {
	// name 必填
	if sc.Name == "" {
		return fmt.Errorf("name: is required")
	}
	if !serviceNameRegex.MatchString(sc.Name) {
		return fmt.Errorf("name: invalid value %q, must match ^[a-z][a-z0-9-]*$", sc.Name)
	}
	if len(sc.Name) > 64 {
		return fmt.Errorf("name: length %d exceeds max 64 characters", len(sc.Name))
	}

	// version 必填且须符合语义版本格式（兼容 1.0 与 1.0.0，K-01-001 修复）
	if sc.Version == "" {
		return fmt.Errorf("version: is required")
	}
	if !serviceVersionRegex.MatchString(sc.Version) {
		return fmt.Errorf("version: invalid value %q, must be a valid version (e.g. 1.0.0)", sc.Version)
	}

	// command 必填，且首元素（可执行文件）非空（argv[1:] 允许空字符串，符合 POSIX 语义）
	if len(sc.Command) == 0 || strings.TrimSpace(sc.Command[0]) == "" {
		return fmt.Errorf("command: is required and command[0] must be non-empty")
	}

	// C-09 / K-01-1：service.yaml runtime 别名格式校验，提前在配置加载/校验期暴露非法别名
	if sc.Runtime != "" {
		if err := ValidateRuntimeAlias("runtime", sc.Runtime); err != nil {
			return err
		}
	}

	// system 与 runtime / readonly_host_system 校验
	if sc.System != "" {
		if !serviceNameRegex.MatchString(sc.System) {
			return fmt.Errorf("system: invalid value %q, must match ^[a-z][a-z0-9-]*$", sc.System)
		}
		if len(sc.System) > 64 {
			return fmt.Errorf("system: length %d exceeds max 64 characters", len(sc.System))
		}
		if sc.Runtime != "" {
			return fmt.Errorf("system and runtime are mutually exclusive: outer runtime %q is not visible inside virtual system %q", sc.Runtime, sc.System)
		}
		if sc.ReadOnlyHostSystem {
			return fmt.Errorf("readonly_host_system cannot be true when system %q is set (use system.yaml readonly instead)", sc.System)
		}
	} else if sc.ReadOnlyHostSystem && len(sc.Mounts) == 0 {
		// K-01-2：对齐规格 §2.16.1，readonly_host_system 仅在未配置 system 且配置 mounts 时有效
		return fmt.Errorf("readonly_host_system requires at least one mount when system is not set")
	}

	// mounts 校验（格式、目标禁区、同文件去重）
	if len(sc.Mounts) > 0 {
		if _, err := ValidateMountList("mounts", sc.Mounts); err != nil {
			return err
		}
	}

	// workdir 校验：允许相对路径，相对路径在 core.ResolveWorkdir 中基于服务根目录解析为绝对路径。
	// 不再强制绝对路径——相对路径便于服务配置迁移（service.yaml 整目录复制后无需改 workdir）。
	// 此前强制绝对路径的校验已移除，仅保留隐式非空语义（空 workdir 由 ResolveWorkdir 兜底为服务根目录）。

	// K-01-001 修复：depends_on 自引用检测（规格 §2.1.2: 服务 A 的 depends_on 包含 A 自己，视为循环依赖）
	// 提前在配置解析阶段拦截，避免依赖图构建时才发现
	for _, dep := range sc.DependsOn {
		if dep == sc.Name {
			return fmt.Errorf("depends_on: self-reference detected (service %q depends on itself)", sc.Name)
		}
	}

	// 空间防爆盘与孤儿策略校验（规格 v1.7）
	if sc.MaxDirSizeMB < 0 {
		return fmt.Errorf("max_dir_size_mb: must be non-negative, got %d", sc.MaxDirSizeMB)
	}
	if sc.OnDiskExceeded != "" && sc.OnDiskExceeded != "alert" && sc.OnDiskExceeded != "stop" {
		return fmt.Errorf("on_disk_exceeded: invalid value %q, must be one of: alert, stop", sc.OnDiskExceeded)
	}
	if sc.OrphanPolicy != "" && sc.OrphanPolicy != "inherit" && sc.OrphanPolicy != "ignore" {
		return fmt.Errorf("orphan_policy: invalid value %q, must be one of: inherit, ignore", sc.OrphanPolicy)
	}

	// readiness 校验
	if sc.Readiness != nil {
		if err := validateReadiness(sc.Readiness); err != nil {
			return err
		}
	}

	// restart 校验
	if sc.Restart != nil {
		if err := validateRestart(sc.Restart); err != nil {
			return err
		}
	}

	// stop 校验
	if sc.Stop != nil {
		if err := validateStop(sc.Stop); err != nil {
			return err
		}
	}

	// logging 校验
	if sc.Logging != nil {
		if err := validateLogging(sc.Logging); err != nil {
			return err
		}
	}

	// signals 校验
	if sc.Signals != nil {
		if err := validateSignals(sc.Signals); err != nil {
			return err
		}
	}

	// package 校验
	if sc.Package != nil {
		if err := validatePackage(sc.Package); err != nil {
			return err
		}
	}

	// 身份字段互斥校验：user（User 模式）与 uid（UID 模式）不能同时指定
	// §2.2.13: User 模式通过用户名查找，UID 模式直接用数字，同时指定会产生歧义
	if sc.User != "" && !isValidUserOrGroupName(sc.User) {
		return fmt.Errorf("user: invalid characters in %q", sc.User)
	}
	if sc.Group != "" && !isValidUserOrGroupName(sc.Group) {
		return fmt.Errorf("group: invalid characters in %q", sc.Group)
	}
	if sc.User != "" && sc.UID != 0 {
		return fmt.Errorf("user and uid are mutually exclusive: specify either user (by name) or uid (by number), not both")
	}
	// A-13-5 修复：group 仅在 User 模式下有意义，单独指定 group 而未指定 user 会被静默忽略
	if sc.Group != "" && sc.User == "" {
		return fmt.Errorf("group requires user to be specified")
	}

	// UID 模式数值校验：uid > 0（0=未设置），gid >= 0（0=等于 uid），groups 元素 > 0
	// A-13-1 修复：增加上界校验 <= math.MaxUint32-1 (0xfffffffe)，防止 2^32 截断为 root(0)。
	// K-01-1 修复：gid/groups 仅在 uid>0 时有效且不可与 user 混用。
	const maxUIDGID = 0xfffffffe
	if sc.UID < 0 {
		return fmt.Errorf("uid: must be positive, got %d", sc.UID)
	}
	if sc.UID > maxUIDGID {
		return fmt.Errorf("uid: must be <= %d, got %d", maxUIDGID, sc.UID)
	}
	if sc.GID < 0 {
		return fmt.Errorf("gid: must be non-negative, got %d (0 means = uid)", sc.GID)
	}
	if sc.GID > maxUIDGID {
		return fmt.Errorf("gid: must be <= %d, got %d", maxUIDGID, sc.GID)
	}
	for i, g := range sc.Groups {
		if g <= 0 {
			return fmt.Errorf("groups[%d]: must be positive, got %d", i, g)
		}
		if g > maxUIDGID {
			return fmt.Errorf("groups[%d]: must be <= %d, got %d", i, maxUIDGID, g)
		}
	}
	if (sc.GID > 0 || len(sc.Groups) > 0) && sc.UID == 0 {
		return fmt.Errorf("gid/groups require uid to be specified")
	}

	return nil
}

func validateReadiness(r *ReadinessConfig) error {
	if !validReadinessTypes[r.Type] {
		return fmt.Errorf("readiness.type: invalid value %q, must be one of: fd_notify, tcp_check, http_check, script", r.Type)
	}

	switch r.Type {
	case "fd_notify":
		// A-11-1 修复：运行时固定使用 ExtraFiles[0]（fd=3，规格 §2.16.3），仅允许 0（默认）或 3。
		if r.Fd != 0 && r.Fd != 3 {
			return fmt.Errorf("readiness.fd: only 0 (default) or 3 is supported for fd_notify type, got %d", r.Fd)
		}
	case "tcp_check":
		if r.Port <= 0 || r.Port > 65535 {
			return fmt.Errorf("readiness.port: required and must be in range 1..65535 for tcp_check type, got %d", r.Port)
		}
	case "http_check":
		if r.URL == "" {
			return fmt.Errorf("readiness.url: required for http_check type")
		}
		// K-01-001 修复：校验 http_check URL scheme 仅允许 http/https
		u, err := url.Parse(r.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("readiness.url: must be a valid http:// or https:// URL, got %q", r.URL)
		}
		if r.ExpectedStatus != 0 && (r.ExpectedStatus < 100 || r.ExpectedStatus > 599) {
			return fmt.Errorf("readiness.expected_status: must be in range 100..599, got %d", r.ExpectedStatus)
		}
	case "script":
		if len(r.Check) == 0 || strings.TrimSpace(r.Check[0]) == "" {
			return fmt.Errorf("readiness.check: required for script type and command[0] must not be empty")
		}
		// K-01-002 说明：readiness script 的 Check 是命令数组（如 ["bash", "script.sh"]），
		// 由 ProcessManager 通过 exec.Command 直接执行（不经 shell），
		// 因此 Check[0] 中的 ".." 不会被 shell 展开，无路径穿越风险。
		// 若 Check[0] 为相对路径（如 "./script.sh"），exec 会以服务工作目录为 CWD 解析，
		// 仍受 baseDir 边界约束（服务工作目录在 baseDir 内）。
	}

	if r.IntervalSeconds <= 0 {
		return fmt.Errorf("readiness.interval_seconds: must be positive, got %d", r.IntervalSeconds)
	}
	if r.TimeoutSeconds <= 0 {
		return fmt.Errorf("readiness.timeout_seconds: must be positive, got %d", r.TimeoutSeconds)
	}

	return nil
}

func validateRestart(r *RestartConfig) error {
	// K-01-4 修复：允许 restart 块仅覆盖部分字段（policy 为空时继承全局默认策略）
	if r.Policy != "" && !validRestartPolicies[r.Policy] {
		return fmt.Errorf("restart.policy: invalid value %q, must be one of: always, on-failure, never", r.Policy)
	}
	// A-02-2 修复：显式配置 backoff_ms / max_backoff_ms 时必须 >= 1，杜绝零延迟重启风暴
	if r.BackoffMs != nil && *r.BackoffMs <= 0 {
		return fmt.Errorf("restart.backoff_ms: must be positive (>= 1), got %d", *r.BackoffMs)
	}
	if r.MaxBackoffMs != nil && *r.MaxBackoffMs <= 0 {
		return fmt.Errorf("restart.max_backoff_ms: must be positive (>= 1), got %d", *r.MaxBackoffMs)
	}
	if r.BackoffMs != nil && r.MaxBackoffMs != nil && *r.MaxBackoffMs < *r.BackoffMs {
		return fmt.Errorf("restart.max_backoff_ms (%d) must be >= backoff_ms (%d)", *r.MaxBackoffMs, *r.BackoffMs)
	}
	if r.Multiplier != nil && *r.Multiplier < 1 {
		return fmt.Errorf("restart.multiplier: must be >= 1, got %d", *r.Multiplier)
	}
	if r.MaxRetries != nil && *r.MaxRetries < 0 {
		return fmt.Errorf("restart.max_retries: must be non-negative, got %d", *r.MaxRetries)
	}
	if r.ResetAfterSeconds != nil && *r.ResetAfterSeconds < 0 {
		return fmt.Errorf("restart.reset_after_seconds: must be non-negative, got %d", *r.ResetAfterSeconds)
	}
	return nil
}

func validateStop(s *StopConfig) error {
	if s.GraceSeconds <= 0 {
		return fmt.Errorf("stop.grace_seconds: must be positive, got %d", s.GraceSeconds)
	}
	if s.TimeoutSeconds <= 0 {
		return fmt.Errorf("stop.timeout_seconds: must be positive, got %d", s.TimeoutSeconds)
	}
	if s.TimeoutSeconds < s.GraceSeconds {
		return fmt.Errorf("stop.timeout_seconds (%d) must be >= grace_seconds (%d)", s.TimeoutSeconds, s.GraceSeconds)
	}
	return nil
}

func validateLogging(l *LoggingConfig) error {
	if l.MaxSizeMB <= 0 {
		return fmt.Errorf("logging.max_size_mb: must be positive, got %d", l.MaxSizeMB)
	}
	if l.MaxFiles <= 0 {
		return fmt.Errorf("logging.max_files: must be positive, got %d", l.MaxFiles)
	}
	return nil
}

func validateSignals(s *SignalsConfig) error {
	fields := []struct {
		name  string
		value string
	}{
		{"reload", s.Reload},
		{"rotate_logs", s.RotateLogs},
		{"graceful_quit", s.GracefulQuit},
	}
	for _, f := range fields {
		if f.value == "" {
			continue
		}
		sig := strings.ToUpper(f.value)
		if forbiddenSignals[sig] {
			return fmt.Errorf("signals.%s: forbidden signal %q", f.name, f.value)
		}
		if !allowedSignals[sig] {
			return fmt.Errorf("signals.%s: invalid signal %q, allowed: HUP, INT, QUIT, USR1, USR2, PIPE, ALRM, CHLD", f.name, f.value)
		}
	}
	return nil
}

func validatePackage(p *PackageConfig) error {
	if p.Default != "" && p.Default != "include" && p.Default != "exclude" {
		return fmt.Errorf("package.default: invalid value %q, must be include or exclude", p.Default)
	}
	return nil
}
