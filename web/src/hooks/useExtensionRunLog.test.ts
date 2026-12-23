// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { renderHook, act } from '@testing-library/react'
import { useExtensionRunLog } from './useExtensionRunLog'
import * as apiClient from '@/lib/api-client'

vi.mock('@/lib/api-client', () => ({
  apiLongPoll: vi.fn(),
}))

const mockApiLongPoll = vi.mocked(apiClient.apiLongPoll)

describe('useExtensionRunLog (E-05-01)', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    mockApiLongPoll.mockReset()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('throttles polling when isRunning=true and has_more=true instead of tight-looping', async () => {
    let callCount = 0
    mockApiLongPoll.mockImplementation(async () => {
      callCount += 1
      return {
        lines: [`line-${callCount}`],
        next_pos: callCount * 10,
        has_more: true,
      }
    })

    const { result, unmount } = renderHook(() => useExtensionRunLog('run-1', true))

    // 首次请求完成
    await act(async () => {
      await Promise.resolve()
    })
    expect(mockApiLongPoll).toHaveBeenCalledTimes(1)
    expect(result.current.data.lines).toEqual(['line-1'])

    // 推进 1000ms（400ms 节流间隔下最多再触发 2 次，绝不会无延迟狂刷数百次）
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1000)
    })
    expect(mockApiLongPoll.mock.calls.length).toBeGreaterThanOrEqual(2)
    expect(mockApiLongPoll.mock.calls.length).toBeLessThanOrEqual(4)
    expect(result.current.data.lines.length).toBe(mockApiLongPoll.mock.calls.length)

    unmount()
    const callsAfterUnmount = mockApiLongPoll.mock.calls.length
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3000)
    })
    expect(mockApiLongPoll).toHaveBeenCalledTimes(callsAfterUnmount)
  })

  it('retries with backoff after transient errors while running', async () => {
    mockApiLongPoll
      .mockRejectedValueOnce(new Error('503 SERVICE_BUSY'))
      .mockResolvedValueOnce({
        lines: ['recovered-line'],
        next_pos: 14,
        has_more: false,
      })

    const { result, unmount } = renderHook(() => useExtensionRunLog('run-2', true))

    // 首次请求失败
    await act(async () => {
      await Promise.resolve()
    })
    expect(mockApiLongPoll).toHaveBeenCalledTimes(1)
    expect(result.current.data.lines).toEqual([])

    // 推进 1000ms 触发退避重试并恢复日志
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1100)
    })
    expect(mockApiLongPoll.mock.calls.length).toBeGreaterThanOrEqual(2)
    expect(result.current.data.lines).toEqual(['recovered-line'])

    unmount()
  })
})
