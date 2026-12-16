// 虚拟系统（systems/）相关类型定义

export interface VirtualSystemItem {
  name: string
  description: string
  os_id?: string
  os_name?: string
  readonly: boolean
  inherit_host_net_files: boolean
  tmpfs_size_mb?: number
  env: Record<string, string>
  mounts: string[]
  bound_services: string[]
  orphan_count?: number
  disk_usage_bytes: number
  parse_error?: string
}

export interface VirtualSystemsResponse {
  systems: VirtualSystemItem[]
}

export interface UpdateVirtualSystemRequest {
  description: string
  readonly: boolean
  inherit_host_net_files: boolean
  tmpfs_size_mb?: number
  env: Record<string, string>
  mounts: string[]
}

export interface CloneVirtualSystemRequest {
  target_name: string
  description?: string
}
