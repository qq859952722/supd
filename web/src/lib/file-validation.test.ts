import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'

vi.mock('@/components/ui/Toast', () => ({
  toast: { error: vi.fn(), success: vi.fn(), warning: vi.fn() },
}))

import { ApiException, apiPutFile } from '@/lib/api-client'
import { extractFileValidationErrors, describeSaveFailure } from '@/lib/file-validation'
import { toast } from '@/components/ui/Toast'

// 后端 PUT /api/files 422 契约的真实 JSON（internal/api/file_handler.go:59-66 / 188-195）。
// 这是跨层契约断链的关键用例：顶层没有 error/code/message，只有 saved:false 与 errors[]。
const BACKEND_422_BODY = {
  saved: false,
  reload_state: 'skipped',
  requires_restart: 'unknown',
  warnings: [] as string[],
  errors: [
    { line: 3, column: 5, message: 'unknown field: bogus' },
    { line: 7, column: 1, message: 'version must be a string' },
  ],
}

beforeEach(() => {
  vi.stubGlobal('window', { location: { origin: 'http://localhost:7979' } })
  vi.stubGlobal('fetch', vi.fn())
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.clearAllMocks()
})

describe('PUT /api/files 422 契约（R4-1 跨层）', () => {
  it('apiPutFile 在 422 时抛出携带逐行 errors 的 ApiException（不再丢消息）', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(
      new Response(JSON.stringify(BACKEND_422_BODY), {
        status: 422,
        headers: { 'Content-Type': 'application/json' },
      }),
    )

    let caught: unknown
    await apiPutFile('services/demo/service.yaml', 'bad: yaml', true).catch((e) => { caught = e })

    expect(caught).toBeInstanceOf(ApiException)
    const err = caught as ApiException
    expect(err.status).toBe(422)
    expect(err.code).toBe('FILE_VALIDATION_FAILED')
    // 消息必须包含行号信息（旧实现为空 message）
    expect(err.message).toContain('第 3 行')
    expect(err.message).toContain('unknown field: bogus')
    // 逐行错误必须完整保留在 details.errors（EditorTabs 标红的数据来源）
    const details = err.details as { errors: Array<{ line?: number; message: string }> }
    expect(details.errors).toHaveLength(2)
    expect(details.errors[0]).toMatchObject({ line: 3, column: 5, message: 'unknown field: bogus' })
  })

  it('extractFileValidationErrors 能从该异常提取出行内 marker 数据', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(
      new Response(JSON.stringify(BACKEND_422_BODY), { status: 422 }),
    )
    let caught: unknown
    await apiPutFile('p', 'c', true).catch((e) => { caught = e })
    const issues = extractFileValidationErrors(caught)
    expect(issues).toEqual([
      { line: 3, column: 5, message: 'unknown field: bogus' },
      { line: 7, column: 1, message: 'version must be a string' },
    ])
  })

  it('describeSaveFailure 生成含行号的中文失败提示（ServiceDetail/ExtensionDetail 使用）', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(
      new Response(JSON.stringify(BACKEND_422_BODY), { status: 422 }),
    )
    let caught: unknown
    await apiPutFile('p', 'c', true).catch((e) => { caught = e })
    const msg = describeSaveFailure(caught, '保存配置失败')
    expect(msg).toContain('保存配置失败')
    expect(msg).toContain('第 3 行')
    expect(msg).toContain('第 7 行')
  })

  it('success 200 响应仍正常返回 FileWriteResponse（不回归）', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(
      new Response(JSON.stringify({
        saved: true, reload_state: 'queued', requires_restart: 'unknown', warnings: [], errors: [],
      }), { status: 200 }),
    )
    const res = await apiPutFile('services/demo/service.yaml', 'ok: true', true)
    expect(res.saved).toBe(true)
    expect(res.reload_state).toBe('queued')
    expect(res.errors).toEqual([])
  })

  it('通用 {"error":{...}} 错误形态不被误判为文件校验（走原有错误分支）', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(
      new Response(JSON.stringify({ error: { code: 'FILE_NOT_FOUND', message: 'file not found' } }), { status: 404 }),
    )
    let caught: unknown
    await apiPutFile('p', 'c', true).catch((e) => { caught = e })
    const err = caught as ApiException
    expect(err.code).toBe('FILE_NOT_FOUND')
    expect(err.message).toContain('文件不存在')
    // 不得被当成 422 校验失败
    expect(err.code).not.toBe('FILE_VALIDATION_FAILED')
  })

  it('silent=true 时不弹全局 toast（由调用方本地提示）', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(
      new Response(JSON.stringify(BACKEND_422_BODY), { status: 422 }),
    )
    await apiPutFile('p', 'c', true).catch(() => {})
    expect(toast.error).not.toHaveBeenCalled()
  })
})

describe('describeSaveFailure 回退', () => {
  it('非 ApiException 时回退到通用文案', () => {
    expect(describeSaveFailure(new Error('boom'), '保存失败')).toBe('保存失败')
  })

  it('ApiException 无 errors 时使用其 message', () => {
    const e = new ApiException(500, { code: 'INTERNAL_ERROR', message: 'server exploded' })
    expect(describeSaveFailure(e, '保存失败')).toContain('服务器内部错误')
  })
})
