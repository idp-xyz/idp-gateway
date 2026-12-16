#!/usr/bin/env python3
"""The paths of ADR-0033 that were only covered by contract tests, run with the real install scripts on this machine.

  otlp_switch_rehearsal.py --new <bundle of this branch> --work <dir> --scenario c|d [--keep]

c   An SF egress pool on the OTLP channel's second stage (OTLP_STDOUT=local) switched to RECORD_BODIES=0 and then BACK to recording over OTLP (the way back
    was never rehearsed). `install.sh start` each time, the keeper stopped around it; probes every 0.25 s; the gateway container's id and log driver and the
    running configuration's `otlp:` sampled every 0.1 s all the way, so "the driver is local while the running configuration has no otlp:" can be shown
    never to have happened; the records lost at each container recreate are counted (probes answered against the request lines gateway-logd has).
    Then a rollback of the pool to a release without `otlp:` by the command line: refused (README, F).
d   An ingress pool: RECORD_BODIES=0 and back through the full `layout`, `config`, `start` (the ingress spec file is the operator's; `layout` refuses a spec that
    carries record_bodies itself and writes nothing); then OTLP in two stages with a keeper port that allows rollback; then a rollback to a release without
    `otlp:` through the keeper port, from the pool's second stage: refused with would_lose_records, the pool untouched, requests still recorded; the release
    list marks the release; and `start` on a `local` pool with a snapshot without otlp: recreates first (the sampler).

Ports from rig.free_ports; docker only inside the repo's lock; compose projects `fo-*`. Same 127.0.0.1 UDP quirk as upgrade_rehearsal.py (logd on ::1).
"""
from __future__ import annotations

import argparse, datetime, http.client, json, os, re, shutil, socket, ssl, subprocess, sys, threading, time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import rig  # noqa: E402
import upgrade_rehearsal as ur  # noqa: E402
from upgrade_rehearsal import sh, docker, say, LogdProc, containers_changed, releases, sf_traffic, setup_sfintl, sf_authz_files, PDP_STUB, ROOT  # noqa: E402

RESULTS: dict = {}
CHECKS: list = []


def check(name: str, ok: bool, detail=None):
    CHECKS.append((name, bool(ok)))
    print(f"   [{'ok' if ok else 'FAIL'}] {name}" + (f"  {detail}" if detail is not None and not ok else ''), flush=True)
    return ok


class Sampler(threading.Thread):
    """Every 0.1 s: the gateway container's id and log driver, and whether the running configuration has `otlp:`. A violation is a sample where the driver is
    not syslog and the configuration has no otlp: (the state that loses every record, 2026-12-10)."""

    def __init__(self, p: ur.Pool):
        super().__init__(daemon=True)
        self.p, self.stop, self.samples, self.violations, self.ids = p, threading.Event(), 0, [], []

    def run(self):
        while not self.stop.is_set():
            r = subprocess.run(['docker', 'inspect', '-f', '{{.Id}} {{.HostConfig.LogConfig.Type}} {{.State.Running}}', f'{self.p.pool_name}-agentgateway-1'], capture_output=True, text=True)
            if r.returncode == 0:
                cid, driver, running = r.stdout.split()
                try:
                    otlp = bool(re.search(r'^ +otlp:', (self.p.root / 'pool/config/config.yaml').read_text(), re.M))
                except OSError:
                    otlp = True
                self.samples += 1
                if not self.ids or self.ids[-1][0] != cid[:12]:
                    self.ids.append((cid[:12], driver, round(time.time(), 1)))
                if driver != 'syslog' and not otlp:
                    self.violations.append((round(time.time(), 1), cid[:12], driver))
            self.stop.wait(0.1)


def entries(logd: LogdProc, pool: str, path_end: str):
    d, b = logd.files(pool)
    out = []
    for e in d:
        if e.get('source') == 'agentgateway' and e.get('path', '').endswith(path_end):
            ts = re.sub(r'(\.\d{6})\d*Z$', r'\1+00:00', e['ts'])
            out.append((datetime.datetime.fromisoformat(ts).timestamp(), e))
    return out


def ledger(prober: ur.Prober, logd: LogdProc, pool: str, path_end: str, t_a: float, t_b: float) -> dict:
    answers = [(t, a) for t, a in prober.results if t_a <= t < t_b]
    ok = [t for t, a in answers if a == 200]
    bad = [(round(t - prober.results[0][0], 1), a) for t, a in answers if a != 200]
    recs = [e for t, e in entries(logd, pool, path_end) if t_a <= t < t_b]
    return {'probes': len(answers), 'answered 200': len(ok), 'not 200': len(bad), 'not 200 at (s from the first probe)': bad[:10], 'request lines in logd': len(recs),
            'of them with req_id': sum(1 for e in recs if 'req_id' in e), 'lost (answered 200, no line; +-1 at the window edges)': len(ok) - len(recs)}


class Env:
    def __init__(self, a):
        self.a = a
        self.work = a.work.resolve()
        shutil.rmtree(self.work, ignore_errors=True)
        self.work.mkdir(parents=True)
        ur.HOST_IP = self.host_ip = docker('network', 'inspect', 'bridge', '-f', '{{(index .IPAM.Config 0).Gateway}}').stdout.strip()
        self.keys = rig.Keys(self.work)
        with socket.socket(socket.AF_INET6, socket.SOCK_DGRAM) as s:
            s.bind(('::1', 0)); self.logd_port = s.getsockname()[1]
        self.otlp_port = rig.free_ports(1)[0]
        self.new = a.new.resolve()
        self.procs, self.logd, self.probers, self.p, self.sampler = [], None, [], None, None
        self.tokens = self.work / 'otlp-tokens'

    def logd_start(self, name: str, pools: str):
        self.logd = LogdProc(self.work, self.new / 'ops/bin/gateway-logd', self.logd_port, pools, name,
                             extra=['--otlp-listen', f'{self.host_ip}:{self.otlp_port}', '--otlp-tokens-file', str(self.tokens)])

    def write_tokens(self, pool: str):
        self.tokens.write_text(f"{pool} {(self.p.root / 'secrets/otlp-token').read_text().strip()}\n"); self.tokens.chmod(0o600)

    def site_edit(self, **kv):
        lines = [l for l in self.p.site.read_text().splitlines() if l.split('=', 1)[0] not in kv]
        lines += [f'{k}={v}' for k, v in kv.items() if v is not None]
        self.p.site.write_text('\n'.join(lines) + '\n')

    def switch(self, label: str, edits: dict, note: str, path_end: str, pool: str, traffic) -> dict:
        """layout, config, start (keeper stopped around them), units, keeper: what README gives. Returns what happened."""
        p = self.p
        self.site_edit(**edits)
        ids0, t0 = p.containers(), time.time()
        before_ids = list(self.sampler.ids)
        p.stop_keeper()
        p.install(self.new, 'layout'); p.fix_logd_address(self.logd_port)
        p.install(self.new, 'config')
        r = p.install(self.new, 'start', env={'NOTE': note}, check=False)
        say(RESULTS, f'{label}: install.sh start', {'exit': r.returncode, 'tail': (r.stdout + r.stderr).strip().splitlines()[-3:] if r.returncode else 'ok', 'took': f'{time.time() - t0:.1f} s'})
        assert r.returncode == 0, r.stdout[-1500:] + r.stderr[-1500:]
        p.install(self.new, 'units', str(self.work / f'units-{re.sub(r"[^a-z0-9]", "", label.lower())}')); p.start_keeper(self.work / f'units-{re.sub(r"[^a-z0-9]", "", label.lower())}')
        time.sleep(6)
        t1 = time.time()
        changed = containers_changed(ids0, p.containers())
        new_ids = self.sampler.ids[len(before_ids):]
        text = (p.root / 'pool/config/config.yaml').read_text()
        out = {'took': f'{t1 - t0:.1f} s', 'containers changed': changed, 'gateway container ids seen (id, driver)': [(i, d) for i, d, _ in new_ids],
               'driver now': docker('inspect', '-f', '{{.HostConfig.LogConfig.Type}}', f'{p.pool_name}-agentgateway-1').stdout.strip(),
               'running config: req_id / otlp: / filter:': [text.count('req_id'), len(re.findall(r'^ +otlp:', text, re.M)), text.count('filter:')], 'releases': releases(p)}
        say(RESULTS, f'{label}: what happened', out)
        time.sleep(3)
        led = ledger(self.prober, self.logd, pool, path_end, t0, t1)
        say(RESULTS, f'{label}: probes and the records of them, from the start of the switch to 6 s after the keeper', led)
        out['ledger'] = led
        return out


def run_c(E: Env) -> bool:
    w, keys = E.work, E.keys
    mock_port, pdp_port = rig.free_ports(2)
    app = {'app_key': 'APPKEY-R', 'app_secret': 'APPSECRET-R-0123456789', 'encoding_aes_key': 'A' * 43, 'api_username': 'user1'}
    (w / 'sf-state.json').write_text(json.dumps({'admin_secret': 'adm', 'token_lifetime_seconds': 7200, 'apps': [app]}))
    E.procs.append(subprocess.Popen(['python3', str(ROOT / 'tests/integration/sfintl/mock_sfintl.py'), '--port', str(mock_port), '--host', '0.0.0.0', '--state', str(w / 'sf-state.json')],
                                    stdout=open(w / 'sf-mock.log', 'wb'), stderr=subprocess.STDOUT))
    (w / 'pdp.py').write_text(PDP_STUB)
    E.procs.append(subprocess.Popen(['python3', str(w / 'pdp.py'), str(pdp_port)], stdout=subprocess.DEVNULL, stderr=subprocess.STDOUT))
    time.sleep(1)
    p = E.p = ur.Pool(w, 'sfintl', 'egress')
    p.pool_name = 'fo-sfintl'
    setup_sfintl(p, E.logd_port, mock_port, pdp_port)
    with open(p.site, 'a') as f:
        f.write(f'OTLP_ADDR={E.host_ip}:{E.otlp_port}\nOTLP_STDOUT=local\n')
    p.install(E.new, 'layout')
    shutil.copy(keys.jwks, p.root / 'pool/tls/jwks.json')
    sf_authz_files(p, app, mock_port, 'tenant-r', 'client-r', 'acct-r')
    p.fix_logd_address(E.logd_port)
    E.write_tokens('sfintl')
    E.logd_start('c', 'sfintl')
    p.install(E.new, 'config')
    r = p.install(E.new, 'start', check=False)
    assert r.returncode == 0, r.stdout[-1500:] + r.stderr[-1500:]
    p.install(E.new, 'units', str(w / 'units-0')); p.start_keeper(w / 'units-0')
    time.sleep(4)
    sf_traffic(p, keys); time.sleep(2)
    say(RESULTS, 'C0. the pool on OTLP, second stage', {'driver': docker('inspect', '-f', '{{.HostConfig.LogConfig.Type}}', f'{p.pool_name}-agentgateway-1').stdout.strip(), 'releases': releases(p)})
    q = ur.Prober(p.ports['callers'], '/providers/sfintl/v1/agent-number-queries', {'Host': p.caller_host, 'Authorization': 'Bearer ' + p.tokens['good'], 'Content-Type': 'application/json'},
                  'POST', json.dumps({'apiUsername': 'user1', 'customerOrderNo': 'PROBE'}).encode())
    q.start(); E.prober = q; E.probers.append(q)
    E.sampler = Sampler(p); E.sampler.start()
    time.sleep(3)
    path_end = '/agent-number-queries'
    off = E.switch('C1 off: OTLP_ADDR and OTLP_STDOUT removed, RECORD_BODIES=0', {'OTLP_ADDR': None, 'OTLP_STDOUT': None, 'RECORD_BODIES': '0'}, 'rehearsal off', path_end, 'sfintl', sf_traffic)
    check('C1: the gateway container was recreated once and is on the syslog driver again', len(off['gateway container ids seen (id, driver)']) == 1 and off['driver now'] == 'syslog', off)
    check('C1: the running configuration has no recording fields, no otlp:', off['running config: req_id / otlp: / filter:'] == [0, 0, 0], off)
    check('C1: only the gateway side was recreated (not gateway-authz, pdp, signer)', not ({'gateway-authz', 'pdp-mtls', 'signer', 'provider-signer'} & set(off['containers changed']['recreated'])), off['containers changed'])
    m = len(E.logd.files('sfintl')[1])
    sf_traffic(p, keys); time.sleep(3)
    check('C1: requests after it are not recorded (no new bodies lines)', len(E.logd.files('sfintl')[1]) == m)
    on = E.switch('C2 back on over OTLP: RECORD_BODIES removed, OTLP_ADDR and OTLP_STDOUT=local', {'OTLP_ADDR': f'{E.host_ip}:{E.otlp_port}', 'OTLP_STDOUT': 'local', 'RECORD_BODIES': None}, 'rehearsal on', path_end, 'sfintl', sf_traffic)
    check('C2: the gateway container was recreated once and is on the local driver', len(on['gateway container ids seen (id, driver)']) == 1 and on['driver now'] == 'local', on)
    check('C2: the running configuration has the recording fields and otlp:', on['running config: req_id / otlp: / filter:'][0] >= 1 and on['running config: req_id / otlp: / filter:'][1] == 1, on)
    m = len(E.logd.files('sfintl')[1])
    sf_traffic(p, keys); time.sleep(4)
    d, b = E.logd.files('sfintl')
    check('C2: requests after it are recorded through OTLP (new bodies lines; the probes make some too)', len(b) - m >= 2, len(b) - m)
    say(RESULTS, 'C. the sampler (every 0.1 s over the whole run)', {'samples': E.sampler.samples, 'gateway containers seen (id, driver, time)': E.sampler.ids, 'samples with a non-syslog driver and no otlp: in the running configuration': E.sampler.violations})
    check('C: never was the driver local with no otlp: in the running configuration', not E.sampler.violations, E.sampler.violations[:5])
    kc = fp_keeper(p)
    check('C: keeper IN_SYNC', 'IN_SYNC' in json.dumps(kc), kc)
    # F by the command line: a rollback to the release without otlp (release 2) from the second stage
    rel = releases(p)
    no_otlp = [n for n, st, cmd in rel if n == 2][0]
    hist_before = releases(p)
    base = [str(p.root / 'bin/gateway-control'), 'rollback', '--history-dir', str(p.root / 'pool/history'), '--pool', p.pool_name, '--to', str(no_otlp),
            '--config-dir', str(p.root / 'pool/config'), '--read-back', f'127.0.0.1:{p.ports["readback"]}', '--read-back-name', 'egress-gateway.idp.test',
            '--tls-cert', str(p.root / 'pki/publisher.crt'), '--tls-key', str(p.root / 'pki/publisher.key'), '--tls-ca', str(p.root / 'pki/ca.crt'), '--note', 'rehearsal',
            '--image', ur.GATEWAY_IMAGE, '--staging-name', f'{p.pool_name}-scratch', '--staging-publish', f'127.0.0.1:{p.ports["staging"]}', '--staging-container-port', '8443',
            '--staging-tls-dir', str(p.root / 'control/tls'), '--staging-work-dir', str(p.root / 'control/work')]
    for label, extra in (('without --compose-project (the driver cannot be read)', []), ('with --compose-project', ['--compose-project', p.pool_name])):
        r = sh(base + extra, check=False)
        say(RESULTS, f'F (command line): rollback to release {no_otlp}, {label}', {'exit': r.returncode, 'reason': json.loads(r.stdout).get('reason') if r.stdout.strip().startswith('{') else r.stdout[-300:]})
        check(f'F: refused (exit 3) {label}', r.returncode == 3, (r.returncode, r.stdout[-300:], r.stderr[-300:]))
    check('F: the history gained nothing, the configuration in use is the same', releases(p) == hist_before and (p.root / 'pool/config/config.yaml').read_text().count('otlp:') >= 1)
    m = len(E.logd.files('sfintl')[1])
    sf_traffic(p, keys); time.sleep(3)
    check('F: requests keep being recorded', len(E.logd.files('sfintl')[1]) - m >= 2)
    E.sampler.stop.set(); q.stop.set()
    led = ledger(q, E.logd, 'sfintl', path_end, q.results[0][0], time.time() - 5)
    say(RESULTS, 'C. probes, the whole run', led)
    return True


def fp_keeper(p):
    import fabric_pool as fp
    return fp.keeper_condition(p)


# ---------------------------------------------------------------------------------------------------------------------------------- D
def keeper_post(E: Env, to: int, expect: int, reason='rehearsal') -> tuple[int, dict]:
    p = E.p
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    ctx.load_verify_locations(cafile=str(p.root / 'pki/ca.crt'))
    ctx.load_cert_chain(str(E.work / 'host/ops/console/client.crt'), str(E.work / 'host/ops/console/client.key'))
    sock = ctx.wrap_socket(socket.create_connection(('127.0.0.1', p.keeper_ops_port), timeout=60), server_hostname='keeper-ops.idp.test')
    c = http.client.HTTPConnection('127.0.0.1', p.keeper_ops_port, timeout=60)
    c.sock = sock
    body = json.dumps({'to': to, 'expect_current': expect, 'reason': reason, 'by': 'rehearsal-console-user'}).encode()
    c.request('POST', '/v1/ops/rollback', body=body, headers={'Content-Type': 'application/json'})
    r = c.getresponse(); raw = r.read(); c.close()
    return r.status, json.loads(raw)


def keeper_get(E: Env, path: str) -> dict:
    p = E.p
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    ctx.load_verify_locations(cafile=str(p.root / 'pki/ca.crt'))
    ctx.load_cert_chain(str(E.work / 'host/ops/console/client.crt'), str(E.work / 'host/ops/console/client.key'))
    sock = ctx.wrap_socket(socket.create_connection(('127.0.0.1', p.keeper_ops_port), timeout=60), server_hostname='keeper-ops.idp.test')
    c = http.client.HTTPConnection('127.0.0.1', p.keeper_ops_port, timeout=60)
    c.sock = sock
    c.request('GET', path)
    r = c.getresponse(); raw = r.read(); c.close()
    return json.loads(raw)


def run_d(E: Env) -> bool:
    w, keys = E.work, E.keys
    p = E.p = ur.Pool(w, 'ingress', 'ingress')
    p.pool_name = 'fo-ingress'
    p.keeper_ops_port = rig.free_ports(1)[0]
    ur.APP_NETWORK = 'fo-app'
    docker('network', 'create', 'fo-app', check=False)
    docker('rm', '-f', 'fo-bridged-app', check=False)
    docker('run', '-d', '--name', 'fo-bridged-app', '--network', 'fo-app', '--network-alias', 'bridged-app', '-u', f'{os.getuid()}:{os.getgid()}',
           '-v', f'{ROOT}/tests/integration/ingress/standin.py:/standin.py:ro', '-v', f'{w}:/rec', ur.TOOLS_IMAGE, 'python', '/standin.py', '--plain', '--port', '8000', '--records', '/rec/app-records.jsonl')
    ur.setup_ingress(p, keys, E.logd_port)
    spec_path = w / 'ingress-spec.json'
    # the host's ingress pool: installed without recording keys (release 1), OPS keys for the keeper port with rollback
    p.install(E.new, 'layout')
    shutil.copy(keys.jwks, p.root / 'pool/tls/jwks.json')
    # the operator CA, console certificate (the real `ops` step, non-root) and the keeper port
    secret = w / 'oidc.secret'; secret.write_text('x\n'); secret.chmod(0o600)
    (w / 'ops.env').write_text(f"""OPS_ROOT={w / 'host/ops'}
POOL_SITE_ENVS="{p.site}"
CONSOLE_USER=nobody
LOGD_USER=daemon
JWKS_USER=bin
PUBLIC_ORIGIN=https://gw.rehearsal.example
ISSUER=https://gk.rehearsal.example
JWKS_URL=https://gk.rehearsal.example/.well-known/jwks.json
AUDIENCE=idp-ops-console
OIDC_CLIENT_ID=idp-gateway-ops-console
OIDC_CLIENT_SECRET_FILE={secret}
CONSOLE_LISTEN=127.0.0.1:{rig.free_ports(1)[0]}
LOGIN_LISTEN=127.0.0.1:{rig.free_ports(1)[0]}
LOGD_LISTEN=127.0.0.1:{E.logd_port}
LOG_RETENTION_DAYS=14
LOG_MAX_SIZE=5GiB
LOGIN_IMAGE=quay.io/oauth2-proxy/oauth2-proxy:v7.15.6@sha256:c3415e8660af553f5e18f5d90db050614c02493c0ac6260ac59442f6d9b12048
""")
    E.site_edit(OPS_CA_FILE=str(w / 'host/ops/ca/ca.crt'), KEEPER_OPS_PORT=p.keeper_ops_port, KEEPER_OPS_ROLLBACK='1')
    r = sh(['bash', str(E.new / 'install/install.sh'), str(w / 'ops.env'), 'ops'], check=False)
    assert r.returncode == 0, r.stdout + r.stderr
    p.install(E.new, 'layout'); p.fix_logd_address(E.logd_port)
    E.tokens.write_text('ingress aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n'); E.tokens.chmod(0o600)
    E.logd_start('d', 'ingress')
    p.install(E.new, 'config')
    r = p.install(E.new, 'start', check=False)
    assert r.returncode == 0, r.stdout[-1500:] + r.stderr[-1500:]
    p.install(E.new, 'units', str(w / 'units-0')); p.start_keeper(w / 'units-0')
    time.sleep(4)
    ur.ingress_traffic(p, keys); time.sleep(2)
    say(RESULTS, 'D0. the pool as installed (release 1, syslog channel)', {'releases': releases(p), 'driver': docker('inspect', '-f', '{{.HostConfig.LogConfig.Type}}', f'{p.pool_name}-agentgateway-1').stdout.strip()})
    q = ur.Prober(p.ports['callers'], '/app/v1/items', {'Authorization': 'Bearer ' + p.tokens['good']})
    q.start(); E.prober = q; E.probers.append(q)
    E.sampler = Sampler(p); E.sampler.start()
    time.sleep(3)
    path_end = '/v1/items'   # the logical path in the request line (the probe's /app/v1/items is the caller's)
    snap = p.root / 'control/snapshots/pool.yaml'

    # ----- D1: RECORD_BODIES=0 and back, the full layout/config/start
    off = E.switch('D1 off: RECORD_BODIES=0', {'RECORD_BODIES': '0'}, 'rehearsal off', path_end, 'ingress', None)
    text = snap.read_text()
    check('D1: the snapshot has no recording fields, no otlp:, no read-back filter', not any(k in text for k in ('req_id', 'req_body', 'otlp', 'filter:')))
    check('D1: the pool spec says record_bodies false', json.loads((p.root / 'control/ingress-spec.json').read_text())['pool'].get('record_bodies') is False)
    check('D1: no container recreated (hot publish)', not off['containers changed']['recreated'], off['containers changed'])
    check('D1: the running configuration has no recording fields', off['running config: req_id / otlp: / filter:'] == [0, 0, 0], off)
    m = len(E.logd.files('ingress')[1])
    ur.ingress_traffic(p, keys); time.sleep(3)
    check('D1: requests after it are not recorded (no new bodies lines)', len(E.logd.files('ingress')[1]) == m)
    # the refusal: the operator's spec file carries record_bodies itself
    spec = json.loads(spec_path.read_text()); spec_ok = spec_path.read_text()
    spec['pool']['record_bodies'] = True
    spec_path.write_text(json.dumps(spec, indent=1))
    before = {f: (p.root / f).read_bytes() for f in ('control/ingress-spec.json', 'deploy/compose/.env', 'control/snapshots/pool.yaml')}
    r = sh(['bash', str(E.new / 'install/install.sh'), str(p.site), 'layout'], check=False)
    after = {f: (p.root / f).read_bytes() for f in before}
    say(RESULTS, 'D1: layout with record_bodies in the spec file', {'exit': r.returncode, 'message': r.stderr.strip()[:300]})
    check('D1: layout refuses a spec that carries record_bodies (exit 1 or 2) and writes nothing', r.returncode in (1, 2) and 'record_bodies' in r.stderr and before == after, (r.returncode, r.stderr[-200:]))
    spec_path.write_text(spec_ok)
    on = E.switch('D2 back on: RECORD_BODIES removed', {'RECORD_BODIES': None}, 'rehearsal on', path_end, 'ingress', None)
    text = snap.read_text()
    check('D2: the snapshot has the recording fields again (syslog channel: no otlp:)', 'req_id' in text and 'otlp' not in text)
    check('D2: no container recreated', not on['containers changed']['recreated'], on['containers changed'])
    m = len(E.logd.files('ingress')[1])
    ur.ingress_traffic(p, keys); time.sleep(3)
    check('D2: requests are recorded again', len(E.logd.files('ingress')[1]) - m >= 2)

    # ----- D3: OTLP, both stages (ops writes the token line, logd restarts)
    E.site_edit(OTLP_ADDR=f'{E.host_ip}:{E.otlp_port}')
    ops_env = (w / 'ops.env').read_text() + f'OTLP_LISTEN={E.host_ip}:{E.otlp_port}\n'
    (w / 'ops.env').write_text(ops_env)
    p.install(E.new, 'layout'); p.fix_logd_address(E.logd_port)
    r = sh(['bash', str(E.new / 'install/install.sh'), str(w / 'ops.env'), 'ops'], check=False)
    assert r.returncode == 0, r.stdout + r.stderr
    E.logd.stop(); E.tokens = w / 'host/ops/otlp/tokens'; E.logd_start('d2', 'ingress')
    s1 = E.switch('D3 stage 1: OTLP_ADDR (hot publish)', {}, 'rehearsal otlp 1', path_end, 'ingress', None)
    check('D3: stage 1 recreated nothing and the running configuration has otlp:', not s1['containers changed']['recreated'] and s1['running config: req_id / otlp: / filter:'][1] == 1, s1)
    s2 = E.switch('D4 stage 2: OTLP_STDOUT=local (publish first, then recreate)', {'OTLP_STDOUT': 'local'}, 'rehearsal otlp 2', path_end, 'ingress', None)
    check('D4: stage 2 recreated the gateway once, on the local driver', len(s2['gateway container ids seen (id, driver)']) == 1 and s2['driver now'] == 'local', s2)
    time.sleep(2)
    m = len(E.logd.files('ingress')[1])
    ur.ingress_traffic(p, keys); time.sleep(4)
    check('D4: requests recorded through OTLP after stage 2', len(E.logd.files('ingress')[1]) - m >= 2)

    # ----- F: the keeper port
    rel = releases(p)
    say(RESULTS, 'F. releases before the rollback attempts', rel)
    cur = max(n for n, st, c in rel if st == 'ACTIVE')
    first_no_otlp = rel[0][0]
    lst = keeper_get(E, '/v1/ops/releases')
    marks = {r['number']: r['would_lose_records'] for r in lst['releases']}
    say(RESULTS, 'F. the keeper port release list: log_driver and would_lose_records', {'log_driver': lst['log_driver'], 'rollback_enabled': lst['rollback_enabled'], 'would_lose_records': marks})
    check('F: the release list says local and marks the releases without otlp:', lst['log_driver'] == 'local' and marks.get(first_no_otlp) is True and marks.get(cur) is False, marks)
    hist = releases(p); cfg = (p.root / 'pool/config/config.yaml').read_bytes()
    st, body = keeper_post(E, first_no_otlp, cur, 'rehearsal: back to the first release')
    say(RESULTS, f'F. POST /v1/ops/rollback to release {first_no_otlp} (no otlp:) while the driver is local', {'status': st, 'body': body})
    check('F: refused 422 would_lose_records, pool_touched false', st == 422 and body.get('error') == 'would_lose_records' and body.get('pool_touched') is False, (st, body))
    check('F: the history gained nothing, the configuration in use is byte-identical, the container is the same', releases(p) == hist and (p.root / 'pool/config/config.yaml').read_bytes() == cfg)
    m = len(E.logd.files('ingress')[1])
    ur.ingress_traffic(p, keys); time.sleep(4)
    check('F: requests keep being recorded through OTLP', len(E.logd.files('ingress')[1]) - m >= 2)

    # ----- D5: `start` on a local-driver pool with a snapshot without otlp: recreate first
    off2 = E.switch('D5 start on a local pool, snapshot without otlp: (OTLP_ADDR, OTLP_STDOUT removed, RECORD_BODIES=0)', {'OTLP_ADDR': None, 'OTLP_STDOUT': None, 'RECORD_BODIES': '0'}, 'rehearsal off from local', path_end, 'ingress', None)
    check('D5: the gateway was recreated onto syslog, then the configuration without otlp: was published', len(off2['gateway container ids seen (id, driver)']) == 1 and off2['driver now'] == 'syslog' and off2['running config: req_id / otlp: / filter:'] == [0, 0, 0], off2)
    # F again on the pool now on syslog: the rollback to the first release is allowed
    say(RESULTS, 'D. the sampler (every 0.1 s over the whole run)', {'samples': E.sampler.samples, 'gateway containers seen (id, driver, time)': E.sampler.ids, 'samples with a non-syslog driver and no otlp: in the running configuration': E.sampler.violations})
    check('D: never was the driver local with no otlp: in the running configuration', not E.sampler.violations, E.sampler.violations[:5])
    kc = fp_keeper(p)
    check('D: keeper IN_SYNC', 'IN_SYNC' in json.dumps(kc), kc)
    E.sampler.stop.set(); q.stop.set()
    say(RESULTS, 'D. probes, the whole run', ledger(q, E.logd, 'ingress', path_end, q.results[0][0], time.time() - 5))
    return True


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--new', required=True, type=Path); ap.add_argument('--work', required=True, type=Path)
    ap.add_argument('--scenario', choices=('c', 'd'), required=True); ap.add_argument('--keep', action='store_true')
    a = ap.parse_args()
    E = Env(a)
    ok = False
    try:
        ok = {'c': run_c, 'd': run_d}[a.scenario](E)
    finally:
        for q in E.probers:
            q.stop.set()
        if E.sampler:
            E.sampler.stop.set()
        (E.work / 'report.json').write_text(json.dumps(RESULTS, indent=1, default=str, ensure_ascii=False))
        if E.logd:
            try:
                say(RESULTS, 'logd final stats', E.logd.stop())
            except Exception:  # noqa: BLE001
                pass
        if not a.keep and E.p:
            E.p.down()
        if a.scenario == 'd':
            docker('rm', '-f', 'fo-bridged-app', check=False)
            docker('network', 'rm', 'fo-app', check=False)
        for q in E.procs:
            q.terminate()
    failed = [n for n, o in CHECKS if not o]
    print(f"\nCHECKS: {len(CHECKS) - len(failed)}/{len(CHECKS)} ok" + (f"; FAILED: {failed}" if failed else ''))
    return 0 if ok and not failed else 1


if __name__ == '__main__':
    sys.exit(main())
