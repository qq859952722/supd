// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, cleanup, act } from '@testing-library/react'

const mockApiLongPoll = vi.fn()

vi.mock('@/lib/api-client', async () => {
  const actual = await vi.importActual<typeof import('@/lib/api-client')>('@/lib/api-client')
  return {
    ...actual,
    apiLongPoll: (...args: unknown[]) => mockApiLongPoll(...args),
  }
})

import { ApiException } from '@/lib/api-client'
import EventsPage from '@/pages/Events'

function makeDeferred<T>() {
  let resolve!: (v: T) => void
  let reject!: (e: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

async function flushMicrotasks(rounds = 4) {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve()
  }
}

beforeEach(() => {
  vi.useFakeTimers()
  mockApiLongPoll.mockReset()
})

afterEach(() => {
  cleanup()
  vi.useRealTimers()
})

describe('E-EX-01: EventsPage 长轮询重试与生命周期控制流', () => {
  it('休眠期点击「立即重试」无需等待 5s 立即发起 wait=0 请求并渲染事件', async () => {
    const thirdPending = makeDeferred<unknown>()
    mockApiLongPoll
      .mockRejectedValueOnce(new ApiException(503, { code: 'SERVICE_BUSY', message: 'too many polls' }))
      .mockResolvedValueOnce({
        data: [
          {
            time: '2026-12-30T00:00:01Z',
            type: 'service_state',
            payload: { service: 'nginx', to: 'ready' },
          },
        ],
        next_since: '2026-12-30T00:00:01Z',
        has_more: false,
      })
      .mockImplementationOnce(() => thirdPending.promise)

    render(<EventsPage />)
    await act(async () => {
      await flushMicrotasks()
    })

    // 第 1 次请求为 wait=0 并失败进入 5s 休眠
    expect(mockApiLongPoll).toHaveBeenCalledTimes(1)
    expect(mockApiLongPoll.mock.calls[0][1]).toMatchObject({ wait: 0, limit: 200 })

    // 未推进 5s 定时器，直接点击「立即重试」
    const retryBtn = screen.getByRole('button', { name: /立即重试/ })
    await act(async () => {
      fireEvent.click(retryBtn)
      await flushMicrotasks()
    })

    // 必须立即发起第 2 次 wait=0 请求并成功渲染事件，随后切入第 3 次 wait=30 长轮询
    expect(mockApiLongPoll).toHaveBeenCalledTimes(3)
    expect(mockApiLongPoll.mock.calls[1][1]).toMatchObject({ wait: 0, limit: 200 })
    expect(mockApiLongPoll.mock.calls[2][1]).toMatchObject({
      wait: 30,
      limit: 200,
      since: '2026-12-30T00:00:01Z',
    })
    expect(screen.getByText(/nginx/)).toBeTruthy()
  })

  it('请求挂起期点击「立即重试」中止旧请求且不杀死轮询循环，立即发起新一轮 wait=0 请求并恢复', async () => {
    const secondPending = makeDeferred<unknown>()
    const fourthPending = makeDeferred<unknown>()
    let secondSignal: AbortSignal | undefined

    mockApiLongPoll
      .mockRejectedValueOnce(new Error('network error'))
      .mockImplementationOnce((_path: string, _params: unknown, signal?: AbortSignal) => {
        secondSignal = signal
        signal?.addEventListener(
          'abort',
          () => {
            secondPending.reject(Object.assign(new Error('Aborted'), { name: 'AbortError' }))
          },
          { once: true },
        )
        return secondPending.promise
      })
      .mockResolvedValueOnce({
        data: [
          {
            time: '2026-12-30T00:00:02Z',
            type: 'service_state',
            payload: { service: 'redis', to: 'ready' },
          },
        ],
        next_since: '2026-12-30T00:00:02Z',
        has_more: false,
      })
      .mockImplementationOnce(() => fourthPending.promise)

    render(<EventsPage />)
    await act(async () => {
      await flushMicrotasks()
    })
    expect(mockApiLongPoll).toHaveBeenCalledTimes(1)

    // 推进 5s 触发自动重试，此时第 2 次请求正挂起在途，顶部错误态与「立即重试」按钮仍可见
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000)
      await flushMicrotasks()
    })
    expect(mockApiLongPoll).toHaveBeenCalledTimes(2)
    expect(secondSignal?.aborted).toBe(false)

    // 请求挂起期点击「立即重试」
    const retryBtn = screen.getByRole('button', { name: /立即重试/ })
    await act(async () => {
      fireEvent.click(retryBtn)
      await flushMicrotasks()
    })

    // 旧请求被 abort，且新循环立刻发起第 3 次 wait=0 请求并渲染事件，然后继续第 4 次 wait=30 长轮询
    expect(secondSignal?.aborted).toBe(true)
    expect(mockApiLongPoll).toHaveBeenCalledTimes(4)
    expect(mockApiLongPoll.mock.calls[2][1]).toMatchObject({ wait: 0, limit: 200 })
    expect(mockApiLongPoll.mock.calls[3][1]).toMatchObject({
      wait: 30,
      limit: 200,
      since: '2026-12-30T00:00:02Z',
    })
    expect(screen.getByText(/redis/)).toBeTruthy()
  })

  it('首包 wait=0 失败后自动重试仍发送 wait=0（不退化为 wait=30）', async () => {
    const secondPending = makeDeferred<unknown>()
    mockApiLongPoll
      .mockRejectedValueOnce(new Error('network error'))
      .mockImplementationOnce(() => secondPending.promise)

    render(<EventsPage />)
    await act(async () => {
      await flushMicrotasks()
    })
    expect(mockApiLongPoll).toHaveBeenCalledTimes(1)
    expect(mockApiLongPoll.mock.calls[0][1]).toMatchObject({ wait: 0 })

    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000)
      await flushMicrotasks()
    })
    expect(mockApiLongPoll).toHaveBeenCalledTimes(2)
    expect(mockApiLongPoll.mock.calls[1][1]).toMatchObject({ wait: 0, limit: 200 })
  })

  it('卸载组件时中止在途请求与休眠定时器，无残留调用', async () => {
    let firstSignal: AbortSignal | undefined
    const pending = makeDeferred<unknown>()
    mockApiLongPoll.mockImplementationOnce((_path: string, _params: unknown, signal?: AbortSignal) => {
      firstSignal = signal
      return pending.promise
    })

    const { unmount } = render(<EventsPage />)
    await act(async () => {
      await flushMicrotasks()
    })
    expect(mockApiLongPoll).toHaveBeenCalledTimes(1)
    expect(firstSignal?.aborted).toBe(false)

    unmount()
    expect(firstSignal?.aborted).toBe(true)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000)
      await flushMicrotasks()
    })
    expect(mockApiLongPoll).toHaveBeenCalledTimes(1)
  })

  it('首包失败后点击「暂停」再点「立即重试」，应恢复流式并立即发起 wait=0 请求而非误显暂无事件', async () => {
    const thirdPending = makeDeferred<unknown>()
    mockApiLongPoll
      .mockRejectedValueOnce(new Error('network error'))
      .mockResolvedValueOnce({
        data: [
          {
            time: '2026-12-30T00:00:03Z',
            type: 'service_state',
            payload: { service: 'postgres', to: 'ready' },
          },
        ],
        next_since: '2026-12-30T00:00:03Z',
        has_more: false,
      })
      .mockImplementationOnce(() => thirdPending.promise)

    render(<EventsPage />)
    await act(async () => {
      await flushMicrotasks()
    })
    expect(mockApiLongPoll).toHaveBeenCalledTimes(1)

    // 先点击顶部「暂停」
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /暂停/ }))
      await flushMicrotasks()
    })
    expect(screen.getByRole('button', { name: /继续/ })).toBeTruthy()

    // 再点击错误卡片上的「立即重试」：必须恢复流式并立即发 wait=0 请求并渲染事件
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /立即重试/ }))
      await flushMicrotasks()
    })

    expect(mockApiLongPoll).toHaveBeenCalledTimes(3)
    expect(mockApiLongPoll.mock.calls[1][1]).toMatchObject({ wait: 0, limit: 200 })
    expect(mockApiLongPoll.mock.calls[2][1]).toMatchObject({
      wait: 30,
      limit: 200,
      since: '2026-12-30T00:00:03Z',
    })
    expect(screen.getByText(/postgres/)).toBeTruthy()
    expect(screen.getByRole('button', { name: /暂停/ })).toBeTruthy()
  })
})
