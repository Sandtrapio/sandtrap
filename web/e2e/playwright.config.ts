import { defineConfig } from '@playwright/test';

// APP_URL: the built page under test (vite preview). MOCK_URL: the mock API, used to switch scenarios.
// run.sh starts both; see web/README.md.
export default defineConfig({
  testDir: './tests',
  workers: 1, // tests share one mock scenario, so run them one at a time
  forbidOnly: !!process.env.CI, // a committed test.only fails CI instead of silently skipping the rest
  fullyParallel: false,
  // `list` in the terminal, plus an HTML report in playwright-report/ (CI uploads it).
  reporter: [['list'], ['html', { open: 'never' }]],
  use: {
    baseURL: process.env.APP_URL ?? 'http://127.0.0.1:3000',
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
  projects: [
    { name: 'desktop', use: { viewport: { width: 1280, height: 900 } } },
    { name: 'mobile', use: { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true } },
  ],
});
