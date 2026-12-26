import { defineConfig } from 'vitest/config'
import react from '@vitejs/plugin-react'
import path from 'path'

// L-04-001: 前端测试框架（Vitest）：默认 environment=node 保持纯逻辑单测零开销，
// 交互组件测试文件（*.test.tsx）通过文件顶部的 `// @vitest-environment jsdom` 按需启用 jsdom。
export default defineConfig({
  plugins: [react()],
  resolve: {
    alias: {
      '@': path.resolve(__dirname, './src'),
    },
  },
  test: {
    environment: 'node',
    include: ['src/**/*.test.{ts,tsx}'],
    // api-client 等模块含 token/toast 副作用，单测以纯逻辑为主，禁止输出噪声
    silent: false,
    coverage: {
      provider: 'v8',
      // L-04-001: 仅统计被纳入单测的纯逻辑 util，避免拉低整体未被测 UI 比例
      include: ['src/lib/**/*.ts'],
      exclude: ['src/lib/**/*.test.ts'],
      reporter: ['text', 'text-summary', 'html', 'json'],
    },
  },
})
