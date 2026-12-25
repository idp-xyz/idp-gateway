#!/usr/bin/env python3
"""接一个应用到接了 Fabric 的入口池（ADR-0043 决定 1 到 4）。经 install.sh 调用，它读 site.env 并把要用的值放进 APP_* 环境变量：

    install.sh <site.env> app list              各应用由谁发布、几条路由
    install.sh <site.env> app look <app.json>   只算不改；不过就退出码 1
    install.sh <site.env> app apply <app.json>  备份、改、核对；任何一步不对退回动手之前
    install.sh <site.env> app check <key>       核对现在的样子
    install.sh <site.env> app back <key>        退回最近一次 apply 之前

改的只有 INGRESS_SPEC 和 BRIDGE_SPEC 这两份输入，其余文件仍由 install.sh 的 layout、config、start、fabric 生成。
动手的前提是盘上装着的与两份输入一致：这样退回时放回原来的字节就是原来的样子，也不会顺带装上别的改动。
"""
import argparse, copy, fcntl, hashlib, http.client, json, os, re, shutil, signal, socket, subprocess, sys, tempfile, time
from json.decoder import scanstring
from pathlib import Path

INSTALL = Path(__file__).resolve().parent
HERE = INSTALL.parent
sys.path.insert(0, str(INSTALL))
import mkbridge  # noqa: E402
import mkfabric  # noqa: E402
import mkfront   # noqa: E402

METHODS = ['GET', 'HEAD', 'POST', 'PUT', 'PATCH', 'DELETE', 'OPTIONS']
REQUIRED = ('key', 'network', 'address', 'host_header', 'audiences', 'path_prefixes')
# 只对新应用写明的缺省；已经在规格里的应用，文件里没写的字段保持原样。
NEW_DEFAULTS = {'route_timeout': '9s', 'max_request_body': '1m'}
OPTIONAL = ('methods', 'route_timeout', 'max_request_body', 'caller_token', 'forward_request_headers', 'response_location', 'unrecorded_body_paths')
# 规格里不写某个字段时它的意思。
IMPLIED = {'caller_token': 'STRIP', 'response_location': 'STRIP', 'forward_request_headers': [], 'unrecorded_body_paths': []}
PREFIX = re.compile(r'^(?:/|(?:/[A-Za-z0-9_~-][A-Za-z0-9._~-]*)+)$')
# 与 contracts/gateway/ingress-compile-spec.schema.json 的 forward_request_headers 相同。
HEADER = re.compile(r'^(?!(?:authorization|cookie|set-cookie|host|connection|keep-alive|proxy-authenticate|proxy-authorization|proxy-connection|te|trailer|'
                    r'transfer-encoding|upgrade|content-length|forwarded|accept|content-type|traceparent)$)(?!x-forwarded-)(?!x-idp-)[a-z][a-z0-9-]{0,63}$')
GENERATED = ('backend-bridge.nginx.conf', 'backend-bridge.yml', 'ingress-front.nginx.conf', 'ingress-front.yml', 'ingress-errors.js')
LONG_RUNNING = ('netns', 'agentgateway', 'front', 'gateway-limiter', 'backend-bridge')
ONE_SHOT = {'place', 'egress', 'confirm'}


class Refused(Exception):
    pass


class Interrupted(BaseException):
    pass


LOG = None          # 备份目录里的 app.log
LOCK = None         # apply、back 的文件锁
SECRETS = []        # 不打印、不写进日志的串（OTLP 令牌）


def scrub(text):
    for secret in SECRETS:
        text = text.replace(secret, '***')
    return text


def log(text):
    if LOG:
        LOG.write(scrub(text).rstrip('\n') + '\n')
        LOG.flush()


def say(line=''):
    log(line)
    try:
        print(scrub(line), flush=True)
    except OSError:
        pass    # ssh 断了：照样做完或退回，结果在日志里


def read(path):
    return Path(path).read_bytes()


def sha(data):
    return hashlib.sha256(data).hexdigest()


def load(path):
    return json.loads(read(path))


# ------------------------------------------------------------------ 保持原样地改 JSON
class Node:
    def __init__(self, start):
        self.start, self.end, self.members, self.items = start, start, [], []


def scan(text, i=0):
    """带位置的 JSON 语法树；text 已经由 json.loads 认过。"""
    skip = lambda j: re.compile(r'[ \t\r\n]*').match(text, j).end()  # noqa: E731
    i = skip(i)
    node = Node(i)
    if text[i] in '{[':
        close = '}' if text[i] == '{' else ']'
        j = skip(i + 1)
        while text[j] != close:
            if close == '}':
                key_start = j
                key, j = scanstring(text, j + 1)
                child = scan(text, skip(skip(j) + 1))
                node.members.append((key, key_start, child))
            else:
                child = scan(text, j)
                node.items.append(child)
            j = skip(child.end)
            if text[j] == ',':
                j = skip(j + 1)
        node.end = j + 1
    else:
        node.end = json.JSONDecoder().raw_decode(text, i)[1]
    return node


def render(value, style, indent=''):
    """按原文件的写法写一个值。style：unit 缩进一层；oneline 整个值一行；lists 字符串数组是否一行；pad 一行对象的花括号内是否留空格。"""
    if isinstance(value, (dict, list)) and value:
        flat_list = isinstance(value, list) and all(not isinstance(v, (dict, list)) for v in value)
        inline = style['oneline'] or (flat_list and style['lists'])
        deeper = indent + style['unit']
        sub = dict(style, oneline=inline)
        if isinstance(value, dict):
            parts = [json.dumps(k, ensure_ascii=False) + ': ' + render(v, sub, deeper) for k, v in value.items()]
            left, right = '{', '}'
        else:
            parts = [render(v, sub, deeper) for v in value]
            left, right = '[', ']'
        if inline:
            pad = ' ' if style['pad'] and isinstance(value, dict) else ''
            return left + pad + ', '.join(parts) + pad + right
        return left + '\n' + ',\n'.join(deeper + p for p in parts) + '\n' + indent + right
    return json.dumps(value, ensure_ascii=False)


def splice(text, new):
    """把 text 改成 new：没变的部分一个字节不动，新键加在对象末尾，新元素加在数组末尾。"""
    old = json.loads(text)
    unit = re.search(r'^[\[{]\r?\n([ \t]+)', text.lstrip())
    base = {'unit': unit.group(1) if unit else '  ', 'oneline': False,
            'lists': not re.search(r'\[\r?\n\s*[^{\[\s]', text), 'pad': bool(re.search(r'\{ "', text))}
    edits = []

    def indent_of(pos):
        line = text.rfind('\n', 0, pos) + 1
        return re.match(r'[ \t]*', text[line:]).group(0)

    def gap(start):
        """start 前面到上一个逗号或括号之间的空白：新成员照着它排。"""
        j = start
        while text[j - 1] in ' \t\r\n':
            j -= 1
        ws = text[j:start]
        return '\n' + ws.rsplit('\n', 1)[1] if '\n' in ws else ' ' if ws or text[j - 1] == ',' else ''

    def append(last, start, values, keys):
        sep = gap(start) or ' '
        style = dict(base, oneline='\n' not in sep)
        sample = text[last.start:last.end]
        if '\n' not in sample and sample[:1] == '{':
            style['oneline'] = True
        indent = sep[1:] if '\n' in sep else indent_of(start)
        out = ''
        for key, value in zip(keys, values):
            head = '' if key is None else json.dumps(key, ensure_ascii=False) + ': '
            out += ',' + sep + head + render(value, style, indent)
        edits.append((last.end, last.end, out))

    def walk(node, a, b):
        if a == b:
            return
        if isinstance(a, dict) and isinstance(b, dict) and node.members and set(a) <= set(b):
            for key, _start, child in node.members:
                walk(child, a[key], b[key])
            added = [k for k in b if k not in a]
            if added:
                append(node.members[-1][2], node.members[-1][1], [b[k] for k in added], added)
            return
        if isinstance(a, list) and isinstance(b, list) and node.items and len(b) >= len(a) and all(isinstance(v, dict) for v in a + b):
            for child, x, y in zip(node.items, a, b):
                walk(child, x, y)
            if len(b) > len(a):
                last = node.items[-1]
                append(last, last.start, b[len(a):], [None] * (len(b) - len(a)))
            return
        sample = text[node.start:node.end]
        edits.append((node.start, node.end, render(b, dict(base, oneline='\n' not in sample and sample not in ('[]', '{}')), indent_of(node.start))))

    walk(scan(text), old, new)
    for start, end, repl in sorted(edits, key=lambda e: e[0], reverse=True):
        text = text[:start] + repl + text[end:]
    if json.loads(text) != new:
        raise Refused('没法在保持原格式的情况下改这份文件；什么也没有动')
    return text


# ------------------------------------------------------------------ app.json 和推导
def parse_app(doc):
    """未知字段和写错的值一次报全。"""
    if not isinstance(doc, dict):
        raise Refused('app.json 要是一个对象（样子见 app.example.json）')
    bad = [f'不认识的字段 {k!r}；能写的是 {"、".join(REQUIRED + OPTIONAL)}' for k in doc if k not in REQUIRED + OPTIONAL]
    bad += [f'缺字段 {k}' for k in REQUIRED if k not in doc]

    def text(k, pattern, how):
        if k in doc and not (isinstance(doc[k], str) and pattern.match(doc[k])):
            bad.append(f'{k} 写错了：{doc[k]!r}；{how}')

    def strings(k, ok, how, empty=False):
        v = doc.get(k)
        if k in doc and not (isinstance(v, list) and (v or empty) and all(isinstance(x, str) and ok(x) for x in v) and len(set(v)) == len(v)):
            bad.append(f'{k} 写错了：{v!r}；{how}')

    text('key', mkfront.KEY, '小写字母开头，小写字母、数字、连字符，2 到 32 个，例如 "shop"')
    if doc.get('key') in mkfront.MAP_KEYWORDS:
        bad.append(f'key 不能是 {doc["key"]!r}（nginx 的关键字）')
    text('network', mkbridge.NETWORK, '应用所在的 docker 网络名，例如 "shop_default"')
    if 'address' in doc:
        try:
            mkbridge.upstream(doc['address'], 'address')
        except mkbridge.Invalid:
            bad.append(f'address 写错了：{doc["address"]!r}；写 "容器名或别名:端口"，名字只用小写字母、数字、连字符，例如 "shop-api-1:8000"')
    text('host_header', mkbridge.DNS, '转给应用时的 Host，一个小写域名，例如 "shop.example.test"')
    strings('audiences', lambda x: x and not re.search(r'\s', x), '一个或几个受众，例如 ["shop-api"]')
    strings('path_prefixes', PREFIX.match, '开放给 Fabric 的路径前缀，例如 ["/v1"]；不带模板段和结尾斜杠，"/" 是全部')
    if isinstance(doc.get('path_prefixes'), list) and len(doc['path_prefixes']) > 64:
        bad.append('path_prefixes 至多 64 个')
    strings('methods', METHODS.__contains__, f'取自 {"、".join(METHODS)}；全部开放就不写')
    text('route_timeout', mkfront.TIMEOUT, '1s 到 300s，例如 "9s"')
    text('max_request_body', mkfront.BODY, '1k 到 999k 或 1m 到 64m，例如 "2m"')
    text('caller_token', re.compile(r'^(STRIP|PRESERVE)$'), 'STRIP（令牌不给应用）或 PRESERVE（原样给应用）')
    strings('forward_request_headers', HEADER.match, '小写的请求头名，例如 ["idempotency-key"]；凭证、逐跳头、x-idp- 和 x-forwarded- 开头的不行', empty=True)
    text('response_location', re.compile(r'^(STRIP|PREFIX_PATH)$'), 'STRIP 或 PREFIX_PATH')
    strings('unrecorded_body_paths', lambda x: x != '/' and PREFIX.match(x), '不保存正文的路径，例如 ["/v1/orders"]；不带模板段和结尾斜杠', empty=True)
    if isinstance(doc.get('unrecorded_body_paths'), list) and len(doc['unrecorded_body_paths']) > 16:
        bad.append('unrecorded_body_paths 至多 16 个')
    if bad:
        raise Refused('app.json 不对：\n' + '\n'.join('  - ' + b for b in bad))
    return doc


def keep_order(old, new):
    """同一组值只是次序不同，当没变。"""
    return old if isinstance(old, list) and sorted(old) == sorted(new) else new


def suffix(backends, field, fallback):
    """现有应用里「<key>.后缀」的后缀。"""
    for b in backends:
        if str(b.get(field, '')).startswith(b['key'] + '.'):
            return b[field][len(b['key']) + 1:]
    return fallback


def derive(spec, bridge, app):
    """按现有应用的样子，从 app.json 得到新的规格和 bridge.json。"""
    spec, bridge = copy.deepcopy(spec), copy.deepcopy(bridge)
    key, gateway = app['key'], bridge.get('gateway_name', mkbridge.DEFAULT_GATEWAY_NAME)
    backend = next((b for b in spec['backends'] if b['key'] == key), None)
    entry = next((b for b in bridge['backends'] if b['key'] == key), None)
    if backend is None:
        if entry is not None:
            raise Refused(f'bridge.json 里已经有 {key}，入口规格里却没有它；先手工理清这两份')
        sample = spec['backends'][0]
        refs = [b['backend_service_ref'] for b in spec['backends'] if b['backend_service_ref'].endswith('/' + b['key'])]
        ref = (refs or [sample['backend_service_ref']])[0].rsplit('/', 1)[0]
        sni = suffix(bridge['backends'], 'server_name', bridge['backends'][0]['server_name'].split('.', 1)[1])
        backend = {'key': key, 'backend_service_ref': f'{ref}/{key}',
                   'hostname': f"{key}.{suffix(spec['backends'], 'hostname', sample['hostname'].split('.', 1)[1])}",
                   'audiences': app['audiences'], 'upstream_host': gateway, 'upstream_port': bridge['listen_port'],
                   'upstream_tls': 'VERIFY_REQUIRED', 'upstream_sni': f'{key}.{sni}'}
        backend.update({k: app.get(k, v) for k, v in NEW_DEFAULTS.items()})
        for k in IMPLIED:
            if k in app and app[k] != IMPLIED[k]:
                backend[k] = app[k]
        if any(b['hostname'] == backend['hostname'] for b in spec['backends']):
            raise Refused(f'推出来的主机名 {backend["hostname"]} 已经有应用在用')
        spec['backends'].append(backend)
        entry = {'key': key, 'server_name': backend['upstream_sni'], 'upstream': app['address'], 'host_header': app['host_header'], 'network': app['network']}
        bridge['backends'].append(entry)
    else:
        if entry is None or backend['upstream_host'] != gateway:
            raise Refused(f'应用 {key} 不经桥接（不是同机的明文后端），这条命令不管它')
        backend['audiences'] = keep_order(backend['audiences'], app['audiences'])
        for k in (*NEW_DEFAULTS, *IMPLIED):
            if k in app and (k in backend or app[k] != IMPLIED.get(k)):
                backend[k] = keep_order(backend.get(k), app[k])
        entry['upstream'], entry['network'] = app['address'], app['network']
        if entry.get('host_header') != app['host_header']:
            entry['host_header'] = app['host_header']
    scope = backend.get('fabric') or {}
    scope['path_prefixes'] = keep_order(scope.get('path_prefixes'), app['path_prefixes'])
    if 'methods' in app:
        scope['methods'] = keep_order(scope.get('methods'), app['methods'])
    backend['fabric'] = scope
    return spec, bridge


def covers(prefix, path):
    return prefix == '/' or path == prefix or path.startswith(prefix + '/')


def widen(prefixes, paths):
    """覆盖现有前缀和这些路径的最小前缀组；超过 8 个时把最深的并到上一层。模板段写不进前缀，取它之前的部分。"""
    want = set(prefixes)
    for path in paths:
        literal = path.split('{', 1)[0]
        literal = literal.rsplit('/', 1)[0] if '{' in path else literal
        want.add(literal.rstrip('/') or '/')
    while True:
        cover = {p for p in want if not any(q != p and covers(q, p) for q in want)}
        if len(cover) <= 8:
            return sorted(cover)
        depth = max(p.count('/') for p in cover)
        want = {p.rsplit('/', 1)[0] or '/' if p.count('/') == depth else p for p in cover}


def closed_by(spec, key, routes):
    """这些路由里落在 key 现在开放范围之外的。"""
    return [line.split('：', 1)[1] for line in mkfabric.outside_scope(spec, {'ingress_taken': {key: {'routes': routes}}})]


# ------------------------------------------------------------------ 这个池
class Pool:
    def __init__(self, site):
        env = os.environ
        self.site = site
        self.root, self.name = Path(env['APP_ROOT']), env['APP_POOL_NAME']
        self.spec_file = Path(env['APP_INGRESS_SPEC']).resolve()
        self.bridge_file = Path(env['APP_BRIDGE_SPEC']).resolve() if env.get('APP_BRIDGE_SPEC') else None
        self.limits = Path(env['APP_LIMITS_FILE'])
        self.fabric_listen = env.get('APP_FABRIC_LISTEN', '')
        self.metrics = env.get('APP_KEEPER_METRICS', '')
        self.record_off = env.get('APP_RECORD_BODIES') == '0'
        self.otlp_addr, self.log_pool = env.get('APP_OTLP_ADDR', ''), env.get('APP_LOG_POOL', '')
        self.C, self.F = self.root / 'deploy/compose', self.root / 'fabric'
        self.snapshot = self.root / 'control/snapshots/pool.yaml'
        self.config = self.root / 'pool/config/config.yaml'
        self.keeper_unit, self.fabric_unit = f'{self.name}-keep.service', f'{self.name}-fabric.service'
        self.token = self.root / 'secrets/otlp-token'
        if self.otlp_addr and self.token.is_file():
            SECRETS.append(self.token.read_text().strip())

    def state(self):
        p = self.F / 'state/state.json'
        return load(p) if p.is_file() else {}

    def hold(self):
        """start 不发布（池的路由由 gateway-fabric 发布）。与 install.sh 同一个判据。"""
        return (self.F / 'state/state.json').exists()

    def published(self, key):
        return (self.state().get('ingress_taken') or {}).get(key)

    def require(self):
        if not self.fabric_listen:
            raise Refused('这个池还没接 Fabric。先按 README「入口池接上 gateway-fabric」在 site.env 写 FABRIC_*，跑 layout、config、fabric，装好单元')
        if not self.bridge_file:
            raise Refused('site.env 没写 BRIDGE_SPEC：这条命令只接经桥的应用。先按 README「入口池」装上桥')
        if not (self.F / 'pool-base.json').is_file():
            raise Refused(f'这个池还没跑过 fabric 这一步。先跑 install.sh {self.site} fabric 并按它说的装单元')


def run(*argv, check=False):
    # 自成会话：终端的 Ctrl-C 只给本进程，停单元的那一步不会被半路打断。
    r = subprocess.run([str(a) for a in argv], capture_output=True, text=True, start_new_session=True)
    if check and r.returncode:
        what = Path(argv[2]).name if argv[1] == '-I' else f'{argv[0]} {argv[1]}'
        raise Refused(f'{what} 没过：{scrub((r.stderr or r.stdout).strip())[-800:]}')
    return r


def unit_state(unit):
    return run('systemctl', 'is-active', unit).stdout.strip()


def systemctl(verb, unit):
    say(f'  {"停" if verb == "stop" else "起"} {unit}')
    run('systemctl', verb, unit, check=True)


def containers(pool):
    """服务名 -> (容器 id, 启动时间, 状态)。"""
    ids = run('docker', 'ps', '-aq', '--no-trunc', '--filter', f'label=com.docker.compose.project={pool.name}', check=True).stdout.split()
    out = {}
    for c in json.loads(run('docker', 'inspect', *ids, check=True).stdout) if ids else []:
        labels = c['Config']['Labels']
        if labels.get('com.docker.compose.oneoff') != 'True':
            out[labels['com.docker.compose.service']] = (c['Id'], c['State']['StartedAt'], c['State']['Status'])
    return out


def keeper_in_sync(pool):
    try:
        conn = http.client.HTTPConnection(*pool.metrics.rsplit(':', 1), timeout=3)
        conn.request('GET', '/metrics')
        text = conn.getresponse().read().decode()
        conn.close()
    except (OSError, http.client.HTTPException):
        return False
    value = dict(line.rsplit(' ', 1) for line in text.splitlines() if line and not line.startswith('#'))
    return (value.get('idp_gateway_pool_reconcile_outcome{outcome="IN_SYNC"}') == '1'
            and value.get('idp_gateway_pool_condition{condition="whole"}') == '1')


def wait(what, ok, seconds):
    end = time.monotonic() + seconds
    while time.monotonic() < end:
        if ok():
            return
        time.sleep(0.5)
    raise Refused(f'等了 {seconds} 秒，{what}')


def port_open(address):
    host, port = address.rsplit(':', 1)
    try:
        socket.create_connection((host, int(port)), 2).close()
        return True
    except OSError:
        return False


def fabric_up(pool):
    """单元在跑、口听着，并且两秒后还是：底稿读不了时它会退出、被 systemd 反复拉起。"""
    wait(f'{pool.fabric_unit} 没有起来（看 journalctl -u {pool.fabric_unit}）',
         lambda: unit_state(pool.fabric_unit) == 'active' and port_open(pool.fabric_listen), 30)
    time.sleep(2)
    if unit_state(pool.fabric_unit) != 'active' or not port_open(pool.fabric_listen):
        raise Refused(f'{pool.fabric_unit} 起来又停了（看 journalctl -u {pool.fabric_unit}）')


# ------------------------------------------------------------------ 从两份输入算出装到盘上的东西
def effective_spec(pool, text, work):
    """layout 写进 control/ingress-spec.json 的字节。"""
    doc = json.loads(text)
    out = work / 'ingress-spec.json'
    if 'record_bodies' in doc.get('pool', {}):
        raise Refused('入口规格里写了 record_bodies，删掉它，只用 site.env 的 RECORD_BODIES')
    if pool.record_off:
        doc['pool']['record_bodies'] = False
        out.write_text(json.dumps(doc, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    else:
        out.write_bytes(text.encode())
    if pool.otlp_addr:
        run(sys.executable, '-I', INSTALL / 'mkotlp.py', 'ingress-spec', out, out, '--addr', pool.otlp_addr, '--pool', pool.log_pool,
            '--token-file', pool.token, check=True)
    return out


def generate(pool, spec_text, bridge_text, work):
    """编一遍、生成一遍。任何一处不收就拒绝，什么都没有动。"""
    work.mkdir(parents=True)
    spec = effective_spec(pool, spec_text, work)
    bridge = work / 'bridge.json'
    bridge.write_bytes(bridge_text.encode())
    run(sys.executable, '-I', INSTALL / 'ingresscheck.py', spec, bridge, check=True)
    run(sys.executable, '-I', INSTALL / 'mkfront.py', spec, work, check=True)
    run(sys.executable, '-I', INSTALL / 'mkbridge.py', bridge, work, spec, check=True)
    r = run(pool.root / 'bin/gateway-control', 'compile', '--spec', spec, '--output-gateway', work / 'gateway.yaml', '--output-policy', work / 'policy.json')
    if r.returncode or '"outcome":"COMPILED"' not in r.stdout:
        raise Refused(f'规格编不出来：{scrub((r.stdout + r.stderr).strip())[-1500:]}')
    drain = run(sys.executable, '-I', INSTALL / 'ingresscheck.py', '--drain', spec, check=True).stdout.strip()
    names = run(sys.executable, '-I', INSTALL / 'ingresscheck.py', '--bridge-names', bridge, check=True).stdout.strip()
    return {'spec': spec, 'files': {n: read(work / n) if (work / n).exists() else None for n in GENERATED},
            'snapshot': read(work / 'gateway.yaml'), 'drain': drain, 'names': names}


def installed_problems(pool, now):
    """盘上装着的和两份输入、装机包是不是一回事。now 是按现在的输入算出来的。"""
    out = []

    def same(path, want, what):
        if (read(path) if path.is_file() else None) != want:
            out.append(what)

    for f in sorted((HERE / 'bin').iterdir()):
        same(pool.root / 'bin' / f.name, read(f), f'装机包的 bin/{f.name} 与装着的不同')
    for f in sorted((HERE / 'compose').iterdir()):
        if f.suffix in ('.yml', '.sh') or f.name == 'front.nginx.conf':
            same(pool.C / f.name, read(f), f'装机包的 compose/{f.name} 与装着的不同')
    spec = read(now['spec'])
    same(pool.root / 'control/ingress-spec.json', spec, '规格改过还没 layout')
    same(pool.F / 'pool-base.json', spec, '规格改过还没跑 fabric')
    same(pool.root / 'control/bridge.json', read(pool.bridge_file), 'bridge.json 改过还没 layout')
    for name, data in now['files'].items():
        same(pool.C / name, data, f'{name} 不是按现在的规格生成的')
    same(pool.snapshot, now['snapshot'], '快照不是按现在的规格编的（config 还没跑）')
    same(pool.root / 'limiter/limits.json', read(pool.limits), 'LIMITS_FILE 与生效的限额文件不同（控制台改过就先 limits-export，否则先 layout）')
    if not pool.hold():
        same(pool.config, now['snapshot'], '在用的网关配置不是这份快照（回滚过，或规格改了还没 start）')
    return out


# ------------------------------------------------------------------ 应用连得上吗
def reach(network, address, host_header, other_networks):
    name, port = address.split(':')
    r = run('docker', 'network', 'inspect', network)
    if r.returncode:
        return None, f'docker 网络 {network} 不存在'

    def on(net_json):
        ids = list(net_json.get('Containers') or {})
        found = {}
        for c in json.loads(run('docker', 'inspect', *ids, check=True).stdout) if ids else []:
            net = c['NetworkSettings']['Networks'].get(net_json['Name']) or {}
            names = {c['Name'].lstrip('/'), *(net.get('Aliases') or []), *(net.get('DNSNames') or [])}
            found[c['Id']] = (c['Name'].lstrip('/'), names, net.get('IPAddress'))
        return found

    here = on(json.loads(r.stdout)[0])
    hits = [(i, c) for i, c in here.items() if name in c[1]]
    if not hits:
        names = '、'.join(sorted(c[0] for c in here.values())) or '没有容器'
        return None, f'网络 {network} 上没有叫 {name} 的容器（上面有：{names}）。应用起着吗？'
    for other in sorted(set(other_networks) - {network}):
        o = run('docker', 'network', 'inspect', other)
        if not o.returncode and any(name in c[1] and i not in here for i, c in on(json.loads(o.stdout)[0]).items()):
            return None, f'{name} 在另一个应用的网络 {other} 里也有，桥分不清；address 改写容器名'
    _cid, (container, _names, ip) = hits[0]
    try:
        conn = http.client.HTTPConnection(ip, int(port), timeout=3)
        conn.connect()
    except OSError as exc:
        return None, f'从本机连不上 {container}（{ip}:{port}）：{exc.strerror or exc}'
    try:
        conn.request('GET', '/', headers={'Host': host_header})
        answer = f'GET / 答 {conn.getresponse().status}'
    except (OSError, http.client.HTTPException):
        answer = 'GET / 没有答话'
    conn.close()
    return f'{container}:{port} 连得上，{answer}', None


# ------------------------------------------------------------------ 算要改什么
class Plan:
    def __init__(self):
        self.found, self.changes, self.notes, self.problems, self.todo = [], [], [], [], []
        self.spec_text = self.bridge_text = None
        self.start = self.changed = False
        self.recreate = set()


def list_diff(what, old, new):
    added, gone = [x for x in new if x not in old], [x for x in old if x not in new]
    parts = ([f'多了 {" ".join(added)}'] if added else []) + ([f'少了 {" ".join(gone)}'] if gone else [])
    return f'{what}：{"；".join(parts)}' if parts else None


def describe(key, old_spec, old_bridge, spec, bridge):
    get = lambda doc, k=key: next((b for b in doc['backends'] if b['key'] == k), None)  # noqa: E731
    a, b, x, y = get(old_spec), get(spec), get(old_bridge), get(bridge)
    scope = b['fabric']
    methods = lambda s: s.get('methods') or METHODS  # noqa: E731
    if a is None:
        out = [f'新应用 {key}：经桥接到网络 {y["network"]} 的 {y["upstream"]}，对外路径 /{key}/…',
               f'受众 {" ".join(b["audiences"])}；超时 {b["route_timeout"]}；请求体上限 {b["max_request_body"]}；'
               f'令牌{"原样给应用" if b.get("caller_token") == "PRESERVE" else "不给应用"}',
               f'开放给 Fabric：路径 {" ".join(scope["path_prefixes"])}；方法 {" ".join(scope.get("methods") or ["全部"])}']
        return out + ([f'不保存正文的路径：{" ".join(b["unrecorded_body_paths"])}'] if b.get('unrecorded_body_paths') else [])
    out = []
    old = a.get('fabric')
    if old is None:
        out.append(f'开始交给 Fabric：路径 {" ".join(scope["path_prefixes"])}；方法 {" ".join(scope.get("methods") or ["全部"])}')
    else:
        out += [list_diff('开放路径', old['path_prefixes'], scope['path_prefixes']), list_diff('开放方法', methods(old), methods(scope))]
    out.append(list_diff('受众', a['audiences'], b['audiences']))
    out.append(list_diff('转给应用的请求头', a.get('forward_request_headers', []), b.get('forward_request_headers', [])))
    out.append(list_diff('不保存正文的路径', a.get('unrecorded_body_paths', []), b.get('unrecorded_body_paths', [])))
    for field, label in (('route_timeout', '超时'), ('max_request_body', '请求体上限'), ('caller_token', '调用方令牌'), ('response_location', 'Location 头')):
        before, after = a.get(field, IMPLIED.get(field)), b.get(field, IMPLIED.get(field))
        if before != after:
            out.append(f'{label}：{before} → {after}')
    for field, label in (('upstream', '地址'), ('network', 'docker 网络'), ('host_header', '转给应用的 Host')):
        if x.get(field) != y.get(field):
            out.append(f'{label}：{x.get(field)} → {y.get(field)}')
    return [line for line in out if line]


def make_plan(pool, key, spec_text, bridge_text, work):
    """从现在的两份输入换到 spec_text、bridge_text（apply 和 back 共用）。"""
    plan = Plan()
    plan.spec_text, plan.bridge_text = spec_text, bridge_text
    old_spec_text, old_bridge_text = read(pool.spec_file).decode(), read(pool.bridge_file).decode()
    old_spec, spec = json.loads(old_spec_text), json.loads(spec_text)
    old_bridge, bridge = json.loads(old_bridge_text), json.loads(bridge_text)
    plan.changed = (old_spec, old_bridge) != (spec, bridge)
    now = generate(pool, old_spec_text, old_bridge_text, work / 'now')
    plan.problems += [f'盘上装着的和输入对不上：{p}。先按安装说明做完那一步再来' for p in installed_problems(pool, now)]
    if not plan.changed:
        return plan
    present = any(b['key'] == key for b in spec['backends'])
    if present:
        hand = closed_by(spec, key, [r for r in spec['routes'] if r['backend'] == key])
        if hand:
            scope = next(b for b in spec['backends'] if b['key'] == key)['fabric']
            paths = [line[line.index(' /') + 1:] for line in hand]
            advice = f'能覆盖它们的最小前缀：{json.dumps(widen(scope["path_prefixes"], paths))}'
            need = sorted({m for r in spec['routes'] if r['backend'] == key for m in r['allowed_methods']} - set(scope.get('methods') or METHODS), key=METHODS.index)
            if need:
                advice += f'；methods 还要加上 {" ".join(need)}'
            plan.problems.append(f'有 {len(hand)} 条手写路由在开放范围外（编译器不收）：\n' + '\n'.join('      ' + h for h in hand) + f'\n    {advice}')
            return plan
    new = generate(pool, spec_text, bridge_text, work / 'new')
    base = load(new['spec'])
    mkfabric.opened_backends(base)
    plan.changes = describe(key, old_spec, old_bridge, spec, bridge) if present else [f'拿掉应用 {key}：它的地址、桥上的接入、交给 Fabric 的范围都去掉']
    closing = mkfabric.outside_scope(base, pool.state())
    if closing:
        plan.changes.append(f'Fabric 发布过的 {len(closing)} 条路由落在新范围外，下一次发布（哪个应用都算）时关掉：\n' + '\n'.join('      ' + c for c in closing))
    if new['files']['backend-bridge.nginx.conf'] != now['files']['backend-bridge.nginx.conf'] or new['names'] != now['names'] \
            or new['files']['backend-bridge.yml'] != now['files']['backend-bridge.yml']:
        plan.recreate.add('backend-bridge')
    if any(new['files'][n] != now['files'][n] for n in ('ingress-front.nginx.conf', 'ingress-errors.js')):
        plan.recreate.add('front')
    if new['drain'] != now['drain']:
        plan.recreate.add('agentgateway')
    gateway = new['snapshot'] != now['snapshot']
    plan.start = bool(plan.recreate) or (gateway and not pool.hold())
    if plan.recreate:
        names = {'backend-bridge': '桥', 'front': 'front', 'agentgateway': '网关'}
        plan.notes.append(f'会断一下：重建{"、".join(names[s] for s in sorted(plan.recreate))}，每个约 0.25 秒，所有应用都受影响')
        if 'agentgateway' in plan.recreate:
            plan.notes.append('网关也重建，是因为最长超时变了（停机时等在途请求的时限跟着变）')
    else:
        plan.notes.append('不重建任何容器，不断流量')
    plan.notes.append('做的时候看守' + ('停一会儿；' if plan.start else '不停；') + 'gateway-fabric 停下再起，这几秒 Fabric 连不上')
    if gateway and pool.hold():
        plan.notes.append('受众、超时、请求头、不保存正文的路径这些网关里的设置，要到 Fabric 下一次发布才生效')
    return plan


def todo_after(pool, key, spec_text):
    """还剩哪几件要人做。"""
    old, new = json.loads(read(pool.spec_file)), json.loads(spec_text)
    b = next((b for b in new['backends'] if b['key'] == key), None)
    if b is None:
        return []
    a = next((a for a in old['backends'] if a['key'] == key), None)
    out = []
    if a is None or a['audiences'] != b['audiences']:
        out.append(f'Gatekeeper：要有受众 {" ".join(b["audiences"])}，和能取到它的客户端')
    out.append(f'Fabric：应用 {key} 点「发布应用」（开放范围变了的话，先让 Fabric 拿到新的入口摘录：新版自己取，旧版贴 {pool.F}/ingress-target.json）')
    size = max(mkfront.body_bytes(x['max_request_body']) for x in old['backends'])
    if mkfront.body_bytes(b['max_request_body']) > size:
        out.append(f'宿主机 nginx 站点：client_max_body_size 改到不小于 {b["max_request_body"]}')
    longest = max(mkfront.front_wait(mkfront.timeout_seconds(x['route_timeout'])) for x in old['backends'])
    seconds = mkfront.front_wait(mkfront.timeout_seconds(b['route_timeout']))
    if seconds > longest:
        out.append(f'宿主机 nginx 站点：proxy_read_timeout 和 proxy_send_timeout 改到大于 {seconds}s')
    return out


def show(plan):
    for line in plan.found:
        say(line)
    say('要改的：' if plan.changes else '和现在一样，没有要改的。')
    for line in plan.changes:
        say(f'  - {line}')
    for line in plan.notes:
        say(f'  * {line}')
    for line in plan.problems:
        say(f'  不过：{line}')


def ready(pool):
    """动手之前池要是好的。"""
    out = []
    running = containers(pool)
    down = [s for s in LONG_RUNNING if running.get(s, ('', '', ''))[2] != 'running']
    if down:
        out.append(f'池现在就不完整：{"、".join(down)} 没在跑')
    if unit_state(pool.fabric_unit) != 'active':
        out.append(f'{pool.fabric_unit} 没在跑：先 systemctl enable --now {pool.fabric_unit}')
    keeper = unit_state(pool.keeper_unit)
    if keeper == 'active' and not keeper_in_sync(pool):
        out.append(f'看守现在不是 IN_SYNC（http://{pool.metrics}/metrics）')
    elif keeper != 'active' and run('pgrep', '-f', '--', f'gateway-control keep .*--config-dir[= ]{pool.root}/pool/config').returncode == 0:
        out.append(f'有一个看守在跑，却不是单元 {pool.keeper_unit} 起的：先停掉它')
    return out


def check_app(pool, app, work, plan):
    """look 里与现场有关的几条。"""
    bridge = json.loads(plan.bridge_text)
    ok, bad = reach(app['network'], app['address'], app['host_header'], [b['network'] for b in bridge['backends'] if b['key'] != app['key']])
    if ok:
        plan.found.append(f'应用：{ok}')
    else:
        plan.problems.append(bad)
    plan.problems += ready(pool)


def look(pool, path, work):
    pool.require()
    try:
        app = parse_app(load(path))
    except (OSError, ValueError) as exc:
        raise Refused(f'读不了 {path}：{exc}')
    spec_text, bridge_text = read(pool.spec_file).decode(), read(pool.bridge_file).decode()
    spec, bridge = derive(json.loads(spec_text), json.loads(bridge_text), app)
    plan = make_plan(pool, app['key'], splice(spec_text, spec), splice(bridge_text, bridge), work)
    if plan.changed:
        check_app(pool, app, work, plan)
        plan.todo = todo_after(pool, app['key'], plan.spec_text)
    return app['key'], plan


# ------------------------------------------------------------------ 动手、退回
def tracked(pool):
    """layout、config、fabric、start 可能改的文件，加两份输入。"""
    files = [pool.spec_file, pool.bridge_file, pool.root / 'control/ingress-spec.json', pool.root / 'control/bridge.json',
             pool.root / 'pki/backend-bridge.crt', pool.root / 'pki/backend-bridge.key', pool.F / 'pool-base.json', pool.F / 'ingress-target.json']
    for d in (pool.C, pool.root / 'control/snapshots', pool.root / 'bridge-tls', pool.F / 'units'):
        files += sorted(d.glob('*'))
    return list(dict.fromkeys(f for f in files if f.is_file()))


def snapshot_of(pool):
    """退回之后要与之一样的东西。"""
    return {'files': {str(f): sha(read(f)) for f in tracked(pool)},
            'certs': {str(f): sha(read(f)) for f in sorted((pool.root / 'pki').glob('*.crt'))},
            'config': sha(read(pool.config)), 'containers': containers(pool),
            'units': {u: unit_state(u) for u in (pool.keeper_unit, pool.fabric_unit)}}


def save(path, meta):
    tmp = path / '.meta'
    tmp.write_text(json.dumps(meta, indent=1))
    os.replace(tmp, path / 'meta.json')


def make_backup(pool, key, action, plan):
    global LOG
    base = pool.root / 'backup'
    base.mkdir(mode=0o700, exist_ok=True)
    stamp = time.strftime('%Y%m%d-%H%M%S')
    for n in range(100):
        d = base / f'app-{key}-{stamp}-{n:02d}'
        try:
            d.mkdir(mode=0o700)
            break
        except FileExistsError:
            continue
    LOG = open(d / 'app.log', 'a', encoding='utf-8')
    os.chmod(d / 'app.log', 0o600)
    before = snapshot_of(pool)
    manifest = {}
    (d / 'files').mkdir(mode=0o700)
    for i, f in enumerate(tracked(pool)):
        st = f.stat()
        shutil.copyfile(f, d / 'files' / str(i))
        manifest[str(f)] = {'copy': str(i), 'mode': st.st_mode & 0o7777, 'uid': st.st_uid, 'gid': st.st_gid}
    for f, name in ((Path(pool.site), 'site.env'), (pool.config, 'config.yaml'), (pool.F / 'state/state.json', 'state.json')):
        if f.is_file():
            shutil.copyfile(f, d / name)
            os.chmod(d / name, 0o600)
    meta = {'action': action, 'key': key, 'status': 'in-progress', 'start': plan.start, 'recreate': sorted(plan.recreate),
            'published_before': bool((pool.published(key) or {}).get('routes')), 'units': before['units'], 'manifest': manifest,
            'before': {'spec': sha(read(pool.spec_file)), 'bridge': sha(read(pool.bridge_file))},
            'after': {'spec': sha(plan.spec_text.encode()), 'bridge': sha(plan.bridge_text.encode())}}
    save(d, meta)
    return d, meta, before


def write(path, data, mode, uid, gid):
    tmp = path.with_name(f'.{path.name}.app')
    tmp.write_bytes(data)
    os.chmod(tmp, mode)
    if os.geteuid() == 0:
        os.chown(tmp, uid, gid)
    os.replace(tmp, path)


def write_input(path, text):
    st = path.stat()
    if read(path) != text.encode():
        write(path, text.encode(), st.st_mode & 0o7777, st.st_uid, st.st_gid)


def restore_files(pool, backup, manifest):
    for name, m in manifest.items():
        path, data = Path(name), read(backup / 'files' / m['copy'])
        if not path.is_file() or read(path) != data or path.stat().st_mode & 0o7777 != m['mode']:
            write(path, data, m['mode'], m['uid'], m['gid'])
    for f in tracked(pool):
        if str(f) not in manifest:
            f.unlink()


def step(pool, name):
    """install.sh 的一步。自成一个进程组：收到中断时由这里停掉它，再退回。"""
    began = time.monotonic()
    log(f'--- install.sh {name}')
    p = subprocess.Popen(['bash', str(INSTALL / 'install.sh'), str(pool.site), name], stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                         text=True, errors='replace', start_new_session=True,
                         pass_fds=(LOCK.fileno(),))    # 本进程被 kill -9 时，这一步做完之前锁不放开
    try:
        out = p.communicate()[0]
    except BaseException:
        for sig in (signal.SIGTERM, signal.SIGKILL):
            try:
                os.killpg(p.pid, sig)
                p.communicate(timeout=20)
                break
            except ProcessLookupError:
                break
            except subprocess.TimeoutExpired:
                continue
        raise
    log(out)
    if p.returncode:
        say(f'  {name} 失败（退出码 {p.returncode}）：')
        for line in out.strip().splitlines()[-6:]:
            say(f'    {line}')
        raise Refused(f'{name} 这一步没做成')
    say(f'  {name} 好了（{time.monotonic() - began:.1f} 秒）')


def ignore(_number, _frame):
    """退回时不理会中断。用空的处理函数而不是 SIG_IGN：后者会传给子进程。"""


def signals(handler):
    for s in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
        signal.signal(s, handler)


def interrupt(number, _frame):
    signals(ignore)
    raise Interrupted(signal.Signals(number).name)


def differences(before, after, recreated, config):
    """退回或做完之后，哪里和该有的样子不一样。recreated 是本来就要重建的服务。"""
    out = [f'文件不同：{f}' for f in sorted(set(before['files']) | set(after['files'])) if before['files'].get(f) != after['files'].get(f)]
    out += [f'证书不同：{f}' for f in sorted(set(before['certs']) | set(after['certs']))
            if before['certs'].get(f) != after['certs'].get(f) and not ('backend-bridge' in recreated and f.endswith('/backend-bridge.crt'))]
    if after['config'] != config:
        out.append('在用的网关配置不同')
    a, b = before['containers'], after['containers']
    for s in sorted(set(a) | set(b)):
        if s in ONE_SHOT:
            continue
        if s not in b or b[s][2] != a.get(s, ('', '', ''))[2]:
            out.append(f'容器 {s} 的状态不同')
        elif s not in recreated and a[s][:2] != b[s][:2]:
            out.append(f'容器 {s} 被重建或重启过')
    return out


def bring_back(pool, units):
    """看守和 gateway-fabric 回到原来的运行状态。"""
    if units[pool.keeper_unit] in ('active', 'activating'):
        if unit_state(pool.keeper_unit) != 'active':
            systemctl('start', pool.keeper_unit)
        wait('看守没有回到 IN_SYNC', lambda: keeper_in_sync(pool), 120)
        say('  看守 IN_SYNC')
    if units[pool.fabric_unit] in ('active', 'activating'):
        systemctl('start', pool.fabric_unit)
        fabric_up(pool)
        say(f'  {pool.fabric_unit} 在跑')


def undo(pool, backup, meta, before, started):
    """放回备份里的字节；跑过 start 的再跑一遍，让容器换回去。返回和动手之前不一样的地方。"""
    trouble = []

    def attempt(what, f):
        try:
            f()
        except (Exception, Interrupted) as exc:  # noqa: BLE001 退回时一步不成也要做后面的
            trouble.append(f'{what}：{scrub(str(exc))}')

    attempt('停 gateway-fabric', lambda: systemctl('stop', pool.fabric_unit))
    if started:
        attempt('停看守', lambda: systemctl('stop', pool.keeper_unit))
    attempt('放回文件', lambda: restore_files(pool, backup, meta['manifest']))
    if started:
        attempt('start', lambda: step(pool, 'start'))
    attempt('恢复单元', lambda: bring_back(pool, meta['units']))
    if before:
        def compare():
            recreated = set(meta['recreate']) if started else set()
            config = before['config'] if pool.hold() else sha(read(pool.snapshot))
            trouble.extend(differences(before, snapshot_of(pool), recreated, config))
        attempt('核对', compare)
    return trouble


def perform(pool, key, action, plan):
    """备份、改、核对；任何一步不对或被中断就退回到动手之前。返回退出码。"""
    backup, meta, before = make_backup(pool, key, action, plan)
    say(f'备份和日志：{backup}')
    started = False
    try:
        signals(interrupt)
        systemctl('stop', pool.fabric_unit)
        # gateway-fabric 停了才查得准：没有结局的发布要等它们走完。
        unfinished = mkfabric.open_records(pool.state())
        if unfinished:
            raise Refused(f'Fabric 还有 {unfinished} 条没有结局的发布，等它们结束再来')
        if plan.start and before['units'][pool.keeper_unit] == 'active':
            systemctl('stop', pool.keeper_unit)
        write_input(pool.spec_file, plan.spec_text)
        write_input(pool.bridge_file, plan.bridge_text)
        say('  两份输入写好了')
        step(pool, 'layout')
        step(pool, 'config')
        if plan.start:
            started = True
            step(pool, 'start')
        step(pool, 'fabric')
        now = snapshot_of(pool)
        config = before['config'] if pool.hold() else sha(read(pool.snapshot))
        units_same = {k: v for k, v in now['files'].items() if '/fabric/units/' in k} == {k: v for k, v in before['files'].items() if '/fabric/units/' in k}
        wrong = differences(dict(before, files={}), dict(now, files={}), plan.recreate, config)
        if not units_same:
            wrong.append('生成的 systemd 单元变了：这条命令不换单元')
        if wrong:
            raise Refused('核对没过：' + '；'.join(wrong))
        say('  核对过了：没有动不该动的容器、证书、在用配置和单元')
        bring_back(pool, meta['units'])
    except BaseException as exc:  # noqa: BLE001 中断和没想到的错也要退回
        signals(ignore)
        reason = f'收到 {exc}' if isinstance(exc, Interrupted) else scrub(str(exc) or type(exc).__name__)
        say(f'没做成：{reason}')
        say('退回动手之前：')
        trouble = undo(pool, backup, meta, before, started)
        if trouble:
            say('结论：退回不完整，下面这些要人看：')
            for line in trouble:
                say(f'  - {line}')
            say(f'处理好原因之后再跑一次退回：install.sh {pool.site} app back {key}')
            return 1
        meta['status'] = 'reverted'
        save(backup, meta)
        say('结论：没有改成；已经退回，和动手之前一样。')
        return 1
    meta['status'] = 'applied'
    save(backup, meta)
    signals(signal.SIG_DFL)
    return 0


def backups(pool, key=None):
    out = []
    for d in sorted((pool.root / 'backup').glob('app-*')):
        if (d / 'meta.json').is_file():
            meta = load(d / 'meta.json')
            if key in (None, meta['key']):
                out.append((d, meta))
    return sorted(out, key=lambda x: x[0].name.rsplit('-', 3)[1:])


def unfinished(pool):
    return next(((d, m) for d, m in backups(pool) if m['status'] == 'in-progress'), None)


def lock(pool):
    global LOCK
    (pool.root / 'backup').mkdir(mode=0o700, exist_ok=True)
    LOCK = open(pool.root / 'backup/.app.lock', 'w')
    try:
        fcntl.flock(LOCK, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except OSError:
        raise Refused('另一个 app 命令（或它留下的一步）还在做，等它结束')


def apply(pool, path, work):
    lock(pool)
    left = unfinished(pool)
    if left:
        raise Refused(f'上一次（应用 {left[1]["key"]}）没做完。先跑 install.sh {pool.site} app back {left[1]["key"]}')
    key, plan = look(pool, path, work)
    show(plan)
    if plan.problems:
        say('结论：检查不过，什么也没有动。')
        return 1
    if not plan.changed:
        say('结论：没有变化，什么也没有做。')
        return 0
    say('动手：')
    code = perform(pool, key, 'apply', plan)
    if code == 0:
        say(f'结论：应用 {key} 改好了。' + ('第一次从 Fabric 发布之前，它的地址一律不通。' if not pool.published(key) else ''))
        say('还要做的：')
        for line in plan.todo:
            say(f'  - {line}')
    return code


def back(pool, key, work):
    lock(pool)
    pool.require()
    left = unfinished(pool)
    if left and left[1]['key'] != key:
        raise Refused(f'上一次是应用 {left[1]["key"]} 没做完，先退它：app back {left[1]["key"]}')
    done = [(d, m) for d, m in backups(pool, key) if m['status'] == 'in-progress' or (m['status'] == 'applied' and m['action'] == 'apply')]
    if not done:
        raise Refused(f'备份里没有可以退回的 {key}')
    backup, meta = left or done[-1]
    served = (pool.published(key) or {}).get('routes')
    if served and not (meta['status'] == 'in-progress' and meta['published_before']):
        raise Refused(f'Fabric 已经发布过 {key}（{len(served)} 条路由），不能从这里退。要拿下来在 Fabric 里撤下；要改回原来的开放范围，用原来的 app.json 再 apply 一次')
    current = {'spec': sha(read(pool.spec_file)), 'bridge': sha(read(pool.bridge_file))}
    if any(current[k] not in (meta['before'][k], meta['after'][k]) for k in current):
        raise Refused('那次之后两份输入又改过，退回会把后来的改动一起丢掉；什么也没有动')
    if meta['status'] == 'in-progress':
        global LOG
        LOG = open(backup / 'app.log', 'a', encoding='utf-8')
        say(f'上一次（{meta["action"]}）没做完，放回它动手之前的样子（{backup}）：')
        signals(ignore)
        trouble = undo(pool, backup, meta, None, meta['start'])
        if trouble:
            say('结论：退回不完整：')
            for line in trouble:
                say(f'  - {line}')
            return 1
        meta['status'] = 'reverted'
        save(backup, meta)
        say('结论：已经放回那次动手之前。')
        return 0
    copy_of = lambda f: read(backup / 'files' / meta['manifest'][str(f)]['copy']).decode()  # noqa: E731
    plan = make_plan(pool, key, copy_of(pool.spec_file), copy_of(pool.bridge_file), work)
    plan.problems += ready(pool) if plan.changed else []
    say(f'退回到 {backup.name} 动手之前。')
    show(plan)
    if plan.problems:
        say('结论：检查不过，什么也没有动。')
        return 1
    say('动手：')
    code = perform(pool, key, 'back', plan)
    if code == 0:
        meta['status'] = 'taken-back'
        save(backup, meta)
        say(f'结论：应用 {key} 已经退回到那次 apply 之前。')
    return code


# ------------------------------------------------------------------ 只读
def serving(pool, spec, key):
    b = next(b for b in spec['backends'] if b['key'] == key)
    hand = sum(1 for r in spec['routes'] if r['backend'] == key)
    taken = pool.published(key) if b.get('fabric') else None
    if taken is None:
        note = '（交给了 Fabric，还没发布过）' if b.get('fabric') else ''
        return f'手写 {hand} 条{note}' if hand or not b.get('fabric') else f'还没有路由{note}'
    if not taken.get('routes'):
        return '已在 Fabric 撤下，没有路由'
    return f'Fabric 发布 {len(taken["routes"])} 条（{taken.get("release_ref")}）'


def show_list(pool):
    spec = load(pool.spec_file)
    say(f'{"应用":<16}现在放行的')
    for b in spec['backends']:
        say(f'{b["key"]:<18}{serving(pool, spec, b["key"])}')
    if pool.state():
        say(f'代次 {pool.state().get("generation", 0)}')
    return 0


def check(pool, key, work):
    pool.require()
    spec, bridge = load(pool.spec_file), load(pool.bridge_file)
    if not any(b['key'] == key for b in spec['backends']):
        raise Refused(f'规格里没有应用 {key}')
    say(f'应用 {key}：{serving(pool, spec, key)}；代次 {pool.state().get("generation", 0)}')
    bad = ready(pool)
    for unit in (pool.keeper_unit, pool.fabric_unit):
        say(f'{unit}：{"在跑" if unit_state(unit) == "active" else "没在跑"}')
    if unit_state(pool.keeper_unit) != 'active':
        bad.append('看守没在跑')
    else:
        say(f'看守：{"IN_SYNC" if keeper_in_sync(pool) else "不是 IN_SYNC"}')
    entry = next((b for b in bridge['backends'] if b['key'] == key), None)
    if entry:
        ok, why = reach(entry['network'], entry['upstream'], entry.get('host_header') or key, [b['network'] for b in bridge['backends'] if b['key'] != key])
        say(f'应用：{ok}' if ok else f'应用：{why}')
        if why:
            bad.append(why)
    bad += installed_problems(pool, generate(pool, read(pool.spec_file).decode(), read(pool.bridge_file).decode(), work / 'now'))
    left = unfinished(pool)
    if left:
        bad.append(f'应用 {left[1]["key"]} 上一次没做完：app back {left[1]["key"]}')
    for line in bad:
        say(f'  不对：{line}')
    say('结论：' + ('有上面几处不对。' if bad else '一切正常。'))
    return 1 if bad else 0


def main(argv):
    ap = argparse.ArgumentParser(prog='install.sh <site.env> app', description='接一个应用')
    ap.add_argument('site')
    ap.add_argument('action', choices=['list', 'look', 'apply', 'check', 'back'])
    ap.add_argument('what', nargs='?', help='look、apply 给 app.json；check、back 给应用的 key')
    a = ap.parse_args(argv)
    if (a.action == 'list') != (a.what is None):
        ap.error('list 不带参数；look、apply 带 app.json；check、back 带应用的 key')
    try:
        with tempfile.TemporaryDirectory(prefix='idp-app-') as tmp:
            pool, work = Pool(a.site), Path(tmp)
            if a.action == 'list':
                return show_list(pool)
            if a.action == 'look':
                _key, plan = look(pool, a.what, work)
                show(plan)
                say('结论：' + ('检查不过。' if plan.problems else '可以 apply。' if plan.changed else '没有变化。'))
                if plan.changed and not plan.problems:
                    say('apply 之后还要做的：')
                    for line in plan.todo:
                        say(f'  - {line}')
                return 1 if plan.problems else 0
            if a.action == 'apply':
                return apply(pool, a.what, work)
            if a.action == 'check':
                return check(pool, a.what, work)
            return back(pool, a.what, work)
    except (Refused, mkfabric.Refused) as exc:
        say(f'不做：{exc}')
        return 1
    except (OSError, ValueError) as exc:
        say(f'不做：读不了要用的文件（要用 root 跑）：{scrub(str(exc))}')
        return 1


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
