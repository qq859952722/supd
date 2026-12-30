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

/**
 * 提取源码中所有 `<Button ...>` 起始标签（按花括号深度、字符串引号与注释跳过 `onClick={() => ...}` 中的 `>`），
 * 避免 `[^>]*` 在箭头函数 `=>` 处提前截断或受注释引号干扰导致 M2 守卫失效。
 */
function extractButtonOpeningTags(content: string): string[] {
  const tags: string[] = []
  const re = /<Button\b/g
  for (const m of content.matchAll(re)) {
    const start = m.index ?? 0
    let braceDepth = 0
    let inStr: string | null = null
    let inLineComment = false
    let inBlockComment = false
    for (let i = start + m[0].length; i < content.length; i++) {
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
      if (braceDepth > 0 && ch === '/' && next === '/') {
        inLineComment = true
        i++
        continue
      }
      if (braceDepth > 0 && ch === '/' && next === '*') {
        inBlockComment = true
        i++
        continue
      }
      if (ch === '"' || ch === "'" || ch === '`') {
        inStr = ch
        continue
      }
      if (ch === '{') {
        braceDepth++
      } else if (ch === '}') {
        if (braceDepth > 0) braceDepth--
      } else if (ch === '>' && braceDepth === 0) {
        tags.push(content.slice(start, i + 1))
        break
      }
    }
  }
  return tags
}

describe('审计守卫 M2：危险操作不得绕过确认直接执行', () => {
  it('force-stop 与 stop-all 直调 mutate 的出现点不超过允许清单（只降不升）', () => {
    const actual: Record<string, number> = {}
    // 匹配任意 <Button ...>（支持多行、任意属性序、带参箭头/防冒泡/方法引用）同时含 variant="danger"
    // 且 onClick 中引用 forceStopMutation.mutate 或 stopAllMutation.mutate
    const directDangerMutateRe = /onClick=\{[\s\S]*?\b(?:forceStopMutation|stopAllMutation)\.mutate\b/
    for (const f of walkSources()) {
      let n = 0
      for (const tag of extractButtonOpeningTags(f.content)) {
        if (/variant="danger"/.test(tag) && directDangerMutateRe.test(tag)) {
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
          `${file}: 新增「danger 按钮直调 forceStopMutation/stopAllMutation」${count} 处，禁止——` +
            'SIGKILL / 停止全部必须先经共享确认弹窗（规格 §2.9.3 / §4.1）',
        )
        continue
      }
      if (count > allow.max) {
        errors.push(`${file}: 无确认危险操作 ${count} 处 > 上限 ${allow.max}（${allow.reason}）`)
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

  it('M2 守卫解析器能准确拦截带事件参数、防冒泡、方法引用及含注释引号的危险按钮写法', () => {
    const directDangerMutateRe = /onClick=\{[\s\S]*?\b(?:forceStopMutation|stopAllMutation)\.mutate\b/
    const samples = [
      `<Button variant="danger" onClick={(e) => { e.stopPropagation(); stopAllMutation.mutate() }}>Stop</Button>`,
      `<Button variant="danger" onClick={(e) => forceStopMutation.mutate(svc.name)}>Kill</Button>`,
      `<Button variant="danger" onClick={stopAllMutation.mutate}>Stop</Button>`,
      `<Button variant="danger" onClick={() => { /* don't bypass */ forceStopMutation.mutate() }}>Kill</Button>`,
    ]
    for (const sample of samples) {
      const tags = extractButtonOpeningTags(sample)
      expect(tags, sample).toHaveLength(1)
      expect(directDangerMutateRe.test(tags[0]), sample).toBe(true)
    }
    const safeSample = `<Button variant="danger" onClick={onConfirm}>Confirm</Button>`
    expect(directDangerMutateRe.test(extractButtonOpeningTags(safeSample)[0])).toBe(false)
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

describe('审计守卫 M1：扩展 env.yaml 路径构造必须收口至 lib/extension-scope.ts（F-01-01）', () => {
  it('禁止非 lib/extension-scope.ts 裸拼 extensions/.../env.yaml（含模板与字符串拼接）', () => {
    const ALLOWED_SSOT = 'lib/extension-scope.ts'
    const bareEnvPathRe = /extensions\/\$\{[^}]+\}\/env\.yaml|['"]extensions\/['"]\s*\+[^\n]*env\.yaml/
    const offenders: string[] = []
    for (const f of walkSources()) {
      const rel = relOf(f.path)
      if (rel === ALLOWED_SSOT) continue
      if (bareEnvPathRe.test(f.content)) {
        offenders.push(
          `${rel}: 禁止裸拼 extensions/.../env.yaml —— 必须统一调用 lib/extension-scope.ts 的 getExtensionEnvPath(name, service, envPath)`,
        )
      }
    }
    expect(offenders, offenders.join('\n')).toEqual([])
  })
})

/**
 * 剥离 JS/TS 注释（`//`、`/* *\/`）与静态字符串字面量正文（保留模板字符串 `${...}` 内的真实代码），
 * 用于精准扫描原生弹窗调用而不被注释或提示文案误报。
 */
function stripJsCommentsAndStaticStrings(content: string): string {
  const out: string[] = []
  let i = 0
  let inLineComment = false
  let inBlockComment = false
  let inQuote: '"' | "'" | null = null
  // 栈记录当前处于模板字符串内的 `${...}` 嵌套花括号层级；栈非空且顶层为 -1 表示正在模板静态段内
  const templateBraceStack: number[] = []

  while (i < content.length) {
    const ch = content[i]!
    const next = content[i + 1]

    if (inLineComment) {
      if (ch === '\n') {
        inLineComment = false
        out.push('\n')
      }
      i++
      continue
    }

    if (inBlockComment) {
      if (ch === '*' && next === '/') {
        inBlockComment = false
        i += 2
      } else {
        if (ch === '\n') out.push('\n')
        i++
      }
      continue
    }

    if (inQuote) {
      if (ch === '\\') {
        i += 2
        continue
      }
      if (ch === inQuote) {
        inQuote = null
        out.push('""')
      } else if (ch === '\n') {
        out.push('\n')
      }
      i++
      continue
    }

    const inTemplateStatic = templateBraceStack.length > 0 && templateBraceStack[templateBraceStack.length - 1] === -1
    if (inTemplateStatic) {
      if (ch === '\\') {
        i += 2
        continue
      }
      if (ch === '`') {
        templateBraceStack.pop()
        out.push('``')
        i++
        continue
      }
      if (ch === '$' && next === '{') {
        templateBraceStack[templateBraceStack.length - 1] = 0
        out.push(' ')
        i += 2
        continue
      }
      if (ch === '\n') out.push('\n')
      i++
      continue
    }

    if (ch === '/' && next === '/') {
      inLineComment = true
      i += 2
      continue
    }
    if (ch === '/' && next === '*') {
      inBlockComment = true
      i += 2
      continue
    }
    if (ch === '"' || ch === "'") {
      inQuote = ch
      i++
      continue
    }
    if (ch === '`') {
      templateBraceStack.push(-1)
      i++
      continue
    }

    if (templateBraceStack.length > 0) {
      const top = templateBraceStack[templateBraceStack.length - 1]!
      if (top >= 0) {
        if (ch === '{') {
          templateBraceStack[templateBraceStack.length - 1] = top + 1
        } else if (ch === '}') {
          if (top === 0) {
            templateBraceStack[templateBraceStack.length - 1] = -1
            out.push(' ')
            i++
            continue
          }
          templateBraceStack[templateBraceStack.length - 1] = top - 1
        }
      }
    }

    out.push(ch)
    i++
  }

  return out.join('')
}

function findNativeDialogCalls(content: string): string[] {
  const cleaned = stripJsCommentsAndStaticStrings(content)
  const re = /(?:\b(?:window|globalThis|self)\s*(?:\?\.|\.)\s*(?:confirm|alert|prompt)\b|\b(?<![.\w$])(?:confirm|alert|prompt)\s*\()/g
  const hits: string[] = []
  for (const m of cleaned.matchAll(re)) {
    const idx = m.index ?? 0
    const before = cleaned.slice(Math.max(0, idx - 16), idx)
    if (/\bfunction\s+$/.test(before)) continue
    hits.push(m[0].trim())
  }
  return hits
}

describe('审计守卫 M2：禁止业务源码调用原生 window.confirm / alert / prompt（E-09-04）', () => {
  it('全仓业务源码不得调用原生 confirm / alert / prompt（零豁免棘轮）', () => {
    const offenders: string[] = []
    for (const f of walkSources()) {
      const hits = findNativeDialogCalls(f.content)
      if (hits.length > 0) {
        offenders.push(`${relOf(f.path)}: 检测到原生浏览器弹窗调用 ${hits.join(', ')} —— 请改用 @/components/ui/Dialog`)
      }
    }
    expect(offenders, offenders.join('\n')).toEqual([])
  })

  it('原生弹窗守卫解析器能准确拦截各类调用且不误报注释、字符串与对象方法', () => {
    expect(findNativeDialogCalls(`if (window.confirm('ok?')) run()`)).toEqual(['window.confirm'])
    expect(findNativeDialogCalls(`window.alert('hi')`)).toEqual(['window.alert'])
    expect(findNativeDialogCalls(`window.prompt('name')`)).toEqual(['window.prompt'])
    expect(findNativeDialogCalls(`globalThis.confirm('x')`)).toEqual(['globalThis.confirm'])
    expect(findNativeDialogCalls(`if (confirm('bare')) run()`)).toEqual(['confirm('])
    expect(findNativeDialogCalls('const x = `${window.confirm("nested")}`')).toEqual(['window.confirm'])

    expect(findNativeDialogCalls(`// 替代原生 window.confirm('x')`)).toEqual([])
    expect(findNativeDialogCalls(`/* window.alert('x') confirm('y') */`)).toEqual([])
    expect(findNativeDialogCalls(`const tip = "请勿使用 window.confirm() 或 confirm()";`)).toEqual([])
    expect(findNativeDialogCalls(`modal.confirm('ok'); dialog.alert('x'); cli.prompt('y')`)).toEqual([])
  })
})
