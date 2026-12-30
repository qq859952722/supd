// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, cleanup } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Routes, Route } from 'react-router'

const { mockApiGet, mockApiPutFile, mockApiPost, mockToast } = vi.hoisted(() => ({
  mockApiGet: vi.fn(),
  mockApiPutFile: vi.fn(),
  mockApiPost: vi.fn(),
  mockToast: { error: vi.fn(), success: vi.fn(), warning: vi.fn(), info: vi.fn() },
}))

vi.mock('@/components/ui/Toast', () => ({
  toast: mockToast,
}))

vi.mock('@/components/editor/MonacoEditor', () => ({
  MonacoEditor: ({ value, onChange }: { value: string; onChange: (v: string) => void }) => (
    <textarea data-testid="monaco-mock" value={value} onChange={(e) => onChange(e.target.value)} />
  ),
}))

vi.mock('@/components/ui/TaskToast', () => ({
  useTaskToast: () => ({ runExtension: vi.fn() }),
}))

vi.mock('@/lib/api-client', async () => {
  const actual = await vi.importActual<typeof import('@/lib/api-client')>('@/lib/api-client')
  return {
    ...actual,
    apiGet: (...args: unknown[]) => mockApiGet(...args),
    apiPutFile: (...args: unknown[]) => mockApiPutFile(...args),
    apiPost: (...args: unknown[]) => mockApiPost(...args),
  }
})

import { ServiceDetail } from '@/pages/ServiceDetail'

function renderServiceTab(tab: string) {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <MemoryRouter initialEntries={[`/services/demo-svc?tab=${tab}`]}>
      <QueryClientProvider client={qc}>
        <Routes>
          <Route path="/services/:name" element={<ServiceDetail />} />
        </Routes>
      </QueryClientProvider>
    </MemoryRouter>,
  )
}

function baseServiceResponse() {
  return {
    name: 'demo-svc',
    status: 'ready',
    pid: 1234,
    uptime_seconds: 60,
    restart_count: 0,
    config_path: 'services/demo-svc/service.yaml',
    config: { command: ['sleep', '60'] },
  }
}

beforeEach(() => {
  vi.clearAllMocks()
  mockApiPutFile.mockResolvedValue({ ok: true })
  mockApiPost.mockResolvedValue({ ok: true })
})

afterEach(() => {
  cleanup()
})

describe('Batch Y4.4 — E-01-01: ServiceDetail 子查询错误态与禁保存防线', () => {
  it('配置 YAML 加载失败时展示错误横幅、禁用校验/保存并隐藏编辑器，点击重试后恢复', async () => {
    let shouldFailYaml = true
    mockApiGet.mockImplementation((path: string, params?: Record<string, unknown>) => {
      if (path === '/api/services/demo-svc') return Promise.resolve(baseServiceResponse())
      if (path === '/api/files' && params?.path === 'services/demo-svc/service.yaml') {
        if (shouldFailYaml) return Promise.reject(new Error('500 read yaml failed'))
        return Promise.resolve({ path: 'services/demo-svc/service.yaml', content: 'name: demo-svc\ncommand:\n  - sleep\n  - "60"\n' })
      }
      if (path === '/api/files') return Promise.resolve({ path: 'services/demo-svc/env.yaml', content: '' })
      if (path === '/api/services/demo-svc/history') return Promise.resolve({ entries: [] })
      if (path === '/api/services/demo-svc/deaths') return Promise.resolve({ entries: [] })
      if (path === '/api/services/demo-svc/extensions') return Promise.resolve([])
      if (path === '/api/runtimes') return Promise.resolve({ runtimes: [] })
      if (path === '/api/services/demo-svc/resources') {
        return Promise.resolve({ cpu_percent: 0, memory_mb: 0, memory_percent: 0, disk_used_mb: 0, disk_total_mb: 100, disk_percent: 0, process_count: 1 })
      }
      return Promise.resolve({})
    })

    renderServiceTab('config')

    await screen.findByText(/配置文件加载失败/)
    // 切到 YAML 模式验证「校验」「保存」按钮均禁用，且编辑器未渲染
    fireEvent.click(screen.getByRole('button', { name: 'YAML编辑' }))
    expect((screen.getByRole('button', { name: '校验' }) as HTMLButtonElement).disabled).toBe(true)
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(true)
    expect(screen.queryByTestId('monaco-mock')).toBeNull()
    expect(mockApiPutFile).not.toHaveBeenCalled()

    // 点击重试恢复
    shouldFailYaml = false
    fireEvent.click(screen.getByRole('button', { name: '重试' }))

    const editor = (await screen.findByTestId('monaco-mock')) as HTMLTextAreaElement
    await waitFor(() => expect(editor.value).toContain('name: demo-svc'))
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(false)
  })

  it('可视化编辑模式下加载失败后点击重试，ServiceForm 不得提前空挂载，应正确回显服务名与启动命令', async () => {
    let shouldFailYaml = true
    mockApiGet.mockImplementation((path: string, params?: Record<string, unknown>) => {
      if (path === '/api/services/demo-svc') return Promise.resolve(baseServiceResponse())
      if (path === '/api/files' && params?.path === 'services/demo-svc/service.yaml') {
        if (shouldFailYaml) return Promise.reject(new Error('500 read yaml failed'))
        return Promise.resolve({
          path: 'services/demo-svc/service.yaml',
          content: 'name: demo-svc\ncommand:\n  - sleep\n  - "60"\n',
        })
      }
      if (path === '/api/files') return Promise.resolve({ path: 'services/demo-svc/env.yaml', content: '' })
      if (path === '/api/services/demo-svc/history') return Promise.resolve({ entries: [] })
      if (path === '/api/services/demo-svc/deaths') return Promise.resolve({ entries: [] })
      if (path === '/api/services/demo-svc/extensions') return Promise.resolve([])
      if (path === '/api/runtimes') return Promise.resolve({ runtimes: [] })
      if (path === '/api/systems') return Promise.resolve({ systems: [] })
      if (path === '/api/services/demo-svc/resources') {
        return Promise.resolve({ cpu_percent: 0, memory_mb: 0, memory_percent: 0, disk_used_mb: 0, disk_total_mb: 100, disk_percent: 0, process_count: 1 })
      }
      return Promise.resolve({})
    })

    // 切到「可视化编辑」模式（默认初始为 yaml）
    renderServiceTab('config')

    await screen.findByText(/配置文件加载失败/)
    fireEvent.click(screen.getByRole('button', { name: '可视化编辑' }))
    expect(screen.queryByDisplayValue('demo-svc')).toBeNull()

    // 点击重试恢复 YAML，ServiceForm 必须等到 configInitialized 为 true 后挂载并正确回显
    shouldFailYaml = false
    fireEvent.click(screen.getByRole('button', { name: '重试' }))

    await screen.findByDisplayValue('demo-svc')
    await screen.findByDisplayValue('sleep 60')
    expect(screen.queryByText(/配置文件加载失败/)).toBeNull()
  })

  it('启动历史与死亡历史查询失败时渲染错误横幅（非暂无数据），点击各自重试后恢复', async () => {
    let failHistory = true
    let failDeaths = true
    mockApiGet.mockImplementation((path: string) => {
      if (path === '/api/services/demo-svc') return Promise.resolve(baseServiceResponse())
      if (path === '/api/services/demo-svc/history') {
        if (failHistory) return Promise.reject(new Error('500 history failed'))
        return Promise.resolve({
          entries: [{ time: '2026-12-30T10:00:00Z', pid: 2222, duration_seconds: 120, exit_code: 0, reason: 'manual' }],
        })
      }
      if (path === '/api/services/demo-svc/deaths') {
        if (failDeaths) return Promise.reject(new Error('500 deaths failed'))
        return Promise.resolve({
          entries: [{ time: '2026-12-30T09:00:00Z', pid: 3333, duration_seconds: 5, exit_code: 137, reason: 'oom' }],
        })
      }
      if (path === '/api/files') return Promise.resolve({ path: 'services/demo-svc/service.yaml', content: 'name: demo-svc\n' })
      if (path === '/api/services/demo-svc/extensions') return Promise.resolve([])
      if (path === '/api/runtimes') return Promise.resolve({ runtimes: [] })
      if (path === '/api/services/demo-svc/resources') {
        return Promise.resolve({ cpu_percent: 0, memory_mb: 0, memory_percent: 0, disk_used_mb: 0, disk_total_mb: 100, disk_percent: 0, process_count: 1 })
      }
      return Promise.resolve({})
    })

    renderServiceTab('history')

    await screen.findByText('加载启动历史失败')
    await screen.findByText('加载死亡历史失败')
    expect(screen.queryByText('暂无数据')).toBeNull()

    failHistory = false
    failDeaths = false
    const retryButtons = screen.getAllByRole('button', { name: '重试' })
    expect(retryButtons.length).toBe(2)
    fireEvent.click(retryButtons[0]!)
    fireEvent.click(retryButtons[1]!)

    await screen.findByText('2222')
    await screen.findByText('3333')
    expect(screen.queryByText('加载启动历史失败')).toBeNull()
    expect(screen.queryByText('加载死亡历史失败')).toBeNull()
  })
})
