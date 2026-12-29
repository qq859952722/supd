import { AlertTriangle, Loader2 } from 'lucide-react'
import { Button } from '@/components/ui/Button'
import { DialogHeader, DialogTitle, DialogFooter } from '@/components/ui/Dialog'
import { useEscapeKey } from '@/hooks/useEscapeKey'
import { t } from '@/lib/i18n'

interface StopAllConfirmDialogProps {
  open: boolean
  isPending: boolean
  onConfirm: () => void
  onClose: () => void
}

/**
 * 全部停止统一二次确认弹窗（规格 §2.9.3 / §2.9.12：危险操作需确认，点击遮罩不关闭）。
 * 弹窗关闭由调用方 mutation.onSuccess 触发，避免请求失败时丢失错误上下文。
 */
export function StopAllConfirmDialog({
  open,
  isPending,
  onConfirm,
  onClose,
}: StopAllConfirmDialogProps) {
  useEscapeKey(open, () => {
    if (!isPending) onClose()
  })

  if (!open) return null

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center"
      role="dialog"
      aria-modal="true"
      aria-label="确认停止全部服务"
    >
      {/* 危险操作确认弹窗：点击遮罩不关闭 */}
      <div className="fixed inset-0 bg-black/60 backdrop-blur-sm" />
      <div className="relative z-10 w-full max-w-sm rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] p-6 shadow-md">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2 text-[var(--color-text-error)]">
            <AlertTriangle className="h-4 w-4" />
            确认停止全部服务
          </DialogTitle>
        </DialogHeader>
        <p className="mt-2 text-sm text-[var(--color-text-secondary)]">
          此操作将停止所有运行中的服务，可能影响正在执行的任务。确定继续吗？
        </p>
        <DialogFooter className="mt-4">
          <Button variant="default" size="sm" onClick={onClose} disabled={isPending}>
            {t.common.cancel}
          </Button>
          <Button variant="danger" size="sm" onClick={onConfirm} disabled={isPending}>
            {isPending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : null}
            {t.service.stopAll}
          </Button>
        </DialogFooter>
      </div>
    </div>
  )
}
