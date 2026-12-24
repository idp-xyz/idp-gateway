"""The customer documentation page that keeps itself up to date (docs/adr/ADR-0044.md, deploy/install/install/docs_site.py).

- The page is byte for byte the one the console writes: both sides build tests/contracts/docs_site/page.html from the same
  sample (the other half is console/tests/docssite.spec.ts).
- Whatever goes wrong, the page that is online stays, and the reason is written for the console in the form it accepts.
"""
import importlib.util
import json
import re
import tempfile
import types
import unittest
from datetime import date
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SAMPLE = Path(__file__).resolve().parent / "docs_site"
SCRIPT = ROOT / "deploy/install/install/docs_site.py"
spec = importlib.util.spec_from_file_location("docs_site", SCRIPT)
docs_site = importlib.util.module_from_spec(spec)
spec.loader.exec_module(docs_site)

NOW = 1_798_000_000.0


def read(name):
    return (SAMPLE / name).read_text(encoding="utf-8")


class DocsSite(unittest.TestCase):
    maxDiff = 2000

    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.dir = Path(temp.name)
        (self.dir / "status").mkdir()
        self.write_source(json.loads(read("source.json")))
        self.openapi = read("openapi.json")
        self.reads = 0
        self.args = types.SimpleNamespace(source=str(self.dir / "source.json"), status_dir=str(self.dir / "status"), out=str(self.dir / "index.html"),
                                          api_base="https://api.idp.test", token_url="https://gk.idp.test/oauth2/token", openapi={"orders": "http://127.0.0.1:1/openapi.json"})

    def write_source(self, doc):
        (self.dir / "source.json").write_text(json.dumps(doc, ensure_ascii=False), encoding="utf-8")

    def look(self, after=0.0):
        def fetch(_app, _url):
            self.reads += 1
            if isinstance(self.openapi, Exception):
                raise self.openapi
            return self.openapi.encode()
        code = docs_site.look(self.args, now=NOW + after, read=fetch)
        return code, json.loads((self.dir / "status/status.json").read_text(encoding="utf-8"))

    def page(self):
        path = self.dir / "index.html"
        return path.read_text(encoding="utf-8") if path.exists() else None

    def test_the_page_is_the_one_the_console_writes(self):
        page, count, bare = docs_site.build(json.loads(read("source.json")), self.args, date(2026, 12, 24), read=lambda *_: read("openapi.json").encode())
        self.assertEqual(page, read("page.html"))
        self.assertEqual((count, bare), (21, ["billing"]))

    def test_the_sample_page_says_nothing_it_should_not(self):
        page = read("page.html")
        self.assertNotIn("localhost", page)
        self.assertNotIn("/internal/reset", page)  # 网关没有开放的
        self.assertNotIn("<script", page)
        self.assertNotIn("<img", page)

    def test_first_run_writes_then_leaves_an_unchanged_page_alone(self):
        code, status = self.look()
        self.assertEqual(code, 0)
        self.assertEqual({k: status[k] for k in ("state", "release", "operations", "bare")}, {"state": "ok", "release": 23, "operations": 21, "bare": ["billing"]})
        first, stamp = self.page(), (self.dir / "index.html").stat().st_mtime_ns
        # 两分钟后：什么也没变，不再去读应用的接口说明
        _, again = self.look(120)
        self.assertEqual(self.reads, 1)
        self.assertEqual(again["written_at"], status["written_at"])
        self.assertNotEqual(again["checked_at"], status["checked_at"])
        # 过了一小时再读一遍；内容一样，网上的文件不动，写着的日期也不动
        self.look(3 * 86400)
        self.assertEqual(self.reads, 2)
        self.assertEqual((self.page(), (self.dir / "index.html").stat().st_mtime_ns), (first, stamp))

    def test_a_new_release_replaces_the_page_at_once(self):
        self.look()
        source = json.loads(read("source.json"))
        source["release"] = 24
        source["routes"] = [r for r in source["routes"] if r["path"] != "/v1/health"]
        self.write_source(source)
        code, status = self.look(120)
        self.assertEqual((code, status["release"], status["operations"]), (0, 24, 20))
        self.assertNotIn("/v1/health", self.page())
        self.assertEqual((self.dir / "index.html").stat().st_mode & 0o777, 0o644)
        self.assertEqual([p.name for p in self.dir.iterdir() if p.name.startswith(".docs-")], [])

    def test_a_page_somebody_changed_by_hand_is_written_again(self):
        self.look()
        (self.dir / "index.html").write_text("by hand", encoding="utf-8")
        self.look(120)
        self.assertIn("接口文档", self.page())

    def test_every_failure_keeps_the_page_and_says_why(self):
        self.look()
        online = self.page()
        good = json.loads(read("openapi.json"))
        only = lambda paths: json.dumps({**good, "paths": paths})
        inside = {"/v1/health": {"get": {"summary": "x", "description": "先调 http://10.1.2.3/x"}}}
        for reason, app, openapi in (
            ("openapi_unreadable", "orders", docs_site.Stop("openapi_unreadable", "orders")),
            ("openapi_invalid", "orders", "not json"),
            ("openapi_invalid", "orders", '{"swagger": "2.0"}'),
            ("openapi_invalid", "orders", '{"openapi": "3.0.0", "paths": {"/a": {"get": {"x": NaN}}}}'),
            ("nothing_matched", "orders", only({"/elsewhere": {"get": {}}})),
            ("inside_address", "orders", only(inside)),
        ):
            with self.subTest(reason):
                self.openapi = openapi
                code, status = self.look(7200)
                self.assertEqual((code, status["state"], status["reason"], status["app"], status["release"]), (1, "failed", reason, app, 23))
                self.assertEqual(self.page(), online)
        # 一直不成：从第一次不成的时候算起；好了就没有这一项
        self.assertEqual(self.look(9000)[1]["since"], self.look(9900)[1]["since"])
        self.openapi = read("openapi.json")
        self.assertNotIn("since", self.look(10000)[1])

    def test_a_broken_interface_list_and_a_folder_that_cannot_be_written(self):
        self.look()
        online = self.page()
        for bad in ("", "[]", '{"v": 2}', json.dumps({**json.loads(read("source.json")), "release": 0}), json.dumps({**json.loads(read("source.json")), "apps": [{"app": "../x"}]})):
            (self.dir / "source.json").write_text(bad, encoding="utf-8")
            self.assertEqual(self.look(120)[1]["reason"], "source_unreadable")
        (self.dir / "source.json").unlink()
        self.assertEqual(self.look(120)[1]["reason"], "source_unreadable")
        self.assertEqual(self.page(), online)
        self.write_source(json.loads(read("source.json")))
        self.args.out = str(self.dir / "nowhere/index.html")
        self.assertEqual(self.look(240)[1]["reason"], "write_failed")

    def test_only_complete_https_addresses_and_loopback_documents_are_taken(self):
        base = ["--source", "s", "--status-dir", "d", "--out", "o", "--api-base", "https://api.idp.test", "--token-url", "https://gk.idp.test/t"]
        for more in (["--api-base", "http://api.idp.test"], ["--token-url", "https://gk.idp.test/t?x=1"], ["--openapi", "orders=http://10.0.0.1:80/x"],
                     ["--openapi", "orders=https://example.com/x"], ["--openapi", "orders"], ["--openapi", "a=http://127.0.0.1:1/x", "--openapi", "a=http://127.0.0.1:2/x"]):
            with self.subTest(more), self.assertRaises(SystemExit) as stop, open("/dev/null", "w") as quiet:
                import contextlib
                with contextlib.redirect_stderr(quiet):
                    docs_site.main(base + more)
            self.assertEqual(stop.exception.code, 2)

    def test_the_reasons_are_the_same_in_the_program_the_console_the_contract_and_the_words(self):
        want = sorted(docs_site.REASONS)
        go = re.search(r"DocsReasons = \[\]string\{(.*?)\}", (ROOT / "internal/opsconsole/domain/docs.go").read_text(encoding="utf-8"), re.S)
        self.assertEqual(sorted(re.findall(r'"(\w+)"', go.group(1))), want)
        words = re.search(r"const DOCS_REASON: Record<DocsReason, string> = \{(.*?)\n\};", (ROOT / "console/src/wording.ts").read_text(encoding="utf-8"), re.S)
        self.assertEqual(sorted(re.findall(r"^  (\w+):", words.group(1), re.M)), want)
        import yaml
        schema = yaml.safe_load((ROOT / "contracts/console/openapi.yaml").read_text(encoding="utf-8"))["components"]["schemas"]["DocsStatus"]
        self.assertEqual(sorted(schema["properties"]["reason"]["enum"]), want)
        self.assertEqual(sorted(re.findall(r"Stop\('(\w+)'", SCRIPT.read_text(encoding="utf-8")) and set(re.findall(r"Stop\('(\w+)'", SCRIPT.read_text(encoding="utf-8")))), want)


if __name__ == "__main__":
    unittest.main()
