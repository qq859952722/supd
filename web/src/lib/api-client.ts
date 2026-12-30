// REQ-I-001~005: API客户端封装
// RESTful资源导向、JSON响应、Bearer token认证、统一错误处理

import { useAuthStore } from '@/stores/auth'
import { toast } from '@/components/ui/Toast'

/** API错误结构 (REQ-I-005: code/message/details) */
export interface ApiError {
  code: string
  message: string
  details?: Record<string, unknown>
}

/** REQ-D-009: 错误码 → 中文提示映射表 */
const errorCodeMessages: Record<string, string> = {
  AUTH_REQUIRED: '认证失败：未提供有效的 Token',
  AUTH_INVALID: '认证失败：Token 无效或已失效',
  SERVICE_NOT_FOUND: '服务不存在',
  SERVICE_EXISTS: '服务已存在',
  SERVICE_RUNNING: '服务运行中，无法执行此操作',
  SERVICE_BUSY: '请求并发超限，请稍后重试',
  DEPENDENCY_CYCLE: '服务依赖存在循环引用',
  DEPENDENCY_MISSING: '依赖服务缺失',
  SERVICE_CONFIG_INVALID: '服务配置校验失败',
  RUNTIME_NOT_FOUND: '运行时未找到',
  RUNTIME_NOT_EXECUTABLE: '运行时路径不可执行',
  RUNTIME_USER_NOT_FOUND: '运行时指定的用户不存在',
  EXTENSION_NOT_FOUND: '扩展不存在',
  EXTENSION_FAILED: '扩展运行失败',
  RUN_NOT_FOUND: '任务不存在',
  RUN_ALREADY_DONE: '任务已完成，无法取消',
  FILE_NOT_FOUND: '文件不存在',
  FILE_PERMISSION: '文件权限不足',
  FILE_TOO_LARGE: '文件大小超过上传限制',
  FILE_ACCESS_DENIED: '文件访问被拒绝',
  SYSTEM_NOT_FOUND: '虚拟系统不存在',
  SYSTEM_EXISTS: '虚拟系统已存在',
  SYSTEM_IN_USE: '虚拟系统正被服务使用，无法删除',
  ISOLATION_UNSUPPORTED: '当前环境不支持隔离运行（需 Linux 且具备 CAP_SYS_ADMIN 权限）',
  INVALID_REQUEST: '请求参数错误',
  INTERNAL_ERROR: '服务器内部错误，请查看服务端日志',
  NOT_FOUND: '接口不存在',
  METHOD_NOT_ALLOWED: '请求方法不被允许',
  // P-01-03: fetch 网络错误（supd 不可达）
  NETWORK_ERROR: '网络连接失败，请检查 supd 服务是否运行',
}

/** 根据错误码获取中文提示，未匹配时返回 undefined */
export function getLocalizedErrorMessage(code: string): string | undefined {
  return errorCodeMessages[code]
}

export class ApiException extends Error {
  code: string
  details?: Record<string, unknown>
  status: number

  constructor(status: number, error: ApiError) {
    // P-01-01 / E-02-001 修复：保留后端具体 error.message（若与通用提示不同则拼接），避免丢失关键排障信息
    const localized = error.code ? getLocalizedErrorMessage(error.code) : undefined
    const msg =
      localized && error.message && error.message !== localized
        ? `${localized}: ${error.message}`
        : (localized ?? error.message)
    super(msg)
    this.name = 'ApiException'
    this.code = error.code
    this.details = error.details
    this.status = status
  }
}

function getToken(): string | null {
  return useAuthStore.getState().token
}

function buildHeaders(custom?: HeadersInit): HeadersInit {
  const headers: Record<string, string> = {
    'Content-Type': 'application/json',
  }
  const token = getToken()
  if (token) {
    headers['Authorization'] = `Bearer ${token}`
  }
  if (custom instanceof Headers) {
    custom.forEach((value, key) => { headers[key] = value })
  } else if (custom) {
    Object.entries(custom).forEach(([key, value]) => {
      if (typeof value === 'string') headers[key] = value
    })
  }
  return headers
}

/**
 * P-01-03: 包装 fetch，捕获网络错误（TypeError: Failed to fetch）并转换为中文 ApiException。
 * 当 supd 后端不可达时，浏览器 fetch 抛出英文 TypeError，此处统一转换为 NETWORK_ERROR。
 */
async function safeFetch(input: RequestInfo | URL, init?: RequestInit, silent = false): Promise<Response> {
  try {
    return await fetch(input, init)
  } catch (err) {
    // E-02-001: 用户主动取消的请求（AbortError）不视为网络错误，向上抛出由调用方处理
    if (err instanceof Error && err.name === 'AbortError') {
      throw err
    }
    // 网络断开时 fetch 抛 TypeError("Failed to fetch")，统一转换为中文 NETWORK_ERROR
    const apiError = new ApiException(0, {
      code: 'NETWORK_ERROR',
      message: '网络连接失败，请检查 supd 服务是否运行',
    })
    if (!silent) {
      toast.error(apiError.message)
    }
    throw apiError
  }
}

/** 单条逐行校验错误（与后端 ValidationError JSON 对齐）。 */
export interface FileValidationIssue {
  line?: number
  column?: number
  message: string
}

/** 从未知数组归一化逐行校验错误（过滤无 message 的脏数据，与 file-validation.ts 单一真相源）。 */
export function normalizeFileValidationIssues(raw: unknown): FileValidationIssue[] {
  if (!Array.isArray(raw)) return []
  const out: FileValidationIssue[] = []
  for (const item of raw) {
    if (!item || typeof item !== 'object') continue
    const e = item as Record<string, unknown>
    if (typeof e.message !== 'string' || e.message === '') continue
    out.push({
      line: typeof e.line === 'number' ? e.line : undefined,
      column: typeof e.column === 'number' ? e.column : undefined,
      message: e.message,
    })
  }
  return out
}

/** 将逐行校验错误格式化为含行号的中文摘要（最多展示前 3 条，超出附总数）。 */
export function formatFileValidationSummary(issues: FileValidationIssue[], emptyFallback = '文件内容校验失败'): string {
  if (issues.length === 0) return emptyFallback
  const head = issues
    .slice(0, 3)
    .map((e) => (e.line && e.line > 0 ? `第 ${e.line} 行：${e.message}` : e.message))
    .join('；')
  const more = issues.length > 3 ? `（共 ${issues.length} 处）` : ''
  return `${head}${more}`
}

/**
 * 识别 PUT /api/files 的 422 FileWriteResponse 形态并归一化为逐行错误数组。
 * 返回 null 表示该响应体不是文件校验失败形态（走通用错误分支）。
 */
function extractFileValidationPayload(body: unknown): FileValidationIssue[] | null {
  if (!body || typeof body !== 'object' || Array.isArray(body)) return null
  const rec = body as Record<string, unknown>
  // 顶层必须声明 saved:false 且带 errors 数组（区别于 {"error":{...}} 通用错误形态）
  if (rec.saved !== false || !Array.isArray(rec.errors)) return null
  // saved:false 且 errors 为空也视为校验失败（避免静默成功）
  return normalizeFileValidationIssues(rec.errors)
}

/** 保存文件（PUT /api/files）的统一入口：422 校验失败时抛出携带 errors 的 ApiException。 */
export async function apiPutFile(
  path: string,
  content: string,
  silent = false,
): Promise<FileWriteResponse> {
  return apiPut<FileWriteResponse>('/api/files?path=' + encodeURIComponent(path), { content }, silent)
}

/** PUT /api/files 成功响应（也与 422 FileWriteResponse 同构，仅 saved 不同）。 */
export interface FileWriteResponse {
  saved: boolean
  reload_state: string
  requires_restart?: string
  warnings: string[]
  errors: Array<{ line?: number; column?: number; message: string }>
}

async function handleResponse<T>(response: Response, silent = false): Promise<T> {
  if (response.status === 204) {
    return undefined as T
  }

  // E-02-002 修复：容错解析非 JSON 响应体（如反代 HTML 502/504），避免裸抛 SyntaxError
  const rawText = await response.text()
  let body: unknown = undefined
  if (rawText) {
    try {
      body = JSON.parse(rawText)
    } catch {
      body = { code: response.ok ? '' : 'INTERNAL_ERROR', message: rawText.slice(0, 200) }
    }
  }

  if (!response.ok) {
    if (response.status === 401) {
      // token失效，清除认证状态
      useAuthStore.getState().logout()
    }
    // PUT /api/files 422 契约特例：后端返回顶层 FileWriteResponse
    //   { saved:false, errors:[{line,column,message}], warnings:[] }，没有 error/code/message。
    //   若不在此显式识别，ApiException 会拿到空 message 且 details 丢失逐行错误，
    //   导致 EditorTabs 的行内标红与保存失败原因全部失效（跨层契约断裂）。
    //   仅限 422：其他状态码即便碰巧含 saved/errors 字段也走通用错误分支，杜绝误判。
    if (response.status === 422) {
      const fileValidationErrors = extractFileValidationPayload(body)
      if (fileValidationErrors) {
        const err = new ApiException(response.status, {
          code: 'FILE_VALIDATION_FAILED',
          message: formatFileValidationSummary(fileValidationErrors),
          details: {
            saved: (body as { saved?: unknown }).saved,
            errors: fileValidationErrors,
            warnings: (body as { warnings?: unknown }).warnings,
          },
        })
        if (!silent) {
          toast.error(err.message)
        }
        throw err
      }
    }
    // P-01-01: 后端错误响应格式为 {"error": {"code":..., "message":..., "details":...}}
    // 兼容直接返回错误对象的场景
    const errorObj: ApiError = (body && typeof body === 'object' && 'error' in body && body.error && typeof body.error === 'object')
      ? (body as { error: ApiError }).error
      : (body && typeof body === 'object' ? body as ApiError : { code: 'INTERNAL_ERROR', message: `请求失败 (${response.status})` })
    const err = new ApiException(response.status, errorObj)
    // 全局错误提示：非silent且非401错误展示 toast
    if (!silent && response.status !== 401) {
      toast.error(err.message || `请求失败 (${response.status})`)
    }
    throw err
  }

  return body as T
}

/** 带认证头的上传请求（FormData / 二进制），统一错误处理与 401 登出 */
export async function apiUpload<T>(
  url: string,
  body: FormData | BodyInit,
  silent = false,
  extraHeaders?: Record<string, string>,
): Promise<T> {
  const headers: Record<string, string> = { ...(extraHeaders ?? {}) }
  const token = getToken()
  if (token) {
    headers['Authorization'] = `Bearer ${token}`
  }
  const response = await safeFetch(url, { method: 'POST', headers, body }, silent)
  return handleResponse<T>(response, silent)
}

/** 带认证头的原始响应请求（用于文件导出/二进制下载） */
export async function apiFetchRaw(url: string, init?: RequestInit): Promise<Response> {
  const headers: Record<string, string> = {}
  const token = getToken()
  if (token) {
    headers['Authorization'] = `Bearer ${token}`
  }
  if (init?.headers && !(init.headers instanceof Headers) && !Array.isArray(init.headers)) {
    Object.assign(headers, init.headers)
  }
  return safeFetch(url, { ...init, headers }, true)
}

/** REQ-I-001: GET请求 */
export async function apiGet<T>(
  path: string,
  params?: Record<string, string | number | boolean | undefined>,
  silent = false,
): Promise<T> {
  const url = new URL(path, window.location.origin)
  if (params) {
    Object.entries(params).forEach(([key, value]) => {
      if (value !== undefined) {
        url.searchParams.set(key, String(value))
      }
    })
  }
  const response = await safeFetch(url.pathname + url.search, {
    method: 'GET',
    headers: buildHeaders(),
  }, silent)
  return handleResponse<T>(response, silent)
}

/** REQ-I-002: POST请求（创建资源） */
export async function apiPost<T>(path: string, body?: unknown, silent = false): Promise<T> {
  const response = await safeFetch(path, {
    method: 'POST',
    headers: buildHeaders(),
    body: body !== undefined ? JSON.stringify(body) : undefined,
  }, silent)
  return handleResponse<T>(response, silent)
}

/** REQ-I-003: PUT请求（更新资源） */
export async function apiPut<T>(path: string, body?: unknown, silent = false): Promise<T> {
  const response = await safeFetch(path, {
    method: 'PUT',
    headers: buildHeaders(),
    body: body !== undefined ? JSON.stringify(body) : undefined,
  }, silent)
  return handleResponse<T>(response, silent)
}

/** REQ-I-004: DELETE请求 */
export async function apiDelete<T>(path: string, silent = false): Promise<T> {
  const response = await safeFetch(path, {
    method: 'DELETE',
    headers: buildHeaders(),
  }, silent)
  return handleResponse<T>(response, silent)
}

/** 长轮询专用GET (REQ-I-001: 30秒挂起) */
export async function apiLongPoll<T>(path: string, params?: Record<string, string | number | boolean | undefined>, signal?: AbortSignal): Promise<T> {
  const url = new URL(path, window.location.origin)
  if (params) {
    Object.entries(params).forEach(([key, value]) => {
      if (value !== undefined) {
        url.searchParams.set(key, String(value))
      }
    })
  }
  // 长轮询静默模式：挂起期间服务重启/网络抖动/503 超限属预期场景，
  // 由调用方（轮询 hook）自行退避重试，不走全局 toast（否则形成错误风暴）。
  const response = await safeFetch(url.pathname + url.search, {
    method: 'GET',
    headers: buildHeaders(),
    signal,
  }, true)
  return handleResponse<T>(response, true)
}

// ---------------------------------------------------------------
// 操作中心 + 通知中心 API 类型与方法
// 字段契约以后端真实 JSON 为准（snake_case，时间戳为 epoch 毫秒 number）。
// ---------------------------------------------------------------

/** store_error 可观测错误态（仅允许此对象或 null，不暴露底层细节）。 */
export interface StoreError {
  code: string
}

/** 操作卡片的上次执行摘要（§5 state 语义）。 */
export interface LastExecution {
  execution_id: string
  created_at: number
  state: 'running' | 'interrupted' | 'finished'
  result?: 'success' | 'failed'
}

export interface GlobalRef {
  extension_name: string
  action_id: string
}

/** 操作卡片（GET /api/operations 数组元素）。 */
export interface OperationCard {
  id: string
  label: string
  button_style: 'primary' | 'default' | 'danger'
  description: string
  registrants: string[]
  global_refs?: GlobalRef[]
  responder_count: number
  responders?: ResponderRef[]
  warnings: string[]
  last_execution?: LastExecution | null
}

/** operation 相应者引用（GET /api/operations/{id} 的 responders 元素）。 */
export interface ResponderRef {
  service_name: string
  extension_name: string
  action_id: string
}

/** 操作执行中的 Run 快照（state 沿用七种任务状态）。 */
export interface OperationRun {
  run_id: string
  execution_id: string
  phase: 'global' | 'service'
  service_name: string | null
  extension_name: string
  action_id: string
  state: string
  started_at: number | null
  finished_at: number | null
}

/** 操作执行详情（GET /api/operation-executions 及 /{id}）。 */
export interface ExecutionDetail {
  id: string
  operation_id: string
  operation_label: string
  topic_id: string
  created_at: number
  finished_at: number | null
  interrupted_at: number | null
  runs: OperationRun[]
}

/** POST /api/operations/{id}/run 返回。 */
export interface RunOperationResult {
  execution_id: string
  topic_id: string
}

/** 操作中心（§十二.5.3）：卡片 / 详情 / 触发 / 执行历史。 */
export async function getOperations(): Promise<OperationCard[]> {
  return apiGet<OperationCard[]>('/api/operations', undefined, true)
}

export async function runOperation(
  id: string,
  params: Record<string, unknown>,
  idempotencyKey: string,
): Promise<RunOperationResult> {
  const response = await safeFetch(`/api/operations/${encodeURIComponent(id)}/run`, {
    method: 'POST',
    headers: buildHeaders({ 'Idempotency-Key': idempotencyKey }),
    body: JSON.stringify({ params }),
  }, true)
  return handleResponse<RunOperationResult>(response, true)
}

/**
 * 执行历史（后端返回数组，非分页封装对象）。
 * 参数为服务端 limit/offset（1 起始不等价——直接透传）。
 */
export async function getOperationExecutions(limit?: number, offset?: number): Promise<ExecutionDetail[]> {
  return apiGet<ExecutionDetail[]>('/api/operation-executions', { limit, offset }, true)
}

export async function getOperationExecution(id: string): Promise<ExecutionDetail> {
  return apiGet<ExecutionDetail>(`/api/operation-executions/${encodeURIComponent(id)}`, undefined, true)
}

/** 删除单条执行记录（run 级联；关联通知 Topic 不受影响）。 */
export async function deleteOperationExecution(id: string): Promise<{ ok: boolean }> {
  return apiDelete<{ ok: boolean }>(`/api/operation-executions/${encodeURIComponent(id)}`, true)
}

/** 清空全部执行记录。 */
export async function deleteAllOperationExecutions(): Promise<{ ok: boolean }> {
  return apiDelete<{ ok: boolean }>('/api/operation-executions', true)
}

/** 通知主题行（GET /api/notifications/topics 数组元素）。 */
export interface TopicItem {
  id: string
  kind: 'operation' | 'service' | 'extension' | 'system'
  source_name: string
  execution_id: string | null
  service_name: string | null
  created_at: number
  closed_at: number | null
  last_seq: number
  read_seq: number
  deleted_at: number | null
  // 最新通知摘要（Topic 无通知时为 null）
  last_level: string | null
  last_content: string | null
  last_source_type: string | null
  last_activity_at: number | null
}

/** 通知主题详情（含计数）。 */
export interface TopicDetail extends Omit<TopicItem, 'last_source_type' | 'last_activity_at'> {
  notification_count: number
  unread_count: number
  last_created_at: number | null
}

/** 单条不可变通知。 */
export interface Notification {
  id: string
  topic_id: string
  seq: number
  level: 'info' | 'success' | 'warning' | 'error'
  content: string
  created_at: number
  source_type: 'service' | 'extension' | 'system'
  service_name: string | null
  extension_name: string | null
  action_id: string | null
  run_id: string | null
  execution_id: string | null
}

export interface TopicListResponse {
  topics: TopicItem[]
  store_error: StoreError | null
}

export interface TopicDetailResponse {
  topic: TopicDetail | null
  notifications: Notification[]
  store_error: StoreError | null
  next_seq: number
  has_more: boolean
}

export interface ChangesResult {
  reload: boolean
  epoch: string
  seq: number
}

export interface NotificationTopicFilter {
  kind?: string
  unread?: boolean
  level?: string
  source_type?: string
  service_name?: string
}

/** 通知中心（§八）：topics / topic / read / read-all / delete / clear / changes。 */
export async function getNotificationTopics(filter: NotificationTopicFilter = {}): Promise<TopicListResponse> {
  return apiGet<TopicListResponse>('/api/notifications/topics', {
    kind: filter.kind,
    unread: filter.unread,
    level: filter.level,
    source_type: filter.source_type,
    service_name: filter.service_name,
  }, true)
}

/** sinceSeq 为已返回的最大 seq；服务端返回 seq > sinceSeq 的通知（seq 参数）。 */
export async function getNotificationTopic(id: string, sinceSeq?: number, limit?: number): Promise<TopicDetailResponse> {
  return apiGet<TopicDetailResponse>(`/api/notifications/topics/${encodeURIComponent(id)}`, { seq: sinceSeq, limit }, true)
}

export async function markTopicRead(id: string): Promise<{ read_seq: number }> {
  return apiPost<{ read_seq: number }>(`/api/notifications/topics/${encodeURIComponent(id)}/read`, undefined, true)
}

export async function markAllRead(): Promise<{ ok: boolean }> {
  return apiPost<{ ok: boolean }>('/api/notifications/read-all', undefined, true)
}

export async function deleteTopic(id: string): Promise<{ ok: boolean }> {
  return apiDelete<{ ok: boolean }>(`/api/notifications/topics/${encodeURIComponent(id)}`, true)
}

export async function clearAllTopics(): Promise<{ ok: boolean }> {
  return apiDelete<{ ok: boolean }>('/api/notifications/topics', true)
}

export async function pollNotificationChanges(epoch: string, sinceSeq: number, wait: number, signal?: AbortSignal): Promise<ChangesResult> {
  return apiLongPoll<ChangesResult>('/api/notifications/changes', {
    epoch: epoch || undefined,
    since: sinceSeq,
    wait,
  }, signal)
}
