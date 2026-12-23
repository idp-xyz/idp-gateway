#!/usr/bin/env python3
"""Rehearsal: the routes of the SF International pool published by the REAL API Fabric, beside a WanbExpress pool that the same Fabric already
publishes, and back again. Not an acceptance pass.

Real: install.sh of a bundle for both pools, gateway-fabric and the keeper from the generated units, gateway-authz, pdp-mtls, provider-signer, front,
gateway-logd (OTLP, OTLP_STDOUT=local for SF), fabric-api, fabric-worker, fabric-migrate (built from the Fabric checkout, read only) on a database of
their own. Stood in: the carriers (mock_sfintl.py; a small HTTP server for WanbExpress), the PDP behind pdp-mtls, the sign-in issuer (fabric-devidp).

  flock <lock> python3 fabric_sfintl_rehearsal.py --bundle <bundle> --work <dir> --fabric-src <checkout> --contract <openapi.yaml> [--pause-at register,publish] [--hold]

The bundle: CONSOLE_DIST=<a dir with an index.html> deploy/install/make-bundle.sh <dir> <commit>. --work is deleted and made anew.
The SF contract is read from --contract (outside every repository) and only ever sent to the local Fabric.
Needs the container idp-api-fabric-postgres running; the database fabric_sfroute is made and dropped. Exit code 0 only if every check held.
As in upgrade_rehearsal.py, GATEWAY_LOGD_ADDR is pointed at [::1] after every layout (this machine's 127.0.0.1 drops large datagrams).
"""
from __future__ import annotations

import argparse, base64, hashlib, http.client, importlib.util, json, os, re, shutil, signal, socket, ssl, subprocess, sys, threading, time, types, uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import rig  # noqa: E402
import upgrade_rehearsal as ur  # noqa: E402
import capacity_upgrade_rehearsal as cap  # noqa: E402
import fabric_pool as fp  # noqa: E402
from upgrade_rehearsal import sh, docker  # noqa: E402

ROOT = rig.ROOT
PG_CONTAINER, PG_PORT, DB = 'idp-api-fabric-postgres', 55450, 'fabric_sfroute'
DEVIDP, API, PORTAL_PROXY, PORTAL = 28910, 28911, 28912, 28913
ISS = f'http://127.0.0.1:{DEVIDP}'
POOL_A, POOL_B = 'sfr-wanb', 'sfr-sfintl'
TENANT, CLIENT, ACCOUNT = 'tenant-r', 'client-r', 'acct-r'
SF_OPS = ('orders.create', 'orders.cancel', 'agent-numbers.query', 'labels.print')
SF_PATHS = dict(zip(SF_OPS, ('orders', 'order-cancellations', 'agent-number-queries', 'label-prints')))
SF_SERVER, TERMINAL_STATUS = 'fabric.sfintl.rehearsal.example', ('REJECTED', 'STOPPED', 'UNSENT_SUPERSEDED')

WANB_CONTRACT = """openapi: 3.1.2
info: {title: WanB Express through the egress gateway, version: v1}
x-idp-provider-auth: {auth_scheme: API_KEY, credential_in: header, credential_name: Authorization, scheme_prefix: Hc-OweDeveloper}
security: [{token: []}]
paths:
  /providers/wanbexpress/v1/whoami:
    get:
      operationId: whoami.get
      summary: Check the account
      responses:
        '200': {description: OK}
  /providers/wanbexpress/v1/parcels:
    post:
      operationId: parcels.create
      summary: Create a parcel
      responses:
        '201': {description: Created}
  /providers/wanbexpress/v1/parcels/{parcel_id}:
    parameters:
      - {name: parcel_id, in: path, required: true, schema: {type: string}}
    get:
      operationId: parcels.get
      summary: Read a parcel
      responses:
        '200': {description: OK}
    delete:
      operationId: parcels.delete
      summary: Delete a parcel
      responses:
        '204': {description: Deleted}
components:
  securitySchemes:
    token: {type: http, scheme: bearer}
"""


def sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()[:12]


def log(msg: str):
    print(f'[{time.strftime("%H:%M:%S")}] {msg}', flush=True)


# ---------------------------------------------------------------------------------------------------------------- probes
class Probe(ur.Prober):
    """ur.Prober for one route that keeps the start of every answer that is not the business answer; the caller's token is renewed."""

    def __init__(self, name, port, method, path, headers_of, body=None, business=None):
        super().__init__(port, path, {}, method, body)
        self.name_, self.headers_of, self.business = name, headers_of, business
        self.why: list[str] = []

    def run(self):
        while not self.stop.is_set():
            t = time.time()
            why = ''
            try:
                c = http.client.HTTPConnection('127.0.0.1', self.port, timeout=15)
                c.request(self.method, self.path, body=self.body, headers=self.headers_of())
                r = c.getresponse()
                data = r.read()
                c.close()
                status: object = r.status
                if status == 200 and self.business and not self.business(data):
                    status = '200-not-business'
                if status != 200:
                    why = data[:200].decode('utf-8', 'replace').strip()
            except Exception as exc:  # noqa: BLE001
                status, why = type(exc).__name__, str(exc)[:200]
            self.why.append(why)
            self.results.append((t, status))
            self.stop.wait(max(0, 0.25 - (time.time() - t)))

    def window(self, t0: float, t1: float) -> dict:
        res = list(self.results)
        inside = [(i, t, s) for i, (t, s) in enumerate(res) if t0 <= t < t1]
        out = {'requests': len(inside), 'statuses': {}, 'not 200': 0, 'longest without 200 (s)': 0.0, 'first bad (s)': None, 'last bad (s)': None, 'why': {}}
        for i, t, s in inside:
            out['statuses'][str(s)] = out['statuses'].get(str(s), 0) + 1
            if s == 200:
                continue
            out['not 200'] += 1
            out['first bad (s)'] = round(t - t0, 2) if out['first bad (s)'] is None else out['first bad (s)']
            out['last bad (s)'] = round(t - t0, 2)
            out['why'].setdefault(str(s), self.why[i])
            first = i
            while first > 0 and res[first - 1][1] != 200:
                first -= 1
            end = next((u for u, v in res[i:] if v == 200), res[-1][0])
            out['longest without 200 (s)'] = max(out['longest without 200 (s)'], round(end - res[first][0], 2))
        return out


class Sampler(threading.Thread):
    """The digest of pool A's running configuration, every 0.3 s: (time, digest) at each change."""

    def __init__(self, path: Path):
        super().__init__(daemon=True)
        self.path, self.changes, self.stop = path, [], threading.Event()

    def run(self):
        last = None
        while not self.stop.is_set():
            try:
                d = sha(self.path.read_bytes())
                if d != last:
                    self.changes.append((time.time(), d))
                    last = d
            except OSError:
                pass
            self.stop.wait(0.3)


class SignInProxy(BaseHTTPRequestHandler):
    """What the sign-in proxy does in front of fabric-portal: it attaches the caller's access token."""
    protocol_version = 'HTTP/1.1'
    token = ''

    def log_message(self, *a):
        pass

    def relay(self):
        n = int(self.headers.get('content-length') or 0)
        body = self.rfile.read(n) if n else None
        headers = {k: v for k, v in self.headers.items() if k.lower() not in ('authorization', 'connection', 'accept-encoding')}
        headers['Authorization'] = 'Bearer ' + SignInProxy.token
        c = http.client.HTTPConnection('127.0.0.1', PORTAL, timeout=60)
        c.request(self.command, self.path, body=body, headers=headers)
        r = c.getresponse()
        data = r.read()
        self.send_response(r.status)
        for k, v in r.getheaders():
            if k.lower() not in ('content-length', 'transfer-encoding', 'connection', 'date', 'server'):
                self.send_header(k, v)
        self.send_header('content-length', str(len(data)))
        self.end_headers()
        self.wfile.write(data)
    do_GET = do_POST = do_PUT = do_PATCH = do_DELETE = relay


# ---------------------------------------------------------------------------------------------------------------- Fabric
class Fabric:
    def __init__(self, work: Path, src: Path):
        self.work, self.src = work, src
        self.bin = work / 'fabric-bin'
        self.procs: dict[str, subprocess.Popen] = {}
        self.tokens: dict[str, str] = {}
        self.env = {k: v for k, v in os.environ.items() if 'proxy' not in k.lower()}
        self.gateways: dict = {}
        self.db_made = False

    def psql(self, sql: str):
        docker('exec', PG_CONTAINER, 'psql', '-U', 'fabric', '-d', 'postgres', '-v', 'ON_ERROR_STOP=1', '-qc', sql)

    def build(self):
        sh([rig.GO, 'build', '-o', str(self.bin) + '/', './cmd/fabric-api', './cmd/fabric-portal', './cmd/fabric-worker', './cmd/fabric-devidp', './cmd/fabric-migrate'], cwd=self.src)

    def spawn(self, name: str, argv: list, env: dict):
        self.procs[name] = subprocess.Popen(argv, cwd=self.work, env=dict(self.env, **env), stdout=open(self.work / f'fabric-{name}.log', 'ab'), stderr=subprocess.STDOUT)

    def stop(self, name: str):
        p = self.procs.pop(name, None)
        if p and p.poll() is None:
            p.terminate()
            try:
                p.wait(timeout=40)
            except subprocess.TimeoutExpired:
                p.kill()

    def start(self, portal: bool):
        self.psql(f'DROP DATABASE IF EXISTS {DB} WITH (FORCE)')
        self.psql(f'CREATE DATABASE {DB}')
        self.db_made = True
        sh([str(self.bin / 'fabric-migrate'), '-apply', '-grant-to', 'fabric_app'],
           env=dict(self.env, IDP_FABRIC_MIGRATOR_DSN=f'postgres://fabric:fabric@127.0.0.1:{PG_PORT}/{DB}?sslmode=disable'))
        self.key = self.work / 'devidp.pem'
        self.spawn('devidp', [str(self.bin / 'fabric-devidp'), 'serve', '-addr', f'127.0.0.1:{DEVIDP}', '-key', str(self.key)], {})
        rig.wait_port(DEVIDP)
        time.sleep(0.3)
        jwks = re.search(r'"IDP_FABRIC_OIDC_JWKS_URL":"([^"]*)"', (self.work / 'fabric-devidp.log').read_text()).group(1)
        self.dsn = f'postgres://fabric_app:fabric_app@127.0.0.1:{PG_PORT}/{DB}?sslmode=disable'
        self.spawn('api', [str(self.bin / 'fabric-api')], {
            'IDP_FABRIC_HTTP_ADDR': f'127.0.0.1:{API}', 'IDP_FABRIC_POSTGRES_DSN': self.dsn, 'IDP_FABRIC_OIDC_ISSUER': ISS,
            'IDP_FABRIC_OIDC_AUDIENCE': 'fabric-api', 'IDP_FABRIC_OIDC_JWKS_URL': jwks, 'IDP_FABRIC_PLATFORM_ADMIN_SUBJECTS': '["admin"]'})
        rig.wait_port(API)
        if portal:
            self.spawn('portal', [str(self.bin / 'fabric-portal')], {'IDP_FABRIC_PORTAL_HTTP_ADDR': f'127.0.0.1:{PORTAL}', 'IDP_FABRIC_PORTAL_API_URL': f'http://127.0.0.1:{API}'})
            rig.wait_port(PORTAL)
            SignInProxy.token = self.token('op')
            self.proxy = ThreadingHTTPServer(('127.0.0.1', PORTAL_PROXY), SignInProxy)
            threading.Thread(target=self.proxy.serve_forever, daemon=True).start()

    def token(self, sub: str) -> str:
        if sub not in self.tokens:
            self.tokens[sub] = sh([str(self.bin / 'fabric-devidp'), 'mint', '-sub', sub, '-ttl', '12h', '-issuer', ISS, '-key', str(self.key)]).stdout.strip()
        return self.tokens[sub]

    def start_worker(self, cert: Path, key: Path):
        self.spawn('worker', [str(self.bin / 'fabric-worker')], {
            'IDP_FABRIC_POSTGRES_DSN': self.dsn, 'IDP_FABRIC_GATEWAYS': json.dumps(self.gateways),
            'IDP_FABRIC_GATEWAY_CLIENT_CERT': str(cert), 'IDP_FABRIC_GATEWAY_CLIENT_KEY': str(key)})

    def raw(self, method: str, path: str, body=None, sub='op', headers=None):
        c = http.client.HTTPConnection('127.0.0.1', API, timeout=40)
        c.request(method, path, body=None if body is None else json.dumps(body), headers={
            'Authorization': 'Bearer ' + self.token(sub), 'Content-Type': 'application/json', **(headers or {})})
        r = c.getresponse()
        data = r.read()
        c.close()
        try:
            return r.status, json.loads(data or b'null')
        except ValueError:
            return r.status, data[:300].decode('utf-8', 'replace')

    def call(self, method: str, path: str, body=None, sub='op', headers=None):
        status, out = self.raw(method, path, body, sub, headers)
        if status >= 300:
            raise RuntimeError(f'Fabric {method} {path} -> {status} {json.dumps(out, ensure_ascii=False)[:600]}')
        return out


class SfPool(fp.FabricPool):
    """The hand-published SF pool as an object that can also run gateway-fabric (FabricPool's process handling on ur.Pool)."""

    def __init__(self, work: Path):
        ur.Pool.__init__(self, work, 'sfintl', 'egress')
        self.pool_name = POOL_B
        self.fabric = None
        self.F = self.root / 'fabric'
        self.ports.update(dict(zip(('authz_ops', 'keeper_ops', 'fabric', 'authz'), rig.free_ports(4))))

    def site_add(self, **keys):
        with open(self.site, 'a') as f:
            f.write(''.join(f'{k}={v}\n' for k, v in keys.items()))

    def site_remove(self, key: str):
        self.site.write_text(''.join(l for l in self.site.read_text().splitlines(True) if not l.startswith(key + '=')))


# ---------------------------------------------------------------------------------------------------------------- the rehearsal
class Run:
    def __init__(self, a):
        self.a = a
        self.work = a.work.resolve()
        self.bundle = a.bundle.resolve()
        self.env = cap.Env(types.SimpleNamespace(old=self.bundle, new=self.bundle, work=self.work))
        self.report: dict = {'bundle': (self.bundle / 'SOURCE').read_text().strip(), 'fabric': sh(['git', '-C', str(a.fabric_src), 'rev-parse', '--short', 'HEAD']).stdout.strip()}
        self.fabric = Fabric(self.work, a.fabric_src)
        self.checks: list[tuple[str, bool, str]] = []
        self.windows: list[tuple[str, float, float]] = []
        self.a_published: list[list[float]] = []
        self.probes: list[Probe] = []
        self.sampler: Sampler | None = None
        self.A: fp.FabricPool | None = None
        self.B: SfPool | None = None
        spec = importlib.util.spec_from_file_location('mkfabric', self.bundle / 'install/mkfabric.py')
        self.mkfabric = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(self.mkfabric)

    # -------------------------------------------------------------- bookkeeping
    def check(self, name: str, ok, detail=''):
        self.checks.append((name, bool(ok), '' if ok else str(detail)[:900]))
        log(('PASS ' if ok else 'FAIL ') + name + ('' if ok else f' -- {str(detail)[:900]}'))

    def note(self, key: str, value):
        self.report[key] = value
        log(f'== {key}: {json.dumps(value, ensure_ascii=False, default=str)[:1500]}')

    def step(self, name: str):
        run = self

        class Window:
            def __enter__(self):
                log(f'---------------- {name}')
                self.t0 = time.time()

            def __exit__(self, exc_type, *_):
                time.sleep(3)
                run.windows.append((name, self.t0, time.time()))
                if run.probes:
                    bad = {p.name_: (w['not 200'], w['longest without 200 (s)'], w['statuses']) for p in run.probes for w in [p.window(self.t0, time.time())] if w['not 200']}
                    log(f'   callers: {bad or "no failure"}')
        return Window()

    def bad(self, pool: str, step: str) -> dict:
        t0, t1 = next((x, y) for n, x, y in self.windows if n == step)
        return {p.name_: w for p in self.probes if p.name_.startswith(pool) for w in [p.window(t0, t1)] if w['not 200']}

    def quiet(self, pool: str, step: str, what=''):
        b = self.bad(pool, step)
        self.check(f'{step}: no failure for {pool} callers{what}', not b, b)

    # -------------------------------------------------------------- the two pools
    def build_b(self):
        env, w = self.env, self.work
        app = {'app_key': 'APPKEY-R', 'app_secret': 'APPSECRET-R-0123456789', 'encoding_aes_key': 'A' * 43, 'api_username': 'user1'}
        (w / 'sf-state.json').write_text(json.dumps({'admin_secret': 'adm', 'token_lifetime_seconds': 7200, 'apps': [app]}))
        env.procs.append(subprocess.Popen(['python3', str(ROOT / 'tests/integration/sfintl/mock_sfintl.py'), '--port', str(env.mock_port), '--host', '0.0.0.0',
                                           '--state', str(w / 'sf-state.json')], stdout=open(w / 'sf-mock.log', 'wb'), stderr=subprocess.STDOUT))
        (w / 'pdp.py').write_text(ur.PDP_STUB)
        env.procs.append(subprocess.Popen(['python3', str(w / 'pdp.py'), str(env.pdp_port)], stdout=subprocess.DEVNULL, stderr=subprocess.STDOUT))
        time.sleep(1.0)
        p = self.B = SfPool(w)
        ur.setup_sfintl(p, env.logd_port, env.mock_port, env.pdp_port)
        p.site_add(OTLP_ADDR=f'{env.host_ip}:{env.otlp_port}', OTLP_STDOUT='local', OPS_CA_FILE=env.opsdir / 'ops-ca.crt', OPS_AUTHZ_PORT=p.ports['authz_ops'],
                   KEEPER_OPS_PORT=p.ports['keeper_ops'], KEEPER_OPS_ROLLBACK=1)

        def after_layout():
            shutil.copy(env.keys.jwks, p.root / 'pool/tls/jwks.json')
            ur.sf_authz_files(p, app, env.mock_port, TENANT, CLIENT, ACCOUNT)
            env.logd_start('sfintl,wanbexpress', f"sfintl {(p.root / 'secrets/otlp-token').read_text().strip()}\n", 'run')

        cap.finish_install(env, p, self.bundle, after_layout)
        cap.units_and_keeper(env, p, self.bundle, 'hand')

    def standalone_base(self, p, carrier_spec: Path) -> dict:
        """mkfabric.py base as install.sh `fabric` runs it, to a file outside the pool: the catalog is needed before the target id exists."""
        out = self.work / f'{p.name}-pool-base.standalone.json'
        sh(['python3', '-I', str(self.bundle / 'install/mkfabric.py'), 'base', '--spec', str(carrier_spec), '--policy', str(p.root / 'authz/policy.json'),
            '--issuer', ur.ISSUER, '--caller-host', p.caller_host, '--out', str(out)])
        return json.loads(out.read_text())

    @staticmethod
    def configuration(base: dict) -> dict:
        """routesFromPoolBase of the portal (cmd/fabric-portal/web/gateway.js)."""
        pr, routes = base['provider'], base['routes']
        return {'credential_binding_ref': pr['credential_binding_ref'], 'upstream_hostname': pr['upstream_host'], 'upstream_port': pr['upstream_port'],
                'upstream_tls': routes[0]['upstream_tls'],
                'routes': [{k: r[k] for k in ('operation_id', 'method', 'intent_id', 'logical_path', 'authz_profile', 'policy_bundle_ref')} for r in routes]}

    # -------------------------------------------------------------- Fabric data
    def base_data(self):
        f = self.fabric
        me = {'issuer': ISS, 'subject': 'op'}
        product = f.call('POST', '/v1/products', {'product_key': 'idp-egress', 'display_name': 'IDP egress', 'owner_organization': {'identity_provider': ISS, 'organization': 'org-idp'},
                                                  'owners': [me]}, sub='admin')['product_id']
        self.P = f'/v1/products/{product}'
        for role in ('security_admin', 'security_reviewer'):    # places and clears the block of step 12
            f.call('POST', self.P + '/role-assignments', {'principal': me, 'role': role})
        self.assets: dict = {}
        for ws_key, asset_key, provider, name in (('wanbexpress', 'wanb-express', 'wanbexpress', 'WanbExpress'), ('sfintl', 'sfintl-iecs', 'sfintl', 'SF International IECS')):
            ws = f.call('POST', self.P + '/workspaces', {'workspace_key': ws_key, 'display_name': name})['workspace_id']
            for role in ('workspace_maintainer', 'internal_author', 'internal_publisher'):
                f.call('POST', f'{self.P}/workspaces/{ws}/memberships', {'member': me, 'role': role})
            aid = f.call('POST', self.P + '/assets', {'workspace_id': ws, 'asset_key': asset_key, 'display_name': name, 'domain_key': 'carriers', 'api_kind': 'HTTP',
                                                      'origin': 'EXTERNAL_PROVIDER', 'provider_id': provider})['api_asset_id']
            self.assets[provider] = {'id': aid, 'path': f'{self.P}/assets/{aid}'}
        audience = f.call('POST', self.P + '/audience-configs', {'audience': 'internal', 'environment': 'sandbox'})['audience_config_id']
        f.call('POST', self.P + '/publication-targets', {'audience_config_id': audience, 'portal_key': 'engineering'})

    def release(self, provider: str, text: str, version: str) -> str:
        f, path = self.fabric, self.assets[provider]['path']
        upload = {'entrypoint': 'openapi.yaml', 'files': [{'path': 'openapi.yaml', 'content_base64': base64.b64encode(text.encode()).decode()}]}
        revision = f.call('POST', path + '/revisions', upload)
        run = f.call('POST', path + f"/revisions/{revision['revision_id']}/check-runs")
        body = {'revision_id': revision['revision_id'], 'check_run_id': run['check_run']['check_run_id'], 'version': version}
        status, out = f.raw('POST', path + '/releases', body)
        if status == 409 and out.get('error_code') == 'WAIVER_REQUIRED':
            rules = sorted({o['rule_id'] for o in run['outcomes'] if o.get('outcome', o.get('result')) not in ('PASSED', 'PASS', 'NOT_APPLICABLE')})
            self.report.setdefault('waivers given', {})[f'{provider} {version}'] = rules
            status, out = f.raw('POST', path + '/releases', {**body, 'waivers': [{'rule_id': r, 'reason': 'local rehearsal'} for r in rules]})
        if status >= 300:
            raise RuntimeError(f'release {provider} {version}: {status} {out}')
        return out['release_id']

    def register(self, provider: str, key: str, base: dict) -> dict:
        status, out = self.fabric.raw('POST', self.P + '/gateway-route-targets', {
            'api_asset_id': self.assets[provider]['id'], 'gateway_key': key, 'gateway_pool': base['pool']['name'], 'gateway_environment': base['pool']['environment'],
            'environment': 'sandbox', 'provider_id': provider, 'gateway_generation': 0, 'configuration': self.configuration(base)})
        self.note(f'register gateway target {key}', {'status': status, 'gateway_pool': base['pool']['name'],
                                                     'upstream': [out['configuration']['upstream_hostname'], out['configuration']['upstream_port']] if status < 300 else out})
        if status >= 300:
            raise RuntimeError(f'register {key}: {status} {out}')
        return out

    def target(self, provider: str) -> dict:
        return self.fabric.call('GET', f"{self.P}/gateway-route-targets/{self.targets[provider]}")

    def slot(self, provider: str) -> dict:
        return self.fabric.call('GET', f"{self.P}/gateway-route-targets/{self.targets[provider]}/assets/{self.assets[provider]['id']}")

    def publish(self, provider: str, release_id: str) -> str:
        """POST .../releases/{id}/publish to the gateway target."""
        out = self.fabric.call('POST', f"{self.assets[provider]['path']}/releases/{release_id}/publish", {'reason': 'local rehearsal', 'destinations': [
            {'kind': 'GATEWAY_ROUTE', 'target_id': self.targets[provider], 'expected_generation': self.slot(provider)['generation']}]},
            headers={'Idempotency-Key': 'pub-' + uuid.uuid4().hex})
        return out['destinations'][0]['operation']['operation_id']

    def operation(self, provider: str, action: str, **more) -> str:
        out = self.fabric.call('POST', f"{self.P}/gateway-route-targets/{self.targets[provider]}/assets/{self.assets[provider]['id']}/operations",
                               {'action': action, 'expected_generation': self.slot(provider)['generation'], 'reason': 'local rehearsal', **more},
                               headers={'Idempotency-Key': 'op-' + uuid.uuid4().hex})
        return out.get('operation_id') or out['operation']['operation_id']

    def resume(self, provider: str, generation: int):
        return self.fabric.raw('POST', f"{self.P}/gateway-route-targets/{self.targets[provider]}/resumption", {'gateway_generation': generation, 'reason': 'local rehearsal'})

    def wait_operation(self, provider: str, op: str | None, seconds=120, started=None, until_paused=False) -> dict:
        """Waits until every route the operation queued has an end. Returns per route what Fabric saw and when."""
        started = started or time.time()
        seen: dict = {}
        end = time.time() + seconds
        while True:
            slot = self.slot(provider)
            open_ = []
            for r in slot['routes']:
                s = r.get('latest_submission') or {}
                if op and s.get('operation_id') != op:
                    continue
                done = s.get('concluded_at') or s.get('status') in TERMINAL_STATUS
                if done and r['operation_id'] not in seen:
                    seen[r['operation_id']] = round(time.time() - started, 2)
                if not done:
                    open_.append(r['operation_id'])
            if not open_ or (until_paused and slot.get('paused')) or time.time() > end:
                break
            time.sleep(0.2)
        routes = {r['operation_id']: {k: (r.get('latest_submission') or {}).get(k) for k in ('status', 'gateway_state', 'last_error', 'attempts')} for r in slot['routes']}
        digests = [((r.get('latest_submission') or {}).get('desired_digest'), (r.get('latest_submission') or {}).get('observed_digest')) for r in slot['routes']]
        return {'timed out': bool(open_) and not slot.get('paused'), 'seconds': round(time.time() - started, 2), 'route done at (s)': seen, 'summary': slot['route_summary'],
                'paused': slot.get('paused'), 'routes': routes, 'digests equal': all(d and d == o for d, o in digests), 'digest': sorted({(d or '')[:12] for d, _ in digests}),
                'generation': {'slot': slot['generation'], 'Fabric knows the gateway at': self.target(provider)['gateway_generation'],
                               'gateway state.json': (self.A if provider == 'wanbexpress' else self.B).state().get('generation')}}

    def first_submitted(self, provider: str, op: str, seconds=30):
        end = time.time() + seconds
        while time.time() < end:
            if any((r.get('latest_submission') or {}).get('operation_id') == op and r['latest_submission']['status'] == 'SUBMITTED' for r in self.slot(provider)['routes']):
                return
            time.sleep(0.05)
        raise RuntimeError('no route was submitted')

    # -------------------------------------------------------------- state of pool B
    def b_state(self) -> dict:
        p = self.B
        reg = p.root / ('authz/policy/policy.json' if (p.F / 'state/state.json').exists() else 'authz/policy.json')
        return {'containers': cap.snap(p), 'config.yaml': sha((p.root / 'pool/config/config.yaml').read_bytes()), 'registry file': str(reg.relative_to(p.root)),
                'registry': sha(reg.read_bytes()), 'hand snapshot': sha((p.root / 'control/snapshots/pool.yaml').read_bytes())}

    def equality(self) -> dict:
        """Registry rows and running configuration of B against the hand-written ones."""
        p = self.B
        hand = json.loads((p.root / 'authz/policy.json').read_text())
        live = json.loads((p.root / 'authz/policy/policy.json').read_text())
        return {'registry differences': self.mkfabric.compare_registry(hand, live), 'registry version': live.get('version'),
                'registry upstream_hostname': sorted({r.get('upstream_hostname') for r in live['registered_operations']}),
                'config differences': self.mkfabric.compare_gateway((p.root / 'control/snapshots/pool.yaml').read_text(), (p.root / 'pool/config/config.yaml').read_text()),
                'config.yaml': sha((p.root / 'pool/config/config.yaml').read_bytes())}

    def fabric_status(self) -> dict:
        ctx = ssl.create_default_context(cafile=str(self.B.root / 'pki/ca.crt'))
        ctx.load_cert_chain(str(self.env.opsdir / 'console.crt'), str(self.env.opsdir / 'console.key'))
        with ctx.wrap_socket(socket.create_connection(('127.0.0.1', self.fabric_ops), timeout=10), server_hostname=SF_SERVER) as sock:
            c = http.client.HTTPConnection('127.0.0.1', self.fabric_ops, timeout=10)
            c.sock = sock
            c.request('GET', '/v1/ops/fabric-status', headers={'Host': SF_SERVER})
            a = c.getresponse()
            return {'status': a.status, 'body': json.loads(a.read() or b'null')}

    def keeper(self) -> dict:
        lines = (self.B.work / f'{self.B.name}.keeper.log').read_text(errors='replace').splitlines()
        events = cap.keeper_events(lines)
        outcomes = [e['outcome'] for e in events if e.get('outcome')]
        return {'lines': len(lines), 'last outcome': outcomes[-1] if outcomes else None, 'outcomes': {o: outcomes.count(o) for o in set(outcomes)},
                'repaired': [e for e in events if e.get('repaired')][:5], 'metrics': cap.keeper_view(self.B)}

    def wait_keeper_look(self):
        """The keeper compares once a minute: wait past one comparison."""
        time.sleep(65)

    def mock_hits(self) -> list:
        c = http.client.HTTPConnection('127.0.0.1', self.env.mock_port, timeout=30)
        c.request('GET', '/admin/hits', headers={'X-Poc-Admin': 'adm'})
        out = json.loads(c.getresponse().read())['hits']
        c.close()
        return out

    def carrier_tokens(self) -> int:
        return sum(1 for h in self.mock_hits() if h['kind'] == 'token')

    # -------------------------------------------------------------- callers
    def caller_token(self, cache: dict, **kw) -> str:
        if not cache or time.time() - cache['at'] > 1200:
            cache.update(at=time.time(), token=self.env.keys.token(iss=ur.ISSUER, **{'subject': CLIENT, 'tenant': TENANT, **kw}))
        return cache['token']

    def sf_call(self, op: str, body: dict, token=None, headers=None, method='POST', path=None):
        h = {'Host': self.B.caller_host, 'Content-Type': 'application/json', 'Authorization': 'Bearer ' + (token or self.caller_token({})), **(headers or {})}
        status, data = ur.http_call(self.B.ports['callers'], method, path or f'/providers/sfintl/v1/{SF_PATHS[op]}', h, json.dumps(body).encode(), timeout=30)
        return status, data.decode('utf-8', 'replace')

    @staticmethod
    def sf_body(op: str, number='PROBE-ORDER', waybill='SF0000000000') -> dict:
        return {'orders.create': {'apiUsername': 'user1', 'customerOrderNo': number, 'senderInfo': {}, 'receiverInfo': {}, 'parcelInfoList': [{}]},
                'orders.cancel': {'apiUsername': 'user1', 'customerOrderNo': number, 'sfWaybillNo': waybill, 'cancelReason': 'rehearsal'},
                'agent-numbers.query': {'service': 'WaybillService', 'waybillList': [{'orderNo': number, 'sfWaybillNo': waybill}]},
                'labels.print': {'apiUsername': 'user1', 'printWaybillNoDtoList': [{'sfWaybillNo': waybill}]}}[op]

    def start_probes(self):
        for op in SF_OPS:
            cache: dict = {}
            headers = (lambda c=cache: {'Host': self.B.caller_host, 'Content-Type': 'application/json', 'Authorization': 'Bearer ' + self.caller_token(c)})
            body = json.dumps(self.sf_body(op, number='PROBE-' + op.replace('.', '-'))).encode()
            self.probes.append(Probe('sf ' + op, self.B.ports['callers'], 'POST', f'/providers/sfintl/v1/{SF_PATHS[op]}', headers, body,
                                     business=lambda d: b'"success"' in d))
        for name, method, path, body in (('whoami.get', 'GET', 'whoami', None), ('parcels.create', 'POST', 'parcels', b'{"ReferenceId":"probe"}'),
                                         ('parcels.get', 'GET', 'parcels/ABC123', None), ('parcels.delete', 'DELETE', 'parcels/ABC123', None)):
            cache = {}
            headers = (lambda c=cache: {'Host': fp.CALLER_HOST, 'Content-Type': 'application/json', 'X-Provider-Account': fp.ACCOUNT, 'Accept': 'application/json',
                                        'Authorization': 'Bearer ' + self.caller_token(c, subject=fp.CLIENT, tenant=fp.TENANT, aud=fp.AUDIENCE)})
            self.probes.append(Probe('wanb ' + name, self.A.ports['callers'], method, '/providers/wanbexpress/v1/' + path, headers, body))
        for p in self.probes:
            p.start()

    def real_calls(self, label: str):
        number = 'ORD' + str(int(time.time() * 1000))[-9:]
        got: dict = {}
        status, text = self.sf_call('orders.create', self.sf_body('orders.create', number))
        waybill = (re.search(r'SF6043\d{9}', text) or [''])[0]
        got['orders.create'] = (status, '"success":true' in text.replace(' ', '') and bool(waybill))
        for op in ('labels.print', 'orders.cancel', 'agent-numbers.query'):
            status, text = self.sf_call(op, self.sf_body(op, number, waybill))
            got[op] = (status, '"success":true' in text.replace(' ', ''))
        self.check(f'{label}: every SF operation answered 200 with the business answer', all(s == 200 and ok for s, ok in got.values()), got)
        neg = {'wrong token': self.sf_call('orders.create', self.sf_body('orders.create'), token=self.env.keys.token(subject=CLIENT, tenant=TENANT, iss=ur.ISSUER, valid=False))[0],
               'route that is not registered': self.sf_call('orders.create', {}, path='/providers/sfintl/v1/nothing')[0],
               'method that is not registered': self.sf_call('orders.create', {}, method='PUT')[0],
               'tenant not allowed': self.sf_call('orders.create', self.sf_body('orders.create'), token=self.caller_token({}, tenant='tenant-x'))[0],
               'client not allowed': self.sf_call('orders.create', self.sf_body('orders.create'), token=self.caller_token({}, subject='client-x'))[0],
               'account not allowed': self.sf_call('orders.create', self.sf_body('orders.create'), headers={'X-Provider-Account': 'acct-x'})[0]}
        self.check(f'{label}: refusals', neg['wrong token'] == 401 and neg['route that is not registered'] == 404 and neg['method that is not registered'] == 404
                   and neg['tenant not allowed'] == neg['client not allowed'] == neg['account not allowed'] == 403, neg)
        time.sleep(3)
        day, bodies = self.env.logd.files('sfintl')
        rec = [b for b in bodies if number in b.get('req', {}).get('body', '')]
        self.check(f'{label}: the request is recorded by gateway-logd with its body', rec, {'bodies lines': len(bodies), 'day lines': len(day)})
        self.note(f'{label}: real calls', {'operations (status, business success)': got, 'refusals': neg, 'records with the order number in the body': len(rec)})

    # -------------------------------------------------------------- pause
    def wait_for(self, point: str, what: str):
        print(f'PAUSED at {point}: {what}; then: touch {self.work / ("go-" + point)}', flush=True)
        while not (self.work / f'go-{point}').exists():
            time.sleep(1)

    # -------------------------------------------------------------- step 10, one direction
    def transactions_per_second(self) -> int:
        def read() -> int:
            return int(docker('exec', PG_CONTAINER, 'psql', '-U', 'fabric', '-d', 'postgres', '-Atc', f"select xact_commit from pg_stat_database where datname='{DB}'").stdout)
        a = read()
        time.sleep(5)
        return round((read() - a) / 5)

    def gateway_down(self, down: str, other: str):
        """gateway-fabric of pool `down` is stopped in the middle of a publication; pool `other` is published meanwhile."""
        pool = self.B if down == 'sfintl' else self.A
        step = f'10 gateway-fabric of {down} stopped'
        sorts = 'first' if self.targets[down] < self.targets[other] else 'second'
        with self.step(step):
            t0 = time.time()
            if 'wanbexpress' in (down, other):
                self.a_published.append([t0, t0 + 900])
            op = self.operation(down, 'REDELIVER')
            self.first_submitted(down, op)
            pool.stop_fabric_proc()
            stopped = round(time.time() - t0, 2)
            t1 = time.time()
            other_op = self.operation(other, 'REDELIVER')
            meanwhile = self.wait_operation(other, other_op, seconds=45, started=t1)
            rate = self.transactions_per_second()
            while_down = self.wait_operation(down, op, seconds=1, started=t0)
            pool.start_fabric_proc(pool.F / 'units')
            restarted = round(time.time() - t0, 2)
            done = self.wait_operation(down, op, seconds=600, started=t0)
            later = self.wait_operation(other, other_op, seconds=600, started=t1)
            self.a_published[-1][1] = time.time() + 2
        self.note(f'10: gateway-fabric of {down} (its target id sorts {sorts}) stopped in a publication', {
            'stopped at (s)': stopped, 'started again at (s)': restarted, 'the stopped pool while down': while_down['routes'], 'end': done,
            f'{other} published meanwhile': {k: meanwhile[k] for k in ('seconds', 'summary', 'timed out')}, f'{other} in the end (s after its publish)': later['seconds'],
            'database transactions per second while down': rate, 'idle': self.idle_rate})
        self.check(f'{step}: {other} goes on being published meanwhile (within 45 s)', meanwhile['summary'] == 'ALL_ACTIVE', meanwhile)
        self.check(f'{step}: the interrupted publication has an end by itself and the target is not left paused', not done['timed out'] and not done['paused'], done)
        for provider, result in ((down, done), (other, later)):
            if result['summary'] != 'ALL_ACTIVE':
                again = self.wait_operation(provider, self.operation(provider, 'RESUBMIT'), seconds=300)
                self.check(f'{step}: RESUBMIT brings {provider} to ALL_ACTIVE', again['summary'] == 'ALL_ACTIVE', again)
        self.quiet('sf', step)
        self.quiet('wanb', step)

    # -------------------------------------------------------------- the steps
    def run(self):
        env, f = self.env, self.fabric
        pauses = [x for x in self.a.pause_at.split(',') if x]
        log('building Fabric')
        f.build()
        f.start(portal=bool(pauses or self.a.hold))
        log('building pool B (SF, hand-published)')
        self.build_b()
        B = self.B
        self.base_data()
        sf_text = self.a.contract.read_text()
        wanb_release = self.release('wanbexpress', WANB_CONTRACT, '1.0.0')
        sf_release = self.release('sfintl', sf_text, '1.0.0')

        log('building pool A (WanbExpress, published by Fabric)')
        (self.work / 'carrier.py').write_text(fp.CARRIER_SCRIPT)
        bundle_a = fp.localize(self.bundle, self.work / 'bundle-a', self.work / 'carrier.py')
        A = self.A = fp.FabricPool(self.work, 'x', env.host_ip, env.logd_port, fp.CARRIER_PORT, env.pdp_port)
        A.pool_name = POOL_A
        A.write_site()
        A.make_fabric_client()
        A.install(bundle_a, 'layout')
        A.authz_files(bundle_a, env.keys.jwks)
        A.fix_logd_address(env.logd_port)
        A.install(bundle_a, 'config')
        t = self.register('wanbexpress', 'wanbexpress', self.standalone_base(A, bundle_a / 'providers/wanbexpress.compile-spec.json'))
        self.targets = {'wanbexpress': t['gateway_route_target_id']}
        A.write_site(FABRIC_TARGET_ID=t['gateway_target_ref'])
        A.install(bundle_a, 'layout')
        A.fix_logd_address(env.logd_port)
        A.install(bundle_a, 'fabric')
        A.install(bundle_a, 'start')
        A.start_fabric_proc(A.F / 'units')
        A.unit_text = (A.F / 'units' / f'{A.pool_name}-keep.service').read_text()
        A.start_keeper(A.F / 'units')
        f.gateways = {'wanbexpress': {'url': f"https://127.0.0.1:{A.ports['fabric']}", 'server_name': fp.FABRIC_NAME, 'ca_file': str(A.F / 'tls/endpoint-ca.crt')},
                      'sfintl': {'url': f"https://127.0.0.1:{B.ports['fabric']}", 'server_name': SF_SERVER, 'ca_file': str(B.root / 'pki/ca.crt')}}
        f.start_worker(A.client_dir / 'fabric-client.crt', A.client_key)
        first = self.wait_operation('wanbexpress', self.publish('wanbexpress', wanb_release))
        self.check('set-up: the real worker publishes the four WanbExpress routes (ALL_ACTIVE)', first['summary'] == 'ALL_ACTIVE', first)
        time.sleep(3)

        self.idle_rate = self.transactions_per_second()
        self.sampler = Sampler(A.root / 'pool/config/config.yaml')
        self.sampler.start()
        self.start_probes()
        time.sleep(1)
        with self.step('0 baseline'):
            time.sleep(8)
        self.quiet('sf', '0 baseline')
        self.quiet('wanb', '0 baseline')
        self.real_calls('0 baseline (hand-published)')
        hand = self.b_state()

        with self.step('1 register'):
            base = self.standalone_base(B, self.bundle / 'providers/sfintl.compile-spec.json')
            if 'register' in pauses:
                self.wait_for('register', f"portal http://127.0.0.1:{PORTAL_PROXY}/ product idp-egress, asset sfintl-iecs: register the gateway target, gateway key sfintl, "
                              f"with the pool-base {self.work / 'sfintl-pool-base.standalone.json'}")
                items = self.fabric.call('GET', self.P + '/gateway-route-targets')['items']
                mine = [x for x in items if x['gateway_key'] == 'sfintl']
                if not mine:
                    raise RuntimeError('Fabric has no target with gateway_key sfintl')
                sf_target = mine[0]
            else:
                sf_target = self.register('sfintl', 'sfintl', base)
            self.targets['sfintl'] = sf_target['gateway_route_target_id']
        self.check('1: Fabric takes the SF target beside the WanbExpress target of the same pool name', sf_target['gateway_pool'] == t['gateway_pool'], sf_target)
        self.check('1: registering changed nothing in pool B', self.b_state() == hand, self.b_state())

        self.fabric_ops = rig.free_ports(1)[0]
        with self.step('2 rollback refusal'):
            B.site_add(FABRIC_LISTEN=f"127.0.0.1:{B.ports['fabric']}", FABRIC_TARGET_ID=sf_target['gateway_target_ref'], FABRIC_SERVER_NAME=SF_SERVER,
                       FABRIC_IDENTITY=fp.FABRIC_IDENTITY, FABRIC_AUTHZ_PORT=B.ports['authz'], FABRIC_CLIENT_DIR=A.client_dir, FABRIC_CLIENT_CSR=A.csr,
                       FABRIC_SIGNER_REF='signer:sfintl/sandbox', FABRIC_OPS_PORT=self.fabric_ops)
            r = B.install(self.bundle, 'layout', check=False)
            self.note('2: layout with KEEPER_OPS_ROLLBACK=1 and FABRIC_LISTEN', {'exit': r.returncode, 'message': (r.stdout + r.stderr).strip()[-400:]})
            self.check('2: install.sh refuses KEEPER_OPS_ROLLBACK together with FABRIC_LISTEN', r.returncode == 2 and 'KEEPER_OPS_ROLLBACK' in r.stderr, r.stderr)
            B.site_remove('KEEPER_OPS_ROLLBACK')
        self.check('2: the refused step changed nothing in pool B', self.b_state() == hand, self.b_state())

        tokens0 = self.carrier_tokens()
        with self.step('3 layout, fabric'):
            B.stop_keeper()
            B.install(self.bundle, 'layout')
            B.fix_logd_address(env.logd_port)
            r = B.install(self.bundle, 'fabric', check=False)
            self.note('3: install.sh fabric', {'exit': r.returncode, 'output': (r.stdout + r.stderr).strip().splitlines()[:6]})
            if r.returncode:
                raise RuntimeError('fabric step failed: ' + (r.stdout + r.stderr)[-1500:])
            after = self.b_state()
        self.check('3: the compiled configuration and registry equal what is there', 'check:' in r.stdout, r.stdout)
        self.check('3: containers, start times, config, registry and snapshot unchanged', after == hand, {'before': hand, 'after': after})
        real = json.loads((B.F / 'pool-base.json').read_text())
        self.check('3: the pool-base written by `fabric` gives the configuration the target was registered with', self.configuration(real) == sf_target['configuration']
                   or self.configuration(real) == {**sf_target['configuration'], 'routes': [{k: v for k, v in x.items() if k != 'line'} for x in sf_target['configuration']['routes']]},
                   {'real': self.configuration(real), 'registered': sf_target['configuration']})
        self.check('3: endpoint-ca.crt is the pool CA the worker was given', (B.F / 'tls/endpoint-ca.crt').read_bytes() == (B.root / 'pki/ca.crt').read_bytes())
        self.quiet('sf', '3 layout, fabric')
        self.quiet('wanb', '3 layout, fabric')

        with self.step('4 start'):
            before = cap.snap(B)
            r = B.install(self.bundle, 'start', check=False)
            if r.returncode:
                raise RuntimeError('start failed: ' + (r.stdout + r.stderr)[-1500:])
            changed = cap.snap_diff(before, cap.snap(B))
        time.sleep(1)
        self.note('4: start', {'containers': changed, 'new carrier tokens asked (from step 3 on)': self.carrier_tokens() - tokens0, 'callers': self.bad('sf', '4 start')})
        self.check('4: only gateway-authz is recreated', changed['recreated'] == ['gateway-authz'] and not changed['new'] and not changed['gone'], changed)
        worst = max((w['longest without 200 (s)'] for w in self.bad('sf', '4 start').values()), default=0)
        self.check('4: SF callers lose at most 2 s (README: 0.5 s of 503)', worst <= 2, self.bad('sf', '4 start'))
        self.quiet('wanb', '4 start')

        with self.step('5 units'):
            units = B.F / 'units'
            up = B._exec(units / f'{B.pool_name}.service', self.work / 'b-pool-unit.log')
            rc = up.wait(timeout=180)
            B.start_fabric_proc(units)
            B.unit_text = (units / f'{B.pool_name}-keep.service').read_text()
            B.start_keeper(units)
            time.sleep(8)
        self.check('5: the pool unit\'s ExecStart succeeds', rc == 0, (self.work / 'b-pool-unit.log').read_text()[-800:])
        self.check('5: gateway-fabric and the keeper run', B.fabric.poll() is None and B.keeper.poll() is None)
        self.quiet('sf', '5 units')
        self.quiet('wanb', '5 units')
        self.wait_keeper_look()
        k = self.keeper()
        self.note('5: keeper', k)
        self.check('5: keeper IN_SYNC, nothing repaired', k['last outcome'] in (None, 'IN_SYNC') and not k['repaired'] and 'RESTORED' not in k['outcomes'], k)

        tokens0 = self.carrier_tokens()
        with self.step('6 first publication'):
            if 'publish' in pauses:
                self.wait_for('publish', f'portal http://127.0.0.1:{PORTAL_PROXY}/ : publish release 1.0.0 of sfintl-iecs to the gateway target')
                t0 = time.time()
                op = None
                while not op:
                    subs = [r.get('latest_submission') for r in self.slot('sfintl')['routes']]
                    op = next((s['operation_id'] for s in subs if s), None)
                    time.sleep(0.2)
            else:
                t0 = time.time()
                op = self.publish('sfintl', sf_release)
            done = self.wait_operation('sfintl', op, seconds=180, started=t0)
        self.note('6: first publication', done)
        self.note('6: callers, seconds after the publish request', {n: {'first bad': w['first bad (s)'], 'last bad': w['last bad (s)'], 'longest': w['longest without 200 (s)'],
                                                                        'statuses': w['statuses']} for n, w in self.bad('sf', '6 first publication').items()})
        self.check('6: Fabric ALL_ACTIVE with equal digests', done['summary'] == 'ALL_ACTIVE' and done['digests equal'], done)
        self.check('6: generations are 4 on both sides', done['generation']['Fabric knows the gateway at'] == 4 == done['generation']['gateway state.json'], done['generation'])
        broken = self.bad('sf', '6 first publication')
        self.check('6: the first route of the table never fails (README)', 'sf orders.create' not in broken, broken.get('sf orders.create'))
        self.check('6: the others fail only with 403 or 404 and come back', all(set(w['statuses']) <= {'200', '403', '404'} for w in broken.values())
                   and all(p.results[-1][1] == 200 for p in self.probes), broken)
        self.quiet('wanb', '6 first publication')
        seen = self.fabric_status()
        self.note('6: the status port the operations console reads', seen)
        status = seen.get('body') or {}
        self.check('6: the console\'s certificate reads the four active routes at the status port', seen.get('status') == 200 and len(status.get('active_intents') or []) == 4
                   and (status.get('last_intent') or {}).get('state') == 'ACTIVE', seen)
        eq = self.equality()
        self.note('6: against the hand-written', eq)
        self.check('6: registry rows equal those before (version aside)', not eq['registry differences'], eq)
        self.check('6: running config equals the hand snapshot in structure', not eq['config differences'], eq)
        tokens_publish = self.carrier_tokens() - tokens0
        self.wait_keeper_look()
        k = self.keeper()
        self.note('6: keeper', k)
        self.check('6: keeper IN_SYNC, no RESTORED', k['last outcome'] == 'IN_SYNC' and not k['repaired'] and 'RESTORED' not in k['outcomes'], k)
        self.note('6: new carrier tokens asked', tokens_publish)

        with self.step('7 real calls'):
            self.real_calls('7 (published by Fabric)')
        self.quiet('sf', '7 real calls')
        self.quiet('wanb', '7 real calls')

        with self.step('8 redeliver'):
            done = self.wait_operation('sfintl', self.operation('sfintl', 'REDELIVER'))
        self.note('8: REDELIVER', done)
        self.check('8: REDELIVER ends ALL_ACTIVE', done['summary'] == 'ALL_ACTIVE' and done['digests equal'], done)
        self.quiet('sf', '8 redeliver')
        self.quiet('wanb', '8 redeliver')
        with self.step('8 release 1.0.1'):
            changed_text, n = re.subn(r'(?m)^( +description: )(["\']?)(?![|>])(?=\S)', r'\1\2Rehearsal. ', sf_text, count=1)
            if not n:
                changed_text = re.sub(r'(?m)^info:\n', 'info:\n  description: Rehearsal.\n', sf_text, count=1)
            sf_release2 = self.release('sfintl', changed_text, '1.0.1')
            done = self.wait_operation('sfintl', self.publish('sfintl', sf_release2))
        self.note('8: release 1.0.1', done)
        self.check('8: release 1.0.1 ends ALL_ACTIVE', done['summary'] == 'ALL_ACTIVE' and done['digests equal'], done)
        self.quiet('sf', '8 release 1.0.1')
        self.quiet('wanb', '8 release 1.0.1')

        def configure(edit) -> tuple:
            cur = self.target('sfintl')
            conf = json.loads(json.dumps(cur['configuration']))
            for r in conf['routes']:
                r.pop('line', None)
            edit(conf)
            return self.fabric.raw('PUT', f"{self.P}/gateway-route-targets/{self.targets['sfintl']}/configuration",
                                   {'expected_configuration_version': cur['configuration_version'], 'configuration': conf})

        names = {}
        dotted = 'provider-signer.idp.test'
        for label, host in (('provider-signer', 'provider-signer'), (dotted, dotted), ('back to provider-signer', 'provider-signer')):
            step = f'8 upstream {label}'
            with self.step(step):
                status, out = configure(lambda c: c.update(upstream_hostname=host))
                done = self.wait_operation('sfintl', self.operation('sfintl', 'REDELIVER')) if status < 300 else {}
            eq = self.equality()
            names[label] = {'configuration PUT': status if status < 300 else [status, out], 'routes': done.get('routes'), 'equality': eq}
            self.check(f'{step}: accepted by Fabric and the gateway', status < 300 and done.get('summary') == 'ALL_ACTIVE', done or out)
            self.check(f'{step}: registry rows and config equal the hand-written ones', not eq['registry differences'] and not eq['config differences'], eq)
            self.quiet('sf', step)
            self.quiet('wanb', step)
        self.note('8: the two upstream names', names)

        with self.step('9 bad row'):
            status, out = configure(lambda c: c['routes'][2].update(logical_path='/providers/sfintl/v1'))
            self.note('9: PUT a row whose logical_path is not the catalog\'s', {'status': status, 'answer': None if status < 300 else out})
            done = self.wait_operation('sfintl', self.operation('sfintl', 'REDELIVER')) if status < 300 else {}
        self.note('9: with the bad row', done)
        bad_op = SF_OPS[2]
        row = (done.get('routes') or {}).get(bad_op, {})
        self.check('9: Fabric shows that row refused, with its reason', row.get('status') == 'REJECTED' and row.get('last_error'), done)
        self.check('9: the other three are ACTIVE', all(done['routes'][o]['gateway_state'] == 'ACTIVE' for o in SF_OPS if o != bad_op), done)
        self.quiet('sf', '9 bad row')
        self.quiet('wanb', '9 bad row')
        with self.step('9 corrected'):
            status, out = configure(lambda c: c['routes'][2].update(logical_path=f'/providers/sfintl/v1/{SF_PATHS[bad_op]}'))
            done = self.wait_operation('sfintl', self.operation('sfintl', 'RESUBMIT'))
        self.note('9: corrected and RESUBMIT', done)
        self.check('9: correcting it works (ALL_ACTIVE)', status < 300 and done['summary'] == 'ALL_ACTIVE', done)
        self.quiet('sf', '9 corrected')
        self.quiet('wanb', '9 corrected')

        # Both ways round: the worker picks between targets that have work by target id, so which pool's outage hurts the other depends on the ids Fabric gave.
        self.note('10: target ids', self.targets)
        for down, other in (('sfintl', 'wanbexpress'), ('wanbexpress', 'sfintl')):
            self.gateway_down(down, other)

        with self.step('10 worker stopped'):
            t0 = time.time()
            op = self.operation('sfintl', 'REDELIVER')
            self.first_submitted('sfintl', op)
            f.stop('worker')
            a_op = self.operation('wanbexpress', 'REDELIVER')
            self.a_published.append([time.time(), time.time() + 600])
            time.sleep(10)
            while_down = self.wait_operation('sfintl', op, seconds=1, started=t0)
            a_down = self.wait_operation('wanbexpress', a_op, seconds=1, started=t0)
            f.start_worker(A.client_dir / 'fabric-client.crt', A.client_key)
            restarted = round(time.time() - t0, 2)
            done = self.wait_operation('sfintl', op, seconds=600, started=t0)
            a_done = self.wait_operation('wanbexpress', a_op, seconds=600, started=t0)
            self.a_published[-1][1] = time.time() + 2
        self.note('10: worker stopped in a publication', {'started again at (s)': restarted, 'SF while down': while_down, 'WanbExpress while down': a_down['route done at (s)'],
                                                          'SF end': done, 'WanbExpress end': a_done})
        self.check('10: both publications end ALL_ACTIVE after the worker is back', done['summary'] == a_done['summary'] == 'ALL_ACTIVE', [done, a_done])
        self.quiet('sf', '10 worker stopped')
        self.quiet('wanb', '10 worker stopped')

        with self.step('11 restart of B'):
            B.stop_keeper()
            B.stop_fabric_proc()
            cap.compose(B, 'stop')
            time.sleep(2)
            up_t = time.time()
            up = B._exec(B.F / 'units' / f'{B.pool_name}.service', self.work / 'b-pool-unit.log')
            rc = up.wait(timeout=180)
            up_s = round(time.time() - up_t, 2)
            B.start_fabric_proc(B.F / 'units')
            B.start_keeper(B.F / 'units')
            end = time.time() + 60
            status = 0
            while time.time() < end:
                status = self.sf_call('orders.create', self.sf_body('orders.create'))[0]
                if status == 200:
                    break
                time.sleep(0.25)
            first_call = round(time.time() - up_t, 2)
            time.sleep(8)
        self.note('11: restart', {'up exit': rc, 'up took (s)': up_s, 'first SF call after up began (s)': first_call, 'status': status})
        self.check('11: after the restart every SF route is served', rc == 0 and status == 200 and all(p.results[-1][1] == 200 for p in self.probes[:4]),
                   [rc, status, [p.results[-1] for p in self.probes[:4]]])
        self.quiet('wanb', '11 restart of B')
        self.real_calls('11 (after the restart)')

        with self.step('12 start refused, rollback refused while running'):
            r = B.install(self.bundle, 'start', check=False)
            self.check('12: `start` on the joined pool refuses with exit 3', r.returncode == 3, r.stderr[-400:])
            r = B.install(self.bundle, 'fabric-rollback', check=False)
            self.check('12: `fabric-rollback` refuses while gateway-fabric runs', r.returncode == 3, r.stderr[-400:])
        self.quiet('sf', '12 start refused, rollback refused while running')
        # The way back begins in Fabric: a block on the target. A publication under way is followed to its end, what was not sent is dropped, and nothing new goes out.
        with self.step('12 block in Fabric'):
            t0 = time.time()
            op = self.operation('sfintl', 'REDELIVER')
            self.first_submitted('sfintl', op)
            blocks = f"{self.P}/publication-targets/{self.targets['sfintl']}/access-blocks"
            block = self.fabric.call('POST', blocks, {'api_asset_id': self.assets['sfintl']['id'], 'reason': 'local rehearsal'})
            blocked = self.wait_operation('sfintl', op, seconds=30, started=t0)
            path = f"{self.P}/gateway-route-targets/{self.targets['sfintl']}/assets/{self.assets['sfintl']['id']}/operations"
            refused, why = self.fabric.raw('POST', path, {'action': 'REDELIVER', 'expected_generation': self.slot('sfintl')['generation'], 'reason': 'local rehearsal'},
                                           headers={'Idempotency-Key': 'op-' + uuid.uuid4().hex})
        self.note('12: block on the target in a publication', {'result': blocked, 'REDELIVER while blocked': [refused, (why or {}).get('error_code')]})
        self.check('12: the block ends the publication: the route sent is ACTIVE, the others were not sent', not blocked['timed out'] and
                   [r['status'] for r in blocked['routes'].values()].count('UNSENT_SUPERSEDED') == 3 and blocked['routes'][SF_OPS[0]]['gateway_state'] == 'ACTIVE', blocked)
        self.check('12: Fabric refuses a publication while the block stands', refused == 409, [refused, why])
        self.quiet('sf', '12 block in Fabric')
        self.quiet('wanb', '12 block in Fabric')
        known = self.target('sfintl')['gateway_generation']
        with self.step('12 fabric-rollback'):
            B.stop_fabric_proc()
            r = B.install(self.bundle, 'fabric-rollback', check=False)
            self.note('12: fabric-rollback', {'exit': r.returncode, 'output': (r.stdout + r.stderr).strip().splitlines()[:5]})
        self.check('12: fabric-rollback succeeds', r.returncode == 0, r.stdout + r.stderr)
        self.quiet('sf', '12 fabric-rollback')
        self.quiet('wanb', '12 fabric-rollback')
        with self.step('12 start after rollback'):
            before = cap.snap(B)
            r = B.install(self.bundle, 'start', check=False)
            changed = cap.snap_diff(before, cap.snap(B))
        self.note('12: start after rollback', {'exit': r.returncode, 'containers': changed, 'output': (r.stdout + r.stderr).strip()[-300:] if r.returncode else ''})
        self.check('12: `start` works after the rollback', r.returncode == 0, r.stdout + r.stderr)
        self.quiet('sf', '12 start after rollback')
        self.real_calls('12 (rolled back)')
        with self.step('12 join again, without resetting Fabric'):
            B.start_fabric_proc(B.F / 'units')
            self.fabric.call('POST', f"{blocks}/{block['access_block_id']}/clearance", {'reason': 'local rehearsal'})
            t0 = time.time()
            op = self.operation('sfintl', 'REDELIVER')
            paused = self.wait_operation('sfintl', op, seconds=60, started=t0, until_paused=True)
        self.note('12: publication with the generation Fabric still knows', {'Fabric knew': known, 'result': paused})
        self.check('12: Fabric pauses with GENERATION_CONFLICT and nothing changes', paused['paused'] == 'GENERATION_CONFLICT', paused)
        self.quiet('sf', '12 join again, without resetting Fabric')
        with self.step('12 join again, generation reset'):
            gen = B.state().get('generation', 0)
            t0 = time.time()
            status, out = self.resume('sfintl', gen)
            done = self.wait_operation('sfintl', op, seconds=180, started=t0)
        self.note('12: resumed at the gateway\'s generation', {'resumption': status if status < 300 else [status, out], 'generation given': gen, 'result': done,
                                                              'callers': {n: (w['longest without 200 (s)'], w['statuses']) for n, w in self.bad('sf', '12 join again, generation reset').items()}})
        self.check('12: joining again ends ALL_ACTIVE', done['summary'] == 'ALL_ACTIVE', done)
        self.check('12: after it every SF route is served', all(p.results[-1][1] == 200 for p in self.probes[:4]), [p.results[-1] for p in self.probes[:4]])
        self.quiet('wanb', '12 join again, generation reset')
        eq = self.equality()
        self.check('12: registry rows and config equal the hand-written ones again', not eq['registry differences'] and not eq['config differences'], eq)
        status, out = self.resume('sfintl', B.state().get('generation', 0))
        self.note('12: resumption of a target that is not paused', status if status < 300 else [status, out])
        self.real_calls('12 (joined again)')
        self.wait_keeper_look()
        k = self.keeper()
        self.note('end: keeper', k)
        self.check('end: keeper IN_SYNC, no RESTORED, nothing repaired over the whole run', k['last outcome'] == 'IN_SYNC' and not k['repaired'] and 'RESTORED' not in k['outcomes'], k)
        self.check('end: history of B', not any('RESTORED' in str(x) for x in ur.releases(B)), ur.releases(B))

        # ---------------------------------------------------------- 13: WanbExpress throughout
        total = {p.name_: p.window(0, time.time()) for p in self.probes}
        self.note('callers over the whole run', {n: {k: w[k] for k in ('requests', 'not 200', 'longest without 200 (s)', 'statuses')} for n, w in total.items()})
        wanb = {n: w for n, w in total.items() if n.startswith('wanb') and w['not 200']}
        self.check('13: WanbExpress callers saw no failure in the whole run', not wanb, wanb)
        stray = [(round(t - self.sampler.changes[0][0], 1), d) for t, d in self.sampler.changes[1:] if not any(x <= t <= y for x, y in self.a_published)]
        self.check('13: the config of pool A changes only when it is published', not stray, stray)
        if self.a.hold:
            self.wait_for('end', f'everything is up; portal http://127.0.0.1:{PORTAL_PROXY}/')

    # -------------------------------------------------------------- the end
    def finish(self, error: str | None):
        for p in self.probes:
            p.stop.set()
        table = []
        for name, t0, t1 in self.windows:
            row = {'step': name, 'seconds': round(t1 - t0, 1), 'callers': {p.name_: p.window(t0, t1) for p in self.probes}}
            table.append(row)
        self.report['steps'] = table
        self.report['checks'] = [{'name': n, 'ok': ok, 'detail': d} for n, ok, d in self.checks]
        self.report['error'] = error
        (self.work / 'report.json').write_text(json.dumps(self.report, indent=1, default=str, ensure_ascii=False))
        print('\n%-48s %6s  %s' % ('step', 's', 'callers not answered 200: route count/longest-s statuses (of the requests in the step)'))
        for row in table:
            bad = [f"{n}: {w['not 200']}/{w['longest without 200 (s)']} " + ','.join(f'{k}x{v}' for k, v in w['statuses'].items() if k != '200')
                   for n, w in row['callers'].items() if w['not 200']]
            sf = sum(w['requests'] for n, w in row['callers'].items() if n.startswith('sf'))
            wanb = sum(w['requests'] for n, w in row['callers'].items() if n.startswith('wanb'))
            print('%-48s %6.1f  sf %d, wanb %d requests; %s' % (row['step'], row['seconds'], sf, wanb, '; '.join(bad) or 'none'))
        failed = [c for c in self.checks if not c[1]]
        print(f'\n{len(self.checks) - len(failed)}/{len(self.checks)} checks held' + (f'; stopped: {error}' if error else ''))
        for n, _, d in failed:
            print('FAIL', n, '--', d)
        print('report:', self.work / 'report.json')

    def cleanup(self):
        if self.sampler:
            self.sampler.stop.set()
        for p in (self.B, self.A):
            if p is None:
                continue
            try:
                p.down()
            except Exception as exc:  # noqa: BLE001
                log(f'cleanup of {p.pool_name}: {exc}')
            docker('rm', '-f', f'{p.pool_name}-agentgateway-extract', check=False)
        for name in ('worker', 'portal', 'api', 'devidp'):
            self.fabric.stop(name)
        if getattr(self.fabric, 'proxy', None):
            self.fabric.proxy.shutdown()
        if self.fabric.db_made:
            try:
                self.fabric.psql(f'DROP DATABASE IF EXISTS {DB} WITH (FORCE)')
            except SystemExit as exc:
                log(f'cleanup of the database: {exc}')
        self.env.p = None
        self.env.cleanup()


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--bundle', required=True, type=Path)
    ap.add_argument('--work', required=True, type=Path)
    ap.add_argument('--fabric-src', type=Path, required=True, help='a checkout of API Fabric')
    ap.add_argument('--contract', type=Path, required=True, help='the SF contract, kept outside the repositories')
    ap.add_argument('--pause-at', default='', help='register,publish')
    ap.add_argument('--hold', action='store_true')
    a = ap.parse_args()
    if not a.contract.is_file():
        print(f'the SF contract is not there: {a.contract} (it is held outside the repositories)', file=sys.stderr)
        return 2
    for name in (POOL_A, POOL_B):
        if docker('ps', '-aq', '--filter', f'label=com.docker.compose.project={name}').stdout.strip():
            print(f'containers of a project {name} exist already; not touching them', file=sys.stderr)
            return 2

    def interrupted(*_):
        raise KeyboardInterrupt
    signal.signal(signal.SIGTERM, interrupted)
    run = Run(a)
    error = None
    try:
        run.run()
    except BaseException as exc:  # noqa: BLE001  (die() raises SystemExit; the report and the cleanup still have to happen)
        import traceback
        traceback.print_exc()
        error = f'{type(exc).__name__}: {str(exc)[:1500]}'
    finally:
        try:
            run.finish(error)
        finally:
            run.cleanup()
    return 0 if not error and all(c[1] for c in run.checks) else 1


if __name__ == '__main__':
    sys.exit(main())
