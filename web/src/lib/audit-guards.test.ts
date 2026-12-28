import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { describe, expect, it } from 'vitest'

/**
 * 审计守卫（audit_plan v4.1 / AGENTS.md §4.3）：只降不升的棘轮（ratchet）。
 *
 * 允许清单只能减少；减少时必须同步下调 allowlist（否则测试失败），
 * 强制每次收紧都是有意识的变更。禁止整体跳过或放宽断言。
 *
 * 覆盖两类历史反复修补模式：
 *  - M3「错误降级为可写回的中性默认值」：v0.3.8 🔴 `ExtensionDetail` EnvTab 的
 *    `catch { return { content: '' } }` + 无保存门禁 → 实测把 294 字节真实
 *    `env.yaml`（含密钥）清空为 0 字节。
 *  - M2「危险操作确认逐入口手写」：v0.3.8 🟡 `ServiceTable`/`ServiceCard` 的
 *    force-stop（SIGKILL）点击即执行，而 `ServiceDetail` 有确认弹窗
 *    （规格 §4.1 要求「强制 kill → 简单确认弹窗」）。
 */

const SRC_ROOT = resolve(__dirname, '..')

function walkSources(): Array<{ path: string; content: string }> {
  const out: Array<{ path: string; content: string }> = []
  const walk = (dir: string) => {
    for (const entry of readdirSync(dir)) {
      const full = join(dir, entry)
      const st = statSync(full)
      if (st.isDirectory()) {
        walk(full)
      } else if (/\.(tsx|ts)$/.test(entry) && !/\.test\.(tsx|ts)$/.test(entry)) {
        out.push({ path: full, content: readFileSync(full, 'utf-8') })
      }
    }
  }
  walk(SRC_ROOT)
  return out
}

/** 相对 src/ 的路径，用于稳定输出与允许清单键。 */
function relOf(full: string): string {
  return full.slice(SRC_ROOT.length + 1).replace(/\\/g, '/')
}

/**
 * catch 块内「return 中性默认值且未 rethrow」的出现点（E-EX-01 升级版）：
 * 基于大括号深度配对扫描完整 catch 块，检出单行与多语句块内任意 return 降级路径。
 */
function catchReturnDefaults(content: string): string[] {
  const found: string[] = []
  const re = /\bcatch\s*(?:\([^)]*\))?\s*\{/g
  for (const m of content.matchAll(re)) {
    const openIdx = (m.index ?? 0) + m[0].length - 1
    let depth = 0
    let endIdx = -1
    let inStr: string | null = null
    let inLineComment = false
    let inBlockComment = false
    for (let i = openIdx; i < content.length; i++) {
      const ch = content[i]
      const next = content[i + 1]
      if (inLineComment) {
        if (ch === '\n') inLineComment = false
        continue
      }
      if (inBlockComment) {
        if (ch === '*' && next === '/') {
          inBlockComment = false
          i++
        }
        continue
      }
      if (inStr) {
        if (ch === '\\') {
          i++
          continue
        }
        if (ch === inStr) inStr = null
        continue
      }
      if (ch === '/' && next === '/') {
        inLineComment = true
        i++
        continue
      }
      if (ch === '/' && next === '*') {
        inBlockComment = true
        i++
        continue
      }
      if (ch === '"' || ch === "'" || ch === '`') {
        inStr = ch
        continue
      }
      if (ch === '{') depth++
      else if (ch === '}') {
        depth--
        if (depth === 0) {
          endIdx = i
          break
        }
      }
    }
    if (endIdx <= openIdx) continue
    const body = content.slice(openIdx + 1, endIdx)
    if (/\bthrow\b/.test(body)) continue
    const retMatch = body.match(/\breturn[ \t]+([^\n;]+)/)
    if (retMatch) {
      found.push(retMatch[1].trim().slice(0, 60))
    }
  }
  return found
}

// catch-return-default 的现存豁免（只降不升）。
// key = 相对 src/ 的路径；max = 允许的最大出现次数。
// 每条必须写明原因：为什么该默认值不可写回持久化（或它正是待修的存量缺陷）。
const CATCH_DEFAULT_ALLOWLIST: Record<string, { max: number; reason: string }> = {
  'lib/http-probe.ts': {
    max: 1,
    reason: '端口探测：fetch reject 即「非 HTTP 服务」，返回 false 是探测结论而非降级，不写盘',
  },
  'pages/ServiceDetail.tsx': {
    max: 1,
    reason: '仅全局 env 只读展示（globalEnv），失败降 {} 不参与任何保存路径',
  },
  'pages/ExtensionDetail.tsx': {
    max: 3,
    reason:
      '① parseExtConfig 失败回退 form（未保存即复位）；' +
      '② globalEnv 只读展示；③ serviceEnvContent 只读继承展示',
  },
  'pages/Operations.tsx': { max: 1, reason: 'JSON 参数解析失败返回 null，纯内存预览，不写盘' },
  'stores/auth.ts': { max: 1, reason: 'localStorage 解析失败返回 null（预期行为）' },
  'stores/editor.ts': { max: 1, reason: 'localStorage 解析失败返回 null（预期行为）' },
}

// 危险操作直调 mutation（无确认）的现存豁免（只降不升）。当前应为 0。
const DANGER_MUTATE_ALLOWLIST: Record<string, { max: number; reason: string }> = {}

describe('审计守卫 M3：catch 不得静默降级为可写回默认值', () => {
  it('catch-return-default 出现点不超过允许清单（只降不升）', () => {
    const actual: Record<string, number> = {}
    for (const f of walkSources()) {
      const hits = catchReturnDefaults(f.content)
      if (hits.length > 0) {
        actual[relOf(f.path)] = hits.length
      }
    }

    const errors: string[] = []
    for (const [file, count] of Object.entries(actual)) {
      const allow = CATCH_DEFAULT_ALLOWLIST[file]
      if (!allow) {
        errors.push(
          `${file}: 新增 catch-return-default ${count} 处，禁止——返回默认值前必须确认它不会被写回持久化` +
            '（AGENTS.md §4.3「禁止静默降级为可写回的默认值」）；确需豁免须在 CATCH_DEFAULT_ALLOWLIST 登记原因',
        )
        continue
      }
      if (count > allow.max) {
        errors.push(`${file}: catch-return-default ${count} 处 > 上限 ${allow.max}（${allow.reason}）`)
      }
      if (count < allow.max) {
        errors.push(`${file}: 已降至 ${count} 处（上限 ${allow.max}），请下调或删除清单条目（${allow.reason}）`)
      }
    }
    for (const [file, allow] of Object.entries(CATCH_DEFAULT_ALLOWLIST)) {
      if (!actual[file]) {
        errors.push(`CATCH_DEFAULT_ALLOWLIST 中 ${file} 已无出现（上限 ${allow.max}）——请删除该条目`)
      }
    }
    expect(errors, errors.join('\n')).toEqual([])
  })
})

describe('审计守卫 M2：危险操作不得绕过确认直接执行', () => {
  it('force-stop 直调 mutate 的出现点不超过允许清单（只降不升）', () => {
    const actual: Record<string, number> = {}
    // 匹配任意 <Button ...>（支持多行和任意属性序）同时含 variant="danger" 且 onClick 直调 forceStopMutation.mutate()
    const re = /<Button\b[^>]*>/g
    for (const f of walkSources()) {
      let n = 0
      for (const m of f.content.matchAll(re)) {
        const tag = m[0]
        if (/variant="danger"/.test(tag) && /onClick=\{\(\)\s*=>\s*forceStopMutation\.mutate\(/.test(tag)) {
          n++
        }
      }
      if (n > 0) actual[relOf(f.path)] = n
    }

    const errors: string[] = []
    for (const [file, count] of Object.entries(actual)) {
      const allow = DANGER_MUTATE_ALLOWLIST[file]
      if (!allow) {
        errors.push(
          `${file}: 新增「danger 按钮直调 forceStopMutation」${count} 处，禁止——` +
            'SIGKILL 必须先经确认弹窗（规格 §4.1；建议走统一 confirmThenMutate）',
        )
        continue
      }
      if (count > allow.max) {
        errors.push(`${file}: 无确认 force-stop ${count} 处 > 上限 ${allow.max}（${allow.reason}）`)
      }
      if (count < allow.max) {
        errors.push(`${file}: 已降至 ${count} 处（上限 ${allow.max}），请下调清单（${allow.reason}）`)
      }
    }
    for (const [file, allow] of Object.entries(DANGER_MUTATE_ALLOWLIST)) {
      if (!actual[file]) {
        errors.push(`DANGER_MUTATE_ALLOWLIST 中 ${file} 已无出现（上限 ${allow.max}）——请删除该条目`)
      }
    }
    expect(errors, errors.join('\n')).toEqual([])
  })

  it('全局任务浮窗的数据源必须请求 include_recent=true（E-08-A 回归）', () => {
    // 规格 §4.4 明文要求底部浮窗展示含终态的任务；BottomDrawer 内部已实现
    // 60s 淡出/失败展示/日志入口三段逻辑，全部依赖终态数据是否可达。
    // 棘轮：App.tsx 的 include_recent=false 是 E-08-A（🟠）存量，
    // 修复为 true 后本测试会因「已无出现」要求删除该豁免条目，强制闭环。
    const KNOWN_INCLUDE_RECENT_FALSE: string[] = []
    const offenders: string[] = []
    const located: string[] = []
    for (const f of walkSources()) {
      const rel = relOf(f.path)
      if (/include_recent=false/.test(f.content)) {
        located.push(rel)
        if (!KNOWN_INCLUDE_RECENT_FALSE.includes(rel)) {
          offenders.push(`${rel}: 新增 include_recent=false —— 终态任务将永不进入浮窗（规格 §4.4 要求 true）`)
        }
      }
    }
    for (const known of KNOWN_INCLUDE_RECENT_FALSE) {
      if (!located.includes(known)) {
        offenders.push(`${known} 已不再使用 include_recent=false —— E-08-A 已修复，请删除 KNOWN_INCLUDE_RECENT_FALSE 条目`)
      }
    }
    expect(offenders, offenders.join('\n')).toEqual([])
  })
})
