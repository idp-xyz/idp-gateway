#!/usr/bin/env python3
"""把一个出站池接上 gateway-fabric 要的那几份输入，和接上之前的核对。只用标准库（check 另要 PyYAML）。

    mkfabric.py base      --spec 编译规格 --policy authz/policy.json --issuer 签发者 --caller-host 调用方主机名 --out pool-base.json
    mkfabric.py bindings  --spec 编译规格 --workload-id 网关身份 [--signer-ref signer:…] --out bindings.json
    mkfabric.py check     --snapshot 手写快照 --policy authz/policy.json --compiled-gateway 编出的 yaml --compiled-policy 编出的登记表
    mkfabric.py ingress   <pool-base.json> [--state state.json]   入口池：核对有后端交给 Fabric，并列出每一个（ADR-0039）；
                                                       给了状态文件，再列出 Fabric 发布过而现在不在开放范围里的路由
    mkfabric.py ingress-target --spec 入口规格 --out 文件   入口池：贴进 Fabric 登记目标用的那一段，只有交给 Fabric 的后端；
                                                       不含密钥和应用的地址。读运维者自己写的规格就行（layout 之前）
    mkfabric.py open      <state.json>                 打印还没有结局的记录条数（0 才算没有在途的发布）
    mkfabric.py unit      --pool-name … --root … --user … --group … --listen … [--target-id …] --identity …
                          --readback-port … [--authz-port …] --staging-image … --staging-port …
                          [--ops-listen host:port --ops-client-ca 文件 --ops-identity URI]   → 标准输出是单元
                          --ops-*（ADR-0032 决策 10）三项一起给才开状态口；不给就一字不加
                          --authz-port 不给就是入口池：不带 --target-id、--bindings 和 --authz*（ADR-0039）

池的输入是 deploy/providers/<承运商>/compile-spec.json（样例值）加本机的值：签发者、调用方主机名来自 site.env，
租户、客户端和账户来自这个池已经在用的 authz/policy.json。这样编出来的登记表和那份文件里的行是同一批行，
check 把这一点和网关配置一起核对；对不上就退出码 1，install.sh 不往下切。"""
import argparse, copy, json, os, re, sys

# mkpolicy.py 拒绝的占位值：样例没有换成本机的值，就不该往下走。
PLACEHOLDERS = ('TENANT-ID-', 'CLIENT-ID-', 'account-blue', 'account-green')
HOST = re.compile(r'^(?:[a-z0-9-]+\.)+[a-z]{2,}$')
# 状态词来自 internal/fabricpub/domain/state.go：Terminal() 为真的几个。UNKNOWN、PARTIAL 不算有结局，还等对账。
TERMINAL = {'ACTIVE', 'REJECTED', 'CANCELED', 'FAILED', 'SUPERSEDED', 'REVOKED'}


class Refused(Exception):
    pass


def _load(path):
    with open(path, encoding='utf-8') as f:
        return json.load(f)


def _write(path, doc):
    with open(path, 'w', encoding='utf-8') as f:
        json.dump(doc, f, indent=2, ensure_ascii=False)
        f.write('\n')


def access_from_policy(policy):
    """从池里在用的登记表取出 access：每一行的三项必须一样（mkpolicy.py 就是这样写的），不一样说明有人手改过，
    这里不替人挑一行。"""
    rows = policy.get('registered_operations')
    if not isinstance(rows, list) or not rows:
        raise Refused('authz/policy.json 里没有 registered_operations')
    first = rows[0]
    keys = ('allowed_tenants', 'accounts_by_tenant', 'allowed_service_ids')
    for k in keys:
        if not first.get(k):
            raise Refused(f'authz/policy.json 第一行没有 {k}')
    for row in rows[1:]:
        for k in keys:
            if row.get(k) != first[k]:
                raise Refused(f'authz/policy.json 各行的 {k} 不一样（{row.get("route_id")}）：一个池只带一个租户、一组客户端、一个账户，'
                              '手改过的登记表没有办法原样换成 gateway-fabric 的目录')
    access = {k: copy.deepcopy(first[k]) for k in keys}
    if set(access['accounts_by_tenant']) != set(access['allowed_tenants']):
        raise Refused('accounts_by_tenant 的租户与 allowed_tenants 不一致')
    text = json.dumps(access)
    for p in PLACEHOLDERS:
        if p in text:
            raise Refused(f'authz/policy.json 里还是样例的占位值（{p}…）')
    return access


def build_pool_base(spec, policy, issuer, caller_host):
    """样例规格 + 本机的值。缺哪一样就拒绝，不补默认值（租户取值留给租户）。"""
    for k in ('pool', 'provider', 'access', 'routes'):
        if k not in spec:
            raise Refused(f'编译规格里没有 {k}')
    if not issuer or re.search(r'\s', issuer) or not issuer.startswith(('http://', 'https://')):
        raise Refused('签发者（ISSUER）要写成 http(s):// 开头、不带空白的地址')
    if not caller_host or not HOST.match(caller_host):
        raise Refused('调用方主机名（CALLER_HOST）要写成带点的小写域名')
    version = policy.get('version')
    notes = policy.get('notes')
    if not isinstance(version, str) or not version:
        raise Refused('authz/policy.json 没有 version')
    if not isinstance(notes, str) or not notes:
        raise Refused('authz/policy.json 没有 notes')
    base = copy.deepcopy(spec)
    access = access_from_policy(policy)
    access['policy_notes'] = notes
    base['access'] = access
    base['pool']['jwt_issuer'] = issuer
    base['pool']['caller_hostname'] = caller_host
    # 登记表版本串的前缀沿用池里现在的；gateway-fabric 每次发布在它后面接 -g<代次>-<摘要>。
    base['provider']['policy_version'] = version
    return base


def build_bindings(spec, workload_id, signer_ref=''):
    """承运商的凭据绑定，字段与取值照 internal/fabricpub/domain/binding.go：万邦是 API_KEY，顺丰是 HMAC_REQUEST_SIGNING 并要签名器引用。"""
    provider = spec['provider']
    pid = provider['provider_id']
    if not workload_id:
        raise Refused('网关的工作负载身份为空')
    b = {
        'binding_id': 'bind-' + pid,
        'provider_id': pid,
        'environment': spec['pool']['environment'],
        'account_resolution': 'GATEKEEPER_AUTHORIZED_ACCOUNT',
        'gateway_workload_id': workload_id,
        'authorized_credential_ref': provider['credential_binding_ref'],
        'approval_ref': spec['routes'][0]['approval_ref'],
    }
    if pid == 'sfintl':
        if not re.match(r'^signer:[A-Za-z0-9._/-]+$', signer_ref or ''):
            raise Refused('顺丰的绑定要 signer:… 形式的签名器引用（site.env 的 FABRIC_SIGNER_REF）')
        b['auth_scheme'] = 'HMAC_REQUEST_SIGNING'
        b['request_signer_ref'] = signer_ref
    else:
        if signer_ref:
            raise Refused('只有顺丰的池带签名器引用')
        b['auth_scheme'] = 'API_KEY'
    return b


def compare_registry(host, compiled):
    """池里在用的登记表与编译器写的是不是同一批行；version 每次发布都变、notes 是说明，不比。返回差异的文字列表。"""
    def strip(doc):
        d = {k: v for k, v in doc.items() if k not in ('version', 'notes', 'registered_operations')}
        rows = {}
        for r in doc.get('registered_operations', []):
            rows[r.get('route_id')] = r
        return d, rows
    hd, hr = strip(host)
    cd, cr = strip(compiled)
    out = []
    if hd != cd:
        out += [f'顶层字段 {k} 不同' for k in sorted(set(hd) | set(cd)) if hd.get(k) != cd.get(k)]
    for rid in sorted(set(hr) | set(cr), key=str):
        if rid not in cr:
            out.append(f'行 {rid} 只在池里在用的登记表里')
        elif rid not in hr:
            out.append(f'行 {rid} 只在编出的登记表里')
        elif hr[rid] != cr[rid]:
            out += [f'行 {rid} 的 {k} 不同' for k in sorted(set(hr[rid]) | set(cr[rid])) if hr[rid].get(k) != cr[rid].get(k)]
    return out


def compare_gateway(hand_text, compiled_text):
    """手写快照与编出的网关配置按结构比较（注释、引号、键的次序不算）。"""
    try:
        import yaml
    except ImportError:
        raise Refused('核对要 PyYAML（python3 -c "import yaml"；Ubuntu 上是 python3-yaml 包）；没有它就证明不了两份配置相同，不往下切')
    a, b = yaml.safe_load(hand_text), yaml.safe_load(compiled_text)
    if a == b:
        return []
    out = []
    for k in sorted(set(a) | set(b)):
        if a.get(k) != b.get(k):
            if k == 'routes':
                an = {r.get('name'): r for r in a.get(k, [])}
                bn = {r.get('name'): r for r in b.get(k, [])}
                for n in sorted(set(an) | set(bn), key=str):
                    if an.get(n) != bn.get(n):
                        out.append(f'路由 {n} 不同')
            else:
                out.append(f'顶层 {k} 不同')
    return out or ['结构不同']


def opened_backends(spec):
    """入口规格里交给 Fabric 的后端，各一行。一个也没有就拒绝：gateway-fabric 不肯起来，在这里先说。"""
    if spec.get('traffic_class') != 'INGRESS':
        raise Refused('这不是入口编译规格')
    lines = [f"{b['key']}：{' '.join(b['fabric']['path_prefixes'])}（{' '.join(b['fabric'].get('methods') or ['所有方法'])}），"
             f"手写的路由 {sum(1 for r in spec['routes'] if r['backend'] == b['key'])} 条"
             for b in spec['backends'] if b.get('fabric')]
    if not lines:
        raise Refused('入口规格里没有一个后端写了 fabric：先在 INGRESS_SPEC 里给要交给 Fabric 的后端写上开放的路径（backends[].fabric），再跑 layout、config、fabric')
    return lines


def outside_scope(spec, state):
    """Fabric 发布过、现在开放的范围之外的路由：随 Fabric 的下一次发布（哪个后端都算）关掉。规则与 gateway-fabric 的 Carry 相同。"""
    out = []
    for b in spec['backends']:
        if not b.get('fabric'):
            continue
        prefixes, methods = b['fabric']['path_prefixes'], b['fabric'].get('methods') or []
        for r in (state.get('ingress_taken') or {}).get(b['key'], {}).get('routes') or []:
            path = r['logical_path'].rstrip('/')
            inside = any(p == '/' or path == p or path.startswith(p + '/') for p in prefixes)
            closed = [m for m in r['allowed_methods'] if not inside or (methods and m not in methods)]
            if closed:
                out.append(f"{b['key']}：{' '.join(closed)} {r['logical_path']}")
    return out


def ingress_target(spec):
    """贴进 Fabric 的那一段：池名、环境和每个交给 Fabric 的后端。methods 空列表表示方法都开放。"""
    opened_backends(spec)  # 不是入口规格、一个后端也没开放，在这里拒绝
    return {
        'format': 'idp-ingress-target/v1',
        'gateway_pool': spec['pool']['name'],
        'gateway_environment': spec['pool']['environment'],
        'backends': [{'backend_key': b['key'], 'public_hostname': b['hostname'], 'backend_service_ref': b['backend_service_ref'],
                      'path_prefixes': b['fabric']['path_prefixes'], 'methods': b['fabric'].get('methods') or [],
                      'handwritten_routes': [{'path': r['logical_path'], 'methods': r['allowed_methods']}
                                             for r in spec['routes'] if r['backend'] == b['key']]}
                     for b in spec['backends'] if b.get('fabric')],
    }


def open_records(state):
    return sum(1 for r in state.get('records', []) if r.get('state') not in TERMINAL)


UNIT = """# 池 {name}（{root}）的 gateway-fabric：与池的开机单元同机、同账号，只在 {listen} 上听 Fabric 的 mTLS。
# 池的开机单元停下它跟着停（PartOf）；监听的地址是 Fabric 的 docker 网络的网关地址，网络还没起来时绑不上，
# 所以不限重试次数，隔 5 秒再来。
[Unit]
Description=IDP Gateway fabric adapter {name} (gateway-fabric)
Requires=docker.service
After=docker.service {name}.service
PartOf={name}.service
# 不限重试次数要写在 [Unit] 里：写在 [Service] 里 systemd 报 Unknown key 并忽略（2026-12-08 宿主机上见到）。
StartLimitIntervalSec=0

[Service]
Type=simple
User={user}
Group={group}
WorkingDirectory={root}/fabric
ExecStart={root}/bin/gateway-fabric \\
    --listen {listen} \\
    --tls-cert {root}/fabric/tls/server.crt --tls-key {root}/fabric/tls/server.key \\
    --client-ca {root}/fabric/tls/client-ca.crt --fabric-identity {identity} \\
    --target-id {target} \\
    --pool-base {root}/fabric/pool-base.json --bindings {root}/fabric/bindings.json --state-dir {root}/fabric/state \\
    --agentgateway {root}/fabric/agentgateway --lock-file {root}/fabric/agentgateway.lock.json \\
    --compile-tls-dir {root}/control/tls \\
    --config-dir {root}/pool/config --history-dir {root}/pool/history --history-pool {name} \\
    --read-back 127.0.0.1:{readback} --read-back-name egress-gateway.idp.test \\
    --publisher-cert {root}/pki/publisher.crt --publisher-key {root}/pki/publisher.key --publisher-ca {root}/pki/ca.crt \\
    --authz-policy-file {root}/authz/policy/policy.json --authz 127.0.0.1:{authz_port} --authz-name gatekeeper.idp.test \\
    --staging-image {image} --staging-name {name}-scratch --staging-tls-dir {root}/control/tls \\
    --staging-work-dir {root}/control/work --staging-publish 127.0.0.1:{staging_port} --staging-container-port 8443
Restart=always
RestartSec=5
# 收到终止信号时正在跑的发布被取消，池的锁随进程放开；等它收尾，不要立刻杀。
TimeoutStopSec=30

[Install]
WantedBy={name}.service
"""


OPS_FLAGS = ('ops-listen', 'ops-client-ca', 'ops-identity')
# 状态口跟在 ExecStart 的最后一行后面；用的是 --tls-cert/--tls-key 那一张服务端证书（gateway-fabric 的 ops.go）。
_LAST = '--staging-container-port 8443\nRestart=always\n'
# 入口池的 gateway-fabric 不带的几项（给了它不肯起来）。
_EGRESS_ONLY = ('    --target-id {target} \\\n',
                ' --bindings {root}/fabric/bindings.json',
                '    --authz-policy-file {root}/authz/policy/policy.json --authz 127.0.0.1:{authz_port} --authz-name gatekeeper.idp.test \\\n')


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = ap.add_subparsers(dest='cmd', required=True)
    p = sub.add_parser('base'); p.add_argument('--spec', required=True); p.add_argument('--policy', required=True)
    p.add_argument('--issuer', required=True); p.add_argument('--caller-host', required=True); p.add_argument('--out', required=True)
    p.add_argument('--bodies-otlp-host', default=''); p.add_argument('--bodies-otlp-path', default='')
    p.add_argument('--no-record-bodies', action='store_true')
    p = sub.add_parser('bindings'); p.add_argument('--spec', required=True); p.add_argument('--workload-id', required=True)
    p.add_argument('--signer-ref', default=''); p.add_argument('--out', required=True)
    p = sub.add_parser('check')
    for k in ('snapshot', 'policy', 'compiled-gateway', 'compiled-policy'):
        p.add_argument('--' + k, required=True)
    p = sub.add_parser('ingress'); p.add_argument('base'); p.add_argument('--state', default='')
    p = sub.add_parser('ingress-target'); p.add_argument('--spec', required=True); p.add_argument('--out', required=True)
    p = sub.add_parser('open'); p.add_argument('state')
    p = sub.add_parser('unit')
    for k in ('pool-name', 'root', 'user', 'group', 'listen', 'identity', 'readback-port', 'staging-image', 'staging-port'):
        p.add_argument('--' + k, required=True)
    p.add_argument('--authz-port', default=''); p.add_argument('--target-id', default='')
    for k in OPS_FLAGS:
        p.add_argument('--' + k, default='')
    a = ap.parse_args(argv)
    try:
        if a.cmd == 'base':
            base = build_pool_base(_load(a.spec), _load(a.policy), a.issuer, a.caller_host)
            if a.bodies_otlp_host:
                base['pool']['bodies_otlp'] = {'host': a.bodies_otlp_host, 'path': a.bodies_otlp_path}
            if a.no_record_bodies:
                assert not a.bodies_otlp_host, '--no-record-bodies and --bodies-otlp-host do not go together'
                base['pool']['record_bodies'] = False
            _write(a.out, base)
            print('pool-base:', a.out)
        elif a.cmd == 'bindings':
            _write(a.out, build_bindings(_load(a.spec), a.workload_id, a.signer_ref))
            print('bindings:', a.out)
        elif a.cmd == 'check':
            diff = compare_gateway(open(a.snapshot, encoding='utf-8').read(), open(a.compiled_gateway, encoding='utf-8').read())
            diff += compare_registry(_load(a.policy), _load(a.compiled_policy))
            if diff:
                print('check: 编出来的与池里在用的不同，不往下切：', file=sys.stderr)
                for d in diff:
                    print('  -', d, file=sys.stderr)
                return 1
            print('check: 编出的网关配置与手写快照结构相同，编出的登记表与 authz/policy.json 是同一批行')
        elif a.cmd == 'ingress':
            for line in opened_backends(_load(a.base)):
                print('交给 Fabric 的后端', line)
            outside = outside_scope(_load(a.base), _load(a.state)) if a.state else []
            if outside:
                print(f'注意：Fabric 发布过的路由有 {len(outside)} 条不在现在开放的范围里，随 Fabric 的下一次发布关掉（发布哪个后端都算）：')
                for line in outside:
                    print('  -', line)
        elif a.cmd == 'ingress-target':
            _write(a.out, ingress_target(_load(a.spec)))
            print('ingress-target:', a.out)
        elif a.cmd == 'open':
            print(open_records(_load(a.state)))
        elif a.cmd == 'unit':
            root = a.root.rstrip('/')
            assert os.path.isabs(root), '--root 要是绝对路径'
            if bool(a.authz_port) != bool(a.target_id):
                raise Refused('--target-id 与 --authz-port 只给出站池，两个一起给：入口池的每次发布自己说目标（ADR-0039）')
            unit = UNIT.format(name=a.pool_name, root=root, user=a.user, group=a.group, listen=a.listen, target=a.target_id,
                               identity=a.identity, authz_port=a.authz_port, readback=a.readback_port,
                               image=a.staging_image, staging_port=a.staging_port)
            if not a.authz_port:
                for part in _EGRESS_ONLY:
                    part = part.format(root=root, authz_port='', target=a.target_id)
                    assert unit.count(part) == 1, 'UNIT 里只给出站池的几项变了，这里要跟着改'
                    unit = unit.replace(part, '')
            ops = [getattr(a, k.replace('-', '_')) for k in OPS_FLAGS]
            if any(ops):
                if not all(ops):
                    raise Refused('--ops-listen、--ops-client-ca、--ops-identity 要一起给')
                assert unit.count(_LAST) == 1, 'UNIT 的 ExecStart 末行变了，这里要跟着改'
                unit = unit.replace(_LAST, '--staging-container-port 8443 \\\n    ' + ' '.join(f'--{k} {v}' for k, v in zip(OPS_FLAGS, ops)) + '\nRestart=always\n')
            sys.stdout.write(unit)
    except Refused as e:
        print('mkfabric:', e, file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
