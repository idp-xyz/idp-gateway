// 不需要浏览器的一组：请求头与正文怎么显示（src/bodieswords.ts）。
import { expect, test } from "@playwright/test";
import { contentTypeOf, headersText, indentJson, shapeOf, valuesOf } from "../src/bodieswords";

test("indentJson re-indents and keeps every literal as it was written", () => {
  const raw = '{"a":1.0,"b":[1,2,{"c":null}],"d":{},"e":[],"s":"x, y: {z}\\"q\\"","big":12345678901234567890,"t":true}';
  const out = indentJson(raw);
  expect(out).toContain('"a": 1.0'); // 1.0 不变成 1
  expect(out).toContain('"big": 12345678901234567890'); // 大数不丢精度
  expect(out).toContain('"d": {}');
  expect(out).toContain('"e": []');
  expect(out).toContain('"s": "x, y: {z}\\"q\\""'); // 字符串里的逗号、冒号、括号、转义不动
  expect(out.split("\n").length).toBeGreaterThan(10);
  expect(JSON.parse(out)).toEqual(JSON.parse(raw)); // 只改了空白
  expect(indentJson('{"a":[1,2]}')).toBe('{\n  "a": [\n    1,\n    2\n  ]\n}');
});

test("shapeOf: JSON, a form, text; a cut-off JSON is text", () => {
  expect(shapeOf('{"a":1}').kind).toBe("json");
  expect(shapeOf("[1,2]").kind).toBe("json");
  expect(shapeOf('{"a":"b').kind).toBe("text"); // 截断了：不是完整的 JSON
  const form = shapeOf("warehouse=WH-3&qty=12&note=a+b%3A+%E4%BA%8C", "application/x-www-form-urlencoded");
  expect(form.kind).toBe("form");
  if (form.kind === "form") {
    expect(form.rows).toEqual([{ key: "warehouse", value: "WH-3" }, { key: "qty", value: "12" }, { key: "note", value: "a b: 二" }]);
    expect(form.text).toBe("warehouse: WH-3\nqty: 12\nnote: a b: 二");
  }
  expect(shapeOf("a=1&b=2").kind).toBe("form"); // 没有声明类型，形状像表单
  expect(shapeOf("a=1&b=%E4%BA").kind).toBe("form"); // 截断在转义中间：不报错，原样
  expect(shapeOf("hello world = 1").kind).toBe("text");
  expect(shapeOf("authorization failed").kind).toBe("text");
  expect(shapeOf("2026-12-09").kind).toBe("text");
  expect(shapeOf("a=1&&b=2").kind).toBe("text");
  expect(shapeOf("").kind).toBe("text");
});

test("headers: repeated values, the content type, the copied text", () => {
  expect(valuesOf("a")).toEqual(["a"]);
  expect(valuesOf(["a", "b"])).toEqual(["a", "b"]);
  expect(contentTypeOf({ "content-type": ["application/json", "x"] })).toBe("application/json");
  expect(contentTypeOf(undefined)).toBe("");
  expect(headersText({ "x-forwarded-for": ["1.1.1.1", "2.2.2.2"], accept: "*/*" }, [{ name: "authorization", value: "Bearer ****ab [len 20]" }])).toBe(
    "x-forwarded-for: 1.1.1.1\nx-forwarded-for: 2.2.2.2\naccept: */*\nauthorization: Bearer ****ab [len 20]",
  );
});
