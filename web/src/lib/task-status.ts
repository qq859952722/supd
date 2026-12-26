export type TaskStatusKey = 'pending' | 'running' | 'success' | 'failed' | 'timeout' | 'canceled' | 'killed'

export interface TaskStatusMeta {
  label: string
  variant: 'default' | 'info' | 'success' | 'danger' | 'warning'
  icon: 'clock' | 'loader' | 'check' | 'x' | 'timer' | 'ban' | 'zap'
  textClass: string
}

export const TASK_STATUS_META: Record<TaskStatusKey, TaskStatusMeta> = {
  pending: { label: '等待中', variant: 'default', icon: 'clock', textClass: 'text-[var(--color-text-tertiary)]' },
  running: { label: '运行中', variant: 'info', icon: 'loader', textClass: 'text-[var(--color-brand-primary)]' },
  success: { label: '成功', variant: 'success', icon: 'check', textClass: 'text-[var(--color-text-success)]' },
  failed: { label: '失败', variant: 'danger', icon: 'x', textClass: 'text-[var(--color-text-error)]' },
  timeout: { label: '超时', variant: 'warning', icon: 'timer', textClass: 'text-[var(--color-text-warning)]' },
  canceled: { label: '已取消', variant: 'default', icon: 'ban', textClass: 'text-[var(--color-text-tertiary)]' },
  killed: { label: '已强杀', variant: 'warning', icon: 'zap', textClass: 'text-[var(--color-text-warning)]' },
}

export function getTaskStatusMeta(state: string): TaskStatusMeta {
  return TASK_STATUS_META[state as TaskStatusKey] ?? {
    label: state,
    variant: 'default',
    icon: 'clock',
    textClass: 'text-[var(--color-text-tertiary)]',
  }
}
