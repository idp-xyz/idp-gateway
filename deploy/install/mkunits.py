#!/usr/bin/env python3
"""由仓库的两个 systemd 单元生成某一个池用的版本：单元名取自池名，开机的单元和看守都带上项目名和同一组叠加文件，
看守另带 --tend。一台机器上每个池各一对单元。只用标准库。

    mkunits.py <deploy/compose 目录> <输出目录> --pool-name 名字 --root 目录 <叠加文件.yml> [<叠加文件.yml> ...]
               [--tend-pinned 名字 ...] [--tend 名字 ...]

--pool-name 与 site.env 的 POOL_NAME 同一个，写法也同；--root 是那个池的 ROOT（绝对路径），单元从 <root>/deploy/compose 里读 compose.yml 和 .env。
输出 <名字>.service 和 <名字>-keep.service。

要替换的文字不是恰好出现预期的次数就退出：仓库里的单元改了写法，这里要跟着改，不能悄悄生成一份没改到的。"""
import argparse, os, re


def swap(text, old, new, times, what):
    n = text.count(old)
    assert n == times, f'{what}：应出现 {times} 次，实际 {n} 次'
    return text.replace(old, new)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('compose_dir'); ap.add_argument('out_dir'); ap.add_argument('overlays', nargs='+')
    ap.add_argument('--pool-name', required=True)
    ap.add_argument('--root', required=True)
    ap.add_argument('--tend-pinned', action='append', default=[])
    ap.add_argument('--tend', action='append', default=[])
    a = ap.parse_args()
    name, root = a.pool_name, a.root
    assert re.fullmatch(r'[a-z0-9][a-z0-9_-]{0,63}', name), '--pool-name：小写字母、数字、_ -，以字母或数字开头，至多 64 个字符'
    assert os.path.isabs(root), '--root 要是绝对路径'
    root = root.rstrip('/') or '/'
    wd = f'{root}/deploy/compose'
    files = ['compose.yml'] + a.overlays
    f_args = ' '.join(f'-f {f}' for f in files)
    names = '、'.join(a.overlays)

    pool = open(os.path.join(a.compose_dir, 'idp-gateway-pool.service'), encoding='utf-8').read()
    keep = open(os.path.join(a.compose_dir, 'idp-gateway-pool-keep.service'), encoding='utf-8').read()

    # 注释放在 [Unit] 之前，不碰单元自带的说明。
    c1 = f'# 池 {name}（{root}）：带叠加文件 {names}，与看守的单元用同一组。\n\n'
    pool = swap(pool, '[Unit]\n', c1 + '[Unit]\n', 1, '开机单元的 [Unit]')
    pool = swap(pool, 'Description=IDP Gateway pool on this host (docker compose)\n',
                f'Description=IDP Gateway pool {name} (docker compose)\n', 1, '开机单元的 Description')
    pool = swap(pool, 'WorkingDirectory=/opt/idp-gateway/deploy/compose\n', f'WorkingDirectory={wd}\n', 1, '开机单元的 WorkingDirectory')
    pool = swap(pool, 'ExecStart=/usr/bin/docker compose up -d\n', f'ExecStart=/usr/bin/docker compose -p {name} {f_args} up -d\n', 1, '开机单元的 ExecStart')
    pool = swap(pool, 'ExecStop=/usr/bin/docker compose stop\n', f'ExecStop=/usr/bin/docker compose -p {name} {f_args} stop\n', 1, '开机单元的 ExecStop')

    c2 = f'# 池 {name}（{root}）：ExecStart 带了项目名、叠加文件和 --tend，与开机的单元用同一组文件。\n\n'
    keep = swap(keep, '[Unit]\n', c2 + '[Unit]\n', 1, '看守的 [Unit]')
    keep = swap(keep, 'Description=IDP Gateway pool keeper on this host (gateway-control keep)\n',
                f'Description=IDP Gateway pool keeper {name} (gateway-control keep)\n', 1, '看守的 Description')
    keep = swap(keep, 'After=docker.service idp-gateway-pool.service\n', f'After=docker.service {name}.service\n', 1, '看守的 After')
    keep = swap(keep, 'PartOf=idp-gateway-pool.service\n', f'PartOf={name}.service\n', 1, '看守的 PartOf')
    keep = swap(keep, 'WantedBy=idp-gateway-pool.service\n', f'WantedBy={name}.service\n', 1, '看守的 WantedBy')
    keep = swap(keep, 'WorkingDirectory=/opt/idp-gateway/deploy/compose\n', f'WorkingDirectory={wd}\n', 1, '看守的 WorkingDirectory')
    keep = swap(keep, 'EnvironmentFile=/opt/idp-gateway/deploy/compose/.env\n', f'EnvironmentFile={wd}/.env\n', 1, '看守的 EnvironmentFile')
    lines = [f'--compose-file {f}' for f in files]
    tend = ' '.join([f'--tend-pinned {n}' for n in a.tend_pinned] + [f'--tend {n}' for n in a.tend])
    tail = f'--pool {name} --compose-project {name}'
    tail += f' \\\n    {" ".join(lines)}'
    if tend:
        tail += f' \\\n    {tend}'
    keep = swap(keep, '--pool idp-gateway-pool\n', tail + '\n', 1, '看守的 ExecStart 末行')

    os.makedirs(a.out_dir, exist_ok=True)
    for fn, text in ((f'{name}.service', pool), (f'{name}-keep.service', keep)):
        with open(os.path.join(a.out_dir, fn), 'w', encoding='utf-8', newline='') as f:
            f.write(text)
        print('written', os.path.join(a.out_dir, fn))


if __name__ == '__main__':
    main()
