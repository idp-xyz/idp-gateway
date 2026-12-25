#!/usr/bin/env python3
"""备机跟上主机（ADR-0040）：把控制台在运行中改的东西从主机带到备机。只用标准库；由 install.sh 的 standby-* 几步调用。

    standby.py export --root <池的根> --kind ingress|egress --spec <规格文件>            写到标准输出
    standby.py import --root <池的根> --kind … --spec … [--limiter <二进制>] [--accept-other-spec] [--accept-local-changes]   从标准输入读
    standby.py status --root <池的根>
    standby.py units  --pool-name … --install <install.sh> --site <site.env> --out <目录>  生成每分钟拉一次的 .service 和 .timer

带的只有这几个文件，别的（证书、密钥、令牌、规格、二进制）两台各装各的：
    入口池  limiter/limits.json（限额）、limiter/blocks.json（封禁）、limiter/grants.json（接口权限，ADR-0045；主机的装机包旧、还没有它，就不带）
    出站池  authz/state/revocations.json（撤销的账户、封禁的操作）；没有接控制台的出站池没有它，导出时说明
封禁里有调用方的编号和人写的原因，所以导出的内容按敏感数据放：不落在别人读得到的地方。

导入时有四种情况不收，退出码 3，什么也不改：规格与主机的不同（备机没跟着改）；比上一次收的还旧；备机上的文件在上一次收了之后被改过
（多半是已经接管了，再收就把新加的封禁抹掉）；内容不完整。内容没变的文件不碰：限额文件换一次，桶就重新计数。
"""
import argparse, datetime, hashlib, json, os, re, subprocess, sys, tempfile

FILES = {'ingress': ('limiter/limits.json', 'limiter/blocks.json', 'limiter/grants.json'), 'egress': ('authz/state/revocations.json',)}
# 先换备机、后换主机的那段时间，主机上还没有它：不带，备机上的不动。
OPTIONAL = {'limiter/grants.json'}
KEYS = {'limiter/limits.json': 'rules', 'limiter/blocks.json': 'entries', 'limiter/grants.json': 'entries', 'authz/state/revocations.json': 'epoch'}
MAX = 16 << 20


class Refused(Exception):
    pass


def sha(data):
    return hashlib.sha256(data).hexdigest()


def now():
    return datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


def read(path):
    with open(path, 'rb') as f:
        return f.read()


def checked(name, text):
    """一个文件的内容像不像它该是的样子；程序自己的严格核对在它读的时候。"""
    try:
        doc = json.loads(text)
    except ValueError:
        raise Refused(f'{name} 不是 JSON') from None
    if not isinstance(doc, dict) or KEYS[name] not in doc:
        raise Refused(f'{name} 里没有 {KEYS[name]}')
    return text


def put(path, data):
    """写临时文件再改名：读它的程序靠 inode 看出换了。属主跟着目录（池的账号），权限跟着原来的文件。"""
    where = os.path.dirname(path)
    owner = os.stat(where)
    mode = os.stat(path).st_mode & 0o777 if os.path.exists(path) else 0o600
    fd, tmp = tempfile.mkstemp(prefix='.standby-', dir=where)
    try:
        with os.fdopen(fd, 'wb') as f:
            f.write(data)
            os.fchmod(f.fileno(), mode)
            if os.geteuid() == 0:
                os.fchown(f.fileno(), owner.st_uid, owner.st_gid)
            f.flush()
            os.fsync(f.fileno())
        os.rename(tmp, path)
    except BaseException:
        if os.path.exists(tmp):
            os.unlink(tmp)
        raise


def last_path(root):
    return os.path.join(root, 'standby/last.json')


def load_last(root):
    try:
        return json.loads(read(last_path(root)))
    except FileNotFoundError:
        return {}


def export(a):
    files = {}
    for name in FILES[a.kind]:
        path = os.path.join(a.root, name)
        if not os.path.exists(path):
            if name in OPTIONAL:
                continue
            raise Refused(f'{path} 不在' + ('：这个出站池没有接控制台（site.env 没有 OPS_AUTHZ_PORT），没有要带的' if a.kind == 'egress' else ''))
        files[name] = checked(name, read(path).decode('utf-8'))
    json.dump({'v': 1, 'kind': a.kind, 'spec_sha256': sha(read(a.spec)), 'made_at': now(), 'files': files}, sys.stdout, ensure_ascii=False)
    sys.stdout.write('\n')


def bring_in(a, raw):
    if len(raw) > MAX:
        raise Refused('内容太大')
    try:
        doc = json.loads(raw)
    except ValueError:
        raise Refused('收到的不是完整的一份（主机那边没跑成，或者断了）') from None
    if not isinstance(doc, dict) or doc.get('v') != 1 or set(doc) != {'v', 'kind', 'spec_sha256', 'made_at', 'files'}:
        raise Refused('不认识的格式：两台的装机包版本不同？')
    if doc['kind'] != a.kind or not isinstance(doc['files'], dict):
        raise Refused(f'主机导出的是 {doc["kind"]} 池，这里是 {a.kind}')
    if not set(FILES[a.kind]) - OPTIONAL <= set(doc['files']) <= set(FILES[a.kind]):
        raise Refused('主机带来的文件与这里认识的不是同一套：两台的装机包版本不同？')
    if not isinstance(doc['made_at'], str) or not re.fullmatch(r'\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ', doc['made_at']):
        raise Refused('made_at 不对')
    if doc['spec_sha256'] != sha(read(a.spec)) and not a.accept_other_spec:
        raise Refused(f'{a.spec} 与主机上的不同：主机改过规格，这台没跟着改。先把规格拷过来，layout、config、start；明知不同也要收，加 --accept-other-spec')
    last, new = load_last(a.root), {}
    if last and doc['made_at'] < last['made_at']:
        raise Refused(f'这一份是 {doc["made_at"]} 的，比上一次收的（{last["made_at"]}）还旧')
    for name, text in doc['files'].items():
        path = os.path.join(a.root, name)
        if not os.path.isdir(os.path.dirname(path)):
            raise Refused(f'{os.path.dirname(path)} 不在：先在这台上 layout')
        new[name] = checked(name, text).encode('utf-8')
        here = read(path) if os.path.exists(path) else None
        # 以前没有收过这个文件（主机的包刚换新），这台上的又是 layout 建的空的：没有什么会被抹掉。
        first = name in OPTIONAL and last and name not in last['files'] and here is not None and json.loads(checked(name, here.decode('utf-8')))[KEYS[name]] == []
        if last and here is not None and not first and sha(here) not in (last['files'].get(name), sha(new[name])) and not a.accept_local_changes:
            raise Refused(f'{path} 在上一次收了之后被改过：这台多半已经接管了，再收会把那些改动抹掉。已经接管就停掉定时同步、去掉 site.env 里的 STANDBY=1；'
                          '确实不要那些改动，加 --accept-local-changes')
    if a.limiter and 'limiter/limits.json' in new:
        with tempfile.NamedTemporaryFile(prefix='idp-standby-') as f:
            f.write(new['limiter/limits.json'])
            f.flush()
            done = subprocess.run([a.limiter, 'check', '--limits', f.name], capture_output=True, text=True)
        if done.returncode:
            raise Refused('限额文件没有通过这台上的 gateway-limiter check：' + done.stderr.strip()[:300])
    changed = []
    keep = os.path.join(a.root, 'standby')
    os.makedirs(keep, mode=0o700, exist_ok=True)
    for name, data in new.items():
        path = os.path.join(a.root, name)
        here = read(path) if os.path.exists(path) else None
        if here == data:
            continue
        if here is not None:
            put(os.path.join(keep, os.path.basename(name) + '.before'), here)
        put(path, data)
        changed.append(name)
    put(last_path(a.root), json.dumps({'made_at': doc['made_at'], 'taken_at': now(), 'files': {n: sha(d) for n, d in new.items()}}).encode())
    print('standby: 收了主机 ' + doc['made_at'] + ' 的一份；' + (f'换了 {"、".join(changed)}（换下的在 {keep}/）' if changed else '内容没变，什么也没碰'))


def status(a):
    last = load_last(a.root)
    if not last:
        print('standby: 还没有收过主机的状态')
        return
    age = datetime.datetime.now(datetime.timezone.utc) - datetime.datetime.strptime(last['taken_at'], '%Y-%m-%dT%H:%M:%SZ').replace(tzinfo=datetime.timezone.utc)
    print(f'standby: 上一次收到主机的状态是 {int(age.total_seconds())} 秒前（主机 {last["made_at"]} 的）')


def units(a):
    for value in (a.install, a.site, a.out):
        assert os.path.isabs(value) and not re.search(r'[\s"\'\\%$]', value), f'要绝对路径，不带空白和引号：{value!r}'
    service = f'''# 备机每分钟从主机拉一次封禁和限额（ADR-0040）。只在 site.env 写了 STANDBY=1 的机器上装；接管之后停掉它。
[Unit]
Description=IDP Gateway standby: take over the runtime state of {a.pool_name} from the active host
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
UMask=0077
TimeoutStartSec=50
ExecStart=/bin/bash {a.install} {a.site} standby-pull
'''
    timer = f'''[Unit]
Description=Every minute: {a.pool_name}-standby.service

[Timer]
OnBootSec=1min
OnUnitActiveSec=1min
AccuracySec=5s

[Install]
WantedBy=timers.target
'''
    os.makedirs(a.out, exist_ok=True)
    for name, text in ((f'{a.pool_name}-standby.service', service), (f'{a.pool_name}-standby.timer', timer)):
        with open(os.path.join(a.out, name), 'w', encoding='utf-8') as f:
            f.write(text)
        os.chmod(os.path.join(a.out, name), 0o644)


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = ap.add_subparsers(dest='cmd', required=True)
    for name in ('export', 'import'):
        p = sub.add_parser(name)
        p.add_argument('--root', required=True); p.add_argument('--kind', required=True, choices=sorted(FILES)); p.add_argument('--spec', required=True)
        if name == 'import':
            p.add_argument('--limiter', default='')
            p.add_argument('--accept-other-spec', action='store_true'); p.add_argument('--accept-local-changes', action='store_true')
    p = sub.add_parser('status'); p.add_argument('--root', required=True)
    p = sub.add_parser('units')
    for k in ('pool-name', 'install', 'site', 'out'):
        p.add_argument('--' + k, required=True)
    a = ap.parse_args(argv)
    try:
        if a.cmd == 'export':
            export(a)
        elif a.cmd == 'import':
            bring_in(a, sys.stdin.buffer.read(MAX + 1))
        elif a.cmd == 'status':
            status(a)
        else:
            units(a)
    except Refused as e:
        print('standby:', e, file=sys.stderr)
        return 3
    return 0


if __name__ == '__main__':
    sys.exit(main())
