import { useState, useMemo, Fragment } from 'react'
import { useNavigate, useSearchParams } from 'react-router'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { apiGet, apiPost, apiDelete } from '@/lib/api-client'
import { QUERY_KEYS } from '@/lib/query-keys'
import { toast } from '@/components/ui/Toast'
import { Card, CardContent } from '@/components/ui/Card'
import { Badge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import { Table, TableHeader, TableBody, TableRow, TableHead, TableCell } from '@/components/ui/Table'
import { SkeletonTable } from '@/components/ui/Skeleton'
import { getErrorMessage } from '@/lib/error-utils'
import type { OrphanOverviewResponse, OrphanProcessTree, StorageOverviewResponse } from '@/types/guard'
import {
  ShieldAlert,
  ShieldCheck,
  RefreshCw,
  Trash2,
  Skull,
  EyeOff,
  Eye,
  HardDrive,
  Server,
  Cpu,
  MemoryStick,
  Clock,
  ChevronDown,
  ChevronRight,
  Settings,
  AlertTriangle,
  History,
  Sparkles,
  CheckCircle2,
  Box,
  Activity,
} from 'lucide-react'

function formatMB(mb: number): string {
  if (!mb || mb <= 0) return '0 MB'
  if (mb >= 1024) return `${(mb / 1024).toFixed(2)} GB`
  return `${mb.toFixed(1)} MB`
}

function formatDuration(sec: number): string {
  if (sec < 60) return `${sec}s`
  const m = Math.floor(sec / 60)
  const s = sec % 60
  if (m < 60) return `${m}分${s}秒`
  const h = Math.floor(m / 60)
  return `${h}时${m % 60}分`
}

function riskBadge(tree: OrphanProcessTree): { label: string; variant: 'danger' | 'warning' | 'secondary' | 'default' } {
  if (tree.ignored) {
    const map: Record<string, string> = {
      temp: '本次已忽略',
      command_whitelist: '命令白名单',
      service_policy: '服务策略豁免',
    }
    return { label: map[tree.ignore_reason ?? ''] || '已豁免', variant: 'secondary' }
  }
  switch (tree.risk_category) {
    case 'residual_stopped':
      return { label: '停机残留', variant: 'danger' }
    case 'escaped_running':
      return { label: '运行期脱管', variant: 'warning' }
    default:
      return { label: '未知无主', variant: 'default' }
  }
}

function actionLabel(action: string): string {
  const m: Record<string, string> = {
    auto_reap: '自动回收',
    service_stop_cleanup: '停服连带清扫',
    system_cleanup: '虚拟系统清扫',
    shutdown_sweep: '关机收尾清扫',
    resource_fuse: '资源熔断回收',
    manual_kill: '手动终止',
  }
  return m[action] || action
}

function policyLabel(policy?: string): string {
  switch (policy) {
    case 'reap_residual':
      return '自动清理已停残留'
    case 'reap_all':
      return '严格全量自动清理'
    case 'observe':
      return '仅监控告警'
    default:
      return policy || '自动清理已停残留'
  }
}

export default function OrphansPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [searchParams, setSearchParams] = useSearchParams()
  const initialTab = searchParams.get('tab') === 'audit'
    ? 'audit'
    : searchParams.get('tab') === 'storage'
      ? 'storage'
      : 'orphans'
  const systemFilter = searchParams.get('system') || ''
  const [activeTab, setActiveTab] = useState<'orphans' | 'storage' | 'audit'>(initialTab)
  const [riskFilter, setRiskFilter] = useState<'all' | 'residual_stopped' | 'escaped_running' | 'unattributed' | 'ignored'>('all')
  const [expandedPids, setExpandedPids] = useState<Record<number, boolean>>({})
  const [confirmKill, setConfirmKill] = useState<{
    title: string
    detail: string
    danger: boolean
    payload: { targets?: Array<{ pid: number; start_time_ticks: number }>; scope?: 'residual' | 'all'; force?: boolean }
  } | null>(null)

  const { data: orphanData, isLoading: orphanLoading, isFetching: orphanFetching, isError: orphanError, refetch: refetchOrphans } = useQuery({
    queryKey: QUERY_KEYS.ORPHANS_OVERVIEW,
    queryFn: () => apiGet<OrphanOverviewResponse>('/api/system/orphans', undefined, true),
    refetchInterval: 5_000,
  })

  // E-10-01 修复：同页接入存储水位、服务目录物理块占用、Top3 子目录、配额与即时刷新
  const { data: storageData, isFetching: storageFetching, isError: storageError, refetch: refetchStorage } = useQuery({
    queryKey: QUERY_KEYS.SYSTEM_STORAGE,
    queryFn: () => apiGet<StorageOverviewResponse>('/api/system/storage', undefined, true),
    refetchInterval: activeTab === 'storage' ? 15_000 : false,
  })

  const refreshStorageMutation = useMutation({
    mutationFn: (service?: string) =>
      apiPost('/api/system/storage/refresh', service ? { service } : {}, true),
    onSuccess: () => {
      toast.success('存储占用刷新已完成')
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.SYSTEM_STORAGE })
    },
    onError: (err: unknown) => toast.error(getErrorMessage(err, '刷新存储占用失败')),
  })

  const forceScanMutation = useMutation({
    mutationFn: () => apiGet<OrphanOverviewResponse>('/api/system/orphans?refresh=true', undefined, true),
    onSuccess: (data) => {
      queryClient.setQueryData(QUERY_KEYS.ORPHANS_OVERVIEW, data)
      toast.success('已完成即时进程扫描')
    },
    onError: (err: unknown) => toast.error(getErrorMessage(err, '扫描失败')),
  })

  const killMutation = useMutation({
    mutationFn: (payload: { targets?: Array<{ pid: number; start_time_ticks: number }>; scope?: 'residual' | 'all'; force?: boolean }) =>
      apiPost<{ requested: number; killed: number; skipped: number; released_mem_mb: number; errors?: string[] }>('/api/system/orphans/kill', payload, true),
    onSuccess: (res) => {
      if (res.killed > 0) {
        toast.success(`已清理 ${res.killed} 个残留进程树，释放约 ${formatMB(res.released_mem_mb)}`)
      } else if (res.requested === 0) {
        toast.info('当前没有符合条件的脱管进程')
      } else {
        toast.warning(`清理完成（跳过 ${res.skipped} 个）`)
      }
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.ORPHANS_OVERVIEW })
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.SUPD_STATUS })
    },
    onError: (err: unknown) => toast.error(getErrorMessage(err, '终止脱管进程失败')),
  })

  const ignoreMutation = useMutation({
    mutationFn: (payload: { pid?: number; start_time_ticks?: number; command?: string; temporary: boolean }) =>
      apiPost('/api/system/orphans/ignore', payload, true),
    onSuccess: (_data, vars) => {
      toast.success(vars.temporary ? '已加入本次运行期忽略' : `已将 ${vars.command} 加入永久命令白名单`)
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.ORPHANS_OVERVIEW })
    },
    onError: (err: unknown) => toast.error(getErrorMessage(err, '设置忽略失败')),
  })

  const unignoreMutation = useMutation({
    mutationFn: (params: { pid?: number; start_time_ticks?: number; command?: string }) => {
      const q = new URLSearchParams()
      if (params.pid) q.set('pid', String(params.pid))
      if (params.start_time_ticks) q.set('start_time_ticks', String(params.start_time_ticks))
      if (params.command) q.set('command', params.command)
      return apiDelete(`/api/system/orphans/ignore?${q.toString()}`, true)
    },
    onSuccess: () => {
      toast.success('已取消豁免')
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.ORPHANS_OVERVIEW })
    },
    onError: (err: unknown) => toast.error(getErrorMessage(err, '取消豁免失败')),
  })

  const orphans = orphanData?.orphans ?? []
  const deletedFileLeaks = orphanData?.deleted_file_leaks ?? []
  const filteredOrphans = useMemo(() => {
    return orphans.filter((o) => {
      if (systemFilter && o.virtual_system !== systemFilter) return false
      if (riskFilter === 'ignored') return o.ignored
      if (riskFilter === 'residual_stopped') return !o.ignored && o.risk_category === 'residual_stopped'
      if (riskFilter === 'escaped_running') return !o.ignored && o.risk_category === 'escaped_running'
      if (riskFilter === 'unattributed') return !o.ignored && o.risk_category === 'unattributed'
      return true
    })
  }, [orphans, riskFilter, systemFilter])

  const summary = orphanData?.summary
  const activeUnignored = (summary?.residual_count ?? 0) + (summary?.escaped_count ?? 0) + (summary?.unattributed_count ?? 0)
  const env = orphanData?.env
  const auditLog = orphanData?.audit_log ?? []
  const totalReleasedMB = useMemo(
    () => auditLog.reduce((sum, a) => sum + (a.success ? (a.released_mem_mb ?? 0) : 0), 0),
    [auditLog],
  )

  const toggleExpand = (pid: number) => {
    setExpandedPids((prev) => ({ ...prev, [pid]: !prev[pid] }))
  }

  return (
    <div className="space-y-4">
      {/* 顶部标题与快捷治理条 */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <div className="flex items-center gap-2.5">
            <h1 className="text-lg font-semibold text-[var(--color-text-primary)]">进程治理</h1>
            {orphanData?.active ? (
              <Badge variant={activeUnignored > 0 ? 'warning' : 'success'}>
                {activeUnignored > 0 ? `活跃监控中 · ${activeUnignored} 个孤儿` : '容器守护运行中'}
              </Badge>
            ) : (
              <Badge variant="secondary">已休眠</Badge>
            )}
            {systemFilter && (
              <Badge variant="info" className="cursor-pointer" onClick={() => setSearchParams({})}>
                筛选虚拟系统: {systemFilter} ×
              </Badge>
            )}
          </div>
          <p className="mt-0.5 text-xs text-[var(--color-text-tertiary)]">
            自动识别容器内脱离受管进程组的脱管进程（Mount NS + 环境变量血缘溯源），支持自动回收、熔断保护与手动终止
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <Button
            variant="default"
            size="sm"
            onClick={() => forceScanMutation.mutate()}
            disabled={forceScanMutation.isPending || !orphanData?.active}
          >
            <RefreshCw className={`h-3.5 w-3.5 ${forceScanMutation.isPending || orphanFetching ? 'animate-spin' : ''}`} />
            立即扫描
          </Button>
          {(summary?.residual_count ?? 0) > 0 && (
            <Button
              variant="danger"
              size="sm"
              onClick={() =>
                setConfirmKill({
                  title: `确认批量清理 ${summary?.residual_count ?? 0} 个停机残留进程树？`,
                  detail: '将向所有已停服务/扩展的残留进程树发送 SIGTERM（超时后升级 SIGKILL）。',
                  danger: true,
                  payload: { scope: 'residual', force: false },
                })
              }
              disabled={killMutation.isPending}
            >
              <Trash2 className="h-3.5 w-3.5" />
              清理已停残留 ({summary?.residual_count})
            </Button>
          )}
          {/* E-10-1 修复：提供 scope:"all" 危险清理入口（带显式二次确认弹窗） */}
          {(summary?.total_trees ?? 0) > (summary?.residual_count ?? 0) && (
            <Button
              variant="danger"
              size="sm"
              onClick={() =>
                setConfirmKill({
                  title: `危险操作：确认清理全部 ${summary?.total_trees ?? 0} 个脱管进程树（含运行中脱管）？`,
                  detail: '此操作会一并终止仍关联运行中服务的脱管子进程与未归因孤儿（已豁免项除外），请谨慎确认。',
                  danger: true,
                  payload: { scope: 'all', force: false },
                })
              }
              disabled={killMutation.isPending}
            >
              <Trash2 className="h-3.5 w-3.5" />
              清理全部 ({summary?.total_trees})
            </Button>
          )}
          <Button variant="default" size="sm" onClick={() => navigate('/settings#orphan')}>
            <Settings className="h-3.5 w-3.5" />
            治理策略
          </Button>
        </div>
      </div>

      {/* 接口错误提示横幅 */}
      {orphanError && (
        <div className="flex items-center justify-between gap-3 rounded-lg border border-[var(--color-border-error)] bg-[var(--color-surface-error)] px-4 py-3 text-sm text-[var(--color-text-error)]">
          <div className="flex items-center gap-2">
            <AlertTriangle className="h-4 w-4 shrink-0" />
            <span>获取进程治理数据失败，请检查 supd 服务状态或网络后重试。</span>
          </div>
          <Button variant="default" size="sm" onClick={() => refetchOrphans()}>
            重新加载
          </Button>
        </div>
      )}

      {/* 终止二次确认横幅 */}
      {confirmKill && (
        <div
          className={`flex flex-wrap items-center justify-between gap-3 rounded-lg border px-4 py-3 text-sm ${
            confirmKill.danger
              ? 'border-[var(--color-border-error)] bg-[var(--color-surface-error)] text-[var(--color-text-error)]'
              : 'border-[var(--color-border-warning)] bg-[var(--color-surface-warning)] text-[var(--color-text-warning)]'
          }`}
        >
          <div className="space-y-0.5">
            <div className="font-medium">{confirmKill.title}</div>
            <div className="text-xs opacity-90">{confirmKill.detail}</div>
          </div>
          <div className="flex items-center gap-2">
            <Button
              variant={confirmKill.danger ? 'danger' : 'primary'}
              size="sm"
              disabled={killMutation.isPending}
              onClick={() => {
                const payload = confirmKill.payload
                setConfirmKill(null)
                killMutation.mutate(payload)
              }}
            >
              确认执行
            </Button>
            <Button variant="default" size="sm" onClick={() => setConfirmKill(null)}>
              取消
            </Button>
          </div>
        </div>
      )}

      {/* 环境诊断横幅（休眠 / 缺少 CAP_SYS_PTRACE / /dev/shm 偏小预警） */}
      {orphanData && !orphanData.active && (
        <div className="flex items-center justify-between gap-3 rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] px-4 py-3 text-sm">
          <div className="flex items-center gap-2.5 text-[var(--color-text-secondary)]">
            <ShieldCheck className="h-4 w-4 text-[var(--color-text-tertiary)] shrink-0" />
            <span>{orphanData.inactive_reason || '当前孤儿守护未激活'}（可在设置中切换为 enabled 强制启用 Subreaper 模式）</span>
          </div>
          <Button variant="default" size="sm" onClick={() => navigate('/settings#orphan')}>前往设置</Button>
        </div>
      )}

      {env?.shm_low_warning && (
        <div className="flex items-center gap-2.5 rounded-lg border border-[var(--color-border-warning)] bg-[var(--color-surface-warning)] px-4 py-2.5 text-sm text-[var(--color-text-warning)]">
          <AlertTriangle className="h-4 w-4 shrink-0" />
          <span>
            检测到容器 <code className="font-mono">/dev/shm</code> 容量仅为 <strong>{env.shm_size_mb} MB</strong>（Docker 默认 64MB），
            在虚拟系统中运行浏览器、FFmpeg 或数据库多进程可能触发 SIGBUS 崩溃，建议在 docker-compose.yml 配置 <code className="font-mono">shm_size: &quot;512m&quot;</code>。
          </span>
        </div>
      )}

      {orphanData?.active && env && !env.has_cap_sys_ptrace && (
        <div className="flex items-center gap-2.5 rounded-lg border border-[var(--color-border-warning)] bg-[var(--color-surface-warning)] px-4 py-2.5 text-sm text-[var(--color-text-warning)]">
          <AlertTriangle className="h-4 w-4 shrink-0" />
          <span>
            当前容器缺少 <code className="font-mono">CAP_SYS_PTRACE</code> 能力，非 root 服务进程的 Mount NS 溯源与 PSS 精确内存将自动降级。
          </span>
        </div>
      )}

      {/* 4 列进程治理专属 KPI 卡片 */}
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-4">
        <Card>
          <CardContent className="p-4">
            <div className="flex items-center justify-between text-xs text-[var(--color-text-tertiary)]">
              <span>容器环境与巡检档位</span>
              <Box className="h-4 w-4 text-[var(--color-brand-primary)]" />
            </div>
            <div className="mt-2 flex items-baseline gap-2">
              <span className="text-lg font-semibold text-[var(--color-text-primary)]">
                {env?.in_container ? `${env.runtime.toUpperCase()} 容器` : '宿主机环境'}
              </span>
              {env?.is_pid1 ? (
                <Badge variant="success">PID 1</Badge>
              ) : env?.subreaper_enabled ? (
                <Badge variant="info">Subreaper</Badge>
              ) : null}
            </div>
            <div className="mt-1.5 flex flex-wrap items-center gap-1.5 text-xs text-[var(--color-text-tertiary)]">
              <span>Cgroup v{env?.cgroup_version || '?'}</span>
              <span>·</span>
              <span>
                {orphanData?.active
                  ? orphanData.adaptive_stage === 'fixed'
                    ? `固定 ${orphanData.current_interval_seconds}s`
                    : orphanData.adaptive_stage === 'active'
                      ? '自适应追踪 10s'
                      : '静默巡航 60s'
                  : '休眠'}
              </span>
            </div>
          </CardContent>
        </Card>

        <Card>
          <CardContent className="p-4">
            <div className="flex items-center justify-between text-xs text-[var(--color-text-tertiary)]">
              <span>待治理脱管进程树</span>
              <ShieldAlert className={`h-4 w-4 ${activeUnignored > 0 ? 'text-[var(--color-text-warning)]' : 'text-[var(--color-text-success)]'}`} />
            </div>
            <div className="mt-2 flex items-baseline gap-2">
              <span className="text-2xl font-semibold text-[var(--color-text-primary)]">{activeUnignored}</span>
              <span className="text-xs text-[var(--color-text-tertiary)]">
                共 {summary?.total_processes ?? 0} 个进程
              </span>
            </div>
            <div className="mt-1.5 flex flex-wrap gap-2 text-xs">
              <span className="text-[var(--color-text-error)]">残留 {summary?.residual_count ?? 0}</span>
              <span className="text-[var(--color-text-warning)]">逃逸 {summary?.escaped_count ?? 0}</span>
              <span className="text-[var(--color-text-secondary)]">未知 {summary?.unattributed_count ?? 0}</span>
              <span className="text-[var(--color-text-tertiary)]">豁免 {summary?.ignored_count ?? 0}</span>
            </div>
          </CardContent>
        </Card>

        <Card>
          <CardContent className="p-4">
            <div className="flex items-center justify-between text-xs text-[var(--color-text-tertiary)]">
              <span>脱管进程资源占用</span>
              <MemoryStick className="h-4 w-4 text-[var(--color-text-info)]" />
            </div>
            <div className="mt-2 flex items-baseline gap-2">
              <span className="text-2xl font-semibold text-[var(--color-text-primary)]">
                {formatMB(summary?.total_memory_mb ?? 0)}
              </span>
              <span className="text-xs text-[var(--color-text-tertiary)]">
                CPU {(summary?.total_cpu_percent ?? 0).toFixed(1)}%
              </span>
            </div>
            <div className="mt-1.5 text-xs text-[var(--color-text-tertiary)]">
              {(summary?.deleted_open_mb ?? 0) > 0 ? (
                <span className="text-[var(--color-text-warning)] font-medium">
                  含已删未释放句柄 {formatMB(summary!.deleted_open_mb)}
                </span>
              ) : (
                <span>整树物理分摊内存 (PSS)</span>
              )}
            </div>
          </CardContent>
        </Card>

        <Card>
          <CardContent className="p-4">
            <div className="flex items-center justify-between text-xs text-[var(--color-text-tertiary)]">
              <span>自动化策略与累计治理</span>
              <Activity className="h-4 w-4 text-[var(--color-text-success)]" />
            </div>
            <div className="mt-2 flex items-baseline gap-2">
              <span className="text-base font-semibold text-[var(--color-text-primary)] truncate">
                {policyLabel(orphanData?.config.auto_action)}
              </span>
            </div>
            <div className="mt-1.5 text-xs text-[var(--color-text-tertiary)]">
              累计清理 {auditLog.filter((a) => a.success).length} 次 · 释放 {formatMB(totalReleasedMB)}
            </div>
          </CardContent>
        </Card>
      </div>

      {/* 两段式纯进程治理视图切换 */}
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--color-border-primary)] pb-2">
        <div className="flex items-center gap-1">
          {[
            { id: 'orphans' as const, label: '活跃脱管进程', count: activeUnignored, icon: ShieldAlert },
            { id: 'storage' as const, label: '存储与防爆盘', count: (storageData?.services ?? []).filter((s) => s.quota_exceeded).length, icon: HardDrive },
            { id: 'audit' as const, label: '治理审计记录', count: auditLog.length, icon: History },
          ].map((tab) => {
            const Icon = tab.icon
            const active = activeTab === tab.id
            return (
              <button
                key={tab.id}
                onClick={() => setActiveTab(tab.id)}
                className={`flex items-center gap-1.5 rounded-md px-3 py-1.5 text-sm font-medium transition-colors ${
                  active
                    ? 'bg-[var(--color-surface-hover)] text-[var(--color-brand-primary)]'
                    : 'text-[var(--color-text-secondary)] hover:bg-[var(--color-surface-secondary)] hover:text-[var(--color-text-primary)]'
                }`}
              >
                <Icon className="h-4 w-4" />
                <span>{tab.label}</span>
                {tab.count > 0 && (
                  <span className={`ml-1 rounded-full px-1.5 py-0.5 text-[11px] leading-none ${
                    tab.id === 'orphans' ? 'bg-[var(--color-surface-warning)] text-[var(--color-text-warning)]' : 'bg-[var(--color-surface-tertiary)] text-[var(--color-text-secondary)]'
                  }`}>
                    {tab.count}
                  </span>
                )}
              </button>
            )
          })}
        </div>

        {activeTab === 'orphans' && (
          <div className="flex items-center gap-1.5">
            {([
              ['all', '全部'],
              ['residual_stopped', '停机残留'],
              ['escaped_running', '运行期脱管'],
              ['unattributed', '未知无主'],
              ['ignored', '已豁免'],
            ] as const).map(([key, label]) => (
              <button
                key={key}
                onClick={() => setRiskFilter(key)}
                className={`rounded-md px-2.5 py-1 text-xs font-medium transition-colors ${
                  riskFilter === key
                    ? 'bg-[var(--color-brand-primary)] text-[var(--color-text-inverse)]'
                    : 'bg-[var(--color-surface-secondary)] text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)]'
                }`}
              >
                {label}
              </button>
            ))}
          </div>
        )}
      </div>

      {/* Tab 1: 活跃脱管进程主表 */}
      {activeTab === 'orphans' && (
        <Card>
          <CardContent className="p-0">
            {orphanLoading ? (
              <div className="p-4"><SkeletonTable rows={5} cols={6} /></div>
            ) : orphanError && !orphanData ? (
              <div className="flex flex-col items-center justify-center py-14 text-center">
                <AlertTriangle className="h-10 w-10 text-[var(--color-text-error)] opacity-80" />
                <p className="mt-3 text-sm font-medium text-[var(--color-text-primary)]">加载脱管进程列表失败</p>
                <Button variant="default" size="sm" className="mt-3" onClick={() => refetchOrphans()}>
                  重试
                </Button>
              </div>
            ) : filteredOrphans.length === 0 ? (
              <div className="flex flex-col items-center justify-center py-14 text-center">
                <CheckCircle2 className="h-10 w-10 text-[var(--color-text-success)] opacity-80" />
                <p className="mt-3 text-sm font-medium text-[var(--color-text-primary)]">当前容器进程边界干净，无匹配脱管进程</p>
                <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">
                  自动策略：<span className="font-mono">{orphanData?.config.auto_action ?? 'reap_residual'}</span>
                  {' · '}停服连带清扫：{orphanData?.config.cleanup_on_service_stop ? '已开启' : '已关闭'}
                </p>
              </div>
            ) : (
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className="w-8" />
                    <TableHead>PID / 进程树</TableHead>
                    <TableHead>血缘溯源</TableHead>
                    <TableHead>风险与策略</TableHead>
                    <TableHead>命令</TableHead>
                    <TableHead><Cpu className="h-3.5 w-3.5 inline mr-1" />CPU / 内存</TableHead>
                    <TableHead><Clock className="h-3.5 w-3.5 inline mr-1" />存活</TableHead>
                    <TableHead className="text-right">操作</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {filteredOrphans.map((o) => {
                    const rb = riskBadge(o)
                    const expanded = !!expandedPids[o.pid]
                    return (
                      <Fragment key={o.pid}>
                        <TableRow className={o.ignored ? 'opacity-65' : ''}>
                          <TableCell>
                            {o.child_count > 0 && (
                              <button
                                onClick={() => toggleExpand(o.pid)}
                                className="rounded p-0.5 text-[var(--color-text-tertiary)] hover:bg-[var(--color-surface-hover)]"
                              >
                                {expanded ? <ChevronDown className="h-4 w-4" /> : <ChevronRight className="h-4 w-4" />}
                              </button>
                            )}
                          </TableCell>
                          <TableCell>
                            <div className="flex items-center gap-1.5 font-mono text-sm">
                              <span>{o.pid}</span>
                              {o.child_count > 0 && <Badge variant="secondary">+{o.child_count}</Badge>}
                            </div>
                            <div className="text-[11px] text-[var(--color-text-tertiary)]">
                              {o.user || `uid:${o.uid}`} · FD:{o.fd_count}
                              {o.attribution_source && <span className="ml-1.5 rounded bg-[var(--color-surface-tertiary)] px-1 py-0.5">{o.attribution_source}</span>}
                            </div>
                          </TableCell>
                          <TableCell>
                            <div className="flex flex-wrap items-center gap-1">
                              {o.origin_service ? (
                                <button
                                  onClick={() => navigate(`/services/${encodeURIComponent(o.origin_service!)}?tab=process`)}
                                  className="inline-flex items-center gap-1 rounded bg-[var(--color-surface-tertiary)] px-1.5 py-0.5 text-xs text-[var(--color-text-primary)] hover:text-[var(--color-brand-primary)]"
                                >
                                  <Server className="h-3 w-3" />
                                  {o.origin_service}
                                  {o.origin_service_state && (
                                    <span className="text-[var(--color-text-tertiary)]">({o.origin_service_state})</span>
                                  )}
                                </button>
                              ) : o.origin_extension ? (
                                <Badge variant="secondary">扩展: {o.origin_extension}</Badge>
                              ) : (
                                <span className="text-xs text-[var(--color-text-tertiary)]">未知来源</span>
                              )}
                              {o.virtual_system && (
                                <button
                                  onClick={() => navigate('/systems')}
                                  className="inline-flex items-center gap-1 rounded bg-[var(--color-surface-info)] px-1.5 py-0.5 text-xs text-[var(--color-text-info)] hover:opacity-85"
                                  title={`溯源依据: ${o.attribution_source || 'mount_ns'}`}
                                >
                                  <HardDrive className="h-3 w-3" />
                                  {o.virtual_system}
                                </button>
                              )}
                            </div>
                          </TableCell>
                          <TableCell>
                            <div className="flex flex-col gap-1">
                              <Badge variant={rb.variant}>{rb.label}</Badge>
                              {o.auto_reap_in_seconds != null && !o.ignored && (
                                <span className="text-[11px] text-[var(--color-text-warning)] font-mono">
                                  {o.auto_reap_in_seconds > 0 ? `${o.auto_reap_in_seconds}s 后自动回收` : '即将回收...'}
                                </span>
                              )}
                            </div>
                          </TableCell>
                          <TableCell>
                            <div className="font-mono text-xs max-w-[240px] truncate text-[var(--color-text-primary)]" title={o.command}>
                              {o.command}
                            </div>
                            {o.deleted_open_mb && o.deleted_open_mb > 0 ? (
                              <div className="text-[11px] text-[var(--color-text-warning)]">
                                ⚠ 持有已删文件 {formatMB(o.deleted_open_mb)}
                              </div>
                            ) : null}
                          </TableCell>
                          <TableCell>
                            <div className="text-xs font-mono">{o.cpu_percent.toFixed(1)}%</div>
                            <div className="text-xs text-[var(--color-text-secondary)]" title={`PSS 物理分摊 / RSS ${formatMB(o.memory_rss_mb)}`}>
                              {formatMB(o.memory_mb)}
                              <span className="ml-1 text-[10px] uppercase text-[var(--color-text-tertiary)]">{o.memory_metric}</span>
                            </div>
                          </TableCell>
                          <TableCell className="text-xs text-[var(--color-text-tertiary)]">
                            {formatDuration(o.age_seconds)}
                          </TableCell>
                          <TableCell className="text-right">
                            <div className="flex items-center justify-end gap-1">
                              <Button
                                variant="default"
                                size="sm"
                                title="优雅终止 (SIGTERM → SIGKILL)"
                                onClick={() =>
                                  setConfirmKill({
                                    title: `确认优雅终止脱管进程 PID ${o.pid} (${o.comm})？`,
                                    detail: `将先发送 SIGTERM，超时后升级 SIGKILL${o.child_count > 0 ? `（含 ${o.child_count} 个子进程）` : ''}。`,
                                    danger: false,
                                    payload: { targets: [{ pid: o.pid, start_time_ticks: o.start_time_ticks }], force: false },
                                  })
                                }
                                disabled={killMutation.isPending}
                              >
                                <Trash2 className="h-3.5 w-3.5" />
                              </Button>
                              <Button
                                variant="danger"
                                size="sm"
                                title="立即强制杀死 (SIGKILL)"
                                onClick={() =>
                                  setConfirmKill({
                                    title: `确认强制杀死脱管进程 PID ${o.pid} (${o.comm})？`,
                                    detail: `将立即发送 SIGKILL 终止整棵进程树${o.child_count > 0 ? `（含 ${o.child_count} 个子进程）` : ''}，无法优雅清理。`,
                                    danger: true,
                                    payload: { targets: [{ pid: o.pid, start_time_ticks: o.start_time_ticks }], force: true },
                                  })
                                }
                                disabled={killMutation.isPending}
                              >
                                <Skull className="h-3.5 w-3.5" />
                              </Button>
                              {o.ignored ? (
                                <Button
                                  variant="default"
                                  size="sm"
                                  title="取消豁免"
                                  onClick={() =>
                                    unignoreMutation.mutate(
                                      o.ignore_reason === 'command_whitelist'
                                        ? { command: o.comm }
                                        : { pid: o.pid, start_time_ticks: o.start_time_ticks },
                                    )
                                  }
                                >
                                  <Eye className="h-3.5 w-3.5" />
                                </Button>
                              ) : (
                                <>
                                  <Button
                                    variant="default"
                                    size="sm"
                                    title="本次运行期忽略此进程"
                                    onClick={() => ignoreMutation.mutate({ pid: o.pid, start_time_ticks: o.start_time_ticks, temporary: true })}
                                  >
                                    <EyeOff className="h-3.5 w-3.5" />
                                  </Button>
                                  <Button
                                    variant="default"
                                    size="sm"
                                    title={`将命令 ${o.comm} 加入永久白名单`}
                                    onClick={() => ignoreMutation.mutate({ command: o.comm, temporary: false })}
                                  >
                                    <Sparkles className="h-3.5 w-3.5" />
                                  </Button>
                                </>
                              )}
                            </div>
                          </TableCell>
                        </TableRow>
                        {expanded && o.children.map((c) => (
                          <TableRow key={`${o.pid}-${c.pid}`} className="bg-[var(--color-surface-secondary)]/50">
                            <TableCell />
                            <TableCell className="pl-6 font-mono text-xs text-[var(--color-text-secondary)]">
                              └─ {c.pid} (PPID {c.ppid})
                            </TableCell>
                            <TableCell className="text-xs text-[var(--color-text-tertiary)]">子进程</TableCell>
                            <TableCell><Badge variant="secondary">{c.status}</Badge></TableCell>
                            <TableCell className="font-mono text-xs max-w-[240px] truncate" title={c.command}>{c.command}</TableCell>
                            <TableCell className="text-xs font-mono">
                              {c.cpu_percent.toFixed(1)}% · {formatMB(c.memory_mb)}
                            </TableCell>
                            <TableCell className="text-xs text-[var(--color-text-tertiary)]">FD:{c.fd_count}</TableCell>
                            <TableCell />
                          </TableRow>
                        ))}
                      </Fragment>
                    )
                  })}
                </TableBody>
              </Table>
            )}
          </CardContent>
        </Card>
      )}

      {/* 已删除但仍被进程占用的文件句柄泄漏提示 */}
      {activeTab === 'orphans' && deletedFileLeaks.length > 0 && (
        <Card>
          <CardContent className="p-4 space-y-3">
            <div className="flex items-center gap-2 text-sm font-medium text-[var(--color-text-warning)]">
              <AlertTriangle className="h-4 w-4 shrink-0" />
              <span>已删除但未释放的文件句柄 ({deletedFileLeaks.length})</span>
            </div>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>PID / 进程</TableHead>
                  <TableHead>所属服务</TableHead>
                  <TableHead>文件路径</TableHead>
                  <TableHead className="text-right">占用空间</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {deletedFileLeaks.map((leak, idx) => (
                  <TableRow key={`${leak.pid}-${leak.path}-${idx}`}>
                    <TableCell className="font-mono text-xs">
                      {leak.pid} ({leak.comm}) {leak.is_orphan && <Badge variant="warning" className="ml-1">孤儿</Badge>}
                    </TableCell>
                    <TableCell className="text-xs text-[var(--color-text-secondary)]">
                      {leak.service_name || '-'}
                    </TableCell>
                    <TableCell className="font-mono text-xs max-w-[320px] truncate" title={leak.path}>
                      {leak.path}
                    </TableCell>
                    <TableCell className="text-right font-mono text-xs text-[var(--color-text-warning)]">
                      {formatMB(leak.size_mb)}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      )}

      {/* Tab 2: 治理审计记录 */}
      {activeTab === 'storage' && (
        <Card>
          <CardContent className="pt-4 space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="text-sm text-[var(--color-text-secondary)]">
                {storageData?.partition ? (
                  <>
                    分区 <span className="font-mono text-[var(--color-text-primary)]">{storageData.partition.path}</span>：
                    已用 {formatMB(storageData.partition.used_mb)} / {formatMB(storageData.partition.total_mb)}
                    （{storageData.partition.used_percent.toFixed(1)}% · 告警 {storageData.partition.warn_percent}% / 严重 {storageData.partition.critical_percent}%）
                    <Badge
                      variant={storageData.partition.level === 'critical' ? 'danger' : storageData.partition.level === 'warning' ? 'warning' : 'success'}
                      className="ml-2"
                    >
                      {storageData.partition.level === 'critical' ? '严重' : storageData.partition.level === 'warning' ? '告警' : '正常'}
                    </Badge>
                  </>
                ) : storageError ? (
                  <span className="text-[var(--color-text-error)]">分区存储水位加载失败</span>
                ) : (
                  '正在加载分区存储水位…'
                )}
              </div>
              <Button
                size="sm"
                variant="default"
                disabled={refreshStorageMutation.isPending || storageFetching}
                onClick={() => refreshStorageMutation.mutate(undefined)}
              >
                <RefreshCw className={`h-3.5 w-3.5 mr-1 ${refreshStorageMutation.isPending || storageFetching ? 'animate-spin' : ''}`} />
                全量刷新
              </Button>
            </div>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>服务</TableHead>
                  <TableHead>物理块占用（含日志）</TableHead>
                  <TableHead>配额（含日志）</TableHead>
                  <TableHead>Top 3 子目录</TableHead>
                  <TableHead className="text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {storageError ? (
                  <TableRow>
                    <TableCell colSpan={5} className="text-center py-6 space-y-2">
                      <div className="text-sm text-[var(--color-text-error)]">加载服务存储数据失败</div>
                      <Button size="sm" variant="default" onClick={() => refetchStorage()}>重试</Button>
                    </TableCell>
                  </TableRow>
                ) : (storageData?.services ?? []).length === 0 ? (
                  <TableRow>
                    <TableCell colSpan={5} className="text-center text-sm text-[var(--color-text-tertiary)] py-6">
                      暂无服务存储数据
                    </TableCell>
                  </TableRow>
                ) : (
                  (storageData?.services ?? []).map((svc) => (
                    <TableRow key={svc.service_name}>
                      <TableCell className="font-medium">
                        {svc.service_name}
                        {svc.quota_exceeded && <Badge variant="danger" className="ml-2">超配额</Badge>}
                        {svc.never_scanned && <Badge variant="default" className="ml-2">待扫描</Badge>}
                      </TableCell>
                      <TableCell className="font-mono text-xs">{formatMB(svc.allocated_mb)}{svc.truncated ? ' (截断)' : ''}</TableCell>
                      <TableCell className="font-mono text-xs">{svc.quota_mb > 0 ? `${svc.quota_mb} MB` : '不限'}</TableCell>
                      <TableCell className="text-xs text-[var(--color-text-secondary)]">
                        {(svc.top_subdirs ?? []).slice(0, 3).map((d) => `${d.name} (${formatMB(d.size_mb)})`).join(' · ') || '-'}
                      </TableCell>
                      <TableCell className="text-right">
                        <Button
                          size="sm"
                          variant="default"
                          disabled={refreshStorageMutation.isPending}
                          onClick={() => refreshStorageMutation.mutate(svc.service_name)}
                        >
                          刷新
                        </Button>
                      </TableCell>
                    </TableRow>
                  ))
                )}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      )}

      {activeTab === 'audit' && (
        <Card>
          <CardContent className="p-0">
            {auditLog.length === 0 ? (
              <div className="py-12 text-center text-sm text-[var(--color-text-tertiary)]">暂无治理清理记录</div>
            ) : (
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>时间</TableHead>
                    <TableHead>动作</TableHead>
                    <TableHead>PID / 命令</TableHead>
                    <TableHead>溯源</TableHead>
                    <TableHead>释放内存</TableHead>
                    <TableHead>结果与原因</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {auditLog.map((a, idx) => (
                    <TableRow key={idx}>
                      <TableCell className="text-xs text-[var(--color-text-tertiary)] whitespace-nowrap">
                        {new Date(a.time).toLocaleString('zh-CN')}
                      </TableCell>
                      <TableCell>
                        <Badge variant={a.action === 'resource_fuse' ? 'warning' : 'info'}>{actionLabel(a.action)}</Badge>
                      </TableCell>
                      <TableCell>
                        <span className="font-mono text-xs mr-1.5">#{a.pid}</span>
                        <span className="font-mono text-xs text-[var(--color-text-secondary)] max-w-[200px] inline-block truncate align-bottom" title={a.command}>
                          {a.command}
                        </span>
                      </TableCell>
                      <TableCell className="text-xs text-[var(--color-text-secondary)]">
                        {a.origin_service || '-'} {a.virtual_system ? `(${a.virtual_system})` : ''}
                      </TableCell>
                      <TableCell className="text-xs font-mono">{formatMB(a.released_mem_mb ?? 0)}</TableCell>
                      <TableCell className="text-xs">
                        <Badge variant={a.success ? 'success' : 'danger'} className="mr-1.5">
                          {a.success ? '成功' : '失败'}
                        </Badge>
                        <span className="text-[var(--color-text-tertiary)]">{a.error || a.reason}</span>
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
          </CardContent>
        </Card>
      )}
    </div>
  )
}
