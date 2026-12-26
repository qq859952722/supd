import { describe, expect, it } from 'vitest'
import { dedupTags, formatCommandWords, parseCommandWords } from './service-yaml'
import { parseServiceYaml, serializeServiceConfig } from '@/components/service/ServiceForm'

describe('service-yaml command word round-trip (E-03-03)', () => {
  const cases: string[][] = [
    ['./app'],
    ['/usr/bin/env', 'python3', 'main.py'],
    ['sh', '-c', 'echo hello world'],
    ['cmd', '', 'after-empty'],
    ['cmd', 'a"b', "c'd", 'e\\f'],
    [''],
    ['a', 'b c', '', 'd "e" f'],
    ['bin/tool', '--flag=val with spaces', '--empty='],
  ]

  it.each(cases)('round-trips %j', (...args) => {
    const formatted = formatCommandWords(args)
    const parsed = parseCommandWords(formatted)
    expect(parsed).toEqual(args)
  })
})

describe('dedupTags (E-03-04)', () => {
  it('deduplicates and trims tags preserving order', () => {
    expect(dedupTags(['web', ' api ', 'web', '', 'db', 'api'])).toEqual(['web', 'api', 'db'])
  })
})

describe('serializeServiceConfig / parseServiceYaml round-trip (M7)', () => {
  it('preserves comments, unknown fields, and empty command args', () => {
    const original = `# service header comment
name: demo
command:
  - /bin/tool
  - ""
  - --flag
autostart: false
custom_extra_key: keep-me
tags:
  - web
  - web
`
    const parsed = parseServiceYaml(original)
    expect(parsed.command).toEqual(['/bin/tool', '', '--flag'])
    expect(parsed.autostart).toBe(false)
    const serialized = serializeServiceConfig(
      {
        name: 'demo',
        command: ['/bin/tool', '', '--flag'],
        autostart: false,
        tags: ['web'],
      },
      original,
    )
    expect(serialized).toContain('# service header comment')
    expect(serialized).toContain('custom_extra_key: keep-me')
    const reparsed = parseServiceYaml(serialized)
    expect(reparsed.command).toEqual(['/bin/tool', '', '--flag'])
    expect(reparsed.autostart).toBe(false)
  })
})
