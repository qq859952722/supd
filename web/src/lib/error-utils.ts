/**
 * 从 unknown 错误中提取可展示的错误消息。
 * 优先使用 Error.message（ApiException 已自动本地化），
 * 回退到 fallback。
 */
export function getErrorMessage(err: unknown, fallback: string): string {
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
