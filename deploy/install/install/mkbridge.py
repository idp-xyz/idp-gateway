#!/usr/bin/env python3
"""同机明文 HTTP 后端的桥：由 bridge.json 生成 nginx 配置和 compose 叠加文件。

    mkbridge.py <bridge.json> <输出目录> [<入口编译规格.json>]

输入（未知字段一律拒绝，至少一个 backends）：

    { "listen_port": 9443,
      "gateway_name": "backend-bridge.idp.test",        可选，缺省就是这个值
      "backends": [ { "key": "myshop", "server_name": "myshop.bridge.idp.test",
                      "upstream": "myshop-api-1:8000", "host_header": "myshop.example",
                      "network": "myshop_default" } ] }

输出（同样的输入得到同样的字节）：
  backend-bridge.nginx.conf   每个后端一个 server，按 server_name 选；其余名字答 404
  backend-bridge.yml          compose 叠加文件，一个服务 backend-bridge

等多久（ADR-0034 决定 1）：超时只在入口编译规格里写一处，就是后端的 route_timeout，由网关执行；桥要等得比它久，
网关答的才是 504。给了第三个参数（install.sh 总是给），桥的每个后端按规格里指向它的后端（upstream_host 是 gateway_name、
upstream_sni 是它的 server_name，ingresscheck.py 也是这样对的）里最大的 route_timeout 取 max(15 秒, route_timeout + 6 秒)；
没有规格指向的后端和没给规格时是 15 秒。15 秒是以前写死的值，route_timeout 不超过 9 秒的规格得到的 nginx 配置与以前一字不差。
停桥时（docker stop、compose restart）nginx 把在途的请求做完才退出，叠加文件的 stop_grace_period 给它各后端里最长的那个等待时间，
封顶 60 秒（front 和网关停下时给的就是 60 秒），免得请求还在等应用就被杀掉。
桥的 bridge.json 里没有这一项：同一个数字不写两处。front 那一跳的同一件事在 mkfront.py。

报错（ADR-0038）：规格写了 pool.caller_errors: "JSON"，桥在自己答的 502、504（连不上应用、应用没有按时答）上写一个头
X-Idp-Bridge-Error，网关据此知道这不是应用答的；应用送来的同名头去掉。没写这一项，或者没给规格，生成的配置与以前一字不差。

为什么有 gateway_name：入口编译器只收带点的 upstream_host（schema 的 pattern 与 reHostname），
服务名 backend-bridge 没有点，不能直接写进入口规格。叠加文件在项目网络上给桥加这个别名，规格写它。
"""
from __future__ import annotations

import json
import os
import re
import sys
import tempfile

KEY = re.compile(r'^[a-z][a-z0-9-]{1,31}$')
LABEL = r'[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?'
DNS = re.compile(rf'^(?=.{{1,253}}$){LABEL}(?:\.{LABEL})*$')
GATEWAY_NAME = re.compile(rf'^(?=.{{1,253}}$)(?:{LABEL}\.)+[a-z]{{2,}}$')
NETWORK = re.compile(r'^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$')
IP_LITERAL = re.compile(r'^[0-9.]+$')
TOP_FIELDS = {'listen_port', 'gateway_name', 'backends'}
BACKEND_FIELDS = {'key', 'server_name', 'upstream', 'host_header', 'network'}
DEFAULT_GATEWAY_NAME = 'backend-bridge.idp.test'
# 以前写死的等待时间。route_timeout 不超过 9 秒时仍写这个值；超过时比网关多等 6 秒（front 只多等 1 秒：它与网关在同一台机器同一个网络里，
# 桥后面还有一跳应用，网关的 504 要先于桥的）。
BRIDGE_FLOOR = 15
BRIDGE_MARGIN = 6
# 停桥时最多等在途请求这么久（秒）：与 compose.yml 给 front 和网关的 stop_grace_period 一样，比它们久没有用。
STOP_GRACE_CAP = 60
ROUTE_TIMEOUT = re.compile(r'^(?:[1-9][0-9]?|[12][0-9]{2}|300)s$')


def bridge_wait(route_timeout: int) -> int:
    return max(BRIDGE_FLOOR, route_timeout + BRIDGE_MARGIN)


def json_errors(path: str) -> bool:
    """规格要不要统一的报错（pool.caller_errors，取值归 mkfront.py 与编译器检查）。"""
    try:
        with open(path, encoding='utf-8') as handle:
            pool = json.load(handle).get('pool')
    except (OSError, ValueError, AttributeError) as exc:
        raise Invalid(f'cannot read {path}: {exc}')
    return isinstance(pool, dict) and pool.get('caller_errors') == 'JSON'


def route_timeouts(path: str, gateway_name: str) -> dict:
    """server_name -> 指向它的后端里最大的 route_timeout（秒）。只读 upstream_host、upstream_sni、route_timeout。"""
    try:
        with open(path, encoding='utf-8') as handle:
            spec = json.load(handle)
    except (OSError, ValueError) as exc:
        raise Invalid(f'cannot read {path}: {exc}')
    backends = spec.get('backends') if isinstance(spec, dict) else None
    if not isinstance(backends, list):
        raise Invalid(f'{path}: backends must be a list')
    found: dict = {}
    for index, entry in enumerate(backends):
        if not isinstance(entry, dict) or entry.get('upstream_host') != gateway_name:
            continue
        timeout = entry.get('route_timeout')
        if not isinstance(timeout, str) or not ROUTE_TIMEOUT.match(timeout):
            raise Invalid(f'{path}: backends[{index}].route_timeout is required, 1s to 300s: {timeout!r}')
        name = entry.get('upstream_sni')
        found[name] = max(found.get(name, 0), int(timeout[:-1]))
    return found


class Invalid(Exception):
    pass


def dns_name(value, what: str) -> str:
    if not isinstance(value, str) or not DNS.match(value) or IP_LITERAL.match(value):
        raise Invalid(f'{what} must be a lower-case DNS name, not an IP literal: {value!r}')
    return value


def upstream(value, what: str) -> tuple[str, int]:
    if not isinstance(value, str) or value.count(':') != 1:
        raise Invalid(f'{what} must be name:port: {value!r}')
    name, port = value.split(':')
    if not re.fullmatch(LABEL, name) or IP_LITERAL.match(name):
        raise Invalid(f'{what}: the name must be one DNS label, no IP literal and no scheme: {value!r}')
    if not port.isdigit() or not 1 <= int(port) <= 65535:
        raise Invalid(f'{what}: port out of range: {value!r}')
    return name, int(port)


def load(path: str, spec_path: str | None = None) -> dict:
    try:
        with open(path, encoding='utf-8') as handle:
            doc = json.load(handle)
    except (OSError, ValueError) as exc:
        raise Invalid(f'cannot read {path}: {exc}')
    if not isinstance(doc, dict):
        raise Invalid('the input must be a JSON object')
    unknown = sorted(set(doc) - TOP_FIELDS)
    if unknown:
        raise Invalid(f'unknown field(s): {", ".join(unknown)}')
    port = doc.get('listen_port')
    if not isinstance(port, int) or isinstance(port, bool) or not 1 <= port <= 65535:
        raise Invalid('listen_port must be an integer from 1 to 65535')
    gateway_name = doc.get('gateway_name', DEFAULT_GATEWAY_NAME)
    if not isinstance(gateway_name, str) or not GATEWAY_NAME.match(gateway_name):
        raise Invalid(f'gateway_name must be a DNS name with a dot (the compiler refuses one without): {gateway_name!r}')
    backends = doc.get('backends')
    if not isinstance(backends, list) or not backends:
        raise Invalid('backends must be a list with at least one entry')
    seen_key, seen_name = set(), set()
    clean = []
    for index, entry in enumerate(backends):
        where = f'backends[{index}]'
        if not isinstance(entry, dict):
            raise Invalid(f'{where} must be an object')
        unknown = sorted(set(entry) - BACKEND_FIELDS)
        if unknown:
            raise Invalid(f'{where}: unknown field(s): {", ".join(unknown)}')
        for need in ('key', 'server_name', 'upstream', 'network'):
            if need not in entry:
                raise Invalid(f'{where}: {need} is required')
        key = entry['key']
        if not isinstance(key, str) or not KEY.match(key):
            raise Invalid(f'{where}: key must match ^[a-z][a-z0-9-]{{1,31}}$: {key!r}')
        if key in seen_key:
            raise Invalid(f'{where}: key {key} is repeated')
        seen_key.add(key)
        server_name = dns_name(entry['server_name'], f'{where}: server_name')
        if server_name in seen_name:
            raise Invalid(f'{where}: server_name {server_name} is repeated')
        seen_name.add(server_name)
        host, host_port = upstream(entry['upstream'], f'{where}: upstream')
        header = entry.get('host_header')
        if header is not None:
            header = dns_name(header, f'{where}: host_header')
        network = entry['network']
        if not isinstance(network, str) or not NETWORK.match(network):
            raise Invalid(f'{where}: network is not a docker network name: {network!r}')
        clean.append({'key': key, 'server_name': server_name, 'host': host, 'port': host_port,
                      'host_header': header, 'network': network})
    if spec_path is not None:
        timeouts = route_timeouts(spec_path, gateway_name)
        for item in clean:
            item['wait'] = bridge_wait(timeouts[item['server_name']]) if item['server_name'] in timeouts else BRIDGE_FLOOR
    else:
        for item in clean:
            item['wait'] = BRIDGE_FLOOR
    return {'listen_port': port, 'gateway_name': gateway_name, 'backends': clean,
            'json_errors': spec_path is not None and json_errors(spec_path)}


def nginx_conf(doc: dict) -> str:
    port = doc['listen_port']
    tls = f'''    ssl_protocols TLSv1.2 TLSv1.3;
    ssl_certificate /bridge-tls/server.crt;
    ssl_certificate_key /bridge-tls/server.key;
    ssl_client_certificate /bridge-tls/ca.crt;
    ssl_verify_client on;
'''
    # 桥自己答的错打上记号（ADR-0038）；没有选统一报错时两段都是空的。proxy_intercept_errors 没有开，应用自己答的 502、504 原样过。
    hide = '\n      proxy_hide_header X-Idp-Bridge-Error;' if doc['json_errors'] else ''
    own = ''.join(f'''
    error_page {code} @bridge_{code};
    location @bridge_{code} {{
      default_type text/plain;
      add_header X-Idp-Bridge-Error {code} always;
      return {code} "{text}\\n";
    }}''' for code, text in ((502, 'the application cannot be reached'), (504, 'the application did not answer in time'))) if doc['json_errors'] else ''
    servers = []
    upstreams = []
    for item in doc['backends']:
        # key 只含小写字母、数字、连字符，且各不相同，所以 bridge_<key> 是合法且不重名的 upstream 名与 zone 名。
        upstreams.append(f'''  upstream bridge_{item['key']} {{
    zone bridge_{item['key']} 64k;
    server {item['host']}:{item['port']} resolve max_fails=0;
    keepalive 64;
    keepalive_timeout 1s;
  }}
''')
        host_header = item['host_header'] or '$host'
        servers.append(f'''  # {item['key']}
  server {{
    listen {port} ssl;
    server_name {item['server_name']};
{tls}    # 请求体上限由 front 按入口规格的 max_request_body 按后端定，到这里的已经过了那一关；桥只要不压低它。
    # 64m 是那个字段的上界（mkfront.py 的 BODY_PATTERN），两处要一起改。
    client_max_body_size 64m;
    location / {{
      if ($bridge_gateway = 0) {{ return 403; }}
      proxy_pass http://bridge_{item['key']};
      proxy_http_version 1.1;
      proxy_set_header Connection "";
      proxy_set_header Host {host_header};
      proxy_next_upstream off;
      proxy_connect_timeout 2s;
      proxy_read_timeout {item['wait']}s;
      proxy_send_timeout {item['wait']}s;{hide}
    }}{own}
  }}
''')
    return f'''# 由 mkbridge.py 生成，不要手改。每个后端一个 server，按 server_name 选；没有对上的名字落到 default_server，答 404。
worker_processes 1;
pid /tmp/nginx.pid;
error_log /dev/stderr warn;
# 每个请求在桥上占两个连接（来自网关的、去应用的），所以 4096 的表约撑 2000 个并发请求；
# 描述符的上限取表的两倍（一个连接一个描述符，余量给监听、日志和临时文件）（ADR-0035）。
worker_rlimit_nofile 8192;
events {{ worker_connections 4096; }}
http {{
  log_format bridge '$remote_addr verify=$ssl_client_verify dn="$ssl_client_s_dn" sni=$ssl_server_name server=$server_name $request_method $uri -> $status';
  access_log /dev/stdout bridge;
  server_tokens off;
  client_body_temp_path /tmp/client_temp;
  proxy_temp_path /tmp/proxy_temp;
  fastcgi_temp_path /tmp/fastcgi_temp;
  uwsgi_temp_path /tmp/uwsgi_temp;
  scgi_temp_path /tmp/scgi_temp;
  # Docker 的解析器。upstream 里的 server 写 resolve：应用的容器重启之后地址会变，不能只在启动时解析一次，
  # 而 resolve 让 nginx 在运行中按解析器给的有效期（这里 5 秒）重新解析；启动时某个名字解析不了也不拦着桥起来
  # （桥由所有后端共用，一个应用还没起不能让别的后端也起不来），那个后端在名字出现之前答 502，出现之后自己好。
  resolver 127.0.0.11 valid=5s;
  # 桥保持到应用的连接（ADR-0035）：以前每个请求新开一条，关掉的连接在 TIME_WAIT 里停 60 秒，临时端口（28232 个）
  # 约 470 请求/秒就耗尽。保持的连接闲置 1 秒就由桥关掉（keepalive_timeout 1s），这是故意的短：
  # 桥不重放请求（proxy_next_upstream off，非幂等的写请求重放不得），保持的连接如果恰好被应用先关了，
  # 这个请求就是 502。常见服务器的闲置超时是 gunicorn 2 秒、uvicorn 5 秒、Node 5 秒，1 秒在它们之下，
  # 所以应用还没来得及关，桥先关了；后端忙的时候（这才是要复用的时候）连接来回用得上，后端闲着就开新连接，与以前一样。
  # 应用的闲置超时若小于 1 秒，这个保证不成立，要么调大应用的，要么这里改小。
  # max_fails=0：每个 upstream 只有一个 server，不要因为一次连不上就把它标成不可用。
  map $ssl_client_s_dn $bridge_gateway {{
    default 0;
    "CN=gateway" 1;
  }}
{chr(10).join(upstreams)}{chr(10).join(servers)}  server {{
    listen {port} ssl default_server;
    server_name _;
{tls}    location / {{ return 404; }}
  }}
}}
'''


def compose_overlay(doc: dict) -> str:
    port = doc['listen_port']
    grace = min(STOP_GRACE_CAP, max(item['wait'] for item in doc['backends']))
    networks = sorted({item['network'] for item in doc['backends']})
    service_networks = '\n'.join(f'      {name}: {{}}' for name in networks)
    declared = '\n'.join(f'  {name}:\n    external: true' for name in networks)
    return f'''# 同机、明文 HTTP 的后端前面的桥。叠加文件，与 compose.yml 一起用；由 mkbridge.py 生成，不要手改。
# 照 pdp-mtls.yml 写的，加固相同；配置在同目录的 backend-bridge.nginx.conf（也是 mkbridge.py 生成的）。
#   - 网关按名字 backend-bridge:{port} 连它（入口规格的 upstream_host 写 {doc['gateway_name']}，那是同一个服务在项目网络上的别名：
#     编译器不收没有点的名字），所以出口的规则把这一跳像别的后端一样钉住。网关自己的网络命名空间不加入应用的网络。
#   - 监听用 ${{BRIDGE_TLS_DIR}} 里的 server.crt、server.key，要求客户端证书由同目录的 ca.crt 签发，并且 subject 的 CN 是 gateway，
#     不是别的。认的是 CN，不是 SAN 里的 URI。每个后端按 server_name 选，别的名字答 404。
#   - 转给应用用明文 HTTP，经应用自己的 docker 网络（下面声明为外部网络）。应用原有的入口（它发布的端口、宿主机上的站点）一处不动，
#     仍然够得着：桥只保证经这条路到应用的只有网关。
#   - 不发布端口。
services:
  backend-bridge:
    restart: "no"
    read_only: true
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    image: ${{FRONT_IMAGE:-public.ecr.aws/nginx/nginx-unprivileged:stable-alpine@sha256:c3fc8fa482be50ef709c6438eb1bc98d50dbfe5a9b48be90711b8814f4dfd701}}
    user: "${{CONTROL_USER:?see .env}}"
    entrypoint: ["nginx", "-c", "/etc/backend-bridge/nginx.conf", "-g", "daemon off;"]
    volumes:
      - "${{BRIDGE_TLS_DIR:?see .env}}:/bridge-tls:ro"
      - "./backend-bridge.nginx.conf:/etc/backend-bridge/nginx.conf:ro"
    networks:
      default:
        aliases:
          - {doc['gateway_name']}
{service_networks}
    tmpfs:
      - /tmp
    # 在途的请求最多要等应用这么久（各后端里最长的等待时间，封顶 {STOP_GRACE_CAP} 秒：front 和网关也只等这么久）。
    stop_grace_period: {grace}s
networks:
{declared}
'''


def write_atomic(directory: str, name: str, text: str) -> None:
    fd, tmp = tempfile.mkstemp(dir=directory, prefix='.' + name)
    with os.fdopen(fd, 'w', encoding='utf-8') as handle:
        handle.write(text)
    os.chmod(tmp, 0o644)
    os.replace(tmp, os.path.join(directory, name))


def main(argv: list[str]) -> int:
    if len(argv) not in (3, 4):
        print('usage: mkbridge.py <bridge.json> <output dir> [<ingress compile spec.json>]', file=sys.stderr)
        return 2
    try:
        doc = load(argv[1], argv[3] if len(argv) == 4 else None)
    except Invalid as exc:
        print(f'mkbridge: {exc}', file=sys.stderr)
        return 1
    os.makedirs(argv[2], exist_ok=True)
    write_atomic(argv[2], 'backend-bridge.nginx.conf', nginx_conf(doc))
    write_atomic(argv[2], 'backend-bridge.yml', compose_overlay(doc))
    print(f'mkbridge: {len(doc["backends"])} backend(s) in {argv[2]}')
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
