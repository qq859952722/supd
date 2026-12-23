import { describe, it, expect } from 'vitest'
import { supdYamlSchemas } from './yaml-schemas'

describe('supdYamlSchemas (E-04-04)', () => {
  const serviceEntry = supdYamlSchemas.find((s) => s.uri.endsWith('/service.schema.json'))
  const metaEntry = supdYamlSchemas.find((s) => s.uri.endsWith('/meta.schema.json'))

  it('service schema aligns enums, fields, and command types with backend contract', () => {
    expect(serviceEntry).toBeDefined()
    const props = (serviceEntry!.schema as { properties: Record<string, Record<string, unknown>> }).properties
    expect(props.on_disk_exceeded.enum).toEqual(['alert', 'stop'])
    expect(props.orphan_policy.enum).toEqual(['inherit', 'ignore'])
    expect(props.runtime).toBeDefined()
    expect(props.signals).toBeDefined()
    expect(Array.isArray(props.command.oneOf)).toBe(true)
    expect(serviceEntry!.fileMatch).toContain('*-service.yaml')
  })

  it('meta schema matches detail page *-meta.yaml virtual filenames', () => {
    expect(metaEntry).toBeDefined()
    expect(metaEntry!.fileMatch).toContain('*-meta.yaml')
  })
})
