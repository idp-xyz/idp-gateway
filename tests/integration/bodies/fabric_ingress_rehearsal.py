#!/usr/bin/env python3
"""Rehearsal of deploy/install/README.md, "入口池接上 gateway-fabric" (ADR-0039), on this machine: an ingress pool that already serves, two
hand-written backends, is handed to Fabric for one of them, and taken back.

Everything is done with the real install.sh of a bundle; a caller probes both backends every 0.25 s from the first step to the last. Checked from outside:

  * `layout`, `config`, `fabric` change nothing in the running pool; `fabric` refuses a spec that opens no backend and a spec newer than the snapshot
  * gateway-fabric starts from the ExecStart of the generated unit (no egress flags in it)
  * the first Fabric publish adds its route and keeps the hand-written ones, of the backend it takes over and of the other one
  * a route outside what the pool opened is refused (422) and nothing moves
  * `start` on such a pool brings containers up and does not publish: the configuration Fabric published stays
  * a withdrawal removes the route again
  * `fabric-rollback` refuses while gateway-fabric runs; afterwards the pool is on the hand-written snapshot and the state file is set aside
  * no caller of the hand-written routes saw anything but 200

  fabric_ingress_rehearsal.py --bundle <bundle> --work <dir> [--keep]

Docker names start with idp-gateway-up- (the pool is built by capacity_upgrade_rehearsal.py), so it cannot run at the same time as the scripts that use it.
Fabric is stood in by this script: it POSTs route intents over mTLS with a client certificate that `install.sh fabric` signed from its request.
"""
from __future__ import annotations

import argparse, json, re, sys, time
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


def envelope(name: str, path: str, generation: int, methods=('GET',), attempt=1) -> dict:
    intent = {'intent_id': f'gwi-{name}', 'gateway_pool': '', 'traffic_class': 'INGRESS', 'environment': '', 'logical_path': path,
              'allowed_methods': list(methods), 'public_hostname': '', 'backend_service_ref': '', 'backend_key': 'app',
              'api_asset_ref': 'apiasset:rehearsal/fabric', 'authz_profile': 'public-oidc-jwt-v1', 'approval_ref': 'APPROVAL-R-0001',
              'expected_generation': generation, 'transport': 'HTTP', 'policy_bundle_ref': 'policy:ingress-standard-v1'}
    return {'idempotency_key': f'pub-{name}-{attempt:08d}', 'release_ref': f'fabric-release:{name}/{attempt}', 'target_id': TARGET, 'intent': intent}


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
            f.write(f"FABRIC_LISTEN=127.0.0.1:{p.ports['fabric']}\nFABRIC_TARGET_ID={TARGET}\nFABRIC_SERVER_NAME={fp.FABRIC_NAME}\n"
                    f'FABRIC_IDENTITY={fp.FABRIC_IDENTITY}\nFABRIC_CLIENT_DIR={p.client_dir}\nFABRIC_CLIENT_CSR={p.csr}\n')
        steps = {}

        def step(name, *extra):
            r = p.install(bundle, name, *extra, check=False)
            steps[name] = r
            if name == 'layout':
                p.fix_logd_address(env.logd_port)
            return r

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
        check('--authz' not in unit and '--bindings' not in unit, 'the unit has no egress flags')
        check((units / f'{p.pool_name}-keep.service').read_text() == p.unit_text, "the keeper's unit is the one in use")
        check(oct((p.F / 'pool-base.json').stat().st_mode & 0o777) == '0o600', 'pool-base.json (it holds the OTLP token) is for the pool account only')

        print('-- Fabric publishes', flush=True)
        p.start_fabric_proc(units)
        base = json.loads((p.F / 'pool-base.json').read_text())
        common = {'gateway_pool': base['pool']['name'], 'environment': base['pool']['environment'], 'public_hostname': app['hostname'],
                  'backend_service_ref': app['backend_service_ref']}

        def post(name, path, methods=('GET',), attempt=1):
            body = envelope(name, path, p.state().get('generation', 0), methods, attempt)
            body['intent'].update(common)
            return p.fabric_request('POST', '/v1/route-intents', json.dumps(body).encode())

        def settle(name, want, seconds=60):
            end, view = time.time() + seconds, {}
            while time.time() < end:
                _st, view = p.fabric_request('GET', f'/v1/route-intents/gwi-{name}/status')
                if view.get('state') == want:
                    break
                time.sleep(0.2)
            return view

        check(get('/app/v2/things') == 404, 'the new path is 404 before')
        st, body = post('things', '/v2/things')
        check(st == 202 and settle('things', 'ACTIVE').get('state') == 'ACTIVE', 'the first publish is ACTIVE', f'{st} {body}')
        check(get('/app/v2/things') == 200, 'the new path is served')
        check(get('/app/v1/items') == 200 and get('/shop/v1/items', 'shop') == 200, 'the hand-written routes of both backends still are')
        published = config()
        check(published != hand and len(re.findall(rb'^- name: ', published, re.M)) == len(re.findall(rb'^- name: ', hand, re.M)) + 1, 'one route more in the configuration')
        st, body = post('admin', '/admin/users')
        check(st == 422 and config() == published, 'a path the pool did not open is refused and nothing moves', f'{st} {body}')

        print('-- the operator runs start on it', flush=True)
        r = step('start')
        check(r.returncode == 0 and '不发布' in r.stdout, 'start says it does not publish', (r.stdout + r.stderr)[-600:])
        check(config() == published and get('/app/v2/things') == 200, "Fabric's configuration stays")

        print('-- Fabric withdraws it', flush=True)
        st, body = p.fabric_request('POST', '/v1/route-intents/gwi-things/withdrawal', json.dumps(
            {'idempotency_key': 'wd-things-00000001', 'release_ref': 'fabric-release:withdraw/1', 'target_id': TARGET, 'approval_ref': 'APPROVAL-R-0002',
             'expected_generation': p.state()['generation']}).encode())
        check(st == 202 and settle('things', 'REVOKED').get('state') == 'REVOKED' and get('/app/v2/things') == 404, 'withdrawn: 404 again', f'{st} {body}')

        print('-- the operator takes it back', flush=True)
        st, body = post('things', '/v2/things', attempt=2)
        check(st == 202 and settle('things', 'ACTIVE').get('state') == 'ACTIVE' and get('/app/v2/things') == 200, 'published once more', f'{st} {body}')
        r = step('fabric-rollback')
        check(r.returncode == 3 and '还在跑' in r.stderr and get('/app/v2/things') == 200, 'fabric-rollback refuses while gateway-fabric runs', r.stderr[-300:])
        p.stop_fabric_proc()
        r = step('fabric-rollback')
        check(r.returncode == 0, 'fabric-rollback', (r.stdout + r.stderr)[-600:])
        check(config() == hand, 'the configuration is the hand-written one, byte for byte')
        check(get('/app/v2/things') == 404 and get('/app/v1/items') == 200, "Fabric's route is gone, the hand-written one is not")
        check(not (p.F / 'state/state.json').exists() and len(list((p.F / 'state').glob('state.json.rolled-back-*'))) == 1, 'the state file is set aside, not deleted')
        r = step('start')
        check(r.returncode == 0 and '不发布' not in r.stdout, 'start publishes again', (r.stdout + r.stderr)[-600:])

        time.sleep(1)
        for pr in probers:
            pr.stop.set()
        for pr in probers:
            report = probe_report(pr, t0)
            bad = [x for x in pr.results if x[1] != 200]
            check(len(pr.results) > 50 and not bad, f'{pr.name_}: {len(pr.results)} requests, all 200', json.dumps(report, default=str)[:600])
    finally:
        if not a.keep:
            env.cleanup()
    print('all ok' if not problems else f'{len(problems)} problem(s): ' + '; '.join(problems))
    return 1 if problems else 0


if __name__ == '__main__':
    sys.exit(main())
