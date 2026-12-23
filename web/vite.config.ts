import { mkdirSync, writeFileSync } from 'node:fs'
import path from 'node:path'
import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import type { Plugin } from 'vite'
import { defineConfig } from 'vitest/config'

// Vite empties dist/ on every build, which would delete the tracked .gitkeep
// that lets `go build` work before the frontend has been built.
function keepGitkeep(): Plugin {
  return {
    name: 'keep-gitkeep',
    apply: 'build',
    closeBundle() {
      mkdirSync('dist', { recursive: true })
      writeFileSync(path.join('dist', '.gitkeep'), '')
    },
  }
}

const backend = 'http://127.0.0.1:8080'

// `npm run dev:mock` runs vite in mode "mock": the in-browser fake API is switched on
// at compile time, so ordinary dev and production builds never contain it.
export default defineConfig(({ mode }) => ({
  define: mode === 'mock' ? { 'import.meta.env.VITE_MOCK_API': JSON.stringify('1') } : {},
  plugins: [react(), tailwindcss(), keepGitkeep()],
  resolve: {
    alias: { '@': path.resolve(import.meta.dirname, 'src') },
  },
  server: {
    proxy: {
      '/api': backend,
      '/_auth': backend, // bundled Kratos, proxied by the backend
      '/img': backend,
      '/healthz': backend,
    },
  },
  test: {
    environment: 'jsdom',
    setupFiles: './src/test/setup.ts',
    restoreMocks: true,
    testTimeout: 20_000, // whole flows in jsdom on a busy machine
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    rolldownOptions: {
      output: {
        // Stable vendor chunks keep each file small and cache well across releases.
        codeSplitting: {
          groups: [
            { name: 'react', test: /node_modules[\\/](react|react-dom|scheduler)[\\/]/, priority: 30 },
            { name: 'router', test: /node_modules[\\/]@tanstack[\\/](react-router|router-core|history|store)[\\/]/, priority: 20 },
            { name: 'ui', test: /node_modules[\\/](radix-ui|@radix-ui|lucide-react|@floating-ui)[\\/]/, priority: 10 },
          ],
        },
      },
    },
  },
}))
