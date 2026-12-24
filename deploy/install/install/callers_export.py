#!/usr/bin/env python3
"""每天的调用方名单导出（systemd 单元 idp-gateway-ops-callers-export.service 的 ExecStart）：从一个 env 风格的文件里只取 ADMIN_API_KEY 一行，
交给一个子进程 gk/onboard_client.py export-callers，别的什么都不带。只用标准库。

    callers_export.py --key-file <文件> --admin-url <URL> --out <名单文件> --tenant ID=名字:internal|external [--tenant ...] [--made-file <文件>]

为什么不用 systemd 的 EnvironmentFile=：Gatekeeper 的 .env 里还有那个项目的别的密钥，EnvironmentFile 会把整个文件载进进程。这里只读那一行：
  - 取最后一个 `ADMIN_API_KEY=…` 行（与 shell 一样后写的算数），可带 `export `，值可以整个被一对单引号或双引号括起来（不处理转义，管理密钥是字母数字）；
  - 缺这一行、值是空的、文件读不了：退出码 2，一行原因（不含密钥），不碰名单文件；
  - 密钥只放进子进程的环境变量 ADMIN_API_KEY，子进程的环境里只有它和 PATH；不打印，不写任何地方；子进程的输出里若出现密钥，抹成 ***；
  - 子进程的退出码原样带出；失败时最后一行是一句原因，说旧名单没有动。onboard_client.py 先读完所有租户再原子地换文件，所以失败时旧文件原样在。
--made-file：控制台代建客户时新建的组织（install/onboard_helper.py 写的，[{"id","name"}]），一律算外部的，一起导出；还没有这个文件就是一个也没有。
onboard_client.py 在本脚本旁边，没有就在 ../gk/（开发机上从仓库里直接跑）。
"""
import argparse, json, os, subprocess, sys

KEY_NAME = 'ADMIN_API_KEY'


def say(msg):
    print(f'callers-export: {msg}', flush=True)


def read_key(path):
    """返回密钥；读不出来抛 ValueError，信息里没有密钥。"""
    try:
        with open(path, encoding='utf-8') as f:
            lines = f.read().splitlines()
    except (OSError, UnicodeDecodeError) as e:
        raise ValueError(f'cannot read the key file {path} ({type(e).__name__})')
    value = None
    for line in lines:
        s = line.strip()
        if s.startswith('export '):
            s = s[len('export '):].lstrip()
        name, eq, rest = s.partition('=')
        if eq and name.strip() == KEY_NAME:
            value = rest.strip()
    if value is None:
        raise ValueError(f'no {KEY_NAME}= line in {path}')
    if len(value) >= 2 and value[0] == value[-1] and value[0] in '\'"':
        value = value[1:-1]
    if not value or value != value.strip() or any(ord(c) < 0x20 or ord(c) == 0x7f for c in value):
        raise ValueError(f'the {KEY_NAME} value in {path} is empty or has characters a key cannot have')
    return value


def client_path():
    here = os.path.dirname(os.path.abspath(__file__))
    for p in (os.path.join(here, 'onboard_client.py'), os.path.join(here, '..', 'gk', 'onboard_client.py')):
        if os.path.isfile(p):
            return p
    raise ValueError('onboard_client.py is not next to this script')


def made_tenants(path, known):
    """控制台代建的组织，写成 --tenant 的样子；已经写明的不重复。"""
    if not path or not os.path.exists(path): return []
    try:
        with open(path, encoding='utf-8') as f: rows = json.load(f)
        return [f'{r["id"]}={r["name"]}:external' for r in rows if r['id'] not in known]
    except (OSError, ValueError, KeyError, TypeError) as e:
        raise ValueError(f'cannot read {path} ({type(e).__name__})')


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--key-file', required=True)
    ap.add_argument('--admin-url', required=True)
    ap.add_argument('--out', required=True)
    ap.add_argument('--tenant', required=True, action='append')
    ap.add_argument('--made-file', default='')
    a = ap.parse_args(argv)
    try:
        key = read_key(a.key_file)
        client = client_path()
        made = made_tenants(a.made_file, {t.partition('=')[0] for t in a.tenant})
    except ValueError as e:
        say(f'failed: {e}; the names file is unchanged')
        return 2
    cmd = [sys.executable, '-I', client, 'export-callers', '--admin-url', a.admin_url, '--out', a.out]
    for t in a.tenant + made:
        cmd += ['--tenant', t]
    env = {KEY_NAME: key, 'PATH': '/usr/sbin:/usr/bin:/sbin:/bin'}
    try:
        done = subprocess.run(cmd, env=env, stdin=subprocess.DEVNULL, capture_output=True, timeout=100)
    except subprocess.TimeoutExpired:
        say('failed: Gatekeeper did not answer in time; the names file is unchanged')
        return 1
    text = (done.stdout + done.stderr).decode('utf-8', 'replace').replace(key, '***')
    for line in text.splitlines():
        if line.strip():
            print(line, flush=True)
    if done.returncode != 0:
        say(f'failed (exit {done.returncode}), see the line above; the names file is unchanged')
    return done.returncode


if __name__ == '__main__':
    sys.exit(main())
