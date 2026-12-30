import { describe, it, expect, vi } from 'vitest'
import YAML from 'yaml'
import { QueryClient } from '@tanstack/react-query'

vi.mock('@/components/editor/MonacoEditor', () => ({
  MonacoEditor: () => null,
}))

import { parseExtConfig, serializeExtConfig } from './ExtensionDetail'
import { buildCreateExtensionPayload, initialFormState } from './Extensions'
import { validateSettingsBeforeSave } from './Settings'

describe('v0.3.5 审计回归守护：E-03-01 / E-03-02 / F-06-01', () => {
  describe('E-03-01: ExtensionDetail serializeExtConfig 无损保留 action 未建模字段', () => {
    it('保留 action 中的 enabled: false 与未知字段及顶层未建模字段', () => {
      const baseYaml = `# top comment
name: demo-ext
version: 1.0.0
enabled: true
entry: run.sh
system: alpine-virt
actions:
  - id: backup
    label: 执行备份
    enabled: false
    custom_future_field: keep-me
triggers:
  on_demand: true
`
      const form = parseExtConfig(baseYaml)
      form.actions[0].label = '执行完整备份'
      const out = serializeExtConfig(form, baseYaml)
      const parsed = YAML.parse(out) as {
        system?: string
        actions: Array<Record<string, unknown>>
      }

      expect(parsed.system).toBe('alpine-virt')
      expect(parsed.actions).toHaveLength(1)
      expect(parsed.actions[0].id).toBe('backup')
      expect(parsed.actions[0].label).toBe('执行完整备份')
      expect(parsed.actions[0].enabled).toBe(false)
      expect(parsed.actions[0].custom_future_field).toBe('keep-me')
    })
  })

  describe('E-03-02: Extensions buildCreateExtensionPayload 缺 action 时必须 throw 中止 mutation', () => {
    it('启用 service_lifecycle 但无 action 时抛出错误（在 QueryClient mutation 中触发 error 而非 success）', async () => {
      const form = {
        ...initialFormState,
        name: 'lc-ext',
        entry: 'run.sh',
        service_lifecycle_enabled: true,
        service_lifecycle_events: ['post_start'],
        actions: [],
      }

      expect(() => buildCreateExtensionPayload(form)).toThrow('至少定义一个 action')

      // 验证在真实 React Query mutation 中会走 onError，绝不走 onSuccess
      const qc = new QueryClient()
      let onSuccessCount = 0
      let onErrorCount = 0
      const mutation = qc.getMutationCache().build(qc, {
        mutationFn: async () => buildCreateExtensionPayload(form),
        onSuccess: () => { onSuccessCount++ },
        onError: () => { onErrorCount++ },
      })
      await expect(mutation.execute(undefined)).rejects.toThrow('至少定义一个 action')
      expect(onSuccessCount).toBe(0)
      expect(onErrorCount).toBe(1)
    })

    it('启用 supd_lifecycle 但无 action 时抛出错误', () => {
      const form = {
        ...initialFormState,
        name: 'supd-lc-ext',
        entry: 'run.sh',
        supd_lifecycle_enabled: true,
        supd_lifecycle_events: ['post_startup'],
        actions: [{ id: '   ', label: '空ID', button_style: 'default' as const, operations: [] }],
      }

      expect(() => buildCreateExtensionPayload(form)).toThrow('至少定义一个 action')
    })

    it('已定义 action 时正常生成生命周期触发器引用', () => {
      const form = {
        ...initialFormState,
        name: 'ok-lc-ext',
        entry: 'run.sh',
        service_lifecycle_enabled: true,
        service_lifecycle_events: ['pre_start', 'post_start'],
        actions: [{ id: 'init', label: '初始化', button_style: 'primary' as const, operations: [] }],
      }

      const payload = buildCreateExtensionPayload(form) as {
        triggers: { service_lifecycle?: Array<{ event: string; action: string }> }
      }
      expect(payload.triggers.service_lifecycle).toEqual([
        { event: 'pre_start', action: 'init' },
        { event: 'post_start', action: 'init' },
      ])
    })

    it('E-03-01: 非法 concurrency（debounce:Ns / 0s / 3601s / 1.5s）必须 throw 拒绝，合法 debounce:15s 正常输出', () => {
      for (const bad of ['debounce:Ns', 'debounce:0s', 'debounce:3601s', 'debounce:1.5s', 'invalid']) {
        const form = { ...initialFormState, name: 'bad-ext', entry: 'run.sh', concurrency: bad }
        expect(() => buildCreateExtensionPayload(form), `should reject ${bad}`).toThrow('并发策略无效')
      }

      const okForm = { ...initialFormState, name: 'ok-ext', entry: 'run.sh', concurrency: 'debounce:15s' }
      const payload = buildCreateExtensionPayload(okForm) as { concurrency?: string }
      expect(payload.concurrency).toBe('debounce:15s')
    })
  })

  describe('F-06-01: Settings validateSettingsBeforeSave 与后端严格一致', () => {
    it('hardLimit === defTimeout（如 600 === 600）必须拒绝', () => {
      const res = validateSettingsBeforeSave(
        { extension_default_timeout_seconds: 600, extension_hard_limit_seconds: 600 },
        true,
      )
      expect(res?.level).toBe('error')
      expect(res?.message).toContain('必须大于默认超时')
    })

    it('hardLimit < defTimeout 或 > 1800 必须拒绝', () => {
      expect(
        validateSettingsBeforeSave(
          { extension_default_timeout_seconds: 600, extension_hard_limit_seconds: 500 },
          true,
        )?.level,
      ).toBe('error')
      expect(
        validateSettingsBeforeSave(
          { extension_default_timeout_seconds: 600, extension_hard_limit_seconds: 1801 },
          true,
        )?.level,
      ).toBe('error')
    })

    it('hardLimit > defTimeout 且 <= 1800 且磁盘水位合法时通过', () => {
      const res = validateSettingsBeforeSave(
        {
          extension_default_timeout_seconds: 600,
          extension_hard_limit_seconds: 601,
          storage_guard: { disk_warn_percent: 80, disk_critical_percent: 90 } as never,
        },
        true,
      )
      expect(res).toBeNull()
    })

    it('critPct <= warnPct 或 > 99 必须拒绝', () => {
      expect(
        validateSettingsBeforeSave(
          { storage_guard: { disk_warn_percent: 90, disk_critical_percent: 90 } as never },
          true,
        )?.level,
      ).toBe('error')
      expect(
        validateSettingsBeforeSave(
          { storage_guard: { disk_warn_percent: 85, disk_critical_percent: 100 } as never },
          true,
        )?.level,
      ).toBe('error')
    })
  })
})
