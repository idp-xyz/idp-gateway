#!/usr/bin/env python3
"""Load test of the ingress pool, on this machine only. Results and what they mean: LOAD.md next to this file.

  load.py --openapi <the application's OpenAPI 3.x document> --work <dir> [--out report.json] [--scenarios A,B,C,D,E,F,G,H] [--quick] [--keep]

What is built: the same ingress pool add_backend_rehearsal.py builds (real install scripts of a bundle made from this worktree; a `standin` backend
(STRIP) and a `myshop` backend (PRESERVE) with the 158 operations mkroutes.py makes from the OpenAPI document; gateway-limiter over mutual TLS;
header-and-body recording over OTLP second stage into gateway-logd; the keeper), with one difference that matters: the application behind the bridge
is tests/integration/ingress/loadapp (Go; counts, does not verify tokens, no fsync per request), not the Python stand-ins, which would be the
bottleneck. The load comes from tests/integration/ingress/loadgen (Go, standard library only; tokens reach it on stdin, never a file).

CPU: every container of the pool and the applications are pinned to cores 0-8 (`docker update --cpuset-cpus`), logd too; the generator and this
script to 9-11. So the pool and the generator together never use more than 12 cores.

Scenarios: A capacity ladder with limits out of the way; B the limiter's own decision latency, and the application reached directly;
C recording on / off, and bodies of 1 KB, 100 KB, 1 MiB; D the starter limits under overload; E 20,000 callers; F a slow application;
G a ten minute soak; H the limiter container and then the gateway container killed under load.
Not in the default list: E3 (the limiter's bucket table alone), K (the bridge's connections to the application: idle race against an application that
closes idle connections after 2 s, with the control that forces the bridge's idle time longer; connection reuse and TIME_WAIT under sustained load).
Everything is torn down at the end whether it passed or not. Docker names all contain `idp-gateway-load`.
"""
from __future__ import annotations

import argparse, http.client, json, os, re, resource, shutil, signal, ssl, statistics, subprocess, sys, threading, time
from collections import Counter
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
sys.path.insert(0, str(HERE))
import add_backend_rehearsal as abr  # noqa: E402
import upgrade_rehearsal as ur  # noqa: E402
from upgrade_rehearsal import docker, sh  # noqa: E402

PROJECT = 'idp-gateway-load'
STANDIN_NET, MYSHOP_NET = f'{PROJECT}-standin-net', f'{PROJECT}-myshop-net'
STANDIN_CT, MYSHOP_CT = f'{PROJECT}-app-standin', f'{PROJECT}-app-myshop'
POOL_CORES, GEN_CORES = '0-8', '9-11'
GO_BIN = '/usr/local/go/bin'
HOST_HEADER = 'api.rehearsal.example'
LIMITS_HIGH = {'version': 'load-high-1', 'rules': [
    {'id': 'per-caller', 'key_dimensions': ['backend', 'subject'], 'max_requests': 1000000, 'window_seconds': 1, 'burst': 1000000},
    {'id': 'per-backend', 'key_dimensions': ['backend'], 'max_requests': 1000000, 'window_seconds': 1}]}
R: dict = {}
SCENARIO_LOG: list = []
BAD: list = []


def say(key: str, value) -> None:
    R[key] = value
    print(f'== {key}: {json.dumps(value, ensure_ascii=False, default=str)[:1200]}', flush=True)


def note(text: str) -> None:
    print(f'-- {text}', flush=True)


def env_noproxy() -> dict:
    return {k: v for k, v in os.environ.items() if 'proxy' not in k.lower()}


# ------------------------------------------------------------------------------------------------------------------------------ resource sampler
def cgroup_dir(cid: str) -> Path | None:
    for base in (Path('/sys/fs/cgroup/system.slice'), Path('/sys/fs/cgroup/docker'), Path('/sys/fs/cgroup')):
        for cand in (base / f'docker-{cid}.scope', base / cid):
            if cand.is_dir():
                return cand
    return None


def short_name(name: str) -> str:
    s = name[len(PROJECT) + 1:] if name.startswith(PROJECT + '-') else name
    return re.sub(r'-1$', '', s)


class Sampler(threading.Thread):
    """Every second: cumulative CPU time (microseconds) and memory of every container named idp-gateway-load*, and of the host processes
    registered with watch_pid (logd, keeper). window() turns the cumulative numbers into cores and MiB."""

    def __init__(self):
        super().__init__(daemon=True)
        self.stop_ev = threading.Event()
        self.rows: list[tuple[float, dict]] = []
        self.ids: dict[str, str] = {}
        self.pids: dict[str, int] = {}
        self.paths: dict[str, Path] = {}
        self.lock = threading.Lock()
        self.last_refresh = 0.0
        self.tw_rows: list[tuple[float, dict]] = []
        self.cpids: dict[str, int] = {}

    def watch_pid(self, name: str, pid: int):
        self.pids[name] = pid

    def refresh(self):
        r = subprocess.run(['docker', 'ps', '--no-trunc', '--filter', f'name={PROJECT}', '--format', '{{.Names}} {{.ID}}'], capture_output=True, text=True)
        ids = {}
        for line in r.stdout.splitlines():
            n, _, i = line.partition(' ')
            ids[short_name(n)] = i
        for n in ('front', 'backend-bridge', 'app-myshop', 'gateway-limiter'):
            if n in ids and (n not in self.cpids or self.ids.get(n) != ids[n]):
                r2_ = subprocess.run(['docker', 'inspect', '-f', '{{.State.Pid}}', ids[n]], capture_output=True, text=True)
                if r2_.stdout.strip().isdigit():
                    self.cpids[n] = int(r2_.stdout.strip())
        self.ids = ids
        self.paths = {n: p for n, i in ids.items() if (p := cgroup_dir(i))}

    def read_one(self, name: str) -> tuple[float, float] | None:
        try:
            p = self.paths[name]
            cpu = None
            for line in (p / 'cpu.stat').read_text().splitlines():
                if line.startswith('usage_usec'):
                    cpu = float(line.split()[1])
            return cpu, float((p / 'memory.current').read_text())
        except (OSError, KeyError, ValueError):
            return None

    def read_pid(self, pid: int) -> tuple[float, float] | None:
        try:
            f = Path(f'/proc/{pid}/stat').read_text().rsplit(')', 1)[1].split()
            ticks = int(f[11]) + int(f[12])
            rss = int(Path(f'/proc/{pid}/statm').read_text().split()[1]) * os.sysconf('SC_PAGE_SIZE')
            return ticks * 1e6 / os.sysconf('SC_CLK_TCK'), float(rss)
        except (OSError, IndexError, ValueError):
            return None

    def run(self):
        while not self.stop_ev.is_set():
            t = time.time()
            if t - self.last_refresh > 3:
                try:
                    self.refresh()
                except Exception:  # noqa: BLE001
                    pass
                self.last_refresh = t
            row = {}
            for n in list(self.paths):
                v = self.read_one(n)
                if v and v[0] is not None:
                    row[n] = v
            for n, pid in list(self.pids.items()):
                v = self.read_pid(pid)
                if v:
                    row[n] = v
            tw = {}
            for n, pid in list(self.cpids.items()):
                try:
                    m = re.search(r'TCP: inuse (\d+) orphan (\d+) tw (\d+)', Path(f'/proc/{pid}/net/sockstat').read_text())
                    if m:
                        tw[n] = int(m.group(3))
                except OSError:
                    pass
            with self.lock:
                self.rows.append((t, row))
                self.tw_rows.append((t, tw))
            self.stop_ev.wait(max(0, 1.0 - (time.time() - t)))

    def window(self, a: float, b: float, skip: float = 0.0) -> dict:
        """per name: cores (mean over the window and the highest 2 s mean), memory MiB at the start, the end and the highest."""
        with self.lock:
            rows = [(t, r) for t, r in self.rows if a + skip <= t <= b]
        out = {}
        names = set().union(*(r.keys() for _, r in rows)) if rows else set()
        for n in sorted(names):
            pts = [(t, r[n]) for t, r in rows if n in r]
            if len(pts) < 3:
                continue
            cpu_total = sum(max(0.0, pts[i + 1][1][0] - pts[i][1][0]) for i in range(len(pts) - 1))
            span = pts[-1][0] - pts[0][0]
            best = 0.0
            for i in range(len(pts) - 2):
                d = pts[i + 2][1][0] - pts[i][1][0]
                if d >= 0:
                    best = max(best, d / 1e6 / (pts[i + 2][0] - pts[i][0]))
            out[n] = {'cores_mean': round(cpu_total / 1e6 / span, 2), 'cores_max_2s': round(best, 2), 'mem_start_mib': round(pts[0][1][1] / 1048576, 1),
                      'mem_end_mib': round(pts[-1][1][1] / 1048576, 1), 'mem_max_mib': round(max(p[1][1] for p in pts) / 1048576, 1)}
        return out

    def time_wait(self, a: float, b: float) -> dict:
        """Highest number of sockets in TIME_WAIT in each container's network namespace during the window."""
        with self.lock:
            rows = [r for t, r in self.tw_rows if a <= t <= b]
        out = {}
        for r in rows:
            for n, v in r.items():
                out[n] = max(out.get(n, 0), v)
        return out

    def series(self, name: str, a: float, b: float, step: int = 1) -> list:
        with self.lock:
            rows = [(t, r[name]) for t, r in self.rows if a <= t <= b and name in r]
        return [[round(t - a, 1), round(m / 1048576, 1)] for t, (_, m) in rows[::step]]


# ------------------------------------------------------------------------------------------------------------------------------ the pool
class HostLogd(ur.LogdProc):
    """gateway-logd the way mkops.py's unit starts it on the host: no --stats-every / --alive-every (the rehearsal helper passes 1s for both, which makes logd
    recompute its pending minutes every second and burns about 1.5 cores of its own: the first run of this test measured that, see LOAD.md)."""

    def __init__(self, work: Path, binary: Path, port: int, pools: str, name: str, extra=()):
        self.dir = work / 'host/ops/logs'
        self.dir.mkdir(parents=True, exist_ok=True)
        self.stderr = work / f'logd-{name}.stderr'
        self.proc = subprocess.Popen([str(binary), 'serve', '--listen', f'[::1]:{port}', '--dir', str(self.dir), '--pools', pools, '--retention-days', '14',
                                      '--max-size', '5GiB', '--dir-mode', '0750', '--file-mode', '0640', *extra], stdout=subprocess.DEVNULL, stderr=open(self.stderr, 'wb'))
        time.sleep(0.8)


class Session:
    """One pool with its applications, logd, keeper, issuer. record=False builds the pool that does not record (RECORD_BODIES=0, no OTLP)."""

    def __init__(self, a, name: str, record: bool, limits: dict):
        a2 = argparse.Namespace(**vars(a))
        a2.work = a.work / name
        self.a, self.name, self.record = a2, name, record
        self.E = abr.Env(a2)
        self.sampler: Sampler | None = None
        self.limits = limits
        self.tokens_cache: dict = {}
        self.spec: dict = {}
        self.plan: list = []
        self.repin_stop = threading.Event()

    # -- spec
    def build_spec(self, frontend_limits: dict | None = None) -> dict:
        E = self.E
        doc = abr.base_spec()
        doc['backends'].append({**abr.MYSHOP_BACKEND, 'route_timeout': '9s'})
        doc['routes'].append({**abr.standin_route('gwi-myshop-placeholder', 'myshop-placeholder', '/zz', ['GET']), 'backend': 'myshop'})
        if frontend_limits:
            doc['pool']['frontend_limits'] = frontend_limits
        seed = E.work / 'seed-spec.json'
        seed.write_text(abr.spec_text(doc))
        out = E.work / 'spec.json'
        r, _ = abr.mkroutes(self.a.openapi.resolve(), seed, out, *abr.SELECT_A, extra=['--report', str(E.work / 'mkroutes-report.json')])
        if r.returncode:
            raise RuntimeError(f'mkroutes: {r.stderr[-800:]}')
        self.spec = json.loads(out.read_text())
        if not self.plan:
            self.plan = abr.plan_requests(json.loads(self.a.openapi.read_text()), self.spec)
        return self.spec

    def bridge_text(self) -> str:
        backends = [{'key': 'standin', 'server_name': 'standin.bridge.idp.test', 'upstream': 'bridged-app:8000', 'host_header': 'standin.example', 'network': STANDIN_NET},
                    {'key': 'myshop', 'server_name': 'myshop.bridge.idp.test', 'upstream': 'api:8000', 'host_header': abr.MYSHOP_HOST_HEADER, 'network': MYSHOP_NET}]
        return json.dumps({'listen_port': 9443, 'gateway_name': 'backend-bridge.idp.test', 'backends': backends}, indent=2) + '\n'

    def start_apps(self):
        E = self.E
        for net in (STANDIN_NET, MYSHOP_NET):
            docker('network', 'create', net, check=False)
        docker('rm', '-f', STANDIN_CT, MYSHOP_CT, check=False)
        shutil.copy(self.a.loadapp, E.apps / 'loadapp')
        uid = f'{os.getuid()}:{os.getgid()}'
        for ct, net, alias in ((STANDIN_CT, STANDIN_NET, 'bridged-app'), (MYSHOP_CT, MYSHOP_NET, 'api')):
            docker('run', '-d', '--name', ct, '--network', net, '--network-alias', alias, '-u', uid, '-v', f'{E.apps}:/apps:ro', '--cpuset-cpus', POOL_CORES,
                   ur.TOOLS_IMAGE, '/apps/loadapp', '-listen', '0.0.0.0:8000')
        time.sleep(1)
        self.app_ip = {'standin': abr.container_ip(STANDIN_CT, STANDIN_NET), 'myshop': abr.container_ip(MYSHOP_CT, MYSHOP_NET)}

    def write_limits(self, doc: dict, live: bool):
        """The limits file the way the install keeps it; live=True also swaps the pool's live file by rename (the limiter stats the file before every decision)."""
        E = self.E
        text = json.dumps(doc, indent=1) + '\n'
        (E.work / 'ingress-limits.json').write_text(text)
        if live:
            live_path = E.p.root / 'limiter/limits.json'
            tmp = live_path.with_name('limits.json.new')
            tmp.write_text(text)
            os.chmod(tmp, 0o644)
            os.replace(tmp, live_path)
        self.limits = doc

    def site_env_fix(self):
        """RECORD_BODIES=0 pool: no OTLP_ADDR and no OTLP_STDOUT, RECORD_BODIES=0 (README 「关掉与打开头与正文的记录」)."""
        site = self.E.p.site
        text = site.read_text()
        text = re.sub(r'^OTLP_ADDR=.*\n', '', text, flags=re.M)
        text = re.sub(r'^OTLP_STDOUT=.*\n', '', text, flags=re.M)
        site.write_text(text + 'RECORD_BODIES=0\n')

    def up(self, frontend_limits: dict | None = None):
        E = self.E
        a = self.a
        E.bundle = abr.build_bundle(E) if not a.bundle else a.bundle.resolve()
        a.bundle = E.bundle
        E.openapi = json.loads(a.openapi.read_text())
        self.write_limits(self.limits, live=False)
        spec_path = E.work / 'ingress-spec.json'
        self.build_spec(frontend_limits)
        spec_path.write_text(abr.spec_text(self.spec))
        (E.work / 'ingress-bridge.json').write_text(self.bridge_text())
        self.start_apps()
        p = E.p = ur.Pool(E.work, 'ingress', 'ingress')
        p.pool_name = PROJECT
        E.front = abr.Front(p.ports['callers'])
        abr.write_site(E)
        if not self.record:
            self.site_env_fix()
        abr.run_install(E, 'layout')
        shutil.copy(E.issuer.jwks, p.root / 'pool/tls/jwks.json')
        if self.record:
            E.tokens = E.work / 'otlp-tokens'
            E.tokens.write_text(f"ingress {(p.root / 'secrets/otlp-token').read_text().strip()}\n")
            E.tokens.chmod(0o600)
            extra = ['--otlp-listen', f'{E.host_ip}:{E.otlp_port}', '--otlp-tokens-file', str(E.tokens)]
        else:
            extra = []
        E.logd = HostLogd(E.work, E.bundle / 'ops/bin/gateway-logd', E.logd_port, 'ingress', 'load', extra=extra)
        abr.run_install(E, 'config')
        r = abr.run_install(E, 'start')
        abr.run_install(E, 'units', str(E.work / 'units'))
        p.start_keeper(E.work / 'units')
        self.sampler = Sampler()
        self.sampler.watch_pid('logd', E.logd.proc.pid)
        self.sampler.watch_pid('keeper', p.keeper.pid)
        self.sampler.start()
        self.pin_all()
        self.repin_thread = threading.Thread(target=self.repin_loop, daemon=True)
        self.repin_thread.start()
        subprocess.run(['taskset', '-cp', POOL_CORES, str(E.logd.proc.pid)], capture_output=True)
        time.sleep(4)
        return r

    def containers(self) -> list[str]:
        return [n for n in docker('ps', '--filter', f'name={PROJECT}', '--format', '{{.Names}}').stdout.split()]

    def pin_all(self):
        names = self.containers()
        if names:
            docker('update', '--cpuset-cpus', POOL_CORES, *names, check=False)

    def repin_loop(self):
        """Containers the keeper recreates (scenario H) come without the cpuset: pin them again within a second or two."""
        seen = {}
        while not self.repin_stop.wait(1.0):
            try:
                ids = docker('ps', '--no-trunc', '--filter', f'name={PROJECT}', '--format', '{{.Names}} {{.ID}}').stdout.split('\n')
                for line in ids:
                    n, _, i = line.partition(' ')
                    if n and seen.get(n) != i:
                        docker('update', '--cpuset-cpus', POOL_CORES, n, check=False)
                        seen[n] = i
            except Exception:  # noqa: BLE001
                pass

    # -- tokens
    def mint(self, aud: str, n: int, prefix: str, ttl: int = 7200) -> list[str]:
        """Tokens like Issuer.mint's (same claims, 300 characters of padding, keys rk2/rk3) but with the private keys loaded once: 20,000 of them in seconds."""
        import jwt, secrets, random
        from cryptography.hazmat.primitives import serialization
        iss = self.E.issuer
        if not hasattr(self, 'keyobjs'):
            self.keyobjs = {kid: serialization.load_pem_private_key(pem, None) for kid, pem in iss.pem.items()}
        have = self.tokens_cache.setdefault((aud, prefix), [])
        alphabet = 'abcdefghijklmnopqrstuvwxyz:._'
        while len(have) < n:
            i = len(have)
            kid = iss.kids[1 + i % 2]
            claims = {'iss': abr.ISSUER, 'aud': aud, 'sub': f'{prefix}-{i}', 'tenant_id': f'tenant-{i % 7}', 'jti': 'jti-' + secrets.token_hex(6), 'exp': int(time.time()) + ttl,
                      'permissions': ''.join(random.choices(alphabet, k=abr.rig.REAL_SIZED_PAD))}
            have.append(jwt.encode(claims, self.keyobjs[kid], algorithm='RS256', headers={'kid': kid}))
        return have[:n]

    # -- the pieces of the pool
    def ct(self, service: str) -> str:
        return f'{PROJECT}-{service}-1'

    def gateway_ct(self) -> str:
        return self.ct('agentgateway')

    def ip(self, service: str) -> str:
        r = docker('inspect', '-f', '{{range $k,$v := .NetworkSettings.Networks}}{{$v.IPAddress}} {{end}}', self.ct(service)).stdout.split()
        return r[0] if r else ''

    def down(self, keep=False):
        self.repin_stop.set()
        E = self.E
        if self.sampler:
            self.sampler.stop_ev.set()
        abr.teardown(E, keep)
        if keep:
            return
        docker('rm', '-f', STANDIN_CT, MYSHOP_CT, check=False)
        for net in (STANDIN_NET, MYSHOP_NET):
            docker('network', 'rm', net, check=False)


def left_over() -> dict:
    return {'containers': docker('ps', '-a', '--format', '{{.Names}}', '--filter', f'name={PROJECT}').stdout.split(),
            'networks': docker('network', 'ls', '--format', '{{.Name}}', '--filter', f'name={PROJECT}').stdout.split()}


# ------------------------------------------------------------------------------------------------------------------------------ one load run
def app_call(ip: str, method: str, path: str) -> dict | None:
    try:
        c = http.client.HTTPConnection(ip, 8000, timeout=10)
        c.request(method, path)
        r = c.getresponse()
        data = r.read()
        c.close()
        return json.loads(data) if data else {}
    except (OSError, ValueError):
        return None


def logd_counters(S: Session) -> dict:
    """The last counters line gateway-logd wrote to its stderr. It writes one a minute (only when something was received) and one when it stops."""
    last = {}
    try:
        with open(S.E.logd.stderr, 'rb') as f:
            f.seek(0, 2)
            size = f.tell()
            f.seek(max(0, size - 200000))
            for line in f.read().decode('utf-8', 'replace').splitlines():
                if line.startswith('{') and '"gateway_logd"' in line:
                    try:
                        last = json.loads(line)
                    except ValueError:
                        pass
    except OSError:
        pass
    return last


def logd_counters_quiet(S: Session, wait: float = 70.0) -> dict:
    """Wait (traffic stopped) for the next counters line, which comes within a minute if anything was received since the last."""
    before = logd_counters(S)
    end = time.time() + wait
    while time.time() < end:
        now = logd_counters(S)
        if now != before:
            return now
        time.sleep(2)
    return before


def logd_sizes(S: Session) -> dict:
    d = S.E.logd.dir / 'ingress'
    return {f.name: f.stat().st_size for f in d.iterdir() if f.is_file() and f.name.endswith('.jsonl')} if d.exists() else {}


def logd_new(S: Session, before: dict) -> dict:
    """What logd wrote since `before` (sizes by file name): bytes, lines, request lines from the gateway (source agentgateway) and body lines.
    Counted from the files, which are the truth; the counters line of logd is only once a minute."""
    d = S.E.logd.dir / 'ingress'
    out = {'day_bytes': 0, 'bodies_bytes': 0, 'day_lines': 0, 'gateway_request_lines': 0, 'bodies_lines': 0}
    if not d.exists():
        return out
    for f in sorted(d.iterdir()):
        if not (f.is_file() and f.name.endswith('.jsonl')):
            continue
        bodies = f.name.endswith('.bodies.jsonl')
        start = before.get(f.name, 0)
        size = f.stat().st_size
        out['bodies_bytes' if bodies else 'day_bytes'] += size - start
        with open(f, 'rb') as h:
            h.seek(start)
            tail = b''
            while True:
                chunk = h.read(8 << 20)
                if not chunk:
                    break
                data = tail + chunk
                cut = data.rfind(b'\n') + 1
                data, tail = data[:cut], data[cut:]
                n = data.count(b'\n')
                if bodies:
                    out['bodies_lines'] += n
                else:
                    out['day_lines'] += n
                    out['gateway_request_lines'] += data.count(b'"source":"agentgateway"')
    return out


def compact(res: dict) -> dict:
    """The result of the generator without the per-second detail (kept in a file next to the report) but with a per-second series of the three numbers that tell stability."""
    out = {k: v for k, v in res.items() if k != 'per_second'}
    out['series'] = {'completed_per_s': [s['completed'] for s in res.get('per_second', [])],
                     'p99_ms': [round(s['p99_ms'], 1) for s in res.get('per_second', [])],
                     'non_2xx_or_error': [s['completed'] - s['ok'] + s['no_answer'] for s in res.get('per_second', [])]}
    return out


def r2(d: dict) -> dict:
    return {k: (round(v, 2) if isinstance(v, float) else v) for k, v in d.items()}


def run_jobs(S: Session, label: str, jobs: list[dict], apps=('myshop', 'standin'), settle: float = 2.0, during=None) -> dict:
    """Generators run together (jobs: name, cfg, tokens), with everything sampled around them. `during(t0)` runs in a thread while they do (disturbances)."""
    E = S.E
    gdir = E.work / 'runs'
    gdir.mkdir(exist_ok=True)
    for a in apps:
        app_call(S.app_ip[a], 'POST', '/__reset')
    before_sizes = logd_sizes(S)
    ru0 = resource.getrusage(resource.RUSAGE_CHILDREN)
    t0 = time.time()
    procs = []
    for k, job in enumerate(jobs):
        cfg = {'label': f"{label}/{job['name']}", 'host': HOST_HEADER, 'callers': len(job.get('tokens') or []) or 1, 'timeout_ms': 15000, **job['cfg']}
        path = gdir / f"{label}.{job['name']}.json"
        path.write_text(json.dumps(cfg))
        p = subprocess.Popen(['taskset', '-c', GEN_CORES, str(S.a.bins['loadgen']), '-config', str(path)], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                             stderr=subprocess.PIPE, env=env_noproxy())
        S.sampler.watch_pid('loadgen' if k == 0 else f'loadgen{k}', p.pid)
        procs.append((job, cfg, p))
    th = None
    if during:
        th = threading.Thread(target=during, args=(t0,), daemon=True)
        th.start()
    outs = [None] * len(procs)

    def talk(k):
        job, cfg, p = procs[k]
        outs[k] = p.communicate(('\n'.join(job['tokens']) + '\n').encode() if job.get('tokens') else b'')
    threads = [threading.Thread(target=talk, args=(k,)) for k in range(len(procs))]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    t1 = time.time()
    for n in ('loadgen', 'loadgen1', 'loadgen2', 'loadgen3'):
        S.sampler.pids.pop(n, None)
    if th:
        th.join(timeout=60)
    ru1 = resource.getrusage(resource.RUSAGE_CHILDREN)
    results = {}
    for (job, cfg, p), (out, err) in zip(procs, outs):
        if p.returncode:
            raise RuntimeError(f"loadgen {label}/{job['name']}: exit {p.returncode}: {err.decode()[-400:]}")
        res = json.loads(out)
        (gdir / f"{label}.{job['name']}.result.json").write_text(json.dumps(res))
        results[job['name']] = (cfg, res)
    time.sleep(settle)
    written = logd_new(S, before_sizes)
    app = {a: app_call(S.app_ip[a], 'GET', '/__stats') for a in apps}
    for v in app.values():
        if v and len(v.get('by_subject') or {}) > 8:
            v['by_subject_top'] = dict(sorted(v['by_subject'].items(), key=lambda kv: -kv[1])[:3])
            v.pop('by_subject')
    first = jobs[0]['cfg']
    skip = float(first.get('warmup_s', 0)) + 1
    gen_cpu = round(((ru1.ru_utime + ru1.ru_stime) - (ru0.ru_utime + ru0.ru_stime)) / (t1 - t0), 2)
    summaries = {}
    for name, (cfg, res) in results.items():
        tot = res['totals']
        summaries[name] = {'offered_per_s': cfg.get('rate') if cfg.get('mode', 'rate') == 'rate' else f"conc {cfg.get('concurrency')}", 'achieved_per_s': round(tot['achieved_rate_per_s'], 1),
                           'ok_per_s': round(tot['ok_rate_per_s'], 1), 'completed': tot['completed'], 'no_answer': tot['no_answer'], 'status': tot['status'], 'errors': tot['errors'],
                           'latency_ms_answered': r2(res['latency_ms_answered']), 'latency_ms_2xx': r2(res['latency_ms_2xx']),
                           'latency_ms_by_status': {k: r2(v) for k, v in res['latency_ms_by_status'].items()},
                           'by_route': {k: {'counts': v['counts'], 'latency_ms_answered': r2(v['latency_ms_answered'])} for k, v in res['by_route'].items()},
                           'generator': {k: (r2(v) if isinstance(v, dict) else v) for k, v in res['generator'].items()}, 'series': compact(res)['series']}
    summary = {'label': label, 'seconds': round(t1 - t0, 1), 'generator_cpu_cores_mean_all': gen_cpu, 'resources': S.sampler.window(t0, t1, skip=skip), 'apps': app, 'logd_wrote': written,
               'time_wait_max': S.sampler.time_wait(t0, t1), 't0': t0, 't1': t1}
    if len(summaries) == 1:
        summary.update(next(iter(summaries.values())))
    else:
        summary['jobs'] = summaries
    SCENARIO_LOG.append(summary)
    return summary


def run_load(S: Session, label: str, cfg: dict, tokens: list[str] | None, **kw) -> dict:
    return run_jobs(S, label, [{'name': 'g', 'cfg': cfg, 'tokens': tokens}], **kw)


# ------------------------------------------------------------------------------------------------------------------------------ main
def build_tools(a) -> None:
    out = a.work / 'tools'
    out.mkdir(parents=True, exist_ok=True)
    env = dict(env_noproxy(), PATH=os.environ['PATH'] + ':' + GO_BIN, CGO_ENABLED='0')
    a.bins = {}
    for name in ('loadgen', 'loadapp'):
        sh(['go', 'build', '-trimpath', '-o', str(out / name), f'./tests/integration/ingress/{name}'], cwd=ROOT, env=env)
        a.bins[name] = out / name
    a.loadapp = a.bins['loadapp']


SCENARIOS: dict = {}


SCENARIOS: dict = {}


def show(s: dict) -> None:
    res = s['resources']
    top = sorted(((v['cores_mean'], k) for k, v in res.items()), reverse=True)[:4]
    for name, j in ([(None, s)] if 'jobs' not in s else list(s['jobs'].items())):
        lat = j['latency_ms_2xx']
        tag = s['label'] + (f'/{name}' if name else '')
        print(f"   {tag:<30} offered {str(j['offered_per_s']):>8} got {j['achieved_per_s']:>8} ok {j['ok_per_s']:>8} p50 {lat.get('p50')} p99 {lat.get('p99')} max {lat.get('max')} "
              f"status {j['status']} err {j['errors']}" + (f'  cpu {top}' if name in (None, next(iter(s.get('jobs', {})), None)) else ''), flush=True)


# ------------------------------------------------------------------------------------------------------------------------------ helpers of the scenarios
STATE: dict = {}
QUIET_LOCK = '/tmp/claude-1000/s/716390578831/scratchpad/docker-suites.lock'


class quiet:
    """Holds the lock the other docker suites of this machine wait on (flock(2) on this file), so that the capacity and soak runs have the machine to themselves. Skipped if the directory is not there,
    and if the caller already holds it: IDP_LOAD_LOCK_HELD=1 (`flock <lock> env IDP_LOAD_LOCK_HELD=1 load.py ...`). Without that, a run wrapped in flock on the same file waits for itself for ever:
    flock(2) locks belong to the open file description, and this opens the file again."""

    def __enter__(self):
        import fcntl
        self.f = None
        if os.path.isdir(os.path.dirname(QUIET_LOCK)) and not os.environ.get('IDP_LOAD_LOCK_HELD'):
            self.f = open(QUIET_LOCK, 'a')
            note('waiting for the machine lock')
            fcntl.flock(self.f, fcntl.LOCK_EX)
            note('machine lock held')
        return self

    def __exit__(self, *exc):
        if self.f:
            self.f.close()


def dur(a, base: float) -> float:
    return max(8.0, base * a.quick_factor)


def warm(d: float) -> float:
    return min(5.0, d / 6)


def tgt(S: Session) -> str:
    return f"127.0.0.1:{S.E.p.ports['callers']}"


def route(item_or_path, name=None, method='GET', body=0, query='', weight=1, prefix='/myshop') -> dict:
    return {'name': name or f'{method} {item_or_path}', 'method': method, 'path': prefix + item_or_path, 'body_bytes': body, 'query': query, 'weight': weight}


def small_gets(S: Session, n: int = 8, resp: int = 1024) -> list[dict]:
    """Small GETs of the myshop table (no body), first the one the rehearsal uses."""
    out, seen = [], set()
    paths = [abr.PLAIN_GET] + [it['path'] for it in S.plan if it['method'] == 'GET' and not it['body']]
    for path in paths:
        if path not in seen and len(out) < n:
            seen.add(path)
            out.append(route(path, query=f'resp={resp}'))
    return out


def mixed_ops(S: Session, resp: int = 1024) -> list[dict]:
    """The 158 operations of the myshop table, as the plan fills them in: GET weight 8, everything else weight 1; bodies as the plan has them."""
    return [route(it['path'], name=f"{it['method']} {it['logical_path']}", method=it['method'], body=len(it['body'] or b''), query=f'resp={resp}', weight=8 if it['method'] == 'GET' else 1)
            for it in S.plan]


def main_session(a, sessions) -> Session:
    for S in sessions:
        if S.name == 's1':
            return S
    S = Session(a, 's1', True, LIMITS_HIGH)
    sessions.append(S)
    S.up()
    say('pool up (session 1: recording on, limits out of the way)', {'containers': S.containers(), 'ports': S.E.p.ports, 'plan operations': len(S.plan),
                                                                      'cpu pin': {'pool, apps, logd': POOL_CORES, 'generator and this script': GEN_CORES},
                                                                      'bridge: ip_local_port_range, tcp_fin_timeout': docker('exec', S.ct('backend-bridge'), 'sh', '-c', 'cat /proc/sys/net/ipv4/ip_local_port_range /proc/sys/net/ipv4/tcp_fin_timeout', check=False).stdout.split()})
    return S


def errs(j: dict) -> int:
    return sum(j['errors'].values()) + sum(v for k, v in j['status'].items() if not k.startswith('2'))


def row(s: dict) -> dict:
    """One line of a table: the numbers that matter of a run with one generator."""
    res = s['resources']
    lat = s['latency_ms_2xx']
    cores = {k: res[k]['cores_mean'] for k in ('agentgateway', 'front', 'backend-bridge', 'gateway-limiter', 'logd', 'app-myshop') if k in res}
    return {'offered': s['offered_per_s'], 'achieved': s['achieved_per_s'], 'ok': s['ok_per_s'], 'p50': lat.get('p50'), 'p90': lat.get('p90'), 'p99': lat.get('p99'), 'p999': lat.get('p999'), 'max': lat.get('max'),
            'status': s['status'], 'errors': s['errors'], 'time_wait_max': s.get('time_wait_max'), 'cores': cores, 'loadgen_cores': s['generator_cpu_cores_mean_all'],
            'mem_mib_end': {k: v['mem_end_mib'] for k, v in res.items() if k in ('agentgateway', 'front', 'backend-bridge', 'gateway-limiter', 'logd', 'app-myshop')},
            'app_requests': (s['apps'].get('myshop') or {}).get('requests'), 'app_accepted_connections': (s['apps'].get('myshop') or {}).get('accepted_connections')}


def drain(S: Session, limit: float = 80.0) -> float:
    """Wait until the bridge's network namespace holds few TIME_WAIT sockets (they last 60 s; before ADR-0035 the bridge opened a new connection to the application for every request, now it keeps them), so one step of a ladder does not inherit the ports the step before used up. Returns the seconds waited."""
    t = time.time()
    while time.time() - t < limit:
        last = S.sampler.tw_rows[-1][1] if S.sampler.tw_rows else {}
        if last.get('backend-bridge', 0) < 300:
            break
        time.sleep(2)
    return round(time.time() - t, 1)


def probe(S: Session, n: int = 30, aud=abr.MYSHOP_AUD) -> dict:
    """A few sequential requests: is the pool answering normally again?"""
    tok = S.E.issuer.mint(aud, 'probe')
    got = Counter()
    for _ in range(n):
        r = S.E.front.call('GET', f'/myshop{abr.PLAIN_GET}', tok, timeout=15)
        got[str(r['status'])] += 1
        time.sleep(0.05)
    return dict(got)


def ca_admin(S: Session) -> tuple[Path, Path]:
    """A client certificate for the limiter's admin API (URI spiffe://idp.xyz/ops-console), signed by the pool's CA."""
    from cryptography import x509
    from cryptography.hazmat.primitives import hashes, serialization
    from cryptography.hazmat.primitives.asymmetric import ec
    from cryptography.x509.oid import NameOID, ExtendedKeyUsageOID
    import datetime
    d = S.E.work / 'adminpki'
    d.mkdir(exist_ok=True)
    if (d / 'c.crt').exists():
        return d / 'c.crt', d / 'c.key'
    ca_crt = x509.load_pem_x509_certificate((S.E.p.root / 'pki/ca.crt').read_bytes())
    ca_key = serialization.load_pem_private_key((S.E.p.root / 'pki/ca.key').read_bytes(), None)
    key = ec.generate_private_key(ec.SECP256R1())
    now = datetime.datetime.now(datetime.timezone.utc)
    cert = (x509.CertificateBuilder().subject_name(x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, 'ops-console')])).issuer_name(ca_crt.subject)
            .public_key(key.public_key()).serial_number(x509.random_serial_number()).not_valid_before(now - datetime.timedelta(minutes=5))
            .not_valid_after(now + datetime.timedelta(days=2))
            .add_extension(x509.SubjectAlternativeName([x509.UniformResourceIdentifier('spiffe://idp.xyz/ops-console')]), False)
            .add_extension(x509.ExtendedKeyUsage([ExtendedKeyUsageOID.CLIENT_AUTH]), False)
            .sign(ca_key, hashes.SHA256()))
    (d / 'c.crt').write_bytes(cert.public_bytes(serialization.Encoding.PEM))
    (d / 'c.key').write_bytes(key.private_bytes(serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption()))
    return d / 'c.crt', d / 'c.key'


def limiter_admin(S: Session, path: str):
    import socket
    crt, key = ca_admin(S)
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    ctx.minimum_version = ssl.TLSVersion.TLSv1_2
    ctx.load_verify_locations(str(S.E.p.root / 'pki/ca.crt'))
    ctx.load_cert_chain(str(crt), str(key))
    name = 'gateway-limiter.idp.test'
    try:
        sock = socket.create_connection(('127.0.0.1', S.E.p.ports['limiter_admin']), 10)
        c = http.client.HTTPSConnection(name, S.E.p.ports['limiter_admin'], timeout=20, context=ctx)
        c.sock = ctx.wrap_socket(sock, server_hostname=name)
        c.request('GET', path, headers={'Host': name})
        r = c.getresponse()
        data = r.read()
        c.close()
        return json.loads(data) if r.status == 200 else {'status': r.status, 'body': data[:200].decode('utf-8', 'replace')}
    except (OSError, ssl.SSLError, ValueError) as exc:
        return {'error': f'{type(exc).__name__}: {exc}'[:200]}


def limiter_buckets(S: Session) -> dict:
    u = limiter_admin(S, '/v1/ops/limits/usage?per_rule=1')
    return {r['rule_id']: r['buckets'] for r in u.get('rules', [])} if 'rules' in u else u


def limiter_mode_cfg(S: Session, rate: float, d: float, callers: int, route_id: str | None = None) -> dict:
    p = S.E.p
    return {'kind': 'limiter', 'target': f"{S.ip('gateway-limiter')}:9445", 'mode': 'rate', 'rate': rate, 'duration_s': d, 'warmup_s': warm(d), 'callers': callers, 'caller_pick': 'roundrobin', 'warm_conns': 64,
            'limiter': {'ca': str(p.root / 'pki/ca.crt'), 'cert': str(p.root / 'pki/gateway.crt'), 'key': str(p.root / 'pki/gateway.key'), 'server_name': 'gateway-limiter.idp.test',
                        'backend': 'myshop', 'route': route_id or 'myshop-api-v1-auth-me-3f1a39bf'}, 'routes': []}


def nginx_alerts(S: Session, since: float) -> dict:
    """[alert]/[error]/[warn] lines of the front's and the bridge's logs since `since`, counted by kind (numbers and addresses blanked)."""
    out = {}
    for ct in ('front', 'backend-bridge'):
        r = subprocess.run(['docker', 'logs', '--since', str(int(since)), S.ct(ct)], capture_output=True, text=True)
        c = Counter()
        for line in (r.stdout + r.stderr).splitlines():
            m = re.search(r'\[(alert|error|warn|crit|emerg)\]', line)
            if m:
                c[re.sub(r'\d+(\.\d+)*', '#', line.split('] ', 1)[-1])[:150]] += 1
        out[ct] = dict(c.most_common(5))
    return out


def gateway_log_events(S: Session, since: float) -> dict:
    """Lines of the gateway container's log since `since` that are not request lines: errors, warnings, anything about export or dropping."""
    r = subprocess.run(['docker', 'logs', '--since', str(int(since)), S.gateway_ct()], capture_output=True, text=True)
    hits, other = Counter(), Counter()
    samples = []
    for line in (r.stdout + r.stderr).splitlines():
        low = line.lower()
        if '"event":"request"' in line or 'http.method' in low or 'request' in low and 'info' in low and 'status' in low:
            continue
        if re.search(r'drop|exceed|too large|export|batch|queue|error|warn|fail|reset|overflow|timeout', low):
            key = re.sub(r'[0-9a-f]{8,}|\d+', '#', line)[:140]
            hits[key] += 1
            if len(samples) < 3:
                samples.append(line[:300])
    return {'distinct kinds': len(hits), 'counts (top 6)': dict(hits.most_common(6)), 'samples': samples}


# ------------------------------------------------------------------------------------------------------------------------------ A
def scenario_A(a, sessions):
    with quiet():
        scenario_A_locked(a, sessions)


def scenario_A_locked(a, sessions):
    S = main_session(a, sessions)
    toks = S.mint(abr.MYSHOP_AUD, 200, 'a')
    routes = small_gets(S)
    ladder = [100, 250, 350, 425, 500, 700, 850, 1000, 1500, 2000, 2500, 3000, 4000, 5000, 6500, 8000, 10000, 13000]
    d = dur(a, 60)
    rows, bad_at = [], None
    t_a = time.time()
    unclean_in_a_row = 0
    clean = lambda r, bound: r['errors'] == {} and set(r['status']) <= {'200'} and r['achieved'] >= 0.98 * r['offered'] and r['p99'] <= bound
    for rate in ladder:
        s = run_load(S, f'A-{rate}', {'mode': 'rate', 'rate': rate, 'duration_s': d, 'warmup_s': warm(d), 'target': tgt(S), 'routes': routes}, toks)
        show(s)
        rows.append(row(s))
        failing = s['achieved_per_s'] < 0.9 * rate or errs(s) > 0.05 * s['completed']
        if failing:
            bad_at = rate
            break
        # the ladder goes on until two steps in a row show an error or a p99 above 50 ms (one noisy step on a shared machine does not end it)
        unclean_in_a_row = unclean_in_a_row + 1 if not clean(rows[-1], 50) else 0
        if unclean_in_a_row >= 2:
            bad_at = rate
            break
        rows[-1]['waited for TIME_WAIT to drain before the next step (s)'] = drain(S)
        time.sleep(2)
    best50 = max([r['offered'] for r in rows if clean(r, 50)] or [0])
    best250 = max([r['offered'] for r in rows if clean(r, 250)] or [0])
    STATE['cap'] = best250 or best50 or 500
    out = {'ladder': rows, 'highest rate with no error and p99 <= 50 ms': best50, 'highest rate with no error and p99 <= 250 ms': best250, 'first rate that failed (achieved < 90% or > 5% errors)': bad_at}
    if bad_at:
        out['TIME_WAIT drain wait after the failing step (s)'] = drain(S)
        out['the pool after the failing step and the drain: 30 sequential requests'] = probe(S)
    conc_rows = []
    for c in (4, 8, 16, 32, 64, 128):
        s = run_load(S, f'A-conc-{c}', {'mode': 'conc', 'concurrency': c, 'duration_s': dur(a, 20), 'warmup_s': 2, 'target': tgt(S), 'routes': routes}, toks)
        show(s)
        conc_rows.append({**row(s), 'concurrency': c})
        drain(S)
        time.sleep(2)
    out['closed loop (fixed concurrency; each worker sends the next request when the last was answered)'] = conc_rows
    out['front and bridge nginx logs during A'] = nginx_alerts(S, t_a)
    out['gateway log (not request lines) during A'] = gateway_log_events(S, t_a)
    say('A capacity ladder (limits out of the way; 200 callers; small GETs, 1 KiB answers)', out)


# ------------------------------------------------------------------------------------------------------------------------------ B
def scenario_B(a, sessions):
    S = main_session(a, sessions)
    cap = STATE.get('cap', 2000)
    d = dur(a, 30)
    out = {'application directly (same generator, no token, no pool)': [], 'limiter directly over mutual TLS (what the gateway sends it)': []}
    route_direct = [route(r['path'][len('/myshop'):], query=r['query'], prefix='') for r in small_gets(S)]
    for rate in (100, 500, 1000, 2000, 4000, 8000, 12000):
        s = run_load(S, f'B-app-{rate}', {'mode': 'rate', 'rate': rate, 'duration_s': d, 'warmup_s': warm(d), 'target': f"{S.app_ip['myshop']}:8000", 'no_auth': True, 'routes': route_direct}, None)
        show(s)
        out['application directly (same generator, no token, no pool)'].append(row(s))
        time.sleep(2)
    for rate in (500, 2000, 5000, 10000, 15000, 20000):
        s = run_load(S, f'B-limiter-{rate}', limiter_mode_cfg(S, rate, dur(a, 20), 200), None, apps=())
        show(s)
        r = row(s)
        r['limiter_cores'] = s['resources'].get('gateway-limiter', {})
        out['limiter directly over mutual TLS (what the gateway sends it)'].append(r)
        time.sleep(2)
    say('B the gateway\'s share: the application reached directly, and the limiter\'s own decision latency', out)


# ------------------------------------------------------------------------------------------------------------------------------ C
def size_cases(a) -> list[tuple[str, int, int]]:
    return [('1 KB', 1024, 300), ('100 KB', 102400, 100), ('1 MiB', 1048576, 20)]


def c_body_route(S: Session, size: int) -> list[dict]:
    post = next(it for it in S.plan if it['method'] == 'POST' and it['body'] is not None and '{' not in it['path'])
    return [route(post['path'], name=f'POST {size}', method='POST', body=size, query=f'resp={size}')]


def c_ladder(a, S: Session, tag: str, toks) -> dict:
    cap = STATE.get('cap', 2000)
    rates = sorted({max(100, int(cap * f / 100) * 100) for f in (0.25, 0.5, 0.8)})
    d = dur(a, 45)
    out = {'small GETs': [], 'bodies': []}
    routes = small_gets(S)
    for rate in rates:
        s = run_load(S, f'C-{tag}-get-{rate}', {'mode': 'rate', 'rate': rate, 'duration_s': d, 'warmup_s': warm(d), 'target': tgt(S), 'routes': routes}, toks)
        show(s)
        r = row(s)
        r['logd_wrote'] = s['logd_wrote']
        n = max(1, s['completed'] + s['no_answer'])
        r['logd_bytes_per_request'] = {'day': round(s['logd_wrote']['day_bytes'] / n), 'bodies': round(s['logd_wrote']['bodies_bytes'] / n)}
        out['small GETs'].append(r)
        time.sleep(3)
    for label, size, rate in size_cases(a):
        s = run_load(S, f'C-{tag}-{label.replace(" ", "")}', {'mode': 'rate', 'rate': rate, 'duration_s': d, 'warmup_s': warm(d), 'target': tgt(S), 'routes': c_body_route(S, size), 'timeout_ms': 30000}, toks)
        show(s)
        r = row(s)
        r.update({'size': label, 'logd_wrote': s['logd_wrote'], 'app_request_body_bytes': (s['apps'].get('myshop') or {}).get('request_body_bytes'), 'app_requests': (s['apps'].get('myshop') or {}).get('requests')})
        n = max(1, s['completed'] + s['no_answer'])
        r['logd_bytes_per_request'] = {'day': round(s['logd_wrote']['day_bytes'] / n), 'bodies': round(s['logd_wrote']['bodies_bytes'] / n)}
        r['gateway_peak_mem_mib'] = s['resources'].get('agentgateway', {}).get('mem_max_mib')
        out['bodies'].append(r)
        time.sleep(4)
    return out


def scenario_C(a, sessions):
    S = main_session(a, sessions)
    toks = S.mint(abr.MYSHOP_AUD, 200, 'a')
    t_start = time.time()
    before = logd_counters(S)
    out = c_ladder(a, S, 'on', toks)
    after = logd_counters_quiet(S, 75 if not a.quick else 20)
    out['logd counters since the start of C (otlp_rejected, bodies_dropped ...)'] = {k: ((after.get(k) or 0) - (before.get(k) or 0) if isinstance(after.get(k), (int, float)) else after.get(k))
                                                                                    for k in ('received', 'kept', 'bodies_kept', 'otlp_requests', 'otlp_records', 'otlp_rejected', 'bodies_dropped', 'dropped')}
    out['gateway log: lines that are not request lines, during C'] = gateway_log_events(S, t_start)
    say('C recording ON (otlp, header and body): ladder at 25/50/80 % of the capacity of A, then bodies', out)


def scenario_Coff(a, sessions):
    for S in list(sessions):
        S.down(False)
        sessions.remove(S)
    S = Session(a, 's2', False, LIMITS_HIGH)
    sessions.append(S)
    S.up()
    toks = S.mint(abr.MYSHOP_AUD, 200, 'a')
    say('pool up (session 2: RECORD_BODIES=0)', {'containers': S.containers(), 'logd running': True})
    out = c_ladder(a, S, 'off', toks)
    out['gateway log: lines that are not request lines'] = gateway_log_events(S, time.time() - 3600)
    say('C recording OFF (RECORD_BODIES=0): the same ladder and bodies', out)


# ------------------------------------------------------------------------------------------------------------------------------ D
def scenario_D(a, sessions):
    S = main_session(a, sessions)
    shipped = json.loads((ROOT / 'deploy/install/limits.example.json').read_text())
    S.write_limits(shipped, live=True)
    time.sleep(1.5)
    d = dur(a, 30)
    myshop_toks = S.mint(abr.MYSHOP_AUD, 60, 'd')
    standin_toks = S.mint(abr.STANDIN_AUD, 4, 'ds')
    gets = small_gets(S, 4, 256)
    standin_route = [route('/v1/echo', name='standin echo', prefix='/standin', query='resp=256')]
    out = {'limits file': 'deploy/install/limits.example.json as shipped: per-caller 20 per 2 s with burst 20 (10/s sustained, 20 at once) per backend and subject; per-backend 100 per 1 s'}
    base = {'duration_s': d, 'warmup_s': 0, 'target': tgt(S)}

    # D1: one caller at 5x its limit, with a polite caller on the same backend and a caller on the other backend
    s = run_jobs(S, 'D1', [
        {'name': 'flooder', 'cfg': {**base, 'mode': 'rate', 'rate': 50, 'routes': gets}, 'tokens': myshop_toks[:1]},
        {'name': 'polite', 'cfg': {**base, 'mode': 'rate', 'rate': 4, 'routes': gets}, 'tokens': myshop_toks[1:2]},
        {'name': 'other backend', 'cfg': {**base, 'mode': 'rate', 'rate': 4, 'routes': standin_route}, 'tokens': standin_toks[:1]}])
    show(s)
    flood = s['jobs']['flooder']
    allowed = flood['status'].get('200', 0)
    out['D1 one caller at 50/s (5x its 10/s), a polite caller at 4/s on the same backend, a caller at 4/s on the other backend'] = {
        'seconds': d, 'flooder': {k: flood[k] for k in ('completed', 'status', 'errors', 'latency_ms_by_status')},
        'flooder allowed (200) vs the limit: burst 20 + 10/s x seconds': [allowed, round(20 + 10 * d)],
        'application saw (myshop requests, subject d-0, d-1)': [(s['apps']['myshop'] or {}).get('requests'), ((s['apps']['myshop'] or {}).get('by_subject') or {}).get('d-0'), ((s['apps']['myshop'] or {}).get('by_subject') or {}).get('d-1')],
        'polite caller': {k: s['jobs']['polite'][k] for k in ('completed', 'status', 'errors', 'latency_ms_2xx')},
        'caller on the other backend': {k: s['jobs']['other backend'][k] for k in ('completed', 'status', 'errors', 'latency_ms_2xx')},
        'resources': s['resources']}
    time.sleep(3)
    # what a refused caller sees
    r = None
    tok = myshop_toks[2]
    for _ in range(60):
        r = S.E.front.call('GET', f'/myshop{abr.PLAIN_GET}', tok)
        if r['status'] == 429:
            break
    out['what a refused caller sees'] = {'status': r['status'], 'retry-after': r['headers'].get('retry-after'), 'content-type': r['headers'].get('content-type'), 'body': r['body'][:200].decode('utf-8', 'replace')}
    time.sleep(3)

    # D2: 50 callers together above the backend total
    s = run_jobs(S, 'D2', [
        {'name': '50 callers', 'cfg': {**base, 'mode': 'rate', 'rate': 200, 'caller_pick': 'roundrobin', 'routes': gets}, 'tokens': myshop_toks[:50]},
        {'name': 'polite on myshop', 'cfg': {**base, 'mode': 'rate', 'rate': 2, 'routes': gets}, 'tokens': myshop_toks[50:51]},
        {'name': 'other backend', 'cfg': {**base, 'mode': 'rate', 'rate': 4, 'routes': standin_route}, 'tokens': standin_toks[1:2]}])
    show(s)
    j = s['jobs']['50 callers']
    out['D2 50 callers at 4/s each = 200/s on one backend (per-caller 10/s each is fine, per-backend 100/s is not)'] = {
        'seconds': d, '50 callers': {k: j[k] for k in ('completed', 'status', 'errors', 'latency_ms_by_status')},
        'allowed per second (200 of 50 callers + the polite one) vs the per-backend limit 100': round((j['status'].get('200', 0) + s['jobs']['polite on myshop']['status'].get('200', 0)) / d, 1),
        'application saw requests': (s['apps']['myshop'] or {}).get('requests'),
        'polite caller (2/s, myshop)': {k: s['jobs']['polite on myshop'][k] for k in ('completed', 'status', 'errors')},
        'caller on the other backend': {k: s['jobs']['other backend'][k] for k in ('completed', 'status', 'errors')},
        'resources': s['resources']}
    time.sleep(3)

    # D3: how cheap a refused request is: one caller at 2000/s (all but the limit refused), against A's step at the same rate with everything allowed
    s = run_load(S, 'D3-refused-2000', {**base, 'mode': 'rate', 'rate': 2000, 'warmup_s': 3, 'routes': gets}, myshop_toks[3:4])
    show(s)
    out['D3 one caller at 2000/s: nearly everything refused (compare A at 2000/s with everything allowed)'] = {**row(s), 'latency_ms_by_status': s['latency_ms_by_status'], 'application saw': (s['apps']['myshop'] or {}).get('requests'),
                                                                                                          'limiter log lines in logd': s['logd_wrote']}
    S.write_limits(LIMITS_HIGH, live=True)
    time.sleep(1.5)
    say('D starter limits under overload', out)


# ------------------------------------------------------------------------------------------------------------------------------ E
def scenario_E(a, sessions):
    S = main_session(a, sessions)
    n = 20000 if not a.quick else 3000
    t = time.time()
    toks = S.mint(abr.MYSHOP_AUD, n, 'e')
    out = {'tokens minted': n, 'seconds to mint': round(time.time() - t)}
    gets = small_gets(S, 4, 256)
    base_mem = S.sampler.window(time.time() - 4, time.time()).get('gateway-limiter', {})
    out['limiter before'] = {**base_mem, 'buckets': limiter_buckets(S)}
    rate = 200
    d = max(30.0, 2 * n / rate) if not a.quick else 20.0
    s = run_load(S, 'E1', {'mode': 'rate', 'rate': rate, 'duration_s': d, 'warmup_s': 5, 'target': tgt(S), 'caller_pick': 'roundrobin', 'routes': gets}, toks)
    show(s)
    out['E1: 200/s through the pool, round robin over all callers (each gets about 2 requests)'] = {**row(s), 'application saw subjects': (s['apps']['myshop'] or {}).get('subjects'), 'limiter': s['resources'].get('gateway-limiter')}
    out['limiter right after E1'] = {'buckets': limiter_buckets(S), **S.sampler.window(time.time() - 4, time.time()).get('gateway-limiter', {})}
    shipped = json.loads((ROOT / 'deploy/install/limits.example.json').read_text())
    S.write_limits(shipped, live=True)
    time.sleep(1.5)
    for callers, rate in ((200, 5000), (n, 500), (n, 1000), (n, 2000), (n, 3000), (n, 5000)):
        s = run_load(S, f'E2-limiter-{callers}-{rate}', limiter_mode_cfg(S, rate, dur(a, 20), callers), None, apps=())
        show(s)
        out[f'E2: the limiter alone (shipped limits: idle buckets go after 4 s, table of 8192), {rate}/s, {callers} distinct subjects'] = {
            **row(s), 'latency_ms_by_status': s['latency_ms_by_status'], 'limiter': s['resources'].get('gateway-limiter'), 'buckets after': limiter_buckets(S)}
        time.sleep(3)
    S.write_limits(LIMITS_HIGH, live=True)
    idle = 150 if not a.quick else 20
    time.sleep(idle)
    out[f'limiter after {idle} s idle'] = {'buckets': limiter_buckets(S), **S.sampler.window(time.time() - 4, time.time()).get('gateway-limiter', {})}
    say('E many callers', out)


# ------------------------------------------------------------------------------------------------------------------------------ F
def set_floors(S: Session, floors: dict | None):
    """Pool-level floors in the spec (frontendPolicies), the README way: keeper stopped, layout, config, start, keeper started."""
    E = S.E
    p = E.p
    p.stop_keeper()
    S.build_spec(floors)
    (E.work / 'ingress-spec.json').write_text(abr.spec_text(S.spec))
    t = time.time()
    steps = [abr.run_install(E, 'layout'), abr.run_install(E, 'config'), abr.run_install(E, 'start')]
    p.start_keeper(E.work / 'units')
    S.sampler.watch_pid('keeper', p.keeper.pid)
    time.sleep(8)
    S.pin_all()
    return {'seconds': round(time.time() - t, 1), 'publish': next((l for l in steps[2]['stdout'].splitlines() if '"outcome"' in l), '').strip()[:200]}


def refusal_probe(S: Session, tok: str, seconds: float, store: dict):
    """What a caller sees while the load runs: one fast GET every 50 ms through the front. Keeps counts and latency of every status, and the first few answers that are not 200 whole
    (status, content-type, retry-after, body start, seconds), which is what a refused caller sees."""
    def run(t0):
        end = t0 + seconds
        while time.time() < end:
            r = S.E.front.call('GET', f'/myshop{abr.PLAIN_GET}?resp=512', tok, timeout=25)
            key = str(r['status'])
            store.setdefault('by_status', Counter())[key] += 1
            store.setdefault('seconds_by_status', {}).setdefault(key, []).append(r['seconds'])
            if key != '200' and len(store.setdefault('samples', [])) < 4 and key not in {x['status'] for x in store['samples']}:
                store['samples'].append({'status': key, 'content-type': r['headers'].get('content-type'), 'retry-after': r['headers'].get('retry-after'),
                                         'body': r['body'][:200].decode('utf-8', 'replace'), 'seconds': round(r['seconds'], 3)})
            time.sleep(0.05)
    return run


def f_run(a, S, label, slow_pct, toks, rate=300, probe_refusals=False):
    fast = route(abr.PLAIN_GET, name='fast', query='resp=512', weight=100 - slow_pct)
    routes = [fast] + ([route(abr.PLAIN_GET, name='slow', query='resp=512&delay=2000', weight=slow_pct)] if slow_pct else [])
    d = dur(a, 40)
    base = {'mode': 'rate', 'duration_s': d, 'warmup_s': warm(d), 'target': tgt(S), 'timeout_ms': 20000}
    other = S.mint(abr.STANDIN_AUD, 20, 'fs')
    seen: dict = {}
    during = refusal_probe(S, S.mint(abr.MYSHOP_AUD, 201, 'a')[200], d, seen) if probe_refusals else None
    s = run_jobs(S, label, [{'name': 'myshop', 'cfg': {**base, 'rate': rate, 'routes': routes}, 'tokens': toks},
                            {'name': 'standin (other backend, same bridge)', 'cfg': {**base, 'rate': 20, 'routes': [route('/v1/echo', name='standin echo', prefix='/standin', query='resp=256')]}, 'tokens': other}],
                 during=during)
    show(s)
    j = s['jobs']['myshop']
    lat = j['latency_ms_2xx']
    r = {'offered': j['offered_per_s'], 'achieved': j['achieved_per_s'], 'ok': j['ok_per_s'], 'p50': lat.get('p50'), 'p99': lat.get('p99'), 'status': j['status'], 'errors': j['errors'],
         'latency_ms_by_status': j['latency_ms_by_status'],
         'cores': {k: v['cores_mean'] for k, v in s['resources'].items() if k in ('agentgateway', 'front', 'backend-bridge', 'gateway-limiter', 'app-myshop')},
         'by_route': j['by_route'], 'other backend (standin, 20/s)': {k: s['jobs']['standin (other backend, same bridge)'][k] for k in ('status', 'errors', 'latency_ms_2xx')}}
    r['app max in flight'] = (s['apps']['myshop'] or {}).get('max_in_flight')
    r['generator max in flight'] = j['generator'].get('max_in_flight')
    r['bridge TIME_WAIT max'] = s.get('time_wait_max', {}).get('backend-bridge')
    r['app requests / accepted connections'] = [(s['apps']['myshop'] or {}).get('requests'), (s['apps']['myshop'] or {}).get('accepted_connections')]
    if probe_refusals:
        ms = {k: [round(x * 1000, 1) for x in v] for k, v in seen.get('seconds_by_status', {}).items()}
        r['a fast caller probing every 50 ms during the run'] = {
            'statuses': dict(seen.get('by_status', {})),
            'ms p50/max by status': {k: [statistics.median(v), max(v)] for k, v in ms.items()},
            'first answer of each non-200 status': seen.get('samples', [])}
    return r


def scenario_F(a, sessions):
    S = main_session(a, sessions)
    toks = S.mint(abr.MYSHOP_AUD, 200, 'a')
    out = {}
    t_f = time.time()
    for label, pct in (('F0 no slow requests', 0), ('F1 5% of requests take 2 s', 5), ('F2 20% of requests take 2 s', 20)):
        out[label + ' (300/s, no floors)'] = f_run(a, S, label.split()[0], pct, toks)
        time.sleep(4)
    hi = min(1000, STATE.get('cap', 500))
    out[f'F3 step: 20% slow at {hi}/s, no floors'] = f_run(a, S, 'F3', 20, toks, rate=hi)
    time.sleep(6)
    # The floors the pool can carry (frontend policies; measurement only, the product defaults are not changed). The load of F2 keeps about 120 slow requests in flight
    # (60/s x 2 s) plus the fast ones; F3 about 400. Values below what the load reaches, so a floor refuses.
    for tag, floors in (('floor of 60 concurrent requests', {'max_concurrent_requests': 60}),
                        ('floor of 60 connections', {'max_connections': 60}),
                        ('floors 100 requests / 300 connections (the values F4 and F5 used before ADR-0035)', {'max_concurrent_requests': 100, 'max_connections': 300})):
        out[f'floors installed: {tag}'] = {'floors': floors, **set_floors(S, floors)}
        out[f'F4 {tag}: 20% slow at 300/s'] = f_run(a, S, 'F4', 20, toks, probe_refusals=True)
        time.sleep(4)
        out[f'F5 {tag}: 20% slow at {hi}/s'] = f_run(a, S, 'F5', 20, toks, rate=hi, probe_refusals=True)
        time.sleep(4)
        out[f'F6 {tag}: no slow requests at {hi}/s'] = f_run(a, S, 'F6', 0, toks, rate=hi)
        time.sleep(4)
    out['gateway log (not request lines) during F'] = gateway_log_events(S, t_f)
    out['front and bridge nginx logs during F'] = nginx_alerts(S, t_f)
    out['floors removed'] = set_floors(S, None)
    out['after the floors are gone: 30 sequential requests'] = probe(S)
    say('F a slow application', out)


# ------------------------------------------------------------------------------------------------------------------------------ G
def records_check(S: Session, before: dict, sent: int, completed: int) -> dict:
    """Every request has exactly one request line and one bodies line (by req_id) in what logd wrote since `before`."""
    d = S.E.logd.dir / 'ingress'
    req_ids, body_ids = Counter(), Counter()
    statuses = Counter()
    for f in sorted(d.iterdir()):
        if not f.name.endswith('.jsonl'):
            continue
        bodies = f.name.endswith('.bodies.jsonl')
        with open(f, 'rb') as h:
            h.seek(before.get(f.name, 0))
            for line in h:
                if not line.endswith(b'\n'):
                    continue
                if bodies:
                    m = re.search(rb'"req_id":"([^"]+)"', line[:200])
                    if m:
                        body_ids[m.group(1)] += 1
                elif b'"source":"agentgateway"' in line:
                    m = re.search(rb'"req_id":"([^"]+)"', line)
                    if m:
                        req_ids[m.group(1)] += 1
                    m = re.search(rb'"status":(\d+)', line)
                    statuses[m.group(1).decode() if m else 'none'] += 1
    return {'requests sent': sent, 'answered': completed, 'request lines (source agentgateway)': sum(req_ids.values()), 'distinct req_id': len(req_ids),
            'req_id with more than one request line': sum(1 for v in req_ids.values() if v > 1), 'bodies lines': sum(body_ids.values()),
            'req_id with more than one bodies line': sum(1 for v in body_ids.values() if v > 1), 'request lines without a bodies line': len(set(req_ids) - set(body_ids)),
            'bodies lines without a request line': len(set(body_ids) - set(req_ids)), 'status in the request lines': dict(statuses)}


def scenario_G(a, sessions):
    with quiet():
        scenario_G_locked(a, sessions)


def scenario_G_locked(a, sessions):
    S = main_session(a, sessions)
    cap = STATE.get('cap', 2000)
    rate = max(200, min(1500, int(cap * 0.5 / 100) * 100)) if not a.quick else 300
    d = 600 if not a.quick else 40
    toks = S.mint(abr.MYSHOP_AUD, 500, 'g')
    routes = mixed_ops(S)
    before = logd_sizes(S)
    t_start = time.time()
    s = run_load(S, 'G-soak', {'mode': 'rate', 'rate': rate, 'duration_s': d, 'warmup_s': 10, 'target': tgt(S), 'routes': routes, 'caller_pick': 'random'}, toks, settle=8)
    show(s)
    r = row(s)
    mem = {}
    for name in ('agentgateway', 'front', 'backend-bridge', 'gateway-limiter', 'logd', 'app-myshop', 'keeper'):
        ser = S.sampler.series(name, s['t0'], s['t1'], step=1)
        if len(ser) < 20:
            continue
        k = max(5, len(ser) // 10)
        first = statistics.mean(m for _, m in ser[:k])
        last = statistics.mean(m for _, m in ser[-k:])
        mem[name] = {'start_mib': ser[0][1], 'end_mib': ser[-1][1], 'max_mib': max(m for _, m in ser), 'mean first tenth': round(first, 1), 'mean last tenth': round(last, 1),
                     'change first to last tenth, MiB': round(last - first, 1), 'every 60 s (MiB)': [m for _, m in ser[::60]]}
    sent = s['completed'] + s['no_answer']
    out = {'rate': rate, 'seconds': d, 'callers': 500, 'operations in the mix': len(routes), **r, 'by_route (top 5 by count)': dict(sorted(s['by_route'].items(), key=lambda kv: -sum(kv[1]['counts'].values()))[:5]),
           'memory of every container': mem, 'status per route (any non-200)': {k: v['counts'] for k, v in s['by_route'].items() if set(v['counts']) - {'200'}},
           'application saw': {k: v for k, v in (s['apps']['myshop'] or {}).items() if k != 'by_subject'}, 'logd wrote': s['logd_wrote'],
           'p99 by minute (ms)': [max(s['series']['p99_ms'][i:i + 60]) for i in range(0, len(s['series']['p99_ms']), 60)],
           'non-200 or error per minute': [sum(s['series']['non_2xx_or_error'][i:i + 60]) for i in range(0, len(s['series']['non_2xx_or_error']), 60)],
           'records': records_check(S, before, s['generator'].get('skipped_due_to_cap', 0) + (rate * d), s['completed'] + s['no_answer'])}
    out['gateway log: lines that are not request lines'] = gateway_log_events(S, t_start)
    out['front and bridge nginx logs'] = nginx_alerts(S, t_start)
    say('G soak', out)


# ------------------------------------------------------------------------------------------------------------------------------ H
def scenario_H(a, sessions):
    S = main_session(a, sessions)
    cap = STATE.get('cap', 2000)
    rate = max(200, min(1000, int(cap * 0.5 / 100) * 100)) if not a.quick else 300
    toks = S.mint(abr.MYSHOP_AUD, 200, 'a')
    gets = small_gets(S, 6, 512)
    d = 130 if not a.quick else 60
    kills = {}

    def during(t0):
        for name, ct, at in (('limiter', S.ct('gateway-limiter'), d * 0.2), ('gateway', S.gateway_ct(), d * 0.6)):
            time.sleep(max(0, t0 + at - time.time()))
            kills[name] = time.time()
            docker('kill', ct, check=False)
            S.pin_all()
    s = run_jobs(S, 'H', [{'name': 'g', 'cfg': {'mode': 'rate', 'rate': rate, 'duration_s': d, 'warmup_s': 0, 'target': tgt(S), 'routes': gets, 'timeout_ms': 12000}, 'tokens': toks}],
                 settle=3, during=during)
    show(s)
    res = json.loads((S.E.work / 'runs/H.g.result.json').read_text())
    per = res['per_second']
    out = {'rate': rate, 'seconds': d, 'totals': {'status': s['status'], 'errors': s['errors'], 'completed': s['completed'], 'no_answer': s['no_answer']}}
    for name, at in kills.items():
        rel = at - s['t0']
        window = [(p['t'], p) for p in per if p['t'] >= int(rel) - 1]
        bad = [(t, p) for t, p in window if p['completed'] - p['ok'] + p['no_answer'] > 0]
        # the outage: from the kill to the last second with a failure before the first 5 clean seconds in a row
        end = None
        clean_run = 0
        for t, p in window:
            if p['completed'] - p['ok'] + p['no_answer'] > 0:
                end, clean_run = t, 0
            else:
                clean_run += 1
                if clean_run >= 5 and t > int(rel) + 1:
                    break
        failed = sum(p['completed'] - p['ok'] + p['no_answer'] for t, p in window if end is not None and t <= end)
        agg_status, agg_err = Counter(), Counter()
        for t, p in window:
            if end is not None and t <= end:
                agg_status.update({k: v for k, v in p['status'].items() if not k.startswith('2')})
                agg_err.update(p['errors'])
        out[f'kill of the {name} container'] = {'at second': round(rel, 1), 'first failing second after the kill': bad[0][0] if bad else None, 'last failing second': end,
                                                'seconds with failures': len([1 for t, p in window if end is not None and t <= end and p['completed'] - p['ok'] + p['no_answer'] > 0]),
                                                'requests that failed': failed, 'what they got (non-2xx)': dict(agg_status), 'errors (no answer)': dict(agg_err)}
    out['per second around the kills (second: completed, ok, no answer, non-2xx statuses)'] = {
        name: [(p['t'], p['completed'], p['ok'], p['no_answer'], {k: v for k, v in p['status'].items() if not k.startswith('2')}) for p in per if int(kills[name] - s['t0']) - 2 <= p['t'] <= int(kills[name] - s['t0']) + 14]
        for name in kills}
    out['front and bridge nginx logs'] = nginx_alerts(S, s['t0'])
    out['containers after'] = S.containers()
    out['keeper log tail'] = [{k: v for k, v in x.items() if k in ('condition', 'Condition', 'msg', 'reconcile')} for x in abr.keeper_lines(S.E.p)[-3:]]
    out['the pool after: 30 sequential requests'] = probe(S)
    say('H disturbances under load (keeper running)', out)


def scenario_E3(a, sessions):
    """Not in the default list (E2 raised the question): is the limiter's collapse at 20,000 subjects the 8192-bucket table, or the limiter's log lines, or the cold start?
    The limiter alone at 5000/s, 20 s each, twice with 200 subjects, then 20,000 subjects, each under the shipped limits and under limits that never refuse."""
    S = main_session(a, sessions)
    shipped = json.loads((ROOT / 'deploy/install/limits.example.json').read_text())
    out = {}
    for name, limits, callers in (('shipped, 200 subjects (1)', shipped, 200), ('shipped, 200 subjects (2)', shipped, 200), ('high, 20000 subjects', LIMITS_HIGH, 20000),
                                  ('shipped, 20000 subjects', shipped, 20000), ('high, 200 subjects', LIMITS_HIGH, 200)):
        S.write_limits(limits, live=True)
        time.sleep(2)
        label = 'E3-' + re.sub(r'\W+', '-', name)
        before = limiter_buckets(S)
        s = run_load(S, label, limiter_mode_cfg(S, 5000, dur(a, 20), callers), None, apps=())
        show(s)
        out[name] = {**row(s), 'latency_ms_by_status': s['latency_ms_by_status'], 'limiter': s['resources'].get('gateway-limiter'), 'logd': s['resources'].get('logd'),
                     'buckets before / after': [before, limiter_buckets(S)]}
        time.sleep(45)
    S.write_limits(LIMITS_HIGH, live=True)
    say('E3 the limiter alone at 5000/s: table size, limits and cold start told apart', out)


# ------------------------------------------------------------------------------------------------------------------------------ K
def restart_myshop_app(S: Session, idle: str) -> dict:
    """The application of the myshop backend again, with `-idle-timeout <idle>` (0: never closes). It comes back at another address; the bridge finds it by its name
    (resolve, valid=5s), so wait until a request through the pool is answered again."""
    E = S.E
    docker('rm', '-f', MYSHOP_CT, check=False)
    docker('run', '-d', '--name', MYSHOP_CT, '--network', MYSHOP_NET, '--network-alias', 'api', '-u', f'{os.getuid()}:{os.getgid()}', '-v', f'{E.apps}:/apps:ro',
           '--cpuset-cpus', POOL_CORES, ur.TOOLS_IMAGE, '/apps/loadapp', '-listen', '0.0.0.0:8000', '-idle-timeout', idle)
    time.sleep(1)
    S.app_ip['myshop'] = abr.container_ip(MYSHOP_CT, MYSHOP_NET)
    tok = S.mint(abr.MYSHOP_AUD, 1, 'kw')[0]
    t = time.time()
    while time.time() - t < 40:
        if S.E.front.call('GET', f'/myshop{abr.PLAIN_GET}', tok, timeout=10)['status'] == 200:
            return {'idle-timeout': idle, 'seconds until answered through the pool': round(time.time() - t, 1), 'address': S.app_ip['myshop']}
        time.sleep(0.5)
    raise RuntimeError('the application did not answer through the pool after the restart')


def bridge_conf_path(S: Session) -> Path:
    found = sorted(S.E.p.root.rglob('backend-bridge.nginx.conf'))
    if not found:
        raise RuntimeError('the pool has no backend-bridge.nginx.conf')
    return found[0]


def set_bridge_idle(S: Session, seconds: int) -> str:
    """Rewrites the bridge's `keepalive_timeout` in every upstream (same inode: it is a single-file bind mount) and reloads nginx (SIGHUP). Returns what nginx reports it runs."""
    path = bridge_conf_path(S)
    text = path.read_text()
    new = re.sub(r'keepalive_timeout \d+s;', f'keepalive_timeout {seconds}s;', text)
    with open(path, 'r+') as f:
        f.seek(0)
        f.write(new)
        f.truncate()
    docker('kill', '-s', 'HUP', S.ct('backend-bridge'), check=False)
    time.sleep(2)
    shown = docker('exec', S.ct('backend-bridge'), 'nginx', '-T', '-c', '/etc/backend-bridge/nginx.conf', check=False)
    return ' '.join(sorted(set(re.findall(r'keepalive_timeout \d+s;', shown.stdout + shown.stderr))))


def idle_race(a, S: Session, label: str, lo: float, hi: float, workers: int, each: int) -> dict:
    """`workers` callers, each sending `each` POSTs through the pool with a pause drawn uniformly from [lo, hi] seconds between one answer and the next request."""
    import random
    post = next(it for it in S.plan if it['method'] == 'POST' and it['body'] is not None and '{' not in it['path'])
    path = '/myshop' + post['path']
    body = post['body']
    toks = S.mint(abr.MYSHOP_AUD, workers, 'k')
    app_call(S.app_ip['myshop'], 'POST', '/__reset')
    rows: list = []
    lock = threading.Lock()

    def work(k):
        rng = random.Random(1000 + k)
        for i in range(each):
            gap = 0.0 if i == 0 else rng.uniform(lo, hi)
            time.sleep(gap if i else rng.uniform(0, hi))
            r = S.E.front.call('POST', path, toks[k], body=body, headers={'Content-Type': 'application/json'}, timeout=30)
            with lock:
                rows.append((time.time(), str(r['status']), r['seconds'], round(gap, 3), r['body'][:80].decode('utf-8', 'replace')))
    t0 = time.time()
    threads = [threading.Thread(target=work, args=(k,)) for k in range(workers)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    stats = app_call(S.app_ip['myshop'], 'GET', '/__stats') or {}
    by = Counter(r[1] for r in rows)
    bad = [{'at s': round(r[0] - t0, 1), 'status': r[1], 'gap before it (s)': r[3], 'seconds': round(r[2], 3), 'body': r[4]} for r in rows if r[1] != '200']
    out = {'label': label, 'pause between requests': [lo, hi], 'callers': workers, 'requests sent': len(rows), 'status': dict(by), 'seconds': round(time.time() - t0),
           'application: requests / accepted connections': [stats.get('requests'), stats.get('accepted_connections')], 'not 200 (first 8)': bad[:8]}
    note(f'   {label}: {len(rows)} POSTs, pauses {lo}-{hi} s: {dict(by)}  (application saw {stats.get("requests")}, accepted {stats.get("accepted_connections")} connections)')
    return out


def scenario_K(a, sessions):
    """What the bridge's connection reuse (ADR-0035) must and must not do.
    1. The application closes a connection after 2 s idle. The bridge keeps one 1 s: POSTs (never replayed) at random pauses between 0.3 and 3 s all get the application's answer.
       A second pass has the pauses around 2.0 s (1.9 to 2.1), where the race would be, and a control where the bridge's idle time is forced to 10 s, longer than the application's.
    2. Under sustained load the connections to the application are reused and the bridge's TIME_WAIT stays far below the port range."""
    with quiet():
        S = main_session(a, sessions)
        out = {}
        t_k = time.time()
        out['application restarted with -idle-timeout 2s'] = restart_myshop_app(S, '2s')
        # one caller: with several, some request always arrives within a second of the last, the bridge's connection to the application never idles, and the race cannot happen
        # (first try with 8 callers: 360 POSTs used 1 to 7 connections in all, 0 failures, with and without the control)
        workers, each, each_edge = (1, 300, 150) if not a.quick else (1, 8, 6)
        out['bridge keepalive_timeout in force'] = set_bridge_idle(S, 1)
        out['1a idle time 1 s (as generated): pauses 0.3-3 s'] = idle_race(a, S, 'idle 1 s, pauses 0.3-3 s', 0.3, 3.0, workers, each)
        out['1b idle time 1 s (as generated): pauses 1.9-2.1 s'] = idle_race(a, S, 'idle 1 s, pauses 1.9-2.1 s', 1.9, 2.1, workers, each_edge)
        out['bridge nginx logs, idle 1 s'] = nginx_alerts(S, t_k)
        t_c = time.time()
        out['CONTROL bridge keepalive_timeout in force'] = set_bridge_idle(S, 10)
        out['1c CONTROL idle time 10 s: pauses 0.3-3 s'] = idle_race(a, S, 'idle 10 s (control), pauses 0.3-3 s', 0.3, 3.0, workers, each)
        out['1d CONTROL idle time 10 s: pauses 1.9-2.1 s'] = idle_race(a, S, 'idle 10 s (control), pauses 1.9-2.1 s', 1.9, 2.1, workers, each_edge)
        out['bridge nginx logs, control'] = nginx_alerts(S, t_c)
        out['bridge keepalive_timeout restored'] = set_bridge_idle(S, 1)
        out['application restarted without an idle timeout'] = restart_myshop_app(S, '0')
        toks = S.mint(abr.MYSHOP_AUD, 200, 'a')
        d = dur(a, 60)
        rate = 1000
        drain(S)
        s = run_load(S, f'K2-{rate}', {'mode': 'rate', 'rate': rate, 'duration_s': d, 'warmup_s': warm(d), 'target': tgt(S), 'routes': small_gets(S)}, toks)
        show(s)
        r = row(s)
        n, c = r['app_requests'] or 0, r['app_accepted_connections'] or 0
        r['connections the application accepted per 100 requests'] = round(100 * c / max(1, n), 2)
        out[f'2 sustained {rate}/s for {d:.0f} s, small GETs, idle time 1 s'] = r
        out['bridge nginx logs, sustained'] = nginx_alerts(S, s['t0'])
        say('K the bridge keeps connections to the application (ADR-0035)', out)


def scenario_Kedge(a, sessions):
    """K's race again with the pauses squeezed to 1.994-2.006 s (the application closes at 2 s), as many times as it takes, first with the bridge's idle time forced to 10 s (the control), then as generated."""
    with quiet():
        S = main_session(a, sessions)
        out = {'application restarted with -idle-timeout 2s': restart_myshop_app(S, '2s')}
        n = 250 if not a.quick else 8
        out['CONTROL bridge keepalive_timeout in force'] = set_bridge_idle(S, 10)
        out['CONTROL idle 10 s, pauses 1.994-2.006 s'] = idle_race(a, S, 'idle 10 s (control), pauses 1.994-2.006 s', 1.994, 2.006, 1, n)
        out['bridge keepalive_timeout as generated'] = set_bridge_idle(S, 1)
        out['idle 1 s, pauses 1.994-2.006 s'] = idle_race(a, S, 'idle 1 s, pauses 1.994-2.006 s', 1.994, 2.006, 1, n)
        out['bridge nginx logs'] = nginx_alerts(S, time.time() - 1500)
        say('Kedge the idle race squeezed around the application\'s 2 s', out)

def scenario_N(a, sessions):
    """The connection tables (ADR-0035): the descriptor limits inside the front and the bridge, nginx's own warnings at start, and 1500 callers at once against a slow application (2 s per request)."""
    S = main_session(a, sessions)
    out = {}
    for ct in ('front', 'backend-bridge'):
        lim = docker('exec', S.ct(ct), 'sh', '-c', 'echo soft $(ulimit -Sn) hard $(ulimit -Hn); for p in /proc/[0-9]*; do n=$(cat $p/comm 2>/dev/null); [ "$n" = nginx ] && echo "pid ${p#/proc/} $(grep "Max open files" $p/limits)"; done', check=False)
        logs = docker('logs', S.ct(ct), check=False)
        bad = [l for l in (logs.stdout + logs.stderr).splitlines() if re.search(r'rlimit|setrlimit|exceed open file|worker_connections are not enough|\[alert\]|\[emerg\]', l)]
        out[ct] = {'limits seen inside the container (shell, then every nginx process)': lim.stdout.strip().splitlines(), 'log lines about rlimit / alerts since the container started': bad[:5], 'count': len(bad)}
    toks = S.mint(abr.MYSHOP_AUD, 200, 'a')
    slow = [route(abr.PLAIN_GET, name='slow', query='resp=512&delay=2000')]
    d = dur(a, 30)
    t0 = time.time()
    tcp = []

    def sample(t_start):
        """TCP states in the front's network namespace (shared with the gateway) every 3 s: by state, for the connections to the gateway's listener (port 8081) and the listener's queue."""
        pid = S.sampler.cpids['front']
        names = {'01': 'ESTAB', '02': 'SYN_SENT', '03': 'SYN_RECV', '06': 'TIME_WAIT', '08': 'CLOSE_WAIT', '0A': 'LISTEN'}
        while time.time() < t_start + d + 5:
            time.sleep(3)
            try:
                c, q = Counter(), 0
                for line in Path(f'/proc/{pid}/net/tcp').read_text().splitlines()[1:]:
                    f = line.split()
                    if f[2].endswith(':1F91') or f[1].endswith(':1F91'):
                        c[names.get(f[3], f[3])] += 1
                        if f[3] == '0A' and f[1].endswith(':1F91'):
                            q = int(f[4].split(':')[1], 16)
                tcp.append({'at s': round(time.time() - t_start), 'states for port 8081': dict(c), 'accept queue now': q})
            except OSError:
                pass
    s = run_jobs(S, 'N-1500', [{'name': 'g', 'cfg': {'mode': 'conc', 'concurrency': 1500, 'duration_s': d, 'warmup_s': 5, 'target': tgt(S), 'routes': slow, 'timeout_ms': 30000}, 'tokens': toks}], during=sample)
    out['TCP states for the gateway listener (8081) in the front/gateway namespace during the run'] = tcp
    show(s)
    out['1500 callers at once, every request 2 s in the application'] = {**row(s), 'app max in flight': (s['apps']['myshop'] or {}).get('max_in_flight'),
                                                                        'generator max in flight': s['generator'].get('max_in_flight'), 'latency_ms_by_status': s['latency_ms_by_status']}
    out['front and bridge nginx logs during the run'] = nginx_alerts(S, t0 - 5)
    out['connection counts inside the containers right after'] = {ct: docker('exec', S.ct(ct), 'sh', '-c', 'cat /proc/net/sockstat | head -2', check=False).stdout.strip() for ct in ('front', 'backend-bridge')}
    say('N connection tables and descriptor limits (ADR-0035)', out)

SCENARIOS['A'] = scenario_A
SCENARIOS['B'] = scenario_B
SCENARIOS['C'] = scenario_C
SCENARIOS['D'] = scenario_D
SCENARIOS['E'] = scenario_E
SCENARIOS['F'] = scenario_F
SCENARIOS['G'] = scenario_G
SCENARIOS['H'] = scenario_H
SCENARIOS['Coff'] = scenario_Coff
SCENARIOS['E3'] = scenario_E3
SCENARIOS['K'] = scenario_K
SCENARIOS['Kedge'] = scenario_Kedge
SCENARIOS['N'] = scenario_N
NOT_DEFAULT = {'E3', 'K', 'Kedge', 'N'}



def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--openapi', required=True, type=Path)
    ap.add_argument('--work', required=True, type=Path)
    ap.add_argument('--out', type=Path)
    ap.add_argument('--bundle', type=Path)
    ap.add_argument('--scenarios', default='A,B,C,D,E,F,G,H')
    ap.add_argument('--quick', action='store_true', help='short steps (development of this script; the numbers are not the ones to report)')
    ap.add_argument('--keep', action='store_true')
    ap.add_argument('--cap', type=int, help='the error-free rate A found, for a run of C, G, H or F without A before it (they take their rates from it)')
    a = ap.parse_args()
    if a.cap:
        STATE['cap'] = a.cap
    a.work = a.work.resolve()
    shutil.rmtree(a.work, ignore_errors=True)
    a.work.mkdir(parents=True)
    a.quick_factor = 0.15 if a.quick else 1.0
    wanted = [s for s in a.scenarios.split(',') if s]
    error, sessions = None, []
    started = time.time()
    try:
        build_tools(a)
        for name, fn in SCENARIOS.items():
            if (name in wanted or any(name.startswith(w) for w in wanted)) and (name not in NOT_DEFAULT or name in wanted):
                note(f'===== scenario {name}')
                fn(a, sessions)
    except BaseException as exc:  # noqa: BLE001
        import traceback
        error = traceback.format_exc()
        print(error, flush=True)
    finally:
        for S in sessions:
            try:
                S.down(a.keep)
            except Exception as exc:  # noqa: BLE001
                print('teardown:', exc)
        if not a.keep:
            say('left over after teardown', left_over())
        R['runs'] = SCENARIO_LOG
        R['total_seconds'] = round(time.time() - started)
        if error:
            R['error'] = error
        out = a.out or (a.work / 'report.json')
        out.write_text(json.dumps(R, indent=1, ensure_ascii=False, default=str))
        out.with_suffix('.txt').write_text('\n\n'.join(f'### {k}\n' + json.dumps(v, indent=1, ensure_ascii=False, default=str) for k, v in R.items() if k != 'runs'))
        print('REPORT JSON:', out)
    return 1 if error or BAD else 0


if __name__ == '__main__':
    sys.exit(main())
