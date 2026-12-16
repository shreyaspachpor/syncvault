import { defineConfig, devices } from '@playwright/test'

// The API server is not started here: `make e2e` builds and starts it (with a high
// LOGIN_RATE_LIMIT_PER_MINUTE) and CI does the same. Vite proxies the API to :8080.
// E2E_BASE_URL points the suite at an already running deployment (for example the production compose stack
// behind Caddy's internal CA); nothing is started, and certificate errors are ignored.
const baseURL = process.env.E2E_BASE_URL ?? 'http://localhost:5173'

export default defineConfig({
  testDir: './e2e',
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? [['list'], ['html', { open: 'never' }]] : 'list',
  use: { baseURL, ignoreHTTPSErrors: true, trace: 'on-first-retry' },
  projects: [
    { name: 'desktop', use: { ...devices['Desktop Chrome'] } },
    { name: 'phone', use: { ...devices['Pixel 7'] } },
  ],
  webServer: process.env.E2E_BASE_URL
    ? undefined
    : {
        command: 'npm run dev',
        url: 'http://localhost:5173',
        reuseExistingServer: true,
      },
})
