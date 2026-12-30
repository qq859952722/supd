import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative, resolve } from 'node:path'
import { describe, expect, it } from 'vitest'

function hexToRgb(hex: string): [number, number, number] {
  const clean = hex.replace('#', '')
  const v = parseInt(clean, 16)
  return [(v >> 16) & 255, (v >> 8) & 255, v & 255]
}

function luminance(hex: string): number {
  const [r, g, b] = hexToRgb(hex).map((c) => {
    const s = c / 255
    return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4)
  })
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

function contrastRatio(fg: string, bg: string): number {
  const l1 = luminance(fg)
  const l2 = luminance(bg)
  return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05)
}

function parseThemeVars(css: string, selector: string): Record<string, string> {
  const idx = css.indexOf(selector)
  if (idx < 0) return {}
  const start = css.indexOf('{', idx)
  const end = css.indexOf('}', start)
  const block = css.slice(start + 1, end)
  const vars: Record<string, string> = {}
  for (const m of block.matchAll(/(--color-[\w-]+):\s*(#[0-9a-fA-F]{6})/g)) {
    vars[m[1]] = m[2]
  }
  return vars
}

describe('theme contrast WCAG AA (E-06-01)', () => {
  const css = readFileSync(resolve(__dirname, 'globals.css'), 'utf-8')
  const dark = parseThemeVars(css, ':root,\n[data-theme="dark"]')
  const light = parseThemeVars(css, '\n[data-theme="light"]')
  const semanticKeys = [
    '--color-text-success',
    '--color-text-error',
    '--color-text-warning',
    '--color-text-info',
  ]

  it('light semantic foregrounds meet WCAG AA (>= 4.5:1) on primary & secondary surface', () => {
    for (const bgKey of ['--color-surface-primary', '--color-surface-secondary']) {
      const bg = light[bgKey]
      expect(bg, `${bgKey} missing`).toBeTruthy()
      for (const k of semanticKeys) {
        const fg = light[k]
        expect(fg, `${k} missing`).toBeTruthy()
        expect(contrastRatio(fg, bg), `${k} (${fg} on ${bg})`).toBeGreaterThanOrEqual(4.5)
      }
    }
    // E-06-01: 确保 --color-text-tertiary 在浅色全部三层表面（含 surface-tertiary）上均满足 AA
    const fgTertiary = light['--color-text-tertiary']
    expect(fgTertiary, '--color-text-tertiary missing').toBeTruthy()
    for (const bgKey of ['--color-surface-primary', '--color-surface-secondary', '--color-surface-tertiary']) {
      const bg = light[bgKey]
      expect(bg, `${bgKey} missing`).toBeTruthy()
      expect(contrastRatio(fgTertiary, bg), `--color-text-tertiary (${fgTertiary} on ${bg})`).toBeGreaterThanOrEqual(4.5)
    }
  })

  it('dark semantic foregrounds meet WCAG AA (>= 4.5:1) on primary & secondary surface', () => {
    for (const bgKey of ['--color-surface-primary', '--color-surface-secondary']) {
      const bg = dark[bgKey]
      for (const k of semanticKeys) {
        const fg = dark[k]
        expect(contrastRatio(fg, bg), `${k} (${fg} on ${bg})`).toBeGreaterThanOrEqual(4.5)
      }
    }
  })

  it('inverse text on accent-warning background meets WCAG AA (>= 4.5:1) in both themes (E-06-01)', () => {
    for (const [label, vars] of [['dark', dark], ['light', light]] as const) {
      const fg = vars['--color-text-inverse']
      const bg = vars['--color-accent-warning']
      expect(fg, `${label} --color-text-inverse missing`).toBeTruthy()
      expect(bg, `${label} --color-accent-warning missing`).toBeTruthy()
      expect(
        contrastRatio(fg, bg),
        `${label} --color-text-inverse (${fg}) on --color-accent-warning (${bg})`,
      ).toBeGreaterThanOrEqual(4.5)
    }
  })

  it('forbids hardcoded non-dark Tailwind palette classes in business components (E-06-01)', () => {
    const srcRoot = resolve(__dirname, '..')
    // 显式棘轮豁免表（只降不升）：仅保留非主题语义的 Linux 发行版品牌识别色点
    const PALETTE_ALLOWLIST: Record<string, { max: number; reason: string }> = {
      'pages/Systems.tsx': {
        max: 5,
        reason: 'Linux 发行版品牌识别色点（Debian/Ubuntu/Alpine/Arch/默认），非主题语义色',
      },
    }
    const paletteRe =
      /\b(?:text|bg|border|ring|from|to|via|divide|fill|stroke)-(?:slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose)-\d+\b/g

    const offenders: string[] = []
    const observedCounts: Record<string, number> = {}
    const walk = (dir: string) => {
      for (const entry of readdirSync(dir)) {
        const full = join(dir, entry)
        const st = statSync(full)
        if (st.isDirectory()) {
          walk(full)
        } else if (/\.(tsx|ts)$/.test(entry) && !entry.endsWith('.test.ts') && !entry.endsWith('.test.tsx')) {
          const rel = relative(srcRoot, full).replace(/\\/g, '/')
          const content = readFileSync(full, 'utf-8')
          const matches = content.match(paletteRe) ?? []
          if (matches.length > 0) {
            observedCounts[rel] = matches.length
            const allow = PALETTE_ALLOWLIST[rel]
            if (!allow || matches.length > allow.max) {
              offenders.push(`${rel} (${matches.length} hits: ${matches.join(', ')})`)
            }
          }
        }
      }
    }
    walk(srcRoot)
    expect(offenders, `found forbidden hardcoded Tailwind palette classes: ${offenders.join('; ')}`).toEqual([])
    // 棘轮下限校验：若豁免项数量下降，要求同步收紧 allowlist
    for (const [rel, allow] of Object.entries(PALETTE_ALLOWLIST)) {
      expect(
        observedCounts[rel] ?? 0,
        `${rel} palette count dropped below allowlist max (${allow.max}); tighten PALETTE_ALLOWLIST`,
      ).toBe(allow.max)
    }
  })

  it('forbids dark: Tailwind palette classes in business components (E-EX-03)', () => {
    const srcRoot = resolve(__dirname, '..')
    const offenders: string[] = []
    const walk = (dir: string) => {
      for (const entry of readdirSync(dir)) {
        const full = join(dir, entry)
        const st = statSync(full)
        if (st.isDirectory()) {
          walk(full)
        } else if (/\.(tsx|ts)$/.test(entry) && !entry.endsWith('.test.ts') && !entry.endsWith('.test.tsx')) {
          const content = readFileSync(full, 'utf-8')
          if (/\bdark:[a-z]+-(?:slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose)-\d+/.test(content)) {
            offenders.push(full)
          }
        }
      }
    }
    walk(srcRoot)
    expect(offenders, `found forbidden dark: palette classes: ${offenders.join(', ')}`).toEqual([])
  })

  it('forbids --color-status-danger as a text color (fails WCAG AA in dark mode)', () => {
    // --color-status-danger (#ef4444 dark / #dc2626 light) 是状态"底色"变量；
    // 作为文字前景在暗色模式对比度不足 4.5:1，文本必须使用 --color-text-error（本测试锁定该不变量）。
    const srcRoot = resolve(__dirname, '..')
    const offenders: string[] = []
    const walk = (dir: string) => {
      for (const entry of readdirSync(dir)) {
        const full = join(dir, entry)
        const st = statSync(full)
        if (st.isDirectory()) {
          walk(full)
        } else if (/\.(tsx|ts)$/.test(entry) && !entry.endsWith('.test.ts') && !entry.endsWith('.test.tsx')) {
          const content = readFileSync(full, 'utf-8')
          if (/text-\[var\(--color-status-danger\)\]|text-status-danger/.test(content)) {
            offenders.push(full)
          }
        }
      }
    }
    walk(srcRoot)
    expect(offenders, `found --color-status-danger text usages: ${offenders.join(', ')}`).toEqual([])
  })

  it('guards against orphaned query keys and misaligned QUERY_KEYS (G-03-02)', async () => {
    const { QUERY_KEYS } = await import('@/lib/query-keys')
    expect(QUERY_KEYS.ORPHANS_OVERVIEW).toEqual(['system-orphans'])
    const srcRoot = resolve(__dirname, '..')
    const offenders: string[] = []
    const walk = (dir: string) => {
      for (const entry of readdirSync(dir)) {
        const full = join(dir, entry)
        const st = statSync(full)
        if (st.isDirectory()) {
          walk(full)
        } else if (/\.(tsx|ts)$/.test(entry) && !entry.endsWith('.test.ts') && !entry.endsWith('.test.tsx')) {
          const content = readFileSync(full, 'utf-8')
          if (content.includes("'settings-auth-mode'") || content.includes('"settings-auth-mode"')) {
            offenders.push(full)
          }
        }
      }
    }
    walk(srcRoot)
    expect(offenders).toEqual([])
  })

  it('validates 5-field cron aligned with backend robfig/cron/v3 and UTC+8 schedule preview (F-01-02)', async () => {
    const { isValidFiveFieldCron, previewCronSchedule } = await import('@/pages/Extensions')
    expect(isValidFiveFieldCron('0 0 * * 7')).toBe(false) // robfig/cron/v3 dow is 0-6 only
    expect(isValidFiveFieldCron('0 9 * * MON-FRI')).toBe(true)
    expect(isValidFiveFieldCron('*/15 * ? * *')).toBe(true)
    expect(isValidFiveFieldCron('*/7 * * * *')).toBe(true)
    expect(isValidFiveFieldCron('*/0 * * * *')).toBe(false)
    expect(isValidFiveFieldCron('60 * * * *')).toBe(false)
    // 2026-12-25T00:00:00Z = 2026-12-25 08:00 Asia/Shanghai (UTC+8)，任意浏览器时区均一致
    const preview = previewCronSchedule('30 9 * * *', new Date('2026-12-25T00:00:00Z'))
    expect(preview).toBe('下次执行：2026-12-25 09:30')
  })
})
