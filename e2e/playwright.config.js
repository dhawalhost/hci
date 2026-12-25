const { defineConfig } = require('@playwright/test');

const blog = 'http://127.0.0.1:8193';
module.exports = defineConfig({
  testDir: './tests',
  workers: 1, // one server, one database
  forbidOnly: !!process.env.CI,
  reporter: [['list'], ['html', { open: 'never' }]],
  snapshotPathTemplate: '{testDir}/../snapshots/{platform}/{projectName}/{arg}{ext}',
  expect: { toHaveScreenshot: { animations: 'disabled', maxDiffPixels: 60 } },
  use: { baseURL: blog, reducedMotion: 'reduce', locale: 'en-GB', timezoneId: 'UTC' },
  projects: [
    { name: 'desktop', testIgnore: /flows/, use: { viewport: { width: 1280, height: 800 } } },
    { name: 'mobile', testIgnore: /flows/, use: { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true } },
    // Publishing changes what the pages show, so it waits for the screenshots.
    { name: 'flows', testMatch: /flows/, dependencies: ['desktop', 'mobile'], use: { viewport: { width: 1280, height: 800 } } },
  ],
  // The real editor, worker and blog over a throwaway database (see internal/admin/e2e_test.go).
  webServer: {
    command: 'cd .. && go test -c -o bin/e2e.test ./internal/admin && cd internal/admin && exec ../../bin/e2e.test -test.run "^TestE2EServer$" -test.timeout 30m',
    env: { HCI_E2E_BLOG_ADDR: '127.0.0.1:8193', HCI_E2E_ADMIN_ADDR: '127.0.0.1:8192', HCI_E2E_MAIL_ADDR: '127.0.0.1:8191', HCI_E2E_PLUGIN_ADDR: '127.0.0.1:8190', HCI_E2E_FRIEND_ADDR: '127.0.0.1:8189' },
    url: blog,
    reuseExistingServer: false,
    timeout: 240000,
    gracefulShutdown: { signal: 'SIGTERM', timeout: 15000 },
  },
});
