import { defineConfig, devices } from '@playwright/test';
import { PIXEL_10A } from './pixel10a.device';

const baseURL = process.env.E2E_BASE_URL || 'http://localhost:8080';

export default defineConfig({
  testDir: './tests',
  timeout: 120_000,
  expect: { timeout: 20_000 },
  fullyParallel: false,
  workers: 1,
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI
    ? [['list'], ['html', { outputFolder: 'playwright-report', open: 'never' }]]
    : [['list']],
  use: {
    baseURL,
    acceptDownloads: true,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
    video: 'retain-on-failure',
    ignoreHTTPSErrors: true,
  },
  projects: [
    {
      name: 'chromium',
      testIgnore: /pixel10a\.spec\.ts/,
      use: { ...devices['Desktop Chrome'] },
    },
    {
      name: 'pixel-10a',
      testMatch: /pixel10a\.spec\.ts/,
      use: { ...PIXEL_10A },
    },
  ],
  outputDir: 'test-results',
});
