#!/usr/bin/env python3
"""客户文档页的自动更新（docs/adr/ADR-0044.md，systemd 单元 idp-gateway-ops-docs.service 的 ExecStart）：照控制台写的接口清单，
配上应用自己的接口说明，写出给客户看的那一页。只用标准库，没有任何凭证，不碰网关、不碰池。

    docs_site.py --source <接口清单> --status-dir <目录> --out <网页> --api-base https://… --token-url https://…
                 [--openapi 应用=http://127.0.0.1:端口/openapi.json ...]

接口清单（gateway-console --docs-source 写的）：在用的发布里有哪些应用和路由，和对谁都一样的限额。只用来测试的后端不在里面。
--openapi：这个应用自己的接口说明（OpenAPI 3，JSON），只读回环地址；没有给的应用只列方法和路径。

每两分钟起一次：清单没变、离上次读接口说明不到一小时，就只记一笔「看过了」；否则重写一遍，内容变了才换网上的文件（先写临时文件再改名）。
任何一步不成：网上那一页原样在，原因写进 <status-dir>/status.json，控制台读它（internal/opsconsole/domain/docs.go 核对写法）。

页面与控制台「下载文档站网页」（console/src/pages/onboard/{text,openapi,page}.ts）逐字节相同，两边用同一份样例核对：
tests/contracts/test_docs_site.py 与 console/tests/docssite.spec.ts。改一边就要改另一边。多做的只有一件：说明里写着本机地址
（http://localhost:8000/…，应用自动生成的文档常带出来）的，换成对外的地址；换完还有内部地址的就不发布。
退出码：0 写好了或没有变化；1 没换成。
"""
import argparse, hashlib, json, os, re, sys, tempfile, time, urllib.parse, urllib.request
from datetime import date, datetime, timezone

SOURCE_VERSION = 1
MAX_BYTES = 16 << 20
TIMEOUT = 15
REREAD_SECONDS = 3600
REASONS = ('source_unreadable', 'openapi_unreadable', 'openapi_invalid', 'nothing_matched', 'inside_address', 'write_failed')

STYLE = '''
:root{color-scheme:light dark;--bg:#fff;--soft:#f1f5f5;--line:#cfd9da;--text:#12221f;--dim:#50636a;--mark:#0b5870}
@media (prefers-color-scheme:dark){:root{--bg:#0f1a1d;--soft:#182629;--line:#33474d;--text:#e4ecec;--dim:#a6b7bb;--mark:#7cc4da}}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--text);font:16px/1.65 system-ui,"PingFang SC","Microsoft YaHei","Noto Sans CJK SC",sans-serif}
a{color:var(--mark)}
:focus-visible{outline:3px solid var(--mark);outline-offset:2px}
.page{display:grid;grid-template-columns:minmax(0,1fr);max-width:84rem;margin:0 auto;padding:1.5rem 1rem 4rem;gap:0 3rem}
header{border-bottom:2px solid var(--mark);margin-bottom:1rem}
h1{font-size:1.75rem;line-height:1.3;margin:0 0 .25rem}
h2{font-size:1.375rem;margin:2.5rem 0 .5rem}
h3{font-size:1.125rem;margin:2rem 0 .5rem}
h4{font-size:1.0625rem;margin:2rem 0 .5rem}
.op-name{font-size:1rem;margin:0;overflow-wrap:anywhere}
.part{font-size:.875rem;margin:1rem 0 .25rem;color:var(--dim)}
p{margin:.5rem 0;max-width:48rem}
.dim{color:var(--dim)}
nav ul{list-style:none;margin:0;padding:0}
nav a{display:block;padding:.25rem 0;text-decoration:none;overflow-wrap:anywhere;font-size:.875rem;line-height:1.5}
nav a:hover{text-decoration:underline}
nav ul ul{padding-left:.75rem;border-left:1px solid var(--line)}
nav summary{padding:.25rem 0;font-size:.875rem;line-height:1.5;cursor:pointer;overflow-wrap:anywhere}
code,pre{font-family:ui-monospace,Consolas,Menlo,monospace;font-size:.875rem}
pre{background:var(--soft);border:1px solid var(--line);border-radius:4px;padding:.75rem 1rem;overflow-x:auto;margin:.5rem 0;line-height:1.55}
.op{border-top:1px solid var(--line);padding:1.25rem 0}
.op-name code{font-size:1rem}
.verb{display:inline-block;min-width:4.5em;color:var(--mark);font-weight:700}
.wide{overflow-x:auto}
table{border-collapse:collapse;width:100%;font-size:.875rem;line-height:1.5}
th,td{text-align:left;vertical-align:top;padding:.375rem .75rem .375rem 0;border-bottom:1px solid var(--line)}
th{color:var(--dim);font-weight:600;white-space:nowrap}
th:last-child,td:last-child{min-width:6.5rem;overflow-wrap:anywhere}
main>h2:first-child{margin-top:.75rem}
@media (min-width:64rem){
.page{grid-template-columns:17rem minmax(0,1fr)}
header{grid-column:1/-1}
nav{position:sticky;top:1rem;align-self:start;max-height:calc(100vh - 2rem);overflow-y:auto}
}
@media print{nav{display:none}.page{display:block;padding:0}pre{white-space:pre-wrap}.op,tr,pre{break-inside:avoid}}
'''

# 报错的 code（ADR-0038），与 text.ts 的 ERROR_CODES 相同。
ERROR_CODES = [
    ['token_missing', '401', '没有带令牌'],
    ['token_expired', '401', '令牌过期了，重新取一个再试'],
    ['token_invalid', '401', '令牌不对，多半是受众（audience）不是这个应用的'],
    ['token_without_subject', '403', '令牌里没有写明是哪个客户端'],
    ['caller_blocked', '403', '这个客户端被停用了，联系我们'],
    ['route_not_allowed', '403', '这个接口没有对你开通，要用就联系我们'],
    ['api_not_found', '404', '地址里的应用名不对'],
    ['route_not_found', '404', '路径或方法不对，对照上面的接口'],
    ['body_too_large', '413', '请求的正文太大'],
    ['rate_limited', '429', '超过限额，等 Retry-After 秒再试'],
    ['bad_request', '400', '请求的格式读不懂'],
    ['service_unavailable', '502、503', '服务暂时连不上，稍后再试'],
    ['service_timeout', '504', '服务没有在时限内答，写操作先查结果再决定要不要重试'],
    ['gateway_error', '5xx', '网关出错，带上请求编号联系我们'],
]
PLAIN_ERRORS = [
    ['401', '没有带令牌、令牌过期，或者受众（audience）不是这个应用的'],
    ['403', '令牌里没有写明是哪个客户端，这个客户端被停用了，或者这个接口没有对你开通'],
    ['404', '路径或方法不对，对照上面的接口'],
    ['413', '请求的正文太大'],
    ['429', '超过限额，等 Retry-After 秒再试'],
    ['502、503、504', '服务暂时连不上或没有及时答；写操作先查结果再决定要不要重试'],
]
NOTES = {
    'secret': 'client_id 和 client_secret 会另外交给你们。client_secret 不要写进代码仓库，不要发到群里。',
    'token': '应答里 access_token 是令牌，expires_in 是它还能用多少秒。没到期就一直用同一个，不要每个请求都取。',
    'audience': '每个应用有自己的受众（audience），要各取一个令牌：',
    'limit': '超过时得到 429，应答头 Retry-After 是要等的秒数。',
    'shape': '网关答的错都是这个样子，应用自己答的错以应用的接口文档为准：',
    'sample': '{"error":{"code":"token_expired","message":"…"},"request_id":"…"}',
    'traced': '每个应答都有 X-Request-Id 头。找我们查问题时带上它，一次就能找到那个请求。',
    'untraced': '找我们查问题时，带上时间（精确到秒）、方法和路径。',
}


class Stop(Exception):
    """没换成；reason 是 REASONS 里的一个，app 是哪个应用。"""

    def __init__(self, reason, app='', why=''):
        super().__init__(why or reason)
        self.reason, self.app = reason, app


# ---- JavaScript 的几条规矩：两边写出来要一模一样 ----

JS_SPACE = '\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff'
ARRAY_INDEX = re.compile(r'(?:0|[1-9][0-9]{0,9})\Z', re.ASCII)


def obj(v):
    return v if isinstance(v, dict) else {}


def arr(v):
    return v if isinstance(v, list) else []


def text(v):
    return v.strip(JS_SPACE) if isinstance(v, str) else ''


def is_number(v):
    return isinstance(v, (int, float)) and not isinstance(v, bool)


def entries(o):
    """Object.entries 的次序：像数组下标的键按大小在前，别的按写下的次序。"""
    index = lambda k: ARRAY_INDEX.match(k) and int(k) < 2 ** 32 - 1
    return sorted(((k, v) for k, v in o.items() if index(k)), key=lambda kv: int(kv[0])) + [(k, v) for k, v in o.items() if not index(k)]


def number(v):
    """一个数写成 JavaScript 的样子。"""
    f = float(v)
    if f == int(f) and abs(f) < 1e21:
        return str(int(f))
    digits = repr(f)
    mantissa, _, exponent = digits.partition('e')
    if not exponent:
        return digits
    n = int(exponent)
    if -7 <= n < 0:  # JavaScript 到 1e-7 才用指数
        sign, mantissa = ('-', mantissa[1:]) if mantissa.startswith('-') else ('', mantissa)
        return sign + '0.' + '0' * (-n - 1) + mantissa.replace('.', '') if n > -7 else sign + mantissa + 'e-7'
    return f'{mantissa}e{"+" if n > 0 else "-"}{abs(n)}'


def js_string(v):
    """String(v)。"""
    if v is None: return 'null'
    if isinstance(v, bool): return 'true' if v else 'false'
    if is_number(v): return number(v)
    if isinstance(v, str): return v
    if isinstance(v, list): return ','.join('' if x is None else js_string(x) for x in v)
    return '[object Object]'


def stringify(v, pad=''):
    """JSON.stringify(v, null, 2)。"""
    inner = pad + '  '
    if isinstance(v, dict):
        rows = [f'{inner}{json.dumps(k, ensure_ascii=False)}: {stringify(x, inner)}' for k, x in entries(v)]
        return '{\n' + ',\n'.join(rows) + '\n' + pad + '}' if rows else '{}'
    if isinstance(v, list):
        return '[\n' + ',\n'.join(inner + stringify(x, inner) for x in v) + '\n' + pad + ']' if v else '[]'
    return json.dumps(v, ensure_ascii=False) if isinstance(v, str) else js_string(v)


def unique(items):
    return list(dict.fromkeys(items))


def by_unit(s):
    """按 UTF-16 码元比，和 JavaScript 的 < 一样。"""
    return s.encode('utf-16-be', 'surrogatepass')


def load_json(raw):
    def refuse(name): raise ValueError(name)
    return json.loads(raw, parse_constant=refuse)


# ---- 读接口说明：openapi.ts ----

METHODS = ('get', 'post', 'put', 'patch', 'delete', 'head', 'options')
MAX_DEPTH = 4
MAX_FIELDS = 200
WHERE = {'path': '路径', 'query': '查询', 'header': '请求头', 'cookie': 'Cookie'}
INSIDE = re.compile(r'\b(?:localhost|127\.\d+\.\d+\.\d+|10\.\d+\.\d+\.\d+|192\.168\.\d+\.\d+|172\.(?:1[6-9]|2\d|3[01])\.\d+\.\d+|[a-z0-9-]+\.(?:internal|svc|lan))\b', re.I | re.ASCII)
OWN_MACHINE = re.compile(r'https?://(?:localhost|127\.\d+\.\d+\.\d+)(?::\d+)?(?![\w.-])', re.I | re.ASCII)


def follow(root, v):
    at = obj(v)
    for _ in range(10):
        ref = at.get('$ref')
        if not isinstance(ref, str): break
        if not ref.startswith('#/'): return {}
        o = root
        for k in ref[2:].split('/'):
            o = obj(o).get(k.replace('~1', '/').replace('~0', '~'))
        at = obj(o)
    return at


def whole(root, v, depth=0):
    s = follow(root, v)
    parts = arr(s.get('allOf'))
    if not parts or depth > MAX_DEPTH: return s
    everything = [s] + [whole(root, p, depth + 1) for p in parts]
    out, properties, required = {}, {}, []
    for one in everything[1:] + [s]: out.update(one)
    for one in everything:
        properties.update(obj(one.get('properties')))
        required += arr(one.get('required'))
    return {**out, 'properties': properties, 'required': required}


def type_of(root, v, depth=0):
    s = whole(root, v)
    choice = arr(s.get('oneOf')) + arr(s.get('anyOf'))
    if choice and depth < MAX_DEPTH: return ' | '.join(unique(type_of(root, c, depth + 1) for c in choice))
    kind = s.get('type')
    named = ' | '.join(js_string(t) for t in kind if t != 'null') if isinstance(kind, list) else text(kind)
    truthy = lambda x: x is not None and x is not False and x != 0 and x != ''
    base = named or ('object' if truthy(s.get('properties')) else 'array' if truthy(s.get('items')) else 'string' if arr(s.get('enum')) else '')
    if base == 'array': return ((type_of(root, s.get('items'), depth + 1) if depth < MAX_DEPTH else '') or 'any') + '[]'
    return base + (f' ({text(s.get("format"))})' if base and text(s.get('format')) else '') or 'any'


def note_of(s, over=''):
    values = [js_string(x) for x in arr(s.get('enum')) if x is not None]
    longest = f'最长 {number(s["maxLength"])}' if is_number(s.get('maxLength')) else ''
    said = over or text(s.get('description'))
    if values or longest: said = re.sub(r'[.。;；]\Z', '', said)
    return '；'.join(p for p in (said, f'可以是 {"、".join(values[:20])}{" 等" if len(values) > 20 else ""}' if values else '', longest) if p)


def refs_of(v):
    return [r for r in (text(obj(x).get('$ref')) for x in [v] + arr(obj(v).get('allOf'))) if r]


def fields_of(root, v, prefix='', depth=1, out=None, inside=()):
    out = [] if out is None else out
    s = whole(root, v)
    within = list(inside) + refs_of(v)
    items = s.get('items')
    if type_of(root, s).endswith('[]') and items is not None and items is not False:
        return out if any(r in within for r in refs_of(items)) else fields_of(root, items, re.sub(r'\.\Z', '', prefix) + '[].', depth, out, within)
    must = [x for x in arr(s.get('required')) if isinstance(x, str)]
    for name, raw in entries(obj(s.get('properties'))):
        if len(out) >= MAX_FIELDS: break
        f = whole(root, raw)
        again = any(r in within for r in refs_of(raw) + refs_of(obj(raw).get('items')))
        note = note_of(f, text(obj(raw).get('description')))
        out.append({'name': prefix + name, 'where': '', 'required': name in must, 'type': type_of(root, f),
                    'note': '；'.join(p for p in (note, '里面的字段与外层相同') if p) if again else note})
        if depth < MAX_DEPTH and not again: fields_of(root, raw, f'{prefix}{name}.', depth + 1, out, within)
    return out


def content(root, v):
    kinds = entries(obj(v))
    if not kinds: return None
    kind, raw = next((kv for kv in kinds if re.search('json', kv[0], re.I)), kinds[0])
    if not kind: return None
    media = obj(raw)
    examples = [x for _, x in entries(obj(media.get('examples')))]
    first = follow(root, examples[0]).get('value') if examples else None
    missing = object()
    example = media.get('example')
    if example is None: example = first
    if example is None: example = whole(root, media.get('schema')).get('example', missing)
    return {'type': kind, 'schema': media.get('schema'), 'example': '' if example is missing else example if isinstance(example, str) else stringify(example)}


def operation(root, method, path, item, op):
    params = {}
    for raw in arr(item.get('parameters')) + arr(op.get('parameters')):
        p = follow(root, raw)
        name, where = text(p.get('name')), p.get('in')
        if not name or (where == 'header' and name.lower() == 'authorization'): continue
        schema = whole(root, p.get('schema'))
        params[f'{js_string(where) if "in" in p else "undefined"} {name}'] = {
            'name': name, 'where': WHERE.get(text(where), text(where)), 'required': p.get('required') is True,
            'type': type_of(root, schema), 'note': note_of(schema, text(p.get('description')))}
    body = content(root, follow(root, op.get('requestBody')).get('content'))
    answers = []
    for status, raw in entries(obj(op.get('responses'))):
        r = follow(root, raw)
        c = content(root, r.get('content'))
        answers.append({'status': '其余' if status == 'default' else status, 'note': text(r.get('description')), 'fields': fields_of(root, c['schema']) if c else []})
    return {'method': method.upper(), 'path': path, 'group': text(next(iter(arr(op.get('tags'))), None)),
            'summary': text(op.get('summary')) or text(item.get('summary')), 'note': text(op.get('description')) or text(item.get('description')),
            'params': list(params.values()), 'body': fields_of(root, body['schema']) if body else [],
            'bodyType': body['type'] if body else '', 'example': body['example'] if body else '', 'answers': answers}


def base_path(url):
    """new URL(url, "https://x.invalid").pathname，去掉末尾的斜杠。"""
    try:
        path = urllib.parse.urlsplit(urllib.parse.urljoin('https://x.invalid/', url or '/')).path
    except ValueError:
        return ''
    return re.sub(r'[\x00-\x20"<>`{}\x7f-\U0010ffff]', lambda m: urllib.parse.quote(m[0]), path).rstrip('/')


def read_openapi(root):
    root = obj(root)
    if not re.match(r'3\.', text(root.get('openapi'))): raise ValueError('not OpenAPI 3')
    operations = []
    for path, raw in entries(obj(root.get('paths'))):
        item = follow(root, raw)
        operations += [operation(root, m, path, item, obj(item[m])) for m in METHODS if m in item]
    if not operations: raise ValueError('no operations')
    info = obj(root.get('info'))
    return {'title': text(info.get('title')), 'version': text(info.get('version')),
            'base': base_path(text(obj(next(iter(arr(root.get('servers'))), None)).get('url'))), 'operations': operations}


def outward(v, base):
    """说明里写着本机地址的，换成这个应用对外的地址。"""
    if isinstance(v, str): return OWN_MACHINE.sub(lambda _: base, v)
    if isinstance(v, list): return [outward(x, base) for x in v]
    if isinstance(v, dict): return {k: outward(x, base) for k, x in v.items()}
    return v


def takes(r, method):
    return r['method'] == '' or method in r['method'].split(', ')


def covers(r, path):
    want, got = (re.sub(r'/+\Z', '', p).split('/') for p in (r['path'], path))
    if (len(got) < len(want)) if r['path_match'] == 'prefix' else (len(got) != len(want)): return False
    variable = lambda s: r['path_match'] == 'template' and re.match(r'\{.*\}\Z', s)
    return all(got[i] != '' if variable(s) else s == got[i] for i, s in enumerate(want))


def match_routes(doc, routes, app):
    mine = [r for r in routes if r.get('app') == app]
    covered, shown = set(), []
    for op in doc['operations'] if doc else []:
        full = doc['base'] + op['path']
        ways = unique([full, op['path'], full[len(app) + 1:] if full.startswith(f'/{app}/') else full])
        path = next((p for p in ways if any(takes(r, op['method']) and covers(r, p) for r in mine)), None)
        if path is None: continue
        covered |= {i for i, r in enumerate(mine) if takes(r, op['method']) and covers(r, path)}
        shown.append({**op, 'path': path})
    return shown, [r for i, r in enumerate(mine) if i not in covered]


# ---- 说明里的事实：text.ts ----

def shell_quote(s):
    return s if re.match(r'[A-Za-z0-9_.,:=@%+/-]+\Z', s) else "'" + s.replace("'", "'\\''") + "'"


def public_path(r, exact=False):
    return f'/{r.get("app", "undefined")}{r["path"].replace("{*}", "{…}")}{"（以它开头的都可以）" if r["path_match"] == "prefix" and not exact else ""}'


def example_route(routes, app):
    mine = [r for r in routes if r.get('app') == app and r['path']]
    get = [r for r in mine if 'GET' in r['method'].split(', ')]
    return next((r for r in get if r['path_match'] == 'exact'), None) or next(iter(get), None) or next(iter(mine), None)


def limits_for(rules, apps):
    match = lambda r: obj(r.get('match'))
    mine = [r for r in rules if not match(r).get('subject') and not match(r).get('tenant') and (not match(r).get('backend') or match(r)['backend'] in apps)]
    gone = {x for r in mine if not match(r).get('backend') or len(apps) == 1 for x in arr(r.get('replaces'))}
    return [r for r in mine if r['id'] not in gone]


def limit_for_customer(r):
    dims, backend, window = r['key_dimensions'], obj(r.get('match')).get('backend'), r['window_seconds']
    whose = '你们这个客户端' if 'subject' in dims else '你们公司的所有客户端合计' if 'tenant' in dims else '所有调用方合计（不只你们）'
    per = '，每个接口' if 'route' in dims else '，每个应用' if 'backend' in dims and not backend else ''
    unit = {1: '每秒', 60: '每分钟', 3600: '每小时'}.get(window, f'每 {number(window)} 秒')
    burst = r['burst'] if r.get('burst') is not None else r['max_requests']
    return f'{f"应用 {backend}：" if backend else ""}{whose}{per}：{unit} {r["max_requests"]:,} 次，最多连发 {burst:,} 次'


# ---- 网页：page.ts ----

def e(s):
    for mark, code in (('&', '&amp;'), ('<', '&lt;'), ('>', '&gt;'), ('"', '&quot;'), ("'", '&#39;')): s = s.replace(mark, code)
    return s


def pre(lines, label):
    return f'<pre tabindex="0" role="region" aria-label="{e(label)}"><code>{e(chr(10).join(lines))}</code></pre>'


def para(s, cls=''):
    return f'<p{f" class={chr(34)}{cls}{chr(34)}" if cls else ""}>{re.sub(chr(10) + "+", "<br>", e(s))}</p>' if s else ''


def grid(head, rows, label, code=(0,)):
    cols = [i for i in range(len(head)) if any(r[i] for r in rows)]
    heads = ''.join(f'<th scope="col">{e(head[i])}</th>' for i in cols)
    cell = lambda r, i: f'<td><code>{e(r[i])}</code></td>' if i in code and r[i] else f'<td>{e(r[i])}</td>'
    body = ''.join(f'<tr>{"".join(cell(r, i) for i in cols)}</tr>' for r in rows)
    return f'<div class="wide" tabindex="0" role="region" aria-label="{e(label)}"><table><thead><tr>{heads}</tr></thead><tbody>{body}</tbody></table></div>'


FIELD_HEAD = ['名字', '在哪里', '类型', '必填', '说明']
MANY = 12


def rows_of(fields):
    return [[f['name'], f['where'], f['type'], '必填' if f['required'] else '', f['note']] for f in fields]


def curl_of(op, url):
    encode = lambda s: urllib.parse.quote(s, safe="!~*'()")
    query = [f'{encode(p["name"])}={{{p["name"]}}}' for p in op['params'] if p['where'] == '查询' and p['required']]
    headers = [f'  -H {shell_quote(p["name"] + ": {" + p["name"] + "}")} \\' for p in op['params'] if p['where'] == '请求头' and p['required']]
    verb = '' if op['method'] == 'GET' else ' -I' if op['method'] == 'HEAD' else f' -X {op["method"]}'
    body = [f'  -H {shell_quote("Content-Type: " + op["bodyType"])} \\', f'  --data-binary {shell_quote(op["example"]) if op["example"] else "@body.json"} \\'] if op['bodyType'] else []
    return [f'curl -sS{verb} -H "Authorization: Bearer $TOKEN" \\'] + headers + body + ['  ' + shell_quote(url + ('?' + '&'.join(query) if query else ''))]


def arrives(a, p):
    passed = a.get('forwarded_headers')
    return p['where'] != '请求头' or passed is None or (p['name'].lower() in passed and not (a['json_errors'] and p['name'].lower() == 'x-request-id'))


def groups_of(shown):
    groups = {}
    for op in shown: groups.setdefault(op['group'], []).append(op)
    if len(shown) <= MANY or len(groups) < 2: return [('', shown)]
    return [(name or '其他', ops) for name, ops in sorted(groups.items(), key=lambda g: g[0] == '')]


def site_page(apps, routes, rules, base, token, docs, today):
    """返回 (网页, 写了几个接口)。"""
    keys = [a['app'] for a in apps]
    first = apps[0]
    example = example_route(routes, first['app'])
    method = '' if not example or 'GET' in example['method'].split(', ') else f' -X {example["method"].split(", ")[0]}'
    token_call = ['curl -sS -u "$CLIENT_ID:$CLIENT_SECRET" \\', f'  -d grant_type=client_credentials -d audience={shell_quote(next(iter(first["audiences"]), ""))} \\', f'  {shell_quote(token)}']
    call = [f'curl -sS{method} -H "Authorization: Bearer $TOKEN" \\', f"  '{base}{public_path(example, True) if example else '/' + first['app'] + '/'}'"]
    limits = [limit_for_customer(r) for r in limits_for(rules, keys)]
    json_errors = all(a['json_errors'] for a in apps)
    contents, body, count = [], [], 0
    for n, a in enumerate(apps, 1):
        app, doc, passed = a['app'], docs.get(a['app']), a.get('forwarded_headers')
        shown, bare = match_routes(doc, routes, app)
        shown = [{**op, 'params': [p for p in op['params'] if arrives(a, p)]} for op in shown]
        top, items, i = f'app-{n}', [], 0
        title = e((doc or {}).get('title') or app)
        body += [f'<h3 id="{top}">{title}</h3>',
                 para(f'{"版本 " + doc["version"] + "。" if doc and doc["version"] else ""}地址以 {base}/{app} 开头，取令牌时受众写 {" 或 ".join(a["audiences"])}。', 'dim'),
                 para(f'除了令牌，只有这些请求头会转给应用：{"、".join(h for h in passed if not a["json_errors"] or h != "x-request-id")}。别的会被去掉。', 'dim') if passed is not None else '']

        def write(op, level):
            nonlocal i
            i += 1
            at, name = f'{top}-{i}', f'{op["method"]} /{app}{op["path"]}'
            part = lambda words: f'<h{level + 1} class="part">{e(words)}</h{level + 1}>'
            body.extend([
                f'<section class="op" aria-labelledby="{at}"><h{level} class="op-name" id="{at}"><span class="verb">{e(op["method"])}</span> <code>/{e(app + op["path"])}</code></h{level}>',
                f'<p><strong>{e(op["summary"])}</strong></p>' if op['summary'] else '',
                para(op['note']) if op['note'] != op['summary'] else '',
                part('参数') + grid(FIELD_HEAD, rows_of(op['params']), f'{name} 的参数') if op['params'] else '',
                part(f'请求的正文（{op["bodyType"]}）') + grid(FIELD_HEAD, rows_of(op['body']), f'{name} 的正文') if op['body'] else '',
                part('例子') + pre(curl_of(op, f'{base}/{app}{op["path"]}'), f'{name} 的例子'),
                part('应答') + grid(['状态码', '说明'], [[r['status'], r['note']] for r in op['answers']], f'{name} 的应答') if op['answers'] else ''])
            body.extend(part(f'{r["status"]} 的正文') + grid(FIELD_HEAD, rows_of(r['fields']), f'{name} 应答 {r["status"]} 的正文') for r in op['answers'] if r['fields'] and r['status'].startswith('2'))
            body.append('</section>')
            return f'<li><a href="#{at}">{e(op["summary"] or name)}</a></li>'

        for g, (group, ops) in enumerate(groups_of(shown), 1):
            if not group:
                items += [write(op, 4) for op in ops]
                continue
            body.append(f'<h4 id="{top}-g{g}">{e(group)}</h4>')
            items.append(f'<li><details><summary>{e(group)}（{len(ops)}）</summary><ul>{"".join([write(op, 5) for op in ops])}</ul></details></li>')
        rows = sorted(unique((r['method'] or '任何方法', public_path(r)) for r in bare), key=lambda r: (by_unit(r[1]), by_unit(r[0])))
        if rows:
            if shown: body.append('<h4>还可以调的</h4>')
            body.append(grid(['方法', '路径'], rows, f'{app} 的接口', (0, 1)))
            if any('{…}' in r[1] for r in rows): body.append(para('{…} 换成实际的编号。', 'dim'))
        if not shown and not rows: body.append(para('可以调的接口见另外给你们的接口文档。'))
        count += len(shown) + len(rows)
        contents.append(f'<li><a href="#{top}">{title}</a>{"<ul>" + "".join(items) + "</ul>" if items else ""}</li>')
    title = '接口文档'
    audiences = para(NOTES['audience']) + grid(['应用', '受众'], [[a['app'], '、'.join(a['audiences'])] for a in apps], '各应用的受众', (0, 1)) if len(apps) > 1 else ''
    errors = (para(NOTES['shape']) + pre([NOTES['sample']], '报错的样子') + grid(['code', '状态码', '意思'], ERROR_CODES, '网关的报错') + para(NOTES['traced'])
              if json_errors else grid(['状态码', '意思'], PLAIN_ERRORS, '网关的报错') + para(NOTES['untraced']))
    nl = '\n'
    return f'''<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'">
<meta name="robots" content="noindex">
<title>{title}</title>
<style>{STYLE}</style>
</head>
<body>
<div class="page">
<header><h1>{title}</h1>{para(dated(today), 'dim')}</header>
<nav aria-label="目录"><ul><li><a href="#token">取令牌</a></li><li><a href="#call">调接口</a><ul>{''.join(contents)}</ul></li><li><a href="#limits">限额</a></li><li><a href="#errors">出错时</a></li></ul></nav>
<main>
<h2 id="token">取令牌</h2>
{para(NOTES['secret'])}
{pre(token_call, '取令牌的命令')}
{para(NOTES['token'])}
{audiences}
<h2 id="call">调接口</h2>
{para('每个请求都带上令牌：')}
{pre(call, '调接口的例子')}
{nl.join(body)}
<h2 id="limits">限额</h2>
{'<ul>' + ''.join(f'<li>{e(x)}</li>' for x in limits) + '</ul>' if limits else para('以我们另外告诉你们的为准。')}
{para('另外约定过限额的，以约定的为准。')}
{para(NOTES['limit'])}
<h2 id="errors">出错时</h2>
{errors}
</main>
</div>
</body>
</html>
''', count


def dated(day):
    return f'写于 {day.year} 年 {day.month} 月 {day.day} 日，接口以这一天放行的为准。'


DATED = re.compile(r'写于 \d+ 年 \d+ 月 \d+ 日，接口以这一天放行的为准。')


# ---- 起一次做的事 ----

def read_source(path):
    try:
        with open(path, 'rb') as f: raw = f.read(MAX_BYTES + 1)
        doc = load_json(raw)
        assert len(raw) <= MAX_BYTES and doc['v'] == SOURCE_VERSION and isinstance(doc['release'], int) and doc['release'] > 0
        for a in doc['apps']:
            assert re.match(r'[A-Za-z0-9][A-Za-z0-9_.-]{0,63}\Z', a['app']) and isinstance(a['json_errors'], bool) and all(isinstance(x, str) for x in a['audiences'] + (a.get('forwarded_headers') or []))
        for r in doc['routes']:
            assert all(isinstance(r[k], str) for k in ('method', 'path', 'path_match', 'app'))
        for r in doc['rules']:
            assert isinstance(r['id'], str) and all(isinstance(r[k], int) for k in ('max_requests', 'window_seconds')) and isinstance(r['key_dimensions'], list)
        return raw, doc
    except (OSError, ValueError, KeyError, TypeError, AssertionError) as why:
        raise Stop('source_unreadable', why=type(why).__name__)


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *_): return None


def fetch(app, url):
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
    try:
        with opener.open(urllib.request.Request(url, headers={'Accept': 'application/json'}), timeout=TIMEOUT) as r:
            raw = r.read(MAX_BYTES + 1)
    except (OSError, ValueError) as why:  # URLError、HTTPError、超时都是 OSError
        raise Stop('openapi_unreadable', app, type(why).__name__)
    if len(raw) > MAX_BYTES: raise Stop('openapi_invalid', app, 'too large')
    return raw


def build(source, a, today, read=fetch):
    """返回 (网页, 接口数, 没有给接口说明的应用)。"""
    apps, routes = source['apps'], source['routes']
    if not apps or not routes: raise Stop('nothing_matched', why='no public applications')
    docs, bare = {}, []
    for one in apps:
        app = one['app']
        if app not in a.openapi:
            bare.append(app)
            continue
        raw = read(app, a.openapi[app])
        try:
            docs[app] = read_openapi(outward(load_json(raw), f'{a.api_base}/{app}'))
        except (ValueError, RecursionError, AttributeError, TypeError, KeyError) as why:
            raise Stop('openapi_invalid', app, type(why).__name__)
        shown, _ = match_routes(docs[app], routes, app)
        if not shown: raise Stop('nothing_matched', app)
        for op in shown:
            if INSIDE.search(json.dumps(op, ensure_ascii=False)): raise Stop('inside_address', app, f'{op["method"]} {op["path"]}')
    page, count = site_page(apps, routes, source['rules'], a.api_base, a.token_url, docs, today)
    return page, count, bare


def replace(path, data, mode):
    folder = os.path.dirname(os.path.abspath(path))
    fd, tmp = tempfile.mkstemp(prefix='.docs-', dir=folder)
    try:
        with os.fdopen(fd, 'wb') as f:
            f.write(data); f.flush(); os.fchmod(f.fileno(), mode); os.fsync(f.fileno())
        os.replace(tmp, path)
    except BaseException:
        try: os.unlink(tmp)
        except OSError: pass
        raise


def small_json(path):
    try:
        with open(path, encoding='utf-8') as f: return obj(json.loads(f.read(1 << 16)))
    except (OSError, ValueError):
        return {}


def current(path):
    try:
        with open(path, 'rb') as f: return f.read(MAX_BYTES)
    except OSError:
        return b''


def look(a, now=None, read=fetch):
    now = time.time() if now is None else now
    stamp = datetime.fromtimestamp(now, timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')
    status_file, memory_file = (os.path.join(a.status_dir, n) for n in ('status.json', 'memory.json'))
    before, memory = small_json(status_file), small_json(memory_file)
    kept = {k: before[k] for k in ('written_at', 'release', 'operations', 'bare') if k in before}
    try:
        raw, source = read_source(a.source)
        # 参数变了（换了对外地址、加了一份接口说明）也要重写
        mark = hashlib.sha256(raw + json.dumps([a.api_base, a.token_url, sorted(a.openapi.items())]).encode()).hexdigest()
        online = current(a.out)
        same = lambda data: hashlib.sha256(data).hexdigest()
        if before.get('state') == 'ok' and memory.get('source') == mark and memory.get('page') == same(online) and 0 <= now - memory.get('read_at', 0) < REREAD_SECONDS:
            status = {'state': 'ok', 'checked_at': stamp, **kept}
        else:
            page, count, bare = build(source, a, date.fromtimestamp(now), read)
            data = page.encode('utf-8')
            if DATED.sub('', online.decode('utf-8', 'replace')) != DATED.sub('', page):
                try:
                    replace(a.out, data, 0o644)
                except OSError as why:
                    raise Stop('write_failed', why=type(why).__name__)
                kept['written_at'] = stamp
                print(f'docs-site: wrote release {source["release"]}, {count} operations', flush=True)
            else:
                data = online
                kept.setdefault('written_at', datetime.fromtimestamp(os.stat(a.out).st_mtime, timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ'))
            status = {'state': 'ok', 'checked_at': stamp, 'written_at': kept['written_at'], 'release': source['release'], 'operations': count, **({'bare': bare} if bare else {})}
            replace(memory_file, json.dumps({'source': mark, 'page': same(data), 'read_at': now}).encode(), 0o600)
    except Stop as stop:
        status = {'state': 'failed', 'checked_at': stamp, 'since': before.get('since', stamp) if before.get('state') == 'failed' else stamp, **kept,
                  'reason': stop.reason, **({'app': stop.app} if stop.app else {})}
        print(f'docs-site: the page was not replaced: {stop.reason}{" (" + stop.app + ")" if stop.app else ""}: {stop}', flush=True)
    replace(status_file, (json.dumps(status, ensure_ascii=False) + '\n').encode(), 0o640)
    return 0 if status['state'] == 'ok' else 1


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    for k in ('source', 'status-dir', 'out', 'api-base', 'token-url'): ap.add_argument('--' + k, required=True)
    ap.add_argument('--openapi', action='append', default=[], help='应用=http://127.0.0.1:端口/路径；可重复')
    a = ap.parse_args(argv)
    for k in ('api_base', 'token_url'):
        v = getattr(a, k)
        if not re.match(r'https://[^\s?#"\'<>]+\Z', v): ap.error(f'--{k.replace("_", "-")} 要写完整，以 https:// 开头，不带 ? 和 #')
        setattr(a, k, v.rstrip('/'))
    specs = {}
    for one in a.openapi:
        app, eq, url = one.partition('=')
        if not eq or app in specs or not re.match(r'http://127\.\d+\.\d+\.\d+:\d+/[^\s]*\Z', url): ap.error(f'--openapi 写成 应用=http://127.0.0.1:端口/路径，一个应用一次，得到 {one!r}')
        specs[app] = url
    a.openapi = specs
    return look(a)


if __name__ == '__main__':
    sys.exit(main())
