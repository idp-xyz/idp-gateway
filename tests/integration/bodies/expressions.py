"""What the access-log expressions that the route compiler writes (internal/routecompile/domain/bodylog.go) do on the locked agentgateway 1.7.0,
and what gateway-logd makes of the lines, through the same docker-like syslog path as the carrier proofs (proofs.py).

  masking        the masked-header expression against an independent Python reference of the ADR-0033 decision 4 rules (a fixed table and a
                 fuzz), including a repeated Authorization header (no longer an expression error: the values are joined)
  headers        plain headers keep Idempotency-Key and drop the credential-like ones; a value that is not printable ASCII drops its line
  bodies         the states: recorded, empty, truncated at 2000 characters (1000 or 400 when the text has costlier characters), binary,
                 compressed (request and response), too large (a body over the gateway's 2 MiB buffer: no field, content-length says why),
                 refused before the body was read
  worst-case     the longest line the new fields can make (both bodies, all four header fields) with 800 characters of path, for each cost tier:
                 stored by logd, and under the channel's limit
  split          a line over 16384 bytes is cut by the driver into datagrams; logd counts it as line_split, not malformed, and keeps going
  cost-table     (not with --quick) every Unicode scalar through the gateway: what Rust's Debug escaping of the log string costs in bytes, and that the
                 two character classes the tiers rely on contain nothing costlier than 2 and 4 bytes. This is what the 4000-byte bound rests on;
                 re-run it when the agentgateway version changes.
"""
from __future__ import annotations

import json, random, re, secrets, subprocess, threading, time, gzip
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import yaml

import rig
from rig import ROOT, free_port, call, split_jwt

SCHEMES = ['Bearer', 'Basic', 'Hc-OweDeveloper']  # what the wanbexpress compile spec's whitelist holds
CHANNEL = 16000
PATH_CHARS = 800  # the allowance for the caller-controlled part of the rest of the line (OtherFieldsBytesBudget is 1700)


# ---------------------------------------------------------------- independent reference of the ADR-0033 decision 4 rules
def ref_opaque(c: str) -> str:
    n = len(c)
    if n < 16:
        return f'[hidden, len {n}]'
    return f'****{c[-2:]} [len {n}]' if n < 32 else f'****{c[-4:]} [len {n}]'


JWT = re.compile(r'^eyJ[A-Za-z0-9_-]+[.][A-Za-z0-9_-]+[.][A-Za-z0-9_-]*$')


LIMITS = {'syslog': (200, 740), 'otlp': (4096, 32768)}  # the JWT header and payload characters kept (bodylog.go)


def ref_credential(v: str, channel='syslog') -> str:
    hmax, pmax = LIMITS[channel]
    cut = lambda x, n: x[:n] + '...' if len(x) > n else x
    if v.find(' ') > 0 and v.split(' ')[0] in SCHEMES:
        scheme, cred = v.split(' ')[0], v[v.index(' ') + 1:]
        if JWT.match(cred):
            h, p, _ = cred.split('.')
            return f'{scheme} {cut(h, hmax)}.{cut(p, pmax)}.****'
        return f'{scheme} {ref_opaque(cred)}'
    return ref_opaque(v)


def ref_cookie(v: str) -> str:
    return '; '.join('[hidden]' if '=' not in p else p.split('=', 1)[0] + '=' + ref_opaque(p.split('=', 1)[1]) for p in v.split('; '))


# ---------------------------------------------------------------- the upstream: echoes the body; X-Respond-<name>: <value> becomes a response header
class Upstream:
    def __init__(self):
        class H(BaseHTTPRequestHandler):
            protocol_version = 'HTTP/1.1'

            def log_message(self, *a):
                pass

            def go(self):
                n = int(self.headers.get('content-length') or 0)
                body = self.rfile.read(n) if n else b''
                self.send_response(200)
                for name, value in self.headers.items():
                    if name.lower().startswith('x-respond-'):
                        self.send_header(name[len('x-respond-'):], value)
                self.send_header('content-length', str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            do_GET = do_POST = do_PUT = go

        self.port = free_port()
        self.server = ThreadingHTTPServer(('127.0.0.1', self.port), H)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()


class Pool:
    """The compiled wanbexpress access-log fields on a bare gateway in front of the echo upstream, behind the syslog path and a real logd."""

    def __init__(self, bins, work: Path, name='expr', add_override=None, logd_extra=(), channel='syslog'):
        self.work = work / name
        self.work.mkdir(parents=True)
        self.procs = rig.Procs()
        self.up = Upstream()
        self.channel = channel
        token = secrets.token_urlsafe(24) if channel == 'otlp' else None

        def edit(spec):
            if token:
                spec['pool']['bodies_otlp'] = {'host': '127.0.0.1:19', 'path': f'/otlp/egress-test/{token}'}
        compiled = rig.compile_config(bins, 'wanbexpress', self.work, edit)
        alog = compiled['frontendPolicies']['accessLog']
        add = alog['add']
        self.fields = {k: v for k, v in add.items() if k not in ('authz_decision_id', 'tenant_ref', 'provider_reference_id', 'provider_request_id')}
        self.fields.update(add_override or {})
        alog['add'] = self.fields
        self.logd = rig.Logd(bins, self.work, self.procs, 'egress-test', logd_extra, otlp_token=token)
        if token:
            alog['otlp']['host'] = f'127.0.0.1:{self.logd.otlp_port}'
        self.gw_port = free_port()
        cfg = {'config': {'adminAddr': f'127.0.0.1:{free_port()}', 'statsAddr': f'127.0.0.1:{free_port()}', 'readinessAddr': f'127.0.0.1:{free_port()}'},
               'frontendPolicies': {'accessLog': alog},
               'gateways': {'g': {'port': self.gw_port, 'bindAddress': '127.0.0.1', 'protocol': 'HTTP'}},
               'routes': [{'name': 'up', 'gateways': ['g'], 'backends': [{'host': f'127.0.0.1:{self.up.port}'}]}]}
        (self.work / 'gateway.yaml').write_text(yaml.safe_dump(cfg))
        self.gateway = subprocess.Popen([str(rig.pinned_gateway()), '-f', str(self.work / 'gateway.yaml')], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, env={'PATH': '/usr/bin:/bin'})
        self.procs.procs.append(self.gateway)
        self.fwd = rig.Forwarder(self.gateway.stdout, 'egress-test.agentgateway', self.logd.port, self.work / 'gateway.stdout')
        rig.wait_port(self.gw_port, 15)
        time.sleep(0.4)
        self.sent = 0

    def req(self, method='POST', path='/echo', body=None, headers=None):
        self.sent += 1
        return call(self.gw_port, method, path, body, headers)

    def close(self) -> tuple[list[dict], list[dict], dict]:
        time.sleep(1.0)
        self.gateway.terminate()
        self.gateway.wait(timeout=10)
        self.fwd.join()
        want = len([l for l in self.fwd.lines if b'\trequest ' in l and len(l) < rig.CHUNK])
        end = time.time() + 8
        while time.time() < end and self.logd.files()[0].count(b'\n') < want:
            time.sleep(0.2)
        time.sleep(1.2)
        self.logd.stop()
        self.procs.stop()
        day, bodies = self.logd.files()
        return [json.loads(l) for l in day.decode().splitlines()], [json.loads(l) for l in bodies.decode().splitlines()], self.logd.stats()


def by_case(days, bodies) -> dict[str, dict]:
    """bodies lines keyed by the x-case request header."""
    out = {}
    for rec in bodies:
        case = rec['req']['headers'].get('x-case')
        if case:
            out[case] = rec
    return out


# ---------------------------------------------------------------- suites
def run_all(bins, work: Path, quick=False) -> list[str]:
    failures: list[str] = []
    failures += masking_and_bodies(bins, work, 'syslog')
    failures += masking_and_bodies(bins, work, 'otlp')
    for suite in (worst_case, split_line):
        failures += suite(bins, work)
    if not quick:
        failures += cost_table(bins, work)
    return failures


def masking_and_bodies(bins, work: Path, channel='syslog') -> list[str]:
    f: list[str] = []
    pool = Pool(bins, work, 'masking-' + channel, channel=channel)
    rng = random.Random(33)
    key = rig.Keys(pool.work)
    jwt_a = key.token()
    h, p, s = split_jwt(jwt_a)
    fixed = {
        'jwt': 'Bearer ' + jwt_a,
        'jwt-real-sized': 'Bearer ' + key.token(pad=rig.REAL_SIZED_PAD),
        'jwt-bigger-than-any-budget': 'Bearer ' + key.token(pad=rig.BIGGER_THAN_ANY_BUDGET),
        'wanb': 'Hc-OweDeveloper ACCT-BLUE;TOK-SECRET-0123456789;nonce71af84c33256',
        'short': 'Bearer abc123',
        'mid': 'Bearer abcdefghijklmnopqrst',
        'noscheme': 'SUPERSECRETTOKENWITHOUTSCHEME1234567890',
        'unknown-scheme': 'Negotiate abcdefghijklmnopqrstuvwxyz0123456789',
        'basic': 'Basic dXNlcjpwYXNzd29yZC1sb25nLWVub3VnaA==',
        'jwt-no-sig': 'Bearer ' + h + '.' + p + '.',
        'jwe-like': 'Bearer ' + '.'.join(['eyJhbGciOiJkaXIi'] + ['abcdefghijklmnop'] * 4),
        'trailing': 'Bearer ' + 'x' * 40,
    }
    for _ in range(120):  # fuzz
        n = rng.choice([0, 1, 5, 14, 15, 16, 17, 30, 31, 32, 33, 60, 200])
        body = ''.join(rng.choice('abcdefghijklmnopqrstuvwxyz0123456789-_.+/=;:,') for _ in range(n)).strip()
        scheme = rng.choice(SCHEMES + ['Other', ''])
        v = (scheme + ' ' + body).strip() if scheme else body
        if v:
            fixed[f'fuzz-{len(fixed)}'] = v
    expect = {}
    for case, value in fixed.items():
        pool.req('GET', '/echo', None, {'x-case': case, 'Authorization': value})
        expect[case] = ref_credential(value, channel)
    # other credential-like headers
    cookie = 'sid=abcdefghijklmnopqrstuvwxyz0123456789; theme=dark'
    pool.req('GET', '/echo', None, {'x-case': 'cookie', 'Cookie': cookie, 'X-Api-Key': 'k_live_51Habcdefghijklmnopqrstuvwxyz', 'X-Forwarded-Access-Token': 'FWDTOKENabcdefghijklmnopqrstuvwxyz0123',
                                    'Idempotency-Key': 'idem-key-1', 'X-Plain': 'visible', 'X-Euro': 'caf\u00e9'.encode('latin-1').decode('latin-1'),
                                    'X-Session-Id': 'short'})
    # a repeated Authorization header
    a1, a2 = 'Bearer ' + 'a' * 32, 'Bearer ' + 'b' * 30
    raw = (f'GET /echo HTTP/1.1\r\nHost: x\r\nx-case: repeated\r\nAuthorization: {a1}\r\nAuthorization: {a2}\r\nConnection: close\r\n\r\n').encode()
    pool.sent += 1
    rig.raw_request(pool.gw_port, raw)
    # bodies
    ascii_json = json.dumps({'ReferenceId': 'R1', 'Notes': 'plain'}).encode()
    cases = {
        'ascii': (ascii_json, {}), 'empty': (None, {}), 'cjk': ('{"name":"孕妇上衣 品名测试"}'.encode(), {}), 'emoji': ('{"a":"😀 ok"}'.encode(), {}),
        'long-ascii': (b'a' * 5000, {}), 'long-cjk': (('中' * 5000).encode(), {}), 'binary': (bytes(range(256)), {}), 'invalid-utf8': (b'abc\xff\xfe def', {}),
        'gzip': (gzip.compress(b'{"a":"secret-looking"}'), {'Content-Encoding': 'gzip', 'X-Respond-Content-Encoding': 'br'}),
        'newlines': (b'line1\r\nline2\ttab "q" \\ back', {}),
        'echoed-credential': (b'{"echo":"Hc-OweDeveloper ACCT;TOKEN-SECRET-123;nonceabcdef012"}', {}),
        'echoed-jwt': (('{"token":"' + jwt_a + '"}').encode(), {}),
    }
    for case, (body, extra) in cases.items():
        pool.req('POST', '/echo', body, {'x-case': case, **extra})
    whole = json.dumps({'items': [{'n': i, 'text': 'row %d — 中文 "quoted" <tag> & more' % i} for i in range(14000)]}).encode()  # about 1 MiB
    pool.req('POST', '/echo', whole, {'x-case': 'json-1mib', 'content-type': 'application/json'})
    exact = b'y' * (2 * 1024 * 1024)
    pool.req('POST', '/echo', exact, {'x-case': 'exactly-2mib'})
    big = b'x' * (2 * 1024 * 1024 + 1)
    pool.req('POST', '/echo', big, {'x-case': 'too-large'})
    pool.req('POST', '/echo', ascii_json, {'x-case': 'refused-before-body', 'X-Respond-Content-Length': '0'})
    days, bodies, stats = pool.close()
    recs = by_case(days, bodies)

    # -- masking against the reference
    for case, value in fixed.items():
        rec = recs.get(case)
        if not rec:
            f.append(f'masking: no record for {case}')
            continue
        got = {m['name']: m['value'] for m in rec['req']['masked']}.get('authorization')
        if got != expect[case]:
            f.append(f'masking {case}: {value!r} -> {got!r}, reference says {expect[case]!r}')
        if len(value) > 8 and rig.longest_run(value, json.dumps(rec).encode()) > len('Hc-OweDeveloper ') + 4 and case not in ('jwt', 'jwt-no-sig', 'jwe-like', 'jwt-real-sized', 'jwt-bigger-than-any-budget'):
            f.append(f'masking {case}: too long a verbatim run of the credential in the stored record')
    for name in ('jwt-real-sized', 'jwt-bigger-than-any-budget'):
        val = {m['name']: m['value'] for m in recs[name]['req']['masked']}.get('authorization', '')
        if not val.endswith('.****'):
            f.append(f'{name}: the masked value does not end in the marker: {val[-40:]!r}')
    rec = recs['jwt']
    if s in json.dumps(rec) or h not in json.dumps(rec) or p not in json.dumps(rec):
        f.append('jwt: signature present, or header/payload missing')
    c = recs['cookie']['req']
    masked = {m['name']: m['value'] for m in c['masked']}
    want_cookie = ref_cookie(cookie)
    if masked.get('cookie') != want_cookie or masked.get('x-api-key') != ref_opaque('k_live_51Habcdefghijklmnopqrstuvwxyz') or \
            masked.get('x-forwarded-access-token') != ref_opaque('FWDTOKENabcdefghijklmnopqrstuvwxyz0123') or masked.get('x-session-id') != ref_opaque('short'):
        f.append(f'masking of other credential-like headers: {masked}')
    if c['headers'].get('idempotency-key') != 'idem-key-1' or c['headers'].get('x-plain') != 'visible' or any(k in c['headers'] for k in ('cookie', 'x-api-key', 'x-session-id', 'authorization')):
        f.append(f'plain headers: {c["headers"]}')
    if 'x-euro' in c['headers']:
        f.append('a header value that is not printable ASCII should drop its line')
    rep = recs['repeated']['req']
    got = {m['name']: m['value'] for m in rep['masked']}.get('authorization')
    if got != ref_opaque(a1 + ', ' + a2) and got != ref_credential(a1 + ', ' + a2, channel):
        f.append(f'repeated Authorization: {got!r}')
    if rep['headers_state'] != 'recorded' or any(a in json.dumps(recs['repeated']) for a in ('a' * 12, 'b' * 12)):
        f.append(f'repeated Authorization leaked or lost the headers: {rep}')

    # -- bodies
    def side(case, which='req'):
        return recs[case][which]

    expectations = {
        'ascii': ('recorded', None, ascii_json.decode(), False), 'empty': ('empty', None, None, False),
        'cjk': ('recorded', None, '{"name":"孕妇上衣 品名测试"}', False), 'emoji': ('recorded', None, '{"a":"😀 ok"}', False),
        'long-ascii': ('recorded', None, 'a' * (5000 if channel == 'otlp' else 2000), channel != 'otlp'),
        'long-cjk': ('recorded', None, '中' * (5000 if channel == 'otlp' else 1000), channel != 'otlp'),
        'binary': ('not_recorded', 'binary', None, False), 'invalid-utf8': ('not_recorded', 'binary', None, False),
        'gzip': ('not_recorded', 'compressed', None, False),
        'newlines': ('recorded', None, 'line1\r\nline2\ttab "q" \\ back', False),
        'too-large': ('not_recorded', 'too_large', None, False),
    }
    for case, (state, why, text, trunc) in expectations.items():
        for which in ('req', 'resp'):
            if case == 'gzip' and which == 'resp':
                state_w, why_w = 'not_recorded', 'compressed'  # the answer is declared compressed too (X-Respond-Content-Encoding)
            else:
                state_w, why_w = state, why
            sd = side(case, which)
            if sd['body_state'] != state_w or sd.get('why') != why_w:
                f.append(f'body {case}/{which}: {sd["body_state"]}/{sd.get("why")}, wanted {state_w}/{why_w}')
            elif text is not None and (sd.get('body') != text or sd['body_truncated'] != trunc):
                f.append(f'body {case}/{which}: text/truncation wrong ({len(sd.get("body", ""))} chars, truncated {sd["body_truncated"]})')
    if side('too-large')['body_size'] != len(big):
        f.append(f'too-large: size {side("too-large").get("body_size")}')
    if channel == 'otlp':
        for which in ('req', 'resp'):
            w, e = side('json-1mib', which), side('exactly-2mib', which)
            if w['body_state'] != 'recorded' or w['body'] != whole.decode() or w['body_truncated'] or w['body_size'] != len(whole):
                f.append(f'otlp: the 1 MiB JSON body is not whole in {which}: {w["body_state"]} {len(w.get("body", ""))} of {len(whole)}')
            if e['body_state'] != 'recorded' or e['body'] != exact.decode() or e['body_size'] != 2 * 1024 * 1024:
                f.append(f'otlp: the 2 MiB body is not whole in {which}: {e["body_state"]} {len(e.get("body", ""))}')
    if side('long-ascii')['body_size'] != 5000 or side('long-cjk')['body_size'] != 15000:
        f.append('body_size is not the original size in bytes')
    ref = side('refused-before-body')
    echo = side('echoed-credential')
    if 'Hc-OweDeveloper [redacted:carrier]' not in echo['body'] or 'TOKEN-SECRET' in json.dumps(echo):
        f.append(f'a credential echoed in a body is not marked by the guard: {echo.get("body")}')
    ej = side('echoed-jwt')
    if jwt_a.split('.')[2] in json.dumps(ej) or h not in ej['body']:
        f.append(f'a JWT in a body should keep header and payload and lose the signature: {ej.get("body")}')
    if stats.get('redacted', 0) < 2:
        f.append(f'logd counted {stats.get("redacted")} guard hits, wanted at least 2')
    if stats.get('bodies_kept') != len(bodies) or any(stats.get('bodies_dropped', {}).values()):
        f.append(f'logd stats {stats}')
    print(f'masking/bodies [{channel}]: {len(fixed)} masked-header cases against the reference, {len(expectations)} body cases; ref {ref["body_state"]}')
    return f


def worst_case(bins, work: Path) -> list[str]:
    """The longest line the new fields can make, per cost tier, with 800 characters of path. Stored by logd, under 16000 bytes."""
    f: list[str] = []
    pool = Pool(bins, work, 'worst')
    quote_pad = '"' * 1500                                              # printable ASCII costing 2 bytes per character
    cookie = '; '.join(('"' * 90) + f'{i}=' + 'v' * 20 for i in range(12))    # the masked cookie text keeps the names
    path = '/p' + 'a' * (PATH_CHARS - 2)
    tiers = {
        'tier 1, 2000 quotes (2 bytes each)': ('"' * 2500).encode(),
        'tier 1, 2000 accented letters (2 bytes each)': ('é' * 2500).encode(),
        'tier 2, 1000 chinese characters (3 bytes each)': ('中' * 2500).encode(),
        'tier 2, 1000 emoji (4 bytes each)': ('😀' * 2500).encode(),
        'tier 3, 400 private-use characters (10 bytes each)': ('\U0010fff0' * 2500).encode(),
    }
    for name, body in tiers.items():
        pool.req('POST', path, body, {'x-case': name, 'X-Pad': quote_pad, 'Cookie': cookie, 'X-Respond-X-Pad': quote_pad, 'X-Respond-Set-Cookie': cookie})
    days, bodies, stats = pool.close()
    lines = [l for l in pool.fwd.lines if b'\trequest ' in l]
    longest = max((len(l), l) for l in lines)
    print(f'worst case: {len(lines)} constructed lines, longest {longest[0]} bytes (limit {CHANNEL}); per case ' +
          '; '.join(f'{len(l)}' for l in lines))
    for l in lines:
        if len(l) >= CHANNEL:
            f.append(f'a constructed worst-case line is {len(l)} bytes, over {CHANNEL}')
    if len(days) != len(tiers) or len(bodies) != len(tiers):
        f.append(f'logd stored {len(days)} metadata lines and {len(bodies)} bodies lines of {len(tiers)}; stats {stats}')
    if any(stats.get('dropped', {}).get(k) for k in ('line_split', 'malformed')):
        f.append(f'logd dropped worst-case lines: {stats["dropped"]}')
    for rec in bodies:
        sd = rec['req']
        if sd['body_state'] != 'recorded' or not sd['body_truncated']:
            f.append(f'worst-case body not recorded as truncated text: {sd["body_state"]}')
    return f


def split_line(bins, work: Path) -> list[str]:
    f: list[str] = []
    pool = Pool(bins, work, 'split')
    pool.req('POST', '/ok-before', b'{}', {'x-case': 'before'})
    pool.req('POST', '/' + 'p' * 40000, b'{}', {'x-case': 'giant-path'})  # a line over 16384 bytes: the driver cuts it into datagrams
    pool.req('POST', '/ok-after', b'{}', {'x-case': 'after'})
    days, bodies, stats = pool.close()
    cut = stats.get('dropped', {}).get('line_split', 0)
    pieces = [d for d in pool.fwd.datagrams if len(d) > rig.CHUNK]
    print(f'split: {len(pool.fwd.datagrams)} datagrams, line_split counted {cut}, malformed {stats.get("dropped", {}).get("malformed", 0)}, not_wanted {stats.get("dropped", {}).get("not_wanted", 0)}')
    if cut < 3 or stats.get('dropped', {}).get('malformed'):
        f.append(f'a 40 KB line should be counted as line_split (3 pieces), not malformed: {stats.get("dropped")}')
    kept = {r['req']['headers'].get('x-case') for r in bodies}
    if not {'before', 'after'} <= kept:
        f.append(f'lines around the split one were lost: {kept}')
    return f


def cost_table(bins, work: Path) -> list[str]:
    """Every Unicode scalar through string(): the cost in log bytes, and the two classes the tiers use."""
    f: list[str] = []
    cdir = work / 'cost-compile'
    cdir.mkdir()
    expr = rig.compile_config(bins, 'wanbexpress', cdir)['frontendPolicies']['accessLog']['add']['req_body']
    # the two class regexes of the tiers, read back out of the compiled expression (a.matches("^[..]*$") and b.matches(...)); the CEL text
    # has every backslash doubled
    narrow = re.search(r'a\.matches\("((?:[^"\\]|\\.)*)"\)', expr).group(1).replace('\\\\', '\\')
    wide = re.search(r'b\.matches\("((?:[^"\\]|\\.)*)"\)', expr).group(1).replace('\\\\', '\\')
    unanchored = lambda r: r[1:-2]  # ^[...]*$  ->  [...]: true when ANY character of the text is in the class
    cps = [c for c in range(1, 0x110000) if not 0xD800 <= c < 0xE000]
    chunks = lambda xs: [xs[i:i + 2000] for i in range(0, len(xs), 2000)]
    tok = re.compile(r'\\u\{[0-9a-f]+\}|\\.|.', re.S)
    cost, bad_chunks = {}, 0
    for group, line in zip(chunks(cps), _bare(bins, work, 'cost', {'x': 'string(request.body)'}, chunks(cps))):
        m = re.search(r' x="(.*)"$', line, re.S)
        units = tok.findall(m.group(1)) if m else []
        if len(units) != len(group):
            bad_chunks += 1
            continue
        for c, u in zip(group, units):
            cost[c] = len(u.encode())
    if bad_chunks or len(cost) != len(cps):
        f.append(f'cost table: {bad_chunks} chunks did not line up, {len(cost)} of {len(cps)} scalars measured')
    over2 = [c for c, v in cost.items() if v > 2]
    over4 = [c for c, v in cost.items() if v > 4]
    n_out = _bare(bins, work, 'class-narrow', {'m': f'string(request.body).matches("{_cel(unanchored(narrow))}")'}, chunks(over2))
    w_out = _bare(bins, work, 'class-wide', {'m': f'string(request.body).matches("{_cel(unanchored(wide))}")'}, chunks(over4))
    answered = all(' m=true' in l or ' m=false' in l for l in n_out + w_out) and len(n_out) == len(chunks(over2)) and len(w_out) == len(chunks(over4))
    if not answered:
        f.append('cost table: a class probe gave no answer')
    narrow_leak = any(' m=true' in l for l in n_out)
    wide_leak = any(' m=true' in l for l in w_out)
    if narrow_leak:
        f.append('cost table: the tier-1 class contains a character that costs more than 2 bytes')
    if wide_leak:
        f.append('cost table: the tier-2 class contains a character that costs more than 4 bytes')
    print(f'cost table: {len(cost)} scalars, max cost {max(cost.values(), default=0)} bytes; {len(over2)} cost more than 2 and {len(over4)} more than 4; '
          f'tier-1 class holds none above 2: {not narrow_leak}; tier-2 class holds none above 4: {not wide_leak}')
    return f


def _cel(s: str) -> str:
    return s.replace('\\', '\\\\').replace('"', '\\"')


def _bare(bins, work: Path, name: str, add: dict, groups: list[list[int]]) -> list[str]:
    """A gateway with exactly these access-log fields and the echo upstream; one POST per group (the characters as the body); the stdout lines."""
    d = work / name
    d.mkdir(parents=True)
    up = Upstream()
    port = free_port()
    cfg = {'config': {'adminAddr': f'127.0.0.1:{free_port()}', 'statsAddr': f'127.0.0.1:{free_port()}', 'readinessAddr': f'127.0.0.1:{free_port()}'},
           'frontendPolicies': {'accessLog': {'add': add}}, 'gateways': {'g': {'port': port, 'bindAddress': '127.0.0.1', 'protocol': 'HTTP'}},
           'routes': [{'name': 'up', 'gateways': ['g'], 'backends': [{'host': f'127.0.0.1:{up.port}'}]}]}
    (d / 'gateway.yaml').write_text(yaml.safe_dump(cfg))
    out = open(d / 'stdout', 'wb')
    gw = subprocess.Popen([str(rig.pinned_gateway()), '-f', str(d / 'gateway.yaml')], stdout=out, stderr=subprocess.STDOUT, env={'PATH': '/usr/bin:/bin'})
    try:
        rig.wait_port(port, 15)
        time.sleep(0.4)
        for group in groups:
            call(port, 'POST', '/echo', ''.join(map(chr, group)).encode())
        time.sleep(1.0)
    finally:
        gw.terminate()
        gw.wait(timeout=10)
        out.close()
        up.server.shutdown()
    return [l for l in (d / 'stdout').read_text(errors='replace').splitlines() if '\trequest ' in l]
