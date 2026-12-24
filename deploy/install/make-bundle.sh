#!/usr/bin/env bash
# 装机包：从一个提交的干净导出里编出五个池用的二进制（gateway-fabric 是接 API Fabric 的出站池要的，不接的池不用它）和运维控制台用的三个
# （gateway-console、gateway-logd、gateway-alert，放在 ops/bin/，不进池的 bin/），再加控制台页面（console/ 里 npm ci 加 npm run build，放在 ops/ui/），
# 连同安装脚本、compose 文件和承运商配置放进一个目录，拷到机器上用。
#   make-bundle.sh <目标目录> [<提交，默认 HEAD>] [--with-local-overlay]
# 整包只来自这一个提交（含 deploy/install 自己），不取工作区：包里的二进制和文件对得上 SOURCE 写的那个提交。
# --with-local-overlay：把只供本机演练的 pdp-mtls.local.yml 也放进去；装真机不要。
# 页面要 node 和 npm（npm ci 读 package-lock.json，同一个提交同样的输入得到同样的字节：2026-12-03 构建两遍逐字节相同）。
# 机器上没有 node：CONSOLE_DIST=<别处构建好的 dist 目录> 直接用它，包里就不再来自这一个提交，SOURCE 的写法不变，只用于试这个脚本本身。
# 测试用（第一次提交之前）：BUNDLE_FROM_WORKTREE_PATHS="deploy/install"（空格分隔）把这些路径从工作区盖到导出上。
#   这样出的包不再只来自那个提交，SOURCE 的写法没有变，只用于试这个脚本本身。
set -euo pipefail
OUT=""; REV=HEAD; LOCAL=0; n=0
for a in "$@"; do
  case "$a" in
    --with-local-overlay) LOCAL=1;;
    *) n=$((n+1)); case $n in 1) OUT="$a";; 2) REV="$a";; *) echo "多余的参数 $a" >&2; exit 2;; esac;;
  esac
done
[ -n "$OUT" ] || { echo "用法：$0 <目标目录> [<提交>] [--with-local-overlay]" >&2; exit 2; }
if [ -e "$OUT" ] && [ -n "$(ls -A "$OUT" 2>/dev/null)" ]; then echo "$OUT 已存在且不空" >&2; exit 1; fi

GO="${GO:-go}"
command -v "$GO" >/dev/null 2>&1 || { [ -x /usr/local/go/bin/go ] && GO=/usr/local/go/bin/go; }
command -v "$GO" >/dev/null 2>&1 || [ -x "$GO" ] || { echo "找不到 go（可用 GO=... 指定）" >&2; exit 1; }

REPO="$(git -C "$(dirname "$(readlink -f "$0")")" rev-parse --show-toplevel)"
SHORT="$(git -C "$REPO" rev-parse --short "$REV")"
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
SRC="$TMP/src"; mkdir -p "$SRC"
git -C "$REPO" archive "$REV" | tar -x -C "$SRC"
for p in ${BUNDLE_FROM_WORKTREE_PATHS:-}; do
  rm -rf "${SRC:?}/$p"; mkdir -p "$(dirname "$SRC/$p")"; cp -a "$REPO/$p" "$SRC/$p"
done

B="$(mkdir -p "$OUT" && cd "$OUT" && pwd)"
mkdir -p "$B"/{bin,compose,install,gk,providers,ops/bin,ops/ui,ops/compose,ops/nginx}
# 静态链接、去掉构建路径：同一个提交在哪台机器上编出来都一样。
for c in gateway-control gateway-authz provider-signer gateway-limiter gateway-fabric; do
  ( cd "$SRC" && CGO_ENABLED=0 "$GO" build -trimpath -o "$B/bin/$c" "./cmd/$c" )
done

# 运维控制台的三个二进制：同样静态链接、去掉构建路径。不放进 bin/：install.sh layout 把 bin/ 整个拷进每个池的根。
for c in gateway-console gateway-logd gateway-alert; do
  ( cd "$SRC" && CGO_ENABLED=0 "$GO" build -trimpath -o "$B/ops/bin/$c" "./cmd/$c" )
done
# 控制台页面。npm ci 只认锁文件、不跑安装脚本；--prefer-offline 让有缓存时不联网。
if [ -n "${CONSOLE_DIST:-}" ]; then
  [ -s "$CONSOLE_DIST/index.html" ] || { echo "CONSOLE_DIST $CONSOLE_DIST 里没有 index.html" >&2; exit 1; }
  cp -r "$CONSOLE_DIST/." "$B/ops/ui/"
else
  command -v npm >/dev/null 2>&1 || { echo "找不到 npm：页面要在 console/ 里构建（或用 CONSOLE_DIST=<已构建的 dist>）" >&2; exit 1; }
  ( cd "$SRC/console" && npm ci --ignore-scripts --no-audit --no-fund --prefer-offline >/dev/null && npm run build >/dev/null )
  cp -r "$SRC/console/dist/." "$B/ops/ui/"
fi

D="$SRC/deploy"
for f in compose.yml gateway-authz.yml jwks.yml provider-signer.yml front.nginx.conf pin-egress.sh; do cp -p "$D/compose/$f" "$B/compose/"; done
# 两个单元的原件也带上：mkunits.py 要读它们，带上了在机器上就能直接生成，不必另拷。
for f in idp-gateway-pool.service idp-gateway-pool-keep.service; do cp -p "$D/compose/$f" "$B/compose/"; done
for f in pdp-mtls.yml pdp-mtls.nginx.conf.in gateway-limiter.yml gateway-authz-fabric.yml gateway-authz-fabric-sfintl.yml gateway-authz-ops.yml gateway-limiter-ops.yml logging.yml logging-otlp.yml logging-otlp-none.yml otlp-env.yml logging-limiter.yml logging-authz.yml; do cp -p "$D/install/compose/$f" "$B/compose/"; done
# 运维控制台：登录代理的 compose 与配置、宿主机 nginx 的片段、ops.env 的样子。它们不进 compose/（那里的文件 install.sh 拷进每个池）。
for f in oauth2-proxy.yml oauth2-proxy.yaml; do cp -p "$D/install/compose/$f" "$B/ops/compose/"; done
for f in nginx-ops-zone.example.conf nginx-ops-location.example.conf; do cp -p "$D/install/$f" "$B/ops/nginx/"; done
cp -p "$D/install/ops.env.example" "$B/ops/"
[ "$LOCAL" = 1 ] && cp -p "$D/install/compose/pdp-mtls.local.yml" "$B/compose/"
# 只拷普通文件：工作区盖上来的目录里可能有 __pycache__，cp 遇到目录会以非零退出，set -e 下包就只做了一半。
find "$D/install/install" -maxdepth 1 -type f -exec cp -p {} "$B/install/" \;
cp -p "$D/install/mkunits.py" "$B/install/"
cp -p "$D/install/app.example.json" "$B/"
find "$D/install/gk" -maxdepth 1 -type f -exec cp -p {} "$B/gk/" \;
cp -p "$SRC/tests/integration/gatekeeper/provider-account.types.json" "$B/gk/"
cp -p "$D/providers/wanbexpress/agentgateway.yaml" "$B/providers/agentgateway.yaml"
cp -p "$D/providers/wanbexpress/policy.example.json" "$B/providers/policy.example.json"
cp -p "$D/providers/sfintl/agentgateway.yaml" "$B/providers/sfintl.agentgateway.yaml"
cp -p "$D/providers/sfintl/policy.example.json" "$B/providers/sfintl.policy.example.json"
# gateway-fabric 的目录（pool-base 的样子）和 agentgateway 的锁文件。锁文件在，二进制不带：install.sh fabric 按锁文件里的
# 路径和 SHA-256 从池在用的镜像里取（一百多兆，镜像就在机器上）。
cp -p "$D/providers/wanbexpress/compile-spec.json" "$B/providers/wanbexpress.compile-spec.json"
cp -p "$D/providers/sfintl/compile-spec.json" "$B/providers/sfintl.compile-spec.json"
cp -p "$SRC/deploy/agentgateway/agentgateway.lock.json" "$B/providers/agentgateway.lock.json"

echo "built from idp-gateway $SHORT (git archive), $(date -u +%Y-%m-%dT%H:%M:%SZ)" > "$B/SOURCE"
# SHA256SUMS 不含它自己；排序固定，拷到机器上后 sha256sum -c 对得上。
( cd "$B" && find . -type f ! -name SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > SHA256SUMS )
echo "包：$B，$(find "$B" -type f | wc -l) 个文件"
