// 纯函数：粘进来的是不是编号、直达一条请求的地址、出错的分级。
import { expect, test } from "@playwright/test";
import { idOf } from "../src/requestwords";
import { errorLevel } from "../src/wording";

test("what counts as an id: a decision id, a trace id, a request id, the trace id inside a traceparent; words do not", () => {
  expect(idOf("dec-356a192b7913")).toBe("dec-356a192b7913");
  expect(idOf('  "dec-356a192b7913", ')).toBe("dec-356a192b7913");
  expect(idOf("4bf92f3577b34da6a3ce929d0e0e4736")).toBe("4bf92f3577b34da6a3ce929d0e0e4736");
  expect(idOf("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")).toBe("4bf92f3577b34da6a3ce929d0e0e4736");
  expect(idOf("6f0c2a1e-8d3b-4e7a-9c15-2b7d4e9a0001")).toBe("6f0c2a1e-8d3b-4e7a-9c15-2b7d4e9a0001");
  for (const s of ["", "orders", "dec-", "acct-wanb-01", "/api/v2/orders", "4bf92f3577b34da6"]) expect(idOf(s), s).toBeNull();
});

test("a backend is judged only from 20 requests up: 5% is worth watching, 20% needs handling", () => {
  expect(errorLevel(19, 1)).toBe("");
  expect(errorLevel(20, 0.049)).toBe("");
  expect(errorLevel(20, 0.05)).toBe("watch");
  expect(errorLevel(20, 0.199)).toBe("watch");
  expect(errorLevel(20, 0.2)).toBe("action");
});
