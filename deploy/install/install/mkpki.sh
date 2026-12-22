#!/usr/bin/env bash
# 这个池自己的工作负载 CA 和各跳的证书，用 openssl 现做。照 idp-gateway 仓库 tests/acceptance/blackbox/pki.py
# 的样子：P-256，身份是 subjectAltName 里的 URI，服务端证书另带 DNS 名，CN 是文件名。
#   mkpki.sh <目录>        CA 已在就不重做；叶子证书缺哪张补哪张（补要用 CA 私钥）
#   mkpki.sh <目录> --ingress
#                          入口池用：只做网关、回读口和发布器这三张。入口池没有 gateway-authz、PDP 前的代理和签名器，
#                          不给它留用不上的私钥。
#   mkpki.sh <目录> --ingress --limiter
#                          入口池带限流服务时用（入口池必装它，ADR-0031 决策 5，install.sh 总是带 --limiter）：另做一张：
#                          gateway-limiter 一张服务端证书（URI spiffe://idp.test/ingress/gateway-limiter，DNS 名 gateway-limiter.idp.test）。
#                          控制台的客户端证书不在这里做了：它由整机一份的「运维控制台客户端 CA」签（下一条），几个池共同信那一张 CA，
#                          池的 CA 不再签 ops-console（以前的做法留在已装好的机器上，见 README「运维控制台」的升级一节）。
#   mkpki.sh <目录> --ops-ca
#                          运维控制台（整机一份，ops.sh 用，<目录> 是 $OPS_ROOT/ca，只有 root 进得去）：做「运维控制台客户端 CA」
#                          （ca.crt、ca.key；CA 带名字约束，只许 URI 主机是 idp.xyz 的身份，各池再用控制台的身份核对一层），
#                          和控制台的客户端证书 ops-console（URI spiffe://idp.xyz/ops-console，只有 clientAuth，一年）。
#                          CA 已在就不重做；证书已在且不到 30 天到期就什么也不做，到期了重签（私钥重做，调用方负责把新私钥搬到控制台的目录）。
#                          这张 CA 的证书被每个池的限流服务管理口与 gateway-authz 的操作员口信任，只用于那两个口，
#                          网关的数据路径（ExtAuthZ）不信它。
#   mkpki.sh <目录> --server-leaf <文件名> <URI> <DNS名>[,<DNS名>...]
#                          用已有的 CA 单独签一张带几个 DNS 名的服务端证书（桥用：每个后端一个名字）。
#                          CA 或它的私钥不在就失败，不会新做 CA；证书已在而且 URI 和 DNS 名的集合都一样就什么都不做，
#                          不一样就重签。上面的普通调用不受影响。
#   mkpki.sh <目录> --fabric-client <URI> <证书请求>
#                          Fabric 的客户端证书（gateway-fabric 的 --client-ca 认的那一个）：单独一个「Fabric 客户端 CA」和一张
#                          客户端证书 fabric-client（身份 <URI>，一年，与池的叶子一样），放在池的目录之外，几个池共用。
#                          私钥由 Fabric 自己做、一直只在 Fabric 那边，这里只签它交来的请求（绝对路径），不做客户端私钥。
#                          请求的签名要对、公钥要是 EC P-256、subjectAltName 要恰好是 URI:<URI>；证书的主体（CN=fabric-client）
#                          与扩展都由这里写，不抄请求里的。CA 私钥只留给 root。
#                          已有证书时：请求的公钥与证书的相同就什么都不做；不同（Fabric 换了私钥）或身份不同就失败，不悄悄重签，
#                          要重签先把 fabric-client.crt 挪开再跑。目录里有本机做的 fabric-client.key（旧做法留下的）也失败。
#                          它不是任何一个池的 CA：Fabric 的 worker 只出示一张客户端证书，而每个池的 CA 不同。
#   mkpki.sh <目录> --renew <天数> <新目录>
#                          重签不到 <天数> 天到期的叶子：身份（URI）、DNS 名和用途照旧证书抄，私钥重做，新的一对写进 <新目录>（要是空的），
#                          <目录> 里的一样也不动，由调用方（install.sh certs-renew）核对后换入。只管由 <目录>/ca.crt 签的、旁边有私钥的；
#                          CA 自己、别的 CA 签的、没有私钥的都跳过。一张也没有就什么也不写。
# CA 私钥留在 <目录>/ca.key（0600）：补证书、一年后重签叶子证书要用。
set -euo pipefail
D="$1"; umask 077; mkdir -p "$D"; cd "$D"
SERVER_LEAF=; FABRIC_CLIENT=; OPS_CA=; RENEW=; CADIR=.; CA_CN="IDP Gateway pool workload CA"
if [ "${2:-}" = "--ingress" ]; then
  case "${3:-}" in ""|--limiter) [ "$#" -le 3 ] || { echo "用法: mkpki.sh <目录> --ingress [--limiter]" >&2; exit 2; };;
    *) echo "用法: mkpki.sh <目录> --ingress [--limiter]" >&2; exit 2;; esac
fi
if [ "${2:-}" = "--ops-ca" ]; then
  [ "$#" -eq 2 ] || { echo "用法: mkpki.sh <目录> --ops-ca" >&2; exit 2; }
  OPS_CA=1; CA_CN="IDP Gateway ops console client CA"
fi
if [ "${2:-}" = "--server-leaf" ]; then
  [ "$#" -eq 5 ] || { echo "用法: mkpki.sh <目录> --server-leaf <文件名> <URI> <DNS名>[,<DNS名>...]" >&2; exit 2; }
  SERVER_LEAF=1
  [ -s ca.crt ] && [ -s ca.key ] || { echo "pki: $D 里没有 CA 或 CA 私钥，不新做" >&2; exit 1; }
fi
if [ "${2:-}" = "--renew" ]; then
  [ "$#" -eq 4 ] && [[ "$3" =~ ^[0-9]{1,4}$ ]] || { echo "用法: mkpki.sh <目录> --renew <天数> <新目录>" >&2; exit 2; }
  [ -s ca.crt ] && [ -s ca.key ] || { echo "pki: $D 里没有 CA 或 CA 私钥，不新做" >&2; exit 1; }
  [ -d "$4" ] && [ -z "$(ls -A "$4")" ] || { echo "pki: $4 要是一个空目录" >&2; exit 2; }
  RENEW=1
fi
if [ "${2:-}" = "--fabric-client" ]; then
  [ "$#" -eq 4 ] || { echo "用法: mkpki.sh <目录> --fabric-client <URI> <证书请求>" >&2; exit 2; }
  FABRIC_CLIENT=1; CA_CN="IDP Gateway Fabric client CA"; FABRIC_CSR="$4"
  [[ "$FABRIC_CSR" == /* ]] || { echo "pki: 证书请求要写绝对路径" >&2; exit 2; }
  # 旧做法在这里连私钥一起做；留着它，证书就可能对不上 Fabric 现在用的私钥，也让「私钥只在 Fabric 那边」不成立。
  [ ! -e fabric-client.key ] || { echo "pki: $D/fabric-client.key 是以前在这里做的客户端私钥；私钥改由 Fabric 自己做，先删掉它和 fabric-client.crt 再签请求" >&2; exit 1; }
fi
if [ -z "$SERVER_LEAF$RENEW" ] && [ ! -s ca.crt ]; then
  openssl ecparam -name prime256v1 -genkey -noout -out ca.key
  # 运维控制台的 CA 另带名字约束：它签的证书里的 URI 主机只能是 idp.xyz。池的 CA 没有这一条（以前就没有）。
  openssl req -x509 -new -key ca.key -sha256 -days 1825 -subj "/CN=$CA_CN" \
    -addext "basicConstraints=critical,CA:TRUE,pathlen:0" -addext "keyUsage=critical,digitalSignature,keyCertSign,cRLSign" \
    ${OPS_CA:+-addext "nameConstraints=critical,permitted;URI:idp.xyz"} -out ca.crt
  echo "pki: 新做了 CA"
fi
leaf() { # 文件名 URI DNS名(可空，可以是逗号隔开的几个)
  local name="$1" uri="$2" dns="${3:-}" san eku
  [ -s "$name.crt" ] && return 0
  san="URI:$uri"; eku=clientAuth
  [ -n "$dns" ] && { san="$san,DNS:${dns//,/,DNS:}"; eku=serverAuth; }
  openssl ecparam -name prime256v1 -genkey -noout | openssl pkcs8 -topk8 -nocrypt -out "$name.key"
  openssl req -new -key "$name.key" -subj "/CN=$name" -out "$name.csr"
  printf 'basicConstraints=critical,CA:FALSE\nsubjectAltName=%s\nextendedKeyUsage=%s\n' "$san" "$eku" > "$name.ext"
  openssl x509 -req -in "$name.csr" -CA "$CADIR/ca.crt" -CAkey "$CADIR/ca.key" -CAcreateserial -sha256 -days 365 -extfile "$name.ext" -out "$name.crt" 2>/dev/null
  rm -f "$name.csr" "$name.ext"
  echo "pki: 签了 $name，到期 $(openssl x509 -in "$name.crt" -noout -enddate | cut -d= -f2)"
}
sans_of() { # 证书文件 -> 排好序的 URI 与 DNS 名，一行一个
  openssl x509 -in "$1" -noout -ext subjectAltName | tail -n +2 | tr ',' '\n' | sed 's/^ *//' | LC_ALL=C sort
}
signed() { # 证书请求 文件名 URI：签对方带来的请求，私钥不经过这里；主体与扩展都在这里写，不抄请求里的
  local csr="$1" name="$2" uri="$3" asked pub curve
  [ -s "$csr" ] || { echo "pki: 没有证书请求 $csr" >&2; exit 1; }
  openssl req -in "$csr" -noout -verify 2>/dev/null || { echo "pki: $csr 不是签名对得上的证书请求" >&2; exit 1; }
  asked=$(openssl req -in "$csr" -noout -text | sed -n '/Subject Alternative Name/{n;p;}' | tr ',' '\n' | sed 's/^ *//' | LC_ALL=C sort)
  [ "$asked" = "URI:$uri" ] || { echo "pki: $csr 要的身份是「${asked:-（没有）}」，不是 URI:$uri" >&2; exit 1; }
  pub=$(openssl req -in "$csr" -noout -pubkey)
  curve=$(printf '%s\n' "$pub" | openssl pkey -pubin -noout -text | sed -n 's/^ASN1 OID: //p')
  [ "$curve" = prime256v1 ] || { echo "pki: $csr 的公钥不是 EC P-256（${curve:-不是 EC 密钥}）；本仓的叶子都是 P-256，只签这一种" >&2; exit 1; }
  if [ -s "$name.crt" ]; then
    # 证书已在：请求没变就是重跑，什么都不做；请求变了（Fabric 换了私钥）不悄悄重签，否则握手失败却没有线索。
    [ "$(openssl x509 -in "$name.crt" -noout -pubkey)" = "$pub" ] && return 0
    echo "pki: $csr 的公钥与已签的 $D/$name.crt 不同（Fabric 换了私钥？）；确认要换就把 $D/$name.crt 挪开，再跑一次重签" >&2; exit 1
  fi
  printf 'basicConstraints=critical,CA:FALSE\nsubjectAltName=URI:%s\nextendedKeyUsage=clientAuth\n' "$uri" > "$name.ext"
  # 不用 x509 -req：它把请求的主体原样抄进证书。-new 配 -force_pubkey 只取请求的公钥，主体由 -subj 给。
  printf '%s\n' "$pub" | openssl x509 -new -force_pubkey /dev/stdin -subj "/CN=$name" -CA ca.crt -CAkey ca.key -CAcreateserial -sha256 -days 365 \
    -extfile "$name.ext" -out "$name.crt" 2>/dev/null || { rm -f "$name.ext" "$name.crt"; echo "pki: 签 $name 失败" >&2; exit 1; }
  rm -f "$name.ext"
  echo "pki: 按请求签了 $name，到期 $(openssl x509 -in "$name.crt" -noout -enddate | cut -d= -f2)"
}
if [ -n "$RENEW" ]; then
  CADIR="$PWD"; cd "$4"
  # CA 比新叶子先到期，签出来的也用不满：说一声，照签（CA 怎么换是另一件事）。
  openssl x509 -in "$CADIR/ca.crt" -noout -checkend $((365*86400)) >/dev/null || echo "pki: 注意，$CADIR/ca.crt 自己一年内到期：$(openssl x509 -in "$CADIR/ca.crt" -noout -enddate | cut -d= -f2)" >&2
  for old in "$CADIR"/*.crt; do
    name="$(basename "$old" .crt)"
    [ "$name" != ca ] && [ -s "$CADIR/$name.key" ] || continue
    openssl x509 -in "$old" -noout -checkend $(($3*86400)) >/dev/null && continue
    # 不用 -CAfile 的有效期判断：过了期的也要能重签，所以 -no_check_time。
    openssl verify -no_check_time -CAfile "$CADIR/ca.crt" "$old" >/dev/null 2>&1 || { echo "pki: $name 不是这张 CA 签的，跳过" >&2; continue; }
    uri="$(sans_of "$old" | sed -n 's/^URI://p')"; dns="$(sans_of "$old" | sed -n 's/^DNS://p' | paste -sd, -)"
    [[ "$uri" == spiffe://* ]] && [[ "$uri" != *$'\n'* ]] || { echo "pki: $name 的身份不是恰好一个 spiffe:// 的 URI，不重签" >&2; exit 1; }
    leaf "$name" "$uri" "$dns"
    [ "$(sans_of "$name.crt")" = "$(sans_of "$old")" ] || { echo "pki: 新签的 $name 与旧的身份不同" >&2; exit 1; }
  done
  exit 0
fi
if [ -n "$OPS_CA" ]; then
  # 到期前 30 天内重签：旧证书与私钥一起删，leaf 重做一对。
  if [ -s ops-console.crt ] && ! openssl x509 -in ops-console.crt -noout -checkend 2592000 >/dev/null; then
    echo "pki: ops-console 不到 30 天到期，重签（私钥也重做）"; rm -f ops-console.crt ops-console.key
  fi
  leaf ops-console spiffe://idp.xyz/ops-console
  chmod 644 ./*.crt; chmod 600 ./*.key
  exit 0
fi
if [ -n "$SERVER_LEAF" ]; then
  name="$3"; uri="$4"; dns="$5"
  want=$(printf '%s\n' "URI:$uri" "DNS:${dns//,/$'\n'DNS:}" | LC_ALL=C sort)
  if [ -s "$name.crt" ] && [ "$(sans_of "$name.crt")" = "$want" ]; then exit 0; fi
  rm -f "$name.crt"
  leaf "$name" "$uri" "$dns"
  chmod 644 "$name.crt"; chmod 600 "$name.key"
  exit 0
fi
if [ -n "$FABRIC_CLIENT" ]; then
  if [ -s fabric-client.crt ] && [ "$(sans_of fabric-client.crt)" != "URI:$3" ]; then
    echo "pki: $D/fabric-client.crt 的身份是 $(sans_of fabric-client.crt)，与要的 $3 不同；要换身份先把它挪开" >&2; exit 1
  fi
  signed "$FABRIC_CSR" fabric-client "$3"
  chmod 644 ./*.crt; chmod 600 ./*.key
  exit 0
fi
leaf gateway          spiffe://idp.test/egress/agentgateway
leaf gateway-readback spiffe://idp.test/egress/agentgateway egress-gateway.idp.test
leaf publisher        spiffe://idp.test/gateway-control/publisher
if [ "${2:-}" = "--ingress" ]; then
  if [ "${3:-}" = "--limiter" ]; then
    leaf gateway-limiter spiffe://idp.test/ingress/gateway-limiter gateway-limiter.idp.test
  fi
else
  leaf gatekeeper       spiffe://idp.test/gatekeeper gatekeeper.idp.test
  leaf gateway-authz    spiffe://idp.test/egress/gateway-authz
  leaf pdp              spiffe://idp.test/gatekeeper/pdp pdp.gatekeeper.idp.test
  leaf provider-signer  spiffe://idp.test/egress/provider-signer provider-signer.idp.test
fi
chmod 644 ./*.crt; chmod 600 ./*.key
