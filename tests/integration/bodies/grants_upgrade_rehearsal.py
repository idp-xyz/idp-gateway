#!/usr/bin/env python3
"""Rehearsal of bringing the host's ingress pool to the bundle with interface permissions (ADR-0045), on this machine.

What a pool uses and what differs: gateway-limiter (and its argument --grants, so its container must be made anew), gateway-control, gateway-fabric,
and ingress-errors.js (front reads it when it starts). `start` is not used: on the host it is avoided, and here nothing is to be published. The way:

  stop the keeper; `layout` (makes an empty limiter/grants.json); `config`; up -d --force-recreate gateway-limiter; `egress forget`, and a restart of the
  gateway only if the limiter's address changed; restart front; start the keeper.

It measures what a caller probing every 0.25 s sees, checks that nobody is restricted afterwards, that an entry restricts and lifts, that blocks and limits are
kept, that the way back works and lifts every restriction, and that `start` refuses when layout was skipped.

  grants_upgrade_rehearsal.py --old <bundle, c981d13 or 3e25008> --new <bundle> --work <dir> [--rounds N] [--keep]

The pool is the one of caller_errors_upgrade_rehearsal.py with caller_errors "JSON" from the start, as on the host. Exits 1 when a check fails.
"""
from __future__ import annotations

import argparse, json, sys, time
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import capacity_upgrade_rehearsal as cu  # noqa: E402
import caller_errors_upgrade_rehearsal as ce  # noqa: E402
from capacity_upgrade_rehearsal import Env, Phase, Pool, say, snap  # noqa: E402

cu.NAME = 'idp-gateway-gr'
cu.APP_NET = f'{cu.NAME}-app'
check, FAILED = ce.check, ce.FAILED
LIMITER = 'gateway-limiter.idp.test'


def admin(env: Env, p: Pool, method: str, path: str, body=None):
    return cu.ops_call(env, p, p.ports['limiter_admin'], LIMITER, method, path, body)


def swap(env: Env, p: Pool, bundle: Path):
    def steps(ph: Phase):
        ph.step('stop keeper', p.stop_keeper)
        ph.step('layout', lambda: ce.layout(env, p, bundle))
        ph.step('config', lambda: p.install(bundle, 'config') and None)
        ph.step('recreate limiter', lambda: cu.compose(p, 'up', '-d', '--no-deps', '--force-recreate', 'gateway-limiter') and None)
        moved = ph.steps[-1]['containers']['address changed']
        ph.step('egress forget', lambda: cu.forget(p))
        if moved:
            ph.step('restart gateway (the limiter has another address)', lambda: cu.compose(p, 'restart', 'agentgateway') and None)
        ph.step('restart front', lambda: cu.compose(p, 'restart', 'front') and None)
        ph.step('start keeper', lambda: p.start_keeper(p.units_dir))
    return steps


def gaps(m: dict) -> dict:
    return {k: [(g['duration'], g['answers'], g['during']) for g in v['gaps']] for k, v in m['probes'].items()}


def bounded(m: dict, worst: float) -> bool:
    return all(g['duration'] <= worst for v in m['probes'].values() for g in v['gaps'])


def grant(env: Env, p: Pool, what: str, **more):
    st, view = admin(env, p, 'GET', '/v1/ops/grants')
    if st != 200:
        return st, view
    return admin(env, p, 'POST', f'/v1/ops/grants/{what}', {'kind': 'subject', 'value': 'rehearsal-caller', 'backend': 'app', 'expected_version': view['version'],
                                                             'reason': 'upgrade rehearsal', 'by': 'rehearsal', **more})


def limiter_file(p: Pool) -> str:
    return cu.running_digest(p, 'gateway-limiter')


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--old', required=True, type=Path)
    ap.add_argument('--new', required=True, type=Path)
    ap.add_argument('--work', required=True, type=Path)
    ap.add_argument('--rounds', type=int, default=2)
    ap.add_argument('--keep', action='store_true')
    env = Env(ap.parse_args())
    report = env.report

    finish, two = cu.finish_install, cu.spec_two_backends

    def finish_with_ops(env_, p, bundle, extra=None):
        with open(p.site, 'a') as f:
            f.write(f"KEEPER_OPS_PORT={p.ports['ops']}\nKEEPER_OPS_ROLLBACK=1\n")
        finish(env_, p, bundle, extra)

    def spec_as_on_the_host():
        spec = two()
        spec['pool']['caller_errors'] = 'JSON'
        return spec
    cu.finish_install, cu.spec_two_backends = finish_with_ops, spec_as_on_the_host
    try:
        env.p = p = cu.build_ingress(env)
        p.units_dir = env.work / f'units-old-{p.name}'
        differs = {b for b in ('gateway-limiter', 'gateway-authz', 'provider-signer', 'gateway-control', 'gateway-fabric')
                   if cu.sha_file(env.old / 'bin' / b) != cu.sha_file(env.new / 'bin' / b)}
        say(report, 'programs that differ', sorted(differs))
        check('gateway-authz and provider-signer are the same files (the egress pools need nothing)', not differs & {'gateway-authz', 'provider-signer'}, differs)
        say(report, 'smoke before', smoke0 := cu.smoke(env, p, 'ingress'))
        say(report, 'put in', cu.put_state(env, p, 'ingress'))
        state0, r0, files0 = cu.read_state(env, p, 'ingress'), ce.routes(env, p), ce.digests(p)
        units0 = ce.units(env, p, env.old, 'check-old')
        check('before: the limiter has no table of permissions', admin(env, p, 'GET', '/v1/ops/grants')[0] == 404, admin(env, p, 'GET', '/v1/ops/grants'))

        # ------------------------------------------------------------------------------------------ there
        m = ce.measured(env, p, 'there', swap(env, p, env.new))
        say(report, 'there', m)
        say(report, 'gaps, there', gaps(m))
        say(report, 'files the containers read that changed', files := ce.changed(files0, ce.digests(p)))
        check('only the limiter\'s compose files, the table and the error script changed', set(files) <= {
            'limiter/grants.json', 'deploy/compose/gateway-limiter.yml', 'deploy/compose/gateway-limiter-ops.yml', 'deploy/compose/ingress-errors.js', 'deploy/compose/.env'}, files)
        whole = m['containers, whole step']
        check('only the limiter was made anew, only front (and the one-shot jobs) restarted', whole.get('recreated') == ['gateway-limiter']
              and set(whole.get('restarted (same container, new start time)', [])) <= {'front', 'agentgateway', *ce.ONE_SHOT}, whole)
        check('no gap is longer than 3 s', bounded(m, 3), gaps(m))
        check('the units are the same with both bundles', units0 == ce.units(env, p, env.new, 'check-new'))
        check('the limiter runs the new program', limiter_file(p) == cu.sha_file(env.new / 'bin/gateway-limiter')[:16], limiter_file(p))
        table = p.root / 'limiter/grants.json'
        check('grants.json is there, empty, 0600', json.loads(table.read_text()) == {'version': '0', 'entries': []} and table.stat().st_mode & 0o777 == 0o600)
        check('blocks and limits are kept', all(cu.read_state(env, p, 'ingress')[k] == state0[k] for k in ('blocks', 'limits version', 'request of the blocked caller')), state0)
        say(report, 'smoke after', smoke1 := cu.smoke(env, p, 'ingress'))
        check('nobody is restricted: the callers get what they got before', {k: v for k, v in smoke0.items() if not k.startswith('60')} == {k: v for k, v in smoke1.items() if not k.startswith('60')})
        r1 = ce.routes(env, p)
        check('the keeper gives the same routes, now with their ids', r1.get('status') == 200 and r1.get('routes') == r0.get('routes') and r1.get('release') == r0.get('release'), (r0, r1))
        st, body = cu.ops_call(env, p, p.ports['ops'], 'keeper-ops.idp.test', 'GET', f'/v1/ops/releases/{r1["release"]}/routes')
        ids = {x['route_id'] for x in body['routes'] if x.get('app') == 'app' and x.get('route_id')} if st == 200 else set()
        check('the routes of app carry a route id', len(ids) >= 1, body)

        # ------------------------------------------------------------------------------------------ the permissions work
        route = sorted(ids)[0]
        done = grant(env, p, 'set', routes={})
        refused = ce.answers(p)['passed']
        say(report, 'refused', refused)
        check('an entry with nothing in it: 403 with the code route_not_allowed and an id, from the next request', done[0] == 200 and refused['status'] == 403
              and refused['code'] == 'route_not_allowed' and refused['same id in the body'], (done, refused))
        check('another caller is served', cu.http_call(p.ports['callers'], 'GET', '/app/v1/items', {'Authorization': 'Bearer ' + env.keys.token(
            subject='somebody-else', tenant='tenant-r', iss=cu.ISSUER, aud='aud-app')})[0] == 200)
        done = grant(env, p, 'set', routes={route: ['GET']})
        check('with GET of that route the caller is served again', done[0] == 200 and ce.answers(p)['passed']['status'] == 200, (done, ce.answers(p)['passed']))
        grant(env, p, 'set', routes={})
        cu.compose(p, 'restart', 'gateway-limiter')
        time.sleep(3)
        check('a restart of the limiter keeps the entry', ce.answers(p)['passed']['status'] == 403, ce.answers(p)['passed'])

        # ------------------------------------------------------------------------------------------ and back, with an entry in place
        kept = table.read_text()
        b = ce.measured(env, p, 'back', swap(env, p, env.old))
        say(report, 'gaps, back', gaps({**b, 'probes': {'shop': b['probes']['shop']}}))
        check('back: no gap of the caller nobody restricted is longer than 3 s', bounded({'probes': {'shop': b['probes']['shop']}}, 3), b['probes'])
        check('back: the old limiter runs, and the restriction is gone (as the guide says)', limiter_file(p) == cu.sha_file(env.old / 'bin/gateway-limiter')[:16]
              and ce.answers(p)['passed']['status'] == 200, ce.answers(p)['passed'])
        check('back: grants.json is left as it was', table.read_text() == kept)
        check('back: blocks are kept', cu.read_state(env, p, 'ingress')['blocks'] == state0['blocks'])

        # ------------------------------------------------------------------------------------------ layout forgotten
        table.rename(table.with_suffix('.away'))
        a = snap(p)
        r = p.install(env.new, 'start', env={'NOTE': 'layout forgotten'}, check=False)
        table.with_suffix('.away').rename(table)
        check('`start` of the new bundle without grants.json refuses before it touches a container', r.returncode == 2 and 'grants.json' in r.stderr and snap(p) == a, (r.returncode, r.stderr[-300:]))

        for n in range(1, env.a.rounds + 1):
            m = ce.measured(env, p, f'round {n} there', swap(env, p, env.new))
            if n == 1:
                check('there again: the entry is back in force', ce.answers(p)['passed']['status'] == 403, ce.answers(p)['passed'])
                grant(env, p, 'remove')
            check(f'round {n}: there, no gap over 3 s', bounded({'probes': {'shop': m['probes']['shop']}}, 3), gaps(m))
            say(report, f'round {n} there', gaps({'probes': {'shop': m['probes']['shop']}}))
            m = ce.measured(env, p, f'round {n} back', swap(env, p, env.old))
            check(f'round {n}: back, no gap over 3 s', bounded(m, 3), gaps(m))
            say(report, f'round {n} back', gaps(m))
    finally:
        cu.finish_install, cu.spec_two_backends = finish, two
        (env.work / 'report.json').write_text(json.dumps(report, indent=1, default=str, ensure_ascii=False))
        if not env.a.keep:
            env.cleanup()
    print(f'\n{"FAILED: " + "; ".join(FAILED) if FAILED else "all checks passed"}')
    return 1 if FAILED else 0


if __name__ == '__main__':
    sys.exit(main())
