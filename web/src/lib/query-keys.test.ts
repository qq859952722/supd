import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative, resolve } from 'node:path'
import { describe, expect, it, vi } from 'vitest'
import { QueryClient } from '@tanstack/react-query'
import * as queryKeysModule from '@/lib/query-keys'
import { t } from '@/lib/i18n'

describe('Batch Y4.4 — G-03-01 / I-02-01: QUERY_KEYS 与热重载缓存失效', () => {
  it('invalidateAfterReload 失效所有受 POST /api/reload 影响的核心查询前缀', async () => {
    const qc = new QueryClient()
    const spy = vi.spyOn(qc, 'invalidateQueries')

    const fn = (queryKeysModule as Record<string, unknown>).invalidateAfterReload
    expect(typeof fn, 'invalidateAfterReload should be exported from @/lib/query-keys').toBe('function')
    await (fn as (client: QueryClient) => Promise<unknown>)(qc)

    const invalidatedPrefixes = spy.mock.calls.map((call) => {
      const arg = call[0] as { queryKey?: readonly unknown[] } | undefined
      return arg?.queryKey?.[0]
    })

    const requiredPrefixes = [
      'settings',
      'services-list',
      'service-detail',
      'service-extensions',
      'extensions',
      'extensions-list',
      'extensions-dashboard',
      'extension',
      'extension-runs',
      'cron-extensions',
      'extensions-for-cron',
      'virtual-systems',
      'operations',
      'settings-runtimes',
      'runtimes',
      'system-orphans',
      'system-storage',
      'supd-status',
      'global-env',
      // 磁盘配置与文件树快照，热重载后同步标 stale
      'service-config-yaml',
      'service-env-file',
      'extension-config',
      'extension-env',
      'file-tree',
      'files-tree-search',
    ]

    for (const prefix of requiredPrefixes) {
      expect(
        invalidatedPrefixes,
        `invalidateAfterReload missing prefix "${prefix}"`,
      ).toContain(prefix)
    }
    // 健康检查不参与 reload 失效
    expect(invalidatedPrefixes).not.toContain('network-health')
  })

  it('QUERY_KEYS 中每个常量均被外部生产代码至少引用 1 次（防 I-02-01 死键回潮）', () => {
    const srcRoot = resolve(__dirname, '..')
    const prodSources: string[] = []
    const walk = (dir: string) => {
      for (const entry of readdirSync(dir)) {
        const full = join(dir, entry)
        const st = statSync(full)
        if (st.isDirectory()) {
          walk(full)
        } else if (/\.(tsx|ts)$/.test(entry) && !entry.endsWith('.test.ts') && !entry.endsWith('.test.tsx')) {
          const rel = relative(srcRoot, full).replace(/\\/g, '/')
          if (rel === 'lib/query-keys.ts') continue
          prodSources.push(readFileSync(full, 'utf-8'))
        }
      }
    }
    walk(srcRoot)
    const combined = prodSources.join('\n')

    const unusedKeys: string[] = []
    for (const keyName of Object.keys(queryKeysModule.QUERY_KEYS)) {
      const refPattern = new RegExp(`\\bQUERY_KEYS\\.${keyName}\\b`)
      if (!refPattern.test(combined)) {
        unusedKeys.push(keyName)
      }
    }
    expect(unusedKeys, `unused QUERY_KEYS constants in production code: ${unusedKeys.join(', ')}`).toEqual([])
  })

  it('i18n t.extension 不再包含已清理的死键 run (I-02-01)', () => {
    expect('run' in t.extension).toBe(false)
    // operations.run 仍在使用，不可误删
    expect(t.operations.run).toBeTruthy()
  })
})
