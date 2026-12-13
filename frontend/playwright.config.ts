import { defineConfig } from '@playwright/test'

export default defineConfig({
  testDir: './e2e',
  fullyParallel: false,
  workers: 1,
  timeout: 120_000,
  expect: {
    timeout: 20_000,
  },
  reporter: 'list',
  use: {
    baseURL: process.env.CLYP_BASE_URL ?? 'http://127.0.0.1:18082',
    browserName: 'chromium',
    headless: true,
    acceptDownloads: true,
    trace: 'retain-on-failure',
    launchOptions: {
      args: [
        '--use-fake-ui-for-media-stream',
        '--use-fake-device-for-media-stream',
        // Two local peers cannot exchange host candidates while mDNS hides them.
        '--disable-features=WebRtcHideLocalIpsWithMdns',
      ],
    },
  },
})
