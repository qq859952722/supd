// REQ-U-005/REQ-U-009: 服务配置可视化表单
// REQ-2.10: 可视化表单包含所有 service.yaml 字段
// 用于创建服务和编辑服务配置

import { useState, useMemo, type ReactNode } from 'react'
import { useQuery } from '@tanstack/react-query'
import { apiGet } from '@/lib/api-client'
import { z } from 'zod'
import { Card, CardHeader, CardTitle, CardContent } from '@/components/ui/Card'
import { Input } from '@/components/ui/Input'
import { Select } from '@/components/ui/Select'
import { Button } from '@/components/ui/Button'
import { IconPicker } from '@/components/common/IconPicker'
import { MountListEditor, parseMountString } from '@/components/common/MountListEditor'
import { ChevronDown, ChevronRight, HardDrive, FolderTree, ArrowRight, Info } from 'lucide-react'
import type { VirtualSystemsResponse } from '@/types/system'

// ===== 类型定义（对应 service.yaml 结构，REQ-2.3.2）=====

export interface ReadinessConfig {
  type: 'fd_notify' | 'tcp_check' | 'http_check' | 'script'
  fd?: number
  port?: number
  url?: string
  expected_status?: number
  check?: string[]
  interval_seconds?: number
  timeout_seconds?: number
}

export interface RestartConfig {
  policy: 'always' | 'on-failure' | 'never'
  backoff_ms?: number
  max_backoff_ms?: number
  multiplier?: number
  max_retries?: number
  reset_after_seconds?: number
}

export interface StopConfig {
  grace_seconds?: number
  timeout_seconds?: number
}

export interface LoggingConfig {
  enabled?: boolean
  max_size_mb?: number
  max_files?: number
}

export interface SignalsConfig {
  reload?: string
  rotate_logs?: string
  graceful_quit?: string
}

export interface ServiceConfig {
  name: string
  version?: string
  description?: string
  icon?: string
  autostart?: boolean
  command: string[]
  runtime?: string
  system?: string
  readonly_host_system?: boolean
  mounts?: string[]
  user?: string
  group?: string
  uid?: number // UID 模式：直接指定 uid（与 user 互斥）
  gid?: number // UID 模式：直接指定 gid（0 表示 = uid）
  groups?: number[] // UID 模式：补充组 gid 列表
  workdir?: string
  depends_on?: string[]
  tags?: string[]
  max_dir_size_mb?: number
  on_disk_exceeded?: 'alert' | 'stop' | ''
  orphan_policy?: 'inherit' | 'ignore' | ''
  readiness?: ReadinessConfig
  restart?: RestartConfig
  stop?: StopConfig
  logging?: LoggingConfig
  signals?: SignalsConfig
}

export interface ServiceFormProps {
  initial?: Partial<ServiceConfig>
  onSubmit: (config: ServiceConfig) => void
  onCancel?: () => void
  submitLabel?: string
  isLoading?: boolean
}

// ===== YAML 序列化/解析工具 =====

/** 将字符串转为 YAML 安全格式 */
function yamlStr(s: string): string {
  if (s === '' || /[\s#:{}\[\],&*!|>'"%@`]/.test(s) || /^\d/.test(s) || /^(true|false|null|yes|no|on|off)$/i.test(s)) {
    return `"${s.replace(/\\/g, '\\\\').replace(/"/g, '\\"')}"`
  }
  return s
}

/** 解析 YAML 标量值 */
function parseYamlValue(value: string): string | number | boolean | string[] {
  const v = value.trim()
  if ((v.startsWith('"') && v.endsWith('"')) || (v.startsWith("'") && v.endsWith("'"))) {
    return v.slice(1, -1)
  }
  if (v === 'true') return true
  if (v === 'false') return false
  if (/^-?\d+$/.test(v)) return parseInt(v, 10)
  if (/^-?\d+\.\d+$/.test(v)) return parseFloat(v)
  if (v.startsWith('[') && v.endsWith(']')) {
    const inner = v.slice(1, -1).trim()
    if (!inner) return []
    return inner.split(',').map((s) => String(parseYamlValue(s.trim())))
  }
  return v
}

/** 序列化 ServiceConfig 为 YAML 字符串 */
export function serializeServiceConfig(config: ServiceConfig): string {
  const lines: string[] = []

  lines.push(`name: ${yamlStr(config.name)}`)
  if (config.version) lines.push(`version: ${yamlStr(config.version)}`)
  if (config.description) lines.push(`description: ${yamlStr(config.description)}`)
  if (config.icon) lines.push(`icon: ${yamlStr(config.icon)}`)
  if (config.autostart !== undefined) lines.push(`autostart: ${config.autostart}`)

  if (config.command?.length) {
    lines.push('command:')
    for (const c of config.command) lines.push(`  - ${yamlStr(c)}`)
  }

  if (config.runtime) lines.push(`runtime: ${yamlStr(config.runtime)}`)
  if (config.system) lines.push(`system: ${yamlStr(config.system)}`)
  if (config.readonly_host_system) lines.push('readonly_host_system: true')
  if (config.mounts?.length) {
    lines.push('mounts:')
    for (const m of config.mounts) lines.push(`  - ${yamlStr(m)}`)
  }
  if (config.user) lines.push(`user: ${yamlStr(config.user)}`)
  if (config.group) lines.push(`group: ${yamlStr(config.group)}`)
  if (config.uid) lines.push(`uid: ${config.uid}`)
  if (config.gid) lines.push(`gid: ${config.gid}`)
  if (config.groups?.length) {
    lines.push('groups:')
    for (const g of config.groups) lines.push(`  - ${g}`)
  }
  if (config.workdir) lines.push(`workdir: ${yamlStr(config.workdir)}`)

  if (config.depends_on?.length) {
    lines.push('depends_on:')
    for (const d of config.depends_on) lines.push(`  - ${yamlStr(d)}`)
  }
  if (config.tags?.length) {
    lines.push('tags:')
    for (const tag of config.tags) lines.push(`  - ${yamlStr(tag)}`)
  }
  if (config.max_dir_size_mb !== undefined && config.max_dir_size_mb > 0) {
    lines.push(`max_dir_size_mb: ${config.max_dir_size_mb}`)
  }
  if (config.on_disk_exceeded) {
    lines.push(`on_disk_exceeded: ${yamlStr(config.on_disk_exceeded)}`)
  }
  if (config.orphan_policy) {
    lines.push(`orphan_policy: ${yamlStr(config.orphan_policy)}`)
  }

  if (config.readiness) {
    const r = config.readiness
    lines.push('readiness:')
    lines.push(`  type: ${r.type}`)
    if (r.fd !== undefined) lines.push(`  fd: ${r.fd}`)
    if (r.port !== undefined) lines.push(`  port: ${r.port}`)
    if (r.url) lines.push(`  url: ${yamlStr(r.url)}`)
    if (r.expected_status !== undefined) lines.push(`  expected_status: ${r.expected_status}`)
    if (r.check?.length) {
      lines.push('  check:')
      for (const c of r.check) lines.push(`    - ${yamlStr(c)}`)
    }
    if (r.interval_seconds !== undefined) lines.push(`  interval_seconds: ${r.interval_seconds}`)
    if (r.timeout_seconds !== undefined) lines.push(`  timeout_seconds: ${r.timeout_seconds}`)
  }

  if (config.restart) {
    const r = config.restart
    lines.push('restart:')
    lines.push(`  policy: ${r.policy}`)
    if (r.backoff_ms !== undefined) lines.push(`  backoff_ms: ${r.backoff_ms}`)
    if (r.max_backoff_ms !== undefined) lines.push(`  max_backoff_ms: ${r.max_backoff_ms}`)
    if (r.multiplier !== undefined) lines.push(`  multiplier: ${r.multiplier}`)
    if (r.max_retries !== undefined) lines.push(`  max_retries: ${r.max_retries}`)
    if (r.reset_after_seconds !== undefined) lines.push(`  reset_after_seconds: ${r.reset_after_seconds}`)
  }

  if (config.stop) {
    const s = config.stop
    lines.push('stop:')
    if (s.grace_seconds !== undefined) lines.push(`  grace_seconds: ${s.grace_seconds}`)
    if (s.timeout_seconds !== undefined) lines.push(`  timeout_seconds: ${s.timeout_seconds}`)
  }

  if (config.logging) {
    const l = config.logging
    lines.push('logging:')
    if (l.enabled !== undefined) lines.push(`  enabled: ${l.enabled}`)
    if (l.max_size_mb !== undefined) lines.push(`  max_size_mb: ${l.max_size_mb}`)
    if (l.max_files !== undefined) lines.push(`  max_files: ${l.max_files}`)
  }

  if (config.signals) {
    const s = config.signals
    lines.push('signals:')
    if (s.reload) lines.push(`  reload: ${yamlStr(s.reload)}`)
    if (s.rotate_logs) lines.push(`  rotate_logs: ${yamlStr(s.rotate_logs)}`)
    if (s.graceful_quit) lines.push(`  graceful_quit: ${yamlStr(s.graceful_quit)}`)
  }

  return lines.join('\n') + '\n'
}

/** 解析 service.yaml 字符串为 Partial<ServiceConfig> */
export function parseServiceYaml(yaml: string): Partial<ServiceConfig> {
  const result: Record<string, unknown> = {}
  const lines = yaml.split('\n')
  let i = 0

  while (i < lines.length) {
    const raw = lines[i]
    if (!raw) { i++; continue }
    const hashIdx = raw.indexOf('#')
    const line = hashIdx >= 0 ? raw.slice(0, hashIdx) : raw
    const trimmed = line.trim()

    if (!trimmed) { i++; continue }
    // 只处理顶层（无缩进）
    if (line.startsWith(' ') || line.startsWith('\t')) { i++; continue }

    const colonIdx = trimmed.indexOf(':')
    if (colonIdx < 0) { i++; continue }

    const key = trimmed.slice(0, colonIdx).trim()
    const value = trimmed.slice(colonIdx + 1).trim()

    if (value) {
      result[key] = parseYamlValue(value)
      i++
    } else {
      // 收集缩进行
      const blockLines: string[] = []
      i++
      while (i < lines.length) {
        const bLine = lines[i]
        if (!bLine) { i++; continue }
        if (bLine.trim() === '' || bLine.trim().startsWith('#')) { i++; continue }
        if (bLine.startsWith(' ') || bLine.startsWith('\t')) {
          blockLines.push(bLine)
          i++
        } else {
          break
        }
      }

      const firstBlock = blockLines[0]
      if (firstBlock && firstBlock.trim().startsWith('-')) {
        result[key] = blockLines.map((l) => parseYamlValue(l.trim().replace(/^-\s*/, '')))
      } else {
        result[key] = parseNestedObject(blockLines)
      }
    }
  }

  return result as unknown as Partial<ServiceConfig>
}

/** 解析嵌套对象（readiness/restart/stop/logging/signals） */
function parseNestedObject(lines: string[]): Record<string, unknown> {
  const obj: Record<string, unknown> = {}
  let i = 0

  while (i < lines.length) {
    const raw = lines[i]
    if (!raw) { i++; continue }
    const hashIdx = raw.indexOf('#')
    const line = hashIdx >= 0 ? raw.slice(0, hashIdx) : raw
    const trimmed = line.trim()

    if (!trimmed) { i++; continue }

    const colonIdx = trimmed.indexOf(':')
    if (colonIdx < 0) { i++; continue }

    const key = trimmed.slice(0, colonIdx).trim()
    const value = trimmed.slice(colonIdx + 1).trim()

    if (value) {
      obj[key] = parseYamlValue(value)
      i++
    } else {
      // 子数组（如 readiness.check）
      const currentIndent = line.length - line.trimStart().length
      const subBlock: string[] = []
      i++
      while (i < lines.length) {
        const sLine = lines[i]
        if (!sLine) { i++; continue }
        if (sLine.trim() === '') { i++; continue }
        const sIndent = sLine.length - sLine.trimStart().length
        if (sIndent > currentIndent) {
          subBlock.push(sLine)
          i++
        } else {
          break
        }
      }
      const firstSub = subBlock[0]
      if (firstSub && firstSub.trim().startsWith('-')) {
        obj[key] = subBlock.map((l) => parseYamlValue(l.trim().replace(/^-\s*/, '')))
      }
    }
  }

  return obj
}

// ===== 表单状态 =====

interface FormState {
  // 基本信息
  name: string
  version: string
  description: string
  icon: string
  tags: string
  // 启动配置
  command: string
  workdir: string
  runtime: string
  system: string
  readonlyHostSystem: boolean
  mounts: string[]
  autostart: boolean
  identityMode: 'user' | 'uid'
  user: string
  group: string
  uid: string
  gid: string
  groups: string
  depends_on: string
  // 就绪检查
  readinessType: string
  readinessFd: string
  readinessPort: string
  readinessUrl: string
  readinessExpectedStatus: string
  readinessCheck: string
  readinessInterval: string
  readinessTimeout: string
  // 重启策略
  restartPolicy: string
  backoffMs: string
  maxBackoffMs: string
  multiplier: string
  maxRetries: string
  resetAfterSeconds: string
  // 停止配置
  graceSeconds: string
  stopTimeoutSeconds: string
  // 日志配置
  loggingEnabled: boolean
  maxSizeMb: string
  maxFiles: string
  // 信号配置
  signalReload: string
  signalRotateLogs: string
  signalGracefulQuit: string
  // 空间配额与孤儿治理（v0.3.0 / 规格 v1.7）
  maxDirSizeMb: string
  onDiskExceeded: string
  orphanPolicy: string
}

function defaultFormState(): FormState {
  return {
    name: '',
    version: '1.0.0',
    description: '',
    icon: 'box',
    tags: '',
    command: '',
    workdir: '',
    runtime: '',
    system: '',
    readonlyHostSystem: false,
    mounts: [],
    autostart: true,
    identityMode: 'user',
    user: '',
    group: '',
    uid: '',
    gid: '',
    groups: '',
    depends_on: '',
    readinessType: 'none',
    readinessFd: '3',
    readinessPort: '80',
    readinessUrl: '',
    readinessExpectedStatus: '200',
    readinessCheck: '',
    readinessInterval: '1',
    readinessTimeout: '5',
    restartPolicy: 'default',
    backoffMs: '1000',
    maxBackoffMs: '30000',
    multiplier: '2',
    maxRetries: '0',
    resetAfterSeconds: '300',
    graceSeconds: '10',
    stopTimeoutSeconds: '60',
    loggingEnabled: true,
    maxSizeMb: '10',
    maxFiles: '5',
    signalReload: '',
    signalRotateLogs: '',
    signalGracefulQuit: '',
    maxDirSizeMb: '',
    onDiskExceeded: '',
    orphanPolicy: '',
  }
}

function formStateFromConfig(config?: Partial<ServiceConfig>): FormState {
  const base = defaultFormState()
  if (!config) return base
  return {
    ...base,
    name: config.name ?? '',
    version: config.version ?? '1.0.0',
    description: config.description ?? '',
    icon: config.icon ?? 'box',
    tags: config.tags?.join(', ') ?? '',
    command: Array.isArray(config.command) ? formatCommandWords(config.command) : String(config.command ?? ''),
    workdir: config.workdir ?? '',
    runtime: config.runtime ?? '',
    system: config.system ?? '',
    readonlyHostSystem: Boolean(config.readonly_host_system),
    mounts: Array.isArray(config.mounts) ? [...config.mounts] : [],
    autostart: config.autostart ?? true,
    identityMode: config.uid ? 'uid' : 'user',
    user: config.user ?? '',
    group: config.group ?? '',
    uid: config.uid?.toString() ?? '',
    gid: config.gid?.toString() ?? '',
    groups: config.groups?.join(', ') ?? '',
    depends_on: config.depends_on?.join(', ') ?? '',
    readinessType: config.readiness?.type ?? 'none',
    readinessFd: config.readiness?.fd?.toString() ?? '3',
    readinessPort: config.readiness?.port?.toString() ?? '80',
    readinessUrl: config.readiness?.url ?? '',
    readinessExpectedStatus: config.readiness?.expected_status?.toString() ?? '200',
    readinessCheck: Array.isArray(config.readiness?.check)
      ? formatCommandWords(config.readiness.check)
      : String(config.readiness?.check ?? ''),
    readinessInterval: config.readiness?.interval_seconds?.toString() ?? '1',
    readinessTimeout: config.readiness?.timeout_seconds?.toString() ?? '5',
    restartPolicy: config.restart?.policy ?? 'default',
    backoffMs: config.restart?.backoff_ms?.toString() ?? '1000',
    maxBackoffMs: config.restart?.max_backoff_ms?.toString() ?? '30000',
    multiplier: config.restart?.multiplier?.toString() ?? '2',
    maxRetries: config.restart?.max_retries?.toString() ?? '0',
    resetAfterSeconds: config.restart?.reset_after_seconds?.toString() ?? '300',
    graceSeconds: config.stop?.grace_seconds?.toString() ?? '10',
    stopTimeoutSeconds: config.stop?.timeout_seconds?.toString() ?? '60',
    loggingEnabled: config.logging?.enabled ?? true,
    maxSizeMb: config.logging?.max_size_mb?.toString() ?? '10',
    maxFiles: config.logging?.max_files?.toString() ?? '5',
    signalReload: config.signals?.reload ?? '',
    signalRotateLogs: config.signals?.rotate_logs ?? '',
    signalGracefulQuit: config.signals?.graceful_quit ?? '',
    maxDirSizeMb: config.max_dir_size_mb && config.max_dir_size_mb > 0 ? String(config.max_dir_size_mb) : '',
    onDiskExceeded: config.on_disk_exceeded ?? '',
    orphanPolicy: config.orphan_policy ?? '',
  }
}

function toInt(s: string): number | undefined {
  if (s === '') return undefined
  const n = parseInt(s, 10)
  return isNaN(n) ? undefined : n
}

// ===== E-03-001: zod 表单校验 =====

/** 数值字符串校验：空字符串合法（使用默认值），非空时需为 [min, max] 内的整数 */
function intStr(min: number, max: number, label: string) {
  return z.string().refine(
    (v) => {
      if (v === '') return true
      const n = Number(v)
      return Number.isInteger(n) && n >= min && n <= max
    },
    `${label}需为 ${min}-${max} 的整数`,
  )
}

const serviceFormSchema = z.object({
  name: z
    .string()
    .min(1, '服务名称不能为空')
    .regex(/^[a-z][a-z0-9-]*$/, '服务名称需匹配 ^[a-z][a-z0-9-]*$（小写字母开头，仅含小写字母、数字、连字符）'),
  version: z
    .string()
    .min(1, '版本不能为空')
    .regex(/^[0-9]+\.[0-9]+\.[0-9]+$/, '版本格式必须为 X.Y.Z，如 1.0.0'),
  command: z.string().min(1, '启动命令不能为空'),
  readinessFd: intStr(0, 65535, 'FD '),
  readinessPort: intStr(1, 65535, '端口 '),
  readinessExpectedStatus: intStr(100, 599, '期望状态码 '),
  readinessInterval: intStr(1, 3600, '检查间隔 '),
  readinessTimeout: intStr(1, 3600, '就绪超时 '),
  backoffMs: intStr(0, 3_600_000, '退避起始 '),
  maxBackoffMs: intStr(0, 3_600_000, '退避上限 '),
  multiplier: intStr(1, 100, '倍数 '),
  maxRetries: intStr(0, 1_000_000, '最大重试 '),
  resetAfterSeconds: intStr(1, 86400, '重置间隔 '),
  graceSeconds: intStr(1, 3600, '优雅等待 '),
  stopTimeoutSeconds: intStr(1, 3600, '停止超时 '),
  maxSizeMb: intStr(1, 10240, '单文件上限 '),
  maxFiles: intStr(1, 1000, '保留文件数 '),
  uid: intStr(1, 4294967295, 'UID '),
  gid: intStr(1, 4294967295, 'GID '),
  maxDirSizeMb: intStr(0, 10_485_760, '目录空间配额 '),
})

type FormErrors = Partial<Record<keyof FormState, string>>

/** 按 POSIX shell-word 规则拆分命令行字符串（保留引号内的空格参数，与后端 config.ParseCommandString 对齐） */
function parseCommandWords(input: string): string[] {
  const args: string[] = []
  let cur = ''
  let inToken = false
  let inSingle = false
  let inDouble = false
  let escaped = false
  for (const ch of input) {
    if (escaped) {
      if (inDouble && ch !== '"' && ch !== '\\' && ch !== '$' && ch !== '`') cur += '\\'
      cur += ch
      escaped = false
      inToken = true
      continue
    }
    if (inSingle) {
      if (ch === "'") inSingle = false
      else cur += ch
      continue
    }
    if (inDouble) {
      if (ch === '"') inDouble = false
      else if (ch === '\\') escaped = true
      else cur += ch
      continue
    }
    if (ch === '\\') { escaped = true; inToken = true }
    else if (ch === "'") { inSingle = true; inToken = true }
    else if (ch === '"') { inDouble = true; inToken = true }
    else if (/\s/.test(ch)) {
      if (inToken) { args.push(cur); cur = ''; inToken = false }
    } else { cur += ch; inToken = true }
  }
  if (inToken) args.push(cur)
  return args
}

/** 将命令参数数组格式化回表单单行字符串（含空格的参数自动加双引号） */
function formatCommandWords(args?: string[]): string {
  if (!args || args.length === 0) return ''
  return args
    .map((a) => (/[\s"'\\]/.test(a) ? `"${a.replace(/\\/g, '\\\\').replace(/"/g, '\\"')}"` : a))
    .join(' ')
}

/** 将表单状态转为 ServiceConfig */
function buildConfig(form: FormState): ServiceConfig {
  const config: ServiceConfig = {
    name: form.name.trim(),
    command: parseCommandWords(form.command.trim()),
  }

  if (form.version.trim()) config.version = form.version.trim()
  if (form.description.trim()) config.description = form.description.trim()
  if (form.icon) config.icon = form.icon
  config.autostart = form.autostart
  if (form.workdir.trim()) config.workdir = form.workdir.trim()
  if (form.system.trim()) {
    config.system = form.system.trim()
  } else {
    if (form.runtime.trim()) config.runtime = form.runtime.trim()
    if (form.readonlyHostSystem) config.readonly_host_system = true
  }
  const cleanMounts = form.mounts.map((m) => m.trim()).filter(Boolean)
  if (cleanMounts.length) config.mounts = cleanMounts
  // §2.2.13: User 模式（user/group）与 UID 模式（uid/gid/groups）互斥，由 identityMode 决定
  if (form.identityMode === 'uid') {
    const uid = toInt(form.uid)
    if (uid !== undefined && uid > 0) config.uid = uid
    const gid = toInt(form.gid)
    if (gid !== undefined && gid > 0) config.gid = gid
    const groupsNums = form.groups.split(',').map((s) => s.trim()).filter(Boolean).map(Number).filter((n) => !isNaN(n) && n > 0)
    if (groupsNums.length) config.groups = groupsNums
  } else {
    if (form.user.trim()) config.user = form.user.trim()
    if (form.group.trim()) config.group = form.group.trim()
  }

  const tags = form.tags.split(',').map((s) => s.trim()).filter(Boolean)
  if (tags.length) config.tags = tags
  const deps = form.depends_on.split(',').map((s) => s.trim()).filter(Boolean)
  if (deps.length) config.depends_on = deps

  // readiness
  if (form.readinessType !== 'none') {
    const r: ReadinessConfig = { type: form.readinessType as ReadinessConfig['type'] }
    if (form.readinessType === 'fd_notify') {
      const fd = toInt(form.readinessFd)
      if (fd !== undefined) r.fd = fd
    }
    if (form.readinessType === 'tcp_check') {
      const port = toInt(form.readinessPort)
      if (port !== undefined) r.port = port
    }
    if (form.readinessType === 'http_check') {
      if (form.readinessUrl.trim()) r.url = form.readinessUrl.trim()
      const status = toInt(form.readinessExpectedStatus)
      if (status !== undefined) r.expected_status = status
    }
    if (form.readinessType === 'script' && form.readinessCheck.trim()) {
      r.check = parseCommandWords(form.readinessCheck.trim())
    }
    const interval = toInt(form.readinessInterval)
    if (interval !== undefined) r.interval_seconds = interval
    const timeout = toInt(form.readinessTimeout)
    if (timeout !== undefined) r.timeout_seconds = timeout
    config.readiness = r
  }

  // restart
  if (form.restartPolicy !== 'default' && form.restartPolicy) {
    const r: RestartConfig = { policy: form.restartPolicy as RestartConfig['policy'] }
    const v = toInt(form.backoffMs); if (v !== undefined) r.backoff_ms = v
    const v2 = toInt(form.maxBackoffMs); if (v2 !== undefined) r.max_backoff_ms = v2
    const v3 = toInt(form.multiplier); if (v3 !== undefined) r.multiplier = v3
    const v4 = toInt(form.maxRetries); if (v4 !== undefined) r.max_retries = v4
    const v5 = toInt(form.resetAfterSeconds); if (v5 !== undefined) r.reset_after_seconds = v5
    config.restart = r
  }

  // stop
  const gs = toInt(form.graceSeconds)
  const ts = toInt(form.stopTimeoutSeconds)
  if (gs !== undefined || ts !== undefined) {
    config.stop = {}
    if (gs !== undefined) config.stop.grace_seconds = gs
    if (ts !== undefined) config.stop.timeout_seconds = ts
  }

  // logging
  config.logging = { enabled: form.loggingEnabled }
  const ms = toInt(form.maxSizeMb); if (ms !== undefined) config.logging.max_size_mb = ms
  const mf = toInt(form.maxFiles); if (mf !== undefined) config.logging.max_files = mf

  // signals
  if (form.signalReload.trim() || form.signalRotateLogs.trim() || form.signalGracefulQuit.trim()) {
    config.signals = {}
    if (form.signalReload.trim()) config.signals.reload = form.signalReload.trim()
    if (form.signalRotateLogs.trim()) config.signals.rotate_logs = form.signalRotateLogs.trim()
    if (form.signalGracefulQuit.trim()) config.signals.graceful_quit = form.signalGracefulQuit.trim()
  }

  // 空间配额与孤儿治理
  const maxDir = toInt(form.maxDirSizeMb)
  if (maxDir !== undefined && maxDir > 0) config.max_dir_size_mb = maxDir
  if (form.onDiskExceeded === 'alert' || form.onDiskExceeded === 'stop') {
    config.on_disk_exceeded = form.onDiskExceeded
  }
  if (form.orphanPolicy === 'inherit' || form.orphanPolicy === 'ignore') {
    config.orphan_policy = form.orphanPolicy
  }

  return config
}

// ===== 下拉选项 =====

const READINESS_TYPE_OPTIONS = [
  { value: 'none', label: '无就绪检查' },
  { value: 'fd_notify', label: 'fd_notify（FD 通知）' },
  { value: 'tcp_check', label: 'tcp_check（TCP 检查）' },
  { value: 'http_check', label: 'http_check（HTTP 检查）' },
  { value: 'script', label: 'script（脚本检查）' },
]

const RESTART_POLICY_OPTIONS = [
  { value: 'default', label: '全局默认（不设置）' },
  { value: 'always', label: 'always（总是重启）' },
  { value: 'on-failure', label: 'on-failure（失败时重启）' },
  { value: 'never', label: 'never（从不重启）' },
]

const ON_DISK_EXCEEDED_OPTIONS = [
  { value: '', label: '默认（仅告警通知）' },
  { value: 'alert', label: 'alert（仅告警通知）' },
  { value: 'stop', label: 'stop（超限自动停止服务）' },
]

const ORPHAN_POLICY_OPTIONS = [
  { value: '', label: '默认（继承全局策略）' },
  { value: 'inherit', label: 'inherit（继承全局策略）' },
  { value: 'ignore', label: 'ignore（豁免该服务孤儿进程）' },
]

// ===== 辅助组件 =====

function Field({
  label,
  required,
  hint,
  error,
  children,
}: {
  label: string
  required?: boolean
  hint?: string
  error?: string
  children: ReactNode
}) {
  return (
    <div>
      <label className="text-sm text-[var(--color-text-secondary)]">
        {label} {required && <span className="text-[var(--color-text-error)]">*</span>}
      </label>
      <div className="mt-1">{children}</div>
      {error ? (
        <p className="mt-1 text-xs text-[var(--color-text-error)]">{error}</p>
      ) : hint ? (
        <p className="mt-1 text-xs text-[var(--color-text-tertiary)]">{hint}</p>
      ) : null}
    </div>
  )
}

function CollapsibleSection({
  title,
  defaultOpen = true,
  children,
}: {
  title: string
  defaultOpen?: boolean
  children: ReactNode
}) {
  const [open, setOpen] = useState(defaultOpen)
  return (
    <Card>
      <CardHeader>
        <button
          type="button"
          onClick={() => setOpen((v) => !v)}
          className="flex w-full items-center justify-between"
        >
          <CardTitle className="text-sm">{title}</CardTitle>
          {open ? <ChevronDown className="h-4 w-4 text-[var(--color-text-tertiary)]" /> : <ChevronRight className="h-4 w-4 text-[var(--color-text-tertiary)]" />}
        </button>
      </CardHeader>
      {open && <CardContent className="space-y-3">{children}</CardContent>}
    </Card>
  )
}

function Toggle({
  checked,
  onChange,
  label,
}: {
  checked: boolean
  onChange: (v: boolean) => void
  label: string
}) {
  return (
    <div className="flex items-center gap-2">
      <button
        type="button"
        role="switch"
        aria-checked={checked}
        onClick={() => onChange(!checked)}
        className={`relative inline-flex h-5 w-9 shrink-0 cursor-pointer rounded-full border-2 border-transparent transition-colors ${checked ? 'bg-[var(--color-brand-primary)]' : 'bg-[var(--color-border-secondary)]'}`}
      >
        <span className={`pointer-events-none inline-block h-4 w-4 transform rounded-full bg-white shadow-sm transition-transform ${checked ? 'translate-x-4' : 'translate-x-0'}`} />
      </button>
      <label className="text-sm text-[var(--color-text-secondary)]">{label}</label>
    </div>
  )
}

// ===== 主组件 =====

export function ServiceForm({ initial, onSubmit, onCancel, submitLabel = '提交', isLoading }: ServiceFormProps) {
  const [form, setForm] = useState<FormState>(() => formStateFromConfig(initial))
  // E-03-001: 字段级校验错误状态
  const [errors, setErrors] = useState<FormErrors>({})

  // 运行时列表从 /api/runtimes 动态获取（含兜底内置）
  const { data: runtimesData } = useQuery({
    queryKey: ['runtimes'],
    queryFn: () => apiGet<{ runtimes: Array<{ alias: string; available: boolean }> }>('/api/runtimes'),
  })
  // 虚拟系统列表从 /api/systems 动态获取
  const { data: systemsData } = useQuery({
    queryKey: ['virtual-systems'],
    queryFn: () => apiGet<VirtualSystemsResponse>('/api/systems'),
  })

  const selectedSystemItem = useMemo(
    () => (systemsData?.systems ?? []).find((s) => s.name === form.system),
    [systemsData, form.system],
  )

  const systemOptions = useMemo(() => {
    const opts = [{ value: '', label: '不使用（原生直跑）' }]
    const seen = new Set<string>()
    for (const s of systemsData?.systems ?? []) {
      seen.add(s.name)
      const osTag = s.os_name ? ` [${s.os_name}]` : ''
      const desc = s.description ? ` — ${s.description}` : ''
      opts.push({
        value: s.name,
        label: `${s.name}${osTag}${desc}`,
      })
    }
    if (form.system && !seen.has(form.system)) {
      opts.push({ value: form.system, label: `${form.system}（未导入）` })
    }
    return opts
  }, [systemsData, form.system])

  // 计算最终生效的叠加挂载视图（系统层 < 自动默认 /opt/<svc> < 服务层）
  const effectiveMountsPreview = useMemo(() => {
    const svcName = form.name.trim() || '<service>'
    type LayerMount = {
      source: string
      target: string
      readOnly: boolean
      layer: '系统层' | '自动默认' | '服务层'
    }
    const order: string[] = []
    const byTarget = new Map<string, LayerMount>()

    const upsert = (raw: string, layer: LayerMount['layer']) => {
      const parsed = parseMountString(raw)
      if (!parsed.source || !parsed.target) return
      if (!byTarget.has(parsed.target)) order.push(parsed.target)
      byTarget.set(parsed.target, { ...parsed, layer })
    }

    if (form.system) {
      for (const m of selectedSystemItem?.mounts ?? []) upsert(m, '系统层')
      upsert(`services/${svcName}:/opt/${svcName}:rw`, '自动默认')
    }
    for (const m of form.mounts) {
      if (m.trim()) upsert(m, '服务层')
    }
    return order.map((t) => byTarget.get(t)!).filter(Boolean)
  }, [form.system, form.name, form.mounts, selectedSystemItem])
  const runtimeOptions = useMemo(() => {
    const opts = [{ value: '', label: '无（直接执行）' }]
    const seen = new Set<string>()
    if (runtimesData?.runtimes) {
      for (const rt of runtimesData.runtimes) {
        if (rt.available && !seen.has(rt.alias)) {
          seen.add(rt.alias)
          opts.push({ value: rt.alias, label: rt.alias })
        }
      }
    }
    // 运行时列表来自 API（不再内置 bash/sh/python3/node 兜底）
    // 当前值不在列表中时追加（如自定义路径）
    if (form.runtime && !seen.has(form.runtime)) {
      opts.push({ value: form.runtime, label: form.runtime })
    }
    return opts
  }, [runtimesData, form.runtime])

  const set = <K extends keyof FormState>(key: K, value: FormState[K]) => {
    setForm((f) => ({ ...f, [key]: value }))
    // 字段被编辑后清除其错误提示
    setErrors((prev) => {
      if (!prev[key]) return prev
      const next = { ...prev }
      delete next[key]
      return next
    })
  }

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault()
    const result = serviceFormSchema.safeParse(form)
    if (!result.success) {
      const fieldErrors: FormErrors = {}
      for (const issue of result.error.issues) {
        const key = issue.path[0] as keyof FormState
        if (!fieldErrors[key]) {
          fieldErrors[key] = issue.message
        }
      }
      setErrors(fieldErrors)
      return
    }
    setErrors({})
    onSubmit(buildConfig(form))
  }

  const isValid = form.name.trim() !== '' && form.command.trim() !== ''

  return (
    <form onSubmit={handleSubmit} className="space-y-3">
      {/* 基本信息 */}
      <CollapsibleSection title="基本信息">
        <Field label="服务名称" required hint="正则 ^[a-z][a-z0-9-]*$" error={errors.name}>
          <Input
            value={form.name}
            onChange={(e) => set('name', e.target.value)}
            placeholder="my-service"
          />
        </Field>
        <div className="grid grid-cols-2 gap-3">
          <Field label="版本" required hint="格式 X.Y.Z" error={errors.version}>
            <Input
              value={form.version}
              onChange={(e) => set('version', e.target.value)}
              placeholder="1.0.0"
            />
          </Field>
          <Field label="图标">
            <IconPicker
              value={form.icon}
              onChange={(v) => set('icon', v)}
            />
          </Field>
        </div>
        <Field label="描述">
          <Input
            value={form.description}
            onChange={(e) => set('description', e.target.value)}
            placeholder="服务描述（可选）"
          />
        </Field>
        <Field label="标签" hint="逗号分隔">
          <Input
            value={form.tags}
            onChange={(e) => set('tags', e.target.value)}
            placeholder="web, api, backend"
          />
        </Field>
      </CollapsibleSection>

      {/* 启动配置 */}
      <CollapsibleSection title="启动配置">
        <Field label="启动命令" required hint="命令将以空格分割为数组；含空格的路径或参数请保存后切换到 YAML 编辑模式直接编辑 command 数组" error={errors.command}>
          <Input
            value={form.command}
            onChange={(e) => set('command', e.target.value)}
            placeholder="/usr/bin/myapp --flag arg"
          />
        </Field>
        <div className="grid grid-cols-2 gap-3">
          <Field label="工作目录" hint="可选；支持绝对路径或相对路径（基于服务根目录解析）；留空则使用服务根目录">
            <Input
              value={form.workdir}
              onChange={(e) => set('workdir', e.target.value)}
              placeholder="留空=服务根目录；或绝对路径 /var/lib/app；或相对路径 config"
            />
          </Field>
          <Field label="运行时" hint="bash / sh、已注册运行时别名或可执行文件绝对路径">
            <Input
              value={form.runtime}
              onChange={(e) => set('runtime', e.target.value)}
              placeholder="bash / sh 或已注册运行时别名/绝对路径"
              list="service-form-runtime-options"
            />
            <datalist id="service-form-runtime-options">
              {runtimeOptions.filter((o) => o.value).map((o) => (
                <option key={o.value} value={o.value} />
              ))}
            </datalist>
          </Field>
        </div>
        <Field label="执行身份" hint="按用户名（需存在于 /etc/passwd）或按 UID（直接指定数字，适用于 NAS 固定 uid 服务）；两者互斥，留空则继承 supd 启动用户">
          <div className="flex gap-2">
            <button
              type="button"
              onClick={() => set('identityMode', 'user')}
              className={`px-3 py-1.5 text-sm rounded-md border transition-colors ${form.identityMode === 'user' ? 'bg-[var(--color-brand-primary)] text-white border-[var(--color-brand-primary)]' : 'border-[var(--color-border-secondary)] text-[var(--color-text-secondary)] hover:bg-[var(--color-bg-secondary)]'}`}
            >
              按用户名（user/group）
            </button>
            <button
              type="button"
              onClick={() => set('identityMode', 'uid')}
              className={`px-3 py-1.5 text-sm rounded-md border transition-colors ${form.identityMode === 'uid' ? 'bg-[var(--color-brand-primary)] text-white border-[var(--color-brand-primary)]' : 'border-[var(--color-border-secondary)] text-[var(--color-text-secondary)] hover:bg-[var(--color-bg-secondary)]'}`}
            >
              按 UID（uid/gid/groups）
            </button>
          </div>
        </Field>
        {form.identityMode === 'user' ? (
          <div className="grid grid-cols-2 gap-3">
            <Field label="运行用户">
              <Input
                value={form.user}
                onChange={(e) => set('user', e.target.value)}
                placeholder="root"
              />
            </Field>
            <Field label="用户组">
              <Input
                value={form.group}
                onChange={(e) => set('group', e.target.value)}
                placeholder="root"
              />
            </Field>
          </div>
        ) : (
          <>
            <div className="grid grid-cols-2 gap-3">
              <Field label="UID" hint="直接指定数字 uid" error={errors.uid}>
                <Input
                  type="number"
                  value={form.uid}
                  onChange={(e) => set('uid', e.target.value)}
                  placeholder="1000"
                />
              </Field>
              <Field label="GID" hint="留空则等于 UID">
                <Input
                  type="number"
                  value={form.gid}
                  onChange={(e) => set('gid', e.target.value)}
                  placeholder="1000"
                />
              </Field>
            </div>
            <Field label="补充组（groups）" hint="逗号分隔的 gid 列表（可选）">
              <Input
                value={form.groups}
                onChange={(e) => set('groups', e.target.value)}
                placeholder="27, 100"
              />
            </Field>
          </>
        )}
        <Field label="依赖服务" hint="逗号分隔">
          <Input
            value={form.depends_on}
            onChange={(e) => set('depends_on', e.target.value)}
            placeholder="service1, service2"
          />
        </Field>
        <Toggle
          checked={form.autostart}
          onChange={(v) => set('autostart', v)}
          label="开机自启（autostart）"
        />
      </CollapsibleSection>

      {/* 独立区块 1：虚拟系统（system） */}
      <CollapsibleSection title="虚拟系统（system）" defaultOpen={Boolean(form.system)}>
        <Field
          label="绑定虚拟系统"
          hint="将服务切入独立的持久化 Linux 用户态根文件系统运行（如 Debian/Ubuntu）；留空表示原生直跑"
        >
          <Select
            options={systemOptions}
            value={form.system}
            onChange={(e) => {
              const v = e.target.value
              set('system', v)
              if (v) {
                set('runtime', '')
                set('readonlyHostSystem', false)
              }
            }}
          />
        </Field>

        {form.system && (
          <div className="rounded-lg border border-[var(--color-brand-primary)]/30 bg-[var(--color-brand-primary)]/5 p-3 space-y-1.5 text-xs">
            <div className="flex items-center gap-2 font-medium text-[var(--color-text-primary)]">
              <HardDrive className="h-3.5 w-3.5 text-[var(--color-brand-primary)]" />
              <span>已绑定虚拟系统：{form.system}</span>
              {selectedSystemItem?.os_name && (
                <span className="px-1.5 py-0.5 rounded bg-[var(--color-surface-primary)] text-[var(--color-text-secondary)] font-normal">
                  {selectedSystemItem.os_name}
                </span>
              )}
              {selectedSystemItem?.readonly && (
                <span className="px-1.5 py-0.5 rounded bg-amber-500/15 text-amber-600 dark:text-amber-400 font-normal">
                  只读根文件系统
                </span>
              )}
            </div>
            <p className="text-[var(--color-text-secondary)]">
              服务目录 <code className="font-mono">services/{form.name.trim() || '<svc>'}</code> 将自动挂载到虚拟系统内{' '}
              <code className="font-mono">/opt/{form.name.trim() || '<svc>'}</code>，默认工作目录自动指向该路径；外层{' '}
              <code className="font-mono">runtime</code> 已自动停用（互斥）。
            </p>
            {(selectedSystemItem?.mounts?.length ?? 0) > 0 && (
              <p className="text-[var(--color-text-tertiary)]">
                将自动继承该虚拟系统的 {selectedSystemItem!.mounts.length} 条系统级共享挂载（可在下方「虚拟路径」中按目标路径覆盖）。
              </p>
            )}
          </div>
        )}
      </CollapsibleSection>

      {/* 独立区块 2：虚拟路径（mounts） */}
      <CollapsibleSection title="虚拟路径（mounts）" defaultOpen={form.mounts.length > 0 || form.readonlyHostSystem}>
        {!form.system && (
          <div className="rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)]/50 p-3">
            <label className="flex items-start gap-2.5 cursor-pointer">
              <input
                type="checkbox"
                checked={form.readonlyHostSystem}
                onChange={(e) => set('readonlyHostSystem', e.target.checked)}
                className="mt-0.5"
              />
              <div>
                <p className="text-sm font-medium text-[var(--color-text-primary)]">
                  只读保护外层系统目录（readonly_host_system）
                </p>
                <p className="text-xs text-[var(--color-text-tertiary)] mt-0.5">
                  仅在未绑定虚拟系统且配置了虚拟路径时生效：将外层容器的 /usr、/etc、/opt 等目录以只读挂载，防止服务写入临时镜像层。
                </p>
              </div>
            </label>
          </div>
        )}

        <div className="space-y-1.5">
          <div className="flex items-center gap-1.5 text-xs text-[var(--color-text-tertiary)]">
            <Info className="h-3.5 w-3.5 shrink-0" />
            <span>
              独立于虚拟系统生效，也可叠加在虚拟系统之上，将程序硬编码路径重定向到持久化目录或 NAS 存储。
            </span>
          </div>
          <MountListEditor
            value={form.mounts}
            onChange={(next) => set('mounts', next)}
            scope="service"
            serviceName={form.name.trim() || undefined}
          />
        </div>

        {effectiveMountsPreview.length > 0 && (
          <div className="rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)]/60 p-3 space-y-2">
            <div className="flex items-center gap-1.5 text-xs font-medium text-[var(--color-text-secondary)]">
              <FolderTree className="h-3.5 w-3.5 text-[var(--color-brand-primary)]" />
              <span>最终生效挂载视图（按叠加顺序：系统层 &lt; 自动默认 &lt; 服务层）</span>
            </div>
            <div className="space-y-1.5">
              {effectiveMountsPreview.map((item) => (
                <div
                  key={item.target}
                  className="flex items-center justify-between gap-2 rounded bg-[var(--color-surface-primary)] px-2.5 py-1.5 text-xs font-mono border border-[var(--color-border-primary)]/60"
                >
                  <div className="flex items-center gap-1.5 min-w-0 truncate">
                    <span className="truncate text-[var(--color-text-secondary)]">{item.source}</span>
                    <ArrowRight className="h-3 w-3 shrink-0 text-[var(--color-text-tertiary)]" />
                    <span className="truncate font-semibold text-[var(--color-text-primary)]">{item.target}</span>
                  </div>
                  <div className="flex items-center gap-1.5 shrink-0">
                    <span
                      className={`px-1.5 py-0.5 rounded text-[11px] font-sans ${
                        item.readOnly
                          ? 'bg-amber-500/15 text-amber-600 dark:text-amber-400'
                          : 'bg-emerald-500/15 text-emerald-600 dark:text-emerald-400'
                      }`}
                    >
                      {item.readOnly ? '只读 RO' : '读写 RW'}
                    </span>
                    <span
                      className={`px-1.5 py-0.5 rounded text-[11px] font-sans ${
                        item.layer === '服务层'
                          ? 'bg-[var(--color-brand-primary)]/15 text-[var(--color-brand-primary)]'
                          : item.layer === '自动默认'
                            ? 'bg-sky-500/15 text-sky-600 dark:text-sky-400'
                            : 'bg-[var(--color-surface-secondary)] text-[var(--color-text-tertiary)]'
                      }`}
                    >
                      {item.layer}
                    </span>
                  </div>
                </div>
              ))}
            </div>
          </div>
        )}
      </CollapsibleSection>

      {/* 就绪检查 */}
      <CollapsibleSection title="就绪检查（readiness）" defaultOpen={false}>
        <Field label="检查类型">
          <Select
            options={READINESS_TYPE_OPTIONS}
            value={form.readinessType}
            onChange={(e) => set('readinessType', e.target.value)}
            placeholder=""
          />
        </Field>

        {form.readinessType === 'fd_notify' && (
          <Field label="FD（文件描述符）" error={errors.readinessFd}>
            <Input
              type="number"
              value={form.readinessFd}
              onChange={(e) => set('readinessFd', e.target.value)}
              placeholder="3"
            />
          </Field>
        )}

        {form.readinessType === 'tcp_check' && (
          <Field label="端口（port）" error={errors.readinessPort}>
            <Input
              type="number"
              value={form.readinessPort}
              onChange={(e) => set('readinessPort', e.target.value)}
              placeholder="80"
            />
          </Field>
        )}

        {form.readinessType === 'http_check' && (
          <>
            <Field label="URL">
              <Input
                value={form.readinessUrl}
                onChange={(e) => set('readinessUrl', e.target.value)}
                placeholder="http://localhost:7979/health"
              />
            </Field>
            <Field label="期望状态码（expected_status）" error={errors.readinessExpectedStatus}>
              <Input
                type="number"
                value={form.readinessExpectedStatus}
                onChange={(e) => set('readinessExpectedStatus', e.target.value)}
                placeholder="200"
              />
            </Field>
          </>
        )}

        {form.readinessType === 'script' && (
          <Field label="检查命令（check）" hint="空格分割为数组">
            <Input
              value={form.readinessCheck}
              onChange={(e) => set('readinessCheck', e.target.value)}
              placeholder="/usr/bin/check.sh --flag"
            />
          </Field>
        )}

        {form.readinessType !== 'none' && (
          <div className="grid grid-cols-2 gap-3">
            <Field label="检查间隔（interval_seconds，默认1）" error={errors.readinessInterval}>
              <Input
                type="number"
                value={form.readinessInterval}
                onChange={(e) => set('readinessInterval', e.target.value)}
                placeholder="1"
              />
            </Field>
            <Field label="超时（timeout_seconds，默认5）" error={errors.readinessTimeout}>
              <Input
                type="number"
                value={form.readinessTimeout}
                onChange={(e) => set('readinessTimeout', e.target.value)}
                placeholder="5"
              />
            </Field>
          </div>
        )}
      </CollapsibleSection>

      {/* 重启策略 */}
      <CollapsibleSection title="重启策略（restart）" defaultOpen={false}>
        <Field label="策略（policy）">
          <Select
            options={RESTART_POLICY_OPTIONS}
            value={form.restartPolicy}
            onChange={(e) => set('restartPolicy', e.target.value)}
            placeholder=""
          />
        </Field>
        {form.restartPolicy !== 'default' && (
          <>
            <div className="grid grid-cols-2 gap-3">
              <Field label="退避起始（backoff_ms，默认1000）" error={errors.backoffMs}>
                <Input
                  type="number"
                  value={form.backoffMs}
                  onChange={(e) => set('backoffMs', e.target.value)}
                  placeholder="1000"
                />
              </Field>
              <Field label="退避上限（max_backoff_ms，默认30000）" error={errors.maxBackoffMs}>
                <Input
                  type="number"
                  value={form.maxBackoffMs}
                  onChange={(e) => set('maxBackoffMs', e.target.value)}
                  placeholder="30000"
                />
              </Field>
            </div>
            <div className="grid grid-cols-3 gap-3">
              <Field label="倍数（multiplier，默认2）" error={errors.multiplier}>
                <Input
                  type="number"
                  value={form.multiplier}
                  onChange={(e) => set('multiplier', e.target.value)}
                  placeholder="2"
                />
              </Field>
              <Field label="最大重试（max_retries，默认0=无限）" error={errors.maxRetries}>
                <Input
                  type="number"
                  value={form.maxRetries}
                  onChange={(e) => set('maxRetries', e.target.value)}
                  placeholder="0"
                />
              </Field>
              <Field label="重置间隔（reset_after_seconds，默认300）" error={errors.resetAfterSeconds}>
                <Input
                  type="number"
                  value={form.resetAfterSeconds}
                  onChange={(e) => set('resetAfterSeconds', e.target.value)}
                  placeholder="300"
                />
              </Field>
            </div>
          </>
        )}
      </CollapsibleSection>

      {/* 停止配置 */}
      <CollapsibleSection title="停止配置（stop）" defaultOpen={false}>
        <div className="grid grid-cols-2 gap-3">
          <Field label="优雅等待（grace_seconds，默认10）" error={errors.graceSeconds}>
            <Input
              type="number"
              value={form.graceSeconds}
              onChange={(e) => set('graceSeconds', e.target.value)}
              placeholder="10"
            />
          </Field>
          <Field label="停止超时（timeout_seconds，默认60）" error={errors.stopTimeoutSeconds}>
            <Input
              type="number"
              value={form.stopTimeoutSeconds}
              onChange={(e) => set('stopTimeoutSeconds', e.target.value)}
              placeholder="60"
            />
          </Field>
        </div>
      </CollapsibleSection>

      {/* 日志配置 */}
      <CollapsibleSection title="日志配置（logging）" defaultOpen={false}>
        <Toggle
          checked={form.loggingEnabled}
          onChange={(v) => set('loggingEnabled', v)}
          label="启用日志（enabled）"
        />
        <div className="grid grid-cols-2 gap-3">
          <Field label="单文件上限（max_size_mb，默认10）" error={errors.maxSizeMb}>
            <Input
              type="number"
              value={form.maxSizeMb}
              onChange={(e) => set('maxSizeMb', e.target.value)}
              placeholder="10"
            />
          </Field>
          <Field label="保留文件数（max_files，默认5）" error={errors.maxFiles}>
            <Input
              type="number"
              value={form.maxFiles}
              onChange={(e) => set('maxFiles', e.target.value)}
              placeholder="5"
            />
          </Field>
        </div>
      </CollapsibleSection>

      {/* 信号配置 */}
      <CollapsibleSection title="信号配置（signals）" defaultOpen={false}>
        <div className="grid grid-cols-3 gap-3">
          <Field label="reload" hint="如 HUP">
            <Input
              value={form.signalReload}
              onChange={(e) => set('signalReload', e.target.value)}
              placeholder="HUP"
            />
          </Field>
          <Field label="rotate_logs" hint="如 USR1">
            <Input
              value={form.signalRotateLogs}
              onChange={(e) => set('signalRotateLogs', e.target.value)}
              placeholder="USR1"
            />
          </Field>
          <Field label="graceful_quit" hint="如 QUIT">
            <Input
              value={form.signalGracefulQuit}
              onChange={(e) => set('signalGracefulQuit', e.target.value)}
              placeholder="QUIT"
            />
          </Field>
        </div>
      </CollapsibleSection>

      {/* 空间配额与孤儿治理 */}
      <CollapsibleSection title="空间配额与孤儿治理（防爆盘 / 进程治理）" defaultOpen={false}>
        <div className="grid grid-cols-3 gap-3">
          <Field
            label="目录空间配额（MB）"
            hint="max_dir_size_mb，留空或 0 表示继承全局默认 / 不限"
            error={errors.maxDirSizeMb}
          >
            <Input
              type="number"
              min={0}
              value={form.maxDirSizeMb}
              onChange={(e) => set('maxDirSizeMb', e.target.value)}
              placeholder="0（不限）"
            />
          </Field>
          <Field
            label="超配额处置策略"
            hint="on_disk_exceeded，超出配额时的动作"
          >
            <Select
              value={form.onDiskExceeded}
              onChange={(e) => set('onDiskExceeded', e.target.value)}
              options={ON_DISK_EXCEEDED_OPTIONS}
            />
          </Field>
          <Field
            label="孤儿进程治理策略"
            hint="orphan_policy，控制是否豁免该服务残留进程"
          >
            <Select
              value={form.orphanPolicy}
              onChange={(e) => set('orphanPolicy', e.target.value)}
              options={ORPHAN_POLICY_OPTIONS}
            />
          </Field>
        </div>
      </CollapsibleSection>

      {/* 提交按钮 */}
      <div className="flex justify-end gap-2 pt-2">
        {onCancel && (
          <Button type="button" variant="default" disabled={isLoading} onClick={onCancel}>
            取消
          </Button>
        )}
        <Button type="submit" variant="primary" disabled={!isValid || isLoading}>
          {isLoading ? '提交中...' : submitLabel}
        </Button>
      </div>
    </form>
  )
}
