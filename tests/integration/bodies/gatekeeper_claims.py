#!/usr/bin/env python3
"""The claim names (not values) of an access token from the repo's local Gatekeeper stack, and the size of its header and payload (ADR-0033 decision 4).

  tests/integration/gatekeeper/stack.sh up      (inside the docker lock; ports 27621-27623)
  flock <lock> python3 tests/integration/bodies/gatekeeper_claims.py
  tests/integration/gatekeeper/stack.sh down

Prints: the JOSE header's fields and length, the payload's claim names with the type and length of each value, the lengths of the three segments.
No value is printed except the algorithm and the token type. Whether a claim is itself a secret is a reading of the names and lengths, in the ADR.
"""
import base64, json, sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'gatekeeper'))
import run as gk  # noqa: E402  (reads the stack's environment at import: the stack must be up)


def seg(s):
    return json.loads(base64.urlsafe_b64decode(s + '=' * (-len(s) % 4)))


def main():
    state = gk.seed()
    token = gk.token_for(state['blue']['client'])
    assert token, 'no token'
    h, p, sig = token.split('.')
    header, payload = seg(h), seg(p)
    print(json.dumps({'segment lengths (header, payload, signature)': [len(h), len(p), len(sig)], 'header fields': {k: (v if k in ('alg', 'typ') else f'<{type(v).__name__} {len(str(v))}>') for k, v in header.items()},
                      'payload claims': {k: f'<{type(v).__name__} {len(json.dumps(v))}>' for k, v in payload.items()},
                      'names inside dict claims': {k: sorted(v) for k, v in payload.items() if isinstance(v, dict)}}, indent=1))


if __name__ == '__main__':
    main()
