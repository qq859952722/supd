// PUT /api/files 校验失败契约（后端 FileWriteResponse，HTTP 422）的单一真相源。
//
// 后端契约（internal/api/file_handler.go:59-66 + 188-195）：
//   422 → {"saved":false,"reload_state":"skipped","requires_restart":"unknown",
//           "warnings":[],"errors":[{"line":N,"column":M,"message":"..."}]}
//   200 → {"saved":true,...,"errors":[]}
// 顶层没有 error/code/message，因此 api-client 必须显式识别该形态，否则
// ApiException 只会得到空 message 且丢失逐行错误（EditorTabs 标红逻辑会变成死代码）。

import {
  ApiException,
  formatFileValidationSummary,
  normalizeFileValidationIssues,
  type FileValidationIssue,
} from '@/lib/api-client'

export type { FileValidationIssue }

/** 由 ApiException.details.errors 提取合法逐行错误（直接复用 api-client 单一归一化实现）。 */
export function extractFileValidationErrors(err: unknown): FileValidationIssue[] {
  if (!(err instanceof ApiException)) return []
  return normalizeFileValidationIssues(err.details?.errors)
}

/**
 * 生成保存失败提示：优先使用逐行错误摘要（含行号），否则回退到通用文案。
 * 用于 ServiceDetail / ExtensionDetail 这类没有行内 marker 的保存入口。
 */
export function describeSaveFailure(err: unknown, fallback: string): string {
  const issues = extractFileValidationErrors(err)
  if (issues.length === 0) {
    if (err instanceof ApiException && err.message) return err.message
    return fallback
  }
  return `${fallback}：${formatFileValidationSummary(issues)}`
}
