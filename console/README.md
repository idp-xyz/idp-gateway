# 控制台页面

运维控制台的页面（ADR-0031 工作包 6；ADR-0032 工作包 1a 起换了骨架与视觉规范）：总览、请求、封禁、额度、修改记录、出站，六页一个应用，只用 React，没有状态库。
接口以 `contracts/console/openapi.yaml` 为准；`src/api.ts` 里的类型照它写，openapi 里写成 `object` 的几处（封禁表、限额表、判定行、改动记录）照限流服务与 `gateway-logd` 实际写出的形状补。

## 构建

```bash
cd console
npm ci
npm run build          # tsc --noEmit 加 vite build，产物在 console/dist
```

## 浏览器测试

```bash
cd console
npm ci
npm run build          # 测试对着 dist，先构建
npm test               # playwright test：一条命令跑完，约半分钟
npm run test:unit      # 只跑不需要浏览器的那一组（对比度按色值算）
```

只用 chromium（`@playwright/test` 钉在 1.65.1；浏览器在 `~/.cache/ms-playwright/` 里，没有就先 `npx playwright install chromium`，这一步要联网）。
测试对着 `tests/stub/server.mjs`：纯 Node 的替身后端，提供 `dist`，发与 `gateway-console` 相同的 CSP 头（`csp.spec.ts` 读 `cmd/gateway-console/static.go` 与 `server.go` 逐字比较），在 `/ops/v1/…` 上答 `tests/stub/fixtures.json` 的固定数据。
数据的形状照真的处理器写出来的，**不要在 fixtures 里加真的后端不写的字段**：`tests/contracts/test_console_stub_fixtures.py` 核对每个应答的顶层字段都在 `contracts/console/openapi.yaml` 里，日志行的字段都在 `gateway-logd` 的 `Entry` 里。
情形由 cookie `idp_stub=<情形>.<编号>` 选（`tests/helpers.ts` 的 `start`）：normal、viewer、empty、quiet、poolDown、limiterDown、backendDown、expired、denied、slow、noEnv、evilEnv，各自的意思在 `server.mjs` 开头。替身按编号记 `/v1` 请求，`GET /__stub/log?id=…` 读出来，测试靠它断言「确认之前没有发出 POST」。

每页都跑的断言（`pages.spec.ts`，浅色与深色、1440 与 390 宽）：没有 CSP 违例和控制台报错、整页不横向溢出、每个控件有可访问的名字（浏览器自己的无障碍树）、可点目标不小于 24×24、渲染出来的文字对比度不低于 4.5、当前页有 `aria-current`。其余：`contrast.spec.ts` 按 `src/styles/tokens.css` 的色值逐对算对比度（不用浏览器）；`keyboard.spec.ts` 只用键盘走主要操作；`viewer.spec.ts` 查看者没有写的控件；`writes.spec.ts` 写操作的确认关口；`states.spec.ts` 加载中、空、读不到、登录过期、不在名单上、环境标识；`routing.spec.ts` 旧书签、池的选择与筛选条件在地址里；`motion.spec.ts` 减少动效；`vitals.spec.ts` 量 LCP、CLS、INP 并打印。
截图在 `test-results/screenshots/`（git 忽略），文件名是 `页-宽度-明暗-情形.png`，只给人看，不做像素对比。

CI（`.github/workflows/ci.yml`）现在不构建 `console/`，也不跑这些测试。

## 样式

样式只写在 `src/styles/`，一份视觉规范：`tokens.css`（颜色、间距、字号、圆角、控件尺寸的 CSS 变量，浅色与深色）、`base.css`（排版、焦点、`prefers-reduced-motion`）、`layout.css`（页面骨架）、`components.css`（面板、表格、表单控件、按钮、状态标记、提示条、分段选择、标签页、骨架占位）。颜色取自 `docs/design/console-v2-prototype/README.md` 的两张表。
CSP 是 `style-src 'self'`：**不写内联 `style`**。注意 React 的 `style={…}` 是经 CSSOM 设的，CSP 拦不住它，所以测试另外查页面上不许有带 `style` 属性的元素。按数据变化的尺寸这样做：骨架占位用 `.pct-10` … `.pct-100` 这组宽度类；用量条之类用原生的 `<meter>` / `<progress>`（数值在 `value` 属性里，样式见 `components.css`）。
表格一行一条不折行：长值用 `<Trunc>`（省略号、完整值在 `title`、可选的复制按钮），窄屏时表格在自己的框（`.table-wrap`）里横向滚动，整页不溢出。可点目标不小于 24×24（单选、复选框也是）。

## 环境标识与退出登录

`gateway-console --environment-label "沙箱环境"`（可不给；最多 32 个字，只许字母、数字、空格和 `- _ . · : / ( )`）经 `GET /v1/me` 的 `environment` 字段带给页面，侧栏上显示，当文本。不给就不显示，不从域名猜。
退出登录是 `{BASE_URL}oauth2/sign_out?rd={BASE_URL}`（登录代理 oauth2-proxy 的 `--proxy-prefix` 下的 `sign_out`，出处 `deploy/install/README.md`「运维控制台」），前缀与 `loginUrl` 一样取自 Vite 的 base。

## 基路径

页面与接口都在 `/ops/` 下：`vite.config.ts` 的 `base` 是 `/ops/`，构建出来的资源引用 `/ops/assets/…`，接口调用 `/ops/v1/…`（`src/api.ts` 用 `import.meta.env.BASE_URL` 拼，不写死）。
换前缀要同时改 `vite.config.ts` 与 `gateway-console` 的 `--base-path`。页面的位置放在 URL 的 hash 里（`#/requests?pool=…`），静态服务器只认 `/ops/` 这一个页面，链接可以直接分享。

控制台给页面的 CSP 是 `default-src 'self'; script-src 'self'; style-src 'self'`：页面没有内联脚本与样式，样式全在 `src/styles/`；`gateway-console` 只提供 `.html .css .js .svg`，所以不要往 `public/` 放别的类型。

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
- `src/router.ts` hash 路由、池的选择（写进地址，换页时保留）。`src/ui.tsx` 时间、状态标记、提示条、表格里的长值与复制、分段选择、标签页、加载中与读不到的共用件、确认框等。`src/shell.tsx` 左侧导航、环境标识、当前用户与退出登录、登录过期与不在名单上的卡。
- `src/pages/` 一页一个文件。
- `src/styles/` 视觉规范。`tests/` 浏览器测试与替身后端。
