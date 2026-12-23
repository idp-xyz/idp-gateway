#!/usr/bin/env python3
"""Rehearsal of bringing the host's ingress pool from the bundle of ca06ce4 to one with ADR-0038 and ADR-0041, on this machine.

Between the two bundles only gateway-control and gateway-fabric differ among the programs a pool uses; the limiter, front and the bridge are the same files
while the spec does not ask for caller_errors. So there are two separate steps, and this script measures each with a caller probing every 0.25 s:

  keeper   `layout` of the new bundle and a restart of the keeper, nothing else. The keeper is a process on the host, not a container: no container may
           change. Afterwards the keeper's operator port answers release-routes with `apps`, which the console's onboarding page needs.
  errors   pool.caller_errors: "JSON" in the spec, then `layout`, `config`, `start`: front, the bridge and the gateway's configuration change. Then
           gateway-logd is swapped for the new one: the old one does not store the request id.
  back     the spec without it and the old bundle: `layout`, `config`, `start`.

--rounds N goes there and back N more times: how long the gaps are, and whether a pool is left broken. When the application cannot be reached
afterwards, it writes down what the bridge and the application's containers looked like at that moment.

  caller_errors_upgrade_rehearsal.py --old <bundle ca06ce4> --new <bundle> --work <dir> [--rounds N] [--keep]

The pool is the ingress pool of capacity_upgrade_rehearsal.py (two backends behind the bridge, the limiter, OTLP to a real gateway-logd, the operator CA),
with the keeper's operator port and rollback switched on, as on the host. Exits 1 when a check fails.
"""
from __future__ import annotations

import argparse, hashlib, http.client, json, sys, time
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import capacity_upgrade_rehearsal as cu  # noqa: E402
from capacity_upgrade_rehearsal import Env, Phase, Pool, snap, snap_diff, say  # noqa: E402

# Names of its own. The rehearsals that use capacity_upgrade_rehearsal.py clean up by its fixed names (idp-gateway-up-app-a, -b): one that ended while
# this one was running removed the applications from under the bridge, and every call became a 502.
cu.NAME = 'idp-gateway-ce'
cu.APP_NET = f'{cu.NAME}-app'
FAILED: list[str] = []
# jobs that run once and exit, on every `start`
ONE_SHOT = ('place', 'egress', 'confirm')


def check(what: str, ok, seen=None):
    print(f'{"ok  " if ok else "FAIL"} {what}' + ('' if ok or seen is None else f': {str(seen)[:4000]}'), flush=True)
    if not ok:
        FAILED.append(what)


def digests(p: Pool) -> dict[str, str]:
    """What the containers read from the disk (not bin/, whose change is the point; not what a running pool writes by itself)."""
    out = {}
    for d in ('deploy', 'pool/config', 'pool/tls', 'control', 'pki', 'bridge-tls', 'limiter'):
        for f in sorted((p.root / d).rglob('*')):
            if f.is_file() and 'work' not in f.relative_to(p.root).parts and f.name not in ('changes.jsonl', 'jwks.json') and not f.name.endswith('.lock'):
                out[str(f.relative_to(p.root))] = hashlib.sha256(f.read_bytes()).hexdigest()[:12]
    return out


def changed(a: dict, b: dict) -> list[str]:
    return sorted(k for k in a.keys() | b.keys() if a.get(k) != b.get(k))


def routes(env: Env, p: Pool) -> dict:
    """The keeper's answer about the release in use, asked the way the console asks."""
    for _ in range(40):
        st, body = cu.ops_call(env, p, p.ports['ops'], 'keeper-ops.idp.test', 'GET', '/v1/ops/releases')
        if st == 200:
            break
        time.sleep(0.25)
    if st != 200:
        return {'status': st, 'body': str(body)[:200]}
    n = max(r['number'] for r in body['releases'] if r['current'])
    st, body = cu.ops_call(env, p, p.ports['ops'], 'keeper-ops.idp.test', 'GET', f'/v1/ops/releases/{n}/routes')
    return {'status': st, 'release': n, 'routes': len(body.get('routes', [])) if isinstance(body, dict) else body, 'apps': body.get('apps') if isinstance(body, dict) else None}


def call(p: Pool, path: str, token: str | None, headers=None) -> tuple[int, dict, bytes]:
    c = http.client.HTTPConnection('127.0.0.1', p.ports['callers'], timeout=15)
    c.request('GET', path, headers={**({'Authorization': 'Bearer ' + token} if token else {}), **(headers or {})})
    r = c.getresponse()
    body = r.read()
    c.close()
    return r.status, {k.lower(): v for k, v in r.getheaders()}, body


def answers(p: Pool) -> dict:
    out = {}
    for name, path, token in (('passed', '/app/v1/items', p.tokens['app']), ('no token', '/app/v1/items', None), ('wrong audience', '/app/v1/items', p.tokens['shop']),
                              ('no such route', '/app/v1/nothing', p.tokens['app']), ('no such prefix', '/nobody/x', None)):
        st, h, body = call(p, path, token)
        try:
            j = json.loads(body)
        except ValueError:
            j = None
        out[name] = {'status': st, 'type': h.get('content-type'), 'code': (j.get('error') or {}).get('code') if isinstance(j, dict) and isinstance(j.get('error'), dict) else None,
                     'request id': h.get('x-request-id'), 'same id in the body': isinstance(j, dict) and j.get('request_id') is not None and j.get('request_id') == h.get('x-request-id'),
                     'body': body[:80].decode('utf-8', 'replace')}
    return out


def measured(env: Env, p: Pool, label: str, steps) -> dict:
    """Run the steps with the probes going; returns the steps, the containers they touched and every gap the callers saw."""
    prs = cu.make_probers(env, p, 'ingress')
    time.sleep(3)
    t0 = prs[0].results[0][0]
    before, ph = snap(p), Phase(env, p, 'ingress', label)
    steps(ph)
    time.sleep(8)
    for pr in prs:
        pr.stop.set()
    for pr in prs:
        pr.join(timeout=8)
    env.probers = []
    out = {'steps': [{'step': s['step'], 'seconds': s['seconds'], 'at': round(s['from'] - t0, 1), 'containers': {k: v for k, v in s['containers'].items() if v},
                      **({'result': s['result']} if 'result' in s else {})} for s in ph.steps],
           'containers, whole step': {k: v for k, v in snap_diff(before, snap(p)).items() if v}, 'probes': {}}
    for pr in prs:
        rep = cu.probe_report(pr, t0)
        for g in rep['gaps']:
            g['during'] = [s['step'] for s in ph.steps if s['from'] - 0.3 <= t0 + g['start'] <= s['to'] + 0.3]
        out['probes'][pr.name_] = rep
    return out


def with_caller_errors(env: Env, on: bool):
    f = env.work / 'ingress-spec.json'
    spec = json.loads(f.read_text())
    spec['pool'].pop('caller_errors', None)
    if on:
        spec['pool']['caller_errors'] = 'JSON'
    f.write_text(json.dumps(spec, indent=1))


def layout(env: Env, p: Pool, bundle: Path):
    p.install(bundle, 'layout')
    p.fix_logd_address(env.logd_port)


def publish(env: Env, p: Pool, bundle: Path):
    def steps(ph: Phase):
        ph.step('stop keeper', p.stop_keeper)
        ph.step('layout', lambda: layout(env, p, bundle))
        ph.step('config', lambda: p.install(bundle, 'config') and None)

        def start():
            r = p.install(bundle, 'start', env={'NOTE': 'caller_errors rehearsal'}, check=False)
            return {'exit': r.returncode, 'tail': (r.stdout + r.stderr).strip().splitlines()[-9:]}
        ph.step('start', start)
        ph.step('start keeper', lambda: p.start_keeper(p.units_dir))
    return steps


def units(env: Env, p: Pool, bundle: Path, tag: str) -> str:
    d = env.work / f'units-{tag}-{p.name}'
    p.install(bundle, 'units', str(d))
    return ''.join((d / f'{p.pool_name}{x}.service').read_text() for x in ('', '-keep'))


def logged(env: Env, wanted: set[str], seconds=8) -> set[str]:
    end = time.time() + seconds
    while True:
        seen = {l.get('request_id') for l in env.logd.files('ingress')[0]}
        if wanted <= seen or time.time() > end:
            return wanted & seen
        time.sleep(0.5)


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--old', required=True, type=Path)
    ap.add_argument('--new', required=True, type=Path)
    ap.add_argument('--work', required=True, type=Path)
    ap.add_argument('--rounds', type=int, default=0)
    ap.add_argument('--keep', action='store_true')
    env = Env(ap.parse_args())
    report = env.report

    # the host's site.env also has the keeper's operator port and rollback
    finish = cu.finish_install

    def finish_with_ops(env_, p, bundle, extra=None):
        with open(p.site, 'a') as f:
            f.write(f"KEEPER_OPS_PORT={p.ports['ops']}\nKEEPER_OPS_ROLLBACK=1\n")
        finish(env_, p, bundle, extra)
    cu.finish_install = finish_with_ops
    try:
        env.p = p = cu.build_ingress(env)
        p.units_dir = env.work / f'units-old-{p.name}'
        for b in ('gateway-limiter', 'gateway-authz', 'provider-signer', 'gateway-control', 'gateway-fabric'):
            same = cu.sha_file(env.old / 'bin' / b) == cu.sha_file(env.new / 'bin' / b)
            check(f'{b}: {"the same file" if same else "differs"} in the two bundles, as expected', same == (b not in ('gateway-control', 'gateway-fabric')))
        say(report, 'smoke before', cu.smoke(env, p, 'ingress'))
        say(report, 'put in', cu.put_state(env, p, 'ingress'))
        state0 = cu.read_state(env, p, 'ingress')
        say(report, 'keeper before', r0 := routes(env, p))
        check('the old keeper gives the routes and no apps', r0.get('status') == 200 and r0.get('apps') is None, r0)
        old_answers = answers(p)

        # ------------------------------------------------------------------------------------------ 1. only the keeper
        files0, units0 = digests(p), units(env, p, env.old, 'check-old')

        def only_keeper(ph: Phase):
            ph.step('layout', lambda: layout(env, p, env.new))
            ph.step('stop keeper', p.stop_keeper)
            ph.step('start keeper', lambda: p.start_keeper(p.units_dir))
        k = measured(env, p, 'keeper', only_keeper)
        say(report, 'step 1, only the keeper', k)
        files1 = digests(p)
        say(report, 'files the containers read that changed in step 1', changed(files0, files1))
        check('step 1 changes no file a container reads', not changed(files0, files1), changed(files0, files1))
        check('step 1 touches no container', not k['containers, whole step'], k['containers, whole step'])
        check('step 1 is not seen by a caller', all(not r['gaps'] for r in k['probes'].values()), k['probes'])
        check('the units are the same with both bundles', units0 == units(env, p, env.new, 'check-new'))
        say(report, 'keeper after step 1', r1 := routes(env, p))
        check('the new keeper names both apps with their audience', r1.get('status') == 200 and sorted(a['app'] for a in r1.get('apps') or []) == ['app', 'shop']
              and all(a.get('audiences') and a.get('hostname') for a in r1['apps']), r1)
        check('the routes are the same', r0.get('routes') == r1.get('routes') and r0.get('release') == r1.get('release'), (r0, r1))
        check('a refused call looks the same as before', {k_: v['body'] for k_, v in answers(p).items()} == {k_: v['body'] for k_, v in old_answers.items()})
        check('blocks and limits are still there', cu.read_state(env, p, 'ingress')['blocks'] == state0['blocks'])
        # the keeper still does its work: rollback and the reconcile line
        check('the new keeper finds the pool in order', any(e.get('outcome') == 'IN_SYNC' for e in cu.keeper_events(cu.keeper_log(p))[-3:]), cu.keeper_events(cu.keeper_log(p))[-3:])
        check('start of the new bundle would touch no container', start_is_quiet(env, p))

        # ------------------------------------------------------------------------------------------ 2. one error shape
        with_caller_errors(env, True)
        e = measured(env, p, 'errors', publish(env, p, env.new))
        say(report, 'step 2, caller_errors: JSON', e)
        say(report, 'files the containers read that changed in step 2', changed(files1, digests(p)))
        check('step 2: start succeeded', next(s for s in e['steps'] if s['step'] == 'start')['result']['exit'] == 0, e['steps'])
        say(report, 'answers after step 2', a := answers(p))
        check('refusals are JSON with a code and an id', [a[x]['code'] for x in ('no token', 'wrong audience', 'no such route', 'no such prefix')]
              == ['token_missing', 'token_invalid', 'route_not_found', 'api_not_found'] and all(a[x]['same id in the body'] for x in a if x != 'passed'), a)
        check('the application\'s answer is untouched and has an id', a['passed']['status'] == 200 and a['passed']['body'] == old_answers['passed']['body'] and bool(a['passed']['request id']), a['passed'])
        ids = {v['request id'] for k_, v in a.items() if k_ in ('passed', 'no token', 'wrong audience', 'no such route')}
        say(report, 'request ids stored by the old gateway-logd', len(logged(env, ids, 4)))
        env.logd.stop()
        env.logd = None
        token = (p.root / 'secrets/otlp-token').read_text().strip()
        env.old, keep_old = env.new, env.old     # logd_start takes its program from env.old
        env.logd_start('ingress,sfintl,wanbexpress', f'ingress {token}\n', 'new')
        env.old = keep_old
        time.sleep(2)
        ids = {v['request id'] for k_, v in answers(p).items() if k_ in ('passed', 'no token', 'wrong audience', 'no such route')}
        say(report, 'request ids stored by the new gateway-logd', len(got := logged(env, ids)))
        check('the new gateway-logd stores the id of passed and refused requests', got == ids, (got, ids))
        check('blocks and limits are still there after step 2', cu.read_state(env, p, 'ingress')['blocks'] == state0['blocks'])
        check('the keeper says the callers get JSON errors', all(x.get('json_errors') for x in routes(env, p).get('apps') or [{}]))
        say(report, 'smoke after step 2', cu.smoke(env, p, 'ingress'))
        say(report, 'short load after step 2', cu.short_load(env, p))

        # ------------------------------------------------------------------------------------------ 3. back to where the host is
        with_caller_errors(env, False)
        b = measured(env, p, 'back', publish(env, p, env.old))
        say(report, 'step 3, back to the old bundle', b)
        files3 = digests(p)
        say(report, 'files that differ from the beginning', changed(files0, files3))
        check('back: only `start` interrupts', all(g['during'] == ['start'] for v in b['probes'].values() for g in v['gaps']), [b['probes'], reach(p)])
        check('back: the callers see the old answers', {k_: v['body'] for k_, v in answers(p).items()} == {k_: v['body'] for k_, v in old_answers.items()}, answers(p))
        check('back: the old keeper reads the history the new one wrote', routes(env, p).get('status') == 200, routes(env, p))
        say(report, 'smoke after going back', cu.smoke(env, p, 'ingress'))
        for n in range(1, env.a.rounds + 1):
            for on, bundle in ((True, env.new), (False, env.old)):
                with_caller_errors(env, on)
                m = measured(env, p, f'round {n}', publish(env, p, bundle))
                name = f'round {n} {"on" if on else "off"}'
                gaps = {k_: [(g['start'], g['duration'], g['answers'], g['during']) for g in v['gaps']] for k_, v in m['probes'].items()}
                say(report, name, gaps)
                check(f'{name}: only `start` interrupts', all(g[3] == ['start'] for v in gaps.values() for g in v), reach(p))
    finally:
        cu.finish_install = finish
        (env.work / 'report.json').write_text(json.dumps(report, indent=1, default=str, ensure_ascii=False))
        if not env.a.keep:
            env.cleanup()
    print(f'\n{"FAILED: " + "; ".join(FAILED) if FAILED else "all checks passed"}')
    return 1 if FAILED else 0


def reach(p: Pool) -> dict:
    """Can the bridge reach the applications, and what do the containers look like?"""
    out = {'bridge log': cu.compose(p, 'logs', '--no-log-prefix', '--tail', '4', 'backend-bridge', check=False).stdout.splitlines()[-4:]}
    for host in ('bridged-app', 'bridged-shop'):
        r = cu.exec_in(p, 'backend-bridge', 'sh', '-c', f'getent hosts {host}; wget -q -T 3 -O - http://{host}:8000/x 2>&1; cat /proc/net/arp /proc/net/route')
        out[host] = (r.stdout + r.stderr)[-900:]
    for n in (f'{cu.NAME}-app-a', f'{cu.NAME}-app-b'):
        out[n] = cu.docker('inspect', '-f', '{{.State.Status}} {{.State.StartedAt}} {{json .NetworkSettings.Networks}}', n, check=False).stdout.strip()[:500]
    return out


def start_is_quiet(env: Env, p: Pool) -> bool:
    """A later `start` (someone adds a backend) must not find something left over from step 1 to rebuild."""
    p.install(env.new, 'config')
    p.stop_keeper()
    a = snap(p)
    r = p.install(env.new, 'start', env={'NOTE': 'nothing changed'}, check=False)
    d = snap_diff(a, snap(p))
    k = 'restarted (same container, new start time)'
    d[k] = [s for s in d[k] if s not in ONE_SHOT]
    p.start_keeper(p.units_dir)
    print('   start with nothing changed:', r.returncode, {k: v for k, v in d.items() if v}, flush=True)
    return r.returncode == 0 and not any(d.values())


if __name__ == '__main__':
    sys.exit(main())
