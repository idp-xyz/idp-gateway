#!/usr/bin/env python3
"""Rehearsal of replacing the package of the three gateway pools of the host, with exactly the script that is run there (swap-pool.sh).

The pools, set up as the host has them, by the real install.sh of the OLD package of each, docker compose, the real keeper:
  wanbexpress  egress, published through gateway-fabric by a stand-in Fabric (old package: --old)
  sfintl       egress with provider-signer, published through gateway-fabric by a stand-in Fabric (old package: --old)
  ingress      two backends behind the bridge, gateway-limiter, caller_errors JSON, published by hand (old package: --old-ingress, else --old)
Units are systemd on the host; here a small `systemctl` on PATH (this file, run as `systemctl`) starts and stops the processes from the
ExecStart of the generated units, so the script runs unchanged. Carriers, the applications behind the bridge, the PDP and the sign-in keys
are stand-ins.

For every pool, with a caller every 0.1 s on EVERY pool (open loop: a request is sent on time whether or not the previous one has answered):
  --check-only (and that it changes nothing), forward with one request that takes 5 s in flight and back with one of 7 s (the gateway of a
  package with GATEWAY_DRAIN has to answer it), a publication / `install.sh start` after each swap, the refusals (an open Fabric publication;
  a file changed by hand), new packages that do not come up (the script has to put the old one back by itself), forward with a 7 s request,
  back and forward with nothing in flight, and on the egress pools the caller check
  (SWAP_CALLER_CHECK): with ADR-0010 SH-15 made on purpose, and with a check that always fails. Every other swap runs with a passing one.

  flock /tmp/idp-up/docker.lock python3 pool_package_swap_rehearsal.py --old <bundle the pools run> \\
      --new <new bundle> --work <dir> [--old-ingress <bundle>] [--kind all] [--compose-plugin <docker-compose 2.40.3>]

--work is deleted and made anew. Docker names start with idp-gateway-up-swap. Exit code 0 only if every check held.
The syslog address is 127.0.0.1 as on the host and logd listens there; this machine drops datagrams over 1472 bytes on it (ADR-0033 fact
20), so some log records are lost here. Nothing in this rehearsal reads them, and nothing in .env is changed after `layout`.
"""
from __future__ import annotations

import os
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))


# ---------------------------------------------------------------------------------------------------------------- `systemctl`
def systemctl(argv: list[str]) -> int:
    """cat, start, stop, is-active, show -p MainPID --value. Units in $SWAP_UNITS, one pid file per started unit in $SWAP_RUN."""
    import signal, time
    import fabric_pool
    units, run = Path(os.environ['SWAP_UNITS']), Path(os.environ['SWAP_RUN'])
    verb, rest = argv[0], [a for a in argv[1:] if not a.startswith('-') and a != 'MainPID']
    name = rest[-1]
    pidfile = run / f'{name}.pid'

    def pid() -> int:
        try:
            n = int(pidfile.read_text())
            state = Path(f'/proc/{n}/stat').read_text().rsplit(')', 1)[1].split()[0]
            return 0 if state == 'Z' else n
        except (OSError, ValueError, IndexError):
            return 0

    if verb == 'cat':
        if not (units / name).exists():
            print(f'No files found for {name}.', file=sys.stderr)
            return 1
        print(f'# {units / name}\n{(units / name).read_text()}', end='')
    elif verb == 'is-active':
        return 0 if pid() else 3
    elif verb == 'show':
        print(pid())
    elif verb == 'start':
        if not pid():
            child = fabric_pool.FabricPool._exec(None, units / name, run / f'{name}.log')
            pidfile.write_text(str(child.pid))
    elif verb == 'stop':
        n = pid()
        if n:
            os.kill(n, signal.SIGTERM)
            end = time.time() + 30
            while pid() and time.time() < end:
                time.sleep(0.05)
            if pid():
                os.kill(n, signal.SIGKILL)
        pidfile.unlink(missing_ok=True)
    else:
        print(f'systemctl stand-in: unknown verb {verb}', file=sys.stderr)
        return 1
    return 0


# ---------------------------------------------------------------------------------------------------------------- SWAP_CALLER_CHECK
def callcheck(argv: list[str]) -> int:
    """One real call with a token, as an operator's caller check makes it: exit 0 if it is answered 200. <call.json> [sh15 <flag file>].

    With `sh15`, the FIRST run first puts the gateway where ADR-0010 SH-15 has it: gateway-authz stopped, the gateway started, one call
    through it, gateway-authz started again. Then, like every run, it makes the call."""
    import http.client, json, subprocess, time
    c = json.loads(Path(argv[0]).read_text())

    def call():
        try:
            h = http.client.HTTPConnection('127.0.0.1', c['port'], timeout=10)
            h.request(c['method'], c['path'], body=c['body'].encode() if c['body'] else None, headers=c['headers'])
            r = h.getresponse()
            return r.status, r.read()[:200]
        except OSError as exc:
            return 0, str(exc).encode()

    if argv[1:2] == ['sh15'] and not Path(argv[2]).exists():
        Path(argv[2]).write_text('made')
        d = lambda *a: subprocess.run(['docker', *a], check=True, capture_output=True)
        d('stop', c['authz'])
        d('restart', c['gateway'])
        for _ in range(50):
            seen = call()
            if seen[0] not in (0, 502):
                break
            time.sleep(0.2)
        print('made SH-15: with gateway-authz stopped the started gateway answered', seen)
        d('start', c['authz'])
        time.sleep(1)
    seen = call()
    print('caller check:', seen)
    return 0 if seen[0] == 200 else 1


if __name__ == '__main__' and sys.argv[1:2] == ['systemctl']:
    sys.exit(systemctl(sys.argv[2:]))
if __name__ == '__main__' and sys.argv[1:2] == ['callcheck']:
    sys.exit(callcheck(sys.argv[2:]))


import argparse, hashlib, http.client, json, re, shutil, subprocess, threading, time, types  # noqa: E402
from concurrent.futures import ThreadPoolExecutor  # noqa: E402

import rig  # noqa: E402
import upgrade_rehearsal as ur  # noqa: E402
import capacity_upgrade_rehearsal as cu  # noqa: E402
import fabric_pool as fp  # noqa: E402
from upgrade_rehearsal import sh, docker  # noqa: E402

PREFIX = 'idp-gateway-up-swap'
SF_HOST, SF_TARGET = 'sf.rehearsal.example', 'fabric-target:rehearsal-sfintl'
SF_APP = {'app_key': 'APPKEY-R', 'app_secret': 'APPSECRET-R-0123456789', 'encoding_aes_key': 'A' * 43, 'api_username': 'user1'}
SLOW_SECONDS = 5      # a slow request, sent while `layout` runs: answered whatever package the pool runs
LONG_SECONDS = 7      # one sent as the gateway is told to stop (the SF signer gives a carrier 8 s at most). A gateway of a package before GATEWAY_DRAIN
                      # waits 5 s and cuts it, unless it goes on accepting for a while first; one that waits longer than this has to answer it.
INTERVAL = 0.1
ONE_SHOT = ('place', 'egress', 'confirm', 'signer-egress')
FAILED: list[str] = []


def log(msg: str):
    print(f'[{time.strftime("%H:%M:%S")}] {msg}', flush=True)


def check(what: str, ok, seen=None):
    log(('ok    ' if ok else 'FAIL  ') + what + ('' if ok or seen is None else f': {str(seen)[:1500]}'))
    if not ok:
        FAILED.append(what)


def sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def resum(bundle: Path):
    """SHA256SUMS of a COPY of a bundle that this rehearsal changed (the script refuses a bundle that does not match its sums)."""
    files = sorted(p for p in bundle.rglob('*') if p.is_file() and p.name != 'SHA256SUMS')
    (bundle / 'SHA256SUMS').write_text(''.join(f'{sha(p.read_bytes())}  ./{p.relative_to(bundle)}\n' for p in files))


def copy_bundle(src: Path, dst: Path, old: str, new: str) -> Path:
    shutil.rmtree(dst, ignore_errors=True)
    shutil.copytree(src, dst, symlinks=True)
    f = dst / 'compose/compose.yml'
    text = f.read_text()
    assert len(re.findall(old, text, re.M)) == 1, old
    f.write_text(re.sub(old, lambda m: new, text, flags=re.M))
    resum(dst)
    return dst


def replace(text: str, old: str, new: str) -> str:
    assert old in text, old
    return text.replace(old, new)


# ---------------------------------------------------------------------------------------------------------------- the pools
class SfPool(fp.FabricPool):
    """The SF pool published by gateway-fabric: FabricPool with the intents of sfintl."""

    def envelope(self, route, generation, key, release, approval=None, **overrides):
        # the signer's catalogue name has no dot, which an intent may not carry: its dotted name (rewrite_authority), as the portal may send it
        signer = self.pool_base()['provider']['rewrite_authority']
        out = super().envelope(route, generation, key, release, approval, **{'provider_id': 'sfintl', 'contract_ref': 'consumer-api-sfintl-v1',
                               'upstream_hostname': signer, 'upstream_sni': signer, **overrides})
        out['target_id'] = SF_TARGET
        return out


class Rehearsal:
    def __init__(self, a):
        self.a = a
        ingress_old = (a.old_ingress or a.old).resolve()
        self.env = cu.Env(types.SimpleNamespace(old=ingress_old, new=a.new.resolve(), work=a.work.resolve()))
        self.work = self.env.work
        self.old, self.old_ingress, self.new = a.old.resolve(), ingress_old, a.new.resolve()
        self.script = a.script.resolve()
        self.units, self.run = self.work / 'units', self.work / 'run'
        shim = self.work / 'shim'
        for d in (self.units, self.run, shim):
            d.mkdir()
        (shim / 'systemctl').write_text(f'#!/bin/sh\nexec {sys.executable} {Path(__file__).resolve()} systemctl "$@"\n')
        (shim / 'systemctl').chmod(0o755)
        os.environ.update(PATH=f'{shim}:{os.environ["PATH"]}', SWAP_UNITS=str(self.units), SWAP_RUN=str(self.run))
        if a.compose_plugin:
            plugins = self.work / 'docker-config/cli-plugins'
            plugins.mkdir(parents=True)
            shutil.copy(a.compose_plugin.resolve(), plugins / 'docker-compose')
            (plugins / 'docker-compose').chmod(0o755)
            os.environ['DOCKER_CONFIG'] = str(plugins.parent)
        # the operator CA and the console's certificate where ops.sh puts them: $OPS_ROOT/ca/ca.crt, $OPS_ROOT/console/client.{crt,key}
        ops = self.work / 'opsroot'
        for d in ('ca', 'console'):
            (ops / d).mkdir(parents=True)
        shutil.copy(self.env.opsdir / 'ops-ca.crt', ops / 'ca/ca.crt')
        shutil.copy(self.env.opsdir / 'console.crt', ops / 'console/client.crt')
        shutil.copy(self.env.opsdir / 'console.key', ops / 'console/client.key')
        self.ops_ca = ops / 'ca/ca.crt'
        self.pools: dict = {}
        self.otlp_tokens: dict[str, str] = {}
        self.logd: subprocess.Popen | None = None
        self.report: dict = {'script sha256': sha(self.script.read_bytes()), 'compose': sh(['docker', 'compose', 'version', '--short']).stdout.strip(),
                             'engine': sh(['docker', 'version', '--format', '{{.Server.Version}}']).stdout.strip(),
                             'packages': {n: (b / 'SOURCE').read_text().split()[3] for n, b in (('old egress', self.old), ('old ingress', ingress_old), ('new', self.new))}}
        self._tokens: dict = {}

    def note(self, key: str, value):
        self.report[key] = value
        log(f'== {key}: {json.dumps(value, ensure_ascii=False, default=str)[:2000]}')

    # -------------------------------------------------------------- building
    def unit(self, verb: str, pool, which: str) -> subprocess.CompletedProcess:
        return sh(['systemctl', verb, f'{pool.pool_name}-{which}.service'])

    def stand_ins(self):
        env, w = self.env, self.work
        carrier = replace(fp.CARRIER_SCRIPT, 'if n: self.rfile.read(n)',
                          'body = self.rfile.read(n) if n else b""\n        if b"SLOW:" in body: time.sleep(int(body.split(b"SLOW:")[1].split(b\'"\')[0]))')
        (w / 'carrier.py').write_text(carrier)
        cu.APP = replace(cu.APP, 'REQ[0] += 1', 'REQ[0] += 1\n            if b"SLOW:" in b: __import__("time").sleep(int(b.split(b"SLOW:")[1].split(b\'"\')[0]))')
        (w / 'app.py').write_text(cu.APP)
        (w / 'pdp.py').write_text(ur.PDP_STUB)
        (w / 'sf-state.json').write_text(json.dumps({'admin_secret': 'adm', 'token_lifetime_seconds': 7200, 'apps': [SF_APP]}))
        env.procs.append(subprocess.Popen(['python3', str(w / 'pdp.py'), str(env.pdp_port)], stdout=subprocess.DEVNULL, stderr=subprocess.STDOUT))
        env.procs.append(subprocess.Popen(['python3', str(rig.ROOT / 'tests/integration/sfintl/mock_sfintl.py'), '--port', str(env.mock_port), '--host', '0.0.0.0',
                                           '--state', str(w / 'sf-state.json')], stdout=open(w / 'sf-mock.log', 'wb'), stderr=subprocess.STDOUT))
        time.sleep(1)

    def egress_pool(self, kind: str):
        env, w = self.env, self.work
        if kind == 'wanbexpress':
            self.old_l = fp.localize(self.old, w / 'bundles/old-wanb', w / 'carrier.py')
            self.new_l = fp.localize(self.new, w / 'bundles/new-wanb', w / 'carrier.py')
            for b in (self.old_l, self.new_l):
                resum(b)
            old, new, cls = self.old_l, self.new_l, fp.FabricPool
        else:
            old, new, cls = self.old, self.new, SfPool
        p = cls(w, kind[:4], env.host_ip, env.logd_port, fp.CARRIER_PORT, env.pdp_port)
        # FabricPool names its root and site.env after wanbexpress: each pool here has its own
        p.name, p.root, p.site = kind, self.work / 'host/pools' / kind, self.work / f'{kind}.site.env'
        p.F = p.root / 'fabric'
        p.pool_name = f'{PREFIX}-{kind}'
        p.old, p.new, p.kind_name = old, new, kind
        p.ports.update(dict(zip(('authz_ops', 'keeper_ops', 'fabric_ops'), rig.free_ports(3))))
        more = dict(LOG_POOL=kind, OPS_CA_FILE=str(self.ops_ca), OPS_AUTHZ_PORT=str(p.ports['authz_ops']), KEEPER_OPS_PORT=str(p.ports['keeper_ops']),
                    FABRIC_OPS_PORT=str(p.ports['fabric_ops']), OTLP_ADDR=f'{env.host_ip}:{env.otlp_port}')
        if kind == 'sfintl':
            p.caller_host = SF_HOST
            more.update(CARRIER='sfintl', CALLER_HOST=SF_HOST, EXTRA_COMPOSE='', OTLP_STDOUT='local', FABRIC_TARGET_ID=SF_TARGET,
                        FABRIC_SIGNER_REF='signer:sfintl/sandbox', SF_CARRIER_URL=f'http://{env.host_ip}:{env.mock_port}/openapi/api/dispatch',
                        SF_PLAIN_HTTP_HOST=env.host_ip, SF_EGRESS_HOST=f'{env.host_ip}:{env.mock_port}')
        p.write_site(**more)
        p.install(old, 'layout')
        if kind == 'sfintl':
            shutil.copy(env.keys.jwks, p.root / 'pool/tls/jwks.json')
            ur.sf_authz_files(p, SF_APP, env.mock_port, fp.TENANT, fp.CLIENT, fp.ACCOUNT)
        else:
            p.authz_files(old, env.keys.jwks)
        self.otlp_tokens[kind] = (p.root / 'secrets/otlp-token').read_text().strip()
        p.install(old, 'config')
        p.install(old, 'fabric')
        p.install(old, 'start')
        for f in (p.F / 'units').glob('*.service'):
            shutil.copy(f, self.units / f.name)
        self.unit('start', p, 'fabric')
        p.wait_fabric()
        self.unit('start', p, 'keep')
        self.pools[kind] = p
        first = (('parcels.create', 'POST'), ('whoami.get', 'GET')) if kind == 'wanbexpress' else (('orders.create', 'POST'), ('agent-numbers.query', 'POST'))
        for operation, method in first:
            self.publish(p, operation, method, f'set up {kind}')
        if FAILED:
            rig.die(f'{kind} was not set up')

    def publish(self, p, operation: str, method: str, why: str) -> dict:
        n = p.state().get('generation', 0)
        key = f'{p.kind_name}-{operation}-{n:04d}-{int(time.time())}'.replace('.', '-')
        status, body, view = p.publish(p.route(operation, method), key, 'fabric-release:' + key)
        out = {'why': why, 'operation': operation, 'http': status, 'state': view.get('state'), 'generation': [n, p.state().get('generation')]}
        check(f'{why}: the stand-in Fabric publishes {operation}, ACTIVE, generation +1', status == 202 and view.get('state') == 'ACTIVE'
              and p.state().get('generation') == n + 1, {**out, 'body': body, 'view': view})
        return out

    def ingress_pool(self):
        env = self.env
        cu.NAME, cu.APP_NET = PREFIX, f'{PREFIX}-app'
        spec = cu.spec_two_backends

        def two_backends():
            s = spec()
            s['pool']['caller_errors'] = 'JSON'
            for b in s['backends']:
                b['route_timeout'] = '9s'
            return s
        finish = cu.finish_install

        def with_keeper_ops(env_, p, bundle, extra=None):
            with open(p.site, 'a') as f:
                f.write(f"KEEPER_OPS_PORT={p.ports['ops']}\nKEEPER_OPS_ROLLBACK=1\n")
            finish(env_, p, bundle, extra)

        def units_and_keeper(env_, p, bundle, tag):
            p.install(bundle, 'units', str(self.units))
            self.unit('start', p, 'keep')
        cu.spec_two_backends, cu.finish_install, cu.units_and_keeper = two_backends, with_keeper_ops, units_and_keeper
        env.logd_start = lambda *a: self.otlp_tokens.__setitem__('ingress', (self.work / 'host/pools/ingress/secrets/otlp-token').read_text().strip())
        p = cu.build_ingress(env)
        # build_ingress points GATEWAY_LOGD_ADDR of the generated .env at [::1] by hand (for large datagrams); the pools of the host
        # have what `layout` writes, and the swap refuses anything else: put it back, and recreate what was made from the edited file
        p.install(self.old_ingress, 'layout')
        p.install(self.old_ingress, 'start', env={'NOTE': 'rehearsal: .env as layout writes it'})
        p.old, p.new, p.kind_name = self.old_ingress, self.new, 'ingress'
        self.pools['ingress'] = p

    def start_logd(self):
        tokens = self.work / 'otlp-tokens'
        tokens.write_text(''.join(f'{k} {v}\n' for k, v in self.otlp_tokens.items()))
        tokens.chmod(0o600)
        (self.work / 'logs').mkdir(exist_ok=True)
        self.logd = subprocess.Popen([str(self.new / 'ops/bin/gateway-logd'), 'serve', '--listen', f'127.0.0.1:{self.env.logd_port}', '--dir', str(self.work / 'logs'),
                                      '--pools', 'ingress,sfintl,wanbexpress', '--max-size', '1GiB', '--otlp-listen', f'{self.env.host_ip}:{self.env.otlp_port}',
                                      '--otlp-tokens-file', str(tokens)], stdout=subprocess.DEVNULL, stderr=open(self.work / 'logd.stderr', 'wb'))

    # -------------------------------------------------------------- callers
    def token(self, subject: str, aud: str) -> str:
        value, made = self._tokens.get((subject, aud), (None, 0))
        if time.time() - made > 600:
            tenant, iss = (fp.TENANT, fp.ISSUER) if aud == fp.AUDIENCE else ('tenant-r', cu.ISSUER)
            value = self.env.keys.token(subject=subject, tenant=tenant, iss=iss, aud=aud)
            self._tokens[(subject, aud)] = (value, time.time())
        return value

    def requests(self, p) -> dict:
        """name -> (function of the sequence number giving (method, path, headers, body), is this the business answer)"""
        if p.kind_name == 'ingress':
            def get(prefix, aud):   # several callers: the limit per caller is 10/s
                return lambda i: ('GET', f'/{prefix}/v1/items', {'Authorization': 'Bearer ' + self.token(f'caller-{i % 5}', aud)}, None)
            return {f'ingress {n}': (get(n, f'aud-{n}'), lambda s, b: s == 200 and b == b'{"ok":true}') for n in ('app', 'shop')}
        head = {'Host': p.caller_host, 'X-Provider-Account': fp.ACCOUNT, 'Accept': 'application/json'}

        def with_token(method, path, body):
            extra = {'Content-Type': 'application/json'} if body else {}
            return lambda i: (method, path, {**head, **extra, 'Authorization': 'Bearer ' + self.token(fp.CLIENT, fp.AUDIENCE)}, body)
        if p.kind_name == 'wanbexpress':
            return {'wanbexpress': (with_token('GET', '/providers/wanbexpress/v1/whoami', None), lambda s, b: s == 200 and b'ProcessCode' in b)}
        body = json.dumps({'apiUsername': 'user1', 'customerOrderNo': 'PROBE'}).encode()
        return {'sfintl': (with_token('POST', '/providers/sfintl/v1/agent-number-queries', body), lambda s, b: s == 200 and b'"apiResultCode"' in b)}

    @staticmethod
    def one(port: int, method, path, headers, body, business, timeout=60) -> tuple[str, str]:
        """('right', '') or what the caller saw instead."""
        try:
            c = http.client.HTTPConnection('127.0.0.1', port, timeout=timeout)
            c.request(method, path, body=body, headers=headers)
            r = c.getresponse()
            data = r.read()
            c.close()
        except Exception as exc:  # noqa: BLE001
            return type(exc).__name__, str(exc)[:200]
        return ('right', '') if business(r.status, data) else (str(r.status), data[:200].decode('utf-8', 'replace'))

    def probe(self, stop: threading.Event, out: dict):
        makers = [(n, p, make, business) for p in self.pools.values() for n, (make, business) in self.requests(p).items()]
        ex = ThreadPoolExecutor(max_workers=400)

        def send(name, port, req, business):
            t = time.time()
            what, why = self.one(port, *req, business)
            out[name].append((t, time.time() - t, what, why))
        for n, *_ in makers:
            out[n] = []
        i, due = 0, time.time()
        while not stop.is_set():
            for name, p, make, business in makers:
                ex.submit(send, name, p.ports['callers'], make(i), business)
            i, due = i + 1, due + INTERVAL
            stop.wait(max(0, due - time.time()))
        ex.shutdown(wait=True)

    @staticmethod
    def summary(rows: list, t0: float) -> dict:
        rows = sorted(rows)
        gaps, cur = [], None
        for t, took, what, why in rows:
            if what == 'right':
                cur = None
                continue
            if cur is None:
                cur = {'at': round(t - t0, 2), 'first': t, 'last': t, 'n': 0, 'saw': {}, 'bodies': []}
                gaps.append(cur)
            cur['last'], cur['n'] = t, cur['n'] + 1
            cur['saw'][what] = cur['saw'].get(what, 0) + 1
            if why and why[:120] not in cur['bodies'] and len(cur['bodies']) < 3:
                cur['bodies'].append(why[:120])
        for g in gaps:
            g['seconds'] = round(g.pop('last') - g.pop('first') + INTERVAL, 2)
        return {'requests': len(rows), 'not right': sum(g['n'] for g in gaps), 'gaps': gaps,
                'slowest answer (s)': round(max((r[1] for r in rows), default=0), 2), 'slowest right answer (s)': round(max((r[1] for r in rows if r[2] == 'right'), default=0), 2)}

    def slow_request(self, p, seconds: int) -> tuple:
        """A request the carrier / application answers after `seconds`."""
        name, (make, business) = next(iter(self.requests(p).items()))
        method, path, headers, _ = make(0)
        headers = {**headers, 'Content-Type': 'application/json'}
        if p.kind_name == 'wanbexpress':
            method, path, body = 'POST', '/providers/wanbexpress/v1/parcels', b'{"note":"SLOW:%d"}' % seconds
        elif p.kind_name == 'ingress':
            method, body = 'POST', b'{"note":"SLOW:%d"}' % seconds
        else:
            c = http.client.HTTPConnection('127.0.0.1', self.env.mock_port, timeout=10)
            c.request('POST', f'/admin/fault?kind=slow&seconds={seconds}', headers={'X-Poc-Admin': 'adm'})
            assert c.getresponse().status == 200
            c.close()
            path = '/providers/sfintl/v1/orders'
            body = json.dumps({'apiUsername': 'user1', 'customerOrderNo': f'SLOW{int(time.time() * 1000)}'[:30], 'platformOrderId': 'p1', 'parcelQuantity': 1,
                               'senderInfo': {'country': 'CN'}, 'receiverInfo': {'country': 'US'}, 'parcelInfoList': [{'weight': 1}]}).encode()
        right = (lambda s, b: s == 200 and b'SLOW' in b) if p.kind_name == 'ingress' else business
        t = time.time()
        what, why = self.one(p.ports['callers'], method, path, headers, body, right)
        return t, round(time.time() - t, 2), what, why

    def waits(self, p) -> int:
        """How long the gateway that runs now waits for requests in flight when it is stopped: what its container says, else its default."""
        env = json.loads(docker('inspect', '-f', '{{json .Config.Env}}', f'{p.pool_name}-agentgateway-1').stdout)
        return next((int(v.split('=', 1)[1].rstrip('s')) for v in env if v.startswith('CONNECTION_TERMINATION_DEADLINE=')), 5)

    @staticmethod
    def other_authz(p) -> bool:
        return sha((p.old / 'bin/gateway-authz').read_bytes()) != sha((p.new / 'bin/gateway-authz').read_bytes())

    # -------------------------------------------------------------- what a pool is made of
    def containers(self, p) -> dict:
        return cu.snap(p)

    def state_of(self, p) -> dict:
        """Containers, processes and files of a pool: what a refusal must leave exactly as it was."""
        files = {str(f.relative_to(p.root)): sha(f.read_bytes()) for d in ('bin', 'deploy', 'pool/config', 'pool/history') for f in sorted((p.root / d).rglob('*')) if f.is_file()}
        pids = {f.name: f.read_text() for f in self.run.glob(f'{p.pool_name}-*.pid')}
        return {'containers': self.containers(p), 'files': files, 'processes': pids}

    def caller_check(self, p, mode: str) -> dict:
        """The environment of the script: SWAP_CALLER_CHECK as an operator would set it. mode: 'call', 'sh15', 'fails', '' (not set)."""
        env = {k: v for k, v in os.environ.items() if k != 'SWAP_CALLER_CHECK'}
        if mode == 'fails':
            env['SWAP_CALLER_CHECK'] = 'echo this check always fails; exit 1'
        elif mode:
            make, _ = next(iter(self.requests(p).values()))
            method, path, headers, body = make(1)
            cid = lambda s: f'{p.pool_name}-{s}-1'
            f, flag = self.work / f'callcheck-{p.kind_name}.json', self.work / f'sh15-{p.kind_name}'
            flag.unlink(missing_ok=True)
            f.write_text(json.dumps({'port': p.ports['callers'], 'method': method, 'path': path, 'headers': headers, 'body': body.decode() if body else None,
                                     'gateway': cid('agentgateway'), 'authz': cid('gateway-authz')}))
            f.chmod(0o600)
            env['SWAP_CALLER_CHECK'] = f'{sys.executable} -B {Path(__file__).resolve()} callcheck {f}' + (f' sh15 {flag}' if mode == 'sh15' else '')
        return env

    def script_run(self, p, bundle: Path, on_line=None, args=(), call='call') -> tuple[int, list]:
        proc = subprocess.Popen(['bash', str(self.script), str(p.site), str(bundle), *args], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
                                env=self.caller_check(p, call))
        lines = []
        for line in proc.stdout:
            lines.append((time.time(), line.rstrip()))
            print('      | ' + line.rstrip(), flush=True)
            if on_line:
                on_line(line, proc)
        return proc.wait(), lines

    def measured(self, p, bundle: Path, label: str, slow=SLOW_SECONDS, expect=0, on_line=None, args=(), call='call', one_gap=True, says=()) -> dict:
        log(f'---------------- {p.kind_name}: {label}')
        stop, rows, slowly, waits = threading.Event(), {}, [], self.waits(p)
        moment = 'layout with the new bundle' if slow <= SLOW_SECONDS else 'agentgateway (new requests may still be served'
        prober = threading.Thread(target=self.probe, args=(stop, rows))
        prober.start()
        time.sleep(2)
        before = self.containers(p)
        workers = []

        def watch(line, proc):
            if slow and not workers and moment in line:
                workers.append(threading.Thread(target=lambda: slowly.append(self.slow_request(p, slow))))
                workers[0].start()
            if on_line:
                on_line(line, proc)
        t0 = time.time()
        rc, lines = self.script_run(p, bundle, watch, args, call)
        t1 = time.time()
        for w in workers:
            w.join()
        time.sleep(3)
        stop.set()
        prober.join()
        out = {'exit': rc, 'script seconds': round(t1 - t0, 1), 'containers': {k: v for k, v in cu.snap_diff(before, self.containers(p)).items() if v},
               'callers': {n: self.summary(r, t0) for n, r in rows.items()}}
        if slowly:
            t, took, what, why = slowly[0]
            out['slow request'] = {'takes (s)': slow, 'sent at': round(t - t0, 2), 'answered after (s)': took, 'saw': what if what == 'right' else f'{what} {why}'}
        check(f'{p.kind_name} {label}: the script exits {expect}', rc == expect, [l for _, l in lines][-8:])
        if slow and expect == 0:
            out['the gateway that was stopped waits (s)'] = waits
            if slow < max(waits, SLOW_SECONDS + 1):
                check(f'{p.kind_name} {label}: the request in flight got its answer (the gateway that was stopped waits {waits} s)', slowly and slowly[0][2] == 'right', out.get('slow request'))
            else:   # which of the two such a gateway does is not ours to choose; both are recorded in the report
                check(f'{p.kind_name} {label}: the request in flight got its answer, or was cut with 502 no sooner than 5 s after it was sent',
                      slowly and (slowly[0][2] == 'right' or (slowly[0][2] == '502' and slowly[0][1] >= 5)), out.get('slow request'))
        own = {n: r for n, r in out['callers'].items() if n.split()[0] == p.kind_name}
        others = {n: r['gaps'] for n, r in out['callers'].items() if n not in own and r['not right']}
        check(f'{p.kind_name} {label}: callers of the other pools saw nothing', not others, others)
        check(f'{p.kind_name} {label}: callers are served again at the end', all(rows[n] and sorted(rows[n])[-1][2] == 'right' for n in own), own)
        text = '\n'.join(l for _, l in lines)
        for what in says:
            check(f'{p.kind_name} {label}: the script says "{what}"', what in text, text[-900:])
        if expect == 0 and one_gap:
            check(f'{p.kind_name} {label}: one gap per caller stream, not two', all(len(r['gaps']) <= 1 for r in own.values()), own)
        self.note(f'{p.kind_name} {label}', out)
        return out

    # -------------------------------------------------------------- what follows a swap
    def after_swap(self, p, bundle: Path, step: int):
        label = ('forward' if bundle == p.new else 'back')
        if p.kind_name == 'ingress':
            before = self.containers(p)
            r = p.install(bundle, 'start', env={'NOTE': f'after swap {label}'}, check=False)
            d = cu.snap_diff(before, self.containers(p))
            d['restarted (same container, new start time)'] = [s for s in d['restarted (same container, new start time)'] if s not in ONE_SHOT]
            check(f'ingress after {label}: `install.sh start` works and recreates or restarts nothing', r.returncode == 0 and not any(d.values()), (r.returncode, d, r.stdout[-400:], r.stderr[-400:]))
        else:
            ops = {'wanbexpress': (('parcels.get', 'GET'), ('parcels.delete', 'DELETE'), ('parcels.get', 'GET')),
                   'sfintl': (('orders.cancel', 'POST'), ('labels.print', 'POST'), ('orders.cancel', 'POST'))}[p.kind_name]
            self.publish(p, *ops[step], f'{p.kind_name} after {label}')
        for name, (make, business) in self.requests(p).items():
            seen = self.one(p.ports['callers'], *make(1), business)
            check(f'{name} after {label}: a call passes', seen[0] == 'right', seen)

    def same_inputs(self, p):
        """What the script leaves out: `config` of the new package writes the same snapshot, and the units it generates are the same."""
        snapshot = p.root / 'control/snapshots/pool.yaml'
        before = sha(snapshot.read_bytes())
        p.install(p.new, 'config')
        check(f'{p.kind_name}: `config` of the new package writes the same snapshot, byte for byte', sha(snapshot.read_bytes()) == before)
        texts = []
        for tag, bundle in (('old', p.old), ('new', p.new)):
            d = self.work / f'units-check-{tag}-{p.kind_name}'
            p.install(bundle, 'units', str(d))
            text = ''.join(f.read_text() for f in sorted(d.glob('*.service')))
            if p.kind_name != 'ingress':   # the unit of gateway-fabric comes from the step `fabric`: the same arguments to both packages' mkfabric.py
                text += sh(['python3', '-I', str(bundle / 'install/mkfabric.py'), 'unit', '--pool-name', p.pool_name, '--root', str(p.root), '--user', 'u', '--group', 'g',
                            '--listen', '127.0.0.1:1', '--target-id', 'fabric-target:x', '--identity', 'spiffe://idp.xyz/x', '--readback-port', '2', '--authz-port', '3000',
                            '--staging-image', 'i', '--staging-port', '4']).stdout
            texts.append(text)
        check(f'{p.kind_name}: the units of both packages are the same text', texts[0] == texts[1])

    # -------------------------------------------------------------- --check-only
    def everything_of(self, p) -> dict:
        """EVERY file and directory of the pool, container ids and start times, and the unit processes."""
        files = {}
        for f in sorted(p.root.rglob('*')):
            st = f.lstat()
            files[str(f.relative_to(p.root))] = (st.st_mode, st.st_uid, st.st_gid, sha(f.read_bytes()) if f.is_file() else None)
        ids = sh(['docker', 'ps', '-aq', '--no-trunc', '--filter', f'label=com.docker.compose.project={p.pool_name}']).stdout.split()
        containers = sorted(sh(['docker', 'inspect', '-f', '{{.Name}} {{.Id}} {{.State.StartedAt}} {{.State.Status}}', *ids]).stdout.splitlines())
        pids = {f.name: f.read_text() for f in self.run.glob(f'{p.pool_name}-*.pid')}
        return {'files': files, 'containers': containers, 'processes': pids}

    def check_only(self, p):
        temps = lambda: {str(f) for g in ('swap-pool.*', 'swap-compose.*') for f in Path('/var/tmp').glob(g)}
        before, held = self.everything_of(p), temps()
        restart = 'yes' if p.kind_name != 'ingress' and self.other_authz(p) else 'no'
        out = self.measured(p, p.new, 'check only', slow=0, args=['--check-only'],
                            says=['CHECK ONLY: every check passed', 'then cuts them', f'agentgateway recreated: yes; gateway-authz restarted: {restart}; no other'])
        after = self.everything_of(p)
        differ = {k: (before['files'].get(k), after['files'].get(k)) for k in set(before['files']) | set(after['files']) if before['files'].get(k) != after['files'].get(k)}
        check(f'{p.kind_name} check only: every file and directory of the pool is what it was, none new ({len(after["files"])} of them)', not differ, differ)
        check(f'{p.kind_name} check only: container ids and start times unchanged ({len(after["containers"])})', before['containers'] == after['containers'], (before, after['containers']))
        check(f'{p.kind_name} check only: keeper and gateway-fabric are the same processes', before['processes'] == after['processes'], (before['processes'], after['processes']))
        check(f'{p.kind_name} check only: its temporary copies are gone', temps() == held, temps() ^ held)
        check(f'{p.kind_name} check only: callers saw nothing', all(not c['not right'] for c in out['callers'].values()), out['callers'])
        for f in Path('/var/tmp').glob(f'swap-pool-check-{p.pool_name}-*'):
            shutil.copy(f, self.work / f'check-only-{p.kind_name}.log')
            f.unlink()

    # -------------------------------------------------------------- the caller check finds what the script's own checks cannot
    def caller_check_cases(self, p):
        if p.kind_name != 'ingress':    # the pool without gateway-authz has no such name to lose here
            # the check that makes SH-15 restarts gateway-authz; where both packages have the same one the script did not, and says so (exit 6)
            other = self.other_authz(p)
            self.measured(p, p.old, 'back, with SH-15 made on purpose', slow=0, expect=0 if other else 6, call='sh15', one_gap=False,
                          says=['the call with a token did NOT go through: restarting the gateway once', 'goes through after the restart of the gateway',
                                'DONE. Way back' if other else 'containers: agentgateway:recreated gateway-authz:restarted'])
            self.after_swap(p, p.old, 0)
            self.measured(p, p.new, 'forward, with a caller check that always fails', slow=0, expect=6, call='fails', one_gap=False,
                          says=['the call with a token still does NOT go through', 'FAIL  a call with a token goes through', 'SWAPPED AND SERVING'])
            self.after_swap(p, p.new, 2)

    # -------------------------------------------------------------- refusals and failures
    def untouched(self, p, what: str, needle: str, args=()):
        before = self.state_of(p)
        rc, lines = self.script_run(p, p.new, args=args)
        text = '\n'.join(l for _, l in lines)
        after = self.state_of(p)
        differs = [k for k in before if before[k] != after[k]]
        check(f'{p.kind_name}: refused ({what}), exit 3, nothing touched', rc == 3 and 'REFUSED, nothing was touched' in text and needle in text and not differs,
              (rc, differs, text[-500:]))

    def refusals(self, p):
        log(f'---------------- {p.kind_name}: refusals')
        conf = p.root / 'deploy/compose' / ('ingress-front.nginx.conf' if p.kind_name == 'ingress' else 'front.nginx.conf')
        kept = conf.read_bytes()
        with open(conf, 'ab') as f:
            f.write(b'# changed by hand\n')
        self.untouched(p, 'a file changed by hand', f'deploy/compose/{conf.name}')
        self.untouched(p, 'a file changed by hand, asked with --check-only', f'deploy/compose/{conf.name}', ['--check-only'])
        for f in Path('/var/tmp').glob(f'swap-pool-check-{p.pool_name}-*'):
            f.unlink()
        with open(conf, 'r+b') as f:      # the same inode: the container mounts this one file
            f.truncate(len(kept))
        if p.kind_name == 'ingress':
            return
        # a real publication without an end: gateway-authz does not answer while it is paused, so gateway-fabric waits for the registry's version
        cid = docker('ps', '-q', '--filter', f'label=com.docker.compose.project={p.pool_name}', '--filter', 'label=com.docker.compose.service=gateway-authz').stdout.strip()
        done: list = []
        docker('pause', cid)
        try:
            t = threading.Thread(target=lambda: done.append(self.publish(p, *(('whoami.get', 'GET') if p.kind_name == 'wanbexpress' else ('orders.create', 'POST')),
                                                                         f'{p.kind_name} open publication')))
            t.start()
            end = time.time() + 5
            while time.time() < end and not any(r.get('state') not in ('ACTIVE', 'REJECTED', 'CANCELED', 'FAILED', 'SUPERSEDED', 'REVOKED') for r in p.state().get('records', [])):
                time.sleep(0.05)
            self.untouched(p, 'a Fabric publication without an end', 'publication')
        finally:
            docker('unpause', cid)
        t.join()

    def failures(self, p, everything: bool):
        base = self.work / f'broken/{p.kind_name}'
        cases = [('the new gateway exits at once', copy_bundle(p.new, base / 'exits', r'^    command: \["-f", "config/config.yaml"\]$',
                                                              '    command: ["-f", "config/there-is-no-such-file.yaml"]'), True)]
        if everything:
            cases.append(('the image is not there', copy_bundle(p.new, base / 'image', r'^    image: \$\{GATEWAY_IMAGE:-.*$',
                                                               f'    image: {PREFIX}/none@sha256:{"0" * 64}'), False))
            front = re.search(r'\$\{FRONT_IMAGE:-([^}]+)\}', (p.new / 'compose/compose.yml').read_text()).group(1)
            cases.append(('the new gateway runs and never answers', copy_bundle(p.new, base / 'hangs', r'^    image: \$\{GATEWAY_IMAGE:-.*$',
                                                                               f'    image: {front}\n    entrypoint: ["sleep", "infinity"]'), True))
        for what, bundle, gap in cases:
            before = self.state_of(p)
            out = self.measured(p, bundle, f'failure: {what}', slow=0, expect=3 if what == 'the image is not there' else 4)
            after = self.state_of(p)
            same = {k: v for k, v in before['files'].items() if after['files'].get(k) != v}
            check(f'{p.kind_name} {what}: every file of bin/, deploy/, pool/config and the history is what it was', not same and set(after['files']) == set(before['files']), same)
            check(f'{p.kind_name} {what}: addresses unchanged', 'address changed' not in out['containers'], out['containers'])
            if not gap:
                check(f'{p.kind_name} {what}: callers saw nothing', all(not r['not right'] for r in out['callers'].values()), out['callers'])
            after_ok = {n: self.one(p.ports['callers'], *make(1), business)[0] for n, (make, business) in self.requests(p).items()}
            check(f'{p.kind_name} {what}: a call passes afterwards', set(after_ok.values()) == {'right'}, after_ok)

        if everything:   # the script itself is told to stop in the middle (a kill, a shutdown)
            def stop_it(line, proc):      # while `docker compose stop` / `up` is under way and the old gateway is in its last 5 s
                if 'recreate agentgateway' in line or 'stop agentgateway' in line:
                    threading.Timer(1.5, proc.terminate).start()
            before = self.state_of(p)
            self.measured(p, p.new, 'failure: the script is terminated in the middle', slow=0, expect=4, on_line=stop_it)
            check(f'{p.kind_name} terminated: the files are what they were', before['files'] == self.state_of(p)['files'])

    # -------------------------------------------------------------- the end
    def cleanup(self):
        for p in self.pools.values():
            for which in ('keep', 'fabric'):
                if (self.units / f'{p.pool_name}-{which}.service').exists():
                    sh(['systemctl', 'stop', f'{p.pool_name}-{which}.service'], check=False)
            p.down()
        for n in ('a', 'b'):
            docker('rm', '-f', f'{PREFIX}-app-{n}', check=False)
        docker('network', 'rm', f'{PREFIX}-app', check=False)
        for q in self.env.procs + ([self.logd] if self.logd else []):
            q.terminate()
        left = {'containers': docker('ps', '-a', '--format', '{{.Names}}', '--filter', f'name={PREFIX}').stdout.split(),
                'networks': docker('network', 'ls', '--format', '{{.Name}}', '--filter', f'name={PREFIX}').stdout.split(),
                'processes': [l for l in sh(['ps', '-eo', 'args'], check=False).stdout.splitlines() if str(self.work) in l and 'pool_package_swap' not in l]}
        check('nothing is left running', not any(left.values()), left)

    def main(self):
        kinds = ['wanbexpress', 'sfintl', 'ingress'] if self.a.kind == 'all' else [self.a.kind]
        try:
            self.stand_ins()
            if set(kinds) - {'ingress'}:
                first = fp.FabricPool(self.work, 'client', '', 0, 0, 0)
                first.make_fabric_client()      # one client of Fabric for both pools, as on the host
            for kind in kinds:
                log(f'================ set up {kind}')
                self.ingress_pool() if kind == 'ingress' else self.egress_pool(kind)
            self.start_logd()
            time.sleep(8)
            for kind in kinds:
                p = self.pools[kind]
                # forward, back, forward, back, forward: each direction once with nothing slow in flight and at least once with a slow request
                self.check_only(p)
                self.measured(p, p.new, 'forward, 5 s request in flight')
                self.after_swap(p, p.new, 0)
                self.same_inputs(p)
                self.measured(p, p.old, 'back, 7 s request in flight', slow=LONG_SECONDS)
                self.after_swap(p, p.old, 1)
                self.refusals(p)
                if not self.a.only_swaps:
                    self.failures(p, everything=kind == kinds[0])
                self.measured(p, p.new, 'forward, 7 s request in flight', slow=LONG_SECONDS)
                self.after_swap(p, p.new, 2)
                self.measured(p, p.old, 'back, idle', slow=0, call='', says=['a call with a token was not tried'])
                self.after_swap(p, p.old, 0)
                self.measured(p, p.new, 'forward, idle', slow=0)
                self.after_swap(p, p.new, 2)
                self.caller_check_cases(p)
        finally:
            (self.work / 'report.json').write_text(json.dumps(self.report, indent=1, default=str, ensure_ascii=False))
            if not self.a.keep:
                self.cleanup()
                (self.work / 'report.json').write_text(json.dumps({**self.report, 'failed checks': FAILED}, indent=1, default=str, ensure_ascii=False))
        log('FAILED: ' + '; '.join(FAILED) if FAILED else 'all checks held')
        return 1 if FAILED else 0


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--script', type=Path, default=HERE.parents[2] / 'deploy/install/swap-pool.sh', help='what is run on the host; default: deploy/install/swap-pool.sh')
    ap.add_argument('--old', required=True, type=Path, help='the package the pools run')
    ap.add_argument('--old-ingress', type=Path, help='the package the ingress pool runs, if another; default: --old')
    ap.add_argument('--new', required=True, type=Path)
    ap.add_argument('--work', required=True, type=Path)
    ap.add_argument('--kind', choices=('wanbexpress', 'sfintl', 'ingress', 'all'), default='all')
    ap.add_argument('--compose-plugin', type=Path, help='a docker-compose binary to use instead of the installed plugin (the host has 2.40.3)')
    ap.add_argument('--only-swaps', action='store_true', help='leave out the packages that do not come up')
    ap.add_argument('--keep', action='store_true', help='leave the pools running at the end')
    return Rehearsal(ap.parse_args()).main()


if __name__ == '__main__':
    sys.exit(main())
