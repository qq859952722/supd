/**
 * P-01-01: 后端 26 个标准错误码 → 统一中文 UI 文案映射（保持 API 英文原文不破坏 CLI/测试契约）。
 */
const ERROR_CODE_MESSAGES: Record<string, string> = {
  AUTH_REQUIRED: '需要身份认证，请先登录',
  AUTH_INVALID: '认证令牌无效或已过期',
  SERVICE_NOT_FOUND: '服务不存在',
  SERVICE_EXISTS: '服务已存在',
  SERVICE_RUNNING: '服务正在运行中，请先停止服务',
  SERVICE_BUSY: '服务当前正忙，请稍后重试',
  DEPENDENCY_CYCLE: '依赖关系存在循环引用',
  DEPENDENCY_MISSING: '依赖的服务不存在',
  SERVICE_CONFIG_INVALID: '服务配置无效，请检查配置文件',
  RUNTIME_NOT_FOUND: '运行时不存在',
  RUNTIME_NOT_EXECUTABLE: '运行时不可执行，请检查路径与权限',
  RUNTIME_USER_NOT_FOUND: 'run_as 指定的用户不存在',
  EXTENSION_NOT_FOUND: '扩展不存在',
  EXTENSION_FAILED: '扩展执行失败，请查看运行日志',
  RUN_NOT_FOUND: '任务记录不存在',
  RUN_ALREADY_DONE: '任务已完成，无法取消',
  FILE_NOT_FOUND: '文件不存在',
  FILE_PERMISSION: '文件权限不足',
  FILE_TOO_LARGE: '文件大小超过限制',
  FILE_ACCESS_DENIED: '路径不在允许的白名单内',
  SYSTEM_NOT_FOUND: '虚拟系统不存在',
  SYSTEM_EXISTS: '虚拟系统已存在',
  SYSTEM_IN_USE: '虚拟系统仍被服务引用',
  ISOLATION_UNSUPPORTED: '当前环境不支持隔离（需要 Linux 及 CAP_SYS_ADMIN）',
  INVALID_REQUEST: '请求参数无效',
  INTERNAL_ERROR: '服务内部错误',
}

/**
 * 从 unknown 错误中提取可展示的错误消息。
 * 优先使用已知错误码中文映射（P-01-01），其次使用 Error.message，最后回退 fallback。
 */
export function getErrorMessage(err: unknown, fallback: string): string {
  const code = (err as { code?: string })?.code
  if (code && ERROR_CODE_MESSAGES[code]) return ERROR_CODE_MESSAGES[code]
  if (err instanceof Error && err.message) return err.message
  return fallback
}

/**
 * 判断错误是否为资源不存在（404 / FILE_NOT_FOUND），供 env.yaml 等可选文件读取复用。
 * 非 404 错误严禁静默降级为空内容，避免空状态被写回覆盖原文件。
 */
export function isNotFoundError(err: unknown): boolean {
  const status = (err as { status?: number })?.status
  const code = (err as { code?: string })?.code
  if (status === 404 || code === 'FILE_NOT_FOUND') return true
  const msg = err instanceof Error ? err.message : String(err)
  return msg.includes('FILE_NOT_FOUND') || msg.includes('not found') || msg.includes('不存在')
}
