"""`install.sh <site.env> app …`（ADR-0043 决定 1 到 4，deploy/install/install/app.py）。

OFFLINE，不要 docker。mkfront、mkbridge、ingresscheck、mkfabric、mkotlp 是真的；docker、systemctl、pgrep 是 PATH 里的替身，
gateway-control 和 install.sh 的 layout、config、start、fabric 四步是做同样几件事的替身。真的安装脚本和真的池在
tests/integration/ingress/app_command_rehearsal.py。
"""
import getpass, importlib.util, json, os, shutil, signal, socket, subprocess, sys, tempfile, textwrap, threading, time, unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

R = Path(__file__).resolve().parents[2]
INSTALL = R / 'deploy/install/install'
spec_ = importlib.util.spec_from_file_location('app', INSTALL / 'app.py')
app = importlib.util.module_from_spec(spec_)
spec_.loader.exec_module(app)

SPEC = '''{
  "traffic_class": "INGRESS",
  "pool": { "name": "ingress-test", "environment": "TEST", "listen_port": 8081, "bind_address": "127.0.0.1", "admin_addr": "127.0.0.1:15000",
    "readback_port": 8443, "publisher_identity": "spiffe://idp.test/gateway-control/publisher", "tls_dir": "tls", "jwks_file": "tls/jwks.json",
    "limiter": { "host": "gateway-limiter.idp.test", "port": 9445, "tls_hostname": "gateway-limiter.idp.test", "timeout": "1s" } },
  "backends": [
    { "key": "orders", "backend_service_ref": "service:example/orders", "hostname": "orders.ingress.idp.test",
      "audiences": ["orders-api"], "upstream_host": "backend-bridge.idp.test", "upstream_port": 9443,
      "upstream_tls": "VERIFY_REQUIRED", "upstream_sni": "orders.bridge.idp.test", "route_timeout": "9s", "max_request_body": "1m",
      "fabric": { "path_prefixes": ["/v1"], "methods": ["GET", "POST"] } }
  ],
  "routes": [
    { "intent_id": "gwi-orders-items", "route_id": "orders-items", "backend": "orders", "logical_path": "/v1/items", "allowed_methods": ["GET", "POST"] },
    { "intent_id": "gwi-orders-item", "route_id": "orders-item", "backend": "orders", "logical_path": "/v1/items/{item_id}", "allowed_methods": ["GET"] }
  ]
}
'''
BRIDGE = '''{
    "listen_port": 9443,
    "gateway_name": "backend-bridge.idp.test",
    "backends": [
        {"key": "orders", "server_name": "orders.bridge.idp.test", "upstream": "orders-api:8000", "network": "orders_default", "host_header": "orders.example.test"}
    ]
}
'''


def shop(**over):
    doc = {'key': 'shop', 'network': 'shop_default', 'address': 'shop-api:PORT', 'host_header': 'shop.example.test', 'audiences': ['shop-api'], 'path_prefixes': ['/api']}
    doc.update(over)
    return {k: v for k, v in doc.items() if v is not None}


def orders(**over):
    doc = {'key': 'orders', 'network': 'orders_default', 'address': 'orders-api:8000', 'host_header': 'orders.example.test', 'audiences': ['orders-api'],
           'path_prefixes': ['/v1']}
    doc.update(over)
    return doc


class Derive(unittest.TestCase):
    def derive(self, doc):
        return app.derive(json.loads(SPEC), json.loads(BRIDGE), app.parse_app(doc))

    def test_a_new_application_is_named_after_the_ones_there(self):
        spec, bridge = self.derive(shop(address='shop-api:9000', caller_token='STRIP'))
        new = spec['backends'][1]
        self.assertEqual(new, {'key': 'shop', 'backend_service_ref': 'service:example/shop', 'hostname': 'shop.ingress.idp.test', 'audiences': ['shop-api'],
                               'upstream_host': 'backend-bridge.idp.test', 'upstream_port': 9443, 'upstream_tls': 'VERIFY_REQUIRED',
                               'upstream_sni': 'shop.bridge.idp.test', 'route_timeout': '9s', 'max_request_body': '1m', 'fabric': {'path_prefixes': ['/api']}})
        self.assertEqual(bridge['backends'][1], {'key': 'shop', 'server_name': 'shop.bridge.idp.test', 'upstream': 'shop-api:9000',
                                                 'host_header': 'shop.example.test', 'network': 'shop_default'})
        self.assertEqual((spec['routes'], spec['pool']), (json.loads(SPEC)['routes'], json.loads(SPEC)['pool']))

    def test_an_optional_field_left_out_keeps_what_the_spec_has(self):
        before = json.loads(SPEC)
        spec, bridge = self.derive(orders())
        self.assertEqual((spec, bridge), (before, json.loads(BRIDGE)))
        # 同一组值换个次序、写出缺省值，都不算改。
        spec, _ = self.derive(orders(methods=['POST', 'GET'], caller_token='STRIP', response_location='STRIP', forward_request_headers=[]))
        self.assertEqual(spec, before)
        spec, _ = self.derive(orders(route_timeout='30s', path_prefixes=['/v1', '/v2']))
        changed = spec['backends'][0]
        self.assertEqual((changed['route_timeout'], changed['max_request_body'], changed['fabric']), ('30s', '1m', {'path_prefixes': ['/v1', '/v2'], 'methods': ['GET', 'POST']}))

    def test_paths_whose_bodies_are_not_kept(self):
        before = json.loads(SPEC)
        spec, bridge = self.derive(orders(unrecorded_body_paths=[]))
        self.assertEqual(spec, before)
        spec, bridge = self.derive(orders(unrecorded_body_paths=['/v1/items']))
        self.assertEqual((spec['backends'][0]['unrecorded_body_paths'], bridge), (['/v1/items'], json.loads(BRIDGE)))
        self.assertEqual(app.describe('orders', before, bridge, spec, bridge), ['不保存正文的路径：多了 /v1/items'])
        # 没写的保持原样，写空的是去掉
        again, _ = app.derive(spec, bridge, orders())
        self.assertEqual(again, spec)
        gone, _ = app.derive(spec, bridge, orders(unrecorded_body_paths=[]))
        self.assertEqual(app.describe('orders', spec, bridge, gone, bridge), ['不保存正文的路径：少了 /v1/items'])
        new, _ = self.derive(shop(address='shop-api:9000', unrecorded_body_paths=['/api/orders']))
        self.assertEqual(new['backends'][1]['unrecorded_body_paths'], ['/api/orders'])

    def test_wrong_input_names_the_field_and_how_to_write_it(self):
        for over, word in ((dict(adress='x'), "不认识的字段 'adress'"), (dict(audiences=None), '缺字段 audiences'), (dict(key='Shop'), 'key 写错了'),
                           (dict(key='default'), 'nginx'), (dict(address='http://shop-api:80'), '容器名或别名:端口'), (dict(address='10.0.0.1:80'), '容器名或别名'),
                           (dict(audiences=[]), 'audiences 写错了'), (dict(path_prefixes=['/api/']), 'path_prefixes 写错了'), (dict(methods=['get']), 'methods 写错了'),
                           (dict(route_timeout='1m'), '1s 到 300s'), (dict(max_request_body='100m'), '1k 到 999k'), (dict(caller_token='KEEP'), 'PRESERVE'),
                           (dict(forward_request_headers=['authorization']), 'forward_request_headers 写错了'), (dict(response_location='KEEP'), 'PREFIX_PATH'),
                           (dict(unrecorded_body_paths=['/']), 'unrecorded_body_paths 写错了'), (dict(unrecorded_body_paths=['/api/{id}']), 'unrecorded_body_paths 写错了')):
            with self.subTest(over=over), self.assertRaises(app.Refused) as caught:
                app.parse_app(shop(**{"address": "shop-api:80", **over}))
            self.assertIn(word, str(caught.exception))

    def test_an_application_that_is_not_behind_the_bridge_is_left_alone(self):
        spec = json.loads(SPEC)
        spec['backends'][0]['upstream_host'] = 'orders.internal.example.test'
        with self.assertRaisesRegex(app.Refused, '不经桥接'):
            app.derive(spec, json.loads(BRIDGE), orders())

    def test_the_smallest_prefixes_that_cover(self):
        self.assertEqual(app.widen(['/v1'], ['/v2/items/{id}', '/v2/items', '/v1/a']), ['/v1', '/v2/items'])
        self.assertEqual(app.widen(['/v1'], ['/{tenant}/items']), ['/'])
        many = [f'/api/v1/thing{n}' for n in range(20)]
        self.assertEqual(app.widen(['/v1'], many), ['/api/v1', '/v1'])
        self.assertEqual(app.widen([], ['/a/b_{id}']), ['/a'])


class KeepsTheFormat(unittest.TestCase):
    def test_only_the_changed_places_differ(self):
        for text, doc in ((SPEC, shop(address='shop-api:9000', methods=['GET'])), (BRIDGE, shop(address='shop-api:9000'))):
            spec, bridge = app.derive(json.loads(SPEC), json.loads(BRIDGE), doc)
            new = app.splice(text, spec if text is SPEC else bridge)
            self.assertEqual(json.loads(new), spec if text is SPEC else bridge)
            old_lines, new_lines = text.splitlines(), new.splitlines()
            gone = [line for line in old_lines if line not in new_lines]
            # 原来的行只有「后面多了一个逗号」的那一行变了。
            self.assertTrue(all(line + ',' in new_lines for line in gone), gone)
        self.assertEqual(app.splice(SPEC, json.loads(SPEC)), SPEC)

    def test_the_new_entry_is_written_like_the_one_before_it(self):
        spec, bridge = app.derive(json.loads(SPEC), json.loads(BRIDGE), shop(address='shop-api:9000'))
        self.assertIn('''      "fabric": { "path_prefixes": ["/v1"], "methods": ["GET", "POST"] } },
    {
      "key": "shop",''', app.splice(SPEC, spec))
        self.assertIn('''"orders.example.test"},
        {"key": "shop", "server_name": "shop.bridge.idp.test"''', app.splice(BRIDGE, bridge))

    def test_a_changed_list_and_a_new_field(self):
        spec, _ = app.derive(json.loads(SPEC), json.loads(BRIDGE), orders(path_prefixes=['/v1', '/v2'], caller_token='PRESERVE'))
        new = app.splice(SPEC, spec)
        self.assertEqual(new, SPEC.replace('"path_prefixes": ["/v1"]', '"path_prefixes": ["/v1", "/v2"]').replace(
            '"methods": ["GET", "POST"] } }', '"methods": ["GET", "POST"] },\n      "caller_token": "PRESERVE" }'))

    def test_the_usual_two_space_layout(self):
        text = json.dumps(json.loads(SPEC), indent=2) + '\n'
        spec, _ = app.derive(json.loads(SPEC), json.loads(BRIDGE), shop(address='shop-api:9000'))
        self.assertEqual(app.splice(text, spec), json.dumps(spec, indent=2) + '\n')


# ------------------------------------------------------------------------------------------------------------- 整条命令
DOCKER = r'''
import json, sys
from pathlib import Path
world = json.loads(Path(WORLD).read_text())
a = sys.argv[1:]
if a[0] == 'ps':
    print(' '.join(world['pool']))
elif a[:2] == ['network', 'inspect']:
    if a[2] not in world['networks']:
        sys.exit(1)
    print(json.dumps([{'Name': a[2], 'Containers': {c: {} for c in world['networks'][a[2]]}}]))
elif a[0] == 'inspect':
    out = []
    for c in a[1:]:
        if c in world['pool']:
            s = world['pool'][c]
            out.append({'Id': c, 'Config': {'Labels': {'com.docker.compose.service': s[0]}}, 'State': {'StartedAt': s[1], 'Status': s[2]}})
        else:
            net = next(n for n, members in world['networks'].items() if c in members)
            out.append({'Id': c, 'Name': '/' + c, 'NetworkSettings': {'Networks': {net: {'IPAddress': '127.0.0.1', 'Aliases': world['networks'][net][c]}}}})
    print(json.dumps(out))
'''
SYSTEMCTL = r'''
import json, sys
from pathlib import Path
units = json.loads(Path(UNITS).read_text())
verb, unit = sys.argv[1], sys.argv[-1]
with open(UNITS + '.calls', 'a') as f:
    f.write(verb + ' ' + unit + '\n')
if verb == 'is-active':
    print(units.get(unit, 'inactive')); sys.exit(0 if units.get(unit) == 'active' else 3)
units[unit] = 'active' if verb == 'start' else 'inactive'
Path(UNITS).write_text(json.dumps(units))
'''
COMPILER = r'''
import hashlib, json, sys
a = dict(zip(sys.argv[2::2], sys.argv[3::2]))
spec = json.load(open(a['--spec']))
for b in spec['backends']:
    for r in spec['routes']:
        if b.get('fabric') and r['backend'] == b['key'] and not any(r['logical_path'].startswith(p) for p in b['fabric']['path_prefixes']):
            print('{"outcome":"REFUSED"}'); sys.exit(1)
# 编进网关配置的那些字段：fabric 不在里面。
seen = [{k: v for k, v in b.items() if k not in ('fabric', 'max_request_body')} for b in spec['backends']]
open(a['--output-gateway'], 'w').write('config ' + hashlib.sha256(json.dumps([seen, spec['routes']]).encode()).hexdigest() + '\n')
open(a['--output-policy'], 'w').write('{}\n')
print('{"outcome":"COMPILED"}')
'''
# install.sh 的四步：写的是哪些文件、什么时候换容器，与真的一样。
STEPS = r'''
import json, os, shutil, subprocess, sys, time
from pathlib import Path
step = sys.argv[1]
B, W = Path(__file__).resolve().parents[1], Path(os.environ['TEST_WORK'])
root, C = Path(os.environ['APP_ROOT']), Path(os.environ['APP_ROOT']) / 'deploy/compose'
flag = W / f'fail.{step}'
if flag.exists():
    mode = flag.read_text(); flag.unlink()
else:
    mode = ''
def py(*a):
    subprocess.run([sys.executable, '-I', *map(str, a)], check=True, stdout=subprocess.DEVNULL)
if step == 'layout':
    for d in ('bin', 'compose'):
        for f in (B / d).iterdir():
            shutil.copy(f, (root / 'bin' if d == 'bin' else C) / f.name)
    shutil.copy(os.environ['APP_INGRESS_SPEC'], root / 'control/ingress-spec.json')
    shutil.copy(os.environ['APP_BRIDGE_SPEC'], root / 'control/bridge.json')
    py(B / 'install/mkfront.py', root / 'control/ingress-spec.json', C)
    py(B / 'install/mkbridge.py', root / 'control/bridge.json', C, root / 'control/ingress-spec.json')
    names = ','.join(b['server_name'] for b in json.load(open(root / 'control/bridge.json'))['backends'])
    (root / 'pki/backend-bridge.crt').write_text('cert for ' + names + '\n')
    (root / 'bridge-tls/server.crt').write_text('cert for ' + names + '\n')
elif step == 'config':
    subprocess.run([str(root / 'bin/gateway-control'), 'compile', '--spec', str(root / 'control/ingress-spec.json'), '--output-gateway',
                    str(root / 'control/snapshots/pool.yaml'), '--output-policy', str(root / 'control/snapshots/pool.policy.json')], check=True, stdout=subprocess.DEVNULL)
elif step == 'fabric':
    shutil.copy(root / 'control/ingress-spec.json', root / 'fabric/pool-base.json')
    (root / 'fabric/ingress-target.json').write_text(json.dumps([b['key'] for b in json.load(open(root / 'fabric/pool-base.json'))['backends']]))
    (root / 'fabric/units/pool-fabric.service').write_text('unit\n')
elif step == 'start':
    world = json.loads((W / 'world.json').read_text())
    loaded = world.setdefault('loaded', {})
    for cid, (service, _at, _state) in list(world['pool'].items()):
        now = (C / f'{"ingress-front" if service == "front" else service}.nginx.conf')
        if service in ('front', 'backend-bridge') and loaded.get(service) != now.read_text():
            del world['pool'][cid]
            world['pool'][cid + 'x'] = [service, str(time.time()), 'running']
            loaded[service] = now.read_text()
    (W / 'world.json').write_text(json.dumps(world))
    if not (root / 'fabric/state/state.json').exists():
        shutil.copy(root / 'control/snapshots/pool.yaml', root / 'pool/config/config.yaml')
if mode == 'sleep':
    (W / 'reached').write_text(str(os.getpid()))
    time.sleep(60)
elif mode:
    print(f'{step}: injected failure', file=sys.stderr)
    sys.exit(1)
'''


class Metrics(BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def do_GET(self):
        body = b'idp_gateway_pool_reconcile_outcome{outcome="IN_SYNC"} 1\nidp_gateway_pool_condition{condition="whole"} 1\n'
        self.send_response(200)
        self.send_header('content-length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)


class Command(unittest.TestCase):
    """一个假的池：两份输入、按它们装好的文件、在跑的容器和单元。"""

    def setUp(self):
        self.W = Path(tempfile.mkdtemp(prefix='idp-gateway-appcmd-'))
        self.addCleanup(shutil.rmtree, self.W, ignore_errors=True)
        self.server = ThreadingHTTPServer(('127.0.0.1', 0), Metrics)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        self.port = self.server.server_address[1]
        self.bundle, self.root = self.W / 'bundle', self.W / 'root'
        (self.bundle / 'install').mkdir(parents=True)
        for f in INSTALL.glob('*'):
            if f.is_file() and f.name != 'install.sh':
                shutil.copy(f, self.bundle / 'install' / f.name)
        (self.bundle / 'install/steps.py').write_text(STEPS)
        (self.bundle / 'install/install.sh').write_text(f'#!/usr/bin/env bash\nexec {sys.executable} "$(dirname "$0")/steps.py" "$2"\n')
        (self.bundle / 'bin').mkdir()
        (self.bundle / 'compose').mkdir()
        self.tool(self.bundle / 'bin/gateway-control', COMPILER)
        (self.bundle / 'compose/compose.yml').write_text('services: {}\n')
        for d in ('bin', 'deploy/compose', 'control/snapshots', 'pki', 'bridge-tls', 'fabric/state', 'fabric/units', 'pool/config', 'limiter'):
            (self.root / d).mkdir(parents=True)
        (self.W / 'spec.json').write_text(SPEC)
        os.chmod(self.W / 'spec.json', 0o640)
        (self.W / 'bridge.json').write_text(BRIDGE.replace('8000', str(self.port)))
        (self.W / 'limits.json').write_text('{}\n')
        shutil.copy(self.W / 'limits.json', self.root / 'limiter/limits.json')
        (self.W / 'site.env').write_text('# 不打印这一行 SECRET-IN-SITE-ENV\n')
        services = ('netns', 'agentgateway', 'front', 'gateway-limiter', 'backend-bridge')
        self.world = {'pool': {f'c-{s}': [s, '2026-01-01T00:00:00Z', 'running'] for s in services},
                      'networks': {'orders_default': {'orders-api': []}, 'shop_default': {'shop-1': ['shop-api']}}}
        (self.W / 'world.json').write_text(json.dumps(self.world))
        (self.W / 'units.json').write_text(json.dumps({'pool-keep.service': 'active', 'pool-fabric.service': 'active'}))
        (self.W / 'path').mkdir()
        self.tool(self.W / 'path/docker', f'WORLD = {str(self.W / "world.json")!r}' + DOCKER)
        self.tool(self.W / 'path/systemctl', f'UNITS = {str(self.W / "units.json")!r}' + SYSTEMCTL)
        self.tool(self.W / 'path/pgrep', 'raise SystemExit(1)\n')
        # gateway-fabric 的口：连得上就行。
        listener = socket.create_server(('127.0.0.1', 0))
        self.addCleanup(listener.close)
        self.env = dict(os.environ, PATH=f'{self.W / "path"}:{os.environ["PATH"]}', TEST_WORK=str(self.W), APP_ROOT=str(self.root), APP_POOL_NAME='pool',
                        APP_INGRESS_SPEC=str(self.W / 'spec.json'), APP_BRIDGE_SPEC=str(self.W / 'bridge.json'), APP_LIMITS_FILE=str(self.W / 'limits.json'),
                        APP_FABRIC_LISTEN=f'127.0.0.1:{listener.getsockname()[1]}', APP_KEEPER_METRICS=f'127.0.0.1:{self.port}', APP_RECORD_BODIES='1',
                        APP_OTLP_ADDR='', APP_LOG_POOL='')
        for step in ('layout', 'config', 'start', 'fabric'):
            subprocess.run(['bash', str(self.bundle / 'install/install.sh'), 'site', step], env=self.env, check=True)

    def tool(self, path, code):
        path.write_text(f'#!{sys.executable}\n' + code)
        path.chmod(0o755)

    def file(self, doc):
        path = self.W / 'app.json'
        path.write_text(json.dumps(doc).replace('PORT', str(self.port)))
        return str(path)

    def command(self, *args):
        return [sys.executable, '-I', str(self.bundle / 'install/app.py'), str(self.W / 'site.env'), *args]

    def app(self, *args):
        r = subprocess.run(self.command(*args), env=self.env, capture_output=True, text=True, timeout=60)
        return r.returncode, r.stdout + r.stderr

    def publish(self, key, routes=1):
        state = {'generation': 3, 'records': [], 'ingress_taken': {key: {'release_ref': 'fabric-release:x/1', 'routes': [
            {'logical_path': f'/v1/p{n}', 'allowed_methods': ['GET']} for n in range(routes)]}}}
        (self.root / 'fabric/state/state.json').write_text(json.dumps(state))

    def everything(self):
        """退回之后要一字不差的：输入、装到盘上的、证书、在用配置，连同权限。"""
        files = {str(p.relative_to(self.W)): (p.read_bytes(), p.stat().st_mode) for d in ('root/deploy', 'root/control', 'root/pki', 'root/bridge-tls', 'root/fabric', 'root/pool')
                 for p in (self.W / d).rglob('*') if p.is_file()}
        files.update({n: ((self.W / n).read_bytes(), (self.W / n).stat().st_mode) for n in ('spec.json', 'bridge.json')})
        return files

    def units(self):
        return json.loads((self.W / 'units.json').read_text())

    def running(self):
        return json.loads((self.W / 'world.json').read_text())['pool']

    def calls(self):
        path = self.W / 'units.json.calls'
        out = [c for c in (path.read_text().splitlines() if path.exists() else []) if not c.startswith('is-active')]
        path.unlink(missing_ok=True)
        return out

    def test_look_changes_nothing_and_says_what_would_happen(self):
        before = self.everything()
        code, out = self.app('look', self.file(shop()))
        self.assertEqual(code, 0, out)
        for word in ('新应用 shop', '/shop/…', '重建桥、front', '可以 apply', '发布应用', 'shop-api', '连得上，GET / 答 200'):
            self.assertIn(word, out)
        self.assertNotIn('SECRET-IN-SITE-ENV', out)
        self.assertEqual((self.everything(), self.calls()), (before, []))

    def test_look_refuses_hand_written_routes_outside_the_range_and_suggests(self):
        code, out = self.app('look', self.file(orders(path_prefixes=['/v2'], methods=['GET'])))
        self.assertEqual(code, 1, out)
        for word in ('2 条手写路由', 'GET POST /v1/items', '["/v1/items", "/v2"]', 'methods 还要加上 POST'):
            self.assertIn(word, out)

    def test_look_refuses_an_address_that_is_not_there(self):
        for over, word in ((dict(network='none_default'), '不存在'), (dict(address='nobody:80'), '没有叫 nobody 的容器'), (dict(address='shop-api:1'), '连不上')):
            code, out = self.app('look', self.file(shop(**over)))
            self.assertEqual(code, 1, out)
            self.assertIn(word, out)

    def test_look_refuses_when_the_disk_is_not_what_the_inputs_say(self):
        (self.W / 'spec.json').write_text(SPEC.replace('"9s"', '"8s"'))
        code, out = self.app('look', self.file(shop()))
        self.assertEqual(code, 1, out)
        self.assertIn('规格改过还没 layout', out)

    def test_apply_then_the_same_again_then_back(self):
        before = self.everything()
        code, out = self.app('apply', self.file(shop()))
        self.assertEqual(code, 0, out)
        self.assertIn('改好了', out)
        self.assertEqual(self.calls(), ['stop pool-fabric.service', 'stop pool-keep.service', 'start pool-keep.service', 'start pool-fabric.service'])
        self.assertEqual([b['key'] for b in json.loads((self.W / 'spec.json').read_text())['backends']], ['orders', 'shop'])
        self.assertEqual((self.W / 'spec.json').stat().st_mode & 0o777, 0o640)
        backup = next((self.root / 'backup').glob('app-shop-*'))
        self.assertEqual(backup.stat().st_mode & 0o777, 0o700)
        self.assertIn('install.sh layout', (backup / 'app.log').read_text())
        applied = self.everything()
        code, out = self.app('apply', self.file(shop()))
        self.assertEqual((code, self.calls(), self.everything()), (0, [], applied), out)
        self.assertIn('没有变化', out)
        code, out = self.app('check', 'shop')
        self.assertEqual(code, 0, out)
        self.assertIn('还没发布过', out)
        code, out = self.app('back', 'shop')
        self.assertEqual(code, 0, out)
        self.assertEqual(self.everything(), before)
        code, out = self.app('back', 'shop')
        self.assertIn('没有可以退回的', out)

    def test_only_the_range_leaves_the_keeper_and_the_containers(self):
        self.publish('orders')
        running = self.running()
        config = (self.root / 'pool/config/config.yaml').read_bytes()
        code, out = self.app('apply', self.file(orders(address='orders-api:PORT', path_prefixes=['/v1', '/v2'])))
        self.assertEqual(code, 0, out)
        self.assertIn('开放路径：多了 /v2', out)
        self.assertEqual(self.calls(), ['stop pool-fabric.service', 'start pool-fabric.service'])
        self.assertEqual((self.running(), (self.root / 'pool/config/config.yaml').read_bytes()), (running, config))

    def test_each_failing_step_leaves_the_pool_as_it_was(self):
        for step in ('layout', 'config', 'start', 'fabric'):
            with self.subTest(step=step):
                before, services = self.everything(), sorted(v[0] for v in self.running().values())
                self.calls()
                (self.W / f'fail.{step}').write_text('fail')
                code, out = self.app('apply', self.file(shop()))
                self.assertEqual(code, 1, out)
                self.assertIn(f'{step}: injected failure', out)
                self.assertIn('已经退回，和动手之前一样', out)
                self.assertEqual(self.everything(), before)
                self.assertEqual((sorted(v[0] for v in self.running().values()), self.units()),
                                 (services, {'pool-keep.service': 'active', 'pool-fabric.service': 'active'}))

    def test_a_signal_or_a_kill_in_the_middle(self):
        for number in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP, signal.SIGKILL):
            with self.subTest(number=number.name):
                before = self.everything()
                while (self.W / 'reached').exists():
                    (self.W / 'reached').unlink()
                (self.W / 'fail.start').write_text('sleep')
                p = subprocess.Popen(self.command('apply', self.file(shop())), env=self.env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
                end = time.time() + 30
                while not (self.W / 'reached').exists() and time.time() < end:
                    time.sleep(0.05)
                left = int((self.W / 'reached').read_text())
                (self.W / 'reached').unlink()
                p.send_signal(number)
                if number == signal.SIGKILL:
                    p.wait(timeout=60)
                    # 被 kill 时正在做的那一步还活着：它做完之前锁不放开。
                    self.assertIn('还在做', self.app('back', 'shop')[1])
                    os.kill(left, signal.SIGKILL)
                    p.communicate(timeout=60)
                    code, out = self.app('apply', self.file(shop()))
                    self.assertIn('app back shop', out)
                    code, out = self.app('back', 'shop')
                    self.assertEqual(code, 0, out)
                else:
                    out = p.communicate(timeout=60)[0]
                    self.assertEqual(p.returncode, 1, out)
                    self.assertIn('已经退回，和动手之前一样', out)
                self.assertEqual(self.everything(), before)
                self.assertEqual(self.units(), {'pool-keep.service': 'active', 'pool-fabric.service': 'active'})

    def test_back_refuses_what_fabric_has_published_and_later_edits(self):
        self.assertEqual(self.app('apply', self.file(shop()))[0], 0)
        self.publish('shop')
        applied = self.everything()
        code, out = self.app('back', 'shop')
        self.assertEqual((code, self.everything()), (1, applied), out)
        self.assertIn('Fabric 已经发布过 shop', out)
        self.publish('shop', routes=0)      # 撤下之后可以退
        (self.W / 'spec.json').write_text((self.W / 'spec.json').read_text() + '\n')
        code, out = self.app('back', 'shop')
        self.assertEqual(code, 1, out)
        self.assertIn('又改过', out)

    def test_open_publications_and_a_second_command_wait(self):
        (self.root / 'fabric/state/state.json').write_text(json.dumps({'records': [{'state': 'APPLYING'}]}))
        before = self.everything()
        code, out = self.app('apply', self.file(shop()))
        self.assertEqual((code, self.everything(), self.units()['pool-fabric.service']), (1, before, 'active'), out)
        self.assertIn('没有结局的发布', out)
        held = open(self.root / 'backup/.app.lock', 'w')
        self.addCleanup(held.close)
        app.fcntl.flock(held, app.fcntl.LOCK_EX)
        code, out = self.app('apply', self.file(shop()))
        self.assertIn('还在做', out)


class InstallScript(unittest.TestCase):
    def run_it(self, site, *args):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'site.env'
            path.write_text(textwrap.dedent(site))
            return subprocess.run(['bash', str(INSTALL / 'install.sh'), str(path), 'app', *args], capture_output=True, text=True)

    INGRESS = f'''\
        ROOT=/nonexistent
        RUN_USER={getpass.getuser()}
        POOL_NAME=pool
        KIND=ingress
        INGRESS_SPEC=/nonexistent/spec.json
        BRIDGE_SPEC=/nonexistent/bridge.json
        LIMITS_FILE=/nonexistent/limits.json
        LIMITER_ADMIN_PORT=19999
        READBACK_PORT=28443
        '''

    def test_only_an_ingress_pool_attached_to_fabric(self):
        r = self.run_it(f'ROOT=/nonexistent\nRUN_USER={getpass.getuser()}\nPOOL_NAME=pool\nCARRIER=wanbexpress\nREADBACK_PORT=28443\n', 'list')
        self.assertEqual(r.returncode, 2)
        self.assertIn('只给入口池', r.stderr)
        r = self.run_it(self.INGRESS, 'look', 'app.json')
        self.assertEqual(r.returncode, 1, r.stderr)
        self.assertIn('还没接 Fabric', r.stdout)

    def test_the_bundle_and_the_example(self):
        app.parse_app(json.loads((R / 'deploy/install/app.example.json').read_text()))
        self.assertIn('app.example.json', (R / 'deploy/install/make-bundle.sh').read_text())


if __name__ == '__main__':
    unittest.main()
