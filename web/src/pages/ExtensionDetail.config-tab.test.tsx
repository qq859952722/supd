// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, cleanup } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { useState } from 'react'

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

import { ConfigTab, type ExtConfigForm } from '@/pages/ExtensionDetail'
import { toast } from '@/components/ui/Toast'

const INITIAL_YAML = [
  'name: demo-ext',
  'version: "1.0.0"',
  'entry: run.sh',
  'enabled: true',
  '',
].join('\n')

function Wrapper() {
  const [draft, setDraft] = useState<string | null>(null)
  const [visualDraft, setVisualDraft] = useState<ExtConfigForm | null>(null)
  const [editMode, setEditMode] = useState<'visual' | 'yaml'>('visual')
  const [showTab, setShowTab] = useState(true)
  const [qc] = useState(() => new QueryClient({ defaultOptions: { queries: { retry: false } } }))
  return (
    <QueryClientProvider client={qc}>
      <button type="button" data-testid="toggle-tab" onClick={() => setShowTab((v) => !v)}>
        ToggleTab
      </button>
      {showTab && (
        <ConfigTab
          name="demo-ext"
          configPath="extensions/demo-ext/meta.yaml"
          draftYaml={draft}
          onDraftChange={setDraft}
          visualDraft={visualDraft}
          onVisualDraftChange={setVisualDraft}
          editMode={editMode}
          onEditModeChange={setEditMode}
        />
      )}
    </QueryClientProvider>
  )
}

let currentYaml = INITIAL_YAML

beforeEach(() => {
  vi.clearAllMocks()
  currentYaml = INITIAL_YAML
  mockApiGet.mockImplementation((path: string) => {
    if (path === '/api/files') {
      return Promise.resolve({ path: 'extensions/demo-ext/meta.yaml', content: currentYaml })
    }
    if (path === '/api/runtimes') {
      return Promise.resolve({ runtimes: [] })
    }
    return Promise.resolve({})
  })
  mockApiPutFile.mockResolvedValue({
    saved: true,
    reload_state: 'queued',
    requires_restart: 'unknown',
    warnings: [],
    errors: [],
  })
})

afterEach(() => {
  cleanup()
})

describe('ExtensionDetail ConfigTab 身份表单交互与校验（R5-1 回归）', () => {
  it('切到 UID 模式不会弹回 user、补充组允许输入逗号中间态、非法 UID 触发行内报错并拦截保存', async () => {
    render(<Wrapper />)

    // 等待初始配置加载完成
    const uidBtn = await screen.findByRole('button', { name: /按 UID（run_as_uid）/ })
    fireEvent.click(uidBtn)

    // 1. 点击 UID 模式后必须停留在 UID 模式（旧实现空 UID 会瞬间弹回 user）
    const groupsInput = screen.getByPlaceholderText('27, 100') as HTMLInputElement
    const uidInput = screen.getAllByPlaceholderText('1000')[0] as HTMLInputElement
    expect(uidInput).toBeTruthy()
    expect(groupsInput).toBeTruthy()

    // 2. 补充组输入带尾随逗号的中间态 "27," 不得被吞掉
    fireEvent.change(groupsInput, { target: { value: '27,' } })
    expect(groupsInput.value).toBe('27,')
    fireEvent.change(groupsInput, { target: { value: '27, 100' } })
    expect(groupsInput.value).toBe('27, 100')

    // 3. 输入非法 UID "-1"：不得被静默清空或弹回 user，必须展示行内报错并阻止保存与切 YAML
    fireEvent.change(uidInput, { target: { value: '-1' } })
    expect(uidInput.value).toBe('-1')
    expect(screen.getByText(/UID 必须为非负整数/)).toBeTruthy()

    // 尝试切换到 YAML 模式必须被拦截，防止静默丢弃非法字段
    fireEvent.click(screen.getByRole('button', { name: /YAML/ }))
    expect(screen.queryByTestId('monaco-mock')).toBeNull()
    expect(toast.error).toHaveBeenCalledWith(expect.stringContaining('请先修正身份参数再切换到 YAML 模式'))

    // 卸载并重新挂载 ConfigTab（模拟切 Overview 再切回 Config），未保存可视化修改必须保留（E-04-01）
    fireEvent.click(screen.getByTestId('toggle-tab'))
    expect(screen.queryByPlaceholderText('27, 100')).toBeNull()
    fireEvent.click(screen.getByTestId('toggle-tab'))
    const remountedUid = screen.getAllByPlaceholderText('1000')[0] as HTMLInputElement
    const remountedGroups = screen.getByPlaceholderText('27, 100') as HTMLInputElement
    expect(remountedUid.value).toBe('-1')
    expect(remountedGroups.value).toBe('27, 100')

    const saveBtn = screen.getByRole('button', { name: /保存/ })
    fireEvent.click(saveBtn)
    expect(mockApiPutFile).not.toHaveBeenCalled()
    expect(toast.error).toHaveBeenCalledWith(expect.stringContaining('身份参数无效'))

    // 4. 修正为合法 UID "1000" 后保存，必须提交包含 run_as_uid 与 run_as_groups 的 YAML
    fireEvent.change(remountedUid, { target: { value: '1000' } })
    fireEvent.click(saveBtn)
    await waitFor(() => {
      expect(mockApiPutFile).toHaveBeenCalledTimes(1)
    })
    const [savedPath, savedYaml] = mockApiPutFile.mock.calls[0]
    expect(savedPath).toBe('extensions/demo-ext/meta.yaml')
    expect(savedYaml).toContain('run_as_uid: 1000')
    expect(savedYaml).toContain('27')
    expect(savedYaml).toContain('100')
  })

  it('E-03-01: 加载 debounce:10s 回显并保存为 debounce:15s；非法秒数拦截切 YAML 与保存；切至防抖不写出字面量 debounce:Ns', async () => {
    currentYaml = [
      'name: demo-ext',
      'version: "1.0.0"',
      'entry: run.sh',
      'enabled: true',
      'concurrency: debounce:10s',
      '',
    ].join('\n')

    render(<Wrapper />)

    // 1. 回显 debounce:10s 的秒数 10
    const secondsInput = (await screen.findByLabelText('防抖秒数')) as HTMLInputElement
    expect(secondsInput.value).toBe('10')

    // 2. 输入非法秒数 0 -> 阻止切 YAML 且阻止保存
    fireEvent.change(secondsInput, { target: { value: '0' } })
    expect(screen.getByText(/防抖秒数必须为 1–3600 之间的正整数/)).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: /YAML/ }))
    expect(screen.queryByTestId('monaco-mock')).toBeNull()
    expect(toast.error).toHaveBeenCalledWith(expect.stringContaining('请先修正并发策略再切换到 YAML 模式'))

    fireEvent.click(screen.getByRole('button', { name: /保存/ }))
    expect(mockApiPutFile).not.toHaveBeenCalled()
    expect(toast.error).toHaveBeenCalledWith(expect.stringContaining('并发策略无效'))

    // 3. 输入超上限 5000 -> 同样拦截保存
    fireEvent.change(secondsInput, { target: { value: '5000' } })
    fireEvent.click(screen.getByRole('button', { name: /保存/ }))
    expect(mockApiPutFile).not.toHaveBeenCalled()

    // 4. 改为合法 15 并保存 -> 写出 concurrency: debounce:15s，不含字面量 debounce:Ns
    fireEvent.change(secondsInput, { target: { value: '15' } })
    fireEvent.click(screen.getByRole('button', { name: /保存/ }))
    await waitFor(() => {
      expect(mockApiPutFile).toHaveBeenCalledTimes(1)
    })
    const [, savedYaml] = mockApiPutFile.mock.calls[0]
    expect(savedYaml).toContain('concurrency: debounce:15s')
    expect(savedYaml).not.toContain('debounce:Ns')
  })

  it('E-03-01: 默认 replace 切至防抖后直接保存应写出合法 debounce:5s 而非字面量 debounce:Ns', async () => {
    render(<Wrapper />)

    const concurrencyTrigger = await screen.findByRole('button', { name: /并发策略/ })
    fireEvent.click(concurrencyTrigger)
    fireEvent.click(screen.getByRole('option', { name: /debounce/ }))

    fireEvent.click(screen.getByRole('button', { name: /保存/ }))
    await waitFor(() => {
      expect(mockApiPutFile).toHaveBeenCalledTimes(1)
    })
    const [, savedYaml] = mockApiPutFile.mock.calls[0]
    expect(savedYaml).toContain('concurrency: debounce:5s')
    expect(savedYaml).not.toContain('debounce:Ns')
  })
})
