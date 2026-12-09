import { defineConfig, devices } from "@playwright/test";

// 浏览器测试（ADR-0032 决策 13）：只用 chromium，对着 tests/stub/server.mjs（替身后端，提供 dist 并发与 gateway-console 相同的 CSP 头）。
// 先 npm run build，再 npm test。截图在 test-results/screenshots/（git 忽略），只给人看，不做像素对比。
const PORT = 19290;

export default defineConfig({
  testDir: "./tests",
  testMatch: /.*\.spec\.ts/,
  outputDir: "./test-results/pw",
  fullyParallel: true,
  workers: process.env.CI ? 2 : 4,
  retries: 0,
  reporter: [["list"]],
  timeout: 30_000,
  expect: { timeout: 7_000 },
  use: {
    ...devices["Desktop Chrome"],
    locale: "zh-CN",
    timezoneId: "Asia/Shanghai",
    baseURL: `http://127.0.0.1:${PORT}`,
    trace: "off",
  },
  projects: [{ name: "chromium", use: { browserName: "chromium" } }],
  webServer: {
    command: `node tests/stub/server.mjs --port ${PORT}`,
    url: `http://127.0.0.1:${PORT}/ops/`,
    reuseExistingServer: false,
    timeout: 15_000,
  },
});
