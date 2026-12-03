# 控制台页面

运维控制台的页面（ADR-0031 工作包 6）：总览、请求、封禁、额度、修改记录、出站，六页一个应用，只用 React，没有状态库。
接口以 `contracts/console/openapi.yaml` 为准；`src/api.ts` 里的类型照它写，openapi 里写成 `object` 的几处（封禁表、限额表、判定行、改动记录）照限流服务与 `gateway-logd` 实际写出的形状补。

## 构建

```bash
cd console
npm ci
npm run build          # tsc --noEmit 加 vite build，产物在 console/dist
```

## 基路径

页面与接口都在 `/ops/` 下：`vite.config.ts` 的 `base` 是 `/ops/`，构建出来的资源引用 `/ops/assets/…`，接口调用 `/ops/v1/…`（`src/api.ts` 用 `import.meta.env.BASE_URL` 拼，不写死）。
换前缀要同时改 `vite.config.ts` 与 `gateway-console` 的 `--base-path`。页面的位置放在 URL 的 hash 里（`#/requests?pool=…`），静态服务器只认 `/ops/` 这一个页面，链接可以直接分享。

控制台给页面的 CSP 是 `default-src 'self'; script-src 'self'; style-src 'self'`：页面没有内联脚本与样式，样式全在 `src/styles.css`；`gateway-console` 只提供 `.html .css .js .svg`，所以不要往 `public/` 放别的类型。

## 本机跑起来

```bash
go build -o /tmp/gateway-console ./cmd/gateway-console
/tmp/gateway-console --listen 127.0.0.1:19100 --base-path /ops --ui console/dist \
  --public-origin http://127.0.0.1:18001 --issuer … --audience … \
  --jwks-file … --roles-file … --pools-file … --console-audit …
```

控制台自己验令牌，从 `X-Forwarded-Access-Token`（oauth2-proxy 的 `--pass-access-token`）读。浏览器直接连 19100 没有这个头，会得到「登录已过期」。
本机看页面要在前面放一个小代理，加上这个头（令牌用本机 JWKS 签的）；写请求的 `Origin` 要恰好等于 `--public-origin`，所以浏览器打开的就得是那个来源。
`cmd/gateway-console/integration_test.go` 是起真的限流服务、`gateway-logd` 与控制台的现成写法。

## 改页面

```bash
CONSOLE_URL=http://127.0.0.1:19100 npm run dev   # 127.0.0.1:19110/ops/，/ops/v1 转给 CONSOLE_URL
```

dev 服务器不会加令牌头：让 `CONSOLE_URL` 指向上面那个会加头的代理，而不是控制台本身。

## 目录

- `src/api.ts` 类型与调用（不抛异常，失败返回状态码与话）。
- `src/router.ts` hash 路由。`src/ui.tsx` 时间、状态标记、确认框等共用件。
- `src/pages/` 一页一个文件。
