import { useState, useMemo, useRef, useEffect } from 'react'
import { useNavigate } from 'react-router'
import { useEscapeKey } from '@/hooks/useEscapeKey'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { ApiException, apiGet, apiPut, apiPost, apiDelete } from '@/lib/api-client'
import { QUERY_KEYS } from '@/lib/query-keys'
import { useAuthStore } from '@/stores/auth'
import { toast } from '@/components/ui/Toast'
import { Card, CardContent } from '@/components/ui/Card'
import { Button } from '@/components/ui/Button'
import { Dialog, DialogContent, DialogHeader, DialogTitle, DialogDescription, DialogFooter } from '@/components/ui/Dialog'
import { Input } from '@/components/ui/Input'
import { Select } from '@/components/ui/Select'
import { MountListEditor } from '@/components/common/MountListEditor'
import { getErrorMessage } from '@/lib/error-utils'
import type { VirtualSystemItem, VirtualSystemsResponse, UpdateVirtualSystemRequest } from '@/types/system'
import {
  HardDrive,
  Plus,
  Search,
  RefreshCw,
  Copy,
  Trash2,
  Settings2,
  Lock,
  Unlock,
  Globe,
  Terminal,
  Upload,
  FolderTree,
  Variable,
  Server,
  X,
  Save,
  Check,
  AlertTriangle,
  Layers,
  Loader2,
  FileArchive,
  Sparkles,
} from 'lucide-react'

function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let idx = 0
  let v = bytes
  while (v >= 1024 && idx < units.length - 1) {
    v /= 1024
    idx++
  }
  return `${v.toFixed(idx === 0 ? 0 : 1)} ${units[idx]}`
}

function getOsBadgeStyle(osId?: string, osName?: string): { dot: string; shortLabel: string; fullLabel: string } {
  const id = (osId ?? '').toLowerCase()
  const full = osName || osId || 'Linux'
  // 从 os-release 的 PRETTY_NAME 精简出短标签（如 "Debian GNU/Linux 12 (bookworm)" -> "Debian 12"）
  const verMatch = full.match(/\b(\d+(?:\.\d+)?)\b/)
  const ver = verMatch ? ` ${verMatch[1]}` : ''
  switch (id) {
    case 'debian':
      return { dot: 'bg-red-500', shortLabel: `Debian${ver}`, fullLabel: full }
    case 'ubuntu':
      return { dot: 'bg-orange-500', shortLabel: `Ubuntu${ver}`, fullLabel: full }
    case 'alpine':
      return { dot: 'bg-sky-500', shortLabel: `Alpine${ver}`, fullLabel: full }
    case 'arch':
      return { dot: 'bg-cyan-500', shortLabel: 'Arch', fullLabel: full }
    default:
      return { dot: 'bg-slate-400', shortLabel: osId ? `${osId}${ver}` : 'Linux', fullLabel: full }
  }
}

const NAME_RE = /^[a-z][a-z0-9-]*$/

function suggestNameFromFilename(filename: string): string {
  const base = filename
    .replace(/\.(tar\.gz|tgz|tar\.xz|txz|tar\.zst|tzst|tar)$/i, '')
    .replace(/^supd-rootfs-/i, '')
    .replace(/-(amd64|arm64|x86_64|aarch64)$/i, '')
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, '-')
    .replace(/^-+|-+$/g, '')
  if (!base) return ''
  return /^[a-z]/.test(base) ? base : `sys-${base}`
}

export default function SystemsPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [search, setSearch] = useState('')
  const [copiedCmd, setCopiedCmd] = useState<string | null>(null)

  // 创建弹窗状态
  const [createOpen, setCreateOpen] = useState(false)
  const [createMode, setCreateMode] = useState<'upload' | 'clone'>('upload')
  const [createCloneSource, setCreateCloneSource] = useState('')

  // 编辑抽屉状态
  const [editingSystem, setEditingSystem] = useState<VirtualSystemItem | null>(null)
  // E-09-01: 删除确认弹窗状态（替代原生 window.confirm）
  const [deleteTarget, setDeleteTarget] = useState<string | null>(null)

  const { data, isLoading, isError, isFetching, refetch } = useQuery({
    queryKey: QUERY_KEYS.VIRTUAL_SYSTEMS,
    queryFn: () => apiGet<VirtualSystemsResponse>('/api/systems', undefined, true),
  })

  const systems = data?.systems ?? []

  const stats = useMemo(() => {
    let totalBytes = 0
    let readOnlyCount = 0
    const boundSvcSet = new Set<string>()
    for (const s of systems) {
      totalBytes += s.disk_usage_bytes || 0
      if (s.readonly) readOnlyCount++
      for (const svc of s.bound_services ?? []) boundSvcSet.add(svc)
    }
    return {
      totalCount: systems.length,
      totalBytes,
      readOnlyCount,
      boundServicesCount: boundSvcSet.size,
    }
  }, [systems])

  const filteredSystems = useMemo(() => {
    const q = search.trim().toLowerCase()
    if (!q) return systems
    return systems.filter(
      (s) =>
        s.name.toLowerCase().includes(q) ||
        (s.description ?? '').toLowerCase().includes(q) ||
        (s.os_name ?? '').toLowerCase().includes(q) ||
        (s.bound_services ?? []).some((svc) => svc.toLowerCase().includes(q)),
    )
  }, [systems, search])

  const deleteMutation = useMutation({
    mutationFn: (name: string) => apiDelete(`/api/systems/${encodeURIComponent(name)}`, true),
    onSuccess: (_, name) => {
      toast.success(`虚拟系统 ${name} 已删除`)
      queryClient.invalidateQueries({ queryKey: ['virtual-systems'] })
      if (editingSystem?.name === name) setEditingSystem(null)
    },
    onError: (err) => toast.error(getErrorMessage(err, '删除虚拟系统失败')),
  })

  const handleCopyShell = (name: string) => {
    const cmd = `supd sys shell ${name}`
    navigator.clipboard?.writeText(cmd).then(() => {
      setCopiedCmd(name)
      toast.success(`已复制维护命令：${cmd}`)
      setTimeout(() => setCopiedCmd((cur) => (cur === name ? null : cur)), 2000)
    })
  }

  const openCloneDialog = (srcName: string) => {
    setCreateMode('clone')
    setCreateCloneSource(srcName)
    setCreateOpen(true)
  }

  const openUploadDialog = () => {
    setCreateMode('upload')
    setCreateCloneSource(systems[0]?.name ?? '')
    setCreateOpen(true)
  }

  return (
    <div className="space-y-6 pb-16">
      {/* 顶部标题与操作栏 */}
      <div className="flex flex-col sm:flex-row sm:items-center sm:justify-between gap-3">
        <div className="min-w-0">
          <h1 className="text-xl font-bold text-[var(--color-text-primary)] flex items-center gap-2 whitespace-nowrap">
            <HardDrive className="h-5 w-5 text-[var(--color-brand-primary)] shrink-0" />
            虚拟系统
          </h1>
          <p
            className="text-xs text-[var(--color-text-secondary)] mt-0.5 truncate"
            title="管理独立持久化的 Linux 用户态根文件系统（systems/），为服务提供按发行版隔离的运行环境"
          >
            管理独立持久化的 Linux 用户态根文件系统（systems/），为服务提供按发行版隔离的运行环境
          </p>
        </div>
        <div className="flex items-center gap-2 shrink-0">
          <div className="relative">
            <Search className="h-3.5 w-3.5 absolute left-2.5 top-1/2 -translate-y-1/2 text-[var(--color-text-tertiary)]" />
            <Input
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="搜索系统名、发行版或服务..."
              className="pl-8 w-52 h-8 text-xs"
            />
          </div>
          <Button variant="default" size="sm" className="whitespace-nowrap shrink-0" onClick={() => refetch()} disabled={isFetching}>
            <RefreshCw className={`h-3.5 w-3.5 ${isFetching ? 'animate-spin' : ''}`} />
            刷新
          </Button>
          <Button variant="primary" size="sm" className="whitespace-nowrap shrink-0" onClick={openUploadDialog}>
            <Plus className="h-3.5 w-3.5" />
            创建虚拟系统
          </Button>
        </div>
      </div>

      {/* 顶部紧凑统计栏 */}
      <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
        <Card>
          <CardContent className="px-3.5 py-3 flex items-center justify-between gap-2">
            <div className="min-w-0">
              <p className="text-xs text-[var(--color-text-tertiary)] whitespace-nowrap">虚拟系统</p>
              <p className="text-xl font-bold text-[var(--color-text-primary)] mt-0.5 font-mono">{stats.totalCount}</p>
            </div>
            <div className="h-8 w-8 rounded-lg bg-[var(--color-surface-secondary)] flex items-center justify-center text-[var(--color-brand-primary)] shrink-0">
              <Layers className="h-4 w-4" />
            </div>
          </CardContent>
        </Card>
        <Card>
          <CardContent className="px-3.5 py-3 flex items-center justify-between gap-2">
            <div className="min-w-0">
              <p className="text-xs text-[var(--color-text-tertiary)] whitespace-nowrap">总空间占用</p>
              <p className="text-xl font-bold text-[var(--color-text-primary)] mt-0.5 font-mono whitespace-nowrap">
                {formatBytes(stats.totalBytes)}
              </p>
            </div>
            <div className="h-8 w-8 rounded-lg bg-[var(--color-surface-secondary)] flex items-center justify-center text-[var(--color-text-info)] shrink-0">
              <HardDrive className="h-4 w-4" />
            </div>
          </CardContent>
        </Card>
        <Card>
          <CardContent className="px-3.5 py-3 flex items-center justify-between gap-2">
            <div className="min-w-0">
              <p className="text-xs text-[var(--color-text-tertiary)] whitespace-nowrap">已绑定服务</p>
              <p className="text-xl font-bold text-[var(--color-text-primary)] mt-0.5 font-mono">{stats.boundServicesCount}</p>
            </div>
            <div className="h-8 w-8 rounded-lg bg-[var(--color-surface-secondary)] flex items-center justify-center text-[var(--color-text-success)] shrink-0">
              <Server className="h-4 w-4" />
            </div>
          </CardContent>
        </Card>
        <Card>
          <CardContent className="px-3.5 py-3 flex items-center justify-between gap-2">
            <div className="min-w-0">
              <p className="text-xs text-[var(--color-text-tertiary)] whitespace-nowrap">只读根保护</p>
              <p className="text-xl font-bold text-[var(--color-text-primary)] mt-0.5 font-mono">{stats.readOnlyCount}</p>
            </div>
            <div className="h-8 w-8 rounded-lg bg-[var(--color-surface-secondary)] flex items-center justify-center text-[var(--color-text-warning)] shrink-0">
              <Lock className="h-4 w-4" />
            </div>
          </CardContent>
        </Card>
      </div>

      {/* 虚拟系统紧凑卡片网格 */}
      {isLoading ? (
        <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-3.5">
          {[1, 2, 3].map((i) => (
            <div key={i} className="h-40 rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-primary)] animate-pulse" />
          ))}
        </div>
      ) : isError ? (
        <Card>
          <CardContent className="py-12 text-center space-y-3">
            <p className="text-sm font-medium text-[var(--color-text-error)]">加载虚拟系统列表失败</p>
            <Button variant="default" size="sm" onClick={() => refetch()}>重试</Button>
          </CardContent>
        </Card>
      ) : filteredSystems.length === 0 ? (
        <Card>
          <CardContent className="py-12 text-center space-y-3">
            <div className="mx-auto h-11 w-11 rounded-full bg-[var(--color-surface-secondary)] flex items-center justify-center text-[var(--color-text-tertiary)]">
              <HardDrive className="h-5 w-5" />
            </div>
            <div className="space-y-1">
              <p className="text-sm font-medium text-[var(--color-text-primary)]">
                {search.trim() ? '未找到匹配的虚拟系统' : '尚未创建任何虚拟系统'}
              </p>
              <p className="text-xs text-[var(--color-text-tertiary)] max-w-md mx-auto">
                {search.trim()
                  ? '请尝试调整搜索关键词'
                  : '上传预构建的 Debian Slim / Alpine / Ubuntu RootFS 压缩包，或通过终端执行 supd sys import 快速创建。'}
              </p>
            </div>
            {!search.trim() && (
              <div className="pt-1">
                <Button variant="primary" size="sm" onClick={openUploadDialog}>
                  <Upload className="h-3.5 w-3.5" />
                  上传压缩包创建虚拟系统
                </Button>
              </div>
            )}
          </CardContent>
        </Card>
      ) : (
        <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-3.5">
          {filteredSystems.map((sys) => {
            const osBadge = getOsBadgeStyle(sys.os_id, sys.os_name)
            const envCount = Object.keys(sys.env ?? {}).length
            const mountCount = (sys.mounts ?? []).length
            const boundServices = sys.bound_services ?? []

            return (
              <Card
                key={sys.name}
                className="flex flex-col hover:border-[var(--color-brand-primary)]/40 transition-colors"
              >
                <CardContent className="p-3.5 flex flex-col flex-1 gap-2.5">
                  {/* 第 1 行：名称 + 精简高对比 OS 标签 + 复制 shell 按钮（严格单行对齐） */}
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-2 min-w-0">
                      <span
                        className="font-mono font-semibold text-sm text-[var(--color-text-primary)] truncate"
                        title={sys.name}
                      >
                        {sys.name}
                      </span>
                      <span
                        title={`识别自 rootfs/etc/os-release：${osBadge.fullLabel}`}
                        className="inline-flex items-center gap-1.5 px-2 py-0.5 rounded border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] text-[11px] font-medium text-[var(--color-text-primary)] whitespace-nowrap shrink-0"
                      >
                        <span className={`h-1.5 w-1.5 rounded-full ${osBadge.dot}`} />
                        {osBadge.shortLabel}
                      </span>
                    </div>
                    <button
                      type="button"
                      onClick={() => handleCopyShell(sys.name)}
                      className="inline-flex items-center gap-1 rounded border border-[var(--color-border-secondary)] bg-[var(--color-surface-secondary)] px-2 py-0.5 text-[11px] font-mono text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)] hover:border-[var(--color-brand-primary)] transition-colors whitespace-nowrap shrink-0"
                      title={`复制维护命令：supd sys shell ${sys.name}`}
                    >
                      {copiedCmd === sys.name ? (
                        <Check className="h-3 w-3 text-[var(--color-text-success)]" />
                      ) : (
                        <Terminal className="h-3 w-3" />
                      )}
                      <span>shell</span>
                    </button>
                  </div>

                  {/* 第 2 行：单行截断描述 */}
                  <p
                    className="text-xs text-[var(--color-text-secondary)] truncate"
                    title={sys.description || '暂无描述'}
                  >
                    {sys.description || '暂无描述'}
                  </p>

                  {sys.parse_error && (
                    <div className="rounded border border-[var(--color-status-danger)]/40 bg-[var(--color-status-danger)]/10 px-2.5 py-1.5 text-xs text-[var(--color-text-error)] flex items-center gap-1.5">
                      <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
                      <span className="truncate" title={sys.parse_error}>{sys.parse_error}</span>
                    </div>
                  )}

                  {(sys.orphan_count ?? 0) > 0 && (
                    <button
                      type="button"
                      onClick={() => navigate(`/orphans?system=${encodeURIComponent(sys.name)}`)}
                      className="rounded border border-[var(--color-border-warning)] bg-[var(--color-surface-warning)] px-2.5 py-1 text-xs text-[var(--color-text-warning)] flex items-center justify-between hover:opacity-85 transition-opacity"
                    >
                      <span className="flex items-center gap-1.5">
                        <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
                        发现 {sys.orphan_count} 个关联脱管进程
                      </span>
                      <span className="underline">去治理 →</span>
                    </button>
                  )}

                  {/* 第 3 行：紧凑单行关键属性条 */}
                  <div className="flex items-center justify-between gap-2 rounded-md bg-[var(--color-surface-secondary)]/70 px-2.5 py-1.5 text-xs">
                    <span className="font-mono font-medium text-[var(--color-text-primary)] whitespace-nowrap">
                      {formatBytes(sys.disk_usage_bytes)}
                    </span>
                    <div className="flex items-center gap-2.5 text-[11px] text-[var(--color-text-secondary)] whitespace-nowrap">
                      <span className="inline-flex items-center gap-1">
                        {sys.readonly ? (
                          <Lock className="h-3 w-3 text-[var(--color-text-warning)]" />
                        ) : (
                          <Unlock className="h-3 w-3 text-[var(--color-text-success)]" />
                        )}
                        {sys.readonly ? '只读' : '可写'}
                      </span>
                      <span className="inline-flex items-center gap-1" title="系统级环境变量数量">
                        <Variable className="h-3 w-3 text-[var(--color-text-tertiary)]" />
                        {envCount}
                      </span>
                      <span className="inline-flex items-center gap-1" title="系统级路径映射数量">
                        <FolderTree className="h-3 w-3 text-[var(--color-text-tertiary)]" />
                        {mountCount}
                      </span>
                      {sys.inherit_host_net_files && (
                        <span
                          className="inline-flex items-center text-[var(--color-text-tertiary)]"
                          title="自动继承宿主机 resolv.conf / hosts / localtime"
                        >
                          <Globe className="h-3 w-3" />
                        </span>
                      )}
                    </div>
                  </div>

                  {/* 第 4 行：绑定服务 */}
                  <div className="flex items-center gap-1.5 flex-wrap text-xs min-h-[24px]">
                    <span className="text-[11px] text-[var(--color-text-tertiary)] whitespace-nowrap shrink-0">使用方：</span>
                    {boundServices.length === 0 ? (
                      <span className="text-[11px] text-[var(--color-text-tertiary)]">暂无服务绑定</span>
                    ) : (
                      boundServices.map((svc) => (
                        <button
                          key={svc}
                          type="button"
                          onClick={() => navigate(`/services/${encodeURIComponent(svc)}`)}
                          className="inline-flex items-center gap-1 font-mono text-[11px] px-1.5 py-0.5 rounded bg-[var(--color-brand-primary)]/10 text-[var(--color-brand-primary)] hover:bg-[var(--color-brand-primary)]/20 transition-colors whitespace-nowrap"
                        >
                          <Server className="h-2.5 w-2.5" />
                          {svc}
                        </button>
                      ))
                    )}
                  </div>

                  {/* 第 5 行：底部操作栏（mt-auto 保证同行卡片底边严格对齐） */}
                  <div className="mt-auto flex items-center justify-between gap-2 pt-2.5 border-t border-[var(--color-border-primary)]">
                    <div className="flex items-center gap-1.5">
                      <Button variant="primary" size="sm" className="whitespace-nowrap" onClick={() => setEditingSystem(sys)}>
                        <Settings2 className="h-3.5 w-3.5" />
                        配置
                      </Button>
                      <Button variant="default" size="sm" className="whitespace-nowrap" onClick={() => openCloneDialog(sys.name)}>
                        <Copy className="h-3.5 w-3.5" />
                        复制
                      </Button>
                    </div>
                    <Button
                      variant="danger"
                      size="sm"
                      className="whitespace-nowrap shrink-0"
                      disabled={boundServices.length > 0 || deleteMutation.isPending}
                      title={
                        boundServices.length > 0
                          ? `仍有 ${boundServices.length} 个服务引用此虚拟系统，请先解除绑定`
                          : '删除虚拟系统'
                      }
                      onClick={() => setDeleteTarget(sys.name)}
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                    </Button>
                  </div>
                </CardContent>
              </Card>
            )
          })}
        </div>
      )}

      {/* 删除确认弹窗（E-09-01） */}
      <Dialog open={deleteTarget !== null} onOpenChange={(open) => { if (!open) setDeleteTarget(null) }}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>删除虚拟系统</DialogTitle>
            <DialogDescription>
              确认删除虚拟系统 &ldquo;{deleteTarget}&rdquo; 及其 rootfs 目录？此操作不可恢复。
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="default" size="sm" onClick={() => setDeleteTarget(null)}>
              取消
            </Button>
            <Button
              variant="danger"
              size="sm"
              disabled={deleteMutation.isPending}
              onClick={() => {
                if (deleteTarget) {
                  deleteMutation.mutate(deleteTarget)
                  setDeleteTarget(null)
                }
              }}
            >
              确认删除
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 创建虚拟系统弹窗（上传压缩包 / 复制已有系统） */}
      {createOpen && (
        <CreateVirtualSystemModal
          initialMode={createMode}
          initialCloneSource={createCloneSource}
          existingSystems={systems}
          onClose={() => setCreateOpen(false)}
          onCreated={() => {
            queryClient.invalidateQueries({ queryKey: ['virtual-systems'] })
            setCreateOpen(false)
          }}
        />
      )}

      {/* 虚拟系统配置编辑抽屉 */}
      {editingSystem && (
        <EditVirtualSystemDrawer
          system={editingSystem}
          onClose={() => setEditingSystem(null)}
          onSaved={(updated) => {
            queryClient.invalidateQueries({ queryKey: ['virtual-systems'] })
            setEditingSystem(updated)
          }}
          onNavigateService={(svc) => {
            setEditingSystem(null)
            navigate(`/services/${encodeURIComponent(svc)}`)
          }}
        />
      )}
    </div>
  )
}

// ============================================================================
// 创建虚拟系统弹窗：支持「上传压缩包」与「复制已有系统」
// ============================================================================

// E-03-03: 解析原生 XHR 非 2xx 响应并复用 ApiException 的统一错误码本地化映射
export function parseXhrErrorMessage(status: number, responseText: string, fallback: string): string {
  let localized: string | null = null
  if (responseText) {
    try {
      const parsed = JSON.parse(responseText) as {
        error?: { code?: string; message?: string }
        code?: string
        message?: string
      }
      const errObj = parsed?.error && typeof parsed.error === 'object' ? parsed.error : parsed
      if (errObj && (errObj.code || errObj.message)) {
        const exc = new ApiException(status, {
          code: errObj.code ?? '',
          message: errObj.message ?? fallback,
        })
        localized = exc.message || fallback
      }
    } catch {
      // 非 JSON 响应回退通用提示（保持无 return，符合 M3 守卫）
    }
  }
  if (localized) return localized
  if (status === 401) {
    return new ApiException(401, { code: 'AUTH_INVALID', message: '' }).message
  }
  return `${fallback} (HTTP ${status})`
}

function CreateVirtualSystemModal({
  initialMode,
  initialCloneSource,
  existingSystems,
  onClose,
  onCreated,
}: {
  initialMode: 'upload' | 'clone'
  initialCloneSource: string
  existingSystems: VirtualSystemItem[]
  onClose: () => void
  onCreated: () => void
}) {
  const [mode, setMode] = useState<'upload' | 'clone'>(initialMode)

  // 上传模式状态
  const [uploadName, setUploadName] = useState('')
  const [uploadDesc, setUploadDesc] = useState('')
  const [selectedFile, setSelectedFile] = useState<File | null>(null)
  const [uploading, setUploading] = useState(false)
  const [uploadProgress, setUploadProgress] = useState(0)
  const fileInputRef = useRef<HTMLInputElement>(null)
  const xhrRef = useRef<XMLHttpRequest | null>(null)
  const unmountedRef = useRef(false)

  useEffect(() => {
    unmountedRef.current = false
    return () => {
      unmountedRef.current = true
      xhrRef.current?.abort()
      xhrRef.current = null
    }
  }, [])

  // 复制模式状态
  const [srcName, setSrcName] = useState(initialCloneSource || existingSystems[0]?.name || '')
  const [cloneName, setCloneName] = useState(initialCloneSource ? `${initialCloneSource}-copy` : '')
  const [cloneDesc, setCloneDesc] = useState('')

  const cloneMutation = useMutation({
    mutationFn: () =>
      apiPost<VirtualSystemItem>(
        `/api/systems/${encodeURIComponent(srcName)}/clone`,
        { target_name: cloneName.trim(), description: cloneDesc.trim() || undefined },
        true,
      ),
    onSuccess: (created) => {
      toast.success(`虚拟系统 ${created.name} 已复制创建`)
      onCreated()
    },
    onError: (err) => toast.error(getErrorMessage(err, '复制虚拟系统失败')),
  })

  useEscapeKey(!uploading && !cloneMutation.isPending, onClose)

  const handleFilePick = (file: File | null) => {
    setSelectedFile(file)
    if (file && !uploadName.trim()) {
      setUploadName(suggestNameFromFilename(file.name))
    }
  }

  const handleUploadSubmit = (e: React.FormEvent) => {
    e.preventDefault()
    const cleanName = uploadName.trim()
    if (!NAME_RE.test(cleanName)) {
      toast.error('系统名称必须以小写字母开头，仅含小写字母、数字和连字符')
      return
    }
    if (!selectedFile) {
      toast.error('请先选择虚拟系统 rootfs 压缩包')
      return
    }

    setUploading(true)
    setUploadProgress(0)

    const formData = new FormData()
    // name 与 description 放在 file 之前，确保后端流式 MultipartReader 读到 file 前已获取元数据
    formData.append('name', cleanName)
    formData.append('description', uploadDesc.trim())
    formData.append('file', selectedFile)

    const xhr = new XMLHttpRequest()
    xhrRef.current = xhr
    xhr.open('POST', `/api/systems/import?name=${encodeURIComponent(cleanName)}`)
    const token = useAuthStore.getState().token
    if (token) {
      xhr.setRequestHeader('Authorization', `Bearer ${token}`)
    }
    xhr.upload.onprogress = (ev) => {
      if (!unmountedRef.current && ev.lengthComputable) {
        setUploadProgress(Math.round((ev.loaded / ev.total) * 100))
      }
    }
    xhr.onload = () => {
      xhrRef.current = null
      if (unmountedRef.current) return
      setUploading(false)
      if (xhr.status >= 200 && xhr.status < 300) {
        toast.success(`虚拟系统 ${cleanName} 导入成功`)
        onCreated()
        return
      }
      if (xhr.status === 401) {
        useAuthStore.getState().logout()
      }
      toast.error(parseXhrErrorMessage(xhr.status, xhr.responseText, '导入失败'))
    }
    xhr.onerror = () => {
      xhrRef.current = null
      if (unmountedRef.current) return
      setUploading(false)
      toast.error('网络错误：上传中断')
    }
    xhr.onabort = () => {
      xhrRef.current = null
      if (!unmountedRef.current) {
        setUploading(false)
      }
    }
    xhr.send(formData)
  }

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4 backdrop-blur-[1px]"
      role="dialog"
      aria-modal="true"
      aria-label="创建虚拟系统"
    >
      <div className="w-full max-w-lg rounded-xl border border-[var(--color-border-primary)] bg-[var(--color-surface-primary)] shadow-2xl overflow-hidden">
        {/* Header */}
        <div className="flex items-center justify-between px-5 py-4 border-b border-[var(--color-border-primary)]">
          <div className="flex items-center gap-2">
            <HardDrive className="h-4 w-4 text-[var(--color-brand-primary)]" />
            <h2 className="text-base font-semibold text-[var(--color-text-primary)]">创建虚拟系统</h2>
          </div>
          <button
            type="button"
            onClick={onClose}
            disabled={uploading || cloneMutation.isPending}
            aria-label="关闭"
            className="rounded-md p-1 text-[var(--color-text-tertiary)] hover:text-[var(--color-text-primary)] hover:bg-[var(--color-surface-secondary)]"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {/* 双模式 Tab */}
        <div className="grid grid-cols-2 border-b border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)]/50">
          <button
            type="button"
            onClick={() => setMode('upload')}
            className={`flex items-center justify-center gap-2 py-2.5 text-sm font-medium border-b-2 transition-colors ${
              mode === 'upload'
                ? 'border-[var(--color-brand-primary)] text-[var(--color-brand-primary)] bg-[var(--color-surface-primary)]'
                : 'border-transparent text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)]'
            }`}
          >
            <Upload className="h-4 w-4" />
            上传压缩包创建
          </button>
          <button
            type="button"
            onClick={() => setMode('clone')}
            className={`flex items-center justify-center gap-2 py-2.5 text-sm font-medium border-b-2 transition-colors ${
              mode === 'clone'
                ? 'border-[var(--color-brand-primary)] text-[var(--color-brand-primary)] bg-[var(--color-surface-primary)]'
                : 'border-transparent text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)]'
            }`}
          >
            <Copy className="h-4 w-4" />
            复制已有系统
          </button>
        </div>

        {mode === 'upload' ? (
          <form onSubmit={handleUploadSubmit} className="p-5 space-y-4">
            {/* 拖拽上传区 */}
            <div
              onClick={() => !uploading && fileInputRef.current?.click()}
              onDragOver={(e) => e.preventDefault()}
              onDrop={(e) => {
                e.preventDefault()
                if (!uploading && e.dataTransfer.files?.[0]) {
                  handleFilePick(e.dataTransfer.files[0])
                }
              }}
              className="rounded-lg border-2 border-dashed border-[var(--color-border-secondary)] hover:border-[var(--color-brand-primary)] bg-[var(--color-surface-secondary)]/40 p-5 text-center cursor-pointer transition-colors"
            >
              <input
                ref={fileInputRef}
                type="file"
                accept=".tar,.tar.gz,.tgz,.tar.xz,.txz,.tar.zst,.tzst"
                className="hidden"
                onChange={(e) => handleFilePick(e.target.files?.[0] ?? null)}
              />
              {selectedFile ? (
                <div className="space-y-1">
                  <FileArchive className="h-7 w-7 mx-auto text-[var(--color-brand-primary)]" />
                  <p className="text-sm font-medium text-[var(--color-text-primary)] font-mono">{selectedFile.name}</p>
                  <p className="text-xs text-[var(--color-text-tertiary)]">
                    {formatBytes(selectedFile.size)} · 点击可重新选择
                  </p>
                </div>
              ) : (
                <div className="space-y-1.5">
                  <Upload className="h-7 w-7 mx-auto text-[var(--color-text-tertiary)]" />
                  <p className="text-sm font-medium text-[var(--color-text-primary)]">点击或拖拽 RootFS 压缩包到此处</p>
                  <p className="text-xs text-[var(--color-text-tertiary)]">
                    支持 .tar.gz / .tgz / .tar.xz / .tar.zst / .tar（可从项目 Release 下载预置清华源 Debian Slim 包）
                  </p>
                </div>
              )}
            </div>

            <div className="space-y-1.5">
              <label className="text-xs font-medium text-[var(--color-text-secondary)]">
                虚拟系统名称 <span className="text-[var(--color-text-error)]">*</span>
              </label>
              <Input
                value={uploadName}
                onChange={(e) => setUploadName(e.target.value)}
                placeholder="例如：debian12-slim"
                className="font-mono"
                disabled={uploading}
              />
              {uploadName && !NAME_RE.test(uploadName.trim()) && (
                <p className="text-xs text-[var(--color-text-error)]">
                  需以小写字母开头，仅允许小写字母、数字和连字符（^[a-z][a-z0-9-]*$）
                </p>
              )}
            </div>

            <div className="space-y-1.5">
              <label className="text-xs font-medium text-[var(--color-text-secondary)]">描述（可选）</label>
              <Input
                value={uploadDesc}
                onChange={(e) => setUploadDesc(e.target.value)}
                placeholder="例如：Debian 12 Slim + 清华源 + curl 基础工具"
                disabled={uploading}
              />
            </div>

            {uploading && (
              <div className="space-y-1.5">
                <div className="flex items-center justify-between text-xs text-[var(--color-text-secondary)]">
                  <span>{uploadProgress < 100 ? '正在上传压缩包...' : '上传完成，正在解压 rootfs...'}</span>
                  <span className="font-mono">{uploadProgress}%</span>
                </div>
                <div className="h-2 w-full rounded-full bg-[var(--color-surface-secondary)] overflow-hidden">
                  <div
                    className="h-full bg-[var(--color-brand-primary)] transition-all"
                    style={{ width: `${uploadProgress}%` }}
                  />
                </div>
              </div>
            )}

            <div className="flex items-center justify-end gap-2 pt-2">
              <Button type="button" variant="default" size="sm" onClick={onClose} disabled={uploading}>
                取消
              </Button>
              <Button
                type="submit"
                variant="primary"
                size="sm"
                disabled={uploading || !selectedFile || !NAME_RE.test(uploadName.trim())}
              >
                {uploading ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Upload className="h-3.5 w-3.5" />}
                {uploading ? '导入中...' : '开始导入'}
              </Button>
            </div>
          </form>
        ) : (
          <form
            onSubmit={(e) => {
              e.preventDefault()
              cloneMutation.mutate()
            }}
            className="p-5 space-y-4"
          >
            {existingSystems.length === 0 ? (
              <div className="rounded-lg border border-dashed border-[var(--color-border-secondary)] p-6 text-center text-sm text-[var(--color-text-tertiary)]">
                当前没有可复制的虚拟系统，请先通过「上传压缩包创建」导入一个基础系统。
              </div>
            ) : (
              <>
                <div className="space-y-1.5">
                  <label className="text-xs font-medium text-[var(--color-text-secondary)]">
                    选择源虚拟系统 <span className="text-[var(--color-text-error)]">*</span>
                  </label>
                  <Select
                    value={srcName}
                    onChange={(e) => {
                      setSrcName(e.target.value)
                      if (!cloneName || cloneName.endsWith('-copy')) {
                        setCloneName(`${e.target.value}-copy`)
                      }
                    }}
                    options={existingSystems.map((s) => ({
                      value: s.name,
                      label: `${s.name}${s.os_name ? ` (${s.os_name})` : ''} · ${formatBytes(s.disk_usage_bytes)}`,
                    }))}
                  />
                </div>

                <div className="space-y-1.5">
                  <label className="text-xs font-medium text-[var(--color-text-secondary)]">
                    新虚拟系统名称 <span className="text-[var(--color-text-error)]">*</span>
                  </label>
                  <Input
                    value={cloneName}
                    onChange={(e) => setCloneName(e.target.value)}
                    placeholder="例如：debian12-node22"
                    className="font-mono"
                    disabled={cloneMutation.isPending}
                  />
                  {cloneName && !NAME_RE.test(cloneName.trim()) && (
                    <p className="text-xs text-[var(--color-text-error)]">
                      需匹配 ^[a-z][a-z0-9-]*$
                    </p>
                  )}
                </div>

                <div className="space-y-1.5">
                  <label className="text-xs font-medium text-[var(--color-text-secondary)]">描述（可选，留空继承源描述）</label>
                  <Input
                    value={cloneDesc}
                    onChange={(e) => setCloneDesc(e.target.value)}
                    placeholder="例如：基于 debian12-slim 安装 Node 22"
                    disabled={cloneMutation.isPending}
                  />
                </div>
              </>
            )}

            <div className="flex items-center justify-end gap-2 pt-2">
              <Button type="button" variant="default" size="sm" onClick={onClose} disabled={cloneMutation.isPending}>
                取消
              </Button>
              <Button
                type="submit"
                variant="primary"
                size="sm"
                disabled={
                  existingSystems.length === 0 ||
                  cloneMutation.isPending ||
                  !srcName ||
                  !NAME_RE.test(cloneName.trim()) ||
                  cloneName.trim() === srcName
                }
              >
                {cloneMutation.isPending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Copy className="h-3.5 w-3.5" />}
                {cloneMutation.isPending ? '复制中...' : '确认复制'}
              </Button>
            </div>
          </form>
        )}
      </div>
    </div>
  )
}

// ============================================================================
// 虚拟系统详细配置抽屉（基础设置 / 环境变量 / 系统级路径映射）
// ============================================================================

function EditVirtualSystemDrawer({
  system,
  onClose,
  onSaved,
  onNavigateService,
}: {
  system: VirtualSystemItem
  onClose: () => void
  onSaved: (updated: VirtualSystemItem) => void
  onNavigateService: (svc: string) => void
}) {
  const [activeTab, setActiveTab] = useState<'basic' | 'env' | 'mounts'>('basic')
  useEscapeKey(true, onClose)
  const [description, setDescription] = useState(system.description ?? '')
  const [readonly, setReadonly] = useState(!!system.readonly)
  const [inheritNet, setInheritNet] = useState(system.inherit_host_net_files ?? true)
  const [tmpfsSizeDraft, setTmpfsSizeDraft] = useState<string>(
    String(system.tmpfs_size_mb && system.tmpfs_size_mb > 0 ? system.tmpfs_size_mb : 512),
  )
  const [envPairs, setEnvPairs] = useState<Array<{ key: string; value: string }>>(() =>
    Object.entries(system.env ?? {}).map(([key, value]) => ({ key, value })),
  )
  const [mounts, setMounts] = useState<string[]>(() => [...(system.mounts ?? [])])

  const osBadge = getOsBadgeStyle(system.os_id, system.os_name)

  const saveMutation = useMutation({
    mutationFn: (body: UpdateVirtualSystemRequest) =>
      apiPut<VirtualSystemItem>(`/api/systems/${encodeURIComponent(system.name)}`, body, true),
    onSuccess: (updated) => {
      toast.success(`虚拟系统 ${updated.name} 配置已保存（重启绑定服务后生效）`)
      onSaved(updated)
    },
    onError: (err) => toast.error(getErrorMessage(err, '保存虚拟系统配置失败')),
  })

  const handleSave = () => {
    const trimmedTmpfs = tmpfsSizeDraft.trim()
    const parsedTmpfs = trimmedTmpfs === '' ? Number.NaN : Number(trimmedTmpfs)
    if (!Number.isInteger(parsedTmpfs) || parsedTmpfs < 16 || parsedTmpfs > 65536) {
      toast.error('隔离 /tmp 内存盘容量上限必须为 16 ~ 65536 之间的整数')
      return
    }
    const envObj: Record<string, string> = {}
    for (const pair of envPairs) {
      const k = pair.key.trim()
      if (k) envObj[k] = pair.value
    }
    saveMutation.mutate({
      description: description.trim(),
      readonly,
      inherit_host_net_files: inheritNet,
      tmpfs_size_mb: parsedTmpfs,
      env: envObj,
      mounts: mounts.filter((m) => {
        const parts = m.split(':')
        return (parts[0] ?? '').trim() !== '' && (parts[1] ?? '').trim() !== ''
      }),
    })
  }

  const addEnvPreset = (key: string, value: string) => {
    const idx = envPairs.findIndex((p) => p.key === key)
    if (idx >= 0) {
      toast.info(`环境变量 ${key} 已存在`)
      return
    }
    setEnvPairs([...envPairs, { key, value }])
  }

  return (
    <div
      className="fixed inset-0 z-50 flex justify-end bg-black/45 backdrop-blur-[1px]"
      role="dialog"
      aria-modal="true"
      aria-label={`虚拟系统配置 ${system.name}`}
    >
      <div className="w-full max-w-2xl h-full bg-[var(--color-surface-primary)] border-l border-[var(--color-border-primary)] shadow-2xl flex flex-col">
        {/* 抽屉头部 */}
        <div className="px-6 py-4 border-b border-[var(--color-border-primary)] flex items-start justify-between gap-3">
          <div className="space-y-1 min-w-0">
            <div className="flex items-center gap-2 flex-wrap">
              <HardDrive className="h-4 w-4 text-[var(--color-brand-primary)]" />
              <h2 className="text-lg font-bold font-mono text-[var(--color-text-primary)]">{system.name}</h2>
              <span
                title={`识别自 rootfs/etc/os-release：${osBadge.fullLabel}`}
                className="inline-flex items-center gap-1.5 px-2 py-0.5 rounded border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] text-xs font-medium text-[var(--color-text-primary)] whitespace-nowrap"
              >
                <span className={`h-1.5 w-1.5 rounded-full ${osBadge.dot}`} />
                {osBadge.fullLabel}
              </span>
              <span className="text-xs font-mono text-[var(--color-text-tertiary)]">
                {formatBytes(system.disk_usage_bytes)}
              </span>
            </div>
            <p className="text-xs text-[var(--color-text-tertiary)] font-mono">
              systems/{system.name}/system.yaml
            </p>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="关闭"
            className="rounded-md p-1.5 text-[var(--color-text-tertiary)] hover:text-[var(--color-text-primary)] hover:bg-[var(--color-surface-secondary)]"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {/* Tab 导航 */}
        <div className="flex items-center gap-1 px-6 pt-2 border-b border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)]/30">
          {[
            { id: 'basic' as const, label: '基础与安全', icon: Settings2 },
            { id: 'env' as const, label: `环境变量 (${envPairs.length})`, icon: Variable },
            { id: 'mounts' as const, label: `系统级路径映射 (${mounts.length})`, icon: FolderTree },
          ].map((tab) => {
            const Icon = tab.icon
            const active = activeTab === tab.id
            return (
              <button
                key={tab.id}
                type="button"
                onClick={() => setActiveTab(tab.id)}
                className={`flex items-center gap-1.5 px-3 py-2 text-sm font-medium border-b-2 transition-colors ${
                  active
                    ? 'border-[var(--color-brand-primary)] text-[var(--color-brand-primary)]'
                    : 'border-transparent text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)]'
                }`}
              >
                <Icon className="h-3.5 w-3.5" />
                {tab.label}
              </button>
            )
          })}
        </div>

        {/* 内容区 */}
        <div className="flex-1 overflow-y-auto p-6 space-y-5">
          {activeTab === 'basic' && (
            <>
              <div className="space-y-1.5">
                <label className="text-xs font-medium text-[var(--color-text-secondary)]">系统描述</label>
                <Input
                  value={description}
                  onChange={(e) => setDescription(e.target.value)}
                  placeholder="例如：Debian 12 + Node 22 + Bun 共享运行时环境"
                />
              </div>

              <div className="space-y-3">
                <label className="flex items-start gap-3 rounded-lg border border-[var(--color-border-primary)] p-3.5 cursor-pointer hover:bg-[var(--color-surface-secondary)]/40">
                  <input
                    type="checkbox"
                    checked={readonly}
                    onChange={(e) => setReadonly(e.target.checked)}
                    className="mt-1"
                  />
                  <div>
                    <p className="text-sm font-medium text-[var(--color-text-primary)] flex items-center gap-1.5">
                      <Lock className="h-3.5 w-3.5 text-[var(--color-text-warning)]" />
                      服务运行时只读挂载 RootFS（readonly）
                    </p>
                    <p className="text-xs text-[var(--color-text-tertiary)] mt-0.5">
                      开启后，绑定此系统的服务进程无法修改系统根文件系统（已挂载的读写 /opt/&lt;服务名&gt;、/tmp 及 rw 路径仍可写）；使用{' '}
                      <code className="font-mono">supd sys shell {system.name}</code> 维护时仍可正常安装软件包。
                    </p>
                  </div>
                </label>

                <label className="flex items-start gap-3 rounded-lg border border-[var(--color-border-primary)] p-3.5 cursor-pointer hover:bg-[var(--color-surface-secondary)]/40">
                  <input
                    type="checkbox"
                    checked={inheritNet}
                    onChange={(e) => setInheritNet(e.target.checked)}
                    className="mt-1"
                  />
                  <div>
                    <p className="text-sm font-medium text-[var(--color-text-primary)] flex items-center gap-1.5">
                      <Globe className="h-3.5 w-3.5 text-[var(--color-text-info)]" />
                      自动继承宿主机网络配置（inherit_host_net_files）
                    </p>
                    <p className="text-xs text-[var(--color-text-tertiary)] mt-0.5">
                      自动只读绑定外层 <code className="font-mono">/etc/resolv.conf</code>、
                      <code className="font-mono">/etc/hosts</code> 与 <code className="font-mono">/etc/localtime</code>，确保 DNS 解析与时区与宿主机一致。
                    </p>
                  </div>
                </label>

                <div className="rounded-lg border border-[var(--color-border-primary)] p-3.5 space-y-1.5">
                  <label className="text-sm font-medium text-[var(--color-text-primary)]">
                    隔离 /tmp 内存盘容量上限（tmpfs_size_mb，MB）
                  </label>
                  <Input
                    type="number"
                    min={16}
                    max={65536}
                    value={tmpfsSizeDraft}
                    onChange={(e) => setTmpfsSizeDraft(e.target.value)}
                  />
                  <p className="text-xs text-[var(--color-text-tertiary)]">
                    默认 512 MB，防止虚拟系统内复杂软件向 /tmp 写入大临时文件耗尽宿主机物理内存触发 OOM。
                  </p>
                </div>
              </div>

              {/* 绑定服务 */}
              <div className="rounded-lg border border-[var(--color-border-primary)] p-4 space-y-2">
                <p className="text-xs font-medium text-[var(--color-text-secondary)]">
                  当前绑定的服务（{(system.bound_services ?? []).length}）
                </p>
                {(system.bound_services ?? []).length === 0 ? (
                  <p className="text-xs text-[var(--color-text-tertiary)]">暂无服务绑定到此虚拟系统。</p>
                ) : (
                  <div className="flex items-center gap-2 flex-wrap">
                    {system.bound_services.map((svc) => (
                      <button
                        key={svc}
                        type="button"
                        onClick={() => onNavigateService(svc)}
                        className="inline-flex items-center gap-1.5 font-mono text-xs px-2.5 py-1 rounded-md bg-[var(--color-brand-primary)]/10 text-[var(--color-brand-primary)] hover:bg-[var(--color-brand-primary)]/20 transition-colors"
                      >
                        <Server className="h-3 w-3" />
                        {svc}
                      </button>
                    ))}
                  </div>
                )}
              </div>

              {/* 终端维护提示 */}
              <div className="rounded-lg bg-[var(--color-surface-secondary)]/60 p-3.5 text-xs space-y-1">
                <p className="font-medium text-[var(--color-text-primary)] flex items-center gap-1.5">
                  <Terminal className="h-3.5 w-3.5" />
                  如何安装软件或维护此虚拟系统？
                </p>
                <p className="text-[var(--color-text-secondary)]">
                  在容器终端或 SSH 会话中执行{' '}
                  <code className="font-mono px-1.5 py-0.5 rounded bg-[var(--color-surface-primary)] text-[var(--color-text-primary)]">
                    supd sys shell {system.name}
                  </code>{' '}
                  即可进入可写交互式 Shell 执行 <code className="font-mono">apt</code> / <code className="font-mono">pip</code> / <code className="font-mono">npm</code> 等命令。
                </p>
              </div>
            </>
          )}

          {activeTab === 'env' && (
            <div className="space-y-3">
              <div className="flex items-center justify-between gap-2 flex-wrap">
                <div className="flex items-center gap-1.5 flex-wrap">
                  <span className="inline-flex items-center gap-1 text-xs text-[var(--color-text-tertiary)] mr-1">
                    <Sparkles className="h-3 w-3" />
                    常用预设：
                  </span>
                  {[
                    { key: 'LANG', value: 'C.UTF-8' },
                    { key: 'TZ', value: 'Asia/Shanghai' },
                    { key: 'PATH', value: '/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin' },
                  ].map((preset) => (
                    <button
                      key={preset.key}
                      type="button"
                      onClick={() => addEnvPreset(preset.key, preset.value)}
                      className="inline-flex items-center gap-1 rounded-full border border-[var(--color-border-secondary)] bg-[var(--color-surface-secondary)] px-2.5 py-0.5 text-xs font-mono text-[var(--color-text-secondary)] hover:border-[var(--color-brand-primary)] hover:text-[var(--color-brand-primary)] transition-colors"
                    >
                      <Plus className="h-3 w-3" />
                      {preset.key}
                    </button>
                  ))}
                </div>
                <Button
                  type="button"
                  variant="default"
                  size="sm"
                  onClick={() => setEnvPairs([...envPairs, { key: '', value: '' }])}
                >
                  <Plus className="h-3.5 w-3.5" />
                  新增变量
                </Button>
              </div>

              {envPairs.length === 0 ? (
                <div className="rounded-lg border border-dashed border-[var(--color-border-secondary)] p-6 text-center text-xs text-[var(--color-text-tertiary)]">
                  暂无自定义环境变量（运行时将自动注入标准 PATH）。
                </div>
              ) : (
                <div className="space-y-2">
                  {envPairs.map((pair, idx) => (
                    <div key={idx} className="grid grid-cols-[1fr_1.5fr_auto] items-center gap-2">
                      <Input
                        value={pair.key}
                        placeholder="变量名（如 LANG）"
                        className="font-mono text-xs"
                        onChange={(e) => {
                          const next = [...envPairs]
                          next[idx] = { ...pair, key: e.target.value }
                          setEnvPairs(next)
                        }}
                      />
                      <Input
                        value={pair.value}
                        placeholder="变量值"
                        className="font-mono text-xs"
                        onChange={(e) => {
                          const next = [...envPairs]
                          next[idx] = { ...pair, value: e.target.value }
                          setEnvPairs(next)
                        }}
                      />
                      <Button
                        type="button"
                        variant="default"
                        size="sm"
                        onClick={() => setEnvPairs(envPairs.filter((_, i) => i !== idx))}
                      >
                        <Trash2 className="h-3.5 w-3.5 text-[var(--color-text-error)]" />
                      </Button>
                    </div>
                  ))}
                </div>
              )}
            </div>
          )}

          {activeTab === 'mounts' && (
            <div className="space-y-3">
              <p className="text-xs text-[var(--color-text-secondary)]">
                此处配置的路径映射将作为系统级默认挂载，被所有绑定 <code className="font-mono">{system.name}</code> 的服务共同继承（服务可在自身配置中覆盖相同目标路径）。
              </p>
              <MountListEditor value={mounts} onChange={setMounts} scope="system" />
            </div>
          )}
        </div>

        {/* 抽屉底部操作栏 */}
        <div className="px-6 py-3.5 border-t border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)]/30 flex items-center justify-between gap-3">
          <p className="text-xs text-[var(--color-text-tertiary)]">
            保存后将写入 system.yaml，重启绑定服务后生效
          </p>
          <div className="flex items-center gap-2">
            <Button variant="default" size="sm" onClick={onClose} disabled={saveMutation.isPending}>
              关闭
            </Button>
            <Button variant="primary" size="sm" onClick={handleSave} disabled={saveMutation.isPending}>
              {saveMutation.isPending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Save className="h-3.5 w-3.5" />}
              保存配置
            </Button>
          </div>
        </div>
      </div>
    </div>
  )
}
