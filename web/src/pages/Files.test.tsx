// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, cleanup, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router'

const { mockToast, mockApiGet, mockApiDelete } = vi.hoisted(() => ({
  mockToast: { error: vi.fn(), success: vi.fn(), warning: vi.fn(), info: vi.fn() },
  mockApiGet: vi.fn(),
  mockApiDelete: vi.fn(),
}))

vi.mock('@/components/ui/Toast', () => ({ toast: mockToast }))
vi.mock('@/components/editor/EditorTabs', () => ({
  EditorTabs: () => <div data-testid="editor-tabs-stub" />,
}))
vi.mock('@/lib/api-client', async () => {
  const actual = await vi.importActual<typeof import('@/lib/api-client')>('@/lib/api-client')
  return {
    ...actual,
    apiGet: (...args: unknown[]) => mockApiGet(...args),
    apiDelete: (...args: unknown[]) => mockApiDelete(...args),
  }
})

import FilesPage from '@/pages/Files'

function renderFiles() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <MemoryRouter initialEntries={['/files']}>
      <QueryClientProvider client={qc}>
        <FilesPage />
      </QueryClientProvider>
    </MemoryRouter>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  mockApiGet.mockImplementation((path: string) => {
    if (path === '/api/files/tree') {
      return Promise.resolve([{ name: 'config.yaml', path: 'config.yaml', is_dir: false, size: 120 }])
    }
    return Promise.resolve({ path: 'config.yaml', content: '' })
  })
  mockApiDelete.mockResolvedValue({ status: 'ok' })
})

afterEach(() => {
  cleanup()
})

describe('Batch Y4.3 — E-09-04: Files 删除确认改用 <Dialog>', () => {
  it('右键删除打开 <Dialog>，支持 Escape 关闭，确认后调用 DELETE /api/files', async () => {
    renderFiles()
    const fileItem = await screen.findByText('config.yaml')

    // 右键文件节点 -> 删除
    fireEvent.contextMenu(fileItem)
    fireEvent.click(screen.getByText('删除'))

    const dialog = screen.getByRole('dialog')
    expect(dialog.textContent).toContain('config.yaml')

    // Escape 关闭不调用 apiDelete
    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(mockApiDelete).not.toHaveBeenCalled()

    // 重新打开并确认删除
    fireEvent.contextMenu(fileItem)
    fireEvent.click(screen.getByText('删除'))
    const dialog2 = screen.getByRole('dialog')
    fireEvent.click(within(dialog2).getByRole('button', { name: /删除/ }))

    await waitFor(() => {
      expect(mockApiDelete).toHaveBeenCalledWith('/api/files?path=config.yaml', true)
    })
  })
})
