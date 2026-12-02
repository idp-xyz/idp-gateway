#!/usr/bin/env python3
"""顺丰国际冒烟：<token-url> <gateway-base-url> <Host> <gk-state.json> <account>
一笔查询（IECS_QUERY_AGENTNO），查一个不存在的单号：不建单、不取消。能看到承运商解密后的业务应答，就说明
令牌、放行、取承运商访问令牌、加密签名、到沙箱、解密这一整条都通了。不打印令牌和应用密钥。"""
import base64, json, secrets, sys, time, urllib.request, urllib.parse, urllib.error
token_url, base, host, state_path, account = sys.argv[1:6]
c = json.load(open(state_path))['client']
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
basic = base64.b64encode(f"{c['client_id']}:{c['client_secret']}".encode()).decode()
with opener.open(urllib.request.Request(token_url, data=urllib.parse.urlencode({'grant_type': 'client_credentials', 'audience': 'idp-egress-gateway'}).encode(),
                 headers={'Authorization': 'Basic ' + basic, 'Content-Type': 'application/x-www-form-urlencoded'}), timeout=15) as r: tok = json.loads(r.read())['access_token']
def post(path, body, tok=tok, acct=account):
    h = {'Host': host, 'Content-Type': 'application/json'}
    if tok: h['Authorization'] = 'Bearer ' + tok
    if acct: h['x-provider-account'] = acct
    t0 = time.monotonic()
    try:
        with opener.open(urllib.request.Request(base + path, data=json.dumps(body).encode(), headers=h, method='POST'), timeout=20) as r: st, raw = r.status, r.read()
    except urllib.error.HTTPError as e: st, raw = e.code, e.read()
    ms = round((time.monotonic() - t0) * 1000)
    try: b = json.loads(raw)
    except ValueError: return st, ms, raw[:160].decode(errors='replace')
    def shape(x, depth=0):
        if isinstance(x, dict): return {k: (shape(v, depth + 1) if depth < 3 else '…') for k, v in x.items()}
        if isinstance(x, list): return [shape(v, depth + 1) for v in x[:2]]
        return x if isinstance(x, (bool, int, float)) or x is None or len(str(x)) <= 60 else str(x)[:60] + '…'
    return st, ms, shape(b)
order = 'IDPGW-SMOKE-' + secrets.token_hex(4).upper()
body = {'service': 'WaybillService', 'waybillList': [{'orderNo': order, 'sfWaybillNo': 'SF000000000000'}]}
Q = '/providers/sfintl/v1/agent-number-queries'
print('1 no token           ->', post(Q, body, tok=None)[:3])
print('2 query unknown order->', post(Q, body))
print('3 other account      ->', post(Q, body, acct='someone-elses-account')[:3])
print('4 deeper path        ->', post(Q + '/x', body)[:3])
