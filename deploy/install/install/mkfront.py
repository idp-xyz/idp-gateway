#!/usr/bin/env python3
"""入口池的 front：由入口编译规格生成 nginx 配置和 compose 叠加文件。

    mkfront.py <入口编译规格.json> <输出目录>

读的就是编译器读的那一份规格，只取 traffic_class、pool.listen_port、pool.caller_errors、backends[].key、backends[].hostname、backends[].max_request_body、
backends[].route_timeout、backends[].response_location。其余字段（含未知字段）归编译器核，这里不管。

输出（同样的输入得到同样的字节）：
  ingress-front.nginx.conf   对外只有一个域名：第一段路径是后端的 key，按请求行的原文切开，
                             后面的部分一个字节不改地交给网关，Host 换成那个后端的 hostname
  ingress-front.yml          compose 叠加文件，只把 front 服务的配置挂载换成上面那个文件
  ingress-errors.js          只有规格写了 pool.caller_errors: "JSON" 才有：同目录的那一份原样拷过去，见下面「报错」

为什么按请求行的原文切（ADR-0027「去前缀按请求行的原文切」）：location 里的 rewrite 或带 URI 的 proxy_pass
都先让 nginx 把路径规范化（编码的斜杠变斜杠、.. 被折掉、// 并成 /）再转；那样网关拒绝什么就取决于 nginx 怎么规范化。
这里对 $request_uri 用 map 取第一段和它后面的全部，proxy_pass 带变量，网关看到的路径与调用方写的一字不差。

请求体上限按后端定（max_request_body）：client_max_body_size 不收变量，只能写在 location 里，而 location 是按规范化之后的
路径选的（上面说的那个理由，不能让它决定转给谁）。所以第一个 location 仍按原文的 key 选后端，然后用内部重定向
（rewrite ... last）到那个后端自己的 location，上限和 proxy_pass 在那里。重定向的目标由 $ig_key 拼出，$ig_key 来自原文，
所以「转给谁」与「用谁的上限」永远是同一个后端；外面的请求够不到那些内部 location（internal）。

等多久也按后端定（ADR-0034 决定 1）：超时只在规格里写一处，就是后端的 route_timeout，由网关执行。front 要等得比它久，
调用方看到的才是网关答的 504（正文是文字）和网关完整的记录，不是这里造出来的 HTML 504：每个后端的 proxy_read_timeout 与
proxy_send_timeout 取 max(10 秒, route_timeout + 1 秒)。10 秒是以前写死的值，route_timeout 不超过 9 秒的规格（现在所有的）
得到的是和以前一个字节不差的文件，已有池的容器不会因此重建；超过的才在那个后端自己的 location 里多两行。
桥那一跳的同一件事在 mkbridge.py（它从同一份规格取 route_timeout）。

应答里的 Location（ADR-0034 决定 2）：规格里后端的 response_location 不写或 STRIP，网关去掉它，这里什么也不写；
PREFIX_PATH 时网关放行，这个后端的 location 里把应用送来的 Location 换成校验过的值再交给调用方：
只收以单个 / 开头、其后全是可打印 ASCII（没有空格和反斜杠）、不超过 4096 字节的路径，加上 /<key> 再给；
绝对地址、//主机、相对写法、非 ASCII、控制字符、空值一律丢掉，调用方得不到 Location。写不出站外的地址，
因为给出的值永远以 /<key>/ 或 /<key> 开头。Set-Cookie 不在这里管，网关永远去掉它。

报错（ADR-0038）：规格写了 pool.caller_errors: "JSON"，front 给每个请求一个编号（$request_id，调用方自己送的 X-Request-Id 不用），
连同请求交给网关记进访问日志，并在每个应答上还给调用方；网关、限流服务和 front 自己答的错换成同一个 JSON 形状，应用答的不动
（怎么分，见 ingress-errors.js）。没写这一项的规格，生成的两个文件与以前一字不差，也没有第三个。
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


# route_timeout 的写法在这里和编译规格 schema 的 backend.route_timeout、编译器的 ingressRouteTimeoutMax 各有一份（测试对着同一批取值守着）：
# 1 秒到 300 秒，单位只有秒。上界的理由：front 和桥要等得比它久，宿主机站点的 proxy_read_timeout 也要超过它。
TIMEOUT_PATTERN = r'(?:[1-9][0-9]?|[12][0-9]{2}|300)s'
TIMEOUT = re.compile(rf'^{TIMEOUT_PATTERN}$')
# 以前写死在 front 里的等待时间。route_timeout 不超过 9 秒时仍写这个值，生成的文件与以前一字不差。
FRONT_FLOOR = 10
FRONT_MARGIN = 1
RESPONSE_LOCATIONS = ('STRIP', 'PREFIX_PATH')
# pool.caller_errors 只有这一个取值；不写就是各处自己的写法（网关是纯文字，front 是 HTML）。
CALLER_ERRORS = 'JSON'
ERRORS_JS = 'ingress-errors.js'
# front 自己会答的错：请求读不懂、没登记的前缀、正文太大、连不上网关、网关没有在时限内答。名字对着 ingress-errors.js 里的函数。
OWN_ERRORS = (400, 404, 413, 502, 504)
# Location 只收这一种：单个 / 开头（// 和 /\ 不收，浏览器把它们当成别的主机），其后是可打印 ASCII，没有空格（0x21 到 0x7e）和反斜杠，
# 一共不超过 4096 字节。\x5c 是反斜杠，nginx 的引号字符串里不能直接写它。
LOCATION_REGEX = r'^/(?![/\x5c])[\x21-\x5b\x5d-\x7e]{0,4095}$'
# 带 Location 的应答头放得进 proxy_buffer_size：默认 4k 时 4000 字节的 Location 就让 front 答 502，4096 字节的上限放不进。
# proxy_busy_buffers_size 不能小于它（默认是它的两倍，超过 proxy_buffers 总量减一块时 nginx -t 不过）。
LOCATION_BUFFER = '16k'


def timeout_seconds(value: str) -> int:
    return int(value[:-1])


def front_wait(route_timeout: int) -> int:
    """front 等这个后端的秒数：比网关的 route_timeout 至少长 1 秒，且不短于以前写死的 10 秒。"""
    return max(FRONT_FLOOR, route_timeout + FRONT_MARGIN)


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
    errors = pool.get('caller_errors')
    if errors is not None and errors != CALLER_ERRORS:
        raise Invalid(f'pool.caller_errors must be {CALLER_ERRORS} or left out: {errors!r}')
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
        timeout = entry.get('route_timeout')
        if not isinstance(timeout, str) or not TIMEOUT.match(timeout):
            raise Invalid(f'{where}: route_timeout is required, 1s to 300s: {timeout!r}')
        location = entry.get('response_location', 'STRIP')
        if location not in RESPONSE_LOCATIONS:
            raise Invalid(f'{where}: response_location must be STRIP or PREFIX_PATH: {location!r}')
        clean.append({'key': key, 'host': host, 'size': size, 'timeout': timeout_seconds(timeout), 'prefix_location': location == 'PREFIX_PATH'})
    return {'port': port, 'backends': clean, 'json_errors': errors == CALLER_ERRORS}


def nginx_conf(doc: dict) -> str:
    entries = '\n'.join(f'        {item["key"]} {item["host"]};' for item in doc['backends'])
    # 每个后端一个内部 location：上限和转发写在这里。proxy_set_header Host 在 server 一层，这里不重复（有一条就会盖掉继承）。
    # 等待时间 10 秒是 server 一层的值；这个后端要更久时才在这里覆盖（route_timeout 不超过 9 秒的规格里一行都不多，与以前相同）。
    # 带 Location 的后端：先收下应用的所有 Location 头不给调用方（proxy_hide_header），再由 $ig_location 校验过的那一个加上去。
    parts = []
    for item in doc['backends']:
        wait = front_wait(item['timeout'])
        timeouts = '' if wait == FRONT_FLOOR else f'''
            proxy_read_timeout {wait}s;
            proxy_send_timeout {wait}s;'''
        location = f'''
            proxy_buffer_size {LOCATION_BUFFER};
            proxy_busy_buffers_size {LOCATION_BUFFER};
            proxy_redirect off;
            proxy_hide_header Location;
            add_header Location $ig_location always;''' if item['prefix_location'] else ''
        if doc['json_errors']:
            # 一个 location 里写了自己的 add_header，server 一层的就不再继承，所以编号在这里再写一遍。
            repeat = '\n            add_header X-Request-Id $request_id always;' if item['prefix_location'] else ''
            location += f'''{repeat}
            js_header_filter errors.header;
            js_body_filter errors.body buffer_type=buffer;'''
        parts.append(f'''
        location = /_ig/{item['key']} {{
            internal;
            client_max_body_size {item['size']};{timeouts}{location}
            proxy_pass http://127.0.0.1:{doc['port']}$ig_rest;
        }}''')
    backends = '\n'.join(parts)
    # 校验过的 Location：只有选了 PREFIX_PATH 的后端才用到，没有这样的后端时这一段不写（文件与以前一字不差）。
    # 值里的 $ig_key 是原文里的 key，内部 location 的名字也由它拼出，所以加上的前缀永远是这个后端自己的。
    location_map = f'''
    # 应用送来的 Location 变成给调用方的 Location（ADR-0034 决定 2）：合格的得到 /<key> 加原值，其余得到空串，空串的头 nginx 不发。
    # 应用送来几个 Location 头，nginx 的 $upstream_http_location 只给第一个；其余的由 proxy_hide_header 挡下，到不了调用方。
    map $upstream_http_location $ig_location {{
        default "";
        "~{LOCATION_REGEX}" "/$ig_key$upstream_http_location";
    }}
''' if any(item['prefix_location'] for item in doc['backends']) else ''
    # 报错的三段：装 njs 模块、装脚本、server 一层的编号与 front 自己的错误页。没选 JSON 时三段都是空的（文件与以前一字不差）。
    json_errors = doc['json_errors']
    load_module = 'load_module modules/ngx_http_js_module.so;\n' if json_errors else ''
    errors_http = '''
    # 报错的统一形状与请求编号（ADR-0038），脚本与这份文件在同一个目录。
    js_path /etc/front/;
    js_import errors from errors.js;
    js_var $ig_error "";
''' if json_errors else ''
    # 不用命名 location：网址读不懂的请求（比如路径里有 %00）没有 URI，nginx 跳不进命名 location，会答 500（2026-12-23 量到）。
    # 名字以下划线开头，与后端的 key（小写字母开头）撞不上；外面的请求够不到（internal）。
    pages = '\n'.join(f'        error_page {code} /_ig_error/{code};' for code in OWN_ERRORS)
    # 跳进来的请求还带着原来的正文，这里不再核一次大小：不写 0，没登记的前缀带着大正文得到的是 413 而不是 404（量到的）。
    named = '\n'.join(f'        location = /_ig_error/{code} {{ internal; client_max_body_size 0; js_content errors.e{code}; }}' for code in OWN_ERRORS)
    errors_server = f'''
        # 每个请求一个编号：交给网关记下，也还给调用方。调用方自己送的 X-Request-Id 不用；应用应答里的同名头不外传，编号只有一个。
        proxy_set_header X-Request-Id $request_id;
        proxy_hide_header X-Request-Id;
        proxy_hide_header X-Idp-Answered-By;
        proxy_hide_header X-Idp-Bridge-Error;
        add_header X-Request-Id $request_id always;
{pages}
{named}
''' if json_errors else ''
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

{load_module}worker_processes 1;
# 每个转发的请求占两个连接（调用方的、去上游的），表 4096 约撑 2000 个并发请求；描述符的上限取表的两倍（ADR-0035）。
worker_rlimit_nofile 8192;
pid /tmp/nginx.pid;
error_log stderr warn;

events {{
    worker_connections 4096;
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
{location_map}{errors_http}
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
{errors_server}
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


def compose_overlay(json_errors: bool = False) -> str:
    script = f'      - "./{ERRORS_JS}:/etc/front/errors.js:ro"\n' if json_errors else ''
    return '''# 入口池的 front 配置：叠加文件，与 compose.yml 一起用；由 mkfront.py 生成，不要手改。
# 只用于入口池；出站池仍用 front.nginx.conf。
# 只改 front 服务的配置挂载：容器里的路径与 compose.yml 的相同，所以这一条替换它的那一条，其余都不动。
services:
  front:
    volumes:
      - "./ingress-front.nginx.conf:/etc/front/nginx.conf:ro"
''' + script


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
    write_atomic(argv[2], 'ingress-front.yml', compose_overlay(doc['json_errors']))
    script = os.path.join(argv[2], ERRORS_JS)
    if doc['json_errors']:
        with open(os.path.join(os.path.dirname(os.path.abspath(__file__)), ERRORS_JS), encoding='utf-8') as handle:
            write_atomic(argv[2], ERRORS_JS, handle.read())
    elif os.path.exists(script):
        os.remove(script)   # 规格不再要它：留着会让人以为还在用
    print(f'mkfront: {len(doc["backends"])} backend(s) in {argv[2]}')
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
