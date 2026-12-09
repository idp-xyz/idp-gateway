import { defineConfig, devices } from "@playwright/test";

// 对着真的进程的浏览器测试（ADR-0032 工作包 1 的「做出来了」）：不并进 npm test，因为它要构建 Go。
// 用 npm run test:real 跑（tests/real/run.mjs 先构建架子、挑端口，再起这个配置）；架子（tests/real/harness）起真的
// gateway-console、gateway-limiter、gateway-logd、gateway-authz 和一个往请求里加令牌的代理，见 console/README.md。
// 一个 worker、按文件名顺序：各文件共用同一组进程，改看守的状态、往日志里灌行都是全局的。
const env = (name: string) => {
  const v = process.env[name];
  if (!v) throw new Error(`${name} is not set: run this with npm run test:real`);
  return v;
};
const PUBLIC = Number(env("REAL_PUBLIC_PORT"));
const CONTROL = Number(env("REAL_CONTROL_PORT"));

export default defineConfig({
  testDir: "./tests/real",
  testMatch: /.*\.real\.ts/,
  outputDir: "./test-results/real-pw",
  fullyParallel: false,
  workers: 1,
  retries: 0,
  reporter: [["list"]],
  timeout: 60_000,
  expect: { timeout: 10_000 },
  use: {
    ...devices["Desktop Chrome"],
    locale: "zh-CN",
    timezoneId: "Asia/Shanghai",
    baseURL: `http://127.0.0.1:${PUBLIC}`,
    trace: "off",
  },
  projects: [{ name: "chromium", use: { browserName: "chromium" } }],
  webServer: {
    command: `${env("REAL_HARNESS_BIN")} --repo ${env("REAL_REPO")} --public-port ${PUBLIC} --control-port ${CONTROL}`,
    url: `http://127.0.0.1:${CONTROL}/ready`,
    reuseExistingServer: false,
    timeout: 180_000,
    gracefulShutdown: { signal: "SIGTERM", timeout: 15_000 },
    stdout: "pipe",
    stderr: "pipe",
  },
});
