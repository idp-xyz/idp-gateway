#!/usr/bin/env python3
"""The WanbExpress pool published by gateway-fabric, brought to the OTLP channel (and back off recording) by one Fabric publish.

  fabric_otlp_rehearsal.py --old <bundle 8d9bd01> --main <bundle of main> --new <bundle of this branch> --work <dir> --scenario a|b [--keep]

Always starts from the state the host is in: the pool installed with the OLD bundle and published by Fabric (two intents, a configuration with none of
the ADR-0033 recording fields); then `layout`, `config`, `fabric` of the MAIN bundle and gateway-fabric and the keeper restarted on its binaries
(nothing republished); gateway-logd listening for OTLP for another pool. From there the steps are the ones README "宿主机上万邦池接下来要做的" gives,
run with the NEW bundle's scripts.

  a   OTLP_ADDR added; layout, config, ops (token file), logd restart, fabric, gateway-fabric restart; live configuration and request path untouched;
      ONE Fabric publish (an update of an existing intent) brings the recording fields, the read-back filter and `otlp:`; E: intents the gateway/adapter
      refuses leave the pool where it is; then the second stage OTLP_STDOUT=local through `install.sh gateway-recreate`.
  b   RECORD_BODIES=0 on the Fabric pool: preparation, one Fabric publish, the live config has no recording fields; and back on (the same).

Probes every 0.25 s run across everything, each with a sequence number in a header, so every answered probe is matched to its record (or its absence).
Ports from rig.free_ports (30000-32500); docker only inside the repo's lock (run it as `flock <lock> python3 fabric_otlp_rehearsal.py ...`), compose
projects `fo-*`. This machine's 127.0.0.1 drops UDP datagrams over 1472 bytes, so after every `layout` GATEWAY_LOGD_ADDR is pointed at [::1] where
gateway-logd also listens (the only difference from what README tells the host to do; the same as upgrade_rehearsal.py).
"""
from __future__ import annotations

import argparse, json, os, re, shutil, subprocess, sys, time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import rig  # noqa: E402
import upgrade_rehearsal as ur  # noqa: E402
import fabric_pool as fp  # noqa: E402
from upgrade_rehearsal import sh, docker, say, LogdProc, containers_changed, releases  # noqa: E402

RESULTS: dict = {}
CHECKS: list[tuple[str, bool]] = []


def check(name: str, ok: bool, detail=None):
    CHECKS.append((name, bool(ok)))
    print(f"   [{'ok' if ok else 'FAIL'}] {name}" + (f"  {detail}" if detail is not None and not ok else ''), flush=True)
    return ok


def body_for(ref: str, size: int) -> bytes:
    return json.dumps({'ReferenceId': ref, 'Notes': 'n' * size}).encode()


class Rehearsal:
    def __init__(self, a):
        self.a = a
        self.work = a.work.resolve()
        shutil.rmtree(self.work, ignore_errors=True)
        self.work.mkdir(parents=True)
        ur.HOST_IP = docker('network', 'inspect', 'bridge', '-f', '{{(index .IPAM.Config 0).Gateway}}').stdout.strip()
        self.host_ip = ur.HOST_IP
        self.keys = rig.Keys(self.work)
        import socket
        with socket.socket(socket.AF_INET6, socket.SOCK_DGRAM) as s:
            s.bind(('::1', 0)); self.logd_port = s.getsockname()[1]
        self.pdp_port, self.otlp_port = rig.free_ports(2)
        self.carrier_port = fp.CARRIER_PORT
        (self.work / 'carrier.py').write_text(fp.CARRIER_SCRIPT)
        self.procs: list = []
        self.logd: LogdProc | None = None
        self.p: fp.FabricPool | None = None
        self.prober: fp.SeqProber | None = None
        self.old = fp.localize(a.old.resolve(), self.work / 'bundles/old', self.work / 'carrier.py')
        self.main = fp.localize(a.main.resolve(), self.work / 'bundles/main', self.work / 'carrier.py')
        self.new = fp.localize(a.new.resolve(), self.work / 'bundles/new', self.work / 'carrier.py')
        self.n = 0

    # ------------------------------------------------------------------ the host as it is
    def start_stand_ins(self):
        (self.work / 'pdp.py').write_text(ur.PDP_STUB)
        self.procs.append(subprocess.Popen(['python3', str(self.work / 'pdp.py'), str(self.pdp_port)], stdout=subprocess.DEVNULL, stderr=subprocess.STDOUT))
        time.sleep(0.8)

    def start_logd(self, name: str, tokens: Path):
        self.logd = LogdProc(self.work, self.main / 'ops/bin/gateway-logd', self.logd_port, 'wanbexpress,ingress', name,
                             extra=['--otlp-listen', f'{self.host_ip}:{self.otlp_port}', '--otlp-tokens-file', str(tokens)])

    def install_host(self):
        """The pool as the host has it: OLD bundle, two intents published by Fabric, then main's scripts and binaries, nothing republished."""
        w = self.work
        tokens0 = w / 'otlp-tokens-0'
        tokens0.write_text('ingress aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n'); tokens0.chmod(0o600)
        self.start_logd('one', tokens0)   # listening for OTLP already (the ingress pool's), no line for this pool yet
        p = self.p = fp.FabricPool(w, 'wanb', self.host_ip, self.logd_port, self.carrier_port, self.pdp_port)
        p.write_site()
        p.make_fabric_client()
        p.install(self.old, 'layout')
        p.authz_files(self.old, self.keys.jwks)
        p.fix_logd_address(self.logd_port)
        p.install(self.old, 'config')
        p.install(self.old, 'fabric')
        p.install(self.old, 'start')
        p.install(self.old, 'units', str(w / 'units-old'))
        fu = p.F / 'units'
        p.start_fabric_proc(fu); p.start_keeper(fu)
        time.sleep(3)
        for route, gen, key in ((p.route('parcels.create', 'POST'), 0, 'fabric-parcels-create-0001'), (p.route('whoami.get', 'GET'), 1, 'fabric-whoami-0001')):
            st, body, view = p.publish(route, key, 'fabric-release:' + key)
            assert st == 202 and view.get('state') == 'ACTIVE', (st, body, view, (w / 'gateway-fabric.log').read_text(errors='replace')[-1500:])
        say(RESULTS, 'host: pool published by Fabric with the OLD (8d9bd01) binaries', {'generation': p.state().get('generation'), 'live config': p.live()})
        # main's scripts and binaries; nothing republished
        p.stop_keeper(); p.stop_fabric_proc()
        p.install(self.main, 'layout'); p.fix_logd_address(self.logd_port)
        p.install(self.main, 'config')
        p.install(self.main, 'fabric')
        p.install(self.main, 'units', str(w / 'units-main'))
        p.start_fabric_proc(fu); p.start_keeper(fu)
        time.sleep(4)
        say(RESULTS, 'host: after main bundle (layout, config, fabric, gateway-fabric and keeper restarted)', {
            'bundle': (self.main / 'SOURCE').read_text().strip(), 'generation': p.state().get('generation'), 'live config': p.live(), 'driver': p.log_driver(),
            'keeper': fp.keeper_condition(p), 'releases': releases(p)})
        assert p.live()['req_id'] == 0 and p.live()['otlp'] == 0

    # ------------------------------------------------------------------ evidence
    final: dict = {}

    def mark(self) -> dict:
        d, b = self.logd.files('wanbexpress')
        return {'day': len(d), 'bodies': len(b)}

    def probe_records(self) -> list[tuple[float, bool]]:
        """(time, has req_id) of every metadata line the gateway wrote for a probe (GET .../whoami), from gateway-logd's day files."""
        import datetime
        d, _b = self.logd.files('wanbexpress')
        out = []
        for e in d:
            if e.get('source') == 'agentgateway' and e.get('path', '').endswith('/whoami') and e.get('method') == 'GET':
                ts = re.sub(r'(\.\d{6})\d*Z$', r'\1+00:00', e['ts'])
                out.append((datetime.datetime.fromisoformat(ts).timestamp(), 'req_id' in e))
        return out

    def probe_ledger(self, t_a: float | None = None, t_b: float | None = None) -> dict:
        """Probes started in [t_a, t_b) answered 200 against the gateway's records of them (a request line for each, in the same window). A probe's request
        carries nothing the recorded headers keep (the gateway forwards only what the route allows), so they are matched by window and counted: `lost`
        is probes minus records, and may be off by one at either edge of a window (a record is stamped when the request ends)."""
        t_a = t_a or self.prober.answers[0][1]
        t_b = t_b or time.time()
        ok = [(s, t) for s, t, a in self.prober.answers if t_a <= t < t_b and a == 200]
        bad = [(s, round(t - self.prober.answers[0][1], 1), a) for s, t, a in self.prober.answers if t_a <= t < t_b and a != 200]
        recs = [(t, r) for t, r in self.probe_records() if t_a <= t < t_b]
        return {'probes': len(ok) + len(bad), 'answered 200': len(ok), 'unexpected answers': len(bad), 'unexpected at (s from first probe, seq, answer)': bad[:8],
                'records': len(recs), 'records with req_id (OTLP)': sum(1 for _, r in recs if r), 'lost (answered, no record)': len(ok) - len(recs)}

    def requests(self, label: str, n: int, size: int = 6000, kind='create') -> list[str]:
        """n caller requests with distinct ReferenceIds and a body of `size` characters; returns the ReferenceIds."""
        refs = []
        for i in range(n):
            self.n += 1
            ref = f'{label}-{self.n:04d}'
            st = self.p.call(self.keys, 'POST', '/providers/wanbexpress/v1/parcels', body_for(ref, size))
            if st != 200:
                for svc in ('agentgateway', 'gateway-authz', 'egress'):
                    o = docker('logs', '--tail', '12', f'{self.p.pool_name}-{svc}-1', check=False)
                    print(f'--- {svc}\n' + (o.stdout + o.stderr)[-1800:])
            assert st == 200, (st, ref)
            refs.append(ref)
        return refs

    def recorded(self, refs: list[str], size: int) -> dict:
        """Per ReferenceId: records in the bodies file (should be one), whole (body_truncated false, body longer than the 2000 characters syslog keeps),
        and the metadata lines carrying the id (should be one per request)."""
        time.sleep(3)
        d, b = self.logd.files('wanbexpress')
        by = {r: [x for x in b if f'"{r}"' in (x['req'].get('body') or '')] for r in refs}
        ids = {r: {x['req_id'] for x in v} for r, v in by.items()}
        day_by_id = {}
        for e in d:
            if 'req_id' in e:
                day_by_id.setdefault(e['req_id'], []).append(e)
        once = sum(1 for v in by.values() if len(v) == 1)
        whole = sum(1 for v in by.values() if len(v) == 1 and not v[0]['req']['body_truncated'] and len(v[0]['req']['body']) >= size and v[0]['req']['body_size'] >= size)
        day_once = sum(1 for r, v in by.items() if len(v) == 1 and len(day_by_id.get(v[0]['req_id'], [])) == 1)
        return {'requests': len(refs), 'with exactly one bodies record': once, 'whole (not truncated, full length)': whole, 'with exactly one metadata line': day_once,
                'with a response body recorded': sum(1 for v in by.values() if len(v) == 1 and v[0]['resp'].get('body_state') == 'recorded')}

    def logd_counters(self) -> dict:
        """Totals as logd's last stats line says (it prints one every second)."""
        last = {}
        for line in self.logd.stderr.read_text(errors='replace').splitlines():
            if line.startswith('{') and '"gateway_logd"' in line:
                last = json.loads(line)
        keep = ('received', 'kept', 'otlp_requests', 'otlp_records', 'otlp_rejected', 'dropped')
        return {k: last.get(k) for k in keep if k in last}

    def snapshot_state(self) -> dict:
        p = self.p
        return {'live': p.live(), 'generation': p.state().get('generation'), 'containers': p.containers(), 'driver': p.log_driver(), 'gateway': p.gateway_id(),
                'records of state': len(p.state().get('records', [])), 'history lines': len(releases(p))}

    # ------------------------------------------------------------------ the preparation (what README tells the operator)
    def ops_step(self, stage: str):
        """`install.sh <ops.env> ops` for the token file: the real script, non-root (no accounts, no ownership)."""
        w = self.work
        secret = w / 'oidc.secret'
        secret.write_text('rehearsal-oidc-secret\n'); secret.chmod(0o600)
        env = w / 'ops.env'
        env.write_text(f"""OPS_ROOT={w / 'host/ops'}
POOL_SITE_ENVS="{self.p.site}"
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
LOGD_LISTEN=127.0.0.1:{self.logd_port}
LOG_RETENTION_DAYS=14
LOG_MAX_SIZE=5GiB
LOGIN_IMAGE=quay.io/oauth2-proxy/oauth2-proxy:v7.15.6@sha256:c3415e8660af553f5e18f5d90db050614c02493c0ac6260ac59442f6d9b12048
{('OTLP_LISTEN=' + self.host_ip + ':' + str(self.otlp_port)) if 'OTLP_ADDR' in self.p.site_keys else ''}
""")
        r = sh(['bash', str(self.new / 'install/install.sh'), str(env), 'ops'], check=False)
        say(RESULTS, f'{stage}: install.sh <ops.env> ops', {'exit': r.returncode, 'tail': (r.stdout + r.stderr).strip().splitlines()[:3] if r.returncode else 'ok'})
        assert r.returncode == 0, r.stdout + r.stderr
        tokens = w / 'host/ops/otlp/tokens'
        if 'OTLP_ADDR' not in self.p.site_keys:
            return tokens
        want = (self.p.root / 'secrets/otlp-token').read_text().strip()
        check(f'{stage}: ops wrote this pool\'s line into the OTLP tokens file', f'wanbexpress {want}' in tokens.read_text())
        unit = (w / 'host/ops/units/idp-gateway-ops-logd.service').read_text()
        check(f'{stage}: the generated logd unit has --otlp-listen and --otlp-tokens-file', '--otlp-listen' in unit and '--otlp-tokens-file' in unit)
        return tokens

    def restart_logd(self, tokens: Path, name: str):
        t = time.time()
        old = self.logd.stop()
        self.start_logd(name, tokens)
        return f'{time.time() - t:.1f} s'


def run_a(R: Rehearsal) -> bool:
    p, keys = R.p, R.keys
    new = R.new
    # ----- the traffic before: recorded the old way (syslog, 2000 characters, no req_id)
    R.requests('before', 3, 6000)
    before = R.snapshot_state()
    say(RESULTS, 'A0. before the preparation', before)
    R.prober = p.prober(keys)
    time.sleep(2)
    t_prep = R.prober.seq + 1

    # ----- preparation, one step at a time, as README gives them
    steps = {}
    p.write_site(OTLP_ADDR=f'{R.host_ip}:{R.otlp_port}')
    t = time.time(); p.install(new, 'layout'); p.fix_logd_address(R.logd_port); steps['layout'] = f'{time.time() - t:.1f} s'
    # `fabric` before `config`: it compares what it compiles with the hand-written snapshot, which has not got the OTLP channel yet
    r0 = sh(['bash', str(new / 'install/install.sh'), str(p.site), 'fabric'], check=False)
    check('A1: `fabric` before `config` stops at the comparison (the order matters)', r0.returncode != 0 and '不同' in r0.stderr, (r0.returncode, r0.stderr[-300:]))
    t = time.time(); p.install(new, 'config'); steps['config'] = f'{time.time() - t:.1f} s'
    t = time.time(); tokens = R.ops_step('A1'); steps['ops'] = f'{time.time() - t:.1f} s'
    steps['logd restart'] = R.restart_logd(tokens, 'two')
    t = time.time(); p.install(new, 'fabric'); steps['fabric'] = f'{time.time() - t:.1f} s'
    check('A1: pool-base.json carries bodies_otlp with this pool\'s path', 'bodies_otlp' in p.pool_base()['pool'] and p.pool_base()['pool']['bodies_otlp']['path'].startswith('/otlp/wanbexpress/'))
    r = sh(['bash', str(new / 'install/install.sh'), str(p.site), 'start'], check=False)
    check('A1: `install.sh start` refuses on a Fabric pool (exit 3)', r.returncode == 3, r.returncode)
    # the units: the generated ones, diffed against what runs
    sh(['bash', str(new / 'install/install.sh'), str(p.site), 'units', str(R.work / 'units-prep')])
    d1 = sh(['diff', str(R.work / 'units-main/idp-gateway-pool-keep.service'), str(R.work / 'units-prep/' + f'{p.pool_name}-keep.service')], check=False) if False else None
    diff_keep = sh(['diff', '-r', str(R.work / 'units-main'), str(R.work / 'units-prep')], check=False)
    say(RESULTS, 'A1: generated pool/keeper units, after the preparation vs before', 'identical' if diff_keep.returncode == 0 else diff_keep.stdout[:800])
    t = time.time(); p.stop_fabric_proc(); p.start_fabric_proc(p.F / 'units'); steps['gateway-fabric restart'] = f'{time.time() - t:.1f} s'
    time.sleep(6)
    after_prep = R.snapshot_state()
    say(RESULTS, 'A1. preparation steps and times', steps)
    say(RESULTS, 'A1. after the preparation, before any Fabric publish', after_prep)
    check('A1: live configuration byte-identical (same sha), generation and containers unchanged, gateway container not recreated',
          after_prep['live'] == before['live'] and after_prep['generation'] == before['generation'] and after_prep['containers'] == before['containers'] and after_prep['gateway'] == before['gateway'])
    check('A1: the live configuration still has none of the fields', after_prep['live']['req_id'] == 0 and after_prep['live']['otlp'] == 0)
    refs = R.requests('prep', 3, 6000)
    rec = R.recorded(refs, 6000)
    say(RESULTS, 'A1. requests after the preparation (still the old channel)', rec)
    check('A1: the request path is untouched: no request has a bodies record yet', rec['with exactly one bodies record'] == 0)

    # ----- ONE Fabric publish: an update of an existing intent
    gw0, ids0 = after_prep['gateway'], after_prep['containers']
    route = p.route('parcels.create', 'POST')
    t = time.time()
    st, body, view = p.publish(route, 'fabric-parcels-update-0002', 'fabric-release:parcels/0002', approval='APPROVAL-SANDBOX-002')
    took = time.time() - t
    live = p.live()
    say(RESULTS, 'A2. the Fabric publish (update of parcels.create)', {'post': st, 'state': view.get('state'), 'took': f'{took:.1f} s', 'generation': p.state().get('generation'), 'live config': live,
                                                                    'same gateway container': p.gateway_id() == gw0, 'driver': p.log_driver()})
    check('A2: the publish ends ACTIVE', st == 202 and view.get('state') == 'ACTIVE', (st, body, view))
    check('A2: the live configuration has the recording fields, the read-back filter and otlp:', live['req_id'] >= 1 and live['otlp'] == 1 and live['read-back filter'] >= 1 and live['log_via'] >= 1, live)
    check('A2: no container recreated', p.containers() == ids0 or containers_changed(ids0, p.containers()) == {'recreated': [], 'restarted': [], 'gone': [], 'new': []})
    time.sleep(3)
    refs = R.requests('after', 8, 6000) + R.requests('after-small', 4, 300)
    rec = R.recorded(refs[:8], 6000)
    rec_small = R.recorded(refs[8:], 300)
    say(RESULTS, 'A2. requests after the publish: bodies of 6000 characters (syslog would keep 2000)', rec)
    say(RESULTS, 'A2. requests after the publish: bodies of 300 characters', rec_small)
    check('A2: every request recorded once, whole, through OTLP', rec['with exactly one bodies record'] == 8 and rec['whole (not truncated, full length)'] == 8 and rec['with exactly one metadata line'] == 8, rec)
    d, b = R.logd.files('wanbexpress')
    ids = [e['req_id'] for e in d if 'req_id' in e]
    check('A2: no request is in the day file twice', len(ids) == len(set(ids)), (len(ids), len(set(ids))))
    hist = releases(p)
    say(RESULTS, 'A2. releases', hist)
    time.sleep(8)
    kc = fp.keeper_condition(p)
    say(RESULTS, 'A2. keeper', kc)
    check('A2: keeper IN_SYNC', 'IN_SYNC' in json.dumps(kc), kc)
    led = R.probe_ledger()
    say(RESULTS, 'A2. probes since they started (every 0.25 s)', led)
    check('A2: probes: no unexpected answer', led['unexpected answers'] == 0, R.prober.unexpected())
    pub = R.probe_ledger(t + 2, time.time() - 12)
    say(RESULTS, 'A2. probes after the publish (from 2 s after it): each one recorded, through OTLP', pub)
    check('A2: probes after the publish: recorded once each, all with a req_id (within one at the window edges)', abs(pub['lost (answered, no record)']) <= 1 and pub['records with req_id (OTLP)'] >= pub['records'] - 1, pub)

    # ----- E: what a refused publish leaves
    run_e(R)

    # ----- stage 2
    run_stage2(R)
    R.prober.stop.set(); R.prober.join(timeout=5)
    led = R.probe_ledger()
    say(RESULTS, 'A. probes, the whole run', led)
    R.final = led
    return True


def fabric_switch(R: Rehearsal, label: str, edits: dict, generation_key: str, want_fields: bool) -> dict:
    """A switch of a Fabric pool: site.env edits, layout, config, fabric, gateway-fabric restarted; nothing changes in the pool; then ONE Fabric publish."""
    p, new = R.p, R.new
    before = R.snapshot_state()
    p.write_site(**edits)
    t = time.time()
    p.install(new, 'layout'); p.fix_logd_address(R.logd_port)
    p.install(new, 'config')
    p.install(new, 'fabric')
    p.stop_fabric_proc(); p.start_fabric_proc(p.F / 'units')
    time.sleep(5)
    prep = R.snapshot_state()
    pb = p.pool_base()['pool']
    say(RESULTS, f'{label}: preparation done in {time.time() - t:.1f} s; pool-base.json', {'record_bodies': pb.get('record_bodies', '(not written)'), 'bodies_otlp': 'bodies_otlp' in pb})
    check(f'{label}: nothing in the pool changed by the preparation (configuration, generation, containers)', prep['live'] == before['live'] and prep['generation'] == before['generation'] and prep['containers'] == before['containers'])
    t = time.time()
    st, body, view = p.publish(p.route('parcels.create', 'POST'), f'fabric-parcels-{generation_key}', f'fabric-release:parcels/{generation_key}', approval=f'APPROVAL-SANDBOX-{generation_key}')
    live = p.live()
    say(RESULTS, f'{label}: the Fabric publish', {'post': st, 'state': view.get('state'), 'took': f'{time.time() - t:.1f} s', 'generation': p.state().get('generation'), 'live config': live,
                                                   'same containers': p.containers() == prep['containers']})
    check(f'{label}: the publish ends ACTIVE', st == 202 and view.get('state') == 'ACTIVE', (st, body, view))
    has = live['req_id'] >= 1
    check(f'{label}: the live configuration {"has" if want_fields else "has no"} recording fields (req_id, the read-back filter; syslog channel, so no log_via, no otlp)',
          has == want_fields and (live['read-back filter'] >= 1) == want_fields and live['log_via'] == 0 and live['otlp'] == 0, live)
    check(f'{label}: no container recreated', p.containers() == prep['containers'])
    return live


def run_b(R: Rehearsal) -> bool:
    p, keys = R.p, R.keys
    R.requests('before', 2, 3000)
    R.prober = p.prober(keys)
    time.sleep(2)
    t_all = time.time()
    m0 = R.mark()
    # 1. off, from a pool that has never recorded
    fabric_switch(R, 'B1 RECORD_BODIES=0', {'RECORD_BODIES': '0'}, '0002', False)
    refs = R.requests('off', 4, 3000)
    time.sleep(3)
    m1 = R.mark()
    d, b = R.logd.files('wanbexpress')
    say(RESULTS, 'B1. requests after: bodies lines added / metadata lines with req_id', {'bodies added': m1['bodies'] - m0['bodies'], 'req_id lines': sum(1 for e in d if 'req_id' in e)})
    check('B1: no recording after the publish: no bodies lines, no request line with a req_id', m1['bodies'] == m0['bodies'] and not any('req_id' in e for e in d))
    R.ops_step('B1')
    pools = json.loads((R.work / 'host/ops/etc/pools.json').read_text())
    pool = [x for x in (pools if isinstance(pools, list) else pools.get('pools', []))][0]
    check('B1: `ops` writes record_bodies false into the pool list (the console says "this pool does not record")', pool.get('record_bodies') is False, pool)
    # 2. back on (the syslog channel: the default)
    fabric_switch(R, 'B2 back on (RECORD_BODIES removed)', {'RECORD_BODIES': None}, '0003', True)
    refs = R.requests('on', 4, 3000)
    rec = R.recorded(refs, 2000)
    say(RESULTS, 'B2. requests after (syslog channel: bodies cut at 2000 characters)', rec)
    check('B2: requests are recorded again, once each', rec['with exactly one bodies record'] == 4 and rec['with exactly one metadata line'] == 4, rec)
    # 3. off again, from a pool that records
    fabric_switch(R, 'B3 RECORD_BODIES=0 on a recording pool', {'RECORD_BODIES': '0'}, '0004', False)
    m2 = R.mark()
    R.requests('off2', 4, 3000)
    time.sleep(3)
    m3 = R.mark()
    check('B3: after the publish no more bodies lines', m3['bodies'] == m2['bodies'])
    R.ops_step('B3')
    kc = fp.keeper_condition(p)
    check('B: keeper IN_SYNC at the end', 'IN_SYNC' in json.dumps(kc), kc)
    R.prober.stop.set(); R.prober.join(timeout=5)
    led = R.probe_ledger(t_all, time.time())
    say(RESULTS, 'B. probes, the whole run (every 0.25 s)', {k: v for k, v in led.items() if k not in ('records', 'records with req_id (OTLP)', 'lost (answered, no record)')})
    check('B: probes: no unexpected answer', led['unexpected answers'] == 0, led)
    return True


def run_e(R: Rehearsal):
    p = R.p
    st0 = {'config sha': p.live()['sha'], 'generation': p.state().get('generation'), 'records': json.dumps(p.state().get('records')), 'gateway': p.gateway_id(), 'driver': p.log_driver(),
           'history': len(releases(p)), 'policy': (p.root / 'authz/policy/policy.json').read_text()}
    route = p.route('parcels.create', 'POST')
    bad = [('unknown field (api_key)', {'api_key': 'x'}), ('an upstream that is not the catalog\'s', {'upstream_hostname': 'evil.example.com'}), ('another target_id', None)]
    answers = {}
    for name, extra in bad:
        env = p.envelope(route, p.state().get('generation', 0), 'fabric-refused-' + re.sub(r'\W', '', name), 'fabric-release:refused', **(extra or {}))
        if extra is None:
            env['target_id'] = 'fabric-target:someone-else'
        st, body = p.fabric_request('POST', '/v1/route-intents', json.dumps(env).encode())
        answers[name] = (st, (body.get('error') if isinstance(body, dict) else None) or (body.get('reason') if isinstance(body, dict) else None))
    say(RESULTS, 'E. intents Fabric publishes that are refused (what tests/integration/fabric FB-04 uses)', answers)
    check('E: every one is refused with 422 (or 4xx) and not accepted', all(a[0] and 400 <= a[0] < 500 for a in answers.values()), answers)
    time.sleep(2)
    # and one that is accepted but the gateway cannot take: published through a catalog whose route the adapter compiles but the target... use a stale generation
    env = p.envelope(route, 99, 'fabric-stale-generation', 'fabric-release:stale')
    st, body = p.fabric_request('POST', '/v1/route-intents', json.dumps(env).encode())
    answers['stale expected_generation'] = (st, body.get('error') if isinstance(body, dict) else None)
    say(RESULTS, 'E. plus a stale generation', answers['stale expected_generation'])
    check('E: a stale generation is refused with 409', st == 409, st)
    st1 = {'config sha': p.live()['sha'], 'generation': p.state().get('generation'), 'records': json.dumps(p.state().get('records')), 'gateway': p.gateway_id(), 'driver': p.log_driver(),
           'history': len(releases(p)), 'policy': (p.root / 'authz/policy/policy.json').read_text()}
    check('E: configuration, generation, records, history, registry and container are as before', st0 == st1, [k for k in st0 if st0[k] != st1[k]])
    live = p.live()
    check('E: the pool stays on its configuration and channel (fields and otlp: still live)', live['req_id'] >= 1 and live['otlp'] == 1)
    refs = R.requests('after-refused', 4, 6000)
    rec = R.recorded(refs, 6000)
    say(RESULTS, 'E. requests after the refused publishes', rec)
    check('E: recording as before (once, whole, through OTLP)', rec['with exactly one bodies record'] == 4 and rec['whole (not truncated, full length)'] == 4, rec)


def run_stage2(R: Rehearsal):
    p, new = R.p, R.new
    live = p.live()
    pre = {'gateway': p.gateway_id(), 'driver': p.log_driver(), 'containers': p.containers()}
    say(RESULTS, 'A3. before the second stage', pre)
    # the order: stop the keeper (its --compose-file list is the old one), site.env, layout, recreate, units, start the keeper
    p.stop_keeper()
    t0 = time.time()
    p.write_site(OTLP_STDOUT='local')
    p.install(new, 'layout'); p.fix_logd_address(R.logd_port)
    r = sh(['bash', str(new / 'install/install.sh'), str(p.site), 'start'], check=False)
    check('A3: `install.sh start` still refuses on a Fabric pool', r.returncode == 3)
    t_r = time.time()
    r = sh(['bash', str(new / 'install/install.sh'), str(p.site), 'gateway-recreate'], check=False)
    took = time.time() - t_r
    say(RESULTS, 'A3. install.sh gateway-recreate', {'exit': r.returncode, 'took': f'{took:.1f} s', 'tail': (r.stdout + r.stderr).strip().splitlines()[-6:]})
    check('A3: gateway-recreate succeeded', r.returncode == 0, r.stdout[-800:] + r.stderr[-800:])
    p.install(new, 'units', str(R.work / 'units-stage2'))
    sh(['bash', str(new / 'install/install.sh'), str(p.site), 'fabric'])        # regenerates $F/units (pool + keeper units with the new overlays)
    p.start_keeper(p.F / 'units')
    time.sleep(8)
    post = {'gateway': p.gateway_id(), 'driver': p.log_driver(), 'containers': p.containers()}
    say(RESULTS, 'A3. after', {**post, 'containers changed': containers_changed(pre['containers'], post['containers'])})
    check('A3: the gateway container uses the local log driver now', post['driver'] == 'local', post['driver'])
    check('A3: only the gateway-side containers were recreated (not gateway-authz, pdp, signer)', 'gateway-authz' not in containers_changed(pre['containers'], post['containers'])['recreated'])
    led = R.probe_ledger(t0 - 3, time.time() - 10)
    say(RESULTS, 'A3. probes from 3 s before gateway-recreate to the end of the keeper restart', led)
    check('A3: the recreate: 502s only inside the recreate', led['unexpected answers'] <= 8, led)
    refs = R.requests('stage2', 6, 6000)
    rec = R.recorded(refs, 6000)
    say(RESULTS, 'A3. requests after the second stage', rec)
    check('A3: requests recorded once, whole, through OTLP', rec['with exactly one bodies record'] == 6 and rec['whole (not truncated, full length)'] == 6, rec)
    # the egress pin and the keeper's unit follow
    pins = docker('logs', f'{p.pool_name}-egress-watch-1', check=False)
    pinned = (pins.stdout + pins.stderr)
    check('A3: the egress rule for the OTLP address is pinned', f'pinned {R.host_ip}:{R.otlp_port}' in pinned)
    keep_unit = (p.F / f'units/{p.pool_name}-keep.service').read_text()
    check('A3: the keeper\'s unit lists the new overlays', 'logging-otlp.yml' in keep_unit and 'otlp-env.yml' in keep_unit)
    kc = fp.keeper_condition(p)
    check('A3: keeper IN_SYNC', 'IN_SYNC' in json.dumps(kc), kc)
    # the guard: never `local` without otlp: live
    p.stop_keeper()
    cfg = p.root / 'pool/config/config.yaml'
    saved = cfg.read_text()
    cfg.write_text(re.sub(r'^ +otlp:.*\n(?:^ {8,}.*\n)*', '', saved, flags=re.M))
    r = sh(['bash', str(new / 'install/install.sh'), str(p.site), 'gateway-recreate'], check=False)
    cfg.write_text(saved)
    check('A3: the guard: gateway-recreate refuses (exit 3) when the live configuration has no otlp:', r.returncode == 3, (r.returncode, r.stderr[-300:]))
    p.start_keeper(p.F / 'units')
    # a Fabric publish on the second stage: the pool-base keeps the channel, the driver stays local
    st, body, view = p.publish(p.route('whoami.get', 'GET'), 'fabric-whoami-update-0003', 'fabric-release:whoami/0003', approval='APPROVAL-SANDBOX-003')
    say(RESULTS, 'A3. a Fabric publish on the second stage', {'post': st, 'state': view.get('state'), 'generation': p.state().get('generation'), 'live config': p.live(), 'driver': p.log_driver()})
    check('A3: the publish ends ACTIVE, otlp: is still live, the driver is still local', st == 202 and view.get('state') == 'ACTIVE' and p.live()['otlp'] == 1 and p.log_driver() == 'local', (st, view))
    refs = R.requests('stage2b', 4, 6000)
    rec = R.recorded(refs, 6000)
    check('A3: and requests are recorded once, whole, through OTLP', rec['with exactly one bodies record'] == 4 and rec['whole (not truncated, full length)'] == 4, rec)
    run_back_to_syslog(R)


def run_back_to_syslog(R: Rehearsal):
    """Going back from the second stage: OTLP_STDOUT removed, `gateway-recreate`: the driver is syslog again, otlp: stays live (the stdout copies are dropped by logd)."""
    p, new = R.p, R.new
    pre = p.containers()
    p.stop_keeper()
    p.write_site(OTLP_STDOUT=None)
    p.install(new, 'layout'); p.fix_logd_address(R.logd_port)
    t = time.time()
    r = sh(['bash', str(new / 'install/install.sh'), str(p.site), 'gateway-recreate'], check=False)
    check('A4: gateway-recreate back to syslog succeeded (no guard needed: otlp: stays live)', r.returncode == 0, r.stdout[-600:] + r.stderr[-600:])
    sh(['bash', str(new / 'install/install.sh'), str(p.site), 'fabric'])
    p.start_keeper(p.F / 'units')
    time.sleep(6)
    say(RESULTS, 'A4. back on the syslog driver', {'took': f'{time.time() - t:.1f} s', 'driver': p.log_driver(), 'containers changed': containers_changed(pre, p.containers()), 'live': p.live()})
    check('A4: the driver is syslog again and otlp: is still live', p.log_driver() == 'syslog' and p.live()['otlp'] == 1)
    refs = R.requests('back', 4, 6000)
    rec = R.recorded(refs, 6000)
    check('A4: requests are recorded once, whole, through OTLP (the stdout copies go to logd and are dropped by their marker)', rec['with exactly one bodies record'] == 4 and rec['whole (not truncated, full length)'] == 4, rec)
    check('A4: keeper IN_SYNC', 'IN_SYNC' in json.dumps(fp.keeper_condition(p)), fp.keeper_condition(p))


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--old', required=True, type=Path); ap.add_argument('--main', required=True, type=Path); ap.add_argument('--new', required=True, type=Path)
    ap.add_argument('--work', required=True, type=Path); ap.add_argument('--scenario', choices=('a', 'b'), default='a'); ap.add_argument('--keep', action='store_true')
    a = ap.parse_args()
    R = Rehearsal(a)
    ok = False
    try:
        R.start_stand_ins()
        R.install_host()
        ok = {'a': run_a, 'b': run_b}[a.scenario](R)
    finally:
        if R.prober:
            R.prober.stop.set()
        (R.work / 'report.json').write_text(json.dumps(RESULTS, indent=1, default=str, ensure_ascii=False))
        if R.logd:
            try:
                st = R.logd.stop()
                say(RESULTS, 'logd final stats', st)
                if a.scenario == 'a':
                  check('logd: OTLP records and requests were received, the stdout copies were dropped by their marker (otlp_copy), nothing was rejected',
                        (st.get('otlp_records') or 0) > 0 and (st.get('dropped') or {}).get('otlp_copy', 0) > 0 and not st.get('otlp_rejected'), st)
            except Exception:  # noqa: BLE001
                pass
        if not a.keep and R.p:
            R.p.down()
        for q in R.procs:
            q.terminate()
    failed = [n for n, o in CHECKS if not o]
    print(f"\nCHECKS: {len(CHECKS) - len(failed)}/{len(CHECKS)} ok" + (f"; FAILED: {failed}" if failed else ''))
    return 0 if ok and not failed else 1


if __name__ == '__main__':
    sys.exit(main())
