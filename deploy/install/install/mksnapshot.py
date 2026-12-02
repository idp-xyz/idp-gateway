#!/usr/bin/env python3
"""池的快照：万邦那份手写配置，换上本机的签发者和调用方用的名字；给了顺丰国际那份，就把它的四条路由并进来。
    mksnapshot.py <输出> <issuer> <caller-host> <wanbexpress.yaml> [<sfintl.yaml>]
两份文件 config、gateways 相同，frontendPolicies 只差访问日志里两个取承运商单号的表达式；并在一起时按路径前缀分开取。"""
import re, sys
dst, issuer, host, wanb, *rest = sys.argv[1:]
def load(path):
    text = open(path, encoding='utf-8').read()
    for old, new, times in (('      issuer: http://127.0.0.1:27621\n', f'      issuer: {issuer}\n', 1),
                            ('  hostnames: ["egress-api.idp.test"]\n', f'  hostnames: ["{host}"]\n', 4)):
        assert text.count(old) == times, (path, old, text.count(old)); text = text.replace(old, new)
    return text
def routes(text):
    head, body = text.split('\nroutes:\n', 1)
    items, cur = [], None
    for line in body.splitlines(keepends=True):
        if line.startswith('- name: '): cur = [line]; items.append(cur)
        else: (cur if cur is not None else items.append([line]) or items[-1]).append(line) if cur is not None else None
    return head, {i[0][8:].strip(): ''.join(i) for i in items}
def logexpr(text, key):
    m = re.search(rf"^      {key}: '(.*)'\n", text, re.M); assert m, key
    return m.group(0), m.group(1)
w = load(wanb)
if rest:
    s = load(rest[0])
    whead, wr = routes(w); shead, sr = routes(s)
    strip = lambda t: [l for l in t.splitlines() if l.strip() and not l.lstrip().startswith('#')]
    same = lambda a, b: [l for l in strip(a) if 'provider_reference_id:' not in l and 'provider_request_id:' not in l] == [l for l in strip(b) if 'provider_reference_id:' not in l and 'provider_request_id:' not in l]
    assert same(whead, shead), 'the two files differ outside the routes by more than the two access-log expressions'
    for key in ('provider_reference_id', 'provider_request_id'):
        wl, we = logexpr(whead, key); _, se = logexpr(shead, key)
        whead = whead.replace(wl, f"      {key}: 'request.path.startsWith(\"/providers/sfintl/\") ? ({se}) : ({we})'\n")
    assert list(wr)[-1] == 'read-back' and list(sr)[-1] == 'read-back' and wr['read-back'] == sr['read-back']
    names = [n for n in wr if n != 'read-back'] + [n for n in sr if n != 'read-back']
    assert len(names) == len(set(names))
    merged = {**{n: wr[n] for n in wr if n != 'read-back'}, **{n: sr[n] for n in sr if n != 'read-back'}, 'read-back': wr['read-back']}
    w = whead + '\nroutes:\n' + ''.join(merged.values())
open(dst, 'w', encoding='utf-8').write(w)
print('snapshot:', dst, 'routes:', re.findall(r'^- name: (\S+)', w, re.M))
