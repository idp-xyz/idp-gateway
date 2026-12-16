"""Ports for a child process whose address must be written on its command line before it binds.

`bind(0)`, read the number, close it, hand it on is a race: between the close and the child's bind the kernel can give the
number to another process's OUTGOING connection or to another suite's bind(0) ("Address already in use", about one full run
in three), and n such calls can return the same number twice. reserve() takes the number from 20000-27000 instead, below the
kernel's ephemeral range (so outgoing connections and bind(0) cannot take it), and holds a flock on a file named after the
number, shared with the Go tests (internal/platform/porttest, same directory), until this process exits: nothing else that
asks for a port the same way gets it. Only a program that knows nothing of this module and binds a fixed number in the range
can still win, and no suite does (the fixed ports are 19xxx and 27xxx-29xxx).

Where the child can report the port it bound (port 0 and a log line, or a bound socket handed on), do that instead.
"""
import fcntl
import os
import random
import socket
import tempfile

LOW, HIGH = 20000, 27000  # HIGH exclusive
_held: list = []  # kept referenced for the life of the process: a file that is garbage collected closes its descriptor and drops the lock


def _ephemeral() -> tuple[int, int]:
    try:
        lo, hi = open('/proc/sys/net/ipv4/ip_local_port_range').read().split()
        return int(lo), int(hi)
    except (OSError, ValueError):
        return 32768, 60999


def _bindable(port: int, v6: bool) -> bool:
    for family, kind, host in ((socket.AF_INET, socket.SOCK_STREAM, '127.0.0.1'), (socket.AF_INET, socket.SOCK_DGRAM, '127.0.0.1'),
                               *(((socket.AF_INET6, socket.SOCK_DGRAM, '::1'), (socket.AF_INET6, socket.SOCK_STREAM, '::1')) if v6 else ())):
        with socket.socket(family, kind) as s:
            try:
                s.bind((host, port))
            except OSError:
                return False
    return True


def reserve(v6: bool = False) -> int:
    """A port free for TCP and UDP on 127.0.0.1 (and on ::1 with v6=True), locked against every other caller until this process exits."""
    directory = os.path.join(tempfile.gettempdir(), 'idp-gateway-porttest')
    os.makedirs(directory, mode=0o777, exist_ok=True)
    elo, ehi = _ephemeral()
    for _ in range(4000):
        port = random.randrange(LOW, HIGH)
        if elo <= port <= ehi:
            continue
        f = open(os.path.join(directory, str(port)), 'a+')
        try:
            fcntl.flock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            f.close()
            continue
        if not _bindable(port, v6):
            f.close()
            continue
        _held.append(f)
        return port
    raise RuntimeError(f'no free port in {LOW}-{HIGH}')


def reserve_many(n: int, v6: bool = False) -> list[int]:
    return [reserve(v6) for _ in range(n)]


def refused() -> int:
    """A port where connecting is refused for certain: a socket bound and never listening, held until this process exits."""
    s = socket.socket()
    s.bind(('127.0.0.1', 0))
    _held.append(s)
    return s.getsockname()[1]
