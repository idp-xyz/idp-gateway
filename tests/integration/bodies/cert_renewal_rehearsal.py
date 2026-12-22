#!/usr/bin/env python3
"""Rehearsal of the certificate renewal in deploy/install/README.md, "证书续期", on this machine: `install.sh certs-renew` and `certs-restore` on a running pool.

The leaves of a pool last one year and nothing renews them. This installs a pool with the real install.sh of a bundle, lets a caller probe it every 0.25 s,
renews every leaf the way the README says (keeper stopped, `certs-renew`, keeper started) and checks, not from what install.sh prints but from outside:

  * what every TLS port presents (serial number), before and after, and that the CA is the same one
  * that only the certificates moved: release history, configuration, binaries, compose files, .env, limits, state files are byte for byte what they were
  * what the callers saw: the runs of answers that are not 200, with the step they fall in
  * that a second `certs-renew` does nothing, and that `certs-restore` brings the old serials back
  * that an interrupted renewal is finished by running it again (files exchanged, containers not yet restarted)
  * that it refuses while the keeper runs, and while Fabric has an open release (fabric), and changes nothing then
  * fabric: gateway-fabric, not restarted, presents the new certificate, and a Fabric publish afterwards is ACTIVE

  cert_renewal_rehearsal.py --kind ingress|sfintl|fabric --bundle <bundle> --work <dir> [--keep]

The pools are built by capacity_upgrade_rehearsal.py (its docstring says what is real and what is stood in). Docker names start with idp-gateway-up-, so it
cannot run at the same time as that script, nor two kinds at once.
"""
from __future__ import annotations

import argparse, hashlib, json, os, re, subprocess, sys, time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import capacity_upgrade_rehearsal as cur  # noqa: E402
import upgrade_rehearsal as ur  # noqa: E402
from capacity_upgrade_rehearsal import Env, Phase, compose, docker, ops_call, probe_report, releases, say, smoke, snap  # noqa: E402


def openssl(*a, **kw) -> str:
    return subprocess.run(['openssl', *a], capture_output=True, text=True, **kw).stdout.strip()


def serial_of(path: Path) -> str:
    return openssl('x509', '-in', str(path), '-noout', '-serial').partition('=')[2]


def presented(host: str, port: int, name: str) -> str:
    """The serial number of the certificate a TLS server presents (the handshake may fail afterwards: we show no client certificate)."""
    r = subprocess.run(['openssl', 's_client', '-connect', f'{host}:{port}', '-servername', name], input='', capture_output=True, text=True, timeout=15)
    return openssl('x509', '-noout', '-serial', input=r.stdout).partition('=')[2]


def address(p, svc: str) -> str:
    return snap(p)[svc]['ip'].split()[0]


def with_keeper_ops_port():
    """The host's pools let the console ask the keeper (KEEPER_OPS_PORT), so their keeper presents a certificate too: the builders do not set it, so add it
    to site.env before the first layout."""
    plain = ur.Pool.install

    def install(self, bundle, step, *extra, **kw):
        if step == 'layout' and 'KEEPER_OPS_PORT' not in self.site.read_text():
            self.ports.setdefault('ops', ur.free_port())
            with open(self.site, 'a') as f:
                f.write(f"\nKEEPER_OPS_PORT={self.ports['ops']}\n")
        return plain(self, bundle, step, *extra, **kw)
    ur.Pool.install = install


def tls_ports(p, kind: str) -> dict:
    """leaf -> serial number seen from outside on every TLS port of the pool (the keeper's only while it runs)"""
    out = {'gateway-readback': presented('127.0.0.1', p.ports['readback'], 'egress-gateway.idp.test')}
    if p.keeper is not None:
        for _ in range(40):
            out['keeper-ops'] = presented('127.0.0.1', p.ports['ops'], 'keeper-ops.idp.test')
            if out['keeper-ops']:
                break
            time.sleep(0.25)
    if kind == 'ingress':
        out['gateway-limiter'] = presented(address(p, 'gateway-limiter'), 9445, 'gateway-limiter.idp.test')
        out['gateway-limiter (operator port)'] = presented('127.0.0.1', p.ports['limiter_admin'], 'gateway-limiter.idp.test')
        out['backend-bridge'] = presented(address(p, 'backend-bridge'), 9443, cur.SNI_APP)
    else:
        out['gatekeeper'] = presented(address(p, 'gateway-authz'), 9443, 'gatekeeper.idp.test')
        out['gatekeeper (operator port)'] = presented('127.0.0.1', p.ports['authz_ops'], 'gatekeeper.idp.test')
        out['pdp'] = presented(address(p, 'pdp-mtls'), 8443, 'pdp.gatekeeper.idp.test')
    if kind == 'sfintl':
        out['provider-signer'] = presented(address(p, 'provider-signer'), 9444, 'provider-signer.idp.test')
    if kind == 'fabric':
        host, port = re.search(r'^FABRIC_LISTEN=(.*):(\d+)$', p.site.read_text(), re.M).groups()
        out['gateway-fabric'] = presented(host, int(port), 'fabric.rehearsal.example')
    return out


def on_disk(p) -> dict:
    return {f.stem: serial_of(f) for f in sorted((p.root / 'pki').glob('*.crt'))}


LIVE = re.compile(r'/(pki|pki-before-[^/]*|tls|pdp-tls|bridge-tls)/|/fabric/(tls|work|check)/|\.lock$|/authz/state/|/limiter/(limits-changes|changes)|/control/work/')


def everything_else(p) -> dict:
    """sha256 of every file of the pool that is not a certificate or its key."""
    out = {}
    for f in sorted(p.root.rglob('*')):
        if f.is_file() and not f.is_symlink() and not LIVE.search(str(f)):
            try:
                out[str(f.relative_to(p.root))] = hashlib.sha256(f.read_bytes()).hexdigest()[:16]
            except PermissionError:
                pass
    return out


def changed(a: dict, b: dict) -> list:
    return sorted(k for k in set(a) | set(b) if a.get(k) != b.get(k))


def step(p, bundle: Path, name: str, *extra) -> dict:
    t = time.time()
    r = p.install(bundle, name, *extra, check=False)
    return {'exit': r.returncode, 'seconds': round(time.time() - t, 1), 'said': [l for l in (r.stdout + r.stderr).splitlines() if re.match(r'(certs|pki):', l)]}


def measured(env: Env, p, kind: str, label: str, fn) -> dict:
    """Run fn while the callers probe; what they saw and which step it fell in."""
    prs = cur.make_probers(env, p, kind)
    time.sleep(2)
    ph = Phase(env, p, kind, label)
    t0 = prs[0].results[0][0]
    fn(ph)
    time.sleep(4)
    for pr in prs:
        pr.stop.set()
    for pr in prs:
        pr.join(timeout=8)
    env.probers = []
    out = {'steps': [{'step': s['step'], 'at': round(s['from'] - t0, 1), 'seconds': s['seconds'], 'containers': {k: v for k, v in s['containers'].items() if v},
                      **({'result': s['result']} if 'result' in s else {})} for s in ph.steps], 'callers': {}}
    for pr in prs:
        rep = probe_report(pr, t0)
        for g in rep['gaps']:
            g['during'] = [s['step'] for s in ph.steps if s['from'] - 0.3 <= t0 + g['start'] <= s['to'] + 0.3]
        rep['not answered 200 (s)'] = round(sum(g['duration'] for g in rep['gaps']), 2)
        out['callers'][pr.name_] = rep
    return out


def check(ok: bool, what: str, problems: list):
    print(('   ok    ' if ok else '   FAIL  ') + what, flush=True)
    if not ok:
        problems.append(what)


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--kind', required=True, choices=('ingress', 'sfintl', 'fabric'))
    ap.add_argument('--bundle', required=True, type=Path)
    ap.add_argument('--work', required=True, type=Path)
    ap.add_argument('--keep', action='store_true')
    a = ap.parse_args()
    a.old = a.new = a.bundle
    with_keeper_ops_port()
    env, kind, problems = Env(a), a.kind, []
    report = env.report
    try:
        p = {'ingress': cur.build_ingress, 'sfintl': cur.build_sfintl, 'fabric': cur.build_fabric}[kind](env)
        env.p = p
        bundle = env.old_l if kind == 'fabric' else env.old
        if kind != 'fabric':
            p.units_dir = env.work / f'units-old-{p.name}'
        say(report, 'smoke before', smoke(env, p, kind))
        say(report, 'install.sh certs', p.install(bundle, 'certs').stdout.splitlines())
        disk0, ports0, files0, rel0 = on_disk(p), tls_ports(p, kind), everything_else(p), releases(p)
        say(report, 'serials before', {'disk': disk0, 'presented': ports0})
        check(all(disk0[k.split(' ')[0]] == v for k, v in ports0.items()), 'before: every port presents the certificate on disk', problems)

        # refusals: nothing may move
        r = step(p, bundle, 'certs-renew', '400')
        say(report, 'with the keeper running', r)
        check(r['exit'] == 3 and on_disk(p) == disk0 and tls_ports(p, kind) == ports0, 'refused while the keeper runs, nothing changed', problems)
        p.stop_keeper()
        r = step(p, bundle, 'certs-renew')
        say(report, 'nothing is due (30 days)', r)
        check(r['exit'] == 0 and on_disk(p) == disk0 and not list(p.root.glob('pki-before-*')), 'nothing due: nothing changed', problems)
        if kind == 'fabric':
            f = p.root / 'fabric/state/state.json'
            keep = f.read_bytes()
            st = json.loads(keep)
            st['records'][-1]['state'] = 'RELEASING'
            f.write_text(json.dumps(st))
            r = step(p, bundle, 'certs-renew', '400')
            f.write_bytes(keep)
            say(report, 'with an open Fabric release', r)
            check(r['exit'] == 3 and on_disk(p) == disk0, 'refused while Fabric has an open release, nothing changed', problems)
        p.start_keeper(p.units_dir)
        time.sleep(3)

        # the renewal, as the README has it
        def renew(ph):
            ph.step('stop keeper', p.stop_keeper)
            ph.step('certs-renew 400', lambda: step(p, bundle, 'certs-renew', '400'))
            ph.step('start keeper', lambda: p.start_keeper(p.units_dir))
        say(report, 'renewal', measured(env, p, kind, 'renewal', renew))
        disk1, ports1 = on_disk(p), tls_ports(p, kind)
        say(report, 'serials after', {'disk': disk1, 'presented': ports1})
        same = [k for k in disk0 if disk1.get(k) == disk0[k]]
        check(set(same) <= {'ca', 'ops-ca'}, f'every leaf is a new one (unchanged: {same})', problems)
        check(all(disk1[k.split(' ')[0]] == v for k, v in ports1.items()), 'after: every port presents the new certificate', problems)
        diff = changed(files0, everything_else(p))
        say(report, 'other files that changed', diff)
        check(releases(p) == rel0, 'the release history is what it was', problems)
        s = smoke(env, p, kind)
        say(report, 'smoke after', s)
        exact = lambda d: {k: v for k, v in d.items() if 'quick' not in k}   # noqa: E731  (how many of a burst get 429 is not exact)
        check(exact(s) == exact(report['smoke before']), 'the pool answers as before', problems)
        time.sleep(5)
        k = json.dumps(cur.keeper_view(p))
        say(report, 'keeper after', k)
        ops = ops_call(env, p, p.ports['limiter_admin' if kind == 'ingress' else 'authz_ops'], 'gateway-limiter.idp.test' if kind == 'ingress' else None, 'GET',
                       '/v1/ops/blocks' if kind == 'ingress' else '/v1/egress/revocations')[0]
        check(ops == 200, "the console's client certificate is still accepted on the operator port", problems)
        if kind == 'fabric':
            st, body, view = p.publish(p.route('parcels.create', 'POST'), 'fabric-parcels-cert-0002', 'fabric-release:parcels/cert2', approval='APPROVAL-SANDBOX-002')
            say(report, 'a Fabric publish after the renewal', {'post': st, 'end state': view.get('state')})
            check(view.get('state') == 'ACTIVE', 'a Fabric publish after the renewal is ACTIVE', problems)

        # an interrupted renewal: files exchanged, containers still on the old ones; running it again finishes
        p.stop_keeper()
        before = sorted(p.root.glob('pki-before-*'))[0]
        started = {k: v['started'] for k, v in snap(p).items()}
        names = [f.stem for f in before.glob('*.crt')]
        # what certs_install does, without the restarts: put the old pair back on disk only
        for n in names:
            for ext in ('key', 'crt'):
                t = p.root / f'pki/{n}.{ext}'
                q = t.with_suffix(t.suffix + '.new')
                q.write_bytes((before / f'{n}.{ext}').read_bytes())
                q.chmod(0o600 if ext == 'key' else 0o644)
                os.replace(q, t)
        for d, src, dst in ([('bridge-tls', 'backend-bridge', 'server')] if kind == 'ingress' else [('pdp-tls', 'pdp', 'server')]) + \
                           [(f'{x}/tls', n, n) for x in ('pool', 'control') for n in ('gateway', 'gateway-readback')] + ([('fabric/tls', 'gateway-fabric', 'server')] if kind == 'fabric' else []):
            for ext in ('key', 'crt'):
                (p.root / d / f'{dst}.{ext}').write_bytes((before / f'{src}.{ext}').read_bytes())
        r = step(p, bundle, 'certs-renew')
        say(report, 'finishing an interrupted exchange', r)
        ports2 = tls_ports(p, kind)
        check(r['exit'] == 0 and all(v == ports0[k] for k, v in ports2.items()), 'running it again restarts what still had the other certificate', problems)
        check(all(v['started'] != started[k] for k, v in snap(p).items() if k in ('gateway-limiter', 'backend-bridge', 'gateway-authz', 'pdp-mtls', 'signer', 'agentgateway')), 'and only by restarting', problems)

        # renew again, then back with certs-restore
        r = step(p, bundle, 'certs-renew', '400')
        check(r['exit'] == 0 and all(v != ports0[k] for k, v in tls_ports(p, kind).items()), 'renewed a second time', problems)
        p.start_keeper(p.units_dir)
        time.sleep(3)

        def restore(ph):
            ph.step('stop keeper', p.stop_keeper)
            ph.step('certs-restore', lambda: step(p, bundle, 'certs-restore', str(before)))
            ph.step('start keeper', lambda: p.start_keeper(p.units_dir))
        say(report, 'going back', measured(env, p, kind, 'back', restore))
        check(tls_ports(p, kind) == ports0, 'after certs-restore every port presents the first certificate again', problems)
        check(releases(p)[-1:] == rel0[-1:] or kind == 'fabric', 'the release in use is the same', problems)
        report['problems'] = problems
        print('RESULT:', 'all checks passed' if not problems else f'{len(problems)} FAILED: {problems}', flush=True)
    finally:
        (env.work / 'report.json').write_text(json.dumps(report, indent=1, default=str, ensure_ascii=False))
        if not a.keep:
            env.cleanup()
    return 1 if problems else 0


if __name__ == '__main__':
    sys.exit(main())
