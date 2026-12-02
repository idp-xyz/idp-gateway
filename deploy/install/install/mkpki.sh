#!/usr/bin/env bash
# 这个池自己的工作负载 CA 和各跳的证书，用 openssl 现做。照 idp-gateway 仓库 tests/acceptance/blackbox/pki.py
# 的样子：P-256，身份是 subjectAltName 里的 URI，服务端证书另带 DNS 名，CN 是文件名。
#   mkpki.sh <目录>        CA 已在就不重做；叶子证书缺哪张补哪张（补要用 CA 私钥）
# CA 私钥留在 <目录>/ca.key（0600）：补证书、一年后重签叶子证书要用。
set -euo pipefail
D="$1"; umask 077; mkdir -p "$D"; cd "$D"
if [ ! -s ca.crt ]; then
  openssl ecparam -name prime256v1 -genkey -noout -out ca.key
  openssl req -x509 -new -key ca.key -sha256 -days 1825 -subj "/CN=IDP Gateway pool workload CA" \
    -addext "basicConstraints=critical,CA:TRUE,pathlen:0" -addext "keyUsage=critical,digitalSignature,keyCertSign,cRLSign" -out ca.crt
  echo "pki: 新做了 CA"
fi
leaf() { # 文件名 URI DNS名(可空)
  local name="$1" uri="$2" dns="${3:-}" san eku
  [ -s "$name.crt" ] && return 0
  san="URI:$uri"; eku=clientAuth
  [ -n "$dns" ] && { san="$san,DNS:$dns"; eku=serverAuth; }
  openssl ecparam -name prime256v1 -genkey -noout | openssl pkcs8 -topk8 -nocrypt -out "$name.key"
  openssl req -new -key "$name.key" -subj "/CN=$name" -out "$name.csr"
  printf 'basicConstraints=critical,CA:FALSE\nsubjectAltName=%s\nextendedKeyUsage=%s\n' "$san" "$eku" > "$name.ext"
  openssl x509 -req -in "$name.csr" -CA ca.crt -CAkey ca.key -CAcreateserial -sha256 -days 365 -extfile "$name.ext" -out "$name.crt" 2>/dev/null
  rm -f "$name.csr" "$name.ext"
  echo "pki: 签了 $name，到期 $(openssl x509 -in "$name.crt" -noout -enddate | cut -d= -f2)"
}
leaf gateway          spiffe://idp.test/egress/agentgateway
leaf gateway-readback spiffe://idp.test/egress/agentgateway egress-gateway.idp.test
leaf publisher        spiffe://idp.test/gateway-control/publisher
leaf gatekeeper       spiffe://idp.test/gatekeeper gatekeeper.idp.test
leaf gateway-authz    spiffe://idp.test/egress/gateway-authz
leaf pdp              spiffe://idp.test/gatekeeper/pdp pdp.gatekeeper.idp.test
leaf provider-signer  spiffe://idp.test/egress/provider-signer provider-signer.idp.test
chmod 644 ./*.crt; chmod 600 ./*.key
