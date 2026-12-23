// REQ-U-015: 编辑器标签状态管理
// 多标签持久化到localStorage、最多8个标签（REQ-2.9.9）

import { create } from 'zustand'
import { toast } from '@/components/ui/Toast'

const EDITOR_TABS_KEY = 'supd_editor_tabs'
const EDITOR_ACTIVE_KEY = 'supd_editor_active'
const MAX_TABS = 8

export interface EditorTab {
  id: string
  name: string
  path: string
  content: string
  isDirty: boolean
  /** 标记内容是否已从后端加载；从 localStorage 恢复的标签初始为 false，防止误存空串覆盖文件（E-04-03）。 */
  loaded?: boolean
}

interface EditorState {
  tabs: EditorTab[]
  activeTabId: string | null

  openTab: (tab: Omit<EditorTab, 'isDirty'> & { isDirty?: boolean }) => void
  closeTab: (id: string) => void
  closeOtherTabs: (id: string) => void
  closeAllTabs: () => void
  closeTabsToRight: (id: string) => void
  setActiveTab: (id: string) => void
  updateTabContent: (id: string, content: string) => void
  setTabLoadedContent: (id: string, content: string) => void
  markTabSaved: (id: string) => void
  renameTabsByPathPrefix: (oldPrefix: string, newPrefix: string) => void
  closeTabsByPathPrefix: (prefix: string) => void
}

// E-04-03 修复：仅持久化标签元信息 { id, name, path }，不持久化完整 content/isDirty（遵守 §2.11.6 不做草稿持久化）
function loadTabs(): EditorTab[] {
  try {
    const stored = localStorage.getItem(EDITOR_TABS_KEY)
    if (stored) {
      const parsed = JSON.parse(stored) as Array<{ id: string; name: string; path: string }>
      return parsed.slice(0, MAX_TABS).map((t) => ({
        id: t.id,
        name: t.name,
        path: t.path,
        content: '',
        isDirty: false,
        loaded: false,
      }))
    }
  } catch {
    // localStorage不可用
  }
  return []
}

function saveTabs(tabs: EditorTab[]) {
  try {
    const meta = tabs.slice(0, MAX_TABS).map((t) => ({ id: t.id, name: t.name, path: t.path }))
    localStorage.setItem(EDITOR_TABS_KEY, JSON.stringify(meta))
  } catch {
    // localStorage不可用时静默失败
  }
}

function loadActiveTabId(): string | null {
  try {
    return localStorage.getItem(EDITOR_ACTIVE_KEY)
  } catch {
    return null
  }
}

function saveActiveTabId(id: string | null) {
  try {
    if (id) {
      localStorage.setItem(EDITOR_ACTIVE_KEY, id)
    } else {
      localStorage.removeItem(EDITOR_ACTIVE_KEY)
    }
  } catch {
    // 静默失败
  }
}

export const useEditorStore = create<EditorState>((set, get) => {
  const initialTabs = loadTabs()
  const initialActiveId = loadActiveTabId()

  return {
    tabs: initialTabs,
    activeTabId: initialActiveId && initialTabs.find((t) => t.id === initialActiveId)
      ? initialActiveId
      : initialTabs[0]?.id ?? null,

    openTab: (tab) => {
      const { tabs } = get()
      const existing = tabs.find((t) => t.id === tab.id)
      if (existing) {
        // 已存在，切换到该标签
        set({ activeTabId: tab.id })
        saveActiveTabId(tab.id)
        return
      }
      // 新增标签
      let newTabs = [...tabs]
      if (newTabs.length >= MAX_TABS) {
        // E-04-001: 达到上限时明确提示用户，不静默淘汰已有标签
        toast.warning(`标签页已达上限 ${MAX_TABS} 个，请先关闭部分标签`)
        return
      }
      newTabs.push({ ...tab, isDirty: tab.isDirty ?? false, loaded: tab.loaded ?? true })
      set({ tabs: newTabs, activeTabId: tab.id })
      saveTabs(newTabs)
      saveActiveTabId(tab.id)
    },

    closeTab: (id) => {
      const { tabs, activeTabId } = get()
      const newTabs = tabs.filter((t) => t.id !== id)
      let newActiveId = activeTabId
      if (activeTabId === id) {
        // 关闭的是当前标签，切换到相邻标签
        const closedIdx = tabs.findIndex((t) => t.id === id)
        if (newTabs.length > 0) {
          newActiveId = newTabs[Math.min(closedIdx, newTabs.length - 1)]?.id ?? null
        } else {
          newActiveId = null
        }
      }
      set({ tabs: newTabs, activeTabId: newActiveId })
      saveTabs(newTabs)
      saveActiveTabId(newActiveId)
    },

    setActiveTab: (id) => {
      set({ activeTabId: id })
      saveActiveTabId(id)
    },

    closeOtherTabs: (id) => {
      const { tabs } = get()
      const newTabs = tabs.filter((t) => t.id === id)
      set({ tabs: newTabs, activeTabId: id })
      saveTabs(newTabs)
      saveActiveTabId(id)
    },

    closeAllTabs: () => {
      set({ tabs: [], activeTabId: null })
      saveTabs([])
      saveActiveTabId(null)
    },

    closeTabsToRight: (id) => {
      const { tabs, activeTabId } = get()
      const idx = tabs.findIndex((t) => t.id === id)
      if (idx < 0) return
      const newTabs = tabs.slice(0, idx + 1)
      let newActiveId = activeTabId
      if (activeTabId && !newTabs.find((t) => t.id === activeTabId)) {
        newActiveId = id
      }
      set({ tabs: newTabs, activeTabId: newActiveId })
      saveTabs(newTabs)
      saveActiveTabId(newActiveId)
    },

    updateTabContent: (id, content) => {
      const { tabs } = get()
      const newTabs = tabs.map((t) =>
        t.id === id ? { ...t, content, isDirty: true, loaded: true } : t,
      )
      set({ tabs: newTabs })
    },

    setTabLoadedContent: (id, content) => {
      const { tabs } = get()
      const newTabs = tabs.map((t) =>
        t.id === id && !t.isDirty ? { ...t, content, isDirty: false, loaded: true } : t,
      )
      set({ tabs: newTabs })
    },

    markTabSaved: (id) => {
      const { tabs } = get()
      const newTabs = tabs.map((t) =>
        t.id === id ? { ...t, isDirty: false } : t,
      )
      set({ tabs: newTabs })
    },

    // E-03-05 修复：重命名/删除文件时同步更新已打开标签
    renameTabsByPathPrefix: (oldPrefix, newPrefix) => {
      const { tabs, activeTabId } = get()
      let nextActive = activeTabId
      const newTabs = tabs.map((t) => {
        if (t.path === oldPrefix || t.path.startsWith(oldPrefix + '/')) {
          const updatedPath = newPrefix + t.path.slice(oldPrefix.length)
          const updatedName = updatedPath.split('/').pop() || t.name
          const updatedId = updatedPath
          if (activeTabId === t.id) nextActive = updatedId
          return { ...t, id: updatedId, path: updatedPath, name: updatedName }
        }
        return t
      })
      set({ tabs: newTabs, activeTabId: nextActive })
      saveTabs(newTabs)
      saveActiveTabId(nextActive)
    },

    closeTabsByPathPrefix: (prefix) => {
      const { tabs, activeTabId } = get()
      const newTabs = tabs.filter((t) => !(t.path === prefix || t.path.startsWith(prefix + '/')))
      const nextActive =
        activeTabId && newTabs.some((t) => t.id === activeTabId)
          ? activeTabId
          : newTabs[0]?.id ?? null
      set({ tabs: newTabs, activeTabId: nextActive })
      saveTabs(newTabs)
      saveActiveTabId(nextActive)
    },
  }
})

// R-04-EX-1 / R-04-EX-001 修复：监听跨页签 storage 事件时按 tab id 合并，绝不覆盖本页签 isDirty 缓冲区
if (typeof window !== 'undefined') {
  window.addEventListener('storage', (e) => {
    if (e.key === EDITOR_TABS_KEY) {
      const remoteTabs = loadTabs()
      const localState = useEditorStore.getState()
      const localById = new Map(localState.tabs.map((t) => [t.id, t]))
      const merged: EditorTab[] = []
      for (const rt of remoteTabs) {
        const lt = localById.get(rt.id)
        merged.push(lt ? lt : rt)
      }
      // 保留本页签尚未保存的脏标签，防止跨页签关闭/切换丢失数据
      for (const lt of localState.tabs) {
        if (lt.isDirty && !merged.some((t) => t.id === lt.id)) {
          merged.push(lt)
        }
      }
      const nextActive =
        localState.activeTabId && merged.some((t) => t.id === localState.activeTabId)
          ? localState.activeTabId
          : merged[0]?.id ?? null
      useEditorStore.setState({ tabs: merged.slice(0, MAX_TABS), activeTabId: nextActive })
    } else if (e.key === EDITOR_ACTIVE_KEY) {
      const nextActive = e.newValue
      const tabs = useEditorStore.getState().tabs
      if (nextActive && tabs.some((t) => t.id === nextActive)) {
        useEditorStore.setState({ activeTabId: nextActive })
      }
    }
  })
}
