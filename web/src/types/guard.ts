// 容器孤儿进程治理与低唤醒目录空间防爆盘类型定义（v0.3.0）

export interface OrphanGuardConfig {
  mode: 'auto' | 'enabled' | 'disabled'
  scan_interval_seconds: number
  confirm_seconds: number
  cleanup_on_service_stop: boolean
  auto_action: 'observe' | 'reap_residual' | 'reap_all'
  grace_period_seconds: number
  kill_timeout_seconds: number
  notify_on_action: boolean
  max_memory_mb: number
  max_lifetime_minutes: number
  max_orphan_count: number
  ignore_commands: string[]
}

export interface StorageGuardConfig {
  enabled: boolean
  disk_warn_percent: number
  disk_critical_percent: number
  write_trigger_mb: number
  min_rescan_minutes: number
  default_service_quota_mb: number
}

export interface RuntimeEnvInfo {
  in_container: boolean
  runtime: string
  signals: string[]
  pid: number
  is_pid1: boolean
  subreaper_enabled: boolean
  has_cap_sys_ptrace: boolean
  has_cap_sys_admin: boolean
  cgroup_version: number
  shm_size_mb: number
  shm_low_warning: boolean
  container_mem_limit_mb?: number
  container_mem_used_mb?: number
  host_mem_total_mb?: number
  host_mem_used_mb?: number
}

export interface OrphanChildProcess {
  pid: number
  ppid: number
  pgid: number
  start_time_ticks: number
  user: string
  uid: number
  command: string
  comm: string
  status: string
  cpu_percent: number
  memory_mb: number
  memory_rss_mb: number
  memory_metric: string
  thread_count: number
  fd_count: number
  started_at: number
}

export interface OrphanProcessTree {
  pid: number
  ppid: number
  pgid: number
  start_time_ticks: number
  command: string
  comm: string
  user: string
  uid: number
  status: string
  child_count: number
  children: OrphanChildProcess[]
  cpu_percent: number
  memory_mb: number
  memory_rss_mb: number
  memory_metric: string
  fd_count: number
  deleted_open_mb?: number
  deleted_open_files?: string[]
  origin_kind: 'service' | 'extension' | 'unknown'
  origin_service?: string
  origin_service_state?: string
  origin_extension?: string
  virtual_system?: string
  attribution_source?: string
  risk_category: 'residual_stopped' | 'escaped_running' | 'unattributed'
  ignored: boolean
  ignore_reason?: string
  first_seen_at: string
  age_seconds: number
  auto_reap_in_seconds?: number | null
  started_at: number
}

export interface DeletedFileLeak {
  pid: number
  comm: string
  service_name?: string
  is_orphan: boolean
  path: string
  size_mb: number
}

export interface OrphanAuditEntry {
  time: string
  pid: number
  command: string
  origin_service?: string
  virtual_system?: string
  risk_category: string
  action: string
  reason: string
  released_mem_mb?: number
  success: boolean
  error?: string
}

export interface OrphanSummaryStats {
  total_trees: number
  total_processes: number
  residual_count: number
  escaped_count: number
  unattributed_count: number
  ignored_count: number
  total_cpu_percent: number
  total_memory_mb: number
  deleted_open_mb: number
}

export interface OrphanOverviewResponse {
  env: RuntimeEnvInfo
  active: boolean
  inactive_reason?: string
  config: OrphanGuardConfig
  current_interval_seconds: number
  adaptive_stage: 'idle' | 'active' | 'fixed' | 'dormant'
  last_scan_at?: string
  summary: OrphanSummaryStats
  orphans: OrphanProcessTree[]
  deleted_file_leaks: DeletedFileLeak[]
  audit_log: OrphanAuditEntry[]
}

export interface SubdirUsage {
  name: string
  size_bytes: number
  size_mb: number
  file_count: number
}

export interface ServiceStorageEntry {
  service_name: string
  dir_path: string
  allocated_bytes: number
  allocated_mb: number
  logical_bytes: number
  file_count: number
  truncated: boolean
  quota_mb: number
  on_disk_exceeded?: string
  quota_percent?: number
  quota_exceeded: boolean
  recent_write_mb?: number
  top_subdirs: SubdirUsage[]
  last_scanned_at?: string
  scan_duration_ms?: number
  never_scanned: boolean
}

export interface PartitionStorageStatus {
  path: string
  total_mb: number
  used_mb: number
  free_mb: number
  used_percent: number
  level: 'ok' | 'warning' | 'critical'
  warn_percent: number
  critical_percent: number
}

export interface StorageOverviewResponse {
  enabled: boolean
  config: StorageGuardConfig
  partition: PartitionStorageStatus
  services: ServiceStorageEntry[]
  total_services_mb: number
}
