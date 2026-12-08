import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import { fileURLToPath, URL } from 'node:url'
import { writeFileSync } from 'node:fs'

// Output is embedded into the Go binary via internal/ui. The build output is
// not committed: dist must still exist for `go:embed all:dist` to compile on a
// fresh clone, so a tracked .gitkeep is the only file in it. emptyOutDir wipes
// that file on every build, so it is written back at the end.
const distDir = fileURLToPath(new URL('../internal/ui/dist', import.meta.url))

function keepDistPlaceholder() {
  return {
    name: 'keep-dist-placeholder',
    closeBundle() {
      writeFileSync(`${distDir}/.gitkeep`, '')
    },
  }
}

export default defineConfig({
  base: '/',
  plugins: [react(), tailwindcss(), keepDistPlaceholder()],
  resolve: {
    alias: {
      // Single canonical path for '@/': without this, '@/hooks/auth' and
      // './hooks/auth' can load as two modules with two React contexts.
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  build: {
    outDir: '../internal/ui/dist',
    emptyOutDir: true,
    chunkSizeWarningLimit: 1200,
    rollupOptions: {
      output: {
        // Vite 8 (rolldown) only accepts a function here.
        manualChunks(id: string) {
          if (id.includes('node_modules/echarts') || id.includes('node_modules/zrender')) return 'charts'
          if (id.includes('node_modules/react')) return 'react'
          return undefined
        },
      },
    },
  },
  server: {
    proxy: {
      '/api': 'http://127.0.0.1:4327',
      '/v1': 'http://127.0.0.1:4327',
    },
  },
})
