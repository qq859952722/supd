// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, cleanup } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

vi.mock('@/components/ui/Toast', () => ({
  toast: { error: vi.fn(), success: vi.fn(), warning: vi.fn() },
}))

vi.mock('@/components/editor/MonacoEditor', () => ({
  MonacoEditor: ({ value, onChange }: { value: string; onChange: (v: string) => void }) => (
    <textarea data-testid="monaco-mock" value={value} onChange={(e) => onChange(e.target.value)} />
  ),
}))

const mockApiGet = vi.fn()
const mockApiPutFile = vi.fn()

vi.mock('@/lib/api-client', async () => {
  const actual = await vi.importActual<typeof import('@/lib/api-client')>('@/lib/api-client')
  return {
    ...actual,
    apiGet: (...args: unknown[]) => mockApiGet(...args),
    apiPutFile: (...args: unknown[]) => mockApiPutFile(...args),
  }
})

import { EnvTab } from '@/pages/ExtensionDetail'

function renderEnvTab() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <EnvTab name="env-test-ext" envPath="extensions/env-test-ext/env.yaml" />
    </QueryClientProvider>,
  )
}

describe('ExtensionDetail EnvTab 读取失败保护（E-04-01R 回归）', () => {
  beforeEach(() => {
    mockApiGet.mockReset()
    mockApiPutFile.mockReset()
  })

  afterEach(() => {
    cleanup()
  })

  it('非 404 错误（如 401/500/网络失败）必须渲染错误态并禁用保存，避免清空真实 env.yaml', async () => {
    mockApiGet.mockImplementation((url: string) => {
      if (url === '/api/files') {
        const err = Object.assign(new Error('HTTP 500 internal error'), { status: 500 })
        return Promise.reject(err)
      }
      return Promise.resolve({ env: {} })
    })

    renderEnvTab()

    await waitFor(() => {
      expect(screen.getByText(/环境变量文件加载失败，为防止覆盖原文件已禁用保存/)).toBeTruthy()
    })
    expect(screen.queryByRole('button', { name: /保存/ })).toBeNull()
    expect(mockApiPutFile).not.toHaveBeenCalled()
  })

  it('404 / FILE_NOT_FOUND 允许初始化为空并正常保存', async () => {
    mockApiGet.mockImplementation((url: string) => {
      if (url === '/api/files') {
        const err = Object.assign(new Error('FILE_NOT_FOUND'), { status: 404, code: 'FILE_NOT_FOUND' })
        return Promise.reject(err)
      }
      return Promise.resolve({ env: {} })
    })
    mockApiPutFile.mockResolvedValue({ saved: true })

    renderEnvTab()

    const saveBtn = await screen.findByRole('button', { name: /保存/ })
    fireEvent.click(saveBtn)

    await waitFor(() => {
      expect(mockApiPutFile).toHaveBeenCalledWith('extensions/env-test-ext/env.yaml', expect.any(String), true)
    })
  })
})
