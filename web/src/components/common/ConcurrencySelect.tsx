// REQ-2.2.7: 扩展并发策略单一事实源组件与校验器
// 严格对齐后端 internal/config/extension_validate.go:validateConcurrency（replace | serialize | parallel | debounce:Ns，1 <= N <= 3600）
import { useRef } from 'react'
import { Select } from '@/components/ui/Select'
import { Input } from '@/components/ui/Input'
import { cn } from '@/lib/utils'

export type ConcurrencyMode = 'replace' | 'serialize' | 'parallel' | 'debounce'

export const DEBOUNCE_MIN_SECONDS = 1
export const DEBOUNCE_MAX_SECONDS = 3600
export const DEFAULT_DEBOUNCE_SECONDS = 5

export const CONCURRENCY_MODE_OPTIONS: Array<{ value: ConcurrencyMode; label: string }> = [
  { value: 'replace', label: 'replace — 替换（新任务终止旧任务）' },
  { value: 'serialize', label: 'serialize — 串行排队' },
  { value: 'parallel', label: 'parallel — 并行执行' },
  { value: 'debounce', label: 'debounce — 防抖延迟（自定义秒数）' },
]

export interface ParsedConcurrency {
  mode: ConcurrencyMode
  rawSeconds: string
  validSeconds: number | null
}

/**
 * 解析 concurrency 字符串为受控模式与原始秒数文本。
 * 非法 debounce 值（如 debounce:Ns / debounce:0s / debounce:s）不静默回退为 5，
 * 而是保留 rawSeconds 与 validSeconds: null 交由校验器直接暴露错误。
 */
export function parseConcurrency(value?: string): ParsedConcurrency {
  if (!value || value === 'replace') {
    return {
      mode: 'replace',
      rawSeconds: String(DEFAULT_DEBOUNCE_SECONDS),
      validSeconds: DEFAULT_DEBOUNCE_SECONDS,
    }
  }
  if (value === 'serialize' || value === 'parallel') {
    return {
      mode: value,
      rawSeconds: String(DEFAULT_DEBOUNCE_SECONDS),
      validSeconds: DEFAULT_DEBOUNCE_SECONDS,
    }
  }
  if (value.startsWith('debounce:')) {
    const body = value.slice('debounce:'.length)
    const hasSuffixS = body.endsWith('s')
    const rawSeconds = hasSuffixS ? body.slice(0, -1) : body
    let validSeconds: number | null = null
    if (hasSuffixS && /^[1-9]\d*$/.test(rawSeconds)) {
      const num = Number(rawSeconds)
      if (Number.isInteger(num) && num >= DEBOUNCE_MIN_SECONDS && num <= DEBOUNCE_MAX_SECONDS) {
        validSeconds = num
      }
    }
    return {
      mode: 'debounce',
      rawSeconds,
      validSeconds,
    }
  }
  return {
    mode: 'replace',
    rawSeconds: String(DEFAULT_DEBOUNCE_SECONDS),
    validSeconds: null,
  }
}

/**
 * 校验扩展并发策略，返回 null 表示合法，否则返回中文错误提示。
 * 空值/undefined 允许（省略时后端默认 replace）。
 */
export function validateConcurrency(value?: string): string | null {
  if (!value || value === 'replace' || value === 'serialize' || value === 'parallel') {
    return null
  }
  if (value.startsWith('debounce:')) {
    const match = value.match(/^debounce:([1-9]\d*)s$/)
    if (match) {
      const n = Number(match[1])
      if (Number.isInteger(n) && n >= DEBOUNCE_MIN_SECONDS && n <= DEBOUNCE_MAX_SECONDS) {
        return null
      }
    }
    return '防抖秒数必须为 1–3600 之间的正整数'
  }
  return `无效的并发策略：${value}（仅支持 replace、serialize、parallel 或 debounce:Ns）`
}

interface ConcurrencySelectProps {
  value: string
  onChange: (nextValue: string) => void
  error?: string | null
  className?: string
  compact?: boolean
  disabled?: boolean
}

export function ConcurrencySelect({
  value,
  onChange,
  error,
  className,
  compact = false,
  disabled = false,
}: ConcurrencySelectProps) {
  const parsed = parseConcurrency(value)
  const lastValidSecondsRef = useRef<number>(
    parsed.mode === 'debounce' && parsed.validSeconds !== null
      ? parsed.validSeconds
      : DEFAULT_DEBOUNCE_SECONDS,
  )
  if (parsed.mode === 'debounce' && parsed.validSeconds !== null) {
    lastValidSecondsRef.current = parsed.validSeconds
  }

  const effectiveError = error ?? validateConcurrency(value)

  return (
    <div className={cn('w-full', className)}>
      <Select
        className="w-full"
        aria-label="并发策略"
        placeholder=""
        options={CONCURRENCY_MODE_OPTIONS}
        value={parsed.mode}
        disabled={disabled}
        onChange={(e) => {
          const nextMode = e.target.value as ConcurrencyMode
          if (nextMode === 'debounce') {
            onChange(`debounce:${lastValidSecondsRef.current}s`)
          } else if (nextMode) {
            onChange(nextMode)
          }
        }}
      />
      {parsed.mode === 'debounce' && (
        compact ? (
          <div className="mt-1.5 flex items-center gap-2">
            <span className="text-xs text-[var(--color-text-tertiary)]">防抖秒数</span>
            <Input
              type="number"
              aria-label="防抖秒数"
              min={DEBOUNCE_MIN_SECONDS}
              max={DEBOUNCE_MAX_SECONDS}
              step={1}
              disabled={disabled}
              value={parsed.rawSeconds}
              onChange={(e) => {
                const raw = e.target.value.trim()
                onChange(`debounce:${raw}s`)
              }}
              placeholder={String(DEFAULT_DEBOUNCE_SECONDS)}
              className="h-7 w-24 text-xs"
            />
            <span className="text-xs text-[var(--color-text-tertiary)]">秒</span>
          </div>
        ) : (
          <Input
            type="number"
            aria-label="防抖秒数"
            min={DEBOUNCE_MIN_SECONDS}
            max={DEBOUNCE_MAX_SECONDS}
            step={1}
            disabled={disabled}
            value={parsed.rawSeconds}
            onChange={(e) => {
              const raw = e.target.value.trim()
              onChange(`debounce:${raw}s`)
            }}
            placeholder={String(DEFAULT_DEBOUNCE_SECONDS)}
            className="mt-2"
          />
        )
      )}
      {effectiveError ? (
        <p className="mt-1 text-xs text-[var(--color-text-error)]">{effectiveError}</p>
      ) : parsed.mode === 'debounce' ? (
        <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">
          防抖秒数 N（1-3600），实际值：{value}
        </p>
      ) : null}
    </div>
  )
}
