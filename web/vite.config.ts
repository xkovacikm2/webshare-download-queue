import { defineConfig } from 'vitest/config';

export default defineConfig({
  server: { proxy: { '/api': 'http://localhost:8080' } },
  build: { outDir: '../server/internal/webui/dist', emptyOutDir: true },
  test: { environment: 'happy-dom', include: ['test/**/*.test.ts'] },
});
