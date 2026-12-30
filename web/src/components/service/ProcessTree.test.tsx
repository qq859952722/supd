// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, cleanup, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router'

const { mockToast, mockApiGet, mockApiPost } = vi.hoisted(() => ({
  mockToast: {
    error: vi.fn(),
    success: vi.fn(),
    warning: vi.fn(),
    info: vi.fn(),
  },
  mockApiGet: vi.fn(),
  mockApiPost: vi.fn(),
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

import { ProcessTree } from '@/components/service/ProcessTree'

function renderProcessTree() {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <MemoryRouter>
      <QueryClientProvider client={qc}>
        <ProcessTree serviceName="worker-svc" />
      </QueryClientProvider>
    </MemoryRouter>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  mockApiGet.mockResolvedValue({
    processes: [],
    escaped_orphans: [
      {
        pid: 4321,
        start_time_ticks: 987654,
        command: 'python3 worker.py',
        child_count: 1,
        memory_mb: 128.5,
      },
    ],
  })
  mockApiPost.mockResolvedValue({ status: 'ok' })
})

afterEach(() => {
  cleanup()
})

describe('Batch Y4.3 — E-09-04: ProcessTree 终止脱管进程改用 <Dialog>', () => {
  it('点击「终止」打开 <Dialog>（零 window.confirm），按 Escape 取消，确认后调用 /api/system/orphans/kill', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(true)

    renderProcessTree()
    await screen.findByText(/PID 4321/)

    fireEvent.click(screen.getByRole('button', { name: /终止/ }))

    expect(confirmSpy).not.toHaveBeenCalled()
    const dialog = screen.getByRole('dialog')
    expect(dialog.textContent).toContain('4321')
    expect(dialog.textContent).toContain('python3 worker.py')

    // Escape 关闭不调用 apiPost
    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(mockApiPost).not.toHaveBeenCalled()

    // 重新打开并点击确认
    fireEvent.click(screen.getByRole('button', { name: /终止/ }))
    const dialog2 = screen.getByRole('dialog')
    fireEvent.click(within(dialog2).getByRole('button', { name: /确认终止/ }))

    await waitFor(() => {
      expect(mockApiPost).toHaveBeenCalledWith(
        '/api/system/orphans/kill',
        { targets: [{ pid: 4321, start_time_ticks: 987654 }], force: false },
        true,
      )
    })

    confirmSpy.mockRestore()
  })
})

describe('Batch Y4.4 — E-01-01: ProcessTree 查询失败展示错误态并支持重试', () => {
  it('GET /processes 失败时渲染错误横幅（非暂无数据），点击重试后恢复展示进程列表', async () => {
    mockApiGet.mockRejectedValueOnce(new Error('500 Internal Server Error'))

    renderProcessTree()

    await screen.findByText('加载进程树失败')
    expect(screen.queryByText('暂无数据')).toBeNull()

    mockApiGet.mockResolvedValueOnce({
      processes: [
        {
          pid: 1001,
          ppid: 1,
          user: 'root',
          uid: 0,
          group: 'root',
          gid: 0,
          command: '/usr/bin/python3 worker.py',
          cpu_percent: 2.5,
          memory_mb: 64.0,
          status: 'running',
        },
      ],
      escaped_orphans: [],
    })

    fireEvent.click(screen.getByRole('button', { name: '重试' }))
    await screen.findByText('1001')
    expect(screen.queryByText('加载进程树失败')).toBeNull()
  })
})
