#!/usr/bin/env bash
# 生产 Gatekeeper：给授权库追加 provider_account 类型，并让 login-consent 用上它。
#   migrate_model.sh pre      备份、记下基线、只看不改
#   migrate_model.sh apply    写入新一版模型、原地改 model.json、重启 login-consent、对照基线
#   migrate_model.sh rollback 把上一版模型再写成最新、还原 model.json、重启 login-consent
set -euo pipefail
HERE="$(cd "$(dirname "$(readlink -f "$0")")" && pwd)"
GK=/root/idp/idp-gatekeeper; MODEL=$GK/deploy/openfga/model.json; LC=idp-gatekeeper-login-consent-1
FGA=http://127.0.0.1:58080; STORE=gatekeeper-p22; BRIDGE=http://127.0.0.1:3000
STATE=/root/idp/backups/gw-model-migration; mkdir -p "$STATE"; chmod 700 "$STATE"
envof() { docker inspect "$LC" --format '{{range .Config.Env}}{{println .}}{{end}}' | sed -n "s/^$1=//p"; }
sid() { curl -s $FGA/stores | python3 -c "import json,sys;print([s['id'] for s in json.load(sys.stdin)['stores'] if s['name']=='$STORE'][0])"; }
tuples() { python3 - "$FGA" "$(sid)" <<'PY'
import json, sys, urllib.request
base, sid = sys.argv[1:3]; n, tok, types = 0, '', {}
while True:
    body = {'page_size': 100, **({'continuation_token': tok} if tok else {})}
    with urllib.request.urlopen(urllib.request.Request(f'{base}/stores/{sid}/read', data=json.dumps(body).encode(), headers={'Content-Type': 'application/json'}), timeout=15) as r: d = json.load(r)
    for t in d.get('tuples', []):
        n += 1; k = t['key']['object'].split(':')[0]; types[k] = types.get(k, 0) + 1
    tok = d.get('continuation_token') or ''
    if not tok: break
print(json.dumps({'tuples': n, 'by_object_type': dict(sorted(types.items()))}))
PY
}
ask() { PDP_TOKEN="$(envof PDP_AUTH_TOKEN)" python3 "$HERE/pdp_ask.py" $BRIDGE "$@"; }
baseline() {
  echo "tuples: $(tuples)"
  echo "pdp provider_account.use: $(ask probe-subject probe-tenant provider_account.use provider_account probe)"
  echo "pdp document.viewer (existing type): $(ask probe-subject probe-tenant document.viewer document probe)"
  echo "login page: $(curl -s -m 8 -o /dev/null -w '%{http_code}' https://gk.idp.xyz/login)  oidc discovery: $(curl -s -m 8 -o /dev/null -w '%{http_code}' https://gk.idp.xyz/.well-known/openid-configuration)  admin console: $(curl -s -m 8 -o /dev/null -w '%{http_code}' https://gk.idp.xyz/)"
  echo "login-consent: $(docker inspect $LC -f '{{.State.Status}} since {{.State.StartedAt}}')"
}
restart_lc() {
  local t0; t0=$(date +%s.%N)
  docker restart "$LC" >/dev/null
  for i in $(seq 1 150); do [ "$(curl -s -m 1 -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{}' $BRIDGE/authz/check)" = 401 ] && break; sleep 0.2; done
  echo "login-consent answering again after $(python3 -c "import time;print(round(time.time()-$t0,1))") s"
  sleep 2; docker logs --since 60s "$LC" 2>&1 | grep -E 'ReBAC PDP enabled|openfga bootstrap failed|read openfga model failed' | tail -1 | cut -c1-260
}
case "${1:-}" in
pre)
  TS=$(date +%Y%m%d-%H%M%S)
  docker exec idp-gatekeeper-openfga-postgres-1 pg_dump -U openfga openfga | gzip > "$STATE/openfga-$TS.sql.gz"
  cp -p "$MODEL" "$STATE/model.json.before"
  echo "backup: $(ls -la "$STATE/openfga-$TS.sql.gz" | awk '{print $5, $9}')  model.json sha256 $(sha256sum "$MODEL" | cut -c1-16)"
  baseline | tee "$STATE/baseline.before"
  python3 "$HERE/fga_add_type.py" check $FGA $STORE "$HERE/provider-account.types.json"
  ;;
apply)
  [ -s "$STATE/model.json.before" ] || { echo "先跑 pre" >&2; exit 2; }
  python3 "$HERE/fga_add_type.py" apply $FGA $STORE "$HERE/provider-account.types.json" | tee "$STATE/apply.out"
  python3 - "$MODEL" "$HERE/provider-account.types.json" <<'PY'
import json, sys
p, extra = sys.argv[1], json.load(open(sys.argv[2]))
d = json.load(open(p))
if any(t['type'] == 'provider_account' for t in d['type_definitions']):
    print('model.json already has provider_account')
else:
    d['type_definitions'] += extra
    text = json.dumps(d, indent=2, ensure_ascii=False) + '\n'
    with open(p, 'r+', encoding='utf-8') as f:      # 原地改写：login-consent 挂的是这个文件
        f.seek(0); f.write(text); f.truncate()
    print('model.json updated in place')
PY
  restart_lc
  baseline | tee "$STATE/baseline.after"
  ;;
rollback)
  python3 - $FGA "$(sid)" <<'PY'
import json, sys, urllib.request
base, sid = sys.argv[1:3]
def call(m, u, b=None):
    with urllib.request.urlopen(urllib.request.Request(u, data=json.dumps(b).encode() if b else None, method=m, headers={'Content-Type': 'application/json'}), timeout=15) as r: return json.load(r)
models = call('GET', f'{base}/stores/{sid}/authorization-models?page_size=10')['authorization_models']
prev = next(m for m in models if all(t['type'] != 'provider_account' for t in m['type_definitions']))
body = {'schema_version': prev['schema_version'], 'type_definitions': prev['type_definitions'], **({'conditions': prev['conditions']} if prev.get('conditions') else {})}
print('re-written previous model as', call('POST', f'{base}/stores/{sid}/authorization-models', body)['authorization_model_id'])
PY
  cat "$STATE/model.json.before" > "$MODEL"
  restart_lc; baseline
  ;;
*) echo "pre | apply | rollback" >&2; exit 2;;
esac
