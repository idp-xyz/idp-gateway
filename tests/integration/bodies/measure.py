#!/usr/bin/env python3
"""ADR-0033 work package 4: what the channels cost, measured on this machine. Run it inside the docker lock:

  flock <lock> python3 measure.py --work DIR [--only latency,concurrency,receiver,stdout]

The gateway is the locked 1.7.0 image in a container with host networking (so the OTLP receiver and the echo upstream are on 127.0.0.1) and the
docker log driver under test; logd is the build of this tree. Variants:
  none     no body logging (the access log as it was before ADR-0033)
  syslog   the work-package-1 channel (bodies cut to 2000 characters), docker syslog driver to logd on ::1
  otlp+syslog  OTLP, the stdout copy still goes to logd through docker's syslog driver (logd drops it by the marker)
  otlp+local   OTLP, stdout to docker's `local` driver, max-size 1m, max-file 2
  otlp+none    OTLP, stdout to driver `none`
Per variant and body size: request latency p50/p95 (sequential, keep-alive), the gateway container's CPU time per request, datagrams logd received per
request, logd's CPU time per request. With `concurrency`: 50 simultaneous 2 MiB round trips, peak memory of the gateway container and of logd.
`receiver`: what the gateway does when the receiver is down, refuses (503) or comes back.
"""
from __future__ import annotations

import argparse, json, os, re, secrets, statistics, subprocess, sys, threading, time, http.client
from pathlib import Path

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parent))
import rig  # noqa: E402
import expressions as ex  # noqa: E402
from rig import free_port  # noqa: E402

IMAGE = 'cr.agentgateway.dev/agentgateway@sha256:60216aafb03d37f94e952ff3d51d2f630a65b10ecaebdc0a864882f92610c45b'
# The gateway's OTLP batch exporter (OpenTelemetry SDK variables, honoured by 1.7.0): without them it batches 512 records and DISCARDS a batch over 64 MiB.
BLRP = {'OTEL_BLRP_MAX_EXPORT_BATCH_SIZE': '4', 'OTEL_BLRP_SCHEDULE_DELAY': '200', 'OTEL_BLRP_MAX_QUEUE_SIZE': os.environ.get('QUEUE', '128')}
SIZES = {'2KB': (2 * 1024, 300), '256KB': (256 * 1024, 80), '2MiB': (2 * 1024 * 1024, 30)}


def body_of(n: int) -> bytes:
    unit = '{"id":12345,"name":"parcel 中文","note":"text with \\"quotes\\" and <tags>","qty":3},'.encode()
    k = n // len(unit)
    return unit * k + b' ' * (n - len(unit) * k)


def cpu_us(cid: str) -> int:
    path = next(Path('/sys/fs/cgroup/system.slice').glob(f'docker-{cid}*.scope')) / 'cpu.stat'
    return int(re.search(r'usage_usec (\d+)', path.read_text()).group(1))


def mem_peak(cid: str) -> int:
    base = next(Path('/sys/fs/cgroup/system.slice').glob(f'docker-{cid}*.scope'))
    try:
        return int((base / 'memory.peak').read_text())
    except OSError:
        return int((base / 'memory.current').read_text())


def proc_cpu_s(pid: int) -> float:
    f = Path(f'/proc/{pid}/stat').read_text().rsplit(')', 1)[1].split()
    return (int(f[11]) + int(f[12])) / os.sysconf('SC_CLK_TCK')


def proc_hwm(pid: int) -> int:
    return int(re.search(r'VmHWM:\s+(\d+) kB', Path(f'/proc/{pid}/status').read_text()).group(1)) * 1024


class Variant:
    def __init__(self, bins, work: Path, name: str):
        self.name, self.bins = name, bins
        self.work = work / name.replace('+', '-')
        self.work.mkdir(parents=True)
        self.procs = rig.Procs()
        self.up = ex.Upstream()
        self.otlp = name.startswith('otlp')
        driver = {'none': None, 'syslog': 'syslog', 'otlp+syslog': 'syslog', 'otlp+local': 'local', 'otlp+none': 'none'}[name]
        token = secrets.token_urlsafe(24) if self.otlp else None

        def edit(spec):
            if token:
                spec['pool']['bodies_otlp'] = {'host': '127.0.0.1:19', 'path': f'/otlp/egress-test/{token}'}
        compiled = rig.compile_config(bins, 'wanbexpress', self.work, edit)
        alog = compiled['frontendPolicies']['accessLog']
        alog['add'] = {k: v for k, v in alog['add'].items() if k not in ('authz_decision_id', 'tenant_ref', 'provider_reference_id', 'provider_request_id')}
        if name == 'none':
            alog = {}
        self.logd = rig.Logd(bins, self.work, self.procs, 'egress-test', otlp_token=token)
        if token:
            alog['otlp']['host'] = f'127.0.0.1:{self.logd.otlp_port}'
        self.port = free_port()
        cfg = {'config': {'adminAddr': f'127.0.0.1:{free_port()}', 'statsAddr': f'127.0.0.1:{free_port()}', 'readinessAddr': f'127.0.0.1:{free_port()}'},
               'frontendPolicies': {'accessLog': alog} if alog else {},
               'gateways': {'g': {'port': self.port, 'bindAddress': '127.0.0.1', 'protocol': 'HTTP'}},
               'routes': [{'name': 'up', 'gateways': ['g'], 'backends': [{'host': f'127.0.0.1:{self.up.port}'}]}]}
        (self.work / 'gateway.yaml').write_text(yaml.safe_dump(cfg))
        self.cname = f'rh-measure-{name.replace("+", "-")}'
        subprocess.run(['docker', 'rm', '-f', self.cname], capture_output=True)
        log = []
        if driver == 'syslog':
            log = ['--log-driver', 'syslog', '--log-opt', f'syslog-address=udp://[::1]:{self.logd.port}', '--log-opt', 'syslog-format=rfc5424', '--log-opt', f'tag=egress-test.agentgateway']
        elif driver == 'local':
            log = ['--log-driver', 'local', '--log-opt', 'max-size=1m', '--log-opt', 'max-file=2']
        elif driver == 'none':
            log = ['--log-driver', 'none']
        env = []
        if self.otlp and os.environ.get('NO_BLRP') != '1':
            for k, v in BLRP.items():
                env += ['-e', f'{k}={v}']
        r = subprocess.run(['docker', 'run', '-d', '--name', self.cname, *env, '--network', 'host', '--user', f'{os.getuid()}:{os.getgid()}', '-v', f'{self.work}:/cfg:ro', *log, IMAGE, '-f', '/cfg/gateway.yaml'],
                           capture_output=True, text=True)
        if r.returncode:
            raise SystemExit(r.stderr)
        self.cid = r.stdout.strip()
        rig.wait_port(self.port, 20)
        time.sleep(0.8)

    def delivered(self) -> int:
        d = self.logd.dir / 'egress-test'
        return sum(f.read_bytes().count(b'\n') for f in d.glob('????-??-??.jsonl')) if d.exists() else 0

    def drain(self, want: int, quiet=4.0, limit=60.0) -> int:
        """Wait until logd has written `want` request lines, or nothing new came for `quiet` seconds (the gateway exports in batches, after about a second)."""
        end, last, since = time.time() + limit, -1, time.time()
        while time.time() < end:
            n = self.delivered()
            if n >= want:
                return n
            if n != last:
                last, since = n, time.time()
            elif time.time() - since > quiet:
                break
            time.sleep(0.3)
        return self.delivered()

    def request(self, c, body: bytes):
        c.request('POST', '/echo', body=body, headers={'Content-Type': 'application/json', 'Authorization': 'Bearer abcdefghijklmnopqrstuvwxyz0123456789'})
        r = c.getresponse()
        r.read()
        return r.status

    def latency(self, size: int, n: int) -> dict:
        body = body_of(size)
        c = http.client.HTTPConnection('127.0.0.1', self.port, timeout=60)
        for _ in range(5):
            self.request(c, body)
        time.sleep(0.5)
        g0, l0 = cpu_us(self.cid), proc_cpu_s(self.logd.proc.pid)
        ts = []
        for _ in range(n):
            t = time.perf_counter()
            assert self.request(c, body) == 200
            ts.append((time.perf_counter() - t) * 1000)
        got = self.drain(n + 5) if self.otlp or self.name == 'syslog' else 0
        ts.sort()
        return {'p50 ms': round(statistics.median(ts), 2), 'p95 ms': round(ts[int(len(ts) * .95) - 1], 2), 'gateway cpu ms/request': round((cpu_us(self.cid) - g0) / n / 1000, 2),
                'logd cpu ms/request': round((proc_cpu_s(self.logd.proc.pid) - l0) / n * 1000, 2), 'n': n + 5, 'request lines delivered': got}

    def logd_received(self) -> int:
        # the periodic stats line carries `received`: read the last one (stats-every 1s)
        last = 0
        for line in self.logd.stderr_path.read_text(errors='replace').splitlines():
            if line.startswith('{') and '"gateway_logd"' in line:
                last = json.loads(line).get('received', last)
        return last

    def concurrency(self, size=2 * 1024 * 1024, n=50) -> dict:
        body = body_of(size)
        before_g, before_l = mem_peak(self.cid), proc_hwm(self.logd.proc.pid)
        errs = []

        def one():
            try:
                c = http.client.HTTPConnection('127.0.0.1', self.port, timeout=120)
                if self.request(c, body) != 200:
                    errs.append('status')
            except Exception as exc:  # noqa: BLE001
                errs.append(type(exc).__name__)
        t = time.time()
        threads = [threading.Thread(target=one) for _ in range(n)]
        [x.start() for x in threads]
        [x.join() for x in threads]
        took = time.time() - t
        got = self.drain(n, quiet=6.0, limit=120.0) if self.otlp or self.name == 'syslog' else 0
        return {'errors': len(errs), 'seconds': round(took, 1), 'request lines delivered of %d' % n: got, 'gateway peak MB': round(mem_peak(self.cid) / 1e6), 'gateway peak MB before': round(before_g / 1e6),
                'logd peak RSS MB': round(proc_hwm(self.logd.proc.pid) / 1e6), 'logd peak RSS MB before': round(before_l / 1e6)}

    def close(self) -> dict:
        subprocess.run(['docker', 'rm', '-f', self.cname], capture_output=True)
        time.sleep(1.0)
        self.logd.stop()
        self.procs.stop()
        self.up.server.shutdown()
        return self.logd.stats()


def receiver_behaviour(bins, work: Path) -> dict:
    """What the gateway does with an OTLP receiver that is down, answers 503, or comes back: attempts per batch, and whether it redelivers."""
    out = {}
    got: list[tuple[float, int]] = []
    state = {'mode': 'down'}
    from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

    class H(BaseHTTPRequestHandler):
        protocol_version = 'HTTP/1.1'

        def log_message(self, *a): pass

        def do_POST(self):
            n = int(self.headers.get('content-length') or 0)
            self.rfile.read(n)
            got.append((time.time(), n))
            code = 503 if state['mode'] == '503' else 200
            self.send_response(code)
            if code == 503:
                self.send_header('Retry-After', '1')
            self.send_header('content-length', '0')
            self.end_headers()
    port = free_port()
    up = ex.Upstream()
    gport = free_port()
    cfg = {'config': {'adminAddr': f'127.0.0.1:{free_port()}', 'statsAddr': f'127.0.0.1:{free_port()}', 'readinessAddr': f'127.0.0.1:{free_port()}'},
           'frontendPolicies': {'accessLog': {'otlp': {'host': f'127.0.0.1:{port}', 'path': '/otlp/p/0123456789abcdef', 'protocol': 'http'}, 'add': {'k': '"v"'}}},
           'gateways': {'g': {'port': gport, 'bindAddress': '127.0.0.1', 'protocol': 'HTTP'}},
           'routes': [{'name': 'up', 'gateways': ['g'], 'backends': [{'host': f'127.0.0.1:{up.port}'}]}]}
    d = work / 'receiver'
    d.mkdir()
    (d / 'g.yaml').write_text(yaml.safe_dump(cfg))
    stdout = open(d / 'out', 'wb')
    g = subprocess.Popen([str(rig.pinned_gateway()), '-f', str(d / 'g.yaml')], stdout=stdout, stderr=subprocess.STDOUT)
    rig.wait_port(gport, 15)
    time.sleep(0.5)

    def send(n):
        for _ in range(n):
            c = http.client.HTTPConnection('127.0.0.1', gport)
            c.request('POST', '/echo', body=b'x')
            c.getresponse().read()
    t0 = time.time()
    send(5)  # receiver down (nothing listens)
    t_send = time.time() - t0
    time.sleep(12)
    srv = ThreadingHTTPServer(('127.0.0.1', port), H)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    state['mode'] = '200'
    time.sleep(12)
    out['receiver down: 5 requests took (s) / batches redelivered after it came back (12 s later)'] = [round(t_send, 3), len(got)]
    got.clear()
    state['mode'] = '503'
    send(3)
    time.sleep(15)
    times = [round(t - got[0][0], 1) for t, _ in got]
    out['receiver answers 503 + Retry-After: 3 requests -> POST attempts at (s after the first)'] = times
    got.clear()
    state['mode'] = '200'
    time.sleep(5)
    out['after it answers 200 again, were the 503ed batches redelivered?'] = len(got)
    send(2)
    time.sleep(2)
    out['two more requests delivered'] = len(got)
    g.terminate()
    g.wait(timeout=10)
    text = open(d / 'out', errors='replace').read()
    out['gateway log lines about the export'] = [l[-220:] for l in text.splitlines() if 'xport' in l or 'telemetry' in l][:6]
    srv.shutdown()
    up.server.shutdown()
    return out


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument('--work', required=True, type=Path)
    ap.add_argument('--only', default='latency,concurrency,receiver')
    ap.add_argument('--variants', default='none,syslog,otlp+syslog,otlp+local,otlp+none')
    args = ap.parse_args()
    args.work.mkdir(parents=True, exist_ok=True)
    bins = rig.build(args.work)
    only = set(args.only.split(','))
    report: dict = {}
    for name in args.variants.split(','):
        if 'latency' in only:
            res = {}
            for label, (size, n) in SIZES.items():
                v = Variant(bins, args.work / f'{label}', name)
                try:
                    res[label] = v.latency(size, n)
                    day = sum(f.stat().st_size for f in (v.logd.dir / 'egress-test').glob('*.jsonl') if 'bodies' not in f.name) if (v.logd.dir / 'egress-test').exists() else 0
                    bod = sum(f.stat().st_size for f in (v.logd.dir / 'egress-test').glob('*.bodies.jsonl')) if (v.logd.dir / 'egress-test').exists() else 0
                finally:
                    st = v.close()
                nreq = res[label].pop('n')
                res[label]['logd datagrams per request (syslog) '] = round((st.get('received', 0) - st.get('otlp_records', 0) - st.get('dropped', {}).get('not_wanted', 0)) / nreq, 1)
                res[label]['otlp requests per request'] = round(st.get('otlp_requests', 0) / nreq, 2)
                res[label]['day file B/request'] = round(day / nreq)
                res[label]['bodies file B/request'] = round(bod / nreq)
            report[f'{name}: latency/cpu'] = res
            print(name, json.dumps(res), flush=True)
        if 'concurrency' in only and name in ('syslog', 'otlp+syslog', 'otlp+none', 'none'):
            v = Variant(bins, args.work / 'conc', name)
            try:
                report[f'{name}: 50 x 2 MiB'] = v.concurrency()
                print(name, '50x2MiB', json.dumps(report[f'{name}: 50 x 2 MiB']), flush=True)
            finally:
                v.close()
    if 'receiver' in only:
        report['receiver'] = receiver_behaviour(bins, args.work)
        print(json.dumps(report['receiver'], indent=1, ensure_ascii=False), flush=True)
    (args.work / 'measure.json').write_text(json.dumps(report, indent=1, ensure_ascii=False))
    return 0


if __name__ == '__main__':
    sys.exit(main())
