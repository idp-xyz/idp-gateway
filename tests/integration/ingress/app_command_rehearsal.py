#!/usr/bin/env python3
"""Rehearsal of `install.sh <site.env> app …` (ADR-0043, decisions 1 to 4) on this machine: a real ingress pool attached to a real gateway-fabric.

  app_command_rehearsal.py --work <dir> [--bundle <dir>] [--keep]

The pool serves one application (`orders`), already published by Fabric, as the host's does. Then `shop` is attached with the command: a wrong address is
refused, every kind of failure in the middle (a step that fails, Ctrl-C, SIGKILL) ends with the pool as it was, `back` takes an unpublished application
off again, the applied application is dark until Fabric publishes it, `back` then refuses, and widening what `orders` opens touches no container.
Last, a path whose bodies are not kept (ADR-0046): the body reaches the application and is in no log.
A caller probes `orders` every 0.25 s from start to end.

The failures are injected into a COPY of the bundle: its install.sh sources a one-shot file at the end of a step. systemd is stood in by a `systemctl`
on PATH that starts and stops the ExecStart of the generated units. Fabric is stood in by this script (route sets over mTLS).

Docker names all start with idp-gateway-appcmd; run it under `flock /tmp/idp-up/docker.lock`.
"""
from __future__ import annotations

import argparse, hashlib, json, os, shutil, signal, subprocess, sys, textwrap, time
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
sys.path.insert(0, str(ROOT / 'tests/integration/bodies'))
import rig  # noqa: E402
import upgrade_rehearsal as ur  # noqa: E402
import fabric_pool as fp  # noqa: E402
import capacity_upgrade_rehearsal as cur  # noqa: E402
import fabric_ingress_rehearsal as fir  # noqa: E402
from upgrade_rehearsal import sh, docker  # noqa: E402

PROJECT = 'idp-gateway-appcmd'
APPS = ('orders', 'shop')
BRIDGE = 'backend-bridge.idp.test'
TARGET = 'fabric-target:rehearsal-ingress'

SYSTEMCTL = r'''#!/usr/bin/env python3
"""is-active, start, stop, cat over unit files in $SHIM/units, as systemd would run their ExecStart."""
import os, re, shlex, signal, subprocess, sys, time
from pathlib import Path
shim = Path(__file__).resolve().parent
verb, unit = sys.argv[1], sys.argv[-1]
pidfile = shim / (unit + '.pid')
def alive():
    try:
        pid = int(pidfile.read_text())
        return pid if Path(f'/proc/{pid}/stat').read_text().rsplit(')', 1)[1].split()[0] != 'Z' else 0
    except (OSError, ValueError):
        return 0
with open(shim / 'calls.log', 'a') as f:
    f.write(f'{time.time():.3f} {verb} {unit}\n')
if verb == 'is-active':
    print('active' if alive() else 'inactive'); sys.exit(0 if alive() else 3)
if verb == 'stop' and alive():
    pid = alive(); os.kill(pid, signal.SIGTERM)
    end = time.time() + 20
    while alive() and time.time() < end:
        time.sleep(0.05)
    if alive():
        os.kill(pid, signal.SIGKILL)
if verb == 'start' and not alive():
    text = (shim / 'units' / unit).read_text()
    cwd = re.search(r'^WorkingDirectory=(.*)$', text, re.M).group(1)
    env = dict(os.environ)
    m = re.search(r'^EnvironmentFile=(.*)$', text, re.M)
    if m:
        env.update(l.split('=', 1) for l in Path(m.group(1)).read_text().splitlines() if '=' in l)
    line = re.search(r'^ExecStart=(.*?)(?=^[A-Z]\w+=|\Z)', text, re.S | re.M).group(1).replace('\\\n', ' ')
    argv = shlex.split(re.sub(r'\$\{(\w+)\}', lambda x: env[x.group(1)], line))
    argv = argv[1:] if argv[0] == '/usr/bin/env' else argv
    with open(shim / (unit + '.log'), 'ab') as out:
        p = subprocess.Popen(argv, cwd=cwd, env=env, stdin=subprocess.DEVNULL, stdout=out, stderr=out, start_new_session=True)
    pidfile.write_text(str(p.pid))
'''


class Rehearsal:
    def __init__(self, a):
        self.a, self.work = a, a.work.resolve()
        shutil.rmtree(self.work, ignore_errors=True)
        self.work.mkdir(parents=True)
        self.problems: list[str] = []
        self.logd = self.prober = self.p = None
        self.shim = self.work / 'shim'
        self.inject = self.work / 'inject'
        self.times: dict[str, float] = {}

    def check(self, ok, what, detail=''):
        print(('  ok   ' if ok else '  FAIL ') + what + (f': {detail}' if detail and not ok else ''), flush=True)
        if not ok:
            self.problems.append(what)
        return ok

    # -------------------------------------------------------------- building
    def bundle(self) -> Path:
        out = self.work / 'bundle'
        if self.a.bundle:
            shutil.copytree(self.a.bundle, out)
        else:
            dist = self.work / 'console-dist'
            dist.mkdir()
            (dist / 'index.html').write_text('<html></html>\n')
            sh(['nice', 'bash', str(ROOT / 'deploy/install/make-bundle.sh'), str(out), 'HEAD'],
               env=dict(os.environ, CONSOLE_DIST=str(dist), BUNDLE_FROM_WORKTREE_PATHS='deploy/install', PATH=os.environ['PATH'] + ':/usr/local/go/bin'))
        script = out / 'install/install.sh'
        text = script.read_text()
        for step, before in (('config', '  echo "config: 快照在 $SNAPSHOT"\n'), ('start', "  compose ps -a --format 'table {{.Service}}\\t{{.State}}\\t{{.ExitCode}}\\t{{.Ports}}'\n  ;;\nfabric)"),
                             ('fabric', '  if [ "$KIND" = ingress ]; then cat <<MSG\nfabric: 准备好了')):
            assert text.count(before) == 1, step
            text = text.replace(before, f'  if [ -e {self.inject}.{step} ]; then . {self.inject}.{step}; fi\n' + before)
        script.write_text(text)
        return out

    def build(self):
        w = self.work
        self.keys = rig.Keys(w)
        self.host_ip = docker('network', 'inspect', 'bridge', '-f', '{{(index .IPAM.Config 0).Gateway}}').stdout.strip()
        (w / 'app.py').write_text(cur.APP)
        for name in APPS:
            docker('network', 'create', f'{PROJECT}-{name}-net', check=False)
            docker('rm', '-f', f'{PROJECT}-{name}', check=False)
            docker('run', '-d', '--name', f'{PROJECT}-{name}', '--network', f'{PROJECT}-{name}-net', '-u', f'{os.getuid()}:{os.getgid()}',
                   '-v', f'{w}/app.py:/app.py:ro', ur.TOOLS_IMAGE, 'python', '/app.py')
        self.bundle_dir = self.bundle()
        p = self.p = ur.Pool(w, 'ingress', 'ingress')
        p.pool_name = PROJECT
        fir.IngressPool.adopt(p)
        logd_port, otlp_port = rig.portguard.reserve(v6=True), rig.free_port()
        spec = ur.ingress_spec()
        spec['pool']['notes'] = 'Rehearsal of the app command. Not a product value.'
        spec['backends'] = [{'key': 'orders', 'backend_service_ref': 'service:rehearsal/orders', 'hostname': 'orders.ingress.example', 'audiences': ['aud-orders'],
                             'upstream_host': BRIDGE, 'upstream_port': 9443, 'upstream_tls': 'VERIFY_REQUIRED', 'upstream_sni': 'orders.bridge.idp.test',
                             'route_timeout': '9s', 'max_request_body': '1m', 'fabric': {'path_prefixes': ['/v1']}}]
        spec['routes'][0].update(intent_id='gwi-orders-items', route_id='orders-items', backend='orders')
        self.spec_file, self.bridge_file = w / 'ingress-spec.json', w / 'ingress-bridge.json'
        self.spec_file.write_text(json.dumps(spec, indent=2) + '\n')
        self.bridge_file.write_text(json.dumps({'listen_port': 9443, 'gateway_name': BRIDGE, 'backends': [
            {'key': 'orders', 'server_name': 'orders.bridge.idp.test', 'upstream': f'{PROJECT}-orders:8000', 'host_header': 'orders.example',
             'network': f'{PROJECT}-orders-net'}]}, indent=2) + '\n')
        shutil.copy(ROOT / 'deploy/install/limits.example.json', w / 'ingress-limits.json')
        p.make_fabric_client()
        p.site.write_text(textwrap.dedent(f'''\
            ROOT={p.root}
            RUN_USER={ur.USER}
            POOL_NAME={p.pool_name}
            KIND=ingress
            INGRESS_SPEC={self.spec_file}
            BRIDGE_SPEC={self.bridge_file}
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
            LOGD_ADDR=127.0.0.1:{logd_port}
            LOG_POOL=ingress
            OTLP_ADDR={self.host_ip}:{otlp_port}
            OTLP_STDOUT=syslog
            FABRIC_LISTEN=127.0.0.1:{p.ports['fabric']}
            FABRIC_SERVER_NAME={fp.FABRIC_NAME}
            FABRIC_IDENTITY={fp.FABRIC_IDENTITY}
            FABRIC_CLIENT_DIR={p.client_dir}
            FABRIC_CLIENT_CSR={p.csr}
            '''))

        def install(step):
            r = p.install(self.bundle_dir, step, check=False)
            if r.returncode:
                raise RuntimeError(f'install.sh {step}: {r.stdout[-2000:]}\n{r.stderr[-2000:]}')
        # .env 里的 syslog 地址留着 install.sh 写的 127.0.0.1（app 命令会重写 .env 并要求前后一致）；本机收不到大报文不影响这里。
        install('layout')
        shutil.copy(self.keys.jwks, p.root / 'pool/tls/jwks.json')
        token = (p.root / 'secrets/otlp-token').read_text().strip()
        self.otlp_token = token
        tokens = w / 'otlp-tokens'
        tokens.write_text(f'ingress {token}\n')
        tokens.chmod(0o600)
        self.logd = ur.LogdProc(w, self.bundle_dir / 'ops/bin/gateway-logd', logd_port, 'ingress', 'logd',
                                extra=['--otlp-listen', f'{self.host_ip}:{otlp_port}', '--otlp-tokens-file', str(tokens)])
        for step in ('config', 'start', 'fabric'):
            install(step)
        (self.shim / 'units').mkdir(parents=True)
        (self.shim / 'systemctl').write_text(SYSTEMCTL)
        os.chmod(self.shim / 'systemctl', 0o755)
        for unit in (p.F / 'units').glob('*.service'):
            shutil.copy(unit, self.shim / 'units' / unit.name)
        os.environ['PATH'] = f"{self.shim}:{os.environ['PATH']}"
        sh(['systemctl', 'start', f'{PROJECT}-keep.service'])
        sh(['systemctl', 'start', f'{PROJECT}-fabric.service'])
        p.wait_fabric()
        self.tokens = {name: self.keys.token(subject='rehearsal-caller', tenant='tenant-r', iss=ur.ISSUER, aud=f'aud-{name}') for name in APPS}

    # -------------------------------------------------------------- Fabric and callers
    def publish(self, key: str, routes: list[str], audience_host: str, methods=('GET',)):
        p = self.p
        base = json.loads((p.F / 'pool-base.json').read_text())
        n = int(time.time() * 1000)
        body = {'idempotency_key': f'fabric-op:rehearsal:{n}', 'release_ref': f'fabric-release:rehearsal/{n}', 'target_id': TARGET,
                'route_set': {'gateway_pool': base['pool']['name'], 'environment': base['pool']['environment'], 'public_hostname': audience_host,
                              'backend_service_ref': next(b for b in base['backends'] if b['key'] == key)['backend_service_ref'],
                              'api_asset_ref': 'apiasset:rehearsal/fabric', 'approval_ref': 'APPROVAL-R-0001',
                              'expected_generation': p.state().get('generation', 0), 'routes': [{'path': r, 'methods': list(methods)} for r in routes],
                              'acknowledged_closures': ['POST /v1/items'] if key == 'orders' and not p.state().get('ingress_taken') else []}}
        if not body['route_set']['acknowledged_closures']:
            del body['route_set']['acknowledged_closures']
        status, answer = p.fabric_request('POST', f'/v1/route-sets/{key}', json.dumps(body).encode())
        view, end = {}, time.time() + 90
        while status == 202 and time.time() < end:
            _s, view = p.fabric_request('GET', f'/v1/route-sets/{key}/status')
            latest = view.get('latest') or {}
            if latest.get('idempotency_key') == body['idempotency_key'] and latest.get('state') in ('ACTIVE', 'REJECTED', 'FAILED', 'UNKNOWN'):
                break
            time.sleep(0.2)
        return self.check((view.get('latest') or {}).get('state') == 'ACTIVE', f'Fabric publishes {key}: {" ".join(routes)}', f'{status} {answer} {view}')

    def opened(self) -> dict:
        """What Fabric's worker reads of the pool (GET /v1/ingress-target): the application -> the prefixes opened."""
        status, answer = self.p.fabric_request('GET', '/v1/ingress-target')
        return {b['backend_key']: b['path_prefixes'] for b in answer['target']['backends']} if status == 200 else {'status': status}

    def get(self, path: str, key: str) -> int:
        return ur.http_call(self.p.ports['callers'], 'GET', path, {'Authorization': 'Bearer ' + self.tokens[key]})[0]

    # -------------------------------------------------------------- the command
    def app(self, *args, timeout=600):
        began = time.time()
        r = subprocess.run(['bash', str(self.bundle_dir / 'install/install.sh'), str(self.p.site), 'app', *args], capture_output=True, text=True, timeout=timeout)
        out = r.stdout + r.stderr
        self.times[f'{args[0]} {Path(args[-1]).name}'] = round(time.time() - began, 1)
        print(textwrap.indent(out.rstrip(), '       | '), flush=True)
        self.check(self.otlp_token not in out, f'app {args[0]}: the OTLP token is not printed')
        return r.returncode, out

    def app_json(self, name: str, **over) -> Path:
        doc = {'key': name, 'network': f'{PROJECT}-{name}-net', 'address': f'{PROJECT}-{name}:8000', 'host_header': f'{name}.example',
               'audiences': [f'aud-{name}'], 'path_prefixes': ['/v1'], **over}
        path = self.work / f'{name}-{len(list(self.work.glob("*.app.json")))}.app.json'
        path.write_text(json.dumps(doc, indent=1))
        return path

    def picture(self) -> dict:
        """What must be the same after a failure: inputs, everything generated, certificates, the configuration in use, containers, units."""
        p = self.p
        files = [self.spec_file, self.bridge_file, p.root / 'pool/config/config.yaml', p.F / 'state/state.json', p.F / 'pool-base.json', p.F / 'ingress-target.json']
        for d in ('deploy/compose', 'control/snapshots', 'bridge-tls', 'fabric/units', 'pki'):
            files += sorted(f for f in (p.root / d).glob('*') if f.is_file() and f.suffix not in ('.key', '.srl'))
        files += [p.root / 'control/ingress-spec.json', p.root / 'control/bridge.json']
        return {'files': {str(f): hashlib.sha256(f.read_bytes()).hexdigest() for f in files if f.is_file()},
                'containers': {s: v for s, v in cur.snap(p).items() if s not in ('place', 'egress', 'confirm')},
                'units': [subprocess.run(['systemctl', 'is-active', f'{PROJECT}-{u}.service'], capture_output=True, text=True).stdout.strip() for u in ('keep', 'fabric')]}

    def same(self, before: dict, what: str, recreated=()):
        after = self.picture()
        files = sorted(f for f in set(before['files']) | set(after['files']) if before['files'].get(f) != after['files'].get(f)
                       and not ('backend-bridge' in recreated and ('bridge-tls/server' in f or f.endswith('pki/backend-bridge.crt'))))
        boxes = sorted(s for s in set(before['containers']) | set(after['containers'])
                       if (before['containers'].get(s) or {}).get('state') != (after['containers'].get(s) or {}).get('state')
                       or s not in recreated and before['containers'].get(s) != after['containers'].get(s))
        self.check(not files and not boxes and before['units'] == after['units'], f'{what}: the pool is as it was',
                   f'files {files}; containers {boxes}; units {before["units"]} -> {after["units"]}')

    def released(self):
        """The bridge and front answer again (a failed or finished change recreated them)."""
        end = time.time() + 30
        while time.time() < end and self.get('/orders/v1/items', 'orders') != 200:
            time.sleep(0.25)

    def push(self, path: str) -> tuple[bool, dict, int]:
        """POSTs a body with a marker: (the application echoed it whole, what logd stored, places where the marker is: logd's files, the containers' output)."""
        marker, port = 'bm' + os.urandom(8).hex(), self.p.ports['callers']
        body = json.dumps({'consignee': marker}).encode()
        headers = {'Authorization': 'Bearer ' + self.tokens['orders'], 'Content-Type': 'application/json'}
        before = len(self.logd.files('ingress')[1])
        status, answer = ur.http_call(port, 'POST', '/orders' + path, headers, body)
        record, end = {}, time.time() + 15
        while not record and time.time() < end:
            time.sleep(0.5)
            # the prober's requests have no body: the one with this size is this one
            record = next((r for r in self.logd.files('ingress')[1][before:] if r['req'].get('body_size') == len(body)), {})
        ids = docker('ps', '-aq', '--filter', f'label=com.docker.compose.project={PROJECT}').stdout.split()
        text = ''.join(f.read_text(errors='replace') for f in (self.logd.dir / 'ingress').iterdir())
        for c in ids:
            r = docker('logs', c, check=False)
            text += r.stdout + r.stderr
        return status == 200 and answer == body, record, text.count(marker)

    # -------------------------------------------------------------- the story
    def run(self):
        print('-- building a pool that Fabric publishes', flush=True)
        began = time.time()
        self.build()
        print('-- before Fabric ever published: install.sh start publishes the snapshot itself', flush=True)
        shop = self.app_json('shop', max_request_body='2m')
        start = self.picture()
        code, out = self.app('apply', str(shop))
        self.check(code == 0 and '改好了' in out, 'apply on a pool Fabric has not published to yet', out[-900:])
        code, out = self.app('back', 'shop')
        self.check(code == 0 and '已经退回' in out, 'and back', out[-900:])
        self.released()
        self.same(start, 'apply and back before the first publication', recreated=('front', 'backend-bridge'))
        self.publish('orders', ['/v1/items'], 'orders.ingress.example')
        self.prober = ur.Prober(self.p.ports['callers'], '/orders/v1/items', {'Authorization': 'Bearer ' + self.tokens['orders']})
        self.prober.start()
        print(f'   built in {time.time() - began:.0f} s', flush=True)

        print('-- look', flush=True)
        start = self.picture()
        code, out = self.app('look', str(self.app_json('shop', address=f'{PROJECT}-nobody:8000')))
        self.check(code == 1 and '没有叫' in out, 'look refuses an address nobody has on that network')
        code, out = self.app('look', str(shop))
        self.check(code == 0 and '可以 apply' in out and '连得上' in out and '重建' in out, 'look passes, names the recreation, reaches the application', out[-600:])
        code, out = self.app('list')
        self.check(code == 0 and 'Fabric 发布 1 条' in out, 'list says who publishes orders')
        self.same(start, 'look and list')

        print('-- failures in the middle', flush=True)
        keeper = f'{PROJECT}-keep.service'
        for step, what in (('config', 'config fails (a spec that does not compile)'), ('start', 'start fails after the containers were replaced'),
                           ('fabric', 'fabric fails')):
            Path(f'{self.inject}.{step}').write_text(f'rm -f {self.inject}.{step}; echo "{step}: injected failure" >&2; exit 1\n')
            before = self.picture()
            code, out = self.app('apply', str(shop))
            self.check(code == 1 and '已经退回，和动手之前一样' in out, f'{what}: reverted', out[-900:])
            self.released()
            self.same(before, what, recreated=() if step == 'config' else ('front', 'backend-bridge'))
        for number, name in ((signal.SIGINT, 'Ctrl-C'), (signal.SIGHUP, 'a dropped ssh session'), (signal.SIGKILL, 'SIGKILL')):
            flag = Path(f'{self.inject}.start')
            flag.write_text(f'rm -f {flag}; touch {flag}.reached; sleep 8\n')
            before = self.picture()
            out_file = self.work / f'signal-{number.value}.out'
            with open(out_file, 'w') as sink:
                proc = subprocess.Popen(['bash', str(self.bundle_dir / 'install/install.sh'), str(self.p.site), 'app', 'apply', str(shop)],
                                        stdout=sink, stderr=subprocess.STDOUT, start_new_session=True)
                end = time.time() + 120
                while not Path(f'{flag}.reached').exists() and time.time() < end:
                    time.sleep(0.1)
                self.check(Path(f'{flag}.reached').exists(), f'{name}: start was reached')
                os.killpg(proc.pid, number)
                proc.wait(timeout=400)
            Path(f'{flag}.reached').unlink(missing_ok=True)
            out = out_file.read_text()
            print(textwrap.indent(out.rstrip(), '       | '), flush=True)
            if number == signal.SIGKILL:
                time.sleep(9)       # the step it left behind runs to its end
                code, out = self.app('apply', str(shop))
                self.check(code == 1 and 'app back shop' in out, 'after SIGKILL apply refuses and names the way back')
                code, out = self.app('back', 'shop')
                self.check(code == 0 and '放回那次动手之前' in out, 'back finishes the job', out[-900:])
            else:
                self.check(proc.returncode == 1 and '已经退回，和动手之前一样' in out, f'{name}: reverted', out[-900:])
            self.released()
            self.same(before, name, recreated=('front', 'backend-bridge'))

        print('-- apply, back, apply', flush=True)
        before = self.picture()
        t_apply = time.time()
        code, out = self.app('apply', str(shop))
        self.check(code == 0 and '改好了' in out and '发布应用' in out, 'apply', out[-900:])
        t_applied = time.time()
        self.released()
        self.check(self.get('/shop/v1/items', 'shop') == 404, 'before Fabric publishes it the new application is dark')
        self.check(self.opened() == {'orders': ['/v1'], 'shop': ['/v1']}, 'Fabric reads the new application from the gateway itself', str(self.opened()))
        code, out = self.app('check', 'shop')
        self.check(code == 0 and '一切正常' in out, 'check', out[-900:])
        applied = self.picture()
        code, out = self.app('apply', str(shop))
        self.check(code == 0 and '没有变化' in out, 'the same file again changes nothing')
        self.same(applied, 'the second apply')
        code, out = self.app('back', 'shop')
        self.check(code == 0 and '已经退回' in out, 'back takes the unpublished application off', out[-900:])
        self.released()
        self.check({f: h for f, h in self.picture()['files'].items() if 'bridge-tls' not in f and 'backend-bridge.crt' not in f}
                   == {f: h for f, h in before['files'].items() if 'bridge-tls' not in f and 'backend-bridge.crt' not in f},
                   'back: inputs and everything generated are byte for byte as before the apply')
        code, out = self.app('apply', str(shop))
        self.check(code == 0, 'apply again', out[-900:])
        self.released()
        self.publish('shop', ['/v1/items'], json.loads(self.spec_file.read_text())['backends'][1]['hostname'])
        self.check(self.get('/shop/v1/items', 'shop') == 200, 'published by Fabric, it serves')
        published = self.picture()
        code, out = self.app('back', 'shop')
        self.check(code == 1 and 'Fabric 已经发布过 shop' in out, 'back refuses after Fabric published', out[-600:])
        self.same(published, 'the refused back')

        print('-- only the opened range', flush=True)
        wider = self.app_json('orders', path_prefixes=['/v1', '/v2'])
        flag = Path(f'{self.inject}.fabric')
        flag.write_text(f'rm -f {flag}; exit 1\n')
        code, out = self.app('apply', str(wider))
        self.check(code == 1 and '已经退回，和动手之前一样' in out, 'a failing fabric step on a range change: reverted', out[-900:])
        self.same(published, 'the failed range change')
        boxes = cur.snap(self.p)
        t_range = time.time()
        code, out = self.app('apply', str(wider))
        self.check(code == 0 and '不重建任何容器' in out and '开放路径：多了 /v2' in out, 'widening what orders opens', out[-900:])
        self.check(cur.snap(self.p) == boxes, 'no container was touched')
        self.check(self.opened()['orders'] == ['/v1', '/v2'], 'Fabric reads the wider range from the gateway itself', str(self.opened()))
        t_ranged = time.time()
        self.publish('orders', ['/v1/items', '/v2/things'], 'orders.ingress.example')
        self.check(self.get('/orders/v2/things', 'orders') == 200 and self.get('/shop/v1/items', 'shop') == 200, 'the wider range is published, shop still serves')

        print('-- paths whose bodies are not kept (ADR-0046)', flush=True)
        self.publish('orders', ['/v1/items', '/v2/things'], 'orders.ingress.example', methods=('GET', 'POST'))
        whole, record, found = self.push('/v2/things')
        self.check(whole and record.get('req', {}).get('body_state') == 'recorded' and found > 0, 'without the list the body is stored', f'{whole} {found} {record}')
        boxes, t_list = cur.snap(self.p), time.time()
        code, out = self.app('apply', str(self.app_json('orders', path_prefixes=['/v1', '/v2'], unrecorded_body_paths=['/v2/things'])))
        self.check(code == 0 and '不保存正文的路径：多了 /v2/things' in out and '要到 Fabric 下一次发布才生效' in out and cur.snap(self.p) == boxes,
                   'the list is set with one command, no container was touched, and it says when it takes effect', out[-900:])
        self.publish('orders', ['/v1/items', '/v2/things'], 'orders.ingress.example', methods=('GET', 'POST'))
        whole, record, found = self.push('/v2/things')
        sides = [(record.get(k, {}).get('body_state'), record.get(k, {}).get('why'), record.get(k, {}).get('body', ''), (record.get(k, {}).get('body_size') or 0) > 0) for k in ('req', 'resp')]
        self.check(whole and found == 0 and sides == [('not_recorded', 'by_rule', '', True)] * 2,
                   'after the next publication: the application has the body whole, logd stored sizes and the reason, the marker is nowhere', f'{whole} {found} {record}')
        whole, record, found = self.push('/v1/items')
        self.check(whole and record.get('req', {}).get('body_state') == 'recorded' and found > 0, 'another path of the same application is stored as before', f'{whole} {found} {record}')
        self.check(not [x for x in self.prober.results if x[0] >= t_list and x[1] != 200], 'the list dropped no request of orders')

        time.sleep(1)
        self.prober.stop.set()
        self.prober.join()
        bad = [x for x in self.prober.results if x[1] != 200]
        gaps = cur.gap_runs(self.prober.results, self.prober.results[0][0])
        during = [x for x in bad if t_apply <= x[0] <= t_applied + 3]
        self.check(all(g['duration'] <= 2 for g in gaps), 'no run of failures of orders is longer than 2 s', json.dumps(gaps))
        self.check(not [x for x in bad if t_range <= x[0] <= t_ranged], 'the range change dropped no request of orders')
        self.check(len(during) <= 6, f'attaching an application: {len(during)} of the probes of orders in that window were not 200', str(during))
        print(f'   orders: {len(self.prober.results)} probes, {len(bad)} not 200 over the whole run; {len(gaps)} runs of failures, '
              f'the longest {max((g["duration"] for g in gaps), default=0)} s', flush=True)
        print(f'   during the successful attach: {[(round(t - t_apply, 2), s) for t, s in during]}', flush=True)
        print(f'   seconds per command: {json.dumps(self.times, ensure_ascii=False)}', flush=True)

    def cleanup(self):
        if self.prober:
            self.prober.stop.set()
        for unit in ('keep', 'fabric'):
            if (self.shim / 'systemctl').exists():
                subprocess.run([str(self.shim / 'systemctl'), 'stop', f'{PROJECT}-{unit}.service'], capture_output=True)
        if self.p:
            self.p.down()
        for name in APPS:
            docker('rm', '-f', f'{PROJECT}-{name}', check=False)
            docker('network', 'rm', f'{PROJECT}-{name}-net', check=False)
        if self.logd:
            try:
                self.logd.stop()
            except Exception:  # noqa: BLE001
                pass


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument('--work', required=True, type=Path)
    ap.add_argument('--bundle', type=Path)
    ap.add_argument('--keep', action='store_true')
    a = ap.parse_args()
    for k in [k for k in os.environ if 'proxy' in k.lower()]:
        del os.environ[k]
    r, began = Rehearsal(a), time.time()
    try:
        r.run()
    finally:
        if not a.keep:
            r.cleanup()
    print(f'{time.time() - began:.0f} s; ' + ('all ok' if not r.problems else f'{len(r.problems)} problem(s): ' + '; '.join(r.problems)))
    return 1 if r.problems else 0


if __name__ == '__main__':
    sys.exit(main())
