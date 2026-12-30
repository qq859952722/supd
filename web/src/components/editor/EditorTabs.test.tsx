// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, cleanup, within, act } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

const { mockToast, mockApiGet, mockApiPost, mockApiPutFile } = vi.hoisted(() => ({
  mockToast: {
    error: vi.fn(),
    success: vi.fn(),
    warning: vi.fn(),
    info: vi.fn(),
  },
  mockApiGet: vi.fn(),
  mockApiPost: vi.fn(),
  mockApiPutFile: vi.fn(),
}))

vi.mock('@/components/ui/Toast', () => ({
  toast: mockToast,
}))

vi.mock('./MonacoEditor', () => ({
  MonacoEditor: ({ value, onChange }: { value: string; onChange: (v: string) => void }) => (
    <textarea data-testid="monaco-stub" value={value} onChange={(e) => onChange(e.target.value)} />
  ),
}))

vi.mock('@/lib/api-client', async () => {
  const actual = await vi.importActual<typeof import('@/lib/api-client')>('@/lib/api-client')
  return {
    ...actual,
    apiGet: (...args: unknown[]) => mockApiGet(...args),
    apiPost: (...args: unknown[]) => mockApiPost(...args),
    apiPutFile: (...args: unknown[]) => mockApiPutFile(...args),
  }
})

import { EditorTabs } from '@/components/editor/EditorTabs'
import { useEditorStore } from '@/stores/editor'
import { t } from '@/lib/i18n'

function renderEditorTabs() {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <QueryClientProvider client={qc}>
      <EditorTabs />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  useEditorStore.setState({
    tabs: [
      {
        id: 'services/app/service.yaml',
        name: 'service.yaml',
        path: 'services/app/service.yaml',
        content: 'name: app\n',
        savedContent: 'name: app\n',
        isDirty: false,
        loaded: true,
      },
      {
        id: 'services/other/service.yaml',
        name: 'other.yaml',
        path: 'services/other/service.yaml',
        content: 'name: other\n',
        savedContent: 'name: other\n',
        isDirty: false,
        loaded: true,
      },
    ],
    activeTabId: 'services/app/service.yaml',
  })
  mockApiGet.mockImplementation((path: string) => {
    if (path === '/api/files/history') {
      return Promise.resolve([{ version: 2, timestamp: '2026-12-30T10:00:00Z', size: 1024 }])
    }
    if (path === '/api/files') {
      return Promise.resolve({ path: 'services/app/service.yaml', content: 'name: app-v2\n' })
    }
    return Promise.resolve({})
  })
  mockApiPost.mockResolvedValue({ status: 'ok' })
})

afterEach(() => {
  cleanup()
})

describe('Batch Y4.3 — E-09-04: EditorTabs 版本回滚改用 <Dialog> 并锁定目标快照', () => {
  it('点击「回滚」弹出 <Dialog>（零 window.confirm），按 Escape 取消，确认后按快照 path/version 回滚', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(true)

    renderEditorTabs()

    // 打开版本历史
    fireEvent.click(screen.getByTitle(t.files.versions))
    await screen.findByText('v2')

    // 未修改态点击回滚
    fireEvent.click(screen.getByRole('button', { name: new RegExp(t.files.rollback) }))
    expect(confirmSpy).not.toHaveBeenCalled()

    const dialog = screen.getByRole('dialog')
    expect(dialog.textContent).toContain('service.yaml')
    expect(dialog.textContent).toContain('版本 2')
    expect(dialog.textContent).not.toContain('未保存的修改')

    // Escape 取消不触发回滚
    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(mockApiPost).not.toHaveBeenCalled()

    // 标脏后点击回滚：文案应提示未保存修改，且即使切标签仍按原快照 path 回滚
    fireEvent.change(screen.getByTestId('monaco-stub'), { target: { value: 'name: app-dirty\n' } })
    fireEvent.click(screen.getByRole('button', { name: new RegExp(t.files.rollback) }))
    const dirtyDialog = screen.getByRole('dialog')
    expect(dirtyDialog.textContent).toContain('未保存的修改')

    // 模拟外部切换 activeTab，验证快照隔离
    act(() => {
      useEditorStore.getState().setActiveTab('services/other/service.yaml')
    })

    fireEvent.click(within(dirtyDialog).getByRole('button', { name: /确认回滚/ }))
    await waitFor(() => {
      expect(mockApiPost).toHaveBeenCalledWith(
        '/api/files/rollback?path=' + encodeURIComponent('services/app/service.yaml'),
        { version: 2 },
        true,
      )
    })

    confirmSpy.mockRestore()
  })
})

describe('Batch Y4.4 — E-01-01: EditorTabs 版本历史查询失败展示错误态并支持重试', () => {
  it('GET /api/files/history 失败时渲染错误横幅（非暂无历史版本），点击重试后恢复展示版本列表', async () => {
    mockApiGet.mockImplementation((path: string) => {
      if (path === '/api/files/history') {
        return Promise.reject(new Error('500 history unavailable'))
      }
      return Promise.resolve({})
    })

    renderEditorTabs()

    fireEvent.click(screen.getByTitle(t.files.versions))
    await screen.findByText('加载历史版本失败')
    expect(screen.queryByText(t.files.noVersions)).toBeNull()

    mockApiGet.mockImplementation((path: string) => {
      if (path === '/api/files/history') {
        return Promise.resolve([{ version: 3, timestamp: '2026-12-30T12:00:00Z', size: 2048 }])
      }
      return Promise.resolve({})
    })

    fireEvent.click(screen.getByRole('button', { name: '重试' }))
    await screen.findByText('v3')
    expect(screen.queryByText('加载历史版本失败')).toBeNull()
  })
})
