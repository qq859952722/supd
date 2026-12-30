import { Input } from '@/components/ui/Input'
import { Button } from '@/components/ui/Button'
import { ArrowRight, FolderInput, FolderOutput, Lock, Unlock, Plus, Trash2, AlertCircle, Sparkles } from 'lucide-react'

export interface ParsedMountRow {
  source: string
  target: string
  readOnly: boolean
}

export function parseMountString(raw: string): ParsedMountRow {
  const parts = raw.split(':')
  const source = (parts[0] ?? '').trim()
  const target = (parts[1] ?? '').trim()
  const mode = (parts[2] ?? 'rw').trim().toLowerCase()
  return {
    source,
    target,
    readOnly: mode === 'ro',
  }
}

export function formatMountRow(row: ParsedMountRow): string {
  return `${row.source.trim()}:${row.target.trim()}:${row.readOnly ? 'ro' : 'rw'}`
}

const FORBIDDEN_PREFIXES = ['/proc', '/dev', '/sys']

function validateRow(row: ParsedMountRow, allRows: ParsedMountRow[], idx: number): string | null {
  if (!row.source && !row.target) return null
  if (!row.source) return '请填写源路径'
  if (!row.target) return '请填写目标路径'
  if (!row.target.startsWith('/')) return '目标路径必须为绝对路径（以 / 开头）'
  const cleanTarget = row.target.replace(/\/+$/, '') || '/'
  if (cleanTarget === '/' || FORBIDDEN_PREFIXES.some((p) => cleanTarget === p || cleanTarget.startsWith(p + '/'))) {
    return `禁止覆盖系统核心路径 ${cleanTarget}`
  }
  if (!row.source.startsWith('/') && (row.source === '..' || row.source.startsWith('../'))) {
    return '相对源路径禁止通过 .. 逃逸当前目录'
  }
  const dupIdx = allRows.findIndex((r, i) => i !== idx && r.target.trim() !== '' && r.target.trim() === row.target.trim())
  if (dupIdx >= 0) {
    return `目标路径与第 ${dupIdx + 1} 条重复`
  }
  return null
}

export interface MountListEditorProps {
  value: string[]
  onChange: (next: string[]) => void
  scope: 'service' | 'system'
  serviceName?: string
}

export function MountListEditor({ value, onChange, scope, serviceName }: MountListEditorProps) {
  const rows: ParsedMountRow[] = value.map(parseMountString)
  const svcSlug = serviceName?.trim() || 'my-app'

  const presets: Array<{ label: string; row: ParsedMountRow }> =
    scope === 'service'
      ? [
          { label: '配置目录', row: { source: './config', target: `/etc/${svcSlug}`, readOnly: false } },
          { label: '数据目录', row: { source: './data', target: `/var/lib/${svcSlug}`, readOnly: false } },
          { label: '缓存目录', row: { source: './cache', target: `/var/cache/${svcSlug}`, readOnly: false } },
          { label: '只读媒体', row: { source: '/mnt/media', target: '/media', readOnly: true } },
        ]
      : [
          { label: '共享工具', row: { source: '/etc/supd/shared/tools', target: '/opt/tools', readOnly: true } },
          { label: '只读媒体', row: { source: '/mnt/media', target: '/media', readOnly: true } },
          { label: '共享数据', row: { source: '/mnt/data', target: '/data', readOnly: false } },
        ]

  const updateRow = (idx: number, patch: Partial<ParsedMountRow>) => {
    const next = rows.map((r, i) => (i === idx ? { ...r, ...patch } : r))
    onChange(next.map(formatMountRow))
  }

  const removeRow = (idx: number) => {
    onChange(value.filter((_, i) => i !== idx))
  }

  const addRow = (row: ParsedMountRow = { source: '', target: '', readOnly: false }) => {
    onChange([...value, formatMountRow(row)])
  }

  return (
    <div className="space-y-3">
      {/* 快捷模板条 */}
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <div className="flex items-center gap-1.5 flex-wrap">
          <span className="inline-flex items-center gap-1 text-xs text-[var(--color-text-tertiary)] mr-1">
            <Sparkles className="h-3 w-3" />
            快捷添加：
          </span>
          {presets.map((preset) => (
            <button
              key={preset.label}
              type="button"
              onClick={() => addRow(preset.row)}
              className="inline-flex items-center gap-1 rounded-full border border-[var(--color-border-secondary)] bg-[var(--color-surface-secondary)] px-2.5 py-0.5 text-xs text-[var(--color-text-secondary)] hover:border-[var(--color-brand-primary)] hover:text-[var(--color-brand-primary)] transition-colors"
            >
              <Plus className="h-3 w-3" />
              {preset.label}
            </button>
          ))}
        </div>
        <Button type="button" variant="default" size="sm" onClick={() => addRow()}>
          <Plus className="h-3.5 w-3.5" />
          自定义映射
        </Button>
      </div>

      {/* 映射列表 */}
      {rows.length === 0 ? (
        <div className="rounded-lg border border-dashed border-[var(--color-border-secondary)] bg-[var(--color-surface-secondary)]/40 px-4 py-5 text-center">
          <p className="text-xs text-[var(--color-text-tertiary)]">
            {scope === 'service'
              ? '暂无自定义虚拟路径映射。点击上方快捷模板或「自定义映射」，将软件硬编码路径重定向到服务持久化目录或 NAS 媒体目录。'
              : '暂无系统级共享路径映射。此处配置的映射将被所有绑定该虚拟系统的服务共同继承。'}
          </p>
        </div>
      ) : (
        <div className="space-y-2">
          {rows.map((row, idx) => {
            const errMsg = validateRow(row, rows, idx)
            return (
              <div
                key={idx}
                className={`rounded-lg border p-2.5 transition-colors ${
                  errMsg
                    ? 'border-[var(--color-status-danger)]/60 bg-[var(--color-status-danger)]/5'
                    : 'border-[var(--color-border-primary)] bg-[var(--color-surface-primary)]'
                }`}
              >
                <div className="grid grid-cols-1 md:grid-cols-[1fr_auto_1fr_auto_auto] items-end gap-2">
                  {/* 源路径 */}
                  <div className="space-y-1 min-w-0">
                    <label className="flex items-center gap-1 text-[11px] font-medium text-[var(--color-text-tertiary)] whitespace-nowrap truncate">
                      <FolderInput className="h-3 w-3 shrink-0" />
                      <span className="truncate">{scope === 'service' ? '源路径（服务目录或宿主机）' : '源路径（系统目录或宿主机）'}</span>
                    </label>
                    <Input
                      value={row.source}
                      onChange={(e) => updateRow(idx, { source: e.target.value })}
                      placeholder={scope === 'service' ? './data 或 /mnt/media' : '/etc/supd/shared/bun'}
                      className="font-mono text-xs"
                    />
                  </div>

                  {/* 方向箭头 */}
                  <div className="hidden md:flex items-center justify-center h-9 text-[var(--color-text-tertiary)]">
                    <ArrowRight className="h-4 w-4" />
                  </div>

                  {/* 目标路径 */}
                  <div className="space-y-1 min-w-0">
                    <label className="flex items-center gap-1 text-[11px] font-medium text-[var(--color-text-tertiary)] whitespace-nowrap truncate">
                      <FolderOutput className="h-3 w-3 shrink-0" />
                      <span className="truncate">目标路径（程序内绝对路径）</span>
                    </label>
                    <Input
                      value={row.target}
                      onChange={(e) => updateRow(idx, { target: e.target.value })}
                      placeholder={scope === 'service' ? `/var/lib/${svcSlug}` : '/opt/bun'}
                      className="font-mono text-xs"
                    />
                  </div>

                  {/* 权限分段开关 */}
                  <div className="space-y-1 shrink-0">
                    <label className="block text-[11px] font-medium text-[var(--color-text-tertiary)] whitespace-nowrap">权限</label>
                    <div className="inline-flex h-9 rounded-md border border-[var(--color-border-secondary)] overflow-hidden">
                      <button
                        type="button"
                        onClick={() => updateRow(idx, { readOnly: false })}
                        className={`inline-flex items-center gap-1 px-2.5 text-xs font-medium whitespace-nowrap transition-colors ${
                          !row.readOnly
                            ? 'bg-[var(--color-btn-primary-bg)] text-[var(--color-btn-primary-text)]'
                            : 'bg-[var(--color-surface-secondary)] text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)]'
                        }`}
                        title="读写模式 (rw)"
                      >
                        <Unlock className="h-3 w-3 shrink-0" />
                        读写
                      </button>
                      <button
                        type="button"
                        onClick={() => updateRow(idx, { readOnly: true })}
                        className={`inline-flex items-center gap-1 px-2.5 text-xs font-medium whitespace-nowrap transition-colors border-l border-[var(--color-border-secondary)] ${
                          row.readOnly
                            ? 'bg-[var(--color-accent-warning)] text-[var(--color-text-inverse)]'
                            : 'bg-[var(--color-surface-secondary)] text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)]'
                        }`}
                        title="只读模式 (ro)"
                      >
                        <Lock className="h-3 w-3 shrink-0" />
                        只读
                      </button>
                    </div>
                  </div>

                  {/* 删除按钮 */}
                  <div className="flex justify-end shrink-0">
                    <Button
                      type="button"
                      variant="default"
                      size="sm"
                      className="h-9"
                      onClick={() => removeRow(idx)}
                      title="移除此映射"
                    >
                      <Trash2 className="h-3.5 w-3.5 text-[var(--color-text-error)]" />
                    </Button>
                  </div>
                </div>

                {errMsg && (
                  <p className="mt-1.5 flex items-center gap-1 text-xs text-[var(--color-text-error)]">
                    <AlertCircle className="h-3.5 w-3.5 shrink-0" />
                    {errMsg}
                  </p>
                )}
              </div>
            )
          })}
        </div>
      )}
    </div>
  )
}
