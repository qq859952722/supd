import { AlertTriangle, Loader2 } from 'lucide-react'
import { Button } from '@/components/ui/Button'
import { DialogHeader, DialogTitle, DialogFooter } from '@/components/ui/Dialog'
import { useEscapeKey } from '@/hooks/useEscapeKey'

interface ForceStopConfirmDialogProps {
  open: boolean
  serviceName: string
  isPending: boolean
  onConfirm: () => void
  onClose: () => void
}

/**
 * 强制停止（SIGKILL）统一二次确认弹窗（规格 §4.1：强制 kill → 简单确认弹窗）。
 */
export function ForceStopConfirmDialog({
  open,
  serviceName,
  isPending,
  onConfirm,
  onClose,
}: ForceStopConfirmDialogProps) {
  useEscapeKey(open, () => {
    if (!isPending) onClose()
  })

  if (!open) return null

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center"
      role="dialog"
      aria-modal="true"
      aria-label={`确认强制停止 ${serviceName}`}
    >
      <div className="fixed inset-0 bg-black/60 backdrop-blur-sm" onClick={() => { if (!isPending) onClose() }} />
      <div className="relative z-10 w-full max-w-md rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] p-5 shadow-md">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2 text-[var(--color-text-error)]">
            <AlertTriangle className="h-4 w-4" />
            确认强制停止服务
          </DialogTitle>
        </DialogHeader>
        <p className="mt-2 text-sm text-[var(--color-text-secondary)]">
          将向服务 <span className="font-mono font-medium text-[var(--color-text-primary)]">{serviceName}</span> 进程组立即发送{' '}
          <span className="font-mono">SIGKILL</span> 强制终止，可能导致未刷盘数据丢失。确定继续吗？
        </p>
        <DialogFooter className="mt-4">
          <Button variant="default" size="sm" onClick={onClose} disabled={isPending}>
            取消
          </Button>
          <Button
            variant="danger"
            size="sm"
            disabled={isPending}
            onClick={() => {
              onConfirm()
              onClose()
            }}
          >
            {isPending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : null}
            确认强制停止
          </Button>
        </DialogFooter>
      </div>
    </div>
  )
}
