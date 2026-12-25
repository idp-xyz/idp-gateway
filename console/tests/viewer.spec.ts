// 查看者：页面里没有任何写的控件（不是灰掉，是没有）；直接发写请求也被拒绝。
import { expect, test } from "@playwright/test";
import { PAGES, expectClean, posts, start, visit, waitContent } from "./helpers";

const READ_ONLY_BUTTONS = /^(查询|查询中…|立即刷新|重试|重新读取|详情|收起|复制.+|技术细节|(?:全部|成功|被拦下|后端出错|令牌没过|其它|拦截中|超过 7 天|已过期|账户|操作|所有改动|封禁|额度|接口权限|出站停用|池回滚|看正文|生效过|没有生效|有请求|没人调用|有出错)(?:约 ?)?[\d,]*|继续查|上一页|下一页|第 \d+ 页|往前一段|往后一段|今天|昨天|本周|本月|应用|去掉筛选条件|原始记录|只看这个调用方|只看这个后端|按 trace id 找|改了什么 #\d+|收起 #\d+|.+（去掉）|搜索或执行操作Ctrl K|[^↕↑↓]+[↕↑↓]|看最近 24 小时的|知道了|查原因|全部展开|全部收起|导出 CSV|\?这一页怎么用|怎么处理：.+|怎么处理|入口池|出站池|守护程序|快照|准入编号|受众|租户)$/;
// 总览的图：层、池、对象、菜单都是看的（对象的菜单里有什么，map.spec.ts 核对）；顶栏的结论里每个有事的池一个，也只是选中它
const MAP_BUTTONS = /^((调用方|准入|路由|后端) .+|(ingress|wanbexpress|sfintl)( (\d+ 项|读不到))?|支撑.+|另外 \d+ 条|.+的操作|(调用方|账户|封禁|停用的账户|停用的操作|操作|后端) .+|\S+ 的(准入|路由)，.+|\S+ 的分层图)$/;
// 接口权限页：左边选看谁，组名是展开和收起
const ACCESS_BUTTONS = /^(没有单独设的客户(全部|\d+ \/ \d+).+|.+\d+ \/ \d+(客户|公司)|[a-z-]+|全部(收起|展开))$/;
const READ_ONLY_FORMS = ["选应用、找接口", "请求筛选", "修改记录筛选", "调用方筛选", "接口筛选", "封禁筛选", "规则筛选", "停用筛选", "路由筛选", "发布筛选", "名单筛选", "接入信息", "查请求", "查原因"];

for (const p of PAGES) {
  test(`viewer: ${p.id} has the read-only notice and no write control`, async ({ page, context }) => {
    const s = await start(page, context, "viewer");
    await visit(s, p.hash);
    await waitContent(page, p.id);

    await expect(page.getByRole("status").filter({ hasText: "你是查看者" })).toBeVisible();
    await expect(page.locator(".side-user")).toContainText("查看者");

    // 每一个按钮都是读的：名字都在白名单里
    // （请求列表里每一行的那个按钮是「选中这一行」，名字是方法加路径；它不写任何东西，单独核对）
    const names = await page.getByRole("button").and(page.locator(":not(.req-pick)")).evaluateAll((els) => els.map((e) => (e.getAttribute("aria-label") ?? e.textContent ?? "").trim()));
    for (const n of names) expect(p.id === "overview" && MAP_BUTTONS.test(n) || (p.id === "access" && ACCESS_BUTTONS.test(n)) ? "立即刷新" : n, `button "${n}"`).toMatch(READ_ONLY_BUTTONS);
    // 写的入口一个也没有
    for (const text of ["封禁…", "解封…", "添加规则", "修改…", "删除…", "停用…", "恢复…", "确认", "保存…", "给客户单独设…", "保存规则…", "回滚到这一版…"]) {
      await expect(page.getByRole("button", { name: text }), text).toHaveCount(0);
    }
    await expect(page.getByRole("link", { name: "封禁此调用方" })).toHaveCount(0);
    // 写的入口也不是链接：添加与修改规则的页面入口
    await expect(page.getByRole("link", { name: /^(添加规则|修改…)$/ })).toHaveCount(0);
    await expect(page.locator("[draggable=true]")).toHaveCount(0);
    // 表单只有筛选条件
    const forms = await page.locator("form").evaluateAll((els) => els.map((e) => e.getAttribute("aria-label")));
    for (const f of forms) expect(READ_ONLY_FORMS, `form ${f}`).toContain(f);
    await expectClean(s);
  });
}

test("viewer: the request table has no 'block this caller' link either", async ({ page, context }) => {
  const s = await start(page, context, "viewer");
  await visit(s, "/requests?pool=ingress");
  await waitContent(page, "requests");
  await expect(page.locator("table.requests")).toBeVisible();
  // 选一行，详情里的操作也是读的：没有「封禁此调用方」
  await page.getByRole("row", { name: /压测脚本/ }).locator(".req-pick").click();
  await expect(page.getByRole("complementary", { name: "请求详情" })).toContainText("被封禁");
  await expect(page.getByRole("link", { name: "封禁此调用方" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: /封禁此调用方|解封|单独限额/ })).toHaveCount(0);
});

test("viewer: a hand-made write request is refused and does nothing", async ({ page, context }) => {
  const s = await start(page, context, "viewer");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  const status = await page.evaluate(async () => {
    const r = await fetch("/ops/v1/blocks", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ pool: "ingress", kind: "subject", value: "x", reason: "y" }) });
    return r.status;
  });
  expect(status).toBe(403);
  expect(await posts(s)).toHaveLength(1); // 只有这一个手发的，页面自己一个都没发
});
