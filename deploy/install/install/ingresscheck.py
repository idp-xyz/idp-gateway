#!/usr/bin/env python3
"""入口池安装前的核对：入口编译规格（和桥的 bridge.json）与 compose 文件、mkpki.sh 对得上。只用标准库。

    ingresscheck.py <入口编译规格.json> [<bridge.json>]     核对；不对就把每一条写到标准错误，退出码 2
    ingresscheck.py --bridge-names <bridge.json>            把桥所有的 server_name 用逗号连起来写到标准输出（给 mkpki.sh --server-leaf）
    ingresscheck.py --drain <入口编译规格.json>              网关停下时在途的请求最多再等多久（.env 的 GATEWAY_DRAIN）；compose.yml 的默认值够用时什么都不写

每个后端要有 max_request_body（写法与上限归 mkfront.py）；核对通过时把其中最大的一个写到标准输出：宿主机 nginx 站点的
client_max_body_size 要不小于它，否则那个后端的大请求先在站点那一层被拒（站点文件不在这里，这里看不见它，README「入口池」）。
每个后端要有 route_timeout（1 秒到 300 秒，ADR-0034 决定 1），也把 front 等得最久的那个值写到标准输出：宿主机站点的 proxy_read_timeout 要大于它
（front 等 max(10 秒, route_timeout + 1 秒)，桥等 max(15 秒, route_timeout + 6 秒)，都由 mkfront.py、mkbridge.py 从规格算出，
网关的 route_timeout 最短，所以出了超时答的总是网关；站点短于它，调用方得到的是站点自己的 504）。response_location 只收 STRIP 或 PREFIX_PATH。
只核对规格里别处核不到的那几处：compose.yml 和 front 把端口写死了，mkpki.sh 把发布器的身份写死了，桥的名字和端口在 bridge.json 里。
其余字段（受众、路由、超时……）归 gateway-control compile，这里不管。
入口池必须带限流服务（ADR-0031 决策 5：封禁表在限流服务里，没有它就没有封禁，也没有按调用方的限额）：规格要有 pool.limiter
指向 gateway-limiter.yml 的别名和端口。没有 pool.limiter 的规格被拒绝，因为不问限流服务的路由也就没有封禁这一道。
site.env 里没有 LIMITS_FILE 同样被拒绝，那一条由 install.sh 在调用这里之前挡下，写的是怎么补。限额文件本身不在这里读：
解析在 gateway-limiter 里（`gateway-limiter check --limits`，install.sh layout 在换入之前用它），这里不另写一份。
bridge.json 的写法归 mkbridge.py，这里直接用它的读法。
"""
import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import mkbridge  # noqa: E402
import mkfront  # noqa: E402

# compose.yml 里 GATEWAY_DRAIN 的默认值，和它的上限（gateway_drain）。
DRAIN_DEFAULT = 15
DRAIN_CAP = 50

# 这几个值来自别处，不是这里定的：
#   8081、8443  deploy/compose/compose.yml（pin-egress 放行的回环端口、netns 映射的回读口）和 front 的 proxy_pass；
#   15000       入口规格示例和入口套件用的值，compose 文件里没有谁读它（回读路由转给它是编译器按规格生成的）；
#   publisher   install/mkpki.sh 给 publisher 叶子证书的 URI。
EXPECTED_POOL = {
    'listen_port': 8081,
    'readback_port': 8443,
    'admin_addr': '127.0.0.1:15000',
    'tls_dir': 'tls',
    'jwks_file': 'tls/jwks.json',
    'publisher_identity': 'spiffe://idp.test/gateway-control/publisher',
}
#   gateway-limiter.idp.test、9445  deploy/install/compose/gateway-limiter.yml 的网络别名和监听端口，证书的 DNS 名（mkpki.sh --limiter）。
EXPECTED_LIMITER = {
    'host': 'gateway-limiter.idp.test',
    'port': 9445,
    'tls_hostname': 'gateway-limiter.idp.test',
}


def load_json(path):
    try:
        with open(path, encoding='utf-8') as handle:
            return json.load(handle)
    except (OSError, ValueError) as exc:
        print(f'ingresscheck: 读不了 {path}：{exc}', file=sys.stderr)
        sys.exit(2)


def bridge_doc(path):
    try:
        return mkbridge.load(path)
    except mkbridge.Invalid as exc:
        print(f'ingresscheck: {path}：{exc}', file=sys.stderr)
        sys.exit(2)


def problems(spec, bridge):
    out = []
    if not isinstance(spec, dict) or spec.get('traffic_class') != 'INGRESS':
        return ['规格的 traffic_class 要是 INGRESS']
    pool = spec.get('pool') if isinstance(spec.get('pool'), dict) else {}
    for name, want in EXPECTED_POOL.items():
        if pool.get(name) != want:
            out.append(f'规格的 pool.{name} 是 {pool.get(name)!r}，这套 compose 文件要 {want!r}')
    limiter = pool.get('limiter')
    if not isinstance(limiter, dict):
        out.append('入口池必须带限流服务（ADR-0031 决策 5），规格却没有 pool.limiter：路由不会问限流服务，封禁和限额都不起作用；'
                   '加上 pool.limiter（字段见 contracts/gateway/ingress-compile-spec.schema.json，这套 compose 文件要的 host 与 tls_hostname 是 '
                   f'{EXPECTED_LIMITER["host"]}，port 是 {EXPECTED_LIMITER["port"]}）')
    else:
        for name, want in EXPECTED_LIMITER.items():
            if limiter.get(name) != want:
                out.append(f'规格的 pool.limiter.{name} 是 {limiter.get(name)!r}，gateway-limiter.yml 要 {want!r}')
    default_name = mkbridge.DEFAULT_GATEWAY_NAME
    for index, backend in enumerate(spec.get('backends') or []):
        if not isinstance(backend, dict):
            continue
        where = f'backends[{index}]（{backend.get("key")}）'
        size = backend.get('max_request_body')
        if not isinstance(size, str) or not mkfront.BODY.match(size):
            out.append(f'{where} 没有合格的 max_request_body（1k 到 999k 或 1m 到 64m，必填，没有默认值）：{size!r}')
        timeout = backend.get('route_timeout')
        if not isinstance(timeout, str) or not mkfront.TIMEOUT.match(timeout):
            out.append(f'{where} 没有合格的 route_timeout（1s 到 300s，必填）：{timeout!r}')
        location = backend.get('response_location', 'STRIP')
        if location not in mkfront.RESPONSE_LOCATIONS:
            out.append(f'{where} 的 response_location 是 {location!r}，只收 STRIP 或 PREFIX_PATH')
        host = backend.get('upstream_host')
        if bridge is None:
            if host == default_name:
                out.append(f'{where} 的 upstream_host 是桥 {default_name}，但 site.env 没有 BRIDGE_SPEC')
            continue
        if host != bridge['gateway_name']:
            continue
        servers = [item['server_name'] for item in bridge['backends']]
        if backend.get('upstream_sni') not in servers:
            out.append(f'{where} 的 upstream_sni {backend.get("upstream_sni")!r} 不是桥的 server_name（{", ".join(servers)}）')
        if backend.get('upstream_port') != bridge['listen_port']:
            out.append(f'{where} 的 upstream_port {backend.get("upstream_port")!r} 不是桥的 listen_port {bridge["listen_port"]}')
    return out


def largest_body(spec):
    """各后端 max_request_body 里最大的那个和它的后端；规格已经核过没有问题才调用。"""
    return max(((item['max_request_body'], item['key']) for item in spec['backends']),
               key=lambda pair: mkfront.body_bytes(pair[0]))


def longest_wait(spec):
    """front 等得最久的秒数和它的后端；规格已经核过没有问题才调用。宿主机站点的 proxy_read_timeout 要大于它。"""
    return max(((mkfront.front_wait(mkfront.timeout_seconds(item['route_timeout'])), item['key']) for item in spec['backends']))


def gateway_drain(spec):
    """网关停下时在途请求的时限（秒）：各后端里最长的 route_timeout 加 6 秒，不足 15 秒按 15 秒，与桥的等待时间同一个算法；
    封顶 50 秒：容器的停止时限是 60 秒，网关关请求记录的导出最多另用 5 秒。超过 44 秒的请求在重启时仍可能被切断。"""
    return min(DRAIN_CAP, max(mkbridge.bridge_wait(mkfront.timeout_seconds(item['route_timeout'])) for item in spec['backends']))


def main(argv):
    if len(argv) == 3 and argv[1] == '--drain':
        seconds = gateway_drain(load_json(argv[2]))
        if seconds > DRAIN_DEFAULT:
            print(f'{seconds}s')
        return 0
    if len(argv) == 3 and argv[1] == '--bridge-names':
        print(','.join(item['server_name'] for item in bridge_doc(argv[2])['backends']))
        return 0
    if len(argv) not in (2, 3):
        print(__doc__, file=sys.stderr)
        return 2
    bridge = bridge_doc(argv[2]) if len(argv) == 3 else None
    spec = load_json(argv[1])
    found = problems(spec, bridge)
    for line in found:
        print(f'ingresscheck: {line}', file=sys.stderr)
    if found:
        return 2
    size, key = largest_body(spec)
    print(f'ingresscheck: 最大的 max_request_body 是 {size}（后端 {key}）：宿主机 nginx 站点的 client_max_body_size 要不小于它')
    wait, key = longest_wait(spec)
    print(f'ingresscheck: front 等得最久的是 {wait}s（后端 {key}，route_timeout 加 1 秒，不足 10 秒按 10 秒）：宿主机 nginx 站点的 proxy_read_timeout 和 proxy_send_timeout 要大于它')
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
