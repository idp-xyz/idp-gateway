#!/usr/bin/env python3
"""入口池的 front：由入口编译规格生成 nginx 配置和 compose 叠加文件。

    mkfront.py <入口编译规格.json> <输出目录>

读的就是编译器读的那一份规格，只取 traffic_class、pool.listen_port、backends[].key、backends[].hostname、backends[].max_request_body。
其余字段（含未知字段）归编译器核，这里不管。

输出（同样的输入得到同样的字节）：
  ingress-front.nginx.conf   对外只有一个域名：第一段路径是后端的 key，按请求行的原文切开，
                             后面的部分一个字节不改地交给网关，Host 换成那个后端的 hostname
  ingress-front.yml          compose 叠加文件，只把 front 服务的配置挂载换成上面那个文件

为什么按请求行的原文切（ADR-0027「去前缀按请求行的原文切」）：location 里的 rewrite 或带 URI 的 proxy_pass
都先让 nginx 把路径规范化（编码的斜杠变斜杠、.. 被折掉、// 并成 /）再转；那样网关拒绝什么就取决于 nginx 怎么规范化。
这里对 $request_uri 用 map 取第一段和它后面的全部，proxy_pass 带变量，网关看到的路径与调用方写的一字不差。

请求体上限按后端定（max_request_body）：client_max_body_size 不收变量，只能写在 location 里，而 location 是按规范化之后的
路径选的（上面说的那个理由，不能让它决定转给谁）。所以第一个 location 仍按原文的 key 选后端，然后用内部重定向
（rewrite ... last）到那个后端自己的 location，上限和 proxy_pass 在那里。重定向的目标由 $ig_key 拼出，$ig_key 来自原文，
所以「转给谁」与「用谁的上限」永远是同一个后端；外面的请求够不到那些内部 location（internal）。
"""
from __future__ import annotations

import json
import os
import re
import sys
import tempfile

# 后端 key 的写法只在这里定义一次：编译规格 schema 的 backend.key 就是它；下面两个 map 里的正则从它拼出来。
KEY_PATTERN = r'[a-z][a-z0-9-]{1,31}'
KEY = re.compile(rf'^{KEY_PATTERN}$')
# 请求体上限的写法只在这里定义一次，编译规格 schema 的 backend.max_request_body 与编译器的同名正则是它的另两份抄本
# （测试对着同一批好坏取值守着）：nginx 的大小写法，1k 到 999k 或 1m 到 64m。不收 0（nginx 里是不限）和 g。
# 64m 的理由：网关不限也不缓冲请求体（量到 256 MiB 内存不涨），上限来自 front：它先把请求体收进 /tmp（tmpfs，占内存）再转。
BODY_PATTERN = r'(?:[1-9][0-9]{0,2}k|(?:[1-9]|[1-5][0-9]|6[0-4])m)'
BODY = re.compile(rf'^{BODY_PATTERN}$')


def body_bytes(size: str) -> int:
    """max_request_body 换成字节数，给 ingresscheck.py 比大小。"""
    return int(size[:-1]) * (1024 if size.endswith('k') else 1024 * 1024)


# 写进 nginx map 的值只许 DNS 字符；不放行引号、空白、分号、花括号、美元符。
LABEL = r'[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?'
DNS = re.compile(rf'^(?=.{{1,253}}$){LABEL}(?:\.{LABEL})*$')
# nginx map 自己的关键字：做 key 写进去会改掉 map 的含义（default 会让所有没登记的前缀落到那个后端）。
MAP_KEYWORDS = {'default', 'hostnames', 'include', 'volatile'}


class Invalid(Exception):
    pass


def load(path: str) -> dict:
    try:
        with open(path, encoding='utf-8') as handle:
            doc = json.load(handle)
    except (OSError, ValueError) as exc:
        raise Invalid(f'cannot read {path}: {exc}')
    if not isinstance(doc, dict):
        raise Invalid('the spec must be a JSON object')
    if doc.get('traffic_class') != 'INGRESS':
        raise Invalid(f'traffic_class must be INGRESS (egress pools keep front.nginx.conf): {doc.get("traffic_class")!r}')
    pool = doc.get('pool')
    port = pool.get('listen_port') if isinstance(pool, dict) else None
    if not isinstance(port, int) or isinstance(port, bool) or not 1 <= port <= 65535:
        raise Invalid('pool.listen_port must be an integer from 1 to 65535')
    backends = doc.get('backends')
    if not isinstance(backends, list) or not backends:
        raise Invalid('backends must be a list with at least one entry')
    seen_key, seen_host = set(), set()
    clean = []
    for index, entry in enumerate(backends):
        where = f'backends[{index}]'
        if not isinstance(entry, dict):
            raise Invalid(f'{where} must be an object')
        key = entry.get('key')
        if not isinstance(key, str) or not KEY.match(key):
            raise Invalid(f'{where}: key must match ^{KEY_PATTERN}$: {key!r}')
        if key in MAP_KEYWORDS:
            raise Invalid(f'{where}: key {key!r} is a keyword of the nginx map this file writes')
        if key in seen_key:
            raise Invalid(f'{where}: key {key} is repeated')
        seen_key.add(key)
        host = entry.get('hostname')
        if not isinstance(host, str) or not DNS.match(host):
            raise Invalid(f'{where}: hostname must be a lower-case DNS name (letters, digits, hyphen, dots): {host!r}')
        if host in seen_host:
            raise Invalid(f'{where}: hostname {host} is repeated')
        seen_host.add(host)
        size = entry.get('max_request_body')
        if not isinstance(size, str) or not BODY.match(size):
            raise Invalid(f'{where}: max_request_body is required, 1k to 999k or 1m to 64m (no default): {size!r}')
        clean.append((key, host, size))
    return {'port': port, 'backends': clean}


def nginx_conf(doc: dict) -> str:
    entries = '\n'.join(f'        {key} {host};' for key, host, _size in doc['backends'])
    # 每个后端一个内部 location：上限和转发写在这里。proxy_set_header Host 在 server 一层，这里不重复（有一条就会盖掉继承）。
    backends = '\n'.join(f'''
        location = /_ig/{key} {{
            internal;
            client_max_body_size {size};
            proxy_pass http://127.0.0.1:{doc['port']}$ig_rest;
        }}''' for key, _host, size in doc['backends'])
    return f'''# 入口池的 front：由 mkfront.py 从入口编译规格生成，不要手改。出站池的 front 仍是 front.nginx.conf。
#
# 对外一个域名：调用方请求 /<后端 key>/<后端自己的路径>。这里按请求行的原文取出第一段当 key，
# 后面的部分（含查询串）一个字节不改地交给网关，Host 换成那个后端的 hostname；网关按 Host 选路由、受众和白名单。
# 不用 rewrite，也不用带 URI 的 proxy_pass：那两种写法都先让 nginx 规范化路径（a%2Fb 变 a/b、.. 被折掉、// 并成 /），
# 网关拒绝什么就取决于 nginx 的规范化了（ADR-0027「去前缀按请求行的原文切」）。
# 没有登记的 key、没有末尾斜杠的 /<key>、大写、/x/../<key>/…、//<key>/…、/./<key>/… 与 / 都是 404，不到网关。
# 调用方送来的 Host 这里不看：公网的那个名字由宿主机的 nginx 站点管。送两个 Host 头的请求，
# 或没有 Host 头的请求，nginx 解析请求时自己答 400，下面没有哪一行是为此写的（与 front.nginx.conf 同）。
#
# 其余各项与 front.nginx.conf 相同：它们是池 front 的值，见那份文件的说明。

worker_processes 1;
pid /tmp/nginx.pid;
error_log stderr warn;

events {{
    worker_connections 256;
}}

http {{
    access_log off;
    server_tokens off;
    client_body_temp_path /tmp/client_body;
    proxy_temp_path /tmp/proxy;
    fastcgi_temp_path /tmp/fastcgi;
    uwsgi_temp_path /tmp/uwsgi;
    scgi_temp_path /tmp/scgi;

    # key 的写法与编译规格里后端的 key 相同（mkfront.py 里只定义一处）。正则带命名捕获，
    # 值写成 $k、$r：map 对 $request_uri 的原文匹配，不经规范化。
    map $request_uri $ig_key {{
        default "";
        "~^/(?<k>{KEY_PATTERN})/" $k;
    }}
    map $request_uri $ig_rest {{
        default "";
        "~^/{KEY_PATTERN}(?<r>/.*)$" $r;
    }}
    # 后端的 key 到它的 hostname（只在 front 与网关之间用）；没有登记的 key 得到空串，下面答 404。
    map $ig_key $ig_host {{
        default "";
{entries}
    }}

    server {{
        # compose.yml 把本机上收业务请求的那个地址映射到这个端口。
        listen 8080;

        # 一个请求只往网关送一次：非幂等的写操作，这一层和网关一样不能重放。
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_next_upstream off;
        proxy_connect_timeout 2s;
        # 池 front 的值：这里等网关最多 10 秒。路由的超时要定得比它短，调用方看到的才是网关答的 504，
        # 不是这里造出来的。
        proxy_read_timeout 10s;
        proxy_send_timeout 10s;
        # 网关按逻辑主机名选路由；写的是按 key 查出的那个名字，不是调用方的 Host。
        proxy_set_header Host $ig_host;

        # 这个 location 只做两件事：没登记的 key 答 404，登记了的重定向到那个后端自己的 location。
        # 它不转发也不读请求体，所以这里的 0（不限）没有「放行」的意思；没登记的 key 的大请求因此得到 404，不是 413。
        # server 一层不设上限，别的 location 漏写时落到 nginx 的默认 1m，不会落到不限。
        location / {{
            client_max_body_size 0;
            if ($ig_host = "") {{ return 404; }}
            rewrite ^ /_ig/$ig_key last;
        }}
{backends}
    }}
}}
'''


def compose_overlay() -> str:
    return '''# 入口池的 front 配置：叠加文件，与 compose.yml 一起用；由 mkfront.py 生成，不要手改。
# 只用于入口池；出站池仍用 front.nginx.conf。
# 只改 front 服务的配置挂载：容器里的路径与 compose.yml 的相同，所以这一条替换它的那一条，其余都不动。
services:
  front:
    volumes:
      - "./ingress-front.nginx.conf:/etc/front/nginx.conf:ro"
'''


def write_atomic(directory: str, name: str, text: str) -> None:
    fd, tmp = tempfile.mkstemp(dir=directory, prefix='.' + name)
    with os.fdopen(fd, 'w', encoding='utf-8') as handle:
        handle.write(text)
    os.chmod(tmp, 0o644)
    os.replace(tmp, os.path.join(directory, name))


def main(argv: list[str]) -> int:
    if len(argv) != 3:
        print('usage: mkfront.py <ingress compile spec.json> <output dir>', file=sys.stderr)
        return 2
    try:
        doc = load(argv[1])
    except Invalid as exc:
        print(f'mkfront: {exc}', file=sys.stderr)
        return 1
    os.makedirs(argv[2], exist_ok=True)
    write_atomic(argv[2], 'ingress-front.nginx.conf', nginx_conf(doc))
    write_atomic(argv[2], 'ingress-front.yml', compose_overlay())
    print(f'mkfront: {len(doc["backends"])} backend(s) in {argv[2]}')
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
