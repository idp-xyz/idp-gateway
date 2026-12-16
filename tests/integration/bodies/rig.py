"""Shared pieces of the ADR-0033 work-package-1 suites: the locked gateway binary, the Go binaries built from this tree, a loopback
gateway made from the compiler's own output, stand-in carriers, a forwarder that does what docker's syslog driver does, and gateway-logd.

Nothing here touches Gatekeeper, docker, the host or a real carrier. Ports are taken from the kernel (never 27611-27679 or 19290-19330).

The syslog path is real up to docker: the gateway's stdout lines are sent as RFC 5424 datagrams, chunked at 16384 bytes like the driver does
(ADR-0033 fact 21), to a real gateway-logd over UDP on ::1. It is ::1, not 127.0.0.1, on purpose: on the development machine
127.0.0.1 drops datagrams over 1472 bytes (ADR-0033 fact 20), which is a property of that machine's network mode, not of the product.
"""
from __future__ import annotations

import base64, datetime, hashlib, json, os, secrets, signal, socket, subprocess, sys, threading, time, http.client
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[3]
LOCK = ROOT / 'deploy/agentgateway/agentgateway.lock.json'
GO = '/usr/local/go/bin/go'
REAL_SIZED_PAD = 300         # extra claim characters that bring a test token to the size of a real Gatekeeper one (payload about 700 characters)
BIGGER_THAN_ANY_BUDGET = 2400  # payload about 3300 characters: over every syslog budget
CHUNK = 16384  # what docker's syslog driver puts in one datagram (domain.ChunkBytes)


def die(message: str):
    raise SystemExit(f'FAIL: {message}')


def free_port() -> int:
    with socket.socket() as s:
        s.bind(('127.0.0.1', 0))
        return s.getsockname()[1]


def free_ports(n: int) -> list[int]:
    """n DIFFERENT ports nobody holds, for a child process that is handed port numbers. They come from 30000-32500, below the kernel's ephemeral range
    (32768 and up, or 44620-48715 here): a port from `bind(0)` can be taken by another process's OUTGOING connection between the pick and the child's
    bind (Address already in use under load), and n calls of free_port() can return the same port twice (a gateway whose listen and admin addresses are
    equal does not start). All the sockets stay open until every port is chosen."""
    import random
    held, ports = [], []
    try:
        while len(ports) < n:
            port = random.randint(30000, 32500)
            if port in ports:
                continue
            s = socket.socket()
            try:
                s.bind(('127.0.0.1', port))
            except OSError:
                s.close()
                continue
            held.append(s)
            ports.append(port)
        return ports
    finally:
        for s in held:
            s.close()


def pinned_gateway() -> Path:
    lock = json.loads(LOCK.read_text())
    binary = Path.home() / '.local/opt/agentgateway' / lock['version'] / 'agentgateway'
    if not binary.is_file():
        die(f'missing locked binary {binary}')
    if hashlib.sha256(binary.read_bytes()).hexdigest() != lock['sha256']['/app/agentgateway in the linux/amd64 image']:
        die(f'{binary} is not the locked build')
    return binary


def build(work: Path) -> dict[str, Path]:
    """go build the three binaries from this tree (never a stale one)."""
    out = work / 'bin'
    out.mkdir(parents=True, exist_ok=True)
    env = dict(os.environ, PATH=f'{Path(GO).parent}:{os.environ["PATH"]}', CGO_ENABLED='0')
    bins = {}
    for name in ('gateway-control', 'gateway-logd', 'provider-signer', 'digestcli'):
        bins[name] = out / name
        src = f'./tests/integration/bodies/digestcli' if name == 'digestcli' else f'./cmd/{name}'
        r = subprocess.run([GO, 'build', '-o', str(bins[name]), src], cwd=ROOT, env=env, capture_output=True, text=True)
        if r.returncode:
            die(f'go build {name}: {r.stderr}')
    return bins


def compile_config(bins: dict[str, Path], provider: str, work: Path, edit_spec=None) -> dict:
    """The compiler's output for deploy/providers/<provider>/compile-spec.json (optionally edited), parsed."""
    spec = json.loads((ROOT / f'deploy/providers/{provider}/compile-spec.json').read_text())
    if edit_spec:
        edit_spec(spec)
    spec_path = work / f'{provider}-spec.json'
    spec_path.write_text(json.dumps(spec))
    gw, pol = work / f'{provider}-gateway.yaml', work / f'{provider}-policy.json'
    r = subprocess.run([str(bins['gateway-control']), 'compile', '--spec', str(spec_path), '--output-gateway', str(gw), '--output-policy', str(pol),
                        '--agentgateway', str(pinned_gateway()), '--lock-file', str(LOCK)], capture_output=True, text=True)
    if r.returncode or '"native_validated":true' not in r.stdout:
        die(f'compile {provider}: {r.stdout} {r.stderr}')
    return yaml.safe_load(gw.read_text())


def hand_written_config(provider: str) -> dict:
    return yaml.safe_load((ROOT / f'deploy/providers/{provider}/agentgateway.yaml').read_text())


# ---------------------------------------------------------------- keys, tokens, certificates
class Keys:
    def __init__(self, work: Path):
        from cryptography.hazmat.primitives.asymmetric import rsa
        from cryptography.hazmat.primitives import serialization
        self.key = rsa.generate_private_key(public_exponent=65537, key_size=2048)
        self.other = rsa.generate_private_key(public_exponent=65537, key_size=2048)  # signs the "invalid token"
        pub = self.key.public_key().public_numbers()
        b64 = lambda n: base64.urlsafe_b64encode(n.to_bytes((n.bit_length() + 7) // 8, 'big')).rstrip(b'=').decode()
        self.jwks = work / 'jwks.json'
        self.jwks.write_text(json.dumps({'keys': [{'kty': 'RSA', 'kid': 'k1', 'use': 'sig', 'alg': 'RS256', 'n': b64(pub.n), 'e': b64(pub.e)}]}))
        self.pem = self.key.private_bytes(serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption())
        self.other_pem = self.other.private_bytes(serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption())

    def token(self, subject='client-blue', tenant='TENANT-ID-BLUE', valid=True, iss='http://127.0.0.1:27621', aud='idp-egress-gateway', pad=REAL_SIZED_PAD) -> str:
        """pad: characters of extra claims. A real Gatekeeper access token has a 96-character header and a payload over 481 (host, 2026-12-10); the
        default makes ours about as big as that (header 96, payload about 700), `pad=BIGGER_THAN_ANY_BUDGET` gives one that no cap can hold."""
        import jwt
        claims = {'iss': iss, 'aud': aud, 'sub': subject, 'tenant_id': tenant, 'jti': 'jti-' + secrets.token_hex(4), 'exp': int(time.time()) + 3600}
        if pad:
            claims['permissions'] = ''.join(secrets.choice('abcdefghijklmnopqrstuvwxyz:._') for _ in range(pad))
        return jwt.encode(claims, self.pem if valid else self.other_pem, algorithm='RS256', headers={'kid': 'k1'})


def split_jwt(token: str) -> tuple[str, str, str]:
    h, p, s = token.split('.')
    return h, p, s


def make_pki(work: Path) -> None:
    """A CA, a gateway client certificate (SPIFFE id spiffe://idp.test/gateway) and the signer's server certificate, for gateway -> signer mTLS."""
    from cryptography import x509
    from cryptography.x509.oid import NameOID, ExtendedKeyUsageOID
    from cryptography.hazmat.primitives import hashes, serialization
    from cryptography.hazmat.primitives.asymmetric import ec

    def mk(name, san, uri=None, ca=None, cakey=None, is_ca=False, eku=None):
        k = ec.generate_private_key(ec.SECP256R1())
        n = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, name)])
        b = (x509.CertificateBuilder().subject_name(n).issuer_name(ca.subject if ca else n).public_key(k.public_key())
             .serial_number(x509.random_serial_number()).not_valid_before(datetime.datetime(2026, 1, 1)).not_valid_after(datetime.datetime(2035, 1, 1)))
        b = b.add_extension(x509.BasicConstraints(ca=is_ca, path_length=None), critical=True)
        sans = [x509.DNSName(san)] if san else []
        if uri:
            sans.append(x509.UniformResourceIdentifier(uri))
        if sans:
            b = b.add_extension(x509.SubjectAlternativeName(sans), critical=False)
        if eku:
            b = b.add_extension(x509.ExtendedKeyUsage([eku]), critical=False)
        return k, b.sign(cakey or k, hashes.SHA256())

    def save(name, k, c):
        (work / f'{name}.key').write_bytes(k.private_bytes(serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption()))
        (work / f'{name}.crt').write_bytes(c.public_bytes(serialization.Encoding.PEM))

    cak, cac = mk('test-ca', None, is_ca=True)
    save('ca', cak, cac)
    save('gateway', *mk('gateway', None, uri='spiffe://idp.test/gateway', ca=cac, cakey=cak, eku=ExtendedKeyUsageOID.CLIENT_AUTH))
    save('signer', *mk('signer', 'provider-signer.idp.test', ca=cac, cakey=cak, eku=ExtendedKeyUsageOID.SERVER_AUTH))


# ---------------------------------------------------------------- processes
class Procs:
    def __init__(self):
        self.procs: list[subprocess.Popen] = []

    def start(self, argv, log: Path, env=None, **kw) -> subprocess.Popen:
        p = subprocess.Popen(argv, stdout=open(log, 'wb') if log else subprocess.DEVNULL, stderr=subprocess.STDOUT, env=env, **kw)
        self.procs.append(p)
        return p

    def stop(self):
        for p in reversed(self.procs):
            if p.poll() is None:
                p.send_signal(signal.SIGTERM)
        for p in self.procs:
            try:
                p.wait(timeout=8)
            except subprocess.TimeoutExpired:
                p.kill()


def wait_port(port: int, timeout=10.0):
    end = time.time() + timeout
    while time.time() < end:
        with socket.socket() as s:
            s.settimeout(0.2)
            if s.connect_ex(('127.0.0.1', port)) == 0:
                return
        time.sleep(0.1)
    die(f'port {port} did not open')


# ---------------------------------------------------------------- the syslog path
def rfc5424(tag: str, message: bytes, host='devhost') -> bytes:
    ts = datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.%fZ')
    return f'<30>1 {ts} {host} {tag} 1 {tag} - '.encode() + message + b'\n'


class Forwarder:
    """Reads the gateway's stdout and sends each line as docker's syslog driver would: one RFC 5424 datagram per line, a line longer than
    16384 bytes cut into 16384-byte pieces (no marker that more follows). Keeps stdout and every datagram for the searches."""

    def __init__(self, stream, tag: str, logd_port: int, stdout_path: Path):
        self.tag, self.port = tag, logd_port
        self.stdout = bytearray()
        self.datagrams: list[bytes] = []
        self.lines: list[bytes] = []
        self.sock = socket.socket(socket.AF_INET6, socket.SOCK_DGRAM)
        self.path = stdout_path
        self.thread = threading.Thread(target=self._run, args=(stream,), daemon=True)
        self.thread.start()

    def _run(self, stream):
        for line in iter(stream.readline, b''):
            self.stdout += line
            body = line.rstrip(b'\n')
            self.lines.append(body)
            pieces = [body[i:i + CHUNK] for i in range(0, len(body), CHUNK)] or [b'']
            for piece in pieces:
                datagram = rfc5424(self.tag, piece)
                self.datagrams.append(datagram)
                try:
                    self.sock.sendto(datagram, ('::1', self.port))
                except OSError as exc:
                    print('forwarder:', exc, file=sys.stderr)
        self.path.write_bytes(bytes(self.stdout))

    def join(self):
        self.thread.join(timeout=10)


class Logd:
    def __init__(self, bins, work: Path, procs: Procs, pool: str, extra=(), otlp_token: str | None = None):
        self.dir = work / 'logs'
        self.pool, self.work = pool, work
        self.port = free_port()
        with socket.socket(socket.AF_INET6, socket.SOCK_DGRAM) as s:  # a free UDP port on ::1
            s.bind(('::1', 0))
            self.port = s.getsockname()[1]
        self.stderr_path = work / 'logd.stderr'
        self.otlp_port = None
        if otlp_token:
            self.otlp_port = free_port()
            tokens = work / 'otlp-tokens'
            tokens.write_text(f'{pool} {otlp_token}\n')
            tokens.chmod(0o600)
            extra = (*extra, '--otlp-listen', f'127.0.0.1:{self.otlp_port}', '--otlp-tokens-file', str(tokens))
        self.proc = procs.start([str(bins['gateway-logd']), 'serve', '--listen', f'[::1]:{self.port}', '--dir', str(self.dir), '--pools', pool,
                                 '--max-size', '1GiB', '--file-mode', '0640', '--stats-every', '1s', '--alive-every', '1s', *extra], self.stderr_path)
        time.sleep(0.6)

    def stop(self):
        self.proc.send_signal(signal.SIGTERM)
        try:
            self.proc.wait(timeout=8)
        except subprocess.TimeoutExpired:
            self.proc.kill()

    def files(self) -> tuple[bytes, bytes]:
        day = b''.join(p.read_bytes() for p in sorted((self.dir / self.pool).glob('????-??-??.jsonl')))
        bodies = b''.join(p.read_bytes() for p in sorted((self.dir / self.pool).glob('????-??-??.bodies.jsonl')))
        return day, bodies

    def stats(self) -> dict:
        last = {}
        for line in self.stderr_path.read_text(errors='replace').splitlines():
            if line.startswith('{') and '"gateway_logd"' in line:
                last = json.loads(line)
        return last


WINDOW = 5  # a coincidence is a shared run of this many characters: the proofs allow 4 (scheme word plus the 4-character tail the shortening shows)


def grams(text: str) -> set[str]:
    return {text[i:i + WINDOW] for i in range(len(text) - WINDOW + 1)}


class Material:
    """What the proofs of ADR-0033 decision 12 measure is the longest verbatim run of a credential in captured bytes. A random credential can share
    5 consecutive characters with unrelated text by chance (megabytes of captured bytes hold tens of thousands of other 5-character windows: it
    happened in one of three runs, in the sfintl OTLP proofs). The run is therefore made so that it cannot: every random text the TEST puts into the
    run (credentials, the carrier's nonces, tokens, request ids, decision ids) is generated through here and regenerated while it shares a
    5-character window with anything it must not coincide with:

      secret   a protected text (a credential, a token, an AES key, a JWT signature): no window in common with any plain material or with a
               secret of ANOTHER family (the pieces of one credential are one family: the credential contains its token)
      plain    text the test sends that is not protected (JWT headers and payloads, bodies, ids, headers, scheme words, path words): no window in
               common with any secret

    `explain` says, for a window found in the captured bytes, which registered text it belongs to: a window that belongs to registered plain
    material is the test's own bug (this class missed it), one that belongs to nothing registered is text of the gateway or of a carrier mock
    (ids, timestamps) or a real leak: the failure message says which, with the surrounding text, so a leak can be told from a coincidence."""

    def __init__(self):
        self.lock = threading.Lock()
        self.secrets: list[tuple[str, str, set[str]]] = []  # (label, family, windows)
        self.plain: list[tuple[str, set[str]]] = []

    def _clash(self, text: str, family: str | None) -> str | None:
        g = grams(text)
        if family is not None and any(w.isdigit() for w in g):
            return 'decimal numbers (ports, sizes, counters are everywhere in the captured text)'
        for label, windows in self.plain:
            if family is not None and g & windows:
                return label
        for label, fam, windows in self.secrets:
            if (family is None or fam != family) and g & windows:
                return label
        return None

    def fixed(self, label: str, text: str) -> None:
        """Plain text that is not random (a body, a header, a scheme word): secrets are made to avoid it."""
        with self.lock:
            self.plain.append((label, grams(text)))

    def secret(self, label: str, family: str, make, attempts: int = 400) -> str:
        for _ in range(attempts):
            value = make()
            with self.lock:
                if self._clash(value, family) is None:
                    self.secrets.append((label, family, grams(value)))
                    return value
        raise RuntimeError(f'could not make a {label} that shares no {WINDOW}-character window with the other material in {attempts} tries')

    def random_plain(self, label: str, make, attempts: int = 400) -> str:
        for _ in range(attempts):
            value = make()
            with self.lock:
                if self._clash(value, None) is None:
                    self.plain.append((label, grams(value)))
                    return value
        raise RuntimeError(f'could not make a {label} that shares no {WINDOW}-character window with a secret in {attempts} tries')

    def token(self, label: str, make, attempts: int = 400) -> str:
        """A JWT: its header and payload are plain text, its signature a secret of its own family."""
        for _ in range(attempts):
            value = make()
            h, p, sig = value.split('.')
            with self.lock:
                if self._clash(h + '.' + p, None) is None and self._clash(sig, label) is None:
                    self.plain.append((label + ' header and payload', grams(h + '.' + p)))
                    self.secrets.append((f'JWT signature ({label})', label, grams(sig)))
                    return value
        raise RuntimeError(f'could not make a {label} token without a shared window in {attempts} tries')

    def explain(self, window_text: str) -> str:
        """Which registered text does this stretch share a window with?"""
        g = grams(window_text)
        with self.lock:
            for label, windows in self.plain:
                if g & windows:
                    return f'it is also in registered plain material ({label}): a coincidence the generator should have excluded'
            for label, fam, windows in self.secrets:
                if g & windows:
                    return f'it is also in another registered secret ({label})'
        return 'it is in nothing the test registered: text of the gateway or of a stand-in (ids, timestamps), or a real leak'


def longest_run_where(secret: str, corpus: bytes) -> tuple[int, str, int, int]:
    """(length, the run, where it starts in the secret, where it is in the corpus text) of the longest stretch of `secret` found verbatim."""
    text = corpus.decode('utf-8', 'replace')
    best, at = 0, 0
    for i in range(len(secret)):
        j = i + best + 1
        while j <= len(secret) and secret[i:j] in text:
            best, at = j - i, i
            j += 1
    return best, secret[at:at + best], at, (text.find(secret[at:at + best]) if best else -1)


def longest_run(secret: str, corpus: bytes) -> int:
    """The longest stretch of `secret` that appears verbatim in `corpus` (the way m6test.py measured it)."""
    text = corpus.decode('utf-8', 'replace')
    best = 0
    for i in range(len(secret)):
        j = i + best + 1
        while j <= len(secret) and secret[i:j] in text:
            best = j - i
            j += 1
    return best


# ---------------------------------------------------------------- HTTP helpers
def call(port: int, method: str, path: str, body: bytes | None = None, headers: dict | None = None, timeout=20) -> tuple[int, bytes]:
    c = http.client.HTTPConnection('127.0.0.1', port, timeout=timeout)
    c.request(method, path, body=body, headers=headers or {})
    r = c.getresponse()
    data = r.read()
    c.close()
    return r.status, data


def raw_request(port: int, data: bytes) -> bytes:
    s = socket.create_connection(('127.0.0.1', port), timeout=10)
    s.sendall(data)
    out = b''
    try:
        while True:
            chunk = s.recv(65536)
            if not chunk:
                break
            out += chunk
            if b'\r\n\r\n' in out and len(out) > 200:
                break
    except OSError:
        pass
    s.close()
    return out


class Tap:
    """A TCP relay in front of logd's OTLP port that keeps every byte the gateway sends: what leaves the gateway on the OTLP channel."""

    def __init__(self, target_port: int, bind='127.0.0.1', target_host='127.0.0.1'):
        self.target, self.captured, self.target_host, self.posts = target_port, bytearray(), target_host, []
        self.server = socket.socket()
        self.server.bind((bind, 0))
        self.server.listen(16)
        self.port = self.server.getsockname()[1]
        self.lock = threading.Lock()
        threading.Thread(target=self._accept, daemon=True).start()

    def _accept(self):
        while True:
            try:
                c, _ = self.server.accept()
            except OSError:
                return
            threading.Thread(target=self._pump, args=(c,), daemon=True).start()

    def _pump(self, client):
        try:
            up = socket.create_connection((self.target_host, self.target), timeout=30)
        except OSError:
            client.close()
            return

        def back():
            try:
                while (d := up.recv(65536)):
                    client.sendall(d)
            except OSError:
                pass
            finally:
                try: client.shutdown(socket.SHUT_WR)
                except OSError: pass
        threading.Thread(target=back, daemon=True).start()
        try:
            while (d := client.recv(65536)):
                with self.lock:
                    self.captured += d
                    if d.startswith(b'POST '):
                        self.posts.append((time.time(), d[:200].split(b'\r\n')[0]))
                up.sendall(d)
        except OSError:
            pass
        finally:
            try: up.shutdown(socket.SHUT_WR)
            except OSError: pass

    def close(self):
        self.server.close()
