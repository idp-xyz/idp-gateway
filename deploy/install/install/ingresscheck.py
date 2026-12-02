#!/usr/bin/env python3
"""入口池安装前的核对：入口编译规格（和桥的 bridge.json）与 compose 文件、mkpki.sh 对得上。只用标准库。

    ingresscheck.py [--with-limiter] <入口编译规格.json> [<bridge.json>]     核对；不对就把每一条写到标准错误，退出码 2
    ingresscheck.py --bridge-names <bridge.json>            把桥所有的 server_name 用逗号连起来写到标准输出（给 mkpki.sh --server-leaf）

每个后端要有 max_request_body（写法与上限归 mkfront.py）；核对通过时把其中最大的一个写到标准输出：宿主机 nginx 站点的
client_max_body_size 要不小于它，否则那个后端的大请求先在站点那一层被拒（站点文件不在这里，这里看不见它，README「入口池」）。
只核对规格里别处核不到的那几处：compose.yml 和 front 把端口写死了，mkpki.sh 把发布器的身份写死了，桥的名字和端口在 bridge.json 里。
其余字段（受众、路由、超时……）归 gateway-control compile，这里不管。
--with-limiter 是 site.env 写了 LIMITS_FILE：规格要有 pool.limiter 指向 gateway-limiter.yml 的别名和端口；不带它，规格不许有
pool.limiter（路由会问一个没人起的服务，失败即拒绝，对一切带有效令牌的请求答 503，装的时候就拦下）。限额文件本身不在这里读：
解析在 gateway-limiter 里，这里不另写一份；文件有毛病，`start` 起限流服务时它拒绝启动（README「入口池」）。bridge.json 的写法归 mkbridge.py，这里直接用它的读法。
"""
import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import mkbridge  # noqa: E402
import mkfront  # noqa: E402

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


def problems(spec, bridge, with_limiter=False):
    out = []
    if not isinstance(spec, dict) or spec.get('traffic_class') != 'INGRESS':
        return ['规格的 traffic_class 要是 INGRESS']
    pool = spec.get('pool') if isinstance(spec.get('pool'), dict) else {}
    for name, want in EXPECTED_POOL.items():
        if pool.get(name) != want:
            out.append(f'规格的 pool.{name} 是 {pool.get(name)!r}，这套 compose 文件要 {want!r}')
    limiter = pool.get('limiter')
    if with_limiter:
        if not isinstance(limiter, dict):
            out.append('site.env 写了 LIMITS_FILE，规格却没有 pool.limiter：路由不会问限流服务，限额不起作用')
        else:
            for name, want in EXPECTED_LIMITER.items():
                if limiter.get(name) != want:
                    out.append(f'规格的 pool.limiter.{name} 是 {limiter.get(name)!r}，gateway-limiter.yml 要 {want!r}')
    elif limiter is not None:
        out.append('规格有 pool.limiter，但 site.env 没有 LIMITS_FILE：没人起限流服务，每条路由都会对带有效令牌的请求答 503')
    default_name = mkbridge.DEFAULT_GATEWAY_NAME
    for index, backend in enumerate(spec.get('backends') or []):
        if not isinstance(backend, dict):
            continue
        where = f'backends[{index}]（{backend.get("key")}）'
        size = backend.get('max_request_body')
        if not isinstance(size, str) or not mkfront.BODY.match(size):
            out.append(f'{where} 没有合格的 max_request_body（1k 到 999k 或 1m 到 64m，必填，没有默认值）：{size!r}')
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


def main(argv):
    if len(argv) == 3 and argv[1] == '--bridge-names':
        print(','.join(item['server_name'] for item in bridge_doc(argv[2])['backends']))
        return 0
    with_limiter = '--with-limiter' in argv
    argv = [item for item in argv if item != '--with-limiter']
    if len(argv) not in (2, 3):
        print(__doc__, file=sys.stderr)
        return 2
    bridge = bridge_doc(argv[2]) if len(argv) == 3 else None
    spec = load_json(argv[1])
    found = problems(spec, bridge, with_limiter)
    for line in found:
        print(f'ingresscheck: {line}', file=sys.stderr)
    if found:
        return 2
    size, key = largest_body(spec)
    print(f'ingresscheck: 最大的 max_request_body 是 {size}（后端 {key}）：宿主机 nginx 站点的 client_max_body_size 要不小于它')
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
