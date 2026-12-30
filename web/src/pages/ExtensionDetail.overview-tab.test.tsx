// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, cleanup } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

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

vi.mock('@/components/editor/MonacoEditor', () => ({
  MonacoEditor: ({ value, onChange }: { value: string; onChange?: (v: string) => void }) => (
    <textarea data-testid="monaco-mock" value={value} onChange={(e) => onChange?.(e.target.value)} />
  ),
}))

import { OverviewTab } from '@/pages/ExtensionDetail'
import { TaskToastProvider } from '@/components/ui/TaskToast'

function renderOverview(props: { ext: Record<string, unknown>; name: string; service?: string }) {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <QueryClientProvider client={qc}>
      <TaskToastProvider>
        <OverviewTab {...props} />
      </TaskToastProvider>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  mockApiPost.mockResolvedValue({ run_id: 'run-1', state: 'success', result_msg: 'done' })
})

afterEach(() => {
  cleanup()
})

describe('E-09-01: OverviewTab → EnvParamsDrawer → TaskToastProvider 端到端作用域回归', () => {
  it('服务级扩展经「编辑运行参数」抽屉修改并运行，必须请求 /api/services/<svc>/extensions/<ext>/run 而非全局端点', async () => {
    mockApiGet.mockImplementation((path: string, params?: Record<string, string>) => {
      if (path === '/api/files' && params?.path === 'services/svc-a/extensions/shared-ext/env.yaml') {
        return Promise.resolve({
          content: 'env:\n  BACKUP_DIR:\n    value: /old\n',
        })
      }
      return Promise.resolve({})
    })

    renderOverview({
      name: 'shared-ext',
      service: 'svc-a',
      ext: {
        enabled: true,
        display_state: 'active',
        env_path: 'services/svc-a/extensions/shared-ext/env.yaml',
        actions: [{ id: 'backup', label: '执行备份', button_style: 'primary', enabled: true }],
      },
    })

    // 点击 action 旁「编辑运行参数」打开真实 EnvParamsDrawer
    fireEvent.click(screen.getByTitle('编辑运行参数'))

    // 等待 env.yaml 加载并修改运行参数
    const valueInput = (await screen.findByDisplayValue('/old')) as HTMLInputElement
    expect(mockApiGet).toHaveBeenCalledWith(
      '/api/files',
      { path: 'services/svc-a/extensions/shared-ext/env.yaml' },
      true,
    )
    fireEvent.change(valueInput, { target: { value: '/new-target' } })

    // 点击抽屉内「运行」，经真实 TaskToastProvider 调用 apiPost
    fireEvent.click(screen.getByRole('button', { name: /^运行$/ }))

    await waitFor(() => {
      expect(mockApiPost).toHaveBeenCalledTimes(1)
    })
    expect(mockApiPost).toHaveBeenCalledWith(
      '/api/services/svc-a/extensions/shared-ext/run',
      { action: 'backup', env: { BACKUP_DIR: '/new-target' } },
    )
    expect(mockApiPost).not.toHaveBeenCalledWith(
      '/api/extensions/shared-ext/run',
      expect.anything(),
    )
  })

  it('全局扩展（service=undefined）经「编辑运行参数」抽屉运行，必须请求 /api/extensions/<ext>/run', async () => {
    mockApiGet.mockImplementation((path: string, params?: Record<string, string>) => {
      if (path === '/api/files' && params?.path === 'extensions/global-ext/env.yaml') {
        return Promise.resolve({
          content: 'env:\n  MODE:\n    value: fast\n',
        })
      }
      return Promise.resolve({})
    })

    renderOverview({
      name: 'global-ext',
      service: undefined,
      ext: {
        enabled: true,
        display_state: 'active',
        env_path: 'extensions/global-ext/env.yaml',
        actions: [{ id: 'cleanup', label: '清理缓存', button_style: 'default', enabled: true }],
      },
    })

    fireEvent.click(screen.getByTitle('编辑运行参数'))
    await screen.findByDisplayValue('fast')

    fireEvent.click(screen.getByRole('button', { name: /^运行$/ }))

    await waitFor(() => {
      expect(mockApiPost).toHaveBeenCalledTimes(1)
    })
    expect(mockApiPost).toHaveBeenCalledWith(
      '/api/extensions/global-ext/run',
      { action: 'cleanup', env: { MODE: 'fast' } },
    )
  })
})
