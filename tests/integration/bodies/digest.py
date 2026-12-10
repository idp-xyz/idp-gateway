"""The digest the publisher compares must not depend on the load (ADR-0033 work package 4, found on the host 2026-12-10).

The ingress pool's OTLP configuration has `accessLog.remove: [http.path, url.query]`. agentgateway 1.7.0 holds that list as a set and
lists it in /config_dump in an order that changes from one load to the next (measured: 8 of 12 loads one way, 4 the other). The publisher's
digest was computed over the dump as it came, so the scratch load that computes the expected digest and the pool's gateway that is
observed could differ: the publish failed with "the gateway reports digest X, expected Y", twice on the host (the SF pool's remove list
has one entry and was immune).

This loads the host's ingress spec (testdata/host-ingress-spec.json, with the OTLP block) N times in the locked gateway and counts the
distinct digests `PublishedDigest` gives. It must be exactly one. Before the fix it was two or more.
"""
from __future__ import annotations

import collections, json, subprocess, time, http.client
from pathlib import Path

import yaml

import rig
from rig import ROOT, free_port

SPEC = Path(__file__).resolve().parent / 'testdata/host-ingress-spec.json'


def run_all(bins, work: Path, loads=14) -> list[str]:
    d = work / 'digest'
    d.mkdir()
    spec = json.loads(SPEC.read_text())
    spec['pool']['bodies_otlp'] = {'host': '172.17.0.1:4318', 'path': '/otlp/ingress/0123456789abcdefTOKEN'}
    (d / 'spec.json').write_text(json.dumps(spec))
    r = subprocess.run([str(bins['gateway-control']), 'compile', '--spec', str(d / 'spec.json'), '--output-gateway', str(d / 'g.yaml'), '--output-policy', str(d / 'p.json'),
                        '--agentgateway', str(rig.pinned_gateway()), '--lock-file', str(rig.LOCK)], capture_output=True, text=True)
    if '"native_validated":true' not in r.stdout:
        return [f'digest: compile failed {r.stdout} {r.stderr}']
    cfg = yaml.safe_load((d / 'g.yaml').read_text())
    keys = rig.Keys(d)
    admin = free_port()
    cfg['config'].update(adminAddr=f'127.0.0.1:{admin}', statsAddr=f'127.0.0.1:{free_port()}', readinessAddr=f'127.0.0.1:{free_port()}')
    cfg['frontendPolicies'].pop('networkAuthorization')
    cfg['gateways'].pop('read-back')
    cfg['routes'] = [x for x in cfg['routes'] if x['name'] != 'read-back']
    gateway = next(iter(cfg['gateways'].values()))
    gateway['port'] = free_port()
    for route in cfg['routes']:
        jwt = (route['policies'] or {}).get('jwtAuth')
        if jwt and 'jwks' in jwt:
            jwt['jwks']['file'] = str(keys.jwks)
        ext = (route['policies'] or {}).get('extAuthz')
        if ext:
            ext['host'] = '127.0.0.1:9'
            ext['policies'].pop('backendTLS', None)
        for b in route['backends']:
            b['policies'].pop('backendTLS', None)
    (d / 'gateway.yaml').write_text(yaml.safe_dump(cfg, sort_keys=False))
    digests, orders = collections.Counter(), collections.Counter()
    for _ in range(loads):
        p = subprocess.Popen([str(rig.pinned_gateway()), '-f', str(d / 'gateway.yaml')], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            rig.wait_port(admin, 15)
            time.sleep(0.4)
            c = http.client.HTTPConnection('127.0.0.1', admin)
            c.request('GET', '/config_dump')
            dump = c.getresponse().read()
        finally:
            p.terminate()
            p.wait()
        orders[json.dumps(json.loads(dump)['policies'][0]['policy']['frontend']['accessLog']['remove'])] += 1
        out = subprocess.run([str(bins['digestcli'])], input=dump, capture_output=True)
        digests[out.stdout.decode().strip() or out.stderr.decode()] += 1
        time.sleep(0.3)
    print(f'digest: {loads} loads of the host ingress OTLP config: remove-list orders {dict(orders)}, distinct digests {len(digests)}')
    return [] if len(digests) == 1 else [f'digest: {len(digests)} different digests for one configuration ({dict(digests)}; remove-list orders {dict(orders)})']
