#!/usr/bin/env python3
"""顺丰国际的应用文件：把沙箱凭证文件写成 gateway-authz --sf-openapi-apps 读的样子。
    mkapps.py <凭证文件> <账户标识> <token-endpoint> <输出文件>      不打印内容"""
import json, os, sys
src, account, endpoint, dst = sys.argv[1:5]
e = json.load(open(src)); assert set(e) == {'app_key', 'app_secret', 'encoding_aes_key', 'api_username'}, sorted(e)
doc = {f'gatekeeper:sfintl-test/{account}': {'token_endpoint': endpoint, 'app_key': e['app_key'], 'app_secret': e['app_secret'],
                                             'encoding_aes_key': e['encoding_aes_key'], 'key_version': '1'}}
tmp = dst + '.tmp'
fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
with os.fdopen(fd, 'w') as f: json.dump(doc, f)
os.replace(tmp, dst)
print('written', dst)
