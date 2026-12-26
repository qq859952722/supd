// 身份字段（uid / gid / groups）前端校验的单一真相源。
//
// 后端约束（internal/config/service_validate.go / extension_validate.go）：
//   - maxUIDGID = 0xfffffffe (4294967294)
//   - uid 范围 1–maxUIDGID；gid 范围 0–maxUIDGID（0 = 等于 uid）
//   - 指定 gid / supplementary groups 时必须同时指定 uid
//   - User 模式下指定 group 时必须同时指定 user（service_validate.go:229）
//   - run_as（User 模式）与 run_as_uid/gid/groups（UID 模式）互斥
//
// 服务表单与 3 个扩展表单共用本模块，避免每个表单各写一份校验而漂移。

export const MAX_UID_GID = 4294967294 // 对齐后端 maxUIDGID

export interface IdentityInput {
  identityMode: 'user' | 'uid'
  run_as?: string
  group?: string
  run_as_uid?: string
  run_as_gid?: string
  run_as_groups?: string
}

/** 字段级错误集合（键为表单字段名，值用于行内展示）。 */
export type IdentityErrors = Partial<Record<'group' | 'run_as_uid' | 'run_as_gid' | 'run_as_groups', string>>

/** 校验单个数字字段，返回解析后的数字或错误信息。 */
function parseRange(raw: string, label: string, min: number): { value?: number; error?: string } {
  const trimmed = raw.trim()
  if (trimmed === '') return {}
  if (!/^\d+$/.test(trimmed)) {
    return { error: `${label} 必须为非负整数` }
  }
  const n = Number(trimmed)
  if (!Number.isSafeInteger(n) || n < min || n > MAX_UID_GID) {
    return { error: `${label} 范围 ${min}–${MAX_UID_GID}` }
  }
  return { value: n }
}

/**
 * 校验身份输入：
 * - User 模式：若指定 group 则必须同时指定 user（对齐 service_validate.go:229）
 * - UID 模式：校验 uid/gid/groups 范围与依赖关系
 * 返回空对象表示通过。
 */
export function validateIdentity(input: IdentityInput): IdentityErrors {
  if (input.identityMode !== 'uid') {
    const errors: IdentityErrors = {}
    if ((input.group ?? '').trim() !== '' && (input.run_as ?? '').trim() === '') {
      errors.group = '指定用户组（group）时必须同时指定运行用户（user）'
    }
    return errors
  }
  const errors: IdentityErrors = {}
  const uidRaw = (input.run_as_uid ?? '').trim()
  const gidRaw = (input.run_as_gid ?? '').trim()
  const groupsRaw = (input.run_as_groups ?? '').trim()

  const uid = parseRange(uidRaw, 'UID', 1)
  if (uid.error) errors.run_as_uid = uid.error

  const gid = parseRange(gidRaw, 'GID', 0)
  if (gid.error) errors.run_as_gid = gid.error

  // groups：逗号分隔的 gid 列表；后端要求每个元素 > 0（service_validate.go:251 /
  // extension_validate.go:225 —— 与 gid 不同，groups 不接受 0）
  const groupItems = groupsRaw.split(',').map((s) => s.trim()).filter(Boolean)
  for (const item of groupItems) {
    if (!/^\d+$/.test(item)) {
      errors.run_as_groups = '补充组必须为逗号分隔的整数'
      break
    }
    const n = Number(item)
    if (!Number.isSafeInteger(n) || n < 1 || n > MAX_UID_GID) {
      errors.run_as_groups = `补充组范围 1–${MAX_UID_GID}`
      break
    }
  }

  // 指定 gid / groups（非空有效项）但 uid 为空或非法 → 后端严格拒绝
  const uidMissing = uidRaw === '' || uid.error !== undefined
  if (uidMissing && (gidRaw !== '' || groupItems.length > 0)) {
    errors.run_as_uid = errors.run_as_uid ?? '指定 GID 或补充组时必须同时指定 UID'
  }
  return errors
}

/**
 * 将逗号分隔的 groups 字符串解析为整数数组（非法项丢弃）。
 * 与后端对齐：groups 元素必须 > 0（0 视为非法并被丢弃，避免提交后端返回 422）。
 */
export function parseGroups(raw: string): number[] {
  return raw
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean)
    .map(Number)
    .filter((n) => Number.isSafeInteger(n) && n >= 1 && n <= MAX_UID_GID)
}

/** 解析可选数字字段（空串/非法 → undefined）。 */
export function parseOptionalID(raw: string, min: number): number | undefined {
  const trimmed = raw.trim()
  if (trimmed === '' || !/^\d+$/.test(trimmed)) return undefined
  const n = Number(trimmed)
  if (!Number.isSafeInteger(n) || n < min || n > MAX_UID_GID) return undefined
  return n
}
