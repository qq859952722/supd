// REQ-U-011, REQ-2.9.10: 设置页面
// 单页滚动 + 左侧分段锚点导航（不用 tab），覆盖 config.yaml 全部字段

import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { apiGet, apiPut, apiPost, apiDelete, apiUpload, apiFetchRaw } from '@/lib/api-client'
import { toast } from '@/components/ui/Toast'
import { Card, CardHeader, CardTitle, CardDescription, CardContent } from '@/components/ui/Card'
import { Button } from '@/components/ui/Button'
import { Input } from '@/components/ui/Input'
import { Select } from '@/components/ui/Select'
import { SkeletonCard } from '@/components/ui/Skeleton'
import { TokenManager } from '@/components/settings/TokenManager'
import { EnvEditorDialog } from '@/components/settings/EnvEditor'
import { t } from '@/lib/i18n'
import { Save, Plus, Trash2, Info, AlertTriangle, Upload, Loader2, RefreshCw } from 'lucide-react'
import { useState, useEffect, useRef } from 'react'
import { getErrorMessage } from '@/lib/error-utils'
import type { OrphanGuardConfig, StorageGuardConfig } from '@/types/guard'

interface RestartDefaults {
  policy: string
  backoff_ms: number
  max_backoff_ms: number
  multiplier: number
  max_retries: number
  reset_after_seconds: number
}

interface AboutInfo {
  version: string
  start_time: string
  work_dir: string
}

export interface SettingsData {
  http_listen: string
  auth_mode: string
  auth_token_configured?: boolean
  local_networks: string[]
  log_level: string
  log_max_size_mb: number
  log_max_files: number
  shutdown_grace_seconds: number
  extension_default_timeout_seconds: number
  extension_hard_limit_seconds: number
  run_history_retention_seconds: number
  file_history_versions: number
  max_upload_size_mb: number
  orphan_guard?: OrphanGuardConfig
  storage_guard?: StorageGuardConfig
  env_files?: string[]
  extension_dirs?: string[]
  defaults?: {
    restart?: RestartDefaults
  }
}

// F-06-002 / F-06-01：保存前跨字段联动校验（纯函数，供 SettingsPage 与单测共享）
export function validateSettingsBeforeSave(
  formState: Partial<SettingsData>,
  authTokenConfigured: boolean,
): { level: 'warning' | 'error'; message: string } | null {
  if (formState.auth_mode === 'always_token' && !authTokenConfigured) {
    return {
      level: 'error',
      message: '当前认证模式为 always_token 但尚未配置 Token，保存后将无法访问 API。请先在下方"Token 管理"生成 Token。',
    }
  }
  // F-06-01 修复：前后端一致的跨字段联动校验（后端要求 hardLimit > defTimeout）
  const defTimeout = formState.extension_default_timeout_seconds ?? 600
  const hardLimit = formState.extension_hard_limit_seconds ?? 1800
  if (hardLimit > 1800 || hardLimit <= defTimeout) {
    return {
      level: 'error',
      message: `扩展硬性超时上限必须大于默认超时 (${defTimeout}s) 且 <= 1800s`,
    }
  }
  const warnPct = formState.storage_guard?.disk_warn_percent ?? 85
  const critPct = formState.storage_guard?.disk_critical_percent ?? 95
  if (critPct <= warnPct || critPct > 99) {
    return {
      level: 'error',
      message: `磁盘严重水位 (${critPct}%) 必须大于告警水位 (${warnPct}%) 且 <= 99%`,
    }
  }
  return null
}

// 左侧锚点导航分段
const sections = [
  { id: 'general', label: '基本设置' },
  { id: 'log', label: '日志设置' },
  { id: 'shutdown', label: '关闭与扩展' },
  { id: 'orphan', label: '孤儿进程治理' },
  { id: 'storage', label: '服务空间防爆盘' },
  { id: 'upload', label: '文件上传' },
  { id: 'restart', label: '默认重启策略' },
  { id: 'envfiles', label: '环境变量文件' },
  { id: 'extdirs', label: '扩展目录' },
  { id: 'token', label: 'Token 管理' },
  { id: 'env', label: '全局环境变量' },
  { id: 'runtime', label: '运行时配置' },
  { id: 'about', label: '关于' },
]

// R-009 修复：重载配置按钮，调用 POST /api/reload 触发热重载
interface ReloadResponse {
  status: string
  message: string
  services: number
  global_extensions: number
  scan_errors: number
  error_details?: Array<{ path: string; message: string }>
}

function ReloadConfigButton() {
  const queryClient = useQueryClient()
  const reloadMutation = useMutation({
    mutationFn: () => apiPost<ReloadResponse>('/api/reload', undefined, true),
    onSuccess: (data) => {
      if (data.status === 'partial') {
        toast.warning(`配置重载完成（部分错误）：${data.scan_errors} 个错误`)
      } else {
        toast.success(`配置已重载（${data.services} 个服务，${data.global_extensions} 个全局扩展）`)
      }
      // 刷新所有相关查询
      queryClient.invalidateQueries({ queryKey: ['settings'] })
      queryClient.invalidateQueries({ queryKey: ['services-list'] })
      queryClient.invalidateQueries({ queryKey: ['extensions'] })
      queryClient.invalidateQueries({ queryKey: ['supd-status'] })
    },
    onError: (err: unknown) => {
      toast.error(getErrorMessage(err, '配置重载失败'))
    },
  })

  return (
    <Button
      variant="default"
      size="sm"
      onClick={() => reloadMutation.mutate()}
      disabled={reloadMutation.isPending}
    >
      {reloadMutation.isPending ? (
        <Loader2 className="h-3.5 w-3.5 animate-spin" />
      ) : (
        <RefreshCw className="h-3.5 w-3.5" />
      )}
      重载配置
    </Button>
  )
}

export default function SettingsPage() {
  const queryClient = useQueryClient()
  const [formState, setFormState] = useState<Partial<SettingsData>>({})
  const [initialized, setInitialized] = useState(false)
  const [activeSection, setActiveSection] = useState('general')
  const sectionRefs = useRef<Record<string, HTMLDivElement | null>>({})

  // E-01-003 修复：添加 isError 分支
  const { data, isLoading, isError } = useQuery({
    queryKey: ['settings'],
    queryFn: () => apiGet<SettingsData>('/api/settings', undefined, true),
  })

  // 系统状态（用于"关于"区块）
  const { data: systemStatus } = useQuery({
    queryKey: ['supd-status'],
    queryFn: () => apiGet<{ version: string; start_time: string; uptime_seconds: number; http_listen: string; auth_mode: string; work_dir: string }>('/api/system/status', undefined, true),
  })

  useEffect(() => {
    if (data && !initialized) {
      setFormState(data)
      setInitialized(true)
    }
  }, [data, initialized])

  const saveMutation = useMutation({
    mutationFn: (settings: Partial<SettingsData>) => apiPut('/api/settings', settings, true),
    onSuccess: () => {
      // REQ-2.9.10: 仅 http_listen 与 extension_dirs 改动需重启 supd，其余字段热生效
      const needsRestart = ['http_listen', 'extension_dirs'].some(
        (k) => JSON.stringify((formState as Record<string, unknown>)[k]) !== JSON.stringify((data as unknown as Record<string, unknown> | undefined)?.[k])
      )
      if (needsRestart) {
        toast.warning('部分设置需重启 supd 后生效')
      } else {
        toast.success('设置已保存')
      }
      queryClient.invalidateQueries({ queryKey: ['settings'] })
    },
    onError: (err: unknown) => {
      // F-06-001 修复：显示后端返回的具体错误信息
      const msg = getErrorMessage(err, '设置保存失败')
      toast.error(msg)
      // F-06-009 修复：保存失败时回滚 formState 到最新的服务端数据
      // 否则用户再次点击保存会再次提交相同错误数据，且 UI 显示的"已修改"状态与实际不符
      if (data) {
        setFormState(data)
      }
    },
  })

  // E-03-002 修复：保存按钮禁用状态（避免用户重复点击触发多次保存请求）
  const isSaving = saveMutation.isPending

  // F-06-002 / F-06-01 / §9 #7：保存前跨字段联动校验（always_token 无 Token 时显示内联红字并滚向 #token）
  const [inlineSaveError, setInlineSaveError] = useState<string | null>(null)
  const handleSave = () => {
    const validation = validateSettingsBeforeSave(formState, Boolean(data?.auth_token_configured))
    if (validation) {
      if (validation.level === 'warning') {
        setInlineSaveError(null)
        toast.warning(validation.message)
      } else {
        setInlineSaveError(validation.message)
        toast.error(validation.message)
        if (formState.auth_mode === 'always_token' && !data?.auth_token_configured) {
          scrollToSection('token')
        }
      }
      return
    }
    setInlineSaveError(null)
    saveMutation.mutate(formState)
  }

  // 滚动监听高亮当前段 — 滚动容器是 <main>，非 window
  useEffect(() => {
    const scrollContainer = document.querySelector('main')
    if (!scrollContainer) return
    const handler = () => {
      const containerTop = scrollContainer.getBoundingClientRect().top
      for (const s of sections) {
        const el = sectionRefs.current[s.id]
        if (el) {
          const rect = el.getBoundingClientRect()
          if (rect.top - containerTop <= 120) {
            setActiveSection(s.id)
          }
        }
      }
    }
    scrollContainer.addEventListener('scroll', handler, { passive: true })
    return () => scrollContainer.removeEventListener('scroll', handler)
  }, [])

  const scrollToSection = (id: string) => {
    const el = sectionRefs.current[id]
    const scrollContainer = document.querySelector('main')
    if (el && scrollContainer) {
      const top = el.getBoundingClientRect().top - scrollContainer.getBoundingClientRect().top + scrollContainer.scrollTop - 80
      scrollContainer.scrollTo({ top, behavior: 'smooth' })
    }
  }

  if (isLoading) {
    return <SkeletonCard />
  }

  // E-01-003 修复：设置加载失败时显示错误提示，不再停留在骨架屏
  if (isError) {
    return (
      <div className="flex flex-col items-center justify-center gap-2 py-20">
        <AlertTriangle className="h-8 w-8 text-[var(--color-text-warning)]" />
        <p className="text-sm text-[var(--color-text-secondary)]">设置加载失败，请检查后端服务是否正常运行</p>
      </div>
    )
  }

  const authModeOptions = [
    { value: 'none', label: t.settings.authNone },
    { value: 'local_skip', label: t.settings.authLocalSkip },
    { value: 'always_token', label: t.settings.authAlwaysToken },
  ]

  const logLevelOptions = [
    { value: 'debug', label: 'Debug' },
    { value: 'info', label: 'Info' },
    { value: 'warn', label: 'Warn' },
    { value: 'error', label: 'Error' },
  ]

  const restartPolicyOptions = [
    { value: 'always', label: 'always' },
    { value: 'on-failure', label: 'on-failure' },
    { value: 'never', label: 'never' },
  ]

  const restartDefaults = formState.defaults?.restart ?? {
    policy: 'always',
    backoff_ms: 1000,
    max_backoff_ms: 30000,
    multiplier: 2,
    max_retries: 0,
    reset_after_seconds: 300,
  }

  const updateRestartDefaults = (patch: Partial<RestartDefaults>) => {
    setFormState({
      ...formState,
      defaults: {
        ...formState.defaults,
        restart: { ...restartDefaults, ...patch },
      },
    })
  }

  const aboutInfo: AboutInfo = {
    version: systemStatus?.version ?? '-',
    start_time: systemStatus?.start_time ?? '-',
    work_dir: systemStatus?.work_dir ?? '-',
  }

  return (
    <div className="flex gap-6">
      {/* 左侧分段锚点导航 — REQ-2.9.10: 不用 tab */}
      <nav className="sticky top-4 h-fit w-48 shrink-0">
        <ul className="space-y-1">
          {sections.map((s) => (
            <li key={s.id}>
              <button
                onClick={() => scrollToSection(s.id)}
                className={`w-full text-left rounded-md px-3 py-2 text-sm transition-colors ${
                  activeSection === s.id
                    ? 'bg-[var(--color-surface-hover)] text-[var(--color-brand-primary)] font-medium'
                    : 'text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)] hover:bg-[var(--color-surface-secondary)]'
                }`}
              >
                {s.label}
              </button>
            </li>
          ))}
        </ul>
      </nav>

      {/* 右侧滚动内容 */}
      <div className="flex-1 min-w-0 space-y-8 max-w-3xl">
        <div className="flex items-center justify-between">
          <h1 className="text-xl font-semibold text-[var(--color-text-primary)]">{t.settings.title}</h1>
          {/* R-009 修复：Settings 页加"重载配置"按钮，触发热重载 */}
          <ReloadConfigButton />
        </div>

        {/* 基础设置 */}
        <div ref={(el) => { sectionRefs.current.general = el }} style={{ scrollMarginTop: '80px' }}>
          <Card>
            <CardHeader>
              <CardTitle>{t.settings.general}</CardTitle>
              <CardDescription>{t.settings.generalDesc}</CardDescription>
            </CardHeader>
            <CardContent className="space-y-4">
              <div>
                <label className="text-sm font-medium text-[var(--color-text-primary)]">HTTP 监听地址</label>
                <Input
                  value={formState.http_listen ?? ''}
                  onChange={(e) => setFormState({ ...formState, http_listen: e.target.value })}
                  placeholder="默认: :7979"
                />
                <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">supd Web 服务和 API 的监听地址，格式为 主机:端口</p>
                <p className="mt-0.5 text-xs text-[var(--color-text-warning)]">⚠ 修改后需重启 supd 生效</p>
              </div>
              <div>
                <label className="text-sm font-medium text-[var(--color-text-primary)]">认证模式</label>
                <Select
                  options={authModeOptions}
                  value={formState.auth_mode ?? 'local_skip'}
                  onChange={(e) => setFormState({ ...formState, auth_mode: e.target.value })}
                />
                <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">none=不认证，local_skip=本地网络跳过认证，always_token=始终需要 Token（保存后动态生效）</p>
              </div>
              <div>
                <label className="text-sm font-medium text-[var(--color-text-primary)]">本地网络白名单</label>
                <Input
                  value={(formState.local_networks ?? []).join(', ')}
                  onChange={(e) => setFormState({ ...formState, local_networks: e.target.value.split(',').map(s => s.trim()).filter(Boolean) })}
                  placeholder="默认: 192.168.0.0/16, 10.0.0.0/8"
                />
                <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">local_skip 模式下跳过认证的 CIDR 列表，多个用逗号分隔（保存后动态生效）</p>
              </div>
              <Button variant="primary" size="sm" onClick={handleSave} disabled={isSaving}>
                {isSaving ? <Loader2 className="h-4 w-4 animate-spin" /> : <Save className="h-4 w-4" />}
                {t.settings.save}
              </Button>
              {inlineSaveError && (
                <p className="text-xs font-medium text-[var(--color-text-error)]" role="alert">
                  {inlineSaveError}
                </p>
              )}
            </CardContent>
          </Card>
        </div>

        {/* 日志设置 */}
        <div ref={(el) => { sectionRefs.current.log = el }} style={{ scrollMarginTop: '80px' }}>
          <Card>
            <CardHeader>
              <CardTitle>{t.settings.logSettings}</CardTitle>
              <CardDescription>{t.settings.logSettingsDesc}</CardDescription>
            </CardHeader>
            <CardContent className="space-y-4">
              <div>
                <label className="text-sm font-medium text-[var(--color-text-primary)]">日志级别</label>
                <Select
                  options={logLevelOptions}
                  value={formState.log_level ?? 'info'}
                  onChange={(e) => setFormState({ ...formState, log_level: e.target.value })}
                />
                <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">控制日志输出的详细程度：debug 最详细，error 仅错误</p>
              </div>
              <div>
                <label className="text-sm font-medium text-[var(--color-text-primary)]">单个日志文件最大大小</label>
                <Input
                  type="number"
                  min={1}
                  max={1024}
                  value={formState.log_max_size_mb ?? 10}
                  onChange={(e) => setFormState({ ...formState, log_max_size_mb: Number(e.target.value) })}
                  placeholder="默认: 10"
                />
                <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">单位：MB。达到此大小后日志文件将轮转</p>
              </div>
              <div>
                <label className="text-sm font-medium text-[var(--color-text-primary)]">日志文件最大数量</label>
                <Input
                  type="number"
                  min={1}
                  max={100}
                  value={formState.log_max_files ?? 7}
                  onChange={(e) => setFormState({ ...formState, log_max_files: Number(e.target.value) })}
                  placeholder="默认: 7"
                />
                <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">日志轮转后保留的文件数量，超出后最旧的文件将被删除</p>
              </div>
              <Button variant="primary" size="sm" onClick={handleSave} disabled={isSaving}>
                {isSaving ? <Loader2 className="h-4 w-4 animate-spin" /> : <Save className="h-4 w-4" />}
                {t.settings.save}
              </Button>
            </CardContent>
          </Card>
        </div>

        {/* 关机/扩展执行 */}
        <div ref={(el) => { sectionRefs.current.shutdown = el }} style={{ scrollMarginTop: '80px' }}>
          <Card>
            <CardHeader>
              <CardTitle>{t.settings.shutdownSettings}</CardTitle>
              <CardDescription>{t.settings.shutdownSettingsDesc}</CardDescription>
            </CardHeader>
            <CardContent className="space-y-4">
              <div>
                <label className="text-sm font-medium text-[var(--color-text-primary)]">关闭宽限期</label>
                <Input
                  type="number"
                  min={1}
                  max={300}
                  value={formState.shutdown_grace_seconds ?? 30}
                  onChange={(e) => setFormState({ ...formState, shutdown_grace_seconds: Number(e.target.value) })}
                  placeholder="默认: 30"
                />
                <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">单位：秒。supd 关闭时等待服务停止的最大时间</p>
              </div>
              <div>
                <label className="text-sm font-medium text-[var(--color-text-primary)]">扩展默认超时</label>
                <Input
                  type="number"
                  min={1}
                  max={1800}
                  value={formState.extension_default_timeout_seconds ?? 600}
                  onChange={(e) => setFormState({ ...formState, extension_default_timeout_seconds: Number(e.target.value) })}
                  placeholder="默认: 600"
                />
                <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">单位：秒。扩展执行未指定超时时的默认值</p>
              </div>
              <div>
                <label className="text-sm font-medium text-[var(--color-text-primary)]">扩展硬性超时上限</label>
                <Input
                  type="number"
                  min={1}
                  max={1800}
                  value={formState.extension_hard_limit_seconds ?? 1800}
                  onChange={(e) => setFormState({ ...formState, extension_hard_limit_seconds: Number(e.target.value) })}
                  placeholder="默认: 1800"
                />
                <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">单位：秒。扩展执行的最大允许时间，不可超过此上限（30分钟）</p>
              </div>
              <div>
                <label className="text-sm font-medium text-[var(--color-text-primary)]">运行历史保留时长</label>
                <Input
                  type="number"
                  min={60}
                  max={2592000}
                  value={formState.run_history_retention_seconds ?? 604800}
                  onChange={(e) => setFormState({ ...formState, run_history_retention_seconds: Number(e.target.value) })}
                  placeholder="默认: 604800"
                />
                <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">单位：秒。扩展运行历史记录的保留时长（604800秒 = 7天）</p>
              </div>
              <div>
                <label className="text-sm font-medium text-[var(--color-text-primary)]">文件历史版本保留数</label>
                <Input
                  type="number"
                  min={1}
                  max={200}
                  value={formState.file_history_versions ?? 50}
                  onChange={(e) => setFormState({ ...formState, file_history_versions: Number(e.target.value) })}
                  placeholder="默认: 50"
                />
                <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">文件编辑历史保留的版本数量，超出后最旧版本将被删除</p>
              </div>
              <Button variant="primary" size="sm" onClick={handleSave} disabled={isSaving}>
                {isSaving ? <Loader2 className="h-4 w-4 animate-spin" /> : <Save className="h-4 w-4" />}
                {t.settings.save}
              </Button>
            </CardContent>
          </Card>
        </div>

        {/* 文件上传 */}
        <div ref={(el) => { sectionRefs.current.upload = el }} style={{ scrollMarginTop: '80px' }}>
          <Card>
            <CardHeader>
              <CardTitle>文件上传</CardTitle>
              <CardDescription>通过 Web 界面上传文件的大小限制</CardDescription>
            </CardHeader>
            <CardContent className="space-y-4">
              <div>
                <label className="text-sm font-medium text-[var(--color-text-primary)]">最大上传文件大小</label>
                <Input
                  type="number"
                  min={1}
                  max={1024}
                  value={formState.max_upload_size_mb ?? 100}
                  onChange={(e) => setFormState({ ...formState, max_upload_size_mb: Number(e.target.value) })}
                  placeholder="默认: 100"
                />
                <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">单位：MB。通过 Web 界面上传文件的大小上限</p>
              </div>
              <Button variant="primary" size="sm" onClick={handleSave} disabled={isSaving}>
                {isSaving ? <Loader2 className="h-4 w-4 animate-spin" /> : <Save className="h-4 w-4" />}
                {t.settings.save}
              </Button>
            </CardContent>
          </Card>
        </div>

        {/* 默认重启策略 — REQ-2.3.1 defaults.restart */}
        <div ref={(el) => { sectionRefs.current.restart = el }} style={{ scrollMarginTop: '80px' }}>
          <Card>
            <CardHeader>
              <CardTitle>默认重启策略</CardTitle>
              <CardDescription>服务的全局默认重启策略（服务未指定时使用）</CardDescription>
            </CardHeader>
            <CardContent className="space-y-4">
              <div>
                <label className="text-sm font-medium text-[var(--color-text-primary)]">重启策略</label>
                <Select
                  options={restartPolicyOptions}
                  value={restartDefaults.policy}
                  onChange={(e) => updateRestartDefaults({ policy: e.target.value })}
                />
                <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">always=总是重启，on-failure=仅失败时重启，never=不重启</p>
              </div>
              <div className="grid grid-cols-2 gap-3">
                <div>
                  <label className="text-sm font-medium text-[var(--color-text-primary)]">退避初始时间</label>
                  <Input
                    type="number"
                    min={0}
                    max={60000}
                    value={restartDefaults.backoff_ms}
                    onChange={(e) => updateRestartDefaults({ backoff_ms: Number(e.target.value) })}
                    placeholder="默认: 1000"
                  />
                  <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">单位：毫秒。首次重试等待时间</p>
                </div>
                <div>
                  <label className="text-sm font-medium text-[var(--color-text-primary)]">退避最大时间</label>
                  <Input
                    type="number"
                    min={100}
                    max={300000}
                    value={restartDefaults.max_backoff_ms}
                    onChange={(e) => updateRestartDefaults({ max_backoff_ms: Number(e.target.value) })}
                    placeholder="默认: 30000"
                  />
                  <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">单位：毫秒。重试等待的上限</p>
                </div>
                <div>
                  <label className="text-sm font-medium text-[var(--color-text-primary)]">退避倍率</label>
                  <Input
                    type="number"
                    min={1}
                    max={10}
                    step={0.1}
                    value={restartDefaults.multiplier}
                    onChange={(e) => updateRestartDefaults({ multiplier: Number(e.target.value) })}
                    placeholder="默认: 2"
                  />
                  <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">每次重试等待时间的增长倍数</p>
                </div>
                <div>
                  <label className="text-sm font-medium text-[var(--color-text-primary)]">最大重试次数</label>
                  <Input
                    type="number"
                    min={0}
                    max={100}
                    value={restartDefaults.max_retries}
                    onChange={(e) => updateRestartDefaults({ max_retries: Number(e.target.value) })}
                    placeholder="默认: 0"
                  />
                  <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">0 表示无限重试</p>
                </div>
                <div className="col-span-2">
                  <label className="text-sm font-medium text-[var(--color-text-primary)]">重置计数时间</label>
                  <Input
                    type="number"
                    min={0}
                    max={86400}
                    value={restartDefaults.reset_after_seconds}
                    onChange={(e) => updateRestartDefaults({ reset_after_seconds: Number(e.target.value) })}
                    placeholder="默认: 300"
                  />
                  <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">单位：秒。运行多久后重置重试计数</p>
                </div>
              </div>
              <Button variant="primary" size="sm" onClick={handleSave} disabled={isSaving}>
                {isSaving ? <Loader2 className="h-4 w-4 animate-spin" /> : <Save className="h-4 w-4" />}
                {t.settings.save}
              </Button>
            </CardContent>
          </Card>
        </div>

        {/* env_files 全局环境变量加载顺序 */}
        <div ref={(el) => { sectionRefs.current.envfiles = el }} style={{ scrollMarginTop: '80px' }}>
          <Card>
            <CardHeader>
              <CardTitle>全局环境变量文件</CardTitle>
              <CardDescription>配置 env_files 列表，决定环境变量的加载顺序</CardDescription>
            </CardHeader>
            <CardContent className="space-y-3">
              <p className="text-xs text-[var(--color-text-tertiary)]">环境变量文件列表，按顺序加载（后加载的覆盖先加载的）。例如：env.yaml, env.local.yaml</p>
              {(formState.env_files ?? []).map((file, idx) => (
                <div key={idx} className="flex items-center gap-2">
                  <Input
                    value={file}
                    onChange={(e) => {
                      const files = [...(formState.env_files ?? [])]
                      files[idx] = e.target.value
                      setFormState({ ...formState, env_files: files })
                    }}
                    placeholder="env.yaml"
                  />
                  <Button
                    variant="danger"
                    size="sm"
                    onClick={() => {
                      const files = (formState.env_files ?? []).filter((_, i) => i !== idx)
                      setFormState({ ...formState, env_files: files })
                    }}
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                  </Button>
                </div>
              ))}
              <Button
                variant="default"
                size="sm"
                onClick={() => setFormState({ ...formState, env_files: [...(formState.env_files ?? []), ''] })}
              >
                <Plus className="h-3.5 w-3.5" />
                添加文件
              </Button>
              <Button variant="primary" size="sm" onClick={handleSave} disabled={isSaving}>
                {isSaving ? <Loader2 className="h-4 w-4 animate-spin" /> : <Save className="h-4 w-4" />}
                {t.settings.save}
              </Button>
            </CardContent>
          </Card>
        </div>

        {/* extension_dirs 全局扩展目录 */}
        <div ref={(el) => { sectionRefs.current.extdirs = el }} style={{ scrollMarginTop: '80px' }}>
          <Card>
            <CardHeader>
              <CardTitle>扩展目录</CardTitle>
              <CardDescription>配置 extension_dirs 列表，指定扩展的加载路径</CardDescription>
            </CardHeader>
            <CardContent className="space-y-3">
              <p className="text-xs text-[var(--color-text-tertiary)]">扩展加载路径列表，supd 会从这些目录扫描扩展。例如：/etc/supd/extensions, ./ext</p>
              <p className="text-xs text-[var(--color-text-warning)]">⚠ 修改 extension_dirs 后需重启 supd 生效</p>
              {(formState.extension_dirs ?? []).map((dir, idx) => (
                <div key={idx} className="flex items-center gap-2">
                  <Input
                    value={dir}
                    onChange={(e) => {
                      const dirs = [...(formState.extension_dirs ?? [])]
                      dirs[idx] = e.target.value
                      setFormState({ ...formState, extension_dirs: dirs })
                    }}
                    placeholder="/etc/supd/extensions"
                  />
                  <Button
                    variant="danger"
                    size="sm"
                    onClick={() => {
                      const dirs = (formState.extension_dirs ?? []).filter((_, i) => i !== idx)
                      setFormState({ ...formState, extension_dirs: dirs })
                    }}
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                  </Button>
                </div>
              ))}
              <Button
                variant="default"
                size="sm"
                onClick={() => setFormState({ ...formState, extension_dirs: [...(formState.extension_dirs ?? []), ''] })}
              >
                <Plus className="h-3.5 w-3.5" />
                添加目录
              </Button>
              <Button variant="primary" size="sm" onClick={handleSave} disabled={isSaving}>
                {isSaving ? <Loader2 className="h-4 w-4 animate-spin" /> : <Save className="h-4 w-4" />}
                {t.settings.save}
              </Button>
            </CardContent>
          </Card>
        </div>

        {/* Token 管理 */}
        <div ref={(el) => { sectionRefs.current.token = el }} style={{ scrollMarginTop: '80px' }}>
          <TokenManager tokenConfigured={data?.auth_token_configured} authMode={data?.auth_mode} />
        </div>

        {/* 全局环境变量 */}
        <div ref={(el) => { sectionRefs.current.env = el }} style={{ scrollMarginTop: '80px' }}>
          <Card>
            <CardHeader>
              <div className="flex items-center justify-between">
                <div>
                  <CardTitle>{t.settings.globalEnv}</CardTitle>
                  <CardDescription>{t.settings.globalEnvDesc}</CardDescription>
                </div>
                <EnvEditorDialog />
              </div>
            </CardHeader>
            <CardContent className="text-xs text-[var(--color-text-tertiary)]">
              <p>环境变量文件格式为 YAML，包含 <code className="font-mono bg-[var(--color-surface-tertiary)] px-1 rounded">env</code> 顶层块，每个变量有 <code className="font-mono bg-[var(--color-surface-tertiary)] px-1 rounded">value</code>、<code className="font-mono bg-[var(--color-surface-tertiary)] px-1 rounded">enabled</code>（可选）、<code className="font-mono bg-[var(--color-surface-tertiary)] px-1 rounded">hint</code>（可选）字段。点击"编辑环境变量"按钮打开可视化编辑弹窗。</p>
            </CardContent>
          </Card>
        </div>

        {/* 运行时配置 */}
        <div ref={(el) => { sectionRefs.current.runtime = el }} style={{ scrollMarginTop: '80px' }}>
          <RuntimeSettings />
        </div>

        {/* 孤儿进程治理（热生效，无需重启 supd） */}
        <div id="orphan" ref={(el) => { sectionRefs.current.orphan = el }} style={{ scrollMarginTop: '80px' }}>
          <Card>
            <CardHeader>
              <CardTitle>容器孤儿进程治理</CardTitle>
              <CardDescription>
                自动识别 Docker 容器环境并治理脱管孤儿进程（保存后立即热生效，无需重启 supd）
              </CardDescription>
            </CardHeader>
            <CardContent className="space-y-4">
              <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
                <div>
                  <label className="mb-1 block text-xs text-[var(--color-text-secondary)]">孤儿守护运行模式</label>
                  <Select
                    value={formState.orphan_guard?.mode ?? 'auto'}
                    onChange={(e) =>
                      setFormState((prev) => ({
                        ...prev,
                        orphan_guard: { ...(prev.orphan_guard ?? ({} as OrphanGuardConfig)), mode: e.target.value as OrphanGuardConfig['mode'] },
                      }))
                    }
                    options={[
                      { value: 'auto', label: 'auto — 容器环境自动启用（推荐）' },
                      { value: 'enabled', label: 'enabled — 强制启用（Subreaper 模式）' },
                      { value: 'disabled', label: 'disabled — 关闭孤儿守护' },
                    ]}
                  />
                </div>
                <div>
                  <label className="mb-1 block text-xs text-[var(--color-text-secondary)]">周期自动清理策略</label>
                  <Select
                    value={formState.orphan_guard?.auto_action ?? 'reap_residual'}
                    onChange={(e) =>
                      setFormState((prev) => ({
                        ...prev,
                        orphan_guard: { ...(prev.orphan_guard ?? ({} as OrphanGuardConfig)), auto_action: e.target.value as OrphanGuardConfig['auto_action'] },
                      }))
                    }
                    options={[
                      { value: 'reap_residual', label: '自动清理已停服务/扩展残留（推荐默认）' },
                      { value: 'observe', label: '仅监控与通知告警（手动清理）' },
                      { value: 'reap_all', label: '严格全量自动清理（含运行期脱管）' },
                    ]}
                  />
                </div>
                <div>
                  <label className="mb-1 block text-xs text-[var(--color-text-secondary)]">巡检频率（秒，0 = 智能自适应 60s/10s + 事件快扫）</label>
                  <Input
                    type="number"
                    min={0}
                    max={3600}
                    value={formState.orphan_guard?.scan_interval_seconds ?? 0}
                    onChange={(e) =>
                      setFormState((prev) => ({
                        ...prev,
                        orphan_guard: { ...(prev.orphan_guard ?? ({} as OrphanGuardConfig)), scan_interval_seconds: Number(e.target.value) || 0 },
                      }))
                    }
                  />
                </div>
                <div>
                  <label className="mb-1 block text-xs text-[var(--color-text-secondary)]">自动清理前宽限观察期（秒）</label>
                  <Input
                    type="number"
                    min={5}
                    max={3600}
                    value={formState.orphan_guard?.grace_period_seconds ?? 30}
                    onChange={(e) =>
                      setFormState((prev) => ({
                        ...prev,
                        orphan_guard: { ...(prev.orphan_guard ?? ({} as OrphanGuardConfig)), grace_period_seconds: Number(e.target.value) || 30 },
                      }))
                    }
                  />
                </div>
                <div>
                  <label className="mb-1 block text-xs text-[var(--color-text-secondary)]">单孤儿树内存熔断上限（MB，0 = 不限）</label>
                  <Input
                    type="number"
                    min={0}
                    value={formState.orphan_guard?.max_memory_mb ?? 0}
                    onChange={(e) =>
                      setFormState((prev) => ({
                        ...prev,
                        orphan_guard: { ...(prev.orphan_guard ?? ({} as OrphanGuardConfig)), max_memory_mb: Number(e.target.value) || 0 },
                      }))
                    }
                  />
                </div>
                <div>
                  <label className="mb-1 block text-xs text-[var(--color-text-secondary)]">孤儿最大存活熔断（分钟，0 = 不限）</label>
                  <Input
                    type="number"
                    min={0}
                    value={formState.orphan_guard?.max_lifetime_minutes ?? 0}
                    onChange={(e) =>
                      setFormState((prev) => ({
                        ...prev,
                        orphan_guard: { ...(prev.orphan_guard ?? ({} as OrphanGuardConfig)), max_lifetime_minutes: Number(e.target.value) || 0 },
                      }))
                    }
                  />
                </div>
                <div>
                  <label className="mb-1 block text-xs text-[var(--color-text-secondary)]">二次确认延迟（秒，过滤短命子进程）</label>
                  <Input
                    type="number"
                    min={0}
                    max={300}
                    value={formState.orphan_guard?.confirm_seconds ?? 5}
                    onChange={(e) =>
                      setFormState((prev) => ({
                        ...prev,
                        orphan_guard: { ...(prev.orphan_guard ?? ({} as OrphanGuardConfig)), confirm_seconds: Number(e.target.value) || 0 },
                      }))
                    }
                  />
                </div>
                <div>
                  <label className="mb-1 block text-xs text-[var(--color-text-secondary)]">SIGTERM→SIGKILL 升级超时（秒）</label>
                  <Input
                    type="number"
                    min={1}
                    max={300}
                    value={formState.orphan_guard?.kill_timeout_seconds ?? 5}
                    onChange={(e) =>
                      setFormState((prev) => ({
                        ...prev,
                        orphan_guard: { ...(prev.orphan_guard ?? ({} as OrphanGuardConfig)), kill_timeout_seconds: Number(e.target.value) || 5 },
                      }))
                    }
                  />
                </div>
                <div>
                  <label className="mb-1 block text-xs text-[var(--color-text-secondary)]">孤儿数量上限熔断（0 = 不限）</label>
                  <Input
                    type="number"
                    min={0}
                    value={formState.orphan_guard?.max_orphan_count ?? 0}
                    onChange={(e) =>
                      setFormState((prev) => ({
                        ...prev,
                        orphan_guard: { ...(prev.orphan_guard ?? ({} as OrphanGuardConfig)), max_orphan_count: Number(e.target.value) || 0 },
                      }))
                    }
                  />
                </div>
              </div>

              <div className="flex flex-wrap gap-6 pt-1">
                <label className="flex items-center gap-2 text-sm text-[var(--color-text-primary)] cursor-pointer">
                  <input
                    type="checkbox"
                    checked={formState.orphan_guard?.cleanup_on_service_stop ?? true}
                    onChange={(e) =>
                      setFormState((prev) => ({
                        ...prev,
                        orphan_guard: { ...(prev.orphan_guard ?? ({} as OrphanGuardConfig)), cleanup_on_service_stop: e.target.checked },
                      }))
                    }
                  />
                  服务停止/重启时自动连带清扫其脱管孤儿
                </label>
                <label className="flex items-center gap-2 text-sm text-[var(--color-text-primary)] cursor-pointer">
                  <input
                    type="checkbox"
                    checked={formState.orphan_guard?.notify_on_action ?? true}
                    onChange={(e) =>
                      setFormState((prev) => ({
                        ...prev,
                        orphan_guard: { ...(prev.orphan_guard ?? ({} as OrphanGuardConfig)), notify_on_action: e.target.checked },
                      }))
                    }
                  />
                  检出或自动清理孤儿时写入通知中心
                </label>
              </div>

              <div>
                <label className="mb-1 block text-xs text-[var(--color-text-secondary)]">
                  命令白名单（逗号分隔，支持通配符，如 dbus-daemon, gpg-agent）
                </label>
                <Input
                  value={(formState.orphan_guard?.ignore_commands ?? []).join(', ')}
                  onChange={(e) =>
                    setFormState((prev) => ({
                      ...prev,
                      orphan_guard: {
                        ...(prev.orphan_guard ?? ({} as OrphanGuardConfig)),
                        ignore_commands: e.target.value
                          .split(',')
                          .map((s) => s.trim())
                          .filter(Boolean),
                      },
                    }))
                  }
                  placeholder="dbus-daemon, gpg-agent"
                />
              </div>
              <div className="flex justify-end pt-2">
                <Button variant="primary" size="sm" onClick={handleSave} disabled={isSaving}>
                  <Save className="h-3.5 w-3.5" />
                  {isSaving ? '保存中...' : '保存孤儿治理配置'}
                </Button>
              </div>
            </CardContent>
          </Card>
        </div>

        {/* 服务空间防爆盘（独立卡片，与孤儿进程解耦，热生效） */}
        <div id="storage" ref={(el) => { sectionRefs.current.storage = el }} style={{ scrollMarginTop: '80px' }}>
          <Card>
            <CardHeader>
              <CardTitle>服务空间防爆盘</CardTitle>
              <CardDescription>
                零磁盘唤醒机制：通过纯内存 Statfs 与 /proc/pid/io 写入增量感知空间变化，仅对活跃大写入服务触发有界目录扫描（保存后立即热生效）
              </CardDescription>
            </CardHeader>
            <CardContent className="space-y-4">
              <div className="flex items-center justify-between">
                <span className="text-sm font-medium text-[var(--color-text-primary)]">启用低唤醒服务目录空间监控</span>
                <label className="flex items-center gap-2 text-xs text-[var(--color-text-secondary)] cursor-pointer">
                  <input
                    type="checkbox"
                    checked={formState.storage_guard?.enabled ?? true}
                    onChange={(e) =>
                      setFormState((prev) => ({
                        ...prev,
                        storage_guard: { ...(prev.storage_guard ?? ({} as StorageGuardConfig)), enabled: e.target.checked },
                      }))
                    }
                  />
                  启用空间防爆盘监测
                </label>
              </div>
              <div className="grid grid-cols-1 gap-4 md:grid-cols-3">
                <div>
                  <label className="mb-1 block text-xs text-[var(--color-text-secondary)]">分区预警 / 紧急水位 (%)</label>
                  <div className="flex items-center gap-2">
                    <Input
                      type="number"
                      min={50}
                      max={98}
                      value={formState.storage_guard?.disk_warn_percent ?? 85}
                      onChange={(e) =>
                        setFormState((prev) => ({
                          ...prev,
                          storage_guard: { ...(prev.storage_guard ?? ({} as StorageGuardConfig)), disk_warn_percent: Number(e.target.value) || 85 },
                        }))
                      }
                    />
                    <Input
                      type="number"
                      min={51}
                      max={99}
                      value={formState.storage_guard?.disk_critical_percent ?? 95}
                      onChange={(e) =>
                        setFormState((prev) => ({
                          ...prev,
                          storage_guard: { ...(prev.storage_guard ?? ({} as StorageGuardConfig)), disk_critical_percent: Number(e.target.value) || 95 },
                        }))
                      }
                    />
                  </div>
                </div>
                <div>
                  <label className="mb-1 block text-xs text-[var(--color-text-secondary)]">写增量触发阈值 (MB) / 冷却 (分钟)</label>
                  <div className="flex items-center gap-2">
                    <Input
                      type="number"
                      min={10}
                      max={102400}
                      value={formState.storage_guard?.write_trigger_mb ?? 100}
                      onChange={(e) =>
                        setFormState((prev) => ({
                          ...prev,
                          storage_guard: { ...(prev.storage_guard ?? ({} as StorageGuardConfig)), write_trigger_mb: Number(e.target.value) || 100 },
                        }))
                      }
                    />
                    <Input
                      type="number"
                      min={1}
                      value={formState.storage_guard?.min_rescan_minutes ?? 15}
                      onChange={(e) =>
                        setFormState((prev) => ({
                          ...prev,
                          storage_guard: { ...(prev.storage_guard ?? ({} as StorageGuardConfig)), min_rescan_minutes: Number(e.target.value) || 15 },
                        }))
                      }
                    />
                  </div>
                </div>
                <div>
                  <label className="mb-1 block text-xs text-[var(--color-text-secondary)]">全局默认单服务配额 (MB，含日志，0 = 不限)</label>
                  <Input
                    type="number"
                    min={0}
                    value={formState.storage_guard?.default_service_quota_mb ?? 0}
                    onChange={(e) =>
                      setFormState((prev) => ({
                        ...prev,
                        storage_guard: { ...(prev.storage_guard ?? ({} as StorageGuardConfig)), default_service_quota_mb: Number(e.target.value) || 0 },
                      }))
                    }
                  />
                </div>
              </div>
              <div className="flex justify-end pt-2">
                <Button variant="primary" size="sm" onClick={handleSave} disabled={isSaving}>
                  <Save className="h-3.5 w-3.5" />
                  {isSaving ? '保存中...' : '保存空间防爆盘配置'}
                </Button>
              </div>
            </CardContent>
          </Card>
        </div>

        {/* 关于 — REQ-2.9.10 */}
        <div ref={(el) => { sectionRefs.current.about = el }} style={{ scrollMarginTop: '80px' }}>
          <Card>
            <CardHeader>
              <CardTitle>关于</CardTitle>
              <CardDescription>supd 版本与诊断信息</CardDescription>
            </CardHeader>
            <CardContent className="space-y-3">
              <div className="flex items-start gap-3">
                <Info className="h-5 w-5 text-[var(--color-text-tertiary)] mt-0.5" />
                <dl className="grid grid-cols-2 gap-x-4 gap-y-2 text-sm flex-1">
                  <dt className="text-[var(--color-text-tertiary)]">supd 版本</dt>
                  <dd className="font-mono text-[var(--color-text-primary)]">{aboutInfo.version}</dd>
                  <dt className="text-[var(--color-text-tertiary)]">启动时间</dt>
                  <dd className="font-mono text-[var(--color-text-primary)]">{aboutInfo.start_time}</dd>
                  <dt className="text-[var(--color-text-tertiary)]">工作目录</dt>
                  <dd className="font-mono text-[var(--color-text-primary)]">{aboutInfo.work_dir}</dd>
                </dl>
              </div>
              <div className="flex gap-2 pt-2 border-t border-[var(--color-border-primary)]">
                <a
                  href="https://github.com/qq859952722/supd/releases"
                  target="_blank"
                  rel="noreferrer"
                  className="text-sm text-[var(--color-brand-primary)] hover:underline"
                >
                  检查更新
                </a>
                <span className="text-[var(--color-text-tertiary)]">·</span>
                <button
                  onClick={async () => {
                    try {
                      // F-01-004 修复：改用 apiFetchRaw 自动携带 Bearer Token
                      const resp = await apiFetchRaw('/api/system/diagnostic')
                      if (!resp.ok) {
                        const errBody = await resp.json().catch(() => null)
                        throw new Error(errBody?.error?.message || `HTTP ${resp.status}`)
                      }
                      const data = await resp.json()
                      // 附加浏览器环境信息
                      data.browser = {
                        userAgent: navigator.userAgent,
                        language: navigator.language,
                        platform: navigator.platform,
                      }
                      const blob = new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' })
                      const url = URL.createObjectURL(blob)
                      const a = document.createElement('a')
                      a.href = url
                      a.download = `supd-diagnostic-${Date.now()}.json`
                      a.click()
                      URL.revokeObjectURL(url)
                      toast.success('诊断信息已导出')
                    } catch (e) {
                      toast.error('导出诊断信息失败: ' + (e as Error).message)
                    }
                  }}
                  className="text-sm text-[var(--color-brand-primary)] hover:underline"
                >
                  导出诊断信息
                </button>
              </div>
            </CardContent>
          </Card>
        </div>
      </div>
    </div>
  )
}

// 运行时配置子组件
interface RuntimeEntry {
  alias: string
  path: string
  source: string
  available: boolean
}

interface RuntimesResponse {
  runtimes: RuntimeEntry[]
  default: string
}

function RuntimeSettings() {
  const queryClient = useQueryClient()
  const [newAlias, setNewAlias] = useState('')
  const [newPath, setNewPath] = useState('')
  // E-09-003: 运行时上传状态
  const [uploadAlias, setUploadAlias] = useState('')
  const [uploadFile, setUploadFile] = useState<File | null>(null)
  const uploadFileInputRef = useRef<HTMLInputElement>(null)

  const { data: runtimesData, isLoading, isError: runtimesError, refetch: refetchRuntimes } = useQuery({
    queryKey: ['settings-runtimes'],
    queryFn: () => apiGet<RuntimesResponse>('/api/runtimes', undefined, true),
  })

  const runtimes = runtimesData?.runtimes ?? []

  const saveRuntimesMutation = useMutation({
    mutationFn: (updated: Record<string, string>) => apiPut('/api/settings/runtimes', updated, true),
    onSuccess: () => {
      toast.success('运行时配置已保存')
      queryClient.invalidateQueries({ queryKey: ['settings-runtimes'] })
      queryClient.invalidateQueries({ queryKey: ['runtimes'] })
    },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '保存运行时配置失败')) },
  })

  // E-09-003: 上传运行时二进制文件 — POST /api/runtimes/upload，raw body + name 查询参数
  const uploadRuntimeMutation = useMutation({
    mutationFn: async ({ alias, file }: { alias: string; file: File }) => {
      // F-01-004/E-02-003 修复：改用 apiUpload 自动携带 Bearer Token 与统一错误解析
      return apiUpload(`/api/runtimes/upload?name=${encodeURIComponent(alias)}`, file, true)
    },
    onSuccess: () => {
      toast.success('运行时上传成功')
      setUploadAlias('')
      setUploadFile(null)
      if (uploadFileInputRef.current) uploadFileInputRef.current.value = ''
      queryClient.invalidateQueries({ queryKey: ['settings-runtimes'] })
      queryClient.invalidateQueries({ queryKey: ['runtimes'] })
    },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '上传运行时失败')) },
  })

  // E-09-003: 删除上传的运行时文件 — DELETE /api/runtimes/{name}
  const deleteRuntimeMutation = useMutation({
    mutationFn: (alias: string) => apiDelete(`/api/runtimes/${encodeURIComponent(alias)}`, true),
    onSuccess: () => {
      toast.success('运行时已删除')
      queryClient.invalidateQueries({ queryKey: ['settings-runtimes'] })
      queryClient.invalidateQueries({ queryKey: ['runtimes'] })
    },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '删除运行时失败')) },
  })

  const handleAdd = () => {
    if (!newAlias.trim() || !newPath.trim()) return
    // F-06-001 修复：仅保留 source === 'config' 的条目，避免把 builtin/scan 污染写入 config.yaml
    const existing: Record<string, string> = {}
    for (const r of runtimes) {
      if (r.source === 'config') {
        existing[r.alias] = r.path
      }
    }
    existing[newAlias.trim()] = newPath.trim()
    saveRuntimesMutation.mutate(existing)
    setNewAlias('')
    setNewPath('')
  }

  const handleDelete = (alias: string) => {
    const updated: Record<string, string> = {}
    for (const r of runtimes) {
      if (r.source === 'config' && r.alias !== alias) {
        updated[r.alias] = r.path
      }
    }
    saveRuntimesMutation.mutate(updated)
  }

  const handleUploadFileChange = (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    if (!file) return
    setUploadFile(file)
    // 如果别名未填写，用文件名作为默认别名
    if (!uploadAlias.trim()) {
      const baseName = file.name.replace(/\.[^.]+$/, '')
      setUploadAlias(baseName)
    }
  }

  const handleUpload = () => {
    if (!uploadAlias.trim() || !uploadFile) return
    uploadRuntimeMutation.mutate({ alias: uploadAlias.trim(), file: uploadFile })
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t.settings.runtime}</CardTitle>
        <CardDescription>{t.settings.runtimeDesc}</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        {isLoading ? (
          <p className="text-sm text-[var(--color-text-tertiary)]">{t.common.loading}</p>
        ) : runtimesError ? (
          <div className="flex items-center justify-between rounded border border-[var(--color-border-error)] bg-[var(--color-surface-error)] px-3 py-2 text-sm text-[var(--color-text-error)]">
            <span>加载运行时列表失败</span>
            <Button size="sm" variant="default" onClick={() => refetchRuntimes()}>重试</Button>
          </div>
        ) : runtimes.length === 0 ? (
          <p className="text-sm text-[var(--color-text-tertiary)]">暂无运行时</p>
        ) : (
          <div className="space-y-2">
            {runtimes.map((rt) => (
              <div key={rt.alias} className="flex items-center gap-3 rounded border border-[var(--color-border-primary)] px-3 py-2">
                <span className="font-mono text-sm font-medium text-[var(--color-text-primary)] min-w-[80px]">{rt.alias}</span>
                <span className="font-mono text-sm text-[var(--color-text-secondary)] flex-1 truncate" title={rt.path}>{rt.path}</span>
                <span className="text-xs text-[var(--color-text-tertiary)]">{rt.source}</span>
                {rt.available ? (
                  <span className="text-xs text-[var(--color-text-success)]">可用</span>
                ) : (
                  <span className="text-xs text-[var(--color-text-error)]">不可用</span>
                )}
                {/* E-09-003: config 来源的可通过配置删除；其他来源用 DELETE /api/runtimes/{name} */}
                {rt.source === 'config' && (
                  <Button variant="danger" size="sm" onClick={() => handleDelete(rt.alias)} title="从配置中移除">
                    <Trash2 className="h-3.5 w-3.5" />
                  </Button>
                )}
                {rt.source !== 'builtin' && rt.source !== 'config' && (
                  <Button
                    variant="danger"
                    size="sm"
                    onClick={() => {
                      if (window.confirm(`确认删除运行时文件 "${rt.alias}"？此操作不可撤销。`)) {
                        deleteRuntimeMutation.mutate(rt.alias)
                      }
                    }}
                    disabled={deleteRuntimeMutation.isPending}
                    title="删除运行时文件"
                  >
                    {deleteRuntimeMutation.isPending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Trash2 className="h-3.5 w-3.5" />}
                  </Button>
                )}
              </div>
            ))}
          </div>
        )}
        {/* 添加运行时（配置方式） */}
        <div className="border-t border-[var(--color-border-primary)] pt-4">
          <p className="text-sm font-medium text-[var(--color-text-primary)] mb-2">添加运行时（配置路径）</p>
          <div className="flex items-end gap-3">
            <div className="flex-1">
              <label className="text-xs text-[var(--color-text-tertiary)]">别名</label>
              <Input
                value={newAlias}
                onChange={(e) => setNewAlias(e.target.value)}
                placeholder="python3"
              />
            </div>
            <div className="flex-1">
              <label className="text-xs text-[var(--color-text-tertiary)]">路径</label>
              <Input
                value={newPath}
                onChange={(e) => setNewPath(e.target.value)}
                placeholder="/usr/bin/python3"
              />
            </div>
            <Button variant="primary" size="sm" disabled={!newAlias.trim() || !newPath.trim()} onClick={handleAdd}>
              <Plus className="h-3.5 w-3.5" />
              添加
            </Button>
          </div>
        </div>
        {/* E-09-003: 上传运行时二进制文件 */}
        <div className="border-t border-[var(--color-border-primary)] pt-4">
          <p className="text-sm font-medium text-[var(--color-text-primary)] mb-2">上传运行时文件</p>
          <p className="text-xs text-[var(--color-text-tertiary)] mb-3">
            上传自定义运行时二进制文件（如交叉编译的解释器），文件名将作为运行时别名
          </p>
          <div className="flex items-end gap-3">
            <div className="flex-1">
              <label className="text-xs text-[var(--color-text-tertiary)]">别名</label>
              <Input
                value={uploadAlias}
                onChange={(e) => setUploadAlias(e.target.value)}
                placeholder="my-python3"
              />
            </div>
            <div className="flex-1">
              <label className="text-xs text-[var(--color-text-tertiary)]">选择文件</label>
              <input
                ref={uploadFileInputRef}
                type="file"
                onChange={handleUploadFileChange}
                className="block w-full text-sm text-[var(--color-text-secondary)]
                  file:mr-3 file:py-1.5 file:px-3 file:rounded-md file:border-0
                  file:text-sm file:font-medium file:bg-[var(--color-brand-primary)]
                  file:text-[var(--color-btn-primary-text)] hover:file:bg-[var(--color-brand-primary-hover)]
                  cursor-pointer"
              />
            </div>
            <Button
              variant="primary"
              size="sm"
              disabled={!uploadAlias.trim() || !uploadFile || uploadRuntimeMutation.isPending}
              onClick={handleUpload}
            >
              {uploadRuntimeMutation.isPending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Upload className="h-3.5 w-3.5" />}
              上传
            </Button>
          </div>
        </div>
      </CardContent>
    </Card>
  )
}
