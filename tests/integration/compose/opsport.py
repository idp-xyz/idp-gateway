"""SH-31 的证书和一个很小的客户端：看守给运维控制台的操作员口（gateway-control keep --ops-listen）。

操作员口认的是「运维控制台客户端 CA」签的证书，处理器再认证书里的一个身份（spiffe://idp.xyz/ops-console）。这里现做：
  ops-ca          运维控制台客户端 CA（看守的 --ops-client-ca）
  console         它签的、身份是 spiffe://idp.xyz/ops-console 的客户端证书：控制台出示的就是这样的
  someone-else    同一个 CA 签的、另一个身份：握手过，应用层 401
  server-ca       签这个口服务端证书的 CA（客户端用它验服务端；生产里是池的 CA）
  server          这个口的服务端证书，名字 OPS_SERVER_NAME
池的 CA 签的证书（pki.issue 给的 publisher）和一个不被信任的 CA 签的（rogue-publisher）由调用的人拿 pki 里的来试。
"""
from __future__ import annotations
import datetime, http.client, json, os, socket, ssl
from pathlib import Path
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # tests/integration: portguard
import portguard  # noqa: E402

from cryptography import x509
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec
from cryptography.x509.oid import ExtendedKeyUsageOID, NameOID

CONSOLE_IDENTITY = 'spiffe://idp.xyz/ops-console'
OPS_SERVER_NAME = 'keeper-ops.gateway.idp.test'


def _pem_key(key) -> bytes:
    return key.private_bytes(serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption())


def _write(path: Path, data: bytes):
    path.write_bytes(data)
    os.chmod(path, 0o600)


def issue(directory: Path, hours: int = 6):
    """ops-ca、server-ca 和上面几张叶子证书，各是 <名字>.crt、<名字>.key（CA 的私钥不留）。"""
    directory.mkdir(parents=True, exist_ok=True)
    now = datetime.datetime.now(datetime.timezone.utc)
    valid = lambda b: b.not_valid_before(now - datetime.timedelta(minutes=5)).not_valid_after(now + datetime.timedelta(hours=hours))
    cas = {}
    for name in ('ops-ca', 'server-ca'):
        key = ec.generate_private_key(ec.SECP256R1())
        subject = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, name)])
        cert = (valid(x509.CertificateBuilder().subject_name(subject).issuer_name(subject).public_key(key.public_key())
                      .serial_number(x509.random_serial_number()))
                .add_extension(x509.BasicConstraints(ca=True, path_length=0), critical=True)
                .add_extension(x509.KeyUsage(digital_signature=True, key_cert_sign=True, crl_sign=True, content_commitment=False,
                                             key_encipherment=False, data_encipherment=False, key_agreement=False,
                                             encipher_only=False, decipher_only=False), critical=True)
                .sign(key, hashes.SHA256()))
        cas[name] = (key, cert)
        _write(directory / f'{name}.crt', cert.public_bytes(serialization.Encoding.PEM))
    leaves = {
        'console': ('ops-ca', CONSOLE_IDENTITY, None),
        'someone-else': ('ops-ca', 'spiffe://idp.xyz/someone-else', None),
        'server': ('server-ca', 'spiffe://idp.xyz/ops/keeper-port', OPS_SERVER_NAME),
    }
    for name, (ca, identity, dns) in leaves.items():
        ca_key, ca_cert = cas[ca]
        key = ec.generate_private_key(ec.SECP256R1())
        sans = [x509.UniformResourceIdentifier(identity)] + ([x509.DNSName(dns)] if dns else [])
        usage = ExtendedKeyUsageOID.SERVER_AUTH if dns else ExtendedKeyUsageOID.CLIENT_AUTH
        cert = (valid(x509.CertificateBuilder().subject_name(x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, name)]))
                      .issuer_name(ca_cert.subject).public_key(key.public_key()).serial_number(x509.random_serial_number()))
                .add_extension(x509.BasicConstraints(ca=False, path_length=None), critical=True)
                .add_extension(x509.SubjectAlternativeName(sans), critical=False)
                .add_extension(x509.ExtendedKeyUsage([usage]), critical=False)
                .sign(ca_key, hashes.SHA256()))
        _write(directory / f'{name}.crt', cert.public_bytes(serialization.Encoding.PEM))
        _write(directory / f'{name}.key', _pem_key(key))


def free_port() -> int:
    """A port for the keeper to bind later: from portguard (below the kernel's ephemeral range, locked until this process exits), not bind(0) and close."""
    return portguard.reserve()


class _Connection(http.client.HTTPSConnection):
    def __init__(self, port: int, context: ssl.SSLContext, timeout: float):
        super().__init__(OPS_SERVER_NAME, port, timeout=timeout, context=context)

    def connect(self):
        sock = socket.create_connection(('127.0.0.1', self.port), self.timeout)
        self.sock = self._context.wrap_socket(sock, server_hostname=OPS_SERVER_NAME)


def request(port: int, directory: Path, who: str | None, method: str, path: str, body=None, *, cert_dir: Path | None = None,
            content_type: str = 'application/json', timeout: float = 170) -> dict:
    """以 who 的证书（<cert_dir 或 directory>/<who>.crt/.key；None 是不出示证书）发一个请求。
    -> {'status', 'body'（解开的 JSON，不是 JSON 时是原文）, 'seconds'}；握手或连接失败时 {'error': ...}。"""
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    context.minimum_version = ssl.TLSVersion.TLSv1_2
    context.load_verify_locations(directory / 'server-ca.crt')
    if who:
        where = cert_dir or directory
        context.load_cert_chain(where / f'{who}.crt', where / f'{who}.key')
    started = __import__('time').monotonic()
    connection = _Connection(port, context, timeout)
    try:
        raw = body if isinstance(body, (bytes, str)) or body is None else json.dumps(body)
        headers = {'Content-Type': content_type} if raw is not None else {}
        connection.request(method, path, body=raw, headers=headers)
        response = connection.getresponse()
        text = response.read().decode('utf-8', 'replace')
    except (OSError, http.client.HTTPException, ssl.SSLError) as error:
        return {'error': f'{type(error).__name__}: {error}'}
    finally:
        connection.close()
    try:
        parsed = json.loads(text)
    except ValueError:
        parsed = text
    return {'status': response.status, 'body': parsed, 'allow': response.getheader('Allow'), 'seconds': round(__import__('time').monotonic() - started, 2)}
