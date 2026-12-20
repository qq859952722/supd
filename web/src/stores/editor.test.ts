// @vitest-environment jsdom
import { describe, it, expect, beforeEach, vi } from 'vitest'

vi.mock('@/components/ui/Toast', () => ({
  toast: {
    warning: vi.fn(),
    error: vi.fn(),
    success: vi.fn(),
    info: vi.fn(),
  },
}))

import { useEditorStore } from './editor'
import { toast } from '@/components/ui/Toast'

describe('useEditorStore (L-02-1: 8-tab limit)', () => {
  beforeEach(() => {
    useEditorStore.getState().closeAllTabs()
    vi.clearAllMocks()
  })

  it('rejects opening a 9th tab and warns user', () => {
    const store = useEditorStore.getState()
    for (let i = 1; i <= 8; i++) {
      store.openTab({
        id: `file-${i}`,
        name: `file-${i}.yaml`,
        path: `services/s/file-${i}.yaml`,
        content: `v: ${i}`,
      })
    }
    expect(useEditorStore.getState().tabs).toHaveLength(8)

    // 第 9 个标签应被拒绝并触发 warning
    store.openTab({
      id: 'file-9',
      name: 'file-9.yaml',
      path: 'services/s/file-9.yaml',
      content: 'v: 9',
    })
    expect(useEditorStore.getState().tabs).toHaveLength(8)
    expect(useEditorStore.getState().tabs.some((t) => t.id === 'file-9')).toBe(false)
    expect(toast.warning).toHaveBeenCalledTimes(1)
  })
})
