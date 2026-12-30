// REQ-U-005: 进程树 — 进程树+每进程详情，10秒自动刷新
import { useState } from 'react'
import { useNavigate } from 'react-router'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { apiGet, apiPost } from '@/lib/api-client'
import { QUERY_KEYS } from '@/lib/query-keys'
import { t } from '@/lib/i18n'
import { Card, CardHeader, CardTitle, CardContent } from '@/components/ui/Card'
import { Badge } from '@/components/ui/Badge'
import { Table, TableHeader, TableBody, TableRow, TableHead, TableCell } from '@/components/ui/Table'
import { Button } from '@/components/ui/Button'
import {
  Dialog, DialogContent, DialogHeader, DialogTitle, DialogDescription, DialogFooter,
} from '@/components/ui/Dialog'
import { toast } from '@/components/ui/Toast'
import { RefreshCw, Cpu, MemoryStick, Clock, User, ShieldAlert, Trash2 } from 'lucide-react'
import type { OrphanProcessTree } from '@/types/guard'

interface ProcessInfo {
  pid: number
  ppid: number
  user?: string
  uid?: number
  group?: string
  gid?: number
  command: string
  cpu_percent: number
  memory_mb: number
  memory_rss_mb?: number
  memory_metric?: string
  memory_percent?: number
  status?: string
  state?: string
  thread_count?: number
  started_at?: number
}

interface ProcessesResponse {
  processes: ProcessInfo[]
  escaped_orphans?: OrphanProcessTree[]
}

// 将 Linux 进程状态码翻译为用户友好文字
// Linux 进程状态：R=running, S=interruptible sleep, D=uninterruptible sleep,
// Z=zombie, T=stopped, t=tracing stop, X=dead, x=dead, K=wakekill, W=waking
function translateStatus(state: string): { text: string; variant: 'success' | 'warning' | 'danger' | 'secondary' } {
  if (!state) return { text: '-', variant: 'secondary' }
  const lower = state.toLowerCase()
  switch (lower) {
    case 'r':
    case 'running':
      return { text: '运行中', variant: 'success' }
    case 's':
    case 'sleep':
    case 'sleeping':
      // 可中断睡眠是正常状态（等待事件/IO），不等于卡死
      return { text: '运行中', variant: 'success' }
    case 'd':
    case 'disk':
    case 'disk sleep':
      // 不可中断睡眠（通常是IO等待）
      return { text: 'IO等待', variant: 'warning' }
    case 'z':
    case 'zombie':
      return { text: '僵尸', variant: 'danger' }
    case 't':
    case 'stopped':
      return { text: '已停止', variant: 'warning' }
    case 'x':
    case 'dead':
      return { text: '已退出', variant: 'secondary' }
    default:
      return { text: state, variant: 'secondary' }
  }
}

function formatBytes(mb: number): string {
  if (mb < 1024) return `${mb.toFixed(1)}MB`
  return `${(mb / 1024).toFixed(2)}GB`
}

// 格式化进程用户/组信息
// 显示格式：username(uid) group(gid)
// 如：root(0) root(0)、nobody(65534) nobody(65534)
function formatUserGroup(proc: ProcessInfo): string {
  const userName = proc.user || ''
  const uid = proc.uid != null ? proc.uid : ''
  const groupName = proc.group || ''
  const gid = proc.gid != null ? proc.gid : ''

  if (!userName && uid === '' && !groupName && gid === '') return '-'

  const parts: string[] = []
  if (userName || uid !== '') {
    parts.push(userName ? `${userName}(${uid})` : `${uid}`)
  }
  if (groupName || gid !== '') {
    parts.push(groupName ? `${groupName}(${gid})` : `${gid}`)
  }
  return parts.join(' ')
}

export function ProcessTree({ serviceName }: { serviceName: string }) {
  const [isAutoRefresh, setIsAutoRefresh] = useState(true)
  const [pendingKillOrphan, setPendingKillOrphan] = useState<OrphanProcessTree | null>(null)
  const navigate = useNavigate()
  const queryClient = useQueryClient()

  const { data, refetch, isLoading, isFetching, isError } = useQuery({
    queryKey: ['service-processes', serviceName],
    queryFn: () => apiGet<ProcessesResponse>(`/api/services/${encodeURIComponent(serviceName)}/processes`, undefined, true),
    refetchInterval: isAutoRefresh ? 10_000 : false,
    enabled: isAutoRefresh,
  })

  const killOrphanMutation = useMutation({
    mutationFn: (o: OrphanProcessTree) =>
      apiPost('/api/system/orphans/kill', { targets: [{ pid: o.pid, start_time_ticks: o.start_time_ticks }], force: false }, true),
    onSuccess: () => {
      toast.success('已发送终止信号清理关联脱管进程')
      queryClient.invalidateQueries({ queryKey: ['service-processes', serviceName] })
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.ORPHANS_OVERVIEW })
    },
    onError: () => toast.error('终止脱管进程失败'),
  })

  const processes = data?.processes ?? []
  const escapedOrphans = data?.escaped_orphans ?? []

  return (
    <div className="space-y-4">
    <Card>
      <CardHeader>
        <div className="flex items-center justify-between">
          <CardTitle>{t.service.processTree}</CardTitle>
          <div className="flex items-center gap-2">
            <Button
              variant={isAutoRefresh ? 'primary' : 'default'}
              size="sm"
              onClick={() => setIsAutoRefresh(!isAutoRefresh)}
            >
              <RefreshCw className={`h-3.5 w-3.5 ${isLoading ? 'animate-spin' : ''}`} />
              {t.service.autoRefresh}
            </Button>
            {!isAutoRefresh && (
              <Button variant="default" size="sm" onClick={() => refetch()}>
                <RefreshCw className="h-3.5 w-3.5" />
                刷新
              </Button>
            )}
          </div>
        </div>
      </CardHeader>
      <CardContent>
        {isError ? (
          <div className="flex items-center justify-between rounded border border-[var(--color-border-error)] bg-[var(--color-surface-error)] px-3 py-2 text-sm text-[var(--color-text-error)]">
            <span>加载进程树失败</span>
            <Button size="sm" variant="default" disabled={isFetching} onClick={() => refetch()}>重试</Button>
          </div>
        ) : processes.length === 0 ? (
          <p className="text-center text-[var(--color-text-tertiary)] py-8">{t.common.noData}</p>
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>PID</TableHead>
                <TableHead>PPID</TableHead>
                <TableHead><User className="h-3.5 w-3.5 inline" /> 用户</TableHead>
                <TableHead>命令</TableHead>
                <TableHead>状态</TableHead>
                <TableHead><Cpu className="h-3.5 w-3.5 inline" /> CPU</TableHead>
                <TableHead><MemoryStick className="h-3.5 w-3.5 inline" /> 内存</TableHead>
                <TableHead><Clock className="h-3.5 w-3.5 inline" /> 启动时间</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {processes.map((proc) => {
                const stateVal = proc.status || proc.state || ''
                const statusInfo = translateStatus(stateVal)
                // started_at 为毫秒时间戳（与 gopsutil CreateTime 一致）
                const startTime = proc.started_at ? new Date(proc.started_at) : null
                // 格式化用户/组信息：username(uid) group(gid)
                const userDisplay = formatUserGroup(proc)
                return (
                  <TableRow key={proc.pid}>
                    <TableCell className="font-mono text-sm">{proc.pid}</TableCell>
                    <TableCell className="font-mono text-sm text-[var(--color-text-tertiary)]">{proc.ppid}</TableCell>
                    <TableCell className="text-sm" title={userDisplay}>
                      {userDisplay}
                    </TableCell>
                    <TableCell className="font-mono text-sm max-w-[200px] truncate" title={proc.command}>
                      {proc.command.split('/').pop() || proc.command}
                    </TableCell>
                    <TableCell>
                      <Badge variant={statusInfo.variant}>
                        {statusInfo.text}
                      </Badge>
                    </TableCell>
                    <TableCell>{proc.cpu_percent.toFixed(1)}%</TableCell>
                    <TableCell title={proc.memory_rss_mb ? `PSS 物理分摊 / RSS ${formatBytes(proc.memory_rss_mb)}` : undefined}>
                      <span>{formatBytes(proc.memory_mb)}</span>
                      {proc.memory_metric && (
                        <span className="ml-1 text-[10px] uppercase text-[var(--color-text-tertiary)]">{proc.memory_metric}</span>
                      )}
                      {proc.memory_percent != null && (
                        <span className="ml-1 text-[var(--color-text-tertiary)]">({proc.memory_percent.toFixed(1)}%)</span>
                      )}
                    </TableCell>
                    <TableCell className="text-xs text-[var(--color-text-tertiary)]">
                      {startTime ? startTime.toLocaleString('zh-CN') : '-'}
                    </TableCell>
                  </TableRow>
                )
              })}
            </TableBody>
          </Table>
        )}
      </CardContent>
    </Card>

    {escapedOrphans.length > 0 && (
      <Card className="border-[var(--color-border-warning)]/40">
        <CardHeader>
          <div className="flex items-center justify-between">
            <CardTitle className="flex items-center gap-2 text-sm text-[var(--color-text-warning)]">
              <ShieldAlert className="h-4 w-4" />
              检测到 {escapedOrphans.length} 个脱离进程组的关联脱管进程
            </CardTitle>
            <Button variant="default" size="sm" onClick={() => navigate('/orphans')}>
              前往进程治理
            </Button>
          </div>
        </CardHeader>
        <CardContent>
          <div className="space-y-2">
            {escapedOrphans.map((o) => (
              <div key={o.pid} className="flex items-center justify-between rounded-md bg-[var(--color-surface-secondary)] px-3 py-2 text-xs">
                <div className="flex items-center gap-2 min-w-0">
                  <span className="font-mono font-medium">PID {o.pid}</span>
                  {o.child_count > 0 && <Badge variant="secondary">+{o.child_count} 子进程</Badge>}
                  <span className="font-mono truncate text-[var(--color-text-secondary)]" title={o.command}>{o.command}</span>
                </div>
                <div className="flex items-center gap-2 shrink-0 ml-2">
                  <span className="font-mono text-[var(--color-text-tertiary)]">{formatBytes(o.memory_mb)}</span>
                  <Button
                    variant="danger"
                    size="sm"
                    onClick={() => setPendingKillOrphan(o)}
                    disabled={killOrphanMutation.isPending}
                  >
                    <Trash2 className="h-3 w-3" />
                    终止
                  </Button>
                </div>
              </div>
            ))}
          </div>
        </CardContent>
      </Card>
    )}

    <Dialog
      open={!!pendingKillOrphan}
      onOpenChange={(open) => {
        if (!open && !killOrphanMutation.isPending) setPendingKillOrphan(null)
      }}
    >
      <DialogContent showClose={!killOrphanMutation.isPending}>
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <ShieldAlert className="h-4 w-4 shrink-0 text-[var(--color-text-error)]" />
            确认终止脱管进程
          </DialogTitle>
          <DialogDescription>
            {pendingKillOrphan
              ? `确认终止关联脱管进程 PID ${pendingKillOrphan.pid} (${pendingKillOrphan.command})？`
              : ''}
          </DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <Button
            variant="default"
            size="sm"
            onClick={() => setPendingKillOrphan(null)}
            disabled={killOrphanMutation.isPending}
          >
            {t.common.cancel}
          </Button>
          <Button
            variant="danger"
            size="sm"
            disabled={killOrphanMutation.isPending}
            onClick={() => {
              if (!pendingKillOrphan) return
              const target = pendingKillOrphan
              setPendingKillOrphan(null)
              killOrphanMutation.mutate(target)
            }}
          >
            <Trash2 className="h-3.5 w-3.5" />
            确认终止
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
    </div>
  )
}
