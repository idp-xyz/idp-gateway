"""Route names are computed twice: mkroutes.py on the operator's machine and internal/fabricpub/domain/routename.go in gateway-fabric.
contracts/fabric/route-naming.golden.json holds what mkroutes.py says; this test keeps the file equal to mkroutes.py, the Go test
TestRouteNamingGoldenVectors keeps Go equal to the file.

    python tests/contracts/test_route_naming.py --write     # after changing the cases or the algorithm
"""
import json
import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / 'deploy/install/install'))
import mkroutes  # noqa: E402

GOLDEN = ROOT / 'contracts/fabric/route-naming.golden.json'
SHORT, LONG_KEY = 'app', 'a-backend-key-of-thirty-two-char'

# Synthetic paths only: this repository is public.
PATHS = [
    '/v1/items', '/v1/items/', '/v1/items/{itemId}', '/v1/items/{item_id}', '/v1/items/{ItemID}', '/v1/items/{id}/parts/{partId}',
    '/v1/pairs/{id}/{id}', '/v1/pairs/{Id}/{id}/{ID}', '/v1/shops/{shop-id}/orders/{order.id}', '/v1/x/{2fa}', '/v1/x/{_private}', '/v1/x/{-}',
    '/v1/x/{名字}', '/v1/x/{İd}', '/v1/x/{a b}', '/v1/x/{a$b}', '/v1/x/{aVeryLongTemplateNameThatGoesPastTheLimit}',
    '/v1/x/{aVeryLongTemplateNameThatGoesPastTheLimit}/{aVeryLongTemplateNameThatGoesPastTheLimit}',
    '/v1/dashed-name/with.dot/and_underscore/~tilde', '/v1/--/x', '/v1/CamelCase/Segment', '/~', '/_/-',
    '/v2/' + 'very-long-segment/' * 8 + '{tailId}', '/v1/' + 'x' * 200,
    # not expressible
    '/', '', 'v1/items', '/v1//items', '/v1/items//', '//', '/v1/.hidden', '/v1/..', '/v1/{a}.json', '/v1/x{a}', '/v1/{a}{b}', '/v1/{}',
    '/v1/{a/b}', '/v1/{a', '/v1/a}', '/v1/a b', '/v1/a%20b', '/v1/a:b', '/v1/café', '/v1/a?b=1', '/v1/$batch',
]


def vectors():
    out = []
    for key in (SHORT, LONG_KEY):
        for path in PATHS:
            try:
                logical = mkroutes.logical_path(path)
            except mkroutes.Refuse:
                out.append({'key': key, 'path': path, 'logical_path': None})
                continue
            intent_id, route_id = mkroutes.ids(key, path)
            out.append({'key': key, 'path': path, 'logical_path': logical, 'intent_id': intent_id, 'route_id': route_id})
    return out


def rendered():
    return json.dumps({'generated_by': 'tests/contracts/test_route_naming.py --write (deploy/install/install/mkroutes.py)', 'vectors': vectors()},
                      indent=1, ensure_ascii=False) + '\n'


class RouteNaming(unittest.TestCase):
    def test_the_golden_file_is_what_mkroutes_says(self):
        self.assertEqual(GOLDEN.read_text(encoding='utf-8'), rendered())

    def test_the_methods_and_their_order_are_the_same_on_both_sides(self):
        source = (ROOT / 'internal/fabricpub/domain/routeset.go').read_text(encoding='utf-8')
        listed = source.split('var methodOrder = []string{', 1)[1].split('}', 1)[0]
        self.assertEqual([m.strip().strip('"') for m in listed.split(',')], mkroutes.SUPPORTED)


if __name__ == '__main__':
    if '--write' in sys.argv:
        GOLDEN.write_text(rendered(), encoding='utf-8')
    else:
        unittest.main()
