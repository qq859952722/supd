import { describe, it, expect } from 'vitest'
import { validateIdentity, parseGroups, parseOptionalID, MAX_UID_GID } from '@/lib/identity-validation'

describe('validateIdentity (R4-8)', () => {
  it('user 模式：指定 group 时必须同时指定 user（对齐后端 service_validate.go:229）', () => {
    expect(validateIdentity({ identityMode: 'user', run_as: 'root', group: 'wheel' })).toEqual({})
    expect(validateIdentity({ identityMode: 'user', run_as: '', group: 'wheel' }).group).toBeTruthy()
  })

  it('uid 模式空值允许（继承语义）', () => {
    expect(validateIdentity({ identityMode: 'uid' })).toEqual({})
  })

  it('拒绝负数与浮点 UID', () => {
    expect(validateIdentity({ identityMode: 'uid', run_as_uid: '-1' }).run_as_uid).toBeTruthy()
    expect(validateIdentity({ identityMode: 'uid', run_as_uid: '1.5' }).run_as_uid).toBeTruthy()
    expect(validateIdentity({ identityMode: 'uid', run_as_uid: 'abc' }).run_as_uid).toBeTruthy()
  })

  it('UID 下界 1（0 非法）', () => {
    expect(validateIdentity({ identityMode: 'uid', run_as_uid: '0' }).run_as_uid).toContain('1–')
  })

  it('UID 上界 maxUIDGID', () => {
    expect(validateIdentity({ identityMode: 'uid', run_as_uid: String(MAX_UID_GID + 1) }).run_as_uid).toBeTruthy()
    expect(validateIdentity({ identityMode: 'uid', run_as_uid: String(MAX_UID_GID) })).toEqual({})
  })

  it('GID 允许 0（root 组）但不允许超界', () => {
    expect(validateIdentity({ identityMode: 'uid', run_as_uid: '1000', run_as_gid: '0' })).toEqual({})
    expect(validateIdentity({ identityMode: 'uid', run_as_gid: String(MAX_UID_GID + 1) }).run_as_gid).toBeTruthy()
  })

  it('指定 GID 但无 UID 时拒绝（后端严格校验）', () => {
    const e = validateIdentity({ identityMode: 'uid', run_as_gid: '1000' })
    expect(e.run_as_uid).toBeTruthy()
  })

  it('指定 groups 但无 UID 时拒绝', () => {
    const e = validateIdentity({ identityMode: 'uid', run_as_groups: '1,2' })
    expect(e.run_as_uid).toBeTruthy()
  })

  it('groups 逐项校验（0/浮点/超界/非法字符）', () => {
    // 后端要求 groups 元素 > 0（与 gid 不同，0 非法）
    expect(validateIdentity({ identityMode: 'uid', run_as_uid: '1000', run_as_groups: '0' }).run_as_groups).toContain('1–')
    expect(validateIdentity({ identityMode: 'uid', run_as_uid: '1000', run_as_groups: '1,2.5' }).run_as_groups).toBeTruthy()
    expect(validateIdentity({ identityMode: 'uid', run_as_uid: '1000', run_as_groups: '1,x' }).run_as_groups).toBeTruthy()
    expect(validateIdentity({ identityMode: 'uid', run_as_uid: '1000', run_as_groups: `${MAX_UID_GID + 1}` }).run_as_groups).toBeTruthy()
  })

  it('仅含逗号的 groups 不误触发缺少 UID 报错', () => {
    expect(validateIdentity({ identityMode: 'uid', run_as_uid: '', run_as_groups: ', ,' })).toEqual({})
  })

  it('合法组合无错误', () => {
    expect(validateIdentity({
      identityMode: 'uid', run_as_uid: '1000', run_as_gid: '1000', run_as_groups: '1, 2, 3',
    })).toEqual({})
  })
})

describe('parseGroups / parseOptionalID (R4-8 单一真相源)', () => {
  it('parseGroups 过滤非法项（0 与后端一致地被丢弃）', () => {
    expect(parseGroups('1, 2.5, x, 3')).toEqual([1, 3])
    expect(parseGroups('')).toEqual([])
    // 后端 groups 元素必须 > 0，因此 0 被丢弃（不可提交）
    expect(parseGroups('0, 5')).toEqual([5])
  })

  it('parseOptionalID 空/非法返回 undefined', () => {
    expect(parseOptionalID('', 1)).toBeUndefined()
    expect(parseOptionalID('abc', 1)).toBeUndefined()
    expect(parseOptionalID('0', 1)).toBeUndefined() // uid 下界 1
    expect(parseOptionalID('1000', 1)).toBe(1000)
    expect(parseOptionalID('0', 0)).toBe(0) // gid 下界 0
  })
})
