#!/usr/bin/env python3
"""Rehearsal on this machine: an SF egress pool switched to RECORD_BODIES=0 and back, with the real install scripts of two bundles.

  record_bodies_rehearsal.py --old <bundle of main before this change> --new <bundle with it> --work <dir> [--scenario syslog|otlp] [--keep]

syslog  the pool is installed from the OLD bundle (what is on the host), then RECORD_BODIES=0 is written to site.env and layout, config, start, units
        are run from the NEW bundle (the order README gives), probes every 0.25 s across the switch; then the key is removed again (switched back on).
otlp    the pool is installed from the NEW bundle on the OTLP channel with the gateway's log driver `local` (the second stage), then switched off: the
        order that never leaves the `local` driver without `otlp:` in the running configuration and without syslog (start recreates the gateway with the
        syslog driver first, publishes the configuration without the recording second).

Reports: containers recreated or restarted by each switch, the release history, the 502s of the probes, whether requests after the switch have a req_id
and a line in the bodies file, the gateway lines on `docker logs` (fields), and whether the keeper stays IN_SYNC. Same conventions as upgrade_rehearsal.py
(docker only inside the lock, project names rh-*, ports from the kernel).
"""
from __future__ import annotations

import argparse, json, os, re, shutil, socket, subprocess, sys, time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import rig  # noqa: E402
import upgrade_rehearsal as ur  # noqa: E402
from rig import free_port, die  # noqa: E402
from upgrade_rehearsal import Pool, Prober, LogdProc, docker, sh, say, releases, containers_changed, sf_traffic, setup_sfintl, sf_authz_files, PDP_STUB, ROOT  # noqa: E402


def keeper_state(p: Pool) -> dict:
    """The last tending lines of the keeper (JSON per line): condition and the reconcile outcome."""
    lines = [json.loads(l) for l in (p.work / f'{p.name}.keeper.log').read_text(errors='replace').splitlines() if l.startswith('{')]
    last = lines[-1] if lines else {}
    return {'lines': len(lines), 'last condition': last.get('condition') or last.get('Condition'), 'last reconcile': (last.get('reconcile') or last.get('Reconcile') or {}).get('outcome') or (last.get('reconcile') or last.get('Reconcile') or {}).get('Outcome')}


def gateway_fields(p: Pool, since: float) -> dict:
    out = docker('logs', '--since', str(int(since)), f'{p.pool_name}-agentgateway-1', check=False)
    text = out.stdout + out.stderr
    lines = [l for l in text.splitlines() if '\trequest ' in l]
    return {'request lines': len(lines), 'with req_id': sum(1 for l in lines if ' req_id=' in l), 'with otlp marker': sum(1 for l in lines if 'log_via' in l),
            'read-back lines': sum(1 for l in lines if 'listener=read-back' in l), 'longest line': max((len(l) for l in lines), default=0)}


def counts(logd: LogdProc, pool: str) -> dict:
    d, b = logd.files(pool)
    gw = [e for e in d if e.get('source') == 'agentgateway']
    return {'gateway day lines': len(gw), 'with req_id': sum(1 for e in gw if 'req_id' in e), 'bodies lines': len(b)}


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--old', required=True, type=Path); ap.add_argument('--new', required=True, type=Path); ap.add_argument('--work', required=True, type=Path)
    ap.add_argument('--scenario', choices=('syslog', 'otlp'), default='syslog'); ap.add_argument('--keep', action='store_true')
    a = ap.parse_args()
    old, new, work = a.old.resolve(), a.new.resolve(), a.work.resolve()
    shutil.rmtree(work, ignore_errors=True); work.mkdir(parents=True)
    report: dict = {}
    ur.HOST_IP = docker('network', 'inspect', 'bridge', '-f', '{{(index .IPAM.Config 0).Gateway}}').stdout.strip()
    host_ip = ur.HOST_IP
    keys = rig.Keys(work)
    with socket.socket(socket.AF_INET6, socket.SOCK_DGRAM) as s:
        s.bind(('::1', 0)); logd_port = s.getsockname()[1]
    procs, probers, logd, p = [], [], None, None
    otlp = a.scenario == 'otlp'
    try:
        mock_port, pdp_port, otlp_port = rig.free_ports(3)  # three DIFFERENT ports (free_port() can return one twice)
        app = {'app_key': 'APPKEY-R', 'app_secret': 'APPSECRET-R-0123456789', 'encoding_aes_key': 'A' * 43, 'api_username': 'user1'}
        (work / 'sf-state.json').write_text(json.dumps({'admin_secret': 'adm', 'token_lifetime_seconds': 7200, 'apps': [app]}))
        procs.append(subprocess.Popen(['python3', str(ROOT / 'tests/integration/sfintl/mock_sfintl.py'), '--port', str(mock_port), '--host', '0.0.0.0', '--state', str(work / 'sf-state.json')],
                                      stdout=open(work / 'sf-mock.log', 'wb'), stderr=subprocess.STDOUT))
        (work / 'pdp.py').write_text(PDP_STUB)
        procs.append(subprocess.Popen(['python3', str(work / 'pdp.py'), str(pdp_port)], stdout=subprocess.DEVNULL, stderr=subprocess.STDOUT))
        time.sleep(1.0)
        p = Pool(work, 'sfintl', 'egress')
        setup_sfintl(p, logd_port, mock_port, pdp_port)
        first = new if otlp else old
        if otlp:
            with open(p.site, 'a') as f:
                f.write(f'OTLP_ADDR={host_ip}:{otlp_port}\nOTLP_STDOUT=local\n')
        p.install(first, 'layout')
        shutil.copy(keys.jwks, p.root / 'pool/tls/jwks.json')
        sf_authz_files(p, app, mock_port, 'tenant-r', 'client-r', 'acct-r')
        p.fix_logd_address(logd_port)
        extra = []
        if otlp:
            tokens = work / 'otlp-tokens'
            tokens.write_text(f"sfintl {(p.root / 'secrets/otlp-token').read_text().strip()}\n"); tokens.chmod(0o600)
            extra = ['--otlp-listen', f'{host_ip}:{otlp_port}', '--otlp-tokens-file', str(tokens)]
        logd = LogdProc(work, new / 'ops/bin/gateway-logd', logd_port, 'sfintl', 'one', extra=extra)
        p.install(first, 'config')
        r = p.install(first, 'start', check=False)
        if r.returncode:
            die(f'first start failed\n{r.stdout[-1500:]}\n{r.stderr[-1500:]}')
        p.install(first, 'units', str(work / 'units-0')); p.start_keeper(work / 'units-0')
        time.sleep(3)
        say(report, 'installed from', (first / 'SOURCE').read_text().strip())
        say(report, 'driver of the gateway container', docker('inspect', '-f', '{{.HostConfig.LogConfig.Type}}', f'{p.pool_name}-agentgateway-1').stdout.strip())
        sf_traffic(p, keys); time.sleep(2)
        say(report, 'recording on: logd', counts(logd, 'sfintl'))
        say(report, 'releases before', releases(p))
        def start_prober():
            q = Prober(p.ports['callers'], '/providers/sfintl/v1/agent-number-queries', {'Host': p.caller_host, 'Authorization': 'Bearer ' + p.tokens['good'], 'Content-Type': 'application/json'},
                       'POST', json.dumps({'apiUsername': 'user1', 'customerOrderNo': 'PROBE'}).encode())
            q.start(); probers.append(q); return q

        def switch(label, edit, note):
            lines = [l for l in p.site.read_text().splitlines() if not re.match(r'(RECORD_BODIES|OTLP_ADDR|OTLP_STDOUT)=', l)]
            p.site.write_text('\n'.join(lines + edit) + '\n')
            pr = start_prober(); time.sleep(2)
            ids0, t0 = p.containers(), time.time()
            p.stop_keeper()
            p.install(new, 'layout'); p.fix_logd_address(logd_port)
            p.install(new, 'config')
            r = p.install(new, 'start', env={'NOTE': note}, check=False)
            if r.returncode:
                die(f'{label}: start failed\n{r.stdout[-2000:]}\n{r.stderr[-2000:]}')
            p.install(new, 'units', str(work / f'units-{label}')); p.start_keeper(work / f'units-{label}')
            say(report, f'{label}: took', f'{time.time() - t0:.1f} s')
            say(report, f'{label}: containers changed', containers_changed(ids0, p.containers()))
            say(report, f'{label}: driver', docker('inspect', '-f', '{{.HostConfig.LogConfig.Type}}', f'{p.pool_name}-agentgateway-1').stdout.strip())
            say(report, f'{label}: running config has req_id / otlp', [(p.root / 'pool/config/config.yaml').read_text().count('req_id'), (p.root / 'pool/config/config.yaml').read_text().count('otlp:')])
            time.sleep(5)
            pr.stop.set(); pr.join(timeout=5)   # the probes of the switch are over: what follows is counted on its own
            time.sleep(2)
            mark, since = counts(logd, 'sfintl'), time.time()
            say(report, f'{label}: probes during the switch', pr.summary())
            say(report, f'{label}: non-2xx probes at', [(round(t - pr.results[0][0], 1), s) for t, s in pr.results if s != 200][:12])
            sf_traffic(p, keys); time.sleep(3)
            now = counts(logd, 'sfintl')
            say(report, f'{label}: 3 caller requests after the switch (logd, difference)', {k: now[k] - mark[k] for k in now})
            say(report, f'{label}: releases', releases(p))
            say(report, f'{label}: keeper', keeper_state(p))
            say(report, f'{label}: gateway log fields for those requests (docker logs)', gateway_fields(p, since))
            say(report, f'{label}: read-back lines in the day file', sum(1 for e in logd.files('sfintl')[0] if e.get('listener') == 'read-back'))

        switch('off', ['RECORD_BODIES=0'], 'record bodies off')
        say(report, 'off: snapshot has no recording fields', not any(k in (p.root / 'control/snapshots/pool.yaml').read_text() for k in ('req_id', 'req_body', 'otlp', 'filter:')))
        if not otlp:
            switch('on', [], 'record bodies on')
        say(report, 'logd stats', logd.stop()); logd = None
    finally:
        for q in probers:
            q.stop.set()
        (work / 'report.json').write_text(json.dumps(report, indent=1, default=str, ensure_ascii=False))
        if not a.keep and p:
            p.down()
        for q in procs:
            q.terminate()
        if logd:
            try:
                logd.stop()
            except Exception:  # noqa: BLE001
                pass
    return 0


if __name__ == '__main__':
    sys.exit(main())
