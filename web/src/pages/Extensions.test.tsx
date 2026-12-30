// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, cleanup } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router'

const hoisted = vi.hoisted(() => ({
  apiGet: vi.fn(),
  runExtension: vi.fn(),
}))

vi.mock('@/components/ui/Toast', () => ({
  toast: { error: vi.fn(), success: vi.fn(), warning: vi.fn() },
}))

vi.mock('@/components/ui/TaskToast', () => ({
  useTaskToast: () => ({ runExtension: hoisted.runExtension }),
}))

vi.mock('@/lib/api-client', async () => {
  const actual = await vi.importActual<typeof import('@/lib/api-client')>('@/lib/api-client')
  return {
    ...actual,
    apiGet: (...args: unknown[]) => hoisted.apiGet(...args),
  }
})

import ExtensionsPage from '@/pages/Extensions'

function renderExtensionsPage() {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <MemoryRouter>
      <QueryClientProvider client={qc}>
        <ExtensionsPage />
      </QueryClientProvider>
    </MemoryRouter>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  hoisted.apiGet.mockImplementation((path: string) => {
    if (path === '/api/extensions') {
      return Promise.resolve([
        {
          name: 'ext-killed',
          version: '1.0.0',
          display_state: 'active',
          trigger_type: 'on_demand',
          enabled: true,
          run_count: 1,
          success_count: 0,
          fail_count: 1,
          last_run_at: '2026-12-30T10:00:00Z',
          last_status: 'killed',
        },
        {
          name: 'ext-canceled',
          version: '1.0.0',
          display_state: 'active',
          trigger_type: 'on_demand',
          enabled: true,
          run_count: 1,
          success_count: 0,
          fail_count: 0,
          last_run_at: '2026-12-30T10:01:00Z',
          last_status: 'canceled',
        },
        {
          name: 'ext-timeout',
          version: '1.0.0',
          display_state: 'active',
          trigger_type: 'on_demand',
          enabled: true,
          run_count: 1,
          success_count: 0,
          fail_count: 1,
          last_run_at: '2026-12-30T10:02:00Z',
          last_status: 'timeout',
        },
      ])
    }
    if (path === '/api/services') return Promise.resolve([])
    if (path === '/api/runtimes') return Promise.resolve({ runtimes: [] })
    if (path === '/api/systems') return Promise.resolve({ systems: [] })
    return Promise.resolve([])
  })
})

afterEach(() => {
  cleanup()
})

describe('Extensions 列表 last_status 统一映射（F-04-01）', () => {
  it('使用 getTaskStatusMeta 渲染 killed/canceled/timeout 为中文标签与统一语义色标', async () => {
    renderExtensionsPage()

    const killedBadge = await screen.findByText('已强杀')
    const canceledBadge = screen.getByText('已取消')
    const timeoutBadge = screen.getByText('超时')

    expect(killedBadge.className).toContain('--color-surface-warning')
    expect(canceledBadge.className).toContain('--color-surface-tertiary')
    expect(timeoutBadge.className).toContain('--color-surface-warning')
    expect(screen.queryByText('killed')).toBeNull()
    expect(screen.queryByText('canceled')).toBeNull()
    expect(screen.queryByText('timeout')).toBeNull()
  })
})
