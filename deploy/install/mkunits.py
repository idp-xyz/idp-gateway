#!/usr/bin/env python3
"""由仓库的两个 systemd 单元生成这台机器用的版本：开机的单元和看守都带上同一组叠加文件，看守另带 --tend。只用标准库。

    mkunits.py <deploy/compose 目录> <输出目录> <叠加文件.yml> [<叠加文件.yml> ...]
               [--tend-pinned 名字 ...] [--tend 名字 ...] [--site 标注]

要替换的文字不是恰好出现预期的次数就退出：仓库里的单元改了写法，这里要跟着改，不能悄悄生成一份没改到的。"""
import argparse, os, sys

NUM = {1: '一', 2: '二', 3: '三', 4: '四', 5: '五'}


def swap(text, old, new, times, what):
    n = text.count(old)
    assert n == times, f'{what}：应出现 {times} 次，实际 {n} 次'
    return text.replace(old, new)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('compose_dir'); ap.add_argument('out_dir'); ap.add_argument('overlays', nargs='+')
    ap.add_argument('--tend-pinned', action='append', default=[])
    ap.add_argument('--tend', action='append', default=[])
    # 默认值是头一台机器的名字：不给 --site 时要与那台机器上的单元逐字节一致。
    ap.add_argument('--site', default='gw.idp.xyz')
    a = ap.parse_args()
    assert len(a.overlays) in NUM, '叠加文件只支持一到五个'
    files = ['compose.yml'] + a.overlays
    f_args = ' '.join(f'-f {f}' for f in files)
    names = '、'.join(a.overlays)

    pool = open(os.path.join(a.compose_dir, 'idp-gateway-pool.service'), encoding='utf-8').read()
    keep = open(os.path.join(a.compose_dir, 'idp-gateway-pool-keep.service'), encoding='utf-8').read()

    # 注释放在 [Unit] 之前，不碰单元自带的说明。
    c1 = f'# 本机（{a.site}）：带{NUM[len(a.overlays)]}个叠加文件 {names}，与看守的单元用同一组。\n\n'
    pool = swap(pool, '[Unit]\n', c1 + '[Unit]\n', 1, '开机单元的 [Unit]')
    pool = swap(pool, 'ExecStart=/usr/bin/docker compose up -d\n', f'ExecStart=/usr/bin/docker compose {f_args} up -d\n', 1, '开机单元的 ExecStart')
    pool = swap(pool, 'ExecStop=/usr/bin/docker compose stop\n', f'ExecStop=/usr/bin/docker compose {f_args} stop\n', 1, '开机单元的 ExecStop')

    c2 = f'# 本机（{a.site}）：ExecStart 带了叠加文件和 --tend，与开机的单元用同一组文件。\n\n'
    keep = swap(keep, '[Unit]\n', c2 + '[Unit]\n', 1, '看守的 [Unit]')
    tail = ' '.join(f'--compose-file {f}' for f in files)
    tend = ' '.join([f'--tend-pinned {n}' for n in a.tend_pinned] + [f'--tend {n}' for n in a.tend])
    keep = swap(keep, '--pool idp-gateway-pool\n',
                f'--pool idp-gateway-pool \\\n    {tail} \\\n    {tend}\n', 1, '看守的 ExecStart 末行')

    os.makedirs(a.out_dir, exist_ok=True)
    for name, text in (('idp-gateway-pool.service', pool), ('idp-gateway-pool-keep.service', keep)):
        with open(os.path.join(a.out_dir, name), 'w', encoding='utf-8', newline='') as f:
            f.write(text)
        print('written', os.path.join(a.out_dir, name))


if __name__ == '__main__':
    main()
