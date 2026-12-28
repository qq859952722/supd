// REQ-U-002: 整体布局
// 顶部10Tab导航 + 通知铃铛 + 搜索 + 主内容区路由切换 + 底部浮窗（DEV-010 / I-04-001）

import { Outlet, NavLink, useNavigate } from 'react-router'
import { ThemeProvider, useTheme } from '@/lib/theme'
import { QueryClientProvider, useQuery, useQueryClient } from '@tanstack/react-query'
import { createQueryClient } from '@/lib/query-client'
import { Toaster } from 'sonner'
import { RouteAwareErrorBoundary } from '@/components/ErrorBoundary'
import { t } from '@/lib/i18n'
import { BottomDrawer } from '@/components/BottomDrawer'
import { GlobalSearch } from '@/components/GlobalSearch'
import { NotificationBell } from '@/components/NotificationBell'
import { useAuthStore } from '@/stores/auth'
import { useEditorStore } from '@/stores/editor'
import { useEscapeKey } from '@/hooks/useEscapeKey'
import { Button } from '@/components/ui/Button'
import { Input } from '@/components/ui/Input'
import { TaskToastProvider } from '@/components/ui/TaskToast'
import { toast } from '@/components/ui/Toast'
import { apiGet, apiPost, apiFetchRaw } from '@/lib/api-client'
import { QUERY_KEYS } from '@/lib/query-keys'
import {
  LayoutDashboard,
  Server,
  Puzzle,
  HardDrive,
  Clock,
  Radio,
  FolderOpen,
  Settings,
  PlaySquare,
  ShieldAlert,
  Search,
  User,
  Moon,
  Sun,
  Monitor,
  WifiOff,
} from 'lucide-react'
import { useState, useCallback, useEffect } from 'react'

const queryClient = createQueryClient()

function NavItem({
  to,
  icon: Icon,
  label,
  badge,
}: {
  to: string
  icon: React.ComponentType<{ className?: string }>
  label: string
  badge?: number
}) {
  return (
    <NavLink
      to={to}
      className={({ isActive }) =>
        `flex items-center gap-1.5 px-2.5 py-1.5 xl:px-3 xl:py-2 rounded-md text-xs xl:text-sm font-medium transition-colors whitespace-nowrap ${
          isActive
            ? 'bg-[var(--color-surface-hover)] text-[var(--color-brand-primary)]'
            : 'text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)] hover:bg-[var(--color-surface-secondary)]'
        }`
      }
    >
      <Icon className="h-3.5 w-3.5 xl:h-4 xl:w-4 shrink-0" />
      <span>{label}</span>
      {badge != null && badge > 0 && (
        <span className="ml-0.5 rounded-full bg-[var(--color-surface-warning)] px-1.5 py-0.5 text-[10px] font-semibold leading-none text-[var(--color-text-warning)]">
          {badge}
        </span>
      )}
    </NavLink>
  )
}

function ThemeToggle() {
  const { theme, toggleTheme } = useTheme()
  return (
    <button
      onClick={toggleTheme}
      className="rounded-md p-2 text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)] hover:bg-[var(--color-surface-secondary)] transition-colors"
      title={theme === 'dark' ? '切换浅色' : '切换深色'}
    >
      {theme === 'dark' ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
    </button>
  )
}

// E-EX-04 / §9 #8: 状态感知用户菜单 Popover（认证模式 + 设置入口 + 条件登出）
function UserMenu() {
  const navigate = useNavigate()
  const [open, setOpen] = useState(false)
  const { token, logout, setShowLoginDialog } = useAuthStore()
  const { data: settings, isError: settingsError } = useQuery({
    queryKey: QUERY_KEYS.SETTINGS,
    queryFn: () => apiGet<{ auth_mode?: string; auth_token_configured?: boolean }>('/api/settings', undefined, true),
    enabled: open,
    retry: false,
  })
  const authModeLabel =
    settings?.auth_mode === 'always_token'
      ? '始终需要 Token'
      : settings?.auth_mode === 'local_skip'
        ? '本地网络免认证'
        : settings?.auth_mode === 'none'
          ? '无认证'
          : token
            ? '已使用 Token 登录'
            : '当前会话'

  useEffect(() => {
    if (!open) return
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') setOpen(false) }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [open])

  return (
    <div className="relative">
      <button
        type="button"
        aria-label="用户菜单"
        title="认证状态与设置"
        onClick={() => setOpen((v) => !v)}
        className="rounded-md p-2 text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)] hover:bg-[var(--color-surface-secondary)] transition-colors"
      >
        <User className="h-4 w-4" />
      </button>
      {open && (
        <>
          <div className="fixed inset-0 z-40" onClick={() => setOpen(false)} />
          <div className="absolute right-0 top-full z-50 mt-1.5 w-56 rounded-md border border-[var(--color-border-primary)] bg-[var(--color-surface-elevated)] p-2 shadow-lg">
            <div className="px-2 py-1.5 text-xs text-[var(--color-text-tertiary)]">
              认证模式：<span className="font-medium text-[var(--color-text-primary)]">{authModeLabel}</span>
            </div>
            <div className="my-1 border-t border-[var(--color-border-secondary)]" />
            <button
              type="button"
              onClick={() => { setOpen(false); navigate('/settings') }}
              className="flex w-full items-center gap-2 rounded px-2 py-1.5 text-left text-sm text-[var(--color-text-primary)] hover:bg-[var(--color-surface-hover)]"
            >
              <Settings className="h-3.5 w-3.5" />
              前往设置
            </button>
            {token ? (
              <button
                type="button"
                onClick={() => { setOpen(false); logout() }}
                className="flex w-full items-center gap-2 rounded px-2 py-1.5 text-left text-sm text-[var(--color-text-error)] hover:bg-[var(--color-surface-error)]"
              >
                <User className="h-3.5 w-3.5" />
                退出登录
              </button>
            ) : settings?.auth_mode === 'always_token' || settingsError ? (
              <button
                type="button"
                onClick={() => { setOpen(false); setShowLoginDialog(true) }}
                className="flex w-full items-center gap-2 rounded px-2 py-1.5 text-left text-sm text-[var(--color-brand-primary)] hover:bg-[var(--color-surface-hover)]"
              >
                <User className="h-3.5 w-3.5" />
                输入 Token 登录
              </button>
            ) : null}
          </div>
        </>
      )}
    </div>
  )
}



// E-07-001: 扁平化文件树，提取所有文件节点（非目录）用于搜索
interface SearchFileNode {
  name: string
  path: string
  is_dir: boolean
  children?: SearchFileNode[]
}
function flattenFileTree(nodes: SearchFileNode[] | undefined, acc: { name: string; path: string }[] = []): { name: string; path: string }[] {
  if (!nodes) return acc
  for (const node of nodes) {
    if (!node.is_dir) {
      acc.push({ name: node.name, path: node.path })
    }
    if (node.children && node.children.length > 0) {
      flattenFileTree(node.children, acc)
    }
  }
  return acc
}

function AppLayout() {
  const [searchOpen, setSearchOpen] = useState(false)
  const navigate = useNavigate()
  const queryClient = useQueryClient()

  // E-04-1 修复：存在未保存编辑器标签时在刷新/关闭页签前提示确认
  useEffect(() => {
    const handleBeforeUnload = (e: BeforeUnloadEvent) => {
      const hasDirty = useEditorStore.getState().tabs.some((tab) => tab.isDirty)
      if (hasDirty) {
        e.preventDefault()
      }
    }
    window.addEventListener('beforeunload', handleBeforeUnload)
    return () => window.removeEventListener('beforeunload', handleBeforeUnload)
  }, [])

  // S-07 / E-EX-1 修复：全局搜索数据源仅在搜索面板打开时拉取，避免非相关页面后台无谓轮询
  const { data: servicesData } = useQuery({
    queryKey: ['services-list'],
    queryFn: () => apiGet<{ services: Array<{ name: string; status: string }> }>('/api/services', undefined, true),
    refetchInterval: 10_000,
    enabled: searchOpen,
  })

  // S-07 / E-EX-1 修复：扩展列表仅在全局搜索打开时拉取
  const { data: extensionsData } = useQuery({
    queryKey: ['extensions-list'],
    queryFn: () => apiGet<Array<{ name: string; description?: string; service?: string }>>('/api/extensions', undefined, true),
    refetchInterval: 10_000,
    enabled: searchOpen,
  })

  // E-07-001: 文件树用于全局搜索（§2.9.7 要求搜索文件名）
  const { data: filesTreeData } = useQuery({
    queryKey: ['files-tree-search'],
    queryFn: () => apiGet<SearchFileNode[]>('/api/files/tree', undefined, true),
    refetchInterval: 60_000,
    enabled: searchOpen,
  })

  // E-07-001 / G-03-001 修复：改用轻量 /api/system/events/recent 且仅打开搜索框时拉取，避免占用长轮询槽位
  const { data: eventsSearchData } = useQuery({
    queryKey: ['events-search'],
    queryFn: async () => {
      const list = await apiGet<Array<{ time: string; type: string; payload: Record<string, unknown> }>>(
        '/api/system/events/recent',
        { limit: 200 },
        true,
      )
      return { data: list ?? [] }
    },
    refetchInterval: 30_000,
    enabled: searchOpen,
  })

  // S-07: 接入真实数据源 — 运行中任务用于底部浮窗
  const { data: runningRuns } = useQuery({
    queryKey: ['extensions-running'],
    queryFn: () => apiGet<Array<{
      run_id: string
      extension_name: string
      action_id?: string
      service_name?: string
      result_msg?: string
      state: string
      progress?: number
      started_at: string
      finished_at?: string
    }>>('/api/extensions/runs?include_recent=true&limit=20', undefined, true),
    // G-03-001 修复：仅在存在运行/排队任务时 3s 轮询，空闲时降频至 15s 减轻全局载荷
    refetchInterval: (query) => {
      const list = query.state.data
      const hasActive = Array.isArray(list) && list.some((r) => r.state === 'running' || r.state === 'pending')
      return hasActive ? 3_000 : 15_000
    },
  })

  // P-03-01 / E-EX-05: 全局网络状态检测 — 5s 超时防挂起
  const { isError: isNetworkDown } = useQuery({
    queryKey: ['network-health'],
    queryFn: async () => {
      const ctrl = new AbortController()
      const timer = window.setTimeout(() => ctrl.abort(), 5_000)
      try {
        const res = await apiFetchRaw('/api/health', { signal: ctrl.signal })
        if (!res.ok) throw new Error(`health check failed: ${res.status}`)
        return (await res.json()) as { status: string }
      } finally {
        window.clearTimeout(timer)
      }
    },
    refetchInterval: 10_000,
    retry: 1,
  })

  // v0.3.0: 复用 supd-status 获取孤儿计数，用于顶栏「进程治理」实时角标
  const { data: navSystemStatus } = useQuery({
    queryKey: ['supd-status'],
    queryFn: () => apiGet<{ orphan_count?: number }>('/api/system/status', undefined, true),
    refetchInterval: 10_000,
  })

  // REQ-U-017: Ctrl+K打开全局搜索
  const handleCtrlK = useCallback((e: KeyboardEvent) => {
    if ((e.metaKey || e.ctrlKey) && e.key === 'k') {
      e.preventDefault()
      setSearchOpen((prev) => !prev)
    }
  }, [])

  useEffect(() => {
    window.addEventListener('keydown', handleCtrlK)
    return () => window.removeEventListener('keydown', handleCtrlK)
  }, [handleCtrlK])

  // S-07: 运行中任务数据 — 从 API 获取真实数据
  // E-08-001/F-04-001 修复：保留原始任务状态（timeout/canceled/killed），不再坍缩为 failed
  // E-08-01 修复：补齐 serviceName 与 resultMsg 透传，支持服务级作用域跳转与失败原因展示
  const runningTasks: Array<{
    id: string
    extensionName: string
    serviceName?: string
    resultMsg?: string
    action: string
    startedAt: number
    progress?: number
    status: 'pending' | 'running' | 'success' | 'failed' | 'timeout' | 'canceled' | 'killed'
    completedAt?: number
  }> = (runningRuns ?? []).map((run) => ({
    id: run.run_id,
    extensionName: run.extension_name,
    serviceName: run.service_name,
    resultMsg: run.result_msg,
    action: run.action_id ?? '',
    startedAt: new Date(run.started_at).getTime(),
    progress: run.progress,
    status: run.state === 'pending'
      ? 'pending'
      : run.state === 'running'
        ? 'running'
        : (['success', 'failed', 'timeout', 'canceled', 'killed'].includes(run.state) ? run.state as 'success' | 'failed' | 'timeout' | 'canceled' | 'killed' : 'failed'),
    completedAt: run.finished_at ? new Date(run.finished_at).getTime() : undefined,
  }))

  // E-08-001: 取消运行中的任务 — POST /api/extensions/runs/{runID}/cancel
  const handleCancelTask = useCallback(
    async (id: string) => {
      try {
        await apiPost(`/api/extensions/runs/${encodeURIComponent(id)}/cancel`, undefined, true)
        toast.success('任务已取消')
        queryClient.invalidateQueries({ queryKey: ['extensions-running'] })
      } catch {
        toast.error('取消任务失败')
      }
    },
    [queryClient],
  )

  // E-07-001 / E-07-01: 全局搜索 — 保留服务作用域 service，避免同名扩展跳转串线
  const handleSearch = useCallback((query: string): Array<{
    id: string
    type: 'service' | 'extension' | 'file' | 'event'
    name: string
    service?: string
    path?: string
    description?: string
  }> => {
    if (!query.trim()) return []
    const q = query.trim().toLowerCase()
    const results: Array<{ id: string; type: 'service' | 'extension' | 'file' | 'event'; name: string; service?: string; path?: string; description?: string }> = []
    // 搜索服务
    for (const svc of servicesData?.services ?? []) {
      if (svc.name.toLowerCase().includes(q)) {
        results.push({ id: svc.name, type: 'service', name: svc.name, description: svc.status })
      }
    }
    // 搜索扩展
    for (const ext of extensionsData ?? []) {
      if (ext.name.toLowerCase().includes(q)) {
        results.push({
          id: `${ext.service ?? 'global'}:${ext.name}`,
          type: 'extension',
          name: ext.name,
          service: ext.service,
          description: ext.service ? `${ext.service} 的扩展` : (ext.description ?? '全局扩展'),
        })
      }
    }
    // 搜索文件名（仅 query 长度 >= 2 时触发，避免过短关键词匹配过多）
    if (q.length >= 2) {
      const flatFiles = flattenFileTree(filesTreeData)
      for (const f of flatFiles) {
        if (f.name.toLowerCase().includes(q)) {
          results.push({ id: f.path, type: 'file', name: f.name, path: f.path, description: f.path })
        }
      }
    }
    // 搜索最近事件（匹配 type 或 payload.message/error）
    const events = eventsSearchData?.data ?? []
    for (const evt of events) {
      const msg = typeof evt.payload.message === 'string' ? evt.payload.message
        : typeof evt.payload.error === 'string' ? evt.payload.error : ''
      if (evt.type.toLowerCase().includes(q) || msg.toLowerCase().includes(q)) {
        results.push({
          id: `${evt.type}-${evt.time}`,
          type: 'event',
          name: evt.type,
          description: msg || evt.time,
        })
      }
    }
    return results
  }, [servicesData, extensionsData, filesTreeData, eventsSearchData])

  const handleSelectSearch = useCallback((item: { id: string; type: string; name: string; service?: string; path?: string }) => {
    if (item.type === 'service') {
      navigate(`/services/${encodeURIComponent(item.id)}`)
    } else if (item.type === 'extension') {
      const target = item.service
        ? `/extensions/${encodeURIComponent(item.name)}?service=${encodeURIComponent(item.service)}`
        : `/extensions/${encodeURIComponent(item.name)}`
      navigate(target)
    } else if (item.type === 'file') {
      // 跳转到文件页并选中文件路径
      navigate(`/files?path=${encodeURIComponent(item.path ?? item.id)}`)
    } else if (item.type === 'event') {
      navigate('/events')
    }
  }, [navigate])

  return (
    <div className="flex h-screen flex-col overflow-hidden">
      {/* 顶部导航栏 */}
      <header className="flex items-center justify-between border-b border-[var(--color-border-primary)] bg-[var(--color-bg-secondary)] px-4 h-12 shrink-0 overflow-x-auto">
        <div className="flex items-center gap-1 min-w-0 shrink-0">
          {/* Logo + 标题 */}
          <div className="flex items-center gap-2 mr-4 shrink-0">
            <div className="flex h-7 w-7 items-center justify-center rounded-md bg-[var(--color-brand-primary)]">
              <Server className="h-4 w-4 text-[var(--color-text-inverse)]" />
            </div>
            <span className="text-sm font-semibold text-[var(--color-text-primary)]">{t.app.title}</span>
          </div>

          {/* 10个Tab导航（v0.3.0 新增顶层进程治理页，1024px+ 紧凑自适应不溢出） */}
          <nav className="flex items-center gap-0.5 xl:gap-1 shrink-0">
            <NavItem to="/" icon={LayoutDashboard} label={t.nav.dashboard} />
            <NavItem to="/services" icon={Server} label={t.nav.services} />
            <NavItem to="/extensions" icon={Puzzle} label={t.nav.extensions} />
            <NavItem to="/systems" icon={HardDrive} label={t.nav.systems} />
            <NavItem to="/cron" icon={Clock} label={t.nav.schedules} />
            <NavItem to="/operations" icon={PlaySquare} label={t.nav.operations} />
            <NavItem to="/orphans" icon={ShieldAlert} label={t.nav.orphans} badge={navSystemStatus?.orphan_count} />
            <NavItem to="/events" icon={Radio} label={t.nav.events} />
            <NavItem to="/files" icon={FolderOpen} label={t.nav.files} />
            <NavItem to="/settings" icon={Settings} label={t.nav.settings} />
          </nav>
        </div>

        <div className="flex items-center gap-1.5 xl:gap-2 shrink-0">
          {/* 全局搜索按钮（小屏折叠文案为紧凑 ⌘K） */}
          <button
            onClick={() => setSearchOpen(!searchOpen)}
            className="flex items-center gap-1.5 rounded-md border border-[var(--color-border-secondary)] bg-[var(--color-surface-secondary)] px-2.5 py-1.5 text-xs xl:text-sm text-[var(--color-text-tertiary)] hover:border-[var(--color-border-focus)] transition-colors"
          >
            <Search className="h-3.5 w-3.5" />
            <span className="hidden xl:inline">{t.search.placeholder}</span>
            <kbd className="xl:ml-2 rounded border border-[var(--color-border-primary)] px-1 py-0.5 text-[10px]">⌘K</kbd>
          </button>

          {/* 铃铛红点：位于全局搜索与用户菜单之间 */}
          <NotificationBell />

          {/* 主题切换 */}
          <ThemeToggle />

          {/* 用户菜单 */}
          <UserMenu />
        </div>
      </header>

      {/* P-03-01: 全局网络断开指示器 */}
      {isNetworkDown && (
        <div className="flex items-center gap-2 border-b border-[var(--color-border-error)] bg-[var(--color-surface-error)] px-4 py-2 text-sm text-[var(--color-text-error)]">
          <WifiOff className="h-4 w-4 shrink-0" />
          <span>无法连接到 supd 服务，请检查服务是否运行</span>
        </div>
      )}

      {/* 主内容区（底部预留安全距离 pb-20 防止被底部悬浮状态栏遮挡） */}
      {/* E-02-04 修复：收窄错误边界仅包裹主路由 Outlet，不连带卸载 BottomDrawer 与 GlobalSearch */}
      <main className="flex-1 overflow-auto bg-[var(--color-bg-primary)] p-4 pb-20">
        <RouteAwareErrorBoundary>
          <Outlet />
        </RouteAwareErrorBoundary>
      </main>

      {/* REQ-U-016: 底部浮窗 — 运行中任务 */}
      <BottomDrawer tasks={runningTasks} onCancelTask={handleCancelTask} />

      {/* REQ-U-017: 全局搜索面板 */}
      <GlobalSearch open={searchOpen} onClose={() => setSearchOpen(false)} onSearch={handleSearch} onSelect={handleSelectSearch} />

      {/* Toast通知 — REQ-2.9.12: 屏幕右下角（Sonner 默认） */}
      <Toaster
        position="bottom-right"
        toastOptions={{
          style: {
            background: 'var(--color-surface-elevated)',
            color: 'var(--color-text-primary)',
            border: '1px solid var(--color-border-primary)',
          },
          // E-02-001 修复：为不同类型 toast 添加左侧色条，提升深色模式视觉区分度
          classNames: {
            success: 'border-l-4 !border-l-[var(--color-text-success)]',
            error: 'border-l-4 !border-l-[var(--color-text-error)]',
            warning: 'border-l-4 !border-l-[var(--color-text-warning)]',
            info: 'border-l-4 !border-l-[var(--color-text-info)]',
          },
        }}
      />

      {/* REQ-2.7.4: 低于 1024px 显示居中提示 */}
      <MinWidthGuard />

      {/* REQ-2.7.3: 401 时显示 Token 输入对话框 */}
      <TokenDialog />
    </div>
  )
}

// REQ-2.7.4: 最小宽度提示（不做移动端适配）
function MinWidthGuard() {
  const [tooNarrow, setTooNarrow] = useState(
    typeof window !== 'undefined' ? window.innerWidth < 1024 : false
  )
  useEffect(() => {
    const handler = () => setTooNarrow(window.innerWidth < 1024)
    window.addEventListener('resize', handler)
    return () => window.removeEventListener('resize', handler)
  }, [])
  if (!tooNarrow) return null
  return (
    <div
      className="fixed inset-0 z-[200] flex items-center justify-center bg-[var(--color-bg-primary)] p-6 text-center"
      role="alertdialog"
      aria-modal="true"
      aria-label="请在桌面浏览器访问"
    >
      <div className="space-y-2">
        <Monitor className="mx-auto h-12 w-12 text-[var(--color-text-tertiary)]" />
        <p className="text-base text-[var(--color-text-primary)]">请在桌面浏览器访问</p>
        <p className="text-sm text-[var(--color-text-tertiary)]">supd 需要最小宽度 1024px 的桌面环境</p>
      </div>
    </div>
  )
}

// REQ-2.7.3: 401 时显示 Token 输入对话框（token 失效或 always_token 模式未登录）
function TokenDialog() {
  const { showLoginDialog, login, setShowLoginDialog } = useAuthStore()
  const [token, setToken] = useState('')
  useEscapeKey(showLoginDialog, () => setShowLoginDialog(false))

  if (!showLoginDialog) return null

  const handleSubmit = () => {
    if (!token.trim()) return
    login(token.trim())
    setToken('')
  }

  return (
    <div
      className="fixed inset-0 z-[150] flex items-center justify-center"
      role="dialog"
      aria-modal="true"
      aria-label="需要认证"
    >
      <div className="fixed inset-0 bg-black/60 backdrop-blur-sm" />
      <div className="relative z-10 w-full max-w-sm rounded-lg border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] p-6 shadow-md">
        <div className="mb-4 flex items-center gap-2">
          <User className="h-5 w-5 text-[var(--color-brand-primary)]" />
          <h3 className="text-base font-semibold text-[var(--color-text-primary)]">需要认证</h3>
        </div>
        <p className="mb-4 text-sm text-[var(--color-text-secondary)]">
          supd 当前认证模式需要 Token，请输入有效的访问 Token。
        </p>
        <Input
          type="password"
          placeholder="访问 Token"
          value={token}
          onChange={(e) => setToken(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter') handleSubmit()
          }}
          autoFocus
        />
        <div className="mt-4 flex justify-end gap-2">
          <Button variant="default" onClick={() => setShowLoginDialog(false)}>取消</Button>
          <Button variant="primary" onClick={handleSubmit} disabled={!token.trim()}>登录</Button>
        </div>
      </div>
    </div>
  )
}

export function App() {
  return (
    <ThemeProvider>
      <QueryClientProvider client={queryClient}>
        <TaskToastProvider>
          <AppLayout />
        </TaskToastProvider>
      </QueryClientProvider>
    </ThemeProvider>
  )
}
