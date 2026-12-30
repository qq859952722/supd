// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, cleanup } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router'

const { mockToast, mockApiGet, mockApiPut, mockApiPost, mockApiDelete } = vi.hoisted(() => ({
  mockToast: {
    error: vi.fn(),
    success: vi.fn(),
    warning: vi.fn(),
    info: vi.fn(),
  },
  mockApiGet: vi.fn(),
  mockApiPut: vi.fn(),
  mockApiPost: vi.fn(),
  mockApiDelete: vi.fn(),
}))

vi.mock('@/components/ui/Toast', () => ({
  toast: mockToast,
}))

vi.mock('@/lib/api-client', async () => {
  const actual = await vi.importActual<typeof import('@/lib/api-client')>('@/lib/api-client')
  return {
    ...actual,
    apiGet: (...args: unknown[]) => mockApiGet(...args),
    apiPut: (...args: unknown[]) => mockApiPut(...args),
    apiPost: (...args: unknown[]) => mockApiPost(...args),
    apiDelete: (...args: unknown[]) => mockApiDelete(...args),
  }
})

import SettingsPage, { validateSettingsBeforeSave } from '@/pages/Settings'
import * as SettingsModule from '@/pages/Settings'
import { TokenManager } from '@/components/settings/TokenManager'

function createBaseSettings(overrides: Record<string, unknown> = {}) {
  return {
    http_listen: ':7979',
    auth_mode: 'local_skip',
    auth_token_configured: true,
    local_networks: ['127.0.0.0/8'],
    log_level: 'info',
    log_max_size_mb: 10,
    log_max_files: 5,
    shutdown_grace_seconds: 30,
    extension_default_timeout_seconds: 600,
    extension_hard_limit_seconds: 1800,
    run_history_retention_seconds: 604800,
    file_history_versions: 50,
    max_upload_size_mb: 100,
    orphan_guard: {
      mode: 'auto',
      scan_interval_seconds: 0,
      confirm_seconds: 3,
      cleanup_on_service_stop: true,
      auto_action: 'reap_residual',
      grace_period_seconds: 30,
      kill_timeout_seconds: 5,
      notify_on_action: true,
      max_memory_mb: 0,
      max_lifetime_minutes: 0,
      max_orphan_count: 0,
      ignore_commands: ['dbus-daemon'],
    },
    storage_guard: {
      enabled: true,
      disk_warn_percent: 85,
      disk_critical_percent: 95,
      write_trigger_mb: 100,
      min_rescan_minutes: 15,
      default_service_quota_mb: 0,
    },
    env_files: ['env/00-base.yaml'],
    extension_dirs: ['extensions/'],
    defaults: {
      restart: {
        policy: 'always',
        backoff_ms: 1000,
        max_backoff_ms: 30000,
        multiplier: 2,
        max_retries: 0,
        reset_after_seconds: 300,
      },
    },
    ...overrides,
  }
}

function renderSettings(initialEntry = '/settings') {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <QueryClientProvider client={qc}>
        <main style={{ height: '600px', overflow: 'auto' }}>
          <SettingsPage />
        </main>
      </QueryClientProvider>
    </MemoryRouter>,
  )
}

function getInputNearLabel(labelMatcher: RegExp | string, index = 0): HTMLInputElement {
  const label = screen.getByText(labelMatcher)
  const container = label.closest('div')
  expect(container, `container for ${String(labelMatcher)}`).toBeTruthy()
  const inputs = container!.querySelectorAll('input')
  expect(inputs.length).toBeGreaterThan(index)
  return inputs[index] as HTMLInputElement
}

beforeEach(() => {
  vi.clearAllMocks()
  mockApiGet.mockImplementation((path: string) => {
    if (path === '/api/settings') return Promise.resolve(createBaseSettings())
    if (path === '/api/system/status') {
      return Promise.resolve({
        version: '0.4.1',
        start_time: '2026-12-30T00:00:00Z',
        uptime_seconds: 60,
        http_listen: ':7979',
        auth_mode: 'local_skip',
        work_dir: '/tmp/supd',
      })
    }
    if (path === '/api/runtimes') {
      return Promise.resolve({ runtimes: [] })
    }
    return Promise.resolve({})
  })
  mockApiPut.mockResolvedValue({ status: 'ok' })
})

afterEach(() => {
  cleanup()
})

describe('Batch Y4.1 — F-06-01: Settings 锚点顺序、Hash 定位、默认值与文案', () => {
  it('SETTINGS_SECTIONS 导出且与 DOM 区块 [id] 顺序严格一致（orphan/storage 位于 runtime 之后、about 之前）', async () => {
    const sections = (SettingsModule as { SETTINGS_SECTIONS?: ReadonlyArray<{ id: string; label: string }> })
      .SETTINGS_SECTIONS
    expect(sections).toBeDefined()
    const ids = sections!.map((s) => s.id)
    expect(ids.indexOf('orphan')).toBeGreaterThan(ids.indexOf('runtime'))
    expect(ids.indexOf('storage')).toBeGreaterThan(ids.indexOf('orphan'))
    expect(ids.indexOf('about')).toBeGreaterThan(ids.indexOf('storage'))

    const { container } = renderSettings('/settings')
    await screen.findByText('容器进程治理')

    // 侧栏按钮顺序必须与 SETTINGS_SECTIONS 一致
    const navButtons = Array.from(container.querySelectorAll('nav button')).map((b) => b.textContent?.trim())
    expect(navButtons).toEqual(sections!.map((s) => s.label))

    // 全部 13 个区块都应有 id，且 DOM 出现顺序与 SETTINGS_SECTIONS 一致
    const domSectionIds = Array.from(container.querySelectorAll('main [id]'))
      .map((el) => el.id)
      .filter((id) => ids.includes(id))
    expect(domSectionIds).toEqual(ids)
  })

  it('进入 /settings#orphan 后在数据挂载完成时调用 main.scrollTo 定位并高亮「进程治理」', async () => {
    const scrollToSpy = vi.fn()
    const rafSpy = vi.spyOn(window, 'requestAnimationFrame').mockImplementation((cb) => {
      cb(0)
      return 1
    })

    const { container } = renderSettings('/settings#orphan')
    const mainEl = container.querySelector('main') as HTMLElement
    mainEl.scrollTo = scrollToSpy

    await screen.findByText('容器进程治理')

    await waitFor(() => {
      expect(scrollToSpy).toHaveBeenCalled()
    })
    const orphanNavBtn = screen.getByRole('button', { name: '进程治理' })
    expect(orphanNavBtn.className).toContain('text-[var(--color-brand-primary)]')

    rafSpy.mockRestore()
  })

  it('缺省值对齐后端：confirm_seconds 兜底 3、log_max_files 兜底 5、ignore_commands 明确不支持通配符', async () => {
    mockApiGet.mockImplementation((path: string) => {
      if (path === '/api/settings') {
        return Promise.resolve({
          http_listen: ':7979',
          auth_mode: 'local_skip',
          auth_token_configured: true,
          local_networks: [],
          log_level: 'info',
          orphan_guard: {},
          storage_guard: {},
        })
      }
      if (path === '/api/system/status') {
        return Promise.resolve({ version: '0.4.1', start_time: '-', work_dir: '-' })
      }
      if (path === '/api/runtimes') return Promise.resolve({ runtimes: [] })
      return Promise.resolve({})
    })

    renderSettings('/settings')
    await screen.findByText('容器进程治理')

    const confirmInput = getInputNearLabel(/二次确认延迟/)
    expect(confirmInput.value).toBe('3')
    expect(confirmInput.min).toBe('1')
    expect(confirmInput.max).toBe('30')

    const logFilesInput = getInputNearLabel(/日志文件最大数量/)
    expect(logFilesInput.value).toBe('5')
    expect(logFilesInput.placeholder).toContain('5')

    const ignoreLabel = screen.getByText(/命令白名单/)
    expect(ignoreLabel.textContent).toContain('精确进程名')
    expect(ignoreLabel.textContent).toContain('不支持通配符')
    expect(ignoreLabel.textContent).not.toMatch(/(?<!不)支持通配符/)
  })

  it('无滚动条时触发 scroll 事件不会误把高亮跳至末项 about', async () => {
    const { container } = renderSettings('/settings')
    await screen.findByText('容器进程治理')

    const mainEl = container.querySelector('main') as HTMLElement
    // jsdom 默认 scrollHeight === clientHeight === 0（不可滚动）
    fireEvent.scroll(mainEl)

    const aboutNavBtn = screen.getByRole('button', { name: '关于' })
    expect(aboutNavBtn.className).not.toContain('text-[var(--color-brand-primary)]')
  })

  it('贴底态下点击「服务空间防爆盘」或访问 /settings#orphan 后异步 scroll 不得覆盖高亮为「关于」，手动 wheel 后立即恢复', async () => {
    const { container } = renderSettings('/settings')
    await screen.findByText('容器进程治理')

    const mainEl = container.querySelector('main') as HTMLElement
    mainEl.scrollTo = vi.fn()
    Object.defineProperty(mainEl, 'scrollHeight', { value: 2000, configurable: true })
    Object.defineProperty(mainEl, 'clientHeight', { value: 800, configurable: true })
    Object.defineProperty(mainEl, 'scrollTop', { value: 1200, writable: true, configurable: true })

    const storageNavBtn = screen.getByRole('button', { name: '服务空间防爆盘' })
    const aboutNavBtn = screen.getByRole('button', { name: '关于' })

    // 点击「服务空间防爆盘」后立即触发贴底 scroll，高亮必须保持在「服务空间防爆盘」
    fireEvent.click(storageNavBtn)
    fireEvent.scroll(mainEl)
    expect(storageNavBtn.className).toContain('text-[var(--color-brand-primary)]')
    expect(aboutNavBtn.className).not.toContain('text-[var(--color-brand-primary)]')

    // 用户主动滚轮后立即解除编程滚动锁，再次贴底 scroll 恢复高亮「关于」
    fireEvent.wheel(mainEl)
    fireEvent.scroll(mainEl)
    expect(aboutNavBtn.className).toContain('text-[var(--color-brand-primary)]')
  })

  it('TokenManager 文案说明 CLI 生成写入 config.yaml 热重载生效，不再提示离线生成后重启生效', () => {
    const qc = new QueryClient()
    render(
      <QueryClientProvider client={qc}>
        <TokenManager tokenConfigured authMode="local_skip" />
      </QueryClientProvider>,
    )
    expect(document.body.textContent).toContain('热重载自动生效')
    expect(document.body.textContent).not.toContain('离线生成后重启生效')
  })
})

describe('Batch Y4.1 — E-03-03 + K-04-01: Settings 数值输入清空不回弹与保存前全量校验', () => {
  it('清空 grace_period_seconds / disk_warn_percent 不回弹默认值，重输 15 得 15，清空保存时被拦截不发请求', async () => {
    renderSettings('/settings')
    await screen.findByText('容器进程治理')

    const graceInput = getInputNearLabel(/自动清理前宽限观察期/)
    const diskWarnInput = getInputNearLabel(/分区预警 \/ 紧急水位/, 0)

    expect(graceInput.value).toBe('30')
    expect(diskWarnInput.value).toBe('85')

    // 退格清空不回弹
    fireEvent.change(graceInput, { target: { value: '' } })
    expect(graceInput.value).toBe('')

    // 清空后直接点保存：必须拦截，不发 PUT /api/settings
    fireEvent.click(screen.getByRole('button', { name: /保存孤儿治理配置/ }))
    expect(mockApiPut).not.toHaveBeenCalled()
    expect(mockToast.error).toHaveBeenCalled()

    // 粘性错误横幅具备不透明背景底色且支持手动关闭与输入修改自动清空
    const alertBanner = screen.getByRole('alert')
    expect(alertBanner.className).toContain('bg-[var(--color-surface-primary)]')
    const dismissBtn = screen.getByRole('button', { name: '关闭错误提示' })
    fireEvent.click(dismissBtn)
    expect(screen.queryByRole('alert')).toBeNull()

    // 再次触发错误并修改输入 -> 横幅自动消失
    fireEvent.click(screen.getByRole('button', { name: /保存孤儿治理配置/ }))
    expect(screen.getByRole('alert')).toBeTruthy()
    fireEvent.change(graceInput, { target: { value: '15' } })
    expect(screen.queryByRole('alert')).toBeNull()
    expect(graceInput.value).toBe('15')

    // disk_warn_percent 同样清空不回弹，输入 70 -> '70'（非 '8570'）
    fireEvent.change(diskWarnInput, { target: { value: '' } })
    expect(diskWarnInput.value).toBe('')
    fireEvent.change(diskWarnInput, { target: { value: '70' } })
    expect(diskWarnInput.value).toBe('70')

    // 保存失败时同步清空 numericDrafts 并回滚为服务端真实值
    mockApiPut.mockRejectedValueOnce(new Error('backend rejected'))
    fireEvent.click(screen.getByRole('button', { name: /保存孤儿治理配置/ }))
    await waitFor(() => {
      expect(mockApiPut).toHaveBeenCalledTimes(1)
    })
    await waitFor(() => {
      expect(graceInput.value).toBe('30')
      expect(diskWarnInput.value).toBe('85')
    })
  })

  it('K-04-01: 8 个通用正数配置项传 0 或 NaN 必须全部拒绝', () => {
    const positiveFields = [
      'log_max_size_mb',
      'log_max_files',
      'shutdown_grace_seconds',
      'extension_default_timeout_seconds',
      'extension_hard_limit_seconds',
      'run_history_retention_seconds',
      'file_history_versions',
      'max_upload_size_mb',
    ] as const

    for (const field of positiveFields) {
      expect(
        validateSettingsBeforeSave({ [field]: 0 }, true)?.level,
        `${field}=0 should be rejected`,
      ).toBe('error')
      expect(
        validateSettingsBeforeSave({ [field]: Number.NaN }, true)?.level,
        `${field}=NaN should be rejected`,
      ).toBe('error')
    }
  })

  it('orphan_guard / storage_guard / defaults.restart 上下界与非法白名单全部与后端校验对齐', () => {
    // orphan_guard.confirm_seconds: 1..30
    expect(validateSettingsBeforeSave({ orphan_guard: { confirm_seconds: 0 } as never }, true)?.level).toBe('error')
    expect(validateSettingsBeforeSave({ orphan_guard: { confirm_seconds: 31 } as never }, true)?.level).toBe('error')
    expect(validateSettingsBeforeSave({ orphan_guard: { confirm_seconds: 3 } as never }, true)).toBeNull()

    // orphan_guard.kill_timeout_seconds: 1..60
    expect(validateSettingsBeforeSave({ orphan_guard: { kill_timeout_seconds: 0 } as never }, true)?.level).toBe('error')
    expect(validateSettingsBeforeSave({ orphan_guard: { kill_timeout_seconds: 61 } as never }, true)?.level).toBe('error')
    expect(validateSettingsBeforeSave({ orphan_guard: { kill_timeout_seconds: 60 } as never }, true)).toBeNull()

    // orphan_guard.scan_interval_seconds: 0 或 10..3600
    expect(validateSettingsBeforeSave({ orphan_guard: { scan_interval_seconds: 5 } as never }, true)?.level).toBe('error')
    expect(validateSettingsBeforeSave({ orphan_guard: { scan_interval_seconds: 3601 } as never }, true)?.level).toBe('error')
    expect(validateSettingsBeforeSave({ orphan_guard: { scan_interval_seconds: 0 } as never }, true)).toBeNull()
    expect(validateSettingsBeforeSave({ orphan_guard: { scan_interval_seconds: 10 } as never }, true)).toBeNull()

    // orphan_guard.ignore_commands: 拒绝通配符、路径与空白
    expect(validateSettingsBeforeSave({ orphan_guard: { ignore_commands: ['python*'] } as never }, true)?.level).toBe('error')
    expect(validateSettingsBeforeSave({ orphan_guard: { ignore_commands: ['/usr/bin/foo'] } as never }, true)?.level).toBe('error')
    expect(validateSettingsBeforeSave({ orphan_guard: { ignore_commands: ['dbus-daemon', 'gpg-agent'] } as never }, true)).toBeNull()

    // defaults.restart: backoff_ms >= 1, multiplier 整数 1..10, max_backoff_ms >= backoff_ms（允许 50/50 与后端一致）
    expect(validateSettingsBeforeSave({ defaults: { restart: { policy: 'always', backoff_ms: 0, max_backoff_ms: 30000, multiplier: 2, max_retries: 0, reset_after_seconds: 300 } } }, true)?.level).toBe('error')
    expect(validateSettingsBeforeSave({ defaults: { restart: { policy: 'always', backoff_ms: 1000, max_backoff_ms: 30000, multiplier: 1.5, max_retries: 0, reset_after_seconds: 300 } } }, true)?.level).toBe('error')
    expect(validateSettingsBeforeSave({ defaults: { restart: { policy: 'always', backoff_ms: 5000, max_backoff_ms: 1000, multiplier: 2, max_retries: 0, reset_after_seconds: 300 } } }, true)?.level).toBe('error')
    expect(validateSettingsBeforeSave({ defaults: { restart: { policy: 'always', backoff_ms: 50, max_backoff_ms: 50, multiplier: 2, max_retries: 0, reset_after_seconds: 300 } } }, true)).toBeNull()

    // storage_guard: min_rescan_minutes 1..1440, write_trigger_mb 10..102400
    expect(validateSettingsBeforeSave({ storage_guard: { min_rescan_minutes: 0 } as never }, true)?.level).toBe('error')
    expect(validateSettingsBeforeSave({ storage_guard: { min_rescan_minutes: 1441 } as never }, true)?.level).toBe('error')
    expect(validateSettingsBeforeSave({ storage_guard: { write_trigger_mb: 9 } as never }, true)?.level).toBe('error')
    expect(validateSettingsBeforeSave({ storage_guard: { min_rescan_minutes: 15, write_trigger_mb: 100 } as never }, true)).toBeNull()

    // 无上限字段（>= 0）错误文案无「必须在 >= 0 之间」语病
    const negMem = validateSettingsBeforeSave({ orphan_guard: { max_memory_mb: -1 } as never }, true)
    expect(negMem?.level).toBe('error')
    expect(negMem?.message).toContain('必须 >= 0')
    expect(negMem?.message).not.toContain('之间')
  })

  it('保存并发期间清空数字框，onSuccess 清空草稿后输入框仍显示空串而非回显默认值导致状态分裂', async () => {
    let resolveSave!: () => void
    mockApiPut.mockImplementationOnce(
      () => new Promise((resolve) => { resolveSave = () => resolve({ status: 'ok' }) }),
    )

    renderSettings('/settings')
    await screen.findByText('容器进程治理')

    const diskWarnInput = getInputNearLabel(/分区预警 \/ 紧急水位/, 0)
    expect(diskWarnInput.value).toBe('85')

    // 发起保存（挂起中），在保存进行期间清空输入框
    fireEvent.click(screen.getByRole('button', { name: /保存空间防爆盘配置/ }))
    await waitFor(() => expect(mockApiPut).toHaveBeenCalledTimes(1))

    fireEvent.change(diskWarnInput, { target: { value: '' } })
    expect(diskWarnInput.value).toBe('')

    // 保存完成清空 numericDrafts 后，因 formState 实际为 NaN，输入框必须保持空串而非假回显 '85'
    resolveSave()
    await waitFor(() => {
      expect(mockToast.success).toHaveBeenCalled()
    })
    expect(diskWarnInput.value).toBe('')
  })
})

describe('Batch Y4.3 — E-09-04: RuntimeSettings 删除上传运行时改用 <Dialog>', () => {
  it('点击删除上传运行时弹出 <Dialog>（零 window.confirm），按 Escape 取消，确认后调用 DELETE /api/runtimes/{alias}', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(true)
    mockApiGet.mockImplementation((path: string) => {
      if (path === '/api/settings') return Promise.resolve(createBaseSettings())
      if (path === '/api/system/status') {
        return Promise.resolve({ version: '0.4.1', start_time: '-', work_dir: '/tmp/supd' })
      }
      if (path === '/api/runtimes') {
        return Promise.resolve({
          runtimes: [
            { alias: 'custom-py', path: '/data/runtimes/custom-py', source: 'upload', available: true },
          ],
          default: 'custom-py',
        })
      }
      return Promise.resolve({})
    })
    mockApiDelete.mockResolvedValue({ status: 'ok' })

    renderSettings('/settings')
    await screen.findByText('custom-py')

    const deleteBtn = screen.getByTitle('删除运行时文件')
    fireEvent.click(deleteBtn)

    expect(confirmSpy).not.toHaveBeenCalled()
    const dialog = screen.getByRole('dialog')
    expect(dialog.textContent).toContain('custom-py')

    // Escape 关闭不触发删除
    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(mockApiDelete).not.toHaveBeenCalled()

    // 重新打开并点击确认
    fireEvent.click(deleteBtn)
    const dialog2 = screen.getByRole('dialog')
    const confirmBtn = Array.from(dialog2.querySelectorAll('button')).find((b) => b.textContent?.includes('确认删除'))
    expect(confirmBtn).toBeTruthy()
    fireEvent.click(confirmBtn!)

    await waitFor(() => {
      expect(mockApiDelete).toHaveBeenCalledWith('/api/runtimes/custom-py', true)
    })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

    confirmSpy.mockRestore()
  })
})

describe('Batch Y4.4 — G-03-01: ReloadConfigButton 重载后统一失效核心缓存', () => {
  it('点击「重载配置」成功调用 POST /api/reload 后失效 settings/services-list/extensions/cron/virtual-systems/operations 等缓存', async () => {
    mockApiPost.mockResolvedValueOnce({
      status: 'ok',
      services: 3,
      global_extensions: 2,
      scan_errors: 0,
    })

    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    })
    const spy = vi.spyOn(qc, 'invalidateQueries')

    render(
      <MemoryRouter initialEntries={['/settings']}>
        <QueryClientProvider client={qc}>
          <main>
            <SettingsPage />
          </main>
        </QueryClientProvider>
      </MemoryRouter>,
    )

    const reloadBtn = await screen.findByRole('button', { name: /重载配置/ })
    fireEvent.click(reloadBtn)

    await waitFor(() => {
      expect(mockApiPost).toHaveBeenCalledWith('/api/reload', undefined, true)
    })

    await waitFor(() => {
      const prefixes = spy.mock.calls.map((c) => (c[0] as { queryKey?: readonly unknown[] } | undefined)?.queryKey?.[0])
      expect(prefixes).toContain('settings')
      expect(prefixes).toContain('services-list')
      expect(prefixes).toContain('extensions')
      expect(prefixes).toContain('cron-extensions')
      expect(prefixes).toContain('virtual-systems')
      expect(prefixes).toContain('operations')
      expect(prefixes).toContain('settings-runtimes')
      expect(prefixes).toContain('system-orphans')
      expect(prefixes).toContain('supd-status')
      expect(prefixes).toContain('global-env')
    })
  })
})
