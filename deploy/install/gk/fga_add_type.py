#!/usr/bin/env python3
"""给一个正在用的 OpenFGA 授权库追加一版模型：现行模型原样加上 provider_account 类型。只用标准库。

    fga_add_type.py check  <openfga-url> <store-name> <types.json>     只看，不写
    fga_add_type.py apply  <openfga-url> <store-name> <types.json>     写入新一版；类型已在则什么都不做

以库里现行的那一版为底，不以磁盘上的 model.json 为底：写进去的一定是「现在生效的 + 这一个类型」。
OpenFGA 的模型只增不改，旧版本留着；元组不属于哪一版模型，不受影响。
"""
import json, sys, urllib.request, urllib.error

def call(method, url, body=None):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(url, data=data, method=method, headers={'Content-Type': 'application/json'})
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    try:
        with opener.open(req, timeout=15) as r:
            return r.status, json.loads(r.read() or b'{}')
    except urllib.error.HTTPError as e:
        return e.code, {'error': e.read()[:400].decode(errors='replace')}

def main():
    mode, base, store_name, types_path = sys.argv[1:5]
    extra = json.load(open(types_path))
    st, stores = call('GET', f'{base}/stores')
    assert st == 200, stores
    found = [s for s in stores['stores'] if s['name'] == store_name]
    assert len(found) == 1, f'store {store_name!r}: {len(found)} found'
    sid = found[0]['id']
    st, listed = call('GET', f'{base}/stores/{sid}/authorization-models?page_size=1')
    assert st == 200 and listed['authorization_models'], listed
    latest = listed['authorization_models'][0]
    have = [t['type'] for t in latest['type_definitions']]
    add = [t for t in extra if t['type'] not in have]
    print(json.dumps({'store': sid, 'latest_model': latest['id'], 'types': have, 'to_add': [t['type'] for t in add]}))
    if not add:
        print('nothing to add'); return 0
    if mode != 'apply':
        return 0
    body = {'schema_version': latest['schema_version'], 'type_definitions': latest['type_definitions'] + add}
    if latest.get('conditions'):
        body['conditions'] = latest['conditions']
    st, written = call('POST', f'{base}/stores/{sid}/authorization-models', body)
    assert st in (200, 201), written
    new_id = written['authorization_model_id']
    st, again = call('GET', f'{base}/stores/{sid}/authorization-models?page_size=1')
    now = again['authorization_models'][0]
    assert now['id'] == new_id, (now['id'], new_id)
    # 新一版去掉加进去的类型，必须与旧一版逐字相同
    kept = [t for t in now['type_definitions'] if t['type'] in have]
    assert kept == latest['type_definitions'], 'the existing types changed'
    print(json.dumps({'written_model': new_id, 'previous_model': latest['id'], 'types_now': [t['type'] for t in now['type_definitions']]}))
    return 0

if __name__ == '__main__':
    sys.exit(main())
