import { useEffect, useRef, useState } from 'react'
import { apiLongPoll } from '@/lib/api-client'

interface ExtensionRunLogResponse {
  lines: string[]
  next_pos: number
  has_more: boolean
}

const RUNNING_HAS_MORE_DELAY_MS = 400
const RUNNING_IDLE_DELAY_MS = 1000
const INITIAL_ERROR_BACKOFF_MS = 1000
const MAX_ERROR_BACKOFF_MS = 10000
const MAX_IDLE_CONSECUTIVE_ERRORS = 3

function sleepAbortable(ms: number, signal: AbortSignal): Promise<void> {
  if (signal.aborted) return Promise.resolve()
  return new Promise((resolve) => {
    const onAbort = () => {
      clearTimeout(timer)
      resolve()
    }
    const timer = setTimeout(() => {
      signal.removeEventListener('abort', onAbort)
      resolve()
    }, ms)
    signal.addEventListener('abort', onAbort, { once: true })
  })
}

/**
 * 增量拉取扩展运行日志的统一 Hook（E-05-01）。
 * 追踪 next_pos 游标并追加 lines，使用 apiLongPoll + AbortController 消除每次全量重传；
 * 对 has_more=true 增加节流防死循环，并对瞬时网络/503 错误执行指数退避重试。
 */
export function useExtensionRunLog(runId: string | null, isRunning: boolean) {
  const [lines, setLines] = useState<string[]>([])
  const [isLoading, setIsLoading] = useState(false)
  const [hasMore, setHasMore] = useState(false)
  const [reloadTick, setReloadTick] = useState(0)
  const cursorRef = useRef(0)

  const reset = () => {
    setLines([])
    setHasMore(false)
    cursorRef.current = 0
    setReloadTick((t) => t + 1)
  }

  useEffect(() => {
    setLines([])
    setHasMore(false)
    cursorRef.current = 0
    if (!runId) {
      setIsLoading(false)
      return
    }

    const controller = new AbortController()
    let active = true
    setIsLoading(true)

    const loop = async () => {
      let consecutiveErrors = 0
      while (active && !controller.signal.aborted) {
        try {
          const prevCursor = cursorRef.current
          const resp = await apiLongPoll<ExtensionRunLogResponse>(
            `/api/extensions/runs/${encodeURIComponent(runId)}/logs`,
            { since_pos: prevCursor, wait: isRunning ? 'true' : 'false' },
            controller.signal,
          )
          if (!active || controller.signal.aborted) break

          consecutiveErrors = 0
          setIsLoading(false)

          const newLines = Array.isArray(resp.lines) ? resp.lines : []
          const advanced = typeof resp.next_pos === 'number' && resp.next_pos > prevCursor
          if (newLines.length > 0) {
            const isInitial = prevCursor === 0
            setLines((prev) => (isInitial ? newLines : [...prev, ...newLines]))
          }
          if (advanced) {
            cursorRef.current = resp.next_pos
          }

          const respHasMore = !!resp.has_more
          setHasMore(respHasMore)

          if (!isRunning) {
            // 非运行态仅在游标确实推进且服务端声明还有更多数据时继续拉取，防止无进展空转
            if (!respHasMore || !advanced) {
              break
            }
            await sleepAbortable(100, controller.signal)
            continue
          }

          // 运行态：无论 has_more 真假均节流，避免后端因 run 活跃持续返回 has_more=true 触发无延迟死循环
          const delayMs = respHasMore ? RUNNING_HAS_MORE_DELAY_MS : RUNNING_IDLE_DELAY_MS
          await sleepAbortable(delayMs, controller.signal)
        } catch {
          if (!active || controller.signal.aborted) break
          setIsLoading(false)
          consecutiveErrors += 1
          if (!isRunning && consecutiveErrors >= MAX_IDLE_CONSECUTIVE_ERRORS) {
            break
          }
          const backoffMs = Math.min(
            INITIAL_ERROR_BACKOFF_MS * 2 ** (consecutiveErrors - 1),
            MAX_ERROR_BACKOFF_MS,
          )
          await sleepAbortable(backoffMs, controller.signal)
        }
      }
    }

    void loop()
    return () => {
      active = false
      controller.abort()
    }
  }, [runId, isRunning, reloadTick])

  return { data: { lines, next_pos: cursorRef.current, has_more: hasMore }, isLoading, reset }
}
