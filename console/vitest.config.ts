import { configDefaults, defineConfig } from 'vitest/config';
import react from '@vitejs/plugin-react';

export default defineConfig({
  plugins: [react()],
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: './src/test-setup.ts',
    // e2e/ holds the Playwright projects, which run in a browser against a live stack.
    exclude: [...configDefaults.exclude, 'e2e/**'],
  },
});
