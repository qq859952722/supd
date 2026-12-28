// REQ-U-005, REQ-U-009: 服务详情页 — 7个标签页
// 概览/日志/进程/配置/环境变量/扩展/历史
// 11种边界操作 (REQ-F-040)

import { useState, useMemo, useEffect } from 'react'
import { useEscapeKey } from '@/hooks/useEscapeKey'
import { useExtensionRunLog } from '@/hooks/useExtensionRunLog'
import { useParams, Link, useSearchParams, useNavigate } from 'react-router'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { apiGet, apiPost, apiPut, apiPutFile, apiDelete, apiFetchRaw } from '@/lib/api-client'
import { t } from '@/lib/i18n'
import type { ServiceState } from '@/components/dashboard/ServiceOverview'
import { Badge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import { Card, CardHeader, CardTitle, CardContent } from '@/components/ui/Card'
import { Tabs, TabsList, TabsTrigger, TabsContent } from '@/components/ui/Tabs'
import { Input } from '@/components/ui/Input'
import { Select } from '@/components/ui/Select'
import { Table, TableHeader, TableBody, TableRow, TableHead, TableCell } from '@/components/ui/Table'
import { LogViewer } from '@/components/service/LogViewer'
import { ProcessTree } from '@/components/service/ProcessTree'
import { EnvEditor } from '@/components/service/EnvEditor'
import { parseEnvYaml } from '@/lib/env-yaml'
import { MonacoEditor } from '@/components/editor/MonacoEditor'
import { ServiceForm, serializeServiceConfig, parseServiceYaml, type ServiceConfig } from '@/components/service/ServiceForm'
import { IconRenderer } from '@/components/common/IconRenderer'
import { DialogHeader, DialogTitle, DialogFooter } from '@/components/ui/Dialog'
import { SkeletonCard } from '@/components/ui/Skeleton'
import { toast } from '@/components/ui/Toast'
import { useTaskToast } from '@/components/ui/TaskToast'
import { getTaskStatusMeta } from '@/lib/task-status'
import { EnvParamsDrawer } from '@/components/EnvParamsDrawer'
import { useHTTPProbe, type ProbedPortInfo } from '@/lib/http-probe'
import { getErrorMessage, isNotFoundError } from '@/lib/error-utils'
import { describeSaveFailure } from '@/lib/file-validation'
import { validateIdentity, parseGroups, parseOptionalID } from '@/lib/identity-validation'
import { stateVariantMap, formatUptime } from '@/lib/service-utils'
import {
  ArrowLeft,
  Play,
  Square,
  RotateCw,
  Zap,
  XCircle,
  AlertTriangle,
  FileText,
  Download,
  Trash2,
  Terminal,
  Settings,
  Clock,
  Server,
  Puzzle,
  Cpu,
  MemoryStick,
  HardDrive,
  Network,
  ExternalLink,
  Loader2,
  X,
  Eraser,
  Plus,
  Pencil,
  ToggleRight,
  ToggleLeft,
  Settings2,
  RefreshCw,
  FolderOpen,
} from 'lucide-react'

// 类型定义
interface ServiceConfigDetail {
  name: string
  version: string
  description?: string
  icon?: string
  autostart?: boolean
  command: string[]
  runtime?: string
  system?: string
  readonly_host_system?: boolean
  mounts?: string[]
  user?: string
  group?: string
  workdir?: string
  depends_on?: string[]
  tags?: string[]
  max_dir_size_mb?: number
  on_disk_exceeded?: 'alert' | 'stop' | ''
  orphan_policy?: 'inherit' | 'ignore' | ''
  signals?: {
    reload?: string
    rotate_logs?: string
    graceful_quit?: string
  }
}

interface ServiceDetailData {
  name: string
  status: ServiceState
  pid: number
  uptime: number
  restart_count: number
  config?: ServiceConfigDetail
  config_path?: string
  config_errors?: string[]
  warnings?: string[]
  pending_changes?: string[]
  cpu_percent?: number
  memory_mb?: number
}

// REQ-I-006: 历史记录条目（与后端 HistoryEntry 对应）
interface HistoryEntry {
  time: string
  pid: number
  exit_code: number
  duration_seconds: number
  reason: string
}

// REQ-I-006: 服务资源使用响应（与后端 ResourceResponse 对应）
interface ServiceResourceInfo {
  cpu_percent: number
  memory_mb: number
  memory_rss_mb?: number
  memory_metric?: string
  memory_percent: number
  process_count: number
  thread_count?: number
  zombie_count?: number
  fd_count: number
  nofile_limit?: number
  deleted_open_mb?: number
  deleted_open_files?: string[]
  escaped_orphan_count?: number
  escaped_orphan_mem_mb?: number
  disk_total_mb?: number
  disk_used_mb?: number
  dir_allocated_mb?: number
  dir_quota_mb?: number
  dir_quota_exceeded?: boolean
  dir_top_subdirs?: Array<{ name: string; size_bytes: number; size_mb: number; file_count: number }>
  dir_last_scanned_at?: string
  ports?: PortInfo[]
}

// PortInfo 进程监听端口信息（与后端 PortInfo 对应）
interface PortInfo {
  protocol: string // tcp / tcp6 / udp / udp6
  port: number
  address: string // 绑定地址，如 0.0.0.0 / 127.0.0.1 / ::
  state: string // TCP状态：LISTEN 等；UDP固定为 ""
  is_http?: boolean // 由前端浏览器探测判定
}

interface HistoryResponse {
  entries: HistoryEntry[]
}

// 服务级扩展摘要（与后端 ExtensionSummary 对应）
interface ServiceExtensionSummary {
  name: string
  version?: string
  description?: string
  enabled: boolean
  display_state?: string
  trigger_type?: string
  service?: string
  run_count?: number
  success_count?: number
  fail_count?: number
  last_run_at?: string
  last_status?: string
  // 完整触发器配置
  triggers?: {
    on_demand?: boolean
    on_schedule?: Array<{ cron: string; action: string }>
    service_lifecycle?: Array<{ event: string; action: string }>
    supd_lifecycle?: Array<{ event: string; action: string }>
  }
  // 动作列表
  actions?: Array<{ id: string; label?: string; button_style?: string }>
  // 并发策略
  concurrency?: string
  // env.yaml 路径（非空表示有环境变量可编辑）
  env_path?: string
}

// E-09-001: 扩展创建/编辑可视化表单数据
interface ExtFormData {
  name: string
  version: string
  description: string
  runtime: string
  entry: string
  timeout_seconds: number
  identityMode: 'user' | 'uid'
  run_as: string
  run_as_uid: string
  run_as_gid: string
  run_as_groups: string
  concurrency: string
  triggers_on_demand: boolean
}

// 扩展运行历史条目（与后端 RunRecord 对应）
interface ExtRunHistory {
  run_id: string
  extension_name: string
  action_id?: string
  service_name?: string
  state: string
  exit_code?: number
  progress?: number
  result_msg?: string
  result_level?: string
  started_at: string
  finished_at?: string
  trigger_type?: string
}

function formatMB(mb: number): string {
  if (mb >= 1024) return `${(mb / 1024).toFixed(1)} GB`
  return `${mb.toFixed(1)} MB`
}

export function ServiceDetail() {
  const { name } = useParams<{ name: string }>()
  return <ServiceDetailInner key={name ?? ''} serviceName={name ?? ''} />
}

function ServiceDetailInner({ serviceName }: { serviceName: string }) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const { runExtension: runExtensionToast } = useTaskToast()
  // E-03-03 修复：读取并双向同步 URL 查询参数 ?tab=... 支持刷新/前进后退保留页签
  const [searchParams, setSearchParams] = useSearchParams()
  const initialTab = searchParams.get('tab') || 'overview'
  const [activeTab, setActiveTabState] = useState(initialTab)
  const setActiveTab = (tab: string) => {
    setActiveTabState(tab)
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev)
      next.set('tab', tab)
      return next
    }, { replace: true })
  }
  useEffect(() => {
    const tab = searchParams.get('tab')
    if (tab && tab !== activeTab) setActiveTabState(tab)
  }, [searchParams])
  const [configContent, setConfigContent] = useState('')
  const [configInitialized, setConfigInitialized] = useState(false)
  const [configEditMode, setConfigEditMode] = useState<'visual' | 'yaml'>('yaml')
  const [signalInput, setSignalInput] = useState('SIGTERM')
  const [showSignalDialog, setShowSignalDialog] = useState(false)
  const [showDeleteDialog, setShowDeleteDialog] = useState(false)
  const [showForceStopDialog, setShowForceStopDialog] = useState(false)
  const [showExportDialog, setShowExportDialog] = useState(false)
  const [exportProfiles, setExportProfiles] = useState<{ name: string; has_file: boolean }[]>([])
  const [exportProfilesLoading, setExportProfilesLoading] = useState(false)
  // 扩展日志对话框状态 — 统一对话框（左侧运行列表 + 右侧日志内容）
  const [extLogExt, setExtLogExt] = useState<string | null>(null)
  const [extLogSelectedRunId, setExtLogSelectedRunId] = useState<string | null>(null)
  // E-09-001: 服务级扩展 CRUD — 创建/编辑表单对话框状态
  const [showExtFormDialog, setShowExtFormDialog] = useState(false)
  const [editingExtName, setEditingExtName] = useState<string | null>(null)
  const [extForm, setExtForm] = useState<ExtFormData | null>(null)
  // 编辑扩展时保存原有完整配置（防止完整更新丢失 triggers/actions/ui 等字段）
  const [extFormOriginal, setExtFormOriginal] = useState<Record<string, unknown> | null>(null)
  const [showExtDeleteDialog, setShowExtDeleteDialog] = useState<string | null>(null)
  // 运行时参数编辑抽屉状态
  const [envDrawerExt, setEnvDrawerExt] = useState<string | null>(null)
  const [envDrawerAction, setEnvDrawerAction] = useState<string | undefined>(undefined)
  const [envDrawerPath, setEnvDrawerPath] = useState<string | undefined>(undefined)
  useEscapeKey(showSignalDialog, () => setShowSignalDialog(false))
  useEscapeKey(showExportDialog, () => setShowExportDialog(false))
  useEscapeKey(showDeleteDialog, () => setShowDeleteDialog(false))
  useEscapeKey(showForceStopDialog, () => setShowForceStopDialog(false))
  useEscapeKey(showExtFormDialog, () => setShowExtFormDialog(false))
  useEscapeKey(!!showExtDeleteDialog, () => setShowExtDeleteDialog(null))
  useEscapeKey(!!extLogExt, () => { setExtLogExt(null); setExtLogSelectedRunId(null) })

  // REQ-I-006 / G-03-2 修复：服务详情与资源轮询对齐规格 10s（操作后由 invalidateQueries 即时刷新）
  const { data: service, isLoading, isError } = useQuery({
    queryKey: ['service-detail', serviceName],
    queryFn: () => apiGet<ServiceDetailData>(`/api/services/${encodeURIComponent(serviceName)}`, undefined, true),
    refetchInterval: 10_000,
  })

  // REQ-I-006: 服务资源占用（CPU/内存/目录空间/磁盘分区，停止状态也展示目录空间）
  const { data: resources } = useQuery({
    queryKey: ['service-resources', serviceName],
    queryFn: () => apiGet<ServiceResourceInfo>(`/api/services/${encodeURIComponent(serviceName)}/resources`, undefined, true),
    refetchInterval: service?.pid ? 10_000 : 30_000,
    enabled: !!serviceName,
  })

  const refreshServiceDirMutation = useMutation({
    mutationFn: () => apiPost('/api/system/storage/refresh', { service: serviceName }, true),
    onSuccess: () => {
      toast.success(`已刷新 ${serviceName} 目录空间占用`)
      queryClient.invalidateQueries({ queryKey: ['service-resources', serviceName] })
      queryClient.invalidateQueries({ queryKey: ['services-list'] })
    },
    onError: (err: unknown) => toast.error(getErrorMessage(err, '刷新目录空间失败')),
  })

  // 获取原始 YAML 配置文件内容
  const { data: yamlContent } = useQuery({
    queryKey: ['service-config-yaml', serviceName, service?.config_path],
    queryFn: async () => {
      if (!service?.config_path) return null
      const res = await apiGet<{ path: string; content: string }>(`/api/files`, { path: service.config_path })
      return res.content
    },
    enabled: !!service?.config_path,
  })

  // REQ-I-006: 获取服务启动历史
  const { data: historyData } = useQuery({
    queryKey: ['service-history', serviceName],
    queryFn: () => apiGet<HistoryResponse>(`/api/services/${encodeURIComponent(serviceName)}/history`),
    enabled: !!serviceName,
  })

  // REQ-I-006: 获取服务死亡历史
  const { data: deathsData } = useQuery({
    queryKey: ['service-deaths', serviceName],
    queryFn: () => apiGet<HistoryResponse>(`/api/services/${encodeURIComponent(serviceName)}/deaths`),
    enabled: !!serviceName,
  })

  // 获取服务级 env.yaml（E-02-01 修复：仅 404/FILE_NOT_FOUND 视为空文件，其余错误透出 isError 禁保存）
  const { data: serviceEnvContent, isError: serviceEnvError, isLoading: serviceEnvLoading } = useQuery({
    queryKey: ['service-env-file', serviceName],
    queryFn: async () => {
      try {
        const res = await apiGet<{ path: string; content: string }>(
          '/api/files',
          { path: `services/${serviceName}/env.yaml` },
          true,
        )
        return res.content
      } catch (err: unknown) {
        if (isNotFoundError(err)) {
          return ''
        }
        throw err
      }
    },
    enabled: !!serviceName,
    retry: false,
  })

  // 获取全局环境变量（作为继承来源，silent 避免未配置时弹 toast）
  const { data: globalEnv } = useQuery({
    queryKey: ['global-env'],
    queryFn: async () => {
      try {
        return await apiGet<{ env: Record<string, { value: string; enabled?: boolean; hint?: string }> }>('/api/settings/env', undefined, true)
      } catch {
        return { env: {} }
      }
    },
    enabled: !!serviceName,
    retry: false,
  })

  // 获取服务级扩展列表（E-EX-06：仅 404 降级为空，其余错误上抛 isError）
  const { data: serviceExtensions, isLoading: serviceExtensionsLoading, isError: serviceExtensionsError, error: serviceExtensionsErr } = useQuery({
    queryKey: ['service-extensions', serviceName],
    queryFn: async () => {
      try {
        return await apiGet<ServiceExtensionSummary[]>(
          `/api/services/${encodeURIComponent(serviceName)}/extensions`,
          undefined,
          true,
        )
      } catch (err: unknown) {
        const status = (err as { status?: number })?.status
        const msg = err instanceof Error ? err.message : String(err)
        if (status === 404 || msg.includes('not found') || msg.includes('不存在')) {
          return []
        }
        throw err
      }
    },
    enabled: !!serviceName,
    retry: false,
  })

  // 同步配置内容：优先使用原始 YAML，否则 fallback 到 JSON（避免 render 期 setState）
  useEffect(() => {
    if (configInitialized) return
    if (yamlContent) {
      setConfigContent(yamlContent)
      setConfigInitialized(true)
    } else if (service?.config && !service?.config_path) {
      setConfigContent(JSON.stringify(service.config, null, 2))
      setConfigInitialized(true)
    }
  }, [configInitialized, yamlContent, service?.config, service?.config_path])

  // 操作mutations — E-02 修复：silent=true 避免重复 toast，提取后端错误消息
  const invalidateServiceStateAndHistory = () => {
    queryClient.invalidateQueries({ queryKey: ['services-list'] })
    queryClient.invalidateQueries({ queryKey: ['service-detail', serviceName] })
    queryClient.invalidateQueries({ queryKey: ['service-history', serviceName] })
    queryClient.invalidateQueries({ queryKey: ['service-deaths', serviceName] })
  }

  const startMutation = useMutation({
    mutationFn: () => apiPost(`/api/services/${encodeURIComponent(serviceName)}/start`, undefined, true),
    onSuccess: () => { toast.success(`${serviceName} 启动指令已发送`); invalidateServiceStateAndHistory() },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '启动失败')) },
  })

  const stopMutation = useMutation({
    mutationFn: () => apiPost(`/api/services/${encodeURIComponent(serviceName)}/stop`, undefined, true),
    onSuccess: () => { toast.success(`${serviceName} 停止指令已发送`); invalidateServiceStateAndHistory() },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '停止失败')) },
  })

  const restartMutation = useMutation({
    mutationFn: () => apiPost(`/api/services/${encodeURIComponent(serviceName)}/restart`, undefined, true),
    onSuccess: () => { toast.success(`${serviceName} 重启指令已发送`); invalidateServiceStateAndHistory() },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '重启失败')) },
  })

  const forceStopMutation = useMutation({
    mutationFn: () => apiPost(`/api/services/${encodeURIComponent(serviceName)}/force-stop`, undefined, true),
    onSuccess: () => { toast.success(`${serviceName} 强制停止指令已发送`); invalidateServiceStateAndHistory() },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '强制停止失败')) },
  })

  const signalMutation = useMutation({
    mutationFn: (signal: string) => apiPost(`/api/services/${encodeURIComponent(serviceName)}/signal`, { signal }, true),
    onSuccess: () => { toast.success(`信号已发送`); setShowSignalDialog(false) },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '发送信号失败')) },
  })

  const clearFailedMutation = useMutation({
    mutationFn: () => apiPost(`/api/services/${encodeURIComponent(serviceName)}/clear-failed`, undefined, true),
    onSuccess: () => { toast.success('已清除失败状态'); invalidateServiceStateAndHistory() },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '清除失败')) },
  })

  // 运行时列表（用于扩展表单的运行时选择）
  const { data: runtimesData } = useQuery({
    queryKey: ['runtimes'],
    queryFn: () => apiGet<{ runtimes: Array<{ alias: string; available: boolean; source: string }> }>('/api/runtimes'),
  })
  const runtimeOptions = useMemo(() => {
    const opts = [{ value: '', label: '无（直接执行）' }]
    const seen = new Set<string>()
    if (runtimesData?.runtimes) {
      for (const rt of runtimesData.runtimes) {
        if (rt.available && !seen.has(rt.alias)) {
          seen.add(rt.alias)
          opts.push({ value: rt.alias, label: rt.alias })
        }
      }
    }
    // 运行时列表来自 API（不再内置 bash/sh/python3/node 兜底）
    // 当前值不在列表中时追加
    if (extForm?.runtime && !seen.has(extForm.runtime)) {
      opts.push({ value: extForm.runtime, label: extForm.runtime })
    }
    return opts
  }, [runtimesData, extForm?.runtime])

  // E-09-001: 服务级扩展 CRUD mutations
  // 创建扩展：POST /api/services/{name}/extensions，body 为 ExtensionMeta JSON
  const invalidateServiceExtensions = () => {
    queryClient.invalidateQueries({ queryKey: ['service-extensions', serviceName] })
    queryClient.invalidateQueries({ queryKey: ['extensions'] })
    queryClient.invalidateQueries({ queryKey: ['extensions-list'] })
    queryClient.invalidateQueries({ queryKey: ['cron-extensions'] })
    queryClient.invalidateQueries({ queryKey: ['extensions-for-cron'] })
  }
  const createExtMutation = useMutation({
    mutationFn: (meta: Record<string, unknown>) =>
      apiPost(`/api/services/${encodeURIComponent(serviceName)}/extensions`, meta, true),
    onSuccess: () => {
      toast.success('扩展已创建')
      setShowExtFormDialog(false)
      invalidateServiceExtensions()
    },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '创建扩展失败')) },
  })
  // 更新扩展：PUT /api/services/{name}/extensions/{ext}
  const updateExtMutation = useMutation({
    mutationFn: ({ extName, meta }: { extName: string; meta: Record<string, unknown> }) =>
      apiPut(`/api/services/${encodeURIComponent(serviceName)}/extensions/${encodeURIComponent(extName)}`, meta, true),
    onSuccess: () => {
      toast.success('扩展已更新')
      setShowExtFormDialog(false)
      invalidateServiceExtensions()
    },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '更新扩展失败')) },
  })
  // 删除扩展：DELETE /api/services/{name}/extensions/{ext}
  const deleteExtMutation = useMutation({
    mutationFn: (extName: string) =>
      apiDelete(`/api/services/${encodeURIComponent(serviceName)}/extensions/${encodeURIComponent(extName)}`, true),
    onSuccess: () => {
      toast.success('扩展已删除')
      setShowExtDeleteDialog(null)
      invalidateServiceExtensions()
    },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '删除扩展失败')) },
  })

  // 打开创建扩展对话框 — 初始化表单默认值
  const handleCreateExtension = () => {
    setEditingExtName(null)
    setExtFormOriginal(null)
    setExtForm({
      name: '',
      version: '1.0.0',
      description: '',
      runtime: '',
      entry: 'run.sh',
      timeout_seconds: 600,
      identityMode: 'user',
      run_as: '',
      run_as_uid: '',
      run_as_gid: '',
      run_as_groups: '',
      concurrency: 'replace',
      triggers_on_demand: true,
    })
    setShowExtFormDialog(true)
  }
  // 打开编辑扩展对话框 — 从 API 返回的配置回填表单
  const handleEditExtension = async (extName: string) => {
    setEditingExtName(extName)
    try {
      const detail = await apiGet<{ config?: Record<string, unknown> }>(
        `/api/services/${encodeURIComponent(serviceName)}/extensions/${encodeURIComponent(extName)}`,
        undefined, true,
      )
      const c = detail.config ?? {}
      setExtFormOriginal(c)
      const triggers = c.triggers as { on_demand?: boolean } | undefined
      setExtForm({
        name: String(c.name ?? extName),
        version: String(c.version ?? '1.0.0'),
        description: String(c.description ?? ''),
        runtime: String(c.runtime ?? 'bash'),
        entry: String(c.entry ?? 'run.sh'),
        timeout_seconds: Number(c.timeout_seconds) || 600,
        identityMode: c.run_as_uid ? 'uid' : 'user',
        run_as: String(c.run_as ?? ''),
        run_as_uid: c.run_as_uid != null ? String(c.run_as_uid) : '',
        run_as_gid: c.run_as_gid != null ? String(c.run_as_gid) : '',
        run_as_groups: Array.isArray(c.run_as_groups) ? (c.run_as_groups as number[]).join(', ') : '',
        concurrency: String(c.concurrency ?? 'replace'),
        triggers_on_demand: triggers?.on_demand !== false,
      })
    } catch (err) {
      toast.error(getErrorMessage(err, '加载扩展配置失败'))
      setExtForm(null)
      return
    }
    setShowExtFormDialog(true)
  }
  // 保存扩展（创建或更新）— 从表单对象构建 API body
  const handleSaveExtension = () => {
    if (!extForm) return
    if (!extForm.name.trim()) { toast.error('扩展名称不能为空'); return }
    // 身份字段校验（与 ServiceForm / 其余扩展表单共用 @/lib/identity-validation）
    if (extForm.identityMode === 'uid') {
      const identityErrs = validateIdentity({
        identityMode: extForm.identityMode,
        run_as_uid: extForm.run_as_uid,
        run_as_gid: extForm.run_as_gid,
        run_as_groups: extForm.run_as_groups,
      })
      const firstErr = Object.values(identityErrs)[0]
      if (firstErr) { toast.error(`身份参数无效：${firstErr}`); return }
    }
    const base: Record<string, unknown> = editingExtName && extFormOriginal ? { ...extFormOriginal } : {}
    // 清理旧的互斥身份字段，避免切换模式后同时残留 run_as 与 run_as_uid
    delete base.run_as
    delete base.run_as_uid
    delete base.run_as_gid
    delete base.run_as_groups

    const meta: Record<string, unknown> = {
      ...base,
      name: extForm.name,
      version: extForm.version,
      description: extForm.description,
      runtime: extForm.runtime,
      entry: extForm.entry,
      timeout_seconds: extForm.timeout_seconds,
      concurrency: extForm.concurrency,
    }
    // §2.2.13: run_as（User 模式）与 run_as_uid（UID 模式）互斥，由 identityMode 决定
    if (extForm.identityMode === 'uid') {
      const uid = parseOptionalID(extForm.run_as_uid, 1)
      if (uid !== undefined) meta.run_as_uid = uid
      const gid = parseOptionalID(extForm.run_as_gid, 0)
      if (gid !== undefined) meta.run_as_gid = gid
      const groupsNums = parseGroups(extForm.run_as_groups)
      if (groupsNums.length) meta.run_as_groups = groupsNums
    } else {
      if (extForm.run_as) meta.run_as = extForm.run_as
    }
    if (editingExtName && extFormOriginal) {
      // 编辑模式：完整保留原有未建模字段（如 system/mounts/retry/readonly_host_system/triggers/actions/ui 等）
      const prevTriggers = (extFormOriginal.triggers as Record<string, unknown> | undefined) ?? {}
      meta.triggers = { ...prevTriggers, on_demand: extForm.triggers_on_demand }
      updateExtMutation.mutate({ extName: editingExtName, meta })
    } else {
      // 创建模式：只设置 on_demand 触发器
      meta.triggers = { on_demand: extForm.triggers_on_demand }
      createExtMutation.mutate(meta)
    }
  }

  // REQ-2.11.4: 统一通过 PUT /api/files 保存文件
  const saveConfigMutation = useMutation({
    mutationFn: (content: string) => {
      const configPath = service?.config_path ?? `services/${serviceName}/service.yaml`
      return apiPutFile(configPath, content, true)
    },
    onSuccess: () => {
      toast.success('配置已保存')
      queryClient.invalidateQueries({ queryKey: ['services-list'] })
      queryClient.invalidateQueries({ queryKey: ['service-detail', serviceName] })
      queryClient.invalidateQueries({ queryKey: ['service-config-yaml', serviceName, service?.config_path] })
    },
    onError: (err: unknown) => { toast.error(describeSaveFailure(err, '保存配置失败')) },
  })

  // 将配置内容解析为 ServiceConfig 对象，用于可视化编辑表单的初始值
  const parsedConfig = useMemo<Partial<ServiceConfig> | undefined>(() => {
    if (!configContent) return undefined
    // JSON 回退（无 config_path 时 configContent 可能为 JSON）
    if (configContent.trim().startsWith('{')) {
      try {
        return JSON.parse(configContent) as Partial<ServiceConfig>
      } catch {
        // 降级到 YAML 解析
      }
    }
    return parseServiceYaml(configContent)
  }, [configContent])

  // 可视化表单提交：无损合并原始 YAML 后保存
  const handleVisualSave = (config: ServiceConfig) => {
    const yaml = serializeServiceConfig(config, configContent)
    setConfigContent(yaml)
    saveConfigMutation.mutate(yaml)
  }

  const deleteMutation = useMutation({
    mutationFn: () => apiDelete(`/api/services/${encodeURIComponent(serviceName)}`, true),
    onSuccess: () => {
      toast.success('服务已删除')
      setShowDeleteDialog(false)
      // 刷新服务列表缓存并导航回列表页
      queryClient.invalidateQueries({ queryKey: ['services-list'] })
      navigate('/services')
    },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '删除失败')) },
  })

  // 运行服务级扩展 — 非阻塞式浮动通知
  // 点击动作按钮后，在右下角显示浮动进度卡片，不独占窗口
  // POST 是同步的（等待扩展完成），期间通过轮询 runs 获取实时进度
  // 触发扩展运行 — 非阻塞浮动通知（不打开独占对话框）
  const runExtensionWithLog = (extName: string, action?: string) => {
    runExtensionToast({ extensionName: extName, action, serviceName })
  }

  // 获取指定扩展的运行历史 — 统一日志对话框使用
  // 打开对话框时加载，运行中时2秒轮询刷新进度
  const { data: extRunsData, isLoading: extRunsLoading } = useQuery({
    queryKey: ['service-ext-runs', serviceName, extLogExt],
    queryFn: () =>
      apiGet<ExtRunHistory[]>(
        '/api/extensions/runs',
        { service_name: serviceName, extension_name: extLogExt ?? undefined, limit: 50 },
        true,
      ),
    enabled: !!extLogExt,
    refetchInterval: (query) => {
      const runs = query.state.data
      if (Array.isArray(runs) && runs.some((r) => r.state === 'running' || r.state === 'pending')) {
        return 2000
      }
      return false
    },
  })

  // 统一日志对话框：运行列表
  const extRuns = Array.isArray(extRunsData) ? extRunsData : []
  // 当前选中的 run（默认选中最新一条）
  const extSelectedRun = extLogSelectedRunId
    ? extRuns.find((r) => r.run_id === extLogSelectedRunId) ?? null
    : extRuns[0] ?? null
  const extSelectedRunId = extSelectedRun?.run_id ?? null

  // 获取选中 run 的日志内容（E-05-01：增量游标 + apiLongPoll）
  const { data: extRunLogsData, isLoading: extRunLogsLoading, reset: resetExtRunLogs } = useExtensionRunLog(
    extSelectedRunId,
    !!(extSelectedRun && (extSelectedRun.state === 'running' || extSelectedRun.state === 'pending')),
  )

  const handleExport = async (profile?: string) => {
    if (!service) return
    // REQ-2.12.1: 调用后端 export 端点下载 .tar.gz
    // profile 为空或 "default" 时使用默认导出；指定 profile 时按规则文件导出
    try {
      const params = profile && profile !== 'default' ? `?profile=${encodeURIComponent(profile)}` : ''
      const url = `/api/services/${encodeURIComponent(serviceName)}/export${params}`
      const response = await apiFetchRaw(url)
      if (!response.ok) {
        const errBody = await response.json().catch(() => null)
        throw new Error(errBody?.error?.message || `导出失败: ${response.status}`)
      }
      const blob = await response.blob()
      const downloadUrl = URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = downloadUrl
      a.download = `${serviceName}.tar.gz`
      document.body.appendChild(a)
      a.click()
      document.body.removeChild(a)
      URL.revokeObjectURL(downloadUrl)
      toast.success('服务已导出')
      setShowExportDialog(false)
    } catch (err) {
      toast.error(getErrorMessage(err, '导出失败'))
    }
  }

  // 加载可用的导出 profile 列表
  const loadExportProfiles = async () => {
    setExportProfilesLoading(true)
    try {
      const data = await apiGet<{ name: string; has_file: boolean }[]>(
        `/api/services/${encodeURIComponent(serviceName)}/export-profiles`
      )
      setExportProfiles(data)
    } catch {
      // 加载失败时静默处理，对话框仍可用默认导出
      setExportProfiles([{ name: 'default', has_file: false }])
    } finally {
      setExportProfilesLoading(false)
    }
  }

  // 计算环境变量三层：服务env / 继承全局env / 合并后预览
  // useMemo 确保引用稳定，避免 EnvSection 的 useEffect 在每次渲染都重置 editEntries
  // 必须在条件 return 之前调用（React Hooks 规则）
  const { serviceEnvEntries, inheritedEnvEntries, mergedEnvEntries } = useMemo(() => {
    const serviceEnvParsed = parseEnvYaml(serviceEnvContent ?? '')
    const serviceKeys = new Set(serviceEnvParsed.map((e) => e.key))
    const inherited = Object.entries(globalEnv?.env ?? {}).map(([k, v]) => ({
      key: k,
      value: v.value ?? '',
      source: 'inherited' as const,
      overridden: serviceKeys.has(k),
    }))
    // 合并：服务env优先覆盖继承env
    const mergedMap = new Map<string, { value: string; source: 'service' | 'inherited' }>()
    for (const e of inherited) {
      mergedMap.set(e.key, { value: e.value, source: 'inherited' })
    }
    for (const e of serviceEnvParsed) {
      mergedMap.set(e.key, { value: e.value, source: 'service' })
    }
    const merged = Array.from(mergedMap.entries()).map(([k, v]) => ({
      key: k,
      value: v.value,
      source: v.source,
    }))
    const service = serviceEnvParsed.map((e) => ({ ...e, source: 'service' as const }))
    return { serviceEnvEntries: service, inheritedEnvEntries: inherited, mergedEnvEntries: merged }
  }, [serviceEnvContent, globalEnv])

  // E-01-001: 加载时显示 skeleton 占位，避免白屏
  if (isLoading) {
    return (
      <div className="space-y-4">
        <SkeletonCard />
        <SkeletonCard />
      </div>
    )
  }

  // E-01-002 修复：服务不存在或加载失败时显示明确提示，不再永远显示 skeleton
  if (isError || !service) {
    return (
      <div className="flex flex-col items-center justify-center gap-3 py-20">
        <AlertTriangle className="h-10 w-10 text-[var(--color-text-warning)]" />
        <p className="text-sm text-[var(--color-text-secondary)]">
          服务「{serviceName}」不存在或已删除
        </p>
        <Button variant="default" size="sm" onClick={() => navigate('/services')}>
          <ArrowLeft className="h-3.5 w-3.5" />
          返回服务列表
        </Button>
      </div>
    )
  }

  const historyEntries = historyData?.entries ?? []
  const deathEntries = deathsData?.entries ?? []
  const extensions = Array.isArray(serviceExtensions) ? serviceExtensions : []

  return (
    <div className="space-y-4">
      {/* 顶部：返回 + 名称 + 状态 + 操作 */}
      <div className="flex flex-wrap items-center gap-3">
        <Link to="/services" className="flex items-center gap-1 text-sm text-[var(--color-brand-primary)] hover:underline">
          <ArrowLeft className="h-4 w-4" />
          {t.common.back}
        </Link>
        <div className="flex items-center gap-2">
          {service.config?.icon && <IconRenderer name={service.config.icon} className="h-5 w-5 text-[var(--color-brand-primary)]" />}
          <h2 className="text-xl font-semibold text-[var(--color-text-primary)]">{service.name}</h2>
          {service.config?.version && (
            <span className="text-xs font-mono text-[var(--color-text-secondary)] bg-[var(--color-surface-tertiary)] px-1.5 py-0.5 rounded">
              v{service.config.version}
            </span>
          )}
          <Badge variant={stateVariantMap[service.status]}>{t.status[service.status]}</Badge>
        </div>
        <div className="flex-1" />
        {/* 11种边界操作按钮 */}
        <div className="flex flex-wrap gap-2">
          <Button variant="primary" size="sm" onClick={() => startMutation.mutate()} disabled={startMutation.isPending}>
            <Play className="h-3.5 w-3.5" /> {t.service.start}
          </Button>
          <Button variant="danger" size="sm" onClick={() => stopMutation.mutate()} disabled={stopMutation.isPending}>
            <Square className="h-3.5 w-3.5" /> {t.service.stop}
          </Button>
          <Button variant="default" size="sm" onClick={() => restartMutation.mutate()} disabled={restartMutation.isPending}>
            <RotateCw className="h-3.5 w-3.5" /> {t.service.restart}
          </Button>
          <Button variant="default" size="sm" onClick={() => setShowSignalDialog(true)}>
            <Zap className="h-3.5 w-3.5" /> {t.service.sendSignal}
          </Button>
          <Button variant="danger" size="sm" onClick={() => setShowForceStopDialog(true)} disabled={forceStopMutation.isPending}>
            <XCircle className="h-3.5 w-3.5" /> {t.service.forceStop}
          </Button>
          {service.status === 'failed' && (
            <Button variant="default" size="sm" onClick={() => clearFailedMutation.mutate()} disabled={clearFailedMutation.isPending}>
              <AlertTriangle className="h-3.5 w-3.5" /> {t.service.clearFailed}
            </Button>
          )}
          <Button variant="default" size="sm" onClick={() => setActiveTab('config')}>
            <FileText className="h-3.5 w-3.5" /> {t.service.editConfigAction}
          </Button>
          <Button variant="default" size="sm" onClick={() => setActiveTab('env')}>
            <Settings className="h-3.5 w-3.5" /> {t.service.editEnv}
          </Button>
          <Button variant="default" size="sm" onClick={() => { loadExportProfiles(); setShowExportDialog(true) }}>
            <Download className="h-3.5 w-3.5" /> {t.service.export}
          </Button>
          <Button variant="danger" size="sm" onClick={() => setShowDeleteDialog(true)}>
            <Trash2 className="h-3.5 w-3.5" /> {t.service.delete}
          </Button>
          <Button variant="default" size="sm" onClick={() => setActiveTab('logs')}>
            <Terminal className="h-3.5 w-3.5" /> {t.service.viewLogs}
          </Button>
        </div>
      </div>
      {service.config?.description && (
        <p className="text-sm text-[var(--color-text-secondary)]">
          {service.config.description}
        </p>
      )}

      {/* 7个标签页 */}
      <Tabs value={activeTab} onValueChange={setActiveTab}>
        <TabsList>
          <TabsTrigger value="overview"><Server className="h-3.5 w-3.5 mr-1" />{t.service.tabOverview}</TabsTrigger>
          <TabsTrigger value="logs"><Terminal className="h-3.5 w-3.5 mr-1" />进程日志</TabsTrigger>
          <TabsTrigger value="process"><Zap className="h-3.5 w-3.5 mr-1" />{t.service.tabProcess}</TabsTrigger>
          <TabsTrigger value="config"><FileText className="h-3.5 w-3.5 mr-1" />{t.service.tabConfig}</TabsTrigger>
          <TabsTrigger value="env"><Settings className="h-3.5 w-3.5 mr-1" />{t.service.tabEnv}</TabsTrigger>
          <TabsTrigger value="extensions"><Puzzle className="h-3.5 w-3.5 mr-1" />{t.service.tabExtensions}</TabsTrigger>
          <TabsTrigger value="history"><Clock className="h-3.5 w-3.5 mr-1" />{t.service.tabHistory}</TabsTrigger>
        </TabsList>

        {/* 概览 */}
        <TabsContent value="overview">
          <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
            <Card>
              <CardHeader><CardTitle>基本信息</CardTitle></CardHeader>
              <CardContent>
                <dl className="grid grid-cols-2 gap-x-4 gap-y-3 text-sm">
                  <dt className="text-[var(--color-text-tertiary)]">{t.service.name}</dt>
                  <dd className="font-semibold text-[var(--color-text-primary)]">{service.name}</dd>
                  <dt className="text-[var(--color-text-tertiary)]">{t.service.version}</dt>
                  <dd className="font-mono text-[var(--color-text-primary)]">{service.config?.version || '1.0.0'}</dd>
                  <dt className="text-[var(--color-text-tertiary)]">{t.service.status}</dt>
                  <dd><Badge variant={stateVariantMap[service.status]}>{t.status[service.status]}</Badge></dd>
                  <dt className="text-[var(--color-text-tertiary)]">{t.service.pid}</dt>
                  <dd className="font-mono text-[var(--color-text-primary)]">{service.pid || '-'}</dd>
                  <dt className="text-[var(--color-text-tertiary)]">{t.service.uptime}</dt>
                  <dd className="text-[var(--color-text-primary)]">{formatUptime(service.uptime)}</dd>
                  <dt className="text-[var(--color-text-tertiary)]">{t.service.restarts}</dt>
                  <dd className="text-[var(--color-text-primary)]">{service.restart_count}</dd>
                  {service.config?.user && (
                    <>
                      <dt className="text-[var(--color-text-tertiary)]">{t.service.user}</dt>
                      <dd className="font-mono text-[var(--color-text-primary)]">{service.config.user}</dd>
                    </>
                  )}
                  {service.config?.group && (
                    <>
                      <dt className="text-[var(--color-text-tertiary)]">{t.service.group}</dt>
                      <dd className="font-mono text-[var(--color-text-primary)]">{service.config.group}</dd>
                    </>
                  )}
                  {service.config?.description && (
                    <>
                      <dt className="text-[var(--color-text-tertiary)]">{t.service.description}</dt>
                      <dd className="col-span-2 text-[var(--color-text-secondary)] bg-[var(--color-surface-secondary)]/50 p-2 rounded text-xs">
                        {service.config.description}
                      </dd>
                    </>
                  )}
                </dl>
              </CardContent>
            </Card>
            {/* REQ-I-006: 资源占用 — CPU/内存/磁盘分区/进程数/FD */}
            <Card>
              <CardHeader><CardTitle>资源占用</CardTitle></CardHeader>
              <CardContent>
                {!service.pid ? (
                  <p className="py-4 text-center text-sm text-[var(--color-text-tertiary)]">服务未运行</p>
                ) : !resources ? (
                  <p className="py-4 text-center text-sm text-[var(--color-text-tertiary)]">加载中...</p>
                ) : (
                  <div className="space-y-4">
                    <div className="grid grid-cols-2 gap-4">
                      {/* CPU */}
                      <div className="space-y-1">
                        <div className="flex items-center gap-2 text-xs text-[var(--color-text-tertiary)]">
                          <Cpu className="h-3.5 w-3.5 text-[var(--color-brand-primary)]" />
                          <span>CPU</span>
                        </div>
                        <div className="text-lg font-semibold text-[var(--color-text-primary)]">
                          {resources.cpu_percent.toFixed(1)}%
                        </div>
                        <div className="h-1.5 w-full rounded-full bg-[var(--color-surface-tertiary)]">
                          <div
                            className="h-1.5 rounded-full bg-[var(--color-brand-primary)] transition-all duration-300"
                            style={{ width: `${Math.min(resources.cpu_percent, 100)}%` }}
                          />
                        </div>
                      </div>
                      {/* 内存 */}
                      <div className="space-y-1">
                        <div className="flex items-center gap-2 text-xs text-[var(--color-text-tertiary)]">
                          <MemoryStick className="h-3.5 w-3.5 text-[var(--color-text-success)]" />
                          <span>内存 ({(resources.memory_metric || 'pss').toUpperCase()})</span>
                        </div>
                        <div className="text-lg font-semibold text-[var(--color-text-primary)]">
                          {formatMB(resources.memory_mb)}
                        </div>
                        <div className="text-xs text-[var(--color-text-tertiary)]">
                          {resources.memory_percent.toFixed(1)}% 内存
                          {resources.memory_rss_mb ? ` · RSS ${formatMB(resources.memory_rss_mb)}` : ''}
                        </div>
                      </div>
                    </div>
                    {/* 进程数 / 线程 / FD / 僵尸 / 已删文件句柄 */}
                    <div className="flex flex-wrap gap-x-5 gap-y-2 border-t border-[var(--color-border-secondary)] pt-3 text-xs">
                      <div>
                        <span className="text-[var(--color-text-tertiary)]">进程数：</span>
                        <span className="font-medium text-[var(--color-text-primary)]">{resources.process_count}</span>
                        {resources.thread_count ? (
                          <span className="ml-1 text-[var(--color-text-tertiary)]">({resources.thread_count} 线程)</span>
                        ) : null}
                      </div>
                      <div>
                        <span className="text-[var(--color-text-tertiary)]">文件描述符：</span>
                        <span className={`font-medium ${resources.nofile_limit && resources.fd_count / resources.nofile_limit > 0.8 ? 'text-[var(--color-text-warning)]' : 'text-[var(--color-text-primary)]'}`}>
                          {resources.fd_count}{resources.nofile_limit ? ` / ${resources.nofile_limit}` : ''}
                        </span>
                      </div>
                      {(resources.zombie_count ?? 0) > 0 && (
                        <div className="text-[var(--color-text-warning)]">僵尸进程：{resources.zombie_count}</div>
                      )}
                      {(resources.escaped_orphan_count ?? 0) > 0 && (
                        <button
                          type="button"
                          onClick={() => setActiveTab('process')}
                          className="text-[var(--color-text-warning)] hover:underline"
                        >
                          脱离进程组孤儿：{resources.escaped_orphan_count}
                        </button>
                      )}
                    </div>
                    {(resources.deleted_open_mb ?? 0) > 0 && (
                      <div className="rounded-md border border-[var(--color-border-warning)] bg-[var(--color-surface-warning)] px-3 py-2 text-xs text-[var(--color-text-warning)]">
                        ⚠ 检测到进程持有已删除但未释放的文件句柄 <strong>{formatMB(resources.deleted_open_mb!)}</strong>，重启服务可立即释放磁盘空间。
                      </div>
                    )}
                  </div>
                )}
              </CardContent>
            </Card>
            {/* 服务自身目录空间与防爆盘（低唤醒缓存，手动刷新才读盘） */}
            <Card>
              <CardHeader>
                <div className="flex items-center justify-between">
                  <CardTitle className="flex items-center gap-2">
                    <HardDrive className="h-4 w-4 text-[var(--color-accent-warning)]" />
                    目录空间与防爆盘
                  </CardTitle>
                  <Button
                    variant="default"
                    size="sm"
                    onClick={() => refreshServiceDirMutation.mutate()}
                    disabled={refreshServiceDirMutation.isPending}
                  >
                    <RefreshCw className={`h-3.5 w-3.5 ${refreshServiceDirMutation.isPending ? 'animate-spin' : ''}`} />
                    刷新空间
                  </Button>
                </div>
              </CardHeader>
              <CardContent className="space-y-3">
                <div className="flex items-baseline justify-between">
                  <div>
                    <div className={`text-xl font-semibold ${resources?.dir_quota_exceeded ? 'text-[var(--color-text-error)]' : 'text-[var(--color-text-primary)]'}`}>
                      {resources?.dir_last_scanned_at ? formatMB(resources.dir_allocated_mb ?? 0) : '未统计'}
                    </div>
                    <div className="text-xs text-[var(--color-text-tertiary)] mt-0.5">
                      {resources?.dir_last_scanned_at
                        ? `真实物理占盘 · 更新于 ${new Date(resources.dir_last_scanned_at).toLocaleString('zh-CN')}`
                        : '零盘唤醒模式：写入超阈值或点击刷新后统计'}
                    </div>
                  </div>
                  {resources?.dir_quota_mb ? (
                    <Badge variant={resources.dir_quota_exceeded ? 'danger' : (!resources.dir_last_scanned_at ? 'warning' : 'secondary')}>
                      配额（含日志） {formatMB(resources.dir_quota_mb)}{!resources.dir_last_scanned_at ? ' · 待扫描/未知' : ''}
                    </Badge>
                  ) : null}
                </div>
                {resources?.dir_quota_mb ? (
                  <div className="h-1.5 w-full rounded-full bg-[var(--color-surface-tertiary)] overflow-hidden">
                    <div
                      className={`h-full rounded-full ${resources.dir_quota_exceeded ? 'bg-[var(--color-text-error)]' : 'bg-[var(--color-brand-primary)]'}`}
                      style={{ width: `${Math.min(((resources.dir_allocated_mb ?? 0) / resources.dir_quota_mb) * 100, 100)}%` }}
                    />
                  </div>
                ) : null}
                {(resources?.dir_top_subdirs ?? []).length > 0 && (
                  <div className="space-y-1.5 border-t border-[var(--color-border-secondary)] pt-2.5">
                    <div className="text-xs text-[var(--color-text-tertiary)]">占盘 Top 子目录（点击前往文件页清理）</div>
                    <div className="flex flex-wrap gap-1.5">
                      {resources!.dir_top_subdirs!.map((sub) => (
                        <button
                          key={sub.name}
                          type="button"
                          onClick={() => navigate(`/files?path=${encodeURIComponent(`services/${serviceName}`)}`)}
                          className="inline-flex items-center gap-1 rounded bg-[var(--color-surface-tertiary)] px-2 py-1 text-xs text-[var(--color-text-secondary)] hover:text-[var(--color-brand-primary)]"
                        >
                          <FolderOpen className="h-3 w-3" />
                          <span>{sub.name}</span>
                          <span className="font-mono text-[var(--color-text-primary)]">{formatMB(sub.size_mb)}</span>
                        </button>
                      ))}
                    </div>
                  </div>
                )}
                {resources?.disk_total_mb != null && resources.disk_total_mb > 0 && resources?.disk_used_mb != null && (
                  <div className="flex items-center justify-between border-t border-[var(--color-border-secondary)] pt-2.5 text-xs text-[var(--color-text-tertiary)]">
                    <span>所在分区已用 {((resources.disk_used_mb / resources.disk_total_mb) * 100).toFixed(1)}%</span>
                    <span className="font-mono">{formatMB(resources.disk_used_mb)} / {formatMB(resources.disk_total_mb)}</span>
                  </div>
                )}
              </CardContent>
            </Card>
            {/* 端口监听 — 展示服务进程占用的端口，按协议区分，HTTP端口可点击访问 */}
            <Card>
              <CardHeader><CardTitle>监听端口</CardTitle></CardHeader>
              <CardContent>
                {!service.pid ? (
                  <p className="py-4 text-center text-sm text-[var(--color-text-tertiary)]">服务未运行</p>
                ) : !resources ? (
                  <p className="py-4 text-center text-sm text-[var(--color-text-tertiary)]">加载中...</p>
                ) : !resources.ports || resources.ports.length === 0 ? (
                  <p className="py-4 text-center text-sm text-[var(--color-text-tertiary)]">无监听端口</p>
                ) : (
                  <PortList ports={resources.ports} />
                )}
              </CardContent>
            </Card>
            {service.config && (
              <Card>
                <CardHeader><CardTitle>服务配置</CardTitle></CardHeader>
                <CardContent>
                  <dl className="grid grid-cols-2 gap-x-4 gap-y-3 text-sm">
                    <dt className="text-[var(--color-text-tertiary)]">版本</dt>
                    <dd className="text-[var(--color-text-primary)]">{service.config.version || '-'}</dd>
                    <dt className="text-[var(--color-text-tertiary)]">自启</dt>
                    <dd className="text-[var(--color-text-primary)]">{service.config.autostart ? '是' : '否'}</dd>
                    <dt className="text-[var(--color-text-tertiary)]">命令</dt>
                    <dd className="font-mono text-xs text-[var(--color-text-primary)] truncate max-w-xs" title={service.config.command?.join(' ') ?? ''}>{service.config.command?.join(' ')}</dd>
                    {service.config.runtime && (
                      <>
                        <dt className="text-[var(--color-text-tertiary)]">运行时</dt>
                        <dd className="text-[var(--color-text-primary)]">{service.config.runtime}</dd>
                      </>
                    )}
                    {service.config.workdir && (
                      <>
                        <dt className="text-[var(--color-text-tertiary)]">工作目录</dt>
                        <dd className="font-mono text-xs text-[var(--color-text-primary)]">{service.config.workdir}</dd>
                      </>
                    )}
                  </dl>
                  {service.config.depends_on && service.config.depends_on.length > 0 && (
                    <div className="mt-3">
                      <span className="text-sm text-[var(--color-text-tertiary)]">{t.service.dependencies}：</span>
                      <div className="mt-1 flex flex-wrap gap-1">
                        {service.config.depends_on.map((dep) => (
                          <Link key={dep} to={`/services/${dep}`}>
                            <Badge variant="info">{dep}</Badge>
                          </Link>
                        ))}
                      </div>
                    </div>
                  )}
                  {service.config.tags && service.config.tags.length > 0 && (
                    <div className="mt-3">
                      <span className="text-sm text-[var(--color-text-tertiary)]">{t.service.tags}：</span>
                      <div className="mt-1 flex flex-wrap gap-1">
                        {service.config.tags.map((tag, idx) => (
                          <Badge key={`${tag}-${idx}`} variant="secondary">{tag}</Badge>
                        ))}
                      </div>
                    </div>
                  )}
                </CardContent>
              </Card>
            )}
            {service.config_errors && service.config_errors.length > 0 && (
              <Card>
                <CardHeader><CardTitle className="text-[var(--color-text-error)]">配置错误</CardTitle></CardHeader>
                <CardContent>
                  <ul className="space-y-1">
                    {service.config_errors.map((errMsg, idx) => (
                      <li key={idx} className="text-sm text-[var(--color-text-error)] font-mono break-all">{errMsg}</li>
                    ))}
                  </ul>
                </CardContent>
              </Card>
            )}
            {service.warnings && service.warnings.length > 0 && (
              <Card>
                <CardHeader><CardTitle className="text-[var(--color-text-warning)]">依赖与配置警告</CardTitle></CardHeader>
                <CardContent>
                  <ul className="space-y-1">
                    {service.warnings.map((warnMsg, idx) => (
                      <li key={idx} className="text-sm text-[var(--color-text-warning)]">{warnMsg}</li>
                    ))}
                  </ul>
                </CardContent>
              </Card>
            )}
            {service.pending_changes && service.pending_changes.length > 0 && (
              <Card>
                <CardHeader><CardTitle>待生效变更</CardTitle></CardHeader>
                <CardContent>
                  <ul className="space-y-1">
                    {service.pending_changes.map((change, idx) => (
                      <li key={idx} className="text-sm text-[var(--color-text-warning)]">{change}</li>
                    ))}
                  </ul>
                </CardContent>
              </Card>
            )}
          </div>
        </TabsContent>

        {/* 进程日志 — 仅服务进程日志，扩展日志入口在"扩展"标签内 */}
        <TabsContent value="logs">
          <div className="space-y-2">
            <div className="text-xs text-[var(--color-text-tertiary)]">
              仅显示服务进程的 stdout/stderr 日志。扩展运行日志请至"扩展"标签查看。
            </div>
            <LogViewer serviceName={serviceName} />
          </div>
        </TabsContent>

        {/* 进程 */}
        <TabsContent value="process">
          <ProcessTree serviceName={serviceName} />
        </TabsContent>

        {/* 配置 — REQ-2.10/2.11.3: 可视化编辑 / YAML编辑切换 */}
        <TabsContent value="config">
          <Card>
            <CardHeader>
              <div className="flex items-center justify-between">
                <CardTitle>{t.service.editConfig}</CardTitle>
                <div className="flex items-center gap-2">
                  <div className="flex items-center gap-1 rounded-lg bg-[var(--color-bg-tertiary)] p-1">
                    <button
                      onClick={() => setConfigEditMode('visual')}
                      className={`rounded-md px-3 py-1 text-xs font-medium transition-colors ${configEditMode === 'visual' ? 'bg-[var(--color-surface-primary)] shadow-sm text-[var(--color-text-primary)]' : 'text-[var(--color-text-tertiary)] hover:text-[var(--color-text-primary)]'}`}
                    >
                      可视化编辑
                    </button>
                    <button
                      onClick={() => setConfigEditMode('yaml')}
                      className={`rounded-md px-3 py-1 text-xs font-medium transition-colors ${configEditMode === 'yaml' ? 'bg-[var(--color-surface-primary)] shadow-sm text-[var(--color-text-primary)]' : 'text-[var(--color-text-tertiary)] hover:text-[var(--color-text-primary)]'}`}
                    >
                      YAML编辑
                    </button>
                  </div>
                  {configEditMode === 'yaml' && (
                    <>
                      <Button
                        variant="default"
                        size="sm"
                        onClick={async () => {
                          const targetPath = service.config_path || `services/${serviceName}/service.yaml`
                          try {
                            const res = await apiPost<{ valid: boolean; errors?: Array<{ line?: number; message: string }> }>(
                              '/api/files/validate?path=' + encodeURIComponent(targetPath),
                              { content: configContent },
                              true,
                            )
                            if (res.valid) {
                              toast.success('配置校验通过')
                            } else {
                              const msg = res.errors?.map((e) => (e.line ? `第 ${e.line} 行: ${e.message}` : e.message)).join('；')
                              toast.error(`配置校验失败：${msg || '格式错误'}`, { duration: 6000 })
                            }
                          } catch (err: unknown) {
                            toast.error(getErrorMessage(err, '配置校验请求失败'))
                          }
                        }}
                      >
                        校验
                      </Button>
                      <Link
                        to={`/files?path=${encodeURIComponent(service.config_path || `services/${serviceName}/service.yaml`)}`}
                        className="inline-flex h-8 items-center rounded-md border border-[var(--color-border-primary)] px-2.5 text-xs text-[var(--color-text-secondary)] hover:bg-[var(--color-surface-secondary)] hover:text-[var(--color-text-primary)]"
                        title="在文件管理页查看版本历史与快照"
                      >
                        文件历史
                      </Link>
                      <Button
                        variant="default"
                        size="sm"
                        onClick={() => saveConfigMutation.mutate(configContent)}
                        disabled={saveConfigMutation.isPending}
                      >
                        {t.service.save}
                      </Button>
                    </>
                  )}
                </div>
              </div>
            </CardHeader>
            <CardContent>
              {configEditMode === 'visual' ? (
                <div className="max-h-[600px] overflow-y-auto pr-1">
                  <ServiceForm
                    key="visual-edit"
                    initial={parsedConfig}
                    onSubmit={handleVisualSave}
                    onCancel={() => setConfigEditMode('yaml')}
                    submitLabel={t.service.save}
                    isLoading={saveConfigMutation.isPending}
                  />
                </div>
              ) : (
                <div className="h-[500px] w-full overflow-hidden rounded-md border border-[var(--color-border-secondary)]">
                  <MonacoEditor
                    value={configContent}
                    onChange={setConfigContent}
                    onSave={(val) => saveConfigMutation.mutate(val)}
                    filename={`${serviceName}-service.yaml`}
                    height="500px"
                  />
                </div>
              )}
            </CardContent>
          </Card>
        </TabsContent>

        {/* 环境变量 */}
        <TabsContent value="env">
          {serviceEnvLoading ? (
            <Card><CardContent className="py-8 text-center text-sm text-[var(--color-text-secondary)]">正在加载环境变量…</CardContent></Card>
          ) : serviceEnvError ? (
            <Card>
              <CardContent className="py-8 text-center space-y-3">
                <div className="text-sm text-[var(--color-text-error)]">环境变量文件加载失败，为防止覆盖原文件已禁用保存。</div>
                <Button size="sm" variant="default" onClick={() => queryClient.invalidateQueries({ queryKey: ['service-env-file', serviceName] })}>
                  重试
                </Button>
              </CardContent>
            </Card>
          ) : (
            <EnvEditor
              serviceName={serviceName}
              serviceEnv={serviceEnvEntries}
              inheritedEnv={inheritedEnvEntries}
              mergedEnv={mergedEnvEntries}
            />
          )}
        </TabsContent>

        {/* 扩展 — 服务级扩展列表（增强版：详情+操作+触发器+日志入口+CRUD） */}
        <TabsContent value="extensions">
          {/* E-09-001: 顶部工具栏 — 添加扩展按钮 */}
          <div className="flex items-center justify-between mb-3">
            <div className="text-xs text-[var(--color-text-tertiary)]">
              {serviceExtensionsLoading
                ? '正在加载服务级扩展…'
                : extensions.length > 0
                  ? `共 ${extensions.length} 个服务级扩展。触发器列出该扩展所有触发条件；动作按钮可直接运行对应 action。`
                  : '暂无服务级扩展，点击右侧"添加扩展"创建。'}
            </div>
            <Button variant="primary" size="sm" onClick={handleCreateExtension}>
              <Plus className="h-3.5 w-3.5" />
              添加扩展
            </Button>
          </div>
          {serviceExtensionsLoading ? (
            <Card>
              <CardContent className="py-8 text-center text-sm text-[var(--color-text-tertiary)]">
                正在加载扩展列表…
              </CardContent>
            </Card>
          ) : serviceExtensionsError ? (
            <Card>
              <CardContent className="py-8 text-center text-sm text-[var(--color-text-error)]">
                加载扩展列表失败：{getErrorMessage(serviceExtensionsErr, '未知错误')}
              </CardContent>
            </Card>
          ) : extensions.length === 0 ? (
            <Card>
              <CardContent className="py-8 text-center text-sm text-[var(--color-text-tertiary)]">
                {t.common.noData}
              </CardContent>
            </Card>
          ) : (
            <div className="space-y-3">
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>名称</TableHead>
                    <TableHead>状态</TableHead>
                    <TableHead>触发条件</TableHead>
                    <TableHead>动作按钮</TableHead>
                    <TableHead className="text-right">运行/成功/失败</TableHead>
                    <TableHead>最近运行</TableHead>
                    <TableHead className="text-right">日志/历史</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {extensions.map((ext) => {
                    // 收集该扩展所有触发条件
                    const triggerBadges: Array<{ key: string; label: string; variant: 'default' | 'info' | 'warning' | 'success' | 'secondary' }> = []
                    if (ext.triggers?.on_demand) {
                      triggerBadges.push({ key: 'on_demand', label: '手动', variant: 'info' })
                    }
                    if (ext.triggers?.on_schedule && ext.triggers.on_schedule.length > 0) {
                      ext.triggers.on_schedule.forEach((s, i) => {
                        triggerBadges.push({ key: `sched-${i}`, label: `定时:${s.cron}`, variant: 'default' })
                      })
                    }
                    if (ext.triggers?.service_lifecycle && ext.triggers.service_lifecycle.length > 0) {
                      ext.triggers.service_lifecycle.forEach((s, i) => {
                        triggerBadges.push({ key: `svc-${i}`, label: `服务:${s.event}`, variant: 'warning' })
                      })
                    }
                    if (ext.triggers?.supd_lifecycle && ext.triggers.supd_lifecycle.length > 0) {
                      ext.triggers.supd_lifecycle.forEach((s, i) => {
                        triggerBadges.push({ key: `supd-${i}`, label: `supd:${s.event}`, variant: 'secondary' })
                      })
                    }
                    // 无任何触发器时回退到 trigger_type 标签
                    if (triggerBadges.length === 0 && ext.trigger_type) {
                      const triggerLabelMap: Record<string, string> = {
                        on_demand: '手动触发',
                        on_schedule: '定时触发',
                        service_lifecycle: '服务生命周期',
                        supd_lifecycle: 'supd生命周期',
                      }
                      triggerBadges.push({ key: ext.trigger_type, label: triggerLabelMap[ext.trigger_type] ?? ext.trigger_type, variant: 'default' })
                    }

                    // 动作按钮列表（E-09-05：与 Extensions.tsx 对齐按 button_style 排序 primary -> default -> danger）
                    const buttonStyleOrder: Record<string, number> = { primary: 0, default: 1, danger: 2 }
                    const actionList = [...(ext.actions ?? [])].sort(
                      (a, b) => (buttonStyleOrder[a.button_style ?? 'default'] ?? 1) - (buttonStyleOrder[b.button_style ?? 'default'] ?? 1),
                    )
                    const actionButtonVariant = (style?: string): 'primary' | 'default' | 'danger' => {
                      if (style === 'primary') return 'primary'
                      if (style === 'danger') return 'danger'
                      return 'default'
                    }

                    return (
                      <TableRow key={ext.name}>
                        <TableCell>
                          <div className="flex items-center gap-2">
                            <Puzzle className="h-4 w-4 text-[var(--color-text-tertiary)] shrink-0" />
                            <div>
                              <Link
                                to={`/extensions/${encodeURIComponent(ext.name)}?service=${encodeURIComponent(serviceName)}`}
                                className="font-medium text-[var(--color-brand-primary)] hover:underline"
                              >
                                {ext.name}
                              </Link>
                              {ext.version && (
                                <div className="text-xs text-[var(--color-text-tertiary)]">v{ext.version}</div>
                              )}
                              {ext.description && (
                                <div className="text-xs text-[var(--color-text-tertiary)] truncate max-w-xs" title={ext.description}>
                                  {ext.description}
                                </div>
                              )}
                              {ext.concurrency && (
                                <div className="text-[10px] text-[var(--color-text-tertiary)] mt-0.5">并发: {ext.concurrency}</div>
                              )}
                            </div>
                          </div>
                        </TableCell>
                        <TableCell>
                          <Badge variant={ext.enabled ? 'success' : 'secondary'}>
                            {ext.enabled ? '启用' : '禁用'}
                          </Badge>
                          {ext.display_state && (
                            <div className="text-[10px] text-[var(--color-text-tertiary)] mt-1">{ext.display_state}</div>
                          )}
                        </TableCell>
                        <TableCell>
                          <div className="flex flex-wrap gap-1 max-w-xs">
                            {triggerBadges.length > 0 ? (
                              triggerBadges.map((tb) => (
                                <Badge key={tb.key} variant={tb.variant} className="text-[10px]">
                                  {tb.label}
                                </Badge>
                              ))
                            ) : (
                              <span className="text-xs text-[var(--color-text-tertiary)]">-</span>
                            )}
                          </div>
                        </TableCell>
                        <TableCell>
                          <div className="flex flex-wrap items-center gap-1 max-w-xs">
                            {actionList.length > 0 ? (
                              actionList.map((act) => (
                                <div key={act.id} className="flex items-center gap-0.5">
                                  <Button
                                    variant={actionButtonVariant(act.button_style)}
                                    size="sm"
                                    onClick={() => runExtensionWithLog(ext.name, act.id)}
                                    disabled={!ext.enabled}
                                    title={ext.enabled ? `运行 action: ${act.id}` : '扩展已禁用'}
                                  >
                                    <Play className="h-3 w-3" />
                                    {act.label || act.id}
                                  </Button>
                                  {ext.env_path && ext.enabled && (
                                    <Button
                                      variant="default"
                                      size="sm"
                                      className="px-1.5"
                                      onClick={() => {
                                        setEnvDrawerExt(ext.name)
                                        setEnvDrawerAction(act.id)
                                        setEnvDrawerPath(ext.env_path)
                                      }}
                                      title="编辑运行参数"
                                    >
                                      <Settings2 className="h-3 w-3" />
                                    </Button>
                                  )}
                                </div>
                              ))
                            ) : (
                              <div className="flex items-center gap-0.5">
                                <span className="text-xs text-[var(--color-text-tertiary)] px-1">无手动操作</span>
                                {ext.env_path && ext.enabled && (
                                  <Button
                                    variant="default"
                                    size="sm"
                                    className="px-1.5"
                                    onClick={() => {
                                      setEnvDrawerExt(ext.name)
                                      setEnvDrawerAction(undefined)
                                      setEnvDrawerPath(ext.env_path)
                                    }}
                                    title="编辑运行参数"
                                  >
                                    <Settings2 className="h-3 w-3" />
                                  </Button>
                                )}
                              </div>
                            )}
                          </div>
                        </TableCell>
                        <TableCell className="text-right text-xs font-mono">
                          <span className="text-[var(--color-text-primary)]">{ext.run_count ?? 0}</span>
                          {' / '}
                          <span className="text-[var(--color-text-success)]">{ext.success_count ?? 0}</span>
                          {' / '}
                          <span className="text-[var(--color-text-error)]">{ext.fail_count ?? 0}</span>
                        </TableCell>
                        <TableCell className="text-xs text-[var(--color-text-tertiary)]">
                          {ext.last_run_at || '-'}
                          {ext.last_status && (
                            <Badge
                              variant={
                                ext.last_status === 'success' ? 'success'
                                  : ext.last_status === 'failed' ? 'danger'
                                  : 'secondary'
                              }
                              className="ml-1 text-[10px]"
                            >
                              {ext.last_status}
                            </Badge>
                          )}
                        </TableCell>
                        <TableCell className="text-right">
                          <div className="flex items-center justify-end gap-1">
                            {/* E-09-001: 编辑扩展 meta 配置 */}
                            <Button
                              variant="default"
                              size="sm"
                              onClick={() => handleEditExtension(ext.name)}
                              title="编辑扩展配置"
                            >
                              <Pencil className="h-3.5 w-3.5" />
                            </Button>
                            {/* E-09-001: 删除扩展（带确认） */}
                            <Button
                              variant="danger"
                              size="sm"
                              onClick={() => setShowExtDeleteDialog(ext.name)}
                              title="删除扩展"
                            >
                              <Trash2 className="h-3.5 w-3.5" />
                            </Button>
                            <Button
                              variant="default"
                              size="sm"
                              onClick={() => { setExtLogExt(ext.name); setExtLogSelectedRunId(null) }}
                              title="查看运行历史与日志"
                            >
                              <FileText className="h-3.5 w-3.5" />
                              日志
                            </Button>
                          </div>
                        </TableCell>
                      </TableRow>
                    )
                  })}
                </TableBody>
              </Table>
            </div>
          )}
        </TabsContent>

        {/* 历史 — 启动历史 + 死亡历史 */}
        <TabsContent value="history">
          <div className="space-y-4">
            {/* 启动历史 */}
            <Card>
              <CardHeader>
                <div className="flex items-center justify-between">
                  <CardTitle>{t.service.startupHistory}</CardTitle>
                  <span className="text-sm text-[var(--color-text-tertiary)]">{t.service.recent20}</span>
                </div>
              </CardHeader>
              <CardContent>
                {historyEntries.length === 0 ? (
                  <p className="text-center text-[var(--color-text-tertiary)] py-8">{t.common.noData}</p>
                ) : (
                  <Table>
                    <TableHeader>
                      <TableRow>
                        <TableHead>时间</TableHead>
                        <TableHead>PID</TableHead>
                        <TableHead>运行时长</TableHead>
                        <TableHead>退出码</TableHead>
                        <TableHead>原因</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {historyEntries.map((entry, idx) => (
                        <TableRow key={`${entry.time}-${idx}`}>
                          <TableCell className="text-xs">{entry.time}</TableCell>
                          <TableCell className="font-mono text-xs">{entry.pid || '-'}</TableCell>
                          <TableCell className="text-xs">
                            {entry.duration_seconds > 0 ? `${entry.duration_seconds}s` : '-'}
                          </TableCell>
                          <TableCell className="font-mono text-xs">{entry.exit_code}</TableCell>
                          <TableCell className="text-xs text-[var(--color-text-secondary)]">{entry.reason || '-'}</TableCell>
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                )}
              </CardContent>
            </Card>

            {/* 死亡历史 */}
            <Card>
              <CardHeader>
                <CardTitle>{t.service.deathHistory}</CardTitle>
              </CardHeader>
              <CardContent>
                {deathEntries.length === 0 ? (
                  <p className="text-center text-[var(--color-text-tertiary)] py-8">{t.common.noData}</p>
                ) : (
                  <Table>
                    <TableHeader>
                      <TableRow>
                        <TableHead>时间</TableHead>
                        <TableHead>PID</TableHead>
                        <TableHead>退出码</TableHead>
                        <TableHead>原因</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {deathEntries.map((entry, idx) => (
                        <TableRow key={`death-${entry.time}-${idx}`}>
                          <TableCell className="text-xs">{entry.time}</TableCell>
                          <TableCell className="font-mono text-xs">{entry.pid || '-'}</TableCell>
                          <TableCell className="font-mono text-xs">
                            <Badge variant={entry.exit_code === 0 ? 'success' : 'danger'}>
                              {entry.exit_code}
                            </Badge>
                          </TableCell>
                          <TableCell className="text-xs text-[var(--color-text-secondary)]">{entry.reason || '-'}</TableCell>
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                )}
              </CardContent>
            </Card>
          </div>
        </TabsContent>
      </Tabs>

      {/* 发送信号对话框 */}
      {showSignalDialog && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center"
          role="dialog"
          aria-modal="true"
          aria-label={t.service.sendSignal}
        >
          <div className="fixed inset-0 bg-black/60 backdrop-blur-sm" onClick={() => setShowSignalDialog(false)} />
          <div className="relative z-10 w-full max-w-lg rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] p-6 shadow-[var(--shadow-lg)]">
            <DialogHeader>
              <DialogTitle>{t.service.sendSignal}</DialogTitle>
            </DialogHeader>
            <div className="space-y-3 py-4">
              {/* E-03-2 修复：展示 service.yaml 中配置的 signals 快捷按钮（reload / rotate_logs / graceful_quit） */}
              {(service.config?.signals?.reload || service.config?.signals?.rotate_logs || service.config?.signals?.graceful_quit) && (
                <div className="space-y-1.5">
                  <div className="text-xs text-[var(--color-text-tertiary)]">已配置快捷信号</div>
                  <div className="flex flex-wrap gap-2">
                    {service.config?.signals?.reload && (
                      <Button
                        variant="default"
                        size="sm"
                        disabled={signalMutation.isPending}
                        onClick={() => signalMutation.mutate(service.config!.signals!.reload!)}
                      >
                        Reload ({service.config.signals.reload})
                      </Button>
                    )}
                    {service.config?.signals?.rotate_logs && (
                      <Button
                        variant="default"
                        size="sm"
                        disabled={signalMutation.isPending}
                        onClick={() => signalMutation.mutate(service.config!.signals!.rotate_logs!)}
                      >
                        Rotate Logs ({service.config.signals.rotate_logs})
                      </Button>
                    )}
                    {service.config?.signals?.graceful_quit && (
                      <Button
                        variant="default"
                        size="sm"
                        disabled={signalMutation.isPending}
                        onClick={() => signalMutation.mutate(service.config!.signals!.graceful_quit!)}
                      >
                        Graceful Quit ({service.config.signals.graceful_quit})
                      </Button>
                    )}
                  </div>
                </div>
              )}
              <Input
                value={signalInput}
                onChange={(e) => setSignalInput(e.target.value)}
                placeholder="信号名称 (如 HUP, USR1, TERM)"
              />
            </div>
            <DialogFooter>
              <Button variant="default" onClick={() => setShowSignalDialog(false)}>{t.common.cancel}</Button>
              <Button variant="primary" onClick={() => signalMutation.mutate(signalInput)} disabled={signalMutation.isPending}>
                {t.service.sendSignal}
              </Button>
            </DialogFooter>
          </div>
        </div>
      )}

      {/* 导出对话框 — 默认导出 + 按规则文件导出 */}
      {showExportDialog && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center"
          role="dialog"
          aria-modal="true"
          aria-label={t.service.export}
        >
          <div className="fixed inset-0 bg-black/60 backdrop-blur-sm" />
          <div className="relative z-10 w-full max-w-md rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] p-6 shadow-[var(--shadow-lg)]">
            <DialogHeader>
              <DialogTitle>{t.service.export}</DialogTitle>
            </DialogHeader>
            <div className="space-y-3 py-2">
              {/* 默认导出 */}
              <button
                className="flex w-full items-center justify-between rounded-md border border-[var(--color-border-primary)] px-4 py-3 text-left hover:bg-[var(--color-surface-tertiary)]"
                onClick={() => handleExport('default')}
              >
                <div>
                  <div className="text-sm font-medium text-[var(--color-text-primary)]">默认导出</div>
                  <div className="text-xs text-[var(--color-text-secondary)]">
                    使用内置规则（排除 data/ 目录）
                  </div>
                </div>
                <Download className="h-4 w-4 text-[var(--color-text-secondary)]" />
              </button>

              {/* 分隔线 + 规则导出 */}
              {exportProfilesLoading ? (
                <div className="py-2 text-center text-sm text-[var(--color-text-secondary)]">加载中…</div>
              ) : (
                exportProfiles
                  .filter((p) => p.name !== 'default')
                  .map((p) => (
                    <button
                      key={p.name}
                      className="flex w-full items-center justify-between rounded-md border border-[var(--color-border-primary)] px-4 py-3 text-left hover:bg-[var(--color-surface-tertiary)]"
                      onClick={() => handleExport(p.name)}
                    >
                      <div>
                        <div className="text-sm font-medium text-[var(--color-text-primary)]">
                          {p.name}
                        </div>
                        <div className="text-xs text-[var(--color-text-secondary)]">
                          package.{p.name}.yaml
                        </div>
                      </div>
                      <Download className="h-4 w-4 text-[var(--color-text-secondary)]" />
                    </button>
                  ))
              )}

              {/* 无额外规则文件时的提示 */}
              {!exportProfilesLoading && exportProfiles.filter((p) => p.name !== 'default').length === 0 && (
                <div className="rounded-md border border-dashed border-[var(--color-border-primary)] px-4 py-3 text-center text-xs text-[var(--color-text-secondary)]">
                  未发现自定义规则文件（package.*.yaml），仅支持默认导出
                </div>
              )}
            </div>
            <DialogFooter>
              <Button variant="default" onClick={() => setShowExportDialog(false)}>{t.common.cancel}</Button>
            </DialogFooter>
          </div>
        </div>
      )}

      {/* 删除确认对话框 — REQ-2.9.12: 危险操作点击遮罩不关闭 */}
      {showDeleteDialog && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center"
          role="dialog"
          aria-modal="true"
          aria-label={t.service.delete}
        >
          <div className="fixed inset-0 bg-black/60 backdrop-blur-sm" />
          <div className="relative z-10 w-full max-w-lg rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] p-6 shadow-[var(--shadow-lg)]">
            <DialogHeader>
              <DialogTitle>{t.service.delete}</DialogTitle>
            </DialogHeader>
            <p className="text-sm text-[var(--color-text-secondary)]">
              确定要删除服务 <span className="font-semibold text-[var(--color-text-primary)]">{serviceName}</span> 吗？此操作不可恢复。
            </p>
            <DialogFooter>
              <Button variant="default" onClick={() => setShowDeleteDialog(false)}>{t.common.cancel}</Button>
              <Button variant="danger" onClick={() => deleteMutation.mutate()} disabled={deleteMutation.isPending}>
                {t.service.delete}
              </Button>
            </DialogFooter>
          </div>
        </div>
      )}

      {/* 强制停止确认弹窗 — 危险操作，点击遮罩不关闭 */}
      {showForceStopDialog && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center"
          role="dialog"
          aria-modal="true"
          aria-label={t.service.forceStop}
        >
          <div className="fixed inset-0 bg-black/60 backdrop-blur-sm" />
          <div className="relative z-10 w-full max-w-sm rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] p-6 shadow-md">
            <DialogHeader>
              <DialogTitle>{t.service.forceStop}</DialogTitle>
            </DialogHeader>
            <p className="text-sm text-[var(--color-text-secondary)]">
              确定要强制停止服务 <span className="font-semibold text-[var(--color-text-primary)]">{serviceName}</span> 吗？将直接发送 SIGKILL 信号，可能导致数据损坏。
            </p>
            <DialogFooter>
              <Button variant="default" onClick={() => setShowForceStopDialog(false)}>{t.common.cancel}</Button>
              <Button
                variant="danger"
                onClick={() => {
                  forceStopMutation.mutate()
                  setShowForceStopDialog(false)
                }}
                disabled={forceStopMutation.isPending}
              >
                {t.service.forceStop}
              </Button>
            </DialogFooter>
          </div>
        </div>
      )}

      {/* 扩展创建/编辑对话框 — 可视化表单，头部含保存按钮 */}
      {showExtFormDialog && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center"
          role="dialog"
          aria-modal="true"
          aria-label={editingExtName ? `编辑扩展: ${editingExtName}` : '添加扩展'}
        >
          <div className="fixed inset-0 bg-black/60 backdrop-blur-sm" onClick={() => setShowExtFormDialog(false)} />
          <div className="relative z-10 w-full max-w-2xl max-h-[80vh] flex flex-col rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] shadow-md">
            {/* 头部 — 含标题与操作按钮（保存/关闭） */}
            <div className="flex items-center justify-between border-b border-[var(--color-border-primary)] px-5 py-3 shrink-0">
              <div className="flex items-center gap-2">
                <Puzzle className="h-4 w-4 text-[var(--color-text-tertiary)]" />
                <h3 className="text-sm font-semibold text-[var(--color-text-primary)]">
                  {editingExtName ? `编辑扩展: ${editingExtName}` : '添加扩展'}
                </h3>
              </div>
              <div className="flex items-center gap-1">
                <Button
                  variant="primary"
                  size="sm"
                  onClick={handleSaveExtension}
                  disabled={createExtMutation.isPending || updateExtMutation.isPending}
                >
                  {createExtMutation.isPending || updateExtMutation.isPending ? (
                    <Loader2 className="h-3.5 w-3.5 animate-spin" />
                  ) : (
                    <Download className="h-3.5 w-3.5" />
                  )}
                  保存
                </Button>
                <button
                  onClick={() => setShowExtFormDialog(false)}
                  className="rounded-sm p-1 text-[var(--color-text-tertiary)] hover:text-[var(--color-text-primary)] hover:bg-[var(--color-surface-hover)]"
                >
                  <X className="h-4 w-4" />
                </button>
              </div>
            </div>
            {/* 可视化表单区域 */}
            <div className="flex-1 overflow-y-auto p-4 space-y-4">
              {/* 基本信息 */}
              <div className="space-y-3">
                <div className="text-xs font-semibold text-[var(--color-text-tertiary)] uppercase tracking-wide">基本信息</div>
                <div className="grid grid-cols-2 gap-3">
                  <div>
                    <label className="text-xs text-[var(--color-text-tertiary)]">扩展名称 <span className="text-[var(--color-brand-primary)]">*</span></label>
                    <Input
                      value={extForm?.name ?? ''}
                      onChange={(e) => setExtForm(f => f ? { ...f, name: e.target.value } : f)}
                      className="mt-1 h-8 text-sm font-mono"
                      placeholder="my-extension"
                      disabled={!!editingExtName}
                    />
                  </div>
                  <div>
                    <label className="text-xs text-[var(--color-text-tertiary)]">版本</label>
                    <Input
                      value={extForm?.version ?? ''}
                      onChange={(e) => setExtForm(f => f ? { ...f, version: e.target.value } : f)}
                      className="mt-1 h-8 text-sm font-mono"
                      placeholder="1.0.0"
                    />
                  </div>
                </div>
                <div>
                  <label className="text-xs text-[var(--color-text-tertiary)]">描述</label>
                  <Input
                    value={extForm?.description ?? ''}
                    onChange={(e) => setExtForm(f => f ? { ...f, description: e.target.value } : f)}
                    className="mt-1 h-8 text-sm"
                    placeholder="扩展描述（可选）"
                  />
                </div>
              </div>

              {/* 执行配置 */}
              <div className="space-y-3">
                <div className="text-xs font-semibold text-[var(--color-text-tertiary)] uppercase tracking-wide">执行配置</div>
                <div className="grid grid-cols-2 gap-3">
                  <div>
                    <label className="text-xs text-[var(--color-text-tertiary)]">入口脚本</label>
                    <Input
                      value={extForm?.entry ?? ''}
                      onChange={(e) => setExtForm(f => f ? { ...f, entry: e.target.value } : f)}
                      className="mt-1 h-8 text-sm font-mono"
                      placeholder="run.sh"
                    />
                  </div>
                  <div>
                    <label className="text-xs text-[var(--color-text-tertiary)]">运行时</label>
                    <Input
                      value={extForm?.runtime ?? ''}
                      onChange={(e) => setExtForm(f => f ? { ...f, runtime: e.target.value } : f)}
                      className="mt-1 h-8 text-sm font-mono"
                      placeholder="bash / sh / python3 / node 或绝对路径"
                      list="ext-form-runtime-options"
                    />
                    <datalist id="ext-form-runtime-options">
                      {runtimeOptions.filter((o) => o.value).map((o) => (
                        <option key={o.value} value={o.value} />
                      ))}
                    </datalist>
                  </div>
                  <div>
                    <label className="text-xs text-[var(--color-text-tertiary)]">超时(秒,1-1800)</label>
                    <Input
                      type="number"
                      min={1}
                      max={1800}
                      value={extForm?.timeout_seconds ?? 600}
                      onChange={(e) => {
                        let v = Number(e.target.value) || 600
                        if (v > 1800) v = 1800
                        if (v < 1) v = 1
                        setExtForm(f => f ? { ...f, timeout_seconds: v } : f)
                      }}
                      className="mt-1 h-8 text-sm"
                    />
                  </div>
                  <div>
                    <label className="text-xs text-[var(--color-text-tertiary)]">并发策略</label>
                    <Select
                      className="mt-1 w-full"
                      value={extForm?.concurrency?.startsWith('debounce:') ? 'debounce' : (extForm?.concurrency ?? 'replace')}
                      onChange={(e) => {
                        const v = e.target.value
                        setExtForm(f => f ? { ...f, concurrency: v === 'debounce' ? 'debounce:5s' : v } : f)
                      }}
                      options={[
                        { value: 'replace', label: 'replace — 替换(新任务终止旧任务)' },
                        { value: 'serialize', label: 'serialize — 串行排队' },
                        { value: 'parallel', label: 'parallel — 并行执行' },
                        { value: 'debounce', label: 'debounce — 防抖（自定义秒数）' },
                      ]}
                    />
                    {extForm?.concurrency?.startsWith('debounce:') && (
                      <div className="mt-1.5 flex items-center gap-2">
                        <span className="text-xs text-[var(--color-text-tertiary)]">防抖秒数</span>
                        <Input
                          type="number"
                          min={1}
                          max={3600}
                          value={parseInt(extForm.concurrency.replace(/^debounce:|s$/g, ''), 10) || 5}
                          onChange={(e) => {
                            const sec = Math.max(1, Number(e.target.value) || 5)
                            setExtForm(f => f ? { ...f, concurrency: `debounce:${sec}s` } : f)
                          }}
                          className="h-7 w-24 text-xs"
                        />
                        <span className="text-xs text-[var(--color-text-tertiary)]">秒</span>
                      </div>
                    )}
                  </div>
                </div>

                {/* §2.2.13: 执行身份 — User 模式与 UID 模式互斥，留空则继承服务身份 */}
                <div className="mt-3 border-t border-[var(--color-border-secondary)] pt-3">
                  <div className="flex items-center justify-between">
                    <label className="text-xs text-[var(--color-text-tertiary)]">执行身份</label>
                    <div className="flex gap-1">
                      <button
                        type="button"
                        onClick={() => setExtForm(f => f ? { ...f, identityMode: 'user' } : f)}
                        className={`px-2.5 py-1 text-xs rounded border transition-colors ${extForm?.identityMode === 'user' ? 'bg-[var(--color-btn-primary-bg)] text-[var(--color-btn-primary-text)] border-[var(--color-btn-primary-bg)]' : 'border-[var(--color-border-secondary)] text-[var(--color-text-secondary)] hover:bg-[var(--color-bg-secondary)]'}`}
                      >
                        按用户名（run_as）
                      </button>
                      <button
                        type="button"
                        onClick={() => setExtForm(f => f ? { ...f, identityMode: 'uid' } : f)}
                        className={`px-2.5 py-1 text-xs rounded border transition-colors ${extForm?.identityMode === 'uid' ? 'bg-[var(--color-btn-primary-bg)] text-[var(--color-btn-primary-text)] border-[var(--color-btn-primary-bg)]' : 'border-[var(--color-border-secondary)] text-[var(--color-text-secondary)] hover:bg-[var(--color-bg-secondary)]'}`}
                      >
                        按 UID（run_as_uid）
                      </button>
                    </div>
                  </div>
                  <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">
                    {extForm?.identityMode === 'uid'
                      ? '直接指定数字 uid/gid，不依赖 /etc/passwd（适用于 NAS 固定 uid 服务）；留空则继承服务身份'
                      : '通过用户名查找（需存在于 /etc/passwd）；留空则继承服务身份'}
                  </p>
                  {extForm?.identityMode === 'uid' ? (() => {
                    const extIdentityErrs = validateIdentity({
                      identityMode: 'uid',
                      run_as_uid: extForm.run_as_uid,
                      run_as_gid: extForm.run_as_gid,
                      run_as_groups: extForm.run_as_groups,
                    })
                    return (
                    <div className="mt-2 grid grid-cols-3 gap-3">
                      <div>
                        <Input
                          type="number"
                          value={extForm.run_as_uid ?? ''}
                          onChange={(e) => setExtForm(f => f ? { ...f, run_as_uid: e.target.value } : f)}
                          className="h-8 text-sm font-mono"
                          placeholder="UID"
                        />
                        {extIdentityErrs.run_as_uid && (
                          <p className="mt-1 text-xs text-[var(--color-text-error)]">{extIdentityErrs.run_as_uid}</p>
                        )}
                      </div>
                      <div>
                        <Input
                          type="number"
                          value={extForm.run_as_gid ?? ''}
                          onChange={(e) => setExtForm(f => f ? { ...f, run_as_gid: e.target.value } : f)}
                          className="h-8 text-sm font-mono"
                          placeholder="GID（留空=UID）"
                        />
                        {extIdentityErrs.run_as_gid && (
                          <p className="mt-1 text-xs text-[var(--color-text-error)]">{extIdentityErrs.run_as_gid}</p>
                        )}
                      </div>
                      <div>
                        <Input
                          value={extForm.run_as_groups ?? ''}
                          onChange={(e) => setExtForm(f => f ? { ...f, run_as_groups: e.target.value } : f)}
                          className="h-8 text-sm font-mono"
                          placeholder="补充组（逗号分隔）"
                        />
                        {extIdentityErrs.run_as_groups && (
                          <p className="mt-1 text-xs text-[var(--color-text-error)]">{extIdentityErrs.run_as_groups}</p>
                        )}
                      </div>
                    </div>
                    )
                  })() : (
                    <div className="mt-2">
                      <Input
                        value={extForm?.run_as ?? ''}
                        onChange={(e) => setExtForm(f => f ? { ...f, run_as: e.target.value } : f)}
                        className="h-8 text-sm font-mono"
                        placeholder="root（留空继承服务用户）"
                      />
                    </div>
                  )}
                </div>
              </div>

              {/* 触发器 */}
              <div className="space-y-3">
                <div className="text-xs font-semibold text-[var(--color-text-tertiary)] uppercase tracking-wide">触发器</div>
                <div>
                  <label className="text-xs text-[var(--color-text-tertiary)]">手动触发 (on_demand)</label>
                  <div className="mt-1">
                    <button
                      type="button"
                      onClick={() => setExtForm(f => f ? { ...f, triggers_on_demand: !f.triggers_on_demand } : f)}
                      className={`flex items-center gap-2 px-3 py-1.5 rounded-md text-sm border transition-colors ${
                        extForm?.triggers_on_demand
                          ? 'border-[var(--color-brand-primary)] bg-[var(--color-brand-primary)]/10 text-[var(--color-brand-primary)]'
                          : 'border-[var(--color-border-secondary)] text-[var(--color-text-tertiary)]'
                      }`}
                    >
                      {extForm?.triggers_on_demand ? <ToggleRight className="h-4 w-4" /> : <ToggleLeft className="h-4 w-4" />}
                      {extForm?.triggers_on_demand ? '已启用' : '已禁用'}
                    </button>
                  </div>
                </div>
              </div>
            </div>
          </div>
        </div>
      )}

      {/* 扩展删除确认对话框 */}
      {showExtDeleteDialog && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center"
          role="dialog"
          aria-modal="true"
          aria-label="删除扩展"
        >
          <div className="fixed inset-0 bg-black/60 backdrop-blur-sm" />
          <div className="relative z-10 w-full max-w-sm rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] p-6 shadow-md">
            <DialogHeader>
              <DialogTitle>删除扩展</DialogTitle>
            </DialogHeader>
            <p className="text-sm text-[var(--color-text-secondary)]">
              确定要删除扩展 <span className="font-semibold text-[var(--color-text-primary)]">{showExtDeleteDialog}</span> 吗？此操作不可撤销，将删除扩展目录及所有文件。
            </p>
            <DialogFooter>
              <Button variant="default" onClick={() => setShowExtDeleteDialog(null)}>{t.common.cancel}</Button>
              <Button
                variant="danger"
                onClick={() => deleteExtMutation.mutate(showExtDeleteDialog)}
                disabled={deleteExtMutation.isPending}
              >
                {deleteExtMutation.isPending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Trash2 className="h-3.5 w-3.5" />}
                删除
              </Button>
            </DialogFooter>
          </div>
        </div>
      )}

      {/* 扩展运行日志对话框 — 统一左右分栏：左侧运行列表 + 右侧日志内容 */}
      {extLogExt && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center"
          role="dialog"
          aria-modal="true"
          aria-label={`扩展运行日志 ${extLogExt}`}
        >
          <div className="fixed inset-0 bg-black/60 backdrop-blur-sm" onClick={() => { setExtLogExt(null); setExtLogSelectedRunId(null) }} />
          <div className="relative z-10 w-full max-w-5xl max-h-[85vh] flex flex-col rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] shadow-md">
            {/* 头部 */}
            <div className="flex items-center justify-between border-b border-[var(--color-border-primary)] px-5 py-3 shrink-0">
              <div className="flex items-center gap-2">
                <FileText className="h-4 w-4 text-[var(--color-text-tertiary)]" />
                <h3 className="text-sm font-semibold text-[var(--color-text-primary)]">扩展运行日志</h3>
                <Badge variant="secondary" className="font-mono text-xs">{extLogExt}</Badge>
              </div>
              <div className="flex items-center gap-1">
                <button
                  onClick={() => {
                    if (!extSelectedRunId) return
                    apiDelete(`/api/extensions/runs/${encodeURIComponent(extSelectedRunId)}/logs`)
                      .then(() => {
                        resetExtRunLogs()
                      })
                      .catch((err) => {
                        toast.error(getErrorMessage(err, '清空日志失败'))
                      })
                  }}
                  disabled={!extSelectedRunId}
                  className="text-xs text-[var(--color-text-tertiary)] hover:text-[var(--color-text-primary)] hover:bg-[var(--color-surface-hover)] rounded px-2 py-1 flex items-center gap-1 disabled:opacity-40 disabled:cursor-not-allowed"
                  title="清空当前运行的日志"
                >
                  <Eraser className="h-3.5 w-3.5" /> 清空日志
                </button>
                <button
                  onClick={() => {
                    apiDelete(`/api/extensions/runs?service_name=${encodeURIComponent(serviceName)}&extension_name=${encodeURIComponent(extLogExt!)}`)
                      .then(() => {
                        queryClient.invalidateQueries({ queryKey: ['service-ext-runs', serviceName, extLogExt] })
                        setExtLogSelectedRunId(null)
                      })
                      .catch((err) => {
                        toast.error(getErrorMessage(err, '清空运行记录失败'))
                      })
                  }}
                  disabled={extRuns.length === 0}
                  className="text-xs text-[var(--color-text-tertiary)] hover:text-[var(--color-text-error)] hover:bg-[var(--color-surface-hover)] rounded px-2 py-1 flex items-center gap-1 disabled:opacity-40 disabled:cursor-not-allowed"
                  title="清空所有运行记录（仅终态）"
                >
                  <Trash2 className="h-3.5 w-3.5" /> 清空记录
                </button>
                <button
                  onClick={() => { setExtLogExt(null); setExtLogSelectedRunId(null) }}
                  className="rounded-sm p-1 text-[var(--color-text-tertiary)] hover:text-[var(--color-text-primary)] hover:bg-[var(--color-surface-hover)]"
                >
                  <X className="h-4 w-4" />
                </button>
              </div>
            </div>
            {/* 左右分栏内容 */}
            <div className="flex flex-1 overflow-hidden">
              {/* 左侧：运行记录列表 */}
              <div className="w-64 shrink-0 border-r border-[var(--color-border-secondary)] overflow-auto bg-[var(--color-bg-tertiary)]">
                {extRunsLoading ? (
                  <div className="flex items-center justify-center py-8 text-sm text-[var(--color-text-tertiary)]">
                    <Loader2 className="h-4 w-4 animate-spin mr-2" />加载中...
                  </div>
                ) : extRuns.length === 0 ? (
                  <div className="flex items-center justify-center py-8 text-sm text-[var(--color-text-tertiary)]">
                    暂无运行记录
                  </div>
                ) : (
                  <div className="py-1">
                    {extRuns.slice(0, 50).map((run) => {
                      const isActive = run.run_id === extSelectedRunId
                      return (
                        <button
                          key={run.run_id}
                          onClick={() => setExtLogSelectedRunId(run.run_id)}
                          className={`w-full text-left px-3 py-2 border-b border-[var(--color-border-secondary)] transition-colors ${
                            isActive
                              ? 'bg-[var(--color-surface-hover)] border-l-2 border-l-[var(--color-brand-primary)]'
                              : 'hover:bg-[var(--color-surface-hover)]'
                          }`}
                        >
                          <div className="flex items-center justify-between gap-1">
                            <span className="text-xs font-mono text-[var(--color-text-tertiary)]">
                              {run.run_id.slice(0, 8)}
                            </span>
                            {run.state === 'running' || run.state === 'pending' ? (
                              <span className="flex items-center gap-1 text-[10px] text-[var(--color-brand-primary)]">
                                <Loader2 className="h-2.5 w-2.5 animate-spin" />
                                {run.progress ?? 0}%
                              </span>
                            ) : (() => {
                              const meta = getTaskStatusMeta(run.state)
                              return (
                                <span className={`text-[10px] font-medium ${meta.textClass}`}>
                                  {meta.label}
                                </span>
                              )
                            })()}
                          </div>
                          <div className="text-[10px] text-[var(--color-text-tertiary)] mt-0.5 truncate" title={`${run.action_id ? run.action_id + ' · ' : ''}${run.started_at ? new Date(run.started_at).toLocaleString('zh-CN') : '-'}`}>
                            {run.action_id ? `${run.action_id} · ` : ''}
                            {run.started_at ? new Date(run.started_at).toLocaleString('zh-CN') : '-'}
                          </div>
                          {run.result_msg && (
                            <div className="text-[10px] text-[var(--color-text-secondary)] mt-0.5 truncate" title={run.result_msg}>
                              {run.result_msg}
                            </div>
                          )}
                        </button>
                      )
                    })}
                  </div>
                )}
              </div>
              {/* 右侧：日志内容 */}
              <div className="flex-1 flex flex-col overflow-hidden">
                {/* 选中 run 的状态栏 */}
                {extSelectedRun && (
                  <div className="flex items-center gap-2 px-4 py-2 border-b border-[var(--color-border-secondary)] bg-[var(--color-surface-primary)] shrink-0">
                    {(() => {
                      const meta = getTaskStatusMeta(extSelectedRun.state)
                      return (
                        <Badge variant={meta.variant}>
                          {extSelectedRun.state === 'running' || extSelectedRun.state === 'pending' ? (
                            <span className="flex items-center gap-1">
                              <Loader2 className="h-3 w-3 animate-spin" />
                              {meta.label} {extSelectedRun.progress ?? 0}%
                            </span>
                          ) : meta.label}
                        </Badge>
                      )
                    })()}
                    <span className="text-xs text-[var(--color-text-tertiary)] font-mono">
                      {extSelectedRun.action_id || 'default'}
                    </span>
                    <span className="text-xs text-[var(--color-text-tertiary)]">
                      {extSelectedRun.started_at}
                    </span>
                    {extSelectedRun.result_msg && (
                      <span className="text-xs text-[var(--color-text-secondary)] truncate flex-1" title={extSelectedRun.result_msg}>
                        {extSelectedRun.result_msg}
                      </span>
                    )}
                    <Link
                      to={`/extensions/${encodeURIComponent(extLogExt)}?service=${encodeURIComponent(serviceName)}`}
                      className="text-xs text-[var(--color-brand-primary)] hover:underline shrink-0"
                      onClick={() => { setExtLogExt(null); setExtLogSelectedRunId(null) }}
                    >
                      扩展详情 →
                    </Link>
                  </div>
                )}
                {/* 日志文本 */}
                <div className="flex-1 overflow-auto p-4">
                  {extRunLogsLoading ? (
                    <div className="flex items-center justify-center py-8 text-sm text-[var(--color-text-tertiary)]">
                      <Loader2 className="h-4 w-4 animate-spin mr-2" />加载中...
                    </div>
                  ) : !extSelectedRunId ? (
                    <div className="flex items-center justify-center py-8 text-sm text-[var(--color-text-tertiary)]">
                      该扩展暂无运行记录
                    </div>
                  ) : (extRunLogsData?.lines?.length ?? 0) > 0 ? (
                    <pre className="whitespace-pre-wrap break-all text-xs font-mono text-[var(--color-text-secondary)] leading-relaxed">
                      {extRunLogsData!.lines.join('\n')}
                    </pre>
                  ) : (
                    <div className="flex items-center justify-center py-8 text-sm text-[var(--color-text-tertiary)]">
                      此次运行无日志输出
                    </div>
                  )}
                </div>
              </div>
            </div>
          </div>
        </div>
      )}

      {/* 运行时参数编辑抽屉 — 服务级扩展 */}
      {envDrawerExt && (
        <EnvParamsDrawer
          open={!!envDrawerExt}
          onOpenChange={(v) => { if (!v) setEnvDrawerExt(null) }}
          extensionName={envDrawerExt}
          serviceName={serviceName}
          envPath={envDrawerPath}
          action={envDrawerAction}
        />
      )}
    </div>
  )
}

// ===== 端口列表组件 =====

/** 构造可访问的 URL（0.0.0.0/:: → 当前页面 host，确保远程访问可用） */
function buildPortUrl(scheme: 'http' | 'https', address: string, port: number): string {
  let host = address
  // 监听所有地址的服务，用当前页面 host（远程访问时为 NAS IP，而非浏览器本机 127.0.0.1）
  if (host === '0.0.0.0' || host === '::' || host === '') host = window.location.hostname
  // IPv6 地址需要加方括号
  if (host.includes(':') && !host.startsWith('[')) host = `[${host}]`
  // 默认端口省略
  if ((scheme === 'http' && port === 80) || (scheme === 'https' && port === 443)) {
    return `${scheme}://${host}`
  }
  return `${scheme}://${host}:${port}`
}

/** 端口列表：按协议族分组展示，HTTP 端口由浏览器探测判定，可点击访问 */
function PortList({ ports }: { ports: PortInfo[] }) {
  const probedPorts = useHTTPProbe(ports)

  // 按协议族分组：TCP (tcp+tcp6) / UDP (udp+udp6)
  const tcpPorts = probedPorts.filter((p) => p.protocol.startsWith('tcp'))
  const udpPorts = probedPorts.filter((p) => p.protocol.startsWith('udp'))
  // 端口去重（同一端口可能同时有 tcp/tcp6 条目）
  const dedup = (list: ProbedPortInfo[]) => {
    const seen = new Set<string>()
    return list.filter((p) => {
      const key = `${p.protocol}-${p.address}-${p.port}`
      if (seen.has(key)) return false
      seen.add(key)
      return true
    })
  }
  const tcp = dedup(tcpPorts).sort((a, b) => {
    // HTTP 端口优先
    if (a.is_http !== b.is_http) return a.is_http ? -1 : 1
    return a.port - b.port
  })
  const udp = dedup(udpPorts).sort((a, b) => a.port - b.port)

  const renderPort = (p: ProbedPortInfo, isTcp: boolean) => {
    // 使用前端探测结果判定 HTTP
    const url = (isTcp && p.is_http) ? buildPortUrl('http', p.address, p.port) : null
    const addrDisplay = p.address === '0.0.0.0' ? '*' : p.address === '::' ? '*' : p.address
    return (
      <div key={`${p.protocol}-${p.address}-${p.port}`} className="flex items-center gap-2 py-1.5 text-sm">
        <span
          className={`inline-flex h-5 w-10 shrink-0 items-center justify-center rounded text-[10px] font-medium ${
            isTcp
              ? 'bg-[var(--color-brand-primary)]/10 text-[var(--color-brand-primary)]'
              : 'bg-[var(--color-accent-warning)]/10 text-[var(--color-accent-warning)]'
          }`}
        >
          {isTcp ? 'TCP' : 'UDP'}
        </span>
        {url ? (
          <a
            href={url}
            target="_blank"
            rel="noopener noreferrer"
            className="inline-flex items-center gap-1 font-mono text-[var(--color-brand-primary)] hover:underline"
            title={`点击访问 ${url}`}
          >
            <span>{addrDisplay}:{p.port}</span>
            <ExternalLink className="h-3 w-3" />
          </a>
        ) : (
          <span className="font-mono text-[var(--color-text-primary)]">
            {addrDisplay}:{p.port}
          </span>
        )}
        {p.protocol.endsWith('6') && (
          <span className="text-[10px] text-[var(--color-text-tertiary)]">IPv6</span>
        )}
      </div>
    )
  }

  return (
    <div className="space-y-3">
      {tcp.length > 0 && (
        <div>
          <div className="mb-1 flex items-center gap-2 text-xs text-[var(--color-text-tertiary)]">
            <Network className="h-3.5 w-3.5" />
            <span>TCP 监听 ({tcp.length})</span>
          </div>
          <div className="divide-y divide-[var(--color-border-secondary)]">
            {tcp.map((p) => renderPort(p, true))}
          </div>
        </div>
      )}
      {udp.length > 0 && (
        <div>
          <div className="mb-1 flex items-center gap-2 text-xs text-[var(--color-text-tertiary)]">
            <Network className="h-3.5 w-3.5" />
            <span>UDP 监听 ({udp.length})</span>
          </div>
          <div className="divide-y divide-[var(--color-border-secondary)]">
            {udp.map((p) => renderPort(p, false))}
          </div>
        </div>
      )}
      {tcp.length === 0 && udp.length === 0 && (
        <p className="py-4 text-center text-sm text-[var(--color-text-tertiary)]">无监听端口</p>
      )}
    </div>
  )
}
