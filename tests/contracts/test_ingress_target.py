"""The excerpt of an ingress target is computed twice: mkfabric.py ingress-target on the operator's machine and
internal/fabricpub/domain/ingresstarget.go behind GET /v1/ingress-target. contracts/fabric/ingress-target.golden.json holds one
spec and what mkfabric.py says about it; this test keeps the file equal to mkfabric.py, the Go test
TestIngressTargetGoldenVector keeps Go equal to the file.

    python tests/contracts/test_ingress_target.py --write     # after changing the spec or the algorithm
"""
import contextlib
import copy
import io
import json
import sys
import tempfile
import unittest
from pathlib import Path

import jsonschema

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / 'deploy/install/install'))
import mkfabric  # noqa: E402

GOLDEN = ROOT / 'contracts/fabric/ingress-target.golden.json'


def spec():
    """The contract's example plus what the excerpt has to get right: methods listed or left out, a backend opened with no
    hand-written route, one that is not opened, routes of two backends interleaved."""
    doc = json.loads((ROOT / 'contracts/gateway/ingress-compile-spec.example.json').read_text(encoding='utf-8'))
    shipment, orders = doc['backends']
    shipment['fabric'] = {'path_prefixes': ['/v1/shipments', '/v1/labels'], 'methods': ['GET', 'HEAD', 'POST']}
    empty = dict(copy.deepcopy(shipment), key='billing', hostname='billing.cargopai.example',
                 backend_service_ref='service:cargopai/billing-api', fabric={'path_prefixes': ['/']})
    opened_orders = dict(copy.deepcopy(orders), key='returns', hostname='returns.cargopai.example',
                         backend_service_ref='service:cargopai/returns-api', fabric={'path_prefixes': ['/v1']})
    doc['backends'] = [shipment, orders, empty, opened_orders]
    moved = dict(doc['routes'][2], intent_id='gwi-returns-001', route_id='returns-collection', backend='returns')
    doc['routes'].insert(1, moved)
    return doc


def rendered():
    document = spec()
    return json.dumps({'generated_by': 'tests/contracts/test_ingress_target.py --write (deploy/install/install/mkfabric.py)',
                       'spec': document, 'target': mkfabric.ingress_target(document)}, indent=1, ensure_ascii=False) + '\n'


class IngressTarget(unittest.TestCase):
    def test_the_golden_file_is_what_mkfabric_says(self):
        self.assertEqual(GOLDEN.read_text(encoding='utf-8'), rendered())

    def test_the_command_writes_the_same_excerpt(self):
        golden = json.loads(GOLDEN.read_text(encoding='utf-8'))
        with tempfile.TemporaryDirectory() as tmp:
            source, out = Path(tmp) / 'spec.json', Path(tmp) / 'ingress-target.json'
            source.write_text(json.dumps(golden['spec']), encoding='utf-8')
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertFalse(mkfabric.main(['ingress-target', '--spec', str(source), '--out', str(out)]))
            self.assertEqual(json.loads(out.read_text(encoding='utf-8')), golden['target'])

    def test_the_spec_is_a_valid_ingress_spec(self):
        schema = json.loads((ROOT / 'contracts/gateway/ingress-compile-spec.schema.json').read_text(encoding='utf-8'))
        jsonschema.Draft202012Validator(schema).validate(spec())


if __name__ == '__main__':
    if '--write' in sys.argv:
        GOLDEN.write_text(rendered(), encoding='utf-8')
    else:
        unittest.main()
