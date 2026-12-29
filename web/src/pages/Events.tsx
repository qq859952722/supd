// REQ-U-008: 事件流页面
// 实时事件流（长轮询）+ 14种事件类型分类筛选

import { useState, useEffect, useRef } from 'react'
import { apiLongPoll, ApiException } from '@/lib/api-client'
import { EventCard, type EventItem } from '@/components/event/EventCard'
import { EventTypeFilter } from '@/components/event/EventTypeFilter'
import { Button } from '@/components/ui/Button'
import { Input } from '@/components/ui/Input'
import { Skeleton } from '@/components/ui/Skeleton'
import { t } from '@/lib/i18n'
import { Radio, Pause, Play, RefreshCw, AlertTriangle } from 'lucide-react'

interface ApiEventData {
  time: string
  type: string
  payload: Record<string, unknown>
}

interface ApiEventsResponse {
  data: ApiEventData[]
  next_since: string
  has_more: boolean
}

let eventCounter = 0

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

function apiEventToEventItem(e: ApiEventData): EventItem {
  return {
    id: `evt-${++eventCounter}-${e.time}`,
    type: e.type,
    timestamp: e.time,
    payload: e.payload,
  }
}

export default function EventsPage() {
  const [events, setEvents] = useState<EventItem[]>([])
  const [selectedTypes, setSelectedTypes] = useState<Set<string>>(new Set())
  const [isStreaming, setIsStreaming] = useState(true)
  const [hasReceivedFirstBatch, setHasReceivedFirstBatch] = useState(false)
  const hasReceivedFirstBatchRef = useRef(false)
  const [retryTick, setRetryTick] = useState(0)
  const [since, setSince] = useState('')
  const [connectionError, setConnectionError] = useState(false)
  // F-02-001: 503 SERVICE_BUSY 友好提示状态
  const [serviceBusy, setServiceBusy] = useState(false)

  const sinceRef = useRef<string | undefined>(since)
  sinceRef.current = since

  // E-EXP-002 / G-03-002 / E-EX-01 修复：
  // 1) 未收到首批成功响应前始终使用 wait=0（含首包失败后的自动/手动重试），收到首批后再切入 30s 长轮询；
  // 2) 由 effect 级 AbortController + sleepAbortable + retryTick 统一管理连接与退避休眠，
  //    休眠期或请求挂起期点击「立即重试」均干净中止旧循环并立即启动新循环，杜绝假死。
  useEffect(() => {
    if (!isStreaming) return
    const controller = new AbortController()
    let cancelled = false

    const loop = async () => {
      while (!cancelled && !controller.signal.aborted) {
        if (document.visibilityState === 'hidden') {
          await sleepAbortable(1_000, controller.signal)
          continue
        }
        try {
          // G-03-1 修复：后端 /api/events 不解析 types 参数，移除死参数并将 limit 提至 200（与 EventRingBuffer 容量对齐），避免客户端过滤被稀释
          const params: Record<string, string | number | boolean | undefined> = {
            wait: hasReceivedFirstBatchRef.current ? 30 : 0,
            limit: 200,
          }
          if (sinceRef.current) {
            params.since = sinceRef.current
          }

          const resp = await apiLongPoll<ApiEventsResponse>(
            '/api/events',
            params,
            controller.signal,
          )
          if (cancelled || controller.signal.aborted) break

          hasReceivedFirstBatchRef.current = true
          setHasReceivedFirstBatch(true)
          setConnectionError(false)
          setServiceBusy(false)
          if (resp.data && resp.data.length > 0) {
            const items = resp.data.map(apiEventToEventItem)
            // E-08-001 修复：合并事件时按 time+type+payload 去重，避免重连产生重复条目
            setEvents((prev) => {
              const seen = new Set(prev.map((e) => `${e.timestamp}|${e.type}|${JSON.stringify(e.payload)}`))
              const fresh = items.filter((e) => {
                const k = `${e.timestamp}|${e.type}|${JSON.stringify(e.payload)}`
                if (seen.has(k)) return false
                seen.add(k)
                return true
              })
              return fresh.length > 0 ? [...fresh, ...prev].slice(0, 200) : prev
            })
          }
          if (resp.next_since) {
            sinceRef.current = resp.next_since
            setSince(resp.next_since)
          }
        } catch (err) {
          if (cancelled || controller.signal.aborted) break
          const isServiceBusy = err instanceof ApiException && (err.code === 'SERVICE_BUSY' || err.status === 503)
          if (isServiceBusy) {
            setServiceBusy(true)
            setConnectionError(false)
          } else {
            setConnectionError(true)
            setServiceBusy(false)
          }
          await sleepAbortable(5_000, controller.signal)
        }
      }
    }

    void loop()

    return () => {
      cancelled = true
      controller.abort()
    }
  }, [isStreaming, retryTick])

  function toggleStreaming() {
    setIsStreaming((prev) => !prev)
  }

  const [keyword, setKeyword] = useState('')
  const [category, setCategory] = useState<'all' | 'service' | 'extension' | 'system' | 'error'>('all')
  const [timeRangeMin, setTimeRangeMin] = useState<number>(0)

  const filteredEvents = events.filter((e) => {
    if (selectedTypes.size > 0 && !selectedTypes.has(e.type)) return false
    if (category === 'service' && !e.type.startsWith('service_')) return false
    if (category === 'extension' && !e.type.startsWith('extension_')) return false
    if (category === 'system' && !e.type.startsWith('system_') && !e.type.startsWith('config_') && !e.type.startsWith('supd_')) return false
    if (category === 'error' && !e.type.includes('failed') && !e.type.includes('warning') && !e.type.includes('error')) return false
    if (timeRangeMin > 0) {
      const ts = new Date(e.timestamp).getTime()
      if (Number.isFinite(ts) && Date.now() - ts > timeRangeMin * 60_000) return false
    }
    if (keyword.trim()) {
      const q = keyword.trim().toLowerCase()
      const hay = `${e.type} ${JSON.stringify(e.payload ?? {})}`.toLowerCase()
      if (!hay.includes(q)) return false
    }
    return true
  })

  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between">
        <h1 className="text-xl font-semibold text-[var(--color-text-primary)]">{t.events.title}</h1>
        <div className="flex items-center gap-2">
          <Button variant="default" size="sm" onClick={toggleStreaming}>
            {isStreaming ? <Pause className="h-4 w-4" /> : <Play className="h-4 w-4" />}
            {isStreaming ? t.events.pause : t.events.resume}
          </Button>
          <Button variant="default" size="sm" onClick={() => { setEvents([]); sinceRef.current = ''; setSince('') }}>
            <RefreshCw className="h-4 w-4" />
            {t.events.clear}
          </Button>
        </div>
      </div>

      {/* 事件类型筛选（E-09-02：大类快捷筛选 + 时间范围 + 关键字搜索） */}
      <div className="flex flex-wrap items-center gap-2">
        {([
          { id: 'all', label: '全部' },
          { id: 'service', label: '服务' },
          { id: 'extension', label: '扩展' },
          { id: 'system', label: '系统' },
          { id: 'error', label: '错误/告警' },
        ] as const).map((c) => (
          <Button
            key={c.id}
            size="sm"
            variant={category === c.id ? 'primary' : 'default'}
            onClick={() => setCategory(c.id)}
          >
            {c.label}
          </Button>
        ))}
        <select
          value={timeRangeMin}
          onChange={(e) => setTimeRangeMin(Number(e.target.value))}
          className="h-8 rounded-md border border-[var(--color-border-secondary)] bg-[var(--color-surface-secondary)] px-2 text-xs text-[var(--color-text-primary)]"
          aria-label="时间范围"
        >
          <option value={0}>全部时间</option>
          <option value={5}>近 5 分钟</option>
          <option value={30}>近 30 分钟</option>
          <option value={60}>近 1 小时</option>
          <option value={1440}>近 24 小时</option>
        </select>
        <Input
          value={keyword}
          onChange={(e) => setKeyword(e.target.value)}
          placeholder="搜索事件关键字…"
          className="h-8 w-56 text-xs"
        />
      </div>
      <EventTypeFilter selected={selectedTypes} onChange={setSelectedTypes} />

      {/* 实时状态指示 */}
      {isStreaming && !connectionError && !serviceBusy && (
        <div className="flex items-center gap-1.5 text-xs text-[var(--color-text-tertiary)]">
          <span className="relative flex h-2 w-2">
            <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-[var(--color-brand-primary)] opacity-75" />
            <span className="relative inline-flex h-2 w-2 rounded-full bg-[var(--color-brand-primary)]" />
          </span>
          {t.events.live}
        </div>
      )}
      {isStreaming && connectionError && (
        <div className="flex items-center gap-1.5 text-xs text-[var(--color-text-warning)]">
          <AlertTriangle className="h-3.5 w-3.5" />
          连接中断，5 秒后自动重试...
        </div>
      )}
      {isStreaming && serviceBusy && (
        <div className="flex items-center gap-1.5 text-xs text-[var(--color-text-warning)]">
          <AlertTriangle className="h-3.5 w-3.5" />
          服务正忙，请稍后重试，5 秒后自动重试...
        </div>
      )}

      {/* 事件流列表 */}
      <div className="space-y-2">
        {!hasReceivedFirstBatch && (connectionError || serviceBusy) ? (
          <div className="flex flex-col items-center justify-center gap-3 py-12 text-sm text-[var(--color-text-secondary)]">
            <AlertTriangle className="h-8 w-8 text-[var(--color-text-warning)]" />
            <p>{serviceBusy ? '服务正忙，请稍后重试' : '事件流加载失败，请检查网络连接'}</p>
            <Button
              variant="default"
              size="sm"
              onClick={() => {
                setConnectionError(false)
                setServiceBusy(false)
                setIsStreaming(true)
                setRetryTick((n) => n + 1)
              }}
            >
              <RefreshCw className="h-3.5 w-3.5 mr-1" />
              立即重试
            </Button>
          </div>
        ) : !hasReceivedFirstBatch && isStreaming ? (
          <div className="space-y-2">
            <Skeleton className="h-14 w-full" />
            <Skeleton className="h-14 w-full" />
            <Skeleton className="h-14 w-full" />
          </div>
        ) : filteredEvents.length === 0 ? (
          <div className="flex flex-col items-center justify-center py-12 text-sm text-[var(--color-text-secondary)]">
            <Radio className="h-8 w-8 mb-2 text-[var(--color-text-tertiary)]" />
            <p>{t.events.empty}</p>
          </div>
        ) : (
          filteredEvents.map((event) => (
            <EventCard key={event.id} event={event} />
          ))
        )}
      </div>
    </div>
  )
}
