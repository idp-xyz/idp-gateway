#!/usr/bin/env python3
"""ADR-0033 work package 1, the gateway and gateway-logd parts. Repeatable, loopback only, no Gatekeeper, no docker, no real carrier.

  run.py proofs        decision 12 (a), (b), (d) for WanbExpress and SF (+ the credential_header and hostile-echo runs)
  run.py expressions   what the access-log expressions do on the locked 1.7.0 binary: field behaviour, the per-character cost table,
                       the worst-case line, the split line
  run.py readback      the keeper's read-backs are not recorded (stdout, OTLP, logd), callers are; --control: without the filter, must fail
  run.py all           all of them

Builds gateway-control, gateway-logd and provider-signer from this tree into a scratch directory first. Needs the locked gateway binary at
~/.local/opt/agentgateway/1.7.0/agentgateway (the same place the ingress and AI suites look). Python: the repo's .venv (yaml, PyJWT, cryptography).
"""
from __future__ import annotations

import argparse, sys, tempfile
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import rig  # noqa: E402


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('suite', choices=['proofs', 'expressions', 'digest', 'readback', 'all'])
    ap.add_argument('--only', action='append', help="proofs: only these variants (standin, credhdr, hostile); readback: only these kinds (ingress, wanbexpress, sfintl)")
    ap.add_argument('--keep', help='keep the work directory here (default: a temporary one, removed)')
    ap.add_argument('--control', action='store_true', help='readback: leave the filter out of the compiled configuration (the host as it was); must FAIL')
    ap.add_argument('--quick', action='store_true', help='expressions: skip the all-code-points cost table (about a minute)')
    args = ap.parse_args()
    work = Path(args.keep) if args.keep else Path(tempfile.mkdtemp(prefix='bodies-'))
    work.mkdir(parents=True, exist_ok=True)
    bins = rig.build(work)
    failures: list[str] = []
    if args.suite in ('proofs', 'all'):
        import proofs
        failures += proofs.run_all(bins, work, only=set(args.only) if args.only else None)
    if args.suite in ('readback', 'all'):
        import readback
        failures += readback.run_all(bins, work, control=args.control, only=set(args.only) if args.only else None)
    if args.suite in ('digest', 'all'):
        import digest
        failures += digest.run_all(bins, work)
    if args.suite in ('expressions', 'all'):
        import expressions
        failures += expressions.run_all(bins, work, quick=args.quick)
    for f in failures:
        print('FAIL:', f)
    print('RESULT:', 'FAIL' if failures else 'PASS', f'({len(failures)} failures)')
    return 1 if failures else 0


if __name__ == '__main__':
    raise SystemExit(main())
