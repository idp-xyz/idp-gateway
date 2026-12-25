// 接口权限（docs/adr/ADR-0045.md）对着真的进程走一遍：在页面上只给读的，真的限流服务就拦下写的；从被拒的请求当场开通，下一个就过；修改记录里有两边的记录。
// 排在 09 前面：09-pooldetail 最后会停掉入口池看守的操作员口，之后读不到接口。
import { expect, test } from "@playwright/test";
import { apiGet, begin, eventsWith, fileText, traffic, visit, waitContent } from "./support";

const POOL = "ingress";
const WHO = "access-client";
type Route = { method: string; path: string; app: string; route_id?: string };

test("reads only for one customer: the limiter refuses the write, one click from the refusal opens it, and it is all on record", async ({ page, context, request }) => {
  const list = (await apiGet<{ current: number }>(request, `/pools/releases?pool=${POOL}`)).body;
  const routes = (await apiGet<{ routes: Route[] }>(request, `/pools/release-routes?pool=${POOL}&release=${list.current}`)).body.routes.filter((r) => r.app === "orders");
  const write = routes.find((r) => r.method === "PUT")!;
  // 真的快照里，同一条路径的查和改是同一个编号
  expect(routes.find((r) => r.method === "GET" && r.path === write.path)!.route_id).toBe(write.route_id);
  const call = async (method: string, who = WHO) => (await traffic(request, [{ subject: who, tenant: "access-tenant", backend: "orders", route: write.route_id, method, path: write.path, count: 1 }]))[0];
  expect((await call("PUT")).status).toBe(200);

  const s = await begin(page, context);
  await visit(s, `/callers/access?pool=${POOL}&app=orders&kind=subject&who=${WHO}`);
  await waitContent(page, "access");
  const box = page.getByRole("checkbox", { name: `PUT ${write.path.replaceAll("{*}", "{…}")}`, exact: true });
  await expect(box).toBeChecked();
  const save = async (reason: string) => {
    await page.getByRole("button", { name: "保存…" }).click();
    await page.getByRole("dialog").getByLabel(/^理由/).fill(reason);
    await page.getByRole("dialog").getByRole("button", { name: "确认保存" }).click();
    await expect(page.getByRole("status").filter({ hasText: "已保存" })).toBeVisible();
  };
  await page.getByRole("button", { name: "只选读的" }).click();
  await save("access-real: reads only");

  // 令牌桶在日志之前判：被拒的不进额度，别的客户不受影响
  const refused = await call("PUT");
  expect(refused).toMatchObject({ status: 403, reason: "ROUTE_NOT_ALLOWED" });
  expect((await call("GET")).status).toBe(200);
  expect((await call("PUT", "access-other")).status).toBe(200);

  await expect.poll(async () => (await apiGet<{ requests: unknown[] }>(request, `/requests?pool=${POOL}&q=${refused.decision_id}&since=${new Date(Date.now() - 600_000).toISOString()}&until=${new Date().toISOString()}`)).body.requests.length, { timeout: 10_000 }).toBe(1);
  await visit(s, `/trouble?pool=${POOL}&who=${WHO}`);
  const card = page.getByRole("region", { name: "没有对它开通这个接口" });
  await expect(card).toContainText("access-real: reads only");
  await card.getByRole("link", { name: "只给它开通…" }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("接口权限");
  await expect(box).toBeChecked();
  await save("access-real: they need to change orders");
  expect((await call("PUT")).status).toBe(200);

  const events = await eventsWith(request, "access-real");
  expect(events.map((e) => [e.operation, e.target, e.result, !!e.limiter_record, !!e.console_record])).toEqual([
    ["grant.set", `subject:${WHO}@orders`, "ok", true, true],
    ["grant.set", `subject:${WHO}@orders`, "ok", true, true],
  ]);
  await visit(s, "/changes?kind=grant");
  await waitContent(page, "changes");
  await expect(page.getByText(`改了调用方 ${WHO} 在 orders 能调的接口`).first()).toBeVisible();

  // 去掉这一项：没有别的项管着它，又都能调了
  await visit(s, `/callers/access?pool=${POOL}&app=orders&kind=subject&who=${WHO}`);
  await page.getByRole("button", { name: "不再单独设…" }).click();
  await page.getByRole("dialog").getByLabel(/^理由/).fill("access-real: done");
  await page.getByRole("dialog").getByRole("button", { name: "确认去掉" }).click();
  await expect(page.getByRole("status").filter({ hasText: "已去掉" })).toBeVisible();
  expect(JSON.parse(await fileText(request, "grants")).entries).toEqual([]);
});
