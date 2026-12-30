// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, cleanup } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

const { mockApiPost, mockToast } = vi.hoisted(() => ({
  mockApiPost: vi.fn(),
  mockToast: { error: vi.fn(), success: vi.fn(), warning: vi.fn(), info: vi.fn() },
}))

vi.mock('@/components/ui/Toast', () => ({
  toast: mockToast,
}))

vi.mock('@/lib/api-client', async () => {
  const actual = await vi.importActual<typeof import('@/lib/api-client')>('@/lib/api-client')
  return {
    ...actual,
    apiPost: (...args: unknown[]) => mockApiPost(...args),
  }
})

import { QuickActions } from '@/components/dashboard/QuickActions'
import { t } from '@/lib/i18n'

beforeEach(() => {
  vi.clearAllMocks()
  mockApiPost.mockResolvedValue({ status: 'ok' })
})

afterEach(() => {
  cleanup()
})

describe('Batch Y4.4 — G-03-01: QuickActions 重扫配置后统一失效所有核心缓存', () => {
  it('点击重扫配置调用 POST /api/reload 成功后，失效 settings/extensions/cron/virtual-systems/operations 等核心缓存', async () => {
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    })
    const spy = vi.spyOn(qc, 'invalidateQueries')

    render(
      <QueryClientProvider client={qc}>
        <QuickActions />
      </QueryClientProvider>,
    )

    fireEvent.click(screen.getByRole('button', { name: new RegExp(t.dashboard.rescanConfig) }))

    await waitFor(() => {
      expect(mockApiPost).toHaveBeenCalledWith('/api/reload', undefined, true)
    })

    await waitFor(() => {
      const prefixes = spy.mock.calls.map((c) => (c[0] as { queryKey?: readonly unknown[] } | undefined)?.queryKey?.[0])
      expect(prefixes).toContain('services-list')
      expect(prefixes).toContain('settings')
      expect(prefixes).toContain('extensions')
      expect(prefixes).toContain('cron-extensions')
      expect(prefixes).toContain('virtual-systems')
      expect(prefixes).toContain('operations')
      expect(prefixes).toContain('system-orphans')
      expect(prefixes).toContain('supd-status')
    })
  })
})
