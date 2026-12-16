#!/usr/bin/env python3
"""Headers and bodies over OTLP (ADR-0033 work package 4): the inputs install.sh gives the route compiler for a pool on the OTLP channel.

  mkotlp.py ingress-spec <spec-in> <spec-out> --addr HOST:PORT --pool NAME --token-file FILE
      the pool's ingress compile spec with pool.bodies_otlp added (the spec the operator wrote is not touched)
  mkotlp.py egress-spec <compile-spec> <spec-out> --issuer URL --caller-host NAME --addr HOST:PORT --pool NAME --token-file FILE
      the carrier's compile spec (the one deploy/providers/<carrier>/ has, which the golden test keeps equal to the hand-written file) with this
      machine's issuer and caller host name and bodies_otlp: compiled, it is the hand-written snapshot plus the OTLP channel
  mkotlp.py egress-spec <compile-spec> <spec-out> --issuer URL --caller-host NAME --no-record
      the same with record_bodies false and no OTLP: the pool that does not record (site.env RECORD_BODIES=0); compiled, it is the pre-ADR-0033 configuration
  mkotlp.py token <file>     make the pool's token file if it is not there (0600) and print nothing

The token is the last part of the path the gateway posts to: /otlp/<pool>/<token>. gateway-logd's --otlp-tokens-file has the same line.
"""
import argparse, json, os, re, secrets, sys

ADDR = re.compile(r'^(\d{1,3}(\.\d{1,3}){3}):\d{2,5}$')
POOL = re.compile(r'^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$')


def token(path):
    t = open(path).read().strip()
    assert re.fullmatch(r'[A-Za-z0-9_-]{16,128}', t), f'{path}: not a token'
    return t


def path_for(a):
    assert ADDR.match(a.addr), '--addr is IPv4:port (the address of this host the pool\'s network can reach, e.g. 172.17.0.1:4318)'
    assert POOL.match(a.pool), '--pool'
    return {'host': a.addr, 'path': f'/otlp/{a.pool}/{token(a.token_file)}'}


def write(path, doc):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o644)
    with os.fdopen(fd, 'w') as f:
        json.dump(doc, f, indent=1)
        f.write('\n')


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest='cmd', required=True)
    p = sub.add_parser('ingress-spec')
    p.add_argument('spec_in'); p.add_argument('spec_out')
    p = sub.add_parser('egress-spec')
    p.add_argument('spec_in'); p.add_argument('spec_out'); p.add_argument('--issuer', required=True); p.add_argument('--caller-host', required=True)
    sub.choices['egress-spec'].add_argument('--no-record', action='store_true')
    for p in sub.choices.values():
        p.add_argument('--addr'); p.add_argument('--pool'); p.add_argument('--token-file')
    p = sub.add_parser('token'); p.add_argument('file')
    a = ap.parse_args()
    if a.cmd == 'token':
        if not os.path.exists(a.file):
            fd = os.open(a.file, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
            with os.fdopen(fd, 'w') as f:
                f.write(secrets.token_urlsafe(24) + '\n')
        return
    doc = json.load(open(a.spec_in))
    if a.cmd == 'egress-spec' and a.no_record:
        # RECORD_BODIES=0: nothing is recorded, so nothing goes over OTLP (the compiler rejects bodies_otlp without record_bodies)
        assert not a.addr, '--no-record and --addr do not go together'
        doc['pool']['record_bodies'] = False
    else:
        doc['pool']['bodies_otlp'] = path_for(a)
    if a.cmd == 'egress-spec':
        doc['pool']['jwt_issuer'] = a.issuer
        doc['pool']['caller_hostname'] = a.caller_host
    write(a.spec_out, doc)


if __name__ == '__main__':
    try:
        main()
    except AssertionError as e:
        sys.exit(f'mkotlp: {e}')
