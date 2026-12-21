#!/usr/bin/env python3
"""Rehearsal: attach an application with a route table of real size (myshop) to a RUNNING ingress pool, and take it away again. On this machine only.

  add_backend_rehearsal.py --openapi <the application's OpenAPI 3.x document> --work <dir> [--bundle <dir>] [--report <file>] [--keep]

The application's document is another project's file: it is read, never copied into this repository. The stand-in for the application
(myshop_standin.py) takes its routes from a table this script writes into --work.

What is built, with the real install scripts of a bundle made from this worktree (README "入口池在本机的演练": `BUNDLE_FROM_WORKTREE_PATHS=deploy/install
make-bundle.sh`; the bundle is built here unless --bundle is given):
  * an ingress pool as the host's is: one backend `standin` (STRIP) behind the bridge, `pool.limiter` with deploy/install/limits.example.json, a throwaway
    issuer whose JWKS has THREE keys, header-and-body recording over OTLP in the second stage (OTLP_STDOUT=local) with gateway-logd running, the keeper
    running with the command line mkunits.py generated (run directly, no systemd). A prober asks a `standin` route every 0.25 s from before the add to the end.
  * then, while the pool serves: backend `myshop` (PRESERVE, audience myshop-api) is added the documented way: routes from deploy/install/install/mkroutes.py,
    the spec and bridge.json edited, keeper stopped, `layout`, `config`, `start`, keeper started.
  * then what the tests of the task ask for is measured (the JSON report has every number; a readable summary is printed), the pool is rolled back to the
    release before the add with `gateway-control rollback`, and the backend is removed properly (spec and bridge.json back, `layout`, `config`, `start`).
Everything is torn down at the end whether it passed or not. Docker names all contain `idp-gateway-msrh`; ports come from portguard (20000-27000), on 127.0.0.1.
Differences from what README tells the host to do: the syslog address is pointed at [::1] after every `layout` (this machine drops datagrams over 1472 bytes on
127.0.0.1, see upgrade_rehearsal.py); the keeper is started from the generated unit's command line instead of systemd.
"""
from __future__ import annotations

import argparse, base64, hashlib, http.client, json, os, re, shutil, socket, ssl, statistics, subprocess, sys, threading, time
from collections import Counter
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
sys.path.insert(0, str(ROOT / 'tests/integration/bodies'))
import rig  # noqa: E402
import upgrade_rehearsal as ur  # noqa: E402
from upgrade_rehearsal import sh, docker, LogdProc, containers_changed, releases  # noqa: E402

PROJECT = 'idp-gateway-msrh'
ISSUER = 'https://gk.rehearsal.example'
STANDIN_AUD, MYSHOP_AUD = 'ingress-standin', 'myshop-api'
STANDIN_NET, MYSHOP_NET = f'{PROJECT}-standin-net', f'{PROJECT}-myshop-net'
STANDIN_CT, MYSHOP_CT = f'{PROJECT}-standin', f'{PROJECT}-myshop-api'
MYSHOP_HOST_HEADER = 'myshop.example'      # the Host the bridge sets for myshop
READBACK_NAME = 'egress-gateway.idp.test'
BIG = 'MiB'
LARGE_PATH, COOKIE_PATH, SLOW_PATH, PLAIN_GET = '/api/v1/flash-sales', '/api/v1/banners', '/api/v1/flash-sales/upcoming', '/api/v1/auth/me'
SELECT_A = ['--include', '/api/v1', '--exclude-prefix', '/api/v1/admin', '--exclude-prefix', '/api/v1/users', '--exclude-segment', 'admin']
MKROUTES = ROOT / 'deploy/install/install/mkroutes.py'

R: dict = {}
CHECKS: list = []
ALL_TOKENS: list[str] = []


def say(key: str, value) -> None:
    R[key] = value
    print(f'== {key}: {json.dumps(value, ensure_ascii=False, default=str)[:1500]}', flush=True)


def check(name: str, ok: bool, detail=None) -> bool:
    CHECKS.append((name, bool(ok)))
    print(f"   [{'ok' if ok else 'FAIL'}] {name}" + (f'  {json.dumps(detail, ensure_ascii=False, default=str)[:600]}' if detail is not None and not ok else ''), flush=True)
    return bool(ok)


def sha(data: bytes | str) -> str:
    return hashlib.sha256(data if isinstance(data, bytes) else data.encode('latin1')).hexdigest()


def b64u(n: int) -> str:
    return base64.urlsafe_b64encode(n.to_bytes((n.bit_length() + 7) // 8, 'big')).rstrip(b'=').decode()


class Issuer:
    """A throwaway issuer: three RSA keys in one JWKS (a past bug showed only with more than one)."""

    def __init__(self, work: Path):
        from cryptography.hazmat.primitives.asymmetric import rsa
        from cryptography.hazmat.primitives import serialization
        self.kids = ['rk1', 'rk2', 'rk3']
        self.keys = {kid: rsa.generate_private_key(public_exponent=65537, key_size=2048) for kid in self.kids}
        self.stranger = rsa.generate_private_key(public_exponent=65537, key_size=2048)
        self.pem = {kid: k.private_bytes(serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption()) for kid, k in self.keys.items()}
        self.stranger_pem = self.stranger.private_bytes(serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption())
        self.jwks = work / 'jwks.json'
        self.jwks.write_text(json.dumps({'keys': [{'kty': 'RSA', 'kid': kid, 'use': 'sig', 'alg': 'RS256', 'n': b64u(k.public_key().public_numbers().n),
                                                   'e': b64u(k.public_key().public_numbers().e)} for kid, k in self.keys.items()]}))
        self.n = 0

    def mint(self, aud: str, sub: str, tenant: str = 'tenant-r', kid: str | None = None, signer: str | None = None, ttl: int = 3600) -> str:
        """pad 300: as long as a real Gatekeeper token (header 96, payload about 700 characters)."""
        import jwt, secrets
        self.n += 1
        kid = kid or self.kids[1 + self.n % 2]     # mostly rk2 and rk3, rk1 when asked
        claims = {'iss': ISSUER, 'aud': aud, 'sub': sub, 'tenant_id': tenant, 'jti': 'jti-' + secrets.token_hex(6), 'exp': int(time.time()) + ttl,
                  'permissions': ''.join(secrets.choice('abcdefghijklmnopqrstuvwxyz:._') for _ in range(rig.REAL_SIZED_PAD))}
        key = self.stranger_pem if signer == 'stranger' else self.pem[kid]
        token = jwt.encode(claims, key, algorithm='RS256', headers={'kid': kid})
        ALL_TOKENS.append(token)
        return token


# ------------------------------------------------------------------------------------------------------------------------------ spec and bridge
def base_spec() -> dict:
    """The host's spec shape (2026-12-02): one backend standin, STRIP, three routes, pool.limiter."""
    return {
        'traffic_class': 'INGRESS',
        'pool': {'name': 'ingress-test', 'environment': 'TEST', 'listen_port': 8081, 'bind_address': '127.0.0.1', 'admin_addr': '127.0.0.1:15000',
                 'stats_addr': '127.0.0.1:15020', 'readiness_addr': '127.0.0.1:15021', 'readback_port': 8443,
                 'publisher_identity': 'spiffe://idp.test/gateway-control/publisher', 'tls_dir': 'tls', 'jwt_issuer': ISSUER, 'jwks_file': 'tls/jwks.json',
                 'notes': 'Rehearsal of attaching an application. Not a product value.',
                 'limiter': {'host': 'gateway-limiter.idp.test', 'port': 9445, 'tls_hostname': 'gateway-limiter.idp.test', 'timeout': '1s'}},
        'backends': [{'key': 'standin', 'backend_service_ref': 'service:idp-gateway/ingress-standin', 'hostname': 'standin.ingress.idp.test',
                      'audiences': [STANDIN_AUD], 'caller_token': 'STRIP', 'upstream_host': 'backend-bridge.idp.test', 'upstream_port': 9443,
                      'upstream_tls': 'VERIFY_REQUIRED', 'upstream_sni': 'standin.bridge.idp.test', 'route_timeout': '9s', 'max_request_body': '1m'}],
        'routes': [
            standin_route('gwi-standin-001', 'standin-echo', '/v1/echo', ['GET', 'HEAD']),
            standin_route('gwi-standin-002', 'standin-item', '/v1/items/{item_id}', ['GET']),
            standin_route('gwi-standin-003', 'standin-items', '/v1/items/', ['POST'])],
    }


def standin_route(intent, rid, path, methods) -> dict:
    return {'intent_id': intent, 'route_id': rid, 'backend': 'standin', 'logical_path': path, 'allowed_methods': methods,
            'api_asset_ref': 'apiasset:idp-gateway/ingress-standin/v1', 'authz_profile': 'public-oidc-jwt-v1', 'approval_ref': 'APPROVAL-PENDING-STANDIN',
            'expected_generation': 0, 'transport': 'HTTP', 'policy_bundle_ref': 'policy:ingress-standard-v1'}


MYSHOP_BACKEND = {'key': 'myshop', 'backend_service_ref': 'service:idp-gateway/myshop', 'hostname': 'myshop.ingress.idp.test', 'audiences': [MYSHOP_AUD],
                  'caller_token': 'PRESERVE', 'upstream_host': 'backend-bridge.idp.test', 'upstream_port': 9443, 'upstream_tls': 'VERIFY_REQUIRED',
                  'upstream_sni': 'myshop.bridge.idp.test', 'route_timeout': '9s', 'max_request_body': '16m'}


def spec_text(doc: dict) -> str:
    return json.dumps(doc, indent=2, ensure_ascii=False) + '\n'


def bridge_text(with_myshop: bool) -> str:
    backends = [{'key': 'standin', 'server_name': 'standin.bridge.idp.test', 'upstream': 'bridged-app:8000', 'host_header': 'standin.example', 'network': STANDIN_NET}]
    if with_myshop:
        backends.append({'key': 'myshop', 'server_name': 'myshop.bridge.idp.test', 'upstream': 'api:8000', 'host_header': MYSHOP_HOST_HEADER, 'network': MYSHOP_NET})
    return json.dumps({'listen_port': 9443, 'gateway_name': 'backend-bridge.idp.test', 'backends': backends}, indent=2) + '\n'


def mkroutes(openapi: Path, spec_in: Path, spec_out: Path, *selection, extra=()) -> tuple[subprocess.CompletedProcess, float]:
    started = time.monotonic()
    r = subprocess.run([sys.executable, str(MKROUTES), '--openapi', str(openapi), '--backend', 'myshop', '--spec', str(spec_in), '--out', str(spec_out), *selection, *extra],
                       capture_output=True, text=True)
    return r, time.monotonic() - started


# ------------------------------------------------------------------------------------------------------------------------------ http
class Front:
    """Calls through the pool's front (what a caller does). Every call under /myshop/ is counted: the recording is compared with it."""

    def __init__(self, port: int):
        self.port, self.myshop_calls, self.lock = port, 0, threading.Lock()

    def call(self, method: str, path: str, token: str | None = None, body: bytes | None = None, headers: dict | None = None, timeout: float = 70.0, conn=None):
        h = {'Host': 'api.rehearsal.example', **(headers or {})}
        if token:
            h['Authorization'] = 'Bearer ' + token
        if path.startswith('/myshop/'):
            with self.lock:
                self.myshop_calls += 1
        t = time.monotonic()
        own = conn is None
        c = conn or http.client.HTTPConnection('127.0.0.1', self.port, timeout=timeout)
        try:
            c.request(method, path, body=body, headers=h)
            r = c.getresponse()
            data = r.read()
            hd = {k.lower(): v for k, v in r.getheaders()}
            return {'status': r.status, 'headers': hd, 'body': data, 'seconds': time.monotonic() - t}
        except Exception as exc:  # noqa: BLE001
            return {'status': f'{type(exc).__name__}', 'headers': {}, 'body': b'', 'seconds': time.monotonic() - t}
        finally:
            if own:
                c.close()


class Records:
    """An application's record file: new lines since the last read."""

    def __init__(self, path: Path):
        self.path, self.offset = path, 0

    def read_new(self, wait: float = 0.0, want: int = 0) -> list[dict]:
        end = time.monotonic() + wait
        while True:
            data = self.path.read_bytes()
            lines = data[self.offset:].decode('utf-8', 'replace').splitlines()
            lines = [l for l in lines if l]
            if len(lines) >= want or time.monotonic() >= end:
                self.offset += sum(len(l.encode()) + 1 for l in lines)
                return [json.loads(l) for l in lines]
            time.sleep(0.05)

    def skip(self):
        self.offset = len(self.path.read_bytes())


class Prober(threading.Thread):
    def __init__(self, port: int, path: str, token: str):
        super().__init__(daemon=True)
        self.port, self.path, self.token, self.results, self.stop = port, path, token, [], threading.Event()

    def run(self):
        while not self.stop.is_set():
            t = time.time()
            try:
                c = http.client.HTTPConnection('127.0.0.1', self.port, timeout=5)
                c.request('GET', self.path, headers={'Authorization': 'Bearer ' + self.token, 'Host': 'api.rehearsal.example'})
                r = c.getresponse(); r.read(); c.close()
                self.results.append((t, r.status))
            except Exception as exc:  # noqa: BLE001
                self.results.append((t, type(exc).__name__))
            self.stop.wait(max(0, 0.25 - (time.time() - t)))

    def window(self, a: float, b: float) -> dict:
        got = [(t, s) for t, s in self.results if a <= t < b]
        return {'probes': len(got), 'answers': dict(Counter(str(s) for _, s in got)),
                'non-200 (seconds after the window start, answer)': [(round(t - a, 2), s) for t, s in got if s != 200][:12]}


# ------------------------------------------------------------------------------------------------------------------------------ the environment
class Env:
    def __init__(self, a):
        self.a = a
        self.work = a.work.resolve()
        shutil.rmtree(self.work, ignore_errors=True)
        self.work.mkdir(parents=True)
        self.apps = self.work / 'apps'
        self.apps.mkdir()
        self.host_ip = docker('network', 'inspect', 'bridge', '-f', '{{(index .IPAM.Config 0).Gateway}}').stdout.strip()
        with socket.socket(socket.AF_INET6, socket.SOCK_DGRAM) as s:
            s.bind(('::1', 0)); self.logd_port = s.getsockname()[1]
        self.otlp_port = rig.free_ports(1)[0]
        self.issuer = Issuer(self.work)
        self.p: ur.Pool | None = None
        self.bundle: Path | None = None
        self.logd: LogdProc | None = None
        self.prober: Prober | None = None
        self.front: Front | None = None
        self.bins: dict = {}
        self.keeper: KeeperSampler | None = None

    def sh_env(self):
        return {k: v for k, v in os.environ.items() if 'proxy' not in k.lower()}


def build_bundle(E: Env) -> Path:
    if E.a.bundle:
        return E.a.bundle.resolve()
    dist = E.work / 'console-dist'
    dist.mkdir()
    (dist / 'index.html').write_text('<html></html>\n')
    out = E.work / 'bundle'
    env = dict(E.sh_env(), CONSOLE_DIST=str(dist), BUNDLE_FROM_WORKTREE_PATHS=os.environ.get('REHEARSAL_WORKTREE_PATHS', 'deploy/install'), PATH=os.environ['PATH'] + ':/usr/local/go/bin')
    sh(['bash', str(ROOT / 'deploy/install/make-bundle.sh'), str(out), 'HEAD'], env=env)
    return out


def write_site(E: Env):
    p = E.p
    p.site.write_text(f"""ROOT={p.root}
RUN_USER={ur.USER}
POOL_NAME={p.pool_name}
KIND=ingress
INGRESS_SPEC={E.work / 'ingress-spec.json'}
BRIDGE_SPEC={E.work / 'ingress-bridge.json'}
LIMITS_FILE={E.work / 'ingress-limits.json'}
LIMITER_ADMIN_PORT={p.ports['limiter_admin']}
CALLERS_LISTEN=127.0.0.1:{p.ports['callers']}
READBACK_PORT={p.ports['readback']}
STAGING_PORT={p.ports['staging']}
KEEPER_METRICS_LISTEN=127.0.0.1:{p.ports['metrics']}
JWKS_URL=
EXTRA_COMPOSE=
GATEWAY_IMAGE={ur.GATEWAY_IMAGE}
EGRESS_IMAGE={ur.EGRESS_IMAGE}
LOGD_ADDR=127.0.0.1:{E.logd_port}
LOG_POOL=ingress
OTLP_ADDR={E.host_ip}:{E.otlp_port}
OTLP_STDOUT=local
""")


def run_install(E: Env, step: str, *extra, check_exit=True):
    """One install.sh step, timed. After `layout` the syslog address is pointed at [::1] (the only difference from README)."""
    t = time.monotonic()
    r = E.p.install(E.bundle, step, *extra, check=False)
    took = time.monotonic() - t
    if step == 'layout':
        E.p.fix_logd_address(E.logd_port)
    if check_exit and r.returncode:
        raise RuntimeError(f'install.sh {step} exit {r.returncode}\n{r.stdout[-2000:]}\n{r.stderr[-2000:]}')
    return {'step': step, 'exit': r.returncode, 'seconds': round(took, 2), 'stdout': r.stdout, 'stderr': r.stderr}


def keeper_lines(p: ur.Pool) -> list[dict]:
    f = p.work / f'{p.name}.keeper.log'
    if not f.exists():
        return []
    out = []
    for l in f.read_text(errors='replace').splitlines():
        if l.startswith('{'):
            try:
                out.append(json.loads(l))
            except ValueError:
                pass
    return out


def keeper_state(line: dict) -> str:
    return str(line.get('condition') or line.get('Condition') or (line.get('reconcile') or {}).get('outcome') or '')


def wait_in_sync(E: Env, cycles: int = 3, timeout: float = 90.0) -> dict:
    """At least `cycles` keeper looks after now, the pool whole and the last reconcile IN_SYNC at every one (from the keeper's /metrics)."""
    t0 = time.time()
    while time.time() - t0 < timeout:
        rep = E.keeper.report(t0, time.time() + 1)
        if rep.get('samples', 0) >= cycles + 1:
            ok = not (rep['looks where a step failed'] or rep['samples where the pool was not whole'] or rep['samples where the last reconcile was not IN_SYNC'])
            return {**rep, 'all IN_SYNC and whole': ok, 'all IN_SYNC': ok}
        time.sleep(1)
    return {**E.keeper.report(t0, time.time() + 1), 'all IN_SYNC': False, 'timeout': True}


class KeeperSampler(threading.Thread):
    """The keeper's own /metrics every 5 s: its looks (every 5 s), its reconciles (every 60 s), the pool condition and the last reconcile outcome."""

    def __init__(self, port: int):
        super().__init__(daemon=True)
        self.port, self.stop, self.samples, self.first_dump = port, threading.Event(), [], None

    def run(self):
        while not self.stop.is_set():
            try:
                c = http.client.HTTPConnection('127.0.0.1', self.port, timeout=3)
                c.request('GET', '/metrics')
                text = c.getresponse().read().decode()
                c.close()
                m = {}
                for line in text.splitlines():
                    if line and not line.startswith('#'):
                        name, _, val = line.rpartition(' ')
                        m[name] = float(val)
                if self.first_dump is None:
                    self.first_dump = sorted(k for k in m if 'reconcile' in k or 'look' in k)
                self.samples.append((time.time(), m))
            except (OSError, ValueError):
                pass
            self.stop.wait(5)

    def report(self, a: float, b: float) -> dict:
        got = [(t, m) for t, m in self.samples if a <= t < b]
        if not got:
            return {'samples': 0}
        looks = [m.get('idp_gateway_keeper_looks_total', 0) for _, m in got]
        sync = [m.get('idp_gateway_pool_reconcile_outcome{outcome="IN_SYNC"}') for _, m in got]
        rec_total = [v for _, m in got for k, v in m.items() if k.startswith('idp_gateway_keeper_reconciles_total') or k == 'idp_gateway_pool_reconciles_total']
        return {'samples': len(got), 'seconds': round(got[-1][0] - got[0][0]), 'looks counted (first -> last)': [looks[0], looks[-1]],
                'looks where a step failed': sum(1 for _, m in got if m.get('idp_gateway_keeper_last_look_failed')),
                'samples where the pool was not whole': sum(1 for _, m in got if not m.get('idp_gateway_pool_condition{condition="whole"}')),
                'samples where the last reconcile was not IN_SYNC': sum(1 for v in sync if not v), 'reconciles (counter, first -> last)': [rec_total[0], rec_total[-1]] if rec_total else None}


def gateway_name(E: Env) -> str:
    return f'{E.p.pool_name}-agentgateway-1'


def mem(name: str) -> str:
    r = docker('stats', '--no-stream', '--format', '{{.MemUsage}}', name, check=False)
    return r.stdout.strip().split(' / ')[0]


def read_back_dump(E: Env) -> tuple[bytes | None, float]:
    p = E.p
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    ctx.minimum_version = ssl.TLSVersion.TLSv1_2
    ctx.load_verify_locations(str(p.root / 'pki/ca.crt'))
    ctx.load_cert_chain(str(p.root / 'pki/publisher.crt'), str(p.root / 'pki/publisher.key'))
    t = time.monotonic()
    try:
        sock = socket.create_connection(('127.0.0.1', p.ports['readback']), 10)
        c = http.client.HTTPSConnection(READBACK_NAME, p.ports['readback'], timeout=30, context=ctx)
        c.sock = ctx.wrap_socket(sock, server_hostname=READBACK_NAME)
        c.request('GET', '/config_dump', headers={'Host': READBACK_NAME})
        r = c.getresponse()
        data = r.read()
        c.close()
        return (data if r.status == 200 else None), time.monotonic() - t
    except (OSError, ssl.SSLError):
        return None, time.monotonic() - t


def digest_of(E: Env, dump: bytes) -> str:
    r = subprocess.run([str(E.bins['digestcli'])], input=dump, capture_output=True)
    return r.stdout.decode().strip() or f'ERR {r.stderr.decode()[-200:]}'


def start_apps(E: Env, table: Path):
    """Both stand-ins, each in a docker network of its own; only the bridge is later attached to them."""
    for net in (STANDIN_NET, MYSHOP_NET):
        docker('network', 'create', net, check=False)
    docker('rm', '-f', STANDIN_CT, MYSHOP_CT, check=False)
    uid = f'{os.getuid()}:{os.getgid()}'
    shutil.copy(ROOT / 'tests/integration/ingress/standin.py', E.apps / 'standin.py')
    shutil.copy(ROOT / 'tests/integration/ingress/myshop_standin.py', E.apps / 'myshop_standin.py')
    shutil.copy(E.issuer.jwks, E.apps / 'jwks.json')
    shutil.copy(table, E.apps / 'routes.json')
    docker('run', '-d', '--name', STANDIN_CT, '--network', STANDIN_NET, '--network-alias', 'bridged-app', '-u', uid, '-v', f'{E.apps}:/apps',
           ur.TOOLS_IMAGE, 'python', '/apps/standin.py', '--plain', '--port', '8000', '--records', '/apps/standin-records.jsonl')
    docker('run', '-d', '--name', MYSHOP_CT, '--network', MYSHOP_NET, '--network-alias', 'api', '-u', uid, '-v', f'{E.apps}:/apps',
           ur.TOOLS_IMAGE, 'python', '/apps/myshop_standin.py', '--port', '8000', '--records', '/apps/myshop-records.jsonl', '--jwks', '/apps/jwks.json',
           '--issuer', ISSUER, '--audience', MYSHOP_AUD, '--routes', '/apps/routes.json', '--large-path', LARGE_PATH, '--cookie-path', COOKIE_PATH, '--slow-path', SLOW_PATH)
    time.sleep(1.5)


def container_ip(name: str, net: str) -> str:
    return docker('inspect', '-f', '{{(index .NetworkSettings.Networks "' + net + '").IPAddress}}', name).stdout.strip()


# ------------------------------------------------------------------------------------------------------------------------------ the route table of the application
def route_table(openapi: dict) -> list[dict]:
    out = []
    for path, item in openapi['paths'].items():
        methods = [k for k in item if k.lower() in ('get', 'put', 'post', 'delete', 'options', 'head', 'patch', 'trace')]
        out.append({'template': path, 'methods': methods})
    return out


def shape(path: str) -> str:
    return re.sub(r'\{[^{}]*\}', '{}', path)


def param_value(name: str, n: int) -> str:
    return '42' if name.endswith('id') else f'rehearsal-{n}'


def plan_requests(openapi: dict, spec: dict) -> list[dict]:
    """One request per operation of the generated routes (path parameters filled, a JSON body where the operation has one)."""
    by_shape = {shape(p): p for p in openapi['paths']}
    plan = []
    for route in spec['routes']:
        if route['backend'] != 'myshop':
            continue
        original = by_shape[shape(route['logical_path'])]
        for method in route['allowed_methods']:
            op = openapi['paths'][original][method.lower()]
            n = len(plan)
            path = re.sub(r'\{([^{}]+)\}', lambda m: param_value(m.group(1), n), route['logical_path'])
            body, ctype = None, None
            content = ((op.get('requestBody') or {}).get('content') or {})
            if content:
                ctype = 'application/json' if 'application/json' in content else next(iter(content))
                body = (json.dumps({'rehearsal': True, 'n': n, 'note': '中文 note', 'path': route['logical_path']}, ensure_ascii=False).encode()
                        if ctype == 'application/json' else bytes((i * 7 + n) % 256 for i in range(96)))
            plan.append({'method': method, 'path': path, 'logical_path': route['logical_path'], 'body': body, 'ctype': ctype})
    return plan


# ------------------------------------------------------------------------------------------------------------------------------ phases
def compile_numbers(E: Env, openapi_path: Path):
    """Offline: the routes for two selections compiled the way `install.sh config` does (no native validation), plus the native-validation attempt."""
    p = E.p
    pool_spec = p.root / 'control/ingress-spec.json'
    base = json.loads(pool_spec.read_text())
    base['backends'].append({**MYSHOP_BACKEND, 'route_timeout': E.a.route_timeout})
    base['routes'].append({**standin_route('gwi-myshop-placeholder', 'myshop-placeholder', '/zz', ['GET']), 'backend': 'myshop'})
    seed = E.work / 'seed-spec.json'
    seed.write_text(spec_text(base))
    out = {}
    for label, selection, extra in (('a: business API only', SELECT_A, []), ('b: everything the tool can express', [], ['--skip-inexpressible'])):
        spec_path = E.work / f'spec-{label[0]}.json'
        report = E.work / f'report-{label[0]}.json'
        r, took = mkroutes(openapi_path, seed, spec_path, *selection, extra=['--report', str(report), *extra])
        entry = {'mkroutes exit': r.returncode, 'mkroutes seconds': round(took, 3), 'mkroutes summary': r.stderr.strip().splitlines()[0] if r.stderr.strip() else ''}
        spec = json.loads(spec_path.read_text())
        mine = [x for x in spec['routes'] if x['backend'] == 'myshop']
        entry['paths (routes in the spec)'] = len(mine)
        entry['operations (methods)'] = sum(len(x['allowed_methods']) for x in mine)
        bridge = E.work / 'bridge-with.json'
        bridge.write_text(bridge_text(True))
        c = subprocess.run([sys.executable, str(E.bundle / 'install/ingresscheck.py'), str(spec_path), str(bridge)], capture_output=True, text=True)
        entry['ingresscheck exit'] = c.returncode
        gw, pol = E.work / f'gateway-{label[0]}.yaml', E.work / f'policy-{label[0]}.json'
        t = time.monotonic()
        cc = subprocess.run([str(p.root / 'bin/gateway-control'), 'compile', '--spec', str(spec_path), '--output-gateway', str(gw), '--output-policy', str(pol)],
                            capture_output=True, text=True)
        entry['compile seconds'] = round(time.monotonic() - t, 3)
        line = json.loads(cc.stdout.strip().splitlines()[-1]) if cc.stdout.strip() else {}
        entry['compile outcome'] = line.get('outcome')
        entry['emitted routes (one per method)'] = line.get('routes')
        entry['snapshot bytes'] = gw.stat().st_size if gw.exists() else None
        entry['policy bytes'] = pol.stat().st_size if pol.exists() else None
        if label.startswith('a'):
            t = time.monotonic()
            nv = subprocess.run([str(p.root / 'bin/gateway-control'), 'compile', '--spec', str(spec_path), '--output-gateway', str(E.work / 'nv.yaml'),
                                 '--output-policy', str(E.work / 'nv.json'), '--agentgateway', str(Path.home() / '.local/opt/agentgateway/1.7.0/agentgateway'),
                                 '--lock-file', str(ROOT / 'deploy/agentgateway/agentgateway.lock.json')], capture_output=True, text=True, env=E.sh_env())
            entry['native validation (compile --agentgateway)'] = {'exit': nv.returncode, 'seconds': round(time.monotonic() - t, 1), 'output': nv.stdout.strip()[:300]}
        out[label] = entry
        check(f'compile {label}: COMPILED and ingresscheck passes', entry['compile outcome'] == 'COMPILED' and entry['ingresscheck exit'] == 0, entry)
    say('compile (offline, from the pool\'s own copy of the spec, bundle gateway-control)', out)
    return E.work / 'spec-a.json'


def add_backend(E: Env, spec_a: Path) -> dict:
    p = E.p
    before_ids, before_releases = p.containers(), releases(p)
    before_mem = mem(gateway_name(E))
    t0 = time.time()
    p.stop_keeper()
    shutil.copy(spec_a, E.work / 'ingress-spec.json')
    (E.work / 'ingress-bridge.json').write_text(bridge_text(True))
    steps = [run_install(E, 'layout'), run_install(E, 'config'), run_install(E, 'start')]
    p.start_keeper(E.work / 'units')
    t1 = time.time()
    time.sleep(6)
    after = p.containers()
    publish_line = next((l for l in steps[2]['stdout'].splitlines() if '"outcome"' in l), '')
    rel = releases(p)
    out = {'steps (seconds)': {s['step']: s['seconds'] for s in steps}, 'total seconds, keeper stop to keeper start': round(t1 - t0, 1),
           'containers': containers_changed(before_ids, after), 'releases before': before_releases, 'releases after': rel,
           'publish line': publish_line.strip()[:400], 'start output (publish report, trimmed)': steps[2]['stdout'].strip()[-1800:], 'config line': next((l for l in steps[1]['stdout'].splitlines() if 'COMPILED' in l), '').strip()[:300],
           'gateway memory before': before_mem, 'gateway memory right after': mem(gateway_name(E))}
    out['window'] = (t0, t1 + 6)
    return out


def front_checks(E: Env, plan: list[dict], myshop: Records) -> dict:
    """Through the front at /myshop/...: every operation once, with its method; then the refusals; the backend's own record is the witness."""
    F = E.front
    res = {'requests': len(plan), 'failures': []}
    ok = 0
    for i, req in enumerate(plan):
        sub, tenant = f'caller-{i}', f'tenant-{i % 3}'
        token = E.issuer.mint(MYSHOP_AUD, sub, tenant)
        query = f'rehearsal={i}&tag=a%20b'
        headers = {'Content-Type': req['ctype']} if req['ctype'] else {}
        r = F.call(req['method'], f"/myshop{req['path']}?{query}", token, req['body'], headers)
        recs = myshop.read_new(wait=0.3, want=1)
        why = []
        if r['status'] != 200:
            why.append(f"status {r['status']}")
        if len(recs) != 1:
            why.append(f'{len(recs)} backend records')
        else:
            rec, h = recs[0], recs[0]['headers']
            expect = {'path+query': (rec['path'], f"{req['path']}?{query}"), 'authorization (sha256 of the bytes sent)': (h.get('authorization'), 'sha256:' + sha(f'Bearer {token}')),
                      'Host the bridge sets': (rec['host'], MYSHOP_HOST_HEADER), 'x-idp-verified-subject': (h.get('x-idp-verified-subject'), sub),
                      'x-idp-verified-tenant': (h.get('x-idp-verified-tenant'), tenant), 'method': (rec['method'], req['method']),
                      'body bytes': ((rec['body_len'], rec['body_sha256']), (len(req['body'] or b''), sha(req['body'] or b''))), 'token verified by the backend': (rec['token'], 'ok')}
            for k, (got, want) in expect.items():
                if got != want:
                    why.append(f'{k}: {got!r} != {want!r}')
        if why:
            res['failures'].append({'op': f"{req['method']} {req['path']}", 'why': why})
        else:
            ok += 1
        time.sleep(0.03)
    res['all as expected'] = ok
    check(f'myshop: all {len(plan)} operations through the front: 200, same token bytes, path with query, Host, identity headers, body', ok == len(plan), res['failures'][:5])
    # refusals
    ref = {}
    admin = next(p for p in E.openapi['paths'] if '/admin' in p and 'get' in E.openapi['paths'][p] and '{' not in p)
    only_get = next(x for x in plan if x['method'] == 'GET' and not any(y['path'] == x['path'] and y['method'] != 'GET' for y in plan))
    slash = next(x['path'] for x in plan if x['path'].endswith('/') and x['method'] == 'GET')
    token = E.issuer.mint(MYSHOP_AUD, 'neg-caller')
    cases = {
        'no token': ('GET', f'/myshop{PLAIN_GET}', None, 401),
        'token with the stand-in audience': ('GET', f'/myshop{PLAIN_GET}', E.issuer.mint(STANDIN_AUD, 'neg-caller'), 401),
        'token signed by another key': ('GET', f'/myshop{PLAIN_GET}', E.issuer.mint(MYSHOP_AUD, 'neg-caller', signer='stranger'), 401),
        'token of key rk1 (the first of three)': ('GET', f'/myshop{PLAIN_GET}', E.issuer.mint(MYSHOP_AUD, 'neg-caller', kid='rk1'), 200),
        f'admin path (GET {admin})': ('GET', f'/myshop{re.sub(r"{[^}]*}", "1", admin)}', token, 404),
        'POST /auth/login': ('POST', '/myshop/auth/login', token, 404),
        'GET /health': ('GET', '/myshop/health', token, 404),
        'GET /myshop/ (root)': ('GET', '/myshop/', token, 404),
        f'unregistered method (DELETE {only_get["path"]}, registered GET only)': ('DELETE', f'/myshop{only_get["path"]}', token, 404),
        f'slash-less form of a slash-terminated path (GET /myshop{slash.rstrip("/")})': ('GET', f'/myshop{slash.rstrip("/")}', token, 404),
    }
    for name, (method, path, tok, want) in cases.items():
        r = F.call(method, path, tok)
        recs = myshop.read_new(wait=0.3)
        ref[name] = {'status': r['status'], 'backend records': len(recs), 'body': r['body'][:100].decode('utf-8', 'replace')}
        if want == 200:
            check(f'myshop: {name} is accepted (200, reaches the backend once)', r['status'] == 200 and len(recs) == 1, ref[name])
        else:
            check(f'myshop: {name} -> {want} and the backend received nothing', r['status'] == want and not recs, ref[name])
        time.sleep(0.03)
    res['refusals'] = ref
    return res


def special_paths(E: Env, myshop: Records) -> dict:
    F, out = E.front, {}
    token = E.issuer.mint(MYSHOP_AUD, 'special-caller')
    r = F.call('GET', f'/myshop{LARGE_PATH}', token)
    recs = myshop.read_new(wait=0.5, want=1)
    want = r['headers'].get('x-body-sha256')
    out['large body'] = {'status': r['status'], 'bytes': len(r['body']), f'{BIG}': round(len(r['body']) / 1048576, 2), 'seconds': round(r['seconds'], 3), 'sha256 equals the stand-in\'s': sha(r['body']) == want}
    check('large response (several MiB) reaches the caller whole and byte-identical', r['status'] == 200 and sha(r['body']) == want and len(r['body']) >= 3 << 20, out['large body'])
    time.sleep(0.2)
    r = F.call('GET', f'/myshop{COOKIE_PATH}', token)
    myshop.read_new(wait=0.5, want=1)
    out['Set-Cookie and Location from the application'] = {'status': r['status'], 'set-cookie reaches the caller': 'set-cookie' in r['headers'], 'location reaches the caller': 'location' in r['headers'],
                                                           'headers the caller got': sorted(r['headers'])}
    check('Set-Cookie and Location from the application are removed by the gateway (responseHeaderModifier)', r['status'] == 200 and 'set-cookie' not in r['headers'] and 'location' not in r['headers'], out)
    return out


def slow_backend(E: Env, myshop: Records) -> dict:
    """Responses after 5 s, 12 s and 35 s (the application sleeps; its route_timeout comes from --route-timeout)."""
    out, threads = {}, []

    def one(name, delay):
        token = E.issuer.mint(MYSHOP_AUD, f'slow-{delay}')
        t0 = time.monotonic()
        r = E.front.call('GET', f'/myshop{SLOW_PATH}?delay={delay}', token, timeout=90)
        out[name] = {'status': r['status'], 'seconds until the caller had an answer': round(time.monotonic() - t0, 1), 'body': r['body'][:120].decode('utf-8', 'replace')}
    for name, delay in (('5 s', 5), ('12 s', 12), ('35 s', 35)):
        th = threading.Thread(target=one, args=(name, delay), daemon=True)
        th.start()
        threads.append(th)
    myshop.read_new(wait=5, want=3)          # all three requests have arrived at the application (it writes the line first)
    return {'threads': threads, 'out': out}


# ------------------------------------------------------------------------------------------------------------------------------ the scan
def corpus_files(E: Env) -> list[Path]:
    files = []
    for base in (E.p.root, E.work / 'host/ops/logs'):
        for f in base.rglob('*'):
            if f.is_file() and not f.is_symlink():
                try:
                    if f.stat().st_size < 400 << 20:
                        files.append(f)
                except OSError:
                    pass
    files += [f for f in E.work.glob('*.log') if f.is_file()] + [f for f in E.work.glob('logd-*.stderr')]
    return files


def scan_for_tokens(E: Env) -> dict:
    """No complete signed token anywhere: not in the pool's files, logd's files, the keeper's log, or any container's log. The signature segment is the proof."""
    sigs = {t.rsplit('.', 1)[1]: t for t in ALL_TOKENS}
    hits, scanned = [], 0
    corpora: list[tuple[str, bytes]] = []
    for f in corpus_files(E):
        try:
            corpora.append((str(f), f.read_bytes()))
            scanned += 1
        except OSError:
            pass
    names = docker('ps', '-a', '--format', '{{.Names}}').stdout.split()
    for name in names:
        if name.startswith(PROJECT):
            r = subprocess.run(['docker', 'logs', name], capture_output=True)
            corpora.append((f'docker logs {name}', r.stdout + r.stderr))
    for label, data in corpora:
        if b'eyJ' not in data:
            continue
        for sig, tok in sigs.items():
            if sig.encode() in data:
                hits.append((label, tok[:12] + '…' + sig[-6:]))
    return {'files scanned': scanned, 'container logs scanned': sum(1 for l, _ in corpora if l.startswith('docker logs')), 'tokens minted': len(ALL_TOKENS),
            'signature segments found anywhere': len(hits), 'where (first 5)': hits[:5]}


def recording_check(E: Env, expected_calls: int, window: tuple[float, float]) -> dict:
    day, bodies = E.logd.files('ingress')
    entries = [e for e in day if e.get('source') == 'agentgateway' and e.get('path') != '/v1/echo' and 'req_id' in e]
    by_id = Counter(b.get('req_id') for b in bodies)
    mine_ids = [e['req_id'] for e in entries]
    lines_for_mine = [by_id.get(i, 0) for i in mine_ids]
    out = {'myshop requests sent through the front': expected_calls, 'request lines in the day files (path /v1/echo excluded)': len(entries),
           'distinct req_id': len(set(mine_ids)), 'bodies lines per request (counts)': dict(Counter(lines_for_mine)),
           'statuses in the day lines': dict(Counter(str(e.get('status')) for e in entries))}
    ids = set(mine_ids)
    mine = [b for b in bodies if b.get('req_id') in ids]

    def masked_auth(b):
        return [m.get('value', '') for m in (b.get('req') or {}).get('masked') or [] if m.get('name') == 'authorization']
    out['bodies lines whose Authorization is shown masked (header and payload, signature replaced by ****)'] = sum(1 for b in mine if masked_auth(b) and masked_auth(b)[0].endswith('.****'))
    out['bodies lines with an Authorization among the plain headers'] = sum(1 for b in mine if 'authorization' in ((b.get('req') or {}).get('headers') or {}))
    out['bodies lines of requests that sent no token'] = sum(1 for b in mine if not masked_auth(b))
    out['status of the day lines of the requests that timed out in the front (no status)'] = sum(1 for e in entries if e.get('status') is None)
    return out


# ------------------------------------------------------------------------------------------------------------------------------ the run
def run(E: Env) -> None:
    openapi_path = E.a.openapi.resolve()
    E.openapi = json.loads(openapi_path.read_text())
    (E.work / 'ingress-limits.json').write_text((ROOT / 'deploy/install/limits.example.json').read_text())
    (E.work / 'ingress-spec.json').write_text(spec_text(base_spec()))
    (E.work / 'ingress-bridge.json').write_text(bridge_text(False))
    original_spec = (E.work / 'ingress-spec.json').read_bytes()
    original_bridge = (E.work / 'ingress-bridge.json').read_bytes()
    E.bundle = build_bundle(E)
    say('bundle', {'path': str(E.bundle), 'source': (E.bundle / 'SOURCE').read_text().strip()[:200]})
    E.bins = rig.build(E.work)
    table = E.work / 'myshop-routes.json'
    table.write_text(json.dumps(route_table(E.openapi)))
    start_apps(E, table)

    # ---- 1. the pool as the host's is
    p = E.p = ur.Pool(E.work, 'ingress', 'ingress')
    p.pool_name = PROJECT
    E.front = Front(p.ports['callers'])
    write_site(E)
    run_install(E, 'layout')
    shutil.copy(E.issuer.jwks, p.root / 'pool/tls/jwks.json')
    E.tokens = E.work / 'otlp-tokens'
    E.tokens.write_text(f"ingress {(p.root / 'secrets/otlp-token').read_text().strip()}\n")
    E.tokens.chmod(0o600)
    E.logd = LogdProc(E.work, E.bundle / 'ops/bin/gateway-logd', E.logd_port, 'ingress', 'rehearsal',
                      extra=['--otlp-listen', f'{E.host_ip}:{E.otlp_port}', '--otlp-tokens-file', str(E.tokens)])
    t = time.monotonic()
    run_install(E, 'config')
    r = run_install(E, 'start')
    say('pool install: config + start', {'start seconds': r['seconds'], 'start output tail': r['stdout'].strip().splitlines()[-4:]})
    run_install(E, 'units', str(E.work / 'units'))
    p.start_keeper(E.work / 'units')
    keeper_cmd = re.search(r'^ExecStart=(.*?)(?=^[A-Z]\w+=|\Z)', (E.work / 'units' / f'{PROJECT}-keep.service').read_text(), re.S | re.M).group(1)
    time.sleep(5)
    standin_token = E.issuer.mint(STANDIN_AUD, 'prober', kid='rk1', ttl=7200)
    st = E.front.call('GET', '/standin/v1/echo', standin_token)
    check('the pool serves the standin route (200)', st['status'] == 200, st['status'])
    jwks_keys = len(json.loads(E.issuer.jwks.read_text())['keys'])
    say('starting point', {'jwks keys': jwks_keys, 'releases': releases(p), 'gateway memory': mem(gateway_name(E)), 'keeper': keeper_lines(p)[-1:] and keeper_state(keeper_lines(p)[-1]),
                           'containers': sorted(p.containers()), 'keeper command (from the generated unit)': ' '.join(keeper_cmd.split())[:500]})
    mem_start = mem(gateway_name(E))
    E.keeper = KeeperSampler(p.ports['metrics'])
    E.keeper.start()
    E.prober = Prober(p.ports['callers'], '/standin/v1/echo', standin_token)
    E.prober.start()
    time.sleep(3)

    # ---- 2. offline numbers for the two selections
    spec_a = compile_numbers(E, openapi_path)
    spec = json.loads(spec_a.read_text())
    plan = plan_requests(E.openapi, spec)
    assert len(plan) == 158, f'the business selection should be 158 operations, got {len(plan)} (is this the myshop document?)'

    # ---- 3. the add
    add = add_backend(E, spec_a)
    t_add = add.pop('window')
    say('add myshop (README "加后端" path)', add)
    rel = releases(p)
    check('add: the publish outcome is ACTIVE', '"outcome":"ACTIVE"' in add['publish line'].replace(' ', ''), add['publish line'])
    check('add: the new release is ACTIVE in the history', rel[-1][1] == 'ACTIVE', rel)
    E.prober_window_add = E.prober.window(t_add[0], t_add[1])
    say('add: what the standin prober saw (keeper stop to 6 s after the keeper start)', E.prober_window_add)
    sync = wait_in_sync(E, 3)
    say('keeper after the add (its /metrics every 5 s: looks every 5 s; the reconcile runs at its start and every 60 s)', sync)
    check('keeper: at least three looks after the publish, the pool whole and the last reconcile IN_SYNC at each', sync.get('all IN_SYNC') and sync['samples'] >= 4, sync)
    dump, took = read_back_dump(E)
    check('config_dump readable through the read-back port', dump is not None, took)
    digests = []
    reads = []
    for _ in range(10):
        d, tk = read_back_dump(E)
        reads.append(tk)
        digests.append(digest_of(E, d) if d else 'unreadable')
    say('config_dump and the publisher digest', {'bytes': len(dump or b''), 'read seconds (10 reads): median / max': [round(statistics.median(reads), 3), round(max(reads), 3)],
                                                'distinct digests over 10 reads': len(set(digests)), 'digest': digests[0]})
    check('the publisher digest is the same over 10 repeated reads', len(set(digests)) == 1 and not digests[0].startswith(('ERR', 'unreadable')), digests)
    mem_added = mem(gateway_name(E))

    # ---- 4. through the front
    myshop = Records(E.apps / 'myshop-records.jsonl')
    myshop.skip()
    t_front = time.time()
    calls_before = E.front.myshop_calls
    slow = slow_backend(E, myshop)
    limiter_mark = len(limiter_log(E))
    fc = front_checks(E, plan, myshop)
    say('through the front: every operation and the refusals', fc)
    say('special paths', special_paths(E, myshop))

    # ---- 5. limiter
    rows = limiter_log(E)[limiter_mark:]
    decisions = [x for x in rows if x.get('msg') in ('ingress limit', 'ingress limit refused')]
    myshop_dec = [x for x in decisions if x.get('backend') == 'myshop']
    say('limiter decisions during the through-the-front checks (the standin prober adds its own)', {'decisions': len(decisions), 'naming backend myshop': len(myshop_dec),
                                                                                                    'naming another backend': dict(Counter(x.get('backend') for x in decisions if x.get('backend') != 'myshop')),
                                                                                                    'myshop results': dict(Counter(str(x.get('result') or x.get('status')) for x in myshop_dec))})
    check('limiter: every decision for the myshop requests names backend myshop', len(myshop_dec) >= len(plan) and not [x for x in decisions if x.get('backend') not in ('myshop', 'standin')], len(myshop_dec))
    burst_token = E.issuer.mint(MYSHOP_AUD, 'burst-caller', kid='rk3')
    myshop.read_new()
    statuses, retry = [], None
    t = time.monotonic()
    for _ in range(60):
        r = E.front.call('GET', f'/myshop{PLAIN_GET}', burst_token)
        statuses.append(r['status'])
        retry = retry or r['headers'].get('retry-after') if r['status'] == 429 else retry
        sample429 = r if r['status'] == 429 else None
    took = time.monotonic() - t
    got = myshop.read_new(wait=0.5)
    other = E.front.call('GET', f'/myshop{PLAIN_GET}', E.issuer.mint(MYSHOP_AUD, 'someone-else'))
    c = Counter(statuses)
    say('limiter burst: 60 requests, one caller, no pause', {'answers': dict(c), 'seconds': round(took, 2), 'Retry-After on a 429': retry, 'a 429 body': sample429['body'][:160].decode() if sample429 else None,
                                                             'backend records': len(got), 'another caller right after': other['status']})
    check('limiter: the burst gets 429 once the per-caller burst of 20 is spent, and the backend saw only the 200s', c[429] > 0 and 18 <= c[200] <= 40 and len(got) == c[200], dict(c))
    check('limiter: another caller is not affected', other['status'] == 200, other['status'])
    myshop.read_new()

    # ---- 6. overhead
    say('overhead (p50 / p99 over 200 sequential GETs, persistent connection, 12 ms apart so the limiter\'s 100/s per backend is not reached)', overhead(E))

    # ---- 7. slow backend: wait for the two
    for th in slow['threads']:
        th.join(timeout=100)
    # The same formulas as the generators (ADR-0034): front_wait in deploy/install/install/mkfront.py (max(10, route_timeout + 1)),
    # bridge_wait in deploy/install/install/mkbridge.py (max(15, route_timeout + 6)).
    rt_seconds = int(E.a.route_timeout[:-1])
    say(f"slow backend: the caller's view (route_timeout of myshop is {E.a.route_timeout}; front waits {max(10, rt_seconds + 1)} s; bridge waits {max(15, rt_seconds + 6)} s)", slow['out'])
    myshop.read_new()
    time.sleep(6)

    # ---- 8. recording and the scan
    rc = recording_check(E, E.front.myshop_calls - calls_before, (t_front, time.time()))
    say('recording: myshop requests against the day lines and the bodies file', rc)
    check('recording: one request line and exactly one bodies line per myshop request', rc['request lines in the day files (path /v1/echo excluded)'] == rc['myshop requests sent through the front'] and
          rc['bodies lines per request (counts)'] in ({1: rc['myshop requests sent through the front']},), rc)
    sc = scan_for_tokens(E)
    say('no complete signed token anywhere', sc)
    check('no token signature anywhere in the pool\'s files, logd\'s files, the keeper log, container logs', sc['signature segments found anywhere'] == 0, sc)

    # ---- 9. kill the gateway container
    say('keeper from the add to just before the kill', E.keeper.report(t_add[1], time.time()))
    check('keeper: IN_SYNC and whole at every sample from the add to the kill', not (E.keeper.report(t_add[1], time.time()).get('samples where the last reconcile was not IN_SYNC')), E.keeper.report(t_add[1], time.time()))
    say('gateway memory (start / after the add / after the traffic)', [mem_start, mem_added, mem(gateway_name(E))])
    tok = E.issuer.mint(MYSHOP_AUD, 'killer')
    ids0 = p.containers()
    t0 = time.time()
    docker('kill', gateway_name(E))
    answers, back, back_standin = [], None, None
    while time.time() - t0 < 150:
        r = E.front.call('GET', f'/myshop{PLAIN_GET}', tok, timeout=5)
        answers.append((round(time.time() - t0, 1), r['status']))
        if r['status'] == 200 and len(answers) > 2 and answers[-2][1] == 200 or (r['status'] == 200 and time.time() - t0 > 3 and back is None):
            back = back or round(time.time() - t0, 1)
            break
        time.sleep(0.25)
    sync2 = wait_in_sync(E, 2)
    sync2['keeper first_dump (metric names)'] = E.keeper.first_dump
    dump2, _ = read_back_dump(E)
    say('kill the gateway container (keeper running)', {'seconds until /myshop answers 200 again': back, 'first answers (s, status)': answers[:3], 'distinct statuses meanwhile': dict(Counter(str(s) for _, s in answers)),
                                                       'containers recreated': containers_changed(ids0, p.containers()), 'config_dump bytes after': len(dump2 or b''),
                                                       'digest equals the one before the kill': (digest_of(E, dump2) == digests[0]) if dump2 else None, 'keeper after': sync2,
                                                       'gateway memory after': mem(gateway_name(E))})
    check('after the kill the keeper has the gateway serving myshop (200) again with the big config', back is not None and (dump2 is not None) and len(dump2) > 400000, back)

    # ---- 10. rollback to the release before the add
    to = add['releases before'][-1][0]
    p.stop_keeper()
    t_rb = time.time()
    rb = rollback(E, to)
    time.sleep(1)
    after_rb = {'myshop route': E.front.call('GET', f'/myshop{PLAIN_GET}', tok)['status'], 'myshop body': E.front.call('GET', f'/myshop{PLAIN_GET}', tok)['body'][:100].decode('utf-8', 'replace'),
                'standin route': E.front.call('GET', '/standin/v1/echo', standin_token)['status']}
    say('rollback to the release before the add (gateway-control rollback, keeper stopped)', {'command': rb, 'releases': releases(p), 'what /myshop/... answers now': after_rb})
    check('rollback: exit 0, observed synchronized, new release ACTIVE, /myshop/... no longer served by the gateway (404), standin still 200', rb['exit'] == 0 and (rb['observed'] or {}).get('synchronized') is True and releases(p)[-1][1] == 'ACTIVE' and after_rb['myshop route'] == 404 and after_rb['standin route'] == 200, [rb, after_rb])
    p.start_keeper(E.work / 'units')
    time.sleep(15)
    again = E.front.call('GET', f'/myshop{PLAIN_GET}', tok)['status']
    say('keeper started again on the rolled-back pool (the snapshot on disk still has myshop)', {'/myshop answers after 15 s': again, 'keeper log lines (condition, reconcile outcome)': [[keeper_state(x), (x.get('reconcile') or {}).get('outcome')] for x in keeper_lines(p)[-3:]], 'releases': releases(p)})
    p.stop_keeper()

    # ---- 11. proper removal
    ids1 = p.containers()
    sans_before = bridge_sans(E)
    t_r0 = time.time()
    (E.work / 'ingress-spec.json').write_bytes(original_spec)
    (E.work / 'ingress-bridge.json').write_bytes(original_bridge)
    steps = [run_install(E, 'layout'), run_install(E, 'config'), run_install(E, 'start')]
    p.start_keeper(E.work / 'units')
    t_r1 = time.time()
    time.sleep(8)
    gone = {'/myshop route': E.front.call('GET', f'/myshop{PLAIN_GET}', tok), '/myshop/': E.front.call('GET', '/myshop/', tok)}
    nets = docker('inspect', '-f', '{{range $k, $v := .NetworkSettings.Networks}}{{$k}} {{end}}', f'{PROJECT}-backend-bridge-1').stdout.split()
    say('removal (spec and bridge.json back, layout, config, start)', {'steps (seconds)': {s['step']: s['seconds'] for s in steps}, 'containers': containers_changed(ids1, p.containers()),
                                                                     'what /myshop/... answers': {k: [v['status'], v['body'][:80].decode('utf-8', 'replace')] for k, v in gone.items()},
                                                                     'networks of the bridge now': nets, 'bridge server certificate names before / after': [sans_before, bridge_sans(E)], 'spec equals the one before the add': (E.work / 'ingress-spec.json').read_bytes() == original_spec,
                                                                     'publish line': next((l for l in steps[2]['stdout'].splitlines() if '"outcome"' in l), '').strip()[:300],
                                                                     'releases': releases(p), 'bridge-tls files left': sorted(x.name for x in (p.root / 'bridge-tls').iterdir()) if (p.root / 'bridge-tls').exists() else None,
                                                                     'what the standin prober saw': E.prober.window(t_r0, t_r1 + 8)})
    check('removal: /myshop/... answers 404 from the front (prefix not registered) and the pool is still ACTIVE', gone['/myshop route']['status'] == 404 and releases(p)[-1][1] == 'ACTIVE', gone['/myshop route']['status'])
    sync3 = wait_in_sync(E, 3)
    say('keeper after the removal', sync3)
    check('keeper IN_SYNC after the removal', sync3.get('all IN_SYNC'), sync3)
    E.prober.stop.set()
    say('standin prober over the whole run', E.prober.window(E.prober.results[0][0], time.time()))


def bridge_sans(E: Env) -> str:
    r = subprocess.run(['openssl', 'x509', '-noout', '-ext', 'subjectAltName', '-in', str(E.p.root / 'bridge-tls/server.crt')], capture_output=True, text=True)
    return ' '.join(r.stdout.split()[1:]) or r.stderr.strip()[:120]


def limiter_log(E: Env) -> list[dict]:
    r = subprocess.run(['docker', 'logs', f'{PROJECT}-gateway-limiter-1'], capture_output=True, text=True)
    rows = []
    for line in (r.stdout + r.stderr).splitlines():
        try:
            rows.append(json.loads(line))
        except ValueError:
            pass
    return rows


def overhead(E: Env) -> dict:
    p = E.p
    out = {}
    pairs = (('standin', f'http://{container_ip(STANDIN_CT, STANDIN_NET)}:8000', '/v1/echo', '/standin/v1/echo', STANDIN_AUD),
             ('myshop', f'http://{container_ip(MYSHOP_CT, MYSHOP_NET)}:8000', PLAIN_GET, f'/myshop{PLAIN_GET}', MYSHOP_AUD))
    for name, base, direct_path, front_path, aud in pairs:
        host, port = base.split('//')[1].split(':')
        tokens = [E.issuer.mint(aud, f'oh-{name}-{i}') for i in range(240)]

        def run_series(make_conn, path, counted):
            conn, lat = make_conn(), []
            for i, tok in enumerate(tokens):
                h = {'Authorization': 'Bearer ' + tok, 'Host': 'api.rehearsal.example'}
                t = time.perf_counter()
                conn.request('GET', path, headers=h)
                r = conn.getresponse(); r.read()
                dt = (time.perf_counter() - t) * 1000
                if r.status != 200:
                    return {'error': f'status {r.status} at request {i}'}
                if i >= 40:
                    lat.append(dt)
                time.sleep(0.012)
            conn.close()
            lat.sort()
            return {'p50 ms': round(lat[len(lat) // 2], 2), 'p99 ms': round(lat[int(len(lat) * 0.99) - 1], 2), 'n': len(lat)}
        if name == 'myshop':
            E.front.myshop_calls += len(tokens)
        direct = run_series(lambda: http.client.HTTPConnection(host, int(port), timeout=10), direct_path, False)
        tokens = [E.issuer.mint(aud, f'oh2-{name}-{i}') for i in range(240)]
        through = run_series(lambda: http.client.HTTPConnection('127.0.0.1', p.ports['callers'], timeout=10), front_path, True)
        out[name] = {'direct to the stand-in': direct, 'through the front': through}
        if 'p50 ms' in direct and 'p50 ms' in through:
            out[name]['added at p50 / p99 (ms)'] = [round(through['p50 ms'] - direct['p50 ms'], 2), round(through['p99 ms'] - direct['p99 ms'], 2)]
    return out


def rollback(E: Env, to: int) -> dict:
    p = E.p
    argv = [str(p.root / 'bin/gateway-control'), 'rollback', '--history-dir', str(p.root / 'pool/history'), '--pool', p.pool_name, '--to', str(to),
            '--config-dir', str(p.root / 'pool/config'), '--read-back', f'127.0.0.1:{p.ports["readback"]}', '--read-back-name', READBACK_NAME,
            '--tls-cert', str(p.root / 'pki/publisher.crt'), '--tls-key', str(p.root / 'pki/publisher.key'), '--tls-ca', str(p.root / 'pki/ca.crt'), '--note', 'rehearsal: back before myshop',
            '--image', ur.GATEWAY_IMAGE, '--staging-name', f'{p.pool_name}-scratch', '--staging-publish', f'127.0.0.1:{p.ports["staging"]}', '--staging-container-port', '8443',
            '--staging-tls-dir', str(p.root / 'control/tls'), '--staging-work-dir', str(p.root / 'control/work'), '--compose-project', p.pool_name]
    t = time.monotonic()
    r = subprocess.run(argv, capture_output=True, text=True, env=E.sh_env())
    try:
        line = json.loads(r.stdout)
    except ValueError:
        line = {}
    return {'exit': r.returncode, 'seconds': round(time.monotonic() - t, 2), 'to': to, 'new release number': line.get('release'), 'observed': line.get('observed'),
            'restart': line.get('restart'), 'keys': sorted(line), 'stderr': r.stderr.strip()[-300:]}


def teardown(E: Env, keep: bool) -> None:
    if E.prober:
        E.prober.stop.set()
    if E.p:
        E.p.stop_keeper()
    if E.logd:
        try:
            E.logd.stop()
        except Exception:  # noqa: BLE001
            pass
    if keep:
        return
    if E.p:
        E.p.down()
    docker('rm', '-f', STANDIN_CT, MYSHOP_CT, check=False)
    for net in (STANDIN_NET, MYSHOP_NET):
        docker('network', 'rm', net, check=False)
    left = docker('ps', '-a', '--format', '{{.Names}}', '--filter', f'name={PROJECT}').stdout.split()
    nets = docker('network', 'ls', '--format', '{{.Name}}', '--filter', f'name={PROJECT}').stdout.split()
    print(f'teardown: containers left {left}, networks left {nets}', flush=True)


def summary() -> None:
    print('\n' + '=' * 100 + '\nSUMMARY')
    for key, value in R.items():
        text = json.dumps(value, ensure_ascii=False, default=str)
        print(f'- {key}: {text[:700]}{"…" if len(text) > 700 else ""}')
    failed = [n for n, ok in CHECKS if not ok]
    print(f'\nCHECKS: {len(CHECKS) - len(failed)}/{len(CHECKS)} ok' + (f'; FAILED: {failed}' if failed else ''))


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--openapi', required=True, type=Path)
    ap.add_argument('--work', required=True, type=Path)
    ap.add_argument('--bundle', type=Path)
    ap.add_argument('--route-timeout', default='9s', help="myshop's route_timeout in the spec (the front and the bridge wait longer than it, so it is the gateway that answers 504 at this value)")
    ap.add_argument('--report', type=Path)
    ap.add_argument('--keep', action='store_true')
    a = ap.parse_args()
    E = Env(a)
    error = None
    try:
        run(E)
    except BaseException as exc:  # noqa: BLE001
        import traceback
        error = traceback.format_exc()
        print(error, flush=True)
    finally:
        teardown(E, a.keep)
        R['checks'] = [{'name': n, 'ok': o} for n, o in CHECKS]
        if error:
            R['error'] = error
        report = a.report or (E.work / 'report.json')
        report.write_text(json.dumps(R, indent=1, ensure_ascii=False, default=str))
    summary()
    print('\nREPORT JSON:', report)
    failed = [n for n, ok in CHECKS if not ok]
    return 0 if not error and not failed else 1


if __name__ == '__main__':
    sys.exit(main())
