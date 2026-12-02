#!/usr/bin/env python3
"""直接问 PDP 一句：<bridge-url> <subject> <tenant> <action> <type> <id>。令牌取自环境变量 PDP_TOKEN，不打印。"""
import json, os, sys, urllib.request, urllib.error
bridge, sub, tenant, action, rtype, rid = sys.argv[1:7]
body = {'subject': {'id': sub}, 'action': action, 'resource': {'type': rtype, 'id': rid},
        'context': {'tenant_id': tenant, 'contextual_tuples': [{'user': f'user:{sub}', 'relation': 'member', 'object': f'org:{tenant}'}]}}
req = urllib.request.Request(bridge + '/authz/check', data=json.dumps(body).encode(), method='POST',
                             headers={'Content-Type': 'application/json', 'Authorization': 'Bearer ' + os.environ['PDP_TOKEN']})
try:
    with urllib.request.build_opener(urllib.request.ProxyHandler({})).open(req, timeout=10) as r: print(r.status, r.read().decode()[:300])
except urllib.error.HTTPError as e: print(e.code, e.read().decode()[:300])
