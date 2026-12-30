// REQ-U-006, REQ-F-041, REQ-F-042: 扩展详情页
// 4个标签页：概览、配置（可视化表单）、环境变量（可视化）、运行历史

import { useParams, useNavigate, useSearchParams } from 'react-router'
import YAML from 'yaml'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useExtensionRunLog } from '@/hooks/useExtensionRunLog'
import { apiGet, apiPut, apiPutFile, apiDelete, apiFetchRaw } from '@/lib/api-client'
import { QUERY_KEYS } from '@/lib/query-keys'
import { Tabs, TabsList, TabsTrigger, TabsContent } from '@/components/ui/Tabs'
import { Badge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import { Card, CardHeader, CardTitle, CardDescription, CardContent } from '@/components/ui/Card'
import { Table, TableHeader, TableBody, TableRow, TableHead, TableCell } from '@/components/ui/Table'
import { OperationsTagInput } from '@/components/extension/OperationsTagInput'
import { SkeletonCard, SkeletonTable } from '@/components/ui/Skeleton'
import { Input } from '@/components/ui/Input'
import { Select } from '@/components/ui/Select'
import { ConcurrencySelect, validateConcurrency } from '@/components/common/ConcurrencySelect'
import { toast } from '@/components/ui/Toast'
import { useTaskToast } from '@/components/ui/TaskToast'
import { EnvParamsDrawer } from '@/components/EnvParamsDrawer'
import { MonacoEditor } from '@/components/editor/MonacoEditor'
import { t } from '@/lib/i18n'
import { getErrorMessage, isNotFoundError } from '@/lib/error-utils'
import { getExtensionEnvPath, getExtensionScopeKey } from '@/lib/extension-scope'
import { describeSaveFailure } from '@/lib/file-validation'
import { validateIdentity, parseGroups, parseOptionalID } from '@/lib/identity-validation'
import { getTaskStatusMeta } from '@/lib/task-status'
import { isValidFiveFieldCron, previewCronSchedule } from '@/pages/Extensions'
import {
  type EnvEntry,
  parseEnvYaml,
  serializeEnvYaml,
  validateEnvEntries,
  isSensitiveKey,
} from '@/lib/env-yaml'
import { useState, useMemo, useEffect } from 'react'
import { useEscapeKey } from '@/hooks/useEscapeKey'
import {
  Play,
  ToggleLeft,
  ToggleRight,
  Download,
  Trash2,
  CheckCircle,
  XCircle,
  AlertTriangle,
  Zap,
  Clock,
  Ban,
  Loader2,
  Plus,
  Save,
  Code,
  FormInput,
  FlaskConical,
  Eraser,
  ChevronDown,
  ChevronRight,
  Settings2,
} from 'lucide-react'

export interface TaskHistory {
  run_id: string
  state: string
  started_at: string
  finished_at?: string
  exit_code?: number
  result_msg?: string
  progress?: number
  result_level?: string
}

const statusIcon: Record<string, React.ReactNode> = {
  pending: <Clock className="h-4 w-4 text-[var(--color-text-tertiary)]" />,
  running: <Loader2 className="h-4 w-4 animate-spin text-[var(--color-brand-primary)]" />,
  success: <CheckCircle className="h-4 w-4 text-[var(--color-text-success)]" />,
  failed: <XCircle className="h-4 w-4 text-[var(--color-text-error)]" />,
  timeout: <AlertTriangle className="h-4 w-4 text-[var(--color-text-warning)]" />,
  // F-04-001: canceled = 用户主动取消，中性色（与 BottomDrawer/CronTasks 一致）
  canceled: <Ban className="h-4 w-4 text-[var(--color-text-tertiary)]" />,
  // F-04-002: killed = 系统强杀，Zap + 警告色与 failed 区分
  killed: <Zap className="h-4 w-4 text-[var(--color-text-warning)]" />,
}

// REQ-2.9.5: Action 按钮样式映射（按 button_style 排序：primary→default→danger）
const buttonStyleOrder: Record<string, number> = { primary: 0, default: 1, danger: 2 }

interface ExtensionAction {
  id: string
  label?: string
  icon?: string
  button_style?: 'primary' | 'default' | 'danger'
  enabled?: boolean
}

export function OverviewTab({ ext, name, service }: { ext: Record<string, unknown>; name: string; service?: string }) {
  const queryClient = useQueryClient()
  const { runExtension } = useTaskToast()
  const [showDeleteDialog, setShowDeleteDialog] = useState(false)
  useEscapeKey(showDeleteDialog, () => setShowDeleteDialog(false))
  const [showEnvDrawer, setShowEnvDrawer] = useState(false)
  const [drawerAction, setDrawerAction] = useState<string | undefined>(undefined)
  const [showDryRunDialog, setShowDryRunDialog] = useState(false)
  const [dryRunTimeout, setDryRunTimeout] = useState('')
  const isExtEnabled = String(ext.enabled) === 'true'
  const hasConfigErrors = Array.isArray(ext.config_errors) && ext.config_errors.length > 0
  const canToggleEnabled = !!ext.config && !hasConfigErrors

  // 检查是否有 env.yaml（env_path 非空即认为有环境变量）
  const hasEnv = !!ext.env_path
  const serviceQuery = service ? `?service=${encodeURIComponent(service)}` : ''

  // E-02 / E-EX-01 修复：携带 ?service= 作用域，避免全局端点误操作服务级扩展
  const toggleMutation = useMutation({
    mutationFn: () =>
      apiPut(
        `/api/extensions/${encodeURIComponent(name)}${serviceQuery}`,
        { enabled: !(String(ext.enabled) === 'true') },
        true,
      ),
    onSuccess: () => {
      toast.success('扩展状态已更新')
      queryClient.invalidateQueries({ queryKey: ['extension', name, service ?? ''] })
      queryClient.invalidateQueries({ queryKey: ['extensions'] })
      queryClient.invalidateQueries({ queryKey: ['extensions-list'] })
      queryClient.invalidateQueries({ queryKey: ['cron-extensions'] })
      queryClient.invalidateQueries({ queryKey: ['extensions-for-cron'] })
      if (service) {
        queryClient.invalidateQueries({ queryKey: ['service-extensions', service] })
      }
    },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '更新扩展状态失败')) },
  })

  const deleteMutation = useMutation({
    mutationFn: () =>
      service
        ? apiDelete(`/api/services/${encodeURIComponent(service)}/extensions/${encodeURIComponent(name)}`, true)
        : apiDelete(`/api/extensions/${encodeURIComponent(name)}`, true),
    onSuccess: () => {
      toast.success('扩展已删除')
      setShowDeleteDialog(false)
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.EXTENSIONS })
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.EXTENSIONS_LIST })
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.EXTENSION_RUNS })
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.CRON_EXTENSIONS })
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.EXTENSIONS_FOR_CRON })
      if (service) {
        queryClient.invalidateQueries({ queryKey: ['service-extensions', service] })
      }
      window.history.back()
    },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '删除扩展失败')) },
  })

  const handleExport = async () => {
    // REQ-2.12.1 / E-EX-01: 调用后端 export 端点下载 .tar.gz（带 ?service= 作用域）
    try {
      const url = `/api/extensions/${encodeURIComponent(name)}/export${serviceQuery}`
      const response = await apiFetchRaw(url)
      if (!response.ok) throw new Error(`导出失败: ${response.status}`)
      const blob = await response.blob()
      const downloadUrl = URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = downloadUrl
      a.download = `${name}.tar.gz`
      document.body.appendChild(a)
      a.click()
      document.body.removeChild(a)
      URL.revokeObjectURL(downloadUrl)
      toast.success('扩展已导出')
    } catch (err) {
      toast.error(getErrorMessage(err, '导出失败'))
    }
  }

  // 动态渲染 meta.yaml 的 actions 按钮（按 button_style 排序）
  const actions = Array.isArray(ext.actions) ? (ext.actions as ExtensionAction[]) : []
  const sortedActions = [...actions].sort((a, b) => {
    const sa = buttonStyleOrder[a.button_style ?? 'default'] ?? 1
    const sb = buttonStyleOrder[b.button_style ?? 'default'] ?? 1
    return sa - sb
  })

  return (
    <div className="space-y-4">
      {/* 状态与触发器 */}
      <Card>
        <CardHeader>
          <CardTitle>{t.extension.overview}</CardTitle>
        </CardHeader>
        <CardContent>
          <div className="grid grid-cols-2 gap-4 text-sm">
            <div>
              <span className="text-[var(--color-text-tertiary)]">{t.extension.status}</span>
              <p className="font-medium mt-0.5">{String(ext.display_state ?? '-')}</p>
            </div>
            <div>
              <span className="text-[var(--color-text-tertiary)]">{t.extension.enabled}</span>
              <p className="mt-0.5">
                <Badge variant={String(ext.enabled) === 'true' ? 'success' : 'secondary'}>
                  {String(ext.enabled) === 'true' ? t.extension.yes : t.extension.no}
                </Badge>
              </p>
            </div>
            <div>
              <span className="text-[var(--color-text-tertiary)]">{t.extension.triggerType}</span>
              <p className="font-medium mt-0.5">{String(ext.trigger_type ?? '-')}</p>
            </div>
            <div>
              <span className="text-[var(--color-text-tertiary)]">{t.extension.concurrency}</span>
              <p className="font-medium mt-0.5">{String(ext.concurrency ?? '-')}</p>
            </div>
          </div>
        </CardContent>
      </Card>

      {/* 运行统计 */}
      <Card>
        <CardHeader>
          <CardTitle>{t.extension.stats}</CardTitle>
        </CardHeader>
        <CardContent>
          <div className="grid grid-cols-3 gap-4 text-center">
            <div>
              <div className="text-2xl font-bold text-[var(--color-text-primary)]">{String(ext.run_count ?? 0)}</div>
              <div className="text-xs text-[var(--color-text-tertiary)]">{t.extension.runCount}</div>
            </div>
            <div>
              <div className="text-2xl font-bold text-[var(--color-text-success)]">{String(ext.success_count ?? 0)}</div>
              <div className="text-xs text-[var(--color-text-tertiary)]">{t.extension.successCount}</div>
            </div>
            <div>
              <div className="text-2xl font-bold text-[var(--color-text-error)]">{String(ext.fail_count ?? 0)}</div>
              <div className="text-xs text-[var(--color-text-tertiary)]">{t.extension.failCount}</div>
            </div>
          </div>
        </CardContent>
      </Card>

      {/* 快捷操作 — Action 按钮动态渲染 */}
      <Card>
        <CardHeader>
          <CardTitle>{t.extension.actions}</CardTitle>
        </CardHeader>
        <CardContent>
          <div className="flex flex-wrap gap-2">
            {/* 动态 actions 按钮（按 button_style 排序） */}
            {sortedActions.length > 0 ? (
              sortedActions
                .filter((a) => a.enabled !== false)
                .map((action) => (
                  <div key={action.id} className="flex items-center gap-1">
                    <Button
                      variant={action.button_style ?? 'default'}
                      size="sm"
                      disabled={!isExtEnabled}
                      title={isExtEnabled ? undefined : '扩展已禁用，请先启用后再运行'}
                      onClick={() => runExtension({ extensionName: name, action: action.id, serviceName: service })}
                    >
                      <Play className="h-4 w-4" />
                      {action.label ?? action.id}
                    </Button>
                    {/* 编辑参数按钮：仅当扩展有 env.yaml 时显示 */}
                    {hasEnv && (
                      <Button
                        variant="default"
                        size="sm"
                        onClick={() => { setDrawerAction(action.id); setShowEnvDrawer(true) }}
                        title="编辑运行参数"
                        className="px-2"
                      >
                        <Settings2 className="h-3.5 w-3.5" />
                      </Button>
                    )}
                  </div>
                ))
            ) : (
              /* E-09-01 修复：无 actions 时不展示默认“运行”按钮（规格 §4.3） */
              <div className="flex items-center gap-1">
                <span className="text-xs text-[var(--color-text-tertiary)]">无手动操作</span>
                {hasEnv && (
                  <Button
                    variant="default"
                    size="sm"
                    onClick={() => { setDrawerAction(undefined); setShowEnvDrawer(true) }}
                    title="编辑运行参数"
                    className="px-2"
                  >
                    <Settings2 className="h-3.5 w-3.5" />
                  </Button>
                )}
              </div>
            )}
            {/* §2.2.16 / WP2-04 / WP2-05: 试运行模式 — 真实执行一次，不记入运行历史（支持可选自定义超时） */}
            <Button
              variant="default"
              size="sm"
              disabled={!isExtEnabled}
              onClick={() => setShowDryRunDialog(true)}
              title={isExtEnabled ? '试运行：真实执行一次，不记入运行历史（可设置超时）' : '扩展已禁用，请先启用后再试运行'}
            >
              <FlaskConical className="h-4 w-4" />
              {t.extension.dryRun}
            </Button>
            <Button
              variant="default"
              size="sm"
              onClick={() => toggleMutation.mutate()}
              disabled={toggleMutation.isPending || !canToggleEnabled}
              title={canToggleEnabled ? undefined : '配置存在错误，请先修复 meta.yaml'}
            >
              {String(ext.enabled) === 'true' ? <ToggleRight className="h-4 w-4" /> : <ToggleLeft className="h-4 w-4" />}
              {String(ext.enabled) === 'true' ? t.extension.disable : t.extension.enable}
            </Button>
            <Button variant="default" size="sm" onClick={handleExport}>
              <Download className="h-4 w-4" />
              {t.extension.export}
            </Button>
            <Button variant="danger" size="sm" onClick={() => setShowDeleteDialog(true)}>
              <Trash2 className="h-4 w-4" />
              {t.extension.delete}
            </Button>
          </div>
        </CardContent>
      </Card>

      {/* 试运行配置弹窗（支持可选单次自定义超时，明确说明真实执行） */}
      {showDryRunDialog && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center"
          role="dialog"
          aria-modal="true"
          aria-labelledby="dry-run-dialog-title"
          onKeyDown={(e) => { if (e.key === 'Escape') setShowDryRunDialog(false) }}
        >
          <div className="fixed inset-0 bg-black/60 backdrop-blur-sm" onClick={() => setShowDryRunDialog(false)} />
          <div className="relative z-10 w-full max-w-sm rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] p-6 shadow-md">
            <h3 id="dry-run-dialog-title" className="text-base font-semibold text-[var(--color-text-primary)]">{t.extension.dryRun}</h3>
            <p className="mt-2 text-sm text-[var(--color-text-secondary)]">
              试运行将<span className="font-semibold text-[var(--color-text-primary)]">真实执行一次</span>，仅不记入运行历史且不持久化日志。
            </p>
            <div className="mt-4">
              <label className="block text-xs text-[var(--color-text-secondary)] mb-1">自定义超时（秒，可选，留空沿用扩展配置）</label>
              <Input
                type="number"
                min={1}
                placeholder="例如：30"
                value={dryRunTimeout}
                onChange={(e) => setDryRunTimeout(e.target.value)}
              />
            </div>
            <div className="mt-5 flex justify-end gap-2">
              <Button variant="default" size="sm" onClick={() => setShowDryRunDialog(false)}>取消</Button>
              <Button
                variant="primary"
                size="sm"
                onClick={() => {
                  const parsed = dryRunTimeout.trim() ? Number(dryRunTimeout.trim()) : undefined
                  if (parsed !== undefined && (!Number.isInteger(parsed) || parsed <= 0)) {
                    toast.error('自定义超时必须为正整数秒')
                    return
                  }
                  runExtension({ extensionName: name, serviceName: service, dryRun: true, timeoutSeconds: parsed })
                  setShowDryRunDialog(false)
                }}
              >
                开始试运行
              </Button>
            </div>
          </div>
        </div>
      )}

      {/* 删除确认弹窗 — REQ-2.9.12 危险操作点击遮罩不关闭 */}
      {showDeleteDialog && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center"
          role="dialog"
          aria-modal="true"
          aria-label={t.extension.delete}
        >
          <div className="fixed inset-0 bg-black/60 backdrop-blur-sm" />
          <div className="relative z-10 w-full max-w-sm rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] p-6 shadow-md">
            <h3 className="text-base font-semibold text-[var(--color-text-primary)]">{t.extension.delete}</h3>
            <p className="mt-2 text-sm text-[var(--color-text-secondary)]">
              确定要删除扩展 <span className="font-semibold text-[var(--color-text-primary)]">{name}</span> 吗？此操作不可恢复。
            </p>
            <div className="mt-4 flex justify-end gap-2">
              <Button variant="default" onClick={() => setShowDeleteDialog(false)}>{t.common.cancel}</Button>
              <Button variant="danger" onClick={() => deleteMutation.mutate()} disabled={deleteMutation.isPending}>
                {t.extension.delete}
              </Button>
            </div>
          </div>
        </div>
      )}

      {/* 运行时参数编辑抽屉 — 仅当扩展有 env.yaml 时可用 */}
      {hasEnv && (
        <EnvParamsDrawer
          open={showEnvDrawer}
          onOpenChange={setShowEnvDrawer}
          extensionName={name}
          serviceName={service}
          envPath={ext.env_path ? String(ext.env_path) : undefined}
          action={drawerAction}
        />
      )}
    </div>
  )
}

// --- 扩展配置可视化表单 ---

// 扩展配置表单状态
export interface ExtConfigForm {
  name: string
  version: string
  description: string
  enabled: boolean
  runtime: string
  entry: string
  timeout_seconds: number
  identityMode: 'user' | 'uid'
  run_as: string
  run_as_uid: string
  run_as_gid: string
  run_as_groups: string
  concurrency: string
  ui_show_logs: boolean
  ui_button_style: string
  actions: Array<{ id: string; label: string; button_style: string; operations: string[] }>
  triggers_on_demand: boolean
  triggers_on_schedule: Array<{ cron: string; action: string }>
  triggers_service_lifecycle: Array<{ event: string; action: string }>
  triggers_supd_lifecycle: Array<{ event: string; action: string }>
}

// 解析 meta.yaml 文本为表单状态
export function parseExtConfig(yaml: string): ExtConfigForm {
  const form: ExtConfigForm = {
    name: '', version: '', description: '', enabled: true,
    runtime: '', entry: '', timeout_seconds: 600,
    identityMode: 'user', run_as: '', run_as_uid: '', run_as_gid: '', run_as_groups: '',
    concurrency: 'replace',
    ui_show_logs: true, ui_button_style: 'default',
    actions: [],
    triggers_on_demand: false,
    triggers_on_schedule: [], triggers_service_lifecycle: [], triggers_supd_lifecycle: [],
  }
  let parsed: Record<string, unknown> | null = null
  try {
    const raw = YAML.parse(yaml)
    if (raw && typeof raw === 'object' && !Array.isArray(raw)) {
      parsed = raw as Record<string, unknown>
    }
  } catch {
    return form
  }
  if (!parsed) return form
  if (typeof parsed.name === 'string') form.name = parsed.name
  if (parsed.version != null) form.version = String(parsed.version)
  if (typeof parsed.description === 'string') form.description = parsed.description
  if (typeof parsed.enabled === 'boolean') form.enabled = parsed.enabled
  if (typeof parsed.runtime === 'string') form.runtime = parsed.runtime
  if (typeof parsed.entry === 'string') form.entry = parsed.entry
  if (typeof parsed.timeout_seconds === 'number' && parsed.timeout_seconds > 0) form.timeout_seconds = parsed.timeout_seconds
  if (typeof parsed.run_as === 'string') form.run_as = parsed.run_as
  if (parsed.run_as_uid != null && Number(parsed.run_as_uid) > 0) {
    form.run_as_uid = String(parsed.run_as_uid)
    form.identityMode = 'uid'
  }
  if (parsed.run_as_gid != null) form.run_as_gid = String(parsed.run_as_gid)
  if (Array.isArray(parsed.run_as_groups)) {
    form.run_as_groups = parsed.run_as_groups.filter((g) => Number(g) > 0).join(', ')
  }
  if (typeof parsed.concurrency === 'string') form.concurrency = parsed.concurrency
  if (parsed.ui && typeof parsed.ui === 'object') {
    const ui = parsed.ui as Record<string, unknown>
    if (typeof ui.show_logs === 'boolean') form.ui_show_logs = ui.show_logs
    if (typeof ui.button_style === 'string') form.ui_button_style = ui.button_style
  }
  if (Array.isArray(parsed.actions)) {
    form.actions = parsed.actions
      .filter((a): a is Record<string, unknown> => !!a && typeof a === 'object')
      .map((a) => ({
        id: typeof a.id === 'string' ? a.id : '',
        label: typeof a.label === 'string' ? a.label : '',
        button_style: typeof a.button_style === 'string' ? a.button_style : '',
        operations: Array.isArray(a.operations) ? a.operations.map(String).filter(Boolean) : [],
      }))
  }
  if (parsed.triggers && typeof parsed.triggers === 'object') {
    const trig = parsed.triggers as Record<string, unknown>
    if (typeof trig.on_demand === 'boolean') form.triggers_on_demand = trig.on_demand
    if (Array.isArray(trig.on_schedule)) {
      form.triggers_on_schedule = trig.on_schedule
        .filter((s): s is Record<string, unknown> => !!s && typeof s === 'object')
        .map((s) => ({ cron: typeof s.cron === 'string' ? s.cron : '', action: typeof s.action === 'string' ? s.action : '' }))
    }
    if (Array.isArray(trig.service_lifecycle)) {
      form.triggers_service_lifecycle = trig.service_lifecycle
        .filter((s): s is Record<string, unknown> => !!s && typeof s === 'object')
        .map((s) => ({ event: typeof s.event === 'string' ? s.event : '', action: typeof s.action === 'string' ? s.action : '' }))
    }
    if (Array.isArray(trig.supd_lifecycle)) {
      form.triggers_supd_lifecycle = trig.supd_lifecycle
        .filter((s): s is Record<string, unknown> => !!s && typeof s === 'object')
        .map((s) => ({ event: typeof s.event === 'string' ? s.event : '', action: typeof s.action === 'string' ? s.action : '' }))
    }
  }
  return form
}

// E-03-02 修复：基于 yaml.parseDocument 原地更新已建模字段，保留注释与未建模字段（system/mounts/inherit_service_env/ui.icon/retry 等）
export function serializeExtConfig(form: ExtConfigForm, baseYaml?: string): string {
  try {
    const doc = baseYaml && baseYaml.trim() ? YAML.parseDocument(baseYaml) : new YAML.Document({})
    if (!doc.contents || !YAML.isMap(doc.contents)) {
      doc.contents = doc.createNode({})
    }
    const setOrDel = (key: string, val: unknown) => {
      if (val === undefined || val === '' || val === null) {
        doc.delete(key)
      } else {
        doc.set(key, val)
      }
    }
    doc.set('name', form.name)
    setOrDel('version', form.version)
    setOrDel('description', form.description)
    doc.set('enabled', form.enabled)
    setOrDel('runtime', form.runtime)
    doc.set('entry', form.entry)
    setOrDel('timeout_seconds', form.timeout_seconds || undefined)

    if (form.identityMode === 'uid') {
      doc.delete('run_as')
      setOrDel('run_as_uid', parseOptionalID(form.run_as_uid, 1))
      setOrDel('run_as_gid', parseOptionalID(form.run_as_gid, 0))
      const groups = parseGroups(form.run_as_groups)
      setOrDel('run_as_groups', groups.length > 0 ? groups : undefined)
    } else {
      doc.delete('run_as_uid')
      doc.delete('run_as_gid')
      doc.delete('run_as_groups')
      setOrDel('run_as', form.run_as)
    }
    setOrDel('concurrency', form.concurrency)

    const existingUi = doc.get('ui', true)
    const uiObj: Record<string, unknown> = existingUi && YAML.isMap(existingUi) ? existingUi.toJSON() : {}
    uiObj.show_logs = form.ui_show_logs
    uiObj.button_style = form.ui_button_style
    doc.set('ui', uiObj)

    if (form.actions.length > 0) {
      // E-03-01 修复：按 id 合并原有 action 节点，无损保留 enabled 等未建模字段（doc.get 返回 YAMLSeq，不能用 Array.isArray）
      const existingActionsRaw = doc.get('actions', true)
      const existingMap = new Map<string, Record<string, unknown>>()
      if (YAML.isSeq(existingActionsRaw)) {
        for (const item of existingActionsRaw.items) {
          if (YAML.isMap(item)) {
            const obj = item.toJSON() as Record<string, unknown>
            if (typeof obj.id === 'string') existingMap.set(obj.id, obj)
          }
        }
      }
      doc.set('actions', form.actions.map((act) => ({
        ...(existingMap.get(act.id) ?? {}),
        id: act.id,
        ...(act.label ? { label: act.label } : {}),
        ...(act.button_style ? { button_style: act.button_style } : {}),
        ...(act.operations.length > 0 ? { operations: act.operations } : {}),
      })))
    } else {
      doc.delete('actions')
    }

    const existingTrig = doc.get('triggers', true)
    const trigObj: Record<string, unknown> = existingTrig && YAML.isMap(existingTrig) ? existingTrig.toJSON() : {}
    trigObj.on_demand = form.triggers_on_demand
    if (form.triggers_on_schedule.length > 0) {
      const oldSched = Array.isArray(trigObj.on_schedule) ? trigObj.on_schedule as Array<Record<string, unknown>> : []
      trigObj.on_schedule = form.triggers_on_schedule.map((s, idx) => ({
        ...(oldSched[idx] ?? {}),
        cron: s.cron,
        action: s.action,
      }))
    } else {
      delete trigObj.on_schedule
    }
    if (form.triggers_service_lifecycle.length > 0) {
      trigObj.service_lifecycle = form.triggers_service_lifecycle.map((s) => ({ event: s.event, action: s.action }))
    } else {
      delete trigObj.service_lifecycle
    }
    if (form.triggers_supd_lifecycle.length > 0) {
      trigObj.supd_lifecycle = form.triggers_supd_lifecycle.map((s) => ({ event: s.event, action: s.action }))
    } else {
      delete trigObj.supd_lifecycle
    }
    doc.set('triggers', trigObj)
    return doc.toString()
  } catch (err) {
    // E-EX-01: 序列化失败严禁回退为缺失 actions/triggers/run_as/mounts 的精简 YAML 覆盖写盘。
    const reason = err instanceof Error ? err.message : String(err)
    throw new Error(`配置序列化失败，已阻止保存以避免丢失字段：${reason}`)
  }
}

export function ConfigTab({
  name,
  service,
  configPath,
  draftYaml,
  onDraftChange,
  visualDraft,
  onVisualDraftChange,
  editMode,
  onEditModeChange,
}: {
  name: string
  service?: string
  configPath?: string
  draftYaml: string | null
  onDraftChange: (v: string | null) => void
  visualDraft: ExtConfigForm | null
  onVisualDraftChange: (v: ExtConfigForm | null) => void
  editMode: 'visual' | 'yaml'
  onEditModeChange: (m: 'visual' | 'yaml') => void
}) {
  const queryClient = useQueryClient()

  // REQ-I-006 / E-01-02: 读取 meta.yaml 并显式处理加载失败态
  const { data: fileContent, isLoading, isError, refetch } = useQuery({
    queryKey: ['extension-config', name, configPath],
    queryFn: () => apiGet<{ path: string; content: string }>('/api/files', { path: configPath }, true),
    enabled: !!configPath,
  })

  // 获取可用运行时列表（含内置 + 自定义）
  const { data: runtimesData } = useQuery({
    queryKey: ['runtimes'],
    queryFn: () => apiGet<{ runtimes: Array<{ alias: string; available: boolean; source: string }> }>('/api/runtimes', undefined, true),
  })

  const yamlContent = draftYaml ?? fileContent?.content ?? ''
  const setYamlContent = onDraftChange

  // 页面级提升的可视化草稿状态（由 ExtensionDetailPage 按 [name, serviceParam] 生命周期管理）：
  // 1) 与 yamlContent 解耦，杜绝每次按键经 serializeExtConfig -> parseExtConfig 往返吞逗号/弹回 user；
  // 2) 切换 Overview/Config/Env 标签导致 ConfigTab 卸载重挂时不丢失未保存修改（E-04-01）；
  // 3) 切换不同扩展时由父组件一并重置，杜绝跨扩展旧草稿复活。
  const parsedForm = useMemo(() => parseExtConfig(yamlContent), [yamlContent])
  const form = visualDraft ?? parsedForm

  const identityErrors = useMemo(() => validateIdentity({
    identityMode: form.identityMode,
    run_as: form.run_as,
    run_as_uid: form.run_as_uid,
    run_as_gid: form.run_as_gid,
    run_as_groups: form.run_as_groups,
  }), [form.identityMode, form.run_as, form.run_as_uid, form.run_as_gid, form.run_as_groups])

  const concurrencyError = useMemo(() => validateConcurrency(form.concurrency), [form.concurrency])

  // 运行时下拉选项（动态获取 + 兜底内置 + 当前值兜底）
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
    // 兜底：API 无结果时仅显示内置运行时 bash/sh
    if (opts.length === 1) {
      for (const r of ['bash', 'sh']) {
        opts.push({ value: r, label: r })
      }
    }
    // 如果当前值不在列表中，追加一项以保证显示
    if (form.runtime && !seen.has(form.runtime)) {
      opts.push({ value: form.runtime, label: form.runtime })
    }
    return opts
  }, [runtimesData, form.runtime])

  // 更新可视化表单草稿（不立即往返写回 YAML，保留用户输入中间态与待校验非法值）
  const updateForm = (patch: Partial<ExtConfigForm>) => {
    onVisualDraftChange({ ...form, ...patch })
  }

  // 模式切换时显式同步草稿；若可视化身份参数非法，阻止切到 YAML 防止静默丢弃非法字段
  const handleSwitchMode = (mode: 'visual' | 'yaml') => {
    if (mode === editMode) return
    if (mode === 'yaml') {
      if (visualDraft) {
        const firstErr = Object.values(identityErrors)[0]
        if (firstErr) {
          toast.error(`请先修正身份参数再切换到 YAML 模式：${firstErr}`)
          return
        }
        if (concurrencyError) {
          toast.error(`请先修正并发策略再切换到 YAML 模式：${concurrencyError}`)
          return
        }
        setYamlContent(serializeExtConfig(visualDraft, yamlContent))
        onVisualDraftChange(null)
      }
    } else {
      onVisualDraftChange(null)
    }
    onEditModeChange(mode)
  }

  // REQ-2.11.4: 统一通过 PUT /api/files 保存文件
  const saveMutation = useMutation({
    mutationFn: (newContent: string) => apiPutFile(configPath!, newContent, true),
    onSuccess: (_data, savedContent) => {
      // 先同步写入查询缓存再清空草稿，消除 invalidateQueries 重拉 RTT 期间回闪旧配置的闪烁
      queryClient.setQueryData(['extension-config', name, configPath], {
        path: configPath!,
        content: savedContent,
      })
      onVisualDraftChange(null)
      onDraftChange(null)
      toast.success('配置已保存')
      queryClient.invalidateQueries({ queryKey: ['extension', name, service ?? ''] })
      queryClient.invalidateQueries({ queryKey: ['extension-config', name, configPath] })
      queryClient.invalidateQueries({ queryKey: ['extensions'] })
      queryClient.invalidateQueries({ queryKey: ['extensions-list'] })
      queryClient.invalidateQueries({ queryKey: ['cron-extensions'] })
      queryClient.invalidateQueries({ queryKey: ['extensions-for-cron'] })
      if (service) {
        queryClient.invalidateQueries({ queryKey: ['service-extensions', service] })
      }
    },
    onError: (err: unknown) => { toast.error(describeSaveFailure(err, '保存配置失败')) },
  })

  if (!configPath) {
    return (
      <Card>
        <CardHeader><CardTitle>{t.extension.configEditor}</CardTitle></CardHeader>
        <CardContent>
          <div className="min-h-[200px] rounded-md border border-dashed border-[var(--color-border-secondary)] bg-[var(--color-bg-tertiary)] flex items-center justify-center text-sm text-[var(--color-text-tertiary)]">
            无法获取配置文件路径
          </div>
        </CardContent>
      </Card>
    )
  }

  if (isLoading) {
    return (
      <Card>
        <CardContent className="py-8 flex items-center justify-center text-sm text-[var(--color-text-tertiary)]">
          <Loader2 className="h-4 w-4 animate-spin mr-2" />
          {t.common.loading}
        </CardContent>
      </Card>
    )
  }

  // E-01-02 修复：meta.yaml 读取失败时明确展示错误态与重试按钮，禁止在空表单上误保存覆盖
  if (isError) {
    return (
      <Card>
        <CardContent className="py-8 flex flex-col items-center justify-center gap-3 text-sm text-[var(--color-text-error)]">
          <AlertTriangle className="h-6 w-6" />
          <span>读取配置文件失败，为防止覆盖原配置已禁用编辑</span>
          <Button variant="default" size="sm" onClick={() => refetch()}>重试读取</Button>
        </CardContent>
      </Card>
    )
  }

  return (
    <div className="space-y-4">
      {/* 模式切换 + 保存 */}
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-1 rounded-md border border-[var(--color-border-secondary)] p-0.5">
          <button
            onClick={() => handleSwitchMode('visual')}
            className={`flex items-center gap-1.5 px-3 py-1.5 rounded text-xs font-medium transition-colors ${
              editMode === 'visual'
                ? 'bg-[var(--color-surface-hover)] text-[var(--color-brand-primary)]'
                : 'text-[var(--color-text-tertiary)] hover:text-[var(--color-text-primary)]'
            }`}
          >
            <FormInput className="h-3.5 w-3.5" /> 可视化
          </button>
          <button
            onClick={() => handleSwitchMode('yaml')}
            className={`flex items-center gap-1.5 px-3 py-1.5 rounded text-xs font-medium transition-colors ${
              editMode === 'yaml'
                ? 'bg-[var(--color-surface-hover)] text-[var(--color-brand-primary)]'
                : 'text-[var(--color-text-tertiary)] hover:text-[var(--color-text-primary)]'
            }`}
          >
            <Code className="h-3.5 w-3.5" /> YAML
          </button>
        </div>
        <Button
          variant="primary"
          size="sm"
          onClick={() => {
            if (editMode === 'visual') {
              const badCron = form.triggers_on_schedule.find((s) => !s.cron.trim() || !isValidFiveFieldCron(s.cron))
              if (badCron) {
                toast.error(`无效的 5 段 Cron 表达式：${badCron.cron || '（空）'}`)
                return
              }
              const firstErr = Object.values(identityErrors)[0]
              if (firstErr) {
                toast.error(`身份参数无效：${firstErr}`)
                return
              }
              if (concurrencyError) {
                toast.error(`并发策略无效：${concurrencyError}`)
                return
              }
              let serialized: string
              try {
                serialized = serializeExtConfig(form, yamlContent)
              } catch (err) {
                toast.error(err instanceof Error ? err.message : '配置序列化失败，已阻止保存')
                return
              }
              setYamlContent(serialized)
              saveMutation.mutate(serialized)
              return
            }
            saveMutation.mutate(yamlContent)
          }}
          disabled={saveMutation.isPending}
        >
          {saveMutation.isPending ? <Loader2 className="h-4 w-4 animate-spin mr-1" /> : <Save className="h-4 w-4 mr-1" />}
          {t.files.save}
        </Button>
      </div>

      {editMode === 'yaml' ? (
        <Card>
          <CardContent>
            <div className="h-[600px] w-full overflow-hidden rounded-md border border-[var(--color-border-secondary)]">
              <MonacoEditor
                value={yamlContent}
                onChange={setYamlContent}
                onSave={(val) => saveMutation.mutate(val)}
                filename={`${name}-meta.yaml`}
                height="600px"
              />
            </div>
          </CardContent>
        </Card>
      ) : (
        <>
          {/* 基本信息 */}
          <Card>
            <CardHeader><CardTitle>基本信息</CardTitle></CardHeader>
            <CardContent>
              <div className="grid grid-cols-2 gap-4">
                <div>
                  <label className="text-xs text-[var(--color-text-tertiary)]">名称</label>
                  <Input value={form.name} onChange={(e) => updateForm({ name: e.target.value })} className="mt-1 h-8 text-sm" />
                </div>
                <div>
                  <label className="text-xs text-[var(--color-text-tertiary)]">版本</label>
                  <Input value={form.version} onChange={(e) => updateForm({ version: e.target.value })} className="mt-1 h-8 text-sm" />
                </div>
                <div className="col-span-2">
                  <label className="text-xs text-[var(--color-text-tertiary)]">描述</label>
                  <Input value={form.description} onChange={(e) => updateForm({ description: e.target.value })} className="mt-1 h-8 text-sm" />
                </div>
                <div>
                  <label className="text-xs text-[var(--color-text-tertiary)]">启用</label>
                  <div className="mt-1">
                    <button
                      onClick={() => updateForm({ enabled: !form.enabled })}
                      className={`flex items-center gap-2 px-3 py-1.5 rounded-md text-sm border transition-colors ${
                        form.enabled
                          ? 'border-[var(--color-brand-primary)] bg-[var(--color-brand-primary)]/10 text-[var(--color-brand-primary)]'
                          : 'border-[var(--color-border-secondary)] text-[var(--color-text-tertiary)]'
                      }`}
                    >
                      {form.enabled ? <ToggleRight className="h-4 w-4" /> : <ToggleLeft className="h-4 w-4" />}
                      {form.enabled ? '已启用' : '已禁用'}
                    </button>
                  </div>
                </div>
              </div>
            </CardContent>
          </Card>

          {/* 执行配置 */}
          <Card>
            <CardHeader><CardTitle>执行配置</CardTitle></CardHeader>
            <CardContent>
              <div className="grid grid-cols-2 gap-4">
                <div>
                  <label className="text-xs text-[var(--color-text-tertiary)]">入口脚本</label>
                  <Input value={form.entry} onChange={(e) => updateForm({ entry: e.target.value })} className="mt-1 h-8 text-sm font-mono" placeholder="run.sh" />
                </div>
                <div>
                  <label className="text-xs text-[var(--color-text-tertiary)]">运行时</label>
                  <Input
                    value={form.runtime}
                    onChange={(e) => updateForm({ runtime: e.target.value })}
                    className="mt-1 h-8 text-sm font-mono"
                    placeholder="bash / sh / python3 / node 或绝对路径"
                    list="ext-config-runtime-options"
                  />
                  <datalist id="ext-config-runtime-options">
                    {runtimeOptions.filter((o) => o.value).map((o) => (
                      <option key={o.value} value={o.value} />
                    ))}
                  </datalist>
                </div>
                <div>
                  <label className="text-xs text-[var(--color-text-tertiary)]">超时(秒)</label>
                  <Input type="number" value={form.timeout_seconds} onChange={(e) => updateForm({ timeout_seconds: Number(e.target.value) || 600 })} className="mt-1 h-8 text-sm" />
                </div>
                <div>
                  <label className="text-xs text-[var(--color-text-tertiary)]">并发策略</label>
                  <ConcurrencySelect
                    className="mt-1"
                    compact
                    value={form.concurrency}
                    onChange={(v) => updateForm({ concurrency: v })}
                    error={concurrencyError}
                  />
                </div>
              </div>
              {/* §2.2.13: 执行身份 — User 模式与 UID 模式互斥，留空则服务级扩展继承服务身份/全局扩展继承 supd 启动用户 */}
              <div className="mt-4 border-t border-[var(--color-border-secondary)] pt-3">
                <div className="flex items-center justify-between">
                  <label className="text-xs text-[var(--color-text-tertiary)]">执行身份</label>
                  <div className="flex gap-1">
                    <button
                      type="button"
                      onClick={() => updateForm({ identityMode: 'user' })}
                      className={`px-2.5 py-1 text-xs rounded border transition-colors ${form.identityMode === 'user' ? 'bg-[var(--color-btn-primary-bg)] text-[var(--color-btn-primary-text)] border-[var(--color-btn-primary-bg)]' : 'border-[var(--color-border-secondary)] text-[var(--color-text-secondary)] hover:bg-[var(--color-bg-secondary)]'}`}
                    >
                      按用户名（run_as）
                    </button>
                    <button
                      type="button"
                      onClick={() => updateForm({ identityMode: 'uid' })}
                      className={`px-2.5 py-1 text-xs rounded border transition-colors ${form.identityMode === 'uid' ? 'bg-[var(--color-btn-primary-bg)] text-[var(--color-btn-primary-text)] border-[var(--color-btn-primary-bg)]' : 'border-[var(--color-border-secondary)] text-[var(--color-text-secondary)] hover:bg-[var(--color-bg-secondary)]'}`}
                    >
                      按 UID（run_as_uid）
                    </button>
                  </div>
                </div>
                <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">
                  {form.identityMode === 'uid'
                    ? '直接指定数字 uid/gid，不依赖 /etc/passwd（适用于 NAS 固定 uid 服务）；留空则继承 supd 启动用户'
                    : '通过用户名查找（需存在于 /etc/passwd）；服务级扩展留空则继承服务身份，全局扩展留空则继承 supd 启动用户'}
                </p>
                {form.identityMode === 'user' ? (
                  <div className="mt-2 grid grid-cols-2 gap-4">
                    <div>
                      <label className="text-xs text-[var(--color-text-tertiary)]">运行用户（run_as）</label>
                      <Input value={form.run_as} onChange={(e) => updateForm({ run_as: e.target.value })} className="mt-1 h-8 text-sm font-mono" placeholder="root" />
                    </div>
                  </div>
                ) : (
                  <div className="mt-2 grid grid-cols-3 gap-4">
                    <div>
                      <label className="text-xs text-[var(--color-text-tertiary)]">UID</label>
                      <Input type="number" value={form.run_as_uid} onChange={(e) => updateForm({ run_as_uid: e.target.value })} className="mt-1 h-8 text-sm font-mono" placeholder="1000" />
                      {identityErrors.run_as_uid && (
                        <p className="mt-1 text-xs text-[var(--color-text-error)]">{identityErrors.run_as_uid}</p>
                      )}
                    </div>
                    <div>
                      <label className="text-xs text-[var(--color-text-tertiary)]">GID（留空=UID）</label>
                      <Input type="number" value={form.run_as_gid} onChange={(e) => updateForm({ run_as_gid: e.target.value })} className="mt-1 h-8 text-sm font-mono" placeholder="1000" />
                      {identityErrors.run_as_gid && (
                        <p className="mt-1 text-xs text-[var(--color-text-error)]">{identityErrors.run_as_gid}</p>
                      )}
                    </div>
                    <div>
                      <label className="text-xs text-[var(--color-text-tertiary)]">补充组（逗号分隔）</label>
                      <Input value={form.run_as_groups} onChange={(e) => updateForm({ run_as_groups: e.target.value })} className="mt-1 h-8 text-sm font-mono" placeholder="27, 100" />
                      {identityErrors.run_as_groups && (
                        <p className="mt-1 text-xs text-[var(--color-text-error)]">{identityErrors.run_as_groups}</p>
                      )}
                    </div>
                  </div>
                )}
              </div>
            </CardContent>
          </Card>

          {/* UI 配置 */}
          <Card>
            <CardHeader><CardTitle>UI 配置</CardTitle></CardHeader>
            <CardContent>
              <div className="grid grid-cols-2 gap-4">
                <div>
                  <label className="text-xs text-[var(--color-text-tertiary)]">显示日志</label>
                  <div className="mt-1">
                    <button
                      onClick={() => updateForm({ ui_show_logs: !form.ui_show_logs })}
                      className={`flex items-center gap-2 px-3 py-1.5 rounded-md text-sm border transition-colors ${
                        form.ui_show_logs
                          ? 'border-[var(--color-brand-primary)] bg-[var(--color-brand-primary)]/10 text-[var(--color-brand-primary)]'
                          : 'border-[var(--color-border-secondary)] text-[var(--color-text-tertiary)]'
                      }`}
                    >
                      {form.ui_show_logs ? <ToggleRight className="h-4 w-4" /> : <ToggleLeft className="h-4 w-4" />}
                      {form.ui_show_logs ? '显示' : '隐藏'}
                    </button>
                  </div>
                </div>
                <div>
                  <label className="text-xs text-[var(--color-text-tertiary)]">按钮样式</label>
                  <Select
                    className="mt-1 w-full"
                    value={form.ui_button_style}
                    onChange={(e) => updateForm({ ui_button_style: e.target.value })}
                    options={[
                      { value: 'primary', label: 'primary — 主按钮' },
                      { value: 'default', label: 'default — 默认' },
                      { value: 'danger', label: 'danger — 危险' },
                    ]}
                  />
                </div>
              </div>
            </CardContent>
          </Card>

          {/* Actions 配置 */}
          <Card>
            <CardHeader>
              <div className="flex items-center justify-between">
                <CardTitle>Actions (动作按钮)</CardTitle>
                <Button variant="default" size="sm" onClick={() => updateForm({ actions: [...form.actions, { id: '', label: '', button_style: 'default', operations: [] }] })}>
                  <Plus className="h-3.5 w-3.5" /> 添加
                </Button>
              </div>
            </CardHeader>
            <CardContent>
              {form.actions.length === 0 ? (
                <p className="text-center text-sm text-[var(--color-text-tertiary)] py-4">无动作按钮，点击"添加"创建</p>
              ) : (
                <div className="space-y-3">
                  {form.actions.map((act, idx) => (
                    <div key={idx} className="grid grid-cols-12 gap-2 items-center p-2 rounded-md border border-[var(--color-border-secondary)] bg-[var(--color-bg-tertiary)]">
                      <div className="col-span-3">
                        <Input value={act.id} onChange={(e) => { const a = [...form.actions]; a[idx] = { ...act, id: e.target.value }; updateForm({ actions: a }) }} placeholder="ID" className="h-7 text-xs font-mono" />
                      </div>
                      <div className="col-span-4">
                        <Input value={act.label} onChange={(e) => { const a = [...form.actions]; a[idx] = { ...act, label: e.target.value }; updateForm({ actions: a }) }} placeholder="标签" className="h-7 text-xs" />
                      </div>
                      <div className="col-span-4">
                        <Select className="w-full" value={act.button_style} onChange={(e) => { const a = [...form.actions]; a[idx] = { ...act, button_style: e.target.value }; updateForm({ actions: a }) }} options={[
                          { value: 'primary', label: 'primary' },
                          { value: 'default', label: 'default' },
                          { value: 'danger', label: 'danger' },
                        ]} />
                      </div>
                      <div className="col-span-1 flex justify-center">
                        <Button variant="danger" size="sm" onClick={() => updateForm({ actions: form.actions.filter((_, i) => i !== idx) })}>
                          <Trash2 className="h-3 w-3" />
                        </Button>
                      </div>
                      <div className="col-span-12">
                        <label className="mb-1 block text-[10px] text-[var(--color-text-tertiary)]">{t.extension.operationsLabel}</label>
                        <OperationsTagInput
                          value={act.operations}
                          onChange={(ops) => { const a = [...form.actions]; a[idx] = { ...act, operations: ops }; updateForm({ actions: a }) }}
                        />
                      </div>
                    </div>
                  ))}
                </div>
              )}
            </CardContent>
          </Card>

          {/* Triggers 配置 */}
          <Card>
            <CardHeader><CardTitle>Triggers (触发条件)</CardTitle></CardHeader>
            <CardContent>
              <div className="space-y-4">
                {/* on_demand */}
                <div>
                  <button
                    onClick={() => updateForm({ triggers_on_demand: !form.triggers_on_demand })}
                    className={`flex items-center gap-2 px-3 py-1.5 rounded-md text-sm border transition-colors ${
                      form.triggers_on_demand
                        ? 'border-[var(--color-brand-primary)] bg-[var(--color-brand-primary)]/10 text-[var(--color-brand-primary)]'
                        : 'border-[var(--color-border-secondary)] text-[var(--color-text-tertiary)]'
                    }`}
                  >
                    {form.triggers_on_demand ? <ToggleRight className="h-4 w-4" /> : <ToggleLeft className="h-4 w-4" />}
                    on_demand — 手动触发
                  </button>
                </div>

                {/* on_schedule */}
                <div>
                  <div className="flex items-center justify-between mb-2">
                    <span className="text-xs font-medium text-[var(--color-text-secondary)]">on_schedule — 定时触发</span>
                    <Button variant="default" size="sm" onClick={() => updateForm({ triggers_on_schedule: [...form.triggers_on_schedule, { cron: '', action: '' }] })}>
                      <Plus className="h-3 w-3" /> 添加
                    </Button>
                  </div>
                  {form.triggers_on_schedule.map((s, idx) => {
                    const cronTrim = s.cron.trim()
                    const cronValid = cronTrim !== '' && isValidFiveFieldCron(cronTrim)
                    const cronPreview = cronValid ? previewCronSchedule(cronTrim) : null
                    return (
                      <div key={idx} className="mb-2 space-y-1">
                        <div className="flex gap-2 items-center">
                          <Input value={s.cron} onChange={(e) => { const a = [...form.triggers_on_schedule]; a[idx] = { ...s, cron: e.target.value }; updateForm({ triggers_on_schedule: a }) }} placeholder="cron 表达式（如 0 9 * * MON-FRI）" className="h-7 text-xs font-mono flex-1" />
                          <Input value={s.action} onChange={(e) => { const a = [...form.triggers_on_schedule]; a[idx] = { ...s, action: e.target.value }; updateForm({ triggers_on_schedule: a }) }} placeholder="action" className="h-7 text-xs font-mono w-32" />
                          <Button variant="danger" size="sm" onClick={() => updateForm({ triggers_on_schedule: form.triggers_on_schedule.filter((_, i) => i !== idx) })}>
                            <Trash2 className="h-3 w-3" />
                          </Button>
                        </div>
                        {cronTrim === '' ? (
                          <div className="text-[11px] text-[var(--color-text-error)]">请填写 5 段 Cron 表达式</div>
                        ) : !cronValid ? (
                          <div className="text-[11px] text-[var(--color-text-error)]">无效的 5 段 Cron 表达式（周字段为 0-6/SUN-SAT）</div>
                        ) : cronPreview ? (
                          <div className="text-[11px] text-[var(--color-text-tertiary)]">{cronPreview}（Asia/Shanghai）</div>
                        ) : null}
                      </div>
                    )
                  })}
                </div>

                {/* service_lifecycle */}
                <div>
                  <div className="flex items-center justify-between mb-2">
                    <span className="text-xs font-medium text-[var(--color-text-secondary)]">service_lifecycle — 服务生命周期</span>
                    <Button variant="default" size="sm" onClick={() => updateForm({ triggers_service_lifecycle: [...form.triggers_service_lifecycle, { event: '', action: '' }] })}>
                      <Plus className="h-3 w-3" /> 添加
                    </Button>
                  </div>
                  {form.triggers_service_lifecycle.map((s, idx) => (
                    <div key={idx} className="flex gap-2 items-center mb-2">
                      <Select className="w-32" value={s.event} onChange={(e) => { const a = [...form.triggers_service_lifecycle]; a[idx] = { ...s, event: e.target.value }; updateForm({ triggers_service_lifecycle: a }) }} placeholder="选择事件..." options={[
                        { value: 'pre_start', label: 'pre_start' },
                        { value: 'post_ready', label: 'post_ready' },
                        { value: 'on_failure', label: 'on_failure' },
                        { value: 'pre_stop', label: 'pre_stop' },
                      ]} />
                      <Input value={s.action} onChange={(e) => { const a = [...form.triggers_service_lifecycle]; a[idx] = { ...s, action: e.target.value }; updateForm({ triggers_service_lifecycle: a }) }} placeholder="action" className="h-7 text-xs font-mono flex-1" />
                      <Button variant="danger" size="sm" onClick={() => updateForm({ triggers_service_lifecycle: form.triggers_service_lifecycle.filter((_, i) => i !== idx) })}>
                        <Trash2 className="h-3 w-3" />
                      </Button>
                    </div>
                  ))}
                </div>

                {/* supd_lifecycle */}
                <div>
                  <div className="flex items-center justify-between mb-2">
                    <span className="text-xs font-medium text-[var(--color-text-secondary)]">supd_lifecycle — supd 生命周期</span>
                    <Button variant="default" size="sm" onClick={() => updateForm({ triggers_supd_lifecycle: [...form.triggers_supd_lifecycle, { event: '', action: '' }] })}>
                      <Plus className="h-3 w-3" /> 添加
                    </Button>
                  </div>
                  {form.triggers_supd_lifecycle.map((s, idx) => (
                    <div key={idx} className="flex gap-2 items-center mb-2">
                      <Select className="w-32" value={s.event} onChange={(e) => { const a = [...form.triggers_supd_lifecycle]; a[idx] = { ...s, event: e.target.value }; updateForm({ triggers_supd_lifecycle: a }) }} placeholder="选择事件..." options={[
                        { value: 'pre_start', label: 'pre_start' },
                        { value: 'post_ready', label: 'post_ready' },
                        { value: 'pre_shutdown', label: 'pre_shutdown' },
                      ]} />
                      <Input value={s.action} onChange={(e) => { const a = [...form.triggers_supd_lifecycle]; a[idx] = { ...s, action: e.target.value }; updateForm({ triggers_supd_lifecycle: a }) }} placeholder="action" className="h-7 text-xs font-mono flex-1" />
                      <Button variant="danger" size="sm" onClick={() => updateForm({ triggers_supd_lifecycle: form.triggers_supd_lifecycle.filter((_, i) => i !== idx) })}>
                        <Trash2 className="h-3 w-3" />
                      </Button>
                    </div>
                  ))}
                </div>
              </div>
            </CardContent>
          </Card>
        </>
      )}
    </div>
  )
}

// --- 扩展环境变量可视化编辑 ---

export function EnvTab({ name, envPath, service }: { name: string; envPath?: string; service?: string }) {
  const queryClient = useQueryClient()
  // 两个独立状态：yamlContent（YAML 模式编辑）+ editEntries（可视化模式编辑）
  // 不再用 serialize→parse 往返，避免空 key 新增行被丢弃
  const [yamlContent, setYamlContent] = useState('')
  const [editEntries, setEditEntries] = useState<EnvEntry[]>([])
  const [initializedPath, setInitializedPath] = useState<string | null>(null)
  const [editMode, setEditMode] = useState<'visual' | 'yaml'>('visual')
  const [showSecrets, setShowSecrets] = useState(false)
  const [inheritedCollapsed, setInheritedCollapsed] = useState(true)

  // F-01-01：统一经 extension-scope 计算 env.yaml 路径（保留后端自定义目录 envPath，缺失时按作用域回退）
  const effectivePath = getExtensionEnvPath(name, service, envPath)
  const initialized = initializedPath === effectivePath

  // env.yaml 可能不存在：仅 404/FILE_NOT_FOUND 视为空文件，其余错误上抛 isError 并禁用保存，防止覆盖真实配置
  const { data: fileContent, isLoading, isError, refetch } = useQuery({
    queryKey: ['extension-env', name, effectivePath],
    queryFn: async () => {
      try {
        return await apiGet<{ path: string; content: string }>('/api/files', { path: effectivePath }, true)
      } catch (err: unknown) {
        if (isNotFoundError(err)) {
          return { path: effectivePath, content: '' }
        }
        throw err
      }
    },
    enabled: !!name,
    retry: false,
  })

  // 加载全局环境变量（用于继承/合并展示）
  const { data: globalEnv } = useQuery({
    queryKey: ['global-env'],
    queryFn: async () => {
      try {
        return await apiGet<{ env: Record<string, { value: string; enabled?: boolean; hint?: string }> }>('/api/settings/env', undefined, true)
      } catch {
        return { env: {} }
      }
    },
    enabled: !!name,
    retry: false,
  })

  // 加载服务环境变量（仅服务级扩展，用于继承/合并展示）
  const { data: serviceEnvContent } = useQuery({
    queryKey: ['service-env-for-ext', service],
    queryFn: async () => {
      try {
        const res = await apiGet<{ content: string }>('/api/files', { path: `services/${service}/env.yaml` }, true)
        return res.content
      } catch {
        return ''
      }
    },
    enabled: !!service,
    retry: false,
  })

  // 加载或切换作用域/effectivePath 时重新同步两个状态，避免跨作用域同名扩展残留旧内容串写
  if (!initialized && fileContent) {
    const content = fileContent.content || 'env: {}\n'
    setYamlContent(content)
    setEditEntries(parseEnvYaml(content))
    setInitializedPath(effectivePath)
  }

  const saveMutation = useMutation({
    mutationFn: (newContent: string) => apiPutFile(effectivePath, newContent, true),
    onSuccess: () => {
      toast.success('环境变量已保存')
      queryClient.invalidateQueries({ queryKey: ['extension-env', name, effectivePath] })
      queryClient.invalidateQueries({ queryKey: ['extension', name, service ?? ''] })
      queryClient.invalidateQueries({ queryKey: ['extensions'] })
      queryClient.invalidateQueries({ queryKey: ['extensions-list'] })
      if (service) {
        queryClient.invalidateQueries({ queryKey: ['service-extensions', service] })
      }
    },
    onError: (err: unknown) => { toast.error(describeSaveFailure(err, '保存环境变量失败')) },
  })

  // 切换模式时同步两个状态，避免跨模式数据丢失
  const switchMode = (mode: 'visual' | 'yaml') => {
    if (mode === editMode) return
    if (mode === 'yaml') {
      // 可视化 → YAML：将编辑中的条目序列化到 yamlContent
      setYamlContent(serializeEnvYaml(editEntries))
    } else {
      // YAML → 可视化：将 yamlContent 解析为条目
      setEditEntries(parseEnvYaml(yamlContent))
    }
    setEditMode(mode)
  }

  // 保存：根据当前模式取对应内容（E-03-04 校验重复环境变量键；读失败时严禁保存）
  const handleSave = () => {
    if (isError || !initialized) return
    if (editMode === 'visual') {
      const dupErr = validateEnvEntries(editEntries)
      if (dupErr) {
        toast.error(dupErr)
        return
      }
    }
    const content = editMode === 'visual' ? serializeEnvYaml(editEntries) : yamlContent
    saveMutation.mutate(content)
  }

  // 计算继承环境变量 + 最终生效环境变量（全局 → 服务 → 扩展，后者覆盖前者）
  const { inheritedEntries, mergedEntries } = useMemo(() => {
    const inherited: Array<{ key: string; value: string; source: string; overridden?: boolean }> = []
    const mergedMap = new Map<string, { value: string; source: string }>()

    // 1. 全局 env
    if (globalEnv?.env) {
      for (const [k, v] of Object.entries(globalEnv.env)) {
        if (v.enabled !== false) {
          inherited.push({ key: k, value: v.value ?? '', source: '全局' })
          mergedMap.set(k, { value: v.value ?? '', source: '全局' })
        }
      }
    }

    // 2. 服务 env（覆盖全局）
    if (service && serviceEnvContent) {
      const svcParsed = parseEnvYaml(serviceEnvContent)
      for (const e of svcParsed) {
        if (e.enabled !== false) {
          const existingIdx = inherited.findIndex((i) => i.key === e.key)
          if (existingIdx >= 0) {
            inherited[existingIdx] = { key: e.key, value: e.value, source: '服务', overridden: true }
          } else {
            inherited.push({ key: e.key, value: e.value, source: '服务' })
          }
          mergedMap.set(e.key, { value: e.value, source: '服务' })
        }
      }
    }

    // 3. 扩展自身 env（覆盖继承）
    const currentExtEntries = editMode === 'visual' ? editEntries : parseEnvYaml(yamlContent)
    for (const e of currentExtEntries) {
      if (e.key.trim() && e.enabled !== false) {
        mergedMap.set(e.key, { value: e.value, source: '扩展' })
      }
    }

    const merged = Array.from(mergedMap.entries()).map(([k, v]) => ({
      key: k, value: v.value, source: v.source,
    }))

    return { inheritedEntries: inherited, mergedEntries: merged }
  }, [globalEnv, serviceEnvContent, service, editEntries, yamlContent, editMode])

  if (isLoading) {
    return (
      <Card>
        <CardContent className="py-8 flex items-center justify-center text-sm text-[var(--color-text-tertiary)]">
          <Loader2 className="h-4 w-4 animate-spin mr-2" />
          {t.common.loading}
        </CardContent>
      </Card>
    )
  }

  if (isError) {
    return (
      <Card>
        <CardContent className="py-8 text-center space-y-3">
          <div className="text-sm text-[var(--color-text-error)]">
            环境变量文件加载失败，为防止覆盖原文件已禁用保存。
          </div>
          <Button size="sm" variant="default" onClick={() => refetch()}>
            重试
          </Button>
        </CardContent>
      </Card>
    )
  }

  return (
    <div className="space-y-4">
      {/* 模式切换 + 保存 */}
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-1 rounded-md border border-[var(--color-border-secondary)] p-0.5">
          <button
            onClick={() => switchMode('visual')}
            className={`flex items-center gap-1.5 px-3 py-1.5 rounded text-xs font-medium transition-colors ${
              editMode === 'visual'
                ? 'bg-[var(--color-surface-hover)] text-[var(--color-brand-primary)]'
                : 'text-[var(--color-text-tertiary)] hover:text-[var(--color-text-primary)]'
            }`}
          >
            <FormInput className="h-3.5 w-3.5" /> 可视化
          </button>
          <button
            onClick={() => switchMode('yaml')}
            className={`flex items-center gap-1.5 px-3 py-1.5 rounded text-xs font-medium transition-colors ${
              editMode === 'yaml'
                ? 'bg-[var(--color-surface-hover)] text-[var(--color-brand-primary)]'
                : 'text-[var(--color-text-tertiary)] hover:text-[var(--color-text-primary)]'
            }`}
          >
            <Code className="h-3.5 w-3.5" /> YAML
          </button>
        </div>
        <Button
          variant="primary"
          size="sm"
          onClick={handleSave}
          disabled={saveMutation.isPending || !initialized}
        >
          {saveMutation.isPending ? <Loader2 className="h-4 w-4 animate-spin mr-1" /> : <Save className="h-4 w-4 mr-1" />}
          {t.files.save}
        </Button>
      </div>

      {editMode === 'yaml' ? (
        <Card>
          <CardContent>
            <div className="h-[500px] w-full overflow-hidden rounded-md border border-[var(--color-border-secondary)]">
              <MonacoEditor
                value={yamlContent}
                onChange={setYamlContent}
                onSave={(val) => { if (!isError && initialized) saveMutation.mutate(val) }}
                filename={`${name}-env.yaml`}
                height="500px"
              />
            </div>
          </CardContent>
        </Card>
      ) : (
        <Card>
          <CardHeader>
            <div className="flex items-center justify-between">
              <div>
                <CardTitle>{t.extension.envEditor}</CardTitle>
                <CardDescription>{t.extension.envDesc}</CardDescription>
              </div>
              <div className="flex items-center gap-2">
                <button
                  onClick={() => setShowSecrets(!showSecrets)}
                  className="text-xs text-[var(--color-text-tertiary)] hover:text-[var(--color-text-primary)] underline"
                >
                  {showSecrets ? '隐藏敏感值' : '显示敏感值'}
                </button>
                <Button
                  variant="default"
                  size="sm"
                  onClick={() => setEditEntries([...editEntries, { key: '', value: '', enabled: true, hint: '' }])}
                >
                  <Plus className="h-3.5 w-3.5" /> 添加变量
                </Button>
              </div>
            </div>
          </CardHeader>
          <CardContent>
            {editEntries.length === 0 ? (
              <div className="py-8 text-center text-sm text-[var(--color-text-tertiary)]">
                暂无环境变量，点击"添加变量"创建
              </div>
            ) : (
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className="w-48">Key</TableHead>
                    <TableHead>Value</TableHead>
                    <TableHead className="w-64">Hint (说明)</TableHead>
                    <TableHead className="w-20">启用</TableHead>
                    <TableHead className="w-12">操作</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {editEntries.map((entry, idx) => {
                    const sensitive = isSensitiveKey(entry.key)
                    return (
                      <TableRow key={idx}>
                        <TableCell>
                          <Input
                            value={entry.key}
                            onChange={(e) => {
                              const a = [...editEntries]; a[idx] = { ...entry, key: e.target.value }
                              setEditEntries(a)
                            }}
                            placeholder="VAR_NAME"
                            className="h-7 text-xs font-mono"
                          />
                        </TableCell>
                        <TableCell>
                          <Input
                            type={sensitive && !showSecrets ? 'password' : 'text'}
                            value={entry.value}
                            onChange={(e) => {
                              const a = [...editEntries]; a[idx] = { ...entry, value: e.target.value }
                              setEditEntries(a)
                            }}
                            placeholder={sensitive ? '••••••' : 'value'}
                            className="h-7 text-xs font-mono"
                          />
                          {sensitive && (
                            <span className="text-[10px] text-[var(--color-text-tertiary)]">敏感字段</span>
                          )}
                        </TableCell>
                        <TableCell>
                          <Input
                            value={entry.hint}
                            onChange={(e) => {
                              const a = [...editEntries]; a[idx] = { ...entry, hint: e.target.value }
                              setEditEntries(a)
                            }}
                            placeholder="说明文字（可选）"
                            className="h-7 text-xs"
                          />
                        </TableCell>
                        <TableCell>
                          <button
                            onClick={() => {
                              const a = [...editEntries]; a[idx] = { ...entry, enabled: !entry.enabled }
                              setEditEntries(a)
                            }}
                            className={`flex items-center gap-1 px-2 py-1 rounded text-xs border transition-colors ${
                              entry.enabled
                                ? 'border-[var(--color-brand-primary)] bg-[var(--color-brand-primary)]/10 text-[var(--color-brand-primary)]'
                                : 'border-[var(--color-border-secondary)] text-[var(--color-text-tertiary)]'
                            }`}
                          >
                            {entry.enabled ? <ToggleRight className="h-3.5 w-3.5" /> : <ToggleLeft className="h-3.5 w-3.5" />}
                            {entry.enabled ? '是' : '否'}
                          </button>
                        </TableCell>
                        <TableCell>
                          <Button
                            variant="danger"
                            size="sm"
                            onClick={() => setEditEntries(editEntries.filter((_, i) => i !== idx))}
                          >
                            <Trash2 className="h-3 w-3" />
                          </Button>
                        </TableCell>
                      </TableRow>
                    )
                  })}
                </TableBody>
              </Table>
            )}
          </CardContent>
        </Card>
      )}

      {/* 继承环境变量（只读，可折叠） */}
      {inheritedEntries.length > 0 && (
        <Card>
          <CardHeader>
            <div
              className="flex items-center gap-2 cursor-pointer"
              onClick={() => setInheritedCollapsed(!inheritedCollapsed)}
            >
              {inheritedCollapsed
                ? <ChevronRight className="h-4 w-4 text-[var(--color-text-tertiary)]" />
                : <ChevronDown className="h-4 w-4 text-[var(--color-text-tertiary)]" />}
              <h4 className="text-sm font-medium text-[var(--color-text-primary)]">继承环境变量</h4>
              <Badge variant="secondary">{inheritedEntries.length}</Badge>
              <Badge variant="secondary">只读</Badge>
            </div>
          </CardHeader>
          {!inheritedCollapsed && (
            <CardContent>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className="w-48">Key</TableHead>
                    <TableHead>Value</TableHead>
                    <TableHead className="w-20">来源</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {inheritedEntries.map((entry, idx) => {
                    const sensitive = isSensitiveKey(entry.key)
                    return (
                      <TableRow key={idx} className={entry.overridden ? 'bg-[var(--color-surface-warning)]' : ''}>
                        <TableCell className="font-mono text-sm">
                          {entry.key}
                          {entry.overridden && <Badge variant="warning" className="ml-2 text-[10px]">覆盖</Badge>}
                        </TableCell>
                        <TableCell className="font-mono text-sm text-[var(--color-text-secondary)]">
                          {sensitive ? '••••••' : entry.value}
                        </TableCell>
                        <TableCell>
                          <Badge variant="secondary">{entry.source}</Badge>
                        </TableCell>
                      </TableRow>
                    )
                  })}
                </TableBody>
              </Table>
            </CardContent>
          )}
        </Card>
      )}

      {/* 最终生效环境变量（只读） */}
      {mergedEntries.length > 0 && (
        <Card>
          <CardHeader>
            <div className="flex items-center gap-2">
              <h4 className="text-sm font-medium text-[var(--color-text-primary)]">最终生效环境变量</h4>
              <Badge variant="secondary">{mergedEntries.length}</Badge>
              <Badge variant="secondary">只读</Badge>
            </div>
          </CardHeader>
          <CardContent>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead className="w-48">Key</TableHead>
                  <TableHead>Value</TableHead>
                  <TableHead className="w-20">来源</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {mergedEntries.map((entry, idx) => {
                  const sensitive = isSensitiveKey(entry.key)
                  return (
                    <TableRow key={idx}>
                      <TableCell className="font-mono text-sm">{entry.key}</TableCell>
                      <TableCell className="font-mono text-sm text-[var(--color-text-secondary)]">
                        {sensitive ? '••••••' : entry.value}
                      </TableCell>
                      <TableCell>
                        <Badge variant={entry.source === '扩展' ? 'info' : 'secondary'}>{entry.source}</Badge>
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      )}
    </div>
  )
}

// 运行历史 + 日志统一分栏视图（左：运行记录列表；右：日志内容）
// 支持 refetchInterval 实时轮询运行中任务的日志进度
function HistoryTab({ tasks }: { tasks: TaskHistory[] }) {
  // 扩展日志视图使用 useExtensionRunLog 本地状态流，不依赖 React Query 缓存
  const [selectedRunId, setSelectedRunId] = useState<string | null>(null)
  const [visibleCount, setVisibleCount] = useState(50)

  // 默认选中最新一条（useEffect 避免渲染中 setState）
  useEffect(() => {
    if (!selectedRunId && tasks.length > 0 && tasks[0]) {
      setSelectedRunId(tasks[0].run_id)
    }
  }, [tasks, selectedRunId])

  const selectedTask = tasks.find((t) => t.run_id === selectedRunId)
  const isRunning = selectedTask?.state === 'running' || selectedTask?.state === 'pending'

  // 日志查询 — E-05-01 增量游标 + apiLongPoll
  const { data: logsData, isLoading: loadingLogs, reset: resetRunLogs } = useExtensionRunLog(selectedRunId, isRunning)

  if (tasks.length === 0) {
    return (
      <Card>
        <CardContent className="py-8 text-center text-sm text-[var(--color-text-secondary)]">
          {t.extension.noHistory}
        </CardContent>
      </Card>
    )
  }

  const lines = logsData?.lines ?? []

  return (
    <Card>
      <CardContent className="p-0">
        <div className="flex h-[600px]">
          {/* 左侧：运行记录列表 */}
          <div className="w-72 border-r border-[var(--color-border-primary)] overflow-y-auto">
            <div className="sticky top-0 bg-[var(--color-surface-secondary)] border-b border-[var(--color-border-primary)] px-3 py-2 text-xs font-medium text-[var(--color-text-tertiary)]">
              运行记录 ({Math.min(visibleCount, tasks.length)} / {tasks.length})
            </div>
            {tasks.slice(0, visibleCount).map((task) => {
              const isSelected = task.run_id === selectedRunId
              const taskRunning = task.state === 'running' || task.state === 'pending'
              return (
                <button
                  key={task.run_id}
                  onClick={() => setSelectedRunId(task.run_id)}
                  className={`w-full text-left px-3 py-2 border-b border-[var(--color-border-secondary)] transition-colors ${
                    isSelected
                      ? 'bg-[var(--color-surface-hover)] border-l-2 border-l-[var(--color-brand-primary)]'
                      : 'hover:bg-[var(--color-surface-hover)]'
                  }`}
                >
                  <div className="flex items-center gap-2 mb-1">
                    {statusIcon[task.state]}
                    <span className="text-xs font-mono text-[var(--color-text-secondary)] truncate">
                      {task.run_id.slice(0, 8)}
                    </span>
                    {taskRunning && (() => {
                      const meta = getTaskStatusMeta(task.state)
                      return (
                        <Badge variant={meta.variant} className="text-[10px] px-1 py-0">{meta.label}</Badge>
                      )
                    })()}
                  </div>
                  <div className="text-[10px] text-[var(--color-text-tertiary)] mb-0.5">
                    {task.started_at ? new Date(task.started_at).toLocaleString('zh-CN') : '-'}
                  </div>
                  {taskRunning && typeof task.progress === 'number' && task.progress > 0 && (
                    <div className="mb-0.5">
                      <div className="flex items-center justify-between text-[10px] text-[var(--color-text-tertiary)] mb-0.5">
                        <span>进度</span>
                        <span className="font-mono">{task.progress}%</span>
                      </div>
                      <div className="h-0.5 w-full rounded-full bg-[var(--color-surface-tertiary)] overflow-hidden">
                        <div
                          className="h-full rounded-full bg-[var(--color-brand-primary)] transition-all duration-300"
                          style={{ width: `${Math.min(task.progress, 100)}%` }}
                        />
                      </div>
                    </div>
                  )}
                  {task.result_msg && (
                    <div className="text-[11px] text-[var(--color-text-secondary)] truncate">
                      {task.result_msg}
                    </div>
                  )}
                </button>
              )
            })}
            {tasks.length > visibleCount && (
              <div className="p-2 text-center">
                <Button
                  variant="default"
                  size="sm"
                  onClick={() => setVisibleCount((c) => c + 50)}
                >
                  加载更多（剩余 {tasks.length - visibleCount} 条）
                </Button>
              </div>
            )}
          </div>

          {/* 右侧：日志内容 */}
          <div className="flex-1 flex flex-col">
            {/* 状态栏 */}
            <div className="flex items-center justify-between border-b border-[var(--color-border-primary)] px-4 py-2 bg-[var(--color-surface-secondary)]">
              <div className="flex items-center gap-2">
                {selectedTask && statusIcon[selectedTask.state]}
                <span className="text-xs font-mono text-[var(--color-text-secondary)]">
                  {selectedRunId?.slice(0, 8)}
                </span>
                {selectedTask && (() => {
                  const meta = getTaskStatusMeta(selectedTask.state)
                  return (
                    <Badge variant={meta.variant} className="text-[10px]">
                      {meta.label}
                    </Badge>
                  )
                })()}
                {isRunning && (
                  <span className="text-[10px] text-[var(--color-brand-primary)] flex items-center gap-1">
                    <Loader2 className="h-3 w-3 animate-spin" />
                    实时更新中
                  </span>
                )}
              </div>
              <div className="flex items-center gap-2">
                {selectedTask?.exit_code != null && (
                  <span className="text-[10px] text-[var(--color-text-tertiary)]">
                    退出码: {selectedTask.exit_code}
                  </span>
                )}
                {selectedRunId && (
                  <button
                    onClick={() => {
                      apiDelete(`/api/extensions/runs/${encodeURIComponent(selectedRunId)}/logs`, true)
                        .then(() => {
                          resetRunLogs()
                        })
                        .catch((err) => {
                          toast.error(getErrorMessage(err, '清空日志失败'))
                        })
                    }}
                    className="text-xs text-[var(--color-text-tertiary)] hover:text-[var(--color-text-primary)] hover:bg-[var(--color-surface-hover)] rounded px-2 py-0.5 flex items-center gap-1"
                    title="清空当前运行的日志"
                  >
                    <Eraser className="h-3 w-3" /> 清空
                  </button>
                )}
              </div>
            </div>
            {/* 日志内容 */}
            <div className="flex-1 overflow-auto p-3">
              {loadingLogs ? (
                <div className="flex items-center justify-center py-8 text-sm text-[var(--color-text-tertiary)]">
                  <Loader2 className="h-4 w-4 animate-spin mr-2" />
                  {t.common.loading}
                </div>
              ) : lines.length > 0 ? (
                <pre className="whitespace-pre-wrap break-all text-xs font-mono text-[var(--color-text-secondary)] leading-relaxed">
                  {lines.join('\n')}
                </pre>
              ) : (
                <div className="flex items-center justify-center py-8 text-sm text-[var(--color-text-tertiary)]">
                  暂无日志
                </div>
              )}
            </div>
          </div>
        </div>
      </CardContent>
    </Card>
  )
}

export default function ExtensionDetailPage() {
  const { name } = useParams<{ name: string }>()
  const [searchParams] = useSearchParams()
  const serviceParam = searchParams.get('service') || ''
  if (!name) return null
  return <ExtensionDetailPageContent key={`${name}:${serviceParam}`} name={name} serviceParam={serviceParam} />
}

function ExtensionDetailPageContent({ name, serviceParam }: { name: string; serviceParam: string }) {
  const [searchParams, setSearchParams] = useSearchParams()
  const initialTab = searchParams.get('tab') || 'overview'
  const [activeTab, setActiveTab] = useState(initialTab)
  useEffect(() => {
    const tab = searchParams.get('tab')
    if (tab && tab !== activeTab) setActiveTab(tab)
  }, [searchParams])
  const handleTabChange = (tab: string) => {
    setActiveTab(tab)
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev)
      next.set('tab', tab)
      return next
    }, { replace: true })
  }
  const navigate = useNavigate()
  // E-04-01 修复：页面级保留 ConfigTab 草稿（含 YAML、可视化草稿与编辑模式），切换标签不丢失未保存修改
  const [configDraft, setConfigDraft] = useState<string | null>(null)
  const [configVisualDraft, setConfigVisualDraft] = useState<ExtConfigForm | null>(null)
  const [configEditMode, setConfigEditMode] = useState<'visual' | 'yaml'>('visual')
  useEffect(() => {
    setConfigDraft(null)
    setConfigVisualDraft(null)
    setConfigEditMode('visual')
  }, [name, serviceParam])

  const { data: ext, isLoading: loadingExt, isError: errorExt } = useQuery({
    queryKey: [...QUERY_KEYS.EXTENSION_DETAIL, name, serviceParam],
    queryFn: () =>
      apiGet<Record<string, unknown>>(
        serviceParam
          ? `/api/extensions/${encodeURIComponent(name ?? '')}?service=${encodeURIComponent(serviceParam)}`
          : `/api/extensions/${encodeURIComponent(name ?? '')}`,
        undefined,
        true,
      ),
    enabled: !!name,
  })

  const { data: historyData, isLoading: loadingHistory, isError: errorHistory, refetch: refetchHistory } = useQuery({
    queryKey: [...QUERY_KEYS.EXTENSION_RUNS, name, serviceParam],
    queryFn: () =>
      apiGet<TaskHistory[]>(
        '/api/extensions/runs',
        { extension_name: name, ...(serviceParam ? { service_name: serviceParam } : {}) },
        true,
      ),
    enabled: !!name,
    // 有运行中任务时每 2s 轮询，更新列表状态
    refetchInterval: (query) => {
      const runs = query.state.data as TaskHistory[] | undefined
      const hasRunning = runs?.some((r) => r.state === 'running' || r.state === 'pending')
      return hasRunning ? 2000 : false
    },
  })

  if (!name) return null

  // E-01-002: 加载时显示 skeleton 占位，避免白屏
  if (loadingExt) {
    return (
      <div className="space-y-4">
        <SkeletonCard />
        <SkeletonCard />
      </div>
    )
  }

  // E-01-004 修复：加载失败时显示明确提示，与 ServiceDetail 一致
  if (errorExt || !ext) {
    return (
      <div className="flex flex-col items-center justify-center gap-3 py-20">
        <AlertTriangle className="h-10 w-10 text-[var(--color-text-warning)]" />
        <p className="text-sm text-[var(--color-text-secondary)]">
          扩展「{name}」不存在或加载失败
        </p>
        <Button variant="default" size="sm" onClick={() => navigate('/extensions')}>
          返回扩展列表
        </Button>
      </div>
    )
  }

  const resolvedService = ext.service ? String(ext.service) : (serviceParam || undefined)

  return (
    <div className="space-y-4">
      {/* 面包屑 + 标题 */}
      <div className="flex items-center justify-between">
        <h1 className="text-xl font-semibold text-[var(--color-text-primary)]">{name}</h1>
        <Badge variant={String(ext?.display_state) === 'active' ? 'success' : String(ext?.display_state) === 'failed' || String(ext?.display_state) === 'config_error' ? 'danger' : 'default'}>
          {String(ext?.display_state ?? '-')}
        </Badge>
      </div>

      {/* R-06 修复：meta.yaml 解析失败或配置错误时，详情页顶部显示错误诊断 */}
      {Array.isArray(ext?.config_errors) && ext!.config_errors!.length > 0 && (
        <div className="rounded-md border border-[var(--color-border-error)] bg-[var(--color-surface-error)] p-3">
          <div className="flex items-start gap-2">
            <AlertTriangle className="h-4 w-4 text-[var(--color-text-error)] shrink-0 mt-0.5" />
            <div className="flex flex-col gap-1 min-w-0">
              <p className="text-sm font-medium text-[var(--color-text-error)]">配置错误</p>
              <ul className="text-xs text-[var(--color-text-secondary)] space-y-0.5 break-all">
                {(ext!.config_errors as string[]).map((msg, i) => (
                  <li key={i} className="font-mono">{msg}</li>
                ))}
              </ul>
              <p className="text-[10px] text-[var(--color-text-tertiary)] mt-1">
                请修正 meta.yaml 后通过「重启」或「热重载」生效；扩展在错误修复前无法运行。
              </p>
            </div>
          </div>
        </div>
      )}

      {/* 4标签页 */}
      <Tabs value={activeTab} onValueChange={handleTabChange}>
        <TabsList>
          <TabsTrigger value="overview">{t.extension.tabOverview}</TabsTrigger>
          <TabsTrigger value="config">{t.extension.tabConfig}</TabsTrigger>
          <TabsTrigger value="env">{t.extension.tabEnv}</TabsTrigger>
          <TabsTrigger value="history">{t.extension.tabHistory}</TabsTrigger>
        </TabsList>

        <TabsContent value="overview">
          {ext && <OverviewTab ext={ext} name={name} service={resolvedService} />}
        </TabsContent>

        <TabsContent value="config">
          <ConfigTab
            name={name!}
            service={resolvedService}
            configPath={ext?.config_path ? String(ext.config_path) : undefined}
            draftYaml={configDraft}
            onDraftChange={setConfigDraft}
            visualDraft={configVisualDraft}
            onVisualDraftChange={setConfigVisualDraft}
            editMode={configEditMode}
            onEditModeChange={setConfigEditMode}
          />
        </TabsContent>

        <TabsContent value="env">
          <EnvTab
            key={getExtensionScopeKey(name!, resolvedService)}
            name={name!}
            envPath={ext?.env_path ? String(ext.env_path) : undefined}
            service={resolvedService}
          />
        </TabsContent>

        <TabsContent value="history">
          {loadingHistory ? (
            <SkeletonTable rows={5} cols={5} />
          ) : errorHistory ? (
            <Card>
              <CardContent className="py-8 text-center space-y-3">
                <div className="text-sm text-[var(--color-text-error)]">运行历史加载失败</div>
                <Button size="sm" variant="default" onClick={() => refetchHistory()}>重试</Button>
              </CardContent>
            </Card>
          ) : (
            <HistoryTab tasks={Array.isArray(historyData) ? historyData : []} />
          )}
        </TabsContent>
      </Tabs>
    </div>
  )
}
