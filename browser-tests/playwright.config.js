const { defineConfig, devices } = require('playwright/test');
const path = require('node:path');

const port = Number(process.env.AIDROP_TEST_PORT || 17420);
process.env.AIDROP_TEST_BASE_URL = `http://127.0.0.1:${port}`;
const artifactDir = process.env.AIDROP_TEST_ARTIFACTS_DIR || path.join(__dirname, 'test-results');

module.exports = defineConfig({
  globalSetup: require.resolve('./global-setup'),
  testDir: '.',
  testMatch: /.*\.spec\.js$/,
  timeout: 60_000,
  expect: { timeout: 10_000 },
  fullyParallel: false,
  workers: 1,
  retries: 0,
  reporter: [['list'], ['json', { outputFile: path.join(artifactDir, 'playwright.json') }]],
  outputDir: artifactDir,
  use: {
    ...devices['Desktop Chrome'],
    baseURL: process.env.AIDROP_TEST_BASE_URL,
    browserName: 'chromium',
    headless: true,
    ...(process.env.CHROME_BIN ? { launchOptions: { executablePath: process.env.CHROME_BIN } } : {}),
    trace: 'retain-on-failure',
  },
});
