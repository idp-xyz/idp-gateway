"""The keeper's own read-backs are not recorded (ADR-0033, "what was found after install: the keeper's read-back was recorded with its body").

Every keeper cycle (about once a minute per pool) reads the gateway over its `read-back` listener: GET /config_dump and GET /api/runtime. With
the headers-and-bodies fields on, the access-log line for /config_dump carried the whole configuration dump (52 KB on the host) as resp_body: one
line a minute per pool, an OTLP record a minute that logd threw away, 16 KB datagrams counted as line_split on the syslog path, and the pool's OTLP
path token in the log. The compiler now writes an accessLog.filter that leaves exactly those two reads (GET, 200, read-back port) out.

For an ingress pool and for each carrier, on the syslog channel and on the OTLP channel (so: stdout, the datagrams, logd's files and the bytes that
leave the gateway for the receiver), with the gateway the compiler's own configuration (read-back listener, its mTLS and network authorization kept):

  idle      the keeper's cycles over mTLS as the publisher (both reads, answered 200 with the configuration) and nothing else: no access-log line
            with the read-back listener, no line over 16 KB, no OTLP record, no datagram, logd's counters did not move
  callers   ordinary caller requests (accepted, invalid token, policy-denied where the carrier has one) are recorded as before: a line each with
            req_id and the header and body fields, one OTLP record each on the OTLP channel, a line each in logd's day and bodies files
  precise   any other request on the read-back listener (a path the keeper never reads) is still logged, small, and logd counts it as read_back

`--control` leaves the filter out of the compiled configuration and prints what the host saw: it must FAIL (this is how the mutation proves the
test can see the defect). The proofs of work package 1 (proofs.py) are not changed by this and run as before.
"""
from __future__ import annotations

import datetime, json, secrets, socket, ssl, threading, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import yaml

import rig
import proofs
from rig import ROOT, free_port, call

PUBLISHER = 'spiffe://idp.test/gateway-control/publisher'
SERVER_NAME = 'readback.test'
CYCLES = 6
OTLP_FLUSH = {'OTEL_BLRP_SCHEDULE_DELAY': '200', 'OTEL_BLRP_MAX_EXPORT_BATCH_SIZE': '8'}
SPEC_INGRESS = Path(__file__).resolve().parent / 'testdata/host-ingress-spec.json'


def make_readback_certs(work: Path) -> None:
    """gateway-readback (server, signed by the run's CA) and the publisher's client certificate (SPIFFE id spiffe://idp.test/gateway-control/publisher)."""
    from cryptography import x509
    from cryptography.x509.oid import NameOID, ExtendedKeyUsageOID
    from cryptography.hazmat.primitives import hashes, serialization
    from cryptography.hazmat.primitives.asymmetric import ec
    ca_key = serialization.load_pem_private_key((work / 'ca.key').read_bytes(), None)
    ca = x509.load_pem_x509_certificate((work / 'ca.crt').read_bytes())

    def leaf(name, sans, eku):
        k = ec.generate_private_key(ec.SECP256R1())
        n = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, name)])
        c = (x509.CertificateBuilder().subject_name(n).issuer_name(ca.subject).public_key(k.public_key()).serial_number(x509.random_serial_number())
             .not_valid_before(datetime.datetime(2026, 1, 1)).not_valid_after(datetime.datetime(2035, 1, 1))
             .add_extension(x509.BasicConstraints(ca=False, path_length=None), critical=True)
             .add_extension(x509.SubjectAlternativeName(sans), critical=False)
             .add_extension(x509.ExtendedKeyUsage([eku]), critical=False).sign(ca_key, hashes.SHA256()))
        (work / f'{name}.key').write_bytes(k.private_bytes(serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption()))
        (work / f'{name}.crt').write_bytes(c.public_bytes(serialization.Encoding.PEM))

    leaf('gateway-readback', [x509.DNSName(SERVER_NAME)], ExtendedKeyUsageOID.SERVER_AUTH)
    leaf('publisher', [x509.UniformResourceIdentifier(PUBLISHER)], ExtendedKeyUsageOID.CLIENT_AUTH)


def readback_get(work: Path, port: int, path: str, publisher=True) -> tuple[int, bytes]:
    """What the keeper does: mTLS to the read-back listener as the publisher, a new connection each time."""
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    ctx.load_verify_locations(str(work / 'ca.crt'))
    if publisher:
        ctx.load_cert_chain(str(work / 'publisher.crt'), str(work / 'publisher.key'))
    with socket.create_connection(('127.0.0.1', port), timeout=10) as raw, ctx.wrap_socket(raw, server_hostname=SERVER_NAME) as tls:
        tls.sendall(f'GET {path} HTTP/1.1\r\nHost: {SERVER_NAME}\r\nConnection: close\r\n\r\n'.encode())
        data = b''
        while chunk := tls.recv(65536):
            data += chunk
    head, _, body = data.partition(b'\r\n\r\n')
    status = int(head.split(b' ', 2)[1])
    if b'transfer-encoding: chunked' in head.lower():
        out, rest = b'', body
        while rest:
            size, _, rest = rest.partition(b'\r\n')
            n = int(size, 16)
            if n == 0:
                break
            out, rest = out + rest[:n], rest[n + 2:]
        body = out
    return status, body


def patch_readback_listener(cfg: dict, work: Path, control: bool) -> None:
    tls = cfg['gateways']['read-back']['tls']
    tls.update(cert=str(work / 'gateway-readback.crt'), key=str(work / 'gateway-readback.key'), root=str(work / 'ca.crt'))
    if control:  # the host as it was: the same configuration without the filter
        cfg['frontendPolicies']['accessLog'].pop('filter')


class Probe:
    """What a run measures between two moments: the gateway's stdout, the datagrams sent on, and the bytes sent to the OTLP receiver. (logd prints its
    counters once a minute and when it stops, so they are checked as totals after the run, see check_totals.)"""

    def __init__(self, run):
        self.run = run

    def snapshot(self) -> dict:
        r = self.run
        time.sleep(1.0)  # the OTLP exporter flushes every 200 ms here
        return {'stdout_lines': len(r.forwarder.lines), 'datagrams': len(r.forwarder.datagrams), 'otlp_bytes': len(r.tap.captured) if r.tap else 0,
                'longest_line': max((len(l) for l in r.forwarder.lines), default=0)}


def delta(a: dict, b: dict) -> dict:
    out = {k: b[k] - a[k] for k in ('stdout_lines', 'datagrams', 'otlp_bytes')}
    out['longest_line_in_run_so_far'] = b['longest_line']
    return out


def new_lines(run, since: int) -> list[bytes]:
    return run.forwarder.lines[since:]


def request_lines(lines: list[bytes]) -> list[bytes]:
    return [l for l in lines if b'\trequest ' in l]


def check_run(run, control: bool) -> tuple[list[str], dict]:
    """The stage assertions of one run, on what the gateway wrote and sent. -> (failures, the numbers shown)."""
    failures: list[str] = []
    probe, otlp = Probe(run), run.tap is not None
    base = probe.snapshot()
    mark = len(run.forwarder.lines)
    token = run.otlp_token

    # ---- idle: the keeper's cycles, and nothing else
    dump = b''
    for _ in range(CYCLES):
        for path in ('/config_dump', '/api/runtime'):
            status, body = readback_get(run.work, run.rb_port, path)
            if status != 200:
                failures.append(f'idle: the read-back {path} answered {status}, wanted 200 (the keeper still gets its answer)')
            if path == '/config_dump':
                dump = body
    if not dump.startswith(b'{') or b'"policies"' not in dump:
        failures.append('idle: /config_dump through the read-back listener is not the configuration dump')
    if otlp and token.encode() not in dump:
        failures.append('idle: the OTLP path token is not in the dump: the test is not looking at what the host saw')
    idle = delta(base, probe.snapshot())
    lines = new_lines(run, mark)
    problems = []
    if request_lines(lines):
        problems.append(f'{len(request_lines(lines))} access-log lines on stdout for {CYCLES} keeper cycles (wanted 0)')
    if any(b'listener=read-back' in l or b'config_dump' in l or b'api/runtime' in l for l in lines):
        problems.append('a line on stdout names the read-back listener or its paths')
    big = [len(l) for l in lines if len(l) > 16000]
    if big:
        problems.append(f'lines over 16 KB on an idle pool: {big}')
    if token and token.encode() in b'\n'.join(lines):
        problems.append('the OTLP path token is in the gateway stdout')
    if idle['datagrams'] or idle['otlp_bytes']:
        problems.append(f'something was sent on to logd or the receiver by an idle pool: {idle}')
    failures += [f'idle: {f}' for f in problems]

    # ---- precise: a read the keeper never makes is still logged (small), and named by logd
    base2, mark2 = probe.snapshot(), len(run.forwarder.lines)
    st, _ = readback_get(run.work, run.rb_port, '/nope')
    try:
        st_noauth, _ = readback_get(run.work, run.rb_port, '/config_dump', publisher=False)
    except (ssl.SSLError, OSError):
        st_noauth = 'refused'
    d2 = delta(base2, probe.snapshot())
    other = request_lines(new_lines(run, mark2))
    if not control:
        if st != 404:
            failures.append(f'precise: GET /nope on the read-back listener answered {st}, wanted 404')
        mine = [l for l in other if b'listener=read-back' in l and (b'http.path=/nope' in l or b'http.path="/nope"' in l)]
        if len(mine) != 1 or len(mine[0]) > 4000:
            failures.append(f'precise: a read the keeper never makes should be logged once and small: {[l[:200] for l in other]}')
        if (d2['otlp_bytes'] > 0) != otlp:
            failures.append(f'precise: OTLP bytes {d2["otlp_bytes"]} for the one other read on the read-back listener (OTLP channel: {otlp})')
    if st_noauth != 'refused' and not (isinstance(st_noauth, int) and st_noauth >= 400):
        failures.append(f'precise: a client without the publisher certificate got {st_noauth}')

    # ---- callers: recorded as before
    base3, mark3 = probe.snapshot(), len(run.forwarder.lines)
    run.drive()
    d3 = delta(base3, probe.snapshot())
    callers = [l for l in request_lines(new_lines(run, mark3)) if b'listener=read-back' not in l]
    n = run.n_caller_requests
    if len(callers) != n:
        failures.append(f'callers: {len(callers)} access-log lines on stdout for {n} caller requests')
    for l in callers:
        for field in (b' req_id="', b' req_h=', b' req_h_masked=', b' req_body=', b' req_body_size=', b' resp_h=', b' resp_body=', b' resp_body_size='):
            if field not in l:
                failures.append(f'callers: a caller line lacks{field.decode()}: {l[:160]!r}')
                break
    if any(b'/config_dump' in l for l in callers):
        failures.append('callers: a caller line mentions /config_dump')
    if otlp and d3['otlp_bytes'] == 0:
        failures.append('callers: nothing was sent to the receiver for the caller requests')
    return failures, {'dump bytes': len(dump), 'idle': idle, 'other read on the read-back listener': d2, 'callers': d3}


def check_totals(run, control: bool) -> tuple[list[str], dict]:
    """After the run (logd has stopped and printed its final counters): what logd made of everything."""
    failures: list[str] = []
    st = run.logd.stats()
    dropped, otlp, n = st.get('dropped', {}), run.tap is not None, run.n_caller_requests
    stdout_lines = run.forwarder.lines
    startup = len([l for l in stdout_lines if b'\trequest ' not in l])
    day, bodies = run.logd.files()
    shown = {'logd': {k: st.get(k) for k in ('received', 'kept', 'otlp_requests', 'otlp_records', 'otlp_rejected', 'bodies_kept')}, 'dropped': dropped,
             'stdout lines': len(stdout_lines), 'datagrams': len(run.forwarder.datagrams), 'longest stdout line': max(len(l) for l in stdout_lines)}
    if control:
        return failures, shown
    one_other = 2 if otlp else 1  # the one other read on the read-back listener: its stdout line and, on the OTLP channel, its record
    want = {'read_back': one_other, 'not_wanted': startup, 'otlp_copy': n if otlp else 0, 'line_split': 0}
    got = {k: dropped.get(k, 0) for k in want}
    if got != want or set(dropped) - set(want):
        failures.append(f'totals: logd dropped {dropped}, wanted {want}: nothing from the keeper\'s own cycles may count as not_wanted, line_split or otlp_copy')
    if st.get('kept') != n or len(day.splitlines()) != n or len(bodies.splitlines()) != n:
        failures.append(f'totals: logd kept {st.get("kept")} lines ({len(day.splitlines())} in the day file, {len(bodies.splitlines())} in the bodies file), wanted {n}')
    if otlp and (st.get('otlp_records') != n + 1 or st.get('otlp_rejected')):
        failures.append(f'totals: otlp_records {st.get("otlp_records")} (rejected {st.get("otlp_rejected")}), wanted {n + 1} (the callers and the one other read)')
    if not otlp and st.get('otlp_records'):
        failures.append(f'totals: {st.get("otlp_records")} OTLP records on a syslog pool')
    if st.get('received') != len(run.forwarder.datagrams) + st.get('otlp_records', 0):
        failures.append(f'totals: logd received {st.get("received")}, wanted {len(run.forwarder.datagrams)} datagrams + {st.get("otlp_records", 0)} records')
    ids = [json.loads(l).get('req_id') for l in day.decode().splitlines()]
    body_ids = [json.loads(l)['req_id'] for l in bodies.decode().splitlines()]
    if any(i is None for i in ids) or sorted(ids) != sorted(body_ids):
        failures.append(f'totals: req_id of the day file {ids} and the bodies file {body_ids} differ')
    if control:
        pass
    return failures, shown


class EgressRun(proofs.Run):
    n_caller_requests = 5  # accepted, invalid token, policy-denied, oversized token, repeated Authorization

    def __init__(self, bins, work, provider, variant, control):
        (work / 'readback').mkdir(exist_ok=True)  # the proofs of work package 1 use the same names in `all`
        super().__init__(bins, work / 'readback', provider, 'compiled', variant)
        self.control = control
        self.name = f'{provider}-{variant}' + ('-control' if control else '')
        self.gw_env_extra = OTLP_FLUSH

    def config(self) -> dict:
        w, p = self.work, self.provider
        self.gw_port, self.rb_port, a, s, r = rig.free_ports(5)
        make_readback_certs(w)

        def edit(spec):
            spec['pool'].update(listen_port=self.gw_port, readback_port=self.rb_port, admin_addr=f'127.0.0.1:{a}', stats_addr=f'127.0.0.1:{s}',
                                readiness_addr=f'127.0.0.1:{r}', publisher_identity=PUBLISHER)
            if self.tap:
                spec['pool']['bodies_otlp'] = {'host': f'127.0.0.1:{self.tap.port}', 'path': f'/otlp/{proofs.TAG_POOL}/{self.otlp_token}'}
        cfg = rig.compile_config(self.bins, p, w, edit)
        patch_readback_listener(cfg, w, self.control)
        gateway = cfg['gateways'][proofs.TAG_POOL]
        gateway['jwtAuth']['jwks']['file'] = str(self.keys.jwks)
        for route in cfg['routes']:
            if route['name'] == 'read-back':
                continue
            ext = route['policies']['extAuthz']
            ext['host'] = f'127.0.0.1:{self.stub.port}'
            ext['policies'].pop('backendTLS', None)
            for b in route['backends']:
                if p == 'sfintl':
                    b['host'] = f'127.0.0.1:{self.signer_port}'
                    b['policies']['backendTLS'].update(cert=str(w / 'gateway.crt'), key=str(w / 'gateway.key'), root=str(w / 'ca.crt'))
                else:
                    b['host'] = f'127.0.0.1:{self.mock_port}'
        return cfg


class Standin:
    """The ingress pool's one backend, plain HTTP on loopback."""

    def __init__(self):
        class H(BaseHTTPRequestHandler):
            protocol_version = 'HTTP/1.1'

            def log_message(self, *a):
                pass

            def do_GET(self):
                body = b'{"ok":true,"standin":"echo"}'
                self.send_response(200)
                self.send_header('content-type', 'application/json')
                self.send_header('content-length', str(len(body)))
                self.end_headers()
                self.wfile.write(body)
        self.port = free_port()
        self.server = ThreadingHTTPServer(('127.0.0.1', self.port), H)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()


class IngressRun:
    n_caller_requests = 3  # accepted, invalid token, no token

    def __init__(self, bins, work, variant, control):
        self.bins, self.variant, self.control = bins, variant, control
        self.name = f'ingress-{variant}' + ('-control' if control else '')
        (work / 'readback').mkdir(exist_ok=True)
        self.work = work / 'readback' / self.name
        self.work.mkdir(parents=True)
        self.procs = rig.Procs()
        self.results: dict[str, tuple[int, bytes]] = {}

    def start(self):
        import subprocess
        w = self.work
        rig.make_pki(w)
        make_readback_certs(w)
        self.keys = rig.Keys(w)
        self.standin = Standin()
        self.otlp_token = secrets.token_urlsafe(24) if self.variant == 'otlp' else None
        self.logd = rig.Logd(self.bins, w, self.procs, 'ingress-test', otlp_token=self.otlp_token)
        self.tap = rig.Tap(self.logd.otlp_port) if self.otlp_token else None
        self.gw_port, self.rb_port, a, s, r = rig.free_ports(5)
        spec = json.loads(SPEC_INGRESS.read_text())
        spec['pool'].update(listen_port=self.gw_port, readback_port=self.rb_port, admin_addr=f'127.0.0.1:{a}', stats_addr=f'127.0.0.1:{s}',
                            readiness_addr=f'127.0.0.1:{r}', publisher_identity=PUBLISHER)
        if self.tap:
            spec['pool']['bodies_otlp'] = {'host': f'127.0.0.1:{self.tap.port}', 'path': f'/otlp/ingress-test/{self.otlp_token}'}
        (w / 'spec.json').write_text(json.dumps(spec))
        r_ = subprocess.run([str(self.bins['gateway-control']), 'compile', '--spec', str(w / 'spec.json'), '--output-gateway', str(w / 'compiled.yaml'),
                             '--output-policy', str(w / 'policy.json'), '--agentgateway', str(rig.pinned_gateway()), '--lock-file', str(rig.LOCK)],
                            capture_output=True, text=True)
        if '"native_validated":true' not in r_.stdout:
            rig.die(f'compile ingress: {r_.stdout} {r_.stderr}')
        cfg = yaml.safe_load((w / 'compiled.yaml').read_text())
        patch_readback_listener(cfg, w, self.control)
        for route in cfg['routes']:
            if route['name'] == 'read-back':
                continue
            pol = route['policies'] or {}
            if pol.get('jwtAuth'):
                pol['jwtAuth']['jwks']['file'] = str(self.keys.jwks)
            pol.pop('extAuthz', None)
            for b in route['backends']:
                b['host'] = f'127.0.0.1:{self.standin.port}'
                (b.get('policies') or {}).pop('backendTLS', None)
        (w / 'gateway.yaml').write_text(yaml.safe_dump(cfg, sort_keys=False, allow_unicode=True))
        self.gateway = subprocess.Popen([str(rig.pinned_gateway()), '-f', str(w / 'gateway.yaml')], stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                        env={'PATH': '/usr/bin:/bin', **OTLP_FLUSH})
        self.procs.procs.append(self.gateway)
        self.forwarder = rig.Forwarder(self.gateway.stdout, 'ingress-test.agentgateway', self.logd.port, w / 'gateway.stdout')
        rig.wait_port(self.gw_port, 15)
        rig.wait_port(self.rb_port, 15)
        time.sleep(0.5)

    def drive(self):
        host = {'Host': 'standin.ingress.idp.test'}
        good = self.keys.token(iss='https://gk.idp.xyz', aud='ingress-standin')
        bad = self.keys.token(iss='https://gk.idp.xyz', aud='ingress-standin', valid=False)
        self.results['accepted'] = call(self.gw_port, 'GET', '/v1/echo', headers={**host, 'Authorization': 'Bearer ' + good})
        self.results['invalid-token'] = call(self.gw_port, 'GET', '/v1/echo', headers={**host, 'Authorization': 'Bearer ' + bad})
        self.results['no-token'] = call(self.gw_port, 'GET', '/v1/echo', headers=host)

    def finish(self):
        time.sleep(1.0)
        self.gateway.terminate()
        self.gateway.wait(timeout=10)
        self.forwarder.join()
        self.logd.stop()
        if self.tap:
            self.tap.close()
        self.procs.stop()


def run_all(bins, work: Path, control=False, only=None) -> list[str]:
    plan = [('ingress', None, 'standin'), ('ingress', None, 'otlp'), ('wanbexpress', None, 'standin'), ('wanbexpress', None, 'otlp'),
            ('sfintl', None, 'standin'), ('sfintl', None, 'otlp')]
    failures: list[str] = []
    for kind, _, variant in plan:
        if only and kind not in only:
            continue
        if kind == 'ingress':
            run = IngressRun(bins, work, variant, control)
        else:
            run = EgressRun(bins, work, kind, variant, control)
        try:
            run.start()
            problems, numbers = check_run(run, control)
        finally:
            run.finish()
        more, totals = check_totals(run, control)
        problems += more
        numbers['at the end'] = totals
        print(json.dumps({'run': run.name, **numbers}, indent=1))
        print(f'{run.name}: {"PASS" if not problems else "FAIL"}')
        failures += [f'readback {run.name}: {p}' for p in problems]
        if kind != 'ingress':
            status = {k: v[0] for k, v in run.results.items()}
            want = {'accepted': 200, 'invalid-token': 401, 'policy-denied': 403}
            for name, code in want.items():
                if status.get(name) != code:
                    failures.append(f'readback {run.name}: caller request {name} answered {status.get(name)}, wanted {code}')
    return failures
