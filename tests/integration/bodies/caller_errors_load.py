#!/usr/bin/env python3
"""What does pool.caller_errors: "JSON" cost? (ADR-0038, 限制: every request passes two njs filters in front; compare before switching it on on a host.)

One ingress pool on this machine, the application behind the bridge is tests/integration/ingress/loadapp, the load comes from loadgen. The switch goes
off, on, off, on …, `--rounds` times each, so that a slow minute of a shared machine does not land on one side only. Per setting: passed requests at fixed
rates and with fixed concurrency, and refused ones (no token), whose body front has to replace.

  caller_errors_load.py --bundle <bundle> --work <dir> [--rounds 3] [--seconds 15]

The pool is pinned to cores 0-8, the generator to 9-11. The numbers compare the two settings with each other; they are not the capacity of a host.
"""
from __future__ import annotations

import argparse, json, os, shutil, statistics, subprocess, sys, time
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path[:0] = [str(HERE), str(HERE.parent / 'ingress')]
import caller_errors_upgrade_rehearsal as ce  # noqa: E402
import load  # noqa: E402

cu, docker = ce.cu, load.docker
LIMITS = {'version': 'load-high-1', 'rules': [{'id': 'per-caller', 'key_dimensions': ['backend', 'subject'], 'max_requests': 1000000, 'window_seconds': 1, 'burst': 1000000}]}


def cpu(p, svc: str) -> float:
    cid = docker('inspect', '-f', '{{.Id}}', f'{p.pool_name}-{svc}-1').stdout.strip()
    text = (load.cgroup_dir(cid) / 'cpu.stat').read_text()
    return int(next(l.split()[1] for l in text.splitlines() if l.startswith('usage_usec'))) / 1e6


def busy() -> tuple[int, int]:
    """Jiffies the whole machine was busy, and all of them."""
    v = [int(x) for x in Path('/proc/stat').read_text().split('\n', 1)[0].split()[1:9]]
    return sum(v) - v[3] - v[4], sum(v)


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--bundle', required=True, type=Path)
    ap.add_argument('--work', required=True, type=Path)
    ap.add_argument('--rounds', type=int, default=3)
    ap.add_argument('--seconds', type=float, default=15)
    a = ap.parse_args()
    a.old = a.new = a.bundle
    env = cu.Env(a)
    a.work = env.work
    load.build_tools(a)
    rows: dict = {}
    try:
        env.p = p = cu.build_ingress(env)
        p.units_dir = env.work / f'units-old-{p.name}'
        for x, alias in (('a', 'bridged-app'), ('b', 'bridged-shop')):
            docker('rm', '-f', f'{cu.NAME}-app-{x}')
            docker('run', '-d', '--name', f'{cu.NAME}-app-{x}', '--network', cu.APP_NET, '--network-alias', alias, '-u', f'{os.getuid()}:{os.getgid()}',
                   '-v', f'{a.loadapp.parent}:/apps:ro', load.ur.TOOLS_IMAGE, '/apps/loadapp', '-listen', '0.0.0.0:8000')
        tokens = [env.keys.token(subject=f'load-{i}', tenant='tenant-r', iss=cu.ISSUER, aud='aud-app') for i in range(100)]
        route = [{'name': 'items', 'method': 'GET', 'path': '/app/v1/items', 'query': 'resp=1024', 'body_bytes': 0, 'weight': 1}]
        cases = [('passed, 500/s', {'mode': 'rate', 'rate': 500}, False), ('passed, 2000/s', {'mode': 'rate', 'rate': 2000}, False),
                 ('passed, 32 at a time', {'mode': 'conc', 'concurrency': 32}, False), ('refused, 1000/s', {'mode': 'rate', 'rate': 1000}, True)]
        for n in range(a.rounds):
            for on in (False, True) if n % 2 == 0 else (True, False):
                ce.with_caller_errors(env, on)
                ph = ce.Phase(env, p, 'ingress', 'switch')
                ce.publish(env, p, a.bundle)(ph)
                limits = p.root / 'limiter/limits.json.new'
                limits.write_text(json.dumps(LIMITS))
                limits.chmod(0o644)
                os.replace(limits, p.root / 'limiter/limits.json')
                cu.compose(p, 'restart', 'backend-bridge')   # the applications were replaced after it had looked them up
                names = docker('ps', '--filter', f'name={cu.NAME}', '--format', '{{.Names}}').stdout.split()
                docker('update', '--cpuset-cpus', load.POOL_CORES, *names, check=False)
                time.sleep(3)
                st = ce.answers(p)
                assert (st['no token']['code'] == 'token_missing') is on and st['passed']['status'] == 200, st
                for name, cfg, refused in cases:
                    f = env.work / 'gen.json'
                    f.write_text(json.dumps({'label': name, 'host': 'api.rehearsal.example', 'callers': 1 if refused else len(tokens), 'timeout_ms': 15000, 'duration_s': a.seconds,
                                             'warmup_s': 2, 'target': f"127.0.0.1:{p.ports['callers']}", 'routes': route, 'no_auth': refused, **cfg}))
                    c0 = {s: cpu(p, s) for s in ('front', 'agentgateway')}
                    b0 = busy()
                    r = subprocess.run(['taskset', '-c', load.GEN_CORES, str(a.bins['loadgen']), '-config', str(f)], input=b'' if refused else ('\n'.join(tokens) + '\n').encode(),
                                       capture_output=True, env=load.env_noproxy(), check=True)
                    res = json.loads(r.stdout)
                    b1 = busy()
                    done = max(1, res['totals']['completed']) * a.seconds / (a.seconds - 2)   # the totals leave out the 2 s of warm-up, the CPU does not
                    row = {'per s': round(res['totals']['achieved_rate_per_s']), 'status': res['totals']['status'], 'errors': res['totals']['errors'],
                           'p50': round(res['latency_ms_answered']['p50'], 2), 'p99': round(res['latency_ms_answered']['p99'], 2),
                           'cpu s': {s: round(cpu(p, s) - c0[s], 2) for s in c0},
                           'machine, busy cores': round((b1[0] - b0[0]) / max(1, b1[1] - b0[1]) * os.cpu_count(), 1),
                           'front, core-microseconds per request': round((cpu(p, 'front') - c0['front']) / done * 1e6)}
                    rows.setdefault(name, {}).setdefault('on' if on else 'off', []).append(row)
                    print(f'round {n + 1} {"on " if on else "off"} {name}: {json.dumps(row)}', flush=True)
                    time.sleep(1.5)
        print('\nmedian of the rounds (lowest to highest)')
        for name, both in rows.items():
            for side in ('off', 'on'):
                line = [f'{k} {statistics.median(v)} ({min(v)} to {max(v)})' for k in ('per s', 'p50', 'p99', 'front, core-microseconds per request', 'machine, busy cores') for v in [[r[k] for r in both[side]]]]
                print(f'{name:<22} {side:<3} ' + '; '.join(line))
    finally:
        (env.work / 'load.json').write_text(json.dumps(rows, indent=1))
        env.cleanup()
    return 0


if __name__ == '__main__':
    sys.exit(main())
