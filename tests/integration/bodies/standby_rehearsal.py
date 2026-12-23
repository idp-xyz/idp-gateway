#!/usr/bin/env python3
"""Rehearsal of deploy/install/README.md, "备机" (ADR-0040), on this machine: two ingress pools installed from the same files play the active and the
standby host, a small load balancer with health checks stands in front, and the active one is killed whole.

Everything on the pools is done with the real install.sh of a bundle. Callers probe through the load balancer every 0.25 s. Checked from outside:

  * what the console changed on the active host (a blocked caller, a limit) holds on the standby after one `standby-pull`, nothing restarted there
  * a pull that finds the same content touches nothing; the standby gives nothing away and the active host takes nothing
  * all containers of the active host are killed at once: how long callers fail, and that the blocked caller stays blocked
  * what was changed after the last pull is lost (this is the known price; printed, not hidden)
  * after the take-over a block made on the standby survives a late pull (refused), and the way back carries it to the first host
  * `start` of the standby pool does not disturb the active one

  standby_rehearsal.py --bundle <bundle> --work <dir> [--keep]

The load balancer (health check every 2 s, unhealthy after 3 failures, healthy = any answer below 500 from a registered path without a token) is this
script's: the real one's timing is its own. Both pools share this machine's clock, disk and docker; a real pair does not. Docker names start with
idp-gateway-up- (the pool is built by capacity_upgrade_rehearsal.py), so it cannot run at the same time as the scripts that use it.
"""
from __future__ import annotations

import argparse, http.client, json, re, shutil, sys, threading, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import capacity_upgrade_rehearsal as cur  # noqa: E402
import rig  # noqa: E402
import upgrade_rehearsal as ur  # noqa: E402
from capacity_upgrade_rehearsal import Env, docker, http_call, ops_call, probe_report  # noqa: E402

LIMITER = 'gateway-limiter.idp.test'


class Balancer:
    """Active/standby: the first healthy one of the list, and it stays there until that one fails (no jumping back by itself)."""

    def __init__(self, ports, interval=2.0, threshold=3):
        self.ports, self.active, self.moves = list(ports), 0, []
        self.fails, self.stop = [0] * len(ports), threading.Event()
        self.interval, self.threshold = interval, threshold
        outer = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = 'HTTP/1.1'

            def log_message(self, *a):
                pass

            def do_GET(self):
                try:
                    c = http.client.HTTPConnection('127.0.0.1', outer.ports[outer.active], timeout=3)
                    c.request('GET', self.path, headers={k: v for k, v in self.headers.items() if k.lower() != 'connection'})
                    r = c.getresponse()
                    status, body = r.status, r.read()
                    c.close()
                except Exception:  # noqa: BLE001
                    status, body = 502, b'balancer: no answer'
                self.send_response(status)
                self.send_header('Content-Length', str(len(body)))
                self.end_headers()
                self.wfile.write(body)

        self.port = rig.free_port()
        self.server = ThreadingHTTPServer(('127.0.0.1', self.port), Handler)
        self.server.daemon_threads = True
        for target in (self.server.serve_forever, self.check):
            threading.Thread(target=target, daemon=True).start()

    def healthy(self, i) -> bool:
        try:
            return http_call(self.ports[i], 'GET', '/app/v1/items', {})[0] < 500
        except Exception:  # noqa: BLE001
            return False

    def check(self):
        while not self.stop.wait(self.interval):
            for i in range(len(self.ports)):
                self.fails[i] = 0 if self.healthy(i) else self.fails[i] + 1
            if self.fails[self.active] >= self.threshold:
                other = next((i for i in range(len(self.ports)) if self.fails[i] == 0), None)
                if other is not None:
                    self.active = other
                    self.moves.append((time.time(), other))

    def close(self):
        self.stop.set()
        self.server.shutdown()


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument('--bundle', required=True, type=Path)
    ap.add_argument('--work', required=True, type=Path)
    ap.add_argument('--keep', action='store_true')
    a = ap.parse_args()
    a.old = a.new = a.bundle
    env, problems, second, balancer = Env(a), [], None, None

    def check(ok, what, detail=''):
        print(('  ok   ' if ok else '  FAIL ') + what + (f': {detail}' if detail and not ok else ''), flush=True)
        if not ok:
            problems.append(what)

    try:
        first = env.p = cur.build_ingress(env)
        bundle = env.old
        # The second host: the same spec, bridge file and limits file, its own root, ports, certificates and pool name (one docker here, not two).
        second = ur.Pool(env.work, 'ingress-b', 'ingress')
        second.pool_name = f'{cur.NAME}-ingress-b'
        site = first.site.read_text()
        for mine, its in ((first.root, second.root), (f'POOL_NAME={first.pool_name}', f'POOL_NAME={second.pool_name}')):
            site = site.replace(str(mine), str(its), 1)
        for name in ('callers', 'readback', 'staging', 'metrics', 'limiter_admin'):
            site = re.sub(rf'\b{first.ports[name]}\b', str(second.ports[name]), site)
        gone = env.work / 'first-host-is-gone'   # its files stay readable here, a dead host's do not: the pull asks this marker first
        pull = f"test ! -e {gone} && bash {bundle}/install/install.sh {first.site} standby-export"
        second.site.write_text(site + f"STANDBY=1\nSTANDBY_PULL='{pull}'\n")
        (second.root / 'secrets').mkdir(parents=True)
        shutil.copy2(first.root / 'secrets/otlp-token', second.root / 'secrets/otlp-token')   # one gateway-logd here for both

        def after_layout():
            shutil.copy(env.keys.jwks, second.root / 'pool/tls/jwks.json')

        balancer = Balancer([first.ports['callers'], second.ports['callers']])
        prober = ur.Prober(balancer.port, '/app/v1/items', {'Authorization': 'Bearer ' + first.tokens['app']})
        prober.start()
        env.probers = [prober]
        t0 = time.time()
        cur.finish_install(env, second, bundle, after_layout)
        token = lambda who: {'Authorization': 'Bearer ' + env.keys.token(subject=who, tenant='tenant-r', iss=cur.ISSUER, aud='aud-app')}  # noqa: E731
        call = lambda port, who: http_call(port, 'GET', '/app/v1/items', token(who))[0]  # noqa: E731
        ops = lambda p, method, path, body=None: ops_call(env, p, p.ports['limiter_admin'], LIMITER, method, path, body)  # noqa: E731
        block = lambda p, who: ops(p, 'POST', '/v1/ops/blocks', {'kind': 'subject', 'value': who, 'reason': 'rehearsal', 'by': 'rehearsal'})[0]  # noqa: E731
        A, B = first.ports['callers'], second.ports['callers']
        check(call(B, 'anyone') == 200, 'the standby serves by itself, with the same token')

        print('-- the active host changes, the standby follows', flush=True)
        started = second.containers()
        check(block(first, 'bad-1') in (200, 201) and call(A, 'bad-1') == 403 and call(B, 'bad-1') == 200, 'blocked on the active host only')
        st, limits = ops(first, 'GET', '/v1/ops/limits')
        rule = {'id': 'only-one', 'match': {'subject': 'slow-1'}, 'key_dimensions': ['subject'], 'max_requests': 1, 'window_seconds': 600}
        st, body = ops(first, 'POST', '/v1/ops/limits/upsert_rule', {'rule': rule, 'expected_version': limits.get('version'), 'reason': 'rehearsal', 'by': 'rehearsal'})
        check(st in (200, 201), 'a limit added on the active host', f'{st} {body}')
        r = second.install(bundle, 'standby-pull', check=False)
        check(r.returncode == 0 and 'limits.json' in r.stdout and 'blocks.json' in r.stdout, 'standby-pull', r.stdout + r.stderr)
        check(call(B, 'bad-1') == 403, 'the blocked caller is blocked on the standby')
        check([call(B, 'slow-1') for _ in range(2)] == [200, 429], 'the limit holds on the standby')
        check(second.containers() == started, 'nothing was restarted on the standby')
        r = second.install(bundle, 'standby-pull', check=False)
        check(r.returncode == 0 and '什么也没碰' in r.stdout, 'a second pull touches nothing', r.stdout + r.stderr)
        check(first.install(bundle, 'standby-import', check=False).returncode == 3, 'the active host takes nothing')
        check(second.install(bundle, 'standby-export', check=False).returncode == 3, 'the standby gives nothing away')
        check('秒前' in second.install(bundle, 'status', check=False).stdout, 'status says how old the last pull is')

        print('-- the active host dies', flush=True)
        check(block(first, 'too-late') in (200, 201), 'a caller blocked after the last pull')
        check(not [x for x in prober.results if x[1] != 200], f'{len(prober.results)} requests until now, all 200', json.dumps(probe_report(prober, t0))[:400])
        first.stop_keeper()
        ids = [cid for cid, _ in first.containers().values()]
        killed = time.time()
        gone.touch()
        docker('kill', *ids, check=False)
        time.sleep(15)
        gaps = probe_report(prober, killed)['gaps']
        check(balancer.active == 1 and len(gaps) == 1 and call(balancer.port, 'anyone') == 200, 'callers are served by the standby', json.dumps(gaps))
        print(f"       callers failed for {gaps[0]['duration'] if gaps else 0} s ({gaps[0]['n'] if gaps else 0} requests); the load balancer moved "
              f"{round(balancer.moves[0][0] - killed, 1) if balancer.moves else '-'} s after the kill", flush=True)
        check(call(balancer.port, 'bad-1') == 403, 'the blocked caller is still blocked')
        lost = call(balancer.port, 'too-late')
        print(f'       the caller blocked after the last pull gets {lost}: what changed since then is not on the standby', flush=True)
        check(lost == 200, 'and that is what the README says')
        r = second.install(bundle, 'standby-pull', check=False)
        check(r.returncode == 1 and '什么也没改' in r.stderr, 'a pull from the dead host changes nothing and says so', r.stdout + r.stderr)

        print('-- the take-over is made official, and the way back', flush=True)
        check(block(second, 'bad-2') in (200, 201), 'a caller blocked on the standby after the take-over')
        gone.unlink()   # it answers again, with the state it died with
        r = second.install(bundle, 'standby-pull', check=False)
        check(r.returncode == 3 and '已经接管' in r.stderr and call(B, 'bad-2') == 403, 'a late pull does not wipe it', r.stdout + r.stderr)
        second.site.write_text(second.site.read_text().replace('STANDBY=1\n', '').replace(f"STANDBY_PULL='{pull}'\n", ''))
        first.site.write_text(first.site.read_text() + f"STANDBY=1\nSTANDBY_PULL='bash {bundle}/install/install.sh {second.site} standby-export'\n")
        r = first.install(bundle, 'start', check=False)
        check(r.returncode == 0, 'the first host is started again', (r.stdout + r.stderr)[-500:])
        r = first.install(bundle, 'standby-pull', check=False)
        check(r.returncode == 0 and call(A, 'bad-2') == 403 and call(A, 'bad-1') == 403, 'it takes what the second host has, the new block included', r.stdout + r.stderr)
        kept = json.loads((first.root / 'standby/blocks.json.before').read_text())['entries']
        check('too-late' in [e['value'] for e in kept], 'the block that never crossed over is in blocks.json.before, to look at')
        check(balancer.active == 1 and not [x for x in prober.results if x[0] > killed + 15 and x[1] != 200], 'callers noticed nothing of the way back')
    finally:
        if balancer:
            balancer.close()
        if not a.keep:
            if second:
                second.down()
            env.cleanup()
    print('all ok' if not problems else f'{len(problems)} problem(s): ' + '; '.join(problems))
    return 1 if problems else 0


if __name__ == '__main__':
    sys.exit(main())
