// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, cleanup, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Routes, Route } from 'react-router'

vi.mock('@/components/ui/Toast', () => ({
  toast: { error: vi.fn(), success: vi.fn(), warning: vi.fn() },
}))

vi.mock('@/components/editor/MonacoEditor', () => ({
  MonacoEditor: ({ value, onChange }: { value: string; onChange: (v: string) => void }) => (
    <textarea data-testid="monaco-mock" value={value} onChange={(e) => onChange(e.target.value)} />
  ),
}))

vi.mock('@/components/ui/TaskToast', () => ({
  useTaskToast: () => ({ runExtension: vi.fn() }),
}))

const mockApiGet = vi.fn()
const mockApiPut = vi.fn()
const mockApiPost = vi.fn()

vi.mock('@/lib/api-client', async () => {
  const actual = await vi.importActual<typeof import('@/lib/api-client')>('@/lib/api-client')
  return {
    ...actual,
    apiGet: (...args: unknown[]) => mockApiGet(...args),
    apiPut: (...args: unknown[]) => mockApiPut(...args),
    apiPost: (...args: unknown[]) => mockApiPost(...args),
  }
})

import { ServiceDetail } from '@/pages/ServiceDetail'
import { toast } from '@/components/ui/Toast'

function renderServiceExtensionsTab() {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <MemoryRouter initialEntries={['/services/demo-svc?tab=extensions']}>
      <QueryClientProvider client={qc}>
        <Routes>
          <Route path="/services/:name" element={<ServiceDetail />} />
        </Routes>
      </QueryClientProvider>
    </MemoryRouter>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  mockApiGet.mockImplementation((path: string) => {
    if (path === '/api/services/demo-svc') {
      return Promise.resolve({
        name: 'demo-svc',
        status: 'ready',
        pid: 1234,
        uptime_seconds: 60,
        restart_count: 0,
        config: { command: ['sleep', '60'] },
      })
    }
    if (path === '/api/services/demo-svc/extensions') {
      return Promise.resolve([
        {
          name: 'svc-ext',
          version: '1.0.0',
          description: 'demo extension',
          enabled: true,
          display_state: 'active',
          concurrency: 'debounce:10s',
          run_count: 0,
          success_count: 0,
          fail_count: 0,
        },
      ])
    }
    if (path === '/api/services/demo-svc/extensions/svc-ext') {
      return Promise.resolve({
        config: {
          name: 'svc-ext',
          version: '1.0.0',
          description: 'demo extension',
          runtime: 'bash',
          entry: 'run.sh',
          timeout_seconds: 600,
          concurrency: 'debounce:10s',
          triggers: { on_demand: true },
        },
      })
    }
    if (path === '/api/runtimes') {
      return Promise.resolve({ runtimes: [] })
    }
    if (path === '/api/services/demo-svc/resources') {
      return Promise.resolve({
        cpu_percent: 1.2,
        memory_mb: 16.5,
        memory_percent: 0.5,
        disk_used_mb: 10,
        disk_total_mb: 1000,
        disk_percent: 1,
        process_count: 1,
      })
    }
    if (path === '/api/files') {
      return Promise.resolve({ path: 'services/demo-svc/env.yaml', content: '' })
    }
    if (path === '/api/services/demo-svc/history') {
      return Promise.resolve({ startup: [], death: [] })
    }
    return Promise.resolve({})
  })
  mockApiPut.mockResolvedValue({ ok: true })
  mockApiPost.mockResolvedValue({ ok: true })
})

afterEach(() => {
  cleanup()
})

describe('ServiceDetail 服务级扩展编辑弹窗 ConcurrencySelect 交互与校验（E-03-01）', () => {
  it('回显 debounce:10s，拦截超上限 5000 与小数 1.5 保存，修正为 20 后提交 debounce:20s', async () => {
    renderServiceExtensionsTab()

    // 打开服务级扩展编辑弹窗
    const editBtn = await screen.findByTitle('编辑扩展配置')
    fireEvent.click(editBtn)

    const dialog = await screen.findByRole('dialog', { name: '编辑扩展: svc-ext' })
    const secondsInput = (await within(dialog).findByLabelText('防抖秒数')) as HTMLInputElement
    expect(secondsInput.value).toBe('10')

    const saveBtn = within(dialog).getByRole('button', { name: /保存/ })

    // 1. 输入超上限 5000 -> 展示行内错误且拦截 PUT
    fireEvent.change(secondsInput, { target: { value: '5000' } })
    expect(within(dialog).getByText(/防抖秒数必须为 1–3600 之间的正整数/)).toBeTruthy()
    fireEvent.click(saveBtn)
    expect(mockApiPut).not.toHaveBeenCalled()
    expect(toast.error).toHaveBeenCalledWith(expect.stringContaining('并发策略无效'))

    // 2. 输入小数 1.5 -> 同样拦截 PUT
    fireEvent.change(secondsInput, { target: { value: '1.5' } })
    fireEvent.click(saveBtn)
    expect(mockApiPut).not.toHaveBeenCalled()

    // 3. 修改为合法 20 并保存 -> 提交 concurrency: 'debounce:20s'
    fireEvent.change(secondsInput, { target: { value: '20' } })
    fireEvent.click(saveBtn)
    await waitFor(() => {
      expect(mockApiPut).toHaveBeenCalledTimes(1)
    })
    expect(mockApiPut).toHaveBeenCalledWith(
      '/api/services/demo-svc/extensions/svc-ext',
      expect.objectContaining({ concurrency: 'debounce:20s' }),
      true,
    )
  })
})

describe('ServiceDetail 扩展列表 last_status 统一映射（F-04-01）', () => {
  it('使用 getTaskStatusMeta 渲染 killed/canceled/timeout 为中文标签与统一语义色标', async () => {
    mockApiGet.mockImplementation((path: string) => {
      if (path === '/api/services/demo-svc') {
        return Promise.resolve({
          name: 'demo-svc',
          status: 'ready',
          pid: 1234,
          uptime_seconds: 60,
          restart_count: 0,
          config: { command: ['sleep', '60'] },
        })
      }
      if (path === '/api/services/demo-svc/extensions') {
        return Promise.resolve([
          {
            name: 'ext-killed',
            version: '1.0.0',
            enabled: true,
            display_state: 'active',
            run_count: 1,
            success_count: 0,
            fail_count: 1,
            last_run_at: '2026-12-30T10:00:00Z',
            last_status: 'killed',
          },
          {
            name: 'ext-canceled',
            version: '1.0.0',
            enabled: true,
            display_state: 'active',
            run_count: 1,
            success_count: 0,
            fail_count: 0,
            last_run_at: '2026-12-30T10:01:00Z',
            last_status: 'canceled',
          },
          {
            name: 'ext-timeout',
            version: '1.0.0',
            enabled: true,
            display_state: 'active',
            run_count: 1,
            success_count: 0,
            fail_count: 1,
            last_run_at: '2026-12-30T10:02:00Z',
            last_status: 'timeout',
          },
        ])
      }
      if (path === '/api/runtimes') return Promise.resolve({ runtimes: [] })
      if (path === '/api/services/demo-svc/resources') {
        return Promise.resolve({
          cpu_percent: 0, memory_mb: 0, memory_percent: 0,
          disk_used_mb: 0, disk_total_mb: 1000, disk_percent: 0, process_count: 1,
        })
      }
      if (path === '/api/files') return Promise.resolve({ path: 'services/demo-svc/env.yaml', content: '' })
      if (path === '/api/services/demo-svc/history') return Promise.resolve({ startup: [], death: [] })
      return Promise.resolve({})
    })

    renderServiceExtensionsTab()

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
