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

  it('服务级扩展缺失 envPath 时，读写必须落盘 services/<svc>/extensions/<ext>/env.yaml，绝不触碰全局路径（F-01-01）', async () => {
    mockApiGet.mockImplementation((url: string, params?: Record<string, string>) => {
      if (url === '/api/files') {
        if (params?.path === 'services/svc-a/extensions/shared-ext/env.yaml') {
          return Promise.resolve({
            path: 'services/svc-a/extensions/shared-ext/env.yaml',
            content: 'env:\n  SVC_KEY:\n    value: svc-val\n',
          })
        }
        return Promise.reject(Object.assign(new Error('FILE_NOT_FOUND'), { status: 404, code: 'FILE_NOT_FOUND' }))
      }
      return Promise.resolve({ env: {} })
    })
    mockApiPutFile.mockResolvedValue({ saved: true })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <EnvTab name="shared-ext" service="svc-a" envPath={undefined} />
      </QueryClientProvider>,
    )

    const saveBtn = await screen.findByRole('button', { name: /保存/ })
    await waitFor(() => {
      expect(screen.getByDisplayValue('SVC_KEY')).toBeTruthy()
    })
    fireEvent.click(saveBtn)

    await waitFor(() => {
      expect(mockApiPutFile).toHaveBeenCalledWith(
        'services/svc-a/extensions/shared-ext/env.yaml',
        expect.stringContaining('SVC_KEY'),
        true,
      )
    })
    // 绝不读取或写入全局路径 extensions/shared-ext/env.yaml
    for (const call of mockApiGet.mock.calls) {
      expect(call[1]?.path).not.toBe('extensions/shared-ext/env.yaml')
    }
    for (const call of mockApiPutFile.mock.calls) {
      expect(call[0]).not.toBe('extensions/shared-ext/env.yaml')
    }
  })

  it('存在自定义 extension_dirs 的 envPath 时必须优先保留，不得被默认路径覆盖', async () => {
    mockApiGet.mockImplementation((url: string) => {
      if (url === '/api/files') {
        return Promise.resolve({
          path: 'my-exts/shared-ext/env.yaml',
          content: 'env:\n  CUSTOM_KEY:\n    value: custom-val\n',
        })
      }
      return Promise.resolve({ env: {} })
    })
    mockApiPutFile.mockResolvedValue({ saved: true })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <EnvTab name="shared-ext" envPath="my-exts/shared-ext/env.yaml" />
      </QueryClientProvider>,
    )

    const saveBtn = await screen.findByRole('button', { name: /保存/ })
    await waitFor(() => {
      expect(screen.getByDisplayValue('CUSTOM_KEY')).toBeTruthy()
    })
    fireEvent.click(saveBtn)

    await waitFor(() => {
      expect(mockApiPutFile).toHaveBeenCalledWith(
        'my-exts/shared-ext/env.yaml',
        expect.stringContaining('CUSTOM_KEY'),
        true,
      )
    })
  })

  it('同名扩展从全局切换到服务级作用域时必须重置编辑器状态，严禁把全局密钥串写到服务级 env.yaml', async () => {
    mockApiGet.mockImplementation((url: string, params?: Record<string, string>) => {
      if (url === '/api/files') {
        if (params?.path === 'extensions/shared-ext/env.yaml') {
          return Promise.resolve({
            path: 'extensions/shared-ext/env.yaml',
            content: 'env:\n  GLOBAL_SECRET:\n    value: top-secret-global\n',
          })
        }
        if (params?.path === 'services/svc-a/extensions/shared-ext/env.yaml') {
          return Promise.resolve({
            path: 'services/svc-a/extensions/shared-ext/env.yaml',
            content: 'env:\n  SVC_ONLY:\n    value: svc-a-val\n',
          })
        }
        return Promise.reject(Object.assign(new Error('FILE_NOT_FOUND'), { status: 404, code: 'FILE_NOT_FOUND' }))
      }
      return Promise.resolve({ env: {} })
    })
    mockApiPutFile.mockResolvedValue({ saved: true })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const { rerender } = render(
      <QueryClientProvider client={qc}>
        <EnvTab name="shared-ext" service={undefined} envPath={undefined} />
      </QueryClientProvider>,
    )

    await waitFor(() => {
      expect(screen.getByDisplayValue('GLOBAL_SECRET')).toBeTruthy()
    })

    // 同一组件实例切换为同名服务级扩展
    rerender(
      <QueryClientProvider client={qc}>
        <EnvTab name="shared-ext" service="svc-a" envPath={undefined} />
      </QueryClientProvider>,
    )

    await waitFor(() => {
      expect(screen.getByDisplayValue('SVC_ONLY')).toBeTruthy()
    })
    expect(screen.queryByDisplayValue('GLOBAL_SECRET')).toBeNull()

    const saveBtn = screen.getByRole('button', { name: /保存/ })
    fireEvent.click(saveBtn)

    await waitFor(() => {
      expect(mockApiPutFile).toHaveBeenCalledWith(
        'services/svc-a/extensions/shared-ext/env.yaml',
        expect.stringContaining('SVC_ONLY'),
        true,
      )
    })
    const savedContent = mockApiPutFile.mock.calls[0]?.[1] as string
    expect(savedContent).not.toContain('GLOBAL_SECRET')
    expect(savedContent).not.toContain('top-secret-global')
  })
})
