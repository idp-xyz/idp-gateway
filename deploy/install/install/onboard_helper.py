#!/usr/bin/env python3
"""替控制台建客户账号的程序（docs/adr/ADR-0044.md 决定 3；systemd 单元 idp-gateway-ops-onboard@.service，由同名的 .socket 按连接起）。
缺省没有它；ops.env 写了 ONBOARD_AUDIENCES 才生成单元，装不装由所有者定。只用标准库。

    onboard_helper.py --key-file <文件> --admin-url URL --token-url URL --made-file <文件> --peer-user <控制台的账号>
                      --audience 受众 [--audience …] [--tenant ID=名字 …] [--new-tenants] [--callers-file <名单>]

管理密钥能改所有组织的所有客户端，控制台是对着浏览器的服务，不该拿着它。所以密钥只在这里，这里只肯做一件事：
  - 只在 --tenant 写明的组织，和它自己以前建的组织（--made-file）里建；--new-tenants 时可以新建一个组织，新组织里什么也没有，读不到别人的东西；
  - 只登记 --audience 写明的受众；不改、不删已有的任何东西（自己刚建、没建成的那一个除外：密钥没有交出去，留着也没有人能用）；
  - 只听 --peer-user 的进程（SO_PEERCRED），一个连接一件事。
从标准输入（那条连接）读一行 JSON，答一行 JSON。客户端密钥只在这一行应答里，不写文件，不进日志。

    {"v":1,"op":"list"}                                   → {"result":"ok","tenants":[{"id","name"}],"new_tenants":true}
    {"v":1,"op":"create","tenant":ID 或 "new_tenant":名字,"name":…,"audiences":[…]}
        → {"result":"created","tenant_id","tenant_name","client_id","client_secret","audiences"[,"listed":false]}
          {"result":"refused","error":码,"detail":一句话}      什么也没建
          {"result":"failed","error":"not_created" 或 "maybe_created","detail":一句话}
"""
import argparse, contextlib, fcntl, importlib.util, io, json, os, pwd, re, secrets, socket, struct, sys, types

MAX_REQUEST = 16 << 10
HERE = os.path.dirname(os.path.abspath(__file__))
ERRORS = ('bad_request', 'tenant_not_allowed', 'tenant_exists', 'tenant_missing', 'audience_not_allowed', 'name_taken', 'onboard_refused', 'not_created', 'maybe_created')


def load(name):
    """-I 时脚本自己的目录不在 sys.path 里，按文件装。装在一起，或者从仓库里直接跑。"""
    for folder in (HERE, os.path.join(HERE, '..', 'gk')):
        path = os.path.join(folder, name + '.py')
        if os.path.isfile(path):
            spec = importlib.util.spec_from_file_location(name, path)
            module = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(module)
            return module
    raise RuntimeError(f'{name}.py is not next to this script')


oc, export = load('onboard_client'), load('callers_export')


class Admin(oc.Admin):
    """记住「建客户端」那一个请求发没发出去：没发出去的失败就是没建，发出去了没得到应答才是不知道。"""
    sent = False

    def __call__(self, method, path, body=None):
        self.sent = self.sent or (method == 'POST' and path.endswith('/m2m-clients'))
        return super().__call__(method, path, body)


class No(Exception):
    def __init__(self, code, detail=''):
        super().__init__(detail)
        self.code = code


def made(path):
    try:
        with open(path, encoding='utf-8') as f: rows = json.load(f)
    except FileNotFoundError:
        return {}
    return {r['id']: r['name'] for r in rows}


def allowed(a):
    return {**dict(a.tenant), **made(a.made_file)}


def same(x, y):
    return ' '.join(x.split()).casefold() == ' '.join(y.split()).casefold()


def new_tenant(a, adm, name):
    """建一个新组织。Gatekeeper 建组织是按标识（slug）写入：标识已有就改那一个、并把它还回来。所以标识用随机的，还要核对还回来的不是原来就有的。"""
    for tid, known in made(a.made_file).items():
        if same(known, name): return tid, known  # 上次建了组织、客户端没建成：接着用
    got = adm.need('列组织', adm('GET', '/tenants'), (200,))
    have = (got or {}).get('tenants') or []
    if any(same(str(t.get('name', '')), name) for t in have):
        raise No('tenant_exists')
    slug = 'gw-customer-' + secrets.token_hex(6)
    if any(t.get('slug') == slug for t in have): raise oc.Failed('随机的标识重复了，再试一次')
    t = adm.need('建组织', adm('POST', '/tenants', {'slug': slug, 'name': name}), (200, 201)) or {}
    tid = t.get('id')
    if not isinstance(tid, str) or not oc.ID_RE.match(tid) or t.get('slug') != slug or any(x.get('id') == tid for x in have):
        raise oc.Failed('建组织的应答不对，不往下做')
    rows = [{'id': i, 'name': n} for i, n in {**made(a.made_file), tid: name}.items()]
    oc.write_atomic(a.made_file, json.dumps(rows, ensure_ascii=False, indent=1) + '\n', 0o600)
    return tid, name


def add_caller(a, cid, name, tenant_name):
    """名单是每天重新导出的；先把这一个加进去，调用方页马上认得它。加不成不算失败，明天导出就有了。"""
    try:
        with open(a.callers_file, encoding='utf-8') as f: doc = json.load(f)
        doc['callers'] = [c for c in doc['callers'] if c['subject'] != cid] + [{'subject': cid, 'name': name, 'tenant_name': tenant_name, 'kind': 'external'}]
        oc.write_atomic(a.callers_file, json.dumps(doc, indent=1, ensure_ascii=False) + '\n')
        return True
    except (OSError, ValueError, KeyError, TypeError):
        return False


def create(a, ask):
    name, auds = ask.get('name'), ask.get('audiences')
    tid, fresh = ask.get('tenant'), ask.get('new_tenant')
    if not oc.plain_text(name, 1) or name != name.strip() or not isinstance(auds, list) or not auds or not all(isinstance(x, str) for x in auds) \
            or bool(tid) == bool(fresh) or not isinstance(tid or fresh, str):
        raise No('bad_request')
    if any(x not in a.audience for x in auds): raise No('audience_not_allowed')
    if fresh:
        if not a.new_tenants: raise No('tenant_not_allowed')
        if not oc.plain_text(fresh, 1) or fresh != fresh.strip(): raise No('bad_request')
    elif tid not in allowed(a):
        raise No('tenant_not_allowed')
    key = export.read_key(a.key_file)
    oc._secrets.append(key)
    adm = Admin(a.admin_url, key)
    try:
        return create_as(a, adm, tid, fresh, name, auds)
    except oc.Failed as why:
        if not adm.sent: why.cleaned = True
        raise


def create_as(a, adm, tid, fresh, name, auds):
    tid, tenant_name = new_tenant(a, adm, fresh) if fresh else (tid, allowed(a)[tid])
    if any(c.get('name') == name for c in oc.list_clients(adm, tid)): raise No('name_taken')
    kept = {}
    args = types.SimpleNamespace(admin_url=a.admin_url, token_url=a.token_url, tenant_id=tid, name=name, audience=auds, out='')
    try:
        with contextlib.redirect_stdout(io.StringIO()):
            oc.cmd_create(args, adm, hand_over=kept.update)
    except oc.Failed as why:
        cid = getattr(why, 'client_id', None)
        if cid is None: raise
        # 建了一半：密钥没有交给任何人，把这一个删掉，免得留一个没人知道的账号
        try:
            adm.need('删掉没建成的', adm('DELETE', f'/tenants/{oc.q(tid)}/m2m-clients/{oc.q(cid)}'), (200,))
        except oc.Failed as also:
            raise oc.Failed(f'{oc.redact(str(why)).split("现在 Gatekeeper 里留着")[0]}没建成的客户端 {cid} 也没有删掉（{oc.redact(str(also))}），要在 Gatekeeper 里手动删。')
        clean = oc.Failed(oc.redact(str(why)).split('现在 Gatekeeper 里留着')[0] + '刚建的那个客户端已经删掉，可以再试。')
        clean.cleaned = True
        raise clean
    out = {'result': 'created', 'tenant_id': tid, 'tenant_name': tenant_name, 'client_id': kept['client_id'], 'client_secret': kept['client_secret'], 'audiences': auds}
    if a.callers_file and not add_caller(a, kept['client_id'], name, tenant_name): out['listed'] = False
    return out


def answer(a, raw):
    try:
        ask = json.loads(raw)
    except ValueError:
        ask = None
    try:
        if not isinstance(ask, dict) or ask.get('v') != 1: raise No('bad_request')
        if ask.get('op') == 'list':
            return {'result': 'ok', 'tenants': [{'id': i, 'name': n} for i, n in allowed(a).items()], 'new_tenants': a.new_tenants}
        if ask.get('op') != 'create': raise No('bad_request')
        # 一次只建一个：两个人同时点，第二个看得见第一个的结果
        with open(a.made_file + '.lock', 'w') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            return create(a, ask)
    except No as why:
        return {'result': 'refused', 'error': why.code, 'detail': str(why)}
    except oc.Refused as why:
        return {'result': 'refused', 'error': 'tenant_missing' if '不存在' in str(why) else 'onboard_refused', 'detail': oc.redact(str(why))[:600]}
    except oc.Failed as why:
        return {'result': 'failed', 'error': 'not_created' if getattr(why, 'cleaned', False) else 'maybe_created', 'detail': oc.redact(str(why))[:600]}
    except ValueError as why:  # 密钥文件或 --made-file 读不了（信息里没有密钥）
        return {'result': 'refused', 'error': 'onboard_refused', 'detail': oc.redact(str(why))[:600]}
    except OSError as why:
        return {'result': 'failed', 'error': 'maybe_created', 'detail': type(why).__name__}


def tenant_spec(spec):
    tid, eq, name = spec.partition('=')
    if not eq or not oc.ID_RE.match(tid) or not oc.plain_text(name, 1): raise argparse.ArgumentTypeError('写成 ID=名字')
    return tid, name


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    for k in ('key-file', 'admin-url', 'token-url', 'made-file', 'peer-user'): ap.add_argument('--' + k, required=True)
    ap.add_argument('--audience', required=True, action='append')
    ap.add_argument('--tenant', action='append', default=[], type=tenant_spec)
    ap.add_argument('--new-tenants', action='store_true')
    ap.add_argument('--callers-file', default='')
    a = ap.parse_args(argv)
    peer = socket.socket(fileno=os.dup(0))
    uid = struct.unpack('3i', peer.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))[1]
    if uid != pwd.getpwnam(a.peer_user).pw_uid:
        print(f'onboard-helper: refused a connection from uid {uid}', file=sys.stderr, flush=True)
        return 1
    peer.settimeout(5)
    raw = b''
    while not raw.endswith(b'\n') and len(raw) <= MAX_REQUEST:
        more = peer.recv(4096)
        if not more: break
        raw += more
    out = answer(a, raw) if len(raw) <= MAX_REQUEST else {'result': 'refused', 'error': 'bad_request', 'detail': ''}
    # 日志里只有结果，没有密钥，也没有谁的名字
    print(f'onboard-helper: {out["result"]} {out.get("error", "")} {out.get("client_id", "")}'.rstrip(), file=sys.stderr, flush=True)
    peer.sendall(json.dumps(out, ensure_ascii=False).encode() + b'\n')
    return 0


if __name__ == '__main__':
    sys.exit(main())
