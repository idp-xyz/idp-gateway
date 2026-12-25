# 控制台页面

运维控制台的页面（ADR-0031 工作包 6；ADR-0032 工作包 1 换了骨架、视觉规范和页面）：总览、请求（出站审计并在里面）、限流与封禁、池、修改记录、谁能用控制台，一个应用，用 React；表格的排序和分页用 TanStack Table（`@tanstack/react-table`，不带样式），没有状态库。
接口以 `contracts/console/openapi.yaml` 为准；`src/api.ts` 里的类型照它写，openapi 里写成 `object` 的几处（封禁表、限额表、判定行、改动记录）照限流服务与 `gateway-logd` 实际写出的形状补。

## 页面与地址

页面的位置在 URL 的 hash 里，池的选择和各页的筛选条件也在里面，链接可以直接分享。导航的次序是固定的：首页、总览、请求、调用方、接口、帮助，然后是收在「高级」里的限流与封禁、池、修改记录（[ADR-0044](../docs/adr/ADR-0044.md)）；用户那一块里有「谁能用控制台」。没写页面的地址打开首页。

| 地址 | 页面 | 地址里的参数 |
|---|---|---|
| `#/home` | 首页：一句现状，要处理的事最多 3 件；要办什么（四个入口）；最近 24 小时谁在调，没成功的多的在前。只带人去对的页面，不改任何东西 | 表格的那几个 |
| `#/trouble` | 客户说调不通：选客户或填请求编号，写出卡在哪一步、这边做什么、可以怎么回对方。原因的归类在 `src/pages/tasks/diagnose.ts`（纯函数，`tests/diagnose.spec.ts` 直接测） | `pool`、`who`（调用方编号）、`id`（请求编号） |
| `#/stop` | 停掉一个客户：看清它在不在用，再封禁或恢复（与限流与封禁页是同一个写口）；以后不再合作的，给出删客户端的命令 | `pool`、`who` |
| `#/publish` | 发布接口：去 Fabric 发布，回来看生效没有、和上一次差多少、客户文档换了没有；每 15 秒再看一次。只读 | `pool` |
| `#/overview` | 总览：顶栏里一句结论（有没有事、在哪个池、这段时间有多少请求）；分层图（见下）或同样内容的表格；图的下面是流量，图上选中了东西就只算那个池；右边一列是「需要处理」（十九种情况，每项一行：级别、标题、后果、去处）或选中的东西的详情 | 时间范围、`view`（`table`；没写是图）、`sel`（选中的：`pool:池`、`gate:池`、`routes:池`、`caller:池:编号`、`backend:池:名字`、`layer:层`） |
| `#/requests` | 请求：打开就查所选池最近的请求，能往前翻，按结果类别筛，一个框搜，点一行看它经过了什么；入口池与出站池同一页（见下） | `pool`、时间范围、`class`（`ok`、`blocked`、`upstream_error`、`unauthenticated`、`other`）、`q`（搜索词）、`row`（选中的那一条：判定编号，没有就用网关行的编号）、`page`（第几页；刷新回到第 1 页）、`page_size`（每页几条，没写是 50）；旧书签带来的 `subject`、`backend`、`decision_id`、`status`、`limit` |
| `#/callers` | 调用方：谁在调、调了多少、走势、被拦下和出错各占它自己请求的多少、封着没有、额度用了多少；点列头排序；选中一个再看它按段的走势图 | `pool`、时间范围（没写是 24 小时）、`q`、`caller`（选中的）、表格的那几个 |
| `#/callers/onboard` | 接入客户（[ADR-0041](../docs/adr/ADR-0041.md)）：填谁来接、能调哪些应用，得到在服务器上建客户端的命令和发给客户的说明，再看它接上没有。不写 Gatekeeper；接上了代建程序时（[ADR-0044](../docs/adr/ADR-0044.md) 决定 3，缺省没有），操作员能在第 2 步直接建账号 | `pool` |
| `#/callers/access` | 接口权限（[ADR-0045](../docs/adr/ADR-0045.md)）：一个应用的哪些接口给谁调。左边选没有单独设的、一家公司或一个客户，右边按路径分组勾；改的留在页面上，确认才写。规则在 `src/pages/access/model.ts`（纯函数，`tests/accessmodel.spec.ts` 直接测） | `pool`、`app`、`kind`（`subject`、`tenant`；没写是没有单独设的）、`who`、`q`、`add`（`接口编号 方法`：从别的页带来、先勾好的那一个，用过就去掉） |
| `#/limits` | 限流与封禁：入口池两个标签（封禁、额度规则），出站池一个（出站停用） | `pool`、`tab`（`blocks`、`rules`、`egress`）；`q`、`state`（封禁：`on`、`old`、`expired`；出站停用：`account`、`operation`）、时间范围（封禁和停用的时间）、表格的那几个；封禁表单的预填 `kind`、`value`、`backend`（请求页的「封禁此调用方」带来的） |
| `#/limits/rule` | 添加（没有 `id`）与修改（有 `id`）额度规则，五步加「保存之后会怎样」 | `pool`、`id`；添加时的预填 `subject`、`tenant`、`backend`；`back`（取消和保存之后回到哪里，只认 `#/` 开头的） |
| `#/pool` | 池：逐项检查、发布历史（能回滚的给按钮）、路由、出站池的 Fabric、证书、入口池的限流服务；有证书快到期时证书排到发布历史前面 | `pool`、`at`（`history`：打开就滚到发布历史）；发布历史的 `q`、`state`（`took`、`failed`、`open`）、时间范围和表格的那几个；路由、证书、Fabric 的表各带前缀 `routes_`、`cert_`、`fabric_` |
| `#/changes` | 修改记录：一件事一行，按本地日期分组；「看正文」是查看，不算在「所有改动」里，种类按钮上写着有几条 | `kind`（`block`、`limit`、`grant`、`egress`、`rollback`、`client`、`reveal`）、`pool`、`who`、`result`、时间范围、`q`、表格的那几个（没写 `size` 是 50）；旧书签的 `days` 换成时间范围，`limit` 去掉 |
| `#/help` | 帮助（[ADR-0043](../docs/adr/ADR-0043.md) 决定 6）：按要做的事分组的文章、搜索；见下面的「帮助文章」 | `a`（文章）、`s`（小节）、`q`（搜索词） |
| `#/roles` | 谁能用控制台：名单上的名字、账号和角色，只读；写了名字、现在不在名单上的另列。这份名字别的页面也用（`src/names.ts` 的 `usePeople`、`src/ui.tsx` 的 `Person`） | `q`、表格的那几个 |

- **时间范围**，各页一样：`range` 是 `15m`、`1h`、`24h`、`7d`（看流量的：总览、请求、调用方）或 `24h`、`7d`、`30d`（翻记录的：修改记录、封禁、停用、发布；没写就是不限），或者 `custom`；`custom` 时有 `since`、`until`（本地时间，也认带 `Z` 的）。看流量的两头都要有，最长 7 天；翻记录的哪一头空着那一头就不限。
- **表格的那几个**：`sort`（按哪一列）、`dir`（`up`、`down`；没写用那一列的缺省方向）、`page`、`size`（10、25、50、100）。都是缺省时地址里不写。换了条件回到第 1 页。

旧书签：`#/blocks` 落在限流与封禁的封禁标签（带着原来的预填参数），`#/limits` 没写 `tab` 时落在入口池的额度规则标签，`#/audit` 与 `#/egress`（出站审计并进了请求页）落在请求页的第一个出站池：路由还不知道池的清单，地址先写成 `#/requests?kind=egress`，请求页读到清单后换成 `pool=…` 并去掉 `kind`；旧参数 `trace_id` 成了搜索词 `q`（又带着 `decision_id` 时，trace id 是搜索词，判定编号留作精确的 `decision_id` 条件），只有 `decision_id` 时它成了搜索词，`outcome` 成了结果类别（`DENY` 是 `blocked`，`ALLOW` 是 `ok`，别的值对不上，丢掉，不报错），`limit` 照旧是 `page_size`；`#/overview`、`#/requests`、`#/changes` 照旧。旧名在 `src/router.ts` 的 `LEGACY` 里，打开时地址栏换成新的写法。不认得的地址落在总览。

## 表格、翻页与时间范围

每张表都是 `src/table/DataTable.tsx` 画的一个语义化的 `<table>`；排序、分页交给 TanStack Table（选它是仓库所有者指定的，见 [ADR-0036](../docs/adr/ADR-0036.md) V1.3）。

| 文件 | 管什么 |
|---|---|
| `src/table/DataTable.tsx` | 列头排序、分页、手机上折列、表头跟着滚、排完翻完说一句（`role=status`） |
| `src/table/useTableState.ts` | 排序、第几页、每页几条，写进地址；一页上几张表时各用各的 `prefix` |
| `src/table/Pager.tsx` | 翻页条；`pageList` 是写出来的页码 |
| `src/table/useRange.tsx`、`src/range.ts` | 选时间段的控件，和它背后的纯函数（预设、校验、往前往后挪一段、写成话） |

加一张表时要知道的：

- `columns` 和 `data` 的引用要稳（写在组件外面或 `useMemo`）。列的 `cell` 是当普通函数调的，**里面不能用 hook**：当组件挂的话，列的定义一变格子就整个换掉，刚按过的按钮没了，焦点也没了。
- 手机（46rem 以下）放不下的列写 `meta.fold`，并到第一格下面写成「列名 值」；能排的列另有一个下拉。
- 80rem 以上表头和翻页条跟着滚。内容比框宽时（很长的名字）自动退回横着滚，不会把右边的操作切掉。
- 行数不超过 10 时不出翻页条。到头的「下一页」是 `aria-disabled`，不是 `disabled`：按着它翻到头的人，焦点还在上面。
- 前端分页的表一次把数据读全（封禁、规则、停用、名单、发布最多 200 条）；修改记录每次读 500 件，用 `offset` 接着读，`until` 钉在第一次读的那一刻，中间来了新的也不会错位；请求用后端的游标，一页一读。

## 总览的分层图

为什么这样画、每个拖放对应哪个写操作：[ADR-0036](../docs/adr/ADR-0036.md)。代码在 `src/pages/overview/map/`：

| 文件 | 管什么 |
|---|---|
| `model.ts` | 每个池一行的数、线和线宽、选中的东西怎么写进地址、什么能拖到哪里、一开始展开哪些池；纯函数，`tests/mapmodel.spec.ts` 直接测 |
| `details.ts` | 每个池的封禁、额度、停用、发布、路由从哪里读、什么时候重读；收着的池不读 |
| `Board.tsx` | 图本身：选中、折叠、拖放、方向键 |
| `Node.tsx` | 一个对象和它的菜单 |
| `Edges.tsx` | 量出节点的位置，画线 |
| `Inspector.tsx` | 右边那一栏的详情 |

就地改东西的框不只图上用，请求页和调用方页也用，在 `src/pages/limits/`：`actions.tsx`（`useActions`：开哪个框、做完的结果写在哪里）、`QuickBlock.tsx`（封禁）、`QuickLimit.tsx`（单独限额）。登录过期（401）、别人刚改过（409）、不合规则（422）时框不关，填好的都在。

键盘：`Ctrl K`（Mac 上 `⌘ K`）搜索或执行操作（`src/palette.tsx`）。图是一个停靠点，方向键在对象间移动，`Enter` 看详情，`Shift F10` 开菜单；焦点在一个对象上时 `B` 封禁或停用、`U` 解封或恢复、`L` 单独限额、`R` 看它的请求、`E` 看后端出错的请求。

写的操作只有原来那几个写口：放下、点菜单、按字母都只打开确认框，填了理由、点了确认才发请求。加一种拖放之前先确认后端有对应的写口。

## 请求页

打开就查，不用先点「查询」：没有条件时是所选池最近 1 小时，新的在前，一页 50 条。条件全在地址里；改条件（池、时间范围的预设、结果类别、详情里的「只看这个调用方」等）写一条新的历史并重新查，所以浏览器的「后退」回到上一个条件（重新查，回到那一页结果的开头），刷新还原；搜索词和自定义起止在点「查询」或回车时才提交。类别按钮上的条数来自 `/v1/stats`；有搜索词时不显示。

- **筛选栏**（一行：搜索、时间范围、查询；池在顶栏里，各页都一样；选「自定义」才多出起止一行）：搜索框（占位文字与下面的说明写明能搜调用方、租户、路径、后端、判定编号、账户、操作、trace id，不分大小写的子串，最长 128 字节）；时间范围（15 分钟、1 小时、24 小时、7 天、自定义，最长 7 天；两边的箭头往前、往后挪一整段）；结果类别一排按钮（`aria-pressed`）：全部、成功、被拦下、后端出错、令牌没过、其它。
- **旧参数**：`subject`、`backend`、`decision_id`、`status` 照旧当精确匹配的条件传给后端（并进搜索词会变成子串匹配，查出别的东西），页面在筛选栏下写明「还限定了：调用方 x（去掉）」（总览上「看它的请求」也用 `backend`），能一个个去掉。`limit` 是 `page_size`。
- **列表**：一行一条不折行，时间｜请求（方法加路径，用足这一格的宽度再省略，完整值在 `title` 里、能复制）｜结果（状态码加一句短话）｜调用方（入口池：调用方加租户；出站池：账户加操作）｜耗时（`duration_ms`，没有写「—」，不写 0；logd 不写 0，所以不到 1 毫秒的请求也没有）。按本地日期分隔（今天、昨天、月日）。每一行里「请求」那个是真的按钮（`aria-pressed`），键盘 Tab 到、回车选中，再点一次取消。窄屏（46rem 以下）是两列：时间、调用方、耗时并成请求下面的一行小字。宽屏多给几列：120rem 以上多后端（出站是操作）和路由，150rem 以上再多判定编号。
- **自动刷新**：「每 30 秒自动刷新」缺省是关的，自定义时间范围没有它。只在第 1 页刷新，整页换成新读到的，写明来了几条；手里更早的几页接不上了就不要了，再翻时重读。选中的那条留着。在看更早的页、正在打搜索词、开着框、页面在后台时跳过；没读到就留着原来的列表，写明不是最新的。
- **按编号找**（`src/lookup.ts`）：搜索词是一个编号而这个池里没有时，去所有池里找（先 24 小时，没有再 7 天，最多同时读 4 个池），列出在哪；`Ctrl K` 里贴编号也是这样，按回车就在找到之后直接打开。
- **翻页**：「下一页」用 `next_cursor` 往更早处读，读过的页留在手里，往回翻不重读；从别的页退回来还在那一页。游标只能一页一页往前，所以页码只列到读过的那一页。共几条来自 `/v1/stats`，写「共约 N 条」，翻到头了就是数出来的。没有更早的了写「已经到这段时间的开头。」。`scan_limit_reached` 为真时写「这一次只查了一部分日志（N 行），还没查完。」加「继续查」，查到的填进这一页；这一页为空也不写成「没有符合条件的请求」。
- **缺的日子**：`missing_days` 里的日期在列表里对的位置（第一条比它旧的行之前；比最旧的已加载的行还旧的，等没有更早的了才写）插一行「某月某日（UTC）这一天没有日志：…不代表没有请求」；范围里每一天都缺就写「这段时间没有日志」，不写「没有符合条件的请求」。
- **详情**（选中一行才出现，没选中时列表占满整个宽度；宽屏在右边，窄屏在列表下面）：结果标记、完整时间、方法加完整路径、一句话的结论、「这个请求经过了什么」、字段（调用方、租户、后端与路由、判定编号、trace id、账户、操作、策略版本；编号类的能复制）、操作（只看这个调用方、只看这个后端、按 trace id 找、在图上看、复制这条的链接、封禁此调用方…或解封…；后两个只有操作员在入口池上才有，就地开框）、折叠的「原始记录」。被拦下的请求在结论下面多一块（`src/pages/requests/Remedy.tsx`）：现在是哪条封禁、哪条额度规则、哪个停用在拦它，谁做的、为什么，能就地解封、限额、恢复；已经不拦了也写明。
- **没有逐步的耗时，没有「令牌有效」这一步**：步骤只由存在的行拼（网关行、限流判定行、授权判定行、后端按判定行算好的 `forwarded`），只有网关行有耗时，写在最后「总共 N 毫秒」；没有网关行的写明「没有对应的网关行」。能走到判定说明令牌验过了，是推断，只在说明文字里写一句。

话在 `src/requestwords.ts`（纯函数）和 `src/wording.json` 的 `request_mark`（行里的短话）、`verdict_limiter`、`verdict_authz`（详情的一句话）。不认得的原因码：行里写「被拦下」，原样的码加「未收录」标记，详情里也一样。

## 接入客户页

`src/pages/Onboard.tsx`；写出来的两段文字在 `src/pages/onboard/text.ts`（纯函数，`tests/onboardtext.spec.ts` 直接测）。

- 应用、受众、签发者、接口读在用的发布（`/v1/pools/release-routes` 的 `apps` 与每条路由的 `app`）；限额读限流服务在用的规则，只写对这个租户、这几个应用起作用的。池的看守是旧版本时没有 `apps`，页面只说明这一点。
- 没填全时命令和说明照样看得见（缺的写成〈…〉），但不给复制和下载。
- 填的字进命令都经过 `shellQuote`。加参数时也要经过它，并在测试里补上：测试把整条命令交给 bash，核对每个参数原样到达。
- 错误表的 `code` 与 `deploy/install/install/ingress-errors.js` 一一对应，测试核对；那边加一个，这里要加一句话。
- 在页面上建账号的那一步在 `src/pages/onboard/Create.tsx`，只在 `/v1/me` 说有代建程序、登录的是操作员时才有。密钥只放在这个网页的内存里，不进 `localStorage`、地址和日志。
- 三个地址记在 `localStorage`（`idp-ops-onboard`），客户的名字和租户编号不记。存不了或读不出时只是要再填一次。

## 帮助文章

文章是 `src/help/*.md`，一篇一个文件，文件名就是它的名字（`help:failed-request`）。编进单独的一块（`assets/lib-*.js`），用到帮助时才读，首屏不带。改文章就是改这个文件，再构建。

文件头：

```
---
title: 标题
summary: 一句话（列表里和正文开头）
keywords: 空格分开的关键词，搜索用
group: 从这里开始 / 查问题 / 管调用方和额度 / 发布与应用 / 证书、数据与告警 / 每一页怎么用 / 参考
pages: requests        # 只有「这一页怎么用」的文章写；一个页面恰好一篇
---
```

新文章还要在 `src/help/lib.tsx` 的 `ORDER` 里排个位置。正文只认这些写法（`src/help/parse.ts`）：`##`、`###` 标题（后面可加 `{#名字}` 给链接指）；段落；`-` 和 `1.` 列表（不嵌套）；`>` 提示框；`**加粗**`；行内代码；`[文字](#/页)`、`[文字](help:文章#小节)`；`[[名词]]`（要在 `glossary.md` 里有同名的 `##` 小节，下面紧跟一段解释）。别的写法原样当文字。

「…」里只写控制台界面上真有的字，别的引号用“…”；页面改了字，测试会指出哪篇要跟着改。先写做法，再写原因，一篇一屏左右。

页面上「怎么处理」指到哪一节在 `src/helpmap.ts`：Go 里新加原因码或「需要处理」的种类，这里要加一行（指到某一节，或写 `null` 表示不用处理）。难懂的词用 `<Term name="…" />`（`src/helpui.tsx`），一页最多几处。

面板是原生 `<dialog>`，词的解释是原生 popover。iOS 18.3 之前的 Safari 上，点别处不会关掉解释：再点一次那个词，或者滚动一下就关。

`tests/help.spec.ts` 核对以上各条，并过帮助页和面板的键盘、名字、对比度与四种宽度。

## 话从哪里来

页面上的话是从码写出来的，后端只给码和事实：

- `src/wording.json`：限流服务与 gateway-authz 的结果与原因码、控制台审计的操作与结果、看守的 condition 与对账结局、控制台自己的错误码，各一句话；请求页的短话与一句话结论（每个能拒绝的原因码一条，`test_console_wording.py` 核对）。
- `src/wording.ts`：「需要处理」的十八种（标题加后果，后果只写核实过的：看守八条规则照 `deploy/compose/idp-gateway-pool.rules.yml` 的 description，证书只对 `gateway.crt`、`gateway-authz.crt`、`gateway-limiter.crt` 写后果）、额度的人话（`rateText`：窗口 1 秒写「每秒」、60 秒「每分钟」、3600 秒「每小时」，别的「每 W 秒」；突发没写就等于次数；`whoText` 由 `match` 与 `key_dimensions` 写成一句）、修改记录里的一句话（`describeEvent`）。
- `src/writes.ts`：写操作失败时后端的状态码与正文各表示什么（`classifyWrite`），三种非常规的结局各有固定的话：别人刚改过或已经存在（409）、已生效但没有写进文件（重启就丢）、不知道有没有生效（先去列表里确认，再决定要不要重做）。
- 对照表里没有的码原样显示并带「未收录」标记（`CodeText`），不悄悄吞掉。`tests/contracts/test_console_wording.py` 从 Go 源码里找出这些码，缺一句话就失败并说出缺哪个。

### 同一件事只有一个词、一个数

- 请求走到了哪一步分四份：放行、被拦下（限流、封禁、停用、没有授权、令牌没过）、没匹配到路由、检查没做成；四份加起来就是请求数。后端算好放在 `/v1/stats` 的 `outcome` 里，图上的准入、流量的几个大数、详情都取这一份，词在 `src/pages/overview/traffic.ts` 的 `OUTCOME`。
- 额度的条和字说的都是**已用**（`src/pages/callers/usage.ts`）：过了八成是「快到上限」，剩下的不够一个请求是「已到上限」，与条的颜色同一组界。限流服务给的是剩余。
- 代码和运维文档里的叫法（看守、对账、桶、判定编号、各种「口」）不写到页面上；每个词在页面上怎么说，在 `tests/plainwords.spec.ts` 的 `INSTEAD`，源码里会显示的字和渲染出来的每一页都查。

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
npm test               # playwright test：一条命令跑完，约一分半钟
npm run test:unit      # 只跑不需要浏览器的两组（对比度按色值算；对照表与写话的纯函数）
```

只用 chromium（`@playwright/test` 钉在 1.65.1；浏览器在 `~/.cache/ms-playwright/` 里，没有就先 `npx playwright install chromium`，这一步要联网）。
测试对着 `tests/stub/server.mjs`：纯 Node 的替身后端，提供 `dist`，发与 `gateway-console` 相同的 CSP 头（`csp.spec.ts` 读 `cmd/gateway-console/static.go` 与 `server.go` 逐字比较），在 `/ops/v1/…` 上答 `tests/stub/fixtures.json` 的固定数据。`GET /v1/requests` 的翻页、结果类别与一个框搜在 `tests/stub/requests.mjs` 里按固定数据算（规则与真的后端相同：同一份例子 `contracts/console/request-rules.json`，`tests/stubrequests.spec.ts` 与 `cmd/gateway-console/rows_test.go` 各跑一遍）。
数据的形状照真的处理器写出来的，**不要在 fixtures 里加真的后端不写的字段**：`tests/contracts/test_console_stub_fixtures.py` 核对每个应答的顶层字段都在 `contracts/console/openapi.yaml` 里，日志行的字段都在 `gateway-logd` 的 `Entry` 里。
情形由 cookie `idp_stub=<情形>.<编号>` 选（`tests/helpers.ts` 的 `start`）：normal、viewer、empty、quiet、lull（都正常，最近 3 小时没有请求）、poolDown、poolDownFresh、keeperStale、limiterDown、allAttention（十八种「需要处理」各一项）、scanLimit（请求查询带条件时每次只读 4 行就停下，给 `scan_limit_reached` 与游标）、missingDay（请求查询的 `missing_days` 是昨天）、noLogs（范围里每一天都没有日志）、requestsDown（只有请求查询答 502）、statsGap（流量数字里 logd 停过 15 分钟，那一段是 null）、statsDown（logd 45 分钟前停了没起，总览多「日志收集没在跑」）、statsNone（一个格子也没有）、backendErrors（入口池的后端 `items` 最近 15 分钟约四成出错）、backendDown、expired、denied、slow、noEnv、evilEnv、many（每张表都有很多行，`tests/stub/many.mjs`），各自的意思在 `server.mjs` 开头。写操作的几个固定触发（理由写成 `not-persisted`、`unknown-result`、`record-missing`，封禁的值 `dup`，理由 `stale-test`）也在那里，形状照 `internal/opsconsole` 的 `Surface` 与 `Mutate` 写出来的。替身按编号记 `/v1` 请求，`GET /__stub/log?id=…` 读出来，测试靠它断言「确认之前没有发出 POST」。

每页、每个标签、规则表单页（`tests/helpers.ts` 的 `PAGES`，十个视图）都跑的断言（`pages.spec.ts`，浅色与深色、1440 与 390 宽；`tables.spec.ts` 1280 与 1440 下没有一张表横向滚动）：没有 CSP 违例和控制台报错、整页不横向溢出、每个控件有可访问的名字（浏览器自己的无障碍树）、可点目标不小于 24×24、渲染出来的文字对比度不低于 4.5、当前页有 `aria-current`。其余：`contrast.spec.ts` 按 `src/styles/tokens.css` 的色值逐对算对比度（不用浏览器）；`wording.spec.ts` 对照表与写话的纯函数（上限的换算、对谁生效、修改记录的一句话、写失败的分类，不用浏览器）；`keyboard.spec.ts` 只用键盘走主要操作（新增封禁并选到期预设、解封、添加、修改、删除规则、出站停用与恢复；确认框 Esc 关闭且焦点回到打开它的按钮）；`viewer.spec.ts` 查看者没有写的控件；`writes.spec.ts` 写操作的确认关口、每种写的请求正文、三种非常规结局；`overview.spec.ts` 十八种「需要处理」各出现一次、没有一条显示成原始的 kind；`pool.spec.ts` 池页的逐项检查与「不知道」；`changes.spec.ts` 一件事一行、改前改后、不是经控制台改的；`codes.spec.ts` 请求页（入口与出站）的短话、一句话结论与每一步里的码换成话、未收录的有标记；`requests.spec.ts` 请求页：打开就查、改条件地址跟着变、一页一页翻不重不丢、往回翻不重读、扫描上限与缺的一天与没有日志、五类各点一次、搜索、详情（被限流、被封禁、出站被拒、后端出错、令牌没过、只有判定行各一条，没有编出来的耗时）、键盘；`requestsstates.spec.ts` 请求页各种状态（选中一行、出站、翻页、扫描上限、缺一天、没有日志、空、读不到、加载中、查看者）过 `pages.spec.ts` 那一组通用断言（两个宽度、明暗）并截图，1280 与 1440 下表不横向滚动；`requestwords.spec.ts` 请求页的话与缺的日子的位置（纯函数，不用浏览器）；`states.spec.ts` 加载中、空、读不到、登录过期、不在名单上、环境标识；`routing.spec.ts` 导航次序、旧书签、池的选择与筛选条件在地址里；`roundtrip.spec.ts` 页面之间来回：从被拦的请求就地处理、按编号找、登录过期不丢内容、后端出错的提醒、自动刷新、排序、手机上的请求页；`lookup.spec.ts` 编号的认法、出错的分级（纯函数）；`map.spec.ts` 分层图的选中、拖放、菜单、键盘、折叠；`overviewlayout.spec.ts` 总览的版面：顶栏的结论、没有请求的池收成一行、流量跟着选中的池、四种屏幕大小下图和流量之间没有空白、两次点击到解封；`many.spec.ts` 每张表都有很多行时的翻页、排序、搜索、时间段、键盘、手机，九个视图在 390 到 2560 五个宽度、明暗下都不溢出；`range.spec.ts` 时间范围（纯函数）；`motion.spec.ts` 减少动效；`vitals.spec.ts` 量总览（四种屏幕大小）、限流与封禁、请求页（打开、点一行、再按一个键）的 LCP、CLS、INP 并打印。
截图在 `test-results/screenshots/`（git 忽略），文件名是 `页-宽度-明暗-情形.png`，只给人看，不做像素对比。

CI（`.github/workflows/ci.yml`）现在不构建 `console/`，也不跑这些测试。

## 样式

样式只写在 `src/styles/`，一份视觉规范：`tokens.css`（颜色、间距、字号、圆角、控件尺寸的 CSS 变量，浅色与深色）、`base.css`（排版、焦点、`prefers-reduced-motion`）、`layout.css`（页面骨架）、`components.css`（面板、表格、表单控件、按钮、状态标记、提示条、分段选择、标签页、骨架占位）、`map.css`（总览的分层图、详情栏、搜索框）。底色是偏青的冷灰；`--c-in`（蓝）与 `--c-out`（紫）只表示入口、出站这两个方向，绿、黄、红只表示状态（ADR-0036）。
CSP 是 `style-src 'self'`：**不写内联 `style`**。注意 React 的 `style={…}` 是经 CSSOM 设的，CSP 拦不住它，所以测试另外查页面上不许有带 `style` 属性的元素。按数据变化的尺寸这样做：骨架占位用 `.pct-10` … `.pct-100` 这组宽度类；用量条之类用原生的 `<meter>` / `<progress>`（数值在 `value` 属性里，样式见 `components.css`）。
表格一行一条不折行：长值用 `<Trunc>`（省略号、完整值在 `title`、可选的复制按钮），窄屏时放不下的列折到第一格下面，还放不下就在自己的框（`.table-wrap`）里横向滚动，整页不溢出。可点目标不小于 24×24（单选、复选框也是）。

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

## 对着真的进程跑（`npm run test:real`）

`npm test` 对着替身后端（固定数据）。这一组对着真的进程，用来发现「替身比真的简单」；它要构建 Go，所以不并进 `npm test`。

```bash
export PATH=/usr/local/go/bin:$PATH      # go 不在默认 PATH 里时
cd console
npm run build                            # 先要有 console/dist
npm run test:real                        # 构建架子、起进程、跑 tests/real/*.real.ts（一个 worker，5 到 10 分钟，其中一条要等一分多钟）
npm run test:real -- 03-rules            # 只跑一个文件（参数交给 playwright）
```

**架子**（`tests/real/run.mjs` 与 `tests/real/harness/`，一个 Go 小程序，只在 `console/tests/real/` 里，不是产品包；不加依赖，不用 docker，不访问外部域名）：`run.mjs` 在 19300–19330 里挑两个空闲端口，构建架子，起 `playwright.real.config.ts`；架子再现场构建并启动：

- 真的 `gateway-console`（`--ui console/dist`、`--environment-label`、`--audit-log`，令牌自己验）、`gateway-limiter`（带管理口，只认「运维控制台客户端 CA」）、`gateway-logd`、`gateway-authz`（带操作员口，出站的撤销与操作封禁）；
- 证书（两张 CA、服务端与客户端证书，有效期 400 天）、JWKS、令牌（操作员 `op-alice`、查看者 `viewer-bob`）、名单文件、池清单（入口池 `ingress`、出站池 `wanbexpress`）、额度表、出站登记表都现做在临时目录里；
- **看守是替身**（真的看守要一整个 docker 池）：一个只给 `/<池>/metrics` 的小服务，文本由看守自己的导出器（`internal/gatewayconfig/adapters/telemetry`）写出，所以指标名、标签、HELP/TYPE 与数的写法与真的一字不差；替身只决定「这一眼看到了什么」，有十种状态（healthy、unreachable、not_whole、look_failing、not_confirmed、restart_pending、unfollowed、tended_down、stale、stalled）和两个一次性的动作（brought_back、snapshot_put_back）；
- 网关不在：限流服务与 gateway-authz 的判定是真的（架子拿网关的客户端证书去问），它们写的日志行原样经 syslog 数据报送进真的 `gateway-logd`；网关的 `request` 行由架子照网关的写法拼出来，带着判定编号；
- 前面一个往每个请求里加 `X-Forwarded-Access-Token` 的小代理（浏览器打开的就是 `--public-origin` 那个来源）；cookie `real_user` 选令牌：`operator`（缺省）、`viewer`、`none`（不加，就是登录过期）。

控制口（只在回环，`tests/real/support.ts` 包好了）：`/info`、`/file?name=…`（限额文件、封禁文件、改动记录、控制台审计、撤销表、gateway-authz 审计、各进程的输出）、`/keeper`（切看守的状态）、`/traffic`（让限流服务与 gateway-authz 真的判几次）、`/logs`（直接往日志收集程序灌行）、`/console/restart`（控制台重启，样本清空）、`/cert`（换一张还剩几天的证书）。结束时（SIGTERM、SIGINT，成败都一样）架子停掉所有进程、删掉临时目录；子进程带 `Pdeathsig`，架子被杀它们也跟着走。

用例：`01-overview`（「需要处理」与看守各状态，含一条等一分钟的）、`02-blocks`、`03-rules`、`04-egress`、`05-requests`（请求页：打开就查到真的行、每一行点开话里没有原样的码、五类、翻页、真的被限流的与真的出站被拒的详情、出站行按 trace id 找、旧的出站审计书签）、`05b-query`（请求查询的接口：翻页、类别、一个框搜、出站的授权字段、只有判定行的）、`05c-stats`（流量数字：与日志文件、与请求页翻完数的逐分钟逐后端逐类一致；杀掉 `gateway-logd` 再起，已落盘的不变、停着的分钟是 null、没落盘的重算；总览出现又消失「日志收集没在跑」；计数文件删掉或写坏一行后重建；调用方超过上限并进「其它」；架子把 logd 的间隔缩短了，见 `harness/main.go`）、`06-people`（名单、查看者、没有令牌、错的 Origin）、`07-pages`（每个视图的通用断言）、`08-shapes`（替身与真的逐个读口比形状，见下）。
各文件共用同一组进程，所以一个 worker、按文件名顺序；每个用例收尾时把看守切回 healthy。

`14-remedy` 走值班的人会走的路：拿判定编号在 Ctrl K 里找到被拦的请求并就地解封、从图上给一个调用方单独限额并看真的限流服务照着拦、后端出错满 20 个请求才上「需要处理」。

`08-shapes` 把真的各读口的应答存在 `test-results/real/responses/`（git 忽略），与 `tests/stub/fixtures.json` 逐路径比：只在替身有、只在真的有、类型不同、可有可无不同。每一处不同在 `tests/real/known-differences.json` 里要有一句理由（「真的随数据变，替身只给一份」或者「后端本来就这样」），没有理由、或者理由对应的不同已经不存在了，测试都失败。替身错了就改 `fixtures.json` 与 `server.mjs`，不是往那个文件里加理由。

## 改页面

```bash
CONSOLE_URL=http://127.0.0.1:19100 npm run dev   # 127.0.0.1:19110/ops/，/ops/v1 转给 CONSOLE_URL
```

dev 服务器不会加令牌头：让 `CONSOLE_URL` 指向上面那个会加头的代理，而不是控制台本身。

## 目录

- `src/api.ts` 类型与调用（不抛异常，失败返回状态码与话）。
- `src/router.ts` hash 路由、旧书签、池的选择（写进地址，换页时保留）。`src/ui.tsx` 状态标记、提示条、表格里的长值与复制、分段选择、标签页、加载中与读不到的共用件、确认框（原生 `<dialog>` 的 `Modal`）、`CodeText`（码换成话）等。`src/shell.tsx` 左侧导航、环境标识、当前用户与退出登录、登录过期与不在名单上的卡。
- `src/wording.json`、`src/wording.ts`、`src/writes.ts`、`src/poolinfo.ts`、`src/time.ts` 纯函数与对照表（不依赖 React，`tests/wording.spec.ts` 直接测）；`src/writeui.tsx` 写操作结局的提示。
- `src/pages/` 一页一个文件，`src/pages/limits/` 是限流与封禁的三个标签。
- `src/styles/` 视觉规范。`tests/` 浏览器测试与替身后端。
