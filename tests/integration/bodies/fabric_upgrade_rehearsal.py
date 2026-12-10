#!/usr/bin/env python3
"""The Fabric half of the host upgrade rehearsal (README "从 8d9bd01 的包升级到这一版", the WanbExpress pool published by gateway-fabric).

Uses the repo's Fabric rig (tests/integration/fabric/run.py) as a module: the locked agentgateway as a local process, the real gateway-authz, the
real gateway-fabric and gateway-control, a WanbExpress stand-in; Fabric is played by this script posting route intents. What it shows, with the
binaries of an OLD bundle (8d9bd01) first and a NEW one after a restart of gateway-fabric on the same state directory:
  1. two intents published and ACTIVE with the old binaries: the live configuration has none of the ADR-0033 fields;
  2. gateway-fabric restarted with the new binary: nothing is republished (same configuration bytes, same state, same history, same gateway process);
  3. the next intent (Fabric's next publish) is compiled by the new binary: the live configuration now has the fields for EVERY route, and a request through
     the gateway logs them. Until that intent the pool logs without them.
Ports 27721-27735 (the rig's), docker only for the rig's staging container: run it as `flock <lock> python3 fabric_upgrade_rehearsal.py --old B1 --new B2`.
Not exercised: the host's units, install.sh fabric (it only prepares), Fabric itself.
"""
import argparse, importlib.util, json, shutil, sys, time
from pathlib import Path

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('fabric_rig', HERE.parent / 'fabric/run.py')
fr = importlib.util.module_from_spec(spec)
sys.modules['fabric_rig'] = fr
spec.loader.exec_module(fr)


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument('--old', required=True, type=Path)
    ap.add_argument('--new', required=True, type=Path)
    args = ap.parse_args()
    out = {}
    names = {'./cmd/gateway-control': 'gateway-control', './cmd/gateway-authz': 'gateway-authz', './cmd/gateway-fabric': 'gateway-fabric'}
    fr.build = lambda pkg, dest: shutil.copy2(args.old.resolve() / 'bin' / names[pkg], dest)   # the host's binaries as they are today
    try:
        fr.prepare()
        out['initial config has ADR-0033 fields'] = b'req_id' in fr.config_bytes()
        fr.boot(fr.WORK / 'policy.json', fr.WORK / 'policy.json', fr.WORK / 'bindings.json')
        spec_doc = json.loads((fr.WORK / 'pool-base.json').read_text())
        parcels = fr.route_named(spec_doc, 'parcels.create', 'POST')
        whoami = fr.route_named(spec_doc, 'whoami.get', 'GET')
        for route, gen, key, rel in ((parcels, 0, 'fabric-parcels-create-0001', 'fabric-release:parcels/0001'), (whoami, 1, 'fabric-whoami-0001', 'fabric-release:whoami/0001')):
            status, accepted, _ = fr.post_json(fr.envelope(route, gen, key, rel))
            got, view = fr.wait_state(route['intent_id'])
            assert status == 202 and view.get('state') == 'ACTIVE', (status, accepted, view, fr.tail(fr.WORK / 'fabric.log'))
        fr.gateway_call('POST', '/providers/wanbexpress/v1/parcels', b'{"ReferenceId":"before-restart"}')
        gw_pid = fr.gateway_pid()
        before = {'config sha': fr.config_sha(), 'has fields': b'req_id' in fr.config_bytes(), 'generation': fr.load_state().get('generation'),
                  'records': len(fr.load_state().get('records', [])), 'history lines': sum(len(p.read_text().splitlines()) for p in (fr.WORK / 'history').rglob('releases.log'))}
        out['1. published with the old binaries'] = before
        # restart gateway-fabric on the new binary, same state directory
        for proc, handle, log in list(fr.PROCS):
            if str(fr.WORK / 'gateway-fabric') in ' '.join(proc.args):
                fr.stop_proc(proc)
        shutil.copy2(args.new.resolve() / 'bin/gateway-fabric', fr.WORK / 'gateway-fabric')
        t = time.time()
        fr.restart_fabric()
        time.sleep(8)
        out['2. restarted on the new binary, 8 s later'] = {
            'config sha unchanged': fr.config_sha() == before['config sha'], 'has fields': b'req_id' in fr.config_bytes(), 'generation': fr.load_state().get('generation'),
            'records': len(fr.load_state().get('records', [])), 'same gateway process': fr.gateway_pid() == gw_pid,
            'history lines': sum(len(p.read_text().splitlines()) for p in (fr.WORK / 'history').rglob('releases.log')),
            'status of the first intent': fr.fabric_request('GET', f"/v1/route-intents/{parcels['intent_id']}/status")[1].get('state')}
        call = fr.gateway_call('POST', '/providers/wanbexpress/v1/parcels', b'{"ReferenceId":"after-restart"}')
        log_lines = [l for l in (fr.WORK / 'gateway.log').read_text(errors='replace').splitlines() if '\trequest ' in l]
        out['2. request after restart: status, line has req_id'] = [call['status'], 'req_id=' in log_lines[-1]]
        # Fabric's next intent
        # Fabric's next publish: an update of the first intent (a new approval_ref), as FB-03 does
        status, accepted, _ = fr.post_json(fr.envelope(parcels, fr.load_state().get('generation'), 'fabric-parcels-update-0002', 'fabric-release:parcels/0002', approval='APPROVAL-SANDBOX-002'))
        got, view = fr.wait_state(parcels['intent_id'])
        out['3. next intent'] = {'post': status, 'state': view.get('state'), 'config changed': fr.config_sha() != before['config sha'], 'has fields': b'req_id' in fr.config_bytes(),
                                 'generation': fr.load_state().get('generation'), 'same gateway process': fr.gateway_pid() == gw_pid}
        cfg = fr.config_bytes().decode()
        out['3. the fields are in the one accessLog of the pool (frontendPolicies: every route)'] = {'req_id': cfg.count("req_id:"), 'routes': cfg.count('- name: ')}
        call = fr.gateway_call('POST', '/providers/wanbexpress/v1/parcels', json.dumps({'ReferenceId': 'after-next-intent', 'Notes': 'rehearsal'}).encode())
        time.sleep(0.5)
        log_lines = [l for l in (fr.WORK / 'gateway.log').read_text(errors='replace').splitlines() if '\trequest ' in l]
        last = log_lines[-1]
        out['3. request after the next intent'] = {'status': call['status'], 'line has req_id/req_h/req_body/resp_body': [k + '=' in last for k in ('req_id', 'req_h', 'req_body', 'resp_body')]}
        print(json.dumps(out, indent=1, ensure_ascii=False))
        ok = (not before['has fields'] and out['2. restarted on the new binary, 8 s later']['config sha unchanged'] and out['3. next intent']['has fields']
              and out['3. next intent']['state'] == 'ACTIVE')
        print('FABRIC REHEARSAL', 'PASS' if ok else 'FAIL')
        return 0 if ok else 1
    finally:
        fr.cleanup()


if __name__ == '__main__':
    sys.exit(main())
