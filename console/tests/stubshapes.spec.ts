import { randomUUID } from "node:crypto";
import { expect, test, type APIRequestContext } from "@playwright/test";
import type { Overview, PoolReleases } from "../src/api";

// 替身后端的两种快照写法要和真的一样（宿主机上的池页因为替身两边都给 64 位、真的看守给 12 位，一条假警报没有被任何测试看到）：
//   看守的指标 idp_gateway_pool_release_info 的 snapshot 是前 12 位十六进制（internal/gatewayconfig/adapters/telemetry），控制台原样转出，id 是发布编号的字符串；
//   发布历史的 snapshot 是前 12 位，snapshot_id 是完整的 64 位十六进制，前者是后者的前缀。
// 对着真进程的同一条在 real/08c-poolpage.real.ts（架子里的看守读的是真的历史，报的是真的指标）。

const get = async (request: APIRequestContext, path: string, scenario: string) => {
  const r = await request.get(`/ops/v1/${path}`, { headers: { Cookie: `idp_stub=${scenario}.${randomUUID()}` } });
  return { status: r.status(), body: await r.json() };
};

const SCENARIOS = ["normal", "historyMismatch", "keeperStale", "poolDown", "empty", "quiet", "allAttention"];

for (const scenario of SCENARIOS) {
  test(`stub shapes (${scenario}): the keeper's snapshot is 12 hex characters and a prefix of the history's 64`, async ({ request }) => {
    const overview = (await get(request, "overview", scenario)).body as Overview;
    for (const pool of overview.pools) {
      const rel = pool.keeper.release;
      if (!rel) {
        expect(pool.keeper.health, pool.name).toBe("unreachable"); // 读不到看守才没有
        continue;
      }
      expect(rel.snapshot, `${pool.name} keeper snapshot`).toMatch(/^[0-9a-f]{12}$/);
      expect(rel.id, `${pool.name} keeper release id`).toMatch(/^[1-9][0-9]*$/);
      expect(typeof rel.id).toBe("string");
      const list = await get(request, `pools/releases?pool=${pool.name}`, scenario);
      if (list.status !== 200) continue;
      const releases = list.body as PoolReleases;
      for (const r of releases.releases) {
        expect(r.snapshot_id, `${pool.name} #${r.number}`).toMatch(/^[0-9a-f]{64}$/);
        expect(r.snapshot).toMatch(/^[0-9a-f]{12}$/);
        expect(r.snapshot_id.startsWith(r.snapshot)).toBe(true);
      }
      const current = releases.releases.find((r) => r.current);
      expect(current, pool.name).toBeTruthy();
      expect(rel.id).toBe(String(current!.number));
      // 同一份，只有 historyMismatch 里万邦池故意不是
      const same = current!.snapshot_id.startsWith(rel.snapshot);
      expect(same, `${pool.name}`).toBe(!(scenario === "historyMismatch" && pool.name === "wanbexpress"));
    }
  });
}
