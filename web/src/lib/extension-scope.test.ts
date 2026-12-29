import { describe, expect, it } from 'vitest'
import {
  getExtensionDetailPath,
  getExtensionEnvPath,
  getExtensionScopeKey,
} from '@/lib/extension-scope'

describe('extension-scope SSOT', () => {
  it('getExtensionEnvPath: 优先保留非空 envPath（兼容自定义 extension_dirs）', () => {
    expect(getExtensionEnvPath('foo', 'svc-a', 'my-exts/foo/env.yaml')).toBe('my-exts/foo/env.yaml')
    expect(getExtensionEnvPath('foo', undefined, '  my-exts/foo/env.yaml  ')).toBe('my-exts/foo/env.yaml')
  })

  it('getExtensionEnvPath: envPath 缺失时按服务/全局作用域回退', () => {
    expect(getExtensionEnvPath('foo', 'svc-a', undefined)).toBe('services/svc-a/extensions/foo/env.yaml')
    expect(getExtensionEnvPath('foo', 'svc-a', '')).toBe('services/svc-a/extensions/foo/env.yaml')
    expect(getExtensionEnvPath('foo', undefined, undefined)).toBe('extensions/foo/env.yaml')
    expect(getExtensionEnvPath('foo', '   ', '   ')).toBe('extensions/foo/env.yaml')
  })

  it('getExtensionDetailPath: 正确编码名称并保留 service 与 tab 参数', () => {
    expect(getExtensionDetailPath('my-ext')).toBe('/extensions/my-ext')
    expect(getExtensionDetailPath('my-ext', 'svc-a')).toBe('/extensions/my-ext?service=svc-a')
    expect(getExtensionDetailPath('my-ext', 'svc-a', 'env')).toBe('/extensions/my-ext?service=svc-a&tab=env')
    expect(getExtensionDetailPath('my-ext', undefined, 'history')).toBe('/extensions/my-ext?tab=history')
  })

  it('getExtensionScopeKey: 全局与服务级同名扩展键互不冲突', () => {
    expect(getExtensionScopeKey('shared', undefined)).toBe('global:shared')
    expect(getExtensionScopeKey('shared', 'svc-a')).toBe('svc:svc-a:shared')
    expect(getExtensionScopeKey('shared', 'global')).not.toBe(getExtensionScopeKey('shared', undefined))
  })
})
