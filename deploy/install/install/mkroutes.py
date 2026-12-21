#!/usr/bin/env python3
"""OpenAPI 3.x 文档 → 入口编译规格里「一个后端」的 routes。只用标准库。

    mkroutes.py --openapi <openapi.json> --backend <key> --spec <入口规格.json> --out <新规格.json> [选择] [字段]
    mkroutes.py --openapi <openapi.json> --backend <key> --fragment-out <片段.json>           [选择] [字段]

只写 routes，别的不替规格发明：后端本身（hostname、audiences、upstream_*、max_request_body……）要已经在规格的 backends 里
（`--spec` 时核对）。这个后端原有的 routes 整批换成新生成的，别的后端的 routes 和规格的其余部分一个字节不动：
新生成的放在这个后端原来第一条路由的位置，原来没有就放在末尾；规格文件的写法（缩进、结尾换行）要能被原样复现，
否则拒绝（退出码 2），不替人重排整份文件（`--reformat` 明说同意重排）。`--fragment-out` 写 `{"routes": [...]}`，不读规格。

选择（路径按段匹配，不按字符前缀）：
  --include PREFIX          只要这个前缀下的路径（可重复，缺省全部）
  --exclude-prefix PREFIX   去掉这个前缀下的路径（可重复）
  --exclude-segment NAME    去掉任何一段恰好等于 NAME 的路径（可重复；「/api/v1 之后任何位置的 /admin/」就是 --exclude-segment admin）
  --exclude-regex RE        去掉整条路径匹配 RE（re.search，可重复）
例：/api/v1 下除管理和 /api/v1/users 之外的业务接口：
  --include /api/v1 --exclude-prefix /api/v1/admin --exclude-prefix /api/v1/users --exclude-segment admin

路由字段：
  intent_id、route_id   由后端 key 和 OpenAPI 路径确定地推出（key + 路径的名字 + 路径原文的 SHA-256 前 8 位）：只取决于这条路径，
                        文档里增删别的路径不改它；两条不同路径撞了前 8 位就拒绝，不悄悄改
  allowed_methods       这条路径上 OpenAPI 写了的方法里编译器收的那些（GET HEAD POST PUT PATCH DELETE OPTIONS），按固定顺序；
                        TRACE 之类编译器不收的方法跳过并列出，路径上一个能收的方法也没有则整条路径被拒
  --api-asset-ref       缺省 apiasset:idp-gateway/<key>/v1
  --authz-profile       缺省 public-oidc-jwt-v1
  --approval-ref        缺省 APPROVAL-PENDING-<KEY 大写，- 换成 ->（占位，与规格里已有的写法一样；真的审批号由所有者给）
  --policy-bundle-ref   缺省 policy:ingress-standard-v1
  --transport           缺省 HTTP；expected_generation 恒为 0
模板段 {name}：整段才行；名字按编译器的 [a-z][a-z0-9_]{0,31} 规整（小写，其余字符换成 _，不以字母开头加 p，同一条路径里重名加 _2…）。
规整只发生在规格里，不改调用方发的路径。

编译器表达不了的路径：根路径 /，空段，模板不是整段（{a}.json、x{a}），字面段含 [A-Za-z0-9._~-] 之外的字符或以点开头，
同一后端同一方法下形状相同的两条路径（只留排序在前的）。默认遇到被选中的这类路径就一条都不写、退出码 3，每条写明路径和原因；
`--skip-inexpressible` 把它们跳过、逐条列出，写其余的。被选择规则排除的路径总数和原因按规则分组数出来，`--verbose` 或 `--report` 逐条列出。

退出码：0 写了；2 参数、输入或规格有问题，什么也没写；3 没有写：被选中的路径里有表达不了的（没给 --skip-inexpressible），或者选不出一条路由。
输出是确定的：同样的输入同样的字节；路由按 logical_path 排序。
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import sys
import tempfile

SUPPORTED = ['GET', 'HEAD', 'POST', 'PUT', 'PATCH', 'DELETE', 'OPTIONS']
HTTP_KEYS = {'get', 'put', 'post', 'delete', 'options', 'head', 'patch', 'trace'}
LITERAL = re.compile(r'^[A-Za-z0-9_~-][A-Za-z0-9._~-]*$')      # internal/routecompile/domain/ingress.go：字面段，不以点开头
KEY = re.compile(r'^[a-z][a-z0-9-]{1,31}$')
ROUTE_ID_BODY_MAX = 64
ROUTE_FIELDS = ['intent_id', 'route_id', 'backend', 'logical_path', 'allowed_methods', 'api_asset_ref', 'authz_profile', 'approval_ref',
                'expected_generation', 'transport', 'policy_bundle_ref']


class Refuse(Exception):
    """表达不了：带着原因。"""


def die(message: str, code: int = 2):
    print(f'mkroutes: {message}', file=sys.stderr)
    sys.exit(code)


def template_name(raw: str, taken: set[str]) -> str:
    name = re.sub(r'[^a-z0-9_]', '_', raw.lower())
    if not name or not name[0].isalpha():
        name = 'p' + name
    name = name[:32]
    candidate, n = name, 1
    while candidate in taken:
        n += 1
        suffix = f'_{n}'
        candidate = name[:32 - len(suffix)] + suffix
    taken.add(candidate)
    return candidate


def logical_path(path: str) -> str:
    """OpenAPI 路径 → 入口规格的 logical_path；表达不了就 raise Refuse。"""
    if not path.startswith('/'):
        raise Refuse('路径不以 / 开头')
    if path == '/':
        raise Refuse('根路径 /：编译器要求 / 后面至少有一段')
    body = path[1:]
    trailing = body.endswith('/')
    if trailing:
        body = body[:-1]
    taken: set[str] = set()
    out = []
    for part in body.split('/'):
        if part == '':
            raise Refuse('有空的路径段（连续的 /）')
        if '{' in part or '}' in part:
            m = re.fullmatch(r'\{([^{}/]+)\}', part)
            if not m:
                raise Refuse(f'路径段 {part!r} 的参数不是整段（编译器只收整段的 {{name}}）')
            out.append('{' + template_name(m.group(1), taken) + '}')
        elif LITERAL.match(part):
            out.append(part)
        else:
            raise Refuse(f'路径段 {part!r} 含 [A-Za-z0-9._~-] 之外的字符或以点开头')
    return '/' + '/'.join(out) + ('/' if trailing else '')


def shape(lp: str) -> str:
    return re.sub(r'\{[a-z][a-z0-9_]*\}', '{}', lp)


def slug(path: str) -> str:
    text = re.sub(r'[^a-z0-9]+', '-', path.lower()).strip('-')
    return text or 'root'


def ids(key: str, path: str) -> tuple[str, str]:
    digest = hashlib.sha256(path.encode('utf-8')).hexdigest()[:8]
    room = ROUTE_ID_BODY_MAX - len(key) - len(digest) - 2
    name = slug(path)[:room].strip('-')
    body = f'{key}-{name}-{digest}' if name else f'{key}-{digest}'
    return 'gwi-' + body, body


class Selection:
    def __init__(self, include, exclude_prefix, exclude_segment, exclude_regex):
        self.include = [self.norm(p) for p in include]
        self.exclude_prefix = [self.norm(p) for p in exclude_prefix]
        self.exclude_segment = list(exclude_segment)
        self.exclude_regex = [(r, re.compile(r)) for r in exclude_regex]

    @staticmethod
    def norm(prefix: str) -> str:
        if not prefix.startswith('/'):
            die(f'前缀要以 / 开头：{prefix!r}')
        return prefix.rstrip('/') or '/'

    @staticmethod
    def under(path: str, prefix: str) -> bool:
        return prefix == '/' or path == prefix or path.startswith(prefix + '/')

    def verdict(self, path: str) -> str | None:
        """None 是选中，否则是排除它的那条规则。"""
        if self.include and not any(self.under(path, p) for p in self.include):
            return '不在任何 --include 前缀下'
        for p in self.exclude_prefix:
            if self.under(path, p):
                return f'--exclude-prefix {p}'
        segments = path.split('/')
        for name in self.exclude_segment:
            if name in segments:
                return f'--exclude-segment {name}'
        for text, rx in self.exclude_regex:
            if rx.search(path):
                return f'--exclude-regex {text}'
        return None


def load_json(path: str, what: str):
    try:
        with open(path, 'rb') as handle:
            raw = handle.read()
        return raw, json.loads(raw)
    except (OSError, ValueError) as exc:
        die(f'读不了 {what} {path}：{exc}')


def render_variants(doc):
    for indent in (2, 1, 4):
        for newline in ('\n', ''):
            yield indent, newline, json.dumps(doc, indent=indent, ensure_ascii=False) + newline


def generate(openapi: dict, key: str, selection: Selection, fields: dict, skip_inexpressible: bool):
    paths = openapi.get('paths')
    if not isinstance(paths, dict) or not paths:
        die('OpenAPI 文档没有 paths')
    excluded: dict[str, list[str]] = {}
    refused: list[tuple[str, str]] = []
    method_notes: list[tuple[str, str]] = []
    candidates = []
    for path in sorted(paths):
        why = selection.verdict(path)
        if why:
            excluded.setdefault(why, []).append(path)
            continue
        item = paths[path]
        if not isinstance(item, dict):
            refused.append((path, '路径项不是对象'))
            continue
        ops = [k for k in item if k.lower() in HTTP_KEYS]
        methods = []
        for op in ops:
            upper = op.upper()
            if upper in SUPPORTED:
                methods.append(upper)
            else:
                method_notes.append((path, f'方法 {upper} 编译器不收，这个方法没有登记'))
        if not methods:
            refused.append((path, '没有编译器收的方法（OpenAPI 在这条路径上写的方法都不在 GET HEAD POST PUT PATCH DELETE OPTIONS 里，或一个方法也没写）'))
            continue
        try:
            lp = logical_path(path)
        except Refuse as exc:
            refused.append((path, str(exc)))
            continue
        candidates.append((lp, path, sorted(set(methods), key=SUPPORTED.index)))
    candidates.sort(key=lambda c: (c[0], c[1]))
    seen: dict[tuple[str, str], str] = {}
    routes, used_ids = [], {}
    for lp, path, methods in candidates:
        sh = shape(lp)
        clash = [(m, seen[(sh, m)]) for m in methods if (sh, m) in seen]
        if clash:
            refused.append((path, f'与 {clash[0][1]} 同一个形状（{sh}）且都有 {clash[0][0]}：编译器不收同一后端同一方法下形状相同的两条路由，留了排序在前的'))
            continue
        intent_id, route_id = ids(key, path)
        if route_id in used_ids:
            die(f'{path} 与 {used_ids[route_id]} 的路由 id 撞了（{route_id}）：没有写任何东西')
        used_ids[route_id] = path
        for m in methods:
            seen[(sh, m)] = path
        routes.append({
            'intent_id': intent_id, 'route_id': route_id, 'backend': key, 'logical_path': lp, 'allowed_methods': methods,
            'api_asset_ref': fields['api_asset_ref'], 'authz_profile': fields['authz_profile'], 'approval_ref': fields['approval_ref'],
            'expected_generation': 0, 'transport': fields['transport'], 'policy_bundle_ref': fields['policy_bundle_ref'],
        })
    return routes, excluded, refused, method_notes


def write_atomic(path: str, text: str):
    directory = os.path.dirname(os.path.abspath(path))
    fd, tmp = tempfile.mkstemp(dir=directory, prefix='.mkroutes-')
    try:
        with os.fdopen(fd, 'w', encoding='utf-8') as handle:
            handle.write(text)
        if os.path.exists(path):
            os.chmod(tmp, os.stat(path).st_mode & 0o7777)
        else:
            os.chmod(tmp, 0o644)
        os.replace(tmp, path)
    except BaseException:
        if os.path.exists(tmp):
            os.unlink(tmp)
        raise


def main(argv) -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--openapi', required=True)
    ap.add_argument('--backend', required=True)
    ap.add_argument('--spec')
    ap.add_argument('--out')
    ap.add_argument('--fragment-out')
    ap.add_argument('--include', action='append', default=[])
    ap.add_argument('--exclude-prefix', action='append', default=[])
    ap.add_argument('--exclude-segment', action='append', default=[])
    ap.add_argument('--exclude-regex', action='append', default=[])
    ap.add_argument('--api-asset-ref')
    ap.add_argument('--authz-profile', default='public-oidc-jwt-v1')
    ap.add_argument('--approval-ref')
    ap.add_argument('--policy-bundle-ref', default='policy:ingress-standard-v1')
    ap.add_argument('--transport', default='HTTP', choices=['HTTP', 'GRPC'])
    ap.add_argument('--skip-inexpressible', action='store_true')
    ap.add_argument('--reformat', action='store_true')
    ap.add_argument('--report')
    ap.add_argument('--verbose', action='store_true')
    a = ap.parse_args(argv[1:])
    if not KEY.match(a.backend):
        die(f'后端 key 要符合 {KEY.pattern}：{a.backend!r}')
    if bool(a.fragment_out) == bool(a.spec):
        die('要么 --spec 加 --out，要么 --fragment-out，二选一')
    if a.spec and not a.out:
        die('--spec 要配 --out（要原地改就把 --out 写成同一个文件）')
    if a.fragment_out and a.out:
        die('--fragment-out 不与 --out 同用')
    for rx in a.exclude_regex:
        try:
            re.compile(rx)
        except re.error as exc:
            die(f'--exclude-regex {rx!r} 不是合法的正则：{exc}')
    fields = {
        'api_asset_ref': a.api_asset_ref or f'apiasset:idp-gateway/{a.backend}/v1',
        'authz_profile': a.authz_profile,
        'approval_ref': a.approval_ref or 'APPROVAL-PENDING-' + a.backend.upper(),
        'policy_bundle_ref': a.policy_bundle_ref, 'transport': a.transport,
    }
    _, openapi = load_json(a.openapi, 'OpenAPI 文档')
    if not isinstance(openapi, dict) or not str(openapi.get('openapi', '')).startswith('3.'):
        die(f'{a.openapi} 不是 OpenAPI 3.x 文档（缺 openapi: 3.…）')

    spec = raw_spec = None
    if a.spec:
        raw_spec, spec = load_json(a.spec, '规格')
        if not isinstance(spec, dict) or spec.get('traffic_class') != 'INGRESS' or not isinstance(spec.get('routes'), list):
            die(f'{a.spec} 不是入口编译规格（traffic_class 要是 INGRESS，要有 routes）')
        if a.backend not in [b.get('key') for b in spec.get('backends') or [] if isinstance(b, dict)]:
            die(f'规格的 backends 里没有 {a.backend!r}：后端本身（hostname、audiences、upstream_*……）归你写，这里只写它的 routes')
        if not a.reformat and raw_spec.decode('utf-8') not in {text for _, _, text in render_variants(spec)}:
            die(f'{a.spec} 的写法不是 json.dumps(indent=1/2/4, ensure_ascii=False) 加或不加结尾换行：写出来会改动无关的字节。'
                '先自己整理成那种写法，或明说 --reformat')

    selection = Selection(a.include, a.exclude_prefix, a.exclude_segment, a.exclude_regex)
    routes, excluded, refused, method_notes = generate(openapi, a.backend, selection, fields, a.skip_inexpressible)

    total_excluded = sum(len(v) for v in excluded.values())
    print(f'mkroutes: {len(openapi["paths"])} 条路径：选中 {len(openapi["paths"]) - total_excluded}，'
          f'被选择规则排除 {total_excluded}，其中编译器表达不了 {len(refused)}；路由 {len(routes)} 条，'
          f'方法 {sum(len(r["allowed_methods"]) for r in routes)} 个', file=sys.stderr)
    for rule, items in sorted(excluded.items()):
        print(f'mkroutes: 排除 {len(items)} 条：{rule}' + ('：' + ' '.join(items) if a.verbose else ''), file=sys.stderr)
    for path, why in refused:
        print(f'mkroutes: 表达不了 {path}：{why}', file=sys.stderr)
    for path, why in method_notes:
        print(f'mkroutes: {path}：{why}', file=sys.stderr)
    if a.report:
        write_atomic(a.report, json.dumps({'backend': a.backend, 'routes': len(routes), 'excluded_by_rule': excluded,
                                           'inexpressible': [{'path': p, 'reason': r} for p, r in refused],
                                           'methods_skipped': [{'path': p, 'reason': r} for p, r in method_notes]},
                                          indent=2, ensure_ascii=False) + '\n')
    if refused and not a.skip_inexpressible:
        print(f'mkroutes: 被选中的路径里有 {len(refused)} 条表达不了，什么也没写；去掉它们（--exclude-*）或明说 --skip-inexpressible', file=sys.stderr)
        return 3
    if not routes:
        print('mkroutes: 选不出一条路由，什么也没写', file=sys.stderr)
        return 3

    if a.fragment_out:
        write_atomic(a.fragment_out, json.dumps({'routes': routes}, indent=2, ensure_ascii=False) + '\n')
        print(f'mkroutes: 写了 {a.fragment_out}', file=sys.stderr)
        return 0

    old = spec['routes']
    at = next((i for i, r in enumerate(old) if isinstance(r, dict) and r.get('backend') == a.backend), len(old))
    kept_before = [r for r in old[:at] if not (isinstance(r, dict) and r.get('backend') == a.backend)]
    kept_after = [r for r in old[at:] if not (isinstance(r, dict) and r.get('backend') == a.backend)]
    spec['routes'] = kept_before + routes + kept_after
    if a.reformat:
        text = json.dumps(spec, indent=2, ensure_ascii=False) + '\n'
    else:
        indent, newline = next((i, n) for i, n, t in render_variants(json.loads(raw_spec)) if t == raw_spec.decode('utf-8'))
        text = json.dumps(spec, indent=indent, ensure_ascii=False) + newline
    write_atomic(a.out, text)
    print(f'mkroutes: 写了 {a.out}（后端 {a.backend} 原有 {len(old) - len(kept_before) - len(kept_after)} 条路由换成 {len(routes)} 条）', file=sys.stderr)
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
