import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// 页面与接口都在 /ops/ 下：宿主机的 nginx 与登录代理原样转发这个前缀，控制台自己认它（cmd/gateway-console 的 --base-path）。
// 换前缀要同时改这里和那个参数。
export default defineConfig({
  base: "/ops/",
  plugins: [react()],
  build: { sourcemap: false, outDir: "dist" },
  server: {
    host: "127.0.0.1",
    port: 19110,
    strictPort: true,
    // 开发时把 /ops/v1 转给本机的控制台（路径不改写）。控制台要令牌：本机开发要在前面放一个会加
    // X-Forwarded-Access-Token 的小代理，见 README。
    proxy: { "/ops/v1": process.env.CONSOLE_URL ?? "http://127.0.0.1:19100" },
  },
});
