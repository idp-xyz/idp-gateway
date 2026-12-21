"""deploy/install/install/mkroutes.py: OpenAPI 3.x 文档 → 入口规格里一个后端的 routes。

OFFLINE，用一份很小的合成 OpenAPI（不是任何真应用的文档）。核对：选择规则、确定性、id 在文档增删别的路径时不变、
只换这个后端的 routes（其余字节不动）、表达不了的路径点名拒绝并区分退出码、输出过 schema 和 ingresscheck，
有 go 和锁定的 agentgateway 二进制时过 `gateway-control compile` 的原生校验（小表一次过；路由多于 42 条时 1.7.0 的 --validate-only 不返回，compile 分轮校验，大表另有一个用例，ADR-0016 V1.5）。
"""
import copy
import json
import os
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

from jsonschema import Draft202012Validator, FormatChecker

R = Path(__file__).resolve().parents[2]
TOOL = R / 'deploy/install/install/mkroutes.py'
SCHEMA = json.loads((R / 'contracts/gateway/ingress-compile-spec.schema.json').read_text(encoding='utf-8'))
GO = '/usr/local/go/bin/go'
AGENTGATEWAY = Path.home() / '.local/opt/agentgateway/1.7.0/agentgateway'

OPS = lambda *m: {k: {'responses': {'200': {'description': 'ok'}}} for k in m}
OPENAPI = {
    'openapi': '3.1.0', 'info': {'title': 'synthetic', 'version': '1'},
    'paths': {
        '/': OPS('get'),
        '/health': OPS('get'),
        '/auth/login': OPS('post'),
        '/api/v1/items/': OPS('get', 'post'),
        '/api/v1/items/{itemId}': {**OPS('get', 'put', 'delete'), 'parameters': []},
        '/api/v1/items/{item_id}/tags/{Tag-Name}': OPS('get', 'patch', 'options', 'head'),
        '/api/v1/orders': OPS('get'),
        '/api/v1/orders/admin/list': OPS('get'),
        '/api/v1/admin/stats': OPS('get'),
        '/api/v1/users/{id}': OPS('get'),
        '/api/v1/files/{name}.json': OPS('get'),
        '/api/v1/odd:path': OPS('get'),
        '/api/v1/dup/{a}': OPS('get'),
        '/api/v1/dup/{b}': OPS('get', 'post'),
        '/api/v1/traced': OPS('trace'),
        '/api/v1/mixed': OPS('get', 'trace'),
    },
}
SELECT = ['--include', '/api/v1', '--exclude-prefix', '/api/v1/admin', '--exclude-prefix', '/api/v1/users', '--exclude-segment', 'admin']
GOOD = ['--include', '/api/v1/items', '--include', '/api/v1/orders', '--exclude-segment', 'admin']


def spec(extra_backend=True):
    backends = [{'key': 'standin', 'backend_service_ref': 'service:idp-gateway/standin', 'hostname': 'standin.ingress.idp.test', 'audiences': ['standin'],
                 'caller_token': 'STRIP', 'upstream_host': 'backend-bridge.idp.test', 'upstream_port': 9443, 'upstream_tls': 'VERIFY_REQUIRED',
                 'upstream_sni': 'standin.bridge.idp.test', 'route_timeout': '9s', 'max_request_body': '1m'}]
    if extra_backend:
        backends.append({**backends[0], 'key': 'shop', 'backend_service_ref': 'service:idp-gateway/shop', 'hostname': 'shop.ingress.idp.test',
                         'audiences': ['shop-api'], 'caller_token': 'PRESERVE', 'upstream_sni': 'shop.bridge.idp.test'})

    def route(rid, backend, path, methods):
        return {'intent_id': 'gwi-' + rid, 'route_id': rid, 'backend': backend, 'logical_path': path, 'allowed_methods': methods,
                'api_asset_ref': 'apiasset:idp-gateway/x/v1', 'authz_profile': 'public-oidc-jwt-v1', 'approval_ref': 'APPROVAL-PENDING-X',
                'expected_generation': 0, 'transport': 'HTTP', 'policy_bundle_ref': 'policy:ingress-standard-v1'}
    return {'traffic_class': 'INGRESS',
            'pool': {'name': 'ingress-test', 'environment': 'TEST', 'listen_port': 8081, 'bind_address': '127.0.0.1', 'admin_addr': '127.0.0.1:15000',
                     'stats_addr': '127.0.0.1:15020', 'readiness_addr': '127.0.0.1:15021', 'readback_port': 8443,
                     'publisher_identity': 'spiffe://idp.test/gateway-control/publisher', 'tls_dir': 'tls', 'jwt_issuer': 'https://issuer.example',
                     'jwks_file': 'tls/jwks.json',
                     'limiter': {'host': 'gateway-limiter.idp.test', 'port': 9445, 'tls_hostname': 'gateway-limiter.idp.test', 'timeout': '1s'}},
            'backends': backends,
            'routes': [route('standin-echo', 'standin', '/v1/echo', ['GET']), route('shop-old', 'shop', '/old', ['GET']),
                       route('standin-item', 'standin', '/v1/items/{item_id}', ['GET', 'PUT'])]}


class Tool(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.dir = Path(self.tmp.name)
        self.addCleanup(self.tmp.cleanup)

    def write(self, name, doc, indent=2, newline='\n'):
        path = self.dir / name
        path.write_text(json.dumps(doc, indent=indent, ensure_ascii=False) + newline, encoding='utf-8')
        return path

    def run_tool(self, *argv):
        env = {k: v for k, v in os.environ.items() if 'proxy' not in k.lower()}
        return subprocess.run([sys.executable, str(TOOL), *argv], capture_output=True, text=True, env=env)

    def make(self, openapi=None, selection=SELECT, backend='shop', spec_doc=None, out='out.json', extra=()):
        api = self.write('openapi.json', openapi or OPENAPI)
        sp = self.write('spec.json', spec_doc or spec())
        r = self.run_tool('--openapi', str(api), '--backend', backend, '--spec', str(sp), '--out', str(self.dir / out), *selection, *extra)
        return r, sp

    def routes_of(self, r):
        self.assertEqual(r.returncode, 0, r.stderr)
        return json.loads((self.dir / 'out.json').read_text(encoding='utf-8'))


class Generation(Tool):
    def test_selection_and_fields(self):
        r, _ = self.make(extra=['--skip-inexpressible'])
        doc = self.routes_of(r)
        mine = [x for x in doc['routes'] if x['backend'] == 'shop']
        self.assertEqual([x['logical_path'] for x in mine],
                         ['/api/v1/dup/{a}', '/api/v1/items/', '/api/v1/items/{item_id}/tags/{tag_name}', '/api/v1/items/{itemid}', '/api/v1/mixed', '/api/v1/orders'])
        by = {x['logical_path']: x for x in mine}
        self.assertEqual(by['/api/v1/items/']['allowed_methods'], ['GET', 'POST'])
        self.assertEqual(by['/api/v1/items/{item_id}/tags/{tag_name}']['allowed_methods'], ['GET', 'HEAD', 'PATCH', 'OPTIONS'])
        self.assertEqual(by['/api/v1/mixed']['allowed_methods'], ['GET'])      # TRACE 跳过，GET 留着
        for x in mine:
            self.assertEqual(list(x), ['intent_id', 'route_id', 'backend', 'logical_path', 'allowed_methods', 'api_asset_ref', 'authz_profile', 'approval_ref',
                                       'expected_generation', 'transport', 'policy_bundle_ref'])
            self.assertEqual((x['api_asset_ref'], x['authz_profile'], x['approval_ref'], x['policy_bundle_ref'], x['transport'], x['expected_generation']),
                             ('apiasset:idp-gateway/shop/v1', 'public-oidc-jwt-v1', 'APPROVAL-PENDING-SHOP', 'policy:ingress-standard-v1', 'HTTP', 0))
        self.assertEqual(list(Draft202012Validator(SCHEMA, format_checker=FormatChecker()).iter_errors(doc)), [])
        self.assertNotIn('/api/v1/admin/stats', by)
        self.assertNotIn('/api/v1/orders/admin/list', by)       # /admin/ 在 /api/v1 之后的中间
        self.assertNotIn('/api/v1/users/{id}', by)
        self.assertNotIn('/health', by)

    def test_exclusion_rules(self):
        for rule, value in (('--exclude-segment', 'orders'), ('--exclude-prefix', '/api/v1/orders')):
            r, _ = self.make(selection=['--include', '/api/v1/orders', rule, value])
            self.assertEqual(r.returncode, 3, (rule, r.stderr))        # 一条也选不出
        r, _ = self.make(selection=['--include', '/api/v1/orders', '--exclude-regex', r'/admin/'])
        self.assertEqual([x['logical_path'] for x in self.routes_of(r)['routes'] if x['backend'] == 'shop'], ['/api/v1/orders'])
        r, _ = self.make(selection=['--include', '/api/v1/ord'])       # 按段匹配，不是字符前缀
        self.assertEqual(r.returncode, 3)

    def test_param_names_are_normalised_and_ids_fit(self):
        r, _ = self.make(selection=GOOD)
        for x in self.routes_of(r)['routes']:
            self.assertRegex(x['route_id'], r'^[a-z][a-z0-9-]{2,63}$')
            self.assertRegex(x['intent_id'], r'^gwi-[a-z0-9-]{3,64}$')
        long_path = '/api/v1/' + '/'.join(['a-long-segment-name-' + str(i) for i in range(12)])
        api = copy.deepcopy(OPENAPI); api['paths'][long_path] = OPS('get')
        r, _ = self.make(openapi=api, selection=['--include', '/api/v1/a-long-segment-name-0'])
        doc = self.routes_of(r)
        long = [x for x in doc['routes'] if x['backend'] == 'shop']
        self.assertEqual(len(long), 1)
        self.assertLessEqual(len(long[0]['route_id']), 64)

    def test_byte_identical_and_order_independent(self):
        self.make(selection=GOOD)
        first = (self.dir / 'out.json').read_bytes()
        self.make(selection=GOOD)
        self.assertEqual((self.dir / 'out.json').read_bytes(), first)
        reordered = dict(OPENAPI, paths=dict(reversed(list(OPENAPI['paths'].items()))))
        self.make(openapi=reordered, selection=GOOD)
        self.assertEqual((self.dir / 'out.json').read_bytes(), first)

    def test_ids_do_not_change_when_an_unrelated_path_is_added(self):
        self.make(selection=GOOD)
        before = {x['logical_path']: (x['intent_id'], x['route_id']) for x in json.loads((self.dir / 'out.json').read_text())['routes'] if x['backend'] == 'shop'}
        api = copy.deepcopy(OPENAPI)
        api['paths']['/api/v1/items/aaa-first'] = OPS('get')
        api['paths']['/api/v1/orders/zzz-last'] = OPS('delete')
        self.make(openapi=api, selection=GOOD)
        after = {x['logical_path']: (x['intent_id'], x['route_id']) for x in json.loads((self.dir / 'out.json').read_text())['routes'] if x['backend'] == 'shop'}
        self.assertEqual({k: v for k, v in after.items() if k in before}, before)
        self.assertEqual(len(after), len(before) + 2)
        self.assertEqual(len({v[1] for v in after.values()}), len(after))

    def test_fields_are_parameters(self):
        r, _ = self.make(selection=GOOD, extra=['--api-asset-ref', 'apiasset:idp-gateway/shop/v2', '--authz-profile', 'p-v2', '--approval-ref', 'APPROVAL-7',
                                                '--policy-bundle-ref', 'policy:other-v1'])
        for x in self.routes_of(r)['routes']:
            if x['backend'] == 'shop':
                self.assertEqual((x['api_asset_ref'], x['authz_profile'], x['approval_ref'], x['policy_bundle_ref']),
                                 ('apiasset:idp-gateway/shop/v2', 'p-v2', 'APPROVAL-7', 'policy:other-v1'))


class Replacement(Tool):
    def test_only_this_backends_routes_are_replaced_and_the_rest_is_byte_identical(self):
        r, sp = self.make(selection=GOOD)
        old, new = json.loads(sp.read_text()), self.routes_of(r)
        for key in old:
            if key != 'routes':
                self.assertEqual(new[key], old[key])
        self.assertEqual([x for x in new['routes'] if x['backend'] != 'shop'], [x for x in old['routes'] if x['backend'] != 'shop'])
        # 新的放在原来第一条的位置：standin-echo，然后是 shop 的，然后 standin-item
        self.assertEqual([x['backend'] for x in new['routes']][0], 'standin')
        self.assertEqual(new['routes'][-1]['route_id'], 'standin-item')
        # 把 shop 的路由从新旧两边都拿掉，剩下的文本逐字节相同
        text_old = json.dumps({**old, 'routes': [x for x in old['routes'] if x['backend'] != 'shop']}, indent=2, ensure_ascii=False) + '\n'
        text_new = json.dumps({**new, 'routes': [x for x in new['routes'] if x['backend'] != 'shop']}, indent=2, ensure_ascii=False) + '\n'
        self.assertEqual(text_old, text_new)

    def test_no_previous_routes_for_the_backend_go_to_the_end(self):
        doc = spec(); doc['routes'] = [x for x in doc['routes'] if x['backend'] != 'shop']
        r, _ = self.make(selection=GOOD, spec_doc=doc)
        new = self.routes_of(r)
        self.assertEqual([x['backend'] for x in new['routes']][:2], ['standin', 'standin'])
        self.assertEqual(new['routes'][-1]['backend'], 'shop')

    def test_running_it_twice_changes_nothing(self):
        self.make(selection=GOOD)
        once = (self.dir / 'out.json').read_bytes()
        r = self.run_tool('--openapi', str(self.dir / 'openapi.json'), '--backend', 'shop', '--spec', str(self.dir / 'out.json'), '--out', str(self.dir / 'out2.json'), *GOOD)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual((self.dir / 'out2.json').read_bytes(), once)

    def test_the_spec_style_is_kept_or_refused(self):
        for indent, newline in ((2, ''), (4, '\n')):
            api = self.write('openapi.json', OPENAPI)
            sp = self.write('s.json', spec(), indent=indent, newline=newline)
            r = self.run_tool('--openapi', str(api), '--backend', 'shop', '--spec', str(sp), '--out', str(self.dir / 'o.json'), *GOOD)
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertTrue((self.dir / 'o.json').read_text().endswith('\n' if newline else '}'))
        sp = self.dir / 'compact.json'; sp.write_text(json.dumps(spec()))
        r = self.run_tool('--openapi', str(self.dir / 'openapi.json'), '--backend', 'shop', '--spec', str(sp), '--out', str(self.dir / 'o2.json'), *GOOD)
        self.assertEqual(r.returncode, 2)
        self.assertFalse((self.dir / 'o2.json').exists())
        r = self.run_tool('--openapi', str(self.dir / 'openapi.json'), '--backend', 'shop', '--spec', str(sp), '--out', str(self.dir / 'o2.json'), '--reformat', *GOOD)
        self.assertEqual(r.returncode, 0, r.stderr)

    def test_unknown_backend_and_bad_input_write_nothing(self):
        r, _ = self.make(backend='nosuch', selection=GOOD)
        self.assertEqual(r.returncode, 2)
        self.assertIn('nosuch', r.stderr)
        self.assertFalse((self.dir / 'out.json').exists())
        bad = self.dir / 'bad.json'; bad.write_text('{"swagger": "2.0", "paths": {}}')
        r = self.run_tool('--openapi', str(bad), '--backend', 'shop', '--fragment-out', str(self.dir / 'f.json'))
        self.assertEqual(r.returncode, 2)
        self.assertFalse((self.dir / 'f.json').exists())

    def test_fragment(self):
        api = self.write('openapi.json', OPENAPI)
        r = self.run_tool('--openapi', str(api), '--backend', 'shop', '--fragment-out', str(self.dir / 'f.json'), *GOOD)
        self.assertEqual(r.returncode, 0, r.stderr)
        frag = json.loads((self.dir / 'f.json').read_text())
        self.assertEqual(list(frag), ['routes'])
        self.assertTrue(all(x['backend'] == 'shop' for x in frag['routes']))


class Refusals(Tool):
    def test_inexpressible_paths_are_named_and_nothing_is_written(self):
        r, _ = self.make(selection=['--include', '/api/v1'])        # 含 {name}.json、odd:path、dup、traced
        self.assertEqual(r.returncode, 3)
        self.assertFalse((self.dir / 'out.json').exists())
        for path in ('/api/v1/files/{name}.json', '/api/v1/odd:path', '/api/v1/dup/{b}', '/api/v1/traced'):
            self.assertIn(path, r.stderr)
        r, _ = self.make(selection=[])
        self.assertEqual(r.returncode, 3)
        self.assertRegex(r.stderr, r'表达不了 /：根路径')

    def test_skip_inexpressible_lists_each_and_reports(self):
        rep = self.dir / 'rep.json'
        r, _ = self.make(selection=['--include', '/api/v1'], extra=['--skip-inexpressible', '--report', str(rep)])
        self.assertEqual(r.returncode, 0, r.stderr)
        report = json.loads(rep.read_text())
        self.assertEqual({x['path'] for x in report['inexpressible']}, {'/api/v1/files/{name}.json', '/api/v1/odd:path', '/api/v1/dup/{b}', '/api/v1/traced'})
        self.assertEqual({x['path']: x['reason'] for x in report['methods_skipped']}['/api/v1/mixed'][:8], '方法 TRACE')
        self.assertEqual(report['excluded_by_rule'], {'不在任何 --include 前缀下': ['/', '/auth/login', '/health']})

    def test_every_path_is_accounted_for(self):
        rep = self.dir / 'rep.json'
        r, _ = self.make(selection=SELECT, extra=['--skip-inexpressible', '--report', str(rep)])
        doc = self.routes_of(r)
        report = json.loads(rep.read_text())
        seen = len([x for x in doc['routes'] if x['backend'] == 'shop']) + len(report['inexpressible']) + sum(len(v) for v in report['excluded_by_rule'].values())
        self.assertEqual(seen, len(OPENAPI['paths']))


class Accepted(Tool):
    def test_ingresscheck_accepts_the_output(self):
        r, _ = self.make(selection=GOOD)
        out = self.dir / 'out.json'
        bridge = self.dir / 'bridge.json'
        bridge.write_text(json.dumps({'listen_port': 9443, 'backends': [
            {'key': 'standin', 'server_name': 'standin.bridge.idp.test', 'upstream': 'standin-app:8000', 'host_header': 's.example', 'network': 'x_default'},
            {'key': 'shop', 'server_name': 'shop.bridge.idp.test', 'upstream': 'shop-api-1:8000', 'host_header': 'shop.example', 'network': 'shop_default'}]}))
        c = subprocess.run([sys.executable, str(R / 'deploy/install/install/ingresscheck.py'), str(out), str(bridge)], capture_output=True, text=True)
        self.assertEqual(c.returncode, 0, c.stderr)

    @unittest.skipUnless(os.path.exists(GO) and AGENTGATEWAY.exists(), 'needs go and the pinned agentgateway 1.7.0')
    def test_gateway_control_compile_with_native_validation(self):
        r, _ = self.make(selection=GOOD)
        env = {k: v for k, v in os.environ.items() if 'proxy' not in k.lower()}
        binary = self.dir / 'gateway-control'
        b = subprocess.run([GO, 'build', '-o', str(binary), './cmd/gateway-control'], cwd=R, capture_output=True, text=True, env=env)
        self.assertEqual(b.returncode, 0, b.stderr)
        c = subprocess.run([str(binary), 'compile', '--spec', str(self.dir / 'out.json'), '--output-gateway', str(self.dir / 'g.yaml'), '--output-policy', str(self.dir / 'p.json'),
                            '--agentgateway', str(AGENTGATEWAY), '--lock-file', str(R / 'deploy/agentgateway/agentgateway.lock.json')],
                           capture_output=True, text=True, env=env, timeout=60)
        self.assertEqual(c.returncode, 0, c.stdout + c.stderr)
        line = json.loads(c.stdout.strip().splitlines()[-1])
        self.assertEqual((line['outcome'], line['native_validated']), ('COMPILED', True))
        self.assertLess(line['routes'], 43)
        self.assertEqual(line.get('native_rounds'), 1)     # 一次过，与分轮之前同样的字节

    @unittest.skipUnless(os.path.exists(GO) and AGENTGATEWAY.exists(), 'needs go and the pinned agentgateway 1.7.0')
    def test_gateway_control_compile_with_native_validation_large_table(self):
        # 路由比 42 条多：1.7.0 的 --validate-only 对整张表不返回，compile 分轮校验，仍要 COMPILED 且 native_validated。
        api = copy.deepcopy(OPENAPI)
        for i in range(70):
            api['paths']['/api/v2/things%03d/{id}' % i] = OPS('get', 'post')
        r, _ = self.make(openapi=api, selection=['--include', '/api/v2'])
        doc = self.routes_of(r)
        self.assertGreater(len([x for x in doc['routes'] if x['backend'] == 'shop']), 60)
        binary = self.dir / 'gateway-control'
        env = {k: v for k, v in os.environ.items() if 'proxy' not in k.lower()}
        b = subprocess.run([GO, 'build', '-o', str(binary), './cmd/gateway-control'], cwd=R, capture_output=True, text=True, env=env)
        self.assertEqual(b.returncode, 0, b.stderr)
        c = subprocess.run([str(binary), 'compile', '--spec', str(self.dir / 'out.json'), '--output-gateway', str(self.dir / 'g.yaml'), '--output-policy', str(self.dir / 'p.json'),
                            '--agentgateway', str(AGENTGATEWAY), '--lock-file', str(R / 'deploy/agentgateway/agentgateway.lock.json')],
                           capture_output=True, text=True, env=env, timeout=120)
        self.assertEqual(c.returncode, 0, c.stdout + c.stderr)
        line = json.loads(c.stdout.strip().splitlines()[-1])
        self.assertEqual((line['outcome'], line['native_validated']), ('COMPILED', True))
        self.assertGreater(line['routes'], 42)
        self.assertGreater(line['native_rounds'], 1)


if __name__ == '__main__':
    unittest.main()
