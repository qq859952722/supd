import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import path from 'path'

// M-05-001 修复：通过 manualChunks 拆分 818KB 单 bundle
// 将 monaco-editor（约 600KB）与 react 生态拆分为独立 chunk，
// 首屏仅需加载 index + vendor，编辑器相关路由懒加载 monaco
export default defineConfig({
  plugins: [
    react(),
    tailwindcss(),
    // J-EX-001 修复：裁剪 Monaco 未使用的 ts/css/html 语言服务 Worker（~8.7MB），显著缩小 Go 单二进制嵌入体积
    {
      name: 'prune-unused-monaco-workers',
      generateBundle(_, bundle) {
        for (const fileName of Object.keys(bundle)) {
          if (/(?:^|\/)(?:ts|css|html)\.worker-[^/]+\.js$/.test(fileName)) {
            delete bundle[fileName]
          }
        }
      },
    },
  ],
  resolve: {
    alias: {
      '@': path.resolve(__dirname, './src'),
    },
  },
  server: {
    proxy: {
      '/api': {
        target: 'http://localhost:7979',
        changeOrigin: true,
      },
    },
  },
  build: {
    rollupOptions: {
      output: {
        manualChunks: {
          // Monaco Editor 体积大（~600KB），独立成 chunk，仅在编辑器路由加载
          monaco: [
            'monaco-editor',
            '@monaco-editor/react',
            'monaco-yaml',
          ],
          // React 生态独立成 vendor chunk，长期缓存
          vendor: [
            'react',
            'react-dom',
            'react-router',
            '@tanstack/react-query',
            'zustand',
            'zod',
          ],
          // 图标库单独拆分，消除 index 主包 >600KB 警告
          icons: [
            'lucide-react',
          ],
        },
      },
    },
    // 调高警告阈值，避免拆分后子 chunk 仍频繁报警
    chunkSizeWarningLimit: 600,
  },
})
