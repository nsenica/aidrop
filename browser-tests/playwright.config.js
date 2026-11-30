const { defineConfig, devices } = require('playwright/test');

const port = Number(process.env.AIDROP_TEST_PORT || 17420);
process.env.AIDROP_TEST_BASE_URL = `http://127.0.0.1:${port}`;

module.exports = defineConfig({
  globalSetup: require.resolve('./global-setup'),
  testDir: '.',
  testMatch: /.*\.spec\.js$/,
  timeout: 60_000,
  expect: { timeout: 10_000 },
  fullyParallel: false,
  workers: 1,
  retries: 0,
  reporter: [['list'], ['json', { outputFile: 'test-results/playwright.json' }]],
  use: {
    ...devices['Desktop Chrome'],
    baseURL: process.env.AIDROP_TEST_BASE_URL,
    browserName: 'chromium',
    headless: true,
    launchOptions: {
      executablePath: process.env.CHROME_BIN || '/opt/playwright-browsers/chromium-1247/chrome-linux64/chrome',
    },
    trace: 'retain-on-failure',
  },
});
