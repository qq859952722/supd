import { useEffect, useRef } from 'react'

type EscapeEntry = {
  id: number
  invoke: () => void
}

let nextEscapeId = 1
const escapeStack: EscapeEntry[] = []

function handleGlobalEscape(e: KeyboardEvent) {
  if (e.key !== 'Escape' || escapeStack.length === 0) return
  const top = escapeStack[escapeStack.length - 1]
  top?.invoke()
}

/**
 * 在启用状态下注册 Escape 键回调（按挂载顺序入栈，仅最顶层响应）。
 * 使用单一全局监听，避免多个弹窗/抽屉同时开启时一次 Escape 全部关闭。
 */
export function useEscapeKey(enabled: boolean, onClose: () => void) {
  const onCloseRef = useRef(onClose)
  onCloseRef.current = onClose

  useEffect(() => {
    if (!enabled) return
    const id = nextEscapeId++
    escapeStack.push({ id, invoke: () => onCloseRef.current() })
    if (escapeStack.length === 1) {
      document.addEventListener('keydown', handleGlobalEscape)
    }
    return () => {
      const idx = escapeStack.findIndex((entry) => entry.id === id)
      if (idx !== -1) {
        escapeStack.splice(idx, 1)
      }
      if (escapeStack.length === 0) {
        document.removeEventListener('keydown', handleGlobalEscape)
      }
    }
  }, [enabled])
}
