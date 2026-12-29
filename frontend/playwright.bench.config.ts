import { defineConfig } from '@playwright/test'
import base from './playwright.config'

/**
 * Opt-in transfer benchmark (bench/). Never part of `test:e2e`:
 *   CLYP_BASE_URL=http://127.0.0.1:18082 bun run bench:transfer
 * See bench/README.md for routes and settings.
 */
export default defineConfig({
  ...base,
  testDir: './bench',
  testMatch: '**/*.bench.ts',
  timeout: 30 * 60_000,
  retries: 0,
  use: { ...base.use, trace: 'off' },
})
