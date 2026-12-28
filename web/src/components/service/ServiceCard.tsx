// REQ-U-005: 服务卡片 — 名称/状态/运行时长/重启次数/icon/tags
import type { ServiceState } from '@/components/dashboard/ServiceOverview'
import { t } from '@/lib/i18n'
import { Badge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import { Card, CardContent } from '@/components/ui/Card'
import { Link } from 'react-router'
import { IconRenderer } from '@/components/common/IconRenderer'
import { useQuery } from '@tanstack/react-query'
import { useExtensionRunLog } from '@/hooks/useExtensionRunLog'
import { apiGet } from '@/lib/api-client'
import { Play, Square, RotateCw, FileText, X, Loader2, Eraser, XCircle } from 'lucide-react'
import { useState } from 'react'
import { useEscapeKey } from '@/hooks/useEscapeKey'
import { Table, TableHeader, TableBody, TableRow, TableHead, TableCell } from '@/components/ui/Table'
import { useHTTPProbe, sortAndLimitPorts } from '@/lib/http-probe'
import { useServiceActions } from '@/hooks/useServiceActions'
import { ForceStopConfirmDialog } from '@/components/service/ForceStopConfirmDialog'
import { stateVariantMap, formatUptime } from '@/lib/service-utils'
import { getTaskStatusMeta } from '@/lib/task-status'

interface ServiceCardProps {
  name: string
  status: ServiceState
  uptime: number
  restart_count: number
  icon?: string
  tags?: string[]
  cpu_percent?: number
  memory_mb?: number
  dir_allocated_mb?: number
  dir_quota_exceeded?: boolean
  ports?: Array<{ protocol: string; port: number; address: string; state: string; is_http: boolean }>
  config_errors?: string[]
  pending_changes?: string[]
}

export function ServiceCard({ name, status, uptime, restart_count, icon, tags, cpu_percent, memory_mb, dir_allocated_mb, dir_quota_exceeded, ports, config_errors, pending_changes }: ServiceCardProps) {
  const [showHistory, setShowHistory] = useState(false)
  const [confirmForceStop, setConfirmForceStop] = useState(false)
  const isRunning = status === 'up' || status === 'ready' || status === 'starting'
  const isStopped = status === 'pending' || status === 'down' || status === 'failed'
  const probedPorts = useHTTPProbe(ports)
  const displayPorts = sortAndLimitPorts(probedPorts, 3)

  // I-03-001 修复：5 个服务操作 mutation 提取到 useServiceActions hook（与 ServiceTable 共用）
  const { startMutation, stopMutation, restartMutation, clearFailedMutation, forceStopMutation } = useServiceActions(name)

  return (
    <>
      <Card className="transition-all duration-150 hover:border-[var(--color-border-focus)] hover:shadow-[var(--shadow-md)]">
        <CardContent className="p-4">
          <div className="flex items-start justify-between">
            <Link to={`/services/${name}`} className="flex items-center gap-2 min-w-0">
              <IconRenderer name={icon} className="h-5 w-5 shrink-0 text-[var(--color-brand-primary)]" />
              <span className="font-medium text-[var(--color-text-primary)] hover:underline truncate" title={name}>{name}</span>
            </Link>
            <div className="flex items-center gap-1 shrink-0">
              {pending_changes && pending_changes.length > 0 && (
                <Badge variant="warning" title={`待生效变更：\n${pending_changes.join('\n')}`}>待重启</Badge>
              )}
              <Badge variant={stateVariantMap[status]}>{t.status[status]}</Badge>
            </div>
          </div>
          {config_errors && config_errors.length > 0 && (
            <div className="mt-2 rounded border border-[var(--color-border-error)] bg-[var(--color-surface-error)] px-2 py-1 text-xs text-[var(--color-text-error)] truncate" title={config_errors.join('\n')}>
              配置错误: {config_errors[0]}
            </div>
          )}
          <div className="mt-3 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-[var(--color-text-tertiary)]">
            <span>{t.service.uptime}: {formatUptime(uptime)}</span>
            <span>{t.service.restarts}: {restart_count}</span>
            {cpu_percent != null && <span>CPU: {cpu_percent.toFixed(1)}%</span>}
            {memory_mb != null && <span>内存: {memory_mb.toFixed(1)}MB</span>}
            {dir_allocated_mb != null && dir_allocated_mb > 0 && (
              <span className={dir_quota_exceeded ? 'text-[var(--color-text-error)] font-medium' : ''}>
                空间: {dir_allocated_mb >= 1024 ? `${(dir_allocated_mb / 1024).toFixed(2)}GB` : `${dir_allocated_mb.toFixed(1)}MB`}
              </span>
            )}
          </div>
          {/* 端口展示：最多3个，HTTP优先，前端浏览器探测判定 */}
          {displayPorts.length > 0 && (
            <div className="mt-1.5 flex flex-wrap gap-1">
              {displayPorts.map((p) =>
                p.is_http ? (
                  <a
                    key={`${p.protocol}-${p.port}`}
                    href={`http://${window.location.hostname}:${p.port}`}
                    target="_blank"
                    rel="noopener noreferrer"
                    className="inline-flex items-center rounded px-1.5 py-0.5 text-xs font-mono bg-[var(--color-surface-hover)] text-[var(--color-brand-primary)] hover:underline"
                    title={`${p.protocol}://${p.address}:${p.port} (HTTP)`}
                  >
                    {p.port}
                  </a>
                ) : (
                  <span
                    key={`${p.protocol}-${p.port}`}
                    className="inline-flex items-center rounded px-1.5 py-0.5 text-xs font-mono bg-[var(--color-bg-tertiary)] text-[var(--color-text-secondary)]"
                    title={`${p.protocol}://${p.address}:${p.port}`}
                  >
                    {p.port}
                  </span>
                )
              )}
              {probedPorts.length > 3 && (
                <span className="inline-flex items-center rounded px-1.5 py-0.5 text-xs text-[var(--color-text-tertiary)]">
                  +{probedPorts.length - 3}
                </span>
              )}
            </div>
          )}
          {tags && tags.length > 0 && (
            <div className="mt-2 flex flex-wrap gap-1">
              {tags.map((tag, idx) => (
                <Badge key={`${tag}-${idx}`} variant="secondary" className="text-xs">{tag}</Badge>
              ))}
            </div>
          )}
          {/* 操作按钮 */}
          <div className="mt-3 flex items-center gap-1.5 border-t border-[var(--color-border-secondary)] pt-2">
            {isStopped && (
              <Button variant="primary" size="sm" onClick={() => startMutation.mutate()} disabled={startMutation.isPending}>
                {startMutation.isPending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Play className="h-3.5 w-3.5" />}
                启动
              </Button>
            )}
            {isRunning && (
              <Button variant="danger" size="sm" onClick={() => stopMutation.mutate()} disabled={stopMutation.isPending}>
                {stopMutation.isPending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Square className="h-3.5 w-3.5" />}
                停止
              </Button>
            )}
            {isRunning && (
              <Button variant="default" size="sm" onClick={() => restartMutation.mutate()} disabled={restartMutation.isPending}>
                {restartMutation.isPending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <RotateCw className="h-3.5 w-3.5" />}
                重启
              </Button>
            )}
            {/* F-03-001: failed 状态显示"清除失败"按钮，将状态从 failed 重置为 pending */}
            {status === 'failed' && (
              <Button variant="default" size="sm" onClick={() => clearFailedMutation.mutate()} disabled={clearFailedMutation.isPending} title="清除失败状态，将状态重置为 pending">
                {clearFailedMutation.isPending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Eraser className="h-3.5 w-3.5" />}
                清除失败
              </Button>
            )}
            {/* F-03-002: stopping 状态卡住时提供"强制停止"按钮（规格 §4.1 二次确认弹窗） */}
            {status === 'stopping' && (
              <Button variant="danger" size="sm" onClick={() => setConfirmForceStop(true)} disabled={forceStopMutation.isPending} title="服务停止超时，发送 SIGKILL 强制终止">
                {forceStopMutation.isPending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <XCircle className="h-3.5 w-3.5" />}
                强制停止
              </Button>
            )}
            <Button variant="default" size="sm" onClick={() => setShowHistory(true)}>
              <FileText className="h-3.5 w-3.5" />
              历史
            </Button>
          </div>
        </CardContent>
      </Card>
      <ForceStopConfirmDialog
        open={confirmForceStop}
        serviceName={name}
        isPending={forceStopMutation.isPending}
        onConfirm={() => forceStopMutation.mutate()}
        onClose={() => setConfirmForceStop(false)}
      />
      {showHistory && (
        <ServiceCardHistoryDialog serviceName={name} onClose={() => setShowHistory(false)} />
      )}
    </>
  )
}

// 服务卡片的历史日志对话框
function ServiceCardHistoryDialog({ serviceName, onClose }: { serviceName: string; onClose: () => void }) {
  const [selectedRunId, setSelectedRunId] = useState<string | null>(null)
  useEscapeKey(true, onClose)

  const { data: historyData, isLoading } = useQuery({
    queryKey: ['service-ext-runs-card', serviceName],
    queryFn: () => apiGet<Array<{
      run_id: string
      extension_name: string
      action_id: string
      state: string
      exit_code: number
      started_at: string
      finished_at: string
    }>>('/api/extensions/runs', { service_name: serviceName }),
    enabled: !!serviceName,
  })

  const runs = Array.isArray(historyData) ? historyData : []
  const selectedRun = runs.find((r) => r.run_id === selectedRunId) ?? null
  const { data: logsData, isLoading: loadingLogs } = useExtensionRunLog(
    selectedRunId,
    selectedRun?.state === 'running' || selectedRun?.state === 'pending',
  )

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center"
      role="dialog"
      aria-modal="true"
      aria-label={`${serviceName} 运行历史`}
    >
      <div className="fixed inset-0 bg-black/60 backdrop-blur-sm" onClick={onClose} />
      <div className="relative z-10 w-full max-w-4xl max-h-[80vh] flex flex-col rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] shadow-md">
        <div className="flex items-center justify-between border-b border-[var(--color-border-primary)] px-5 py-3">
          <div className="flex items-center gap-2">
            <FileText className="h-4 w-4 text-[var(--color-text-tertiary)]" />
            <h3 className="text-sm font-semibold text-[var(--color-text-primary)]">{serviceName} — 运行历史</h3>
          </div>
          <button onClick={onClose} aria-label="关闭" className="rounded-sm p-1 text-[var(--color-text-tertiary)] hover:text-[var(--color-text-primary)] hover:bg-[var(--color-surface-hover)]">
            <X className="h-4 w-4" />
          </button>
        </div>
        <div className="flex-1 overflow-auto p-4 space-y-3">
          {isLoading ? (
            <div className="flex items-center justify-center py-8 text-sm text-[var(--color-text-tertiary)]">
              <Loader2 className="h-4 w-4 animate-spin mr-2" />{t.common.loading}
            </div>
          ) : runs.length > 0 ? (
            <>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>扩展</TableHead>
                    <TableHead>Action</TableHead>
                    <TableHead>状态</TableHead>
                    <TableHead>启动时间</TableHead>
                    <TableHead>结束时间</TableHead>
                    <TableHead>退出码</TableHead>
                    <TableHead>操作</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {runs.map((run) => (
                    <TableRow key={run.run_id}>
                      <TableCell className="font-medium text-xs">{run.extension_name}</TableCell>
                      <TableCell className="font-mono text-xs text-[var(--color-text-secondary)]">{run.action_id || '-'}</TableCell>
                      <TableCell>
                        {(() => {
                          const meta = getTaskStatusMeta(run.state)
                          return <Badge variant={meta.variant}>{meta.label}</Badge>
                        })()}
                      </TableCell>
                      <TableCell className="text-xs whitespace-nowrap">{run.started_at ? new Date(run.started_at).toLocaleString('zh-CN') : '-'}</TableCell>
                      <TableCell className="text-xs whitespace-nowrap">{run.finished_at ? new Date(run.finished_at).toLocaleString('zh-CN') : '-'}</TableCell>
                      <TableCell className="text-xs font-mono">{run.exit_code}</TableCell>
                      <TableCell>
                        <Button variant="default" size="sm" onClick={() => setSelectedRunId(run.run_id)}>
                          <FileText className="h-3.5 w-3.5" />日志
                        </Button>
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
              {selectedRunId && (
                <div className="rounded-md border border-[var(--color-border-secondary)] bg-[var(--color-bg-tertiary)] p-3">
                  <div className="mb-2 flex items-center justify-between">
                    <span className="text-xs font-medium text-[var(--color-text-secondary)]">日志输出 — {selectedRunId.slice(0, 8)}</span>
                    <button onClick={() => setSelectedRunId(null)} className="text-xs text-[var(--color-text-tertiary)] hover:text-[var(--color-text-primary)]">关闭日志</button>
                  </div>
                  {loadingLogs ? (
                    <div className="flex items-center justify-center py-4 text-xs text-[var(--color-text-tertiary)]">
                      <Loader2 className="h-3.5 w-3.5 animate-spin mr-2" />加载中...
                    </div>
                  ) : (logsData?.lines ?? []).length > 0 ? (
                    <pre className="whitespace-pre-wrap break-all text-xs font-mono text-[var(--color-text-secondary)] leading-relaxed max-h-64 overflow-auto">
                      {(logsData?.lines ?? []).join('\n')}
                    </pre>
                  ) : (
                    <div className="py-4 text-center text-xs text-[var(--color-text-tertiary)]">暂无日志</div>
                  )}
                </div>
              )}
            </>
          ) : (
            <div className="flex items-center justify-center py-8 text-sm text-[var(--color-text-tertiary)]">暂无运行历史</div>
          )}
        </div>
      </div>
    </div>
  )
}
