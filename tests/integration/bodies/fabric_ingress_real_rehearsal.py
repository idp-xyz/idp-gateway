#!/usr/bin/env python3
"""Rehearsal: the APIs of two applications of our own published to an ingress pool by the REAL API Fabric (ADR-0039, Fabric ADR-0010), on this machine.
Not an acceptance pass. All names, contracts and routes are synthetic.

Real: install.sh of a bundle (layout, config, start; then fabric, start, the unit), front, gateway-limiter, the bridge, agentgateway, the keeper,
gateway-logd, gateway-fabric from the generated unit, fabric-api, fabric-portal, fabric-worker, fabric-migrate and fabric-import built from --fabric,
on a PostgreSQL container of this script's own. Stood in: the three applications (one echo container), the sign-in issuer (fabric-devidp).

Three backends behind one front: `alpha` (130 paths, 160 operations, hand-written routes made by mkroutes.py from its contract), `beta` (three
hand-written routes, one with HEAD where the contract has none), `gamma` (hand-written, not opened to Fabric). A caller probes each backend every
0.25 s from before the first step to after the last.

  flock <lock file> python3 fabric_ingress_real_rehearsal.py --work <dir> --fabric <checkout of API Fabric> [--bundle <bundle>]
      [--pause-at bind,publish,withdraw] [--hold]

--fabric is a checkout of API Fabric (its management API 0.49.0 or later); it is built from and not written to. --work is deleted and made anew.
Without --bundle one is built from this worktree (HEAD). Needs docker, Go and the images of the other rehearsals. Docker names start with
idp-gateway-up-real. Exit code 0 only if every check held; <work>/report.json names the commits of both repositories.
"""
from __future__ import annotations

import argparse, hashlib, http.client, json, os, re, shutil, signal, socket, ssl, sys, threading, time, traceback, uuid
from concurrent.futures import ThreadPoolExecutor
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import rig  # noqa: E402
import upgrade_rehearsal as ur  # noqa: E402
import capacity_upgrade_rehearsal as cap  # noqa: E402
import fabric_pool as fp  # noqa: E402
import fabric_ingress_rehearsal as fir  # noqa: E402
import fabric_sfintl_rehearsal as fs  # noqa: E402
from upgrade_rehearsal import sh, docker  # noqa: E402

ROOT = rig.ROOT
NAME = 'idp-gateway-up-real'
cap.NAME, cap.APP_NET = NAME, f'{NAME}-app'          # what cap.Env.cleanup removes: names of this script only
PG, DB, PG_IMAGE = f'{NAME}-pg', 'fabric_ingress_real', 'postgres:16.14'
KEYS = ('alpha', 'beta', 'gamma')
SCOPE = {'alpha': ['/api/v1', '/api/v2'], 'beta': ['/api/v1']}
GATEWAY_KEY = 'ingress'
ITEM = '7d9f3a10-0000-4000-8000-000000000001'
ALPHA_PROBES = (('GET', '/api/v1/resource-02'), ('GET', f'/api/v1/resource-05/{ITEM}'), ('POST', '/api/v1/resource-03'))
log = fs.log

ECHO = '''
import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
class S(ThreadingHTTPServer):
    daemon_threads = True
    request_queue_size = 1024
class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    timeout = 30
    def log_message(self, *a): pass
    def go(self):
        n = int(self.headers.get("content-length") or 0)
        if n: self.rfile.read(n)
        out = json.dumps({"backend": self.headers.get("host", "").split(".")[0], "method": self.command, "path": self.path}).encode()
        self.send_response(200); self.send_header("content-type", "application/json"); self.send_header("content-length", str(len(out))); self.end_headers()
        if self.command != "HEAD": self.wfile.write(out)
    do_GET = do_HEAD = do_POST = do_PUT = do_PATCH = do_DELETE = do_OPTIONS = go
S(("0.0.0.0", 8000), H).serve_forever()
'''


# ---------------------------------------------------------------------------------------------------------------- the contracts
def document(title: str, version: str, ops: list[tuple], notes: int = 1, changed: tuple = (), tree: bool = False) -> dict:
    """An OpenAPI 3.1.0 document as FastAPI writes one. ops: (method, path, summary). changed: operations that take one more optional parameter."""
    paths, schemas = {}, {
        'HTTPValidationError': {'type': 'object', 'title': 'HTTPValidationError', 'properties': {'detail': {'type': 'array', 'title': 'Detail', 'items': {'$ref': '#/components/schemas/ValidationError'}}}},
        'ValidationError': {'type': 'object', 'title': 'ValidationError', 'required': ['loc', 'msg', 'type'], 'properties': {
            'loc': {'type': 'array', 'title': 'Location', 'items': {'anyOf': [{'type': 'string'}, {'type': 'integer'}]}},
            'msg': {'type': 'string', 'title': 'Message'}, 'type': {'type': 'string', 'title': 'Error Type'}}},
        'Record': {'type': 'object', 'title': 'Record', 'required': ['name'], 'properties': {
            'name': {'type': 'string', 'title': 'Name', 'maxLength': 120}, 'status': {'type': 'string', 'title': 'Status', 'enum': ['DRAFT', 'ACTIVE', 'CLOSED']},
            'amount': {'anyOf': [{'type': 'number'}, {'type': 'string', 'pattern': r'^(?!^[-+.]*$)[+-]?0*\d*\.?\d*$'}], 'title': 'Amount'},
            'created_at': {'type': 'string', 'format': 'date-time', 'title': 'Created At'}}}}
    if tree:       # a schema that returns to itself through the items of a property, as the first real application has one
        schemas['Node'] = {'type': 'object', 'title': 'Node', 'required': ['name'], 'properties': {
            'name': {'type': 'string', 'title': 'Name'}, 'children': {'type': 'array', 'title': 'Children', 'items': {'$ref': '#/components/schemas/Node'}}}}
        schemas['Record']['properties']['tree'] = {'$ref': '#/components/schemas/Node'}
    for method, path, summary in ops:
        operation_id = re.sub(r'[^a-z0-9]+', '_', f'{method} {path}'.lower()).strip('_')
        parameters = [{'name': name, 'in': 'path', 'required': True, 'schema': {'type': 'string', 'title': name}} for name in re.findall(r'\{(\w+)\}', path)]
        if method == 'GET' and not path.endswith('}'):
            parameters += [{'name': n, 'in': 'query', 'required': False, 'schema': {'type': 'string', 'title': n}} for n in ('page', 'size', 'keyword')]
        if (method, path) in changed:
            parameters.append({'name': 'sort', 'in': 'query', 'required': False, 'description': 'Added in this version.', 'schema': {'type': 'string', 'title': 'sort'}})
        operation = {'summary': summary, 'operationId': operation_id, 'tags': [path.split('/')[3] if path.count('/') > 2 else 'other'],
                     'description': ' '.join([f'{summary} of the synthetic application. Amounts are decimals written as text. 示例接口，金额按十进制文本传递。'] * notes),
                     'responses': {'200': {'description': 'Successful Response', 'content': {'application/json': {'schema': {'$ref': '#/components/schemas/Record'}}}},
                                   '422': {'description': 'Validation Error', 'content': {'application/json': {'schema': {'$ref': '#/components/schemas/HTTPValidationError'}}}}}}
        if parameters:
            operation['parameters'] = parameters
        if method in ('POST', 'PUT', 'PATCH'):
            operation['requestBody'] = {'required': True, 'content': {'application/json': {'schema': {'$ref': '#/components/schemas/Record'}}}}
        paths.setdefault(path, {})[method.lower()] = operation
    return {'openapi': '3.1.0', 'info': {'title': title, 'version': version, 'description': 'Synthetic contract of a rehearsal.'}, 'paths': paths, 'components': {'schemas': schemas}}


def alpha_ops() -> list[tuple]:
    ops = []
    for r in range(30):
        base = f'/api/v1/resource-{r:02d}'
        ops += [('GET', base, f'List resource {r}'), ('POST', base, f'Create resource {r}'), ('GET', base + '/{item_id}', f'Read resource {r}'),
                ('GET', base + '/{item_id}/history', f'History of resource {r}'), ('POST', base + '/{item_id}/submit', f'Submit resource {r}')]
    return ops + [('GET', f'/api/v1/reports/summary-{n:02d}', f'Report {n}') for n in range(10)]


GONE = [('GET', '/api/v1/reports/summary-08'), ('GET', '/api/v1/reports/summary-09')]
ADDED = [('GET', '/api/v1/exports', 'List exports'), ('POST', '/api/v1/exports', 'Start an export'), ('POST', '/api/v1/resource-00/{item_id}/archive', 'Archive resource 0')]
CHANGED = (('GET', '/api/v1/resource-01'),)
ALPHA = {'1.0.0': alpha_ops()}
ALPHA['1.1.0'] = [o for o in ALPHA['1.0.0'] if o[:2] not in GONE] + ADDED
ALPHA['1.2.0'] = ALPHA['1.1.0'] + [('GET', '/api/v3/stray', 'Outside what the pool opened')]
ALPHA['1.3.0'] = ALPHA['1.1.0'] + [('GET', '/api/v2/extra', 'Inside what Fabric knows')]
BETA = {'1.0.0': [('GET', '/api/v1/status', 'Status'), ('GET', '/api/v1/notes', 'List notes'), ('POST', '/api/v1/notes', 'Create a note'),
                  ('GET', '/api/v1/notes/{note_id}', 'Read a note')]}
BETA['1.1.0'] = BETA['1.0.0'] + [('GET', '/api/v1/notes/{note_id}/tags', 'Tags of a note')]
BETA_HAND = {'/api/v1/status': ['GET', 'HEAD'], '/api/v1/notes': ['GET', 'POST'], '/api/v1/notes/{note_id}': ['GET']}
GAMMA_HAND = {'/api/v1/ping': ['GET'], '/api/v1/things': ['GET']}


def pairs(ops) -> set:
    return {(o[0], o[1]) for o in ops}


def paths_of(ops) -> int:
    return len({o[1] for o in ops})


# ---------------------------------------------------------------------------------------------------------------- the pool
def hand_route(backend: str, path: str, methods: list[str]) -> dict:
    slug = re.sub(r'[^a-z0-9]+', '-', path.lower()).strip('-')
    return {'intent_id': f'gwi-hand-{backend}-{slug}', 'route_id': f'hand-{backend}-{slug}', 'backend': backend,
            'logical_path': re.sub(r'\{(\w+)\}', lambda m: '{' + m.group(1).lower() + '}', path), 'allowed_methods': methods,
            'api_asset_ref': f'apiasset:rehearsal/{backend}', 'authz_profile': 'public-oidc-jwt-v1', 'approval_ref': 'APPROVAL-HAND-0001',
            'expected_generation': 0, 'transport': 'HTTP', 'policy_bundle_ref': 'policy:ingress-standard-v1'}


def pool_spec() -> dict:
    spec = ur.ingress_spec()
    spec['pool']['notes'] = 'Rehearsal of the ingress published by API Fabric. Not a product value.'
    model = spec['backends'][0]
    spec['backends'] = [{**model, 'key': k, 'backend_service_ref': f'service:rehearsal/{k}', 'hostname': f'{k}.ingress.example', 'audiences': [f'aud-{k}'],
                         'upstream_sni': f'{k}.bridge.idp.test'} for k in KEYS]
    spec['routes'] = [hand_route('beta', p, m) for p, m in BETA_HAND.items()] + [hand_route('gamma', p, m) for p, m in GAMMA_HAND.items()]
    return spec


class RotatingProbe(fs.Probe):
    """fs.Probe over several routes in turn, one request per 0.25 s; the token is renewed."""

    def __init__(self, name: str, port: int, routes: list[tuple], token, business):
        self.routes, self.n = routes, 0

        def headers():
            # http.client reads self.method and self.path before the headers are asked for, so this chooses the route of the NEXT request.
            self.n += 1
            self.method, self.path = self.routes[self.n % len(self.routes)]
            self.body = b'{}' if self.method == 'POST' else None
            return {'Authorization': 'Bearer ' + token(), 'Content-Type': 'application/json'}
        method, path = routes[0]
        super().__init__(name, port, method, path, headers, b'{}' if method == 'POST' else None, business)


class DropProxy:
    """Between fabric-worker and gateway-fabric, HTTP over mTLS on both sides with the pool's own certificates: it can throw away one answer to a submit."""

    def __init__(self, p: fir.IngressPool, port: int):
        self.p, self.drop, self.posts = p, 0, []
        proxy = self

        class H(BaseHTTPRequestHandler):
            protocol_version = 'HTTP/1.1'

            def log_message(self, *a):
                pass

            def relay(self):
                n = int(self.headers.get('content-length') or 0)
                body = self.rfile.read(n) if n else None
                status, answer = proxy.p.fabric_request(self.command, self.path, body)
                if self.command == 'POST':
                    proxy.posts.append({'status': status, 'body': hashlib.sha256(body or b'').hexdigest()[:12], 'dropped': proxy.drop > 0})
                    if proxy.drop > 0:
                        proxy.drop -= 1
                        self.close_connection = True
                        self.connection.shutdown(socket.SHUT_RDWR)
                        return
                data = json.dumps(answer).encode()
                self.send_response(status or 502)
                self.send_header('content-type', 'application/json')
                self.send_header('content-length', str(len(data)))
                self.end_headers()
                self.wfile.write(data)
            do_GET = do_POST = relay

        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        ctx.load_cert_chain(str(p.F / 'tls/server.crt'), str(p.F / 'tls/server.key'))
        ctx.verify_mode = ssl.CERT_REQUIRED
        ctx.load_verify_locations(cafile=str(p.F / 'tls/client-ca.crt'))
        self.server = ThreadingHTTPServer(('127.0.0.1', port), H)
        self.server.socket = ctx.wrap_socket(self.server.socket, server_side=True)
        self.server.daemon_threads = True
        threading.Thread(target=self.server.serve_forever, daemon=True).start()


class Fabric(fs.Fabric):
    def raw(self, method: str, path: str, body=None, sub='op', headers=None):
        """As fs.Fabric.raw; a body given as bytes goes out unchanged."""
        if not isinstance(body, bytes):
            return super().raw(method, path, body, sub, headers)
        c = http.client.HTTPConnection('127.0.0.1', fs.API, timeout=40)
        c.request(method, path, body=body, headers={'Authorization': 'Bearer ' + self.token(sub), 'Content-Type': 'application/json', **(headers or {})})
        r = c.getresponse()
        data = r.read()
        c.close()
        return r.status, json.loads(data or b'null')


# ---------------------------------------------------------------------------------------------------------------- the rehearsal
class Run(fs.Run):
    """check, note, step, bad, quiet, release and wait_for are those of the SF rehearsal."""

    def __init__(self, a):
        self.a = a
        self.work = a.work.resolve()
        given = a.bundle
        a.old = a.new = given.resolve() if given else self.work / 'bundle'
        self.env = cap.Env(a)
        self.bundle = self.env.old
        fs.PG_CONTAINER, fs.DB = PG, DB
        fs.PG_PORT, fs.DEVIDP, fs.API, fs.PORTAL_PROXY, fs.PORTAL, self.proxy_port = rig.free_ports(6)
        fs.ISS = f'http://127.0.0.1:{fs.DEVIDP}'
        self.report: dict = {'fabric': sh(['git', '-C', str(a.fabric), 'rev-parse', '--short', 'HEAD']).stdout.strip(),
                             'gateway': sh(['git', '-C', str(ROOT), 'rev-parse', '--short', 'HEAD']).stdout.strip(), 'measured': {}, 'seconds per step': {}}
        self.fabric = Fabric(self.work, a.fabric)
        self.checks, self.windows, self.probes, self.allowed = [], [], [], []
        self.p: fir.IngressPool | None = None
        self.drop: DropProxy | None = None
        self.releases: dict = {}
        self.short_of_files = 0
        self.undecided: list = []

    # -------------------------------------------------------------- set-up
    def build(self):
        if not self.a.bundle:
            dist = self.work / 'console-dist'
            dist.mkdir()
            (dist / 'index.html').write_text('<!doctype html><title>rehearsal</title>\n')
            sh(['bash', str(ROOT / 'deploy/install/make-bundle.sh'), str(self.bundle), 'HEAD'], env=dict(os.environ, CONSOLE_DIST=str(dist), GO=rig.GO))
        self.report['bundle'] = (self.bundle / 'SOURCE').read_text().strip()
        self.fabric.build()
        sh([rig.GO, 'build', '-o', str(self.fabric.bin) + '/', './cmd/fabric-import'], cwd=self.a.fabric)

    def database(self):
        docker('run', '-d', '--name', PG, '--tmpfs', '/var/lib/postgresql/data', '-p', f'127.0.0.1:{fs.PG_PORT}:5432', '-e', 'POSTGRES_USER=fabric',
               '-e', 'POSTGRES_PASSWORD=fabric', '-e', 'POSTGRES_DB=postgres', '-e', 'POSTGRES_INITDB_ARGS=--encoding=UTF8 --locale=C.UTF-8', PG_IMAGE)
        end = time.time() + 90
        while docker('exec', PG, 'pg_isready', '-h', '127.0.0.1', '-U', 'fabric', check=False).returncode:
            if time.time() > end:
                raise RuntimeError('PostgreSQL did not come up')
            time.sleep(0.5)
        self.fabric.psql("CREATE ROLE fabric_app LOGIN PASSWORD 'fabric_app' NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE")

    def contracts(self):
        """alpha's goes through `fabric-import prepare`, from what the application would generate of itself (admin and health paths included)."""
        self.text: dict = {}
        for version, ops in ALPHA.items():
            extra = [('GET', '/api/v1/admin/users', 'Admin'), ('POST', '/api/v1/admin/users', 'Admin'), ('GET', '/health', 'Health')]
            raw = document('Synthetic Operations API', version, ops + extra, notes=5, changed=CHANGED if version != '1.0.0' else (), tree=True)
            raw['paths']['/health']['get']['security'] = []
            src, out = self.work / f'alpha-{version}.app.json', self.work / f'alpha-{version}.json'
            src.write_text(json.dumps(raw, ensure_ascii=False))
            r = sh([str(self.fabric.bin / 'fabric-import'), 'prepare', '-in', str(src), '-out', str(out), '-include', '/api', '-exclude-segment', 'admin', '-ingress-token'])
            self.text['alpha', version] = out.read_text()
            if version == '1.0.0':
                self.note('fabric-import prepare (alpha 1.0.0)', {'said': r.stdout.strip().splitlines(), 'bytes': out.stat().st_size})
                prepared = json.loads(out.read_text())
                got = {(m.upper(), path) for path, item in prepared['paths'].items() for m in item}
                self.check('set-up: prepare keeps the 130 paths and 160 operations of alpha, OpenAPI 3.1.0, about 300 KB',
                           got == pairs(ops) and paths_of(ops) == 130 and len(got) == 160 and prepared['openapi'] == '3.1.0' and 200_000 < out.stat().st_size < 500_000,
                           [len(got), out.stat().st_size])
                node = prepared['components']['schemas'].get('Node') or {}
                self.check('set-up: the prepared contract of alpha keeps a schema that returns to itself',
                           node.get('properties', {}).get('children', {}).get('items') == {'$ref': '#/components/schemas/Node'}, node)
        for version, ops in BETA.items():
            d = document('Synthetic Notes API', version, ops)
            d['components']['securitySchemes'] = {'ingressToken': {'type': 'http', 'scheme': 'bearer', 'bearerFormat': 'JWT'}}
            d['security'] = [{'ingressToken': []}]
            self.text['beta', version] = json.dumps(d, indent=1, ensure_ascii=False)

    def build_pool(self):
        env, w = self.env, self.work
        docker('network', 'create', cap.APP_NET)
        (w / 'app.py').write_text(ECHO)
        aliases = [x for k in KEYS for x in ('--network-alias', f'echo-{k}')]
        docker('run', '-d', '--name', f'{NAME}-app-a', '--network', cap.APP_NET, *aliases, '-u', f'{os.getuid()}:{os.getgid()}', '-v', f'{w}/app.py:/app.py:ro', ur.TOOLS_IMAGE, 'python', '/app.py')
        p = ur.Pool(w, 'real', 'ingress')
        p.pool_name = NAME
        p.ports['authz_ops'] = rig.free_port()
        env.p = p
        self.spec_file = w / 'ingress-spec.json'
        self.spec = pool_spec()
        self.write_spec()
        sh(['python3', '-I', str(self.bundle / 'install/mkroutes.py'), '--openapi', str(w / 'alpha-1.0.0.json'), '--backend', 'alpha', '--spec', str(self.spec_file), '--out', str(self.spec_file)])
        self.spec = json.loads(self.spec_file.read_text())
        (w / 'ingress-bridge.json').write_text(json.dumps({'listen_port': 9443, 'gateway_name': cap.BRIDGE_NAME, 'backends': [
            {'key': k, 'server_name': f'{k}.bridge.idp.test', 'upstream': f'echo-{k}:8000', 'host_header': f'{k}.app.example', 'network': cap.APP_NET} for k in KEYS]}, indent=1))
        (w / 'ingress-limits.json').write_text(json.dumps({'version': 'rehearsal-1', 'rules': [
            {'id': 'per-caller', 'key_dimensions': ['backend', 'subject'], 'max_requests': 2000, 'window_seconds': 2, 'burst': 2000}]}))
        p.site.write_text(f"""ROOT={p.root}
RUN_USER={ur.USER}
POOL_NAME={p.pool_name}
KIND=ingress
INGRESS_SPEC={self.spec_file}
BRIDGE_SPEC={w / 'ingress-bridge.json'}
LIMITS_FILE={w / 'ingress-limits.json'}
LIMITER_ADMIN_PORT={p.ports['limiter_admin']}
CALLERS_LISTEN=127.0.0.1:{p.ports['callers']}
READBACK_PORT={p.ports['readback']}
STAGING_PORT={p.ports['staging']}
KEEPER_METRICS_LISTEN=127.0.0.1:{p.ports['metrics']}
JWKS_URL=
EXTRA_COMPOSE=
GATEWAY_IMAGE={ur.GATEWAY_IMAGE}
EGRESS_IMAGE={ur.EGRESS_IMAGE}
LOGD_ADDR=127.0.0.1:{env.logd_port}
LOG_POOL=ingress
OTLP_ADDR={env.host_ip}:{env.otlp_port}
OTLP_STDOUT=local
OPS_CA_FILE={env.opsdir / 'ops-ca.crt'}
""")

        def after_layout():
            shutil.copy(env.keys.jwks, p.root / 'pool/tls/jwks.json')
            env.logd_start('ingress', f"ingress {(p.root / 'secrets/otlp-token').read_text().strip()}\n", 'run')

        cap.finish_install(env, p, self.bundle, after_layout)
        cap.units_and_keeper(env, p, self.bundle, 'hand')
        self.p = fir.IngressPool.adopt(p)

    def write_spec(self):
        self.spec_file.write_text(json.dumps(self.spec, indent=2, ensure_ascii=False) + '\n')

    # -------------------------------------------------------------- callers
    def token(self, backend: str) -> str:
        cache = self.__dict__.setdefault('tokens', {})
        if backend not in cache or time.time() - cache[backend][0] > 600:
            cache[backend] = (time.time(), self.env.keys.token(subject='rehearsal-caller', tenant='tenant-r', iss=ur.ISSUER, aud=f'aud-{backend}'))
        return cache[backend][1]

    def get(self, backend: str, method: str, path: str) -> tuple:
        path = f'/{backend}' + re.sub(r'\{\w+\}', ITEM, path)
        body = b'{}' if method in ('POST', 'PUT', 'PATCH') else None
        status, data = ur.http_call(self.p.ports['callers'], method, path, {'Authorization': 'Bearer ' + self.token(backend), 'Content-Type': 'application/json'}, body, timeout=15)
        return status, data

    def sweep(self, step: str, backend: str, serving: set, gone: set):
        """Every operation of `serving` answers 200 from its own backend; every one of `gone` is 404."""
        want = [(m, path, 200) for m, path in sorted(serving)] + [(m, path, 404) for m, path in sorted(gone - serving)]
        with ThreadPoolExecutor(8) as pool:
            got = list(pool.map(lambda x: self.get(backend, x[0], x[1]), want))
        wrong = [(m, path, status) for (m, path, expect), (status, data) in zip(want, got)
                 if status != expect or (expect == 200 and m != 'HEAD' and f'"backend": "{backend}"'.encode() not in data)]
        self.check(f'{step}: {backend}: {len(serving)} operations answer 200, {len(gone - serving)} are 404', not wrong, wrong[:8])
        seen = self.gateway_files()
        if seen:
            self.report.setdefault('open files of agentgateway after a sweep', []).append({'step': step, 'backend': backend, **seen})
            log(f'   agentgateway open files: {seen}')

    def gateway_files(self) -> dict | None:
        """The descriptors the gateway process holds and its limit, from /proc (None where this user may not look)."""
        pid = docker('inspect', '-f', '{{.State.Pid}}', f'{NAME}-agentgateway-1', check=False).stdout.strip()
        try:
            limit = re.search(r'Max open files\s+(\d+)', Path(f'/proc/{pid}/limits').read_text()).group(1)
        except (OSError, AttributeError):
            return None
        try:
            return {'soft limit': int(limit), 'open': len(os.listdir(f'/proc/{pid}/fd'))}
        except OSError:
            return {'soft limit': int(limit)}

    def note_gateway_log(self):
        """Kept before the container is replaced or removed: did the gateway run out of descriptors."""
        r = docker('logs', f'{NAME}-agentgateway-1', check=False)
        lines = [x for x in (r.stdout + r.stderr).splitlines() if 'Too many open files' in x]
        self.short_of_files += len(lines)
        if lines:
            self.report.setdefault('gateway: first lines about open files', lines[0][:400])

    def start_probes(self):
        for backend, routes in (('alpha', ALPHA_PROBES), ('beta', (('GET', '/api/v1/status'), ('GET', '/api/v1/notes'))), ('gamma', (('GET', '/api/v1/ping'),))):
            routes = [(m, f'/{backend}{path}') for m, path in routes]
            probe = RotatingProbe(backend, self.p.ports['callers'], routes, lambda b=backend: self.token(b),
                                  lambda d, b=backend: f'"backend": "{b}"'.encode() in d)
            self.probes.append(probe)
            probe.start()

    def expect(self, step: str, *allowed: str):
        """After a step: no probe failed, but those of the backends the step says may."""
        self.allowed.append((step, allowed))
        for backend in KEYS:
            if backend not in allowed:
                self.quiet(backend, step)

    def callers(self, step: str) -> dict:
        return {name: {'not 200': w['not 200'], 'longest (s)': w['longest without 200 (s)'], 'statuses': w['statuses']}
                for name, w in self.bad('', step).items()} or 'no failure'

    # -------------------------------------------------------------- what both sides say
    def config(self) -> bytes:
        return (self.p.root / 'pool/config/config.yaml').read_bytes()

    def generation(self) -> int:
        return self.p.state().get('generation', 0)

    def status(self, backend: str) -> dict:
        code, view = self.p.fabric_request('GET', f'/v1/route-sets/{backend}/status')
        return view if code == 200 else {'http': code, **view}

    def target(self) -> dict:
        return self.fabric.call('GET', f'{self.P}/ingress-targets/{self.T}')

    def asset_path(self, backend: str) -> str:
        return f"{self.P}/ingress-targets/{self.T}/assets/{self.assets[backend]['id']}"

    def slot(self, backend: str) -> dict:
        return self.fabric.call('GET', self.asset_path(backend))

    def board(self, backend: str) -> dict:
        """The ingress part of the backend's placement on the release board."""
        for item in self.fabric.call('GET', self.P + '/release-board')['items']:
            if item['asset']['api_asset_id'] == self.assets[backend]['id']:
                return next((x.get('ingress') or {} for x in item.get('placements') or [] if x.get('target_id') == self.T), {})
        return {}

    def counted(self, label: str, backend: str, operations: int):
        """in_effect_operation_count on the slot and on the board."""
        got = [self.slot(backend).get('in_effect_operation_count'), self.board(backend).get('in_effect_operation_count')]
        self.check(f'{label}: slot and board count {operations} operations in effect', got == [operations, operations], got)

    def by_hand(self, label: str, backend: str, routes: int, operations: int):
        """Before the first publication: what the excerpt says, without a reading of the gateway."""
        seen = [self.slot(backend).get('serving'), self.board(backend).get('serving')]
        want = {'source': 'HANDWRITTEN', 'route_count': routes}
        self.check(f'{label}: slot and board serve HANDWRITTEN, {routes} routes, no read_at', seen == [want, want], seen)
        self.counted(label, backend, operations)

    def fingerprint(self) -> tuple:
        return hashlib.sha256(self.config()).hexdigest()[:12], self.generation()

    def key(self) -> dict:
        return {'Idempotency-Key': 'reh-' + uuid.uuid4().hex}

    def preview(self, backend: str, version: str) -> dict:
        return self.fabric.call('POST', self.asset_path(backend) + '/preview', {'release_id': self.releases[backend, version]})

    def click_publish(self, backend: str, version: str, ack=()) -> tuple:
        """The publish button: POST .../releases/{id}/publish with the ingress target as destination."""
        destination = {'kind': 'GATEWAY_INGRESS', 'target_id': self.T, 'expected_generation': self.slot(backend)['generation']}
        if ack:
            destination['acknowledged_closures'] = list(ack)
        status, out = self.fabric.raw('POST', f"{self.assets[backend]['path']}/releases/{self.releases[backend, version]}/publish",
                                      {'reason': 'local rehearsal', 'destinations': [destination]}, headers=self.key())
        return status, out['destinations'][0]['operation']['operation_id'] if status < 300 else out

    def click(self, backend: str, action: str, version: str | None = None, ack=()) -> tuple:
        body = {'action': action, 'expected_generation': self.slot(backend)['generation'], 'reason': 'local rehearsal'}
        if version:
            body['release_id'] = self.releases[backend, version]
        if ack:
            body['acknowledged_closures'] = list(ack)
        status, out = self.fabric.raw('POST', self.asset_path(backend) + '/operations', body, headers=self.key())
        return status, out.get('operation_id') if status < 300 else out

    def wait(self, backend: str, op: str, seconds=90, t0=None) -> dict:
        """Until the submission of the operation has an end in Fabric, or the target is paused."""
        t0 = t0 or time.time()
        end = time.time() + seconds
        while True:
            slot = self.slot(backend)
            sub = slot.get('latest_submission') or {}
            done = sub.get('operation_id') == op and (sub.get('concluded_at') or sub.get('status') in fs.TERMINAL_STATUS)
            if sub.get('gateway_state') in ('UNKNOWN', 'PARTIAL') and not sub.get('concluded_at'):
                self.undecided.append((backend, sub['gateway_state'], slot.get('serving'), slot.get('in_effect_operation_count')))
            if done or slot.get('paused') or time.time() > end:
                return {'seconds': round(time.time() - t0, 2), 'ended': bool(done), 'slot': slot, 'sub': sub}
            time.sleep(0.15)

    def in_effect(self, label: str, backend: str, version: str, ops: list, clicked: tuple, t0: float, seconds=90) -> dict:
        """The publication clicked is in effect on both sides: Fabric ALL_ACTIVE, equal digests, the status says this release with these routes."""
        status, op = clicked
        if status >= 300:
            self.check(f'{label}: Fabric takes the publication', False, [status, op])
            raise RuntimeError(f'{label}: publish refused {status} {op}')
        done = self.wait(backend, op, seconds, t0)
        slot, sub = done['slot'], done['sub']
        view = self.status(backend)
        latest, serving = view.get('latest') or {}, view.get('serving') or {}
        digests = [sub.get('desired_digest'), sub.get('observed_digest'), latest.get('desired_digest'), latest.get('observed_digest')]
        known = self.target()['known_generation']
        measured = {'seconds click to in effect': done['seconds'], 'generation': {'gateway': view.get('generation'), 'fabric knows': known, 'slot': slot.get('generation')},
                    'digests fabric/gateway': [(d or '')[:12] for d in digests],
                    'serving': {k: serving.get(k) for k in ('source', 'route_count')} | {'release': version if serving.get('release_ref', '').endswith(self.releases[backend, version]) else serving.get('release_ref')},
                    'fabric': {'route_summary': slot.get('route_summary'), 'gateway_state': sub.get('gateway_state'), 'attempts': sub.get('attempts'),
                               'operation_count': sub.get('operation_count'), 'in_effect_operation_count': slot.get('in_effect_operation_count')}}
        self.report['measured'][label] = measured
        log(f'   {label}: {json.dumps(measured)}')
        self.check(f'{label}: in effect in Fabric (ALL_ACTIVE, the release in effect is {version})', done['ended'] and slot.get('route_summary') == 'ALL_ACTIVE'
                   and slot.get('in_effect_release_id') == self.releases[backend, version] and sub.get('gateway_state') == 'ACTIVE', {'sub': sub, 'slot': slot.get('route_summary'), 'paused': slot.get('paused')})
        self.check(f'{label}: the digests are equal on both sides', all(digests) and len(set(digests)) == 1 and latest.get('idempotency_key') == sub.get('idempotency_key'), [digests, latest])
        self.check(f'{label}: the status serves this release with {paths_of(ops)} routes', serving.get('source') == 'FABRIC' and serving.get('route_count') == paths_of(ops)
                   and serving.get('release_ref', '').endswith(self.releases[backend, version]), view)
        fabric_serving = slot.get('serving') or {}
        counts = [fabric_serving.get('source') == 'FABRIC', fabric_serving.get('route_count') == paths_of(ops), sub.get('route_count') == paths_of(ops), known == view.get('generation')]
        self.check(f'{label}: Fabric says the same (serving, route count, generation)', all(counts) and fabric_serving.get('read_at'), [counts, fabric_serving, sub.get('route_count'), known])
        self.check(f'{label}: the submission holds {len(ops)} operations', sub.get('operation_count') == len(ops), sub.get('operation_count'))
        self.counted(label, backend, len(ops))
        return measured

    def publish(self, label: str, backend: str, version: str, ops: list, ack=(), action=None) -> dict:
        t0 = time.time()
        # a RESUBMIT names no release: it sends the one the slot points at
        clicked = self.click(backend, action, None if action == 'RESUBMIT' else version, ack) if action else self.click_publish(backend, version, ack)
        return self.in_effect(label, backend, version, ops, clicked, t0)

    def refused_by_gateway(self, label: str, backend: str, clicked: tuple, want: list) -> None:
        """Fabric queued it, the gateway refused the whole set, Fabric shows why; nothing changed."""
        status, op = clicked
        self.check(f'{label}: Fabric takes the publication', status < 300, [status, op])
        done = self.wait(backend, op, 60)
        sub = done['sub']
        got = [(x['reason'], x['path'], x['method']) for x in sub.get('problems') or []]
        self.check(f'{label}: Fabric shows the refusal of the gateway with its list', sub.get('status') == 'REJECTED' and got == want and sub.get('problem_count') == len(want)
                   and done['slot'].get('route_summary') == 'NEEDS_ATTENTION', {'sub': sub, 'slot': done['slot'].get('route_summary')})
        self.report['measured'][label] = {'seconds click to refusal': done['seconds'], 'fabric': {'status': sub.get('status'), 'problems': got}}

    def respec(self, label: str, edit):
        """README "以后改后端": change INGRESS_SPEC, layout, config, fabric, start, restart the unit."""
        p = self.p
        edit(self.spec)
        self.write_spec()
        for name in ('layout', 'config', 'fabric', 'start'):
            r = p.install(self.bundle, name, check=False)
            if name == 'layout':
                p.fix_logd_address(self.env.logd_port)
            if r.returncode:
                raise RuntimeError(f'{label}: {name}: {(r.stdout + r.stderr)[-1500:]}')
        p.stop_fabric_proc()
        p.start_fabric_proc(p.F / 'units')

    def occupy(self) -> socket.socket:
        s = socket.socket()
        s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        s.bind(('127.0.0.1', self.p.ports['staging']))
        s.listen(1)
        return s

    # -------------------------------------------------------------- Fabric data
    def base_data(self):
        f = self.fabric
        me = {'issuer': fs.ISS, 'subject': 'op'}
        product = f.call('POST', '/v1/products', {'product_key': 'idp-own', 'display_name': 'Own APIs', 'owner_organization': {'identity_provider': fs.ISS, 'organization': 'org-idp'},
                                                  'owners': [me]}, sub='admin')['product_id']
        self.P = f'/v1/products/{product}'
        for role in ('security_admin', 'security_reviewer'):
            f.call('POST', self.P + '/role-assignments', {'principal': me, 'role': role})
        ws = f.call('POST', self.P + '/workspaces', {'workspace_key': 'apps', 'display_name': 'Applications'})['workspace_id']
        for role in ('workspace_maintainer', 'internal_author', 'internal_publisher'):
            f.call('POST', f'{self.P}/workspaces/{ws}/memberships', {'member': me, 'role': role})
        self.assets = {}
        for key in ('alpha', 'beta'):
            aid = f.call('POST', self.P + '/assets', {'workspace_id': ws, 'asset_key': f'{key}-api', 'display_name': f'Synthetic {key}', 'domain_key': 'operations', 'api_kind': 'HTTP'})['api_asset_id']
            self.assets[key] = {'id': aid, 'path': f'{self.P}/assets/{aid}'}

    def prepare_release(self, backend: str, version: str):
        self.releases[backend, version] = self.release(backend, self.text[backend, version], version)

    def bind(self, backend: str):
        version = self.target()['configuration_version']
        self.fabric.call('PUT', f'{self.P}/ingress-targets/{self.T}/backends/{backend}/binding', {'expected_version': version, 'api_asset_id': self.assets[backend]['id']})

    def portal(self) -> str:
        return f'portal http://127.0.0.1:{fs.PORTAL_PROXY}/ product idp-own'

    def wait_clicked(self, backend: str, before: str | None) -> str:
        """After a pause: the operation the person at the browser made."""
        while True:
            op = (self.slot(backend).get('latest_submission') or {}).get('operation_id')
            if op and op != before:
                return op
            time.sleep(0.2)

    # -------------------------------------------------------------- the steps
    def run(self):
        env, f = self.env, self.fabric
        pauses = [x for x in self.a.pause_at.split(',') if x]
        began = time.time()

        def mark(name):
            self.report['seconds per step'][name] = round(time.time() - began, 1)
            log(f'== {name} ended at {self.report["seconds per step"][name]} s of the run')
        log('building the bundle and Fabric')
        self.build()
        mark('set-up: build')
        self.contracts()
        self.database()
        f.start(portal=bool(pauses or self.a.hold))
        log('building the ingress pool (hand-published)')
        self.build_pool()
        p = self.p
        self.base_data()
        self.start_probes()
        time.sleep(1)
        with self.step('0 baseline'):
            time.sleep(3)
        self.expect('0 baseline')
        hand = self.config()
        for key, ops in (('alpha', ALPHA['1.0.0']), ('beta', BETA['1.0.0'])):
            self.sweep('0 baseline', key, pairs(ops), set())
        mark('set-up: pool and Fabric')

        # ------------------------------------------------------------------ 1
        with self.step('1 join'):
            p.make_fabric_client()
            with open(p.site, 'a') as fh:
                fh.write(f"FABRIC_LISTEN=127.0.0.1:{p.ports['fabric']}\nFABRIC_SERVER_NAME={fp.FABRIC_NAME}\nFABRIC_IDENTITY={fp.FABRIC_IDENTITY}\n"
                         f'FABRIC_CLIENT_DIR={p.client_dir}\nFABRIC_CLIENT_CSR={p.csr}\n')
            for b in self.spec['backends']:
                if b['key'] in SCOPE:
                    b['fabric'] = {'path_prefixes': SCOPE[b['key']]}
            self.write_spec()
            for name in ('layout', 'fabric', 'start'):
                r = p.install(self.bundle, name, check=False)
                if name == 'layout':
                    p.fix_logd_address(env.logd_port)
                self.check(f'1: install.sh {name}', r.returncode == 0, (r.stdout + r.stderr)[-900:])
                if r.returncode:
                    raise RuntimeError(f'{name} failed')
            p.start_fabric_proc(p.F / 'units')
        self.expect('1 join')
        self.check('1: joining changed no route (config.yaml byte for byte)', self.config() == hand)
        excerpt = (p.F / 'ingress-target.json').read_bytes()
        described = json.loads(excerpt)
        self.check('1: the excerpt names alpha and beta, not gamma', [b['backend_key'] for b in described['backends']] == ['alpha', 'beta'], described)
        for key, source in (('alpha', 'HANDWRITTEN'), ('beta', 'HANDWRITTEN')):
            view = self.status(key)
            self.check(f'1: status of {key}: HANDWRITTEN, latest null', view.get('serving', {}).get('source') == source and view.get('latest') is None, view)
        mark('1 join')

        # ------------------------------------------------------------------ 2
        with self.step('2 register, bind, publish 1.0.0'):
            body = b'{"gateway_key":"%s","environment":"sandbox","known_generation":0,"description":%s}' % (GATEWAY_KEY.encode(), excerpt)
            code, target = f.raw('POST', self.P + '/ingress-targets', body)
            self.check('2: Fabric registers the excerpt, sent unchanged', code == 201, [code, target])
            self.T = target['ingress_target_id']
            f.gateways = {GATEWAY_KEY: {'url': f"https://127.0.0.1:{p.ports['fabric']}", 'server_name': fp.FABRIC_NAME, 'ca_file': str(p.F / 'tls/endpoint-ca.crt')}}
            f.start_worker(p.client_dir / 'fabric-client.crt', p.client_key)
            if 'bind' in pauses:
                self.wait_for('bind', f'{self.portal()}: bind backend alpha of ingress target "{GATEWAY_KEY}" to asset alpha-api')
                self.check('2: alpha is bound', next(b for b in self.target()['backends'] if b['backend_key'] == 'alpha').get('api_asset_id') == self.assets['alpha']['id'])
            else:
                self.bind('alpha')
            self.by_hand('2 before the first publication of alpha', 'alpha', 130, 160)
            for version in ('1.0.0', '1.1.0'):
                self.prepare_release('alpha', version)
            seen = self.preview('alpha', '1.0.0')
            self.check('2: preview of 1.0.0 opens nothing and closes nothing', not seen['opened'] and not seen['closed'] and not seen['problems'] and seen['kept_count'] == 160
                       and seen['serving']['source'] == 'HANDWRITTEN' and seen['first_publication'], {k: seen[k] for k in ('serving', 'kept_count', 'problem_count', 'first_publication')}
                       | {'opened': seen['opened'][:5], 'closed': seen['closed'][:5]})
            if 'publish' in pauses:
                self.wait_for('publish', f'{self.portal()}: publish release 1.0.0 of alpha-api to the ingress')
                t0 = time.time()
                self.in_effect('2 publish 1.0.0', 'alpha', '1.0.0', ALPHA['1.0.0'], (200, self.wait_clicked('alpha', None)), t0)
            else:
                self.publish('2 publish 1.0.0', 'alpha', '1.0.0', ALPHA['1.0.0'])
        self.expect('2 register, bind, publish 1.0.0')
        self.compare(hand)
        self.sweep('2', 'alpha', pairs(ALPHA['1.0.0']), set())
        mark('2 register, bind, publish 1.0.0')

        # ------------------------------------------------------------------ 3
        with self.step('3 publish 1.1.0'):
            seen = self.preview('alpha', '1.1.0')
            self.check('3: preview of 1.1.0 opens three operations and closes two', {(o['method'], o['path']) for o in seen['opened']} == pairs(ADDED)
                       and {(o['method'], o['path']) for o in seen['closed']} == set(GONE) and seen['kept_count'] == 158 and not seen['problems'],
                       {'opened': seen['opened'], 'closed': seen['closed'], 'kept': seen['kept_count'], 'problems': seen['problems'][:4]})
            self.publish('3 publish 1.1.0', 'alpha', '1.1.0', ALPHA['1.1.0'])
        self.expect('3 publish 1.1.0')
        self.sweep('3', 'alpha', pairs(ALPHA['1.1.0']), set(GONE))
        mark('3 publish 1.1.0')

        # ------------------------------------------------------------------ 4
        with self.step('4 restore 1.0.0'):
            self.publish('4 RESTORE 1.0.0', 'alpha', '1.0.0', ALPHA['1.0.0'], action='RESTORE')
        self.expect('4 restore 1.0.0')
        self.sweep('4', 'alpha', pairs(ALPHA['1.0.0']), pairs(ADDED))
        with self.step('4 redeliver'):
            before = self.fingerprint()
            t0 = time.time()
            status, op = self.click('alpha', 'REDELIVER')
            self.in_effect('4 REDELIVER', 'alpha', '1.0.0', ALPHA['1.0.0'], (status, op), t0)
        self.expect('4 redeliver')
        self.check('4: REDELIVER leaves the configuration as it was', self.fingerprint()[0] == before[0], [before, self.fingerprint()])
        mark('4 restore and redeliver')

        # ------------------------------------------------------------------ 5
        with self.step('5 beta: refused by Fabric'):
            self.bind('beta')
            self.by_hand('5 before the first publication of beta', 'beta', len(BETA_HAND), sum(map(len, BETA_HAND.values())))
            for version in BETA:
                self.prepare_release('beta', version)
            before = self.fingerprint()
            seen = self.preview('beta', '1.0.0')
            self.check('5: preview of beta names the HEAD route it would close', seen['handwritten_closures'] == ['HEAD /api/v1/status'], seen['handwritten_closures'])
            status, out = self.click_publish('beta', '1.0.0')
            self.check('5: Fabric refuses the first publication without acknowledgement and names the HEAD route', status == 409 and out.get('error_code') == 'INGRESS_CLOSES_HANDWRITTEN_ROUTES'
                       and [(x['path'], x['method']) for x in out.get('problems', [])] == [('/api/v1/status', 'HEAD')], [status, out])
        self.expect('5 beta: refused by Fabric')
        self.check('5: nothing changed', self.fingerprint() == before, [before, self.fingerprint()])
        self.check('5: HEAD of the hand-written route serves', self.get('beta', 'HEAD', '/api/v1/status')[0] == 200)
        with self.step('5 beta: stale excerpt'):
            self.respec('5', lambda s: s['routes'].append(hand_route('beta', '/api/v1/legacy', ['GET'])))
            before = self.fingerprint()
            self.refused_by_gateway('5 stale excerpt', 'beta', self.click_publish('beta', '1.0.0', ['HEAD /api/v1/status']),
                                    [('handwritten_route_would_close', '/api/v1/legacy', 'GET')])
        self.expect('5 beta: stale excerpt')
        self.check('5: the gateway refused and nothing changed', self.fingerprint() == before, [before, self.fingerprint()])
        self.check('5: status of beta: still HANDWRITTEN', self.status('beta')['serving']['source'] == 'HANDWRITTEN', self.status('beta'))
        # Fabric counts by its excerpt, which does not have the new hand-written route yet
        self.counted('5 after the refusal, old excerpt', 'beta', 5)
        with self.step('5 beta: new excerpt, acknowledged'):
            sh(['python3', '-I', str(self.bundle / 'install/mkfabric.py'), 'ingress-target', '--spec', str(self.spec_file), '--out', str(self.work / 'ingress-target.2.json')])
            code, out = f.raw('PUT', f'{self.P}/ingress-targets/{self.T}/configuration', b'{"expected_version":%d,"description":%s}'
                              % (self.target()['configuration_version'], (self.work / 'ingress-target.2.json').read_bytes()))
            self.check('5: Fabric takes the new excerpt', code == 200, [code, out])
            acks = ['HEAD /api/v1/status', 'GET /api/v1/legacy']
            seen = self.preview('beta', '1.0.0')
            self.check('5: preview now names both closures', sorted(seen['handwritten_closures']) == sorted(acks), seen['handwritten_closures'])
            self.counted('5 new excerpt', 'beta', 6)
            still = self.fingerprint()
            status, out = self.click('beta', 'RESUBMIT')
            self.check('5: an API RESUBMIT of the refused first set without acknowledged_closures is 409 and changes nothing',
                       status == 409 and out.get('error_code') == 'INGRESS_CLOSES_HANDWRITTEN_ROUTES' and self.fingerprint() == still
                       and {f"{x['method']} {x['path']}" for x in out.get('problems', [])} == set(acks), [status, out])
            self.publish('5 beta 1.0.0 acknowledged', 'beta', '1.0.0', BETA['1.0.0'], ack=acks, action='RESUBMIT')
        self.expect('5 beta: new excerpt, acknowledged')
        self.sweep('5', 'beta', pairs(BETA['1.0.0']), {('HEAD', '/api/v1/status'), ('GET', '/api/v1/legacy')})
        mark('5 beta')

        # ------------------------------------------------------------------ 6
        with self.step('6 outside, known to Fabric'):
            self.prepare_release('alpha', '1.2.0')
            before = self.fingerprint()
            gen = self.slot('alpha')['generation']
            seen = self.preview('alpha', '1.2.0')
            want = [('path_not_opened', '/api/v3/stray', '')]
            self.check('6: the preview refuses the path outside what is opened', [(x['reason'], x['path'], x['method']) for x in seen['problems']] == want, seen['problems'][:5])
            status, out = self.click_publish('alpha', '1.2.0')
            self.check('6: the publish is refused by Fabric', status == 409 and out.get('error_code') == 'INGRESS_ROUTES_REFUSED'
                       and [(x['reason'], x['path'], x['method']) for x in out.get('problems', [])] == want, [status, out])
            self.check('6: nothing changed, on either side', self.fingerprint() == before and self.slot('alpha')['generation'] == gen, [before, self.fingerprint()])
            self.counted('6 refused by Fabric', 'alpha', 160)
        self.expect('6 outside, known to Fabric')

        def scope(prefixes):
            return lambda s: next(b for b in s['backends'] if b['key'] == 'alpha').update(fabric={'path_prefixes': prefixes})
        with self.step('6 outside, past Fabric'):
            self.prepare_release('alpha', '1.3.0')
            self.respec('6', scope(['/api/v1']))
            before = self.fingerprint()
            served = self.status('alpha')['serving']
            self.refused_by_gateway('6 scope narrowed in the pool', 'alpha', self.click_publish('alpha', '1.3.0'), [('path_not_opened', '/api/v2/extra', '')])
            self.check('6: the gateway refused the set as a whole, nothing changes', self.fingerprint() == before and self.status('alpha')['serving'] == served
                       and self.get('alpha', 'GET', '/api/v2/extra')[0] == 404, [before, self.fingerprint(), self.status('alpha')])
            refused = self.slot('alpha')['latest_submission'].get('operation_count')
            self.check('6: the refused submission holds 162 operations', refused == len(ALPHA['1.3.0']) == 162, refused)
            self.counted('6 refused by the gateway', 'alpha', 160)
            self.respec('6', scope(SCOPE['alpha']))
        self.expect('6 outside, past Fabric')
        self.sweep('6', 'alpha', pairs(ALPHA['1.0.0']), pairs(ADDED) | {('GET', '/api/v2/extra')})
        mark('6 outside what is opened')

        # ------------------------------------------------------------------ 7
        with self.step('7 both at once'):
            gate = threading.Barrier(2)

            def together(label, backend, version, ops, how):
                gate.wait()
                t0 = time.time()
                return label, backend, version, ops, how(), t0
            with ThreadPoolExecutor(2) as pool:
                # alpha: 1.0.0 is what is in effect but 1.3.0 is the slot's release after the refusal of step 6
                jobs = [pool.submit(together, '7 alpha 1.1.0', 'alpha', '1.1.0', ALPHA['1.1.0'], lambda: self.click('alpha', 'RESTORE', '1.1.0')),
                        pool.submit(together, '7 beta 1.1.0', 'beta', '1.1.0', BETA['1.1.0'], lambda: self.click_publish('beta', '1.1.0'))]
                clicked = [j.result() for j in jobs]
            for args in clicked:
                self.in_effect(*args)
        self.expect('7 both at once')
        self.sweep('7', 'alpha', pairs(ALPHA['1.1.0']), set(GONE))
        self.sweep('7', 'beta', pairs(BETA['1.1.0']), {('HEAD', '/api/v1/status'), ('GET', '/api/v1/legacy')})
        mark('7 both at once')

        # ------------------------------------------------------------------ 8
        with self.step('8 withdraw alpha'):
            t0 = time.time()
            if 'withdraw' in pauses:
                previous = self.slot('alpha')['latest_submission']['operation_id']
                self.wait_for('withdraw', f'{self.portal()}: withdraw alpha-api from the ingress')
                t0 = time.time()
                status, op = 200, self.wait_clicked('alpha', previous)
            else:
                status, op = self.click('alpha', 'WITHDRAW')
            self.check('8: Fabric takes the withdrawal', status < 300, [status, op])
            done = self.wait('alpha', op, 90, t0)
            sub, view = done['sub'], self.status('alpha')
            self.report['measured']['8 WITHDRAW alpha'] = {'seconds click to in effect': done['seconds'], 'generation': view.get('generation'),
                                                           'digests fabric/gateway': [(d or '')[:12] for d in (sub.get('desired_digest'), sub.get('observed_digest'), view['latest'].get('desired_digest'), view['latest'].get('observed_digest'))],
                                                           'serving': view.get('serving')}
            self.check('8: REVOKED on both sides with equal digests, the status serves NONE', sub.get('gateway_state') == 'REVOKED' and view['latest']['state'] == 'REVOKED'
                       and sub.get('desired_digest') == sub.get('observed_digest') == view['latest']['desired_digest'] == view['latest']['observed_digest'] and sub.get('desired_digest')
                       and view['serving']['source'] == 'NONE' and view['serving']['route_count'] == 0, {'sub': sub, 'view': view})
            self.check('8: the withdrawal holds no operation', sub.get('operation_count') == 0, sub.get('operation_count'))
            self.counted('8 withdrawn', 'alpha', 0)
            self.check('8: Fabric says NONE with no route', (done['slot'].get('serving') or {}).get('source') == 'NONE' and done['slot']['serving'].get('route_count') == 0, done['slot'].get('serving'))
            self.sweep('8', 'alpha', set(), pairs(ALPHA['1.1.0']) | pairs(ALPHA['1.0.0']))
            seen = self.preview('alpha', '1.1.0')
            self.check('8: preview of 1.1.0 opens everything', len(seen['opened']) == len(ALPHA['1.1.0']) and not seen['closed'] and seen['kept_count'] == 0 and seen['serving']['source'] == 'NONE',
                       [len(seen['opened']), seen['closed'][:4], seen['kept_count'], seen['serving']])
            t0 = time.time()
            clicked = self.click_publish('alpha', '1.1.0')
            if clicked[0] >= 300:
                self.note('8: publish of 1.1.0 again refused, RESTORE used', clicked[1])
                clicked = self.click('alpha', 'RESTORE', '1.1.0')
            self.in_effect('8 publish 1.1.0 again', 'alpha', '1.1.0', ALPHA['1.1.0'], clicked, t0)
        self.expect('8 withdraw alpha', 'alpha')
        self.sweep('8', 'alpha', pairs(ALPHA['1.1.0']), set(GONE))
        mark('8 withdraw alpha')

        # ------------------------------------------------------------------ 9
        with self.step('9 gateway-fabric stopped'):
            t0 = time.time()
            status, op = self.click('alpha', 'RESTORE', '1.0.0')
            sent = f'fabric-op:{op}:1'
            end = time.time() + 30
            while time.time() < end and not any(r.get('idempotency_key') == sent for r in p.state().get('records', [])):
                time.sleep(0.02)
            p.stop_fabric_proc()
            state = next((r['state'] for r in p.state().get('records', []) if r.get('idempotency_key') == sent), None)
            time.sleep(4)
            p.start_fabric_proc(p.F / 'units')
            self.note('9: state of the record when gateway-fabric was stopped', state)
            self.check('9: gateway-fabric was stopped in the middle of the publication', state not in (None, 'ACTIVE', 'FAILED', 'REJECTED'), state)
            self.in_effect('9 gateway-fabric stopped', 'alpha', '1.0.0', ALPHA['1.0.0'], (status, op), t0, 180)
        self.expect('9 gateway-fabric stopped')
        self.sweep('9', 'alpha', pairs(ALPHA['1.0.0']), pairs(ADDED))
        with self.step('9 worker stopped'):
            t0 = time.time()
            status, op = self.click('alpha', 'RESTORE', '1.1.0')
            end = time.time() + 30
            while time.time() < end and (self.slot('alpha').get('latest_submission') or {}).get('status') != 'SUBMITTED':
                time.sleep(0.02)
            f.stop('worker')
            sub = self.slot('alpha')['latest_submission']
            time.sleep(5)
            self.note('9: the submission when the worker was stopped', {k: sub.get(k) for k in ('status', 'gateway_state', 'concluded_at')})
            self.check('9: the worker was stopped in the middle of the publication', sub.get('operation_id') == op and not sub.get('concluded_at'), sub)
            f.start_worker(p.client_dir / 'fabric-client.crt', p.client_key)
            self.in_effect('9 worker stopped', 'alpha', '1.1.0', ALPHA['1.1.0'], (status, op), t0, 180)
        self.expect('9 worker stopped')
        self.sweep('9', 'alpha', pairs(ALPHA['1.1.0']), set(GONE))
        with self.step('9 answer to the submit dropped'):
            self.drop = DropProxy(p, self.proxy_port)
            direct = f.gateways[GATEWAY_KEY]['url']
            f.stop('worker')
            f.gateways[GATEWAY_KEY]['url'] = f'https://127.0.0.1:{self.proxy_port}'
            f.start_worker(p.client_dir / 'fabric-client.crt', p.client_key)
            self.drop.drop = 1
            t0 = time.time()
            status, op = self.click('alpha', 'RESTORE', '1.0.0')
            self.in_effect('9 answer dropped', 'alpha', '1.0.0', ALPHA['1.0.0'], (status, op), t0, 180)
            posts = list(self.drop.posts)
            self.note('9: submits seen by the proxy', posts)
            self.check('9: the answer was dropped and the same body went again, without a second click', len(posts) >= 2 and posts[0]['dropped'] and posts[0]['status'] == 202
                       and posts[1]['body'] == posts[0]['body'] and posts[1]['status'] == 202, posts)
            f.stop('worker')
            f.gateways[GATEWAY_KEY]['url'] = direct
            f.start_worker(p.client_dir / 'fabric-client.crt', p.client_key)
        self.expect('9 answer to the submit dropped')
        mark('9 interruptions')

        # ------------------------------------------------------------------ 10
        with self.step('10 failed publication'):
            before = self.fingerprint()
            served = self.status('alpha')['serving']
            busy = self.occupy()
            try:
                t0 = time.time()
                status, op = self.click('alpha', 'RESTORE', '1.1.0')
                done = self.wait('alpha', op, 90, t0)
            finally:
                busy.close()
            sub, view = done['sub'], self.status('alpha')
            self.report['measured']['10 staging refuses'] = {'seconds click to failure': done['seconds'], 'generation': view.get('generation'), 'gateway state': view['latest']['state'],
                                                             'serving': view['serving'], 'fabric': {k: done['slot'].get(k) for k in ('route_summary',)} | {'gateway_state': sub.get('gateway_state'), 'last_error': sub.get('last_error')}}
            self.check('10: Fabric says the publication failed', status < 300 and done['ended'] and sub.get('gateway_state') in ('REJECTED', 'FAILED') and done['slot']['route_summary'] == 'NEEDS_ATTENTION',
                       {'sub': sub, 'summary': done['slot'].get('route_summary')})
            self.check('10: Fabric keeps the release before as the one in effect', done['slot'].get('in_effect_release_id') == self.releases['alpha', '1.0.0'], done['slot'].get('in_effect_release_id'))
            self.check('10: the status still serves the release before, the configuration did not move', view['serving'] == served and self.config() and self.fingerprint()[0] == before[0], [served, view['serving']])
            self.check('10: the failed submission holds 161 operations', sub.get('operation_count') == len(ALPHA['1.1.0']) == 161, sub.get('operation_count'))
            self.counted('10 failed, the release before', 'alpha', 160)
            self.sweep('10', 'alpha', pairs(ALPHA['1.0.0']), pairs(ADDED))
            t0 = time.time()
            status, op = self.click('alpha', 'RESUBMIT')
            self.in_effect('10 RESUBMIT once staging works', 'alpha', '1.1.0', ALPHA['1.1.0'], (status, op), t0)
        self.expect('10 failed publication')
        mark('10 failed publication')

        # ------------------------------------------------------------------ 11
        self.note_gateway_log()      # `compose stop` keeps the log, a recreation by the unit would not
        with self.step('11 restart'):
            before = self.fingerprint()
            served = {k: self.status(k)['serving'] for k in ('alpha', 'beta')}
            p.stop_keeper()
            p.stop_fabric_proc()
            cap.compose(p, 'stop')
            time.sleep(2)
            up_at = time.time()
            up = p._exec(p.F / 'units' / f'{p.pool_name}.service', self.work / 'pool-unit.log')
            rc = up.wait(timeout=180)
            p.start_fabric_proc(p.F / 'units')
            p.start_keeper(p.F / 'units')
            end = time.time() + 60
            while time.time() < end and not all(x.results[-1][1] == 200 and x.results[-1][0] > up_at for x in self.probes):
                time.sleep(0.25)
            back = round(time.time() - up_at, 2)
            time.sleep(3)
        self.expect('11 restart', *KEYS)
        self.note('11: restart', {'unit exit': rc, 'all three answered again after (s)': back, 'callers': self.callers('11 restart')})
        self.check('11: after the restart the same is served', rc == 0 and self.fingerprint() == before and {k: self.status(k)['serving'] for k in ('alpha', 'beta')} == served
                   and all(x.results[-1][1] == 200 for x in self.probes), [rc, before, self.fingerprint()])
        self.sweep('11', 'alpha', pairs(ALPHA['1.1.0']), set(GONE))
        mark('11 restart')

        # ------------------------------------------------------------------ 13, while the pool is still Fabric's
        with self.step('13 gamma'):
            before = self.fingerprint()
            route_set = {'gateway_pool': described['gateway_pool'], 'environment': described['gateway_environment'], 'public_hostname': 'gamma.ingress.example',
                         'backend_service_ref': 'service:rehearsal/gamma', 'api_asset_ref': 'apiasset:rehearsal/gamma', 'approval_ref': 'APPROVAL-R-0001',
                         'expected_generation': self.generation(), 'routes': [{'path': '/api/v1/ping', 'methods': ['GET']}]}
            code, out = p.fabric_request('POST', '/v1/route-sets/gamma', json.dumps({'idempotency_key': 'fabric-op:rehearsal-gamma:1', 'release_ref': 'fabric-release:rehearsal-gamma',
                                                                                     'target_id': 'fabric-target:rehearsal-gamma', 'route_set': route_set}).encode())
            self.check('13: a set for gamma is refused by the gateway', code == 422 and out.get('reason') == 'backend_not_opened_to_fabric' and self.fingerprint() == before, [code, out])
            code = p.fabric_request('GET', '/v1/route-sets/gamma/status')[0]
            self.check('13: gamma has no status', code == 404, code)
            self.check('13: gamma is nowhere in Fabric', [b['backend_key'] for b in self.target()['backends']] == ['alpha', 'beta'])
        self.expect('13 gamma')

        # ------------------------------------------------------------------ 12
        with self.step('12 fabric-rollback'):
            r = p.install(self.bundle, 'fabric-rollback', check=False)
            self.check('12: fabric-rollback refuses while gateway-fabric runs', r.returncode == 3, (r.stdout + r.stderr)[-400:])
            p.stop_fabric_proc()
            t0 = time.time()
            r = p.install(self.bundle, 'fabric-rollback', check=False)
            self.check('12: fabric-rollback', r.returncode == 0, (r.stdout + r.stderr)[-900:])
            self.report['measured']['12 fabric-rollback'] = {'seconds': round(time.time() - t0, 2)}
        self.expect('12 fabric-rollback')
        hand_alpha, hand_beta = pairs(ALPHA['1.0.0']), {(m, path) for path, ms in BETA_HAND.items() for m in ms} | {('GET', '/api/v1/legacy')}
        self.sweep('12 rolled back', 'alpha', hand_alpha, pairs(ADDED))
        self.sweep('12 rolled back', 'beta', hand_beta, {('GET', '/api/v1/notes/{note_id}/tags')})
        with self.step('12 the next publication pauses'):
            p.start_fabric_proc(p.F / 'units')
            known = self.target()['known_generation']
            t0 = time.time()
            status, op = self.click('alpha', 'RESTORE', '1.0.0')
            paused = self.wait('alpha', op, 60, t0)
            target = self.target()
            self.report['measured']['12 next publication'] = {'seconds click to pause': paused['seconds'], 'paused': target.get('paused'), 'fabric knew': known,
                                                              'gateway reports': target.get('reported_generation')}
            self.check('12: Fabric pauses with GENERATION_CONFLICT and says the generation the gateway holds', target.get('paused') == paused['slot'].get('paused') == 'GENERATION_CONFLICT'
                       and target.get('reported_generation') == self.generation() == 0, target)
        self.expect('12 the next publication pauses')
        with self.step('12 join again'):
            t0 = time.time()
            code, out = f.raw('POST', f'{self.P}/ingress-targets/{self.T}/resumption', {'gateway_generation': target.get('reported_generation'), 'reason': 'local rehearsal'})
            self.check('12: resumption at the generation the gateway reports', code == 200, [code, out])
            self.in_effect('12 join again (alpha)', 'alpha', '1.0.0', ALPHA['1.0.0'], (status, op), t0, 120)
            status, out = self.click('beta', 'REDELIVER')
            done = self.wait('beta', out, 60) if status < 300 else {}
            self.note('12: REDELIVER of beta without acknowledgement', {'status': status, 'answer': out if status >= 300 else {k: done['sub'].get(k) for k in ('status', 'problems')}})
            refused = out.get('error_code') == 'INGRESS_CLOSES_HANDWRITTEN_ROUTES' if status >= 300 else done['sub'].get('status') == 'REJECTED'
            self.check('12: beta, hand-written again, is not taken over without acknowledgement', refused and self.status('beta')['serving']['source'] == 'HANDWRITTEN',
                       [status, out, self.status('beta')])
            t0 = time.time()
            clicked = self.click('beta', 'RESUBMIT', ack=['HEAD /api/v1/status', 'GET /api/v1/legacy'])
            if clicked[0] >= 300:
                clicked = self.click('beta', 'REDELIVER', ack=['HEAD /api/v1/status', 'GET /api/v1/legacy'])
            self.in_effect('12 join again (beta)', 'beta', '1.1.0', BETA['1.1.0'], clicked, t0)
        self.expect('12 join again')
        self.sweep('12 joined again', 'alpha', hand_alpha, pairs(ADDED))
        self.sweep('12 joined again', 'beta', pairs(BETA['1.1.0']), hand_beta)
        mark('12 way back and join again')

        self.note('end: readings of a slot while the gateway was undecided (UNKNOWN, PARTIAL)', len(self.undecided))
        self.check('end: while the gateway was undecided Fabric said neither serving nor a count', all(x[2] is None and x[3] is None for x in self.undecided), self.undecided[:5])
        limits = [x['soft limit'] for x in self.report.get('open files of agentgateway after a sweep', [])] + [(self.gateway_files() or {}).get('soft limit')]
        self.check('end: the soft limit of open files of the agentgateway process is 65536', set(limits) == {65536}, sorted(set(map(str, limits))))
        self.report['largest number of open files of agentgateway'] = max((x.get('open', 0) for x in self.report.get('open files of agentgateway after a sweep', [])), default=None)
        self.note_gateway_log()
        self.check('end: the gateway never ran out of file descriptors', not self.short_of_files,
                   f"{self.short_of_files} log lines; {self.report.get('gateway: first lines about open files')}")
        events = cap.keeper_events(cap.keeper_log(p))
        repaired = [e for e in events if e.get('repaired') or e.get('outcome') == 'RESTORED']
        self.check('end: the keeper restored nothing', not repaired, repaired[:3])
        stray = []
        for probe in self.probes:
            windows = [(t0, t1) for (n, t0, t1) in self.windows for step, allowed in self.allowed if step == n and probe.name_ in allowed]
            stray += [(probe.name_, round(t - began, 1), s) for t, s in list(probe.results) if s != 200 and not any(x <= t <= y for x, y in windows)]
        self.check('13 and all: outside steps 8 (alpha) and 11 no probe of the whole run failed, between the steps included', not stray, stray[:10])
        if self.a.hold:
            self.wait_for('end', f'everything is up; {self.portal()}')

    def compare(self, hand: bytes):
        """alpha published by Fabric against alpha hand-written, in the generated configuration."""
        import yaml
        a, b = yaml.safe_load(hand), yaml.safe_load(self.config())
        before, after = ({r['name']: r for r in d['routes']} for d in (a, b)) if 'routes' in a else ({}, {})
        if not before:   # routes are under the listeners
            before, after = (self.routes_of(d) for d in (a, b))
        differing: dict = {}
        for name in sorted(set(before) & set(after)):
            x, y = before[name], after[name]
            for k in set(x) | set(y):
                if x.get(k) != y.get(k):
                    differing.setdefault(k, []).append(name)
        found = {'routes in the configuration': [len(before), len(after)], 'only before': sorted(set(before) - set(after))[:10], 'only after': sorted(set(after) - set(before))[:10],
                 'members that differ': {k: [len(v), {'e.g.': v[0], 'before': before[v[0]].get(k), 'after': after[v[0]].get(k)}] for k, v in differing.items()},
                 'order of routes equal': list(before) == list(after), 'bytes equal': hand == self.config()}
        self.note('2: generated configuration against the hand-written', found)
        self.check('2: route names of the generated configuration equal those before', before and set(before) == set(after), found)
        self.check('2: the generated routes equal those before', before and not differing and {k: v for k, v in a.items() if k != 'routes'} == {k: v for k, v in b.items() if k != 'routes'},
                   found['members that differ'])

    @staticmethod
    def routes_of(doc) -> dict:
        found: dict = {}

        def walk(x):
            if isinstance(x, dict):
                for k, v in x.items():
                    if k == 'routes' and isinstance(v, list):
                        found.update({r.get('name') or r.get('ruleName') or json.dumps(r.get('matches'), sort_keys=True): r for r in v})
                    else:
                        walk(v)
            elif isinstance(x, list):
                for v in x:
                    walk(v)
        walk(doc)
        return found

    # -------------------------------------------------------------- the end
    def finish(self, error: str | None, took: float):
        for probe in self.probes:
            probe.stop.set()
        table = [{'step': name, 'seconds': round(t1 - t0, 1), 'callers': {x.name_: x.window(t0, t1) for x in self.probes}} for name, t0, t1 in self.windows]
        self.report.update({'steps': table, 'checks': [{'name': n, 'ok': ok, 'detail': d} for n, ok, d in self.checks], 'error': error, 'seconds': round(took, 1)})
        (self.work / 'report.json').write_text(json.dumps(self.report, indent=1, default=str, ensure_ascii=False))
        print('\n%-40s %6s  %s' % ('step', 's', 'requests; not answered 200: backend count/longest-s statuses'))
        for row in table:
            bad = [f"{n}: {w['not 200']}/{w['longest without 200 (s)']} " + ','.join(f'{k}x{v}' for k, v in w['statuses'].items() if k != '200')
                   for n, w in row['callers'].items() if w['not 200']]
            print('%-40s %6.1f  %d; %s' % (row['step'], row['seconds'], sum(w['requests'] for w in row['callers'].values()), '; '.join(bad) or 'none'))
        print('\n%-34s %7s %4s  %-14s %s' % ('publication', 's', 'gen', 'digest', 'serves'))
        for name, m in self.report['measured'].items():
            seconds = next((v for k, v in m.items() if k.startswith('seconds')), '')
            gen = m.get('generation', '')
            digests = m.get('digests fabric/gateway') or []
            digest = (digests[0] if len(set(digests)) == 1 else 'DIFFER') if digests else '-'
            serving = m.get('serving') or {}
            print('%-34s %7s %4s  %-14s %s' % (name, seconds, gen.get('gateway') if isinstance(gen, dict) else gen, digest,
                                               ' '.join(str(serving[k]) for k in ('source', 'release', 'route_count') if k in serving)))
        failed = [c for c in self.checks if not c[1]]
        print(f"\n{len(self.checks) - len(failed)}/{len(self.checks)} checks held in {took:.0f} s" + (f'; stopped: {error}' if error else ''))
        for n, _, d in failed:
            print('FAIL', n, '--', d)
        print('report:', self.work / 'report.json')

    def cleanup(self):
        for probe in self.probes:
            probe.stop.set()
        if self.drop:
            self.drop.server.shutdown()
        for name in ('worker', 'portal', 'api', 'devidp'):
            self.fabric.stop(name)
        if getattr(self.fabric, 'proxy', None):
            self.fabric.proxy.shutdown()
        pool = self.p or self.env.p
        if pool is not None and not all(c[1] for c in self.checks):    # the containers go; keep what they said
            (self.work / 'container-logs').mkdir(exist_ok=True)
            for name in docker('ps', '-a', '--format', '{{.Names}}', '--filter', f'label=com.docker.compose.project={pool.pool_name}', check=False).stdout.split():
                r = docker('logs', '-t', name, check=False)
                (self.work / 'container-logs' / f'{name}.log').write_text(r.stdout + r.stderr)
        if pool is not None:
            try:
                pool.down()
            except BaseException as exc:  # noqa: BLE001
                log(f'cleanup of the pool: {exc}')
            docker('rm', '-f', f'{pool.pool_name}-agentgateway-extract', check=False)
        self.env.p = None
        self.env.cleanup()
        docker('rm', '-f', '-v', PG, check=False)


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--work', required=True, type=Path)
    ap.add_argument('--fabric', required=True, type=Path, help='a checkout of API Fabric (read only)')
    ap.add_argument('--bundle', type=Path, help='a bundle already built; without it one is built from this worktree')
    ap.add_argument('--pause-at', default='', help='bind,publish,withdraw')
    ap.add_argument('--hold', action='store_true')
    a = ap.parse_args()
    held = docker('ps', '-a', '--format', '{{.Names}}', '--filter', f'name={NAME}').stdout.split()
    if held or docker('network', 'ls', '-q', '--filter', f'name={NAME}').stdout.strip():
        print(f'containers or networks named {NAME}* exist already ({held}); not touching them', file=sys.stderr)
        return 2
    os.environ['GOFLAGS'] = (os.environ.get('GOFLAGS', '') + ' -p=2').strip()

    def interrupted(*_):
        raise KeyboardInterrupt
    signal.signal(signal.SIGTERM, interrupted)
    began = time.time()
    run = Run(a)
    error = None
    try:
        run.run()
    except BaseException as exc:  # noqa: BLE001  (die() raises SystemExit; the report and the cleanup still have to happen)
        traceback.print_exc()
        error = f'{type(exc).__name__}: {str(exc)[:1500]}'
    finally:
        try:
            run.finish(error, time.time() - began)
        finally:
            run.cleanup()
    return 0 if not error and all(c[1] for c in run.checks) else 1


if __name__ == '__main__':
    sys.exit(main())
