// REQ-U-015: 多标签编辑器
// 最多8个标签（数值锁定REQ-2.9.9）、localStorage持久化、标签切换+关闭
// REQ-2.3.1: 版本历史（50个版本）+ 回滚
// 支持右键菜单：关闭/关闭其他/关闭全部/关闭右侧

import { useCallback, useState, useEffect } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { X, FileText, History, RotateCcw, CheckSquare, Loader2, AlertTriangle } from 'lucide-react'
import { useEditorStore, type EditorTab } from '@/stores/editor'
import { MonacoEditor, type EditorMarker } from './MonacoEditor'
import { Button } from '@/components/ui/Button'
import {
  Dialog, DialogContent, DialogHeader, DialogTitle, DialogDescription, DialogFooter,
} from '@/components/ui/Dialog'
import { ApiException, apiGet, apiPost, apiPutFile } from '@/lib/api-client'
import { extractFileValidationErrors } from '@/lib/file-validation'
import { toast } from '@/components/ui/Toast'
import { t } from '@/lib/i18n'
import { getErrorMessage } from '@/lib/error-utils'

// FileVersion 与后端 FileVersion 结构体对应（字段名对齐）
interface FileVersion {
  version: number
  timestamp: string
  size: number
}

// FileWriteResponse 类型定义在 @/lib/api-client（PUT /api/files 契约单一真相源）

interface TabContextMenuState {
  x: number
  y: number
  tab: EditorTab
}

export function EditorTabs() {
  const { tabs, activeTabId, closeTab, closeOtherTabs, closeAllTabs, closeTabsToRight, setActiveTab, updateTabContent, setTabLoadedContent, markTabSaved } = useEditorStore()
  const queryClient = useQueryClient()
  const [showVersions, setShowVersions] = useState(false)
  const [contextMenu, setContextMenu] = useState<TabContextMenuState | null>(null)
  const [loadingTabId, setLoadingTabId] = useState<string | null>(null)
  const [loadErrors, setLoadErrors] = useState<Record<string, string>>({})
  const [validationMarkers, setValidationMarkers] = useState<Record<string, EditorMarker[]>>({})
  const [pendingRollback, setPendingRollback] = useState<{
    path: string
    name: string
    version: number
    isDirty: boolean
  } | null>(null)

  const activeTab = tabs.find((tab) => tab.id === activeTabId) ?? null
  const isActiveTabLoaded = activeTab ? activeTab.loaded !== false : false
  const activeTabLoadError = activeTab ? loadErrors[activeTab.id] : undefined

  // E-04-03 修复：刷新后从 localStorage 恢复的标签初始 loaded=false，激活时自动从后端重拉磁盘内容，防止误存空串清空文件
  useEffect(() => {
    if (!activeTab || activeTab.loaded !== false) return
    let cancelled = false
    const tabId = activeTab.id
    const tabPath = activeTab.path
    setLoadingTabId(tabId)
    apiGet<{ path: string; content: string }>('/api/files', { path: tabPath }, true)
      .then((res) => {
        if (cancelled) return
        setTabLoadedContent(tabId, res.content)
        setLoadErrors((prev) => {
          if (!(tabId in prev)) return prev
          const next = { ...prev }
          delete next[tabId]
          return next
        })
      })
      .catch((err: unknown) => {
        if (cancelled) return
        setLoadErrors((prev) => ({ ...prev, [tabId]: getErrorMessage(err, `加载文件失败：${tabPath}`) }))
      })
      .finally(() => {
        if (!cancelled) {
          setLoadingTabId((prev) => (prev === tabId ? null : prev))
        }
      })
    return () => {
      cancelled = true
    }
  }, [activeTab?.id, activeTab?.path, activeTab?.loaded, setTabLoadedContent])

  // REQ-2.3.1: 当前激活标签的版本历史
  const {
    data: versions,
    isLoading: versionsLoading,
    isFetching: versionsFetching,
    isError: versionsError,
    refetch: refetchVersions,
  } = useQuery({
    queryKey: ['file-versions', activeTab?.path],
    queryFn: () => apiGet<FileVersion[]>('/api/files/history', { path: activeTab!.path }, true),
    enabled: !!activeTab && showVersions,
  })

  // 当标签被外部删除或重命名移除时，及时清理残留的 validationMarkers，防止重建同名文件复活旧报错
  useEffect(() => {
    const activeIds = new Set(tabs.map((t) => t.id))
    setValidationMarkers((prev) => {
      const keys = Object.keys(prev)
      if (keys.every((k) => activeIds.has(k))) return prev
      const next: Record<string, EditorMarker[]> = {}
      for (const k of keys) {
        if (activeIds.has(k) && prev[k]) next[k] = prev[k]
      }
      return next
    })
  }, [tabs])

  // E-04-003 修复：Ctrl+S 保存当前标签到后端 API
  const handleSave = useCallback(
    async (tabId: string, content: string) => {
      const tab = useEditorStore.getState().tabs.find((item) => item.id === tabId)
      if (!tab) return
      // E-04-03 防护：尚未从后端加载完成时禁止保存，避免空串覆盖真实文件
      if (tab.loaded === false) {
        toast.warning(`文件尚未加载完成，已阻止保存：${tab.name}`)
        return
      }
      // 先同步本地内容（保证 UI 即时反馈）
      updateTabContent(tabId, content)
      try {
        // silent=true 抑制全局 toast，由本地回调控制提示
        const result = await apiPutFile(tab.path, content, true)
        markTabSaved(tabId)
        const lineErrs: EditorMarker[] = (result.errors ?? [])
          .filter((e) => e.line && e.line > 0)
          .map((e) => ({ line: e.line!, column: e.column, message: e.message }))
        setValidationMarkers((prev) => ({ ...prev, [tabId]: lineErrs }))
        if (result.warnings && result.warnings.length > 0) {
          toast.warning(`已保存（含告警）：${result.warnings.join('；')}`, { duration: 6000 })
        } else {
          toast.success(result.reload_state === 'queued' ? `已保存，配置正在重新加载：${tab.name}` : `已保存：${tab.name}`)
        }
      } catch (err: unknown) {
        // 422 校验失败：ApiException.details.errors 由 api-client 归一化，此处写入行内 marker
        // 并给出含行号的具体提示（避免"保存失败"这种无信息的通用文案）。
        const issues = extractFileValidationErrors(err)
        if (issues.length > 0 || (err instanceof ApiException && err.code === 'FILE_VALIDATION_FAILED')) {
          const lineErrs: EditorMarker[] = issues
            .filter((e) => e.line && e.line > 0)
            .map((e) => ({ line: e.line!, column: e.column, message: e.message }))
          setValidationMarkers((prev) => ({ ...prev, [tabId]: lineErrs }))
        }
        toast.error(getErrorMessage(err, `保存失败：${tab.name}`), { duration: 6000 })
      }
    },
    [updateTabContent, markTabSaved],
  )

  // REQ-2.3.1: 仅由用户显式创建版本快照，普通保存不创建历史。
  const snapshotMutation = useMutation({
    mutationFn: (path: string) =>
      apiPost('/api/files/snapshot?path=' + encodeURIComponent(path), undefined, true),
    onSuccess: (_data, path) => {
      queryClient.invalidateQueries({ queryKey: ['file-versions', path] })
      toast.success('快照已创建')
    },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '创建快照失败')) },
  })

  // REQ-2.3.1: 版本回滚
  const rollbackMutation = useMutation({
    mutationFn: ({ path, version }: { path: string; version: number }) =>
      apiPost('/api/files/rollback?path=' + encodeURIComponent(path), { version }, true),
    onSuccess: (_data, variables) => {
      queryClient.invalidateQueries({ queryKey: ['file-versions', variables.path] })
      // E-04-002 修复：补齐 .catch()，避免回滚后重拉文件失败产生未捕获 Promise 异常
      apiGet<{ path: string; content: string }>('/api/files', { path: variables.path })
        .then((res) => {
          const tab = useEditorStore.getState().tabs.find((item) => item.path === variables.path)
          if (tab) {
            updateTabContent(tab.id, res.content)
            markTabSaved(tab.id)
            setValidationMarkers((prev) => ({ ...prev, [tab.id]: [] }))
          }
        })
        .catch((err: unknown) => {
          toast.error(getErrorMessage(err, '回滚后刷新文件内容失败'))
        })
      toast.success('已回滚到指定版本')
    },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '版本回滚失败')) },
  })

  // 语法校验 — 调用 POST /api/files/validate?path=...
  const validateMutation = useMutation({
    mutationFn: ({ path, content }: { path: string; content: string }) =>
      apiPost<{ valid: boolean; errors?: Array<{ line?: number; column?: number; message: string }> }>(
        '/api/files/validate?path=' + encodeURIComponent(path),
        { content },
        true,
      ),
    onSuccess: (data, variables) => {
      const tab = useEditorStore.getState().tabs.find((item) => item.path === variables.path)
      if (data.valid) {
        if (tab) {
          setValidationMarkers((prev) => ({ ...prev, [tab.id]: [] }))
        }
        toast.success('配置语法校验通过')
      } else {
        const lineErrs: EditorMarker[] = []
        const globalErrs: string[] = []
        for (const e of data.errors ?? []) {
          if (e.line && e.line > 0) {
            lineErrs.push({ line: e.line, column: e.column, message: e.message })
          } else {
            globalErrs.push(e.message)
          }
        }
        if (tab) {
          setValidationMarkers((prev) => ({ ...prev, [tab.id]: lineErrs }))
        }
        const errDetails = data.errors?.map((e) => (e.line ? `第 ${e.line} 行: ${e.message}` : e.message)).join('；')
        toast.error(`语法校验未通过：${errDetails || globalErrs.join('；') || '格式错误'}`, { duration: 6000 })
      }
    },
    onError: (err: unknown) => { toast.error(getErrorMessage(err, '语法校验失败')) },
  })

  // E-03-002: 关闭 dirty 标签时弹出确认提示（非阻塞 toast 浮窗，不用全屏 modal）
  const handleCloseTab = useCallback(
    (tab: EditorTab) => {
      const cleanupAndClose = () => {
        setValidationMarkers((prev) => {
          if (!(tab.id in prev)) return prev
          const next = { ...prev }
          delete next[tab.id]
          return next
        })
        closeTab(tab.id)
      }
      if (tab.isDirty) {
        toast.warning(`"${tab.name}" 有未保存的修改`, {
          action: {
            label: '仍要关闭',
            onClick: cleanupAndClose,
          },
          duration: 6000,
        })
        return
      }
      cleanupAndClose()
    },
    [closeTab],
  )

  // 切换标签时关闭版本面板，避免跨文件混淆
  const handleSwitchTab = useCallback(
    (tabId: string) => {
      setActiveTab(tabId)
      setShowVersions(false)
    },
    [setActiveTab],
  )

  // 关闭菜单点击外部关闭
  useEffect(() => {
    if (!contextMenu) return
    const handler = () => setContextMenu(null)
    window.addEventListener('click', handler)
    return () => window.removeEventListener('click', handler)
  }, [contextMenu])

  // 批量关闭时检查 dirty 标签
  const handleBatchClose = useCallback(
    (action: 'close' | 'closeOthers' | 'closeAll' | 'closeRight', tab: EditorTab) => {
      let dirtyTabs: EditorTab[] = []
      switch (action) {
        case 'close':
          handleCloseTab(tab)
          return
        case 'closeOthers':
          dirtyTabs = tabs.filter((t) => t.id !== tab.id && t.isDirty)
          break
        case 'closeAll':
          dirtyTabs = tabs.filter((t) => t.isDirty)
          break
        case 'closeRight':
          const idx = tabs.findIndex((t) => t.id === tab.id)
          dirtyTabs = tabs.slice(idx + 1).filter((t) => t.isDirty)
          break
      }
      const performBatchClose = () => {
        const idx = tabs.findIndex((t) => t.id === tab.id)
        const closingIds =
          action === 'closeOthers'
            ? tabs.filter((t) => t.id !== tab.id).map((t) => t.id)
            : action === 'closeAll'
              ? tabs.map((t) => t.id)
              : tabs.slice(idx + 1).map((t) => t.id)
        setValidationMarkers((prev) => {
          const next = { ...prev }
          for (const id of closingIds) delete next[id]
          return next
        })
        switch (action) {
          case 'closeOthers': closeOtherTabs(tab.id); break
          case 'closeAll': closeAllTabs(); break
          case 'closeRight': closeTabsToRight(tab.id); break
        }
      }
      if (dirtyTabs.length > 0) {
        toast.warning(`${dirtyTabs.length} 个标签有未保存的修改`, {
          action: {
            label: '仍要关闭',
            onClick: performBatchClose,
          },
          duration: 6000,
        })
        return
      }
      performBatchClose()
    },
    [tabs, closeOtherTabs, closeAllTabs, closeTabsToRight, handleCloseTab],
  )

  if (tabs.length === 0) {
    return (
      <div className="flex h-full items-center justify-center text-[var(--color-text-tertiary)]">
        <p className="text-sm">打开文件以开始编辑</p>
      </div>
    )
  }

  return (
    <div className="flex h-full flex-col">
      {/* 标签栏 + 工具按钮 */}
      <div className="flex shrink-0 items-stretch border-b border-[var(--color-border-primary)] bg-[var(--color-bg-secondary)]">
        {/* 标签列表 */}
        <div className="flex flex-1 overflow-x-auto">
          {tabs.map((tab) => (
            <div
              key={tab.id}
              onContextMenu={(e) => {
                e.preventDefault()
                setContextMenu({ x: e.clientX, y: e.clientY, tab })
              }}
              title={tab.path || tab.name}
              className={`group flex shrink-0 items-center border-r border-[var(--color-border-primary)] text-xs transition-colors ${
                tab.id === activeTabId
                  ? 'bg-[var(--color-bg-primary)] text-[var(--color-text-primary)]'
                  : 'text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)] hover:bg-[var(--color-surface-secondary)]'
              }`}
            >
              <button
                type="button"
                onClick={() => handleSwitchTab(tab.id)}
                className="flex items-center gap-1.5 py-1.5 pl-3 pr-1"
              >
                <FileText className="h-3 w-3 shrink-0" />
                <span className="max-w-[120px] truncate">{tab.name}</span>
                {tab.isDirty && <span className="h-1.5 w-1.5 rounded-full bg-[var(--color-brand-primary)]" />}
              </button>
              <button
                type="button"
                aria-label={`关闭 ${tab.name}`}
                onClick={() => handleCloseTab(tab)}
                className="mr-1.5 rounded p-0.5 opacity-0 hover:bg-[var(--color-surface-hover)] group-hover:opacity-100 focus:opacity-100 transition-opacity"
              >
                <X className="h-3 w-3" />
              </button>
            </div>
          ))}
        </div>
        {/* 版本历史按钮（基于当前激活标签） */}
        {activeTab && (
          <>
            <button
              onClick={() => validateMutation.mutate({ path: activeTab.path, content: activeTab.content })}
              disabled={validateMutation.isPending || !isActiveTabLoaded}
              className="flex shrink-0 items-center gap-1 border-l border-[var(--color-border-primary)] px-3 py-1.5 text-xs text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)] hover:bg-[var(--color-surface-secondary)] transition-colors disabled:opacity-50"
              title="校验当前文件语法"
            >
              {validateMutation.isPending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <CheckSquare className="h-3.5 w-3.5" />}
              <span>校验</span>
            </button>
            <button
              onClick={() => setShowVersions((prev) => !prev)}
              className={`flex shrink-0 items-center gap-1 border-l border-[var(--color-border-primary)] px-3 py-1.5 text-xs transition-colors ${
                showVersions
                  ? 'bg-[var(--color-surface-hover)] text-[var(--color-brand-primary)]'
                  : 'text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)] hover:bg-[var(--color-surface-secondary)]'
              }`}
              title={t.files.versions}
            >
              <History className="h-3.5 w-3.5" />
              <span>{t.files.versions}</span>
            </button>
          </>
        )}
        {/* E-04-001: 标签数量指示器，接近上限时高亮提示 */}
        <span
          className={`flex shrink-0 items-center border-l border-[var(--color-border-primary)] px-3 py-1.5 text-xs tabular-nums ${
            tabs.length >= 8
              ? 'text-[var(--color-text-error)] font-medium'
              : tabs.length >= 6
                ? 'text-[var(--color-accent-warning)]'
                : 'text-[var(--color-text-tertiary)]'
          }`}
          title={`标签页 ${tabs.length}/8`}
        >
          {tabs.length}/8
        </span>
      </div>

      {/* 编辑器区域 */}
      {activeTab && (
        <div className="flex-1 overflow-hidden">
          {!isActiveTabLoaded ? (
            <div className="flex h-full flex-col items-center justify-center gap-2 text-xs text-[var(--color-text-tertiary)]">
              {activeTabLoadError ? (
                <>
                  <p className="text-[var(--color-text-error)]">{activeTabLoadError}</p>
                  <Button
                    variant="default"
                    size="sm"
                    onClick={() => {
                      setLoadErrors((prev) => {
                        const next = { ...prev }
                        delete next[activeTab.id]
                        return next
                      })
                      setLoadingTabId(activeTab.id)
                      apiGet<{ path: string; content: string }>('/api/files', { path: activeTab.path }, true)
                        .then((res) => setTabLoadedContent(activeTab.id, res.content))
                        .catch((err: unknown) => {
                          setLoadErrors((prev) => ({
                            ...prev,
                            [activeTab.id]: getErrorMessage(err, `加载文件失败：${activeTab.path}`),
                          }))
                        })
                        .finally(() => {
                          setLoadingTabId((prev) => (prev === activeTab.id ? null : prev))
                        })
                    }}
                  >
                    重试加载
                  </Button>
                </>
              ) : (
                <div className="flex items-center gap-2">
                  <Loader2 className="h-4 w-4 animate-spin" />
                  <span>{loadingTabId === activeTab.id ? `正在加载 ${activeTab.name}...` : '等待加载...'}</span>
                </div>
              )}
            </div>
          ) : (
            <MonacoEditor
              value={activeTab.content}
              onChange={(value) => {
                updateTabContent(activeTab.id, value)
                if (validationMarkers[activeTab.id]?.length) {
                  setValidationMarkers((prev) => ({ ...prev, [activeTab.id]: [] }))
                }
              }}
              onSave={(value) => handleSave(activeTab.id, value)}
              filename={activeTab.path}
              markers={validationMarkers[activeTab.id]}
            />
          )}
        </div>
      )}

      {/* REQ-2.3.1: 版本历史面板（底部展开） */}
      {showVersions && activeTab && (
        <div className="shrink-0 border-t border-[var(--color-border-primary)] max-h-60 overflow-auto bg-[var(--color-bg-primary)]">
          <div className="p-3 space-y-2">
            <div className="flex items-center justify-between gap-2">
              <h4 className="text-sm font-medium text-[var(--color-text-primary)]">{t.files.versionHistory}</h4>
              <Button
                variant="default"
                size="sm"
                onClick={() => snapshotMutation.mutate(activeTab.path)}
                disabled={snapshotMutation.isPending || activeTab.isDirty}
                title={activeTab.isDirty ? '请先保存当前修改再创建快照' : '创建当前文件快照'}
              >
                创建快照
              </Button>
            </div>
            {versionsLoading ? (
              <p className="text-xs text-[var(--color-text-tertiary)]">{t.common.loading}</p>
            ) : versionsError ? (
              <div className="flex items-center justify-between rounded border border-[var(--color-border-error)] bg-[var(--color-surface-error)] px-2.5 py-1.5 text-xs text-[var(--color-text-error)]">
                <span>加载历史版本失败</span>
                <Button size="sm" variant="default" disabled={versionsFetching} onClick={() => refetchVersions()}>重试</Button>
              </div>
            ) : versions && versions.length > 0 ? (
              versions.map((v) => (
                <div
                  key={v.version}
                  className="flex items-center justify-between rounded border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] p-2 text-xs"
                >
                  <div className="min-w-0">
                    <span className="font-medium text-[var(--color-text-primary)]">v{v.version}</span>
                    <span className="ml-2 text-[var(--color-text-tertiary)]">
                      {v.timestamp ? new Date(v.timestamp).toLocaleString('zh-CN') : '-'}
                    </span>
                    <span className="ml-2 text-[var(--color-text-tertiary)]">{(v.size / 1024).toFixed(1)}KB</span>
                  </div>
                  <Button
                    variant="default"
                    size="sm"
                    onClick={() =>
                      setPendingRollback({
                        path: activeTab.path,
                        name: activeTab.name,
                        version: v.version,
                        isDirty: activeTab.isDirty,
                      })
                    }
                    disabled={rollbackMutation.isPending}
                  >
                    <RotateCcw className="h-3 w-3" />
                    {t.files.rollback}
                  </Button>
                </div>
              ))
            ) : (
              <p className="text-xs text-[var(--color-text-tertiary)]">{t.files.noVersions}</p>
            )}
          </div>
        </div>
      )}

      {/* Tab 右键菜单 */}
      {contextMenu && (
        <div
          className="fixed z-50 min-w-[130px] rounded-md border border-[var(--color-border-primary)] bg-[var(--color-surface-secondary)] py-1 shadow-lg"
          style={{ left: contextMenu.x, top: contextMenu.y }}
          onClick={(e) => e.stopPropagation()}
          onContextMenu={(e) => e.preventDefault()}
        >
          <button
            className="flex w-full items-center gap-2 px-3 py-1.5 text-xs text-[var(--color-text-primary)] hover:bg-[var(--color-surface-hover)]"
            onClick={() => {
              handleBatchClose('close', contextMenu.tab)
              setContextMenu(null)
            }}
          >
            <X className="h-3 w-3" />
            关闭
          </button>
          <button
            className="flex w-full items-center gap-2 px-3 py-1.5 text-xs text-[var(--color-text-primary)] hover:bg-[var(--color-surface-hover)]"
            onClick={() => {
              handleBatchClose('closeOthers', contextMenu.tab)
              setContextMenu(null)
            }}
          >
            关闭其他
          </button>
          <button
            className="flex w-full items-center gap-2 px-3 py-1.5 text-xs text-[var(--color-text-primary)] hover:bg-[var(--color-surface-hover)]"
            onClick={() => {
              handleBatchClose('closeRight', contextMenu.tab)
              setContextMenu(null)
            }}
          >
            关闭右侧
          </button>
          <div className="my-1 border-t border-[var(--color-border-primary)]" />
          <button
            className="flex w-full items-center gap-2 px-3 py-1.5 text-xs text-[var(--color-text-error)] hover:bg-[var(--color-surface-error)]"
            onClick={() => {
              handleBatchClose('closeAll', contextMenu.tab)
              setContextMenu(null)
            }}
          >
            关闭全部
          </button>
        </div>
      )}

      {/* 版本回滚二次确认弹窗（快照锁定 path/version，避免切标签误操作） */}
      <Dialog
        open={!!pendingRollback}
        onOpenChange={(open) => {
          if (!open && !rollbackMutation.isPending) setPendingRollback(null)
        }}
      >
        <DialogContent showClose={!rollbackMutation.isPending}>
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2">
              <AlertTriangle className="h-4 w-4 shrink-0 text-[var(--color-text-error)]" />
              确认回滚版本
            </DialogTitle>
            <DialogDescription>
              {pendingRollback?.isDirty
                ? `当前文件有未保存的修改，确认回滚到版本 ${pendingRollback.version} 并覆盖当前内容？`
                : `确认将 ${pendingRollback?.name} 回滚到版本 ${pendingRollback?.version}？`}
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button
              variant="default"
              size="sm"
              onClick={() => setPendingRollback(null)}
              disabled={rollbackMutation.isPending}
            >
              {t.common.cancel}
            </Button>
            <Button
              variant="danger"
              size="sm"
              disabled={rollbackMutation.isPending}
              onClick={() => {
                if (!pendingRollback) return
                const { path, version } = pendingRollback
                setPendingRollback(null)
                rollbackMutation.mutate({ path, version })
              }}
            >
              <RotateCcw className="h-3.5 w-3.5" />
              确认回滚
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
