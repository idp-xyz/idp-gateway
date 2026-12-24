#!/usr/bin/env python3
"""运维控制台（ADR-0031 工作包 7）的两样生成物：池清单和四个 systemd 单元。给 ops.sh 用，只用标准库。

    mkops.py pools --out <pools.json> --logs-dir <目录>
                   --pool <名字|种类|池的 ROOT|看守指标地址|入口池：限流服务管理口的端口；出站池：gateway-authz 操作员口的端口，没有就空
                           [|看守操作员口的端口，没有就空|Fabric 状态口的端口，没有就空|Fabric 状态口的服务端证书名（FABRIC_SERVER_NAME）|RECORD_BODIES：0 是这个池不记头与正文，1 或空是记
                           |TEST_BACKENDS：只用来测试的后端，空格隔开，只给入口池]> [--pool ...]
    mkops.py units --out-dir <目录> --root <OPS_ROOT> --console-user U --console-group G --logd-user U --logd-group G
                   --public-origin <来源> --issuer <URL> --audience <受众> --jwks-url <URL>
                   --console-listen <ip:端口> --logd-listen <ip:端口> --pools <逗号隔开的池名>
                   --retention-days N --max-size S [--bodies-retention-days N] [--jwks-file <路径>] [--callers-file <路径>]

第六段起可以不写（旧的五段写法照常）；写了看守操作员口的端口就多一项 keeper_ops（回环地址、名字 keeper-ops.idp.test、池的 CA），
写了 Fabric 状态口的端口（要有服务端证书名）就多一项 fabric_status（回环地址、那个名字、池的 CA；两种池都可以有）。控制台出示的客户端证书与读限流服务、
gateway-authz 的是同一张。
--callers-export-admin-url/-key-file/-tenants [--callers-export-oncalendar]：每天导出一次调用方名单的两个单元（idp-gateway-ops-callers-export.service 与 .timer）；
三项一起给才生成（还要 --callers-file），不给就只有四个单元，输出与没有这个功能时一字不差。租户用分号隔开：`ID=名字:internal|external;ID=名字:external`（名字里不能有分号）。
--alert-user/-group [--alert-daily-at 09:00] [--alert-repeat 4h]：告警发到企业微信（ADR-0037）：多一个单元 idp-gateway-ops-alert.service，
控制台的单元多 --attention-file 和它能写的那个目录；不给就没有这个单元，别的单元与没有这个功能时一字不差。
--fabric-url、--docs-url、--api-base、--token-url：页面上给人用的几个地址（ADR-0044），写了才加到控制台的单元里。
--docs-pool/-user/-group/-dir [--docs-openapi 应用=http://127.0.0.1:端口/路径 …]：客户文档页的自动更新（ADR-0044）：多 idp-gateway-ops-docs.service 与 .timer，
控制台的单元多 --docs-*；要有 --api-base 与 --token-url。
--onboard-audience 受众 … --onboard-admin-url/-key-file [--onboard-tenants 'ID=名字;…'] [--onboard-new-tenants]：在页面上建客户账号（ADR-0044）：
多 idp-gateway-ops-onboard.socket 与 idp-gateway-ops-onboard@.service，控制台的单元多 --onboard-socket。三样都是不给就没有，别的单元一字不差。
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
        assert 5 <= len(parts) <= 10, f'--pool 要 5 到 10 段，得到 {len(parts)} 段：{spec!r}'
        name, kind, root, keeper, admin, keeper_ops, fabric_ops, fabric_name, record_bodies, test_backends = parts + [''] * (10 - len(parts))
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
            assert fabric_ops.isdigit() and 1 <= int(fabric_ops) <= 65535, f'{name}：FABRIC_OPS_PORT 要是端口'
            assert fabric_name, f'{name}：fabric_status 要有服务端证书的名字（FABRIC_SERVER_NAME）'
            entry['fabric_status'] = {'address': f'127.0.0.1:{fabric_ops}', 'server_name': fabric_name,
                                      'ca': f'{root.rstrip("/")}/pki/ca.crt'}
        # 这个池记不记请求头与正文（site.env 的 RECORD_BODIES）：只有 0 写进池清单（record_bodies:false）；不写与以前一字不差。ADR-0033 工作包 3。
        assert record_bodies in ('', '0', '1'), f'{name}：RECORD_BODIES 只能写 0 或 1，得到 {record_bodies!r}'
        if record_bodies == '0':
            entry['record_bodies'] = False
        # 只用来测试的后端（site.env 的 TEST_BACKENDS）：控制台在名字旁边写「测试用」。不写与以前一字不差。
        if tests := list(dict.fromkeys(test_backends.split())):
            assert kind == 'ingress', f'{name}：TEST_BACKENDS 只给入口池'
            entry['test_backends'] = tests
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


TENANT_ID = re.compile(r'^[A-Za-z0-9._:-]+$')


def export_tenants(spec):
    """`ID=名字:kind;ID=名字:kind` -> [(id, 名字, kind)]。名字可以有空格、冒号和非 ASCII 字符，不能有分号；kind 取最后一个冒号之后。真正的校验在 onboard_client.py。"""
    out = []
    for part in spec.split(';'):
        tid, eq, rest = part.partition('=')
        name, colon, kind = rest.rpartition(':')
        assert eq and colon and TENANT_ID.match(tid) and kind in ('internal', 'external') and name.strip() == name and 1 <= len(name.encode()) <= 128 \
            and not any(ord(c) < 0x20 or 0x7f <= ord(c) < 0xa0 for c in name), \
            f'CALLERS_EXPORT_TENANTS：{part!r} 不合格，要写成 ID=租户名:internal 或 ID=租户名:external，几个租户用分号隔开'
        out.append((tid, name, kind))
    assert len({t[0] for t in out}) == len(out), 'CALLERS_EXPORT_TENANTS：同一个租户写了两次'
    return out


def unit_word(w):
    """一个词写进 ExecStart= 的样子：整个用双引号括起来，里面的反斜杠、双引号、% 和 $ 照 systemd 的规矩转义（空格与非 ASCII 字符原样）。"""
    w = w.replace('\\', '\\\\').replace('"', '\\"').replace('%', '%%').replace('$', '$$')
    return f'"{w}"'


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
    # 告警（ADR-0037）：控制台把「需要处理」写进 {root}/attention/，由另一个账号的 gateway-alert 读了去发。目录前的减号：目录没了控制台照样起得来。
    attention = attention_rw = ''
    if a.alert_user:
        attention = f' \\\n    --attention-file {root}/attention/attention.json'
        attention_rw = f' -{root}/attention'
        files['idp-gateway-ops-alert.service'] = alert_unit(a, root)
    else:
        assert not (a.alert_group or a.alert_daily_at or a.alert_repeat), '--alert-group、--alert-daily-at、--alert-repeat 要和 --alert-user 一起给'
    site, site_rw, families = site_args(a, root)
    if a.docs_pool: files.update(docs_units(a, root))
    if a.onboard_audience: files.update(onboard_units(a, root))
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
    --console-audit {root}/console/console-audit.jsonl{callers}{attention}{site}{client}
Restart=on-failure
RestartSec=2
ReadWritePaths={root}/console{attention_rw}{site_rw}
RestrictAddressFamilies=AF_INET AF_INET6{families}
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

    if a.callers_export_admin_url or a.callers_export_key_file or a.callers_export_tenants:
        files.update(callers_export_units(a, root))
    for name, text in sorted(files.items()):
        path = os.path.join(a.out_dir, name)
        with open(path, 'w', encoding='utf-8', newline='') as f:
            f.write(text)
        print('written', path)


# 告警程序（ADR-0037）。它是控制台这一套里唯一往公网发东西的进程，所以手里什么也没有：没有网关的任何证书和私钥，看不到各池的目录、日志和控制台的目录，
# 不监听端口。它看得见的只有三样：自己的二进制、控制台写的那个状态目录（只读）、自己的目录（状态和收信地址）。
ACCOUNT = re.compile(r'^[a-z_][a-z0-9_-]{0,31}$')


def alert_unit(a, root):
    assert ACCOUNT.match(a.alert_user) and ACCOUNT.match(a.alert_group), '--alert-user 与 --alert-group 要一起给，写账号名和组名'
    assert a.alert_user not in (a.console_user, a.logd_user, a.jwks_user), '告警程序要用自己的账号'
    more = ''
    if a.alert_daily_at:
        assert re.match(r'^([01][0-9]|2[0-3]):[0-5][0-9]$', a.alert_daily_at), f'ALERT_DAILY_AT 写成 09:00 这样，得到 {a.alert_daily_at!r}'
        more += f' --daily-at {a.alert_daily_at}'
    if a.alert_repeat:
        m = re.match(r'^([1-9][0-9]{0,2})([mh])$', a.alert_repeat)
        # 上下限与 gateway-alert 的 --repeat 相同：在这里拦下，不等单元起不来。
        assert a.alert_repeat == '0' or (m and 10 <= int(m[1]) * {'m': 1, 'h': 60}[m[2]] <= 7 * 24 * 60), \
            f'ALERT_REPEAT 写成 4h、30m 这样，10 分钟到 168 小时，0 是不再说，得到 {a.alert_repeat!r}'
        more += f' --repeat {a.alert_repeat}'
    parent = os.path.dirname(root)
    hide = ''
    if parent.count('/') >= 2:
        # 各池的目录在 OPS_ROOT 的上一级（缺省 /opt/idp-gateway）里：整个换成空的，只把要用的三个子目录绑回来。
        hide = f'TemporaryFileSystem={parent}:ro\nBindReadOnlyPaths={root}/bin {root}/attention\nBindPaths={root}/alert\n'
    harden = HARDEN + ('RestrictSUIDSGID=yes\nProtectProc=invisible\nProcSubset=pid\nProtectHostname=yes\nProtectKernelLogs=yes\nSocketBindDeny=any\n'
                       'SystemCallFilter=@system-service\nSystemCallFilter=~@privileged @resources\n')
    return f'''# 告警发到企业微信的群（gateway-alert，ADR-0037）：读控制台写的 {root}/attention/attention.json，有事说一次，好了再说一次，每天一条小结。
# 账号 {a.alert_user} 不在 docker 组，没有网关的任何凭证。收信地址在 {root}/alert/webhook（0400，属它），就是密钥，不写在这里。
# 它停了网关照常服务、控制台照常能看，只是没有人被叫：每天的小结没来，就是它停了。

[Unit]
Description=IDP Gateway operations console: alerts to a WeCom group (gateway-alert)
After=network-online.target idp-gateway-ops-console.service
Wants=network-online.target

[Service]
Type=simple
User={a.alert_user}
Group={a.alert_group}
UMask=0077
ExecStart={root}/bin/gateway-alert --attention-file {root}/attention/attention.json --state-file {root}/alert/state.json \\
    --webhook-file {root}/alert/webhook --console-url {a.public_origin}/ops/{more}
Restart=always
RestartSec=10
# 2 是参数写错：再起也一样，停在 failed 才看得见。
RestartPreventExitStatus=2
ReadWritePaths={root}/alert
RestrictAddressFamilies=AF_INET AF_INET6
{hide}{harden}
[Install]
WantedBy=multi-user.target
'''


# 每天导出一次调用方名单（ADR-0032 决策 7；所有者 2026-12-16 同意的常设安排：每天只读一次生产 Gatekeeper 的管理接口，不写那边）。
# 要读 root 才读得了的密钥文件、写 root:控制台组 的名单，所以以 root 跑；加固到不需要任何 capability：
#   - 进程的组就是控制台的组（Group=），新文件天生是 root:控制台组，不要 chown，也就没有换了文件而控制台读不了的空档；
#   - $OPS_ROOT/etc 属 root、0750，root 作为属主就能写，不要 CAP_DAC_OVERRIDE；密钥文件 0600 属 root，同理；
#   - ProtectHome=tmpfs 把 /root 与 /home 清空，再只把密钥文件那一个文件以只读绑进来。
CALLERS_EXPORT_UNIT = 'idp-gateway-ops-callers-export'
DEFAULT_ONCALENDAR = '*-*-* 04:20:00'
DOCS_UNIT = 'idp-gateway-ops-docs'
ONBOARD_UNIT = 'idp-gateway-ops-onboard'
ONBOARD_SOCKET = '/run/idp-gateway-ops-onboard/socket'


HTTPS = re.compile(r'^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?(/[A-Za-z0-9._~/-]*)?$')
APP_SPEC = re.compile(r'^[A-Za-z0-9][A-Za-z0-9_-]{0,63}=http://127\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}:[0-9]{1,5}/[A-Za-z0-9._~/-]*$')
AUDIENCE = re.compile(r'^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$')
PLAIN_PATH = re.compile(r'^(/[A-Za-z0-9._-]+)+$')


def is_loopback(host):
    return host == 'localhost' or host.startswith('127.')


def under(path, base):
    return path == base or path.startswith(base.rstrip('/') + '/')


def site_args(a, root):
    """控制台单元为 ADR-0044 多出来的参数、能写的目录、地址族。都没有写就是三个空串。"""
    out, rw, families = '', '', ''
    for k in ('fabric_url', 'docs_url', 'api_base', 'token_url'):
        v = getattr(a, k)
        if v:
            assert HTTPS.match(v), f'{k.upper()} 写成 https://主机/路径，不带 ? 和 #，得到 {v!r}'
            out += f' \\\n    --{k.replace("_", "-")} {v}'
    if a.docs_pool:
        out += f' \\\n    --docs-pool {a.docs_pool} --docs-source {root}/docs/source/source.json --docs-status {root}/docs/status/status.json'
        rw = f' -{root}/docs/source'
    else:
        assert not (a.docs_user or a.docs_group or a.docs_dir or a.docs_openapi), '--docs-user、--docs-group、--docs-dir、--docs-openapi 要和 --docs-pool 一起给'
    if a.onboard_audience:
        out += f' \\\n    --onboard-socket {ONBOARD_SOCKET}'
        families = ' AF_UNIX'
    else:
        assert not (a.onboard_admin_url or a.onboard_key_file or a.onboard_tenants or a.onboard_new_tenants or a.onboard_key_owner), 'ONBOARD_ 开头的几项要和 ONBOARD_AUDIENCES 一起写'
    return out, rw, families


# 客户文档页的自动更新（ADR-0044）。它写的东西在公网上看得见，所以单独一个账号，手里什么凭证也没有：看得见的只有控制台写的接口清单，
# 出得去的只有回环（应用自己的接口说明），写得了的只有网页那个目录和自己的状态目录。
def docs_units(a, root):
    assert a.docs_pool in a.pools.split(','), f'DOCS_POOL {a.docs_pool!r} 不是这台机器上的池'
    assert ACCOUNT.match(a.docs_user) and ACCOUNT.match(a.docs_group), '--docs-user 与 --docs-group 要一起给，写账号名和组名'
    assert a.docs_user not in (a.console_user, a.logd_user, a.jwks_user, a.alert_user), '文档页的更新程序要用自己的账号'
    assert a.api_base and a.token_url, '文档页的自动更新要有 API_BASE 和 TOKEN_URL：它们写在页面上'
    parent = os.path.dirname(root)
    assert PLAIN_PATH.match(a.docs_dir) and '..' not in a.docs_dir and a.docs_dir.count('/') >= 2 and not under(a.docs_dir, parent) and not under(parent, a.docs_dir), \
        f'DOCS_DIR 写网页所在的目录（绝对路径，不在 {parent} 里），得到 {a.docs_dir!r}'
    specs = ''
    for one in a.docs_openapi:
        assert APP_SPEC.match(one), f'DOCS_OPENAPI 写成 应用=http://127.0.0.1:端口/路径，得到 {one!r}'
        specs += f' \\\n    --openapi {one}'
    assert len({o.partition('=')[0] for o in a.docs_openapi}) == len(a.docs_openapi), 'DOCS_OPENAPI：同一个应用写了两次'
    hide = ''
    if parent.count('/') >= 2:
        hide = f'TemporaryFileSystem={parent}:ro\nBindReadOnlyPaths={root}/bin {root}/docs/source\nBindPaths={root}/docs/status\n'
    harden = HARDEN + ('RestrictSUIDSGID=yes\nProtectProc=invisible\nProcSubset=pid\nProtectHostname=yes\nProtectKernelLogs=yes\nSocketBindDeny=any\n'
                       'SystemCallFilter=@system-service\nSystemCallFilter=~@privileged @resources\n')
    service = f'''# 客户文档页的自动更新（docs_site.py，ADR-0044）：照控制台写的接口清单和应用自己的接口说明写 {a.docs_dir}/index.html，由 {DOCS_UNIT}.timer 每两分钟起一次。
# 账号 {a.docs_user} 没有网关的任何凭证，只连得到本机的回环。不成时网上那一页原样在，原因在控制台「发布接口」页上看得见。
# 它停了网关和控制台照常，只是文档页停在上一版。

[Unit]
Description=IDP Gateway operations console: keep the customer documentation page up to date
After=network.target

[Service]
Type=oneshot
User={a.docs_user}
Group={a.docs_group}
UMask=0077
ExecStart=/usr/bin/python3 -I {root}/bin/docs_site.py --source {root}/docs/source/source.json --status-dir {root}/docs/status --out {a.docs_dir}/index.html \\
    --api-base {a.api_base} --token-url {a.token_url}{specs}
TimeoutStartSec=90
ReadWritePaths={a.docs_dir} {root}/docs/status
RestrictAddressFamilies=AF_INET AF_INET6
IPAddressDeny=any
IPAddressAllow=localhost
{hide}{harden}'''
    timer = f'''# 每两分钟看一次接口变了没有；没变就只记一笔「看过了」。关掉：systemctl disable --now {DOCS_UNIT}.timer。

[Unit]
Description=IDP Gateway operations console: look for changes to the customer documentation page

[Timer]
OnCalendar=*:0/2
AccuracySec=15s
Unit={DOCS_UNIT}.service

[Install]
WantedBy=timers.target
'''
    return {f'{DOCS_UNIT}.service': service, f'{DOCS_UNIT}.timer': timer}


# 在页面上建客户账号（ADR-0044）。Gatekeeper 的管理密钥只有这里读得到；控制台连一次、起一个进程、办一件事、退出。能登记哪些受众、能在哪些公司下建，
# 写死在单元里（root 的文件），控制台被攻破也越不过去。
def onboard_units(a, root):
    assert a.onboard_admin_url and a.onboard_key_file, 'ONBOARD_ADMIN_URL 和 ONBOARD_KEY_FILE（或 CALLERS_EXPORT_ 的那两项）要写'
    assert a.onboard_tenants or a.onboard_new_tenants, 'ONBOARD_TENANTS 和 ONBOARD_NEW_TENANTS=1 至少写一样：否则没有公司可以建在下面'
    assert a.token_url, '在页面上建客户账号要有 TOKEN_URL：建完要真的取一次令牌'
    m = re.match(r'^https?://([^/:@\s]+)(:\d+)?/?$', a.onboard_admin_url)
    assert m, f'ONBOARD_ADMIN_URL 写成 http(s)://主机[:端口]（login-consent 的根，不带 /admin/api），得到 {a.onboard_admin_url!r}'
    assert os.path.isabs(a.onboard_key_file) and not re.search(r'[\s"%$\\]', a.onboard_key_file), 'ONBOARD_KEY_FILE 要是绝对路径，不含空白、引号、% 、$ 与反斜杠'
    words = ['--key-file', a.onboard_key_file, '--admin-url', a.onboard_admin_url, '--token-url', a.token_url,
             '--made-file', f'{root}/onboard/made.json', '--peer-user', a.console_user]
    for audience in a.onboard_audience:
        assert AUDIENCE.match(audience), f'ONBOARD_AUDIENCES：{audience!r} 不合格'
        words += ['--audience', audience]
    for tid, name, _ in export_tenants(';'.join(p + ':external' for p in a.onboard_tenants.split(';'))) if a.onboard_tenants else []:
        words += ['--tenant', f'{tid}={name}']
    if a.onboard_new_tenants: words.append('--new-tenants')
    if a.callers_file: words += ['--callers-file', a.callers_file]
    exec_start = f'/usr/bin/python3 -I {root}/bin/onboard_helper.py \\\n    ' + ' \\\n    '.join(unit_word(w) for w in words)
    harden = HARDEN.replace('ProtectHome=yes\n', 'ProtectHome=tmpfs\nBindReadOnlyPaths=' + a.onboard_key_file + '\n')
    harden += ('RestrictSUIDSGID=yes\nProtectProc=invisible\nProcSubset=pid\nProtectHostname=yes\nProtectKernelLogs=yes\nSocketBindDeny=any\n'
               'SystemCallFilter=@system-service\nSystemCallFilter=~@privileged @resources\nSystemCallFilter=~open_by_handle_at name_to_handle_at\n')
    cap_note = ''
    if a.onboard_key_owner:
        harden = harden.replace('CapabilityBoundingSet=\n', 'CapabilityBoundingSet=CAP_DAC_READ_SEARCH\n')
        cap_note = f'# 密钥文件 root 不能以属主身份读（{a.onboard_key_owner}）：所以给了 CAP_DAC_READ_SEARCH 这一项 capability，别的没有。它换了属主或权限之后再跑一遍 ops。\n'
    parent = os.path.dirname(root)
    hide = ''
    if parent.count('/') >= 2 and not under(a.onboard_key_file, parent):
        etc = f' {root}/etc' if a.callers_file else ''
        hide = f'TemporaryFileSystem={parent}:ro\nBindReadOnlyPaths={root}/bin\nBindPaths={root}/onboard{etc}\n'
    for d in ('/var', '/srv', '/mnt', '/media', '/boot'):
        if not under(root, d) and not under(a.onboard_key_file, d) and not under(parent, d):
            hide += f'TemporaryFileSystem={d}:ro\n'
    hide += 'InaccessiblePaths=-/etc/shadow -/etc/shadow- -/etc/gshadow -/etc/gshadow- -/etc/ssh -/etc/ssl/private -/etc/sudoers -/etc/sudoers.d\n'
    etc = f' {root}/etc' if a.callers_file else ''
    socket = f'''# 在页面上建客户账号（ADR-0044）：控制台连这个套接字，每连一次起一个 {ONBOARD_UNIT}@ 的进程。只有控制台的组连得上，程序另外核对来的是 {a.console_user}。
# 关掉这个功能：systemctl disable --now {ONBOARD_UNIT}.socket（页面上那个按钮会说连不上）；彻底去掉：ops.env 删掉 ONBOARD_ 的几项，再跑一遍 ops。

[Unit]
Description=IDP Gateway operations console: create customer accounts from the page (socket)

[Socket]
ListenStream={ONBOARD_SOCKET}
SocketUser=root
SocketGroup={a.console_group}
SocketMode=0660
DirectoryMode=0755
Accept=yes
MaxConnections=4
RemoveOnStop=yes

[Install]
WantedBy=sockets.target
'''
    service = f'''# 替控制台建一个客户账号（onboard_helper.py，ADR-0044）：一个连接一个进程，办完就退出。它会写 Gatekeeper。
# 管理密钥只从 {a.onboard_key_file} 里取 ADMIN_API_KEY 那一行，不给控制台，不进日志；客户的密钥只在给控制台的那一行应答里。
{cap_note}
[Unit]
Description=IDP Gateway operations console: create one customer account
CollectMode=inactive-or-failed

[Service]
Type=simple
User=root
Group={a.console_group}
UMask=0077
StandardInput=socket
StandardOutput=journal
StandardError=journal
ExecStart={exec_start}
RuntimeMaxSec=80
ReadWritePaths={root}/onboard{etc}
RestrictAddressFamilies=AF_INET AF_INET6
{hide}{harden}'''
    return {f'{ONBOARD_UNIT}.socket': socket, f'{ONBOARD_UNIT}@.service': service}


def callers_export_units(a, root):
    assert a.callers_export_admin_url and a.callers_export_key_file and a.callers_export_tenants, \
        'CALLERS_EXPORT_ADMIN_URL、CALLERS_EXPORT_KEY_FILE、CALLERS_EXPORT_TENANTS 要一起写'
    assert a.callers_file, '导出要有 CALLERS_FILE（写到哪里）'
    assert a.callers_file.startswith(root + '/etc/'), 'CALLERS_FILE 要在 $OPS_ROOT/etc/ 里'
    m = re.match(r'^https?://([^/:@\s]+)(:\d+)?/?$', a.callers_export_admin_url)
    assert m, f'CALLERS_EXPORT_ADMIN_URL 写成 http(s)://主机[:端口]（login-consent 的根，不带 /admin/api），得到 {a.callers_export_admin_url!r}'
    assert os.path.isabs(a.callers_export_key_file) and not re.search(r'[\s"%$\\]', a.callers_export_key_file), 'CALLERS_EXPORT_KEY_FILE 要是绝对路径，不含空白、引号、% 、$ 与反斜杠'
    oncal = a.callers_export_oncalendar or DEFAULT_ONCALENDAR
    assert oncal.isprintable() and '\n' not in oncal, 'CALLERS_EXPORT_ONCALENDAR 不合格'
    tenants = export_tenants(a.callers_export_tenants)
    loopback = is_loopback(m.group(1))
    words = [f'{root}/bin/callers_export.py', '--key-file', a.callers_export_key_file, '--admin-url', a.callers_export_admin_url, '--out', a.callers_file]
    for tid, name, kind in tenants:
        words += ['--tenant', f'{tid}={name}:{kind}']
    if a.onboard_audience:
        # 在页面上新建的公司也要在名单里（只读它的编号和名字）
        words += ['--made-file', f'{root}/onboard/made.json']
    # 第一个词（脚本）不用引号括，免得看着像参数；别的词一律括。
    exec_start = '/usr/bin/python3 -I ' + words[0] + ' \\\n    ' + ' \\\n    '.join(unit_word(w) for w in words[1:])
    # Gatekeeper 在本机（回环）时只放行回环：这个单元读到的只有那一个地址。
    net = 'IPAddressDeny=any\nIPAddressAllow=localhost\n' if loopback else ''
    harden = HARDEN.replace('ProtectHome=yes\n', 'ProtectHome=tmpfs\nBindReadOnlyPaths=' + a.callers_export_key_file + '\n')
    harden += 'RestrictSUIDSGID=yes\nProtectProc=invisible\nProcSubset=pid\nProtectHostname=yes\nSystemCallFilter=@system-service\nSystemCallFilter=~@privileged @resources\n'
    key_note = a.callers_export_key_owner
    if key_note:
        # 密钥文件在 ops 这一步看来 root 不能以属主身份读它（别的项目的账号拥有它，例如 660 idp-vanity:idp-vanity）：给唯一一项 CAP_DAC_READ_SEARCH，
        # 别的 capability 一个不给（root 起的服务，有效集就是边界集；AmbientCapabilities 对 root 服务没有用，仍然为空）。它让这个进程读得了、也进得了
        # 它看得见的任何文件和目录，所以把看得见的东西收小：下面几行。
        harden = harden.replace('CapabilityBoundingSet=\n', 'CapabilityBoundingSet=CAP_DAC_READ_SEARCH\n')
        # open_by_handle_at 加这项 capability 能绕过挂载命名空间读底下整个文件系统（shocker），@system-service 里有它。
        harden += 'SystemCallFilter=~open_by_handle_at name_to_handle_at\n'
        hide = []
        parent = os.path.dirname(root)
        # 其它池的私钥、各池的 secrets 在 OPS_ROOT 的上一级目录（缺省 /opt/idp-gateway）里：整个换成空的，只把要用的两个子目录绑回来。
        if parent.count('/') >= 2 and not under(a.callers_export_key_file, parent):
            more = f' {root}/onboard' if a.onboard_audience else ''
            hide.append(f'TemporaryFileSystem={parent}:ro\nBindReadOnlyPaths={root}/bin{more}\nBindPaths={root}/etc\n')
        for d in ('/var', '/srv', '/mnt', '/media', '/boot'):
            if not under(root, d) and not under(a.callers_export_key_file, d) and not under(parent, d):
                hide.append(f'TemporaryFileSystem={d}:ro\n')
        harden += ''.join(hide) + 'InaccessiblePaths=-/etc/shadow -/etc/shadow- -/etc/gshadow -/etc/gshadow- -/etc/ssh -/etc/ssl/private -/etc/sudoers -/etc/sudoers.d\n'
    cap_note = (f'# 密钥文件在 ops 这一步看来 root 不能以属主身份读它（{key_note}）：所以给了 CAP_DAC_READ_SEARCH 这一项 capability，别的没有（AmbientCapabilities 对 root 起的服务没有用，仍是空的）。\n'
                '# 它换了属主或权限之后：单元读不了就以同一句话失败（cannot read the key file），旧名单原样在；再跑一遍 ops 重新决定。\n' if key_note else '')
    service = f'''# 调用方名单的导出（onboard_client.py export-callers，每天由 {CALLERS_EXPORT_UNIT}.timer 起；手动：systemctl start {CALLERS_EXPORT_UNIT}.service）。
# 读生产 Gatekeeper 的管理接口（只 GET：每个租户的客户端列表），写 {a.callers_file}（root:{a.console_group}、0640，原子换文件）；Gatekeeper 那边什么也不写。
# 管理密钥只从 {a.callers_export_key_file} 里取 ADMIN_API_KEY 那一行（callers_export.py），不用 EnvironmentFile=：那个文件里还有别的项目的密钥。
# 任何一步失败：退出码不是 0，journal 里有一行原因，旧名单原样在（控制台继续用它）。
{cap_note}
[Unit]
Description=IDP Gateway operations console: export the callers list from Gatekeeper (read-only)
After=network.target

[Service]
Type=oneshot
User=root
Group={a.console_group}
UMask=0027
ExecStart={exec_start}
TimeoutStartSec=120
ReadWritePaths={root}/etc
RestrictAddressFamilies=AF_INET AF_INET6
{net}{harden}'''
    timer = f'''# 每天导出一次调用方名单：本机时间 {oncal}，再随机晚最多 30 分钟（Persistent：关机错过了，开机后补一次）。
# 关掉：systemctl disable --now {CALLERS_EXPORT_UNIT}.timer。

[Unit]
Description=IDP Gateway operations console: daily callers list export

[Timer]
OnCalendar={oncal}
RandomizedDelaySec=30min
Persistent=true
Unit={CALLERS_EXPORT_UNIT}.service

[Install]
WantedBy=timers.target
'''
    return {f'{CALLERS_EXPORT_UNIT}.service': service, f'{CALLERS_EXPORT_UNIT}.timer': timer}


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
    for k in ('admin-url', 'key-file', 'tenants', 'oncalendar', 'key-owner'):
        u.add_argument('--callers-export-' + k, default='')
    for k in ('user', 'group', 'daily-at', 'repeat'):
        u.add_argument('--alert-' + k, default='')
    for k in ('fabric-url', 'docs-url', 'api-base', 'token-url', 'docs-pool', 'docs-user', 'docs-group', 'docs-dir',
              'onboard-admin-url', 'onboard-key-file', 'onboard-key-owner', 'onboard-tenants'):
        u.add_argument('--' + k, default='')
    u.add_argument('--docs-openapi', action='append', default=[])
    u.add_argument('--onboard-audience', action='append', default=[])
    u.add_argument('--onboard-new-tenants', action='store_true')
    u.add_argument('--otlp-listen', default='')
    u.add_argument('--otlp-tokens-file', default='')
    u.add_argument('--jwks-user', default='idp-ops-jwks')
    a = ap.parse_args()
    {'pools': pools, 'units': units}[a.cmd](a)


if __name__ == '__main__':
    main()
