import { randomBytes } from 'node:crypto';
import { defineConfig } from '@playwright/test';

const port = process.env.E2E_PORT ?? '18308';
process.env.E2E_APP_PASSWORD ??= randomBytes(24).toString('hex');
process.env.E2E_SFTP_HOST = '127.0.0.1';
process.env.E2E_SFTP_PORT = String(Number(port) + 2);
process.env.E2E_SFTP_USERNAME = 'fixture';
process.env.E2E_SFTP_PASSWORD ??= randomBytes(24).toString('hex');
const baseURL = `http://127.0.0.1:${port}`;

export default defineConfig({
  testDir: './tests',
  workers: 1,
  timeout: 60_000,
  use: { baseURL, trace: 'retain-on-failure' },
  webServer: {
    command: 'node start.mjs',
    url: `${baseURL}/up`,
    timeout: 120_000,
    gracefulShutdown: { signal: 'SIGTERM', timeout: 15_000 },
  },
});
