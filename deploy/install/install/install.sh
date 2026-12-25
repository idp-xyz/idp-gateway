#!/usr/bin/env bash
# 把 idp-gateway 的单机池装到一台机器上：出站池（KIND=egress，缺省）或入口池（KIND=ingress）。照 idp-gateway 仓库
# deploy/compose/README.md 的「准备」「头一次安装」、tests/integration/wanbexpress/pool.py（出站）和
# tests/integration/ingress/pool.py（入口）的做法。每一步可以单独跑、重复跑。
# 出站池一个只带一家承运商（ADR-0020 决定 4）：一台机器上装几家就装几个池，各用各的 site.env、各有一个完整的 ROOT。
#
#   install.sh <site.env> layout     目录、二进制、compose 文件、证书、会话密钥、.env（入口池另有 front、桥和桥的证书）
#   install.sh <site.env> config     出站：这一家的快照和启动用的第一份配置，要求 authz/ 下这一家要的文件已经放好；
#                                    入口：用 gateway-control compile 把入口规格编成快照，再写第一份配置
#   install.sh <site.env> start      出站：起网关、gateway-authz、pdp-mtls（和 jwks、顺丰的签名器）；入口：起网关（和 jwks、桥）；
#                                    然后都是：发布快照，再起全
#   install.sh <site.env> limits-export
#                                    入口池：把限流服务现在生效的限额文件（控制台改过之后它与 LIMITS_FILE 不同）写回 LIMITS_FILE，
#                                    让这份输入跟上；之后 layout 不再拒绝。见下面 LIMITS_FILE 一段
#   install.sh <site.env> units <输出目录>
#                                    生成这个池的两个 systemd 单元（开机的和看守的），叠加文件（含 logging 的）与 --tend 都取自这份 site.env，
#                                    与 FILES 一致；只生成，不装进 /etc/systemd/system
#   install.sh <site.env> status
#   install.sh <site.env> app list|look <app.json>|apply <app.json>|check <key>|back <key>
#                                    接了 gateway-fabric 的入口池：接一个应用、改它的开放范围，一条命令（ADR-0043；app.py 开头和 README「接一个应用」）
#   install.sh <site.env> certs      只看：这个池的每张证书还有几天到期
#   install.sh <site.env> certs-renew [天数]
#                                    重签不到 [天数]（缺省 30）天到期的叶子证书并换上：先在旁边签好、核对，留下旧的一份，再换入，用到它们的容器
#                                    一个一个重启，最后重启网关，逐个核对对外出示的已经是新的。要先停看守。中途失败，重跑会接着做完。
#                                    别的什么都不动：二进制、compose 文件、快照、发布历史。见 README「证书续期」
#   install.sh <site.env> certs-restore <目录>
#                                    换回 certs-renew 留下的那一份（$ROOT/pki-before-<时间>），同样的换法
#   install.sh <site.env> standby-export
#                                    主机上：把控制台在运行中改的东西（封禁、限额；出站池是撤销与封禁）写到标准输出，只读（ADR-0040）
#   install.sh <site.env> standby-import [--accept-other-spec] [--accept-local-changes]
#                                    备机上（site.env 写了 STANDBY=1）：从标准输入收下那一份，改名换入，不重启。规格不同、更旧、备机自己被改过都不收（退出码 3）
#   install.sh <site.env> standby-pull
#                                    备机上：跑 site.env 的 STANDBY_PULL 拿主机的那一份，再 standby-import；定时器每分钟跑的就是它
#   install.sh <site.env> standby-units <输出目录>
#                                    生成 <POOL_NAME>-standby.service 和 .timer，不装进 /etc/systemd/system
#   install.sh <ops.env> ops         整机一份的运维控制台（不属于任何池，输入是 ops.env，不是 site.env）：账号、目录、控制台与 gateway-logd 的
#                                    二进制和页面、池清单、客户端证书、四个单元、登录代理的 compose。见 ops.sh 开头和 README「运维控制台」
#   install.sh <ops.env> ops-status
#   install.sh <site.env> fabric     池接上 gateway-fabric（site.env 写了 FABRIC_LISTEN 才有；入口池见 ADR-0039）：备份、核对、证书、目录、单元；见 README「接上 gateway-fabric 的池」
#   install.sh <site.env> fabric-rollback [--accept-open]
#                                    退回手写快照：恢复登记表、重发布手写快照、把 gateway-fabric 的状态文件挪开
#   install.sh <site.env> gateway-recreate
#                                    只重建网关的容器，换成 site.env 现在的日志驱动（OTLP 的第二阶段，接 Fabric 的池也用它：start 对它拒绝）；不发布。
#                                    在跑的配置里没有 otlp: 而驱动要换成 local 或 none 时拒绝（退出码 3）
#   install.sh <site.env> start --force-hand-snapshot
#                                    已接上 gateway-fabric 的池，start 默认拒绝（会用手写快照盖掉 Fabric 发的）；这个参数是明说要盖
#
# site.env 里：ROOT RUN_USER POOL_NAME CARRIER ISSUER CALLER_HOST CALLERS_LISTEN READBACK_PORT STAGING_PORT KEEPER_METRICS_LISTEN
#              PDP_UPSTREAM JWKS_URL(可空) EXTRA_COMPOSE(可空，空格分隔的文件名) GATEWAY_IMAGE EGRESS_IMAGE(可空)
#   LOGD_ADDR  可空。写了（127.0.0.1:端口，与 gateway-logd 的 --listen 一致）就是声明这个池的日志送去 gateway-logd（ADR-0031 决策 4）：
#              compose 文件列表加 logging.yml 和（入口池）logging-limiter.yml 或（出站池）logging-authz.yml，.env 加 GATEWAY_LOGD_ADDR 与
#              GATEWAY_LOG_POOL。不写就一项都不加，池与没有这个开关时一字不差。加上它要重建网关、限流服务（或 gateway-authz）的容器，
#              入口池此时有一次短暂的 503（README「运维控制台」里的量）
#   OTLP_ADDR  可空（ADR-0033 工作包 4）。写了就是这个池的头与正文走 OTLP：地址:端口，是这台机器上池的网络够得着的地址（docker0 的 172.17.0.1:4318 一类，
#              不是 127.0.0.1：网关的容器够不着宿主机的回环），与 ops.env 的 OTLP_LISTEN 相同。要同时写 LOGD_ADDR。layout 做 $ROOT/secrets/otlp-token
#              （令牌，进路径 /otlp/<池>/<令牌>），网关配置多一段 accessLog.otlp 和标记；网关的容器的日志驱动按 OTLP_STDOUT：syslog（缺省，不换驱动、不重建容器，OTLP 靠热发布切上去：第一阶段）；local（第二阶段，logging-otlp.yml，
#              2 个 1 MiB 的文件滚动）、none（logging-otlp-none.yml）或 syslog（不换驱动，logd 按标记丢副本）。换驱动要重建网关的容器。不写就一项都不加，池与没有这个开关时一字不差
#   LOG_POOL   可空，写了 LOGD_ADDR 时才读：这个池在日志与控制台里的名字，缺省是 POOL_NAME 去掉 idp-gateway-pool- 前缀
#   OPS_CA_FILE, OPS_AUTHZ_PORT  可空，一起决定这个池让不让运维控制台管（ADR-0031）。OPS_CA_FILE 是整机一份的「运维控制台客户端 CA」的证书
#              （`install.sh <ops.env> ops` 在 $OPS_ROOT/ca/ca.crt 做出来的，绝对路径）：layout 拷到 $ROOT/pki/ops-ca.crt 挂进容器。
#              入口池：写了它，限流服务的管理口（--admin-client-ca）只认这张 CA 签的控制台证书；不写，管理口认池的 CA（装好的池原来的样子，
#              控制台管不了它）。出站池：OPS_CA_FILE 与 OPS_AUTHZ_PORT 要一起写；OPS_AUTHZ_PORT 是 gateway-authz 操作员口发布在宿主机回环
#              上的端口（每个池一个，不能与别的池或别的服务重）：加叠加文件 gateway-authz-ops.yml、一个可写的状态目录 $ROOT/authz/state
#              （撤销表与封禁表，只这一个目录可写）。不写就一项都不加，池与没有这个开关时一字不差。加上它要重建 gateway-authz（或限流服务）的容器。
#   KEEPER_OPS_PORT, KEEPER_OPS_ROLLBACK, FABRIC_OPS_PORT  可空（ADR-0032 决策 9、10、11）。都要先有 OPS_CA_FILE。
#              KEEPER_OPS_PORT：看守的操作员口（gateway-control keep --ops-listen）在宿主机回环 127.0.0.1 上的端口，每个池一个：layout 用池自己的 CA
#              签一张服务端证书 pki/keeper-ops.{crt,key}（URI spiffe://idp.xyz/gateway-control/keeper-ops，DNS 名 keeper-ops.idp.test，一年，私钥 0600 属池的账号），
#              units（和 fabric）给看守的 ExecStart 加五项 --ops-*；控制台经池清单的 keeper_ops 读发布列表、路由和差别。不写就一项都不加，单元与没有它时一字不差。
#              KEEPER_OPS_ROLLBACK=1：看守另开 POST /v1/ops/rollback（--ops-allow-rollback 加离线加载的七项，值与 publish 用的相同）；
#              要先有 KEEPER_OPS_PORT，Fabric 的池（写了任何 FABRIC_*）拒绝：单一写入者是 gateway-fabric。
#              FABRIC_OPS_PORT：只给接 Fabric 的池；gateway-fabric 的状态口（--ops-listen）的回环端口，fabric 步骤给单元加三项 --ops-*，
#              服务端证书就是 gateway-fabric 那张（DNS 名 FABRIC_SERVER_NAME）；控制台经池清单的 fabric_status 读。
#   FABRIC_*   写了 FABRIC_LISTEN 就是声明这个池接 gateway-fabric：另要 FABRIC_SERVER_NAME FABRIC_IDENTITY
#              FABRIC_CLIENT_DIR FABRIC_CLIENT_CSR；出站池还要 FABRIC_TARGET_ID、FABRIC_AUTHZ_PORT（入口池写了这两个就拒绝），CARRIER=sfintl 时再要 FABRIC_SIGNER_REF（每项的意思在 site.env.example）
#   POOL_NAME  docker compose 的项目名、发布历史里的 --pool、systemd 单元的基名；小写字母、数字、_ -（compose 项目名的写法），至多 64 个字符
#   CARRIER    wanbexpress 或 sfintl
#   CARRIER=sfintl 时另要：SF_CARRIER_URL SF_EGRESS_HOST(名字:端口)；SF_PLAIN_HTTP_HOST 可空。CARRIER=wanbexpress 时不读 SF_*
#   KIND       egress（缺省，要 CARRIER）或 ingress
#   KIND=ingress 时：CARRIER 要空；INGRESS_SPEC（入口编译规格的绝对路径）必填；BRIDGE_SPEC（bridge.json 的绝对路径）可空；
#              LIMITS_FILE（限额文件的绝对路径）必填：入口池一定带限流服务 gateway-limiter（ADR-0031 决策 5：封禁表在它里面，
#              没有它就没有封禁），规格要有 pool.limiter；LIMITER_ADMIN_PORT（限流服务管理接口发布在宿主机回环上的端口，
#              每个池一个，不能与别的池或别的服务重）必填；
#              不用 ISSUER CALLER_HOST PDP_UPSTREAM（签发者和主机名在规格里）
#   STANDBY    可空，只能写 1：这台是备机（ADR-0040）。只影响 standby-* 几步和顺丰池的 start（拒绝：它一起来就会让主机的访问令牌作废）。接管时去掉
#   STANDBY_PULL 可空，写了 STANDBY=1 时才读：在主机上跑 standby-export 的一条命令，例如 'ssh -i /root/.ssh/idp-gateway-standby -o BatchMode=yes root@主机'
#   LIMITS_FILE 的文件由 layout 拷到 $ROOT/limiter/limits.json，靠改名换入：改了文件再跑 layout 就是热重读，限流服务不重启；
#              内容没变就什么也不做（不然桶会被重置）；拷之前先用 gateway-limiter check 检查它，坏文件在这里就拒绝。
#              限流服务的管理接口（控制台）改过限额之后，live 文件的 version 是 console-<n>，与 LIMITS_FILE 不同：layout 此时
#              拒绝覆盖它（退出码 3，什么也不动）。两条路：limits-export 把生效的整份写回 LIMITS_FILE，再 layout；
#              或者明说要丢掉控制台的改动：LAYOUT_FORCE_LIMITS=1 install.sh <site.env> layout。
set -euo pipefail
# ops 不属于任何池：它的输入是 ops.env，没有 POOL_NAME、RUN_USER，下面对 site.env 的那些检查都不适用，所以在读 $1 之前分出去。
case "${2:-}" in ops|ops-status) exec bash "$(dirname "$(readlink -f "$0")")/ops.sh" "$@";; esac
SITE="$(readlink -f "$1")"; STEP="$2"; . "$SITE"
HERE="$(cd "$(dirname "$(readlink -f "$0")")/.." && pwd)"     # 安装包的根
UIDGID="$(id -u "$RUN_USER"):$(id -g "$RUN_USER")"
C="$ROOT/deploy/compose"
# POOL_NAME 要进 compose 的 -p、单元名和命令行，先卡死写法；CARRIER 只有两个值。
[[ "${POOL_NAME:-}" =~ ^[a-z0-9][a-z0-9_-]{0,63}$ ]] || { echo "site.env：POOL_NAME 必填，小写字母、数字、_ -，以字母或数字开头，至多 64 个字符" >&2; exit 2; }
KIND="${KIND:-egress}"
SF=
case "$KIND" in
  egress)
    case "${CARRIER:-}" in
      wanbexpress) SF=;;
      sfintl)
        SF=1
        # 只有 sfintl 才读 SF_*；wanbexpress 的池里它们不起任何作用。
        [ -n "${SF_CARRIER_URL:-}" ] && [ -n "${SF_EGRESS_HOST:-}" ] || { echo "site.env：CARRIER=sfintl 时 SF_CARRIER_URL 和 SF_EGRESS_HOST 必填" >&2; exit 2; };;
      *) echo "site.env：CARRIER 必填，wanbexpress 或 sfintl" >&2; exit 2;;
    esac
    FILES="compose.yml gateway-authz.yml pdp-mtls.yml${JWKS_URL:+ jwks.yml}${SF:+ provider-signer.yml}";;
  ingress)
    [ -z "${CARRIER:-}" ] || { echo "site.env：KIND=ingress 时不要写 CARRIER（入口池不带承运商）" >&2; exit 2; }
    [[ "${INGRESS_SPEC:-}" == /* ]] || { echo "site.env：KIND=ingress 时 INGRESS_SPEC 必填，写入口编译规格的绝对路径" >&2; exit 2; }
    [ -z "${BRIDGE_SPEC:-}" ] || [[ "$BRIDGE_SPEC" == /* ]] || { echo "site.env：BRIDGE_SPEC 要写绝对路径" >&2; exit 2; }
    [[ "${LIMITS_FILE:-}" == /* ]] || { echo "site.env：入口池必须带限流服务（ADR-0031 决策 5：封禁表在它里面，没有它就没有封禁，也没有按调用方的限额），LIMITS_FILE 必填，写限额文件的绝对路径（样子见 deploy/install/limits.example.json）" >&2; exit 2; }
    [[ "${LIMITER_ADMIN_PORT:-}" =~ ^[0-9]{4,5}$ ]] || { echo "site.env：入口池的限流服务有管理接口，LIMITER_ADMIN_PORT 必填：发布在宿主机 127.0.0.1 上的端口，每个池一个，不能与别的池或别的服务重" >&2; exit 2; }
    FILES="compose.yml${JWKS_URL:+ jwks.yml} ingress-front.yml${BRIDGE_SPEC:+ backend-bridge.yml} gateway-limiter.yml";;
  *) echo "site.env：KIND 是 egress（缺省）或 ingress" >&2; exit 2;;
esac
# 请求头与正文的记录（ADR-0033）：RECORD_BODIES 只能写 0 或 1（缺省 1）。同一个键 ops.sh 读进池清单（控制台据此说「这个池不记」），
# 这里把它写进池的编译规格（record_bodies；入口池写进入口规格，出站池 config 编一份 record_bodies=false 的快照，Fabric 的池由 fabric 步骤写进 pool-base.json），
# 所以网关与控制台说的是一回事。
case "${RECORD_BODIES:-1}" in 0|1) ;; *) echo "site.env：RECORD_BODIES 只能写 0 或 1" >&2; exit 2;; esac
# 出站池同样：RECORD_BODIES=0 时 config 不用装机包里的手写快照（它一直记），而是让编译器对承运商的规格编一份 record_bodies=false 的，
# 它与 ADR-0033 之前的手写配置逐项相同（tests/contracts/test_record_bodies_egress.py 比过两家）；Fabric 的池由 fabric 步骤把同一个值写进 pool-base.json。
# 日志开关：没写 LOGD_ADDR 就什么都不加（FILES、.env 都与没有这个开关时一样）。logging 的叠加文件排在 EXTRA_COMPOSE 之前、
# 其余叠加文件之后：它们只往已有的服务上加 logging，不碰 command，先后无所谓，放在这里是让没有开关的池的文件列表保持原样。
LOGGING=
if [ -n "${LOGD_ADDR:-}" ]; then
  [[ "$LOGD_ADDR" =~ ^127\.0\.0\.1:[0-9]{4,5}$ ]] || { echo "site.env：LOGD_ADDR 写成 127.0.0.1:端口（gateway-logd 的 --listen；回环，UDP）" >&2; exit 2; }
  LOG_POOL="${LOG_POOL:-${POOL_NAME#idp-gateway-pool-}}"
  [[ "$LOG_POOL" =~ ^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$ ]] || { echo "site.env：LOG_POOL 写字母、数字、_ -，以字母或数字开头，至多 64 个字符" >&2; exit 2; }
  LOGGING=1
  # OTLP 池：网关的容器不再用 syslog 驱动（标准输出里的行是 OTLP 记录的副本，每个请求几兆也往 UDP 里送是白费），换成 logging-otlp.yml；
  # 限流服务与 gateway-authz 的行仍走原来的通道。
  GWLOG=logging.yml
  if [ -n "${OTLP_ADDR:-}" ]; then
    case "${OTLP_STDOUT:-syslog}" in
      local) GWLOG=logging-otlp.yml;;
      none) GWLOG=logging-otlp-none.yml;;
      syslog) GWLOG=logging.yml;;   # 标准输出的副本仍去 logd，被它按标记丢掉：不重建网关的容器，但每个大请求有几百个数据报（ADR-0033「做出来了（工作包 4）」）
      *) echo "site.env：OTLP_STDOUT 写 syslog（缺省）、local 或 none" >&2; exit 2;;
    esac
  fi
  # otlp-env.yml（批次设置）与换驱动同属第二阶段：缺省（OTLP_STDOUT=syslog）网关容器的创建参数一点不变，切到 OTLP 只是热发布，不重建、没有 502。
  TUNE=; [ -z "${OTLP_ADDR:-}" ] || [ "${OTLP_STDOUT:-syslog}" = syslog ] || TUNE=otlp-env.yml
  FILES="$FILES $GWLOG $TUNE $([ "$KIND" = ingress ] && echo logging-limiter.yml || echo logging-authz.yml)"
fi
RECORD_BODIES_OFF=; [ "${RECORD_BODIES:-1}" != 0 ] || RECORD_BODIES_OFF=1
OTLP=
if [ -n "${OTLP_ADDR:-}" ]; then
  [ -n "$LOGGING" ] || { echo "site.env：OTLP_ADDR 要同时写 LOGD_ADDR（OTLP 只换头与正文的通道，限流服务与 gateway-authz 的日志仍走 syslog）" >&2; exit 2; }
  [[ "$OTLP_ADDR" =~ ^[0-9]{1,3}(\.[0-9]{1,3}){3}:[0-9]{2,5}$ ]] || { echo "site.env：OTLP_ADDR 写成 IPv4:端口（池的网络够得着的本机地址，如 172.17.0.1:4318）" >&2; exit 2; }
  case "$OTLP_ADDR" in 127.*|0.*) echo "site.env：OTLP_ADDR 不能是回环或 0.0.0.0：池里的网关够不着宿主机的回环" >&2; exit 2;; esac
  [ "${RECORD_BODIES:-1}" = 1 ] || { echo "site.env：RECORD_BODIES=0 与 OTLP_ADDR 不能一起：不记头与正文就没有东西要走 OTLP（编译器也拒绝没有 record_bodies 的 bodies_otlp）。把池切到不记：去掉 OTLP_ADDR 与 OTLP_STDOUT，再写 RECORD_BODIES=0，README「关掉与打开头与正文的记录」有次序" >&2; exit 2; }
  OTLP=1
fi
FILES="$FILES${EXTRA_COMPOSE:+ $EXTRA_COMPOSE}"
# 接 gateway-fabric 的池：声明在 site.env，值都由部署填，不给默认；出站池的叠加文件排在最后（它要整段重写 gateway-authz 的 command，后到的赢）。
# 入口池没有 gateway-authz，也就没有叠加文件、登记表和它的回环口：哪些后端交给 Fabric 写在入口规格的 backends[].fabric 里（ADR-0039）。
FABRIC=
if [ -n "${FABRIC_LISTEN:-}" ]; then
  [ "$KIND" = egress ] || [ -z "${FABRIC_AUTHZ_PORT:-}" ] || { echo "site.env：FABRIC_AUTHZ_PORT 只给出站池（入口池没有 gateway-authz）" >&2; exit 2; }
  [ "$KIND" = egress ] || [ -z "${FABRIC_TARGET_ID:-}" ] || { echo "site.env：入口池不写 FABRIC_TARGET_ID：每次发布自己说目标，一个后端归最后发布它的那个目标（ADR-0039）。去掉这一行" >&2; exit 2; }
  for v in $([ "$KIND" = ingress ] || echo FABRIC_TARGET_ID) FABRIC_SERVER_NAME FABRIC_IDENTITY $([ "$KIND" = ingress ] || echo FABRIC_AUTHZ_PORT) FABRIC_CLIENT_DIR FABRIC_CLIENT_CSR; do
    [ -n "${!v:-}" ] || { echo "site.env：写了 FABRIC_LISTEN 就要写 $v" >&2; exit 2; }
  done
  [[ "$FABRIC_LISTEN" =~ ^[0-9]{1,3}(\.[0-9]{1,3}){3}:[0-9]{1,5}$ ]] || { echo "site.env：FABRIC_LISTEN 写成 IPv4地址:端口（Fabric 的 docker 网络的网关地址）" >&2; exit 2; }
  [ "$KIND" = ingress ] || [[ "$FABRIC_TARGET_ID" =~ ^[^[:space:]]{4,160}$ ]] || { echo "site.env：FABRIC_TARGET_ID 4 到 160 个字符，不带空白" >&2; exit 2; }
  [[ "$FABRIC_SERVER_NAME" =~ ^([a-z0-9-]+\.)+[a-z]{2,}$ ]] || { echo "site.env：FABRIC_SERVER_NAME 写成带点的小写域名" >&2; exit 2; }
  [[ "$FABRIC_IDENTITY" =~ ^spiffe://[^[:space:]]+$ ]] || { echo "site.env：FABRIC_IDENTITY 写成 spiffe:// 开头的 URI" >&2; exit 2; }
  [[ "$FABRIC_IDENTITY" =~ ^spiffe://idp\.xyz/[^[:space:]]+$ ]] || { echo "site.env：FABRIC_IDENTITY 要在信任域 idp.xyz 里（spiffe://idp.xyz/…）：新身份一律用 idp.xyz（2026-12-03 定），旧的 idp.test 只留给池里已有的身份" >&2; exit 2; }
  [ "$KIND" = ingress ] || [[ "$FABRIC_AUTHZ_PORT" =~ ^[0-9]{4,5}$ ]] || { echo "site.env：FABRIC_AUTHZ_PORT 写一个本机端口（每个池不同）" >&2; exit 2; }
  [[ "$FABRIC_CLIENT_DIR" == /* ]] || { echo "site.env：FABRIC_CLIENT_DIR 要写绝对路径" >&2; exit 2; }
  [[ "$FABRIC_CLIENT_CSR" == /* ]] || { echo "site.env：FABRIC_CLIENT_CSR 要写绝对路径（Fabric 用 gateway-csr.sh 做的证书请求）" >&2; exit 2; }
  if [ -n "$SF" ]; then [ -n "${FABRIC_SIGNER_REF:-}" ] || { echo "site.env：CARRIER=sfintl 时要写 FABRIC_SIGNER_REF（signer:…）" >&2; exit 2; }
  else [ -z "${FABRIC_SIGNER_REF:-}" ] || { echo "site.env：只有 CARRIER=sfintl 才写 FABRIC_SIGNER_REF" >&2; exit 2; }; fi
  FABRIC=1
  [ "$KIND" = ingress ] || FILES="$FILES gateway-authz-fabric${SF:+-sfintl}.yml"
fi
# 运维控制台管这个池（ADR-0031）：开关在 site.env，值由部署填，不给默认。叠加文件排在最后：gateway-authz-ops.yml 要整段重写 gateway-authz 的
# command（并出所有叠加文件的写法，见它自己的说明），后到的赢，所以必须在 provider-signer.yml、gateway-authz-fabric*.yml 之后。
OPS=
if [ -n "${OPS_CA_FILE:-}" ] || [ -n "${OPS_AUTHZ_PORT:-}" ]; then
  [[ "${OPS_CA_FILE:-}" == /* ]] || { echo "site.env：OPS_CA_FILE 写运维控制台客户端 CA 证书的绝对路径（install.sh <ops.env> ops 做在 \$OPS_ROOT/ca/ca.crt）" >&2; exit 2; }
  [ -s "$OPS_CA_FILE" ] || { echo "site.env：OPS_CA_FILE $OPS_CA_FILE 不存在或是空的：先对这台机器跑 install.sh <ops.env> ops（它做这张 CA）" >&2; exit 2; }
  if [ "$KIND" = ingress ]; then
    [ -z "${OPS_AUTHZ_PORT:-}" ] || { echo "site.env：OPS_AUTHZ_PORT 只给出站池" >&2; exit 2; }
    FILES="$FILES gateway-limiter-ops.yml"
  else
    [[ "${OPS_AUTHZ_PORT:-}" =~ ^[0-9]{4,5}$ ]] || { echo "site.env：出站池写了 OPS_CA_FILE 就要写 OPS_AUTHZ_PORT：gateway-authz 操作员口发布在宿主机 127.0.0.1 上的端口，每个池一个，不能与别的池或别的服务重" >&2; exit 2; }
    [ "${OPS_AUTHZ_PORT}" != "${FABRIC_AUTHZ_PORT:-}" ] || { echo "site.env：OPS_AUTHZ_PORT 与 FABRIC_AUTHZ_PORT 相同" >&2; exit 2; }
    FILES="$FILES gateway-authz-ops.yml"
  fi
  OPS=1
fi
# 看守的操作员口、Fabric 的状态口（ADR-0032）：开关在 site.env，不写就一项都不加。三个口都在宿主机回环上，端口不能与这个池别的端口相同
# （别的池的端口在 ops 一步里核对）。
port_of() { local v="${1##*:}"; echo "$v"; }
KOPS=; KROLL=; FOPS=
if [ -n "${KEEPER_OPS_PORT:-}" ] || [ -n "${KEEPER_OPS_ROLLBACK:-}" ] || [ -n "${FABRIC_OPS_PORT:-}" ]; then
  if [ -n "${KEEPER_OPS_PORT:-}" ]; then
    [[ "$KEEPER_OPS_PORT" =~ ^[0-9]{4,5}$ ]] || { echo "site.env：KEEPER_OPS_PORT 写一个本机回环端口（每个池不同）" >&2; exit 2; }
    [ -n "$OPS" ] || { echo "site.env：KEEPER_OPS_PORT 要同时写 OPS_CA_FILE（看守的操作员口只认运维控制台客户端 CA 签的证书）" >&2; exit 2; }
    KOPS=1
  fi
  if [ -n "${KEEPER_OPS_ROLLBACK:-}" ]; then
    [ "$KEEPER_OPS_ROLLBACK" = 1 ] || { echo "site.env：KEEPER_OPS_ROLLBACK 只能写 1（不开就不写）" >&2; exit 2; }
    [ -n "$KOPS" ] || { echo "site.env：KEEPER_OPS_ROLLBACK=1 要先有 KEEPER_OPS_PORT（回滚走看守的操作员口）" >&2; exit 2; }
    for v in $(compgen -A variable FABRIC_); do
      [ -z "${!v:-}" ] || { echo "site.env：写了 $v：这是接 gateway-fabric 的池，写池的只有 gateway-fabric，KEEPER_OPS_ROLLBACK 不能开（ADR-0032 决策 11）" >&2; exit 2; }
    done
    KROLL=1
  fi
  if [ -n "${FABRIC_OPS_PORT:-}" ]; then
    [[ "$FABRIC_OPS_PORT" =~ ^[0-9]{4,5}$ ]] || { echo "site.env：FABRIC_OPS_PORT 写一个本机回环端口（每个池不同）" >&2; exit 2; }
    [ -n "$FABRIC" ] || { echo "site.env：FABRIC_OPS_PORT 只给接 gateway-fabric 的池（写了 FABRIC_LISTEN 的）" >&2; exit 2; }
    [ -n "$OPS" ] || { echo "site.env：FABRIC_OPS_PORT 要同时写 OPS_CA_FILE" >&2; exit 2; }
    FOPS=1
  fi
  seen=" $(port_of "$KEEPER_METRICS_LISTEN") $(port_of "$CALLERS_LISTEN") $READBACK_PORT $STAGING_PORT ${FABRIC_AUTHZ_PORT:-} ${OPS_AUTHZ_PORT:-} ${LIMITER_ADMIN_PORT:-} "
  for v in KEEPER_OPS_PORT FABRIC_OPS_PORT; do
    [ -n "${!v:-}" ] || continue
    case "$seen" in *" ${!v} "*) echo "site.env：$v 与这个池的别的端口相同" >&2; exit 2;; esac
    seen="$seen${!v} "
  done
fi
# 看守的 ExecStart 要加的项：units 和 fabric 两步共用（mkunits.py 说明）。离线加载的值与 publish_snapshot 用的相同。
KOPS_ARGS=()
if [ -n "$KOPS" ]; then
  KOPS_ARGS=(--ops-listen "127.0.0.1:$KEEPER_OPS_PORT" --ops-client-ca "$ROOT/pki/ops-ca.crt" --ops-identity spiffe://idp.xyz/ops-console
             --ops-tls-cert "$ROOT/pki/keeper-ops.crt" --ops-tls-key "$ROOT/pki/keeper-ops.key")
  [ -z "$KROLL" ] || KOPS_ARGS+=(--ops-allow-rollback --image "$GATEWAY_IMAGE" --staging-publish "127.0.0.1:$STAGING_PORT" --staging-container-port 8443
                                 --staging-tls-dir "$ROOT/control/tls" --staging-work-dir "$ROOT/control/work" --staging-name "${POOL_NAME}-scratch")
fi
# 看守照看哪些服务：units 和 fabric 两步共用。出站池的网关取 gateway-authz 的地址、入口池取限流服务（和桥）的地址，
# 容器换了地址之后出口规则里还是旧的，所以这些用 --tend-pinned（README「出口的规则」「看守」）。
if [ "$KIND" = ingress ]; then TEND=(--tend-pinned gateway-limiter ${BRIDGE_SPEC:+--tend-pinned backend-bridge})
elif [ -n "$SF" ]; then TEND=(--tend-pinned gateway-authz --tend-pinned provider-signer --tend signer --tend pdp-mtls)
else TEND=(--tend-pinned gateway-authz --tend pdp-mtls); fi
[ -z "${JWKS_URL:-}" ] || TEND+=(--tend jwks)
F="$ROOT/fabric"
SNAPSHOT="$ROOT/control/snapshots/pool.yaml"
# 备机（ADR-0040）。比的是人写的那份规格：两台的 OTLP 令牌不同，编出来的配置本来就不一样。
case "${STANDBY:-}" in ''|1) ;; *) echo "site.env：STANDBY 只能写 1（不是备机就不写）" >&2; exit 2;; esac
[ -z "${STANDBY_PULL:-}" ] || [ -n "${STANDBY:-}" ] || { echo "site.env：STANDBY_PULL 要同时写 STANDBY=1" >&2; exit 2; }
if [ "$KIND" = ingress ]; then STANDBY_ARGS=(--root "$ROOT" --kind ingress --spec "$INGRESS_SPEC"); else STANDBY_ARGS=(--root "$ROOT" --kind egress --spec "$HERE/providers/$CARRIER.compile-spec.json"); fi
standby_import() {
  [ -n "${STANDBY:-}" ] || { echo "standby-import: site.env 没有 STANDBY=1：这台不是备机，不收" >&2; exit 3; }
  local lim=(); [ "$KIND" != ingress ] || lim=(--limiter "$HERE/bin/gateway-limiter")
  python3 -I "$HERE/install/standby.py" import "${STANDBY_ARGS[@]}" ${lim[@]+"${lim[@]}"} "$@"
}
# 入口池：规格与桥的核对（ingresscheck.py 的说明）；规格不对就在 layout、config 里挡下。
ingress_check() {
  [ -s "$INGRESS_SPEC" ] || { echo "site.env：INGRESS_SPEC $INGRESS_SPEC 不存在或是空的" >&2; exit 2; }
  [ -z "${BRIDGE_SPEC:-}" ] || [ -s "$BRIDGE_SPEC" ] || { echo "site.env：BRIDGE_SPEC $BRIDGE_SPEC 不存在或是空的" >&2; exit 2; }
  [ -s "$LIMITS_FILE" ] || { echo "site.env：LIMITS_FILE $LIMITS_FILE 不存在或是空的" >&2; exit 2; }
  { [ -x "$HERE/bin/gateway-limiter" ] && [ -s "$HERE/compose/gateway-limiter.yml" ]; } || { echo "装机包里没有 gateway-limiter 和 gateway-limiter.yml（包太旧？）" >&2; exit 2; }
  python3 -I "$HERE/install/ingresscheck.py" "$INGRESS_SPEC" ${BRIDGE_SPEC:+"$BRIDGE_SPEC"}
  # 限额文件的严格核对只有限流服务自己有一份（解析不在这里另写）：用它的 check 模式，坏文件在装的时候就露出来，不等到 start。
  "$HERE/bin/gateway-limiter" check --limits "$LIMITS_FILE" >&2 || { echo "site.env：LIMITS_FILE $LIMITS_FILE 没有通过 gateway-limiter check，不往下走" >&2; exit 2; }
}
as_run() { if [ "$(id -un)" = "$RUN_USER" ]; then "$@"; else runuser -u "$RUN_USER" -- "$@"; fi; }
compose() { ( cd "$C" && as_run docker compose -p "$POOL_NAME" $(printf -- '-f %s ' $FILES) "$@" ); }
own() { [ "$(id -u)" = 0 ] && chown "$@" || true; }
# 单文件的绑定挂载钉住 inode：layout 写配置是改名换入（或 install 先删后建），在跑的容器看到的还是旧文件，
# 而 docker compose up -d 只在 compose 模型变了才重建，文件内容变了它不看。所以在 start 里把容器里的文件与磁盘上的逐个比，
# 有一个不同才 --force-recreate 这一个服务：内容没变（重复跑 layout、start）什么也不碰，不多一次中断。
# 不改成挂目录再 nginx -s reload：目录里有 .env 等不该进容器的东西，要另开子目录、动布局，而首次换挂载仍要重建一次；
# 这两个 nginx 的配置变更本来就少，一次重建（front 的在途请求靠 SIGQUIT 做完）够了。
# 容器没在跑就什么也不做：随后的 up -d 会按磁盘上的新文件建它。参数：服务名，其后若干 磁盘路径=容器内路径。
conf_sync() {
  local svc="$1" pair differ=
  shift
  [ -n "$(compose ps -q --status running "$svc")" ] || return 0
  for pair; do
    # cat 读不到也算不同：宁可多重建一次，不留旧配置。
    compose exec -T "$svc" cat "${pair#*=}" | cmp -s - "${pair%%=*}" || { differ="${pair#*=}"; break; }
  done
  [ -z "$differ" ] && return 0
  echo "start: $svc 容器里的 $differ 与磁盘上的不同，重建这一个服务（--no-deps）"
  compose up -d --force-recreate --no-deps "$svc"
}
# 手写快照的发布：start 和 fabric-rollback 都用这一条（同样的参数，只有 --note 不同）。
publish_snapshot() {
  as_run "$ROOT/bin/gateway-control" publish --snapshot "$SNAPSHOT" "${POOLFLAGS[@]}" \
    --history-dir "$ROOT/pool/history" --pool "$POOL_NAME" --note "$1" \
    --image "$GATEWAY_IMAGE" --staging-name "${POOL_NAME}-scratch" --staging-publish "127.0.0.1:$STAGING_PORT" \
    --staging-container-port 8443 --staging-tls-dir "$ROOT/control/tls" --staging-work-dir "$ROOT/control/work"
}
# 限流服务的生效文件被管理接口（控制台）改过时，version 是 console-<n>。layout 不悄悄用 LIMITS_FILE 盖掉它（ADR-0031 决策 6）。
live_limits_version() { python3 -I -c 'import json,sys
try: print(json.load(open(sys.argv[1])).get("version",""))
except Exception: print("")' "$ROOT/limiter/limits.json"; }
limits_guard() {
  [ -s "$ROOT/limiter/limits.json" ] || return 0
  cmp -s "$LIMITS_FILE" "$ROOT/limiter/limits.json" && return 0
  local v; v="$(live_limits_version)"
  case "$v" in console-*) ;; *) return 0;; esac
  if [ "${LAYOUT_FORCE_LIMITS:-}" = 1 ]; then
    echo "layout: LAYOUT_FORCE_LIMITS=1：丢掉控制台改过的限额（生效的 version 是 $v），换成 $LIMITS_FILE" >&2
    return 0
  fi
  cat >&2 <<MSG
layout: 拒绝覆盖 $ROOT/limiter/limits.json：它的 version 是 $v，是通过限流服务的管理接口（控制台）改过的，与 LIMITS_FILE ($LIMITS_FILE) 不同。
  - 要保留控制台的改动：先 install.sh $SITE limits-export（把生效的整份写回 LIMITS_FILE），再跑 layout。
  - 要丢掉控制台的改动、以 LIMITS_FILE 为准：LAYOUT_FORCE_LIMITS=1 install.sh $SITE layout
  什么也没有改。
MSG
  exit 3
}
# ---- 证书续期（certs、certs-renew、certs-restore） ----
# 叶子证书 -> 用它的容器。看守与 gateway-fabric 是宿主机上的进程，不在这里；publisher 只有它们和发布时的一次性容器用。
cert_users() {
  if [ "$KIND" = ingress ]; then echo "gateway-limiter:gateway-limiter"; [ -z "${BRIDGE_SPEC:-}" ] || echo "backend-bridge:backend-bridge"
  else echo "gateway-authz:gatekeeper gateway-authz"; echo "pdp-mtls:pdp"; [ -z "$SF" ] || echo "signer:provider-signer"; fi
  echo "agentgateway:gateway gateway-readback"   # 网关排最后：它也要拿到前面几个换了的地址
}
cid_of() { compose ps -q --status running "$1" </dev/null; }
# 容器起来之后它的证书换过（或根本没在跑）就要重启。看的是 pki/ 里的文件：只有签和换才动它，layout 重拷的副本不算。
cert_stale() { # 服务 叶子…
  local id ref n rc=1; id="$(cid_of "$1")"; shift
  [ -n "$id" ] || return 0
  ref="$(mktemp)"; touch -d "$(docker inspect -f '{{.State.StartedAt}}' "$id")" "$ref"
  for n; do [ ! "$ROOT/pki/$n.crt" -nt "$ref" ] || rc=0; done
  rm -f "$ref"; return $rc
}
# 桥还接着应用的网络，所以可能有几个地址；连它用第一个就行。
addrs_of() { local id; id="$(cid_of "$1")"; [ -z "$id" ] || docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}' "$id"; }
addr_of() { addrs_of "$1" | cut -d' ' -f1; }
fingerprint() { openssl x509 -noout -fingerprint -sha256 2>/dev/null | cut -d= -f2; }
served() { # 地址:端口 名字 -> 对面出示的证书的指纹
  openssl s_client -connect "$1" ${2:+-servername "$2"} </dev/null 2>/dev/null | fingerprint
}
cert_check() { # 说法 地址:端口 名字 叶子：等到对面出示的就是磁盘上的那一张
  local i want; want="$(fingerprint < "$ROOT/pki/$4.crt")"
  for i in $(seq 1 40); do [ "$(served "$2" "$3")" = "$want" ] && { echo "certs: $1 对外出示的就是磁盘上的 $4.crt"; return 0; }; sleep 0.25; done
  echo "certs: $1（$2）出示的不是 $ROOT/pki/$4.crt" >&2; return 1
}
# 把目录 $1 里的叶子换进池：先逐对核对，再改名换入 pki/ 和各处的副本（与 layout 放的地方相同）。
certs_install() {
  local src="$1" n f d; shift
  for n; do
    [ "$(openssl x509 -in "$src/$n.crt" -noout -pubkey)" = "$(openssl pkey -in "$src/$n.key" -pubout)" ] || { echo "certs: $n 的证书与私钥不是一对，什么也没有换" >&2; exit 1; }
    openssl verify -CAfile "$ROOT/pki/ca.crt" "$src/$n.crt" >/dev/null || { echo "certs: $n 不是这个池的 CA 签的，或已经过期，什么也没有换" >&2; exit 1; }
  done
  put() { install -m "$3" "$1" "$2.new"; own "$RUN_USER:" "$2.new"; mv -f "$2.new" "$2"; }
  pair() { put "$src/$1.key" "$2.key" 0600; put "$src/$1.crt" "$2.crt" 0644; }
  for n; do
    pair "$n" "$ROOT/pki/$n"
    case "$n" in
      gateway|gateway-readback) for d in pool control; do pair "$n" "$ROOT/$d/tls/$n"; done;;
      backend-bridge) pair "$n" "$ROOT/bridge-tls/server";;
      pdp) pair "$n" "$ROOT/pdp-tls/server";;
      gateway-fabric) pair "$n" "$F/tls/server";;
    esac
  done
}
# 换过证书的容器一个一个重启，网关最后。一起重启会互换地址（README「真机上」），所以不一起。
certs_apply() {
  local line svc leaves before todo=
  while IFS= read -r line; do
    svc="${line%%:*}"; leaves="${line#*:}"
    if cert_stale "$svc" $leaves; then todo="$todo $svc"; fi
  done < <(cert_users)
  [ -n "$todo" ] || { echo "certs: 在跑的容器用的都已经是磁盘上的证书"; return 0; }
  for svc in $todo; do
    if [ "$svc" = agentgateway ]; then continue; fi
    before="$(addrs_of "$svc")"
    compose restart "$svc"
    # 签名器的地址在它的网络命名空间容器上，自己没有地址，前后都是空的。
    [ "$before" = "$(addrs_of "$svc")" ] || { echo "certs: $svc 换了地址（$before-> $(addrs_of "$svc")），网关要跟着重启"; todo="$todo agentgateway"; }
  done
  # 总是做一遍：上一次可能在重启之后、这一句之前断了；地址没变时它只是把同样的再钉一遍。
  compose run --rm --no-deps egress forget
  case " $todo " in *" agentgateway "*) compose restart agentgateway;; esac
  for i in $(seq 1 60); do [ "$(readback)" = 200 ] && break; sleep 0.5; done
  [ "$(readback)" = 200 ] || { echo "certs: 回读口没有应答" >&2; compose ps -a >&2; exit 1; }
}
certs_verify() {
  cert_check "网关的回读口" "127.0.0.1:$READBACK_PORT" egress-gateway.idp.test gateway-readback
  if [ "$KIND" = ingress ]; then
    cert_check "限流服务" "$(addr_of gateway-limiter):9445" gateway-limiter.idp.test gateway-limiter
    [ -z "${BRIDGE_SPEC:-}" ] || cert_check "桥" "$(addr_of backend-bridge):$(python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["listen_port"])' "$ROOT/control/bridge.json")" \
      "$(python3 -I "$HERE/install/ingresscheck.py" --bridge-names "$ROOT/control/bridge.json" | cut -d, -f1)" backend-bridge
  else
    cert_check "gateway-authz" "$(addr_of gateway-authz):9443" gatekeeper.idp.test gatekeeper
    cert_check "PDP 前的代理" "$(addr_of pdp-mtls):8443" pdp.gatekeeper.idp.test pdp
    [ -z "$SF" ] || cert_check "签名器" "$(addr_of provider-signer):9444" provider-signer.idp.test provider-signer
  fi
}
certs_guard() {
  # 看守看见容器停了会自己动手，和这里的重启撞在一起；也看进程，单元可能不叫这个名字。
  if systemctl is-active --quiet "$POOL_NAME-keep.service" 2>/dev/null || pgrep -f -- "gateway-control keep .*--config-dir[= ]$ROOT/pool/config" >/dev/null; then
    echo "certs: 看守还在跑：先 systemctl stop $POOL_NAME-keep.service，做完再起；什么也没有动" >&2; exit 3
  fi
  # 接 Fabric 的池：有没结局的发布时不动，网关一重启它就回读不到了。
  if [ -s "$F/state/state.json" ]; then
    local n; n="$(python3 -I "$HERE/install/mkfabric.py" open "$F/state/state.json")"
    [ "$n" = 0 ] || { echo "certs: Fabric 还有 $n 条没有结局的发布，等它们结束再来；什么也没有动" >&2; exit 3; }
  fi
}
POOLFLAGS=(--config-dir "$ROOT/pool/config" --read-back "127.0.0.1:$READBACK_PORT" --read-back-name egress-gateway.idp.test
           --tls-cert "$ROOT/pki/publisher.crt" --tls-key "$ROOT/pki/publisher.key" --tls-ca "$ROOT/pki/ca.crt")
readback() { curl -s --noproxy '*' -m 3 -o /dev/null -w '%{http_code}' --cert "$ROOT/pki/publisher.crt" --key "$ROOT/pki/publisher.key" \
             --cacert "$ROOT/pki/ca.crt" --resolve "egress-gateway.idp.test:$READBACK_PORT:127.0.0.1" "https://egress-gateway.idp.test:$READBACK_PORT/api/runtime" || true; }

case "$STEP" in
layout)
  [ "$KIND" = ingress ] && ingress_check
  [ "$KIND" = ingress ] && limits_guard
  install -d -m 0755 "$ROOT" "$ROOT/bin" "$ROOT/deploy" "$C" "$ROOT/pool" "$ROOT/pool/config" "$ROOT/pool/tls" "$ROOT/pki" "$ROOT/control"
  if [ "$KIND" = ingress ]; then
    install -d -m 0700 "$ROOT/pool/history" "$ROOT/control/work" "$ROOT/control/tls" "$ROOT/control/snapshots" "$ROOT/secrets"
  else
    install -d -m 0700 "$ROOT/pool/history" "$ROOT/authz" "$ROOT/authz/credentials" "$ROOT/pdp-tls" "$ROOT/control/work" "$ROOT/control/tls" "$ROOT/control/snapshots" "$ROOT/secrets"
  fi
  install -m 0755 "$HERE"/bin/* "$ROOT/bin/"
  # OTLP 池的令牌：没有才做，已有的不动（换令牌要同时换 logd 那边的文件，见 README）。
  [ -z "$OTLP" ] || { install -d -m 0700 "$ROOT/secrets"; python3 -I "$HERE/install/mkotlp.py" token "$ROOT/secrets/otlp-token"; }
  if [ -n "$FABRIC" ]; then
    # layout 要整份重写 .env：接 gateway-fabric 之前的那份先留一份（只留第一次，之后的 .env 已经带着 FABRIC 的几行），退回时对照用。
    install -d -m 0755 "$F"; install -d -m 0700 "$F/backup"
    [ ! -e "$C/.env" ] || [ -e "$F/backup/env" ] || cp -p "$C/.env" "$F/backup/env"
    # gateway-authz 读的策略目录：只放 policy.json 一个文件（pdp-token 和凭证在 authz/ 里，不能把 authz/ 整个挂进去）。
    [ "$KIND" = ingress ] || install -d -m 0700 "$ROOT/authz/policy"
  fi
  install -m 0644 "$HERE"/compose/*.yml "$HERE"/compose/front.nginx.conf "$C/"
  install -m 0755 "$HERE"/compose/pin-egress.sh "$C/"
  [ "$KIND" = ingress ] || { sed "s|@PDP_UPSTREAM@|$PDP_UPSTREAM|" "$HERE/compose/pdp-mtls.nginx.conf.in" > "$C/pdp-mtls.nginx.conf"; chmod 0644 "$C/pdp-mtls.nginx.conf"; }
  # 入口池只要网关、回读口、发布器三张；出站池做全套。
  if [ "$KIND" = ingress ]; then "$HERE/install/mkpki.sh" "$ROOT/pki" --ingress --limiter; else "$HERE/install/mkpki.sh" "$ROOT/pki"; fi
  for d in "$ROOT/pool/tls" "$ROOT/control/tls"; do
    for f in gateway-readback.crt gateway-readback.key gateway.crt gateway.key ca.crt; do install -m "$( [ "${f##*.}" = key ] && echo 0600 || echo 0644 )" "$ROOT/pki/$f" "$d/$f"; done
  done
  if [ -n "$OPS" ]; then
    # 操作员 CA 的公开证书：只在内容变了才换（单文件挂载钉 inode，没变就不要换）。控制台的客户端私钥与这张 CA 的私钥都不在池里。
    cmp -s "$OPS_CA_FILE" "$ROOT/pki/ops-ca.crt" || { install -m 0644 "$OPS_CA_FILE" "$ROOT/pki/ops-ca.crt.new" && mv -f "$ROOT/pki/ops-ca.crt.new" "$ROOT/pki/ops-ca.crt"; }
    # 池的 CA 以前签过控制台的客户端证书（mkpki.sh --ingress --limiter 的旧做法）：现在由操作员 CA 签，池的 pki 里留着的那张已经没有用，
    # 又会在总览里当作这个池的证书算到期天数，删掉。私钥早已被 ops 搬走，没有私钥的 ops-console.crt 才删。
    [ -e "$ROOT/pki/ops-console.key" ] || rm -f "$ROOT/pki/ops-console.crt"
  fi
  if [ -n "$KOPS" ]; then
    # 看守的操作员口的服务端证书：池自己的 CA 签（控制台按池验），名字固定（每个池一张 CA，名字不会撞）；身份与名字没变就不重签。
    # 看守的 --tls-cert 是发布器的客户端证书，不能当服务端证书用，所以另做一张。私钥 0600，下面的 chown 把它给池的账号。
    "$HERE/install/mkpki.sh" "$ROOT/pki" --server-leaf keeper-ops spiffe://idp.xyz/gateway-control/keeper-ops keeper-ops.idp.test
  fi
  if [ "$KIND" = egress ] && [ -n "$OPS" ]; then
    # 撤销表与封禁表：容器里唯一可写的目录。文件没有就建一份空的（缺了它 gateway-authz 拒绝启动：文件丢了不能等于全部恢复），已有的不动。
    install -d -m 0700 "$ROOT/authz/state"
    if [ ! -e "$ROOT/authz/state/revocations.json" ]; then
      ( umask 077; printf '{"epoch": 0, "revoked_accounts": {}}\n' > "$ROOT/authz/state/revocations.json" ); chmod 0600 "$ROOT/authz/state/revocations.json"
    fi
  fi
  if [ "$KIND" = ingress ]; then
    # 入口池：规格和桥的说明留在池里，front 和桥的配置从这两份生成（同样的输入得到同样的字节）。
    # record_bodies 只由 site.env 的 RECORD_BODIES 定：规格里自己写了不同的值就拒绝，不悄悄选一个。
    python3 -I - "$INGRESS_SPEC" "$ROOT/control/ingress-spec.json" "${RECORD_BODIES:-1}" <<'PY' || exit 2
import json, sys
src, dst, want = sys.argv[1:4]
raw = open(src, 'rb').read()
spec = json.loads(raw)
if 'record_bodies' in spec.get('pool', {}):
    print("site.env：入口规格 %s 里写了 record_bodies，请删掉它，只用 site.env 的 RECORD_BODIES（一个键，控制台与网关才不会不一致）" % src, file=sys.stderr); sys.exit(1)
if want == '0':
    spec['pool']['record_bodies'] = False
    raw = (json.dumps(spec, ensure_ascii=False, indent=2) + '\n').encode()
open(dst, 'wb').write(raw)
PY
    chmod 0644 "$ROOT/control/ingress-spec.json"
    if [ -n "$OTLP" ]; then
      python3 -I "$HERE/install/mkotlp.py" ingress-spec "$ROOT/control/ingress-spec.json" "$ROOT/control/ingress-spec.json" --addr "$OTLP_ADDR" --pool "$LOG_POOL" --token-file "$ROOT/secrets/otlp-token"
    fi
    python3 -I "$HERE/install/mkfront.py" "$ROOT/control/ingress-spec.json" "$C"
    if [ -n "${BRIDGE_SPEC:-}" ]; then
      install -d -m 0700 "$ROOT/bridge-tls"
      install -m 0644 "$BRIDGE_SPEC" "$ROOT/control/bridge.json"
      python3 -I "$HERE/install/mkbridge.py" "$ROOT/control/bridge.json" "$C" "$ROOT/control/ingress-spec.json"
      # 桥的服务端证书：每个后端一个名字；身份和名字都没变就不重签（mkpki.sh）。
      "$HERE/install/mkpki.sh" "$ROOT/pki" --server-leaf backend-bridge spiffe://idp.test/ingress/backend-bridge \
        "$(python3 -I "$HERE/install/ingresscheck.py" --bridge-names "$ROOT/control/bridge.json")"
      install -m 0644 "$ROOT/pki/backend-bridge.crt" "$ROOT/bridge-tls/server.crt"; install -m 0600 "$ROOT/pki/backend-bridge.key" "$ROOT/bridge-tls/server.key"
      install -m 0644 "$ROOT/pki/ca.crt" "$ROOT/bridge-tls/ca.crt"
    fi
    # 限流服务的状态目录：限额文件、封禁文件、改动记录都在这里，容器挂的是这个目录（对它可写，别处仍只读）。
    # 限额文件换入靠改名，限流服务看到 inode 变了就重读。内容没变就不换：换了桶会被重置。guard 已经在上面拦过控制台改过的情形。
    install -d -m 0755 "$ROOT/limiter"
    if ! cmp -s "$LIMITS_FILE" "$ROOT/limiter/limits.json"; then
      new="$(mktemp "$ROOT/limiter/.limits.XXXXXX")"
      cat "$LIMITS_FILE" > "$new"; chmod 0644 "$new"; own "$RUN_USER:" "$new"
      mv -f "$new" "$ROOT/limiter/limits.json"
      echo "layout: 限额文件换入 $ROOT/limiter/limits.json（改名；限流服务在跑的话下一次判定就读它，读不成就沿用上一份，看它的日志）"
    fi
    # 封禁文件：没有封禁是一份写着空列表的文件，不是没有文件（文件丢了不能等于全部解封），限流服务缺了它拒绝启动。只在没有时建，已有的不动。
    if [ ! -e "$ROOT/limiter/blocks.json" ]; then
      ( umask 077; printf '{"entries":[]}\n' > "$ROOT/limiter/blocks.json" ); chmod 0600 "$ROOT/limiter/blocks.json"; own "$RUN_USER:" "$ROOT/limiter/blocks.json"
    fi
    # 接口权限文件（ADR-0045）：同封禁文件，谁也没有限制是一份写着空列表的文件。只在没有时建：里面是控制台设的，换包、重跑 layout 都不动它。
    if [ ! -e "$ROOT/limiter/grants.json" ]; then
      ( umask 077; printf '{"version":"0","entries":[]}\n' > "$ROOT/limiter/grants.json" ); chmod 0600 "$ROOT/limiter/grants.json"; own "$RUN_USER:" "$ROOT/limiter/grants.json"
    fi
  else
    install -m 0644 "$ROOT/pki/pdp.crt" "$ROOT/pdp-tls/server.crt"; install -m 0600 "$ROOT/pki/pdp.key" "$ROOT/pdp-tls/server.key"; install -m 0644 "$ROOT/pki/ca.crt" "$ROOT/pdp-tls/ca.crt"
  fi
  if [ -n "$SF" ]; then
    install -d -m 0755 "$ROOT/signer"
    printf '# 签名器所在的网络命名空间只许向这一个地址发起新连接\nhost: %s\n' "$SF_EGRESS_HOST" > "$ROOT/signer/hosts.yaml"; chmod 0644 "$ROOT/signer/hosts.yaml"
  fi
  [ -s "$ROOT/pool/gateway.env" ] || ( umask 077; echo "SESSION_KEY=$(openssl rand -hex 32)" > "$ROOT/pool/gateway.env" )
  # 网关停下时等在途请求多久（compose.yml）：默认 15 秒够 route_timeout 不超过 9 秒的后端，更长的在这里写大；够用时 .env 与以前一字不差。
  DRAIN=
  [ "$KIND" != ingress ] || DRAIN="$(python3 -I "$HERE/install/ingresscheck.py" --drain "$ROOT/control/ingress-spec.json")"
  ( umask 077; { cat <<ENV
CALLERS_LISTEN=$CALLERS_LISTEN
READBACK_PORT=$READBACK_PORT
READBACK_NAME=egress-gateway.idp.test
POOL_DIR=$ROOT/pool
GATEWAY_USER=$UIDGID
CONTROL_USER=$UIDGID
GATEWAY_ENV_FILE=$ROOT/pool/gateway.env
GATEWAY_CONTROL=$ROOT/bin/gateway-control
PUBLISHER_CERT=$ROOT/pki/publisher.crt
PUBLISHER_KEY=$ROOT/pki/publisher.key
READBACK_CA=$ROOT/pki/ca.crt
KEEPER_METRICS_LISTEN=$KEEPER_METRICS_LISTEN
GATEWAY_IMAGE=$GATEWAY_IMAGE
COMPOSE_PROJECT_NAME=$POOL_NAME
${EGRESS_IMAGE:+EGRESS_IMAGE=$EGRESS_IMAGE}
ENV
    if [ "$KIND" = ingress ]; then cat <<ENV
${BRIDGE_SPEC:+BRIDGE_TLS_DIR=$ROOT/bridge-tls}
${JWKS_URL:+JWKS_URL=$JWKS_URL}
ENV
      cat <<ENV
GATEWAY_LIMITER=$ROOT/bin/gateway-limiter
GATEWAY_LIMITER_USER=$UIDGID
GATEWAY_LIMITER_TLS_CERT=$ROOT/pki/gateway-limiter.crt
GATEWAY_LIMITER_TLS_KEY=$ROOT/pki/gateway-limiter.key
GATEWAY_LIMITER_CLIENT_CA=$ROOT/pki/ca.crt
GATEWAY_LIMITER_GATEWAY_IDENTITY=spiffe://idp.test/egress/agentgateway
GATEWAY_LIMITER_STATE_DIR=$ROOT/limiter
GATEWAY_LIMITER_ADMIN_IDENTITY=spiffe://idp.xyz/ops-console
GATEWAY_LIMITER_ADMIN_PORT=$LIMITER_ADMIN_PORT
ENV
    else cat <<ENV
GATEWAY_AUTHZ=$ROOT/bin/gateway-authz
GATEWAY_AUTHZ_USER=$UIDGID
GATEWAY_AUTHZ_POLICY=$ROOT/authz/policy.json
GATEWAY_AUTHZ_CREDENTIALS_DIR=$ROOT/authz/credentials
GATEWAY_AUTHZ_TLS_CERT=$ROOT/pki/gatekeeper.crt
GATEWAY_AUTHZ_TLS_KEY=$ROOT/pki/gatekeeper.key
GATEWAY_AUTHZ_GATEWAY_CA=$ROOT/pki/ca.crt
GATEWAY_AUTHZ_GATEWAY_IDENTITY=spiffe://idp.test/egress/agentgateway
GATEWAY_AUTHZ_PDP_URL=https://pdp-mtls:8443
GATEWAY_AUTHZ_PDP_NAME=pdp.gatekeeper.idp.test
GATEWAY_AUTHZ_PDP_TOKEN_FILE=$ROOT/authz/pdp-token
GATEWAY_AUTHZ_PDP_CERT=$ROOT/pki/gateway-authz.crt
GATEWAY_AUTHZ_PDP_KEY=$ROOT/pki/gateway-authz.key
GATEWAY_AUTHZ_PDP_CA=$ROOT/pki/ca.crt
PDP_TLS_DIR=$ROOT/pdp-tls
${FABRIC:+GATEWAY_AUTHZ_POLICY_DIR=$ROOT/authz/policy}
${FABRIC:+GATEWAY_AUTHZ_LOOPBACK_PORT=$FABRIC_AUTHZ_PORT}
${FABRIC:+GATEWAY_AUTHZ_PUBLISHER_IDENTITY=spiffe://idp.test/gateway-control/publisher}
${SF:+SIGNER=$ROOT/bin/provider-signer}
${SF:+SIGNER_USER=$UIDGID}
${SF:+SIGNER_TLS_CERT=$ROOT/pki/provider-signer.crt}
${SF:+SIGNER_TLS_KEY=$ROOT/pki/provider-signer.key}
${SF:+SIGNER_CLIENT_CA=$ROOT/pki/ca.crt}
${SF:+SIGNER_GATEWAY_IDENTITY=spiffe://idp.test/egress/agentgateway}
${SF:+SIGNER_CARRIER_URL=$SF_CARRIER_URL}
${SF:+SIGNER_PLAIN_HTTP_HOST=${SF_PLAIN_HTTP_HOST:-}}
${SF:+SIGNER_EGRESS_CONFIG=$ROOT/signer/hosts.yaml}
${SF:+GATEWAY_AUTHZ_SF_PLAIN_HTTP_HOST=${SF_PLAIN_HTTP_HOST:-}}
${JWKS_URL:+JWKS_URL=$JWKS_URL}
ENV
    fi
    # GATEWAY_DRAIN 和日志的两项只在声明了才有，所以不放进上面的 heredoc：那里没写时会留下两个空行，没有开关的池的 .env 就不再一字不差。
    [ -z "$DRAIN" ] || printf 'GATEWAY_DRAIN=%s\n' "$DRAIN"
    [ -z "$LOGGING" ] || printf 'GATEWAY_LOGD_ADDR=%s\nGATEWAY_LOG_POOL=%s\n' "$LOGD_ADDR" "$LOG_POOL"
    # 运维控制台的开关：没写就一项都不加。gateway-authz-ops.yml 把几个叠加文件的 command 并成一条，只在某些池里才有的项靠这几个变量选。
    if [ -n "$OPS" ]; then
      printf 'GATEWAY_OPS_CA=%s\n' "$ROOT/pki/ops-ca.crt"
      if [ "$KIND" = egress ]; then
        printf 'GATEWAY_AUTHZ_OPS_PORT=%s\nGATEWAY_AUTHZ_OPS_STATE_DIR=%s\nGATEWAY_AUTHZ_OPS_IDENTITY=spiffe://idp.xyz/ops-console\n' "$OPS_AUTHZ_PORT" "$ROOT/authz/state"
        [ -z "$FABRIC" ] || printf 'GATEWAY_AUTHZ_POLICY_FILE=/authz/policy/policy.json\n'
        [ -z "$SF" ] || printf 'GATEWAY_AUTHZ_SF_APPS=/authz/credentials/sfintl.apps.json\n'
      fi
    fi; } > "$C/.env" )
  # 属主：跑池的那个账号。CA 私钥只留给 root。
  if [ "$KIND" = ingress ]; then own -R "$RUN_USER:" "$ROOT/pool" "$ROOT/control" "$C" "$ROOT/pki" "$ROOT/bridge-tls" "$ROOT/limiter"
  else own -R "$RUN_USER:" "$ROOT/pool" "$ROOT/authz" "$ROOT/pdp-tls" "$ROOT/control" "$C" "$ROOT/pki"; fi
  [ -n "$SF" ] && own -R "$RUN_USER:" "$ROOT/signer"
  own root:root "$ROOT/pki/ca.key" "$ROOT/secrets"; chmod 600 "$ROOT/pki/ca.key"
  chmod 0755 "$ROOT/pool/config" "$ROOT/pool/tls"
  echo "layout: $ROOT 就绪，池的账号 $RUN_USER ($UIDGID)"
  ;;
config)
  if [ "$KIND" = ingress ]; then NEED=
  elif [ -n "$SF" ]; then SNAPSRC="$HERE/providers/sfintl.agentgateway.yaml"; NEED="policy.json pdp-token credentials/sfintl.apps.json"
  else SNAPSRC="$HERE/providers/agentgateway.yaml"; NEED="policy.json pdp-token credentials/developer-tokens.json"; fi
  for f in $NEED; do [ -s "$ROOT/authz/$f" ] || { echo "config: 缺 $ROOT/authz/$f" >&2; exit 2; }; done
  if [ -n "$SF" ] && [ ! -e "$ROOT/authz/credentials/developer-tokens.json" ]; then
    # gateway-authz 的命令总带 --developer-tokens；池里只有顺丰这一家时 {} 就是合法的空表。
    ( umask 077; echo '{}' > "$ROOT/authz/credentials/developer-tokens.json" ); chmod 0600 "$ROOT/authz/credentials/developer-tokens.json"
    own "$RUN_USER:" "$ROOT/authz/credentials/developer-tokens.json"
  fi
  [ -s "$ROOT/pool/tls/jwks.json" ] || [ -n "${JWKS_URL:-}" ] || { echo "config: 没有 JWKS_URL，也没有 $ROOT/pool/tls/jwks.json" >&2; exit 2; }
  if [ "$KIND" = ingress ]; then
    ingress_check
    [ -s "$ROOT/control/ingress-spec.json" ] || { echo "config: 缺 $ROOT/control/ingress-spec.json，先跑 layout" >&2; exit 2; }
    # 编译在池的账号下做：快照目录只有它进得去。没有 COMPILED 就是没编成（预检、写文件、读写出错都不是）。
    out="$(as_run "$ROOT/bin/gateway-control" compile --spec "$ROOT/control/ingress-spec.json" --output-gateway "$SNAPSHOT" \
           --output-policy "$ROOT/control/snapshots/pool.policy.json")" || { echo "config: compile 失败：$out" >&2; exit 1; }
    case "$out" in *'"outcome":"COMPILED"'*) echo "config: $out";; *) echo "config: compile 没有说 COMPILED：$out" >&2; exit 1;; esac
  elif [ "${RECORD_BODIES:-1}" = 0 ]; then
    # 不记头与正文的出站池：编译器对承运商的规格（record_bodies=false）加上这台机器的签发者和主机名；没有记录字段、没有 req_id、没有回读的 filter、没有 otlp，
    # 与 ADR-0033 之前的手写配置逐项相同。mksnapshot 换的两样（签发者、调用方的主机名）在这里是同一对规格里的值。
    python3 -I "$HERE/install/mkotlp.py" egress-spec "$HERE/providers/$CARRIER.compile-spec.json" "$ROOT/control/egress-spec.json" \
      --issuer "$ISSUER" --caller-host "$CALLER_HOST" --no-record
    out="$(as_run "$ROOT/bin/gateway-control" compile --spec "$ROOT/control/egress-spec.json" --output-gateway "$SNAPSHOT" \
           --output-policy "$ROOT/control/snapshots/pool.policy.json")" || { echo "config: compile 失败：$out" >&2; exit 1; }
    case "$out" in *'"outcome":"COMPILED"'*) echo "config: $out";; *) echo "config: compile 没有说 COMPILED：$out" >&2; exit 1;; esac
  elif [ -n "$OTLP" ]; then
    # OTLP 池的快照：编译器对承运商的规格（与手写文件逐项相同，golden 测试守着）加上这台机器的签发者、主机名和 OTLP 通道。
    python3 -I "$HERE/install/mkotlp.py" egress-spec "$HERE/providers/$CARRIER.compile-spec.json" "$ROOT/control/egress-otlp-spec.json" \
      --issuer "$ISSUER" --caller-host "$CALLER_HOST" --addr "$OTLP_ADDR" --pool "$LOG_POOL" --token-file "$ROOT/secrets/otlp-token"
    out="$(as_run "$ROOT/bin/gateway-control" compile --spec "$ROOT/control/egress-otlp-spec.json" --output-gateway "$SNAPSHOT" \
           --output-policy "$ROOT/control/snapshots/pool.policy.json")" || { echo "config: compile 失败：$out" >&2; exit 1; }
    case "$out" in *'"outcome":"COMPILED"'*) echo "config: $out";; *) echo "config: compile 没有说 COMPILED：$out" >&2; exit 1;; esac
  else
    python3 -I "$HERE/install/mksnapshot.py" "$SNAPSHOT" "$ISSUER" "$CALLER_HOST" "$SNAPSRC"
  fi
  chmod 0644 "$SNAPSHOT"; own "$RUN_USER:" "$SNAPSHOT"
  if [ ! -e "$ROOT/pool/config/config.yaml" ]; then
    # 启动用的第一份：只有回读监听和它的路由（pool.py 的做法）。真正的那份由发布器发布上去。
    python3 -I - "$SNAPSHOT" "$ROOT/pool/config/config.yaml" <<'PY'
import sys, re
text = open(sys.argv[1], encoding='utf-8').read()
# 不依赖 PyYAML：按顶层键切块，gateways 只留 read-back，routes 只留名为 read-back 的那一条。
blocks, key = {}, None
order = []
for line in text.splitlines(keepends=True):
    m = re.match(r'^([A-Za-z][A-Za-z0-9]*):', line)
    if m:
        key = m.group(1); order.append(key); blocks[key] = ''
    if key: blocks[key] += line
gw = blocks['gateways'].splitlines(keepends=True)
keep, on = [gw[0]], False
for line in gw[1:]:
    m = re.match(r'^  ([A-Za-z0-9-]+):', line)
    if m: on = m.group(1) == 'read-back'
    if on: keep.append(line)
blocks['gateways'] = ''.join(keep)
rt = blocks['routes'].splitlines(keepends=True)
items, cur = [], None
for line in rt[1:]:
    if line.startswith('- '):
        cur = [line]; items.append(cur)
    elif cur is not None: cur.append(line)
# 手写的出站快照写 `name: read-back`，编译器写的带引号 `name: 'read-back'`：两种都认。
mine = [''.join(i) for i in items if re.match(r"^- name: (['\"]?)read-back\1\s*$", i[0])]
assert len(mine) == 1, len(mine)
blocks['routes'] = rt[0] + mine[0]
out = ''.join(blocks[k] for k in order)
out = '\n'.join(l for l in out.splitlines() if not l.lstrip().startswith('#')) + '\n'
open(sys.argv[2], 'w', encoding='utf-8').write(out)
PY
    chmod 0644 "$ROOT/pool/config/config.yaml"; own "$RUN_USER:" "$ROOT/pool/config/config.yaml"
    echo "config: 写了第一份 config.yaml（只有回读）"
  fi
  echo "config: 快照在 $SNAPSHOT"
  ;;
start)
  # 顺丰的访问令牌取一次新的，旧的就作废（ADR-0014）；gateway-authz 一起来就取。备机起着它，主机在用的令牌就没了。
  if [ -n "${STANDBY:-}" ] && [ -n "$SF" ]; then
    echo "start: 这台是备机（STANDBY=1），顺丰的池不能起：它一起来就向承运商取新令牌，主机手里的那一枚随即作废。接管时先停主机上的，去掉 STANDBY=1，再 start" >&2; exit 3
  fi
  # 单一写入者：池一旦接上 gateway-fabric（状态文件在），写池的只有它。start 发布的是手写快照，会悄悄换掉 Fabric 发的那一份，
  # 而 gateway-authz 的登记表和 state.json 都不动：网关、登记表、Fabric 记的三处各说各的。要退回走 fabric-rollback；
  # 确实要盖，明说。守卫看的是状态文件而不是 site.env：删掉 FABRIC_LISTEN 绕不过去。
  # 入口池例外：没有登记表要与它同代，front 和桥的配置又只有这一步会换（加一个后端要换它们），所以照做别的，只是不发布。
  HOLD=
  if [ -e "$F/state/state.json" ] && [ "${3:-}" != --force-hand-snapshot ] && [ "$KIND" = ingress ]; then
    HOLD=1
    echo "start: 这个池的路由由 gateway-fabric 发布（$F/state/state.json 在）：这一步起容器、换 front 和桥的配置，不发布。改了规格要再跑 fabric 并重启 gateway-fabric，随 Fabric 的下一次发布生效"
  elif [ -e "$F/state/state.json" ] && [ "${3:-}" != --force-hand-snapshot ]; then
    echo "start: 这个池已经接上 gateway-fabric（$F/state/state.json 在），start 会用手写快照盖掉 Fabric 发布的配置，拒绝。" >&2
    echo "       要退回手写快照：install.sh $SITE fabric-rollback；明知要盖、之后自己对账：install.sh $SITE start --force-hand-snapshot" >&2
    exit 3
  fi
  [ ! -e "$F/state/state.json" ] || echo "start: --force-hand-snapshot：手写快照会盖掉 Fabric 发的配置，登记表（authz/policy/policy.json）和状态文件不动，三处从此不一致；由 Fabric 重发一条意图，或 fabric-rollback 收拾" >&2
  [ -z "$FABRIC" ] || [ "$KIND" = ingress ] || [ -s "$ROOT/authz/policy/policy.json" ] || { echo "start: 缺 $ROOT/authz/policy/policy.json，先跑 fabric（gateway-authz 的叠加文件挂的是这个目录）" >&2; exit 2; }
  # 限流服务启动要读的三个文件都由 layout 建。换了包没有先 layout，新的程序找不到新的那一个（ADR-0045 的 grants.json），起不来，入口就停了：在动容器之前拦住。
  if [ "$KIND" = ingress ]; then
    for f in limits.json blocks.json grants.json; do
      [ -s "$ROOT/limiter/$f" ] || { echo "start: 缺 $ROOT/limiter/$f，限流服务会起不来：先用这个包跑 layout；什么也没有动" >&2; exit 2; }
    done
  fi
  compose config -q
  # 切到 OTLP 通道（ADR-0033 工作包 4）：缺省（OTLP_STDOUT=syslog）这里什么容器都不重建，只是下面的热发布。选了 local 或 none，网关容器的日志驱动要从 syslog 换掉。驱动是容器的创建参数，换驱动就是重建容器，而重建出来的
  # 容器起来时放的是「最后一次确认的配置」。所以次序要保证没有一刻是「驱动已经是 local、在跑的配置里却还没有 otlp」：那一刻没有任何请求记录
  # （2026-12-10 宿主机上入口池就是这样丢了三分半钟的记录）。办法：在跑的网关里没有 otlp 而这个池要 otlp 时，先不重建网关容器（--no-recreate），
  # 先发布带 otlp 的配置（网关热换，记录经 OTLP 来，标准输出的副本被 logd 按标记丢掉），发布成功了才在最后的 compose up -d 里重建网关换驱动；
  # 发布失败 set -e 在这里就停，容器没动。反方向（去掉 OTLP）相反：先重建（驱动回 syslog），再发布。
  GW_UP=agentgateway
  if [ -n "$OTLP" ] && [ -n "$(compose ps -q --status running agentgateway)" ] && ! grep -Eq '^ +otlp:' "$ROOT/pool/config/config.yaml" 2>/dev/null; then
    [ -z "$HOLD" ] || { echo "start: 在跑的网关配置里还没有 otlp，而这个池由 gateway-fabric 发布：先跑 fabric、重启 gateway-fabric、让 Fabric 重发一条意图，再来 start；什么也没有动" >&2; exit 3; }
    echo "start: 在跑的网关配置里还没有 otlp：先发布，再重建网关容器换日志驱动（次序保证没有一刻既没有 otlp 又没有 syslog）"
    compose up -d --no-recreate agentgateway
    GW_UP=
  fi
  if [ "$KIND" = ingress ]; then compose up -d $GW_UP ${JWKS_URL:+jwks} ${BRIDGE_SPEC:+backend-bridge} gateway-limiter
  else compose up -d $GW_UP gateway-authz pdp-mtls ${JWKS_URL:+jwks} ${SF:+signer}; fi
  # 操作员 CA 换了（单文件挂载钉 inode）才重建；没变什么也不碰。第一次开启时容器刚按新模型建好，里面的文件与磁盘上的一样。
  if [ -n "$OPS" ]; then
    if [ "$KIND" = ingress ]; then conf_sync gateway-limiter "$ROOT/pki/ops-ca.crt=/limiter/ops-ca.crt"
    else conf_sync gateway-authz "$ROOT/pki/ops-ca.crt=/authz/ops-ca.crt"; fi
  fi
  # 桥要在网关拿到引它的路由之前换到新配置（新后端的 server 和证书上的名字）；也要在下面的 egress forget 之前：
  # 重建后桥可能换了地址，forget 就是为此而跑。证书同在检查之列：nginx 只在启动时读它，换了名字的证书不重建就不生效。
  [ "$KIND" = ingress ] && [ -n "${BRIDGE_SPEC:-}" ] && conf_sync backend-bridge \
    "$C/backend-bridge.nginx.conf=/etc/backend-bridge/nginx.conf" "$ROOT/bridge-tls/server.crt=/bridge-tls/server.crt" "$ROOT/bridge-tls/server.key=/bridge-tls/server.key"
  if [ "$KIND" = ingress ]; then
    # 限额文件读不成，限流服务拒绝启动（安装脚本不另写一份解析）：在发布之前让它露出来，不要等到每个请求都 503。
    sleep 3
    [ "$(compose ps -a --format '{{.State}}' gateway-limiter)" = running ] || {
      echo "start: gateway-limiter 没有在跑（限额文件读不成？）" >&2; compose logs --tail 20 gateway-limiter >&2; exit 1; }
  fi
  # gateway-authz（或签名器、桥、限流服务）的容器重建过，地址就可能变了：丢掉钉住的地址，按现在的解析重新钉（README「出口的规则」）。
  compose run --rm --no-deps egress forget
  for i in $(seq 1 60); do [ "$(readback)" = 200 ] && break; sleep 1; done
  [ "$(readback)" = 200 ] || { echo "start: 回读口没有应答" >&2; compose ps -a; exit 1; }
  if [ -n "${JWKS_URL:-}" ]; then for i in $(seq 1 30); do [ -s "$ROOT/pool/tls/jwks.json" ] && break; sleep 1; done; [ -s "$ROOT/pool/tls/jwks.json" ] || { echo "start: jwks.json 没有出现" >&2; compose logs --tail 20 jwks; exit 1; }; fi
  install -m 0644 "$ROOT/pool/tls/jwks.json" "$ROOT/control/tls/jwks.json" 2>/dev/null || as_run cp "$ROOT/pool/tls/jwks.json" "$ROOT/control/tls/jwks.json"
  own "$RUN_USER:" "$ROOT/control/tls/jwks.json"
  [ -n "$HOLD" ] || publish_snapshot "${NOTE:-install}"
  # 先发布后换驱动（上面的 GW_UP 为空）：旧容器的出口规则要等 egress-watch 看到配置里的 otlp 地址才放行（每 2 秒一轮），网关导出的批次每秒一发；
  # 等到规则放行、再多等 3 秒让队列里的记录发出去，才重建容器，不然旧容器收到终止信号时队列里最后那一秒的记录就没了。
  if [ -z "$GW_UP" ] && [ "${OTLP_STDOUT:-syslog}" != syslog ]; then
    for i in $(seq 1 30); do compose logs --no-log-prefix egress-watch 2>/dev/null | grep -q "pinned $OTLP_ADDR" && break; sleep 1; done
    sleep 3
  fi
  # front 在发布之后才换：新前缀先有网关的路由再放进来（没有路由的前缀网关答 404，先换也只是这一差别）。front 在网关的
  # 网络命名空间里，重建不换地址，不涉及出口规则。出站池的 front.nginx.conf 同理：layout 的 install 每次都换 inode。
  # 报错脚本（ADR-0038）只有规格写了 pool.caller_errors 的入口池才有；脚本变了也要重建，nginx 只在启动时读它。
  ERRORS_JS=; [ "$KIND" = ingress ] && [ -f "$C/ingress-errors.js" ] && ERRORS_JS="$C/ingress-errors.js=/etc/front/errors.js"
  conf_sync front "$C/$([ "$KIND" = ingress ] && echo ingress-front.nginx.conf || echo front.nginx.conf)=/etc/front/nginx.conf" ${ERRORS_JS:+"$ERRORS_JS"}
  compose up -d
  compose ps -a --format 'table {{.Service}}\t{{.State}}\t{{.ExitCode}}\t{{.Ports}}'
  ;;
fabric)
  [ -n "$FABRIC" ] || { echo "fabric：site.env 没写 FABRIC_LISTEN" >&2; exit 2; }
  for f in "$ROOT/bin/gateway-fabric" "$ROOT/bin/gateway-control"; do [ -x "$f" ] || { echo "fabric: 缺 $f（装机包太旧？重新 layout）" >&2; exit 2; }; done
  for f in "$([ "$KIND" = ingress ] && echo "$ROOT/control/ingress-spec.json" || echo "$ROOT/authz/policy.json")" "$SNAPSHOT" "$ROOT/pki/ca.crt" "$ROOT/pki/ca.key" "$ROOT/pki/publisher.crt"; do [ -s "$f" ] || { echo "fabric: 缺 $f" >&2; exit 2; }; done
  # 出站池的目录是装机包里承运商的规格；入口池的就是 layout 写好的那份入口规格（config 编快照用的同一份）。
  if [ "$KIND" = ingress ]; then SPEC="$ROOT/control/ingress-spec.json"; else SPEC="$HERE/providers/$CARRIER.compile-spec.json"; fi
  LOCKSRC="$HERE/providers/agentgateway.lock.json"
  for f in "$SPEC" "$LOCKSRC" "$HERE/install/mkfabric.py"; do [ -s "$f" ] || { echo "fabric: 装机包里缺 $f" >&2; exit 2; }; done
  [ -s "$FABRIC_CLIENT_CSR" ] || { echo "fabric: 缺 $FABRIC_CLIENT_CSR（Fabric 用 deployments/compose/gateway-csr.sh 做的证书请求，先从 Fabric 那边拿来）" >&2; exit 2; }
  [ "$KIND" = ingress ] || grep -q '^GATEWAY_AUTHZ_POLICY_DIR=' "$C/.env" || { echo "fabric: $C/.env 里没有 GATEWAY_AUTHZ_POLICY_DIR，先跑 layout（site.env 加了 FABRIC_* 之后 layout 才会写它）" >&2; exit 2; }
  [ "$KIND" = ingress ] || python3 -I -c 'import yaml' 2>/dev/null || { echo "fabric: 核对两份配置要 PyYAML（Ubuntu：apt install python3-yaml）；证明不了相同就不往下切" >&2; exit 2; }
  install -d -m 0755 "$F" "$F/tls" "$F/units"; install -d -m 0700 "$F/backup"
  # 退回要用的三份，只在第一次留：之后重跑看到的 .env 已经是新的，authz/policy.json 一直是手写的原件。
  [ "$KIND" = ingress ] || [ -e "$F/backup/policy.json" ] || cp -p "$ROOT/authz/policy.json" "$F/backup/policy.json"
  [ -e "$F/backup/pool.yaml" ] || cp -p "$SNAPSHOT" "$F/backup/pool.yaml"
  [ -e "$F/backup/env" ] || cp -p "$C/.env" "$F/backup/env"
  # 1. agentgateway 二进制：从池在用的那个镜像里取（lock 里的路径），SHA-256 对 lock 才收。包里不带它：那是一百多兆，
  #    而镜像就在这台机器上，取出来的与池里跑的是同一个文件。容器只建不起，名字带池名。
  want="$(python3 -I -c 'import json,sys; print(list(json.load(open(sys.argv[1]))["sha256"].values())[0])' "$LOCKSRC")"
  inimg="$(python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["image"]["binary"])' "$LOCKSRC")"
  install -m 0644 "$LOCKSRC" "$F/agentgateway.lock.json"
  if [ "$(sha256sum "$F/agentgateway" 2>/dev/null | cut -d' ' -f1)" != "$want" ]; then
    cname="${POOL_NAME}-agentgateway-extract"; tmpd="$(mktemp -d "$F/.extract.XXXXXX")"; own "$RUN_USER:" "$tmpd"
    as_run docker rm -f "$cname" >/dev/null 2>&1 || true
    as_run docker create --name "$cname" "$GATEWAY_IMAGE" >/dev/null
    as_run docker cp "$cname:$inimg" "$tmpd/agentgateway" || { as_run docker rm -f "$cname" >/dev/null; rm -rf "$tmpd"; echo "fabric: 取不出 $inimg" >&2; exit 1; }
    as_run docker rm -f "$cname" >/dev/null
    got="$(sha256sum "$tmpd/agentgateway" | cut -d' ' -f1)"
    [ "$got" = "$want" ] || { rm -rf "$tmpd"; echo "fabric: 镜像里的 agentgateway SHA-256 是 $got，lock 里是 $want，不收" >&2; exit 1; }
    install -m 0755 "$tmpd/agentgateway" "$F/agentgateway"; rm -rf "$tmpd"
    echo "fabric: agentgateway 取自 $GATEWAY_IMAGE，SHA-256 $got"
  fi
  # 2. pool-base 和绑定；3. 先编再比，不同就停在这里：到这一步池里什么都没有动。
  install -d -m 0700 "$F/check"; own "$RUN_USER:" "$F/check"
  if [ "$KIND" = ingress ]; then
  # 底稿就是那份入口规格。同一个编译器编同一份规格，编出来的要与 config 写的快照一个字节不差；不同就是规格改了还没跑 config。
  # 规格里可能有 OTLP 的令牌，只给池的账号读。
  install -m 0600 "$SPEC" "$F/pool-base.json"; own "$RUN_USER:" "$F/pool-base.json"
  python3 -I "$HERE/install/mkfabric.py" ingress "$F/pool-base.json" $([ ! -s "$F/state/state.json" ] || echo --state "$F/state/state.json")
  # 贴进 Fabric 登记目标的那一段：只有交给 Fabric 的后端，没有密钥和应用的地址。
  python3 -I "$HERE/install/mkfabric.py" ingress-target --spec "$F/pool-base.json" --out "$F/ingress-target.json"
  chmod 0644 "$F/ingress-target.json"
  out="$(as_run "$ROOT/bin/gateway-control" compile --spec "$F/pool-base.json" --output-gateway "$F/check/gateway.yaml" --output-policy "$F/check/policy.json")" || { echo "fabric: 规格编不出来：$out" >&2; exit 1; }
  cmp -s "$F/check/gateway.yaml" "$SNAPSHOT" || { echo "fabric: $SPEC 编出来的与 $SNAPSHOT 不同：先跑 config；什么也没有动" >&2; exit 1; }
  else
  python3 -I "$HERE/install/mkfabric.py" base --spec "$SPEC" --policy "$ROOT/authz/policy.json" --issuer "$ISSUER" --caller-host "$CALLER_HOST" ${RECORD_BODIES_OFF:+--no-record-bodies} ${OTLP:+--bodies-otlp-host "$OTLP_ADDR" --bodies-otlp-path "/otlp/$LOG_POOL/$(tr -d '\n' < "$ROOT/secrets/otlp-token")"} --out "$F/pool-base.json"
  python3 -I "$HERE/install/mkfabric.py" bindings --spec "$SPEC" --workload-id spiffe://idp.test/egress/agentgateway ${SF:+--signer-ref "$FABRIC_SIGNER_REF"} --out "$F/bindings.json"
  chmod 0644 "$F/pool-base.json" "$F/bindings.json"
  out="$(as_run "$ROOT/bin/gateway-control" compile --spec "$F/pool-base.json" --output-gateway "$F/check/gateway.yaml" --output-policy "$F/check/policy.json" \
         --agentgateway "$F/agentgateway" --lock-file "$F/agentgateway.lock.json")" || { echo "fabric: 目录编不出来：$out" >&2; exit 1; }
  case "$out" in *'"native_validated":true'*) ;; *) echo "fabric: 编出来了但原生校验没过：$out" >&2; exit 1;; esac
  python3 -I "$HERE/install/mkfabric.py" check --snapshot "$SNAPSHOT" --policy "$ROOT/authz/policy.json" \
    --compiled-gateway "$F/check/gateway.yaml" --compiled-policy "$F/check/policy.json"
  fi
  # 4. 证书：Fabric 客户端 CA 与客户端证书在池的目录之外、几个池共用（已有就沿用）；本池的服务端证书用本池的 CA 签。
  "$HERE/install/mkpki.sh" "$FABRIC_CLIENT_DIR" --fabric-client "$FABRIC_IDENTITY" "$FABRIC_CLIENT_CSR"
  "$HERE/install/mkpki.sh" "$ROOT/pki" --server-leaf gateway-fabric spiffe://idp.xyz/gateway-fabric "$FABRIC_SERVER_NAME"
  install -m 0644 "$ROOT/pki/gateway-fabric.crt" "$F/tls/server.crt"; install -m 0600 "$ROOT/pki/gateway-fabric.key" "$F/tls/server.key"
  install -m 0644 "$FABRIC_CLIENT_DIR/ca.crt" "$F/tls/client-ca.crt"
  install -m 0644 "$ROOT/pki/ca.crt" "$F/tls/endpoint-ca.crt"   # Fabric 那边验服务端用：这个池的 CA
  # 5. 状态目录（0700，池的账号）；登记表的目录里放一份当前的登记表（已经有就是 gateway-fabric 写过的，不覆盖）。
  install -d -m 0700 "$F/state"
  P=; [ "$KIND" = ingress ] || P="$ROOT/authz/policy"
  [ -z "$P" ] || [ -e "$P/policy.json" ] || { new="$(mktemp "$P/.policy.XXXXXX")"; cat "$ROOT/authz/policy.json" > "$new"; chmod 0644 "$new"; own "$RUN_USER:" "$new"; mv -f "$new" "$P/policy.json"; }
  own -R "$RUN_USER:" "$F" ${P:+"$P"}
  # 6. 单元：gateway-fabric 的，加上池的开机单元与看守按带叠加文件的这一组重做（看守的 --compose-file 少了叠加文件，
  #    它起回来的 gateway-authz 就是没有策略目录的那个）。只生成，不装进 /etc/systemd/system。
  python3 -I "$HERE/install/mkfabric.py" unit --pool-name "$POOL_NAME" --root "$ROOT" --user "$RUN_USER" --group "$(id -gn "$RUN_USER")" \
    --listen "$FABRIC_LISTEN" ${FABRIC_TARGET_ID:+--target-id "$FABRIC_TARGET_ID"} --identity "$FABRIC_IDENTITY" ${FABRIC_AUTHZ_PORT:+--authz-port "$FABRIC_AUTHZ_PORT"} \
    --readback-port "$READBACK_PORT" --staging-image "$GATEWAY_IMAGE" --staging-port "$STAGING_PORT" \
    ${FOPS:+--ops-listen "127.0.0.1:$FABRIC_OPS_PORT" --ops-client-ca "$ROOT/pki/ops-ca.crt" --ops-identity spiffe://idp.xyz/ops-console} > "$F/units/$POOL_NAME-fabric.service"
  set -- $FILES; shift
  python3 -I "$HERE/install/mkunits.py" "$HERE/compose" "$F/units" --pool-name "$POOL_NAME" --root "$ROOT" "$@" "${TEND[@]}" ${KOPS_ARGS[@]+"${KOPS_ARGS[@]}"} >/dev/null
  chmod 0644 "$F/units"/*.service
  if [ "$KIND" = ingress ]; then cat <<MSG
fabric: 准备好了，池里还什么都没有动。往下：
  1. 把 $F/units/$POOL_NAME-fabric.service 装进 /etc/systemd/system/；看守的单元与在用的不同时（开着 KEEPER_OPS_ROLLBACK 的池）停看守、一起换；
     daemon-reload，enable --now $POOL_NAME-fabric.service。已经接上过的池（改了规格再来）：systemctl restart $POOL_NAME-fabric.service
  2. 交给 Fabric 团队：地址 $FABRIC_LISTEN、server_name $FABRIC_SERVER_NAME、端点 CA $F/tls/endpoint-ca.crt、客户端证书 $FABRIC_CLIENT_DIR/fabric-client.crt
  3. 把 $F/ingress-target.json 的内容贴进 Fabric 登记这个入口目标（交出的后端、开放的路径和方法、现在手写的路由；没有密钥和应用的地址）
  池里的路由在 Fabric 第一次发布之前不变；一个后端第一次发布时换掉它的全部手写路由，要关掉的手写接口得逐个认下；别的后端照旧。
MSG
  else cat <<MSG
fabric: 准备好了，池里还什么都没有动。往下：
  1. 停看守：systemctl stop $POOL_NAME-keep.service
  2. install.sh $SITE start        （gateway-authz 重建一次，挂上策略目录和回环口；发布的是手写快照，此时它与登记表一致）
  3. 把 $F/units/ 里的三个单元换进 /etc/systemd/system/（$POOL_NAME-fabric.service 是新的，另两个是带叠加文件的版本），daemon-reload，
     enable --now $POOL_NAME-fabric.service，再起看守
  4. 交给 Fabric 团队：地址 $FABRIC_LISTEN、server_name $FABRIC_SERVER_NAME、端点 CA $F/tls/endpoint-ca.crt（Fabric 存为 secrets/gateway/<gateway_key>-ca.pem）、
     客户端证书 $FABRIC_CLIENT_DIR/fabric-client.crt（按请求签的，私钥一直在 Fabric 那边；Fabric 存为 secrets/gateway/client.pem）、target_id $FABRIC_TARGET_ID、$F/pool-base.json 里的目录
MSG
  fi
  ;;
fabric-rollback)
  [ -n "$FABRIC" ] || { echo "fabric-rollback：site.env 没写 FABRIC_LISTEN" >&2; exit 2; }
  [ -d "$F/state" ] || { echo "fabric-rollback: $F/state 不在，这个池没有接过 gateway-fabric" >&2; exit 2; }
  # 1. gateway-fabric 必须已经停了：它的锁只在一次操作里持有，看锁看不出它还活着，所以看单元和进程。
  if systemctl is-active --quiet "$POOL_NAME-fabric.service" 2>/dev/null || pgrep -f -- "gateway-fabric .*--state-dir $F/state" >/dev/null; then
    echo "fabric-rollback: gateway-fabric 还在跑：先在 Fabric 一侧停掉这个目标（不然它重试），再 systemctl stop $POOL_NAME-fabric.service" >&2; exit 3
  fi
  if [ -s "$F/state/state.json" ]; then
    n="$(python3 -I "$HERE/install/mkfabric.py" open "$F/state/state.json")"
    [ "$n" = 0 ] || [ "${3:-}" = --accept-open ] || { echo "fabric-rollback: 状态文件里还有 $n 条没有结局的记录；等它们结束，或明知如此加 --accept-open" >&2; exit 3; }
  fi
  # 2. 先恢复登记表（超集先行，与 Fabric 的次序一样）：写临时文件再改名，gateway-authz 看策略目录里的 inode。入口池没有这一步。
  if [ "$KIND" != ingress ]; then
  [ -s "$F/backup/policy.json" ] || { echo "fabric-rollback: 缺 $F/backup/policy.json" >&2; exit 2; }
  P="$ROOT/authz/policy"; want="$(python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["version"])' "$F/backup/policy.json")"
  new="$(mktemp "$P/.policy.XXXXXX")"; cat "$F/backup/policy.json" > "$new"; chmod 0644 "$new"; own "$RUN_USER:" "$new"; mv -f "$new" "$P/policy.json"
  got=
  for i in $(seq 1 50); do
    got="$(curl -s --noproxy '*' -m 2 --cert "$ROOT/pki/publisher.crt" --key "$ROOT/pki/publisher.key" --cacert "$ROOT/pki/ca.crt" \
           --resolve "gatekeeper.idp.test:$FABRIC_AUTHZ_PORT:127.0.0.1" "https://gatekeeper.idp.test:$FABRIC_AUTHZ_PORT/v1/egress/policy-version" \
           | python3 -I -c 'import json,sys; print(json.load(sys.stdin).get("policy_version",""))' 2>/dev/null || true)"
    [ "$got" = "$want" ] && break; sleep 0.2
  done
  [ "$got" = "$want" ] || { echo "fabric-rollback: gateway-authz 报的登记表版本是「$got」，不是备份的 $want；池没有动配置，查 gateway-authz 的日志" >&2; exit 1; }
  echo "fabric-rollback: 登记表已换回，gateway-authz 报 $want"
  fi
  # 3. 再发布手写快照（与 start 同一条命令）；看守随后跟着新的已确认记录走，网关不重启。
  [ "$(readback)" = 200 ] || { echo "fabric-rollback: 回读口没有应答，先把池起来" >&2; exit 1; }
  publish_snapshot rollback-from-fabric
  # 4. 收拾：状态文件挪开不删（Fabric 若再接，目标要重设到新状态的代次，Fabric ADR-0009 的「从备份恢复」）；暂存容器；留着的东西见 README。
  if [ -e "$F/state/state.json" ]; then mv "$F/state/state.json" "$F/state/state.json.rolled-back-$(date -u +%Y%m%dT%H%M%SZ)"; fi
  as_run docker rm -f "${POOL_NAME}-scratch" >/dev/null 2>&1 || true
  if [ "$KIND" = ingress ]; then cat <<MSG
fabric-rollback: 完成。池在手写快照上（入口规格里手写的路由；Fabric 接手之后发布的那些不在里面），状态文件已挪开（$F/state/state.json.rolled-back-*）。还要你做：
  - systemctl disable --now $POOL_NAME-fabric.service（已经停了；不要再 enable）
  - Fabric 一侧：目标保持停用；以后重接，要先把目标的已知代次重设成 0
MSG
  else cat <<MSG
fabric-rollback: 完成。池在手写快照上，登记表是备份的那一份，状态文件已挪开（$F/state/state.json.rolled-back-*）。还要你做：
  - systemctl disable --now $POOL_NAME-fabric.service（已经停了；不要再 enable）
  - 叠加文件、策略目录、回环口留着：现在登记表读的是 $P/policy.json，不是 authz/policy.json，手改登记表改它（写临时文件再 mv）
  - Fabric 一侧：目标保持停用；以后重接，要先把目标的已知代次重设成新状态的代次
MSG
  fi
  ;;
gateway-recreate)
  # 只重建网关的容器，换成 site.env 现在的日志驱动与批次环境变量（OTLP 的第二阶段，OTLP_STDOUT=local 或 none；或者从它退回 syslog）。
  # 给 start 拒绝的池用（接了 gateway-fabric 的池：start 会拿手写快照盖掉 Fabric 发的配置），任何池都可以用：它不发布、不碰别的容器。
  # 次序的依据同 start：驱动是容器的创建参数，换驱动就是重建；而重建之后这个池的请求记录只经在跑的配置里的 otlp: 到 logd，
  # 所以在跑的配置里没有 otlp: 就拒绝（退出码 3，什么也不动）。看守要先停（它的 --compose-file 列表是旧的，容器一停它会按旧的起回来），
  # 做完用 units（接 Fabric 的池用 fabric）换单元再起看守：README 里有次序。
  compose config -q
  if [ -n "$OTLP" ] && [ "${OTLP_STDOUT:-syslog}" != syslog ] && ! grep -Eq '^ +otlp:' "$ROOT/pool/config/config.yaml" 2>/dev/null; then
    echo "gateway-recreate: 在跑的网关配置里没有 otlp:（$ROOT/pool/config/config.yaml）。网关容器换成 ${OTLP_STDOUT} 驱动之后，这个池的请求记录只经 otlp: 到 logd，现在换就是没有任何记录。" >&2
    echo "                  先让池的配置带上 otlp:（接 Fabric 的池：Fabric 发布一次；别的池：install.sh $SITE start），再来；什么也没有动。" >&2
    exit 3
  fi
  [ -n "$(compose ps -q --status running agentgateway)" ] || { echo "gateway-recreate: 网关容器没有在跑：用看守起它，或者对手写发布的池跑 start" >&2; exit 1; }
  # 与 start 同样：旧容器的出口规则要放行 OTLP 地址、导出队列要排空，才重建（不然最后一秒的记录没了）。
  if [ -n "$OTLP" ] && [ "${OTLP_STDOUT:-syslog}" != syslog ]; then
    for i in $(seq 1 30); do compose logs --no-log-prefix egress-watch 2>/dev/null | grep -q "pinned $OTLP_ADDR" && break; sleep 1; done
    sleep 3
  fi
  compose up -d agentgateway
  for i in $(seq 1 60); do [ "$(readback)" = 200 ] && break; sleep 1; done
  [ "$(readback)" = 200 ] || { echo "gateway-recreate: 回读口没有应答" >&2; compose ps -a >&2; exit 1; }
  compose ps -a --format 'table {{.Service}}\t{{.State}}\t{{.ExitCode}}\t{{.Ports}}'
  echo "gateway-recreate: 网关容器的日志驱动现在是 $(docker inspect -f '{{.HostConfig.LogConfig.Type}}' "$(compose ps -q agentgateway)")"
  ;;
certs)
  printf '%-22s %6s  %s\n' 证书 剩几天 到期
  for f in "$ROOT"/pki/*.crt ${FABRIC:+"$FABRIC_CLIENT_DIR/fabric-client.crt" "$FABRIC_CLIENT_DIR/ca.crt"}; do
    [ -s "$f" ] || continue
    end="$(openssl x509 -in "$f" -noout -enddate | cut -d= -f2)"
    case "$f" in "$ROOT"/*) n="$(basename "$f")";; *) n="Fabric 的 $(basename "$f")";; esac
    printf '%-22s %6s  %s\n' "$n" "$(( ($(date -d "$end" +%s) - $(date +%s)) / 86400 ))" "$(date -d "$end" '+%F %T')"
  done
  ;;
certs-renew)
  within="${3:-30}"
  [[ "$within" =~ ^[0-9]{1,4}$ ]] || { echo "用法：install.sh <site.env> certs-renew [天数]" >&2; exit 2; }
  certs_guard
  new="$(mktemp -d "$ROOT/.pki-new.XXXXXX")"; trap 'rm -rf "$new"' EXIT
  "$HERE/install/mkpki.sh" "$ROOT/pki" --renew "$within" "$new"
  names="$(cd "$new" && ls ./*.crt 2>/dev/null | sed 's|^\./||; s|\.crt$||')" || true
  if [ -n "$names" ]; then
    old="$ROOT/pki-before-$(date -u +%Y%m%dT%H%M%SZ)"; install -d -m 0700 "$old"
    for n in $names; do cp -p "$ROOT/pki/$n.crt" "$ROOT/pki/$n.key" "$old/"; done
    certs_install "$new" $names
    echo "certs: 换入了 $(echo $names)；旧的在 $old"
  else echo "certs: 没有不到 $within 天到期的叶子证书"; fi
  certs_apply; certs_verify
  echo "certs: 完成。起看守：systemctl start $POOL_NAME-keep.service${FABRIC:+；gateway-fabric 不用重启，它下一次握手就读新的}"
  ;;
certs-restore)
  [ -d "${3:-}" ] || { echo "用法：install.sh <site.env> certs-restore <目录>（certs-renew 说的那个 pki-before-…）" >&2; exit 2; }
  names="$(cd "$3" && ls ./*.crt | sed 's|^\./||; s|\.crt$||')"
  certs_guard
  certs_install "$3" $names
  certs_apply; certs_verify
  echo "certs: 换回了 $(echo $names)。起看守：systemctl start $POOL_NAME-keep.service"
  ;;
limits-export)
  [ "$KIND" = ingress ] || { echo "limits-export：只给入口池（限流服务只在入口池里）" >&2; exit 2; }
  [ -s "$ROOT/limiter/limits.json" ] || { echo "limits-export：$ROOT/limiter/limits.json 不存在，先 layout" >&2; exit 2; }
  "$HERE/bin/gateway-limiter" check --limits "$ROOT/limiter/limits.json" >&2 || { echo "limits-export：生效的文件没有通过 gateway-limiter check，不导出" >&2; exit 1; }
  if cmp -s "$ROOT/limiter/limits.json" "$LIMITS_FILE"; then echo "limits-export: $LIMITS_FILE 已经与生效的限额文件相同"; exit 0; fi
  # 写到 LIMITS_FILE 旁边的临时文件再改名：输入文件不会有写到一半的样子；权限与属主照原来的 LIMITS_FILE。
  new="$(mktemp "$(dirname "$LIMITS_FILE")/.limits-export.XXXXXX")"
  cat "$ROOT/limiter/limits.json" > "$new"
  if [ -e "$LIMITS_FILE" ]; then chmod --reference="$LIMITS_FILE" "$new"; chown --reference="$LIMITS_FILE" "$new" 2>/dev/null || true; else chmod 0644 "$new"; fi
  mv -f "$new" "$LIMITS_FILE"
  echo "limits-export: 生效的限额文件（version $(live_limits_version)）写回了 $LIMITS_FILE；layout 之后不再拒绝"
  ;;
units)
  out="${3:?用法：install.sh <site.env> units <输出目录>}"
  set -- $FILES; shift
  python3 -I "$HERE/install/mkunits.py" "$HERE/compose" "$out" --pool-name "$POOL_NAME" --root "$ROOT" "$@" "${TEND[@]}" ${KOPS_ARGS[@]+"${KOPS_ARGS[@]}"}
  chmod 0644 "$out/$POOL_NAME.service" "$out/$POOL_NAME-keep.service"
  echo "units: 生成在 $out，不会自己装进 /etc/systemd/system；换单元之前先停看守（README「四、systemd 单元」）"
  ;;
standby-export)
  [ -z "${STANDBY:-}" ] || { echo "standby-export: site.env 写着 STANDBY=1：这台是备机，它的状态是收来的，不往外给" >&2; exit 3; }
  python3 -I "$HERE/install/standby.py" export "${STANDBY_ARGS[@]}"
  ;;
standby-import)
  standby_import "${@:3}"
  ;;
standby-pull)
  [ -n "${STANDBY_PULL:-}" ] || { echo "standby-pull: site.env 没写 STANDBY_PULL（和 STANDBY=1）" >&2; exit 2; }
  got="$(mktemp)"; trap 'rm -f "$got"' EXIT   # 0600：里面有调用方的编号
  bash -c "$STANDBY_PULL" > "$got" </dev/null || { echo "standby-pull: STANDBY_PULL 那条命令没成（主机不在，或者它那边拒绝了）；这台什么也没改" >&2; exit 1; }
  standby_import < "$got"
  ;;
standby-units)
  out="$(readlink -m "${3:?用法：install.sh <site.env> standby-units <输出目录>}")"
  [ -n "${STANDBY_PULL:-}" ] || { echo "standby-units: site.env 没写 STANDBY_PULL（和 STANDBY=1）" >&2; exit 2; }
  python3 -I "$HERE/install/standby.py" units --pool-name "$POOL_NAME" --install "$HERE/install/install.sh" --site "$SITE" --out "$out"
  echo "standby-units: 生成在 $out，不会自己装进 /etc/systemd/system"
  ;;
status)
  compose ps -a --format 'table {{.Service}}\t{{.State}}\t{{.ExitCode}}\t{{.Ports}}'
  echo "read-back: $(readback)"
  [ -z "${STANDBY:-}" ] || python3 -I "$HERE/install/standby.py" status --root "$ROOT"
  [ -z "$FABRIC" ] || echo "fabric: $([ -e "$F/state/state.json" ] && echo "已接上（状态文件在），代次 $(python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1])).get("generation"))' "$F/state/state.json")" || echo "已声明，状态文件还没有")"
  ;;
app)
  [ "$KIND" = ingress ] || { echo "app：只给入口池（KIND=ingress）" >&2; exit 2; }
  # site.env 在这里读过、核过了，app.py 只要这几个值；密钥和令牌的内容不经这里。
  APP_ROOT="$ROOT" APP_POOL_NAME="$POOL_NAME" APP_INGRESS_SPEC="$INGRESS_SPEC" APP_BRIDGE_SPEC="${BRIDGE_SPEC:-}" APP_LIMITS_FILE="$LIMITS_FILE" \
  APP_FABRIC_LISTEN="${FABRIC_LISTEN:-}" APP_KEEPER_METRICS="${KEEPER_METRICS_LISTEN:-}" APP_RECORD_BODIES="${RECORD_BODIES:-1}" \
  APP_OTLP_ADDR="${OTLP_ADDR:-}" APP_LOG_POOL="${LOG_POOL:-}" \
  exec python3 -I "$HERE/install/app.py" "$SITE" "${@:3}"
  ;;
*) echo "未知步骤 $STEP" >&2; exit 2;;
esac
