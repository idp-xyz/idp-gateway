#!/usr/bin/env python3
"""Mutation controls for the credential masking (ADR-0033 decision 12): with each of these changes applied in turn to a COPY of the tree, the
proofs (run.py proofs) must fail. A mutation that does not make them fail means the proofs cannot see that kind of leak.

  python tests/integration/bodies/mutations.py            # all seven; prints caught / NOT CAUGHT for each; exit 1 if any is not caught
  python tests/integration/bodies/mutations.py NAME ...   # some of them

The copy is made from `git ls-files` plus untracked files (so uncommitted work is tested), in a temporary directory; the tree under test is not touched.
"""
from __future__ import annotations

import shutil, subprocess, sys, tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3]
PY = sys.executable

# name -> (file, old, new, how many times old must occur, what it does)
MUTATIONS = {
    'authorization-not-masked': (
        'internal/routecompile/domain/bodylog.go',
        '` && k.matches(`', '` && k != "authorization" && k.matches(`', 2,
        'the credential-name test says the Authorization header is not credential-like: it is logged whole in the plain header text'),
    'jwt-keeps-signature': (
        'internal/routecompile/domain/bodylog.go',
        '+ ".****")[0])[0] : ', '+ "." + c.split(".")[2])[0])[0] : ', 1,
        'a JWT Bearer value is shown whole, signature included'),
    'opaque-reveals-8': (
        'internal/routecompile/domain/bodylog.go',
        ') - 4) + " [len "', ') - 8) + " [len "', 1,
        'the shortening of values of 32 characters and more shows the last 8 characters, not 4'),
    'carrier-credential-header-not-listed': (
        'internal/routecompile/domain/bodylog.go',
        'b.CredentialHeaders = []string{h}', '_ = h', 1,
        'a carrier spec\'s credential_header is not added to the list of credential-like headers'),
    'jwt-cut-without-marker': (
        'internal/routecompile/domain/bodylog.go',
        '+ ".****")[0])[0] : ', '+ "")[0])[0] : ', 1,
        'a shortened JWT (cut or not) loses its closing .**** marker: the payload would be cut through blindly, and logd must then redact it'),
    'logd-carrier-guard-removed': (
        'internal/gatewaylogs/domain/guard.go',
        'if carrierShape.MatchString(s) {', 'if false && carrierShape.MatchString(s) {', 1,
        'gateway-logd no longer replaces a Hc-OweDeveloper / Sf-OpenApi credential found in a body or header'),
    # not a masking mutation: the keeper's read-backs are recorded again (the compiler writes no accessLog.filter); caught by the readback suite
    'readback-filter-removed': (
        'internal/routecompile/domain/bodylog.go',
        'return ReadBackFilter(readbackPort)\n}', 'return ""\n}', 1,
        'the compiler writes no accessLog.filter: the keeper\'s GET /config_dump and /api/runtime are recorded with their bodies again'),
}

# the suite that must catch a mutation (default: the credential proofs)
SUITE = {'readback-filter-removed': 'readback'}


def copy_tree(dest: Path) -> None:
    names = subprocess.run(['git', 'ls-files', '-z', '--cached', '--others', '--exclude-standard'], cwd=ROOT, capture_output=True, check=True).stdout.split(b'\0')
    for raw in names:
        if not raw:
            continue
        src = ROOT / raw.decode()
        if src.is_file():
            target = dest / raw.decode()
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(src, target)


def main() -> int:
    wanted = sys.argv[1:] or list(MUTATIONS)
    unknown = [n for n in wanted if n not in MUTATIONS]
    if unknown:
        print('unknown mutation:', unknown, '; known:', list(MUTATIONS))
        return 2
    uncaught = []
    for name in wanted:
        path, old, new, count, what = MUTATIONS[name]
        with tempfile.TemporaryDirectory(prefix='bodies-mutation-') as tmp:
            tree = Path(tmp) / 'tree'
            copy_tree(tree)
            source = (tree / path).read_text()
            if source.count(old) != count:
                print(f'{name}: the text to change occurs {source.count(old)} times, expected {count}: the mutation no longer applies')
                return 2
            (tree / path).write_text(source.replace(old, new))
            r = subprocess.run([PY, str(tree / 'tests/integration/bodies/run.py'), SUITE.get(name, 'proofs'), '--keep', str(Path(tmp) / 'work')],
                               capture_output=True, text=True, cwd=tree)
            out = r.stdout + r.stderr
            failed = [l for l in out.splitlines() if l.startswith('FAIL:')]
            built = 'RESULT:' in out  # the suite ran to its end: the mutation did not just break the build
            caught = r.returncode == 1 and built and bool(failed)
            print(f'{name}: {"caught" if caught else "NOT CAUGHT"} ({what})')
            for line in failed[:3]:
                print('    ', line[:240])
            if len(failed) > 3:
                print(f'     ... {len(failed)} failures in all')
            if not caught:
                uncaught.append(name)
                print(out[-1500:])
    print('uncaught:', uncaught or 'none')
    return 1 if uncaught else 0


if __name__ == '__main__':
    raise SystemExit(main())
