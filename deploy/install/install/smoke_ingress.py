#!/usr/bin/env python3
"""入口池冒烟：<token-url> <入口的基址> <Host> <调用方凭据.json> <受众> <后端前缀> [<另一个受众的凭据.json> <它的受众>]
对着替身应用的三条路由。不打印令牌。"""
import base64, json, sys, time, urllib.request, urllib.parse, urllib.error
token_url, base, host, state_path, aud, prefix, *other = sys.argv[1:]
op = urllib.request.build_opener(urllib.request.ProxyHandler({}))
def token(path, audience):
    c = json.load(open(path))['client']
    basic = base64.b64encode(f"{c['client_id']}:{c['client_secret']}".encode()).decode()
    req = urllib.request.Request(token_url, data=urllib.parse.urlencode({'grant_type': 'client_credentials', 'audience': audience}).encode(),
                                 headers={'Authorization': 'Basic ' + basic, 'Content-Type': 'application/x-www-form-urlencoded'})
    with op.open(req, timeout=15) as r: return json.loads(r.read())['access_token']
def call(method, path, tok=None, body=None):
    h = {'Host': host}
    if tok: h['Authorization'] = 'Bearer ' + tok
    data = None
    if body is not None: data = json.dumps(body).encode(); h['Content-Type'] = 'application/json'
    t0 = time.monotonic()
    try:
        with op.open(urllib.request.Request(base + path, data=data, headers=h, method=method), timeout=15) as r: st, raw = r.status, r.read()
    except urllib.error.HTTPError as e: st, raw = e.code, e.read()
    except Exception as e: return type(e).__name__, 0, ''
    return st, round((time.monotonic() - t0) * 1000), raw[:60].decode(errors='replace').strip()
T = token(state_path, aud)
print('token issued for', aud)
for label, r in (('1 no token', call('GET', f'/{prefix}/v1/echo')),
                 ('2 valid token, exact route', call('GET', f'/{prefix}/v1/echo', T)),
                 ('3 valid token, template route', call('GET', f'/{prefix}/v1/items/42', T)),
                 ('4 valid token, POST trailing slash', call('POST', f'/{prefix}/v1/items/', T, {'name': 'x' * 500})),
                 ('5 dot segment', call('GET', f'/{prefix}/v1/items/..', T)),
                 ('6 encoded slash', call('GET', f'/{prefix}/v1/items/a%2Fb', T)),
                 ('7 method not registered', call('DELETE', f'/{prefix}/v1/items/42', T)),
                 ('8 prefix not registered', call('GET', '/nosuch/v1/echo', T)),
                 ('9 prefix without slash', call('GET', f'/{prefix}', T))):
    print(f'{label:36} -> {r}')
if other:
    print(f'{"10 token for another audience":36} -> {call("GET", f"/{prefix}/v1/echo", token(other[0], other[1]))}')
