#!/usr/bin/env python3
"""登记表：把一家或几家的样例合成一份，填上一个租户、一个客户端，每家一个账户。
    mkpolicy.py <tenant-id> <client-id> <version> <policy.example.json>=<account> [<policy.example.json>=<account> ...]
顶层的 enforce_tls_upstream：有一家是 false 就是 false（万邦沙箱只有明文 HTTP）。gateway-authz 的请求路径不读这个字段。"""
import json, sys
tenant, client, version, *pairs = sys.argv[1:]
out, rows, tls, providers = None, [], True, []
for pair in pairs:
    path, account = pair.rsplit('=', 1)
    d = json.load(open(path))
    if out is None: out = {k: v for k, v in d.items() if k != 'registered_operations'}
    for k in ('default_decision', 'allow_request_redirects', 'gateway_may_retry_non_idempotent'):
        assert d[k] == out[k], (k, path)
    tls = tls and d['enforce_tls_upstream']
    for row in d['registered_operations']:
        row['allowed_tenants'] = [tenant]; row['accounts_by_tenant'] = {tenant: [account]}; row['allowed_service_ids'] = [client]
        rows.append(row)
        if row['provider_id'] not in providers: providers.append(row['provider_id'])
ids = [r['route_id'] for r in rows]; assert len(ids) == len(set(ids)), 'duplicate route_id'
out.update(version=version, enforce_tls_upstream=tls, registered_operations=rows,
           notes='Sandbox registrations for ' + ', '.join(providers) + ': one tenant, one client, one account per provider. Filled from the examples under deploy/providers/.')
text = json.dumps(out, indent=1)
assert not any(p in text for p in ('TENANT-ID-', 'CLIENT-ID-', 'account-blue', 'account-green'))
print(text)
