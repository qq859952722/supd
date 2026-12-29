// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, cleanup, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router'

vi.mock('@/components/ui/Toast', () => ({
  toast: { error: vi.fn(), success: vi.fn(), warning: vi.fn() },
}))

const mockApiGet = vi.fn()
const mockApiPost = vi.fn()

vi.mock('@/lib/api-client', async () => {
  const actual = await vi.importActual<typeof import('@/lib/api-client')>('@/lib/api-client')
  return {
    ...actual,
    apiGet: (...args: unknown[]) => mockApiGet(...args),
    apiPost: (...args: unknown[]) => mockApiPost(...args),
  }
})

import { Services } from '@/pages/Services'
import { QuickActions } from '@/components/dashboard/QuickActions'

function renderWithProviders(ui: React.ReactElement) {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <MemoryRouter>
      <QueryClientProvider client={qc}>{ui}</QueryClientProvider>
    </MemoryRouter>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  mockApiGet.mockImplementation((path: string) => {
    if (path === '/api/services') {
      return Promise.resolve({ services: [] })
    }
    if (path === '/api/system/storage') {
      return Promise.resolve({ services: [] })
    }
    return Promise.resolve({})
  })
  mockApiPost.mockResolvedValue({ ok: true })
})

afterEach(() => {
  cleanup()
})

describe('E-09-02: Services 与 QuickActions「全部停止」统一二次确认弹窗', () => {
  it('Services 页面点击「全部停止」先弹窗确认：遮罩不关闭，取消/Esc 关闭不发请求，确认后仅发 1 次 POST /api/services/stop', async () => {
    renderWithProviders(<Services />)

    const stopAllBtn = await screen.findByRole('button', { name: '全部停止' })
    fireEvent.click(stopAllBtn)

    // 1. 不得立即发请求，必须弹出确认弹窗
    expect(mockApiPost).not.toHaveBeenCalled()
    const dialog = screen.getByRole('dialog', { name: '确认停止全部服务' })
    expect(dialog).toBeTruthy()

    // 2. 点击遮罩层不得关闭弹窗、不得发请求（规格 §2.9.3 / §2.9.12）
    const backdrop = dialog.firstElementChild as HTMLElement
    expect(backdrop).toBeTruthy()
    fireEvent.click(backdrop)
    expect(screen.getByRole('dialog', { name: '确认停止全部服务' })).toBeTruthy()
    expect(mockApiPost).not.toHaveBeenCalled()

    // 3. 点击取消关闭弹窗且不发请求
    fireEvent.click(within(dialog).getByRole('button', { name: '取消' }))
    expect(screen.queryByRole('dialog', { name: '确认停止全部服务' })).toBeNull()
    expect(mockApiPost).not.toHaveBeenCalled()

    // 4. 再次打开并按 Escape 关闭弹窗且不发请求
    fireEvent.click(stopAllBtn)
    expect(screen.getByRole('dialog', { name: '确认停止全部服务' })).toBeTruthy()
    fireEvent.keyDown(document, { key: 'Escape' })
    expect(screen.queryByRole('dialog', { name: '确认停止全部服务' })).toBeNull()
    expect(mockApiPost).not.toHaveBeenCalled()

    // 5. 再次打开并点击弹窗内确认按钮 -> 精确发送 1 次 POST /api/services/stop 且成功后关闭弹窗
    fireEvent.click(stopAllBtn)
    const reopened = screen.getByRole('dialog', { name: '确认停止全部服务' })
    fireEvent.click(within(reopened).getByRole('button', { name: '全部停止' }))

    await waitFor(() => {
      expect(mockApiPost).toHaveBeenCalledTimes(1)
    })
    expect(mockApiPost).toHaveBeenCalledWith('/api/services/stop', undefined, true)
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: '确认停止全部服务' })).toBeNull()
    })
  })

  it('QuickActions 快捷操作复用共享确认弹窗：遮罩不关闭、Esc 关闭、确认后仅发 1 次 POST /api/services/stop', async () => {
    renderWithProviders(<QuickActions />)

    const stopAllBtn = screen.getByRole('button', { name: '全部停止' })
    fireEvent.click(stopAllBtn)
    expect(mockApiPost).not.toHaveBeenCalled()

    const dialog = screen.getByRole('dialog', { name: '确认停止全部服务' })
    // 点击遮罩不关闭
    fireEvent.click(dialog.firstElementChild as HTMLElement)
    expect(screen.getByRole('dialog', { name: '确认停止全部服务' })).toBeTruthy()

    // Escape 关闭
    fireEvent.keyDown(document, { key: 'Escape' })
    expect(screen.queryByRole('dialog', { name: '确认停止全部服务' })).toBeNull()
    expect(mockApiPost).not.toHaveBeenCalled()

    // 重新打开并确认
    fireEvent.click(stopAllBtn)
    const reopened = screen.getByRole('dialog', { name: '确认停止全部服务' })
    fireEvent.click(within(reopened).getByRole('button', { name: '全部停止' }))

    await waitFor(() => {
      expect(mockApiPost).toHaveBeenCalledTimes(1)
    })
    expect(mockApiPost).toHaveBeenCalledWith('/api/services/stop', undefined, true)
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: '确认停止全部服务' })).toBeNull()
    })
  })
})
