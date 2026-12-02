#!/usr/bin/env python3
"""冒烟：<token-url> <gateway-base-url> <Host> <gk-state.json> <account> [--insecure-skip-none]
不带令牌、带别的受众的令牌、带网关受众的令牌各打一笔 whoami（只读），再打一笔登记表外的路径。不打印令牌和承运商的账号。"""
import base64, json, sys, time, urllib.request, urllib.parse, urllib.error, http.client
token_url, base, host, state_path, account = sys.argv[1:6]
c = json.load(open(state_path))['client']
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
def token(aud):
    basic = base64.b64encode(f"{c['client_id']}:{c['client_secret']}".encode()).decode()
    data = urllib.parse.urlencode({'grant_type': 'client_credentials', **({'audience': aud} if aud else {})}).encode()
    try:
        with opener.open(urllib.request.Request(token_url, data=data, headers={'Authorization': 'Basic ' + basic, 'Content-Type': 'application/x-www-form-urlencoded'}), timeout=15) as r:
            return json.loads(r.read())['access_token']
    except urllib.error.HTTPError as e:
        return None
def get(path, tok, acct=account):
    h = {'Host': host}
    if tok: h['Authorization'] = 'Bearer ' + tok
    if acct: h['x-provider-account'] = acct
    t0 = time.monotonic()
    try:
        with opener.open(urllib.request.Request(base + path, headers=h), timeout=20) as r: st, hdr, raw = r.status, r.headers, r.read()
    except urllib.error.HTTPError as e: st, hdr, raw = e.code, e.headers, e.read()
    ms = round((time.monotonic() - t0) * 1000)
    try: body = json.loads(raw)
    except ValueError: body = raw[:120].decode(errors='replace')
    shown = body
    if isinstance(body, dict):
        if 'Succeeded' in body: shown = {'Succeeded': body.get('Succeeded'), 'Data': '<%d fields>' % len(body['Data']) if isinstance(body.get('Data'), dict) else body.get('Data'), 'Error': body.get('Error')}
        else: shown = {k: body[k] for k in ('result', 'reason_code', 'error', 'message') if k in body} or list(body)[:6]
    return st, ms, shown, hdr.get('x-idp-decision-id')
W = '/providers/wanbexpress/v1/whoami'
good = token('idp-egress-gateway')
print('token for idp-egress-gateway issued:', bool(good))
print('1 no token            ->', get(W, None)[:3])
print('2 token, no audience  ->', get(W, token(None))[:3])
print('3 token, right aud    ->', get(W, good))
print('4 other account       ->', get(W, good, 'someone-elses-account')[:3])
print('5 unregistered path   ->', get('/providers/wanbexpress/v1/other', good)[:3])
