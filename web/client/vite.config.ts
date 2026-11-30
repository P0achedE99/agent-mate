import { fileURLToPath, URL } from 'node:url'
import tailwindcss from '@tailwindcss/vite'
import vue from '@vitejs/plugin-vue'
import { defineConfig } from 'vitest/config'

export default defineConfig({
  plugins: [vue(), tailwindcss()],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  test: {
    environment: 'jsdom',
    globals: false,
    include: ['src/**/*.test.ts'],
    setupFiles: ['./src/test/setup.ts'],
    css: false,
  },
  server: {
    // 显式绑 IPv4 回环，保证 curl/代理等工具的可预期访问
    host: '127.0.0.1',
    port: 5173,
    proxy: {
      '/api': {
        target: 'http://127.0.0.1:18090',
        changeOrigin: true,
        // SSE 与流式响应必须逐块下发，关闭代理缓冲
        configure: (proxy) => {
          proxy.on('proxyRes', (proxyRes) => {
            proxyRes.headers['x-accel-buffering'] = 'no'
          })
        },
      },
    },
  },
  build: {
    outDir: 'dist',
    rollupOptions: {
      output: {
        manualChunks(id: string) {
          // vite 的 preload helper 是虚拟模块（\0vite/preload-helper.js，
          // 不含 node_modules）且被入口与所有懒加载块共用；不显式归属会被 rollup
          // 并进首个命中的共享块（实际落在了 shiki 块里），导致入口静态依赖 shiki。
          // 显式放进随入口加载的 vue 块
          if (id.includes('preload-helper')) return 'vue'
          if (!id.includes('node_modules')) return undefined
          // 兼容 pnpm 的 .pnpm 目录与 Windows 反斜杠，从路径末尾解析包名
          const rest = id.slice(id.lastIndexOf('node_modules') + 'node_modules'.length + 1)
          const parts = rest.replace(/\\/g, '/').split('/')
          const pkg = parts[0].startsWith('@') ? `${parts[0]}/${parts[1]}` : parts[0]
          if (
            ['vue', '@vue', 'vue-demi', '@vueuse', 'vue-i18n', 'motion-v', 'reka-ui'].includes(pkg)
          ) {
            return 'vue'
          }
          if (
            ['vue-router', 'pinia', '@tanstack/vue-query', '@tanstack/vue-virtual'].includes(pkg)
          ) {
            return 'router-state'
          }
          if (['markdown-it', 'dompurify', 'katex'].includes(pkg)) return 'markdown'
          // shiki 体积大且只在出现代码块时才需要：独立成懒加载块
          if (['shiki', '@shikijs'].includes(pkg)) return 'shiki'
          if (['echarts', 'vue-echarts', 'zrender'].includes(pkg)) return 'echarts'
          // 其余依赖跟随引用方打包：mermaid 等只在动态 import 时才拉取，
          // 不落进共享 vendor 块（避免懒加载被超大块击穿）
          return undefined
        },
      },
    },
  },
})
