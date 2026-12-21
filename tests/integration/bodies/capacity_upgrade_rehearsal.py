#!/usr/bin/env python3
"""Rehearsal of the host upgrade in deploy/install/README.md, "从 9086a58 的包升级到这一版（ADR-0035）", on this machine.

The host runs three pools installed from the bundle of 9086a58; the bundle of 376ffe2 changes the nginx files of front and of the bridge (connection
tables 4096, upstream keepalive) and the binaries gateway-limiter and gateway-authz. install.sh `start` compares the nginx files in the running containers
with the disk, but not the binaries: after `layout` the disk has the new binary and the running container still runs the old one. This script measures
the ways to get the running containers onto the new files, with a caller probing every 0.25 s throughout.

  capacity_upgrade_rehearsal.py --kind ingress|sfintl|fabric --method <name> --old <bundle 9086a58> --new <bundle 376ffe2> --work <dir> [--back] [--keep]

Kinds (the three pools of the host):
  ingress   KIND=ingress: two backends behind the bridge, gateway-limiter with limits.example.json, OTLP second stage (OTLP_STDOUT=local) to a real
            gateway-logd, the operator CA overlay (limiter admin port), the keeper started from the ExecStart of the generated unit
  sfintl    egress pool, hand-published (`install.sh start`), gateway-authz + pdp-mtls + provider-signer, OTLP (stage 1), operator CA overlay (authz state
            directory: revocations and operation bans), keeper
  fabric    egress pool of the WanbExpress shape published by gateway-fabric (two intents ACTIVE), keeper, gateway-fabric as a process from the
            generated unit; the operator CA overlay too. No OTLP (not needed for this change; fabric_otlp_rehearsal.py has it)

Methods (what is done to the running containers after `layout` and `config` of the new bundle):
  start-only        `install.sh start` alone (what the host does today: shows which files it moves and that the binary stays old)
  start+restart     start, then `docker compose restart <limiter|authz>`
  start+recreate    start, then `up -d --force-recreate --no-deps <limiter|authz>` (and `egress forget` when an address changed)
  restart-all       no start: `docker compose restart front [backend-bridge] <limiter|authz>`
  recreate-all      no start: `up -d --force-recreate --no-deps front [backend-bridge] <limiter|authz>` (and `egress forget` when an address changed)
  patched-start     a COPY of the new bundle whose install.sh start also compares the binary (conf_sync gateway-limiter|gateway-authz): what the change
                    to install.sh would cost; the real install.sh is not touched
  force-start       fabric only: `start --force-hand-snapshot`, to show what it overwrites (also `start` without the flag, which must refuse)
  forgetless-restart  like restart-all but never runs `egress forget` (shows whether it is needed)
  stability         not an upgrade: 8 rounds each of restart / recreate, all services in one command or one by one; does an address change?
  swap-drill:<v>    ingress: recreate the pinned services together until two of them swap addresses, then repair it one way: v = forget (only
                    `egress forget`), forget+gateway (and restart the agentgateway container), keeper (nothing by hand; use --keeper-running)
  (patched-start also runs `start` a second time, when nothing differs any more)

--back repeats the same with the old bundle afterwards (going back). The keeper is stopped during the swap (README: stop it before a step that
recreates containers) unless --keeper-running.

Docker only inside the repo's lock: `flock <lock> python3 capacity_upgrade_rehearsal.py ...`. Projects and networks are named idp-gateway-up-*.
This machine's 127.0.0.1 drops UDP datagrams over 1472 bytes, so after every `layout` GATEWAY_LOGD_ADDR is pointed at [::1] (same as upgrade_rehearsal.py).
"""
from __future__ import annotations

import argparse, hashlib, http.client, json, os, re, shutil, socket, ssl, subprocess, sys, threading, time
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
sys.path.insert(0, str(HERE.parent / 'compose'))
import rig  # noqa: E402
import opsport  # noqa: E402
import upgrade_rehearsal as ur  # noqa: E402
import fabric_pool as fp  # noqa: E402
from upgrade_rehearsal import sh, docker, Pool, Prober, LogdProc, http_call, releases, ROOT, USER  # noqa: E402

NAME = 'idp-gateway-up'
APP_NET = f'{NAME}-app'
BRIDGE_NAME, SNI_APP, SNI_SHOP = 'backend-bridge.idp.test', 'app.bridge.idp.test', 'shop.bridge.idp.test'
ISSUER = ur.ISSUER

# the application behind the bridge: counts the connections it accepts and the requests it answers (GET /__stats)
APP = '''
import json, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
CONN, REQ = [0], [0]
class S(ThreadingHTTPServer):
    daemon_threads = True
    request_queue_size = 1024
    def get_request(self):
        r = super().get_request(); CONN[0] += 1; return r
class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    timeout = 30
    def log_message(self, *a): pass
    def go(self):
        n = int(self.headers.get("content-length") or 0); b = self.rfile.read(n) if n else b""
        if self.path == "/__stats":
            out = json.dumps({"connections": CONN[0], "requests": REQ[0]}).encode()
        else:
            REQ[0] += 1
            out = b or b'{"ok":true}'
        self.send_response(200); self.send_header("content-type", "application/json"); self.send_header("content-length", str(len(out))); self.end_headers(); self.wfile.write(out)
    do_GET = do_POST = do_PUT = go
S(("0.0.0.0", 8000), H).serve_forever()
'''


def sha(b: bytes) -> str:
    return hashlib.sha256(b).hexdigest()


def sha_file(p: Path) -> str:
    return sha(p.read_bytes())


def say(report: dict, key: str, value):
    report[key] = value
    print(f'== {key}: {json.dumps(value, ensure_ascii=False, default=str)[:2400]}', flush=True)


# ---------------------------------------------------------------------------------------------------------------- the environment
class Env:
    def __init__(self, a):
        self.a = a
        self.old, self.new = a.old.resolve(), a.new.resolve()
        self.work = a.work.resolve()
        shutil.rmtree(self.work, ignore_errors=True)
        self.work.mkdir(parents=True)
        ur.HOST_IP = self.host_ip = docker('network', 'inspect', 'bridge', '-f', '{{(index .IPAM.Config 0).Gateway}}').stdout.strip()
        self.keys = rig.Keys(self.work)
        self.logd_port = rig.portguard.reserve(v6=True)
        self.otlp_port, self.pdp_port, self.mock_port = rig.free_ports(3)
        self.procs: list = []
        self.logd: LogdProc | None = None
        self.probers: list = []
        self.p: Pool | None = None
        self.report: dict = {}
        self.steps: list[dict] = []
        self.t_zero = time.time()
        # the operator CA and the console's client certificate (what the console presents to the limiter's and authz's operator ports)
        self.opsdir = self.work / 'opsca'
        opsport.issue(self.opsdir, hours=48)
        (self.work / 'app.py').write_text(APP)

    # -------------------------------------------------------------- docker helpers
    def clean_name(self, *names):
        for n in names:
            docker('rm', '-f', n, check=False)

    def logd_start(self, pools: str, token_lines: str, tag: str):
        tokens = self.work / 'otlp-tokens'
        tokens.write_text(token_lines)
        tokens.chmod(0o600)
        self.logd = LogdProc(self.work, self.old / 'ops/bin/gateway-logd', self.logd_port, pools, tag,
                             extra=['--otlp-listen', f'{self.host_ip}:{self.otlp_port}', '--otlp-tokens-file', str(tokens)])

    def cleanup(self):
        for pr in self.probers:
            pr.stop.set()
        if self.p is not None:
            try:
                self.p.down()
            except Exception:  # noqa: BLE001
                pass
        for n in (f'{NAME}-app-a', f'{NAME}-app-b'):
            docker('rm', '-f', n, check=False)
        docker('network', 'rm', APP_NET, check=False)
        for q in self.procs:
            q.terminate()
        try:
            if self.logd:
                self.logd.stop()
        except Exception:  # noqa: BLE001
            pass


# ---------------------------------------------------------------------------------------------------------------- snapshots of a pool
def snap(p: Pool) -> dict:
    """service -> id, started at, restart count, addresses, for every container of the project."""
    out = {}
    names = docker('ps', '-a', '--filter', f'label=com.docker.compose.project={p.pool_name}', '--format', '{{.ID}}|{{.Label "com.docker.compose.service"}}').stdout.split()
    for line in names:
        cid, svc = line.split('|')
        f = docker('inspect', '-f', '{{.Id}}|{{.State.StartedAt}}|{{.State.Status}}|{{.RestartCount}}|{{range $k,$v := .NetworkSettings.Networks}}{{$v.IPAddress}} {{end}}', cid).stdout.strip().split('|')
        out[svc] = {'id': f[0][:12], 'started': f[1], 'state': f[2], 'ip': f[4].strip()}
    return out


def snap_diff(a: dict, b: dict) -> dict:
    return {'recreated': sorted(s for s in a if s in b and a[s]['id'] != b[s]['id']),
            'restarted (same container, new start time)': sorted(s for s in a if s in b and a[s]['id'] == b[s]['id'] and a[s]['started'] != b[s]['started']),
            'address changed': {s: [a[s]['ip'], b[s]['ip']] for s in a if s in b and a[s]['ip'] != b[s]['ip']},
            'gone': sorted(s for s in a if s not in b), 'new': sorted(s for s in b if s not in a)}


def exec_in(p: Pool, svc: str, *cmd, check=True, text=True, **kw):
    cid = docker('ps', '-q', '--filter', f'label=com.docker.compose.project={p.pool_name}', '--filter', f'label=com.docker.compose.service={svc}').stdout.split()
    if not cid:
        raise RuntimeError(f'no running {svc}')
    return subprocess.run(['docker', 'exec', cid[0], *cmd], capture_output=True, text=text, check=False, **kw)


def running_digest(p: Pool, svc: str) -> str | None:
    """sha256 of the executable of PID 1 in the container (not of the bind-mounted path: the path can show a newer file than the process runs)."""
    try:
        r = exec_in(p, svc, 'sha256sum', '/proc/1/exe')
        return r.stdout.split()[0][:16] if r.returncode == 0 and r.stdout.strip() else None
    except Exception:  # noqa: BLE001
        return None


def container_file_digest(p: Pool, svc: str, path: str) -> str | None:
    try:
        r = exec_in(p, svc, 'cat', path, text=False)
        return sha(r.stdout)[:16] if r.returncode == 0 else None
    except Exception:  # noqa: BLE001
        return None


def compose(p: Pool, *args, check=True):
    files = re.findall(r'--compose-file[= ](\S+)', '\n'.join(l for l in p.unit_text.splitlines() if not l.lstrip().startswith('#')))
    cmd = ['docker', 'compose', '-p', p.pool_name]
    for f in files:
        cmd += ['-f', f]
    return sh([*cmd, *args], check=check, cwd=str(p.root / 'deploy/compose'))


def keeper_view(p: Pool) -> dict:
    """The keeper's own picture, from its metrics port: per tended service whole/not, the last reconcile outcome."""
    try:
        c = http.client.HTTPConnection('127.0.0.1', p.ports['metrics'], timeout=3)
        c.request('GET', '/metrics')
        text = c.getresponse().read().decode()
        c.close()
    except Exception as exc:  # noqa: BLE001
        return {'error': type(exc).__name__}
    keep = [l for l in text.splitlines() if l and not l.startswith('#') and re.search(r'whole|in_sync|reconcile|restore|forget|restart', l)]
    return {'metrics lines': keep[:24]}


def keeper_log(p: Pool, since: int = 0) -> list[str]:
    f = p.work / f'{p.name}.keeper.log'
    if not f.exists():
        return []
    return f.read_text(errors='replace').splitlines()[since:]


def keeper_log_len(p: Pool) -> int:
    return len(keeper_log(p))


def keeper_events(lines: list[str]) -> list[dict]:
    """One entry per reconcile line the keeper wrote: time, condition, what it did (action, repaired), the outcome of the comparison with the published
    configuration, and the addresses of the services it tends (a change in them is what makes it forget the pinned address and restart the gateway)."""
    out = []
    for l in lines:
        try:
            j = json.loads(l)
        except Exception:  # noqa: BLE001
            out.append({'raw': l[:160]})
            continue
        rec = j.get('reconcile') or {}
        out.append({'time': j.get('time'), 'condition': j.get('condition'), 'why': j.get('why'), 'action': j.get('action'), 'repaired': j.get('repaired'),
                    'outcome': rec.get('outcome'), 'restarted': rec.get('restarted'), 'error': j.get('error'),
                    'tended': {t['service']: [a for c in t.get('containers', []) for a in c.get('addresses', [])] for t in j.get('tended') or []}})
    return out


# ---------------------------------------------------------------------------------------------------------------- probes
def gap_runs(results: list, t0: float, interval=0.25) -> list[dict]:
    """Runs of consecutive answers that are not 200: start (s after t0), duration (first to last bad probe + one interval), count, answers."""
    runs, cur = [], None
    for t, s in results:
        if s == 200:
            cur = None
            continue
        if cur is None:
            cur = {'start': round(t - t0, 2), 'last': t, 'n': 0, 'answers': {}}
            runs.append(cur)
        cur['last'] = t
        cur['n'] += 1
        cur['answers'][str(s)] = cur['answers'].get(str(s), 0) + 1
    for r in runs:
        r['duration'] = round(r['last'] - (t0 + r['start']) + interval, 2)
        del r['last']
    return runs


def probe_report(pr, t0: float) -> dict:
    counts: dict = {}
    for _, s in pr.results:
        counts[str(s)] = counts.get(str(s), 0) + 1
    return {'probes': len(pr.results), 'answers': counts, 'gaps': gap_runs(pr.results, t0)}


# ---------------------------------------------------------------------------------------------------------------- operator ports (what the console does)
class _Conn(http.client.HTTPSConnection):
    def __init__(self, port, ctx, name, timeout=10):
        super().__init__(name or 'localhost', port, timeout=timeout, context=ctx)
        self._port, self._name = port, name or 'localhost'

    def connect(self):
        sock = socket.create_connection(('127.0.0.1', self._port), self.timeout)
        self.sock = self._context.wrap_socket(sock, server_hostname=self._name)


def ops_call(env: Env, p: Pool, port: int, name: str, method: str, path: str, body=None) -> tuple:
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    ctx.minimum_version = ssl.TLSVersion.TLSv1_2
    if name is None:   # gateway-authz's certificate has a URI name only: check the chain, not a host name
        ctx.check_hostname = False
    ctx.load_verify_locations(str(p.root / 'pki/ca.crt'))
    ctx.load_cert_chain(str(env.opsdir / 'console.crt'), str(env.opsdir / 'console.key'))
    c = _Conn(port, ctx, name)
    try:
        raw = None if body is None else json.dumps(body)
        c.request(method, path, body=raw, headers={'Content-Type': 'application/json'} if raw else {})
        r = c.getresponse()
        text = r.read().decode('utf-8', 'replace')
        try:
            return r.status, json.loads(text)
        except ValueError:
            return r.status, text
    except Exception as exc:  # noqa: BLE001
        return None, f'{type(exc).__name__}: {exc}'
    finally:
        c.close()


# ---------------------------------------------------------------------------------------------------------------- building the pools from the OLD bundle
def spec_two_backends() -> dict:
    spec = ur.ingress_spec()
    spec['pool']['notes'] = 'Rehearsal of the ADR-0035 upgrade. Not a product value.'
    b = dict(spec['backends'][0])
    b.update({'key': 'shop', 'backend_service_ref': 'service:rehearsal/shop', 'hostname': 'shop.ingress.example', 'audiences': ['aud-shop'], 'upstream_sni': SNI_SHOP})
    spec['backends'].append(b)
    r = dict(spec['routes'][0])
    r.update({'intent_id': 'gwi-shop-items', 'route_id': 'shop-items', 'backend': 'shop', 'api_asset_ref': 'apiasset:rehearsal/shop'})
    spec['routes'].append(r)
    return spec


def finish_install(env: Env, p: Pool, bundle: Path, extra_after_layout=None):
    """layout, (files the operator puts in place), config, start, units, keeper: the host as the old bundle left it."""
    p.install(bundle, 'layout')
    if extra_after_layout:
        extra_after_layout()
    p.fix_logd_address(env.logd_port)
    p.install(bundle, 'config')
    r = p.install(bundle, 'start', check=False)
    if r.returncode:
        rig.die(f'old start of {p.name} failed\n{r.stdout[-1500:]}\n{r.stderr[-1500:]}')


def units_and_keeper(env: Env, p: Pool, bundle: Path, tag: str):
    d = env.work / f'units-{tag}-{p.name}'
    p.install(bundle, 'units', str(d))
    p.unit_text = (d / f'{p.pool_name}-keep.service').read_text()
    p.start_keeper(d)
    time.sleep(3)


def build_ingress(env: Env) -> Pool:
    w = env.work
    docker('network', 'create', APP_NET, check=False)
    for n, alias in ((f'{NAME}-app-a', 'bridged-app'), (f'{NAME}-app-b', 'bridged-shop')):
        docker('rm', '-f', n, check=False)
        docker('run', '-d', '--name', n, '--network', APP_NET, '--network-alias', alias, '-u', f'{os.getuid()}:{os.getgid()}', '-v', f'{w}/app.py:/app.py:ro', ur.TOOLS_IMAGE, 'python', '/app.py')
    p = Pool(w, 'ingress', 'ingress')
    p.pool_name = f'{NAME}-ingress'
    p.ports['authz_ops'] = rig.free_port()
    (w / 'ingress-spec.json').write_text(json.dumps(spec_two_backends(), indent=1))
    (w / 'ingress-bridge.json').write_text(json.dumps({'listen_port': 9443, 'gateway_name': BRIDGE_NAME, 'backends': [
        {'key': 'app', 'server_name': SNI_APP, 'upstream': 'bridged-app:8000', 'host_header': 'app.example', 'network': APP_NET},
        {'key': 'shop', 'server_name': SNI_SHOP, 'upstream': 'bridged-shop:8000', 'host_header': 'shop.example', 'network': APP_NET}]}, indent=1))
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
        env.logd_start('ingress,sfintl,wanbexpress', f"ingress {(p.root / 'secrets/otlp-token').read_text().strip()}\n", 'old')

    finish_install(env, p, env.old, after_layout)
    units_and_keeper(env, p, env.old, 'old')
    p.tokens = {'app': env.keys.token(subject='rehearsal-caller', tenant='tenant-r', iss=ISSUER, aud='aud-app'),
                'shop': env.keys.token(subject='rehearsal-caller', tenant='tenant-r', iss=ISSUER, aud='aud-shop')}
    return p


def build_sfintl(env: Env) -> Pool:
    w = env.work
    app = {'app_key': 'APPKEY-R', 'app_secret': 'APPSECRET-R-0123456789', 'encoding_aes_key': 'A' * 43, 'api_username': 'user1'}
    (w / 'sf-state.json').write_text(json.dumps({'admin_secret': 'adm', 'token_lifetime_seconds': 7200, 'apps': [app]}))
    env.procs.append(subprocess.Popen(['python3', str(ROOT / 'tests/integration/sfintl/mock_sfintl.py'), '--port', str(env.mock_port), '--host', '0.0.0.0', '--state', str(w / 'sf-state.json')],
                                      stdout=open(w / 'sf-mock.log', 'wb'), stderr=subprocess.STDOUT))
    (w / 'pdp.py').write_text(ur.PDP_STUB)
    env.procs.append(subprocess.Popen(['python3', str(w / 'pdp.py'), str(env.pdp_port)], stdout=subprocess.DEVNULL, stderr=subprocess.STDOUT))
    time.sleep(1.0)
    p = Pool(w, 'sfintl', 'egress')
    p.pool_name = f'{NAME}-sfintl'
    p.ports['authz_ops'] = rig.free_port()
    ur.setup_sfintl(p, env.logd_port, env.mock_port, env.pdp_port)
    with open(p.site, 'a') as f:
        f.write(f"OTLP_ADDR={env.host_ip}:{env.otlp_port}\nOTLP_STDOUT=syslog\nOPS_CA_FILE={env.opsdir / 'ops-ca.crt'}\nOPS_AUTHZ_PORT={p.ports['authz_ops']}\n")

    def after_layout():
        shutil.copy(env.keys.jwks, p.root / 'pool/tls/jwks.json')
        ur.sf_authz_files(p, app, env.mock_port, 'tenant-r', 'client-r', 'acct-r')
        env.logd_start('ingress,sfintl,wanbexpress', f"sfintl {(p.root / 'secrets/otlp-token').read_text().strip()}\n", 'old')

    finish_install(env, p, env.old, after_layout)
    units_and_keeper(env, p, env.old, 'old')
    p.units_dir = env.work / f'units-old-{p.name}'
    p.tokens = {'good': env.keys.token(subject='client-r', tenant='tenant-r', iss=ISSUER), 'bad': env.keys.token(subject='client-r', tenant='tenant-r', iss=ISSUER, valid=False)}
    return p


def build_fabric(env: Env) -> fp.FabricPool:
    """The WanbExpress pool published by gateway-fabric, as fabric_otlp_rehearsal.py builds it (old bundle, two intents ACTIVE), plus the operator overlay."""
    w = env.work
    (w / 'carrier.py').write_text(fp.CARRIER_SCRIPT)
    (w / 'pdp.py').write_text(ur.PDP_STUB)
    env.procs.append(subprocess.Popen(['python3', str(w / 'pdp.py'), str(env.pdp_port)], stdout=subprocess.DEVNULL, stderr=subprocess.STDOUT))
    time.sleep(0.8)
    env.old_l = fp.localize(env.old, w / 'bundles/old', w / 'carrier.py')
    env.new_l = fp.localize(env.new, w / 'bundles/new', w / 'carrier.py')
    p = fp.FabricPool(w, 'up', env.host_ip, env.logd_port, fp.CARRIER_PORT, env.pdp_port)
    p.pool_name = f'{NAME}-wanb'
    p.ports['authz_ops'] = rig.free_port()
    p.write_site(OPS_CA_FILE=str(env.opsdir / 'ops-ca.crt'), OPS_AUTHZ_PORT=str(p.ports['authz_ops']))
    p.make_fabric_client()
    env.logd_start('ingress,sfintl,wanbexpress', 'ingress aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n', 'old')   # OTLP is not used by this pool; the syslog side is
    p.install(env.old_l, 'layout')
    p.authz_files(env.old_l, env.keys.jwks)
    p.fix_logd_address(env.logd_port)
    p.install(env.old_l, 'config')
    p.install(env.old_l, 'fabric')
    p.install(env.old_l, 'start')
    p.install(env.old_l, 'units', str(w / 'units-old'))
    fu = p.F / 'units'
    p.units_dir = fu
    p.unit_text = (fu / f'{p.pool_name}-keep.service').read_text()
    p.start_fabric_proc(fu)
    p.start_keeper(fu)
    time.sleep(3)
    for route, key in ((p.route('parcels.create', 'POST'), 'fabric-parcels-create-0001'), (p.route('whoami.get', 'GET'), 'fabric-whoami-0001')):
        st, body, view = p.publish(route, key, 'fabric-release:' + key)
        assert st == 202 and view.get('state') == 'ACTIVE', (st, body, view)
    return p


# ---------------------------------------------------------------------------------------------------------------- what callers do
def make_probers(env: Env, p: Pool, kind: str) -> list:
    if kind == 'ingress':
        prs = [Prober(p.ports['callers'], '/app/v1/items', {'Authorization': 'Bearer ' + p.tokens['app']}),
               Prober(p.ports['callers'], '/shop/v1/items', {'Authorization': 'Bearer ' + p.tokens['shop']})]
        prs[0].name_, prs[1].name_ = 'app', 'shop'
    elif kind == 'sfintl':
        body = json.dumps({'apiUsername': 'user1', 'customerOrderNo': 'PROBE'}).encode()
        prs = [Prober(p.ports['callers'], '/providers/sfintl/v1/agent-number-queries',
                      {'Host': p.caller_host, 'Authorization': 'Bearer ' + p.tokens['good'], 'Content-Type': 'application/json'}, 'POST', body)]
        prs[0].name_ = 'sfintl'
    else:
        h = {'Host': fp.CALLER_HOST, 'Authorization': 'Bearer ' + p.token(env.keys), 'X-Provider-Account': fp.ACCOUNT, 'Accept': 'application/json'}
        prs = [Prober(p.ports['callers'], '/providers/wanbexpress/v1/whoami', h, 'GET')]
        prs[0].name_ = 'whoami'
    for pr in prs:
        pr.start()
    env.probers = prs
    return prs


def smoke(env: Env, p: Pool, kind: str) -> dict:
    out = {}
    port = p.ports['callers']
    if kind == 'ingress':
        out['GET /app/v1/items'] = http_call(port, 'GET', '/app/v1/items', {'Authorization': 'Bearer ' + p.tokens['app']})[0]
        out['GET /shop/v1/items'] = http_call(port, 'GET', '/shop/v1/items', {'Authorization': 'Bearer ' + p.tokens['shop']})[0]
        out['POST /app/v1/items'] = http_call(port, 'POST', '/app/v1/items', {'Authorization': 'Bearer ' + p.tokens['app'], 'Content-Type': 'application/json'}, b'{"a":1}')[0]
        out['no token'] = http_call(port, 'GET', '/app/v1/items', {})[0]
        burst = env.keys.token(subject='burst-caller', tenant='tenant-r', iss=ISSUER, aud='aud-app')
        codes = [http_call(port, 'GET', '/app/v1/items', {'Authorization': 'Bearer ' + burst})[0] for _ in range(60)]
        out['60 quick requests from one caller'] = {str(c): codes.count(c) for c in sorted(set(codes))}
    elif kind == 'sfintl':
        out.update(ur.sf_traffic(p, env.keys))
    else:
        out['whoami'] = p.call(env.keys, 'GET', '/providers/wanbexpress/v1/whoami')
        out['invalid token'] = p.call(env.keys, 'GET', '/providers/wanbexpress/v1/whoami', valid=False)
    return out


def app_stats() -> dict:
    out = {}
    for n in ('a', 'b'):
        r = subprocess.run(['docker', 'exec', f'{NAME}-app-{n}', 'python', '-c',
                            "import urllib.request;print(urllib.request.urlopen('http://127.0.0.1:8000/__stats').read().decode())"], capture_output=True, text=True)
        try:
            out[n] = json.loads(r.stdout)
        except Exception:  # noqa: BLE001
            out[n] = {'error': r.stderr[-100:]}
    return out


def short_load(env: Env, p: Pool, seconds=6, workers=16) -> dict:
    """A short load through the front on /app: 16 workers, each its own caller (so the per-caller bucket does not stop it), as fast as they get answers.
    Returns requests sent, answers, and how many requests and connections the application saw (its own counters)."""
    tokens = [env.keys.token(subject=f'load-{i}', tenant='tenant-r', iss=ISSUER, aud='aud-app') for i in range(workers)]
    before = app_stats()['a']
    counts: dict = {}
    lock = threading.Lock()
    stop = time.time() + seconds

    def worker(tok):
        c = http.client.HTTPConnection('127.0.0.1', p.ports['callers'], timeout=10)
        while time.time() < stop:
            try:
                c.request('GET', '/app/v1/items', headers={'Authorization': 'Bearer ' + tok})
                r = c.getresponse(); r.read()
                s = r.status
            except Exception as exc:  # noqa: BLE001
                s = type(exc).__name__
                c.close(); c = http.client.HTTPConnection('127.0.0.1', p.ports['callers'], timeout=10)
            with lock:
                counts[str(s)] = counts.get(str(s), 0) + 1
    ts = [threading.Thread(target=worker, args=(t,)) for t in tokens]
    [t.start() for t in ts]
    [t.join() for t in ts]
    time.sleep(1.5)
    after = app_stats()['a']
    sent = sum(counts.values())
    reqs, conns = after['requests'] - before['requests'], after['connections'] - before['connections'] - 1   # -1: the stats call itself
    return {'seconds': seconds, 'sent': sent, 'answers': counts, 'application: requests answered': reqs, 'application: connections accepted': conns,
            'connections per 100 requests': round(100 * conns / max(1, reqs), 1)}


# ---------------------------------------------------------------------------------------------------------------- state that must survive
def authz_server_name(p: Pool):
    return None


def put_state(env: Env, p: Pool, kind: str) -> dict:
    """Things a restart must not lose (limiter: a block-list entry; authz: a revocation and an operation ban), and things it must lose (buckets)."""
    out = {}
    if kind == 'ingress':
        port, name = p.ports['limiter_admin'], 'gateway-limiter.idp.test'
        out['block POST'] = ops_call(env, p, port, name, 'POST', '/v1/ops/blocks', {'kind': 'subject', 'value': 'blocked-caller', 'reason': 'upgrade rehearsal', 'by': 'rehearsal'})[0]
        for i in range(30):   # 30 callers, one bucket each (the per-caller rule keys on backend and subject)
            t = env.keys.token(subject=f'bucket-{i}', tenant='tenant-r', iss=ISSUER, aud='aud-app')
            http_call(p.ports['callers'], 'GET', '/app/v1/items', {'Authorization': 'Bearer ' + t})
    else:
        port, name = p.ports['authz_ops'], authz_server_name(p)
        op = 'labels.print' if kind == 'sfintl' else 'parcels.create'   # an operation the probes do not use
        out[f'operation ban {op} POST'] = ops_call(env, p, port, name, 'POST', '/v1/egress/operation-bans', {'operation_id': op, 'banned': True, 'reason': 'upgrade rehearsal'})
    return out


def read_state(env: Env, p: Pool, kind: str) -> dict:
    out = {}
    if kind == 'ingress':
        port, name = p.ports['limiter_admin'], 'gateway-limiter.idp.test'
        st, body = ops_call(env, p, port, name, 'GET', '/v1/ops/blocks')
        out['blocks'] = [(b.get('kind'), b.get('value')) for b in (body.get('blocks') if isinstance(body, dict) else body or [])] if st == 200 else [st, str(body)[:120]]
        st, body = ops_call(env, p, port, name, 'GET', '/v1/ops/limits')
        if st == 200 and isinstance(body, dict):
            out['limits version'] = body.get('version')
            out['buckets'] = next((v for k, v in body.items() if 'bucket' in k.lower()), None) if not isinstance(body.get('buckets'), (int, float)) else body['buckets']
        blocked = env.keys.token(subject='blocked-caller', tenant='tenant-r', iss=ISSUER, aud='aud-app')
        out['request of the blocked caller'] = http_call(p.ports['callers'], 'GET', '/app/v1/items', {'Authorization': 'Bearer ' + blocked})[0]
    else:
        port, name = p.ports['authz_ops'], authz_server_name(p)
        st, body = ops_call(env, p, port, name, 'GET', '/v1/egress/revocations')
        out['revocations'] = body if st == 200 else [st, str(body)[:160]]
        st, body = ops_call(env, p, port, name, 'GET', '/v1/egress/operation-bans')
        out['operation bans'] = body if st == 200 else [st, str(body)[:160]]
        for f in sorted((p.root / 'authz/state').glob('*')):
            out[f'file {f.name}'] = sha_file(f)[:12] if f.is_file() else 'dir'
    return out


def one_call(env: Env, p: Pool, kind: str) -> int:
    if kind == 'sfintl':
        return http_call(p.ports['callers'], 'POST', '/providers/sfintl/v1/agent-number-queries',
                         {'Host': p.caller_host, 'Authorization': 'Bearer ' + p.tokens['good'], 'Content-Type': 'application/json'},
                         json.dumps({'apiUsername': 'user1', 'customerOrderNo': 'X'}).encode())[0]
    return p.call(env.keys, 'GET', '/providers/wanbexpress/v1/whoami')


def revocation_survives(env: Env, p: Pool, kind: str) -> dict:
    """Revoke the account the callers use, restart gateway-authz (new binary), read the table, call, restore. The state directory is what carries it."""
    port = p.ports['authz_ops']
    account = 'acct-r' if kind == 'sfintl' else fp.ACCOUNT
    out = {'revoke': ops_call(env, p, port, None, 'POST', '/v1/egress/revocations', {'account_id': account, 'revoked': True, 'reason': 'upgrade rehearsal'})[0]}
    out['a call while revoked'] = one_call(env, p, kind)
    compose(p, 'restart', 'gateway-authz')
    for _ in range(40):
        st = ops_call(env, p, port, None, 'GET', '/v1/egress/revocations')
        if st[0] == 200:
            break
        time.sleep(0.25)
    out['table after the restart'] = st[1]
    out['a call after the restart (still revoked)'] = one_call(env, p, kind)
    out['restore'] = ops_call(env, p, port, None, 'POST', '/v1/egress/revocations', {'account_id': account, 'revoked': False, 'reason': 'upgrade rehearsal'})[0]
    out['a call after the restore'] = one_call(env, p, kind)
    return out


# ---------------------------------------------------------------------------------------------------------------- evidence of what is running
def evidence(env: Env, p: Pool, kind: str, bundle: Path) -> dict:
    """The files the pool should be running (the bundle's), against what the containers run: the binary of PID 1 (not the bind-mounted path), the nginx
    files, worker_connections of the running nginx (`nginx -T`)."""
    svc = 'gateway-limiter' if kind == 'ingress' else 'gateway-authz'
    want_bin = sha_file(bundle / 'bin' / svc)[:16]
    out = {'bundle': (bundle / 'SOURCE').read_text().split()[3], f'{svc} in the bundle': want_bin, f'{svc} on disk (pool bin/)': sha_file(p.root / 'bin' / svc)[:16],
           f'{svc} running (PID 1 executable)': running_digest(p, svc)}
    out['running binary is the bundle\'s'] = out[f'{svc} running (PID 1 executable)'] == want_bin
    C = p.root / 'deploy/compose'
    confs = [('front', '/etc/front/nginx.conf', C / ('ingress-front.nginx.conf' if kind == 'ingress' else 'front.nginx.conf'))]
    if kind == 'ingress':
        confs.append(('backend-bridge', '/etc/backend-bridge/nginx.conf', C / 'backend-bridge.nginx.conf'))
    for s, inside, disk in confs:
        d_in, d_disk = container_file_digest(p, s, inside), sha_file(disk)[:16]
        r = exec_in(p, s, 'nginx', '-T', '-c', inside)
        wc = re.findall(r'worker_connections\s+(\d+)', r.stdout + r.stderr)
        rl = re.findall(r'worker_rlimit_nofile\s+(\d+)', r.stdout + r.stderr)
        out[s] = {'file in container == file on disk': d_in == d_disk, 'worker_connections (nginx -T)': wc, 'worker_rlimit_nofile': rl,
                  'keepalive in upstream': len(re.findall(r'\bkeepalive\s+\d+', r.stdout)) if s == 'backend-bridge' else None}
    out['releases'] = releases(p)
    out['keeper'] = keeper_view(p)
    return out


# ---------------------------------------------------------------------------------------------------------------- the steps
class Phase:
    def __init__(self, env: Env, p: Pool, kind: str, label: str):
        self.env, self.p, self.kind, self.label = env, p, kind, label
        self.steps: list[dict] = []
        self.cur = snap(p)
        self.t_probe0 = None

    def step(self, label: str, fn):
        t0 = time.time()
        res = fn()
        t1 = time.time()
        after = snap(self.p)
        rec = {'step': label, 'from': t0, 'to': t1, 'seconds': round(t1 - t0, 2), 'containers': snap_diff(self.cur, after)}
        if res is not None:
            rec['result'] = res
        self.cur = after
        self.steps.append(rec)
        print(f'   [{label}] {rec["seconds"]} s  {json.dumps(rec["containers"], ensure_ascii=False)[:400]}', flush=True)
        return after


def forget(p: Pool):
    r = compose(p, 'run', '--rm', '--no-deps', 'egress', 'forget', check=False)
    return (r.stdout + r.stderr).strip()[-160:]


def service_names(kind: str) -> tuple[list[str], str]:
    svc = 'gateway-limiter' if kind == 'ingress' else 'gateway-authz'
    return (['front', 'backend-bridge', svc] if kind == 'ingress' else ['front', svc]), svc


def patched_bundle(env: Env) -> Path:
    """A copy of the new bundle whose install.sh `start` also compares the limiter / authz binary (conf_sync): the change this script measures. Copy only."""
    dst = env.work / 'bundle-new-patched'
    if not dst.exists():
        sh(['cp', '-a', '--reflink=auto', str(env.new), str(dst)])
    f = dst / 'install/install.sh'
    t = f.read_text()
    marker = '  # 操作员 CA 换了（单文件挂载钉 inode）才重建'
    assert marker in t
    add = ('  # (patched copy, rehearsal) 二进制也比：宿主机上的新二进制换进 $ROOT/bin 之后，在跑的容器看的还是旧的\n'
           '  if [ "$KIND" = ingress ]; then conf_sync gateway-limiter "$ROOT/bin/gateway-limiter=/usr/local/bin/gateway-limiter"\n'
           '  else conf_sync gateway-authz "$ROOT/bin/gateway-authz=/usr/local/bin/gateway-authz"; fi\n')
    f.write_text(t.replace(marker, add + marker, 1))
    (env.work / 'install.sh.patch').write_text(sh(['diff', '-u', str(env.new / 'install/install.sh'), str(f)], check=False).stdout)
    return dst


def run_method(env: Env, ph: Phase, bundle: Path, method: str, keeper_running: bool):
    p, kind = ph.p, ph.kind
    svcs, svc = service_names(kind)
    fabric = kind == 'fabric'
    use_bundle = patched_bundle(env) if method == 'patched-start' and bundle == env.new else bundle
    if fabric:
        bundle = env.new_l if bundle == env.new else env.old_l
        use_bundle = bundle
    k0 = keeper_log_len(p)
    if not keeper_running:
        ph.step('stop keeper', p.stop_keeper)
    def do_layout():
        p.install(use_bundle, 'layout')
        p.fix_logd_address(env.logd_port)

    ph.step('layout', do_layout)
    ph.step('config', lambda: p.install(use_bundle, 'config') and None)

    def run_start(extra=()):
        r = p.install(use_bundle, 'start', *extra, env={'NOTE': 'adr-0035 rehearsal'}, check=False)
        return {'exit': r.returncode, 'tail': (r.stdout + r.stderr).strip().splitlines()[-6:]}

    def after_ops(need_forget: bool | None = None):
        """`egress forget` when an address changed in the step before (or always, if need_forget)."""
        last = ph.steps[-1]['containers']
        if method == 'forgetless-restart':
            return None
        ph.step('egress forget' + (' (an address changed)' if last['address changed'] else ' (no address changed)'), lambda: forget(p))
        return None

    if method == 'start-only':
        ph.step('start', run_start)
    elif method in ('start+restart', 'start+recreate'):
        ph.step('start', run_start)
        if method == 'start+restart':
            ph.step(f'docker compose restart {svc}', lambda: compose(p, 'restart', svc) and None)
        else:
            ph.step(f'up -d --force-recreate --no-deps {svc}', lambda: compose(p, 'up', '-d', '--force-recreate', '--no-deps', svc) and None)
        after_ops()
    elif method in ('restart-all', 'forgetless-restart'):
        ph.step(f'docker compose restart {" ".join(svcs)}', lambda: compose(p, 'restart', *svcs) and None)
        after_ops()
    elif method == 'recreate-all':
        ph.step(f'up -d --force-recreate --no-deps {" ".join(svcs)}', lambda: compose(p, 'up', '-d', '--force-recreate', '--no-deps', *svcs) and None)
        after_ops()
    elif method == 'patched-start':
        ph.step('start (patched: also compares the binary)', run_start)
        ph.step('start again (nothing differs now)', run_start)
    elif method == 'stability':
        # not an upgrade: does a restart or a recreate hand the containers other addresses? (the pinned egress rules and the gateway's own resolution keep the old ones)
        def loop(name, fn, n=8):
            changed = 0
            for _ in range(n):
                a = snap(p)
                fn()
                b = snap(p)
                changed += 1 if snap_diff(a, b)['address changed'] else 0
            return f'{name}: {changed} of {n} rounds changed an address'
        pinned = [x for x in svcs if x != 'front']
        ph.step('restart, all in one command x8', lambda: loop('restart together', lambda: compose(p, 'restart', *svcs)))
        ph.step('restart, one command per service x8', lambda: loop('restart one by one', lambda: [compose(p, 'restart', x) for x in svcs]))
        ph.step('recreate, all in one command x8', lambda: loop('recreate together', lambda: compose(p, 'up', '-d', '--force-recreate', '--no-deps', *svcs)))
        ph.step('recreate, one command per service x8', lambda: loop('recreate one by one', lambda: [compose(p, 'up', '-d', '--force-recreate', '--no-deps', x) for x in svcs]))
    elif method.startswith('swap-drill:'):
        # recreate the pinned services together until two of them swap addresses (it happens: 4 rounds of 8 in `stability`), then repair one way:
        #   forget                  `egress forget` only
        #   forget+gateway          `egress forget`, then restart the agentgateway container (what the keeper does: forget+stop+start)
        #   keeper                  nothing by hand, keeper left running (use --keeper-running), wait for its next look (60 s)
        variant = method.split(':', 1)[1]

        def until_swapped():
            for i in range(1, 13):
                a = snap(p)
                compose(p, 'up', '-d', '--force-recreate', '--no-deps', *svcs)
                if snap_diff(a, snap(p))['address changed']:
                    return f'addresses changed in round {i}'
            return 'no address changed in 12 rounds'
        ph.step('recreate together until two addresses swap', until_swapped)
        if variant == 'forget':
            ph.step('egress forget', lambda: forget(p))
        elif variant == 'forget+gateway':
            ph.step('egress forget', lambda: forget(p))
            ph.step('docker compose restart agentgateway', lambda: compose(p, 'restart', 'agentgateway') and None)
        elif variant == 'keeper':
            ph.step('wait for the keeper (75 s)', lambda: time.sleep(75))
        else:
            raise SystemExit(variant)
    elif method == 'force-start':
        ph.step('start (no flag: must refuse)', run_start)
        cfg0 = p.live() if fabric else None
        ph.step('start --force-hand-snapshot', lambda: run_start(('--force-hand-snapshot',)))
        ph.step('after the forced start', lambda: {'live config before': cfg0, 'live config after': p.live() if fabric else None})
    else:
        raise SystemExit(f'unknown method {method}')
    if not keeper_running:
        ph.step('start keeper', lambda: p.start_keeper(p.units_dir))
    ph.keeper_log = lambda: keeper_log(p, k0)


# ---------------------------------------------------------------------------------------------------------------- one phase (forward or back) and the report
def run_phase(env: Env, p: Pool, kind: str, bundle: Path, method: str, label: str, keeper_running: bool) -> dict:
    prs = make_probers(env, p, kind)
    time.sleep(3)
    t_p0 = prs[0].results[0][0]
    ph = Phase(env, p, kind, label)
    live0 = p.live() if kind == 'fabric' else None
    run_method(env, ph, bundle, method, keeper_running)
    time.sleep(8)    # the keeper's first look after it was started, and the tail of the probes
    for pr in prs:
        pr.stop.set()
    for pr in prs:
        pr.join(timeout=8)
    out = {'label': label, 'method': method, 'keeper left running during the swap': keeper_running}
    steps = []
    for s in ph.steps:
        r = {'step': s['step'], 'starts at (s)': round(s['from'] - t_p0, 1), 'seconds': s['seconds'], 'containers': {k: v for k, v in s['containers'].items() if v}}
        if 'result' in s:
            r['result'] = s['result']
        steps.append(r)
    out['steps'] = steps
    out['probes'] = {}
    for pr in prs:
        rep = probe_report(pr, t_p0)
        for g in rep['gaps']:
            g['during'] = [s['step'] for s in ph.steps if s['from'] - 0.3 <= t_p0 + g['start'] <= s['to'] + 0.3]
        out['probes'][pr.name_] = rep
    out['evidence'] = evidence(env, p, kind, bundle)
    out['keeper: its log lines since the swap began'] = keeper_events(ph.keeper_log())
    if kind == 'fabric':
        out['live config before / after'] = [live0, p.live()]
        out['fabric state'] = {'generation': p.state().get('generation'), 'records': len(p.state().get('records', []))}
    env.probers = []
    return out


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--kind', required=True, choices=('ingress', 'sfintl', 'fabric'))
    ap.add_argument('--method', required=True)
    ap.add_argument('--old', required=True, type=Path)
    ap.add_argument('--new', required=True, type=Path)
    ap.add_argument('--work', required=True, type=Path)
    ap.add_argument('--back', action='store_true', help='afterwards go back to the old bundle')
    ap.add_argument('--back-method', default=None, help='default: the same as --method (patched-start goes back with recreate-all)')
    ap.add_argument('--keeper-running', action='store_true', help='do not stop the keeper during the swap')
    ap.add_argument('--keep', action='store_true')
    a = ap.parse_args()
    env = Env(a)
    report = env.report
    kind = a.kind
    try:
        p = {'ingress': build_ingress, 'sfintl': build_sfintl, 'fabric': build_fabric}[kind](env)
        env.p = p
        if kind != 'fabric':
            p.units_dir = env.work / f'units-old-{p.name}'
        say(report, 'host before: bundle', (env.old / 'SOURCE').read_text().strip())
        say(report, 'baseline smoke (old bundle)', smoke(env, p, kind))
        if kind == 'ingress':
            say(report, 'short load before (old bundle)', short_load(env, p))
        say(report, 'state put in (before the swap)', put_state(env, p, kind))
        time.sleep(1)
        say(report, 'state read (before the swap)', read_state(env, p, kind))
        say(report, 'evidence before', evidence(env, p, kind, env.old))
        say(report, f'forward {a.method}', run_phase(env, p, kind, env.new, a.method, 'forward', a.keeper_running))
        say(report, 'smoke after', smoke(env, p, kind))
        say(report, 'state read (after the swap)', read_state(env, p, kind))
        if kind == 'ingress':
            say(report, 'short load after (new bundle)', short_load(env, p))
        else:
            say(report, 'revocation across a gateway-authz restart (new binary)', revocation_survives(env, p, kind))
        if kind == 'fabric' and a.method != 'force-start':
            st, body, view = p.publish(p.route('parcels.create', 'POST'), 'fabric-parcels-update-0002', 'fabric-release:parcels/0002', approval='APPROVAL-SANDBOX-002')
            say(report, 'a Fabric publish after the swap', {'post': st, 'end state': view.get('state'), 'generation': p.state().get('generation'), 'releases': releases(p)})
        if a.back:
            bm = a.back_method or ('recreate-all' if a.method in ('patched-start', 'force-start') else a.method)
            say(report, f'back {bm}', run_phase(env, p, kind, env.old, bm, 'back', a.keeper_running))
            say(report, 'smoke after going back', smoke(env, p, kind))
            say(report, 'state read (after going back)', read_state(env, p, kind))
            if kind == 'ingress':
                say(report, 'short load after going back (old bundle)', short_load(env, p))
    finally:
        (env.work / 'report.json').write_text(json.dumps(report, indent=1, default=str, ensure_ascii=False))
        if not a.keep:
            env.cleanup()
    return 0


if __name__ == '__main__':
    sys.exit(main())

