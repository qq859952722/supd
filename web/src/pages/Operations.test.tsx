// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, cleanup, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router'

const {
  mockToast,
  mockGetOperations,
  mockRunOperation,
  mockGetOperationExecutions,
  mockGetOperationExecution,
  mockDeleteOperationExecution,
  mockDeleteAllOperationExecutions,
} = vi.hoisted(() => ({
  mockToast: {
    error: vi.fn(),
    success: vi.fn(),
    warning: vi.fn(),
    info: vi.fn(),
  },
  mockGetOperations: vi.fn(),
  mockRunOperation: vi.fn(),
  mockGetOperationExecutions: vi.fn(),
  mockGetOperationExecution: vi.fn(),
  mockDeleteOperationExecution: vi.fn(),
  mockDeleteAllOperationExecutions: vi.fn(),
}))

vi.mock('@/components/ui/Toast', () => ({
  toast: mockToast,
}))

vi.mock('@/lib/api-client', async () => {
  const actual = await vi.importActual<typeof import('@/lib/api-client')>('@/lib/api-client')
  return {
    ...actual,
    getOperations: (...args: unknown[]) => mockGetOperations(...args),
    runOperation: (...args: unknown[]) => mockRunOperation(...args),
    getOperationExecutions: (...args: unknown[]) => mockGetOperationExecutions(...args),
    getOperationExecution: (...args: unknown[]) => mockGetOperationExecution(...args),
    deleteOperationExecution: (...args: unknown[]) => mockDeleteOperationExecution(...args),
    deleteAllOperationExecutions: (...args: unknown[]) => mockDeleteAllOperationExecutions(...args),
  }
})

import OperationsPage from '@/pages/Operations'
import { t } from '@/lib/i18n'

const DANGER_CARD = {
  id: 'op-purge',
  label: '清理全量缓存',
  description: '危险操作，清空全部服务缓存',
  button_style: 'danger' as const,
  registrants: ['cache-ext'],
  responder_count: 1,
  warnings: [],
}

const SAMPLE_EXEC = {
  id: 'exec-1',
  operation_id: 'op-purge',
  operation_label: '清理全量缓存',
  topic_id: 'topic-1',
  created_at: 1700000000000,
  finished_at: 1700000005000,
  runs: [{ id: 'run-1', extension_name: 'cache-ext', state: 'success', phase: 'global' }],
}

function renderOperations() {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <MemoryRouter initialEntries={['/operations']}>
      <QueryClientProvider client={qc}>
        <OperationsPage />
      </QueryClientProvider>
    </MemoryRouter>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  mockGetOperations.mockResolvedValue([DANGER_CARD])
  mockGetOperationExecutions.mockResolvedValue([SAMPLE_EXEC])
  mockRunOperation.mockResolvedValue({ id: 'exec-2' })
  mockDeleteOperationExecution.mockResolvedValue(undefined)
  mockDeleteAllOperationExecutions.mockResolvedValue(undefined)
})

afterEach(() => {
  cleanup()
})

describe('Batch Y4.3 — E-03-02 & E-09-04: Operations 单一确认弹窗与 Escape / 非法 JSON 守卫', () => {
  it('点击 danger 卡片运行仅弹出 1 个 <Dialog>，不再渲染卡片内联「确认运行」重复按钮，且按 Escape 关闭', async () => {
    renderOperations()
    await screen.findByRole('heading', { name: '清理全量缓存' })

    const runBtn = document.querySelector('[data-action="run-operation"]') as HTMLButtonElement
    expect(runBtn).toBeTruthy()
    fireEvent.click(runBtn)

    const dialogs = screen.getAllByRole('dialog')
    expect(dialogs).toHaveLength(1)
    expect(screen.queryByRole('button', { name: '确认运行' })).toBeNull()

    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).toBeNull()
    })
    expect(mockRunOperation).not.toHaveBeenCalled()
  })

  it('打开确认弹窗后若参数 JSON 变为非法，确认点击关闭弹窗、弹出 toast.error 且不调用 runOperation', async () => {
    renderOperations()
    await screen.findByRole('heading', { name: '清理全量缓存' })

    // 展开参数面板并切到 JSON 模式
    fireEvent.click(screen.getByTitle('配置运行参数'))
    fireEvent.click(screen.getByRole('button', { name: t.operations.paramJSONMode }))
    const textarea = screen.getByPlaceholderText(t.operations.paramsDefault) as HTMLTextAreaElement
    fireEvent.change(textarea, { target: { value: '{"env":"prod"}' } })

    // 触发确认弹窗
    const runBtn = document.querySelector('[data-action="run-operation"]') as HTMLButtonElement
    fireEvent.click(runBtn)
    const dialog = screen.getByRole('dialog')

    // 模拟参数在确认前被改为非法 JSON
    fireEvent.change(textarea, { target: { value: '{bad json' } })

    const confirmBtn = within(dialog).getByRole('button', { name: t.operations.run })
    fireEvent.click(confirmBtn)

    expect(mockToast.error).toHaveBeenCalledWith(t.operations.paramInvalid)
    expect(mockRunOperation).not.toHaveBeenCalled()
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).toBeNull()
    })
  })

  it('合法 JSON 参数在 <Dialog> 内确认后调用 runOperation 一次并传递解析后的 params', async () => {
    renderOperations()
    await screen.findByRole('heading', { name: '清理全量缓存' })

    fireEvent.click(screen.getByTitle('配置运行参数'))
    fireEvent.click(screen.getByRole('button', { name: t.operations.paramJSONMode }))
    const textarea = screen.getByPlaceholderText(t.operations.paramsDefault) as HTMLTextAreaElement
    fireEvent.change(textarea, { target: { value: '{"env":"prod"}' } })

    const runBtn = document.querySelector('[data-action="run-operation"]') as HTMLButtonElement
    fireEvent.click(runBtn)
    const dialog = screen.getByRole('dialog')

    fireEvent.click(within(dialog).getByRole('button', { name: t.operations.run }))

    await waitFor(() => {
      expect(mockRunOperation).toHaveBeenCalledTimes(1)
    })
    expect(mockRunOperation).toHaveBeenCalledWith('op-purge', { env: 'prod' }, expect.any(String))
  })

  it('删除单条执行记录与清空全部执行历史使用 <Dialog> 且支持 Escape 关闭并在提交中防重复点击', async () => {
    let resolveDelete!: () => void
    mockDeleteOperationExecution.mockImplementationOnce(
      () => new Promise<void>((resolve) => { resolveDelete = resolve }),
    )

    renderOperations()
    await screen.findByTitle(t.operations.deleteExecution)

    // 单条删除：Escape 关闭
    fireEvent.click(screen.getByTitle(t.operations.deleteExecution))
    expect(screen.getByRole('dialog')).toBeTruthy()
    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

    // 重新打开并确认删除：请求进行中禁重复点击且 Escape 不提前关闭
    fireEvent.click(screen.getByTitle(t.operations.deleteExecution))
    const delDialog = screen.getByRole('dialog')
    const confirmDelBtn = within(delDialog).getByRole('button', { name: new RegExp(t.operations.deleteExecution) })
    fireEvent.click(confirmDelBtn)
    fireEvent.click(confirmDelBtn)
    expect(mockDeleteOperationExecution).toHaveBeenCalledTimes(1)

    fireEvent.keyDown(document, { key: 'Escape' })
    expect(screen.getByRole('dialog')).toBeTruthy()

    resolveDelete()
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

    // 清空执行历史：使用 <Dialog> 且支持 Escape 关闭
    fireEvent.click(screen.getByRole('button', { name: new RegExp(t.operations.clearExecutions) }))
    expect(screen.getByRole('dialog')).toBeTruthy()
    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })
})
