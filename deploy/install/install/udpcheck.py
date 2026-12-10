#!/usr/bin/env python3
"""Does this machine's loopback carry a big UDP datagram? Run it on the host BEFORE the gateways start sending headers and bodies to
gateway-logd (ADR-0033): a gateway line with headers and bodies is up to about 16 KB, docker's syslog driver sends it as one datagram
(+ about 100 bytes of syslog header, at most 16384 bytes of the line, so at most about 16.5 KB), and a loopback that drops big datagrams
loses the whole line, metadata included, without any trace. The development machine's 127.0.0.1 is like that above 1472 bytes (ADR-0033 fact 20);
a normal Linux `lo` (MTU 65536) is not.

  udpcheck.py [--host 127.0.0.1] [--port N] [--sizes 1472,4000,8000,16000,16500,17000]

It listens on a spare UDP port (the kernel picks one unless --port; NOT gateway-logd's port), sends one datagram of each size from another socket
to it and says which arrived whole. Exit 0 when all did, 1 when any did not. It sends nothing anywhere else and changes nothing.
"""
import argparse, socket, sys


def check(host: str, port: int, sizes: list[int]) -> dict[int, str]:
    family = socket.AF_INET6 if ':' in host else socket.AF_INET
    rx = socket.socket(family, socket.SOCK_DGRAM)
    tx = socket.socket(family, socket.SOCK_DGRAM)
    try:
        rx.bind((host, port))
        rx.settimeout(1.0)
        address = rx.getsockname()[:2]
        result = {}
        for size in sizes:
            payload = bytes((i * 7 + size) % 251 for i in range(size))
            try:
                tx.sendto(payload, address)
            except OSError as exc:
                result[size] = f'not sent: {exc}'
                continue
            try:
                got = rx.recv(70000)
            except socket.timeout:
                result[size] = 'LOST (nothing arrived within 1 s)'
                continue
            result[size] = 'ok' if got == payload else f'CUT ({len(got)} of {size} bytes arrived)'
        return result
    finally:
        rx.close()
        tx.close()


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--host', default='127.0.0.1')
    ap.add_argument('--port', type=int, default=0)
    ap.add_argument('--sizes', default='1472,4000,8000,16000,16500,17000')
    args = ap.parse_args()
    sizes = [int(s) for s in args.sizes.split(',')]
    result = check(args.host, args.port, sizes)
    for size, outcome in result.items():
        print(f'{size:6d} bytes  {outcome}')
    bad = [s for s, o in result.items() if o != 'ok']
    print('udpcheck:', 'every size arrived whole' if not bad else f'FAILED for {bad}: this loopback does not carry them')
    return 1 if bad else 0


if __name__ == '__main__':
    sys.exit(main())
