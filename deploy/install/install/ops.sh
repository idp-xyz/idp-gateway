#!/usr/bin/env bash
# 运维控制台（ADR-0031 工作包 7）在一台机器上的安装：整机一份，不属于任何池。由 install.sh 在第二个参数是 ops 或 ops-status 时转来：
#
#   install.sh <ops.env> ops          账号、目录、二进制和页面、运维控制台客户端 CA 与控制台的客户端证书、池清单、名单（没有才建）、登录代理的 compose 和密钥、
#                                     四个 systemd 单元，开了可选的功能时更多（只生成在 $OPS_ROOT/units/，不装进 /etc/systemd/system）。可重复跑
#   install.sh <ops.env> ops-status   各单元、两个监听口、登录代理容器的状态
#
# 输入是 ops.env（ops.env.example），其中 POOL_SITE_ENVS 列出本机各池的 site.env：池清单从它们生成（看守的指标地址、限流服务的管理口、
# 日志里的池名）。它不改任何池：池里加日志的开关是各池 site.env 的 LOGD_ADDR（install.sh 的开头），加上要重建那个池的容器，另走一遍。
#
# 池清单里每个池的 keeper_ops（看守的操作员口）、fabric_status（Fabric 的状态口）取自各池 site.env 的 KEEPER_OPS_PORT、FABRIC_OPS_PORT 与
# FABRIC_SERVER_NAME（ADR-0032）；写了才有，不写与以前一字不差。这两个口由各池自己的 layout、units、fabric 做出来，这一步不碰池。
#
# 要 root 才建账号、改属主；不是 root 时跳过这两样（开发机上演练用，权限的检查另做）。账号一律不在 docker 组：控制台被攻破不该等于 root。
#
# 池的目录不放宽：控制台的账号只读每个池 $ROOT/pki/ 里的 *.crt（那个目录是 0755、证书 0644，layout 就是这样做的；私钥 0600 属池的账号，读不到），
# 所以证书的到期天数总是现在的，不用拷。
#
# 控制台只有一张客户端证书，由整机一份的「运维控制台客户端 CA」（$OPS_ROOT/ca/，CA 私钥 0600 只有 root 读）签，身份 spiffe://idp.xyz/ops-console，
# 一年；每个池的限流服务管理口和 gateway-authz 操作员口都信这张 CA（各池 site.env 的 OPS_CA_FILE 指向 $OPS_ROOT/ca/ca.crt），各池再用控制台的身份核对一层。
# 证书与私钥在 $OPS_ROOT/console/client.{crt,key}（0700 目录，私钥 0600 属控制台的账号）；私钥做出来之后马上搬到那里，CA 的目录里不留它。
# 每个池的服务端证书仍由池自己的 CA 签，池清单里每个池写自己 CA 的公开部分（pki/ca.crt），控制台按池验。
# 可以管多个入口池。
set -euo pipefail
OPSENV="$(readlink -f "$1")"; STEP="$2"; . "$OPSENV"
HERE="$(cd "$(dirname "$(readlink -f "$0")")/.." && pwd)"     # 安装包的根

need() { for v; do [ -n "${!v:-}" ] || { echo "ops.env：$v 必填" >&2; exit 2; }; done; }
need OPS_ROOT CONSOLE_USER LOGD_USER PUBLIC_ORIGIN ISSUER JWKS_URL AUDIENCE OIDC_CLIENT_ID OIDC_CLIENT_SECRET_FILE \
     CONSOLE_LISTEN LOGIN_LISTEN LOGD_LISTEN LOG_RETENTION_DAYS LOG_MAX_SIZE LOGIN_IMAGE POOL_SITE_ENVS
[[ "$OPS_ROOT" == /* ]] || { echo "ops.env：OPS_ROOT 要写绝对路径" >&2; exit 2; }
[[ "$PUBLIC_ORIGIN" =~ ^https://[a-z0-9.-]+(:[0-9]{1,5})?$ ]] || { echo "ops.env：PUBLIC_ORIGIN 写成 https://名字（带不带端口都行，没有路径、没有结尾的斜杠）" >&2; exit 2; }
for v in CONSOLE_LISTEN LOGIN_LISTEN LOGD_LISTEN; do
  [[ "${!v}" =~ ^127\.[0-9]+\.[0-9]+\.[0-9]+:[0-9]{2,5}$ ]] || { echo "ops.env：$v 写成 127.x.x.x:端口（回环；写成 IP，不写主机名）" >&2; exit 2; }
done
# 可空：OTLP 接收口（ADR-0033 工作包 4）。写了 gateway-logd 的单元多 --otlp-listen 与 --otlp-tokens-file（$OPS_ROOT/otlp/tokens，0400、属 logd 的账号，ops 从各池的 \$ROOT/secrets/otlp-token 做出来）。
# 地址是池的网络够得着的本机私有地址（docker0 的 172.17.0.1:4318 一类，不是回环：网关的容器够不着宿主机的回环）；池的 site.env 的 OTLP_ADDR 要与它相同。
OTLP_LISTEN="${OTLP_LISTEN:-}"
# 可空：调用方名单（ADR-0032 决策 7）。写了才给控制台加 --callers-file；不写，页面是「没有配置」。写了而文件还不在，页面是「读不到」，所以先导出再写这一项。
CALLERS_FILE="${CALLERS_FILE:-}"
[ -z "$CALLERS_FILE" ] || [ "$(dirname "$CALLERS_FILE")" = "${OPS_ROOT%/}/etc" ] || { echo "ops.env：CALLERS_FILE 写 \$OPS_ROOT/etc/ 里的一个文件（例如 $OPS_ROOT/etc/callers.json）：那个目录只有 root 写、控制台组读" >&2; exit 2; }
# 可空：每天导出一次调用方名单的定时器（所有者 2026-12-16 同意的常设安排：每天只读一次生产 Gatekeeper 的管理接口）。三项一起写才生成两个单元
# （idp-gateway-ops-callers-export.service 与 .timer，只生成在 $OPS_ROOT/units/，不装、不启用），还要有 CALLERS_FILE；都不写，输出与没有这个功能时一字不差。
# CALLERS_EXPORT_TENANTS 用分号隔开几个租户：ID=名字:internal|external;ID=名字:external（名字里可以有空格、冒号和非 ASCII 字符，不能有分号）。
CALLERS_EXPORT_ADMIN_URL="${CALLERS_EXPORT_ADMIN_URL:-}"; CALLERS_EXPORT_KEY_FILE="${CALLERS_EXPORT_KEY_FILE:-}"; CALLERS_EXPORT_TENANTS="${CALLERS_EXPORT_TENANTS:-}"
CALLERS_EXPORT_ONCALENDAR="${CALLERS_EXPORT_ONCALENDAR:-}"
CALLERS_EXPORT=
if [ -n "$CALLERS_EXPORT_ADMIN_URL$CALLERS_EXPORT_KEY_FILE$CALLERS_EXPORT_TENANTS$CALLERS_EXPORT_ONCALENDAR" ]; then
  for v in CALLERS_EXPORT_ADMIN_URL CALLERS_EXPORT_KEY_FILE CALLERS_EXPORT_TENANTS CALLERS_FILE; do
    [ -n "${!v}" ] || { echo "ops.env：写了调用方名单的定时导出，$v 也要写（CALLERS_EXPORT_ADMIN_URL、CALLERS_EXPORT_KEY_FILE、CALLERS_EXPORT_TENANTS、CALLERS_FILE 一起写）" >&2; exit 2; }
  done
  CALLERS_EXPORT=1
fi
# 可空：告警发到企业微信的群（ADR-0037）。写了 ALERT_WEBHOOK_FILE 才有：多一个账号、两个目录、一个二进制和一个单元（idp-gateway-ops-alert.service），控制台的单元多一项
# --attention-file；不写，输出与没有这个功能时一字不差。那个文件里只有一行，是群机器人的收信地址；它就是密钥：0600，放在仓库之外，不进命令行、不打印。
ALERT_WEBHOOK_FILE="${ALERT_WEBHOOK_FILE:-}"; ALERT_USER="${ALERT_USER:-}"; ALERT_DAILY_AT="${ALERT_DAILY_AT:-}"; ALERT_REPEAT="${ALERT_REPEAT:-}"
ALERT=
if [ -n "$ALERT_WEBHOOK_FILE$ALERT_USER$ALERT_DAILY_AT$ALERT_REPEAT" ]; then
  [[ "$ALERT_WEBHOOK_FILE" == /* ]] || { echo "ops.env：写了 ALERT_ 开头的项，ALERT_WEBHOOK_FILE 也要写，写绝对路径（一个 0600 的文件，里面一行是企业微信群机器人的收信地址；地址本身不要写在 ops.env 里）" >&2; exit 2; }
  ALERT_USER="${ALERT_USER:-idp-ops-alert}"
  [[ "$ALERT_USER" =~ ^[a-z_][a-z0-9_-]{0,31}$ ]] || { echo "ops.env：账号名 $ALERT_USER 不合格" >&2; exit 2; }
  for u in "$CONSOLE_USER" "$LOGD_USER" "${JWKS_USER:-idp-ops-jwks}"; do
    [ "$ALERT_USER" != "$u" ] || { echo "ops.env：ALERT_USER 要是单独的账号，不能是 $u：它是这一套里唯一往公网发东西的" >&2; exit 2; }
  done
  [ -z "$ALERT_DAILY_AT" ] || [[ "$ALERT_DAILY_AT" =~ ^([01][0-9]|2[0-3]):[0-5][0-9]$ ]] || { echo "ops.env：ALERT_DAILY_AT 写成 09:00 这样（本机时间）" >&2; exit 2; }
  if [ -n "$ALERT_REPEAT" ] && [ "$ALERT_REPEAT" != 0 ]; then
    m=0
    [[ "$ALERT_REPEAT" =~ ^([1-9][0-9]{0,2})([mh])$ ]] && { m="${BASH_REMATCH[1]}"; [ "${BASH_REMATCH[2]}" = m ] || m=$((m * 60)); }
    { [ "$m" -ge 10 ] && [ "$m" -le 10080 ]; } || { echo "ops.env：ALERT_REPEAT 写成 4h、30m 这样，10 分钟到 168 小时；0 是不再说" >&2; exit 2; }
  fi
  ALERT=1
fi
# 可空：页面上给人用的四个地址（ADR-0044）：Fabric、客户文档页、对外的地址、客户取令牌的地址。写了哪个，页面上就有哪个链接、接入客户时就不用填哪个。
FABRIC_URL="${FABRIC_URL:-}"; DOCS_URL="${DOCS_URL:-}"; API_BASE="${API_BASE:-}"; TOKEN_URL="${TOKEN_URL:-}"
for v in FABRIC_URL DOCS_URL API_BASE TOKEN_URL; do
  [ -z "${!v}" ] || [[ "${!v}" =~ ^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?(/[A-Za-z0-9._~/-]*)?$ ]] || { echo "ops.env：$v 写成 https://主机/路径，不带 ? 和 #" >&2; exit 2; }
done
# 可空：客户文档页的自动更新（ADR-0044）。写了 DOCS_POOL 才有：多一个账号、三个目录、一个脚本和两个单元（idp-gateway-ops-docs.service、.timer），控制台的单元多三项。
DOCS_POOL="${DOCS_POOL:-}"; DOCS_DIR="${DOCS_DIR:-}"; DOCS_OPENAPI="${DOCS_OPENAPI:-}"; DOCS_USER="${DOCS_USER:-}"
if [ -n "$DOCS_POOL$DOCS_DIR$DOCS_OPENAPI$DOCS_USER" ]; then
  for v in DOCS_POOL DOCS_DIR API_BASE TOKEN_URL; do [ -n "${!v}" ] || { echo "ops.env：文档页的自动更新，$v 也要写（DOCS_POOL、DOCS_DIR、API_BASE、TOKEN_URL 一起写）" >&2; exit 2; }; done
  [[ "$DOCS_DIR" =~ ^(/[A-Za-z0-9._-]+){2,}$ ]] && [[ "$DOCS_DIR/" != *"/../"* ]] || { echo "ops.env：DOCS_DIR 写网页所在的目录，绝对路径" >&2; exit 2; }
  case "$DOCS_DIR/" in "$(dirname "${OPS_ROOT%/}")"/*) echo "ops.env：DOCS_DIR 不能在 $(dirname "${OPS_ROOT%/}") 里：nginx 要给人看它，那里面有各池的私钥" >&2; exit 2;; esac
  DOCS_USER="${DOCS_USER:-idp-ops-docs}"
  [[ "$DOCS_USER" =~ ^[a-z_][a-z0-9_-]{0,31}$ ]] || { echo "ops.env：账号名 $DOCS_USER 不合格" >&2; exit 2; }
  for u in "$CONSOLE_USER" "$LOGD_USER" "${JWKS_USER:-idp-ops-jwks}" ${ALERT:+"$ALERT_USER"}; do
    [ "$DOCS_USER" != "$u" ] || { echo "ops.env：DOCS_USER 要是单独的账号，不能是 $u：它写的东西公网上看得见" >&2; exit 2; }
  done
fi
# 可空：在页面上建客户账号（ADR-0044）。写了 ONBOARD_AUDIENCES 才有。它让控制台的操作员不登录服务器就能在 Gatekeeper 里建账号，开不开由所有者定。
# 管理地址和密钥文件不写就用 CALLERS_EXPORT_ 的那两项。
ONBOARD_AUDIENCES="${ONBOARD_AUDIENCES:-}"; ONBOARD_TENANTS="${ONBOARD_TENANTS:-}"; ONBOARD_NEW_TENANTS="${ONBOARD_NEW_TENANTS:-}"
ONBOARD_ADMIN_URL="${ONBOARD_ADMIN_URL:-}"; ONBOARD_KEY_FILE="${ONBOARD_KEY_FILE:-}"
if [ -n "$ONBOARD_AUDIENCES" ]; then
  ONBOARD_ADMIN_URL="${ONBOARD_ADMIN_URL:-$CALLERS_EXPORT_ADMIN_URL}"; ONBOARD_KEY_FILE="${ONBOARD_KEY_FILE:-$CALLERS_EXPORT_KEY_FILE}"
  for v in ONBOARD_ADMIN_URL ONBOARD_KEY_FILE TOKEN_URL; do [ -n "${!v}" ] || { echo "ops.env：在页面上建客户账号，$v 也要写" >&2; exit 2; }; done
  [ "${ONBOARD_NEW_TENANTS:-0}" = 0 ] || [ "$ONBOARD_NEW_TENANTS" = 1 ] || { echo "ops.env：ONBOARD_NEW_TENANTS 只能写 0 或 1" >&2; exit 2; }
  [ "$ONBOARD_NEW_TENANTS" = 1 ] || ONBOARD_NEW_TENANTS=
  [ -n "$ONBOARD_TENANTS$ONBOARD_NEW_TENANTS" ] || { echo "ops.env：ONBOARD_TENANTS（ID=名字;ID=名字）和 ONBOARD_NEW_TENANTS=1 至少写一样" >&2; exit 2; }
elif [ -n "$ONBOARD_TENANTS$ONBOARD_NEW_TENANTS$ONBOARD_ADMIN_URL$ONBOARD_KEY_FILE" ]; then
  echo "ops.env：写了 ONBOARD_ 开头的项，ONBOARD_AUDIENCES 也要写（客户能登记的受众，空格隔开）" >&2; exit 2
fi
[[ "$LOG_RETENTION_DAYS" =~ ^[0-9]{1,3}$ ]] || { echo "ops.env：LOG_RETENTION_DAYS 写天数" >&2; exit 2; }
# 可空：头与正文文件自己的保留天数（ADR-0033），不能比 LOG_RETENTION_DAYS 长；不写就与请求日志一样。
LOG_BODIES_RETENTION_DAYS="${LOG_BODIES_RETENTION_DAYS:-}"
[ -z "$LOG_BODIES_RETENTION_DAYS" ] || { [[ "$LOG_BODIES_RETENTION_DAYS" =~ ^[0-9]{1,3}$ ]] && [ "$LOG_BODIES_RETENTION_DAYS" -le "$LOG_RETENTION_DAYS" ]; } || { echo "ops.env：LOG_BODIES_RETENTION_DAYS 写天数，不能比 LOG_RETENTION_DAYS（$LOG_RETENTION_DAYS）长" >&2; exit 2; }
[[ "$LOG_MAX_SIZE" =~ ^[0-9]+(GiB|MiB|KiB|B)$ ]] || { echo "ops.env：LOG_MAX_SIZE 写成 5GiB、800MiB 这样" >&2; exit 2; }
[[ "$LOGIN_IMAGE" == *@sha256:* ]] || { echo "ops.env：LOGIN_IMAGE 要按摘要锁定（名字:标签@sha256:…）" >&2; exit 2; }
for u in "$CONSOLE_USER" "$LOGD_USER"; do
  [[ "$u" =~ ^[a-z_][a-z0-9_-]{0,31}$ ]] || { echo "ops.env：账号名 $u 不合格" >&2; exit 2; }
done
[ "$CONSOLE_USER" != "$LOGD_USER" ] || { echo "ops.env：控制台与 gateway-logd 要是两个账号（logd 收的是别的进程发来的数据报）" >&2; exit 2; }
IS_ROOT=; [ "$(id -u)" = 0 ] && IS_ROOT=1
own() { [ -z "$IS_ROOT" ] || chown "$@"; }
R="$OPS_ROOT"
# JWKS 由专用账号写在 $R/jwks/ 里（0755 目录、0644 文件）：控制台只读，写它的不是控制台的账号。
JWKS_USER="${JWKS_USER:-idp-ops-jwks}"
JWKS_FILE="${JWKS_FILE:-$R/jwks/jwks.json}"

# 每个池读出需要的几项。在子 shell 里读：site.env 是 shell 文件，不能让一个池的值漏到下一个。
OTLPPOOLS=(); POOLSPECS=(); POOLROOTS=(); LOGPOOLS=(); NEGRESS_OPS=0; NEGRESS_PLAIN=0; OPSPORTS=()
read_pools() {
  local f name kind root keeper admin logd opsca opsport kport fport fname rbodies otlp tests spec b
  for f in $POOL_SITE_ENVS; do
    [ -s "$f" ] || { echo "POOL_SITE_ENVS：$f 不存在或是空的" >&2; exit 2; }
    IFS='|' read -r name kind root keeper admin logd opsca opsport kport fport fname rbodies otlp tests < <( . "$f"
      n="${LOG_POOL:-${POOL_NAME#idp-gateway-pool-}}"
      echo "$n|${KIND:-egress}|$ROOT|${KEEPER_METRICS_LISTEN:-}|${LIMITER_ADMIN_PORT:-}|${LOGD_ADDR:-}|${OPS_CA_FILE:-}|${OPS_AUTHZ_PORT:-}|${KEEPER_OPS_PORT:-}|${FABRIC_OPS_PORT:-}|${FABRIC_SERVER_NAME:-}|${RECORD_BODIES:-1}|${OTLP_ADDR:-}|${TEST_BACKENDS:-}" )
    [ -n "$root" ] && [ -n "$name" ] || { echo "POOL_SITE_ENVS：$f 读不出 ROOT 和 POOL_NAME" >&2; exit 2; }
    if [ -n "$logd" ] && [ "$logd" != "$LOGD_LISTEN" ]; then
      echo "ops.env：$f 的 LOGD_ADDR 是 $logd，与这里的 LOGD_LISTEN（$LOGD_LISTEN）不同：池的日志会发到没有人听的地址" >&2; exit 2
    fi
    if [ -n "$otlp" ]; then
      [ "$otlp" = "$OTLP_LISTEN" ] || { echo "ops.env：$f 的 OTLP_ADDR 是 $otlp，与这里的 OTLP_LISTEN（${OTLP_LISTEN:-没写}）不同：池的网关会往没有人听的地址送头与正文" >&2; exit 2; }
      OTLPPOOLS+=("$name=$root/secrets/otlp-token")
    fi
    # 池的 site.env 里的 OPS_CA_FILE 要就是这台机器的操作员 CA：写了别的文件，池信的就不是签控制台证书的那一张。
    if [ -n "$opsca" ] && [ -s "$R/ca/ca.crt" ] && ! cmp -s "$opsca" "$R/ca/ca.crt"; then
      echo "POOL_SITE_ENVS：$f 的 OPS_CA_FILE（$opsca）与 $R/ca/ca.crt 不是同一张证书" >&2; exit 2
    fi
    local port=
    if [ "$kind" = ingress ]; then
      [ -n "$admin" ] || { echo "POOL_SITE_ENVS：$f 是入口池，没有 LIMITER_ADMIN_PORT" >&2; exit 2; }
      # 入口池的管理口要认操作员 CA，控制台的证书才进得去；还认池的 CA 的池（site.env 没有 OPS_CA_FILE）控制台管不了，不悄悄跳过。
      [ -n "$opsca" ] || { echo "POOL_SITE_ENVS：$f 是入口池，没有 OPS_CA_FILE：它的限流服务管理口还认池的 CA，控制台的证书进不去。site.env 加 OPS_CA_FILE=$R/ca/ca.crt，对这个池跑 layout 和 start（README「运维控制台」的升级一节）" >&2; exit 2; }
      port="$admin"
    elif [ -n "$opsport" ]; then
      [ -n "$opsca" ] || { echo "POOL_SITE_ENVS：$f 写了 OPS_AUTHZ_PORT 没写 OPS_CA_FILE" >&2; exit 2; }
      port="$opsport"; NEGRESS_OPS=$((NEGRESS_OPS+1))
    else
      NEGRESS_PLAIN=$((NEGRESS_PLAIN+1))
    fi
    # 看守的操作员口与 Fabric 的状态口（ADR-0032）：池的 site.env 写了才进池清单；它们的服务端证书和单元由池自己的 layout、units、fabric 做，
    # 这里只核对写法和端口不重。
    for v in kport fport; do
      [ -z "${!v}" ] || [ -n "$opsca" ] || { echo "POOL_SITE_ENVS：$f 写了 KEEPER_OPS_PORT 或 FABRIC_OPS_PORT，没写 OPS_CA_FILE" >&2; exit 2; }
      [ -z "${!v}" ] || [[ "${!v}" =~ ^[0-9]{4,5}$ ]] || { echo "POOL_SITE_ENVS：$f 的 KEEPER_OPS_PORT、FABRIC_OPS_PORT 写成端口" >&2; exit 2; }
    done
    [ -z "$fport" ] || [ -n "$fname" ] || { echo "POOL_SITE_ENVS：$f 写了 FABRIC_OPS_PORT，没有 FABRIC_SERVER_NAME" >&2; exit 2; }
    for v in kport fport port; do
      [ -n "${!v}" ] || continue
      case " ${OPSPORTS[*]-} " in *" ${!v} "*) echo "POOL_SITE_ENVS：端口 ${!v}（$f）与别的池或本池的操作员口、限流服务管理口、gateway-authz 操作员口重复" >&2; exit 2;; esac
      OPSPORTS+=("${!v}")
    done
    # RECORD_BODIES：这个池记不记头与正文（ADR-0033）。install.sh 对同一个键做同样的检查，并把它写进池的规格，所以池的网关和控制台说的是一回事。
    [ "$rbodies" = 0 ] || [ "$rbodies" = 1 ] || { echo "POOL_SITE_ENVS：$f 的 RECORD_BODIES 只能写 0 或 1" >&2; exit 2; }
    # TEST_BACKENDS：只用来测试的后端，控制台在它们的名字旁边写「测试用」。写错名字不会有任何标记，看不出来，所以对着池在用的规格核对。
    if [ -n "$tests" ]; then
      [ "$kind" = ingress ] || { echo "POOL_SITE_ENVS：$f 是出站池，不写 TEST_BACKENDS：出站池后面是承运商" >&2; exit 2; }
      spec="$root/control/ingress-spec.json"
      [ -s "$spec" ] || { echo "POOL_SITE_ENVS：$f 写了 TEST_BACKENDS，没有 $spec：先对这个池跑 layout" >&2; exit 2; }
      for b in $tests; do
        python3 -I -c 'import json,sys; sys.exit(sys.argv[2] not in [b["key"] for b in json.load(open(sys.argv[1], encoding="utf-8"))["backends"]])' "$spec" "$b" \
          || { echo "POOL_SITE_ENVS：$f 的 TEST_BACKENDS 写了 $b，$spec 里没有这个后端" >&2; exit 2; }
      done
    fi
    POOLSPECS+=(--pool "$name|$kind|$root|$keeper|$port|$kport|$fport|$fname|${rbodies#1}|$tests")
    POOLROOTS+=("$name=$root"); LOGPOOLS+=("$name")
  done
  local uniq; uniq="$(printf '%s\n' "${LOGPOOLS[@]}" | sort -u | wc -l)"
  [ "$uniq" = "${#LOGPOOLS[@]}" ] || { echo "POOL_SITE_ENVS：池在日志与控制台里的名字有重复（LOG_POOL）" >&2; exit 2; }
}

case "$STEP" in
ops)
  read_pools
  for b in ops/bin/gateway-console ops/bin/gateway-logd bin/gateway-control; do
    [ -x "$HERE/$b" ] || { echo "装机包里没有 $b（包太旧？）" >&2; exit 2; }
  done
  [ -s "$HERE/ops/ui/index.html" ] || { echo "装机包里没有 ops/ui（页面）" >&2; exit 2; }
  [ -s "$OIDC_CLIENT_SECRET_FILE" ] || { echo "ops.env：OIDC_CLIENT_SECRET_FILE $OIDC_CLIENT_SECRET_FILE 不存在或是空的（Gatekeeper 登记这个客户端时给的密钥，0600，放在仓库之外）" >&2; exit 2; }
  [ -z "$IS_ROOT" ] || [ "$(stat -c %a "$OIDC_CLIENT_SECRET_FILE")" = 600 ] || { echo "ops.env：$OIDC_CLIENT_SECRET_FILE 要是 0600" >&2; exit 2; }

  if [ -n "$ALERT" ]; then
    [ -x "$HERE/ops/bin/gateway-alert" ] || { echo "装机包里没有 ops/bin/gateway-alert（包太旧？）" >&2; exit 2; }
    [ -s "$ALERT_WEBHOOK_FILE" ] || { echo "ops.env：ALERT_WEBHOOK_FILE $ALERT_WEBHOOK_FILE 不存在或是空的（企业微信群里加一个机器人，把它的地址写进这个文件，0600；README「告警发到企业微信」）" >&2; exit 2; }
    [ -z "$IS_ROOT" ] || [ "$(stat -c %a "$ALERT_WEBHOOK_FILE")" = 600 ] || { echo "ops.env：$ALERT_WEBHOOK_FILE 要是 0600：里面的地址就是密钥" >&2; exit 2; }
    # 只核对写法，不打印内容。http://127.… 只给演练用的替身。
    [[ "$(cat "$ALERT_WEBHOOK_FILE")" =~ ^(https://qyapi\.weixin\.qq\.com|http://127\.[0-9.]+:[0-9]+)/cgi-bin/webhook/send\?key=[A-Za-z0-9_-]+$ ]] \
      || { echo "ops.env：$ALERT_WEBHOOK_FILE 里要恰好一行，写成 https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=…" >&2; exit 2; }
  fi

  # 账号：系统账号，没有家目录、没有登录壳，不加进任何组。已有的不动。
  if [ -n "$IS_ROOT" ]; then
    for u in "$CONSOLE_USER" "$LOGD_USER" "$JWKS_USER" ${ALERT:+"$ALERT_USER"} ${DOCS_POOL:+"$DOCS_USER"}; do
      id "$u" >/dev/null 2>&1 || { useradd --system --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin "$u"; echo "ops: 建了账号 $u"; }
      if id -nG "$u" | tr ' ' '\n' | grep -qx docker; then echo "ops: $u 在 docker 组里，拒绝：它等于 root" >&2; exit 2; fi
    done
  fi
  CONSOLE_GROUP="$(id -gn "$CONSOLE_USER")"; LOGD_GROUP="$(id -gn "$LOGD_USER")"

  # 目录。logs：属 logd、属组是控制台的组、setgid：logd 建的池目录和天文件继承这个组，天文件 0640（logd 的 --file-mode），控制台读得到，别人读不到。
  install -d -m 0755 "$R" "$R/bin" "$R/units"
  install -d -m 0750 "$R/etc"; own "root:$CONSOLE_GROUP" "$R/etc"
  install -d -m 0700 "$R/console"; own "$CONSOLE_USER:$CONSOLE_GROUP" "$R/console"
  install -d -m 0700 "$R/login"
  install -d -m 2750 "$R/logs"; own "$LOGD_USER:$CONSOLE_GROUP" "$R/logs"; chmod 2750 "$R/logs"
  install -d -m 0755 "$(dirname "$JWKS_FILE")"; own "$JWKS_USER:$JWKS_USER" "$(dirname "$JWKS_FILE")"

  # 告警：attention 由控制台写、告警的账号组读（setgid，新文件继承它的组）；alert 只有告警的账号进得去，收信地址在里面放一份，0400。
  # 源文件（ALERT_WEBHOOK_FILE）只有 root 读；换了机器人，改源文件再跑一遍 ops，不用重启。
  ALERT_ARGS=()
  if [ -n "$ALERT" ]; then
    ALERT_GROUP="$(id -gn "$ALERT_USER")"
    install -d -m 2750 "$R/attention"; own "$CONSOLE_USER:$ALERT_GROUP" "$R/attention"; chmod 2750 "$R/attention"
    install -d -m 0700 "$R/alert"; own "$ALERT_USER:$ALERT_GROUP" "$R/alert"
    # 先在 root 的目录里做好再改名进去：alert/ 属那个对着公网的账号，root 直接往里写，会跟着它放的符号链接写到、改属主改到别处。
    rm -f "$R/.alert-webhook.new"
    ( umask 077; cat "$ALERT_WEBHOOK_FILE" > "$R/.alert-webhook.new" ); chmod 0400 "$R/.alert-webhook.new"; own "$ALERT_USER:$ALERT_GROUP" "$R/.alert-webhook.new"
    mv -fT "$R/.alert-webhook.new" "$R/alert/webhook"
    install -m 0755 "$HERE/ops/bin/gateway-alert" "$R/bin/"
    ALERT_ARGS=(--alert-user "$ALERT_USER" --alert-group "$ALERT_GROUP" ${ALERT_DAILY_AT:+--alert-daily-at "$ALERT_DAILY_AT"} ${ALERT_REPEAT:+--alert-repeat "$ALERT_REPEAT"})
  fi

  # 文档页的自动更新：source 由控制台写、文档的账号组读；status 反过来。网页那个目录归文档的账号：它换文件是先写临时文件再改名。
  SITE_ARGS=(${FABRIC_URL:+--fabric-url "$FABRIC_URL"} ${DOCS_URL:+--docs-url "$DOCS_URL"} ${API_BASE:+--api-base "$API_BASE"} ${TOKEN_URL:+--token-url "$TOKEN_URL"})
  if [ -n "$DOCS_POOL" ]; then
    case " ${LOGPOOLS[*]} " in *" $DOCS_POOL "*) ;; *) echo "ops.env：DOCS_POOL $DOCS_POOL 不是这台机器上的池（${LOGPOOLS[*]}）" >&2; exit 2;; esac
    [ ! -L "$DOCS_DIR" ] || { echo "ops.env：DOCS_DIR $DOCS_DIR 是符号链接，写真的目录" >&2; exit 2; }
    DOCS_GROUP="$(id -gn "$DOCS_USER")"
    install -d -m 0755 "$R/docs"
    install -d -m 2750 "$R/docs/source"; own "$CONSOLE_USER:$DOCS_GROUP" "$R/docs/source"; chmod 2750 "$R/docs/source"
    install -d -m 2750 "$R/docs/status"; own "$DOCS_USER:$CONSOLE_GROUP" "$R/docs/status"; chmod 2750 "$R/docs/status"
    install -d -m 0755 "$DOCS_DIR"; own "$DOCS_USER:$DOCS_GROUP" "$DOCS_DIR"
    install -m 0755 "$HERE/install/docs_site.py" "$R/bin/"
    SITE_ARGS+=(--docs-pool "$DOCS_POOL" --docs-user "$DOCS_USER" --docs-group "$DOCS_GROUP" --docs-dir "$DOCS_DIR")
    for one in $DOCS_OPENAPI; do SITE_ARGS+=(--docs-openapi "$one"); done
  fi
  # 在页面上建客户账号：四个脚本和一个只有 root 进得去的目录（记着自己建过哪几个公司）。密钥文件不拷，也不在这里读。
  if [ -n "$ONBOARD_AUDIENCES" ]; then
    install -d -m 0700 "$R/onboard"; own root:root "$R/onboard"
    install -m 0755 "$HERE/install/onboard_helper.py" "$HERE/install/callers_export.py" "$HERE/gk/onboard_client.py" "$R/bin/"
    SITE_ARGS+=(--onboard-admin-url "$ONBOARD_ADMIN_URL" --onboard-key-file "$ONBOARD_KEY_FILE" ${ONBOARD_TENANTS:+--onboard-tenants "$ONBOARD_TENANTS"} ${ONBOARD_NEW_TENANTS:+--onboard-new-tenants})
    for one in $ONBOARD_AUDIENCES; do SITE_ARGS+=(--onboard-audience "$one"); done
    if [ -e "$ONBOARD_KEY_FILE" ]; then
      read -r kuid kmode < <(stat -c '%u %a' "$ONBOARD_KEY_FILE")
      [ "$kuid" = 0 ] && [ $(( 8#$kmode & 8#400 )) != 0 ] || SITE_ARGS+=(--onboard-key-owner "uid $kuid, mode $kmode")
    else
      echo "ops: $ONBOARD_KEY_FILE 在这台机器上还没有：文件放好之后再跑一遍 ops" >&2
    fi
  fi

  # 二进制和页面。页面整个换：旧的带哈希的资源文件不留。
  install -m 0755 "$HERE/ops/bin/gateway-console" "$HERE/ops/bin/gateway-logd" "$R/bin/"
  install -m 0755 "$HERE/bin/gateway-control" "$R/bin/gateway-control"
  # 名单的定时导出要的两个脚本：放在 $R/bin/（root 的），单元不指向安装包的目录（包可以删）。
  if [ -n "$CALLERS_EXPORT" ]; then
    install -m 0755 "$HERE/install/callers_export.py" "$HERE/gk/onboard_client.py" "$R/bin/"
    # 密钥文件 root 能以属主身份读（属 root、属主有读权限）：单元的 capability 集是空的。否则（别的项目的账号拥有它，例如 660 idp-vanity）：
    # 单元只加 CAP_DAC_READ_SEARCH。这里只看属主和权限位，不读文件。之后文件的属主或权限变了：单元读不了，以同一句话失败，再跑一遍 ops。
    CALLERS_EXPORT_KEY_OWNER=
    if [ -e "$CALLERS_EXPORT_KEY_FILE" ]; then
      read -r kuid kmode < <(stat -c '%u %a' "$CALLERS_EXPORT_KEY_FILE")
      if [ "$kuid" != 0 ] || [ $(( 8#$kmode & 8#400 )) = 0 ]; then
        CALLERS_EXPORT_KEY_OWNER="uid $kuid, mode $kmode"
        echo "ops: $CALLERS_EXPORT_KEY_FILE 不属 root 或属主不可读（$CALLERS_EXPORT_KEY_OWNER）：导出单元多一项 CAP_DAC_READ_SEARCH（README「调用方名单」）" >&2
      fi
    else
      echo "ops: $CALLERS_EXPORT_KEY_FILE 在这台机器上还没有：导出单元起来时才读它（这里不读）；它不是 root 的 0600 文件的话，文件放好之后再跑一遍 ops" >&2
    fi
  fi
  rm -rf "$R/ui.new"; cp -r "$HERE/ops/ui" "$R/ui.new"; find "$R/ui.new" -type d -exec chmod 0755 {} +; find "$R/ui.new" -type f -exec chmod 0644 {} +
  rm -rf "$R/ui.old"; [ ! -e "$R/ui" ] || mv "$R/ui" "$R/ui.old"; mv "$R/ui.new" "$R/ui"; rm -rf "$R/ui.old"

  # 控制台的账号要读得到每个池的证书（总览算到期天数、验限流服务的服务端证书用 CA）：池的 pki 目录 0755、*.crt 0644。以控制台的账号试一下，
  # 有人把目录收紧了（0700）就在这里挡下，不等到总览里一片「读不到」。
  for spec in "${POOLROOTS[@]}"; do
    root="${spec#*=}"
    [ -s "$root/pki/ca.crt" ] || { echo "ops: $root/pki/ca.crt 不在：池还没有 layout？" >&2; exit 2; }
    if [ -n "$IS_ROOT" ]; then runuser -u "$CONSOLE_USER" -- test -r "$root/pki/ca.crt" || { echo "ops: 控制台的账号 $CONSOLE_USER 读不了 $root/pki/ca.crt：pki 目录要 0755、证书 0644（layout 就是这样做的），路径上每一级目录也要能进" >&2; exit 2; }; fi
  done

  # 运维控制台客户端 CA 与控制台的客户端证书（mkpki.sh --ops-ca）。CA 目录里只有 CA 的私钥（root 读）；控制台的私钥做出来就搬走。
  # CA 已在不重做；证书不到 30 天到期才重签（连私钥一起，随后搬到控制台的目录）。
  install -d -m 0755 "$R/ca"; own root:root "$R/ca"
  "$HERE/install/mkpki.sh" "$R/ca" --ops-ca
  own root:root "$R/ca/ca.key"; chmod 0600 "$R/ca/ca.key"
  dst="$R/console"
  if [ -s "$R/ca/ops-console.key" ]; then
    ( umask 077; cat "$R/ca/ops-console.key" > "$dst/client.key.new" ); chmod 0600 "$dst/client.key.new"; own "$CONSOLE_USER:$CONSOLE_GROUP" "$dst/client.key.new"
    mv -f "$dst/client.key.new" "$dst/client.key"
    rm -f "$R/ca/ops-console.key"
    echo "ops: 控制台的客户端私钥在 $dst/client.key（0600，属 $CONSOLE_USER），CA 的目录里不留"
  fi
  [ -s "$dst/client.key" ] || { echo "ops: $R/ca/ops-console.crt 在，控制台那边没有私钥：删掉 $R/ca/ops-console.crt 再跑一遍 ops，重签" >&2; exit 2; }
  cmp -s "$R/ca/ops-console.crt" "$dst/client.crt" || { install -m 0644 "$R/ca/ops-console.crt" "$dst/client.crt.new"; own "$CONSOLE_USER:$CONSOLE_GROUP" "$dst/client.crt.new"; mv -f "$dst/client.crt.new" "$dst/client.crt"; }
  # 私钥与证书对得上，证书由这张 CA 签、带的身份就是各池认的那个。
  [ "$(openssl x509 -in "$dst/client.crt" -noout -pubkey)" = "$(openssl pkey -in "$dst/client.key" -pubout)" ] || { echo "ops: 控制台的客户端私钥与证书对不上" >&2; exit 2; }
  openssl verify -CAfile "$R/ca/ca.crt" -purpose sslclient "$dst/client.crt" >/dev/null || { echo "ops: 控制台的客户端证书不是 $R/ca/ca.crt 签的" >&2; exit 2; }
  openssl x509 -in "$dst/client.crt" -noout -ext subjectAltName | grep -q 'URI:spiffe://idp.xyz/ops-console' || { echo "ops: client.crt 的身份不是 spiffe://idp.xyz/ops-console" >&2; exit 2; }
  # 以前（302123d 的包）控制台带的是入口池的 CA 签的 ops-console.{crt,key}：不再用了，留着只是占地方的一把旧私钥。池都升完、
  # 控制台用新单元重启之后删它们（README「运维控制台」的升级一节）；这里不删，因为在跑的控制台进程现在还在用它。
  if [ -e "$dst/ops-console.key" ]; then echo "ops: $dst/ops-console.{crt,key} 是旧的（池的 CA 签的），新单元不用它；各池升完、控制台重启之后 rm 掉" >&2; fi

  # 名单：root 写、控制台只读；已有的绝不覆盖（它是仓库所有者手改的）。ROLES_SEED 只在第一次用。
  if [ ! -e "$R/etc/roles.json" ]; then
    if [ -n "${ROLES_SEED:-}" ]; then cat "$ROLES_SEED" > "$R/etc/roles.json"; else printf '{"operators":[],"viewers":[]}\n' > "$R/etc/roles.json"; fi
    python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); assert set(d)<={"operators","viewers","names"} and all(isinstance(d.get(k),list) for k in ("operators","viewers")) and isinstance(d.get("names",{}),dict)' "$R/etc/roles.json" \
      || { rm -f "$R/etc/roles.json"; echo "ops: ROLES_SEED 要是 {\"operators\":[…],\"viewers\":[…]}，可以另有 \"names\":{编号:名字}" >&2; exit 2; }
    echo "ops: 建了名单 $R/etc/roles.json（$([ -n "${ROLES_SEED:-}" ] && echo "取自 $ROLES_SEED" || echo "空的：没有人能进")）"
  fi
  chmod 0640 "$R/etc/roles.json"; own "root:$CONSOLE_GROUP" "$R/etc/roles.json"

  # 调用方名单：由 root 用 onboard_client.py export-callers 写（README「调用方名单」），不是这里写。已有就把属主和权限放对（控制台的账号读得到，
  # 不许组和别人写；控制台拒绝符号链接和别人可写的文件）；还没有就只说一声，不建空文件（空文件会让页面显示一份空名单，而不是「读不到」）。
  if [ -n "$CALLERS_FILE" ]; then
    if [ -e "$CALLERS_FILE" ] || [ -L "$CALLERS_FILE" ]; then
      [ -f "$CALLERS_FILE" ] && [ ! -L "$CALLERS_FILE" ] || { echo "ops: $CALLERS_FILE 要是普通文件，不是符号链接" >&2; exit 2; }
      chmod 0640 "$CALLERS_FILE"; own "root:$CONSOLE_GROUP" "$CALLERS_FILE"
    else
      echo "ops: $CALLERS_FILE 还不在：控制台起来后「调用方」页显示读不到，直到 export-callers 写出它（README「调用方名单」）" >&2
    fi
  fi

  # 池清单：看守的指标、各池 CA 的公开部分、限流服务的管理口、gateway-authz 的操作员口（site.env 写了 OPS_AUTHZ_PORT 的出站池）。
  # 限流服务的改动记录不在里面：控制台经管理口的 GET /v1/ops/changes 读，那个文件是 0600、属池的账号。
  python3 -I "$HERE/install/mkops.py" pools --out "$R/etc/pools.json" --logs-dir "$R/logs" "${POOLSPECS[@]}"
  chmod 0640 "$R/etc/pools.json"; own "root:$CONSOLE_GROUP" "$R/etc/pools.json"

  # 登录代理：compose 与配置从包里拷；.env 没有密钥；secrets.env 有，0600，只有 root 读（docker compose 以起它的账号读）。
  # 客户端密钥来自 OIDC_CLIENT_SECRET_FILE；cookie 密钥第一次随机做，之后不换（换了所有会话作废）。
  install -m 0644 "$HERE/ops/compose/oauth2-proxy.yml" "$HERE/ops/compose/oauth2-proxy.yaml" "$R/login/"
  ( umask 077
    cat > "$R/login/.env.new" <<ENV
LOGIN_IMAGE=$LOGIN_IMAGE
OIDC_ISSUER=$ISSUER
OIDC_AUDIENCE=$AUDIENCE
OIDC_CLIENT_ID=$OIDC_CLIENT_ID
LOGIN_LISTEN=$LOGIN_LISTEN
CONSOLE_LISTEN=$CONSOLE_LISTEN
PUBLIC_ORIGIN=$PUBLIC_ORIGIN
${SESSION_EXPIRE:+SESSION_EXPIRE=$SESSION_EXPIRE}
${SESSION_REFRESH:+SESSION_REFRESH=$SESSION_REFRESH}
ENV
    sed -i '/^$/d' "$R/login/.env.new"; mv -f "$R/login/.env.new" "$R/login/.env"
    cookie=; [ ! -s "$R/login/secrets.env" ] || cookie="$(sed -n 's/^OAUTH2_PROXY_COOKIE_SECRET=//p' "$R/login/secrets.env")"
    [ -n "$cookie" ] || cookie="$(openssl rand -hex 16)"
    # 密钥文件末尾的换行去掉；里面有换行就拒绝。
    secret="$(cat "$OIDC_CLIENT_SECRET_FILE")"; [[ "$secret" != *$'\n'* ]] || { echo "ops: $OIDC_CLIENT_SECRET_FILE 只能有一行" >&2; exit 2; }
    printf 'OIDC_CLIENT_SECRET=%s\nOAUTH2_PROXY_COOKIE_SECRET=%s\n' "$secret" "$cookie" > "$R/login/secrets.env.new"
    mv -f "$R/login/secrets.env.new" "$R/login/secrets.env" )
  chmod 0644 "$R/login/.env"; chmod 0600 "$R/login/secrets.env"

  # OTLP 的令牌文件：每个 OTLP 池一行 `池 令牌`，令牌取自池的 $ROOT/secrets/otlp-token（池的 layout 做的）。只有 logd 的账号读得到。
  OTLP_ARGS=()
  if [ -n "$OTLP_LISTEN" ]; then
    [ "${#OTLPPOOLS[@]}" -gt 0 ] || { echo "ops.env：写了 OTLP_LISTEN，可是没有池的 site.env 写 OTLP_ADDR" >&2; exit 2; }
    install -d -m 0700 "$R/otlp"; own "$LOGD_USER:" "$R/otlp"
    tmp="$R/otlp/tokens.new"; : > "$tmp"
    for spec in "${OTLPPOOLS[@]}"; do
      [ -s "${spec#*=}" ] || { echo "ops: ${spec#*=} 不在：先对这个池跑 install.sh <site.env> layout（它做令牌）" >&2; exit 2; }
      printf '%s %s\n' "${spec%%=*}" "$(tr -d '\n' < "${spec#*=}")" >> "$tmp"
    done
    chmod 0400 "$tmp"; own "$LOGD_USER:" "$tmp"; mv -f "$tmp" "$R/otlp/tokens"
    OTLP_ARGS=(--otlp-listen "$OTLP_LISTEN" --otlp-tokens-file "$R/otlp/tokens")
  fi

  # 单元：只生成。装的人对着它们看一遍再装。
  python3 -I "$HERE/install/mkops.py" units --out-dir "$R/units" --root "$R" \
    --console-user "$CONSOLE_USER" --console-group "$CONSOLE_GROUP" --logd-user "$LOGD_USER" --logd-group "$LOGD_GROUP" \
    --public-origin "$PUBLIC_ORIGIN" --issuer "$ISSUER" --audience "$AUDIENCE" --jwks-url "$JWKS_URL" --jwks-file "$JWKS_FILE" --jwks-user "$JWKS_USER" \
    --console-listen "$CONSOLE_LISTEN" --logd-listen "$LOGD_LISTEN" --pools "$(IFS=,; echo "${LOGPOOLS[*]}")" \
    --retention-days "$LOG_RETENTION_DAYS" --max-size "$LOG_MAX_SIZE" ${LOG_BODIES_RETENTION_DAYS:+--bodies-retention-days "$LOG_BODIES_RETENTION_DAYS"} ${CALLERS_FILE:+--callers-file "$CALLERS_FILE"} ${CALLERS_EXPORT:+--callers-export-admin-url "$CALLERS_EXPORT_ADMIN_URL" --callers-export-key-file "$CALLERS_EXPORT_KEY_FILE" --callers-export-tenants "$CALLERS_EXPORT_TENANTS" ${CALLERS_EXPORT_KEY_OWNER:+--callers-export-key-owner "$CALLERS_EXPORT_KEY_OWNER"} ${CALLERS_EXPORT_ONCALENDAR:+--callers-export-oncalendar "$CALLERS_EXPORT_ONCALENDAR"}} ${OTLP_ARGS[@]+"${OTLP_ARGS[@]}"} ${ALERT_ARGS[@]+"${ALERT_ARGS[@]}"} ${SITE_ARGS[@]+"${SITE_ARGS[@]}"}
  chmod 0644 "$R"/units/*.service
  [ -z "$DOCS_POOL" ] || chmod 0644 "$R"/units/idp-gateway-ops-docs.timer
  [ -z "$ONBOARD_AUDIENCES" ] || chmod 0644 "$R"/units/idp-gateway-ops-onboard.socket
  [ -z "$CALLERS_EXPORT" ] || chmod 0644 "$R"/units/idp-gateway-ops-callers-export.timer
  if [ -n "$CALLERS_EXPORT" ]; then
    echo "ops: 调用方名单的定时导出：$R/units/idp-gateway-ops-callers-export.{service,timer} 已生成（没有装、没有启用）；它每天读一次生产 Gatekeeper 的管理接口（README「调用方名单」的定时导出）" >&2
  fi
  if [ -n "$ALERT" ]; then
    echo "ops: 告警：$R/units/idp-gateway-ops-alert.service 已生成（没有装、没有启用），控制台的单元也多了一项。先试一条（README「告警发到企业微信」）：" >&2
    echo "ops:   runuser -u $ALERT_USER -- $R/bin/gateway-alert --webhook-file $R/alert/webhook --test" >&2
  fi
  if [ -n "$DOCS_POOL" ]; then
    echo "ops: 文档页的自动更新：$R/units/idp-gateway-ops-docs.{service,timer} 已生成（没有装、没有启用），控制台的单元也多了三项（README「客户文档站」）" >&2
  fi
  if [ -n "$ONBOARD_AUDIENCES" ]; then
    echo "ops: 在页面上建客户账号：$R/units/idp-gateway-ops-onboard.socket 与 idp-gateway-ops-onboard@.service 已生成（没有装、没有启用）。启用之后操作员点一下就会写 Gatekeeper，要所有者点头（README「在页面上建客户账号」）" >&2
  fi
  [ "$NEGRESS_PLAIN" = 0 ] || echo "ops: $NEGRESS_PLAIN 个出站池的 site.env 没有 OPS_AUTHZ_PORT：它们在控制台里能看，出站页的撤销与封禁答 revoker_not_configured" >&2
  cat <<MSG
ops: $R 就绪。往下（每一步都可以单独回退，见 README「运维控制台」）：
  1. Gatekeeper 上登记控制台的网页客户端（要所有者当次同意；写的清单在 ADR-0031 做出来了一节），密钥放进 OIDC_CLIENT_SECRET_FILE，再跑一遍 ops
  2. 各池的 site.env 写 LOGD_ADDR=$LOGD_LISTEN 和 OPS_CA_FILE=$R/ca/ca.crt（出站池另写 OPS_AUTHZ_PORT），停看守，layout、start，
     install.sh <site.env> units 重做单元，起看守（每个池一遍；入口池重建时有一次短暂的 503）
  3. install $R/units/idp-gateway-ops-*.service /etc/systemd/system/；systemctl daemon-reload；
     systemctl enable --now idp-gateway-ops-logd idp-gateway-ops-jwks idp-gateway-ops-console idp-gateway-ops-login
  4. 宿主机 nginx：deploy/install 里 nginx-ops-zone.example.conf 放 http 级，nginx-ops-location.example.conf 放 gw 站点里，nginx -t，reload
  5. 名单 $R/etc/roles.json 里写操作员的 sub（root 手改，控制台马上读到）
  6. 池清单只在控制台启动时读：各池 site.env 的 KEEPER_OPS_PORT、FABRIC_OPS_PORT 改了，跑 ops 再重启控制台（README「从 4a8367a 的包升级到这一版」）
MSG
  ;;
ops-status)
  read_pools
  [ -z "$CALLERS_EXPORT" ] || { printf '%-28s %s\n' idp-gateway-ops-callers-export.timer "$(systemctl is-active idp-gateway-ops-callers-export.timer 2>&1 || true)"; systemctl list-timers idp-gateway-ops-callers-export.timer --no-pager 2>/dev/null | sed -n 1,2p || true; }
  [ -z "$ALERT" ] || printf '%-28s %s\n' idp-gateway-ops-alert "$(systemctl is-active idp-gateway-ops-alert.service 2>&1 || true)"
  [ -z "$DOCS_POOL" ] || printf '%-28s %s\n' idp-gateway-ops-docs.timer "$(systemctl is-active idp-gateway-ops-docs.timer 2>&1 || true)"
  [ -z "$ONBOARD_AUDIENCES" ] || printf '%-28s %s\n' idp-gateway-ops-onboard.socket "$(systemctl is-active idp-gateway-ops-onboard.socket 2>&1 || true)"
  for u in logd jwks console login; do printf '%-28s %s\n' "idp-gateway-ops-$u" "$(systemctl is-active "idp-gateway-ops-$u.service" 2>&1 || true)"; done
  for spec in "console $CONSOLE_LISTEN" "login $LOGIN_LISTEN"; do
    n="${spec%% *}"; a="${spec#* }"; printf '%-28s %s\n' "$n 监听 $a" "$(curl -s --noproxy '*' -m 2 -o /dev/null -w '%{http_code}' "http://$a/ops/" || echo 无)"
  done
  docker ps --filter name=idp-gateway-ops-login --format 'login 容器：{{.Names}} {{.Status}}' 2>/dev/null || true
  ;;
*) echo "未知步骤 $STEP" >&2; exit 2;;
esac
