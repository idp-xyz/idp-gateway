#!/usr/bin/env python3
"""池的快照：一家承运商那份手写配置，换上本机的签发者和调用方用的名字。一个池只带一家（ADR-0020 决定 4）。
    mksnapshot.py <输出> <issuer> <caller-host> <agentgateway.yaml>"""
import re, sys
dst, issuer, host, src = sys.argv[1:]
text = open(src, encoding='utf-8').read()
for old, new, times in (('      issuer: http://127.0.0.1:27621\n', f'      issuer: {issuer}\n', 1),
                        ('  hostnames: ["egress-api.idp.test"]\n', f'  hostnames: ["{host}"]\n', 4)):
    assert text.count(old) == times, (src, old, text.count(old)); text = text.replace(old, new)
open(dst, 'w', encoding='utf-8').write(text)
print('snapshot:', dst, 'routes:', re.findall(r'^- name: (\S+)', text, re.M))
