"""ADR-0033 decision 12 (a), (b), (d), one run per carrier: the carrier's real configuration (the compiler's output for its compile spec, and the
hand-written file), the real provider-signer where SF needs it, stand-in carriers, the real gateway-logd behind a docker-like syslog path.

For each run: an accepted request (caller Bearer JWT, carrier credential injected), a request rejected for an invalid token, one rejected by
policy, and one with a repeated Authorization header. Then the same search everywhere the gateway's words can end up: the gateway's
stdout, the raw UDP datagrams, logd's day file, logd's bodies file (and logd's own stderr). For every secret of the run the longest verbatim
run is measured (not a marker looked for): a credential may show its scheme word and a 4-character tail, never more; a JWT's signature
segment shows up zero times while its header and payload are there.

Two further runs, because they are what the mutation checks need to be caught by:
  credhdr  the carrier's spec names a credential_header that is not credential-like by name; the compiler must add it to the list
  hostile  a WanbExpress stand-in that echoes the Authorization header into its answer body: the gateway does not scan bodies (ADR-0033
           fact 13), so the echoed credential IS in the gateway's stdout and the datagrams (the test says so, it is the known limitation),
           and it must NOT be in logd's files (logd's guard, decision 5).
"""
from __future__ import annotations

import base64, json, re, secrets, socket, threading, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import yaml

import rig
from rig import ROOT, die, free_port, call, longest_run, split_jwt

UUID = re.compile(rb'[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}')
STAMP = re.compile(rb'\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)?')
HOST = {'Host': 'egress-api.idp.test'}
TAG_POOL = 'egress-test'


class Stub:
    """gateway-authz as the gateway sees it: allow, hand out the carrier credential in the Authorization response header, or refuse."""

    def __init__(self, make_credential, mat=None):
        self.make_credential, self.creds, self.deny_next = make_credential, [], False
        self.mat = mat
        stub = self

        class H(BaseHTTPRequestHandler):
            protocol_version = 'HTTP/1.1'

            def log_message(self, *a):
                pass

            def go(self):
                n = int(self.headers.get('content-length') or 0)
                self.rfile.read(n)
                if stub.deny_next:
                    stub.deny_next = False
                    body = b'denied by policy'
                    self.send_response(403)
                    self.send_header('content-length', str(len(body)))
                    self.end_headers()
                    self.wfile.write(body)
                    return
                credential = stub.make_credential()
                stub.creds.append(credential)
                self.send_response(200)
                self.send_header('authorization', credential)
                self.send_header('x-idp-decision-id', stub.mat.random_plain('decision id', lambda: 'dec-' + secrets.token_hex(4)) if stub.mat else 'dec-' + secrets.token_hex(4))
                self.send_header('content-length', '0')
                self.end_headers()

            do_GET = do_POST = do_DELETE = do_PUT = go

        self.port = free_port()
        self.server = ThreadingHTTPServer(('127.0.0.1', self.port), H)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def stop(self):
        self.server.shutdown()


HOSTILE = '''
import sys, json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def log_message(self, *a): pass
    def go(self):
        n = int(self.headers.get("content-length") or 0); b = self.rfile.read(n)
        out = json.dumps({"Succeeded": False, "echo_authorization": self.headers.get("Authorization"), "echo_headers": dict(self.headers)}).encode()
        self.send_response(200); self.send_header("content-type", "application/json"); self.send_header("content-length", str(len(out)))
        self.end_headers(); self.wfile.write(out)
    do_GET = do_POST = do_DELETE = go
ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
'''


def wanb_body(ref: str) -> bytes:
    return json.dumps({
        'ReferenceId': ref, 'ShippingAddress': {'Company': 'Company', 'Street1': 'Street1', 'City': 'City', 'CountryCode': 'GB', 'Postcode': 'NW1 6XE',
                                                'Contacter': 'Jon Snow', 'Tel': '134567890', 'Email': ''},
        'WeightInKg': 1.2, 'ItemDetails': [{'GoodsId': 'GoodsId', 'GoodsTitle': 'GoodsTitle', 'DeclaredNameCn': '品名测试', 'Quantity': 2}],
        'Notes': 'Test', 'AutoConfirm': False}).encode()


def sf_body(order: str) -> bytes:
    return json.dumps({
        'apiUsername': 'user1', 'customerOrderNo': order, 'platformOrderId': order, 'parcelQuantity': 1,
        'receiverInfo': {'address': '928 MADISON ST', 'contact': 'Kacey Russell', 'country': 'US', 'phoneNo': '3463079643'},
        'parcelInfoList': [{'cName': '孕妇上衣', 'name': 'Maternity Shirt', 'quantity': 1}]}, ensure_ascii=False).encode()


class Run:
    """One carrier, one variant. `source` is 'compiled' (the compiler's output for the tree under test) or 'file' (the hand-written file)."""

    def __init__(self, bins, work: Path, provider: str, source: str, variant: str = 'standin'):
        self.bins, self.provider, self.source, self.variant = bins, provider, source, variant
        self.name = f'{provider}-{variant}-{source}'
        self.work = work / self.name
        self.work.mkdir(parents=True)
        self.procs = rig.Procs()
        self.results: dict[str, tuple[int, bytes]] = {}
        self.secrets: list[tuple[str, str, int]] = []  # label, value, longest verbatim run allowed
        self.jwts: dict[str, str] = {}
        self.mat = rig.Material()  # every random text of this run is made so that it shares no 5-character window with a secret (see rig.Material)

    # ---- set-up
    def start(self):
        w, p = self.work, self.provider
        rig.make_pki(w)
        self.keys = rig.Keys(w)
        mat = self.mat
        for label, text in (('Host header', HOST['Host']), ('content type', 'application/json'), ('scheme words', 'Hc-OweDeveloper Sf-OpenApi Bearer Basic'),
                            ('carrier paths', '/providers/wanbexpress/v1/parcels /providers/sfintl/v1/orders'), ('pool name', TAG_POOL),
                            ('wanbexpress body', wanb_body('IDPGW-0033-')), ('sfintl body', sf_body('ORD')),
                            ('repeated bodies', wanb_body('IDPGW-REP') + sf_body('ORDREP')), ('repeated Authorization request', 'Authorization: Bearer Content-Type: application/json Content-Length Connection: close')):
            mat.fixed(label, text)
        mock_port = free_port()
        self.signer_port = free_port()
        scheme = 'Hc-OweDeveloper' if p == 'wanbexpress' else 'Sf-OpenApi'
        self.scheme = scheme
        self.admin = 'adm'
        if self.variant == 'hostile':
            (w / 'hostile.py').write_text(HOSTILE)
            self.procs.start(['python3', str(w / 'hostile.py'), str(mock_port)], w / 'carrier.log')
        elif p == 'wanbexpress':
            self.account = 'ACCT-BLUE'
            mat.fixed('account', self.account)
            self.token = mat.secret('configured carrier token', 'carrier', lambda: 'TOK-' + secrets.token_hex(10))
            (w / 'state.json').write_text(json.dumps({'admin_secret': 'adm', 'accounts': {f'{self.account};{self.token}': self.account}}))
            self.procs.start(['python3', str(ROOT / 'tests/integration/wanbexpress/mock_wanbexpress.py'), '--port', str(mock_port), '--state', str(w / 'state.json')], w / 'carrier.log')
        else:
            self.app_key = mat.secret('appKey', 'sf-credential', lambda: 'APPKEY-' + secrets.token_hex(4).upper())
            self.app_secret = mat.secret('appSecret', 'sf-app-secret', lambda: 'APPSECRET-' + secrets.token_hex(8))
            self.aes = mat.secret('AES key', 'sf-credential', lambda: base64.b64encode(secrets.token_bytes(32)).decode().rstrip('=')[:43])
            (w / 'state.json').write_text(json.dumps({'admin_secret': 'adm', 'token_lifetime_seconds': 7200,
                                                      'apps': [{'app_key': self.app_key, 'app_secret': self.app_secret, 'encoding_aes_key': self.aes, 'api_username': 'user1'}]}))
            self.procs.start(['python3', str(ROOT / 'tests/integration/sfintl/mock_sfintl.py'), '--port', str(mock_port), '--state', str(w / 'state.json')], w / 'carrier.log')
        rig.wait_port(mock_port)
        self.mock_port = mock_port
        if p == 'sfintl':
            # the carrier stand-in issues the access token: ask again while it shares a window with anything it must not
            self.access_token = mat.secret('access token', 'sf-credential', lambda: json.loads(call(mock_port, 'GET', f'/openapi/api/token?appKey={self.app_key}&appSecret={self.app_secret}')[1])['apiResultData']['accessToken'])
            self.procs.start([str(self.bins['provider-signer']), '--listen', f'127.0.0.1:{self.signer_port}', '--tls-cert', str(w / 'signer.crt'), '--tls-key', str(w / 'signer.key'),
                              '--client-ca', str(w / 'ca.crt'), '--gateway-identity', 'spiffe://idp.test/gateway', '--carrier-url', f'http://127.0.0.1:{mock_port}/openapi/api/dispatch'], w / 'signer.log')
            rig.wait_port(self.signer_port)

        def credential():
            # the pieces that change from one credential to the next are made through the registry too (the hostile run has no configured ones)
            if p == 'wanbexpress':
                token = getattr(self, 'token', None) or mat.secret('hostile carrier token', 'carrier', lambda: 'TOK-HOSTILE-' + secrets.token_hex(6))
                nonce = mat.secret('carrier nonce', 'carrier', lambda: 'nonce' + secrets.token_hex(6))
                return f'{scheme} {getattr(self, "account", "ACCT-BLUE")};{token};{nonce}'
            return f'{scheme} {getattr(self, "app_key", "APPKEY-X")};{getattr(self, "access_token", "auth_hostile_" + secrets.token_hex(8))};{getattr(self, "aes", "AES" + secrets.token_hex(20))}'

        self.stub = Stub(credential, mat)
        self.otlp_token = mat.random_plain('OTLP path token', lambda: secrets.token_urlsafe(24)) if self.variant == 'otlp' else None
        self.logd = rig.Logd(self.bins, w, self.procs, TAG_POOL, otlp_token=self.otlp_token)
        self.tap = rig.Tap(self.logd.otlp_port) if self.otlp_token else None
        cfg = self.config()
        (w / 'gateway.yaml').write_text(yaml.safe_dump(cfg, sort_keys=False, allow_unicode=True))
        gw_env = {'PATH': '/usr/bin:/bin', **getattr(self, 'gw_env_extra', {})}
        import subprocess
        self.gateway = subprocess.Popen([str(rig.pinned_gateway()), '-f', str(w / 'gateway.yaml')], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, env=gw_env)
        self.procs.procs.append(self.gateway)
        self.forwarder = rig.Forwarder(self.gateway.stdout, f'{TAG_POOL}.agentgateway', self.logd.port, w / 'gateway.stdout')
        rig.wait_port(self.gw_port, 15)
        time.sleep(0.5)

    def config(self) -> dict:
        w, p = self.work, self.provider
        def edit(spec):
            if self.variant == 'credhdr':
                spec['provider']['credential_header'] = 'x-carrier-access'
            if self.tap:
                spec['pool']['bodies_otlp'] = {'host': f'127.0.0.1:{self.tap.port}', 'path': f'/otlp/{TAG_POOL}/{self.otlp_token}'}
        cfg = rig.compile_config(self.bins, p, w, edit) if self.source == 'compiled' else rig.hand_written_config(p)
        self.gw_port, a, s, r = rig.free_ports(4)
        cfg['config'].update(adminAddr=f'127.0.0.1:{a}', statsAddr=f'127.0.0.1:{s}', readinessAddr=f'127.0.0.1:{r}')
        cfg['frontendPolicies'].pop('networkAuthorization')
        cfg['gateways'].pop('read-back')
        cfg['routes'] = [x for x in cfg['routes'] if x['name'] != 'read-back']
        gateway = cfg['gateways'][next(k for k in cfg['gateways'])]
        gateway['port'] = self.gw_port
        gateway['jwtAuth']['jwks']['file'] = str(self.keys.jwks)
        for route in cfg['routes']:
            ext = route['policies']['extAuthz']
            ext['host'] = f'127.0.0.1:{self.stub.port}'
            ext['policies'].pop('backendTLS', None)
            for b in route['backends']:
                if p == 'sfintl' and self.variant != 'hostile':
                    b['host'] = f'127.0.0.1:{self.signer_port}'
                    b['policies']['backendTLS'].update(cert=str(w / 'gateway.crt'), key=str(w / 'gateway.key'), root=str(w / 'ca.crt'))
                else:
                    b['host'] = f'127.0.0.1:{self.mock_port}'
        return cfg

    # ---- the four requests
    def create(self, headers, body=None):
        if self.provider == 'wanbexpress':
            return call(self.gw_port, 'POST', '/providers/wanbexpress/v1/parcels', body or wanb_body('IDPGW-0033-' + self.mat.random_plain('reference id', lambda: secrets.token_hex(3))), {**HOST, 'Content-Type': 'application/json', **headers})
        return call(self.gw_port, 'POST', '/providers/sfintl/v1/orders', body or sf_body('ORD' + self.mat.random_plain('order id', lambda: secrets.token_hex(3))), {**HOST, 'Content-Type': 'application/json', **headers})

    def drive(self):
        k = self.keys
        mk = lambda label, **kw: self.mat.token(label, lambda: k.token(**kw))
        good = mk('good')
        self.jwts['good'] = good
        self.results['accepted'] = self.create({'Authorization': 'Bearer ' + good})
        bad = mk('bad', valid=False)
        self.jwts['bad'] = bad
        self.results['invalid-token'] = self.create({'Authorization': 'Bearer ' + bad})
        self.stub.deny_next = True
        self.jwts['policy'] = mk('policy')
        self.results['policy-denied'] = self.create({'Authorization': 'Bearer ' + self.jwts['policy']})
        huge = mk('huge', valid=False, pad=rig.BIGGER_THAN_ANY_BUDGET)
        self.jwts['huge'] = huge
        self.results['oversized-token'] = self.create({'Authorization': 'Bearer ' + huge})
        t1, t2 = mk('rep1'), mk('rep2', subject='client-green')
        self.jwts['rep1'], self.jwts['rep2'] = t1, t2
        path = '/providers/wanbexpress/v1/parcels' if self.provider == 'wanbexpress' else '/providers/sfintl/v1/orders'
        body = wanb_body('IDPGW-REP') if self.provider == 'wanbexpress' else sf_body('ORDREP')
        raw = (f'POST {path} HTTP/1.1\r\nHost: egress-api.idp.test\r\nAuthorization: Bearer {t1}\r\nAuthorization: Bearer {t2}\r\n'
               f'Content-Type: application/json\r\nContent-Length: {len(body)}\r\nConnection: close\r\n\r\n').encode() + body
        reply = rig.raw_request(self.gw_port, raw)
        self.results['repeated-authorization'] = (int(reply.split(b' ', 2)[1]) if reply.startswith(b'HTTP/') else 0, reply)

    def finish(self):
        time.sleep(1.2)
        self.gateway.terminate()
        self.gateway.wait(timeout=10)
        self.forwarder.join()
        want = len([l for l in self.forwarder.lines if b'\trequest ' in l])
        end = time.time() + 8
        while time.time() < end:
            day, _ = self.logd.files()
            if day.count(b'\n') >= want:
                break
            time.sleep(0.2)
        time.sleep(1.2)  # the periodic stats line
        self.logd.stop()
        if self.tap:
            self.tap.close()
        if self.provider == 'sfintl' and self.variant != 'hostile':
            try:
                st, data = call(self.mock_port, 'GET', '/admin/hits', headers={'X-Poc-Admin': 'adm'})
                self.carrier_hits = json.loads(data)['hits']
            except Exception:
                self.carrier_hits = []
        self.procs.stop()
        self.stub.stop()

    # ---- evidence
    def places(self) -> dict[str, bytes]:
        day, bodies = self.logd.files()
        places = {'gateway stdout': bytes(self.forwarder.stdout), 'udp datagrams': b'\n'.join(self.forwarder.datagrams),
                  'logd day file': day, 'logd bodies file': bodies, 'logd stderr': self.logd.stderr_path.read_bytes()}
        if self.tap:
            places['otlp request bytes'] = bytes(self.tap.captured)  # what leaves the gateway on the OTLP channel
        # The gateway's own request ids (uuid4, req_id) are random text that has nothing to do with any credential, and each is in every place several
        # times: a credential that shares 5 characters with one is a coincidence (seen: 2 failures in 10 runs). They are taken out of the measured text;
        # The same for the gateway's timestamps (microsecond digits; seen: 1 failure in 9 runs). Nothing a credential could be written into is a uuid (the shortened values are `****tail [len n]`, JWT parts, cookies, not uuids).
        places = {k: STAMP.sub(b'<time>', UUID.sub(b'<uuid>', v)) for k, v in places.items()}
        # logd's own stderr is numbers (ports, byte limits, counters: seen 1073741824 against a hex token): long digit runs are taken out of it
        places['logd stderr'] = re.sub(rb'\d{5,}', b'<number>', places['logd stderr'])
        return places

    def collect_secrets(self):
        out = self.secrets
        for cred in self.stub.creds:
            out.append(('credential header value', cred, len(self.scheme) + 1 + 4))
            parts = cred.split(' ', 1)[1].split(';')
            if self.provider == 'wanbexpress':
                out += [('carrier token', parts[1], 4), ('carrier nonce', parts[2], 4)]
            else:
                out += [('appKey', parts[0], 4), ('access token', parts[1], 4), ('AES key', parts[2], 4)]
        if self.provider == 'sfintl' and self.variant != 'hostile':
            out.append(('appSecret', self.app_secret, 4))
            for hit in getattr(self, 'carrier_hits', []):
                for name, value in hit.get('headers', []):
                    if name.lower() in ('signature', 'token', 'appkey', 'nonce') and len(value) > 8:
                        out.append((f'carrier-side {name}', value, 4))
        if self.provider == 'wanbexpress' and self.variant == 'standin':
            out.append(('configured carrier token', self.token, 4))
        for label, token in self.jwts.items():
            h, pl, sig = split_jwt(token)
            out.append((f'JWT signature ({label})', sig, 6))
        return out

    def check(self) -> list[str]:
        """The failures of this run, as text. Empty means (a), (b) and (d) hold here."""
        failures: list[str] = []
        got = {k: v[0] for k, v in self.results.items()}
        want_status = {'accepted': {200}, 'invalid-token': {401}, 'policy-denied': {403}, 'oversized-token': {401}}
        for name, ok in want_status.items():
            if got.get(name) not in ok and self.variant != 'credhdr':
                failures.append(f'{name}: status {got.get(name)}, wanted one of {sorted(ok)}')
        places = self.places()
        hostile_expected_in = {'gateway stdout', 'udp datagrams'} if self.variant == 'hostile' else set()
        for label, value, allowed in self.collect_secrets():
            for place, text in places.items():
                run, found, at, pos = rig.longest_run_where(value, text)
                where = f'{found!r} (characters {at}-{at + run} of the secret) found in {place} at ...{text.decode("utf-8", "replace")[max(0, pos - 30):pos + run + 30]!r}...; {self.mat.explain(found)}' if run > allowed else ''
                if label.startswith('JWT signature'):
                    if value in text.decode('utf-8', 'replace'):
                        failures.append(f'(b) {label}: the signature segment appears in {place}')
                    if run > allowed:
                        failures.append(f'(b) {label}: a verbatim run of {run} characters in {place} (allowed {allowed}): {where}')
                    continue
                if self.variant == 'hostile' and place in hostile_expected_in:
                    continue  # the known limitation (the carrier echoed the credential into a body the gateway does not scan), asserted below
                if run > allowed:
                    failures.append(f'(a) {label}: a verbatim run of {run} characters in {place} (allowed {allowed}): {where}')
        # (b) the header and payload of the invalid token ARE there, readable, in the bodies file; the oversized token keeps its header, a cut payload
        # (OTLP: the whole of it) and always ends in the marker
        _, bodies = self.logd.files()
        h, pl, sig = split_jwt(self.jwts['bad'])
        text = bodies.decode()
        if self.variant != 'hostile' and (h not in text or pl not in text):
            failures.append('(b) the invalid token\'s header and payload are not in the bodies file (a real-sized token must survive whole)')
        if self.variant != 'hostile' and sig in text:
            failures.append('(b) the invalid token\'s signature is in the bodies file')
        hh, hp, hs = split_jwt(self.jwts['huge'])
        masked = [m['value'] for line in text.splitlines() for m in json.loads(line)['req']['masked'] if m['name'] == 'authorization' and m['value'].startswith('Bearer ' + hh + '.')]
        masked = [max(masked, key=len)] if masked else masked  # the oversized token's is the longest (the others share its header and the start of its payload)
        if self.variant != 'hostile':
            if len(masked) != 1:
                failures.append(f'(b) the oversized token: {len(masked)} masked values in the bodies file, wanted 1')
            else:
                v = masked[0]
                if not v.endswith('.****') or hs in v or hp[:100] not in v:
                    failures.append(f'(b) the oversized token\'s masked value does not end in the marker or lost its payload start: {v[-60:]!r}')
                if self.variant == 'otlp' and hp not in v:
                    failures.append('(b) on the OTLP channel the whole payload is kept')
                if self.variant != 'otlp' and (hp in v or '...' not in v):
                    failures.append('(b) on the syslog channel an oversized payload is cut and says so')
        # logd must have written one bodies line per request line, with the same req_id
        day, _ = self.logd.files()
        ids = [json.loads(l).get('req_id') for l in day.decode().splitlines()]
        body_ids = [json.loads(l)['req_id'] for l in text.splitlines()]
        if not ids or any(i is None for i in ids) or sorted(ids) != sorted(body_ids):
            failures.append(f'req_id: day file {ids} vs bodies file {body_ids}')
        stats = self.logd.stats()
        lost = {k: v for k, v in stats.get('dropped', {}).items() if k not in ('not_wanted', 'otlp_copy') and v}  # not_wanted: the gateway's start-up lines
        if lost or not stats:
            failures.append(f'logd dropped lines (or printed no stats): {stats.get("dropped")}')
        if self.variant == 'otlp':
            n = len([l for l in self.forwarder.lines if b'\trequest ' in l])
            if len(ids) != len(set(ids)) or len(ids) != n:
                failures.append(f'otlp: {len(ids)} metadata lines ({len(set(ids))} distinct) for {n} requests: a request written twice or lost')
            if stats.get('dropped', {}).get('otlp_copy') != n or stats.get('otlp_records') != n or stats.get('otlp_rejected'):
                failures.append(f'otlp: stats {stats.get("dropped")} records {stats.get("otlp_records")} rejected {stats.get("otlp_rejected")}, wanted {n} copies and {n} records')
        if self.variant == 'hostile':
            # the limitation, in the open: the gateway does not scan bodies, so stdout and the datagrams hold the echoed credential
            cred = self.stub.creds[0] if self.stub.creds else ''
            for place in hostile_expected_in:
                if longest_run(cred, places[place]) < len(cred) - 2:
                    failures.append(f'hostile: expected the echoed credential in {place} (it is the known limitation); the test cannot see it')
            for place in ('logd day file', 'logd bodies file'):
                if longest_run(cred, places[place]) > len(self.scheme) + 5:
                    failures.append(f'(c) the echoed credential survives in {place}')
            if '[redacted:carrier]' not in text:
                failures.append('(c) logd did not mark the echoed credential')
        if self.variant == 'credhdr':
            line = next((l for l in self.forwarder.lines if b'req_h_masked=' in l and b'x-carrier-access' in l), b'')
            if b'x-carrier-access: ****' not in line and b'x-carrier-access: [hidden' not in line:
                failures.append('credhdr: x-carrier-access is not shown shortened in the gateway\'s line')
        return failures

    def summary(self) -> dict:
        places = self.places()
        worst = {}
        for label, value, allowed in self.collect_secrets():
            if label.startswith('JWT signature'):
                continue
            worst[label] = max(worst.get(label, 0), max(longest_run(value, t) for t in places.values()))
        h, pl, sig = split_jwt(self.jwts['bad'])
        return {'run': self.name, 'statuses': {k: v[0] for k, v in self.results.items()}, 'places': {k: len(v) for k, v in places.items()},
                'longest verbatim run per secret kind': worst,
                'invalid-token signature occurrences': {k: v.decode('utf-8', 'replace').count(sig) for k, v in places.items()},
                'invalid-token header+payload in bodies file': (h in places['logd bodies file'].decode()) and (pl in places['logd bodies file'].decode())}


def material_selftest() -> list[str]:
    """The registry that keeps the run's random texts from coinciding does what it says (a run that cannot see a coincidence would be no better than
    the one that failed at random)."""
    failures = []
    m = rig.Material()
    m.fixed('plain', 'abcdefghij')
    tries = iter(['xxabcdexx', 'yyyyyyyyy'])  # the first shares 'abcde' with the plain material, the second does not
    if m.secret('s', 'fam', lambda: next(tries)) != 'yyyyyyyyy':
        failures.append('material: a secret that shares a 5-character window with plain material was accepted')
    other = iter(['zzyyyyyzz', 'qqqqqqqqq'])  # shares 'yyyyy' with the secret
    if m.random_plain('p', lambda: next(other)) != 'qqqqqqqqq':
        failures.append('material: plain text that shares a window with a secret was accepted')
    if m.secret('same family', 'fam', lambda: 'yyyyyyyyyz') != 'yyyyyyyyyz':
        failures.append('material: the pieces of one family may share windows')
    if 'abcdefghij' not in m.explain('abcde') and 'plain material (plain)' not in m.explain('abcde'):
        failures.append(f'material: explain says {m.explain("abcde")!r}')
    if 'nothing the test registered' not in m.explain('QWERT'):
        failures.append('material: explain does not say a window is unregistered')
    return failures


def run_all(bins, work: Path, only=None, verbose=True) -> list[str]:
    selftest = material_selftest()
    if selftest:
        return selftest
    plan = [('wanbexpress', 'compiled', 'otlp'), ('sfintl', 'compiled', 'otlp'), ('wanbexpress', 'compiled', 'standin'), ('wanbexpress', 'file', 'standin'), ('sfintl', 'compiled', 'standin'), ('sfintl', 'file', 'standin'),
            ('wanbexpress', 'compiled', 'credhdr'), ('wanbexpress', 'compiled', 'hostile')]
    failures: list[str] = []
    for provider, source, variant in plan:
        if only and variant not in only:
            continue
        run = Run(bins, work, provider, source, variant)
        try:
            run.start()
            run.drive()
        finally:
            run.finish()
        problems = run.check()
        if verbose:
            print(json.dumps(run.summary(), ensure_ascii=False, indent=1))
            print(f'{run.name}: {"PASS" if not problems else "FAIL"}')
        failures += [f'{run.name}: {p}' for p in problems]
    return failures
