/// <reference types="vitest/config" />
import react from '@vitejs/plugin-react';
import { defineConfig } from 'vite';

export default defineConfig({
  plugins: [react()],
  server: {
    host: '127.0.0.1',
    port: 3000,
    strictPort: true,
    // The React app calls /api on its own origin; in development, forward those calls to the Go backend.
    proxy: { '/api': process.env.WORKBENCH_URL ?? 'http://127.0.0.1:3100' },
  },
  test: {
    include: ['tests/**/*.test.{ts,tsx}'],
    testTimeout: 10_000,
  },
});
