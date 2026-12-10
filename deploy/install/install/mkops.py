#!/usr/bin/env python3
"""运维控制台（ADR-0031 工作包 7）的两样生成物：池清单和四个 systemd 单元。给 ops.sh 用，只用标准库。

    mkops.py pools --out <pools.json> --logs-dir <目录>
                   --pool <名字|种类|池的 ROOT|看守指标地址|入口池：限流服务管理口的端口；出站池：gateway-authz 操作员口的端口，没有就空
                           [|看守操作员口的端口，没有就空|Fabric 状态口的端口，没有就空|Fabric 状态口的服务端证书名（FABRIC_SERVER_NAME）|RECORD_BODIES：0 是这个池不记头与正文，1 或空是记]> [--pool ...]
    mkops.py units --out-dir <目录> --root <OPS_ROOT> --console-user U --console-group G --logd-user U --logd-group G
                   --public-origin <来源> --issuer <URL> --audience <受众> --jwks-url <URL>
                   --console-listen <ip:端口> --logd-listen <ip:端口> --pools <逗号隔开的池名>
                   --retention-days N --max-size S [--bodies-retention-days N] [--jwks-file <路径>] [--callers-file <路径>]

后三段可以不写（旧的五段写法照常）；写了看守操作员口的端口就多一项 keeper_ops（回环地址、名字 keeper-ops.idp.test、池的 CA），
写了 Fabric 状态口的端口（要有服务端证书名）就多一项 fabric_status（回环地址、那个名字、池的 CA；只给出站池）。控制台出示的客户端证书与读限流服务、
gateway-authz 的是同一张。
--callers-file：控制台的 --callers-file（onboard_client.py export-callers 写的名单，ADR-0032 决策 7）；不给就不加这一项，单元与没有它时一字不差。

池清单按控制台 domain.ParsePools 的形状写；证书和 CA 指向池自己的 <ROOT>/pki（目录 0755、*.crt 0644，私钥 0600 属池的账号，控制台只读公开的那几个）。
每个池写自己的 CA（pki/ca.crt，公开部分）：控制台按池验限流服务与 gateway-authz 的服务端证书；控制台出示的客户端证书只有一张（运维控制台客户端 CA 签的）。
写出的内容同样的输入得到同样的字节。

单元不会自己装进 /etc/systemd/system（与池的单元一样），ops.sh 打印怎么装。
"""
import argparse, json, os, re

POOL_NAME = re.compile(r'^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$')
HOSTPORT = re.compile(r'^(\d{1,3}(\.\d{1,3}){3}):(\d{1,5})$')


def hostport(value, what):
    m = HOSTPORT.match(value)
    assert m, f'{what} 要写 IPv4:端口，不写主机名，得到 {value!r}'
    assert m.group(1).startswith('127.'), f'{what} 只能是回环地址，得到 {value!r}'
    return value


def pools(a):
    out = []
    names = set()
    for spec in a.pool:
        parts = spec.split('|')
        assert 5 <= len(parts) <= 9, f'--pool 要 5 到 9 段，得到 {len(parts)} 段：{spec!r}'
        name, kind, root, keeper, admin, keeper_ops, fabric_ops, fabric_name, record_bodies = parts + [''] * (9 - len(parts))
        assert os.path.isabs(root), f'{name}：ROOT 要是绝对路径'
        assert POOL_NAME.match(name), f'池名 {name!r} 不合格'
        assert name not in names, f'池名 {name!r} 重复'
        names.add(name)
        assert kind in ('egress', 'ingress'), f'{name}：种类 {kind!r}'
        entry = {'name': name, 'kind': kind}
        if keeper:
            addr = hostport(keeper, f'{name} 的 KEEPER_METRICS_LISTEN')
            entry['keeper_metrics_url'] = f'http://{addr}/metrics'
        entry['pki_dir'] = f'{root.rstrip("/")}/pki'
        entry['log_root'] = a.logs_dir
        if kind == 'ingress':
            assert admin.isdigit(), f'{name}：入口池要有 LIMITER_ADMIN_PORT'
            entry['limiter'] = {'admin_url': f'https://127.0.0.1:{admin}', 'server_name': 'gateway-limiter.idp.test',
                                'ca': f'{root.rstrip("/")}/pki/ca.crt'}
        elif admin:
            # 出站池有操作员口才写 authz；服务端证书是池的 gatekeeper 那张（DNS 名 gatekeeper.idp.test）。
            assert admin.isdigit(), f'{name}：OPS_AUTHZ_PORT 要是端口'
            entry['authz'] = {'address': f'127.0.0.1:{admin}', 'server_name': 'gatekeeper.idp.test',
                              'ca': f'{root.rstrip("/")}/pki/ca.crt'}
        # 看守的操作员口：服务端证书是池的 CA 签的 keeper-ops（install.sh layout，名字固定）。
        if keeper_ops:
            assert keeper_ops.isdigit() and 1 <= int(keeper_ops) <= 65535, f'{name}：KEEPER_OPS_PORT 要是端口'
            entry['keeper_ops'] = {'address': f'127.0.0.1:{keeper_ops}', 'server_name': 'keeper-ops.idp.test',
                                   'ca': f'{root.rstrip("/")}/pki/ca.crt'}
        # Fabric 的状态口：用的是 gateway-fabric 的那张服务端证书（名字 FABRIC_SERVER_NAME，池的 CA 签）。有它就是「Fabric 发布的池」，控制台不给回滚。
        if fabric_ops:
            assert kind == 'egress', f'{name}：fabric_status 只给出站池'
            assert fabric_ops.isdigit() and 1 <= int(fabric_ops) <= 65535, f'{name}：FABRIC_OPS_PORT 要是端口'
            assert fabric_name, f'{name}：fabric_status 要有服务端证书的名字（FABRIC_SERVER_NAME）'
            entry['fabric_status'] = {'address': f'127.0.0.1:{fabric_ops}', 'server_name': fabric_name,
                                      'ca': f'{root.rstrip("/")}/pki/ca.crt'}
        # 这个池记不记请求头与正文（site.env 的 RECORD_BODIES）：只有 0 写进池清单（record_bodies:false）；不写与以前一字不差。ADR-0033 工作包 3。
        assert record_bodies in ('', '0', '1'), f'{name}：RECORD_BODIES 只能写 0 或 1，得到 {record_bodies!r}'
        if record_bodies == '0':
            entry['record_bodies'] = False
        out.append(entry)
    assert out, '至少一个池'
    with open(a.out, 'w', encoding='utf-8', newline='') as f:
        json.dump(out, f, ensure_ascii=False, indent=2)
        f.write('\n')
    print('written', a.out)


# 加固：控制台与 logd 都是普通进程，没有 docker、没有 capability，根文件系统只读，只有各自的一个目录可写。
HARDEN = '''NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
ProtectClock=yes
RestrictNamespaces=yes
RestrictRealtime=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native
CapabilityBoundingSet=
AmbientCapabilities=
'''


def units(a):
    root = a.root.rstrip('/')
    for v in (root, a.jwks_file or '/'):
        assert os.path.isabs(v), f'{v} 要是绝对路径'
    jwks_file = a.jwks_file or root + '/jwks/jwks.json'
    jwks_dir = os.path.dirname(jwks_file)
    hostport(a.console_listen, '--console-listen')
    hostport(a.logd_listen, '--logd-listen')
    for p in a.pools.split(','):
        assert POOL_NAME.match(p), f'池名 {p!r}'
    # 头与正文文件自己的保留天数（ADR-0033 工作包 3）：不给就不加这一项，单元与没有它时一字不差；不能比 --retention-days 长（gateway-logd 也拒绝）。
    bodies_ret = ''
    if a.bodies_retention_days != '':
        assert a.bodies_retention_days.isdigit() and int(a.bodies_retention_days) <= int(a.retention_days), '--bodies-retention-days 要是天数，不能比 --retention-days 长'
        bodies_ret = f' --bodies-retention-days {a.bodies_retention_days}'
    os.makedirs(a.out_dir, exist_ok=True)
    files = {}

    otlp_args = ''
    otlp_after = ''
    if a.otlp_listen:
        # 头与正文走 OTLP 的池（ADR-0033 工作包 4）：接收口听在池的网络够得着的私有地址（docker0 的网关地址一类，它要等 docker 起来才有）。
        m = HOSTPORT.match(a.otlp_listen)
        assert m and not m.group(1).startswith(('0.', '127.')), f'--otlp-listen 要写池的网络够得着的私有地址:端口，得到 {a.otlp_listen!r}'
        assert a.otlp_tokens_file and os.path.isabs(a.otlp_tokens_file), '--otlp-tokens-file 要是绝对路径'
        otlp_args = f' \\\n    --otlp-listen {a.otlp_listen} --otlp-tokens-file {a.otlp_tokens_file}'
        otlp_after = ' docker.service'
    files['idp-gateway-ops-logd.service'] = f'''# 运维控制台的请求日志收集（gateway-logd，ADR-0031 决策 4）：收各池 docker syslog 驱动发来的 UDP 数据报，按池按天写 JSONL，到期删。
# 它停着池照常服务，只是这一段没有请求记录。账号 {a.logd_user} 不在 docker 组，唯一可写的目录是日志目录
# （{root}/logs，属组是控制台的账号 {a.console_group}，目录有 setgid、0750，文件 0640：控制台读得到，别人读不到）。

[Unit]
Description=IDP Gateway operations console: request log collector (gateway-logd)
After=network.target{otlp_after}

[Service]
Type=simple
User={a.logd_user}
Group={a.logd_group}
UMask=0027
ExecStart={root}/bin/gateway-logd --listen {a.logd_listen} --dir {root}/logs --pools {a.pools} \\
    --retention-days {a.retention_days} --max-size {a.max_size}{bodies_ret} --dir-mode 0750 --file-mode 0640{otlp_args}
Restart=on-failure
RestartSec=2
ReadWritePaths={root}/logs
RestrictAddressFamilies=AF_INET AF_INET6
{HARDEN}
[Install]
WantedBy=multi-user.target
'''

    files['idp-gateway-ops-jwks.service'] = f'''# 登录签发方的 JWKS 保持新鲜，给控制台验令牌用（gateway-control sync-jwks，ADR-0015；池里的 jwks 服务做的是同一件事）。
# 专用的系统账号 {a.jwks_user}，文件在 {jwks_dir}，0644：控制台只读它，写它的是另一个账号，控制台被攻破也改不了验签的密钥。
# 不用 DynamicUser：它的状态目录在 /var/lib/private（0700，只有 root 进得去）下面，控制台的账号够不着那个文件（2026-12-03 宿主机上撞到的）。
# 签发方连续 15 分钟拿不到就清空文件，控制台随之拒绝所有令牌（宁可登不进，不用旧密钥）。

[Unit]
Description=IDP Gateway operations console: JWKS sync (gateway-control sync-jwks)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User={a.jwks_user}
Group={a.jwks_user}
UMask=0022
ReadWritePaths={jwks_dir}
ExecStart={root}/bin/gateway-control sync-jwks --url {a.jwks_url} --output {jwks_file} \\
    --interval 15s --timeout 3s --max-stale 15m --mode=0644
Restart=always
RestartSec=5
RestartPreventExitStatus=2
{HARDEN.replace('MemoryDenyWriteExecute=yes\n', 'MemoryDenyWriteExecute=yes\nRestrictAddressFamilies=AF_INET AF_INET6\n')}
[Install]
WantedBy=multi-user.target
'''

    # 一张客户端证书，限流服务的管理口与 gateway-authz 的操作员口都出示它；验各池服务端证书的 CA 写在池清单里。
    callers = ''
    if a.callers_file:
        assert os.path.isabs(a.callers_file), '--callers-file 要是绝对路径'
        callers = f' \\\n    --callers-file {a.callers_file}'
    client = f' \\\n    --client-cert {root}/console/client.crt --client-key {root}/console/client.key'
    files['idp-gateway-ops-console.service'] = f'''# 运维控制台的后端（gateway-console，ADR-0031）：只听回环 {a.console_listen}，登录代理（idp-gateway-ops-login）转给它。
# 账号 {a.console_user} 不在 docker 组，不读任何池的私钥：它有的是自己目录里的操作员客户端证书（{root}/console，0700；运维控制台客户端 CA 签的，限流服务管理口与 gateway-authz 操作员口都认它）、
# 池清单和名单（{root}/etc，root 写、它只读）、日志目录（组读），和各池 pki 目录里公开的 *.crt（只读，总览算到期天数、验限流服务的证书）。名单只能由 root 改：控制台里没有改名单的口。
# 它停了池照常服务，只是少了看和改的口。

[Unit]
Description=IDP Gateway operations console (gateway-console)
After=network.target idp-gateway-ops-jwks.service idp-gateway-ops-logd.service
Wants=idp-gateway-ops-jwks.service idp-gateway-ops-logd.service

[Service]
Type=simple
User={a.console_user}
Group={a.console_group}
UMask=0077
# JWKS 第一次同步完成之前控制台起不来（读不成验签的密钥就不监听）：最多等 60 秒。
ExecStartPre=/bin/sh -c 'for i in $(seq 1 60); do [ -s {jwks_file} ] && exit 0; sleep 1; done; echo "gateway-console: {jwks_file} 没有出现" >&2; exit 1'
ExecStart={root}/bin/gateway-console --listen {a.console_listen} --base-path /ops --ui {root}/ui \\
    --public-origin {a.public_origin} --issuer {a.issuer} --audience {a.audience} \\
    --jwks-file {jwks_file} --roles-file {root}/etc/roles.json --pools-file {root}/etc/pools.json \\
    --console-audit {root}/console/console-audit.jsonl{callers}{client}
Restart=on-failure
RestartSec=2
ReadWritePaths={root}/console
RestrictAddressFamilies=AF_INET AF_INET6
{HARDEN}
[Install]
WantedBy=multi-user.target
'''

    files['idp-gateway-ops-login.service'] = f'''# 控制台前面的登录代理（oauth2-proxy 容器，compose 项目 idp-gateway-ops-login，network_mode: host，只听 LOGIN_LISTEN 的回环地址）。
# 与池的开机单元同一个写法：docker compose up -d / stop。容器自己 restart: unless-stopped。

[Unit]
Description=IDP Gateway operations console: login proxy (oauth2-proxy, docker compose)
Requires=docker.service
After=docker.service network-online.target idp-gateway-ops-console.service
Wants=network-online.target

[Service]
Type=oneshot
RemainAfterExit=yes
WorkingDirectory={root}/login
ExecStart=/usr/bin/docker compose -p idp-gateway-ops-login -f oauth2-proxy.yml up -d
ExecStop=/usr/bin/docker compose -p idp-gateway-ops-login -f oauth2-proxy.yml stop
TimeoutStartSec=120
TimeoutStopSec=60

[Install]
WantedBy=multi-user.target
'''
    for name, text in sorted(files.items()):
        path = os.path.join(a.out_dir, name)
        with open(path, 'w', encoding='utf-8', newline='') as f:
            f.write(text)
        print('written', path)


def main():
    ap = argparse.ArgumentParser()
    sub = ap.add_subparsers(dest='cmd', required=True)
    p = sub.add_parser('pools')
    p.add_argument('--out', required=True); p.add_argument('--logs-dir', required=True)
    p.add_argument('--pool', action='append', default=[])
    u = sub.add_parser('units')
    u.add_argument('--out-dir', required=True); u.add_argument('--root', required=True)
    for k in ('console-user', 'console-group', 'logd-user', 'logd-group', 'public-origin', 'issuer', 'audience', 'jwks-url',
              'console-listen', 'logd-listen', 'pools', 'retention-days', 'max-size'):
        u.add_argument('--' + k, required=True)
    u.add_argument('--bodies-retention-days', default='')
    u.add_argument('--jwks-file', default='')
    u.add_argument('--callers-file', default='')
    u.add_argument('--otlp-listen', default='')
    u.add_argument('--otlp-tokens-file', default='')
    u.add_argument('--jwks-user', default='idp-ops-jwks')
    a = ap.parse_args()
    {'pools': pools, 'units': units}[a.cmd](a)


if __name__ == '__main__':
    main()
