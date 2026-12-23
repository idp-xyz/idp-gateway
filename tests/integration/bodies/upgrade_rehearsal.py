#!/usr/bin/env python3
"""Rehearsal of the host upgrade in deploy/install/README.md, "从 8d9bd01 的包升级到这一版（ADR-0033：记头与正文）", on this machine.

Not root, no systemd: the units the scripts generate are not installed; the keeper (gateway-control keep) is started from the ExecStart of the
generated unit, as the ADR-0032 rehearsal did. Real docker (compose projects of their own, names `rh-*`), the real install scripts from a bundle
built from 8d9bd01 and one built from this branch, the real keeper and publisher, the real gateway-logd (old and new binaries) behind the real
docker syslog driver. Stand-ins: the application behind the ingress bridge, the carrier and the PDP behind the egress pool.

  upgrade_rehearsal.py --old <bundle 8d9bd01> --new <bundle this branch> --work <dir> [--pools ingress,sfintl] [--keep]

Build the bundles first:  CONSOLE_DIST=<a dir with an index.html> deploy/install/make-bundle.sh <dir> <commit>

The syslog address is 127.0.0.1:<port> in site.env, like the host; on this machine that address drops datagrams over 1472 bytes (ADR-0033 fact 20),
so after every `layout` (which rewrites .env) the script points GATEWAY_LOGD_ADDR at [::1]:<port>, where logd also listens. This is the only
difference between what the script does and what README tells the host to do.
"""
from __future__ import annotations

import argparse, json, os, re, shlex, shutil, signal, socket, subprocess, sys, threading, time, http.client
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import rig  # noqa: E402
from rig import free_port, die  # noqa: E402

ROOT = rig.ROOT
GATEWAY_IMAGE = 'cr.agentgateway.dev/agentgateway@sha256:60216aafb03d37f94e952ff3d51d2f630a65b10ecaebdc0a864882f92610c45b'
EGRESS_IMAGE = 'docker@sha256:b36f28717b43f23f56c7c72e97eeba80aeb24fc3f4dbf9fa409b25b074bf1260'
TOOLS_IMAGE = 'public.ecr.aws/docker/library/python:3.13-alpine@sha256:1e1f6334529d1fb26a2ef619d7cffb30a7c7d7cc1cc7338ebee283a58d1aeaca'
LOCK = '/tmp/claude-1000/s/877272171583/scratchpad/docker-suites.lock'
ISSUER = 'https://issuer.example/rehearsal'
USER = os.environ.get('USER') or 'tops'


def sh(cmd, check=True, **kw):
    r = subprocess.run(cmd, capture_output=True, text=True, **kw)
    if check and r.returncode:
        die(f'{cmd if isinstance(cmd, str) else " ".join(map(str, cmd))}\n{r.stdout[-1500:]}\n{r.stderr[-1500:]}')
    return r


def docker(*a, **kw):
    return sh(['docker', *a], **kw)


class Pool:
    """A pool on this machine, installed by the real install.sh of a given bundle."""

    def __init__(self, work: Path, name: str, kind: str):
        self.name, self.kind, self.work = name, kind, work
        self.pool_name = f'rh-{name}'
        self.root = work / 'host' / 'pools' / name
        self.site = work / f'{name}.site.env'
        self.ports = {k: free_port() for k in ('callers', 'readback', 'staging', 'metrics', 'limiter_admin', 'ops')}
        self.keeper: subprocess.Popen | None = None
        self.log: list[str] = []

    # -- install.sh of a bundle
    def install(self, bundle: Path, step: str, *extra, env=None, check=True):
        e = dict(os.environ, **(env or {}))
        r = sh(['bash', str(bundle / 'install/install.sh'), str(self.site), step, *extra], check=check, env=e)
        self.log.append(f'{bundle.name} {step} {" ".join(extra)} -> {r.returncode}')
        return r

    def containers(self) -> dict[str, tuple[str, str]]:
        """service -> (container id, started at) for the project."""
        out = docker('ps', '-a', '--filter', f'label=com.docker.compose.project={self.pool_name}', '--format', '{{.Label "com.docker.compose.service"}}|{{.ID}}').stdout.split()
        res = {}
        for line in out:
            svc, cid = line.split('|')
            res[svc] = (cid, docker('inspect', '-f', '{{.State.StartedAt}}', cid).stdout.strip())
        return res

    def fix_logd_address(self, logd_port: int):
        env = self.root / 'deploy/compose/.env'
        text = env.read_text()
        text = re.sub(r'^GATEWAY_LOGD_ADDR=.*$', f'GATEWAY_LOGD_ADDR=[::1]:{logd_port}', text, flags=re.M)
        env.write_text(text)

    def start_keeper(self, units_dir: Path):
        """The keeper, from the ExecStart of the generated unit, the way systemd would run it: EnvironmentFile, ${VAR} expansion, WorkingDirectory."""
        text = (units_dir / f'{self.pool_name}-keep.service').read_text()
        envfile = re.search(r'^EnvironmentFile=(.*)$', text, re.M).group(1)
        cwd = re.search(r'^WorkingDirectory=(.*)$', text, re.M).group(1)
        env = dict(l.split('=', 1) for l in Path(envfile).read_text().splitlines() if '=' in l)
        m = re.search(r'^ExecStart=(.*?)(?=^[A-Z]\w+=|\Z)', text, re.S | re.M)
        line = re.sub(r'\$\{(\w+)\}', lambda x: env[x.group(1)], m.group(1).replace('\\\n', ' '))
        argv = shlex.split(line)
        assert argv[0] == '/usr/bin/env'
        self.keeper = subprocess.Popen(argv[1:], cwd=cwd, env=dict(os.environ, **env), stdout=open(self.work / f'{self.name}.keeper.log', 'ab'), stderr=subprocess.STDOUT)

    def stop_keeper(self):
        if self.keeper and self.keeper.poll() is None:
            self.keeper.terminate()
            try:
                self.keeper.wait(timeout=10)
            except subprocess.TimeoutExpired:
                self.keeper.kill()
        self.keeper = None

    def history(self) -> list[dict]:
        r = sh([str(self.root / 'bin/gateway-control'), 'releases', '--history-dir', str(self.root / 'pool/history'), '--pool', self.pool_name], check=False)
        return [json.loads(l) for l in r.stdout.splitlines() if l.startswith('{')] if r.returncode == 0 else [{'raw': r.stdout + r.stderr}]

    def down(self):
        self.stop_keeper()
        docker('compose', '-p', self.pool_name, 'down', '-v', '--remove-orphans', '-t', '3', check=False)
        docker('rm', '-f', f'{self.pool_name}-scratch', check=False)


class Prober(threading.Thread):
    """A request through the front every 0.25 s; keeps (time, status or error)."""

    def __init__(self, port: int, path: str, headers: dict, method='GET', body=None):
        super().__init__(daemon=True)
        self.port, self.path, self.headers, self.method, self.body = port, path, headers, method, body
        self.results: list[tuple[float, object]] = []
        self.stop = threading.Event()

    def run(self):
        while not self.stop.is_set():
            t = time.time()
            try:
                c = http.client.HTTPConnection('127.0.0.1', self.port, timeout=5)
                c.request(self.method, self.path, body=self.body, headers=self.headers)
                r = c.getresponse()
                r.read()
                self.results.append((t, r.status))
                c.close()
            except Exception as exc:  # noqa: BLE001
                self.results.append((t, f'{type(exc).__name__}'))
            self.stop.wait(max(0, 0.25 - (time.time() - t)))

    def summary(self) -> dict:
        counts: dict = {}
        for _, s in self.results:
            counts[s] = counts.get(s, 0) + 1
        return {'requests': len(self.results), 'answers': counts, 'first': self.results[0][0] if self.results else None}


# ---------------------------------------------------------------- the ingress pool
APP_NETWORK = 'rh-app'
BRIDGE_NAME = 'backend-bridge.idp.test'
BRIDGE_SNI = 'app.bridge.idp.test'


def ingress_spec() -> dict:
    return {
        'traffic_class': 'INGRESS',
        'pool': {'name': 'ingress-test', 'environment': 'TEST', 'listen_port': 8081, 'bind_address': '127.0.0.1', 'admin_addr': '127.0.0.1:15000',
                 'stats_addr': '127.0.0.1:15020', 'readiness_addr': '127.0.0.1:15021', 'readback_port': 8443,
                 'publisher_identity': 'spiffe://idp.test/gateway-control/publisher', 'tls_dir': 'tls', 'jwt_issuer': ISSUER, 'jwks_file': 'tls/jwks.json',
                 'limiter': {'host': 'gateway-limiter.idp.test', 'port': 9445, 'tls_hostname': 'gateway-limiter.idp.test', 'timeout': '1s'},
                 'notes': 'Rehearsal of the ADR-0033 upgrade. Not a product value.'},
        'backends': [{'key': 'app', 'backend_service_ref': 'service:rehearsal/app', 'hostname': 'app.ingress.example', 'audiences': ['aud-app'],
                      'caller_token': 'PRESERVE', 'forward_request_headers': ['idempotency-key'], 'upstream_host': BRIDGE_NAME, 'upstream_port': 9443,
                      'upstream_tls': 'VERIFY_REQUIRED', 'upstream_sni': BRIDGE_SNI, 'route_timeout': '5s', 'max_request_body': '4m'}],
        'routes': [{'intent_id': 'gwi-app-items', 'route_id': 'app-items', 'backend': 'app', 'logical_path': '/v1/items', 'allowed_methods': ['GET', 'POST'],
                    'api_asset_ref': 'apiasset:rehearsal/app', 'authz_profile': 'caller-jwt-v1', 'approval_ref': 'APPROVAL-REHEARSAL', 'expected_generation': 0,
                    'transport': 'HTTP', 'policy_bundle_ref': 'policy:ingress-pool-v1'}],
    }


def setup_ingress(p: Pool, keys: rig.Keys, logd_port: int):
    w = p.work
    (w / 'ingress-spec.json').write_text(json.dumps(ingress_spec(), indent=1))
    (w / 'ingress-bridge.json').write_text(json.dumps({'listen_port': 9443, 'gateway_name': BRIDGE_NAME, 'backends': [
        {'key': 'app', 'server_name': BRIDGE_SNI, 'upstream': 'bridged-app:8000', 'host_header': 'app.example', 'network': APP_NETWORK}]}, indent=1))
    shutil.copy(ROOT / 'deploy/install/limits.example.json', w / 'ingress-limits.json')
    p.site.write_text(f"""ROOT={p.root}
RUN_USER={USER}
POOL_NAME={p.pool_name}
KIND=ingress
INGRESS_SPEC={w / 'ingress-spec.json'}
BRIDGE_SPEC={w / 'ingress-bridge.json'}
LIMITS_FILE={w / 'ingress-limits.json'}
LIMITER_ADMIN_PORT={p.ports['limiter_admin']}
CALLERS_LISTEN=127.0.0.1:{p.ports['callers']}
READBACK_PORT={p.ports['readback']}
STAGING_PORT={p.ports['staging']}
KEEPER_METRICS_LISTEN=127.0.0.1:{p.ports['metrics']}
JWKS_URL=
EXTRA_COMPOSE=
GATEWAY_IMAGE={GATEWAY_IMAGE}
EGRESS_IMAGE={EGRESS_IMAGE}
LOGD_ADDR=127.0.0.1:{logd_port}
LOG_POOL=ingress
""")


# ---------------------------------------------------------------- the SF pool (hand-published egress)
HOST_IP = None  # the docker bridge's gateway address: where the stand-ins on this machine are reachable from the pool's containers


def setup_sfintl(p: Pool, logd_port: int, mock_port: int, pdp_port: int):
    w = p.work
    p.caller_host = 'sf.rehearsal.example'
    p.site.write_text(f"""ROOT={p.root}
RUN_USER={USER}
POOL_NAME={p.pool_name}
CARRIER=sfintl
ISSUER={ISSUER}
CALLER_HOST={p.caller_host}
CALLERS_LISTEN=127.0.0.1:{p.ports['callers']}
READBACK_PORT={p.ports['readback']}
STAGING_PORT={p.ports['staging']}
KEEPER_METRICS_LISTEN=127.0.0.1:{p.ports['metrics']}
PDP_UPSTREAM={HOST_IP}:{pdp_port}
JWKS_URL=
EXTRA_COMPOSE=
GATEWAY_IMAGE={GATEWAY_IMAGE}
EGRESS_IMAGE={EGRESS_IMAGE}
SF_CARRIER_URL=http://{HOST_IP}:{mock_port}/openapi/api/dispatch
SF_PLAIN_HTTP_HOST={HOST_IP}
SF_EGRESS_HOST={HOST_IP}:{mock_port}
LOGD_ADDR=127.0.0.1:{logd_port}
LOG_POOL=sfintl
""")


def sf_authz_files(p: Pool, app: dict, mock_port: int, tenant: str, client: str, account: str):
    """policy.json, pdp-token, credentials/sfintl.apps.json: what the operator puts under authz/ before `config` (README, step 3.2)."""
    a = p.root / 'authz'
    pol = sh(['python3', '-I', str(ROOT / 'deploy/install/install/mkpolicy.py'), tenant, client, 'rehearsal-1', str(ROOT / 'deploy/providers/sfintl/policy.example.json'), account]).stdout
    (a / 'policy.json').write_text(pol)
    (a / 'pdp-token').write_text('rehearsal-pdp-token\n')
    os.chmod(a / 'pdp-token', 0o600)
    src = p.work / 'sf-app.json'
    src.write_text(json.dumps({k: app[k] for k in ('app_key', 'app_secret', 'encoding_aes_key', 'api_username')}))
    sh(['python3', '-I', str(ROOT / 'deploy/install/install/mkapps.py'), str(src), account, f'http://{HOST_IP}:{mock_port}/openapi/api/token', str(a / 'credentials/sfintl.apps.json')])


PDP_STUB = '''
import sys, json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def log_message(self, *a): pass
    def do_POST(self):
        n = int(self.headers.get("content-length") or 0); self.rfile.read(n)
        out = json.dumps({"decision": True, "reason": "rebac:use"}).encode()
        self.send_response(200); self.send_header("content-type", "application/json"); self.send_header("content-length", str(len(out))); self.end_headers(); self.wfile.write(out)
class S(ThreadingHTTPServer):
    request_queue_size = 256   # the default of 5 overflows when two pools are probed: a retried SYN takes 1 s and gateway-authz waits 0.3 s
S(("0.0.0.0", int(sys.argv[1])), H).serve_forever()
'''


# ---------------------------------------------------------------- logd, traffic, evidence
class LogdProc:
    def __init__(self, work: Path, binary: Path, port: int, pools: str, name: str, extra=()):
        self.dir = work / 'host/ops/logs'
        self.dir.mkdir(parents=True, exist_ok=True)
        self.stderr = work / f'logd-{name}.stderr'
        self.proc = subprocess.Popen([str(binary), 'serve', '--listen', f'[::1]:{port}', '--dir', str(self.dir), '--pools', pools, '--retention-days', '14',
                                      '--max-size', '5GiB', '--dir-mode', '0750', '--file-mode', '0640', '--stats-every', '1s', '--alive-every', '1s', *extra],
                                     stdout=subprocess.DEVNULL, stderr=open(self.stderr, 'wb'))
        time.sleep(0.8)

    def stop(self) -> dict:
        self.proc.send_signal(signal.SIGTERM)
        try:
            self.proc.wait(timeout=10)
        except subprocess.TimeoutExpired:
            self.proc.kill()
        last = {}
        for line in self.stderr.read_text(errors='replace').splitlines():
            if line.startswith('{') and '"gateway_logd"' in line:
                last = json.loads(line)
        return last

    def files(self, pool: str) -> tuple[list[dict], list[dict]]:
        d = self.dir / pool
        day = [json.loads(l) for f in sorted(d.glob('????-??-??.jsonl')) for l in f.read_text().splitlines()] if d.exists() else []
        bodies = [json.loads(l) for f in sorted(d.glob('????-??-??.bodies.jsonl')) for l in f.read_text().splitlines()] if d.exists() else []
        return day, bodies

    def sizes(self, pool: str) -> dict[str, int]:
        d = self.dir / pool
        return {f.name: f.stat().st_size for f in sorted(d.iterdir())} if d.exists() else {}


def http_call(port: int, method: str, path: str, headers: dict, body: bytes | None = None, timeout=15) -> tuple[int, bytes]:
    c = http.client.HTTPConnection('127.0.0.1', port, timeout=timeout)
    c.request(method, path, body=body, headers=headers)
    r = c.getresponse()
    data = r.read()
    c.close()
    return r.status, data



def ingress_traffic(p: Pool, keys: rig.Keys) -> dict:
    good = keys.token(subject='rehearsal-caller', tenant='tenant-r', iss=ISSUER, aud='aud-app')
    bad = keys.token(subject='rehearsal-caller', tenant='tenant-r', iss=ISSUER, aud='aud-app', valid=False)
    port, out = p.ports['callers'], {}
    body = json.dumps({'item': 'rehearsal', 'note': '中文 note', 'n': 3}).encode()
    out['accepted GET'] = http_call(port, 'GET', '/app/v1/items', {'Authorization': 'Bearer ' + good})[0]
    out['accepted POST'] = http_call(port, 'POST', '/app/v1/items', {'Authorization': 'Bearer ' + good, 'Content-Type': 'application/json'}, body)[0]
    out['invalid token'] = http_call(port, 'GET', '/app/v1/items', {'Authorization': 'Bearer ' + bad})[0]
    out['no such route'] = http_call(port, 'GET', '/app/v1/unknown', {'Authorization': 'Bearer ' + good})[0]
    p.tokens = {'good': good, 'bad': bad}
    return out


def sf_traffic(p: Pool, keys: rig.Keys) -> dict:
    good = keys.token(subject='client-r', tenant='tenant-r', iss=ISSUER)
    bad = keys.token(subject='client-r', tenant='tenant-r', iss=ISSUER, valid=False)
    port, out = p.ports['callers'], {}
    h = {'Host': p.caller_host, 'Content-Type': 'application/json'}
    order = json.dumps({'apiUsername': 'user1', 'customerOrderNo': 'ORD' + str(int(time.time() * 1000))[-9:], 'platformOrderId': 'p1', 'parcelQuantity': 1,
                        'receiverInfo': {'address': '928 MADISON ST', 'contact': 'Kacey Russell', 'country': 'US', 'phoneNo': '3463079643'}}).encode()
    out['accepted create'] = http_call(port, 'POST', '/providers/sfintl/v1/orders', {**h, 'Authorization': 'Bearer ' + good}, order)[0]
    out['invalid token'] = http_call(port, 'POST', '/providers/sfintl/v1/orders', {**h, 'Authorization': 'Bearer ' + bad}, order)[0]
    out['method not registered'] = http_call(port, 'GET', '/providers/sfintl/v1/orders', {**h, 'Authorization': 'Bearer ' + good})[0]
    p.tokens = {'good': good, 'bad': bad}
    return out


def containers_changed(before: dict, after: dict) -> dict:
    return {'recreated': sorted(s for s in before if s in after and before[s][0] != after[s][0]),
            'restarted': sorted(s for s in before if s in after and before[s][0] == after[s][0] and before[s][1] != after[s][1]),
            'gone': sorted(s for s in before if s not in after), 'new': sorted(s for s in after if s not in before)}


def releases(p: Pool) -> list[tuple]:
    r = sh([str(p.root / 'bin/gateway-control'), 'releases', '--history-dir', str(p.root / 'pool/history'), '--pool', p.pool_name,
            '--config-dir', str(p.root / 'pool/config')], check=False)
    try:
        return [(x['number'], x['state'], x['command']) for x in json.loads(r.stdout)['releases']]
    except Exception:  # noqa: BLE001
        return [('unreadable', r.stdout[-200:] + r.stderr[-200:], '')]


def line_fields(docker_logs: str) -> set[str]:
    return set(re.findall(r' ([a-z_]+(?:\.[a-z]+)?)=', docker_logs))


# ---------------------------------------------------------------- the rehearsal
def say(report: dict, key: str, value):
    report[key] = value
    print(f'== {key}: {json.dumps(value, ensure_ascii=False, default=str)[:1800]}', flush=True)


def main() -> int:
    global HOST_IP
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--old', required=True, type=Path)
    ap.add_argument('--new', required=True, type=Path)
    ap.add_argument('--work', required=True, type=Path)
    ap.add_argument('--pools', default='ingress,sfintl')
    ap.add_argument('--keep', action='store_true', help='leave the pools running at the end')
    ap.add_argument('--mode', choices=('syslog', 'otlp'), default='syslog', help='syslog: the ADR-0033 work package 1 upgrade; otlp: from a bundle with that to the OTLP channel (work package 4)')
    args = ap.parse_args()
    if args.mode == 'otlp':
        return main_otlp(args)
    old, new, work = args.old.resolve(), args.new.resolve(), args.work.resolve()
    pools_wanted = args.pools.split(',')
    shutil.rmtree(work, ignore_errors=True)
    work.mkdir(parents=True)
    report: dict = {}
    HOST_IP = docker('network', 'inspect', 'bridge', '-f', '{{(index .IPAM.Config 0).Gateway}}').stdout.strip()
    keys = rig.Keys(work)
    logd_port = None
    logd_port = rig.portguard.reserve(v6=True)  # a port logd binds on ::1 later: locked, not bind(0)-and-close
    procs: list[subprocess.Popen] = []
    pools: dict[str, Pool] = {}
    probers: list[Prober] = []
    try:
        # ------------------------------------------------ the host as it is: bundle 8d9bd01, old logd, pools with keepers
        logd = LogdProc(work, old / 'ops/bin/gateway-logd', logd_port, ','.join(pools_wanted), 'old')
        stands = {}
        if 'sfintl' in pools_wanted:
            mock_port, pdp_port = free_port(), free_port()
            app = {'app_key': 'APPKEY-R', 'app_secret': 'APPSECRET-R-0123456789', 'encoding_aes_key': 'A' * 43, 'api_username': 'user1'}
            (work / 'sf-state.json').write_text(json.dumps({'admin_secret': 'adm', 'token_lifetime_seconds': 7200, 'apps': [{k: app[k] for k in ('app_key', 'app_secret', 'encoding_aes_key', 'api_username')}]}))
            procs.append(subprocess.Popen(['python3', str(ROOT / 'tests/integration/sfintl/mock_sfintl.py'), '--port', str(mock_port), '--host', '0.0.0.0', '--state', str(work / 'sf-state.json')],
                                          stdout=open(work / 'sf-mock.log', 'wb'), stderr=subprocess.STDOUT))
            (work / 'pdp.py').write_text(PDP_STUB)
            procs.append(subprocess.Popen(['python3', str(work / 'pdp.py'), str(pdp_port)], stdout=subprocess.DEVNULL, stderr=subprocess.STDOUT))
            stands['sf'] = (mock_port, pdp_port, app)
        if 'ingress' in pools_wanted:
            docker('network', 'create', 'rh-app', check=False)
            docker('rm', '-f', 'rh-bridged-app', check=False)
            docker('run', '-d', '--name', 'rh-bridged-app', '--network', 'rh-app', '--network-alias', 'bridged-app', '-u', f'{os.getuid()}:{os.getgid()}',
                   '-v', f'{ROOT}/tests/integration/ingress/standin.py:/standin.py:ro', '-v', f'{work}:/rec', TOOLS_IMAGE, 'python', '/standin.py', '--plain', '--port', '8000',
                   '--records', '/rec/app-records.jsonl')
        time.sleep(1.0)

        for name in pools_wanted:
            p = Pool(work, name, 'ingress' if name == 'ingress' else 'egress')
            pools[name] = p
            if name == 'ingress':
                setup_ingress(p, keys, logd_port)
            else:
                mock_port, pdp_port, app = stands['sf']
                setup_sfintl(p, logd_port, mock_port, pdp_port)
            p.install(old, 'layout')
            shutil.copy(keys.jwks, p.root / 'pool/tls/jwks.json')
            if name == 'sfintl':
                sf_authz_files(p, stands['sf'][2], stands['sf'][0], 'tenant-r', 'client-r', 'acct-r')
            p.fix_logd_address(logd_port)
            p.install(old, 'config')
            r = p.install(old, 'start', check=False)
            if r.returncode:
                die(f'old start of {name} failed\n{r.stdout[-1500:]}\n{r.stderr[-1500:]}')
            p.install(old, 'units', str(work / f'units-old-{name}'))
            p.start_keeper(work / f'units-old-{name}')
            time.sleep(3)
        say(report, 'host before: bundle', (old / 'SOURCE').read_text().strip())
        base = {}
        for name, p in pools.items():
            base[name] = (ingress_traffic if name == 'ingress' else sf_traffic)(p, keys)
        say(report, 'baseline traffic (old gateways, old logd)', base)
        time.sleep(1.5)
        before = {n: {'containers': p.containers(), 'releases': releases(p), 'bin': {f.name: __import__('hashlib').sha256(f.read_bytes()).hexdigest()[:12] for f in sorted((p.root / 'bin').iterdir())},
                      'snapshot': __import__('hashlib').sha256((p.root / 'control/snapshots/pool.yaml').read_bytes()).hexdigest()[:12],
                      'env': __import__('hashlib').sha256((p.root / 'deploy/compose/.env').read_bytes()).hexdigest()[:12]} for n, p in pools.items()}
        day0 = {n: logd.files(n) for n in pools}
        say(report, 'logd before upgrade', {n: {'day lines': len(d), 'with req_id': sum(1 for e in d if 'req_id' in e), 'bodies lines': len(b), 'files': logd.sizes(n)} for n, (d, b) in day0.items()})
        say(report, 'releases before', {n: b['releases'] for n, b in before.items()})

        # ------------------------------------------------ the pre-flight check on the channel (README, before anything is switched)
        r = sh(['python3', '-I', str(new / 'install/udpcheck.py'), '--host', '::1'], check=False)
        say(report, 'udpcheck ::1', r.stdout.strip().splitlines()[-1])
        r = sh(['python3', '-I', str(new / 'install/udpcheck.py'), '--host', '127.0.0.1'], check=False)
        say(report, 'udpcheck 127.0.0.1 (this machine only: the quirk)', {'exit': r.returncode, 'last': r.stdout.strip().splitlines()[-1]})

        # ------------------------------------------------ the upgrade, with a probe through each front every 0.25 s
        for name, p in pools.items():
            if name == 'ingress':
                pr = Prober(p.ports['callers'], '/app/v1/items', {'Authorization': 'Bearer ' + p.tokens['good']})
            else:
                body = json.dumps({'apiUsername': 'user1', 'customerOrderNo': 'PROBE'}).encode()
                pr = Prober(p.ports['callers'], '/providers/sfintl/v1/agent-number-queries', {'Host': p.caller_host, 'Authorization': 'Bearer ' + p.tokens['good'], 'Content-Type': 'application/json'}, 'POST', body)
            pr.start()
            probers.append(pr)
        time.sleep(2)
        steps: dict = {}
        t0 = time.time()
        # 1. logd first
        t = time.time()
        old_stats = logd.stop()
        logd = LogdProc(work, new / 'ops/bin/gateway-logd', logd_port, ','.join(pools_wanted), 'new')
        steps['logd swap (stop old, start new)'] = f'{time.time() - t:.1f} s'
        say(report, 'old logd final stats', old_stats)
        # 2. each pool: layout, config, start
        for name in sorted(pools, key=lambda n: n != 'sfintl'):
            p = pools[name]
            ids0 = p.containers()
            t = time.time()
            p.install(new, 'layout')
            steps[f'{name} layout'] = f'{time.time() - t:.1f} s'
            p.fix_logd_address(logd_port)
            t = time.time()
            p.install(new, 'config')
            steps[f'{name} config'] = f'{time.time() - t:.1f} s'
            t = time.time()
            r = p.install(new, 'start', env={'NOTE': 'adr-0033 headers and bodies'}, check=False)
            steps[f'{name} start'] = f'{time.time() - t:.1f} s (exit {r.returncode})'
            if r.returncode:
                print(r.stdout[-2000:], r.stderr[-2000:])
            say(report, f'{name}: containers changed by layout+config+start', containers_changed(ids0, p.containers()))
            say(report, f'{name}: releases after', releases(p))
        say(report, 'upgrade steps', steps)
        time.sleep(3)
        for name, p in pools.items():
            d_new = sh(['bash', str(new / 'install/install.sh'), str(p.site), 'units', str(work / f'units-new-{name}')]).returncode
            diff = sh(['diff', '-r', str(work / f'units-old-{name}'), str(work / f'units-new-{name}')], check=False)
            say(report, f'{name}: generated units, new bundle vs old bundle', 'identical' if diff.returncode == 0 else diff.stdout[:600])
        # keeper: restart onto the new binary (README: optional, any time)
        for name, p in pools.items():
            t = time.time()
            p.stop_keeper()
            p.start_keeper(work / f'units-new-{name}')
            steps[f'{name} keeper restarted'] = f'{time.time() - t:.1f} s'
        time.sleep(3)
        for pr in probers:
            pr.stop.set()
        for pr in probers:
            pr.join(timeout=5)
        say(report, 'probes through the fronts (whole upgrade, 0.25 s)', {n: pr.summary() for n, pr in zip(pools, probers)})

        # ------------------------------------------------ new fields arrive
        after = {}
        for name, p in pools.items():
            after[name] = (ingress_traffic if name == 'ingress' else sf_traffic)(p, keys)
        say(report, 'traffic after upgrade', after)
        time.sleep(2)
        for name, p in pools.items():
            d, b = logd.files(name)
            new_days = [e for e in d if 'req_id' in e]
            say(report, f'{name}: logd after upgrade', {'day lines': len(d), 'with req_id': len(new_days), 'bodies lines': len(b), 'files': logd.sizes(name)})
        # evidence: one rejected and one accepted request in the bodies file, and the secret search
        for name, p in pools.items():
            d, b = logd.files(name)
            blob = json.dumps(b)
            sig = p.tokens['bad'].split('.')[2]
            say(report, f'{name}: invalid-token signature segment occurrences in the bodies file / day file', [blob.count(sig), json.dumps(d).count(sig)])
            say(report, f'{name}: longest verbatim run of the good token in bodies file', rig.longest_run(p.tokens['good'], blob.encode()))
            ex = [r for r in b if r['req']['masked'] and 'Bearer' in r['req']['masked'][0]['value']]
            if ex:
                say(report, f'{name}: a bodies line (invalid token)', ex[-1])
            ok = [r for r in b if r['resp']['body_state'] == 'recorded' and r['req']['body_state'] == 'recorded']
            if ok:
                say(report, f'{name}: a bodies line (accepted, bodies recorded)', {k: (v if k != 'resp' else {**v, 'body': v.get('body', '')[:120]}) for k, v in ok[-1].items()})

        # ------------------------------------------------ going back
        # (1) logd back to the old binary on a directory that holds bodies files, while the gateways still send the new fields
        sizes_b = {n: logd.sizes(n) for n in pools}
        new_stats = logd.stop()
        say(report, 'new logd final stats', new_stats)
        logd = LogdProc(work, old / 'ops/bin/gateway-logd', logd_port, ','.join(pools_wanted), 'old2')
        for name, p in pools.items():
            (ingress_traffic if name == 'ingress' else sf_traffic)(p, keys)
        time.sleep(2)
        for name in pools:
            d, b = logd.files(name)
            say(report, f'{name}: with the OLD logd back, new gateway lines', {'day lines': len(d), 'lines with req_id (old logd drops the field)': sum(1 for e in d if 'req_id' in e),
                                                                                   'bodies lines (unchanged)': len(b), 'files': logd.sizes(name), 'sizes before': sizes_b[name]})
        old2 = logd.stop()
        say(report, 'old logd (second run) stats', old2)
        # the query command of the old binary on the directory
        for name in pools:
            r = sh([str(old / 'ops/bin/gateway-logd'), 'query', '--dir', str(logd.dir), '--pool', name, '--limit', '3'], check=False)
            say(report, f'{name}: old logd query exit', r.returncode)
        logd = LogdProc(work, new / 'ops/bin/gateway-logd', logd_port, ','.join(pools_wanted), 'new2')

        # (2) pool back: ingress by the old bundle's scripts (a new release with the old content); sfintl by the CLI rollback to the release before
        if 'ingress' in pools:
            p = pools['ingress']
            ids0 = p.containers()
            p.install(old, 'layout')
            p.fix_logd_address(logd_port)
            p.install(old, 'config')
            r = p.install(old, 'start', env={'NOTE': 'back to 8d9bd01'}, check=False)
            say(report, 'ingress: back with the old bundle, containers changed', containers_changed(ids0, p.containers()))
            say(report, 'ingress: releases after going back', releases(p))
        if 'sfintl' in pools:
            p = pools['sfintl']
            rel = sorted(releases(p))
            target = rel[-2][0] if len(rel) >= 2 else None
            t = time.time()
            r = sh([str(p.root / 'bin/gateway-control'), 'rollback', '--history-dir', str(p.root / 'pool/history'), '--pool', p.pool_name, '--to', str(target),
                    '--config-dir', str(p.root / 'pool/config'), '--read-back', f'127.0.0.1:{p.ports["readback"]}', '--read-back-name', 'egress-gateway.idp.test',
                    '--tls-cert', str(p.root / 'pki/publisher.crt'), '--tls-key', str(p.root / 'pki/publisher.key'), '--tls-ca', str(p.root / 'pki/ca.crt'),
                    '--note', 'back to 8d9bd01', '--image', GATEWAY_IMAGE, '--staging-name', f'{p.pool_name}-scratch', '--staging-publish', f'127.0.0.1:{p.ports["staging"]}',
                    '--staging-container-port', '8443', '--staging-tls-dir', str(p.root / 'control/tls'), '--staging-work-dir', str(p.root / 'control/work')], check=False)
            say(report, 'sfintl: CLI rollback', {'to': target, 'exit': r.returncode, 'took': f'{time.time() - t:.1f} s', 'out': (r.stdout + r.stderr)[-400:]})
            say(report, 'sfintl: releases after rollback', releases(p))
        time.sleep(2)
        mark = {n: len(logd.files(n)[0]) for n in pools}
        for name, p in pools.items():
            say(report, f'{name}: traffic after going back', (ingress_traffic if name == 'ingress' else sf_traffic)(p, keys))
        time.sleep(2)
        for name in pools:
            d, b = logd.files(name)
            fresh = d[mark[name]:]
            say(report, f'{name}: lines after going back', {'lines': len(fresh), 'with req_id': sum(1 for e in fresh if 'req_id' in e)})

        # (3) the switch: record_bodies false in the ingress spec, the new scripts, then true again
        if 'ingress' in pools:
            p = pools['ingress']
            spec = json.loads((work / 'ingress-spec.json').read_text())
            for flag in (False, None):
                spec['pool'].pop('record_bodies', None)
                if flag is False:
                    spec['pool']['record_bodies'] = False
                (work / 'ingress-spec.json').write_text(json.dumps(spec, indent=1))
                p.install(new, 'layout'); p.fix_logd_address(logd_port); p.install(new, 'config')
                p.install(new, 'start', env={'NOTE': f'record_bodies {flag}'})
                snap = (p.root / 'control/snapshots/pool.yaml').read_text()
                time.sleep(1)
                m = len(logd.files('ingress')[0])
                ingress_traffic(p, keys)
                time.sleep(2)
                fresh = logd.files('ingress')[0][m:]
                say(report, f'ingress: record_bodies={flag}', {'snapshot has req_id': 'req_id' in snap, 'new lines': len(fresh), 'with req_id': sum(1 for e in fresh if 'req_id' in e)})
            say(report, 'ingress: releases at the end', releases(p))
    finally:
        for pr in probers:
            pr.stop.set()
        (work / 'report.json').write_text(json.dumps(report, indent=1, default=str, ensure_ascii=False))
        if not args.keep:
            for p in pools.values():
                p.down()
            docker('rm', '-f', 'rh-bridged-app', check=False)
            docker('network', 'rm', 'rh-app', check=False)
        for q in procs:
            q.terminate()
        try:
            logd.stop()
        except Exception:  # noqa: BLE001
            pass
    return 0


# ---------------------------------------------------------------- work package 4: from the syslog channel to OTLP
ECHO_APP = '''
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def log_message(self, *a): pass
    def go(self):
        n = int(self.headers.get("content-length") or 0); b = self.rfile.read(n) if n else b"stand-in-ok\\n"
        self.send_response(200); self.send_header("content-type", "application/json"); self.send_header("content-length", str(len(b))); self.end_headers(); self.wfile.write(b)
    do_GET = do_POST = do_PUT = go
ThreadingHTTPServer(("0.0.0.0", 8000), H).serve_forever()
'''


def whole_json(n: int) -> bytes:
    rows = []
    i = 0
    while sum(len(r) + 1 for r in rows) < n - 64:
        rows.append(json.dumps({'n': i, 'text': f'row {i} 中文 "quoted" <tag> & more'}, ensure_ascii=False))
        i += 1
    return ('[' + ','.join(rows) + ']').encode()


def main_otlp(args) -> int:
    global HOST_IP
    old, new, work = args.old.resolve(), args.new.resolve(), args.work.resolve()
    pools_wanted = args.pools.split(',')
    shutil.rmtree(work, ignore_errors=True)
    work.mkdir(parents=True)
    report: dict = {}
    HOST_IP = docker('network', 'inspect', 'bridge', '-f', '{{(index .IPAM.Config 0).Gateway}}').stdout.strip()
    keys = rig.Keys(work)
    logd_port = rig.portguard.reserve(v6=True)  # a port logd binds on ::1 later: locked, not bind(0)-and-close
    otlp_port = free_port()
    procs, pools, probers = [], {}, []
    logd = None
    try:
        logd = LogdProc(work, old / 'ops/bin/gateway-logd', logd_port, ','.join(pools_wanted), 'old')
        stands = {}
        if 'sfintl' in pools_wanted:
            mock_port, pdp_port = free_port(), free_port()
            app = {'app_key': 'APPKEY-R', 'app_secret': 'APPSECRET-R-0123456789', 'encoding_aes_key': 'A' * 43, 'api_username': 'user1'}
            (work / 'sf-state.json').write_text(json.dumps({'admin_secret': 'adm', 'token_lifetime_seconds': 7200, 'apps': [app]}))
            procs.append(subprocess.Popen(['python3', str(ROOT / 'tests/integration/sfintl/mock_sfintl.py'), '--port', str(mock_port), '--host', '0.0.0.0', '--state', str(work / 'sf-state.json')],
                                          stdout=open(work / 'sf-mock.log', 'wb'), stderr=subprocess.STDOUT))
            (work / 'pdp.py').write_text(PDP_STUB)
            procs.append(subprocess.Popen(['python3', str(work / 'pdp.py'), str(pdp_port)], stdout=subprocess.DEVNULL, stderr=subprocess.STDOUT))
            stands['sf'] = (mock_port, pdp_port, app)
        if 'ingress' in pools_wanted:
            docker('network', 'create', 'rh-app', check=False)
            docker('rm', '-f', 'rh-bridged-app', check=False)
            (work / 'echo.py').write_text(ECHO_APP)
            docker('run', '-d', '--name', 'rh-bridged-app', '--network', 'rh-app', '--network-alias', 'bridged-app', '-u', f'{os.getuid()}:{os.getgid()}',
                   '-v', f'{work}/echo.py:/echo.py:ro', TOOLS_IMAGE, 'python', '/echo.py')
        time.sleep(1.0)
        for name in pools_wanted:
            p = Pool(work, name, 'ingress' if name == 'ingress' else 'egress')
            pools[name] = p
            if name == 'ingress':
                setup_ingress(p, keys, logd_port)
            else:
                setup_sfintl(p, logd_port, stands['sf'][0], stands['sf'][1])
            p.install(old, 'layout')
            shutil.copy(keys.jwks, p.root / 'pool/tls/jwks.json')
            if name == 'sfintl':
                sf_authz_files(p, stands['sf'][2], stands['sf'][0], 'tenant-r', 'client-r', 'acct-r')
            p.fix_logd_address(logd_port)
            p.install(old, 'config')
            r = p.install(old, 'start', check=False)
            if r.returncode:
                die(f'old start of {name} failed\n{r.stdout[-1500:]}\n{r.stderr[-1500:]}')
            p.install(old, 'units', str(work / f'units-old-{name}'))
            p.start_keeper(work / f'units-old-{name}')
            time.sleep(3)
        say(report, 'host before: bundle', (old / 'SOURCE').read_text().strip())
        for name, p in pools.items():
            (ingress_traffic if name == 'ingress' else sf_traffic)(p, keys)
        before = {n: p.containers() for n, p in pools.items()}
        say(report, 'releases before', {n: releases(p) for n, p in pools.items()})
        for name, p in pools.items():
            if name == 'ingress':
                pr = Prober(p.ports['callers'], '/app/v1/items', {'Authorization': 'Bearer ' + p.tokens['good']})
            else:
                pr = Prober(p.ports['callers'], '/providers/sfintl/v1/agent-number-queries', {'Host': p.caller_host, 'Authorization': 'Bearer ' + p.tokens['good'], 'Content-Type': 'application/json'},
                            'POST', json.dumps({'apiUsername': 'user1', 'customerOrderNo': 'PROBE'}).encode())
            pr.start()
            probers.append(pr)
        time.sleep(2)
        steps: dict = {}
        # 1. site.env gets OTLP_ADDR; layout makes the pool's token (nothing running changes)
        for name, p in pools.items():
            with open(p.site, 'a') as f:
                f.write(f'OTLP_ADDR={HOST_IP}:{otlp_port}\nOTLP_STDOUT={os.environ.get("OTLP_STDOUT", "syslog")}\n')
            t = time.time()
            p.install(new, 'layout')
            p.fix_logd_address(logd_port)
            steps[f'{name} layout'] = f'{time.time() - t:.1f} s'
        # 2. logd: tokens file (what ops.sh writes from the pools' tokens), new binary, the OTLP listener
        tokens = work / 'otlp-tokens'
        tokens.write_text(''.join(f"{n if n == 'ingress' else 'sfintl'} {(p.root / 'secrets/otlp-token').read_text().strip()}\n" for n, p in pools.items()))
        tokens.chmod(0o600)
        t = time.time()
        old_stats = logd.stop()
        logd = LogdProc(work, new / 'ops/bin/gateway-logd', logd_port, ','.join(pools_wanted), 'new', extra=['--otlp-listen', f'{HOST_IP}:{otlp_port}', '--otlp-tokens-file', str(tokens)])
        steps['logd swap (stop old, start new with the OTLP listener)'] = f'{time.time() - t:.1f} s'
        # 3. each pool: config, start (the log driver of the gateway changes: its container is recreated)
        for name in sorted(pools, key=lambda n: n != 'sfintl'):
            p = pools[name]
            ids0 = p.containers()
            p.stop_keeper()          # README: stop the keeper before a step that recreates containers; the units are made again (the overlay list changed)
            t = time.time()
            p.install(new, 'config')
            r = p.install(new, 'start', env={'NOTE': 'adr-0033 otlp'}, check=False)
            steps[f'{name} config+start'] = f'{time.time() - t:.1f} s (exit {r.returncode})'
            if r.returncode:
                print(r.stdout[-2000:], r.stderr[-2000:])
            p.install(new, 'units', str(work / f'units-otlp-{name}'))
            p.start_keeper(work / f'units-otlp-{name}')
            say(report, f'{name}: containers changed by config+start', containers_changed(ids0, p.containers()))
            say(report, f'{name}: releases after', releases(p))
        say(report, 'upgrade steps', steps)
        time.sleep(4)
        for pr in probers:
            pr.stop.set()
        for pr in probers:
            pr.join(timeout=5)
        probe = {n: pr.summary() for n, pr in zip(pools, probers)}
        # when the non-200 answers came
        probe['non-2xx at (s after the first probe)'] = {n: [(round(t - pr.results[0][0], 1), s) for t, s in pr.results if s != 200][:12] for n, pr in zip(pools, probers)}
        say(report, 'probes through the fronts (whole upgrade, 0.25 s)', probe)
        # 4. traffic, 1 MiB bodies, evidence
        time.sleep(3)
        import datetime as _dt
        for (name, p), pr in zip(pools.items(), probers):
            ok = [t for t, st in pr.results if st == 200]
            lo, hi = _dt.datetime.fromtimestamp(pr.results[0][0], _dt.timezone.utc), _dt.datetime.fromtimestamp(pr.results[-1][0] + 1, _dt.timezone.utc)
            pth = '/v1/items' if name == 'ingress' else '/providers/sfintl/v1/agent-number-queries'
            d, _b = logd.files(name)
            n = sum(1 for e in d if e.get('source') == 'agentgateway' and e.get('path') == pth and e.get('status') == 200 and lo <= _dt.datetime.fromisoformat(e['ts'].replace('Z', '+00:00')) <= hi)
            say(report, f'{name}: records for the probes answered 200 (a gap in the records during the switch would show as fewer lines than answers)', {'answered 200': len(ok), 'request lines in the day file': n})
        for name, p in pools.items():
            (ingress_traffic if name == 'ingress' else sf_traffic)(p, keys)
        big = whole_json(1 << 20)
        if 'ingress' in pools:
            p = pools['ingress']
            st = http_call(p.ports['callers'], 'POST', '/app/v1/items', {'Authorization': 'Bearer ' + p.tokens['good'], 'Content-Type': 'application/json'}, big, timeout=60)
            say(report, 'ingress: 1 MiB JSON POST answered', [st[0], len(st[1])])
        if 'sfintl' in pools:
            p = pools['sfintl']
            order = json.loads(json.dumps({'apiUsername': 'user1', 'customerOrderNo': 'BIG' + str(int(time.time()))[-8:], 'platformOrderId': 'p', 'parcelQuantity': 1, 'receiverInfo': {'address': 'x'}, 'pad': big.decode()[: 1 << 20]}, ensure_ascii=False))
            st = http_call(p.ports['callers'], 'POST', '/providers/sfintl/v1/orders', {'Host': p.caller_host, 'Authorization': 'Bearer ' + p.tokens['good'], 'Content-Type': 'application/json'}, json.dumps(order, ensure_ascii=False).encode(), timeout=60)
            say(report, 'sfintl: 1 MiB request answered', st[0])
        time.sleep(4)
        for name, p in pools.items():
            d, b = logd.files(name)
            fresh = [e for e in d if 'req_id' in e]
            bigrecs = [r for r in b if r['req']['body_size'] and r['req']['body_size'] > (1 << 19)]
            say(report, f'{name}: after the upgrade', {'day lines': len(d), 'with req_id': len(fresh), 'bodies lines': len(b), 'distinct req_id': len({e['req_id'] for e in fresh}),
                                                       'big records (request body > 512 KiB)': [(r['req']['body_state'], r['req']['body_truncated'], len(r['req'].get('body', '')), r['req']['body_size'],
                                                                                                   r['resp']['body_state'], len(r['resp'].get('body', '')), r['resp'].get('body_size')) for r in bigrecs][:3]})
            blob = json.dumps(b)
            sig = p.tokens['bad'].split('.')[2]
            say(report, f'{name}: invalid-token signature occurrences in bodies/day file', [blob.count(sig), json.dumps(d).count(sig)])
            ids = {}
            for e in d:
                if 'req_id' in e:
                    ids[e['req_id']] = ids.get(e['req_id'], 0) + 1
            say(report, f'{name}: a request written twice?', sum(1 for v in ids.values() if v > 1))
        new_stats = logd.stop()
        say(report, 'logd stats after the OTLP upgrade', new_stats)
        logd = LogdProc(work, new / 'ops/bin/gateway-logd', logd_port, ','.join(pools_wanted), 'new2', extra=['--otlp-listen', f'{HOST_IP}:{otlp_port}', '--otlp-tokens-file', str(tokens)])
        # 5. mixed fleet: sfintl goes back to the syslog channel, ingress stays on OTLP; one logd receives both
        if len(pools) == 2:
            p = pools['sfintl']
            lines = [l for l in p.site.read_text().splitlines() if not l.startswith('OTLP_')]
            p.site.write_text('\n'.join(lines) + '\n')
            ids0 = p.containers()
            p.stop_keeper()
            p.install(new, 'layout'); p.fix_logd_address(logd_port); p.install(new, 'config')
            p.install(new, 'start', env={'NOTE': 'back to syslog'})
            p.install(new, 'units', str(work / 'units-back-sfintl'))
            p.start_keeper(work / 'units-back-sfintl')
            say(report, 'sfintl back on syslog: containers changed', containers_changed(ids0, p.containers()))
            mark = {n: len(logd.files(n)[0]) for n in pools}
            for name, q in pools.items():
                (ingress_traffic if name == 'ingress' else sf_traffic)(q, keys)
            time.sleep(4)
            for name, q in pools.items():
                d, b = logd.files(name)
                fresh = d[mark[name]:]
                gw = [e for e in fresh if e.get('source') == 'agentgateway']
                say(report, f'mixed fleet, {name} ({"otlp" if name == "ingress" else "syslog"}): gateway lines', {'lines': len(gw), 'with req_id': sum(1 for e in gw if 'req_id' in e),
                                                                                                        'distinct': len({e.get("req_id") or id(e) for e in gw}), 'fields set': sorted({k for e in gw for k in e if e[k] not in ('', 0, None)})[:30]})
            say(report, 'mixed fleet: logd stats', logd.stop())
            logd = LogdProc(work, new / 'ops/bin/gateway-logd', logd_port, ','.join(pools_wanted), 'new3', extra=['--otlp-listen', f'{HOST_IP}:{otlp_port}', '--otlp-tokens-file', str(tokens)])
        say(report, 'releases at the end', {n: releases(p) for n, p in pools.items()})
    finally:
        for pr in probers:
            pr.stop.set()
        (work / 'report.json').write_text(json.dumps(report, indent=1, default=str, ensure_ascii=False))
        if not args.keep:
            for p in pools.values():
                p.down()
            docker('rm', '-f', 'rh-bridged-app', check=False)
            docker('network', 'rm', 'rh-app', check=False)
        for q in procs:
            q.terminate()
        try:
            logd.stop()
        except Exception:  # noqa: BLE001
            pass
    return 0


if __name__ == '__main__':
    sys.exit(main())
