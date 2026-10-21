import react from '@vitejs/plugin-react'
import { defineConfig } from 'vitest/config'

export default defineConfig({
  plugins: [react()],
  server: {
    port: 5173,
    strictPort: true,
    proxy: {
      '/api': { target: 'http://127.0.0.1:7878', changeOrigin: true, ws: true },
    },
  },
  build: { assetsInlineLimit: 0 },
  test: {
    environment: 'jsdom',
    setupFiles: ['src/test/setup.ts'],
    // Vitest blanks every stylesheet import; the stylesheet text itself is what styles.test.ts and
    // dist.test.ts assert on, so a ?raw import must keep its content.
    css: { include: [/\.css\?raw$/] },
  },
})
