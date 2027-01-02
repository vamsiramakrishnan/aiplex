import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import path from 'path'

export default defineConfig({
  plugins: [react()],
  // Not dist/: that holds a tracked placeholder the Go embed falls back to.
  build: { outDir: 'built' },
  resolve: {
    alias: {
      '@': path.resolve(__dirname, './src'),
    },
  },
  server: {
    proxy: {
      '/api': 'http://localhost:8080',
      '/auth': 'http://localhost:8080',
      '/join': 'http://localhost:8080',
      '/events': 'http://localhost:8080',
    },
  },
})
