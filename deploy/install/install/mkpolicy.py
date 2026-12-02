#!/usr/bin/env python3
"""登记表：把一家承运商的样例填上一个租户、一个或几个客户端、一个账户。
    mkpolicy.py <tenant-id> <client-id>[,<client-id>...] <version> <policy.example.json> <account>
客户端用逗号分开，不许空项和重复；每一行的 allowed_service_ids 就是它们，次序照给的。
enforce_tls_upstream 和其余顶层字段照样例写的（万邦沙箱只有明文 HTTP，样例里是 false）。gateway-authz 的请求路径不读这个字段。"""
import json, sys
tenant, clients, version, path, account = sys.argv[1:]
ids = clients.split(',')
assert all(ids), '客户端里有空项'
assert len(ids) == len(set(ids)), '客户端有重复'
d = json.load(open(path))
rows = d.pop('registered_operations')
for row in rows:
    row['allowed_tenants'] = [tenant]; row['accounts_by_tenant'] = {tenant: [account]}; row['allowed_service_ids'] = list(ids)
route_ids = [r['route_id'] for r in rows]; assert len(route_ids) == len(set(route_ids)), 'duplicate route_id'
providers = sorted({r['provider_id'] for r in rows})
d.update(version=version, registered_operations=rows,
         notes='Sandbox registrations for ' + ', '.join(providers) + ': one tenant, ' + str(len(ids)) + ' client(s), one account. Filled from the example under deploy/providers/.')
text = json.dumps(d, indent=1)
assert not any(p in text for p in ('TENANT-ID-', 'CLIENT-ID-', 'account-blue', 'account-green'))
print(text)
