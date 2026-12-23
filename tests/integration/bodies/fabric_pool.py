#!/usr/bin/env python3
"""A WanbExpress pool published by gateway-fabric, built by the real install.sh on this machine, and a stand-in Fabric for it.

Used by fabric_otlp_rehearsal.py (ADR-0033, "做出来了（没演练过的几条路）"). Not a test by itself.

What is real: install.sh of a bundle (`layout`, `config`, `fabric`, `start`, `units`), the generated gateway-fabric unit's ExecStart (the process is started
from it, the way systemd would), the keeper from the generated unit's ExecStart, docker compose with the real overlays, the real gateway-authz and the real
agentgateway container, gateway-logd, the real `ops` step for the OTLP token file. What is stood in: Fabric (this module POSTs route intents over mTLS to
gateway-fabric with a client certificate signed by `mkpki.sh --fabric-client` from a CSR it made, as Fabric does), the carrier (plain HTTP, a local
server), the PDP behind pdp-mtls.

The carrier is a container of the pool's compose project named carrier.rehearsal.example:8080 (the sandbox name `api-sbx.wanbexpress.com:80` is not reachable
from here): `localize()` rewrites the name in a COPY of the bundle (spec, hand-written snapshot, registry) consistently and adds the overlay carrier.yml;
nothing else in the bundle is touched.
"""
from __future__ import annotations

import http.client, json, os, re, shlex, shutil, socket, ssl, subprocess, sys, threading, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import rig  # noqa: E402
import upgrade_rehearsal as ur  # noqa: E402
from upgrade_rehearsal import sh, docker, ROOT, ISSUER, USER, GATEWAY_IMAGE, EGRESS_IMAGE, PDP_STUB  # noqa: E402

CALLER_HOST = 'egress-api.rehearsal.example'
CARRIER_NAME = 'carrier.rehearsal.example'
FABRIC_NAME = 'fabric.rehearsal.example'
FABRIC_IDENTITY = 'spiffe://idp.xyz/fabric/publisher'
TARGET = 'fabric-target:rehearsal-wanbexpress'
ACCOUNT, TENANT, CLIENT = 'account-r', 'tenant-r', 'client-r'
AUDIENCE = 'idp-egress-gateway'
TERMINAL = {'ACTIVE', 'REJECTED', 'FAILED', 'CANCELED', 'SUPERSEDED', 'REVOKED', 'UNKNOWN', 'PARTIAL'}


def localize(src: Path, dst: Path, script: Path) -> Path:
    """A copy of a bundle whose carrier is host:port instead of api-sbx.wanbexpress.com:80, rewritten the same way in every place that names it."""
    shutil.rmtree(dst, ignore_errors=True)
    shutil.copytree(src, dst, symlinks=True)
    p = dst / 'providers/wanbexpress.compile-spec.json'
    spec = json.loads(p.read_text())
    # the compiler wants a DNS name, not an address, and pin-egress resolves with DNS (not /etc/hosts): the carrier stand-in is a container of the pool's own
    # network with that name as its alias (overlay carrier.yml, EXTRA_COMPOSE)
    spec['provider'].update({'upstream_host': CARRIER_NAME, 'upstream_port': CARRIER_PORT, 'rewrite_authority': CARRIER_NAME, 'plain_http_sandbox_host': CARRIER_NAME})
    p.write_text(json.dumps(spec, indent=2) + '\n')
    y = dst / 'providers/agentgateway.yaml'
    t = y.read_text()
    assert 'api-sbx.wanbexpress.com:80' in t
    y.write_text(t.replace('api-sbx.wanbexpress.com:80', f'{CARRIER_NAME}:{CARRIER_PORT}').replace('api-sbx.wanbexpress.com', CARRIER_NAME))
    (dst / 'compose/carrier.yml').write_text(
        f'services:\n  carrier:\n    image: {ur.TOOLS_IMAGE}\n    command: ["python", "/carrier.py", "{CARRIER_PORT}"]\n    user: "{os.getuid()}:{os.getgid()}"\n'
        f'    volumes: ["{script}:/carrier.py:ro"]\n    networks:\n      default:\n        aliases: ["{CARRIER_NAME}"]\n')
    return dst


CARRIER_SCRIPT = '''
import json, sys, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def log_message(self, *a): pass
    def handle_any(self):
        n = int(self.headers.get("content-length") or 0)
        if n: self.rfile.read(n)
        out = json.dumps({"Data": {"ProcessCode": "PC-" + str(int(time.time() * 1000))[-9:]}, "Echo": "x" * 300}).encode()
        self.send_response(200); self.send_header("content-type", "application/json"); self.send_header("content-length", str(len(out))); self.end_headers(); self.wfile.write(out)
    do_GET = do_POST = do_DELETE = handle_any
class S(ThreadingHTTPServer):
    request_queue_size = 256
S(("0.0.0.0", int(sys.argv[1])), H).serve_forever()
'''
CARRIER_PORT = 8080


class SeqProber(ur.Prober):
    """ur.Prober with a sequence number in a header of every request, so a record can be matched to the probe that made it."""

    def __init__(self, *a, **kw):
        super().__init__(*a, **kw)
        self.seq = 0
        self.answers: list[tuple[int, float, object]] = []

    def run(self):
        while not self.stop.is_set():
            t = time.time()
            self.seq += 1
            seq = self.seq
            try:
                c = http.client.HTTPConnection('127.0.0.1', self.port, timeout=5)
                c.request(self.method, self.path, body=self.body, headers={**self.headers, 'X-Probe-Seq': str(seq)})
                r = c.getresponse(); r.read()
                self.results.append((t, r.status)); self.answers.append((seq, t, r.status))
                c.close()
            except Exception as exc:  # noqa: BLE001
                self.results.append((t, type(exc).__name__)); self.answers.append((seq, t, type(exc).__name__))
            self.stop.wait(max(0, 0.25 - (time.time() - t)))

    def unexpected(self) -> list:
        return [(s, round(t - self.answers[0][1], 1), a) for s, t, a in self.answers if a != 200]


class FabricPool(ur.Pool):
    """site.env, install.sh steps, gateway-fabric, keeper and the stand-in Fabric of one WanbExpress pool published by Fabric."""

    def __init__(self, work: Path, tag: str, host_ip: str, logd_port: int, carrier_port: int, pdp_port: int):
        super().__init__(work, 'wanbexpress', 'egress')
        self.pool_name = f'fo-{tag}'
        names = ('callers', 'readback', 'staging', 'metrics', 'fabric', 'authz')
        self.ports = dict(zip(names, rig.free_ports(len(names))))
        self.host_ip, self.logd_port, self.carrier_port, self.pdp_port = host_ip, logd_port, carrier_port, pdp_port
        self.caller_host = CALLER_HOST
        self.fabric: subprocess.Popen | None = None
        self.client_dir = work / 'fabric-client'
        self.csr = work / 'fabric-client.csr'
        self.client_key = work / 'fabric-client.key'
        self.site_keys: dict[str, str] = {}
        self.F = self.root / 'fabric'
        self.generation_seen = 0

    # ------------------------------------------------------------------ site.env
    def write_site(self, **changes):
        """The host's site.env for this pool; `changes` set (value) or remove (None) keys on top of what is there."""
        if not self.site_keys:
            self.site_keys = {
                'ROOT': str(self.root), 'RUN_USER': USER, 'POOL_NAME': self.pool_name, 'CARRIER': 'wanbexpress', 'ISSUER': ISSUER, 'CALLER_HOST': CALLER_HOST,
                'CALLERS_LISTEN': f"127.0.0.1:{self.ports['callers']}", 'READBACK_PORT': str(self.ports['readback']), 'STAGING_PORT': str(self.ports['staging']),
                'KEEPER_METRICS_LISTEN': f"127.0.0.1:{self.ports['metrics']}", 'PDP_UPSTREAM': f'{self.host_ip}:{self.pdp_port}', 'JWKS_URL': '', 'EXTRA_COMPOSE': 'carrier.yml',
                'GATEWAY_IMAGE': GATEWAY_IMAGE, 'EGRESS_IMAGE': EGRESS_IMAGE, 'LOGD_ADDR': f'127.0.0.1:{self.logd_port}', 'LOG_POOL': 'wanbexpress',
                'FABRIC_LISTEN': f"127.0.0.1:{self.ports['fabric']}", 'FABRIC_TARGET_ID': TARGET, 'FABRIC_SERVER_NAME': FABRIC_NAME, 'FABRIC_IDENTITY': FABRIC_IDENTITY,
                'FABRIC_AUTHZ_PORT': str(self.ports['authz']), 'FABRIC_CLIENT_DIR': str(self.client_dir), 'FABRIC_CLIENT_CSR': str(self.csr)}
        for k, v in changes.items():
            if v is None:
                self.site_keys.pop(k, None)
            else:
                self.site_keys[k] = v
        self.site.write_text(''.join(f'{k}={v}\n' for k, v in self.site_keys.items()))

    def make_fabric_client(self):
        """Fabric's side of the certificate: a key that stays here and a request (EC P-256, SAN URI = the identity); install.sh `fabric` signs the request."""
        sh(['openssl', 'genpkey', '-algorithm', 'EC', '-pkeyopt', 'ec_paramgen_curve:P-256', '-out', str(self.client_key)])
        sh(['openssl', 'req', '-new', '-key', str(self.client_key), '-subj', '/CN=fabric-publisher', '-addext', f'subjectAltName=URI:{FABRIC_IDENTITY}', '-out', str(self.csr)])

    def authz_files(self, bundle: Path, jwks: Path, token: str = 'sandbox-developer-token-0123456789'):
        """policy.json, pdp-token and credentials/developer-tokens.json: what the operator puts under authz/ before `config` (README, step 3.2)."""
        a = self.root / 'authz'
        pol = json.loads(sh(['python3', '-I', str(bundle / 'install/mkpolicy.py'), TENANT, CLIENT, 'rehearsal-1', str(bundle / 'providers/policy.example.json'), ACCOUNT]).stdout)
        for row in pol['registered_operations']:
            row['upstream_hostname'], row['port'] = CARRIER_NAME, CARRIER_PORT
        (a / 'policy.json').write_text(json.dumps(pol, indent=1))
        (a / 'pdp-token').write_text('rehearsal-pdp-token\n'); os.chmod(a / 'pdp-token', 0o600)
        src = self.work / 'dev-cred.json'
        src.write_text(json.dumps({'account': ACCOUNT, 'token': token}))
        sh(['python3', '-I', str(bundle / 'install/mktokens.py'), str(src), ACCOUNT, str(a / 'credentials/developer-tokens.json')])
        shutil.copy(jwks, self.root / 'pool/tls/jwks.json')

    # ------------------------------------------------------------------ processes
    def _exec(self, unit: Path, log: Path, env_from_file: bool = False) -> subprocess.Popen:
        text = unit.read_text()
        cwd = re.search(r'^WorkingDirectory=(.*)$', text, re.M).group(1)
        env = {}
        m = re.search(r'^EnvironmentFile=(.*)$', text, re.M)
        if m:
            env = dict(l.split('=', 1) for l in Path(m.group(1)).read_text().splitlines() if '=' in l)
        m = re.search(r'^ExecStart=(.*?)(?=^[A-Z]\w+=|\Z)', text, re.S | re.M)
        line = re.sub(r'\$\{(\w+)\}', lambda x: env[x.group(1)], m.group(1).replace('\\\n', ' '))
        argv = shlex.split(line)
        if argv[0] == '/usr/bin/env':
            argv = argv[1:]
        return subprocess.Popen(argv, cwd=cwd, env=dict(os.environ, **env), stdout=open(log, 'ab'), stderr=subprocess.STDOUT)

    def start_fabric_proc(self, units_dir: Path):
        self.fabric = self._exec(units_dir / f'{self.pool_name}-fabric.service', self.work / 'gateway-fabric.log')
        self.wait_fabric()

    def stop_fabric_proc(self):
        if self.fabric and self.fabric.poll() is None:
            self.fabric.terminate()
            try:
                self.fabric.wait(timeout=30)
            except subprocess.TimeoutExpired:
                self.fabric.kill()
        self.fabric = None

    def wait_fabric(self, seconds=30):
        end = time.time() + seconds
        while time.time() < end:
            try:
                socket.create_connection(('127.0.0.1', self.ports['fabric']), timeout=1).close()
                return
            except OSError:
                time.sleep(0.2)
        raise RuntimeError('gateway-fabric did not listen:\n' + (self.work / 'gateway-fabric.log').read_text(errors='replace')[-1500:])

    def start_keeper(self, units_dir: Path):
        self.keeper = self._exec(units_dir / f'{self.pool_name}-keep.service', self.work / f'{self.name}.keeper.log')

    def down(self):
        self.stop_fabric_proc()
        super().down()

    # ------------------------------------------------------------------ the stand-in Fabric
    def _conn(self, timeout=60) -> http.client.HTTPConnection:
        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
        ctx.minimum_version = ssl.TLSVersion.TLSv1_2
        ctx.load_verify_locations(cafile=str(self.F / 'tls/endpoint-ca.crt'))
        ctx.load_cert_chain(str(self.client_dir / 'fabric-client.crt'), str(self.client_key))
        sock = socket.create_connection(('127.0.0.1', self.ports['fabric']), timeout=timeout)
        tls = ctx.wrap_socket(sock, server_hostname=FABRIC_NAME)
        conn = http.client.HTTPConnection('127.0.0.1', self.ports['fabric'], timeout=timeout)
        conn.sock = tls
        return conn

    def fabric_request(self, method: str, path: str, body: bytes | None = None):
        try:
            c = self._conn()
            c.request(method, path, body=body, headers={'Accept': 'application/json', **({'Content-Type': 'application/json'} if body else {})})
            r = c.getresponse(); raw = r.read(); c.close()
            try:
                return r.status, json.loads(raw) if raw else {}
            except json.JSONDecodeError:
                return r.status, {'_raw': raw.decode('utf-8', 'replace')}
        except Exception as exc:  # noqa: BLE001
            return None, {'_error': f'{type(exc).__name__}: {exc}'}

    def pool_base(self) -> dict:
        return json.loads((self.F / 'pool-base.json').read_text())

    def route(self, operation: str, method: str) -> dict:
        for r in self.pool_base()['routes']:
            if r['operation_id'] == operation and r['method'] == method:
                return r
        raise KeyError(operation)

    def envelope(self, route: dict, generation: int, key: str, release: str, approval: str | None = None, **overrides) -> dict:
        provider = self.pool_base()['provider']
        intent = {
            'intent_id': route['intent_id'], 'gateway_pool': 'egress-test', 'traffic_class': 'EGRESS', 'environment': 'TEST', 'provider_id': 'wanbexpress',
            'operation_id': route['operation_id'], 'logical_path': route['logical_path'], 'allowed_methods': [route['method']],
            'upstream_hostname': provider['upstream_host'], 'upstream_port': provider['upstream_port'], 'upstream_sni': provider['upstream_host'],
            'authz_profile': route['authz_profile'], 'approval_ref': approval or route['approval_ref'], 'expected_generation': generation,
            'contract_ref': 'consumer-api-wanbexpress-v1', 'credential_binding_ref': provider['credential_binding_ref'], 'redirect_policy': 'DENY',
            'upstream_tls': route['upstream_tls'], 'provider_account_strategy': 'GATEKEEPER_DECISION_BINDING', 'transport': 'HTTP', 'policy_bundle_ref': route['policy_bundle_ref']}
        intent.update(overrides)
        return {'idempotency_key': key, 'release_ref': release, 'target_id': TARGET, 'intent': intent}

    def state(self) -> dict:
        p = self.F / 'state/state.json'
        return json.loads(p.read_text()) if p.exists() else {}

    def publish(self, route: dict, key: str, release: str, approval: str | None = None, seconds=60, **overrides):
        """One Fabric publish: POST the intent at the current generation, wait for its end state. Returns (http status, body, end state view)."""
        env = self.envelope(route, self.state().get('generation', 0), key, release, approval, **overrides)
        status, body = self.fabric_request('POST', '/v1/route-intents', json.dumps(env, separators=(',', ':')).encode())
        view: dict = {}
        if status == 202:
            end = time.time() + seconds
            while time.time() < end:
                st, v = self.fabric_request('GET', f"/v1/route-intents/{route['intent_id']}/status")
                if st == 200 and v.get('state') in TERMINAL:
                    view = v
                    break
                time.sleep(0.2)
        return status, body, view

    # ------------------------------------------------------------------ the carrier path, as a caller
    def token(self, keys: rig.Keys, valid=True) -> str:
        return keys.token(subject=CLIENT, tenant=TENANT, iss=ISSUER, aud=AUDIENCE, valid=valid)

    def call(self, keys: rig.Keys, method: str, path: str, body: bytes | None = None, extra: dict | None = None, valid=True) -> int:
        h = {'Host': CALLER_HOST, 'Authorization': 'Bearer ' + self.token(keys, valid), 'X-Provider-Account': ACCOUNT, 'Accept': 'application/json', **(extra or {})}
        if body is not None:
            h['Content-Type'] = 'application/json'
        return ur.http_call(self.ports['callers'], method, path, h, body)[0]

    def prober(self, keys: rig.Keys) -> SeqProber:
        h = {'Host': CALLER_HOST, 'Authorization': 'Bearer ' + self.token(keys), 'X-Provider-Account': ACCOUNT, 'Accept': 'application/json'}
        q = SeqProber(self.ports['callers'], '/providers/wanbexpress/v1/whoami', h, 'GET')
        q.start()
        return q

    def config_text(self) -> str:
        return (self.root / 'pool/config/config.yaml').read_text()

    def live(self) -> dict:
        t = self.config_text()
        return {'sha': __import__('hashlib').sha256(t.encode()).hexdigest()[:12], 'req_id': t.count('req_id'), 'otlp': len(re.findall(r'^ +otlp:', t, re.M)), 'read-back filter': t.count('filter:'),
                'log_via': t.count('log_via'), 'routes': len(re.findall(r'^- name: ', t, re.M))}

    def log_driver(self) -> str:
        return docker('inspect', '-f', '{{.HostConfig.LogConfig.Type}}', f'{self.pool_name}-agentgateway-1').stdout.strip()

    def gateway_id(self) -> str:
        return docker('inspect', '-f', '{{.Id}}', f'{self.pool_name}-agentgateway-1').stdout.strip()[:12]


def keeper_condition(p: ur.Pool) -> dict:
    lines = [json.loads(l) for l in (p.work / f'{p.name}.keeper.log').read_text(errors='replace').splitlines() if l.startswith('{')]
    last = lines[-1] if lines else {}
    rec = last.get('reconcile') or last.get('Reconcile') or {}
    return {'lines': len(lines), 'condition': last.get('condition') or last.get('Condition'), 'reconcile': rec.get('outcome') or rec.get('Outcome')}
