#!/usr/bin/env python3
"""Stand-in application for the ingress pool.

Default: speaks HTTPS, requires a client certificate. With --plain: plain HTTP, for
the application behind the backend bridge. Either way it appends one JSON object per
completed HTTP request: method, path, header values, the request body (base64) and, for
TLS, the client certificate. A handshake that fails does not append anything: the
application never saw a request. No request line is written to stderr.

The Authorization value is not written down as it came: the records are scanned for
tokens, and a backend that preserves the caller's token must still be checked byte for
byte, so what is recorded is the SHA-256 of the value ("sha256:<hex>").
"""
from __future__ import annotations

import argparse
import base64
import hashlib
import json
import os
import socket
import ssl
import threading
import time
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

BODY = b'stand-in-ok\n'
LOCK = threading.Lock()
RECORDS = ''
PLAIN = False
LOCATION = 'https://stand-in.ingress.example/moved'
COOKIE = 'standin=1; Path=/'
KEEP = 1 << 16     # 记录里原样留下的请求体前缀
# Behaviours the cases ask for in the query string (the application's own business; the gateway and front pass it on untouched):
#   sleep=<seconds>      answer after this long (the request is recorded first)
#   status=<n>           the status of the answer (default 200)
#   loc=<base64url>      one raw Location header with exactly these bytes; repeat for several; the bytes may hold CR, LF or controls
#   llen=<n>             one Location header: "/" followed by n-1 letters
#   cookie=<base64url>   one raw Set-Cookie header; repeat for several
# Without any of the last four the answer is the fixed one below (Location and Set-Cookie of the constants above).
SPECIAL = ('status', 'loc', 'llen', 'cookie')


def unb64(value: str) -> bytes:
    return base64.urlsafe_b64decode(value + '=' * (-len(value) % 4))


class Handler(BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'

    def setup(self):
        super().setup()
        # headers and body are two writes: without this a kept-alive client waits for the delayed ACK (40 ms) before the body goes out
        self.connection.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)

    def log_message(self, fmt, *args):
        return

    def _record(self, body, total=None, digest=None):
        cert = (self.connection.getpeercert() if not PLAIN else None) or {}
        subject = [f'{key}={value}' for rdn in cert.get('subject', ()) for key, value in rdn]
        sans = [{'kind': kind, 'value': value} for kind, value in cert.get('subjectAltName', ())]
        headers = {}
        for key, value in self.headers.items():
            key = key.lower()
            if key == 'authorization':
                value = 'sha256:' + hashlib.sha256(value.encode('latin1')).hexdigest()
            # 同名头出现两次时两次都留下，用 \n 连起来
            headers[key] = headers[key] + '\n' + value if key in headers else value
        row = {
            'method': self.command,
            'path': self.path,
            'headers': headers,
            'body_b64': base64.b64encode(body).decode(),
            # body_b64 只留前 64 KiB（套件每次都重读整个记录文件，MiB 级的请求体不能整个放进去）；整个请求体的长度与 SHA-256 另记，大请求体的「原样到达」靠它们比。
            'body_len': len(body) if total is None else total,
            'body_sha256': hashlib.sha256(body).hexdigest() if digest is None else digest,
            'tls': PLAIN is False,
            'client_subject': subject,
            'client_sans': sans,
            'sent_headers': ['location', 'set-cookie'],
        }
        line = json.dumps(row, ensure_ascii=False, separators=(',', ':')) + '\n'
        with LOCK:
            with open(RECORDS, 'a', encoding='utf-8') as handle:
                handle.write(line)
                handle.flush()
                os.fsync(handle.fileno())

    def _serve(self):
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
        self._record(body, seen, hasher.hexdigest())
        query = urllib.parse.parse_qs(urllib.parse.urlsplit(self.path).query)
        delay = float(query.get('sleep', ['0'])[0] or 0)
        if delay > 0:
            time.sleep(delay)
        if any(name in query for name in SPECIAL):
            lines = [b'Content-Type: text/plain', b'Content-Length: %d' % (0 if self.command == 'HEAD' else len(BODY))]
            lines += [b'Location: ' + unb64(value) for value in query.get('loc', [])]
            lines += [b'Location: /' + b'a' * (int(value) - 1) for value in query.get('llen', [])]
            lines += [b'Set-Cookie: ' + unb64(value) for value in query.get('cookie', [])]
            status = int(query.get('status', ['200'])[0])
            self.wfile.write(b'HTTP/1.1 %d X\r\n' % status + b'\r\n'.join(lines) + b'\r\n\r\n' + (b'' if self.command == 'HEAD' else BODY))
            self.wfile.flush()
            return
        payload = b'' if self.command == 'HEAD' else BODY
        self.send_response(200)
        self.send_header('Content-Type', 'text/plain')
        self.send_header('Content-Length', str(len(BODY)))
        self.send_header('Location', LOCATION)
        self.send_header('Set-Cookie', COOKIE)
        self.end_headers()
        if payload:
            self.wfile.write(payload)

    def do_GET(self):
        self._serve()

    def do_HEAD(self):
        self._serve()

    def do_POST(self):
        self._serve()

    def do_PUT(self):
        self._serve()

    def do_PATCH(self):
        self._serve()

    def do_DELETE(self):
        self._serve()

    def do_OPTIONS(self):
        self._serve()


class Server(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True

    def handle_error(self, request, client_address):
        # A probe that is not TLS, or a client that rejects this certificate,
        # ends in the handshake. That is not an application request.
        return


def main() -> None:
    global RECORDS, LOCATION, PLAIN
    parser = argparse.ArgumentParser()
    parser.add_argument('--plain', action='store_true')
    parser.add_argument('--cert')
    parser.add_argument('--key')
    parser.add_argument('--client-ca')
    parser.add_argument('--bind', default='0.0.0.0')
    parser.add_argument('--port', type=int, required=True)
    parser.add_argument('--records', required=True)
    parser.add_argument('--location', default=LOCATION)
    args = parser.parse_args()
    RECORDS = args.records
    LOCATION = args.location
    with open(RECORDS, 'a', encoding='utf-8'):
        pass
    PLAIN = args.plain
    server = Server((args.bind, args.port), Handler)
    if not PLAIN:
        if not (args.cert and args.key and args.client_ca):
            parser.error('--cert, --key and --client-ca are required unless --plain')
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.minimum_version = ssl.TLSVersion.TLSv1_2
        context.load_cert_chain(args.cert, args.key)
        context.load_verify_locations(args.client_ca)
        context.verify_mode = ssl.CERT_REQUIRED
        server.socket = context.wrap_socket(server.socket, server_side=True)
    server.serve_forever()


if __name__ == '__main__':
    main()
