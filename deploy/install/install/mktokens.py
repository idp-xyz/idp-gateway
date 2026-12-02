#!/usr/bin/env python3
"""开发者令牌表：把 {"account","token"} 的沙箱凭证文件写成 gateway-authz 读的样子。 mktokens.py <凭证文件> <账户标识> <输出文件>；不打印内容。"""
import json, os, sys
src, account, dst = sys.argv[1:4]
e = json.load(open(src)); assert set(e) == {'account', 'token'}
fd = os.open(dst, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
with os.fdopen(fd, 'w') as f: json.dump({f'gatekeeper:wanbexpress-test/{account}': {'account': e['account'], 'token': e['token']}}, f)
print('written', dst)
