// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, cleanup, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router'

const { mockToast, mockGetTopics, mockDeleteTopic, mockClearAllTopics, mockApiGet } = vi.hoisted(() => ({
  mockToast: { error: vi.fn(), success: vi.fn(), warning: vi.fn(), info: vi.fn() },
  mockGetTopics: vi.fn(),
  mockDeleteTopic: vi.fn(),
  mockClearAllTopics: vi.fn(),
  mockApiGet: vi.fn(),
}))

vi.mock('@/components/ui/Toast', () => ({ toast: mockToast }))
vi.mock('@/lib/api-client', async () => {
  const actual = await vi.importActual<typeof import('@/lib/api-client')>('@/lib/api-client')
  return {
    ...actual,
    getNotificationTopics: (...args: unknown[]) => mockGetTopics(...args),
    deleteTopic: (...args: unknown[]) => mockDeleteTopic(...args),
    clearAllTopics: (...args: unknown[]) => mockClearAllTopics(...args),
    apiGet: (...args: unknown[]) => mockApiGet(...args),
  }
})

import NotificationsPage from '@/pages/Notifications'
import { t } from '@/lib/i18n'

function renderNotifications() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <MemoryRouter initialEntries={['/notifications']}>
      <QueryClientProvider client={qc}>
        <NotificationsPage />
      </QueryClientProvider>
    </MemoryRouter>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  mockApiGet.mockResolvedValue({ services: [] })
  mockGetTopics.mockResolvedValue({
    topics: [
      {
        id: 'topic-1',
        kind: 'service',
        source_name: 'nginx',
        last_content: '启动成功',
        last_seq: 1,
        read_seq: 0,
        created_at: 1700000000000,
      },
    ],
  })
  mockDeleteTopic.mockResolvedValue(undefined)
  mockClearAllTopics.mockResolvedValue(undefined)
})

afterEach(() => {
  cleanup()
})

describe('Batch Y4.3 — E-09-04: Notifications 删除与清空确认改用 <Dialog>', () => {
  it('删除单条与清空全部均渲染 <Dialog>、支持 Escape 关闭且提交中防并发重复点击', async () => {
    let resolveDelete!: () => void
    mockDeleteTopic.mockImplementationOnce(() => new Promise<void>((r) => { resolveDelete = r }))

    renderNotifications()
    await screen.findByText('nginx')

    // 删除确认：Escape 关闭
    fireEvent.click(screen.getByTitle(t.notifications.delete))
    expect(screen.getByRole('dialog')).toBeTruthy()
    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

    // 确认删除：提交中防双击且 Escape 不误关
    fireEvent.click(screen.getByTitle(t.notifications.delete))
    const delDialog = screen.getByRole('dialog')
    const delBtn = within(delDialog).getByRole('button', { name: new RegExp(t.notifications.delete) })
    fireEvent.click(delBtn)
    fireEvent.click(delBtn)
    expect(mockDeleteTopic).toHaveBeenCalledTimes(1)
    fireEvent.keyDown(document, { key: 'Escape' })
    expect(screen.getByRole('dialog')).toBeTruthy()

    resolveDelete()
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

    // 清空全部确认：Escape 关闭
    fireEvent.click(screen.getByRole('button', { name: new RegExp(t.notifications.clearAll) }))
    expect(screen.getByRole('dialog')).toBeTruthy()
    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })
})
