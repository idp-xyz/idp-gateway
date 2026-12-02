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
#   install.sh <site.env> status
#
# site.env 里：ROOT RUN_USER POOL_NAME CARRIER ISSUER CALLER_HOST CALLERS_LISTEN READBACK_PORT STAGING_PORT KEEPER_METRICS_LISTEN
#              PDP_UPSTREAM JWKS_URL(可空) EXTRA_COMPOSE(可空，空格分隔的文件名) GATEWAY_IMAGE EGRESS_IMAGE(可空)
#   POOL_NAME  docker compose 的项目名、发布历史里的 --pool、systemd 单元的基名；小写字母、数字、_ -（compose 项目名的写法），至多 64 个字符
#   CARRIER    wanbexpress 或 sfintl
#   CARRIER=sfintl 时另要：SF_CARRIER_URL SF_EGRESS_HOST(名字:端口)；SF_PLAIN_HTTP_HOST 可空。CARRIER=wanbexpress 时不读 SF_*
#   KIND       egress（缺省，要 CARRIER）或 ingress
#   KIND=ingress 时：CARRIER 要空；INGRESS_SPEC（入口编译规格的绝对路径）必填；BRIDGE_SPEC（bridge.json 的绝对路径）可空；
#              LIMITS_FILE（限额文件的绝对路径）可空：写了就带限流服务 gateway-limiter（规格要有 pool.limiter），不写就不带（规格不许有）；
#              不用 ISSUER CALLER_HOST PDP_UPSTREAM（签发者和主机名在规格里）
#   LIMITS_FILE 的文件由 layout 拷到 $ROOT/limiter/limits.json，靠改名换入：改了文件再跑 layout 就是热重读，限流服务不重启；
#              内容没变就什么也不做（不然桶会被重置）。
set -euo pipefail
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
    FILES="compose.yml gateway-authz.yml pdp-mtls.yml${JWKS_URL:+ jwks.yml}${SF:+ provider-signer.yml}${EXTRA_COMPOSE:+ $EXTRA_COMPOSE}";;
  ingress)
    [ -z "${CARRIER:-}" ] || { echo "site.env：KIND=ingress 时不要写 CARRIER（入口池不带承运商）" >&2; exit 2; }
    [[ "${INGRESS_SPEC:-}" == /* ]] || { echo "site.env：KIND=ingress 时 INGRESS_SPEC 必填，写入口编译规格的绝对路径" >&2; exit 2; }
    [ -z "${BRIDGE_SPEC:-}" ] || [[ "$BRIDGE_SPEC" == /* ]] || { echo "site.env：BRIDGE_SPEC 要写绝对路径" >&2; exit 2; }
    [ -z "${LIMITS_FILE:-}" ] || [[ "$LIMITS_FILE" == /* ]] || { echo "site.env：LIMITS_FILE 要写绝对路径" >&2; exit 2; }
    FILES="compose.yml${JWKS_URL:+ jwks.yml} ingress-front.yml${BRIDGE_SPEC:+ backend-bridge.yml}${LIMITS_FILE:+ gateway-limiter.yml}${EXTRA_COMPOSE:+ $EXTRA_COMPOSE}";;
  *) echo "site.env：KIND 是 egress（缺省）或 ingress" >&2; exit 2;;
esac
SNAPSHOT="$ROOT/control/snapshots/pool.yaml"
# 入口池：规格与桥的核对（ingresscheck.py 的说明）；规格不对就在 layout、config 里挡下。
ingress_check() {
  [ -s "$INGRESS_SPEC" ] || { echo "site.env：INGRESS_SPEC $INGRESS_SPEC 不存在或是空的" >&2; exit 2; }
  [ -z "${BRIDGE_SPEC:-}" ] || [ -s "$BRIDGE_SPEC" ] || { echo "site.env：BRIDGE_SPEC $BRIDGE_SPEC 不存在或是空的" >&2; exit 2; }
  [ -z "${LIMITS_FILE:-}" ] || [ -s "$LIMITS_FILE" ] || { echo "site.env：LIMITS_FILE $LIMITS_FILE 不存在或是空的" >&2; exit 2; }
  [ -z "${LIMITS_FILE:-}" ] || { [ -x "$HERE/bin/gateway-limiter" ] && [ -s "$HERE/compose/gateway-limiter.yml" ]; } || { echo "装机包里没有 gateway-limiter 和 gateway-limiter.yml（包太旧？）" >&2; exit 2; }
  python3 -I "$HERE/install/ingresscheck.py" ${LIMITS_FILE:+--with-limiter} "$INGRESS_SPEC" ${BRIDGE_SPEC:+"$BRIDGE_SPEC"}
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
POOLFLAGS=(--config-dir "$ROOT/pool/config" --read-back "127.0.0.1:$READBACK_PORT" --read-back-name egress-gateway.idp.test
           --tls-cert "$ROOT/pki/publisher.crt" --tls-key "$ROOT/pki/publisher.key" --tls-ca "$ROOT/pki/ca.crt")
readback() { curl -s --noproxy '*' -m 3 -o /dev/null -w '%{http_code}' --cert "$ROOT/pki/publisher.crt" --key "$ROOT/pki/publisher.key" \
             --cacert "$ROOT/pki/ca.crt" --resolve "egress-gateway.idp.test:$READBACK_PORT:127.0.0.1" "https://egress-gateway.idp.test:$READBACK_PORT/api/runtime" || true; }

case "$STEP" in
layout)
  [ "$KIND" = ingress ] && ingress_check
  install -d -m 0755 "$ROOT" "$ROOT/bin" "$ROOT/deploy" "$C" "$ROOT/pool" "$ROOT/pool/config" "$ROOT/pool/tls" "$ROOT/pki" "$ROOT/control"
  if [ "$KIND" = ingress ]; then
    install -d -m 0700 "$ROOT/pool/history" "$ROOT/control/work" "$ROOT/control/tls" "$ROOT/control/snapshots" "$ROOT/secrets"
  else
    install -d -m 0700 "$ROOT/pool/history" "$ROOT/authz" "$ROOT/authz/credentials" "$ROOT/pdp-tls" "$ROOT/control/work" "$ROOT/control/tls" "$ROOT/control/snapshots" "$ROOT/secrets"
  fi
  install -m 0755 "$HERE"/bin/* "$ROOT/bin/"
  install -m 0644 "$HERE"/compose/*.yml "$HERE"/compose/front.nginx.conf "$C/"
  install -m 0755 "$HERE"/compose/pin-egress.sh "$C/"
  [ "$KIND" = ingress ] || { sed "s|@PDP_UPSTREAM@|$PDP_UPSTREAM|" "$HERE/compose/pdp-mtls.nginx.conf.in" > "$C/pdp-mtls.nginx.conf"; chmod 0644 "$C/pdp-mtls.nginx.conf"; }
  # 入口池只要网关、回读口、发布器三张；出站池做全套。
  if [ "$KIND" = ingress ]; then "$HERE/install/mkpki.sh" "$ROOT/pki" --ingress ${LIMITS_FILE:+--limiter}; else "$HERE/install/mkpki.sh" "$ROOT/pki"; fi
  for d in "$ROOT/pool/tls" "$ROOT/control/tls"; do
    for f in gateway-readback.crt gateway-readback.key gateway.crt gateway.key ca.crt; do install -m "$( [ "${f##*.}" = key ] && echo 0600 || echo 0644 )" "$ROOT/pki/$f" "$d/$f"; done
  done
  if [ "$KIND" = ingress ]; then
    # 入口池：规格和桥的说明留在池里，front 和桥的配置从这两份生成（同样的输入得到同样的字节）。
    install -m 0644 "$INGRESS_SPEC" "$ROOT/control/ingress-spec.json"
    python3 -I "$HERE/install/mkfront.py" "$ROOT/control/ingress-spec.json" "$C"
    if [ -n "${BRIDGE_SPEC:-}" ]; then
      install -d -m 0700 "$ROOT/bridge-tls"
      install -m 0644 "$BRIDGE_SPEC" "$ROOT/control/bridge.json"
      python3 -I "$HERE/install/mkbridge.py" "$ROOT/control/bridge.json" "$C"
      # 桥的服务端证书：每个后端一个名字；身份和名字都没变就不重签（mkpki.sh）。
      "$HERE/install/mkpki.sh" "$ROOT/pki" --server-leaf backend-bridge spiffe://idp.test/ingress/backend-bridge \
        "$(python3 -I "$HERE/install/ingresscheck.py" --bridge-names "$ROOT/control/bridge.json")"
      install -m 0644 "$ROOT/pki/backend-bridge.crt" "$ROOT/bridge-tls/server.crt"; install -m 0600 "$ROOT/pki/backend-bridge.key" "$ROOT/bridge-tls/server.key"
      install -m 0644 "$ROOT/pki/ca.crt" "$ROOT/bridge-tls/ca.crt"
    fi
    if [ -n "${LIMITS_FILE:-}" ]; then
      # 限额文件放在它自己的目录里（容器挂的是目录）；换入靠改名，限流服务看到 inode 变了就重读。内容没变就不换：换了桶会被重置。
      install -d -m 0755 "$ROOT/limiter"
      if ! cmp -s "$LIMITS_FILE" "$ROOT/limiter/limits.json"; then
        new="$(mktemp "$ROOT/limiter/.limits.XXXXXX")"
        cat "$LIMITS_FILE" > "$new"; chmod 0644 "$new"; own "$RUN_USER:" "$new"
        mv -f "$new" "$ROOT/limiter/limits.json"
        echo "layout: 限额文件换入 $ROOT/limiter/limits.json（改名；限流服务在跑的话下一次判定就读它，读不成就沿用上一份，看它的日志）"
      fi
    fi
  else
    install -m 0644 "$ROOT/pki/pdp.crt" "$ROOT/pdp-tls/server.crt"; install -m 0600 "$ROOT/pki/pdp.key" "$ROOT/pdp-tls/server.key"; install -m 0644 "$ROOT/pki/ca.crt" "$ROOT/pdp-tls/ca.crt"
  fi
  if [ -n "$SF" ]; then
    install -d -m 0755 "$ROOT/signer"
    printf '# 签名器所在的网络命名空间只许向这一个地址发起新连接\nhost: %s\n' "$SF_EGRESS_HOST" > "$ROOT/signer/hosts.yaml"; chmod 0644 "$ROOT/signer/hosts.yaml"
  fi
  [ -s "$ROOT/pool/gateway.env" ] || ( umask 077; echo "SESSION_KEY=$(openssl rand -hex 32)" > "$ROOT/pool/gateway.env" )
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
      if [ -n "${LIMITS_FILE:-}" ]; then cat <<ENV
GATEWAY_LIMITER=$ROOT/bin/gateway-limiter
GATEWAY_LIMITER_USER=$UIDGID
GATEWAY_LIMITER_TLS_CERT=$ROOT/pki/gateway-limiter.crt
GATEWAY_LIMITER_TLS_KEY=$ROOT/pki/gateway-limiter.key
GATEWAY_LIMITER_CLIENT_CA=$ROOT/pki/ca.crt
GATEWAY_LIMITER_GATEWAY_IDENTITY=spiffe://idp.test/egress/agentgateway
GATEWAY_LIMITER_LIMITS_DIR=$ROOT/limiter
ENV
      fi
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
    fi; } > "$C/.env" )
  # 属主：跑池的那个账号。CA 私钥只留给 root。
  if [ "$KIND" = ingress ]; then own -R "$RUN_USER:" "$ROOT/pool" "$ROOT/control" "$C" "$ROOT/pki" "$ROOT/bridge-tls" ${LIMITS_FILE:+"$ROOT/limiter"}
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
  compose config -q
  if [ "$KIND" = ingress ]; then compose up -d agentgateway ${JWKS_URL:+jwks} ${BRIDGE_SPEC:+backend-bridge} ${LIMITS_FILE:+gateway-limiter}
  else compose up -d agentgateway gateway-authz pdp-mtls ${JWKS_URL:+jwks} ${SF:+signer}; fi
  # 桥要在网关拿到引它的路由之前换到新配置（新后端的 server 和证书上的名字）；也要在下面的 egress forget 之前：
  # 重建后桥可能换了地址，forget 就是为此而跑。证书同在检查之列：nginx 只在启动时读它，换了名字的证书不重建就不生效。
  [ "$KIND" = ingress ] && [ -n "${BRIDGE_SPEC:-}" ] && conf_sync backend-bridge \
    "$C/backend-bridge.nginx.conf=/etc/backend-bridge/nginx.conf" "$ROOT/bridge-tls/server.crt=/bridge-tls/server.crt" "$ROOT/bridge-tls/server.key=/bridge-tls/server.key"
  if [ "$KIND" = ingress ] && [ -n "${LIMITS_FILE:-}" ]; then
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
  as_run "$ROOT/bin/gateway-control" publish --snapshot "$SNAPSHOT" "${POOLFLAGS[@]}" \
    --history-dir "$ROOT/pool/history" --pool "$POOL_NAME" --note "${NOTE:-install}" \
    --image "$GATEWAY_IMAGE" --staging-name "${POOL_NAME}-scratch" --staging-publish "127.0.0.1:$STAGING_PORT" \
    --staging-container-port 8443 --staging-tls-dir "$ROOT/control/tls" --staging-work-dir "$ROOT/control/work"
  # front 在发布之后才换：新前缀先有网关的路由再放进来（没有路由的前缀网关答 404，先换也只是这一差别）。front 在网关的
  # 网络命名空间里，重建不换地址，不涉及出口规则。出站池的 front.nginx.conf 同理：layout 的 install 每次都换 inode。
  conf_sync front "$C/$([ "$KIND" = ingress ] && echo ingress-front.nginx.conf || echo front.nginx.conf)=/etc/front/nginx.conf"
  compose up -d
  compose ps -a --format 'table {{.Service}}\t{{.State}}\t{{.ExitCode}}\t{{.Ports}}'
  ;;
status)
  compose ps -a --format 'table {{.Service}}\t{{.State}}\t{{.ExitCode}}\t{{.Ports}}'
  echo "read-back: $(readback)"
  ;;
*) echo "未知步骤 $STEP" >&2; exit 2;;
esac
