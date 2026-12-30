// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, cleanup, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router'

const { mockApiGet, mockApiPost, mockToast } = vi.hoisted(() => ({
  mockApiGet: vi.fn(),
  mockApiPost: vi.fn(),
  mockToast: { error: vi.fn(), success: vi.fn(), warning: vi.fn(), info: vi.fn() },
}))

vi.mock('@/components/ui/Toast', () => ({
  toast: mockToast,
}))

vi.mock('@/lib/api-client', async () => {
  const actual = await vi.importActual<typeof import('@/lib/api-client')>('@/lib/api-client')
  return {
    ...actual,
    apiGet: (...args: unknown[]) => mockApiGet(...args),
    apiPost: (...args: unknown[]) => mockApiPost(...args),
  }
})

import CronTasksPage from '@/pages/CronTasks'

beforeEach(() => {
  vi.clearAllMocks()
})

afterEach(() => {
  cleanup()
})

describe('Batch Y4.4 — E-01-01: CronRunLogDialog 日志加载失败展示错误态并支持重试', () => {
  it('GET /api/extensions/runs/{id}/logs 失败时展示「加载运行日志失败」与重试按钮（非暂无日志），重试后恢复日志内容', async () => {
    let failLogs = true
    mockApiGet.mockImplementation((path: string) => {
      if (path === '/api/cron') {
        return Promise.resolve([
          {
            extension_name: 'nightly-backup',
            action_id: 'backup',
            schedule: '0 2 * * *',
            next_run: '2026-12-31T02:00:00Z',
          },
        ])
      }
      if (path === '/api/extensions') {
        return Promise.resolve([
          { name: 'nightly-backup', enabled: true, last_status: 'success' },
        ])
      }
      if (path === '/api/cron/history') {
        return Promise.resolve([
          {
            run_id: 'run-12345678',
            extension_name: 'nightly-backup',
            action_id: 'backup',
            state: 'success',
            exit_code: 0,
            started_at: '2026-12-30T02:00:00Z',
            finished_at: '2026-12-30T02:00:05Z',
            result_msg: 'ok',
          },
        ])
      }
      if (path === '/api/extensions/runs/run-12345678/logs') {
        if (failLogs) return Promise.reject(new Error('500 log store error'))
        return Promise.resolve({ lines: ['backup finished cleanly'], next_pos: 1, has_more: false })
      }
      return Promise.resolve([])
    })

    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    })

    render(
      <MemoryRouter>
        <QueryClientProvider client={qc}>
          <CronTasksPage />
        </QueryClientProvider>
      </MemoryRouter>,
    )

    // 展开历史并打开日志弹窗
    const expandBtn = await screen.findByTitle('展开历史')
    fireEvent.click(expandBtn)
    const logBtn = await screen.findByRole('button', { name: /日志/ })
    fireEvent.click(logBtn)

    const dialog = await screen.findByRole('dialog', { name: '运行日志' })
    await within(dialog).findByText('加载运行日志失败')
    expect(within(dialog).queryByText('暂无日志')).toBeNull()

    // 点击重试恢复
    failLogs = false
    fireEvent.click(within(dialog).getByRole('button', { name: '重试' }))
    await within(dialog).findByText('backup finished cleanly')
    expect(within(dialog).queryByText('加载运行日志失败')).toBeNull()
  })
})
