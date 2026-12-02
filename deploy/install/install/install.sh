#!/usr/bin/env bash
# 把 idp-gateway 的单机出站池装到一台机器上。照 idp-gateway 仓库 deploy/compose/README.md 的「准备」「头一次安装」
# 和 tests/integration/wanbexpress/pool.py 的做法。每一步可以单独跑、重复跑。
# 一个池只带一家承运商（ADR-0020 决定 4）：一台机器上装几家就装几个池，各用各的 site.env、各有一个完整的 ROOT。
#
#   install.sh <site.env> layout     目录、二进制、compose 文件、证书、会话密钥、.env
#   install.sh <site.env> config     这一家的快照和启动用的第一份配置；要求 authz/ 下这一家要的文件已经放好
#   install.sh <site.env> start      起网关、gateway-authz、pdp-mtls（和 jwks、顺丰的签名器），发布快照，再起全
#   install.sh <site.env> status
#
# site.env 里：ROOT RUN_USER POOL_NAME CARRIER ISSUER CALLER_HOST CALLERS_LISTEN READBACK_PORT STAGING_PORT KEEPER_METRICS_LISTEN
#              PDP_UPSTREAM JWKS_URL(可空) EXTRA_COMPOSE(可空，空格分隔的文件名) GATEWAY_IMAGE EGRESS_IMAGE(可空)
#   POOL_NAME  docker compose 的项目名、发布历史里的 --pool、systemd 单元的基名；小写字母、数字、_ -（compose 项目名的写法），至多 64 个字符
#   CARRIER    wanbexpress 或 sfintl
#   CARRIER=sfintl 时另要：SF_CARRIER_URL SF_EGRESS_HOST(名字:端口)；SF_PLAIN_HTTP_HOST 可空。CARRIER=wanbexpress 时不读 SF_*
set -euo pipefail
SITE="$(readlink -f "$1")"; STEP="$2"; . "$SITE"
HERE="$(cd "$(dirname "$(readlink -f "$0")")/.." && pwd)"     # 安装包的根
UIDGID="$(id -u "$RUN_USER"):$(id -g "$RUN_USER")"
C="$ROOT/deploy/compose"
# POOL_NAME 要进 compose 的 -p、单元名和命令行，先卡死写法；CARRIER 只有两个值。
[[ "${POOL_NAME:-}" =~ ^[a-z0-9][a-z0-9_-]{0,63}$ ]] || { echo "site.env：POOL_NAME 必填，小写字母、数字、_ -，以字母或数字开头，至多 64 个字符" >&2; exit 2; }
case "${CARRIER:-}" in
  wanbexpress) SF=;;
  sfintl)
    SF=1
    # 只有 sfintl 才读 SF_*；wanbexpress 的池里它们不起任何作用。
    [ -n "${SF_CARRIER_URL:-}" ] && [ -n "${SF_EGRESS_HOST:-}" ] || { echo "site.env：CARRIER=sfintl 时 SF_CARRIER_URL 和 SF_EGRESS_HOST 必填" >&2; exit 2; };;
  *) echo "site.env：CARRIER 必填，wanbexpress 或 sfintl" >&2; exit 2;;
esac
FILES="compose.yml gateway-authz.yml pdp-mtls.yml${JWKS_URL:+ jwks.yml}${SF:+ provider-signer.yml}${EXTRA_COMPOSE:+ $EXTRA_COMPOSE}"
SNAPSHOT="$ROOT/control/snapshots/pool.yaml"
as_run() { if [ "$(id -un)" = "$RUN_USER" ]; then "$@"; else runuser -u "$RUN_USER" -- "$@"; fi; }
compose() { ( cd "$C" && as_run docker compose -p "$POOL_NAME" $(printf -- '-f %s ' $FILES) "$@" ); }
own() { [ "$(id -u)" = 0 ] && chown "$@" || true; }
POOLFLAGS=(--config-dir "$ROOT/pool/config" --read-back "127.0.0.1:$READBACK_PORT" --read-back-name egress-gateway.idp.test
           --tls-cert "$ROOT/pki/publisher.crt" --tls-key "$ROOT/pki/publisher.key" --tls-ca "$ROOT/pki/ca.crt")
readback() { curl -s --noproxy '*' -m 3 -o /dev/null -w '%{http_code}' --cert "$ROOT/pki/publisher.crt" --key "$ROOT/pki/publisher.key" \
             --cacert "$ROOT/pki/ca.crt" --resolve "egress-gateway.idp.test:$READBACK_PORT:127.0.0.1" "https://egress-gateway.idp.test:$READBACK_PORT/api/runtime" || true; }

case "$STEP" in
layout)
  install -d -m 0755 "$ROOT" "$ROOT/bin" "$ROOT/deploy" "$C" "$ROOT/pool" "$ROOT/pool/config" "$ROOT/pool/tls" "$ROOT/pki" "$ROOT/control"
  install -d -m 0700 "$ROOT/pool/history" "$ROOT/authz" "$ROOT/authz/credentials" "$ROOT/pdp-tls" "$ROOT/control/work" "$ROOT/control/tls" "$ROOT/control/snapshots" "$ROOT/secrets"
  install -m 0755 "$HERE"/bin/* "$ROOT/bin/"
  install -m 0644 "$HERE"/compose/*.yml "$HERE"/compose/front.nginx.conf "$C/"
  install -m 0755 "$HERE"/compose/pin-egress.sh "$C/"
  sed "s|@PDP_UPSTREAM@|$PDP_UPSTREAM|" "$HERE/compose/pdp-mtls.nginx.conf.in" > "$C/pdp-mtls.nginx.conf"; chmod 0644 "$C/pdp-mtls.nginx.conf"
  "$HERE/install/mkpki.sh" "$ROOT/pki"
  for d in "$ROOT/pool/tls" "$ROOT/control/tls"; do
    for f in gateway-readback.crt gateway-readback.key gateway.crt gateway.key ca.crt; do install -m "$( [ "${f##*.}" = key ] && echo 0600 || echo 0644 )" "$ROOT/pki/$f" "$d/$f"; done
  done
  install -m 0644 "$ROOT/pki/pdp.crt" "$ROOT/pdp-tls/server.crt"; install -m 0600 "$ROOT/pki/pdp.key" "$ROOT/pdp-tls/server.key"; install -m 0644 "$ROOT/pki/ca.crt" "$ROOT/pdp-tls/ca.crt"
  if [ -n "$SF" ]; then
    install -d -m 0755 "$ROOT/signer"
    printf '# 签名器所在的网络命名空间只许向这一个地址发起新连接\nhost: %s\n' "$SF_EGRESS_HOST" > "$ROOT/signer/hosts.yaml"; chmod 0644 "$ROOT/signer/hosts.yaml"
  fi
  [ -s "$ROOT/pool/gateway.env" ] || ( umask 077; echo "SESSION_KEY=$(openssl rand -hex 32)" > "$ROOT/pool/gateway.env" )
  ( umask 077; cat > "$C/.env" <<ENV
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
  )
  # 属主：跑池的那个账号。CA 私钥只留给 root。
  own -R "$RUN_USER:" "$ROOT/pool" "$ROOT/authz" "$ROOT/pdp-tls" "$ROOT/control" "$C" "$ROOT/pki"
  [ -n "$SF" ] && own -R "$RUN_USER:" "$ROOT/signer"
  own root:root "$ROOT/pki/ca.key" "$ROOT/secrets"; chmod 600 "$ROOT/pki/ca.key"
  chmod 0755 "$ROOT/pool/config" "$ROOT/pool/tls"
  echo "layout: $ROOT 就绪，池的账号 $RUN_USER ($UIDGID)"
  ;;
config)
  if [ -n "$SF" ]; then SNAPSRC="$HERE/providers/sfintl.agentgateway.yaml"; NEED="policy.json pdp-token credentials/sfintl.apps.json"
  else SNAPSRC="$HERE/providers/agentgateway.yaml"; NEED="policy.json pdp-token credentials/developer-tokens.json"; fi
  for f in $NEED; do [ -s "$ROOT/authz/$f" ] || { echo "config: 缺 $ROOT/authz/$f" >&2; exit 2; }; done
  if [ -n "$SF" ] && [ ! -e "$ROOT/authz/credentials/developer-tokens.json" ]; then
    # gateway-authz 的命令总带 --developer-tokens；池里只有顺丰这一家时 {} 就是合法的空表。
    ( umask 077; echo '{}' > "$ROOT/authz/credentials/developer-tokens.json" ); chmod 0600 "$ROOT/authz/credentials/developer-tokens.json"
    own "$RUN_USER:" "$ROOT/authz/credentials/developer-tokens.json"
  fi
  [ -s "$ROOT/pool/tls/jwks.json" ] || [ -n "${JWKS_URL:-}" ] || { echo "config: 没有 JWKS_URL，也没有 $ROOT/pool/tls/jwks.json" >&2; exit 2; }
  python3 -I "$HERE/install/mksnapshot.py" "$SNAPSHOT" "$ISSUER" "$CALLER_HOST" "$SNAPSRC"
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
mine = [''.join(i) for i in items if re.match(r'^- name: read-back\s*$', i[0])]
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
  compose up -d agentgateway gateway-authz pdp-mtls ${JWKS_URL:+jwks} ${SF:+signer}
  # gateway-authz（或签名器）的容器重建过，地址就可能变了：丢掉钉住的地址，按现在的解析重新钉（README「出口的规则」）。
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
  compose up -d
  compose ps -a --format 'table {{.Service}}\t{{.State}}\t{{.ExitCode}}\t{{.Ports}}'
  ;;
status)
  compose ps -a --format 'table {{.Service}}\t{{.State}}\t{{.ExitCode}}\t{{.Ports}}'
  echo "read-back: $(readback)"
  ;;
*) echo "未知步骤 $STEP" >&2; exit 2;;
esac
