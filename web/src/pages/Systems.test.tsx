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

import { useAuthStore } from '@/stores/auth'
import SystemsPage from '@/pages/Systems'
import * as SystemsModule from '@/pages/Systems'

function renderSystems() {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <MemoryRouter>
      <QueryClientProvider client={qc}>
        <SystemsPage />
      </QueryClientProvider>
    </MemoryRouter>,
  )
}

class MockXMLHttpRequest {
  static instances: MockXMLHttpRequest[] = []
  method = ''
  url = ''
  headers: Record<string, string> = {}
  status = 0
  responseText = ''
  aborted = false
  upload = { onprogress: null as ((ev: ProgressEvent) => void) | null }
  onload: (() => void) | null = null
  onerror: (() => void) | null = null
  onabort: (() => void) | null = null

  constructor() {
    MockXMLHttpRequest.instances.push(this)
  }

  open(method: string, url: string) {
    this.method = method
    this.url = url
  }

  setRequestHeader(k: string, v: string) {
    this.headers[k] = v
  }

  send() {
    // controlled by tests
  }

  abort() {
    this.aborted = true
    this.onabort?.()
  }
}

const OriginalXHR = globalThis.XMLHttpRequest

beforeEach(() => {
  vi.clearAllMocks()
  MockXMLHttpRequest.instances = []
  globalThis.XMLHttpRequest = MockXMLHttpRequest as unknown as typeof XMLHttpRequest
  useAuthStore.getState().login('valid-token-123')
  mockApiGet.mockImplementation((path: string) => {
    if (path === '/api/systems') {
      return Promise.resolve({
        systems: [
          {
            name: 'debian-base',
            description: 'Debian 12',
            readonly: true,
            inherit_host_net_files: true,
            tmpfs_size_mb: 512,
            env: {},
            mounts: [],
            bound_services: [],
            disk_usage_bytes: 1024 * 1024,
            os_id: 'debian',
            os_name: 'Debian GNU/Linux 12',
          },
        ],
        isolation_supported: true,
      })
    }
    return Promise.resolve({})
  })
  mockApiPut.mockResolvedValue({ name: 'debian-base' })
})

afterEach(() => {
  cleanup()
  globalThis.XMLHttpRequest = OriginalXHR
})

describe('Batch Y4.1 — E-03-03: Systems XHR 401 登出、本地化错误与 tmpfs_size_mb 非回弹校验', () => {
  it('parseXhrErrorMessage 复用 ApiException 对已知错误码与空体 401 返回中文提示', () => {
    const fn = (SystemsModule as {
      parseXhrErrorMessage?: (status: number, responseText: string, fallback: string) => string
    }).parseXhrErrorMessage
    expect(fn).toBeDefined()

    const conflictMsg = fn!(
      409,
      JSON.stringify({ error: { code: 'SYSTEM_EXISTS', message: 'already exists' } }),
      '导入失败',
    )
    expect(conflictMsg).toContain('虚拟系统已存在')
    expect(conflictMsg).toContain('already exists')

    const empty401 = fn!(401, '', '导入失败')
    expect(empty401).toContain('认证失败')
  })

  it('XHR 上传收到 401 时必须调用 logout() 清除认证态并弹出本地化错误提示', async () => {
    renderSystems()

    const openBtn = await screen.findByRole('button', { name: /创建虚拟系统/ })
    fireEvent.click(openBtn)

    const dialog = screen.getByRole('dialog', { name: '创建虚拟系统' })
    const fileInput = dialog.querySelector('input[type="file"]') as HTMLInputElement
    expect(fileInput).toBeTruthy()
    const fakeTar = new File(['dummy'], 'alpine-rootfs.tar.gz', { type: 'application/gzip' })
    fireEvent.change(fileInput, { target: { files: [fakeTar] } })

    const form = dialog.querySelector('form') as HTMLFormElement
    fireEvent.submit(form)

    expect(MockXMLHttpRequest.instances).toHaveLength(1)
    const xhr = MockXMLHttpRequest.instances[0]
    xhr.status = 401
    xhr.responseText = JSON.stringify({ error: { code: 'AUTH_INVALID', message: 'token expired' } })
    xhr.onload?.()

    await waitFor(() => {
      expect(useAuthStore.getState().isAuthenticated).toBe(false)
    })
    expect(mockToast.error).toHaveBeenCalledWith(expect.stringContaining('认证失败'))
  })

  it('上传进行中关闭/卸载弹窗时主动 abort XHR，防止卸后状态更新泄漏', async () => {
    const { unmount } = renderSystems()

    const openBtn = await screen.findByRole('button', { name: /创建虚拟系统/ })
    fireEvent.click(openBtn)

    const dialog = screen.getByRole('dialog', { name: '创建虚拟系统' })
    const fileInput = dialog.querySelector('input[type="file"]') as HTMLInputElement
    fireEvent.change(fileInput, {
      target: { files: [new File(['dummy'], 'debian.tar.gz', { type: 'application/gzip' })] },
    })
    fireEvent.submit(dialog.querySelector('form') as HTMLFormElement)

    expect(MockXMLHttpRequest.instances).toHaveLength(1)
    const xhr = MockXMLHttpRequest.instances[0]
    unmount()
    expect(xhr.aborted).toBe(true)
  })

  it('M2 同层收敛：EditVirtualSystemDrawer 中 tmpfs_size_mb 清空不回弹 512，重输 256 得 256，越界/空值保存被拦截', async () => {
    renderSystems()

    const configBtn = await screen.findByRole('button', { name: /配置|编辑/ })
    fireEvent.click(configBtn)

    const label = await screen.findByText(/tmpfs_size_mb/)
    const input = label.closest('div')!.querySelector('input') as HTMLInputElement
    expect(input.value).toBe('512')

    // 清空不得回弹 512
    fireEvent.change(input, { target: { value: '' } })
    expect(input.value).toBe('')

    // 清空直接点保存必须拦截，不发 PUT 请求
    const saveBtn = screen.getByRole('button', { name: /保存/ })
    fireEvent.click(saveBtn)
    expect(mockApiPut).not.toHaveBeenCalled()
    expect(mockToast.error).toHaveBeenCalled()

    // 重输 256 得 256（非 512256），保存后提交真实数值 256
    fireEvent.change(input, { target: { value: '256' } })
    expect(input.value).toBe('256')
    fireEvent.click(saveBtn)
    await waitFor(() => {
      expect(mockApiPut).toHaveBeenCalledWith(
        '/api/systems/debian-base',
        expect.objectContaining({ tmpfs_size_mb: 256 }),
        true,
      )
    })
  })

  it('EditVirtualSystemDrawer 在接口返回 tmpfs_size_mb: 0 时兜底回显 512（对齐后端 EffectiveTmpfsSizeMB）', async () => {
    mockApiGet.mockImplementation((path: string) => {
      if (path === '/api/systems') {
        return Promise.resolve({
          systems: [
            {
              name: 'debian-zero',
              description: 'Zero tmpfs',
              readonly: true,
              inherit_host_net_files: true,
              tmpfs_size_mb: 0,
              env: {},
              mounts: [],
              bound_services: [],
              disk_usage_bytes: 1024,
              os_id: 'debian',
              os_name: 'Debian 12',
            },
          ],
          isolation_supported: true,
        })
      }
      return Promise.resolve({})
    })

    renderSystems()
    const configBtn = await screen.findByRole('button', { name: /配置|编辑/ })
    fireEvent.click(configBtn)

    const label = await screen.findByText(/tmpfs_size_mb/)
    const input = label.closest('div')!.querySelector('input') as HTMLInputElement
    expect(input.value).toBe('512')

    fireEvent.click(screen.getByRole('button', { name: /保存/ }))
    await waitFor(() => {
      expect(mockApiPut).toHaveBeenCalledWith(
        '/api/systems/debian-zero',
        expect.objectContaining({ tmpfs_size_mb: 512 }),
        true,
      )
    })
  })
})
