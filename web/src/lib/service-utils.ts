// I-03-1：统一抽取服务状态样式映射与运行时长格式化，消除多组件重复定义
import type { ServiceState } from '@/types/service'

export type ServiceBadgeVariant = 'default' | 'info' | 'success' | 'warning' | 'danger'

export const stateVariantMap: Record<ServiceState, ServiceBadgeVariant> = {
  pending: 'warning',
  starting: 'warning',
  up: 'success',
  ready: 'success',
  stopping: 'default',
  down: 'default',
  failed: 'danger',
}

export function formatUptime(seconds: number | null | undefined): string {
  if (seconds == null || !Number.isFinite(seconds) || seconds < 0) return '-'
  if (seconds < 60) return `${Math.floor(seconds)}秒`
  const mins = Math.floor(seconds / 60)
  if (mins < 60) return `${mins}分钟`
  const hours = Math.floor(mins / 60)
  const remMins = mins % 60
  if (hours < 24) return remMins > 0 ? `${hours}小时 ${remMins}分钟` : `${hours}小时`
  const days = Math.floor(hours / 24)
  const remHours = hours % 24
  return remHours > 0 ? `${days}天 ${remHours}小时` : `${days}天`
}
