// npm run test:real：构建架子（Go），在 19300–19330 里挑两个空闲端口，起 playwright.real.config.ts。
// 架子自己再构建并启动四个真的服务（见 tests/real/harness/main.go）。需要 go 在 PATH 里（找不到时试 /usr/local/go/bin）。
// 先要有 console/dist（npm run build）。结束时无论成败，架子都会停掉所有进程、删掉临时目录；这里再删一次构建架子用的目录。
import { spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const consoleDir = path.resolve(here, "../..");
const repo = path.resolve(consoleDir, "..");

if (spawnSync("go", ["version"], { stdio: "ignore" }).status !== 0) {
  process.env.PATH = `/usr/local/go/bin:${process.env.PATH}`;
  if (spawnSync("go", ["version"], { stdio: "ignore" }).status !== 0) {
    console.error("test:real: go is not on PATH (export PATH=/usr/local/go/bin:$PATH)");
    process.exit(2);
  }
}
if (!fs.existsSync(path.join(consoleDir, "dist", "index.html"))) {
  console.error("test:real: console/dist is missing; run npm run build first");
  process.exit(2);
}

function free(port) {
  return new Promise((resolve) => {
    const s = net.createServer();
    s.once("error", () => resolve(false));
    s.listen(port, "127.0.0.1", () => s.close(() => resolve(true)));
  });
}
const ports = [];
for (let p = 19300; p <= 19330 && ports.length < 2; p++) if (await free(p)) ports.push(p);
if (ports.length < 2) {
  console.error("test:real: no free ports between 19300 and 19330");
  process.exit(2);
}

const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "idp-console-harness-"));
const cleanup = () => fs.rmSync(tmp, { recursive: true, force: true });
const bin = path.join(tmp, "harness");
const build = spawnSync("go", ["build", "-o", bin, "./console/tests/real/harness"], { cwd: repo, stdio: "inherit" });
if (build.status !== 0) {
  cleanup();
  process.exit(build.status ?? 1);
}

const child = spawn(path.join(consoleDir, "node_modules", ".bin", "playwright"), ["test", "-c", "playwright.real.config.ts", ...process.argv.slice(2)], {
  cwd: consoleDir,
  stdio: "inherit",
  env: { ...process.env, REAL_HARNESS_BIN: bin, REAL_REPO: repo, REAL_PUBLIC_PORT: String(ports[0]), REAL_CONTROL_PORT: String(ports[1]) },
});
for (const sig of ["SIGINT", "SIGTERM"]) process.on(sig, () => child.kill(sig));
child.on("exit", (code, signal) => {
  cleanup();
  process.exit(code ?? (signal ? 1 : 0));
});
