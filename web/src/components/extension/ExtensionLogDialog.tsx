// 共享扩展运行日志弹窗（J-03-01 / F-04-01 / E-02-01 收敛）
// 统一 Extensions 与 ServiceDetail 的左右分栏日志查看、增量流式日志、错误处理与 <Dialog> 二次确认

import { useEffect, useRef, useState } from 'react'
import { Link } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { AlertTriangle, FileText, Loader2, RefreshCw, Trash2, X } from 'lucide-react'
import { apiDelete, apiGet } from '@/lib/api-client'
import { useExtensionRunLog } from '@/hooks/useExtensionRunLog'
import { useEscapeKey } from '@/hooks/useEscapeKey'
import { Badge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/Dialog'
import { toast } from '@/components/ui/Toast'
import { t } from '@/lib/i18n'
import { getErrorMessage } from '@/lib/error-utils'
import { getExtensionDetailPath } from '@/lib/extension-scope'
import { getTaskStatusMeta } from '@/lib/task-status'

export interface ExtensionLogDialogProps {
  extName: string
  serviceName?: string
  /** 是否在右侧状态栏显示「扩展详情 →」快捷链接（ServiceDetail 传入 true） */
  showDetailLink?: boolean
  onClose: () => void
}

interface ExtensionRunRecord {
  run_id: string
  extension_name: string
  action_id?: string
  service_name?: string
  state: string
  exit_code?: number
  progress?: number
  result_msg?: string
  result_level?: string
  started_at?: string
  finished_at?: string
  trigger_type?: string
}

type ConfirmAction =
  | { type: 'clear-runs' }
  | { type: 'delete-logs'; runId: string }
  | null

function formatRunTime(value?: string): string {
  if (!value) return '-'
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return value
  return d.toLocaleString('zh-CN')
}

export function ExtensionLogDialog({
  extName,
  serviceName,
  showDetailLink = false,
  onClose,
}: ExtensionLogDialogProps) {
  const queryClient = useQueryClient()
  const [selectedRunId, setSelectedRunId] = useState<string | null>(null)
  const [confirmAction, setConfirmAction] = useState<ConfirmAction>(null)
  const resetRunLogsRef = useRef<() => void>(() => {})

  useEffect(() => {
    setSelectedRunId(null)
    setConfirmAction(null)
  }, [extName, serviceName])

  const clearRunsMutation = useMutation({
    mutationFn: () => {
      const qs = new URLSearchParams({ extension_name: extName })
      if (serviceName) qs.set('service_name', serviceName)
      return apiDelete<{ deleted: number }>(`/api/extensions/runs?${qs.toString()}`, true)
    },
    onSuccess: (res) => {
      toast.success(`已清空 ${res?.deleted ?? 0} 条运行记录`)
      setSelectedRunId(null)
      queryClient.invalidateQueries({ queryKey: ['ext-runs', extName, serviceName ?? ''] })
      queryClient.invalidateQueries({ queryKey: ['extensions'] })
      if (serviceName) {
        queryClient.invalidateQueries({ queryKey: ['service-extensions', serviceName] })
      }
    },
    onError: (err) => {
      toast.error(getErrorMessage(err, '清空运行记录失败'))
    },
    onSettled: () => {
      setConfirmAction(null)
    },
  })

  const deleteLogsMutation = useMutation({
    mutationFn: (runId: string) =>
      apiDelete(`/api/extensions/runs/${encodeURIComponent(runId)}/logs`, true),
    onSuccess: () => {
      toast.success('已删除此次运行的日志')
      resetRunLogsRef.current()
    },
    onError: (err) => {
      toast.error(getErrorMessage(err, '删除日志失败'))
    },
    onSettled: () => {
      setConfirmAction(null)
    },
  })

  const isMutating = clearRunsMutation.isPending || deleteLogsMutation.isPending

  const {
    data: runsData,
    isLoading,
    isError,
    error: runsError,
    refetch,
  } = useQuery({
    queryKey: ['ext-runs', extName, serviceName ?? ''],
    queryFn: () =>
      apiGet<ExtensionRunRecord[]>(
        '/api/extensions/runs',
        {
          extension_name: extName,
          ...(serviceName ? { service_name: serviceName } : {}),
          limit: 50,
        },
        true,
      ),
    enabled: !!extName,
    refetchInterval: (query) => {
      const runs = query.state.data
      if (Array.isArray(runs) && runs.some((r) => r.state === 'running' || r.state === 'pending')) {
        return 2000
      }
      return false
    },
  })

  const runs = Array.isArray(runsData) ? runsData : []
  // 当前选中的 run（默认选中最新一条）
  const selectedRun = selectedRunId
    ? runs.find((r) => r.run_id === selectedRunId) ?? null
    : runs[0] ?? null
  const currentRunId = selectedRun?.run_id ?? null

  const {
    data: logsData,
    isLoading: loadingLogs,
    reset: resetRunLogs,
  } = useExtensionRunLog(
    currentRunId,
    !!(selectedRun && (selectedRun.state === 'running' || selectedRun.state === 'pending')),
  )
  resetRunLogsRef.current = resetRunLogs

  // 内层确认 <Dialog> 打开时屏蔽外层 Escape，避免一次 Esc 同时关掉两层弹窗
  useEscapeKey(!confirmAction, onClose)

  return (
    <>
      <div
        className="fixed inset-0 z-50 flex items-center justify-center p-4"
        role="dialog"
        aria-modal="true"
        aria-label={`扩展运行日志 ${extName}`}
      >
        <div
          className="fixed inset-0 bg-black/60 backdrop-blur-sm"
          onClick={() => {
            if (!confirmAction && !isMutating) onClose()
          }}
        />
        <div className="relative z-10 w-full max-w-5xl max-h-[85vh] flex flex-col rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] shadow-md">
          {/* 头部 */}
          <div className="flex items-center justify-between border-b border-[var(--color-border-primary)] px-5 py-3 shrink-0">
            <div className="flex items-center gap-2 min-w-0">
              <FileText className="h-4 w-4 text-[var(--color-text-tertiary)] shrink-0" />
              <h3 className="text-sm font-semibold text-[var(--color-text-primary)] truncate">扩展运行日志</h3>
              <Badge variant="secondary" className="font-mono text-xs shrink-0">{extName}</Badge>
            </div>
            <button
              type="button"
              onClick={onClose}
              aria-label="关闭"
              className="rounded-sm p-1 text-[var(--color-text-tertiary)] hover:text-[var(--color-text-primary)] hover:bg-[var(--color-surface-hover)] shrink-0"
            >
              <X className="h-4 w-4" />
            </button>
          </div>
          {/* 左右分栏内容 */}
          <div className="flex flex-1 flex-row overflow-hidden">
            {/* 左侧：运行记录列表 */}
            <div className="w-56 shrink-0 flex flex-col border-r border-[var(--color-border-secondary)] bg-[var(--color-bg-tertiary)] overflow-hidden">
              <div className="flex items-center justify-between px-3 py-2 border-b border-[var(--color-border-secondary)] bg-[var(--color-surface-primary)] shrink-0">
                <span className="text-xs font-medium text-[var(--color-text-secondary)]">运行记录 ({runs.length})</span>
                {runs.length > 0 && (
                  <button
                    type="button"
                    disabled={isMutating}
                    onClick={() => setConfirmAction({ type: 'clear-runs' })}
                    className="text-[11px] text-[var(--color-text-tertiary)] hover:text-[var(--color-text-error)] transition-colors disabled:opacity-50"
                    title="清空终态运行记录"
                  >
                    {clearRunsMutation.isPending ? '清空中...' : '清空'}
                  </button>
                )}
              </div>
              <div className="flex-1 overflow-auto">
                {isLoading ? (
                  <div className="flex items-center justify-center py-8 text-sm text-[var(--color-text-tertiary)]">
                    <Loader2 className="h-4 w-4 animate-spin mr-2" />{t.common.loading}
                  </div>
                ) : isError ? (
                  <div className="flex flex-col items-center justify-center gap-2 px-3 py-8 text-center">
                    <AlertTriangle className="h-4 w-4 text-[var(--color-text-error)]" />
                    <p className="text-xs font-medium text-[var(--color-text-error)]">运行记录加载失败</p>
                    <p className="text-[11px] text-[var(--color-text-tertiary)] break-words">
                      {getErrorMessage(runsError, '请检查网络或服务状态')}
                    </p>
                    <Button type="button" size="sm" variant="default" onClick={() => refetch()}>
                      <RefreshCw className="h-3 w-3" />
                      重试
                    </Button>
                  </div>
                ) : runs.length === 0 ? (
                  <div className="flex items-center justify-center py-8 text-sm text-[var(--color-text-tertiary)]">
                    暂无运行记录
                  </div>
                ) : (
                  <div className="py-1">
                    {runs.map((run) => {
                      const isActive = run.run_id === currentRunId
                      const formattedTime = formatRunTime(run.started_at)
                      const timeTitle = `${run.action_id ? `${run.action_id} · ` : ''}${run.started_at || '-'}`
                      return (
                        <button
                          key={run.run_id}
                          type="button"
                          onClick={() => setSelectedRunId(run.run_id)}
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
                          <div className="text-[10px] text-[var(--color-text-tertiary)] mt-0.5 truncate" title={timeTitle}>
                            {run.action_id ? `${run.action_id} · ` : ''}
                            {formattedTime}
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
            </div>
            {/* 右侧：日志内容 */}
            <div className="flex-1 flex flex-col overflow-hidden">
              {/* 选中 run 的状态栏 */}
              {selectedRun && (
                <div className="flex items-center gap-2 px-4 py-2 border-b border-[var(--color-border-secondary)] bg-[var(--color-surface-primary)] shrink-0">
                  {(() => {
                    const meta = getTaskStatusMeta(selectedRun.state)
                    return (
                      <Badge variant={meta.variant}>
                        {selectedRun.state === 'running' || selectedRun.state === 'pending' ? (
                          <span className="flex items-center gap-1">
                            <Loader2 className="h-3 w-3 animate-spin" />
                            {meta.label} {selectedRun.progress ?? 0}%
                          </span>
                        ) : meta.label}
                      </Badge>
                    )
                  })()}
                  <span className="text-xs text-[var(--color-text-tertiary)] font-mono">
                    {selectedRun.action_id || 'default'}
                  </span>
                  <span
                    className="text-xs text-[var(--color-text-tertiary)] shrink-0"
                    title={selectedRun.started_at || '-'}
                  >
                    {formatRunTime(selectedRun.started_at)}
                  </span>
                  {selectedRun.result_msg && (
                    <span className="text-xs text-[var(--color-text-secondary)] truncate flex-1" title={selectedRun.result_msg}>
                      {selectedRun.result_msg}
                    </span>
                  )}
                  <div className="flex items-center gap-2 ml-auto shrink-0">
                    {showDetailLink && (
                      <Link
                        to={getExtensionDetailPath(extName, serviceName)}
                        className="text-xs text-[var(--color-brand-primary)] hover:underline shrink-0"
                        onClick={onClose}
                      >
                        扩展详情 →
                      </Link>
                    )}
                    <button
                      type="button"
                      disabled={isMutating}
                      onClick={() => setConfirmAction({ type: 'delete-logs', runId: selectedRun.run_id })}
                      className="inline-flex items-center gap-1 text-xs text-[var(--color-text-tertiary)] hover:text-[var(--color-text-error)] transition-colors px-2 py-1 rounded hover:bg-[var(--color-surface-hover)] shrink-0 disabled:opacity-50"
                      title="删除此次运行日志"
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                      <span>删除日志</span>
                    </button>
                  </div>
                </div>
              )}
              {/* 日志文本 */}
              <div className="flex-1 overflow-auto p-4">
                {loadingLogs ? (
                  <div className="flex items-center justify-center py-8 text-sm text-[var(--color-text-tertiary)]">
                    <Loader2 className="h-4 w-4 animate-spin mr-2" />加载中...
                  </div>
                ) : isError ? (
                  <div className="flex items-center justify-center py-8 text-sm text-[var(--color-text-error)]">
                    无法加载运行记录，请点击左侧「重试」
                  </div>
                ) : !currentRunId ? (
                  <div className="flex items-center justify-center py-8 text-sm text-[var(--color-text-tertiary)]">
                    该扩展暂无运行记录
                  </div>
                ) : (logsData?.lines ?? []).length > 0 ? (
                  <pre className="whitespace-pre-wrap break-all text-xs font-mono text-[var(--color-text-secondary)] leading-relaxed">
                    {(logsData?.lines ?? []).join('\n')}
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

      {/* 同级渲染二次确认 <Dialog>（位于主弹窗之后，确保 z-50/z-[51] 严格覆盖且点击遮罩不穿透主弹窗） */}
      <Dialog
        open={!!confirmAction}
        onOpenChange={(open) => {
          if (!open && !isMutating) {
            setConfirmAction(null)
          }
        }}
      >
        <DialogContent showClose={!isMutating}>
          <DialogHeader>
            <DialogTitle>
              {confirmAction?.type === 'clear-runs' ? '确认清空运行记录' : '确认删除运行日志'}
            </DialogTitle>
            <DialogDescription>
              {confirmAction?.type === 'clear-runs'
                ? `确定清空扩展 "${extName}" 的所有终态运行记录吗？正在运行或等待中的任务不受影响。`
                : confirmAction?.type === 'delete-logs'
                  ? `确定删除运行 [${confirmAction.runId.slice(0, 8)}] 的日志文件吗？此操作不可撤销。`
                  : ''}
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button
              type="button"
              variant="default"
              disabled={isMutating}
              onClick={() => setConfirmAction(null)}
            >
              取消
            </Button>
            <Button
              type="button"
              variant="danger"
              disabled={isMutating}
              onClick={() => {
                if (!confirmAction) return
                if (confirmAction.type === 'clear-runs') {
                  clearRunsMutation.mutate()
                } else {
                  deleteLogsMutation.mutate(confirmAction.runId)
                }
              }}
            >
              {isMutating && <Loader2 className="h-3.5 w-3.5 animate-spin" />}
              {confirmAction?.type === 'clear-runs' ? '确认清空' : '确认删除'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}
