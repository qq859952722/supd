// @vitest-environment jsdom
import { describe, it, expect, afterEach } from 'vitest'
import { render, screen, fireEvent, cleanup } from '@testing-library/react'
import { useState } from 'react'
import {
  ConcurrencySelect,
  parseConcurrency,
  validateConcurrency,
} from '@/components/common/ConcurrencySelect'

function ControlledHarness({ initialValue }: { initialValue: string }) {
  const [value, setValue] = useState(initialValue)
  return (
    <div>
      <ConcurrencySelect value={value} onChange={setValue} />
      <output data-testid="current-value">{value}</output>
    </div>
  )
}

afterEach(() => {
  cleanup()
})

describe('ConcurrencySelect 与 validateConcurrency（E-03-01）', () => {
  it('validateConcurrency 与后端 1..3600 正整数规则严格对齐', () => {
    expect(validateConcurrency(undefined)).toBeNull()
    expect(validateConcurrency('')).toBeNull()
    expect(validateConcurrency('replace')).toBeNull()
    expect(validateConcurrency('serialize')).toBeNull()
    expect(validateConcurrency('parallel')).toBeNull()
    expect(validateConcurrency('debounce:1s')).toBeNull()
    expect(validateConcurrency('debounce:10s')).toBeNull()
    expect(validateConcurrency('debounce:3600s')).toBeNull()

    expect(validateConcurrency('debounce:Ns')).toContain('1–3600')
    expect(validateConcurrency('debounce:s')).toContain('1–3600')
    expect(validateConcurrency('debounce:0s')).toContain('1–3600')
    expect(validateConcurrency('debounce:-5s')).toContain('1–3600')
    expect(validateConcurrency('debounce:3601s')).toContain('1–3600')
    expect(validateConcurrency('debounce:1.5s')).toContain('1–3600')
    expect(validateConcurrency('debounce:10')).toContain('1–3600')
    expect(validateConcurrency('unknown_mode')).toContain('无效的并发策略')
  })

  it('parseConcurrency 不静默伪装非法 debounce 旧值为 5', () => {
    expect(parseConcurrency('debounce:10s')).toEqual({
      mode: 'debounce',
      rawSeconds: '10',
      validSeconds: 10,
    })
    expect(parseConcurrency('debounce:Ns')).toEqual({
      mode: 'debounce',
      rawSeconds: 'N',
      validSeconds: null,
    })
    expect(parseConcurrency('debounce:0s')).toEqual({
      mode: 'debounce',
      rawSeconds: '0',
      validSeconds: null,
    })
  })

  it('支持 4 种策略切换，并在切换 replace 后切回 debounce 恢复上次合法秒数', () => {
    render(<ControlledHarness initialValue="debounce:10s" />)

    const secondsInput = screen.getByLabelText('防抖秒数') as HTMLInputElement
    expect(secondsInput.value).toBe('10')

    // 修改为 15 -> 输出 debounce:15s
    fireEvent.change(secondsInput, { target: { value: '15' } })
    expect(screen.getByTestId('current-value').textContent).toBe('debounce:15s')
    expect(screen.getByText(/实际值：debounce:15s/)).toBeTruthy()

    // 切换至 serialize
    fireEvent.click(screen.getByRole('button', { name: /并发策略/ }))
    fireEvent.click(screen.getByRole('option', { name: /serialize/ }))
    expect(screen.getByTestId('current-value').textContent).toBe('serialize')
    expect(screen.queryByLabelText('防抖秒数')).toBeNull()

    // 切换至 parallel
    fireEvent.click(screen.getByRole('button', { name: /并发策略/ }))
    fireEvent.click(screen.getByRole('option', { name: /parallel/ }))
    expect(screen.getByTestId('current-value').textContent).toBe('parallel')

    // 切换至 replace
    fireEvent.click(screen.getByRole('button', { name: /并发策略/ }))
    fireEvent.click(screen.getByRole('option', { name: /replace/ }))
    expect(screen.getByTestId('current-value').textContent).toBe('replace')

    // 切回 debounce，应恢复上次合法秒数 15
    fireEvent.click(screen.getByRole('button', { name: /并发策略/ }))
    fireEvent.click(screen.getByRole('option', { name: /debounce/ }))
    expect(screen.getByTestId('current-value').textContent).toBe('debounce:15s')
    expect((screen.getByLabelText('防抖秒数') as HTMLInputElement).value).toBe('15')
  })

  it('清空输入、0、负数、超上限、小数与非法旧值均展示行内错误且不静默回弹 5', () => {
    render(<ControlledHarness initialValue="debounce:Ns" />)

    // 初始非法旧值 debounce:Ns 立即暴露错误且不静默篡改为 debounce:5s
    expect(screen.getByTestId('current-value').textContent).toBe('debounce:Ns')
    expect(screen.getByText(/防抖秒数必须为 1–3600 之间的正整数/)).toBeTruthy()

    const secondsInput = screen.getByLabelText('防抖秒数') as HTMLInputElement
    // 先切到合法值 10，再依次验证清空与各类非法值均不回弹 5
    fireEvent.change(secondsInput, { target: { value: '10' } })
    expect(screen.getByTestId('current-value').textContent).toBe('debounce:10s')

    for (const bad of ['', '0', '-5', '3601', '1.5']) {
      fireEvent.change(secondsInput, { target: { value: bad } })
      expect(screen.getByTestId('current-value').textContent).toBe(`debounce:${bad}s`)
      expect(screen.getByTestId('current-value').textContent).not.toBe('debounce:5s')
      expect(screen.getByText(/防抖秒数必须为 1–3600 之间的正整数/)).toBeTruthy()
    }
  })
})
