// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, cleanup } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

vi.mock('@/components/ui/Toast', () => ({
  toast: { error: vi.fn(), success: vi.fn(), warning: vi.fn() },
}))

const mockRunExtension = vi.fn()

vi.mock('@/components/ui/TaskToast', () => ({
  useTaskToast: () => ({ runExtension: (...args: unknown[]) => mockRunExtension(...args) }),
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

import { EnvParamsDrawer } from '@/components/EnvParamsDrawer'

describe('EnvParamsDrawer 作用域路径与读取失败保护（F-01-01 / M3）', () => {
  beforeEach(() => {
    mockApiGet.mockReset()
    mockApiPutFile.mockReset()
    mockRunExtension.mockReset()
  })

  afterEach(() => {
    cleanup()
  })

  it('服务级扩展缺失 envPath 时，读写必须走 services/<svc>/extensions/<ext>/env.yaml', async () => {
    mockApiGet.mockResolvedValue({
      content: 'env:\n  API_KEY:\n    value: secret\n',
    })
    mockApiPutFile.mockResolvedValue({ saved: true })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <EnvParamsDrawer
          open={true}
          onOpenChange={vi.fn()}
          extensionName="shared-ext"
          serviceName="svc-a"
          envPath={undefined}
        />
      </QueryClientProvider>,
    )

    const saveBtn = await screen.findByRole('button', { name: /保存/ })
    expect(mockApiGet).toHaveBeenCalledWith(
      '/api/files',
      { path: 'services/svc-a/extensions/shared-ext/env.yaml' },
      true,
    )

    fireEvent.click(saveBtn)
    await waitFor(() => {
      expect(mockApiPutFile).toHaveBeenCalledWith(
        'services/svc-a/extensions/shared-ext/env.yaml',
        expect.stringContaining('API_KEY'),
        true,
      )
    })
  })

  it('非 404 错误（如 500）必须展示错误态并禁止保存，防止空列表覆写真实 env.yaml', async () => {
    mockApiGet.mockRejectedValue(Object.assign(new Error('HTTP 500'), { status: 500 }))

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <EnvParamsDrawer
          open={true}
          onOpenChange={vi.fn()}
          extensionName="shared-ext"
          serviceName="svc-a"
        />
      </QueryClientProvider>,
    )

    await waitFor(() => {
      expect(screen.getByText(/环境变量文件加载失败，为防止覆盖原文件已禁用保存/)).toBeTruthy()
    })
    expect(screen.queryByRole('button', { name: /保存/ })).toBeNull()
    expect(mockApiPutFile).not.toHaveBeenCalled()
  })

  it('404 / FILE_NOT_FOUND 显示未定义环境变量提示而非错误态', async () => {
    mockApiGet.mockRejectedValue(Object.assign(new Error('FILE_NOT_FOUND'), { status: 404, code: 'FILE_NOT_FOUND' }))

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <EnvParamsDrawer
          open={true}
          onOpenChange={vi.fn()}
          extensionName="shared-ext"
          serviceName="svc-a"
        />
      </QueryClientProvider>,
    )

    await waitFor(() => {
      expect(screen.getByText(/此扩展未定义环境变量/)).toBeTruthy()
    })
    expect(screen.queryByText(/环境变量文件加载失败/)).toBeNull()
  })

  it('打开期间切换扩展/作用域且新文件仍在加载时，必须隐藏保存/运行按钮并防止旧 entries 串传给新扩展', async () => {
    let resolveSecond!: (value: { content: string }) => void
    const secondPromise = new Promise<{ content: string }>((resolve) => {
      resolveSecond = resolve
    })

    mockApiGet.mockImplementation((_url: string, params?: Record<string, string>) => {
      if (params?.path === 'services/svc-a/extensions/shared-ext/env.yaml') {
        return Promise.resolve({
          content: 'env:\n  OLD_SECRET:\n    value: svc-a-secret\n',
        })
      }
      if (params?.path === 'services/svc-b/extensions/shared-ext/env.yaml') {
        return secondPromise
      }
      return Promise.reject(Object.assign(new Error('FILE_NOT_FOUND'), { status: 404, code: 'FILE_NOT_FOUND' }))
    })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const { rerender } = render(
      <QueryClientProvider client={qc}>
        <EnvParamsDrawer
          open={true}
          onOpenChange={vi.fn()}
          extensionName="shared-ext"
          serviceName="svc-a"
        />
      </QueryClientProvider>,
    )

    // 第一个扩展加载完成，展示变量与操作按钮
    await waitFor(() => {
      expect(screen.getByDisplayValue('svc-a-secret')).toBeTruthy()
    })
    expect(screen.getByRole('button', { name: /运行/ })).toBeTruthy()

    // 抽屉保持打开，切换至 svc-b 的同名扩展（请求仍在途）
    rerender(
      <QueryClientProvider client={qc}>
        <EnvParamsDrawer
          open={true}
          onOpenChange={vi.fn()}
          extensionName="shared-ext"
          serviceName="svc-b"
        />
      </QueryClientProvider>,
    )

    // 加载期间必须隐藏保存与运行按钮，杜绝把 svc-a 的 OLD_SECRET 注入 svc-b
    await waitFor(() => {
      expect(screen.getByText(/加载中/)).toBeTruthy()
    })
    expect(screen.queryByRole('button', { name: /保存/ })).toBeNull()
    expect(screen.queryByRole('button', { name: /运行/ })).toBeNull()
    expect(mockRunExtension).not.toHaveBeenCalled()

    // 新扩展加载完成后，运行仅注入新扩展的变量
    resolveSecond({ content: 'env:\n  NEW_TOKEN:\n    value: svc-b-token\n' })
    const runBtn = await screen.findByRole('button', { name: /运行/ })
    fireEvent.click(runBtn)

    expect(mockRunExtension).toHaveBeenCalledWith({
      extensionName: 'shared-ext',
      action: undefined,
      serviceName: 'svc-b',
      env: { NEW_TOKEN: 'svc-b-token' },
    })
  })
})
