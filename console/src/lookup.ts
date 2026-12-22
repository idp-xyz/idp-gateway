// 按编号找一条请求：人手里只有一个编号（应答头 X-Idp-Decision-Id、trace id），不知道它在哪个池、哪一天。
// 先在所有池里找最近 24 小时，一条也没有再找 7 天（读口一次最多 7 天）。同时最多读 4 个池，不一下子压到后端上。
import { getRequests, type RequestRow } from "./api";
import { pick } from "./requestwords";
import { hrefOf } from "./router";

const HOUR = 3600_000;
const AT_ONCE = 4;

export type Hit = { pool: string; row: RequestRow };
// partial：日志太多，只查了一部分的池；failed：没读成的池。有它们在，「没找到」就不是「没有」。
export type Found = { hits: Hit[]; days: 1 | 7; partial: string[]; failed: string[] };

export async function findById(id: string, pools: string[], alive: () => boolean = () => true): Promise<Found> {
  let out: Found = { hits: [], days: 1, partial: [], failed: [] };
  for (const days of [1, 7] as const) {
    out = { hits: [], days, partial: [], failed: [] };
    const now = Date.now();
    const since = new Date(now - days * 24 * HOUR + 60_000).toISOString();
    const until = new Date(now).toISOString();
    const rest = [...pools];
    const worker = async () => {
      for (let p = rest.shift(); p !== undefined && alive(); p = rest.shift()) {
        const r = await getRequests({ pool: p, q: id, since, until, page_size: 5 });
        if (!r.ok) out.failed.push(p);
        else {
          for (const row of r.data.requests) out.hits.push({ pool: p, row });
          if (r.data.requests.length === 0 && r.data.scan_limit_reached) out.partial.push(p);
        }
      }
    };
    await Promise.all(Array.from({ length: AT_ONCE }, worker));
    if (out.hits.length > 0 || !alive()) break;
  }
  // 新的在前；同一刻的按池清单的次序，不看哪个池先应答
  out.hits.sort((a, b) => (a.row.at < b.row.at ? 1 : a.row.at > b.row.at ? -1 : pools.indexOf(a.pool) - pools.indexOf(b.pool)));
  return out;
}

// 一条请求在地址里的名字：判定编号；没有判定行的用网关行的编号，再没有就用时间。
export const rowRef = (row: RequestRow): string => pick(row, "decision_id") || (row.gateway?.req_id ?? "") || row.at;

// 直达一条请求的地址：时间写成它前后那两分钟，过几天打开、发给别人打开，都还是这一条。
export function requestHref(pool: string, row: RequestRow): string {
  const from = Math.floor(Date.parse(row.at) / 60_000) * 60_000;
  return hrefOf("requests", { pool, range: "custom", since: new Date(from).toISOString(), until: new Date(from + 120_000).toISOString(), q: pick(row, "decision_id") || undefined, row: rowRef(row) });
}
