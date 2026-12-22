// @vitest-environment jsdom
import { describe, it, expect, vi } from 'vitest'
import { renderHook } from '@testing-library/react'
import { useEscapeKey } from './useEscapeKey'

function pressKey(key: string) {
  document.dispatchEvent(new KeyboardEvent('keydown', { key }))
}

describe('useEscapeKey', () => {
  it('calls onClose on Escape when enabled and ignores other keys', () => {
    const onClose = vi.fn()
    renderHook(() => useEscapeKey(true, onClose))

    pressKey('Enter')
    expect(onClose).not.toHaveBeenCalled()

    pressKey('Escape')
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('does not call onClose when disabled', () => {
    const onClose = vi.fn()
    renderHook(() => useEscapeKey(false, onClose))

    pressKey('Escape')
    expect(onClose).not.toHaveBeenCalled()
  })

  it('cleans up listener on unmount and when toggled off', () => {
    const onClose = vi.fn()
    const { rerender, unmount } = renderHook(
      ({ enabled }) => useEscapeKey(enabled, onClose),
      { initialProps: { enabled: true } },
    )

    rerender({ enabled: false })
    pressKey('Escape')
    expect(onClose).not.toHaveBeenCalled()

    rerender({ enabled: true })
    unmount()
    pressKey('Escape')
    expect(onClose).not.toHaveBeenCalled()
  })

  it('invokes only the top-most stacked handler per Escape press', () => {
    const bottomClose = vi.fn()
    const topClose = vi.fn()

    const bottom = renderHook(() => useEscapeKey(true, bottomClose))
    const top = renderHook(() => useEscapeKey(true, topClose))

    pressKey('Escape')
    expect(topClose).toHaveBeenCalledTimes(1)
    expect(bottomClose).not.toHaveBeenCalled()

    top.unmount()
    pressKey('Escape')
    expect(bottomClose).toHaveBeenCalledTimes(1)

    bottom.unmount()
  })

  it('always invokes the latest onClose callback without reordering stack', () => {
    const first = vi.fn()
    const updated = vi.fn()
    const top = vi.fn()

    const bottomHook = renderHook(
      ({ cb }) => useEscapeKey(true, cb),
      { initialProps: { cb: first } },
    )
    const topHook = renderHook(() => useEscapeKey(true, top))

    bottomHook.rerender({ cb: updated })
    pressKey('Escape')
    expect(top).toHaveBeenCalledTimes(1)
    expect(first).not.toHaveBeenCalled()
    expect(updated).not.toHaveBeenCalled()

    topHook.unmount()
    pressKey('Escape')
    expect(updated).toHaveBeenCalledTimes(1)
    expect(first).not.toHaveBeenCalled()

    bottomHook.unmount()
  })
})
