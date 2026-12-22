// 流量数字的页面（ADR-0032 工作包 3）对着真的进程：总览上的数就是 /v1/stats 的数；杀掉 gateway-logd 之后四个数写「没有数据」而不是 0，
// 起来之后回来；请求页类别按钮上的条数与翻完数出来的一致。数据来自 05c 那些用例留下的请求，加上这里发的一小批。
import { expect, test } from "@playwright/test";
import { apiGet, begin, expectClean, startLogd, stopLogd, traffic, visit, waitContent } from "./support";

const nums = (t: string) => Number(t.replace(/[^\d]/g, ""));
const kpi = (page: import("@playwright/test").Page, id: string) => page.locator(`[data-kpi="${id}"]`);

test.describe.configure({ mode: "serial" });

test("the overview shows the real counts, the same as /v1/stats says, and the backends and callers of the real traffic", async ({ page, context, request }) => {
  await traffic(request, [{ subject: "page-caller", tenant: "t-page", backend: "be-page", route: "inv-get", count: 6, path: "/v1/page" }]);
  const s = await begin(page, context);
  await visit(s, "/overview?view=table");
  await waitContent(page, "overview");
  // gateway-logd 刚起来时头几秒还没有格子：点「立即刷新」等到有数
  await expect
    .poll(async () => {
      await page.getByRole("button", { name: "立即刷新" }).click();
      return await kpi(page, "requests").locator(".kpi-value").innerText();
    }, { timeout: 40_000, intervals: [2000] })
    .not.toBe("没有数据");
  // 同一时刻读一遍口：流量没有在变（没有新请求），两边相等
  await expect
    .poll(async () => {
      const api = (await apiGet<any>(request, `/stats?since=${new Date(Date.now() - 3600_000).toISOString()}&callers=5`)).body;
      return api.summary.requests === nums(await kpi(page, "requests").locator(".kpi-value").innerText());
    }, { timeout: 40_000, intervals: [2000] })
    .toBe(true);
  // 后端表里有这一批的后端，调用方里有人
  await expect(page.locator('tr[data-backend="be-page"]')).toBeVisible({ timeout: 40_000 });
  await expect(page.locator("section[aria-labelledby=callers-h] tbody tr").first()).toBeVisible();
  await expect(page.locator(".kpi-note").first()).toHaveText(/数据到 \d\d:\d\d/);
  // 进程里的两个池只有一个 logd：「需要处理」里没有日志收集的事
  await expect(page.locator('li.attn[data-kind="log_collection_down"]')).toHaveCount(0);
  await expectClean(s);
});

test("the request page's class counts are the same numbers as walking the list gives", async ({ page, context, request }) => {
  const s = await begin(page, context);
  const asked: string[] = [];
  page.on("request", (r) => {
    if (r.url().includes("/v1/stats")) asked.push(r.url());
  });
  await visit(s, "/requests?pool=ingress");
  await waitContent(page, "requests");
  await expect(page.locator('[data-count="all"]')).toBeVisible({ timeout: 20_000 });
  const q = new URL(asked.at(-1)!).searchParams;
  const since = q.get("since")!;
  const until = q.get("until")!;
  const total = nums(await page.locator('[data-count="all"]').innerText());
  let sum = 0;
  for (const cls of ["ok", "blocked", "upstream_error", "unauthenticated", "other"]) {
    const shown = nums(await page.locator(`[data-count="${cls}"]`).innerText());
    // 页面查列表用的就是这个 since 与 until（列表的 until 是点击那一刻，条数那一次的 until 取整到分钟，没有新请求时一样）
    let walked = 0;
    let cursor = "";
    for (let i = 0; i < 500; i++) {
      const r = await apiGet<any>(request, `/requests?pool=ingress&since=${encodeURIComponent(since)}&until=${encodeURIComponent(until)}&class=${cls}&page_size=200${cursor ? `&cursor=${cursor}` : ""}`);
      expect(r.status).toBe(200);
      walked += r.body.requests.length;
      if (!r.body.next_cursor) break;
      cursor = r.body.next_cursor;
    }
    expect(shown, `class ${cls}: the button vs walking the list`).toBe(walked);
    sum += shown;
  }
  expect(sum).toBe(total);
  // 带搜索词：不显示条数
  await page.getByRole("searchbox").fill("page-caller");
  await page.keyboard.press("Enter");
  await expect(page.locator("[data-count]")).toHaveCount(0);
  await expectClean(s);
});

test("gateway-logd killed: the four numbers say 'no data' and why, not 0; it comes back when logd does", async ({ page, context, request }) => {
  test.setTimeout(120_000);
  const s = await begin(page, context);
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await expect.poll(async () => {
    await page.getByRole("button", { name: "立即刷新" }).click();
    return await kpi(page, "requests").locator(".kpi-value").innerText();
  }, { timeout: 40_000, intervals: [2000] }).not.toBe("没有数据");
  await stopLogd(request, "kill");
  // 架子里 10 秒没动就算没在跑；页面每 30 秒刷新，这里点「立即刷新」
  await expect
    .poll(
      async () => {
        await page.getByRole("button", { name: "立即刷新" }).click();
        return await kpi(page, "requests").locator(".kpi-value").innerText();
      },
      { timeout: 60_000, intervals: [3000] },
    )
    .toBe("没有数据");
  for (const id of ["success", "p95", "blocked"]) await expect(kpi(page, id).locator(".kpi-value")).toHaveText("没有数据");
  await expect(page.getByText(/日志收集 \d+ (秒|分钟)前停了/).first()).toBeVisible();
  await expect(page.locator('li.attn[data-kind="log_collection_down"]')).toHaveCount(1);
  await expect(page.locator('li.attn[data-kind="log_collection_down"] .attn-title')).toContainText("ingress");
  await expect(page.locator("section[aria-labelledby=backends-h]")).toHaveCount(0);
  await startLogd(request);
  await expect
    .poll(
      async () => {
        await page.getByRole("button", { name: "立即刷新" }).click();
        return await kpi(page, "requests").locator(".kpi-value").innerText();
      },
      { timeout: 40_000, intervals: [2000] },
    )
    .not.toBe("没有数据");
  await expect(page.locator('li.attn[data-kind="log_collection_down"]')).toHaveCount(0);
  await expectClean(s, { networkNoise: true });
});
