#!/usr/bin/env python3
"""入口池安装前的核对：入口编译规格（和桥的 bridge.json）与 compose 文件、mkpki.sh 对得上。只用标准库。

    ingresscheck.py <入口编译规格.json> [<bridge.json>]     核对；不对就把每一条写到标准错误，退出码 2
    ingresscheck.py --bridge-names <bridge.json>            把桥所有的 server_name 用逗号连起来写到标准输出（给 mkpki.sh --server-leaf）

只核对规格里别处核不到的那几处：compose.yml 和 front 把端口写死了，mkpki.sh 把发布器的身份写死了，桥的名字和端口在 bridge.json 里。
其余字段（受众、路由、超时……）归 gateway-control compile，这里不管。bridge.json 的写法归 mkbridge.py，这里直接用它的读法。
"""
import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import mkbridge  # noqa: E402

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
    default_name = mkbridge.DEFAULT_GATEWAY_NAME
    for index, backend in enumerate(spec.get('backends') or []):
        if not isinstance(backend, dict):
            continue
        where = f'backends[{index}]（{backend.get("key")}）'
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


def main(argv):
    if len(argv) == 3 and argv[1] == '--bridge-names':
        print(','.join(item['server_name'] for item in bridge_doc(argv[2])['backends']))
        return 0
    if len(argv) not in (2, 3):
        print(__doc__, file=sys.stderr)
        return 2
    bridge = bridge_doc(argv[2]) if len(argv) == 3 else None
    found = problems(load_json(argv[1]), bridge)
    for line in found:
        print(f'ingresscheck: {line}', file=sys.stderr)
    return 2 if found else 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
