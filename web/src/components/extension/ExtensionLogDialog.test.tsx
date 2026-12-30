// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, cleanup, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router'

const hoisted = vi.hoisted(() => ({
  toastError: vi.fn(),
  toastSuccess: vi.fn(),
  apiGet: vi.fn(),
  apiDelete: vi.fn(),
  resetRunLogs: vi.fn(),
  useExtensionRunLog: vi.fn(),
}))

vi.mock('@/components/ui/Toast', () => ({
  toast: {
    error: (...args: unknown[]) => hoisted.toastError(...args),
    success: (...args: unknown[]) => hoisted.toastSuccess(...args),
  },
}))

vi.mock('@/lib/api-client', async () => {
  const actual = await vi.importActual<typeof import('@/lib/api-client')>('@/lib/api-client')
  return {
    ...actual,
    apiGet: (...args: unknown[]) => hoisted.apiGet(...args),
    apiDelete: (...args: unknown[]) => hoisted.apiDelete(...args),
  }
})

vi.mock('@/hooks/useExtensionRunLog', () => ({
  useExtensionRunLog: (...args: unknown[]) => hoisted.useExtensionRunLog(...args),
}))

import { ExtensionLogDialog } from '@/components/extension/ExtensionLogDialog'
import { ApiException } from '@/lib/api-client'

const sampleRuns = [
  {
    run_id: 'run-11111111-aaaa',
    extension_name: 'backup',
    action_id: 'nightly',
    state: 'success',
    exit_code: 0,
    progress: 100,
    result_msg: '备份完成',
    result_level: 'success',
    started_at: '2026-12-30T10:00:00Z',
    finished_at: '2026-12-30T10:00:05Z',
    trigger_type: 'on_demand',
  },
  {
    run_id: 'run-22222222-bbbb',
    extension_name: 'backup',
    action_id: 'manual',
    state: 'failed',
    exit_code: 1,
    progress: 50,
    result_msg: '磁盘不足',
    result_level: 'error',
    started_at: 'not-a-date',
    finished_at: '2026-12-30T09:00:05Z',
    trigger_type: 'on_demand',
  },
]

function renderDialog(props?: Partial<React.ComponentProps<typeof ExtensionLogDialog>>) {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  const onClose = props?.onClose ?? vi.fn()
  const utils = render(
    <MemoryRouter>
      <QueryClientProvider client={qc}>
        <ExtensionLogDialog
          extName="backup"
          serviceName="demo-svc"
          showDetailLink
          onClose={onClose}
          {...props}
        />
      </QueryClientProvider>
    </MemoryRouter>,
  )
  return { ...utils, onClose }
}

beforeEach(() => {
  vi.clearAllMocks()
  hoisted.apiGet.mockResolvedValue(sampleRuns)
  hoisted.apiDelete.mockResolvedValue({ deleted: 2 })
  hoisted.useExtensionRunLog.mockReturnValue({
    data: { lines: ['line-1: start', 'line-2: done'], hasMore: false },
    isLoading: false,
    reset: hoisted.resetRunLogs,
  })
})

afterEach(() => {
  cleanup()
})

describe('ExtensionLogDialog 共享扩展运行日志弹窗（J-03-01）', () => {
  it('渲染左侧运行记录、右侧日志内容、无效日期回退原串与「扩展详情 →」链接', async () => {
    renderDialog()

    expect(await screen.findByText('run-1111')).toBeTruthy()
    expect(screen.getByText('run-2222')).toBeTruthy()
    expect(screen.getByText(/line-1: start/)).toBeTruthy()
    // 无效日期回退原串而不是 Invalid Date
    expect(screen.getByText(/not-a-date/)).toBeTruthy()
    expect(screen.queryByText(/Invalid Date/)).toBeNull()

    const link = screen.getByRole('link', { name: /扩展详情/ }) as HTMLAnchorElement
    expect(link.getAttribute('href')).toBe('/extensions/backup?service=demo-svc')
  })

  it('未传 showDetailLink 时不展示「扩展详情 →」链接', async () => {
    renderDialog({ showDetailLink: false })
    await screen.findByText('run-1111')
    expect(screen.queryByRole('link', { name: /扩展详情/ })).toBeNull()
  })

  it('点击「清空」走 <Dialog> 二次确认（零 window.confirm），且 Escape 分层关闭不误关主弹窗', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockImplementation(() => true)
    const onClose = vi.fn()
    renderDialog({ onClose })

    const clearBtn = await screen.findByRole('button', { name: '清空' })
    fireEvent.click(clearBtn)

    expect(confirmSpy).not.toHaveBeenCalled()
    expect(await screen.findByText(/确定清空扩展/)).toBeTruthy()

    // 确认框打开时按 Escape：仅关闭确认框，主弹窗 onClose 不被调用
    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => {
      expect(screen.queryByText(/确定清空扩展/)).toBeNull()
    })
    expect(onClose).not.toHaveBeenCalled()

    // 确认框关闭后再按 Escape：触发主弹窗 onClose
    fireEvent.keyDown(document, { key: 'Escape' })
    expect(onClose).toHaveBeenCalledTimes(1)

    confirmSpy.mockRestore()
  })

  it('确认清空失败时以 silent=true 调用 DELETE 并仅弹 1 次 toast.error', async () => {
    hoisted.apiDelete.mockRejectedValueOnce(
      new ApiException(500, { code: 'INTERNAL_ERROR', message: 'db locked' }),
    )
    renderDialog()

    fireEvent.click(await screen.findByRole('button', { name: '清空' }))
    const confirmDialog = await screen.findByText(/确定清空扩展/)
    const dialogRoot = confirmDialog.closest('[role="dialog"]') as HTMLElement
    fireEvent.click(within(dialogRoot).getByRole('button', { name: /确认清空/ }))

    await waitFor(() => {
      expect(hoisted.apiDelete).toHaveBeenCalledWith(
        '/api/extensions/runs?extension_name=backup&service_name=demo-svc',
        true,
      )
    })
    expect(hoisted.toastError).toHaveBeenCalledTimes(1)
  })

  it('点击「删除日志」经 <Dialog> 确认并携带 silent=true 调用日志删除接口', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockImplementation(() => true)
    renderDialog()

    fireEvent.click(await screen.findByRole('button', { name: /删除日志/ }))
    expect(confirmSpy).not.toHaveBeenCalled()

    const confirmText = await screen.findByText(/确定删除运行/)
    const dialogRoot = confirmText.closest('[role="dialog"]') as HTMLElement
    fireEvent.click(within(dialogRoot).getByRole('button', { name: /确认删除/ }))

    await waitFor(() => {
      expect(hoisted.apiDelete).toHaveBeenCalledWith(
        '/api/extensions/runs/run-11111111-aaaa/logs',
        true,
      )
    })
    expect(hoisted.resetRunLogs).toHaveBeenCalledTimes(1)
    expect(hoisted.toastSuccess).toHaveBeenCalled()
    confirmSpy.mockRestore()
  })

  it('运行记录加载失败时展示错误态与「重试」按钮而非「暂无运行记录」', async () => {
    hoisted.apiGet.mockRejectedValueOnce(new Error('network down'))
    renderDialog()

    expect(await screen.findByText(/运行记录加载失败/)).toBeTruthy()
    expect(screen.queryByText('暂无运行记录')).toBeNull()

    hoisted.apiGet.mockResolvedValueOnce(sampleRuns)
    fireEvent.click(screen.getByRole('button', { name: /重试/ }))

    expect(await screen.findByText('run-1111')).toBeTruthy()
  })
})
