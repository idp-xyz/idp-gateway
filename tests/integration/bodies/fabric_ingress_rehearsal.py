#!/usr/bin/env python3
"""Rehearsal of deploy/install/README.md, "入口池接上 gateway-fabric" (ADR-0039), on this machine: an ingress pool that already serves, two
hand-written backends, is handed to Fabric for one of them, and taken back.

Everything is done with the real install.sh of a bundle; a caller probes both backends every 0.25 s from the first step to the last. Checked from outside:

  * `layout`, `config`, `fabric` change nothing in the running pool; `fabric` refuses a spec that opens no backend and a spec newer than the snapshot;
    FABRIC_TARGET_ID in an ingress site.env is refused; `fabric` writes ingress-target.json, what the owner pastes into Fabric
  * gateway-fabric starts from the ExecStart of the generated unit (no egress flags and no --target-id in it)
  * a first set that would close a hand-written method is refused until it is acknowledged; acknowledged, it replaces the backend's routes and
    leaves the other backend's
  * a path outside what the pool opened is refused (422) and nothing moves
  * `start` on such a pool brings containers up and does not publish: the configuration Fabric published stays
  * after the scope is narrowed in the spec, `fabric` names the published routes outside it
  * a second set drops a route; the first set again; the empty set takes the application off
  * `fabric-rollback` refuses while gateway-fabric runs; afterwards the pool is on the hand-written snapshot and the state file is set aside
  * the other backend's hand-written route, probed every 0.25 s, never saw anything but 200; the handed-over backend's saw 404 only while the set was empty

  fabric_ingress_rehearsal.py --bundle <bundle> --work <dir> [--keep]

Docker names start with idp-gateway-up- (the pool is built by capacity_upgrade_rehearsal.py), so it cannot run at the same time as the scripts that use it.
Fabric is stood in by this script: it POSTs route sets over mTLS with a client certificate that `install.sh fabric` signed from its request.
"""
from __future__ import annotations

import argparse, json, sys, time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import capacity_upgrade_rehearsal as cur  # noqa: E402
import fabric_pool as fp  # noqa: E402
import rig  # noqa: E402
import upgrade_rehearsal as ur  # noqa: E402
from capacity_upgrade_rehearsal import Env, probe_report  # noqa: E402

TARGET = 'fabric-target:rehearsal-ingress'
SCOPE = {'path_prefixes': ['/v1', '/v2'], 'methods': ['GET', 'POST']}


class IngressPool(fp.FabricPool):
    """The pool capacity_upgrade_rehearsal.py built, with what fabric_pool.py needs to start gateway-fabric and to speak to it."""

    @classmethod
    def adopt(cls, p: ur.Pool) -> 'IngressPool':
        p.__class__ = cls
        p.ports['fabric'] = rig.free_port()
        p.client_dir, p.csr, p.client_key = p.work / 'fabric-client', p.work / 'fabric-client.csr', p.work / 'fabric-client.key'
        p.F, p.fabric = p.root / 'fabric', None
        return p


def entry(path: str, *methods: str) -> dict:
    return {'path': path, 'methods': list(methods or ('GET',))}


FIRST = [entry('/v1/items'), entry('/v2/things')]
SECOND = [entry('/v1/items'), entry('/v2/others/{otherId}')]
ACK = ['POST /v1/items']


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument('--bundle', required=True, type=Path)
    ap.add_argument('--work', required=True, type=Path)
    ap.add_argument('--keep', action='store_true')
    a = ap.parse_args()
    a.old = a.new = a.bundle
    env, problems = Env(a), []

    def check(ok, what, detail=''):
        print(('  ok   ' if ok else '  FAIL ') + what + (f': {detail}' if detail and not ok else ''), flush=True)
        if not ok:
            problems.append(what)

    try:
        p = env.p = IngressPool.adopt(cur.build_ingress(env))
        bundle, spec_file = env.old, env.work / 'ingress-spec.json'
        # The builder starts the keeper from this unit's text; `fabric` makes the units again, and they must say the same.
        config = lambda: (p.root / 'pool/config/config.yaml').read_bytes()  # noqa: E731
        hand = config()
        bearer = lambda key: {'Authorization': 'Bearer ' + p.tokens[key]}  # noqa: E731
        get = lambda path, key='app': cur.http_call(p.ports['callers'], 'GET', path, bearer(key))[0]  # noqa: E731
        probers = cur.make_probers(env, p, 'ingress')
        t0 = time.time()

        print('-- handing the backend `app` to Fabric', flush=True)
        p.make_fabric_client()
        with open(p.site, 'a') as f:
            f.write(f"FABRIC_LISTEN=127.0.0.1:{p.ports['fabric']}\nFABRIC_SERVER_NAME={fp.FABRIC_NAME}\n"
                    f'FABRIC_IDENTITY={fp.FABRIC_IDENTITY}\nFABRIC_CLIENT_DIR={p.client_dir}\nFABRIC_CLIENT_CSR={p.csr}\n')
        steps = {}

        def step(name, *extra):
            r = p.install(bundle, name, *extra, check=False)
            steps[name] = r
            if name == 'layout':
                p.fix_logd_address(env.logd_port)
            return r

        site = p.site.read_text()
        p.site.write_text(site + f'FABRIC_TARGET_ID={TARGET}\n')
        r = step('layout')
        check(r.returncode == 2 and '入口池不写 FABRIC_TARGET_ID' in r.stderr, 'FABRIC_TARGET_ID in an ingress site.env is refused', r.stderr[-300:])
        p.site.write_text(site)
        check(step('layout').returncode == 0 and step('config').returncode == 0, 'layout and config with FABRIC_* in site.env', steps['layout'].stderr[-300:])
        r = step('fabric')
        check(r.returncode != 0 and '没有一个后端写了 fabric' in r.stderr, 'fabric refuses a spec that opens no backend', r.stderr[-300:])
        spec = json.loads(spec_file.read_text())
        app = next(b for b in spec['backends'] if b['key'] == 'app')
        app['fabric'] = SCOPE
        # A spec that would compile to something else than the snapshot in use (another timeout), laid out but not yet compiled.
        timeout, app['route_timeout'] = app['route_timeout'], '6s'
        spec_file.write_text(json.dumps(spec, indent=1))
        check(step('layout').returncode == 0, 'layout with another timeout', steps['layout'].stderr[-300:])
        r = step('fabric')
        check(r.returncode != 0 and '先跑 config' in r.stderr, 'fabric refuses a spec the snapshot was not compiled from', r.stderr[-300:])
        app['route_timeout'] = timeout
        spec_file.write_text(json.dumps(spec, indent=1))
        check(step('layout').returncode == 0 and step('config').returncode == 0, 'layout and config with the backend opened')
        r = step('fabric')
        check(r.returncode == 0, 'fabric', r.stderr[-600:])
        check(config() == hand, 'the running configuration has not moved')
        units = p.F / 'units'
        unit = (units / f'{p.pool_name}-fabric.service').read_text()
        check('--authz' not in unit and '--bindings' not in unit and '--target-id' not in unit, 'the unit has no egress flags')
        excerpt = json.loads((p.F / 'ingress-target.json').read_text())
        check([b['backend_key'] for b in excerpt['backends']] == ['app'] and excerpt['format'] == 'idp-ingress-target/v1'
              and excerpt['backends'][0]['handwritten_routes'] == [{'path': '/v1/items', 'methods': ['GET', 'POST']}]
              and '贴进 Fabric' in steps['fabric'].stdout, 'ingress-target.json lists the opened backend and its hand-written routes', json.dumps(excerpt))
        check((units / f'{p.pool_name}-keep.service').read_text() == p.unit_text, "the keeper's unit is the one in use")
        check(oct((p.F / 'pool-base.json').stat().st_mode & 0o777) == '0o600', 'pool-base.json (it holds the OTLP token) is for the pool account only')

        print('-- Fabric publishes', flush=True)
        p.start_fabric_proc(units)
        base = json.loads((p.F / 'pool-base.json').read_text())
        common = {'gateway_pool': base['pool']['name'], 'environment': base['pool']['environment'], 'public_hostname': app['hostname'],
                  'backend_service_ref': app['backend_service_ref']}

        def post(n, routes, ack=()):
            route_set = {**common, 'api_asset_ref': 'apiasset:rehearsal/fabric', 'approval_ref': 'APPROVAL-R-0001',
                         'expected_generation': p.state().get('generation', 0), 'routes': routes}
            if ack:
                route_set['acknowledged_closures'] = list(ack)
            body = {'idempotency_key': f'fabric-op:rehearsal:{n:04d}', 'release_ref': f'fabric-release:rehearsal/{n}', 'target_id': TARGET,
                    'route_set': route_set}
            return p.fabric_request('POST', '/v1/route-sets/app', json.dumps(body).encode())

        def settle(n, want, seconds=90):
            end, view = time.time() + seconds, {}
            while time.time() < end:
                _st, view = p.fabric_request('GET', '/v1/route-sets/app/status')
                latest = view.get('latest') or {}
                if latest.get('idempotency_key') == f'fabric-op:rehearsal:{n:04d}' and latest.get('state') == want:
                    break
                time.sleep(0.2)
            return view

        def publish(n, routes, what, want='ACTIVE', ack=()):
            began = time.time()
            st, body = post(n, routes, ack)
            view = settle(n, want)
            check(st == 202 and (view.get('latest') or {}).get('state') == want, what, f'{st} {body} {view}')
            print(f'       {time.time() - began:.2f} s from POST to {want}', flush=True)
            return view

        things, post_items = (lambda: get('/app/v2/things')), lambda: cur.http_call(
            p.ports['callers'], 'POST', '/app/v1/items', {**bearer('app'), 'Content-Type': 'application/json'}, b'{}')[0]
        check(things() == 404 and post_items() == 200, 'before: the new path is 404, the hand-written POST serves')
        _st, view = p.fabric_request('GET', '/v1/route-sets/app/status')
        check(view.get('serving', {}).get('source') == 'HANDWRITTEN' and view.get('latest') is None, 'status: HANDWRITTEN', json.dumps(view))
        st, body = post(1, FIRST)
        check(st == 422 and body.get('problems') == [{'reason': 'handwritten_route_would_close', 'path': '/v1/items', 'method': 'POST'}]
              and config() == hand, 'the unacknowledged take-over is refused and nothing moves', f'{st} {body}')
        view = publish(1, FIRST, 'acknowledged, the first set is ACTIVE', ack=ACK)
        check(view['serving']['source'] == 'FABRIC' and view['serving']['route_count'] == 2, 'status: FABRIC, two routes', json.dumps(view))
        check(things() == 200 and post_items() == 404, 'the new path is served, the acknowledged POST is closed')
        check(get('/app/v1/items') == 200 and get('/shop/v1/items', 'shop') == 200, 'the kept route and the other backend serve')
        published = config()
        st, body = post(2, [*FIRST, entry('/admin/users')])
        check(st == 422 and body.get('reason') == 'path_not_opened' and config() == published, 'a path the pool did not open is refused and nothing moves', f'{st} {body}')

        print('-- the operator runs start on it', flush=True)
        r = step('start')
        check(r.returncode == 0 and '不发布' in r.stdout, 'start says it does not publish', (r.stdout + r.stderr)[-600:])
        check(config() == published and things() == 200, "Fabric's configuration stays")

        print('-- the operator narrows what the backend opens, then changes their mind', flush=True)
        app['fabric'] = {**SCOPE, 'path_prefixes': ['/v1']}
        spec_file.write_text(json.dumps(spec, indent=1))
        check(step('layout').returncode == 0 and step('config').returncode == 0, 'layout and config with a narrower scope', steps['layout'].stderr[-300:])
        r = step('fabric')
        check(r.returncode == 0 and '不在现在开放的范围里' in r.stdout and '  - app：GET /v2/things\n' in r.stdout, 'fabric names the published route that would close',
              (r.stdout + r.stderr)[-600:])
        app['fabric'] = SCOPE
        spec_file.write_text(json.dumps(spec, indent=1))
        check(step('layout').returncode == 0 and step('config').returncode == 0, 'layout and config with the scope as it was')
        r = step('fabric')
        check(r.returncode == 0 and '不在现在开放的范围里' not in r.stdout, 'fabric names none', (r.stdout + r.stderr)[-600:])
        check(config() == published and things() == 200, 'nothing in the running pool moved')

        print('-- Fabric drops a route, goes back, takes the application off', flush=True)
        publish(3, SECOND, 'the second set is ACTIVE')
        check(things() == 404 and get('/app/v2/others/7') == 200, 'the dropped route is 404, the added one serves')
        publish(4, FIRST, 'the first set again is ACTIVE')
        check(things() == 200 and get('/app/v2/others/7') == 404, 'as after the first publication')
        empty_from = time.time()
        view = publish(5, [], 'the empty set is REVOKED', want='REVOKED')
        check(view['serving']['source'] == 'NONE' and things() == 404 and get('/app/v1/items') == 404 and get('/shop/v1/items', 'shop') == 200,
              'the application is off the ingress, the other backend is not', json.dumps(view))
        publish(6, FIRST, 'and back')
        empty_until = time.time()
        check(things() == 200 and get('/app/v1/items') == 200, 'it serves again')

        print('-- the operator takes it back', flush=True)
        r = step('fabric-rollback')
        check(r.returncode == 3 and '还在跑' in r.stderr and things() == 200, 'fabric-rollback refuses while gateway-fabric runs', r.stderr[-300:])
        p.stop_fabric_proc()
        r = step('fabric-rollback')
        check(r.returncode == 0, 'fabric-rollback', (r.stdout + r.stderr)[-600:])
        check(config() == hand, 'the configuration is the hand-written one, byte for byte')
        check(things() == 404 and get('/app/v1/items') == 200 and post_items() == 200, "Fabric's routes are gone, the hand-written one is back")
        check(not (p.F / 'state/state.json').exists() and len(list((p.F / 'state').glob('state.json.rolled-back-*'))) == 1, 'the state file is set aside, not deleted')
        r = step('start')
        check(r.returncode == 0 and '不发布' not in r.stdout, 'start publishes again', (r.stdout + r.stderr)[-600:])

        time.sleep(1)
        for pr in probers:
            pr.stop.set()
        for pr in probers:
            report = probe_report(pr, t0)
            bad = [x for x in pr.results if x[1] != 200]
            if pr.name_ == 'app':  # its route is gone while the set is empty
                bad = [x for x in bad if not (x[1] == 404 and empty_from <= x[0] <= empty_until)]
            check(len(pr.results) > 50 and not bad, f'{pr.name_}: {len(pr.results)} requests, ' + ('all 200' if pr.name_ == 'shop' else '200 except while the set was empty'),
                  json.dumps(report, default=str)[:600])
    finally:
        if not a.keep:
            env.cleanup()
    print('all ok' if not problems else f'{len(problems)} problem(s): ' + '; '.join(problems))
    return 1 if problems else 0


if __name__ == '__main__':
    sys.exit(main())
