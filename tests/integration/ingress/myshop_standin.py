#!/usr/bin/env python3
"""A stand-in for a FastAPI application behind the ingress bridge (myshop), for add_backend_rehearsal.py. Only the standard library: it runs in the
tools image, plain HTTP, on a docker network of its own.

What it is meant to be hard to tell from (what the real application does that a simpler stand-in would not):

* It verifies the bearer token itself: RS256 signature against the JWKS file (any of its keys, picked by kid), `iss`, `aud` and `exp`. A token that was
  stripped, altered, signed by someone else or issued for another audience gets 401 JSON. So "the caller's token reached me byte for byte" is not
  something the test asserts about a header only: a changed token does not work.
* Routing is FastAPI's: a path matches a registered template (a parameter is one segment), a registered path with another method is 405 JSON, an unknown
  path is 404 JSON, and a path registered WITH a trailing slash and asked for without it is 307 with a `Location` built from the `Host` header.
  The routes come from a table the harness writes from the application's OpenAPI document (--routes); the document itself is not kept here.
* Auth comes after routing (unknown paths are 404 even without a token); `--public` paths need no token.
* Three paths do something special for an authorised GET: --large-path answers a JSON body of --large-bytes (a few MiB), --cookie-path answers with
  `Set-Cookie` and `Location` headers, --slow-path waits `?delay=<seconds>` before it answers.

Every request that arrives (whatever the answer) appends one JSON line to --records: method, raw path with the query, header values (Authorization as
"sha256:<hex>" so the file holds no token), the Host header, the body (the first 64 KiB in base64) with its full length and SHA-256, what the token
check said, and the status sent. The line is written and fsynced before the answer goes out, so a reader that has the answer can read the line.
"""
from __future__ import annotations

import argparse
import base64
import hashlib
import json
import os
import re
import socket
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlsplit, parse_qs

LOCK = threading.Lock()
KEEP = 1 << 16
CFG: dict = {}
SHA256_PREFIX = bytes.fromhex('3031300d060960864801650304020105000420')     # DigestInfo of SHA-256


def b64url(text: str) -> bytes:
    return base64.urlsafe_b64decode(text + '=' * (-len(text) % 4))


def load_jwks() -> dict:
    mtime = os.stat(CFG['jwks']).st_mtime
    if CFG.get('jwks_mtime') != mtime:
        doc = json.load(open(CFG['jwks']))
        CFG['keys'] = {k['kid']: (int.from_bytes(b64url(k['n']), 'big'), int.from_bytes(b64url(k['e']), 'big')) for k in doc['keys'] if k.get('kty') == 'RSA'}
        CFG['jwks_mtime'] = mtime
    return CFG['keys']


def verify(header_value: str | None) -> tuple[dict | None, str]:
    """(claims, 'ok') or (None, why)."""
    if not header_value:
        return None, 'no-authorization'
    scheme, _, token = header_value.partition(' ')
    if scheme != 'Bearer' or not token:
        return None, 'not-bearer'
    parts = token.split('.')
    if len(parts) != 3:
        return None, 'not-a-jwt'
    try:
        head = json.loads(b64url(parts[0]))
        claims = json.loads(b64url(parts[1]))
        sig = b64url(parts[2])
    except (ValueError, TypeError):
        return None, 'undecodable'
    if head.get('alg') != 'RS256':
        return None, 'alg'
    key = load_jwks().get(head.get('kid'))
    if not key:
        return None, 'unknown-kid'
    n, e = key
    size = (n.bit_length() + 7) // 8
    if len(sig) != size:
        return None, 'bad-signature'
    em = pow(int.from_bytes(sig, 'big'), e, n).to_bytes(size, 'big')
    digest = hashlib.sha256((parts[0] + '.' + parts[1]).encode('ascii')).digest()
    want = b'\x00\x01' + b'\xff' * (size - 3 - len(SHA256_PREFIX) - len(digest)) + b'\x00' + SHA256_PREFIX + digest
    if em != want:
        return None, 'bad-signature'
    if claims.get('iss') != CFG['issuer']:
        return None, 'issuer'
    aud = claims.get('aud')
    if CFG['audience'] not in (aud if isinstance(aud, list) else [aud]):
        return None, 'audience'
    if not isinstance(claims.get('exp'), (int, float)) or claims['exp'] < time.time():
        return None, 'expired'
    return claims, 'ok'


def template_regex(template: str) -> re.Pattern:
    return re.compile('^' + re.sub(r'\\\{[^/]*?\\\}', '[^/]+', re.escape(template)) + '$')


def route_table(path: str) -> list[tuple[re.Pattern, set[str]]]:
    return [(template_regex(r['template']), {m.upper() for m in r['methods']}) for r in json.load(open(path))]


def large_body() -> bytes:
    if 'large' not in CFG:
        items, size = [], 0
        while size < CFG['large_bytes']:
            item = {'id': len(items), 'name': f'item-{len(items):07d}', 'note': 'x' * 48}
            items.append(item)
            size += len(json.dumps(item)) + 2
        CFG['large'] = json.dumps({'items': items}, separators=(',', ':')).encode()
    return CFG['large']


class Handler(BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'

    def setup(self):
        super().setup()
        # headers and body are two writes: without this a kept-alive client waits for the delayed ACK (40 ms) before the body goes out
        self.connection.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)

    def log_message(self, fmt, *args):
        return

    def handle_any(self):
        length = int(self.headers.get('Content-Length', '0') or '0')
        body, hasher, seen = b'', hashlib.sha256(), 0
        while seen < length:
            chunk = self.rfile.read(min(length - seen, 1 << 16))
            if not chunk:
                break
            if seen < KEEP:
                body += chunk[:KEEP - seen]
            hasher.update(chunk)
            seen += len(chunk)
        parts = urlsplit(self.path)
        path, query = parts.path, parts.query
        matches = [(rx, methods) for rx, methods in CFG['routes'] if rx.match(path)]
        claims, verdict = None, 'not-checked'
        status, headers, payload = 200, [], b''

        def reply(code, doc, extra=()):
            return code, list(extra), json.dumps(doc, separators=(',', ':')).encode()

        if not matches:
            slashed = path + '/'
            if not path.endswith('/') and any(rx.match(slashed) for rx, _ in CFG['routes']):
                location = f'http://{self.headers.get("Host", "")}{slashed}' + (f'?{query}' if query else '')
                status, headers, payload = 307, [('Location', location)], b''
            else:
                status, headers, payload = reply(404, {'detail': 'Not Found'})
        elif self.command not in set().union(*(m for _, m in matches)):
            status, headers, payload = reply(405, {'detail': 'Method Not Allowed'}, [('Allow', ', '.join(sorted(set().union(*(m for _, m in matches)))))])
        else:
            if path in CFG['public']:
                claims, verdict = {}, 'public'
            else:
                claims, verdict = verify(self.headers.get('Authorization'))
            if claims is None:
                status, headers, payload = reply(401, {'detail': 'Could not validate credentials', 'why': verdict}, [('WWW-Authenticate', 'Bearer')])
            elif path == CFG['large_path']:
                status, headers, payload = 200, [('X-Body-Sha256', hashlib.sha256(large_body()).hexdigest())], large_body()
            elif path == CFG['cookie_path']:
                status, headers, payload = reply(200, {'ok': True}, [('Set-Cookie', 'session=rehearsal-session-value; Path=/; HttpOnly'),
                                                                     ('Location', f'http://{self.headers.get("Host", "")}/elsewhere')])
            elif path == CFG['slow_path']:
                delay = float((parse_qs(query).get('delay') or ['0'])[0])
                self.record(body, seen, hasher.hexdigest(), verdict, None)   # the line first: the request has arrived
                time.sleep(delay)
                status, headers, payload = reply(200, {'ok': True, 'slept': delay})
                self.send_answer(status, headers, payload)
                return
            else:
                status, headers, payload = reply(200, {'ok': True, 'method': self.command, 'path': path, 'query': query, 'sub': claims.get('sub'),
                                                      'tenant': claims.get('tenant_id'), 'body_len': seen, 'body_sha256': hasher.hexdigest()})
        self.record(body, seen, hasher.hexdigest(), verdict, status)
        self.send_answer(status, headers, payload)

    def send_answer(self, status, headers, payload):
        self.send_response(status)
        for name, value in headers:
            self.send_header(name, value)
        if 'Location' not in dict(headers) or status != 307:
            self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(payload)))
        self.end_headers()
        if self.command != 'HEAD' and payload:
            self.wfile.write(payload)

    def record(self, body, total, digest, verdict, status):
        headers = {}
        for key, value in self.headers.items():
            key = key.lower()
            if key == 'authorization':
                value = 'sha256:' + hashlib.sha256(value.encode('latin1')).hexdigest()
            headers[key] = headers[key] + '\n' + value if key in headers else value
        row = {'method': self.command, 'path': self.path, 'headers': headers, 'host': self.headers.get('Host'), 'body_b64': base64.b64encode(body).decode(),
               'body_len': total, 'body_sha256': digest, 'token': verdict, 'status': status, 't': time.time()}
        with LOCK:
            with open(CFG['records'], 'a', encoding='utf-8') as handle:
                handle.write(json.dumps(row, ensure_ascii=False, separators=(',', ':')) + '\n')
                handle.flush()
                os.fsync(handle.fileno())

    do_GET = do_POST = do_PUT = do_PATCH = do_DELETE = do_OPTIONS = do_HEAD = handle_any


class Server(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True
    request_queue_size = 128


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument('--port', type=int, default=8000)
    ap.add_argument('--records', required=True)
    ap.add_argument('--jwks', required=True)
    ap.add_argument('--issuer', required=True)
    ap.add_argument('--audience', required=True)
    ap.add_argument('--routes', required=True, help='JSON: [{"template": "/api/v1/x/{id}", "methods": ["get"]}, ...]')
    ap.add_argument('--public', nargs='*', default=['/', '/ping', '/health'])
    ap.add_argument('--large-path', default='')
    ap.add_argument('--large-bytes', type=int, default=4 << 20)
    ap.add_argument('--cookie-path', default='')
    ap.add_argument('--slow-path', default='')
    a = ap.parse_args()
    CFG.update(records=a.records, jwks=a.jwks, issuer=a.issuer, audience=a.audience, routes=route_table(a.routes), public=set(a.public),
               large_path=a.large_path, large_bytes=a.large_bytes, cookie_path=a.cookie_path, slow_path=a.slow_path)
    load_jwks()
    with open(a.records, 'a', encoding='utf-8'):
        pass
    Server(('0.0.0.0', a.port), Handler).serve_forever()


if __name__ == '__main__':
    main()
