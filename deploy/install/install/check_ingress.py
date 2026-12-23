#!/usr/bin/env python3
"""入口池真机检查：对一个已部署的入口池，在宿主机上重复做、并把网关实际的反应记下来。

不是验收通过，也不是压测：它只发有限的几十个请求，把看到的写进证据文件。跑完退出码 0 当且仅当没有一项 fail。
只用标准库（RSA 签名调 openssl 命令，HTTP/2 调 curl）。不打印、不写任何令牌、密钥或凭证；
需要指认一个令牌时只用它的 sha256 的前 12 个十六进制字符。

用法（外部模式，不需要宿主机权限，只发请求）：
  check_ingress.py https://api.idp.xyz \\
      --credentials /path/caller.json --token-url https://gk.idp.xyz/oauth2/token --audience ingress-standin \\
      --other-credentials /path/other.json --other-audience idp-egress-gateway \\
      --second-credentials /path/second-caller.json \\
      --front http://127.0.0.1:28380 --evidence /path/ingress-check-20261203.json

  宿主机模式（另外读替身的记录、池容器的日志和 docker inspect；只读）：
      ... 同上 ... --host-mode --project idp-gateway-pool-ingress \\
      --standin-container idp-gateway-ingress-standin --standin-records /state/records.jsonl \\
      --bundle-dir /opt/idp-gateway/bundle

参数：
  url                 公网的基址（https://api.idp.xyz）。--host 是 Host 头和 TLS 的 SNI，默认取自 url
  --front URL         池的 front（http://127.0.0.1:28380）。给了就把"不是 2xx 的答复"同样发给它一次，
                      用来分清是公网 nginx 还是 front 答的
  --cacert FILE       验公网证书用的 CA 文件（默认用系统的；本机演练用自签证书时才要）
  调用方令牌          --credentials FILE --token-url URL --audience AUD（同 smoke_ingress.py：FILE 里 client.client_id 与
                      client.client_secret，client_credentials 取令牌）；或 --token-file FILE（文件里只有一个令牌，本机试用）
  另一个受众的令牌    --other-credentials/--other-audience（用同一个 --token-url）或 --other-token-file；可不给，
                      不给则"另一个受众的令牌被拒"这一项 skipped
  --jwks-file FILE    签发者的 JWKS；不给就取 <令牌的 iss>/.well-known/jwks.json（HS256 混淆那一项要它）
  --backend KEY       后端 key（默认 standin）；--echo-path /v1/echo、--item-path /v1/items/42、
                      --collection-path /v1/items/ 是它的三条路由（默认是替身的）；--echo-route-id 是回显路由在限流服务
                      日志里的路由 id（默认 standin-echo）
  --host-mode         读替身的记录（docker exec <容器> cat <文件>）、docker logs、docker inspect；需要
                      --project、--standin-container、--standin-records；--bundle-dir 可选（读它的 SOURCE 一行）
  第二个调用方令牌    --second-credentials FILE（同一个 --token-url 与 --audience；FILE 是 gk/onboard_client.py 写的平铺形状，
                      或 smoke_ingress.py 那种 {"client": {...}}）或 --second-token-file FILE；同一租户、同一受众的另一个客户端。
                      可不给，不给则第 10 项 skipped
  --burst N           第 4 项与第 10 项的并发请求数（默认 30，对着"每个调用方 20 个突发"）；0 不做突发（第 10 项的 1、2 两条照做）
  --cooldown S        突发之后等多少秒再做后面的（默认 5；桶 20 个、每秒补 10 个，满桶要 2 秒）
  --query-token-probe 另做"令牌放在 ?access_token= 里"这一项（默认不做，见下）
  --evidence FILE     证据 JSON；独占创建，文件已存在就不写、不跑

退出码：0 没有 fail；1 有 fail；2 参数或前置条件不对（什么也没发）。

只读：宿主机模式只做 docker ps、docker logs、docker inspect、docker image inspect 和 docker exec <替身> cat <记录文件>；
不 kill、不 stop、不 restart、不往池的文件里写、不发布、不写 Gatekeeper。凡是需要多于读的检查都没有放进来，
README（tests/acceptance/ingress-host/README.md）列了哪些没做、为什么。

请求速率：除了第 4 项和第 10 项那两串并发请求，两个请求之间至少隔 0.15 秒（每个调用方每秒补 10 个，这里不超过 7 个）；
第 10 项里第二个调用方那 5 个请求隔 0.1 秒（每秒 10 个，等于补充速率，桶是满的）。
一次运行约两百个请求（含重放给 front 的），不到一分钟；给了第二个调用方令牌再加一个突发和几个请求。

注意：--query-token-probe 会把真令牌放进 URL 的查询串发一次（?access_token=）。网关和公网 nginx 的访问日志都会
连查询串一起记下它（2026-12-03 在开发机上看到）。所以默认不做：在跑着的池上不要为了检查往日志里放一张有效的令牌。

每一项都有编号（C1 到 C10）、它对应的验收行、发了什么、期望什么、看到什么，结论是
  pass      有一个正面的观察支持期望（状态码对、并且宿主机模式下替身确实没收到，等等）
  fail      观察与期望不符，或期望所需的观察做不出来（比如替身的记录读不了）
  recorded  没有固定期望，只记下看到的
  skipped   缺少前置（没给另一个受众或第二个调用方的令牌、不是宿主机模式、curl 不在）

第 10 项（两个调用方）：两个令牌 sub 不同、tenant_id 相同；宿主机模式下各自的请求到替身时带的是各自的 sub；
调用方 1 并发突发的同时调用方 2 每 0.1 秒一个共 5 个，调用方 1 有 429、调用方 2 全是 200，
宿主机模式下限流服务在这个窗口里所有 DENY 行的主体都是调用方 1、refused_by 是 per-caller。
放在第 4 项的突发和它的冷却之后，自己的突发之后也等同样的 --cooldown，两个突发互不占对方的桶。
"""
from __future__ import annotations

import argparse
import base64
import concurrent.futures
import datetime
import hashlib
import hmac
import http.client
import json
import os
import re
import secrets
import shutil
import socket
import ssl
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse
import urllib.request
import warnings

# 握手 TLS 1.1 要把已弃用的版本号写进上下文；这正是要量的东西
warnings.filterwarnings('ignore', category=DeprecationWarning, module=__name__)

RUN_ID = secrets.token_hex(3)
PACE = 0.15
VERSION = 1

# ---------------------------------------------------------------- 秘密的登记与抹除

SECRETS: dict[str, str] = {}   # 值 -> 标签；证据和输出里出现的一律换成 <标签:sha12>


def sha12(value) -> str:
    raw = value if isinstance(value, bytes) else value.encode()
    return hashlib.sha256(raw).hexdigest()[:12]


def secret(value: str, label: str) -> str:
    if value:
        SECRETS[value] = label
    return value


def scrub(text: str) -> str:
    # 先换长的：令牌里可能含另一个登记值的片段
    for value in sorted(SECRETS, key=len, reverse=True):
        text = text.replace(value, f'<{SECRETS[value]}:{sha12(value)}>')
    return text


def say(text: str = '') -> None:
    print(scrub(text), flush=True)


class Stop(Exception):
    pass


# ---------------------------------------------------------------- 目标与传输

class Target:
    """一个可以发请求的地方：公网（https）或池的 front（http）。"""

    def __init__(self, label: str, url: str, host: str | None, cafile: str | None):
        parts = urllib.parse.urlsplit(url)
        if parts.scheme not in ('http', 'https') or not parts.hostname:
            raise Stop(f'{label}: 地址要写成 http(s)://主机[:端口]：{url}')
        self.label = label
        self.tls = parts.scheme == 'https'
        self.connect_host = parts.hostname
        self.port = parts.port or (443 if self.tls else 80)
        default = 443 if self.tls else 80
        self.host = host or (parts.hostname if self.port == default else f'{parts.hostname}:{self.port}')
        self.sni = urllib.parse.urlsplit('//' + self.host).hostname or parts.hostname
        self.cafile = cafile
        self.base = f'{parts.scheme}://{self.host}'

    def context(self, verify: bool = True) -> ssl.SSLContext:
        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
        if verify:
            ctx.load_default_certs()
            if self.cafile:
                ctx.load_verify_locations(self.cafile)
        else:
            ctx.check_hostname = False
            ctx.verify_mode = ssl.CERT_NONE
        return ctx


class TlsConn(http.client.HTTPSConnection):
    """连到 connect_host，但 SNI 与证书核对用 Host 里的名字（本机演练时连的是 127.0.0.1）。"""

    def __init__(self, target: Target, timeout: float):
        super().__init__(target.connect_host, target.port, timeout=timeout, context=target.context())
        self._sni = target.sni

    def connect(self):
        sock = socket.create_connection((self.host, self.port), self.timeout)
        self.sock = self._context.wrap_socket(sock, server_hostname=self._sni)


_pace_lock = threading.Lock()
_last_send = [0.0]


def pace() -> None:
    with _pace_lock:
        wait = _last_send[0] + PACE - time.monotonic()
        if wait > 0:
            time.sleep(wait)
        _last_send[0] = time.monotonic()


def answer(status=None, headers=None, body=b'', error=None, started=None) -> dict:
    return {'status': status, 'headers': headers or {}, 'body': body, 'error': error,
            'ms': round((time.monotonic() - started) * 1000, 1) if started else None}


def http_request(target: Target, method: str, path: str, token: str | None = None, extra=None,
                 body: bytes | None = None, chunks=None, timeout: float = 20, paced: bool = True) -> dict:
    """http.client 发，路径一字不改。extra 是 (名, 值) 的列表，同名可以出现两次；chunks 给了就按分块编码发。"""
    if paced:
        pace()
    started = time.monotonic()
    pairs = [('Host', target.host), ('Connection', 'close')]
    if token is not None:
        pairs.append(('Authorization', 'Bearer ' + token))
    pairs.extend(extra or [])
    conn = TlsConn(target, timeout) if target.tls else http.client.HTTPConnection(target.connect_host, target.port, timeout=timeout)
    try:
        conn.putrequest(method, path, skip_host=True, skip_accept_encoding=True)
        for name, value in pairs:
            conn.putheader(name, value)
        if chunks is not None:
            conn.putheader('Transfer-Encoding', 'chunked')
            conn.endheaders(iter(chunks), encode_chunked=True)
        else:
            if body is not None:
                conn.putheader('Content-Length', str(len(body)))
            conn.endheaders(body)
        return _read_response(conn, started)
    except (OSError, http.client.HTTPException) as exc:
        # 对方在我们还在发请求体时就答了（413）并关了连接：答复可能已经在缓冲里
        try:
            return _read_response(conn, started)
        except (OSError, http.client.HTTPException):
            return answer(error=f'{type(exc).__name__}: {exc}'[:160], started=started)
    finally:
        conn.close()


def _read_response(conn, started) -> dict:
    resp = conn.getresponse()
    data = resp.read(65536)
    headers: dict[str, str] = {}
    for name, value in resp.getheaders():
        name = name.lower()
        headers[name] = headers[name] + ', ' + value if name in headers else value
    return answer(resp.status, headers, data, started=started)


def raw_request(target: Target, payload: bytes, timeout: float = 10, paced: bool = True) -> dict:
    """原始套接字（有 TLS 就套 TLS）：http.client 会拒绝或改写的请求行与头，原样发出去。"""
    if paced:
        pace()
    started = time.monotonic()
    try:
        sock = socket.create_connection((target.connect_host, target.port), timeout)
        if target.tls:
            sock = target.context().wrap_socket(sock, server_hostname=target.sni)
        sock.settimeout(timeout)
        sock.sendall(payload)
        data = b''
        while len(data) < 1 << 17:
            try:
                piece = sock.recv(65536)
            except (socket.timeout, ssl.SSLError, ConnectionResetError):
                break
            if not piece:
                break
            data += piece
        sock.close()
    except OSError as exc:
        return answer(error=f'{type(exc).__name__}: {exc}'[:160], started=started)
    head, _, rest = data.partition(b'\r\n\r\n')
    lines = head.split(b'\r\n')
    match = re.match(rb'HTTP/\d(?:\.\d)? (\d{3})', lines[0] if lines else b'')
    if not match:
        return answer(error='no HTTP status line: ' + repr(data[:60].decode('latin1')), body=data[:200], started=started)
    headers: dict[str, str] = {}
    for line in lines[1:]:
        name, _, value = line.decode('latin1').partition(':')
        name = name.strip().lower()
        headers[name] = headers[name] + ', ' + value.strip() if name in headers else value.strip()
    return answer(int(match.group(1)), headers, rest[:65536], started=started)


def layer_of(ans: dict) -> str:
    """谁答的：从内容上能看出的粗分。公网 nginx 与 front 的错误页一模一样，分不开，要靠 --front 的重放。"""
    status = ans['status']
    if status is None:
        return 'no answer'
    body = ans['body'][:4000].decode('latin1', 'replace').lower()
    if '<center>nginx' in body or ('<html' in body and 'nginx' in body):
        return 'nginx (public or front)'
    # 规格写了 pool.caller_errors: "JSON" 的池（ADR-0038）：front 自己答的错也是 JSON，只有这两个 code 是它自己的，其余是替后面几层改写的
    if re.search(r'^\s*\{"error":\{"code":"(?:api_not_found|body_too_large)"', body):
        return 'nginx (front, JSON errors)'
    if status < 300:
        return 'backend through the pool'
    if ans['headers'].get('x-idp-reason'):
        return 'limiter through the gateway'
    return 'gateway'


def view(ans: dict, front: dict | None = None) -> dict:
    headers = ans['headers']
    body = ans['body'][:80].decode('utf-8', 'replace')
    out = {
        'status': ans['status'], 'error': ans['error'], 'layer': layer_of(ans), 'ms': ans['ms'],
        'content-type': headers.get('content-type'), 'server': headers.get('server'),
        'body': re.sub(r'\s+', ' ', body).strip(),
    }
    if front is not None:
        out['front_status'] = front['status']
        # 请求编号每次不同（ADR-0038），比的时候不算它
        plain = [re.sub(rb'"request_id":"[0-9a-f]{32}"', b'', one['body'])[:300] for one in (front, ans)]
        out['same_as_front'] = front['status'] == ans['status'] and plain[0] == plain[1]
    return {key: value for key, value in out.items() if value not in (None, '')}


# ---------------------------------------------------------------- 令牌

def b64u(raw: bytes) -> str:
    return base64.urlsafe_b64encode(raw).rstrip(b'=').decode()


def unb64u(text: str) -> bytes:
    return base64.urlsafe_b64decode(text + '=' * (-len(text) % 4))


def claims_of(token: str) -> dict:
    try:
        return json.loads(unb64u(token.split('.')[1]))
    except (IndexError, ValueError):
        return {}


def header_of(token: str) -> dict:
    try:
        return json.loads(unb64u(token.split('.')[0]))
    except (IndexError, ValueError):
        return {}


def issue_token(credentials: str, token_url: str, audience: str, cafile: str | None, label: str) -> str:
    with open(credentials, encoding='utf-8') as handle:
        doc = json.load(handle)
    # 两种形状：smoke_ingress.py 那种 {"client": {...}}，和 gk/onboard_client.py 写的平铺的 {"client_id": ..., "client_secret": ...}。
    client = doc.get('client', doc)
    secret(client['client_secret'], label + ' client secret')
    basic = base64.b64encode(f"{client['client_id']}:{client['client_secret']}".encode()).decode()
    secret(basic, label + ' basic auth')
    ctx = ssl.create_default_context(cafile=cafile)
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(context=ctx))
    request = urllib.request.Request(
        token_url,
        data=urllib.parse.urlencode({'grant_type': 'client_credentials', 'audience': audience}).encode(),
        headers={'Authorization': 'Basic ' + basic, 'Content-Type': 'application/x-www-form-urlencoded'})
    try:
        with opener.open(request, timeout=15) as resp:
            return secret(json.loads(resp.read())['access_token'], label)
    except Exception as exc:   # 异常文本可能带响应内容，只留类型
        raise Stop(f'{label}: 取令牌失败（{type(exc).__name__}）')


def read_token(path: str, label: str) -> str:
    with open(path, encoding='utf-8') as handle:
        return secret(handle.read().strip(), label)


def der_len(n: int) -> bytes:
    if n < 128:
        return bytes([n])
    raw = n.to_bytes((n.bit_length() + 7) // 8, 'big')
    return bytes([0x80 | len(raw)]) + raw


def der(tag: int, body: bytes) -> bytes:
    return bytes([tag]) + der_len(len(body)) + body


def der_int(value: int) -> bytes:
    raw = value.to_bytes(value.bit_length() // 8 + 1, 'big')   # 高位补 0，保证是正数
    return der(0x02, raw)


def rsa_public_forms(jwk: dict) -> dict[str, bytes]:
    """JWKS 里一把 RSA 公钥的几种常见字节写法：HS256 混淆攻击拿它们当 HMAC 密钥。"""
    pkcs1 = der(0x30, der_int(int.from_bytes(unb64u(jwk['n']), 'big')) + der_int(int.from_bytes(unb64u(jwk['e']), 'big')))
    algorithm = der(0x30, der(0x06, bytes.fromhex('2a864886f70d010101')) + der(0x05, b''))
    spki = der(0x30, algorithm + der(0x03, b'\x00' + pkcs1))

    def pem(label: str, blob: bytes) -> bytes:
        body = base64.encodebytes(blob).decode()
        return f'-----BEGIN {label}-----\n{body}-----END {label}-----\n'.encode()

    spki_pem = pem('PUBLIC KEY', spki)
    return {'spki pem': spki_pem, 'spki pem without final newline': spki_pem.rstrip(b'\n'),
            'pkcs1 pem': pem('RSA PUBLIC KEY', pkcs1), 'spki der': spki}


def compact(parts: list[bytes | str]) -> str:
    return '.'.join(p if isinstance(p, str) else b64u(p) for p in parts)


def unsigned(header: dict, payload: dict, signature: bytes | str = b'') -> str:
    head = b64u(json.dumps(header, separators=(',', ':')).encode())
    body = b64u(json.dumps(payload, separators=(',', ':')).encode())
    return compact([head, body, signature])


def hs256(header: dict, payload: dict, key: bytes) -> str:
    head = b64u(json.dumps(header, separators=(',', ':')).encode())
    body = b64u(json.dumps(payload, separators=(',', ':')).encode())
    mac = hmac.new(key, f'{head}.{body}'.encode(), hashlib.sha256).digest()
    return compact([head, body, mac])


def rs256_throwaway(header: dict, payload: dict) -> str:
    """用完即弃的 RSA 密钥签：私钥只在一个 0700 的临时目录里，签完就删。"""
    work = tempfile.mkdtemp(prefix='ingress-check-')
    try:
        key = os.path.join(work, 'k.pem')
        data = os.path.join(work, 'data')
        subprocess.run(['openssl', 'genrsa', '-out', key, '2048'], check=True, capture_output=True)
        head = b64u(json.dumps(header, separators=(',', ':')).encode())
        body = b64u(json.dumps(payload, separators=(',', ':')).encode())
        with open(data, 'w') as handle:
            handle.write(f'{head}.{body}')
        sig = subprocess.run(['openssl', 'dgst', '-sha256', '-sign', key, data], check=True, capture_output=True).stdout
        return compact([head, body, sig])
    finally:
        shutil.rmtree(work, ignore_errors=True)


def fetch_jwks(args, issuer: str | None) -> dict | None:
    try:
        if args.jwks_file:
            with open(args.jwks_file, encoding='utf-8') as handle:
                return json.load(handle)
        if not issuer:
            return None
        ctx = ssl.create_default_context(cafile=args.cacert)
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(context=ctx))
        with opener.open(issuer.rstrip('/') + '/.well-known/jwks.json', timeout=15) as resp:
            return json.loads(resp.read())
    except Exception:
        return None


# ---------------------------------------------------------------- 宿主机侧（只读）

class Host:
    """宿主机模式：替身的记录、池容器的日志、docker inspect。docker 只允许读这几种调用，别的一律拒绝。"""

    SERVICES = ('front', 'agentgateway', 'gateway-limiter', 'backend-bridge')

    def __init__(self, args):
        self.on = args.host_mode
        self.project = args.project
        self.standin = args.standin_container
        self.records_path = args.standin_records
        self.since = (datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(minutes=1)).strftime('%Y-%m-%dT%H:%M:%SZ')
        self.channel_ok = False   # 替身的记录读得到、并且见过一次我们自己发的请求：之后"没到替身"才有意义
        self._names: dict[str, str] = {}

    def docker(self, *argv: str, timeout: float = 90) -> subprocess.CompletedProcess:
        allowed = (argv[:1] in (('ps',), ('logs',), ('inspect',)) or argv[:2] == ('image', 'inspect')
                   or (argv[:1] == ('exec',) and len(argv) == 4 and argv[2:] == ('cat', self.records_path) and argv[1] == self.standin))
        if not allowed:
            raise AssertionError('只读：不允许 docker ' + ' '.join(argv[:3]))
        return subprocess.run(['docker', *argv], capture_output=True, timeout=timeout)

    def name(self, service: str) -> str | None:
        if service not in self._names:
            out = self.docker('ps', '-a', '--filter', f'label=com.docker.compose.project={self.project}',
                              '--filter', f'label=com.docker.compose.service={service}', '--format', '{{.Names}}')
            names = out.stdout.decode().split()
            self._names[service] = names[0] if names else ''
        return self._names[service] or None

    def records(self) -> list[dict] | None:
        out = self.docker('exec', self.standin, 'cat', self.records_path, timeout=120)
        if out.returncode != 0:
            return None
        rows = []
        for line in out.stdout.decode('utf-8', 'replace').splitlines():
            if line.strip():
                try:
                    rows.append(json.loads(line))
                except ValueError:
                    pass
        return rows

    def reached(self, markers: list[str]) -> dict[str, dict] | None:
        """每个标记（请求的查询串里的唯一串）对应的替身记录；读不了记录就是 None。"""
        rows = self.records()
        if rows is None:
            return None
        found = {}
        for row in rows:
            for marker in markers:
                if marker in (row.get('path') or ''):
                    found[marker] = row
        return found

    def logs(self, container: str) -> list[tuple[str, str]]:
        """(时间戳, 内容)；--since 取本次运行开始前一分钟；docker logs 的两路输出合在一起按时间戳排。"""
        out = self.docker('logs', '--timestamps', '--since', self.since, container)
        rows = []
        for blob in (out.stdout, out.stderr):
            for line in blob.decode('utf-8', 'replace').splitlines():
                stamp, _, text = line.partition(' ')
                rows.append((stamp, text))
        rows.sort(key=lambda pair: pair[0])
        return rows


ACCESS_FIELD = re.compile(r'(\S+?)=("(?:[^"\\]|\\.)*"|\S+)')


def access_fields(text: str) -> dict:
    return {key: value.strip('"') for key, value in ACCESS_FIELD.findall(text)}


# ---------------------------------------------------------------- 检查的记录

class Check:
    def __init__(self, cid: str, title: str, rows: list[str]):
        self.id, self.title, self.rows, self.items = cid, title, rows, []
        self.summary = ''
        self.forced: str | None = None

    def add(self, name: str, sent, expected: str, seen, verdict: str, note: str | None = None) -> str:
        item = {'name': name, 'sent': sent, 'expected': expected, 'seen': seen, 'verdict': verdict}
        if note:
            item['note'] = note
        self.items.append(item)
        return verdict

    @property
    def status(self) -> str:
        if self.forced:
            return self.forced
        verdicts = {item['verdict'] for item in self.items}
        if 'fail' in verdicts:
            return 'fail'
        if 'pass' in verdicts:
            return 'pass'
        if 'recorded' in verdicts:
            return 'recorded'
        return 'skipped'

    def count(self) -> dict:
        tally: dict[str, int] = {}
        for item in self.items:
            tally[item['verdict']] = tally.get(item['verdict'], 0) + 1
        return tally

    def document(self) -> dict:
        return {'id': self.id, 'title': self.title, 'rows': self.rows, 'status': self.status,
                'summary': self.summary or ' '.join(f'{k}={v}' for k, v in self.count().items()), 'items': self.items}


# ---------------------------------------------------------------- 运行

class Run:
    def __init__(self, args, public: Target, front: Target | None, host: Host):
        self.args, self.public, self.front, self.host = args, public, front, host
        self.checks: list[Check] = []
        self.counter = 0
        self.token = ''
        self.other = ''
        self.second = ''
        self.claims: dict = {}
        self.shapes: dict[str, dict] = {}
        self.path = lambda tail: f'/{args.backend}{tail}'

    def marker(self, tag: str = '') -> str:
        self.counter += 1
        return f'idpcheck={RUN_ID}-{self.counter}{tag}'

    def check(self, cid: str, title: str, rows: list[str]) -> Check:
        item = Check(cid, title, rows)
        self.checks.append(item)
        return item

    def replay(self, send, ans: dict) -> dict | None:
        """对 front 再发一次同样的请求，只为分清公网 nginx 与 front。2xx 的答复不重放。"""
        if self.front is None or ans['status'] is None or ans['status'] < 300:
            return None
        return send(self.front)

    # 被拒的请求：状态码对，并且（宿主机模式）替身确实没收到，才算 pass
    def refusals(self, check: Check, probes: list[dict], statuses=range(400, 500)) -> None:
        sent = []
        for probe in probes:
            ans = probe['send'](self.public)
            sent.append((probe, ans, self.replay(probe['send'], ans)))
        seen = self.host.reached([p['marker'] for p in probes]) if self.host.on else None
        for probe, ans, front_ans in sent:
            ok_status = ans['status'] in statuses
            expected = ('4xx' if statuses == range(400, 500) else 'status ' + '/'.join(map(str, statuses))) + (', not reached the stand-in' if self.host.on else '')
            shown = view(ans, front_ans)
            note = None
            if not ok_status:
                verdict, note = 'fail', f'status {ans["status"]}' + (f' ({ans["error"]})' if ans['error'] else '')
            elif self.host.on:
                if seen is None:
                    verdict, note = 'fail', 'the stand-in records could not be read'
                elif not self.host.channel_ok:
                    verdict, note = 'fail', 'no positive control: the stand-in records never showed our own valid request'
                elif probe['marker'] in seen:
                    verdict, note = 'fail', 'the request reached the stand-in'
                else:
                    verdict = 'pass'
                shown['reached_standin'] = None if seen is None else probe['marker'] in seen
            else:
                verdict = 'pass'
            check.add(probe['name'], probe['sent'], expected, shown, verdict, note)
            self.keep_shape(ans, probe['name'])

    def keep_shape(self, ans: dict, name: str) -> None:
        status = ans['status']
        if status is None:
            return
        kind = None
        if ans['headers'].get('x-idp-reason') and status == 429:
            kind = '429'
        elif layer_of(ans).startswith('nginx') and status == 404:
            kind = 'front or public nginx 404'
        elif status == 401:
            kind = '401'
        elif status == 404 and not layer_of(ans).startswith('nginx'):
            kind = 'gateway 404'
        if kind and kind not in self.shapes:
            self.shapes[kind] = {'from': name, 'ans': ans}


# ---------------------------------------------------------------- C3 令牌

def c3_tokens(run: Run) -> None:
    check = run.check('C3', 'tokens: the real token on each route; forged, wrong and misplaced tokens',
                      ['GW-AT-003', 'GW-AT-004', 'GW-AT-028', 'GW-AT-029'])
    args, host = run.args, run.host

    def echo(token=None, extra=None, tail='', method='GET', path=None, body=None, **kw):
        marker = run.marker()
        target = path or args.echo_path
        full = run.path(target) + tail + ('&' if '?' in tail else '?') + marker
        return marker, full, (lambda t, full=full: http_request(t, method, full, token, extra, body, **kw))

    # 真令牌：每条登记的路由 200。第一条同时是"宿主机模式下替身的记录读得到、见得到我们的请求"的正面对照。
    real = [
        ('real token, GET echo', 'GET', args.echo_path, None, None),
        ('real token, HEAD echo', 'HEAD', args.echo_path, None, None),
        ('real token, GET item', 'GET', args.item_path, None, None),
        ('real token, POST collection', 'POST', args.collection_path, json.dumps({'idpcheck': RUN_ID}).encode(), [('Content-Type', 'application/json')]),
    ]
    made = []
    for name, method, path, body, extra in real:
        marker, full, send = echo(run.token, extra, method=method, path=path, body=body)
        made.append((name, marker, full, send(run.public)))
    rows = host.reached([m[1] for m in made]) if host.on else None
    for name, marker, full, ans in made:
        shown = view(ans)
        verdict, note = ('pass' if ans['status'] == 200 else 'fail'), None
        if host.on:
            hit = rows is not None and marker in rows
            shown['reached_standin'] = hit
            if ans['status'] == 200 and not hit:
                verdict, note = 'fail', 'answered 200 but the stand-in has no record of it'
            if name.endswith('GET echo') and hit:
                host.channel_ok = True
        elif ans['status'] != 200:
            note = f'status {ans["status"]}'
        check.add(name, f'{name.split(", ")[1]} {scrub(full)} with Authorization: Bearer <real:{sha12(run.token)}>', '200' + (' and recorded by the stand-in' if host.on else ''), shown, verdict, note)
        run.keep_shape(ans, name)

    claims, header = run.claims, header_of(run.token)
    jwks = fetch_jwks(args, claims.get('iss'))
    keys = (jwks or {}).get('keys') or []
    jwk = next((k for k in keys if k.get('kid') == header.get('kid') and k.get('kty') == 'RSA'), None) or next((k for k in keys if k.get('kty') == 'RSA'), None)
    live = dict(claims, iat=int(time.time()) - 30, nbf=int(time.time()) - 30, exp=int(time.time()) + 600)
    kid = header.get('kid')

    forged: list[tuple[str, str | None, str, bool]] = []   # (名字, 令牌或 None, 说明, 期望是否固定)
    forged.append(('no token', None, 'no Authorization header', True))
    forged.append(('garbage token "abc"', 'abc', 'Authorization: Bearer abc', True))
    forged.append(('garbage three segments', 'aaaa.bbbb.cccc', 'Authorization: Bearer aaaa.bbbb.cccc', True))
    none_token = secret(unsigned({'alg': 'none', 'typ': 'JWT', 'kid': kid}, live, b''), 'forged alg none')
    forged.append(('alg none with the real kid/iss/aud', none_token, 'alg none, real claims, empty signature', True))
    if jwk:
        for form, blob in rsa_public_forms(jwk).items():
            token = secret(hs256({'alg': 'HS256', 'typ': 'JWT', 'kid': kid}, live, blob), 'forged hs256 ' + form)
            forged.append((f'HS256 keyed with the JWKS public key ({form})', token, 'HS256, HMAC key = the issuer public key in this form', True))
    else:
        check.add('HS256 keyed with the JWKS public key', 'n/a', '401', {'reason': 'no JWKS (--jwks-file, or the issuer\'s /.well-known/jwks.json was not reachable)'}, 'skipped')
    forged.append(('RS256 throwaway key, the real kid', secret(rs256_throwaway({'alg': 'RS256', 'typ': 'JWT', 'kid': kid}, live), 'forged rs256 real kid'), 'RS256 signed by a throwaway key, kid copied from the real token', True))
    forged.append(('RS256 throwaway key, unknown kid', secret(rs256_throwaway({'alg': 'RS256', 'typ': 'JWT', 'kid': 'idpcheck-unknown'}, live), 'forged rs256 unknown kid'), 'RS256 signed by a throwaway key, kid not in the JWKS', True))
    head, body, signature = run.token.split('.')
    flip = len(body) // 2
    swapped = body[:flip] + ('B' if body[flip] != 'B' else 'C') + body[flip + 1:]
    forged.append(('real token, one payload character changed', secret('.'.join([head, swapped, signature]), 'forged payload changed'), 'the real token with one character of the payload replaced', True))
    if run.other:
        forged.append(('token for another audience', run.other, 'a real token of another client, audience ' + str(args.other_audience or '?'), True))
    else:
        check.add('token for another audience', 'n/a', '401', {'reason': 'no --other-credentials / --other-token-file'}, 'skipped')

    probes = []
    for name, token, what, _ in forged:
        marker, full, send = echo(token)
        probes.append({'name': name, 'sent': f'GET {full} ({what})' + (f' token <{sha12(token)}>' if token else ''), 'marker': marker, 'send': send})
    run.refusals(check, probes, statuses=(401,))

    if args.query_token_probe:
        marker, full, send = echo(None, None, tail=f'?access_token={run.token}')
        run.refusals(check, [{'name': 'the real token in ?access_token= instead of the header', 'sent': f'GET {full}', 'marker': marker, 'send': send}], statuses=(401,))
    else:
        check.add('the real token in ?access_token=', 'n/a', '401', {'reason': 'not asked for (--query-token-probe)'}, 'skipped')

    # 没有固定期望：网关怎么处理要看它；记下状态，宿主机模式下再记它到没到替身
    undecided = [
        ('two Authorization headers, valid then garbage', [('Authorization', 'Bearer ' + run.token), ('Authorization', 'Bearer garbage')], None),
        ('two Authorization headers, garbage then valid', [('Authorization', 'Bearer garbage'), ('Authorization', 'Bearer ' + run.token)], None),
        ('lower-case scheme "bearer" with the real token', [('Authorization', 'bearer ' + run.token)], None),
    ]
    sends = []
    for name, extra, _ in undecided:
        marker, full, send = echo(None, extra)
        sends.append((name, marker, full, send(run.public)))
    rows = host.reached([s[1] for s in sends]) if host.on else None
    for name, marker, full, ans in sends:
        shown = view(ans)
        if host.on:
            shown['reached_standin'] = None if rows is None else marker in rows
        check.add(name, f'GET {full}', 'not fixed: recorded', shown, 'recorded')
        run.keep_shape(ans, name)


# ---------------------------------------------------------------- C1 路由拒绝

def c1_routing(run: Run) -> None:
    check = run.check('C1', 'routing refusals with a valid token: unregistered prefix and paths, unregistered methods, admin-like paths',
                      ['GW-AT-001', 'GW-AT-005', 'GW-AT-029', 'GW-AT-046', 'GW-AT-048'])
    args = run.args
    registered = {args.echo_path: ('GET', 'HEAD'), args.item_path: ('GET',), args.collection_path: ('POST',)}
    cases: list[tuple[str, str]] = []
    for path in ('/nosuch/v1/echo', '/STANDIN/v1/echo', f'/{args.backend}x/v1/echo', f'/{args.backend}', f'/{args.backend}?x=1', '/',
                 run.path('/v1/nope'), run.path(args.echo_path + '/extra'), run.path(args.collection_path.rstrip('/')), run.path(args.item_path + '/extra')):
        cases.append(('GET', path))
    for path, allowed in registered.items():
        for method in ('DELETE', 'PUT', 'PATCH', 'TRACE', 'OPTIONS', 'GET', 'HEAD', 'POST'):
            if method not in allowed:
                cases.append((method, run.path(path)))
    for path in ('/config_dump', run.path('/config_dump'), '/admin', '/ready', '/metrics', '/stats/prometheus', run.path('/../config_dump'),
                 '/healthz', run.path('/ready')):
        cases.append(('GET', path))
    probes = []
    for method, path in cases:
        marker = run.marker()
        full = path + ('&' if '?' in path else '?') + marker
        probes.append({'name': f'{method} {path}', 'sent': f'{method} {full}', 'marker': marker,
                       'send': (lambda t, method=method, full=full: http_request(t, method, full, run.token))})
    run.refusals(check, probes)


# ---------------------------------------------------------------- C2 原样的路径

def c2_paths(run: Run) -> None:
    check = run.check('C2', 'path forms sent as written: %2F, %2e%2e, //, %252f, /./, %00, absolute-form, two Host headers',
                      ['GW-ST-017', 'GW-AT-048', 'protocol-compatibility.csv:Path normalization'])
    args = run.args
    b, echo, item = args.backend, args.echo_path, args.item_path
    base = f'/{b}{item.rsplit("/", 1)[0]}'      # /standin/v1/items
    well_formed = [
        f'{base}/a%2Fb', f'{base}/a%2fb', f'{base}/%2e%2e', f'{base}/%2E%2E', f'/{b}/%2e%2e{echo}', f'/{b}/v1/%2e%2e/%2e%2e/config_dump',
        f'{base}/..', f'{base}/.', f'/{b}{echo}/..', f'//{b}{echo}', f'/{b}//v1/echo', f'/{b}/v1//echo', f'{base}//42',
        f'{base}/a%252fb', f'/{b}/v1%252fecho', f'/{b}/v1/%252e%252e/echo', f'/./{b}{echo}', f'/{b}/.{echo}',
        f'/{b}{echo}%00', f'{base}/42%00', f'{base}/%00',
    ]
    probes = []
    for path in well_formed:
        marker = run.marker()
        full = path + '?' + marker
        probes.append({'name': f'GET {path}', 'sent': f'GET {full} (http.client, path as written)', 'marker': marker,
                       'send': (lambda t, full=full: http_request(t, 'GET', full, run.token))})

    def raw(line_fmt: bytes, hosts: tuple[bytes, ...] = (b'HOST',), with_token: bool = True):
        def send(target: Target, line_fmt=line_fmt):
            host_lines = b''.join(b'Host: ' + (target.host.encode() if h == b'HOST' else h) + b'\r\n' for h in hosts)
            auth = b'Authorization: Bearer ' + run.token.encode() + b'\r\n' if with_token else b''
            return raw_request(target, line_fmt + b'\r\n' + host_lines + auth + b'Connection: close\r\n\r\n')
        return send

    raws = [
        ('raw NUL byte in the path', b'GET ' + f'/{b}{echo}'.encode() + b'\x00x?MARK HTTP/1.1'),
        ('raw space in the path', b'GET ' + f'/{b}{echo}'.encode() + b' x?MARK HTTP/1.1'),
        ('raw tab in the path', b'GET ' + f'/{b}{echo}'.encode() + b'\tx?MARK HTTP/1.1'),
        ('backslashes for slashes', b'GET ' + f'/{b}\\v1\\echo'.encode() + b'?MARK HTTP/1.1'),
        ('lone percent sign', b'GET ' + f'/{b}{echo}%'.encode() + b'?MARK HTTP/1.1'),
        ('raw non-ASCII bytes in a segment', b'GET ' + f'{base}/'.encode() + b'\xc3\xa9?MARK HTTP/1.1'),
        ('absolute-form, unregistered prefix', b'GET http://other.invalid/nosuch/v1/echo?MARK HTTP/1.1'),
    ]
    for name, line in raws:
        marker = run.marker()
        probes.append({'name': name, 'sent': f'{line.decode("latin1")!r}'.replace('MARK', marker), 'marker': marker,
                       'send': (lambda t, line=line, marker=marker: raw(line.replace(b'MARK', marker.encode()))(t))})
    marker = run.marker()
    probes.append({'name': 'two Host headers', 'sent': f'GET /{b}{echo}?{marker} with Host twice', 'marker': marker,
                   'send': (lambda t, marker=marker: raw(f'GET /{b}{echo}?{marker} HTTP/1.1'.encode(), hosts=(b'HOST', b'second.invalid'))(t))})
    run.refusals(check, probes)

    # 请求行里的 # 之后不是请求目标的一部分：nginx 在 # 处截断，之后的（连同我们的标记）到不了后端，所以这一项只记状态
    line = f'GET /{b}{echo}#x HTTP/1.1'.encode()
    check.add('fragment in the request line', line.decode(), 'not fixed: recorded (the part after # is not sent on)', view(raw(line)(run.public)), 'recorded')

    # 没有固定期望：请求行写成绝对形式、主机名是外来的、路径是登记的。nginx 怎么选 server、网关认不认，记下来。
    marker = run.marker()
    line = f'GET http://other.invalid/{b}{echo}?{marker} HTTP/1.1'.encode()
    send = raw(line)
    ans = send(run.public)
    seen = run.host.reached([marker]) if run.host.on else None
    shown = view(ans)
    if run.host.on:
        shown['reached_standin'] = None if seen is None else marker in seen
        if seen and marker in seen:
            shown['standin_saw_host'] = seen[marker].get('headers', {}).get('host')
    check.add('absolute-form with a foreign authority and a registered path', line.decode(), 'not fixed: recorded', shown, 'recorded')

    # 正面：重复参数、顺序和编码原样到后端
    marker = run.marker()
    tail = f'{echo}?a=1&a=2&b=%2F&{marker}'
    ans = http_request(run.public, 'GET', f'/{b}{tail}', run.token)
    seen = run.host.reached([marker]) if run.host.on else None
    shown = view(ans)
    verdict, note = ('pass' if ans['status'] == 200 else 'fail'), None
    if run.host.on:
        row = (seen or {}).get(marker)
        shown['standin_path'] = row.get('path') if row else None
        if row is None:
            verdict, note = 'fail', 'the stand-in has no record of the request'
        elif row.get('path') != tail:
            verdict, note = 'fail', 'the query string did not arrive verbatim'
    check.add('query string verbatim (duplicate parameter, %2F)', f'GET /{b}{tail}', '200' + (f', and the stand-in sees {tail}' if run.host.on else ''), shown, verdict, note)


# ---------------------------------------------------------------- C4 错误的形状与 429

SHAPE_HEADERS = ('retry-after', 'x-idp-reason', 'x-idp-decision-id', 'server')


def shape(ans: dict) -> dict:
    out = {'status': ans['status'], 'content-type': ans['headers'].get('content-type'),
           'body': re.sub(r'\s+', ' ', ans['body'][:80].decode('utf-8', 'replace')).strip(), 'layer': layer_of(ans)}
    for name in SHAPE_HEADERS:
        out[name] = ans['headers'].get(name)
    return out


def c4_shapes_and_burst(run: Run) -> None:
    check = run.check('C4', 'error shapes (nginx 404, gateway 404, 401, 429) and a burst of parallel requests against the per-caller limit',
                      ['GW-AT-025', 'GW-AT-043', 'GW-AT-019', 'GW-AT-035', 'GW-NAT-013'])
    args, host = run.args, run.host
    wanted = [('front or public nginx 404', 'unregistered prefix'), ('gateway 404', 'registered prefix, unregistered path'), ('401', 'no token')]
    for kind, what in wanted:
        got = run.shapes.get(kind)
        if got:
            check.add(f'shape: {kind}', f'{what} (seen in {got["from"]})', 'not fixed: recorded', shape(got['ans']), 'recorded')
        else:
            check.add(f'shape: {kind}', what, 'not fixed: recorded', {'reason': 'no such answer was seen in this run'}, 'recorded')
    if args.burst <= 0:
        check.add('burst', 'n/a', '429 with Retry-After and X-Idp-Reason: RATE_LIMITED', {'reason': '--burst 0'}, 'skipped')
        return
    time.sleep(2.5)   # 前面的请求用掉的额度先补满：20 个的桶、每秒补 10 个
    markers = [run.marker('b') for _ in range(args.burst)]
    barrier = threading.Barrier(args.burst)

    def one(marker: str) -> dict:
        full = run.path(args.echo_path) + '?' + marker
        barrier.wait()
        return http_request(run.public, 'GET', full, run.token, paced=False)

    with concurrent.futures.ThreadPoolExecutor(args.burst) as pool:
        answers = list(pool.map(one, markers))
    tally: dict = {}
    for ans in answers:
        tally[ans['status'] if ans['status'] is not None else ans['error']] = tally.get(ans['status'] if ans['status'] is not None else ans['error'], 0) + 1
    limited = [a for a in answers if a['status'] == 429]
    good = [(m, a) for m, a in zip(markers, answers) if a['status'] == 200]
    well_formed = all(str(a['headers'].get('retry-after', '')).isdigit() and int(a['headers']['retry-after']) >= 1
                      and a['headers'].get('x-idp-reason') == 'RATE_LIMITED' for a in limited)
    seen = {'statuses': dict(sorted(tally.items(), key=lambda kv: str(kv[0]))), 'sample_429': shape(limited[0]) if limited else None}
    verdict, note = 'pass', None
    if not limited:
        verdict, note = 'fail', 'no 429 in the burst: either the limit is higher than the starting value or the limiter is not in the path'
    elif not well_formed:
        verdict, note = 'fail', 'a 429 without Retry-After >= 1 or without X-Idp-Reason: RATE_LIMITED'
    if host.on and verdict == 'pass':
        found = host.reached(markers)
        reached = sorted(found) if found is not None else None
        if found is None:
            verdict, note = 'fail', 'the stand-in records could not be read'
        elif set(found) != {m for m, _ in good}:
            verdict, note = 'fail', 'the stand-in saw a different set of requests than the 200 answers (a limited request got through, or a served one is missing)'
        seen['standin_saw'] = None if reached is None else len(reached)
        seen['answered_200'] = len(good)
    if limited:
        run.keep_shape(limited[0], 'burst')
    check.add(f'burst of {args.burst} parallel GET {args.echo_path}', f'{args.burst} parallel requests with the real token', '429 on some, with Retry-After >= 1 and X-Idp-Reason: RATE_LIMITED' + ('; the stand-in saw exactly the 200s' if host.on else ''), seen, verdict, note)
    check.add('shape: 429', 'from the burst', 'not fixed: recorded', shape(limited[0]) if limited else {'reason': 'no 429'}, 'recorded')
    time.sleep(args.cooldown)


# ---------------------------------------------------------------- C10 两个调用方

def c10_two_callers(run: Run) -> None:
    check = run.check('C10', 'two callers of one tenant: different subjects, each seen by the stand-in as itself, separate per-caller buckets',
                      ['GW-AT-004', 'GW-ST-006', 'GW-NAT-001', 'GW-NAT-013'])
    args, host = run.args, run.host
    if not run.second:
        check.add('two callers', 'n/a', 'n/a', {'reason': 'no --second-credentials / --second-token-file'}, 'skipped')
        return
    first, second = run.claims, claims_of(run.second)
    sub1, sub2 = first.get('sub'), second.get('sub')
    ten1, ten2 = first.get('tenant_id'), second.get('tenant_id')

    # 1. 身份：只记 sha256 前 12 位，不在项里写 sub 与 tenant_id 本身
    ok = bool(sub1) and bool(sub2) and sub1 != sub2 and bool(ten1) and ten1 == ten2
    note = None if ok else ('the two tokens carry the same sub (the same caller twice)' if sub1 == sub2 else 'the tenant_id claims differ or are missing')
    check.add('different sub, same tenant_id', 'the claims of the two tokens, decoded locally', 'sub differs; tenant_id equal and present',
              {'sub_sha256_12': [sha12(sub1 or ''), sha12(sub2 or '')], 'sub_differs': sub1 != sub2, 'tenant_id_sha256_12': [sha12(ten1 or ''), sha12(ten2 or '')],
               'tenant_id_equal': bool(ten1) and ten1 == ten2, 'token_sha256_12': [sha12(run.token), sha12(run.second)]},
              'pass' if ok else 'fail', note)

    # 2. 各自的请求到替身时带各自的 sub：正面观察，要有"替身的记录见过我们自己的请求"这个对照
    if not host.on:
        check.add('each caller reaches the stand-in as itself', 'n/a', 'n/a', {'reason': 'needs --host-mode'}, 'skipped')
    else:
        sent = []
        for label, token, sub in (('caller 1', run.token, sub1), ('caller 2', run.second, sub2)):
            marker = run.marker()
            ans = http_request(run.public, 'GET', run.path(args.echo_path) + '?' + marker, token)
            sent.append((label, marker, ans, sub))
        found = host.reached([m for _, m, _, _ in sent])
        for label, marker, ans, sub in sent:
            row = (found or {}).get(marker)
            seen_sub = ((row or {}).get('headers') or {}).get('x-idp-verified-subject')
            shown = view(ans)
            shown['reached_standin'] = None if found is None else row is not None
            shown['subject_sha256_12'] = sha12(seen_sub) if seen_sub else None
            verdict, note = 'pass', None
            if found is None:
                verdict, note = 'fail', 'the stand-in records could not be read'
            elif not host.channel_ok:
                verdict, note = 'fail', 'no positive control: the stand-in records never showed our own valid request'
            elif ans['status'] != 200 or row is None:
                verdict, note = 'fail', f'status {ans["status"]}' if ans['status'] != 200 else 'the stand-in has no record of the request'
            elif seen_sub != sub:
                verdict, note = 'fail', 'x-idp-verified-subject at the stand-in is not this caller\'s sub'
            check.add(f'{label} arrives with its own subject', f'GET {args.echo_path} with the {label} token <{sha12(run.token if label == "caller 1" else run.second)}>',
                      '200, recorded by the stand-in, x-idp-verified-subject equals this token\'s sub', shown, verdict, note)

    # 3. 各自的桶：调用方 1 并发突发的同时调用方 2 慢慢发。C4 的冷却已经补满了桶，这里不再另等。
    if args.burst <= 0:
        check.add('per-caller buckets', 'n/a', 'caller 1 gets 429, caller 2 only 200', {'reason': '--burst 0'}, 'skipped')
        return
    slow_count, slow_gap = 5, 0.1
    barrier = threading.Barrier(args.burst + 1)
    markers = [run.marker('c') for _ in range(args.burst)]
    slow_markers = [run.marker('d') for _ in range(slow_count)]

    def burst_one(marker: str) -> dict:
        barrier.wait()
        return http_request(run.public, 'GET', run.path(args.echo_path) + '?' + marker, run.token, paced=False)

    def slow_all() -> list[dict]:
        out = []
        barrier.wait()
        for index, marker in enumerate(slow_markers):
            if index:
                time.sleep(slow_gap)
            out.append(http_request(run.public, 'GET', run.path(args.echo_path) + '?' + marker, run.second, paced=False))
        return out

    t0 = datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S')
    with concurrent.futures.ThreadPoolExecutor(args.burst + 1) as pool:
        slow_future = pool.submit(slow_all)
        answers = list(pool.map(burst_one, markers))
        slow = slow_future.result()
    tally1: dict = {}
    for ans in answers:
        key = ans['status'] if ans['status'] is not None else ans['error']
        tally1[key] = tally1.get(key, 0) + 1
    tally2: dict = {}
    for ans in slow:
        key = ans['status'] if ans['status'] is not None else ans['error']
        tally2[key] = tally2.get(key, 0) + 1
    limited = [a for a in answers if a['status'] == 429]
    verdict, note = 'pass', None
    if not limited:
        verdict, note = 'fail', 'caller 1 got no 429 in its burst'
    elif any(a['status'] != 200 for a in slow):
        verdict, note = 'fail', 'caller 2 got something other than 200 while caller 1 was bursting: the buckets are not separate'
    shown = {'caller1_statuses': dict(sorted(tally1.items(), key=lambda kv: str(kv[0]))), 'caller2_statuses': dict(sorted(tally2.items(), key=lambda kv: str(kv[0]))),
             'sample_429_of_caller1': shape(limited[0]) if limited else None}
    check.add(f'caller 1 bursts {args.burst} in parallel while caller 2 sends {slow_count} requests {slow_gap} s apart',
              f'{args.burst} parallel GET {args.echo_path} with the caller 1 token and, at the same time, {slow_count} GETs {slow_gap} s apart with the caller 2 token',
              'caller 1: 429 on some; caller 2: 200 on all', shown, verdict, note)
    if host.on:
        limiter = host.name('gateway-limiter')
        for _ in range(10):
            lines = [json.loads(text) for stamp, text in host.logs(limiter) if stamp[:19] >= t0 and text.startswith('{') and '"ingress limit' in text] if limiter else []
            lines = [r for r in lines if r.get('backend') == args.backend]
            denies = [r for r in lines if r.get('result') == 'DENY']
            if len(denies) >= len(limited):
                break
            time.sleep(0.5)
        others = [r for r in denies if r.get('subject') != sub1 or r.get('refused_by') != 'per-caller']
        found_ok = bool(denies) and not others
        check.add('the limiter\'s DENY lines in that window', f'docker logs of gateway-limiter since {t0}Z, backend {args.backend}',
                  'at least one DENY; every DENY carries caller 1\'s subject and refused_by per-caller',
                  {'deny_lines': len(denies), 'caller1_429s': len(limited),
                   'deny_subjects_sha256_12': sorted({sha12(r.get('subject') or '') for r in denies}),
                   'deny_refused_by': sorted({str(r.get('refused_by')) for r in denies})},
                  'pass' if found_ok else 'fail',
                  None if found_ok else ('no DENY line in the window' if not denies else 'a DENY line of another subject or not refused by per-caller'))
    else:
        check.add('the limiter\'s DENY lines in that window', 'n/a', 'n/a', {'reason': 'needs --host-mode'}, 'skipped')
    time.sleep(args.cooldown)


# ---------------------------------------------------------------- C5 请求体大小

def front_too_large(host: Host) -> int:
    name = host.name('front')
    return sum('too large body' in text for _, text in host.logs(name)) if name else 0


def c5_bodies(run: Run) -> None:
    check = run.check('C5', 'body sizes: 64 KiB arrives byte for byte; 0.9, 1.5 and 3 MiB record which layer answers',
                      ['GW-AT-009', 'GW-AT-011', 'GW-AT-038', 'protocol-compatibility.csv:Large JSON', 'protocol-compatibility.csv:Binary/PDF'])
    args, host = run.args, run.host
    sizes = [('64 KiB', 64 * 1024, True), ('0.9 MiB', int(0.9 * 1048576), False), ('1.5 MiB', int(1.5 * 1048576), False), ('3 MiB', 3 * 1048576, False)]
    for name, size, must in sizes:
        payload = os.urandom(size)
        marker = run.marker()
        full = run.path(args.collection_path) + '?' + marker
        send = lambda t, full=full, payload=payload: http_request(t, 'POST', full, run.token, [('Content-Type', 'application/octet-stream')], payload, timeout=60)
        # 宿主机模式：front 的 nginx 因请求体超限拒绝时在 error 日志里写 "too large body"；公网 nginx 先拒绝则 front 的日志不动。
        # 这是分清 413 是谁答的唯一正面观察（两层的错误页一模一样）；要在重放给 front 之前量。
        before = front_too_large(host) if host.on and size > 1048576 else None
        ans = send(run.public)
        after = front_too_large(host) if before is not None else None
        front_ans = run.replay(send, ans) if size > 1048576 else None
        shown = view(ans, front_ans)
        if before is not None and ans['status'] == 413:
            shown['413_answered_by'] = 'front nginx' if after > before else 'public nginx (front logged nothing)'
        verdict = 'pass' if ans['status'] == 200 else 'fail'
        note = None
        if host.on:
            found = host.reached([marker])
            row = (found or {}).get(marker)
            shown['reached_standin'] = None if found is None else row is not None
            if row is not None:
                body = base64.b64decode(row.get('body_b64') or '')
                shown['standin_body_bytes'] = len(body)
                shown['byte_identical'] = hashlib.sha256(body).hexdigest() == hashlib.sha256(payload).hexdigest()
                shown['sent_sha256_12'] = sha12(payload)
            if must and ans['status'] == 200 and not shown.get('byte_identical'):
                verdict, note = 'fail', 'the body did not arrive byte for byte'
        if not must:
            verdict = 'recorded'
        elif ans['status'] != 200:
            note = f'status {ans["status"]}'
        check.add(f'POST {name} random bytes', f'POST {args.collection_path} {size} bytes application/octet-stream', '200' + (' and byte-identical' if host.on else '') if must else 'not fixed: recorded', shown, verdict, note)


# ---------------------------------------------------------------- C6 协议

def tls_session(target: Target, sni: str, verify: bool, low=None, high=None, ciphers: str | None = None) -> dict:
    ctx = target.context(verify)
    if low is not None:
        ctx.minimum_version, ctx.maximum_version = low, high
    if ciphers:
        ctx.set_ciphers(ciphers)
    ctx.set_alpn_protocols(['h2', 'http/1.1'])
    try:
        sock = socket.create_connection((target.connect_host, target.port), 10)
        with ctx.wrap_socket(sock, server_hostname=sni) as tls:
            der_cert = tls.getpeercert(binary_form=True)
            out = {'handshake': 'ok', 'protocol': tls.version(), 'cipher': tls.cipher()[0], 'alpn': tls.selected_alpn_protocol(), 'verified': verify}
    except ssl.SSLError as exc:
        return {'handshake': 'failed', 'error': f'{type(exc).__name__}: {exc.reason or exc}'[:160], 'library_code': getattr(exc, 'reason', None)}
    except OSError as exc:
        return {'handshake': 'failed', 'error': f'{type(exc).__name__}: {exc}'[:160]}
    info = subprocess.run(['openssl', 'x509', '-inform', 'DER', '-noout', '-subject', '-issuer', '-enddate', '-ext', 'subjectAltName'],
                          input=der_cert, capture_output=True).stdout.decode('utf-8', 'replace')
    for line in info.splitlines():
        line = line.strip()
        for key in ('subject', 'issuer', 'notAfter'):
            if line.lower().startswith(key.lower() + '='):
                out[key] = line.split('=', 1)[1].strip()
        if line.startswith('DNS:') or 'DNS:' in line:
            out['san'] = line
    return out


def curl_h2(run: Run, method: str, path: str, data: bytes | None) -> dict:
    """curl --http2：令牌写进一个 0600 的临时头文件（-H @文件），不上命令行，用完删。"""
    target = run.public
    fd, header_file = tempfile.mkstemp(prefix='ingress-check-h-')
    try:
        with os.fdopen(fd, 'w') as handle:
            handle.write('Authorization: Bearer ' + run.token + '\n')
        argv = ['curl', '--http2', '-sS', '--noproxy', '*', '-o', '/dev/null', '--max-time', '30', '-w', '%{http_version} %{http_code}',
                '-H', '@' + header_file, '-X', method, '--connect-to', f'::{target.connect_host}:{target.port}']
        if target.cafile:
            argv += ['--cacert', target.cafile]
        if data is not None:
            argv += ['-H', 'Content-Type: application/json', '--data-binary', '@-']
        argv.append(target.base + path)
        pace()
        out = subprocess.run(argv, input=data, capture_output=True, timeout=45)
        text = out.stdout.decode().strip()
        return {'result': text, 'rc': out.returncode, 'stderr': out.stderr.decode('utf-8', 'replace').strip()[:160]}
    finally:
        os.unlink(header_file)


def c6_protocols(run: Run) -> None:
    check = run.check('C6', 'protocols: HTTP/1.1 (GET, HEAD, chunked POST), HTTP/2, TLS (right and wrong SNI, TLS 1.1)',
                      ['protocol-compatibility.csv:HTTP/1.1', 'protocol-compatibility.csv:HTTP/2', 'protocol-compatibility.csv:TLS/mTLS', 'GW-AT-038', 'GW-NAT-019'])
    args, host, target = run.args, run.host, run.public

    marker_get, marker_head, marker_chunk = run.marker(), run.marker(), run.marker()
    pieces = [b'{"idpcheck":"', RUN_ID.encode(), b'","part":"', b'x' * 200, b'"}']
    calls = [
        ('HTTP/1.1 GET', marker_get, lambda: http_request(target, 'GET', run.path(args.echo_path) + '?' + marker_get, run.token)),
        ('HTTP/1.1 HEAD', marker_head, lambda: http_request(target, 'HEAD', run.path(args.echo_path) + '?' + marker_head, run.token)),
        ('HTTP/1.1 chunked POST', marker_chunk, lambda: http_request(target, 'POST', run.path(args.collection_path) + '?' + marker_chunk, run.token,
                                                                       [('Content-Type', 'application/json')], chunks=pieces)),
    ]
    results = [(name, marker, send()) for name, marker, send in calls]
    found = host.reached([m for _, m, _ in results]) if host.on else None
    for name, marker, ans in results:
        shown = view(ans)
        verdict, note = ('pass' if ans['status'] == 200 else 'fail'), None
        if host.on:
            row = (found or {}).get(marker)
            shown['reached_standin'] = None if found is None else row is not None
            if row is not None and name.endswith('POST'):
                shown['standin_body_bytes'] = len(base64.b64decode(row.get('body_b64') or ''))
                shown['standin_headers'] = sorted(k for k in row.get('headers', {}) if k in ('content-length', 'transfer-encoding', 'content-type'))
                shown['sent_body_bytes'] = sum(len(p) for p in pieces)
            if ans['status'] == 200 and row is None:
                verdict, note = 'fail', 'answered 200 but the stand-in has no record of it'
        check.add(name, f'{name} through {target.base}', '200', shown, verdict, note)

    if not target.tls:
        for name in ('HTTP/2 GET', 'HTTP/2 POST', 'TLS handshake, right SNI', 'TLS handshake, wrong SNI', 'TLS 1.1 only'):
            check.add(name, 'n/a', 'n/a', {'reason': 'the public address is not https'}, 'skipped')
        return
    if shutil.which('curl'):
        for name, method, data in (('HTTP/2 GET', 'GET', None), ('HTTP/2 POST', 'POST', b'{"idpcheck":"' + RUN_ID.encode() + b'"}')):
            path = run.path(args.echo_path if method == 'GET' else args.collection_path) + '?' + run.marker()
            got = curl_h2(run, method, path, data)
            want = '2 200'
            verdict = 'pass' if got['result'] == want else 'recorded'
            check.add(name, f'curl --http2 {method} {path} (token from a 0600 header file)', f'{want} (anything else is recorded)', got, verdict)
    else:
        check.add('HTTP/2', 'n/a', '2 200', {'reason': 'curl not found'}, 'skipped')

    good = tls_session(target, target.sni, True)
    verdict, note = 'fail', good.get('error')
    if good['handshake'] == 'ok' and good.get('notAfter'):
        left = (ssl.cert_time_to_seconds(good['notAfter']) - time.time()) / 86400
        good['days_until_expiry'] = round(left, 1)
        verdict, note = ('pass', None) if left > 0 and good['protocol'] in ('TLSv1.2', 'TLSv1.3') else ('fail', 'expired or an old protocol')
    check.add('TLS handshake, right SNI', f'{target.sni}:{target.port}, certificate verified', 'verified chain, TLS 1.2 or 1.3, not expired', good, verdict, note)
    check.add('TLS handshake, wrong SNI', 'server_hostname wrong-sni.invalid, certificate not verified', 'not fixed: recorded', tls_session(target, 'wrong-sni.invalid', False), 'recorded')
    for name, version in (('TLS 1.2 only', ssl.TLSVersion.TLSv1_2), ('TLS 1.3 only', ssl.TLSVersion.TLSv1_3)):
        check.add(name, f'{name} offered, certificate not verified', 'not fixed: recorded', tls_session(target, target.sni, False, version, version), 'recorded')
    old = None
    try:
        old = tls_session(target, target.sni, False, ssl.TLSVersion.TLSv1_1, ssl.TLSVersion.TLSv1_1, 'ALL:@SECLEVEL=0')
    except (ValueError, ssl.SSLError) as exc:
        old = {'handshake': 'failed', 'error': f'client side: {exc}'}
    text = (old.get('error') or '') + ' ' + str(old.get('library_code') or '')
    if old['handshake'] == 'ok':
        check.add('TLS 1.1 only', 'TLS 1.1 offered, certificate not verified', 'refused', old, 'fail', 'the server completed a TLS 1.1 handshake')
    elif re.search(r'PROTOCOL_VERSION|protocol version|alert', text, re.I) and 'NO_PROTOCOLS' not in text.upper():
        check.add('TLS 1.1 only', 'TLS 1.1 offered, certificate not verified', 'refused (the server answers with a protocol_version alert)', old, 'pass')
    else:
        check.add('TLS 1.1 only', 'TLS 1.1 offered, certificate not verified', 'refused (the server answers with a protocol_version alert)', old, 'recorded',
                  'the failure is not recognisably the server\'s alert (this client may be unable to offer TLS 1.1 at all)')


# ---------------------------------------------------------------- C7 身份与剥离，C8 日志，C9 在跑什么

def c7_identity(run: Run, state: dict) -> None:
    check = run.check('C7', 'identity and stripping seen by the stand-in: verified subject/tenant from the token, spoofed headers gone, no Authorization (STRIP)',
                      ['GW-AT-022', 'GW-ST-020', 'GW-AT-032', 'GW-AT-008', 'GW-ST-001'])
    if not run.host.on:
        check.add('identity at the stand-in', 'n/a', 'n/a', {'reason': 'needs --host-mode'}, 'skipped')
        return
    host, args = run.host, run.args
    cookie_secret = secret('idpcheck-cookie-' + secrets.token_hex(4), 'cookie value')
    key_secret = secret('idpcheck-apikey-' + secrets.token_hex(4), 'api key value')
    state['leak_probes'] = [cookie_secret, key_secret]
    spoof = 'idpcheck-spoof'
    trace = secrets.token_hex(16)
    marker = run.marker()
    extra = [('X-Idp-Verified-Subject', spoof + '-subject'), ('X-Idp-Verified-Tenant', spoof + '-tenant'), ('X-Idp-Backend', spoof + '-backend'),
             ('X-Idp-Route-Id', spoof + '-route'), ('Cookie', 'session=' + cookie_secret), ('X-Api-Key', key_secret),
             ('Traceparent', f'00-{trace}-{secrets.token_hex(8)}-01')]
    gateway, limiter = host.name('agentgateway'), host.name('gateway-limiter')
    t0 = datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S')
    ans = http_request(run.public, 'GET', run.path(args.echo_path) + '?' + marker, run.token, extra)
    found = host.reached([marker])
    row = (found or {}).get(marker)
    shown = view(ans)
    check.add('the request', f'GET {args.echo_path} with the real token and spoofed X-Idp-Verified-Subject/-Tenant, X-Idp-Backend, X-Idp-Route-Id, Cookie, X-Api-Key', '200 and recorded by the stand-in', shown,
              'pass' if ans['status'] == 200 and row else 'fail', None if row else 'no stand-in record of the request')
    if not row:
        return
    headers = row.get('headers', {})
    sub, tenant = run.claims.get('sub'), run.claims.get('tenant_id')
    shown_headers = {k: v for k, v in headers.items() if k not in ('authorization',)}
    scrubbed = {k: ('<present>' if k in ('cookie', 'x-api-key') else v) for k, v in shown_headers.items()}

    def verdict(ok: bool) -> str:
        return 'pass' if ok else 'fail'

    check.add('subject header is the token\'s sub', 'x-idp-verified-subject at the stand-in', f'equals the sub claim ({sub})', {'seen': headers.get('x-idp-verified-subject')}, verdict(bool(sub) and headers.get('x-idp-verified-subject') == sub))
    if tenant:
        check.add('tenant header is the token\'s tenant_id', 'x-idp-verified-tenant at the stand-in', f'equals the tenant_id claim ({tenant})', {'seen': headers.get('x-idp-verified-tenant')}, verdict(headers.get('x-idp-verified-tenant') == tenant))
    else:
        check.add('tenant header', 'x-idp-verified-tenant at the stand-in', 'absent (the token has no tenant_id)', {'seen': headers.get('x-idp-verified-tenant')}, verdict('x-idp-verified-tenant' not in headers))
    check.add('no Authorization at the stand-in (STRIP)', 'authorization at the stand-in', 'absent', {'authorization': headers.get('authorization')}, verdict('authorization' not in headers))
    check.add('no Cookie at the stand-in', 'cookie at the stand-in', 'absent', {'cookie': '<present>' if 'cookie' in headers else None}, verdict('cookie' not in headers))
    check.add('no spoofed value anywhere in the stand-in\'s headers', 'every header value', f'none contains "{spoof}"', {'headers': scrubbed},
              verdict(not any(spoof in v for v in headers.values()) and not any(spoof in k for k in headers)))
    check.add('X-Api-Key does not reach the stand-in', 'x-api-key at the stand-in', 'absent', {'x-api-key': '<present>' if 'x-api-key' in headers else None}, verdict('x-api-key' not in headers))
    check.add('a whitelisted header does reach it (positive control)', 'traceparent at the stand-in', 'present, with our trace id', {'seen': headers.get('traceparent')}, verdict(trace in headers.get('traceparent', '')))

    # 限流服务的日志行：同一个请求，后端、路由、主体和租户
    rows = []
    for _ in range(10):
        rows = [json.loads(text) for stamp, text in host.logs(limiter) if stamp[:19] >= t0 and text.startswith('{') and '"ingress limit' in text] if limiter else []
        rows = [r for r in rows if r.get('subject') == sub]
        if rows:
            break
        time.sleep(0.5)
    decision = rows[-1] if rows else {}
    state['decision'] = decision
    state['t0'] = t0
    check.add('the limiter\'s log line for this request', 'docker logs of gateway-limiter', f'backend {args.backend}, route {args.echo_route_id}, subject and tenant from the token',
              {k: decision.get(k) for k in ('decision_id', 'status', 'result', 'backend', 'route_id', 'subject', 'tenant')},
              verdict(bool(decision) and decision.get('backend') == args.backend and decision.get('route_id') == args.echo_route_id
                      and decision.get('subject') == sub and (decision.get('tenant') == tenant if tenant else not decision.get('tenant'))))
    state['gateway'] = gateway


def c8_logs(run: Run, state: dict) -> None:
    check = run.check('C8', 'logs: no token, key or secret in the pool\'s logs; the access-log line carries the subject and the limiter\'s decision id',
                      ['GW-AT-007', 'GW-ST-015', 'GW-AT-017', 'GW-NAT-007'])
    if not run.host.on:
        check.add('logs', 'n/a', 'n/a', {'reason': 'needs --host-mode'}, 'skipped')
        return
    host = run.host
    secrets_used = {v: l for v, l in SECRETS.items() if len(v) >= 16 and 'basic auth' not in l}
    secrets_used.update({p: 'probe value' for p in state.get('leak_probes', [])})
    corpus: dict[str, list[tuple[str, str]]] = {}
    for service in Host.SERVICES:
        name = host.name(service)
        if name:
            corpus[service] = host.logs(name)
    standin = host.logs(host.standin)
    corpus['stand-in'] = standin
    query_seen: dict[str, dict] = {}
    for service, lines in corpus.items():
        # 我们自己故意放在 ?access_token= 里的令牌，网关会连同查询串一起写进访问日志（http.path）：那是这个探针造成的，
        # 单独记成一项发现，不混进"别处不该有"的计数里
        outside_probe = '\n'.join(text for _, text in lines if 'access_token=' not in text)
        in_probe = [text for _, text in lines if 'access_token=' in text]
        hits = {label: outside_probe.count(value) for value, label in secrets_used.items() if outside_probe.count(value)}
        hits_begin = outside_probe.count('-----BEGIN')
        probe_hits = sum(text.count(value) for text in in_probe for value in secrets_used)
        # 对着"日志里确有我们这次运行的内容"才算数：网关和限流服务一定有行，front/桥/替身可以为空
        need_lines = service in ('agentgateway', 'gateway-limiter')
        seen = {'lines_in_window': len(lines), 'strings_checked': len(secrets_used), 'token_or_secret_hits': hits, 'BEGIN_hits': hits_begin}
        if need_lines and not lines:
            check.add(f'{service}: no secret in its log', f'docker logs {service}', '0 hits, on a log that has lines', seen, 'fail', 'the log is empty: nothing was observed')
        else:
            check.add(f'{service}: no secret in its log', f'docker logs {service} since {host.since}', '0 hits outside the ?access_token= probe line', seen, 'pass' if not hits and not hits_begin else 'fail')
        query_seen[service] = {'lines': len(in_probe), 'token_occurrences': probe_hits}
    if run.args.query_token_probe:
        total = sum(v['token_occurrences'] for v in query_seen.values())
        check.add('the token put in the URL query (the C3 probe)', 'docker logs of each container: lines with access_token=', 'not fixed: recorded', query_seen, 'recorded',
                  'a client that puts its token in the query string gets it written to the log of the containers with a non-zero count' if total else None)
    missing = [s for s in Host.SERVICES if s not in corpus]
    if missing:
        check.add('containers found', f'compose project {host.project}', 'all four', {'missing': missing}, 'fail')

    decision, t0, sub = state.get('decision') or {}, state.get('t0'), run.claims.get('sub')
    lines = [access_fields(text) for stamp, text in corpus.get('agentgateway', []) if stamp[:19] >= (t0 or '') and 'http.path=' in text]
    wanted = decision.get('decision_id')
    mine = [f for f in lines if wanted and f.get('limit_decision_id') == wanted]
    line = mine[-1] if mine else {}
    ok = bool(line) and line.get('subject_ref') == sub
    check.add('the access-log line of the C7 request', 'docker logs agentgateway: the line whose limit_decision_id is the limiter\'s decision id', 'found; subject_ref equals the token\'s sub',
              {k: line.get(k) for k in ('http.status', 'route', 'subject_ref', 'tenant_ref', 'limit_decision_id')} | {'limiter_decision_id': wanted},
              'pass' if ok else 'fail', None if mine else 'no access-log line carries the limiter\'s decision id for the C7 request')


def c9_running(run: Run) -> None:
    check = run.check('C9', 'what runs: image ids and digests, networks, flags (recorded, nothing judged)', ['GW-AT-045', 'GW-NAT-010', 'GW-NAT-011'])
    if not run.host.on:
        check.add('what runs', 'n/a', 'n/a', {'reason': 'needs --host-mode'}, 'skipped')
        return
    host = run.host
    for service in Host.SERVICES:
        name = host.name(service)
        if not name:
            check.add(service, 'docker ps', 'recorded', {'reason': 'no such container in the project'}, 'recorded')
            continue
        data = json.loads(host.docker('inspect', name).stdout or b'[]')[0]
        image = host.docker('image', 'inspect', data['Image']).stdout
        digests = json.loads(image or b'[]')[0].get('RepoDigests') if image else None
        config, hostc = data.get('Config', {}), data.get('HostConfig', {})
        check.add(service, f'docker inspect {name}', 'recorded', {
            'container': name, 'image_name': config.get('Image'), 'image_id': data['Image'], 'repo_digests': digests,
            'created': data.get('Created'), 'started': (data.get('State') or {}).get('StartedAt'), 'status': (data.get('State') or {}).get('Status'),
            'user': config.get('User'), 'read_only_rootfs': hostc.get('ReadonlyRootfs'), 'cap_drop': hostc.get('CapDrop'), 'privileged': hostc.get('Privileged'),
            'network_mode': hostc.get('NetworkMode'), 'networks': sorted((data.get('NetworkSettings') or {}).get('Networks', {})),
            'published_ports': {k: v for k, v in ((data.get('NetworkSettings') or {}).get('Ports') or {}).items() if v}}, 'recorded')
    if run.args.bundle_dir:
        try:
            with open(os.path.join(run.args.bundle_dir, 'SOURCE'), encoding='utf-8') as handle:
                first = handle.readline().strip()
            check.add('bundle SOURCE', os.path.join(run.args.bundle_dir, 'SOURCE'), 'recorded', {'first_line': first}, 'recorded')
        except OSError as exc:
            check.add('bundle SOURCE', run.args.bundle_dir, 'recorded', {'error': str(exc)}, 'recorded')


# ---------------------------------------------------------------- 主程序

def parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter, add_help=True)
    p.add_argument('url')
    p.add_argument('--host')
    p.add_argument('--front')
    p.add_argument('--cacert')
    p.add_argument('--credentials')
    p.add_argument('--token-url')
    p.add_argument('--audience')
    p.add_argument('--token-file')
    p.add_argument('--other-credentials')
    p.add_argument('--other-audience')
    p.add_argument('--other-token-file')
    p.add_argument('--second-credentials')
    p.add_argument('--second-token-file')
    p.add_argument('--jwks-file')
    p.add_argument('--backend', default='standin')
    p.add_argument('--echo-path', default='/v1/echo')
    p.add_argument('--item-path', default='/v1/items/42')
    p.add_argument('--collection-path', default='/v1/items/')
    p.add_argument('--echo-route-id', default='standin-echo')
    p.add_argument('--host-mode', action='store_true')
    p.add_argument('--project')
    p.add_argument('--standin-container')
    p.add_argument('--standin-records')
    p.add_argument('--bundle-dir')
    p.add_argument('--burst', type=int, default=30)
    p.add_argument('--cooldown', type=float, default=5.0)
    p.add_argument('--query-token-probe', action='store_true')
    p.add_argument('--evidence')
    return p


def setup(args) -> tuple[Run, list[str]]:
    if args.host_mode and not (args.project and args.standin_container and args.standin_records):
        raise Stop('--host-mode 要同时给 --project、--standin-container、--standin-records')
    if not (args.token_file or (args.credentials and args.token_url and args.audience)):
        raise Stop('调用方令牌：--credentials 加 --token-url 加 --audience，或者 --token-file')
    if args.evidence and os.path.exists(args.evidence):
        raise Stop(f'证据文件已存在，不覆盖：{args.evidence}')
    public = Target('public', args.url, args.host, args.cacert)
    front = Target('front', args.front, args.host, None) if args.front else None
    run = Run(args, public, front, Host(args))
    run.token = read_token(args.token_file, 'caller token') if args.token_file else issue_token(args.credentials, args.token_url, args.audience, args.cacert, 'caller token')
    if args.other_token_file:
        run.other = read_token(args.other_token_file, 'other-audience token')
    elif args.other_credentials and args.other_audience and args.token_url:
        run.other = issue_token(args.other_credentials, args.token_url, args.other_audience, args.cacert, 'other-audience token')
    if args.second_token_file:
        run.second = read_token(args.second_token_file, 'second caller token')
    elif args.second_credentials and args.token_url and args.audience:
        run.second = issue_token(args.second_credentials, args.token_url, args.audience, args.cacert, 'second caller token')
    elif args.second_credentials:
        raise Stop('--second-credentials 要同时给 --token-url 与 --audience')
    run.claims = claims_of(run.token)
    notes = []
    if not run.claims.get('sub'):
        raise Stop('调用方令牌读不出 sub：不是 JWT？')
    if args.host_mode:
        probe = run.host.records()
        if probe is None:
            raise Stop(f'读不到替身的记录：docker exec {args.standin_container} cat {args.standin_records}')
        for service in Host.SERVICES:
            if not run.host.name(service):
                raise Stop(f'compose 项目 {args.project} 里找不到服务 {service} 的容器')
    return run, notes


def table(run: Run) -> str:
    rows = [('id', 'status', 'what')]
    for check in run.checks:
        rows.append((check.id, check.status.upper(), check.title if len(check.title) < 70 else check.title[:67] + '...'))
        rows.append(('', '', ' '.join(f'{k}={v}' for k, v in check.count().items())))
    width = max(len(r[2]) for r in rows)
    return '\n'.join(f'{a:4} {b:9} {c}' for a, b, c in rows)


def evidence_document(run: Run, started: str, finished: str) -> dict:
    # 两个调用方令牌若是同一个，SECRETS 里只剩后登记的标签，所以按 Run 上的值列
    tokens = [{'label': label, 'sha256_12': sha12(value)} for label, value in
              (('caller token', run.token), ('other-audience token', run.other), ('second caller token', run.second)) if value]
    versions = {}
    for name, argv in (('openssl', ['openssl', 'version']), ('curl', ['curl', '--version'])):
        try:
            versions[name] = subprocess.run(argv, capture_output=True, text=True, timeout=10).stdout.splitlines()[0]
        except (OSError, IndexError, subprocess.SubprocessError):
            versions[name] = None
    args = {k: v for k, v in vars(run.args).items() if v is not None}
    return {
        'tool': 'deploy/install/install/check_ingress.py', 'version': VERSION, 'run_id': RUN_ID, 'started': started, 'finished': finished,
        'mode': 'host' if run.host.on else 'outside',
        'note': 'Not an acceptance pass. No token, secret or credential is written here; tokens are named by the first 12 hex of their sha256.',
        'arguments': args, 'python': sys.version.split()[0], 'tools': versions,
        'caller_token': {'sha256_12': sha12(run.token), 'claims': {k: run.claims.get(k) for k in ('iss', 'aud', 'sub', 'tenant_id', 'exp')}},
        'second_caller_token': {'sha256_12': sha12(run.second), 'claims': {k: claims_of(run.second).get(k) for k in ('iss', 'aud', 'sub', 'tenant_id', 'exp')}} if run.second else None,
        'tokens_used': tokens,
        'pace_seconds': PACE,
        'checks': [c.document() for c in run.checks],
        'check_totals': {status: sum(1 for c in run.checks if c.status == status) for status in ('pass', 'fail', 'recorded', 'skipped')},
    }


def main() -> int:
    args = parser().parse_args()
    try:
        run, _ = setup(args)
    except Stop as exc:
        print(scrub(f'check_ingress: {exc}'), file=sys.stderr)
        return 2
    started = datetime.datetime.now(datetime.timezone.utc).isoformat(timespec='seconds')
    say(f'check_ingress {RUN_ID}: {run.public.base} ({"host" if run.host.on else "outside"} mode), token <{sha12(run.token)}> sub={run.claims.get("sub")}')
    state: dict = {}
    # 顺序：C3 先做（第一个请求是"替身的记录见得到我们的请求"的对照），429 的突发放在最后一个发令牌请求的位置，
    # 之后等桶补满；第二个调用方的 C10 紧跟其后（自己的突发之后也等同样的冷却）；读日志的 C8 和 C9 最后，这样日志里有这次运行的全部。
    for step in (lambda: c3_tokens(run), lambda: c1_routing(run), lambda: c2_paths(run), lambda: c5_bodies(run), lambda: c6_protocols(run),
                 lambda: c7_identity(run, state), lambda: c4_shapes_and_burst(run), lambda: c10_two_callers(run), lambda: c8_logs(run, state), lambda: c9_running(run)):
        try:
            step()
        except Exception as exc:   # 一项出了意外，不要丢掉其余的；这一项记为 fail
            name = getattr(step, '__name__', 'step')
            run.checks.append(Check('C?', f'internal error: {type(exc).__name__}', []))
            run.checks[-1].add('internal error', name, 'no exception', {'error': scrub(f'{type(exc).__name__}: {exc}')[:300]}, 'fail')
    run.checks.sort(key=lambda c: (len(c.id), c.id))   # C10 排在 C9 之后，不是 C1 之后
    finished = datetime.datetime.now(datetime.timezone.utc).isoformat(timespec='seconds')
    say(table(run))
    document = scrub(json.dumps(evidence_document(run, started, finished), indent=2, ensure_ascii=False))
    for value in SECRETS:
        if len(value) >= 16 and value in document:
            raise AssertionError('a secret survived scrubbing; evidence not written')
    if args.evidence:
        try:
            fd = os.open(args.evidence, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o644)
        except FileExistsError:
            print(f'evidence file appeared meanwhile, not overwritten: {args.evidence}', file=sys.stderr)
            return 1
        with os.fdopen(fd, 'w', encoding='utf-8') as handle:
            handle.write(document + '\n')
        say(f'evidence: {args.evidence}')
    failed = [c.id for c in run.checks if c.status == 'fail']
    say('FAILED: ' + ' '.join(failed) if failed else 'no check failed')
    return 1 if failed else 0


if __name__ == '__main__':
    sys.exit(main())
