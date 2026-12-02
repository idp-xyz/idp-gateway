#!/usr/bin/env python3
"""Gatekeeper 里网关要用的数据：一个租户、一个 M2M 客户端（只登记受众 idp-egress-gateway）、账户上的两条授权关系。只用标准库。

    ADMIN_API_KEY=... gk_data.py <bridge-url> <token-url> <state-file> <tenant-slug> <tenant-name> <client-name> <account> [<account>...]

可以重复跑：state 文件里记着的租户和客户端还在就不再建。客户端密钥只在创建时返回一次，只写进 state 文件（0600）。
不打印任何密钥。
"""
import base64, json, os, sys, urllib.request, urllib.parse, urllib.error

AUD = 'idp-egress-gateway'
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

def call(method, url, body=None, headers=None, form=None):
    data, h = None, dict(headers or {})
    if body is not None: data = json.dumps(body).encode(); h['Content-Type'] = 'application/json'
    if form is not None: data = urllib.parse.urlencode(form).encode(); h['Content-Type'] = 'application/x-www-form-urlencoded'
    try:
        with opener.open(urllib.request.Request(url, data=data, method=method, headers=h), timeout=15) as r: raw, st = r.read(), r.status
    except urllib.error.HTTPError as e: raw, st = e.read(), e.code
    try: return st, json.loads(raw)
    except ValueError: return st, raw[:300].decode(errors='replace')

def main():
    bridge, token_url, state_path, slug, tname, cname, *accounts = sys.argv[1:]
    key = os.environ['ADMIN_API_KEY']
    admin = lambda m, p, b=None: call(m, bridge + '/admin/api' + p, b, {'X-Admin-Key': key})
    state = json.load(open(state_path)) if os.path.exists(state_path) else {}
    def save():
        fd = os.open(state_path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        with os.fdopen(fd, 'w') as f: json.dump(state, f, indent=1)
    if not state.get('tenant_id') or admin('GET', f"/tenants/{state['tenant_id']}")[0] != 200:
        st, t = admin('POST', '/tenants', {'slug': slug, 'name': tname})
        assert st in (200, 201), (st, t)
        state = {'tenant_id': t['id'], 'tenant_slug': slug}; save()
    tid = state['tenant_id']
    def token(aud):
        c = state['client']
        basic = base64.b64encode(f"{c['client_id']}:{c['client_secret']}".encode()).decode()
        st, b = call('POST', token_url, form={'grant_type': 'client_credentials', **({'audience': aud} if aud else {})}, headers={'Authorization': 'Basic ' + basic})
        if st != 200: return st, (b.get('error') if isinstance(b, dict) else None)
        p = b['access_token'].split('.')[1]; p += '=' * (-len(p) % 4)
        claims = json.loads(base64.urlsafe_b64decode(p))
        return st, {k: claims.get(k) for k in ('iss', 'aud', 'tenant_id')} | {'sub_is_client_id': claims.get('sub') == c['client_id']}
    if not state.get('client') or token(None)[0] != 200:
        st, c = admin('POST', f'/tenants/{tid}/m2m-clients', {'name': cname})
        assert st in (200, 201), (st, c)
        state['client'] = {'client_id': c['client_id'], 'client_secret': c['client_secret']}; save()
    cid = state['client']['client_id']
    st, _ = admin('PATCH', f'/applications/oauth/{cid}', {'audience': [AUD]})
    assert st == 200, st
    st, view = admin('GET', f'/applications/oauth/{cid}')
    assert st == 200 and view.get('audience') == [AUD], view.get('audience') if isinstance(view, dict) else view
    report = {'tenant_id': tid, 'client_id': cid, 'registered_audience': view['audience'],
              'token_for_egress': token(AUD), 'token_for_bip_api': token('bip-api')}
    tuples = {}
    for account in accounts:
        obj = f'provider_account:{account}'
        want = {(f'org:{tid}', 'org', obj), (f'user:{cid}', 'caller', obj)}
        st, page = admin('GET', '/authz/tuples?page_size=100&object=' + urllib.parse.quote(obj))
        have = set()
        if st == 200:
            for item in page.get('tuples') or []:
                k = item.get('key', item); have.add((k['user'], k['relation'], k['object']))
        wrote = []
        for u, r, o in sorted(want - have):
            st, b = admin('POST', '/authz/tuples', {'user': u, 'relation': r, 'object': o})
            wrote.append((r, st, None if st == 200 else b))
        tuples[account] = {'had': len(have & want), 'wrote': wrote, 'unexpected': sorted(have - want)}
    report['tuples'] = tuples
    print(json.dumps(report, indent=1, ensure_ascii=False))

if __name__ == '__main__':
    main()
