#!/usr/bin/env python3
"""外部客户的接入（ADR-0028 决定 8）：在 Gatekeeper 已有的租户下，为一个客户的系统建一个 M2M 客户端，
只登记它可以调的应用的受众；另有 show、list、rotate、revoke。只用标准库。

    ADMIN_API_KEY=... onboard_client.py create --admin-url URL --token-url URL --tenant-id ID --name 名字 \\
        --audience 受众 [--audience 受众 ...] --out 凭证文件
    ADMIN_API_KEY=... onboard_client.py list   --admin-url URL --tenant-id ID
    ADMIN_API_KEY=... onboard_client.py show   --admin-url URL --tenant-id ID --client-id CID
    ADMIN_API_KEY=... onboard_client.py rotate --admin-url URL --token-url URL --tenant-id ID --client-id CID \\
        --out 新凭证文件 [--old 旧凭证文件]
    ADMIN_API_KEY=... onboard_client.py revoke --admin-url URL --tenant-id ID --client-id CID \\
        [--token-url URL --credentials 凭证文件]

管理密钥只从环境变量 ADMIN_API_KEY 读，不收参数，不打印。客户端密钥只在创建（或轮换）时由 Gatekeeper 返回一次，
只写进 --out 指的文件（权限 0600，独占创建，文件已存在就拒绝），报告里不出现。

每一次运行都是对 Gatekeeper 的写。不建租户：租户不存在就拒绝。不重试：一次失败就停下并说明现在留下了什么。
退出码：0 成功；2 用法错误或前置条件不满足（什么也没改）；1 某一步失败（报告里写明现状）。
"""
import argparse, base64, json, os, re, sys, urllib.error, urllib.parse, urllib.request
from datetime import datetime, timezone

TIMEOUT = 15
PROBE_AUD = 'onboard-not-registered-probe'  # 永远不登记；取它的令牌必须被拒绝
ID_RE = re.compile(r'^[A-Za-z0-9._:-]+$')
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
_secrets = []  # 已知的密钥，错误信息里出现就抹掉


class Refused(Exception):
    """前置条件不满足，什么也没改（退出码 2）。"""


class Failed(Exception):
    """某一步失败（退出码 1）。"""


def say(*a):
    print(*a, flush=True)


def redact(text):
    for s in _secrets:
        if s: text = text.replace(s, '***')
    return text


def excerpt(raw):
    t = raw[:200].decode(errors='replace') if isinstance(raw, bytes) else str(raw)[:200]
    return redact(' '.join(t.split()))


def call(method, url, body=None, headers=None, form=None):
    """返回 (状态码, 原始字节)。网络错误抛 Failed，信息里没有请求头。"""
    data, h = None, dict(headers or {})
    if body is not None:
        data = json.dumps(body).encode(); h['Content-Type'] = 'application/json'
    if form is not None:
        data = urllib.parse.urlencode(form).encode(); h['Content-Type'] = 'application/x-www-form-urlencoded'
    try:
        with opener.open(urllib.request.Request(url, data=data, method=method, headers=h), timeout=TIMEOUT) as r:
            return r.status, r.read()
    except urllib.error.HTTPError as e:
        return e.code, e.read()
    except (urllib.error.URLError, OSError) as e:
        raise Failed(f'{method} {urllib.parse.urlsplit(url).path} 没有得到应答：{redact(str(getattr(e, "reason", e)))}')


def jload(raw):
    try: return json.loads(raw)
    except ValueError: return None


class Admin:
    def __init__(self, base, key):
        self.base, self.key = base.rstrip('/') + '/admin/api', key

    def __call__(self, method, path, body=None):
        st, raw = call(method, self.base + path, body, {'X-Admin-Key': self.key})
        return st, raw

    def need(self, what, got, ok):
        st, raw = got
        if st not in ok:
            raise Failed(f'{what}：HTTP {st} {excerpt(raw)}')
        return jload(raw)


def q(s):
    return urllib.parse.quote(s, safe='')


def get_token(token_url, cid, secret, aud):
    """返回 (状态码, 声明或 None, 错误码或 None)。"""
    basic = base64.b64encode(f'{cid}:{secret}'.encode()).decode()
    st, raw = call('POST', token_url, form={'grant_type': 'client_credentials', 'audience': aud},
                   headers={'Authorization': 'Basic ' + basic})
    b = jload(raw)
    if st != 200 or not isinstance(b, dict) or 'access_token' not in b:
        return st, None, (b.get('error') if isinstance(b, dict) else None)
    try:
        p = b['access_token'].split('.')[1]; p += '=' * (-len(p) % 4)
        return st, json.loads(base64.urlsafe_b64decode(p)), None
    except Exception:
        return st, None, 'token_not_jwt'


def check_accepts(token_url, tid, cid, secret, aud):
    st, c, err = get_token(token_url, cid, secret, aud)
    if c is None:
        return False, f'HTTP {st} {err or ""}'.strip()
    a = c.get('aud')
    a = [a] if isinstance(a, str) else (a or [])
    bad = [n for n, ok in (('aud', aud in a), ('sub', c.get('sub') == cid), ('tenant_id', c.get('tenant_id') == tid)) if not ok]
    return (not bad), ('aud、sub、tenant_id 都对' if not bad else '令牌里不对的声明：' + '、'.join(bad))


def check_refuses(token_url, cid, secret, aud):
    st, c, err = get_token(token_url, cid, secret, aud)
    return c is None, (f'被拒绝（HTTP {st} {err or ""}）'.replace(' ）', '）') if c is None else '竟然签发了令牌')


def verify(token_url, tid, cid, secret, auds, probe=True):
    """逐个受众验证；返回 (全部通过?, 报告行)。"""
    lines, good = [], True
    for a in auds:
        ok, why = check_accepts(token_url, tid, cid, secret, a)
        good &= ok; lines.append(f'  受众 {a}：{"通过" if ok else "失败"}，{why}')
    if probe:
        ok, why = check_refuses(token_url, cid, secret, PROBE_AUD)
        good &= ok; lines.append(f'  未登记的受众 {PROBE_AUD}：{"通过" if ok else "失败"}，{why}')
    return good, lines


def write_exclusive(path, obj):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, 'w') as f:
        json.dump(obj, f, indent=1, ensure_ascii=False); f.write('\n')


def check_out(path):
    if os.path.lexists(path):
        raise Refused(f'--out {path} 已经存在，拒绝覆盖；什么也没改。')
    d = os.path.dirname(os.path.abspath(path))
    if not os.path.isdir(d):
        raise Refused(f'--out 所在的目录不存在：{d}；什么也没改。')


def read_creds(path, cid):
    try:
        with open(path) as f: c = json.load(f)
        secret = c['client_secret']
    except (OSError, ValueError, KeyError, TypeError):
        raise Refused(f'读不了凭证文件 {path}（要是本脚本写的 JSON）；什么也没改。')
    if c.get('client_id') != cid:
        raise Refused(f'凭证文件 {path} 里的 client_id 与 --client-id 不一致；什么也没改。')
    _secrets.append(secret)
    return secret


def require_tenant(adm, tid):
    st, raw = adm('GET', f'/tenants/{q(tid)}')
    if st == 404:
        # 404 也可能是地址不对（例如 --admin-url 自己带了 /admin/api，路径成了两遍）：先确认管理接口在，再说租户不在。
        # 2026-12-03 在真机上就因为这样被误报成「租户不存在」。
        st_list, _ = adm('GET', '/tenants?limit=1')
        if st_list != 200:
            raise Failed(f'管理接口没有在 {adm.base} 应答（GET /tenants 是 HTTP {st_list}）。--admin-url 是 login-consent 的根地址'
                         f'（例如 http://127.0.0.1:3000），脚本自己加 /admin/api；什么也没改。')
        raise Refused(f'租户 {tid} 不存在。本脚本不建租户；什么也没改。')
    if st != 200:
        raise Failed(f'查租户：HTTP {st} {excerpt(raw)}')


def list_clients(adm, tid):
    got = adm.need('列租户的 M2M 客户端', adm('GET', f'/tenants/{q(tid)}/m2m-clients'), (200,))
    return (got or {}).get('clients') or []


def find_client(adm, tid, cid):
    for c in list_clients(adm, tid):
        if c.get('client_id') == cid: return c
    raise Refused(f'租户 {tid} 下没有客户端 {cid}；什么也没改。')


def audiences_of(adm, cid):
    got = adm.need('读客户端的受众', adm('GET', f'/applications/oauth/{q(cid)}'), (200,))
    return list((got or {}).get('audience') or [])


def cmd_create(a, adm):
    auds = list(dict.fromkeys(a.audience))
    if PROBE_AUD in auds:
        raise Refused(f'{PROBE_AUD} 是验证用的探针受众，不能登记；什么也没改。')
    check_out(a.out)
    require_tenant(adm, a.tenant_id)
    if any(c.get('name') == a.name for c in list_clients(adm, a.tenant_id)):
        raise Refused(f'租户 {a.tenant_id} 下已有名为 {a.name!r} 的客户端；拒绝再建（用 list 看现有的）；什么也没创建。')
    st, raw = adm('POST', f'/tenants/{q(a.tenant_id)}/m2m-clients', {'name': a.name})
    got = jload(raw)
    if isinstance(got, dict) and got.get('client_secret'): _secrets.append(got['client_secret'])
    if st not in (200, 201) or not isinstance(got, dict) or not got.get('client_id') or not got.get('client_secret'):
        raise Failed(f'创建客户端：HTTP {st} {excerpt(raw)}。不确定有没有建出来，先 list 查租户 {a.tenant_id} 下有没有名为 {a.name!r} 的客户端；不重试。')
    cid, secret = got['client_id'], got['client_secret']
    leftover = (f'现在 Gatekeeper 里留着客户端 {cid}（租户 {a.tenant_id}，名字 {a.name!r}），凭证文件{{file}}。'
                f'要清掉：ADMIN_API_KEY=… {os.path.basename(sys.argv[0])} revoke --admin-url {a.admin_url} --tenant-id {a.tenant_id} --client-id {cid}')
    try:
        adm.need('登记受众', adm('PATCH', f'/applications/oauth/{q(cid)}', {'audience': auds}), (200,))
        have = audiences_of(adm, cid)
        if sorted(have) != sorted(auds):
            raise Failed(f'登记后读回的受众是 {have}，与要的 {auds} 不一致')
        good, lines = verify(a.token_url, a.tenant_id, cid, secret, auds)
        if not good:
            say('验证没有通过：'); [say(l) for l in lines]
            raise Failed('验证没有通过')
        write_exclusive(a.out, {'tenant_id': a.tenant_id, 'client_id': cid, 'client_secret': secret, 'audiences': auds,
                                'token_url': a.token_url, 'created_at': datetime.now(timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')})
    except Failed as e:
        raise Failed(f'{e}。' + leftover.format(file='没有写（密钥没有留下，只能 revoke 后重建）'))
    except OSError as e:
        raise Failed(f'写凭证文件失败：{e.strerror}。' + leftover.format(file='没有写（密钥没有留下，只能 revoke 后重建）'))
    say(f'已创建客户端 {cid}'); say(f'租户：{a.tenant_id}'); say(f'名字：{a.name}'); say(f'登记的受众：{", ".join(auds)}')
    say('验证：'); [say(l) for l in lines]
    say(f'凭证文件：{a.out}（权限 0600）')
    say('注意：这个文件里有客户端密钥，Gatekeeper 不会再给第二次；交接后从本机删掉，或只留在仅 root 可读的密钥目录里。')


def cmd_list(a, adm):
    require_tenant(adm, a.tenant_id)
    cs = list_clients(adm, a.tenant_id)
    say(f'租户 {a.tenant_id} 下有 {len(cs)} 个 M2M 客户端')
    for c in cs:
        say(f'  {c.get("client_id")}  {c.get("name")}  创建于 {c.get("created_at") or "-"}')


def cmd_show(a, adm):
    c = find_client(adm, a.tenant_id, a.client_id)
    say(f'客户端：{a.client_id}'); say(f'租户：{a.tenant_id}'); say(f'名字：{c.get("name")}')
    say(f'登记的受众：{", ".join(audiences_of(adm, a.client_id)) or "（无）"}')


def cmd_rotate(a, adm):
    check_out(a.out)
    old = read_creds(a.old, a.client_id) if a.old else None
    c = find_client(adm, a.tenant_id, a.client_id)
    auds = audiences_of(adm, a.client_id)
    if not auds:
        raise Refused('这个客户端没有登记任何受众，没有东西可验证；什么也没改。')
    st, raw = adm('POST', f'/tenants/{q(a.tenant_id)}/m2m-clients/{q(a.client_id)}/rotate')
    got = jload(raw)
    if isinstance(got, dict) and got.get('client_secret'): _secrets.append(got['client_secret'])
    if st != 200 or not isinstance(got, dict) or not got.get('client_secret'):
        raise Failed(f'轮换：HTTP {st} {excerpt(raw)}。不确定旧密钥是否已经失效；先用旧密钥取一个令牌看看。不重试。')
    secret = got['client_secret']
    try:
        write_exclusive(a.out, {'tenant_id': a.tenant_id, 'client_id': a.client_id, 'client_secret': secret, 'audiences': auds,
                                'token_url': a.token_url, 'created_at': datetime.now(timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')})
    except OSError as e:
        raise Failed(f'密钥已轮换，旧密钥已经失效，但新密钥没能写进文件（{e.strerror}），并且 Gatekeeper 不会再给第二次。'
                     f'只能再 rotate 一次（换一个 --out）。')
    say(f'已轮换客户端 {a.client_id}（{c.get("name")}）的密钥；旧密钥现在不再能用。已经签发的令牌到它自己的有效期结束前仍然有效。')
    good, lines = verify(a.token_url, a.tenant_id, a.client_id, secret, auds, probe=False)
    say('新密钥的验证：'); [say(l) for l in lines]
    if old is not None:
        ok, why = check_refuses(a.token_url, a.client_id, old, auds[0])
        say(f'旧密钥：{"确认已被拒绝" if ok else "仍然能用！"}，{why}')
        good &= ok
    else:
        say('旧密钥没有验证（没给 --old）。')
    say(f'新凭证文件：{a.out}（权限 0600）'); say('注意：这个文件里有客户端密钥；交接后从本机删掉，或只留在仅 root 可读的密钥目录里。旧的凭证文件应一并删掉。')
    if not good:
        raise Failed('验证没有全部通过（见上）')


def cmd_revoke(a, adm):
    secret = read_creds(a.credentials, a.client_id) if a.credentials else None
    c = find_client(adm, a.tenant_id, a.client_id)
    adm.need('删除客户端', adm('DELETE', f'/tenants/{q(a.tenant_id)}/m2m-clients/{q(a.client_id)}'), (200,))
    say(f'已删除客户端 {a.client_id}（{c.get("name")}，租户 {a.tenant_id}）。已经签发的令牌到它自己的有效期结束前仍然有效。')
    if secret is not None:
        try: aud = (json.load(open(a.credentials)).get('audiences') or [PROBE_AUD])[0]
        except (OSError, ValueError): aud = PROBE_AUD
        ok, why = check_refuses(a.token_url, a.client_id, secret, aud)
        say(f'删除后用凭证文件里的密钥取令牌：{"确认取不到" if ok else "仍然取得到！"}，{why}')
        if not ok: raise Failed('客户端已删除但仍取得到令牌')
    else:
        say('没有给 --token-url 与 --credentials，删除后没有验证。')


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest='cmd', required=True)
    def add(name, hlp, token=False, token_required=True, cid=False, **kw):
        s = sub.add_parser(name, help=hlp, description=hlp)
        s.add_argument('--admin-url', required=True, help='Gatekeeper login-consent 的地址，不含 /admin/api')
        if token: s.add_argument('--token-url', required=token_required, help='令牌端点（Hydra 的 /oauth2/token）')
        s.add_argument('--tenant-id', required=True, help='已有的租户 id')
        if cid: s.add_argument('--client-id', required=True)
        return s
    s = add('create', '建一个客户端并只登记给定的受众', token=True)
    s.add_argument('--name', required=True, help='客户端名；同租户下已有同名的就拒绝')
    s.add_argument('--audience', required=True, action='append', help='可重复；登记的受众恰为这些')
    s.add_argument('--out', required=True, help='凭证文件，0600，独占创建')
    add('list', '列租户下的 M2M 客户端（只读）')
    add('show', '看客户端的名字与受众（只读，不出密钥）', cid=True)
    s = add('rotate', '轮换密钥并写新凭证文件', token=True, cid=True)
    s.add_argument('--out', required=True, help='新凭证文件，0600，独占创建')
    s.add_argument('--old', help='旧凭证文件；给了就验证旧密钥已被拒绝')
    s = add('revoke', '删除客户端', token=True, token_required=False, cid=True)
    s.add_argument('--credentials', help='凭证文件；给了（并给 --token-url）就验证删除后取不到令牌')
    a = p.parse_args()
    for name in ('tenant_id', 'client_id'):
        v = getattr(a, name, None)
        if v is not None and not ID_RE.match(v): p.error(f'--{name.replace("_", "-")} 含不允许的字符')
    for name in ('admin_url', 'token_url'):
        v = getattr(a, name, None)
        if v is not None and not v.startswith(('http://', 'https://')): p.error(f'--{name.replace("_", "-")} 要以 http:// 或 https:// 开头')
    if a.cmd == 'revoke' and bool(a.token_url) != bool(a.credentials): p.error('--token-url 与 --credentials 要一起给')
    key = os.environ.get('ADMIN_API_KEY', '')
    if not key:
        say('环境变量 ADMIN_API_KEY 没有设置（管理密钥只从环境变量读）。'); return 2
    _secrets.append(key)
    adm = Admin(a.admin_url, key)
    try:
        {'create': cmd_create, 'list': cmd_list, 'show': cmd_show, 'rotate': cmd_rotate, 'revoke': cmd_revoke}[a.cmd](a, adm)
    except Refused as e:
        say(f'拒绝：{redact(str(e))}'); return 2
    except Failed as e:
        say(f'失败：{redact(str(e))}'); return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
