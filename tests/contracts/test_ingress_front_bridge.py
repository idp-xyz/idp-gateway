"""deploy/install/install/mkfront.py、mkbridge.py、ingresscheck.py：超时与 Location（ADR-0034 决定 1、2）。

OFFLINE。核对：
- 已有的规格（route_timeout 不超过 9 秒，不写 response_location）生成的 front 与桥的配置与 ADR-0035 之后的一个字节不差
  （GOLDEN 里的摘要是这一版脚本在同样输入上生成的文件的 SHA-256，两个 .yml 仍是 10b3c9c 的；不一样，已有池的容器就会在下一次 layout、start 时被重建）；
- 桥对每个后端写一个带 keepalive 的 upstream（ADR-0035）：名字对任何 key 都合法且互不相同，server 写 resolve，闲置 1 秒，proxy_pass 不带 URI；
  front 与桥的连接表是 4096、描述符上限是它的两倍，池里用的两份 front.nginx.conf 同样；
- 超时只在规格里写一处：front 取 max(10 秒, route_timeout + 1 秒)，桥取 max(15 秒, route_timeout + 6 秒)，
  桥从规格取而不是从 bridge.json 取；网关的 route_timeout 永远是最短的；
- ingresscheck.py 拒绝写不对的 route_timeout 与 response_location，并打印 front 等得最久的值；
- 规格的 schema、编译器、mkfront.py 对 route_timeout 和 response_location 取同一批好坏值；
- PREFIX_PATH 的 front 配置里有校验、隐藏应用的 Location、前缀是这个后端自己的 key；没选的后端一行都不多。
"""
import copy
import hashlib
import json
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import yaml
from jsonschema import Draft202012Validator

R = Path(__file__).resolve().parents[2]
INSTALL = R / 'deploy/install/install'
sys.path.insert(0, str(INSTALL))
import mkbridge  # noqa: E402
import mkfront  # noqa: E402

SCHEMA = json.loads((R / 'contracts/gateway/ingress-compile-spec.schema.json').read_text(encoding='utf-8'))
HOST_SPEC = json.loads((R / 'tests/integration/bodies/testdata/host-ingress-spec.json').read_text(encoding='utf-8'))
BACKEND_SCHEMA = SCHEMA['$defs']['backend']['properties']
BRIDGE = 'backend-bridge.idp.test'


def backend(key, timeout, host=BRIDGE, sni=None, size='1m', **extra):
    return {'key': key, 'backend_service_ref': f'service:idp-gateway/{key}', 'hostname': f'{key}.ingress.idp.test', 'audiences': [key],
            'caller_token': 'STRIP', 'upstream_host': host, 'upstream_port': 9443, 'upstream_tls': 'VERIFY_REQUIRED',
            'upstream_sni': sni or f'{key}.bridge.idp.test', 'route_timeout': timeout, 'max_request_body': size, **extra}


def specs():
    """Specs that work today: route_timeout 9s or less, no response_location."""
    host = copy.deepcopy(HOST_SPEC)
    several = copy.deepcopy(HOST_SPEC)
    several['backends'] = [backend('standin', '9s'), backend('shop', '5s', size='16m'), backend('mine', '1s', size='512k'),
                           backend('direct', '7s', host='stand-in.ingress.example', sni='stand-in.ingress.example', size='64m')]
    return {'host': host, 'several': several}


def bridges():
    return {'host': {'listen_port': 9443, 'gateway_name': BRIDGE,
                     'backends': [{'key': 'standin', 'server_name': 'standin.bridge.idp.test', 'upstream': 'standin-app:8000',
                                   'host_header': 'standin.example', 'network': 'standin_default'}]},
            'several': {'listen_port': 9443, 'gateway_name': BRIDGE,
                        'backends': [{'key': 'standin', 'server_name': 'standin.bridge.idp.test', 'upstream': 'standin-app:8000', 'network': 'a_default'},
                                     {'key': 'shop', 'server_name': 'shop.bridge.idp.test', 'upstream': 'shop-api-1:8000',
                                      'host_header': 'shop.example', 'network': 'b_default'},
                                     {'key': 'mine', 'server_name': 'mine.bridge.idp.test', 'upstream': 'mine:8000', 'network': 'b_default'},
                                     {'key': 'spare', 'server_name': 'spare.bridge.idp.test', 'upstream': 'spare:8000', 'network': 'b_default'}]}}


# SHA-256 of what mkfront.py and mkbridge.py wrote for the specs() and bridges() above. The ingress-front.yml files are still those of commit
# 10b3c9c; the backend-bridge.yml files differ from them in stop_grace_period alone (it was 5s, it is the longest wait, here 15s);
# the two nginx.conf files of each are those of ADR-0035 (connection tables of 4096, descriptor limit, the bridge's upstream blocks with
# keep-alive). Before that change they were c4f75a20.../a94196a7... (front) and fd24159c.../ca44f7fa... (bridge) of 10b3c9c.
GOLDEN = {
    'host/ingress-front.nginx.conf':
        '11c41e7ffebb198967c17f7dc19e01eb46d1344b00fa0dbe2e2cbbd220033bdf',
    'host/ingress-front.yml':
        '6b130598a9c1374ebd5b2d8ab74076d7a7bb86c15c71a96ca91d3cb8e41b2bb7',
    'host/backend-bridge.nginx.conf':
        'baa692cb4227cff077b3d67b1045e53d49489745023e4883d9bc511090b19e9e',
    'host/backend-bridge.yml':
        '8331f34ea3f341b5c95bf953e0781f11e1394cada9634fd6e8afa77d4cb9d084',
    'several/ingress-front.nginx.conf':
        '77ad994eb9b53763f4cc126c93e57f4cbed312436ca96d68f9e41541cb041e71',
    'several/ingress-front.yml':
        '6b130598a9c1374ebd5b2d8ab74076d7a7bb86c15c71a96ca91d3cb8e41b2bb7',
    'several/backend-bridge.nginx.conf':
        '362d25f949da7b335949f179cdf485988455361ed3b6768df5e0642b61a83184',
    'several/backend-bridge.yml':
        'bc348cb48fe08aa87e298bf90260582c30569ccf8c507345fb57e51111b31d28',
}


def write(path: Path, doc) -> Path:
    path.write_text(json.dumps(doc), encoding='utf-8')
    return path


def generate(spec, bridge, directory: Path, with_spec_for_bridge=True) -> dict:
    """What install.sh does: mkfront.py then mkbridge.py (given the spec). Returns file name -> text."""
    spec_path = write(directory / 'spec.json', spec)
    bridge_path = write(directory / 'bridge.json', bridge)
    out = directory / 'out'
    out.mkdir()
    front = subprocess.run([sys.executable, str(INSTALL / 'mkfront.py'), str(spec_path), str(out)], capture_output=True, text=True)
    assert front.returncode == 0, front.stderr
    argv = [sys.executable, str(INSTALL / 'mkbridge.py'), str(bridge_path), str(out)] + ([str(spec_path)] if with_spec_for_bridge else [])
    done = subprocess.run(argv, capture_output=True, text=True)
    assert done.returncode == 0, done.stderr
    return {path.name: path.read_text(encoding='utf-8') for path in out.iterdir()}


def digest(text: str) -> str:
    return hashlib.sha256(text.encode('utf-8')).hexdigest()


def timeouts_in(text: str) -> list:
    return re.findall(r'proxy_read_timeout (\d+)s;', text)


class ByteIdentity(unittest.TestCase):
    def test_existing_specs_generate_the_same_files_as_before(self):
        for name, spec in specs().items():
            with tempfile.TemporaryDirectory() as tmp:
                files = generate(spec, bridges()[name], Path(tmp))
            for file, text in files.items():
                with self.subTest(spec=name, file=file):
                    self.assertEqual(digest(text), GOLDEN[f'{name}/{file}'])

    def test_the_bridge_without_a_spec_writes_what_it_always_wrote(self):
        for name in specs():
            with tempfile.TemporaryDirectory() as tmp:
                files = generate(specs()[name], bridges()[name], Path(tmp), with_spec_for_bridge=False)
            with self.subTest(spec=name):
                self.assertEqual(digest(files['backend-bridge.nginx.conf']), GOLDEN[f'{name}/backend-bridge.nginx.conf'])


class BridgeKeepalive(unittest.TestCase):
    """ADR-0035 decision 1 and 2."""

    def bridge(self, backends):
        doc = {'listen_port': 9443, 'gateway_name': BRIDGE, 'backends': backends}
        with tempfile.TemporaryDirectory() as tmp:
            path = write(Path(tmp) / 'b.json', doc)
            done = subprocess.run([sys.executable, str(INSTALL / 'mkbridge.py'), str(path), tmp], capture_output=True, text=True)
            self.assertEqual(done.returncode, 0, done.stderr)
            return (Path(tmp) / 'backend-bridge.nginx.conf').read_text(encoding='utf-8')

    def test_one_upstream_per_backend_whatever_the_key(self):
        keys = ['ab', 'my-shop', 'a--b', 'shop-2', 'z' * 32, 'a0']
        text = self.bridge([{'key': key, 'server_name': f'{key}.bridge.idp.test', 'upstream': f'{key[:20]}-app:8000', 'network': 'n_default'} for key in keys])
        for key in keys:
            with self.subTest(key=key):
                self.assertEqual(text.count(f'upstream bridge_{key} {{'), 1)
                self.assertIn(f'zone bridge_{key} 64k;', text)
                self.assertIn(f'proxy_pass http://bridge_{key};', text)
        names = re.findall(r'upstream (\S+) \{', text)
        self.assertEqual(sorted(names), sorted(f'bridge_{key}' for key in keys))
        zones = re.findall(r'zone (\S+) 64k;', text)
        self.assertEqual(len(set(zones)), len(keys))

    def test_each_upstream_resolves_while_running_and_keeps_connections_one_second(self):
        text = self.bridge([{'key': 'shop', 'server_name': 'shop.bridge.idp.test', 'upstream': 'shop-api-1:8000', 'network': 'n_default'}])
        block = text.split('upstream bridge_shop {')[1].split('}')[0]
        self.assertIn('server shop-api-1:8000 resolve max_fails=0;', block)
        self.assertIn('keepalive 64;', block)
        self.assertIn('keepalive_timeout 1s;', block)
        self.assertIn('resolver 127.0.0.11 valid=5s;', text)
        # no variable in proxy_pass (that would resolve per request and keep nothing), no URI part, never a replay
        self.assertNotIn('$bridge_upstream', text)
        self.assertNotIn('proxy_pass $', text)
        self.assertIn('proxy_next_upstream off;', text)
        self.assertIn('proxy_set_header Connection "";', text)
        self.assertIn('proxy_http_version 1.1;', text)

    def test_connection_tables_and_descriptor_limits(self):
        text = self.bridge([{'key': 'shop', 'server_name': 'shop.bridge.idp.test', 'upstream': 'shop-api-1:8000', 'network': 'n_default'}])
        self.assertIn('events { worker_connections 4096; }', text)
        self.assertIn('worker_rlimit_nofile 8192;', text)
        self.assertIn('worker_processes 1;', text)
        with tempfile.TemporaryDirectory() as tmp:
            files = generate(specs()['host'], bridges()['host'], Path(tmp))
        front = files['ingress-front.nginx.conf']
        self.assertIn('worker_connections 4096;', front)
        self.assertIn('worker_rlimit_nofile 8192;', front)
        self.assertIn('worker_processes 1;', front)
        # the two copies the egress pools use say the same, as their own comments claim
        pools = [(R / 'deploy/compose/front.nginx.conf').read_text(encoding='utf-8'), (R / 'tests/acceptance/blackbox/front.nginx.conf').read_text(encoding='utf-8')]
        for conf in pools:
            self.assertIn('worker_connections 4096;', conf)
            self.assertIn('worker_rlimit_nofile 8192;', conf)
            self.assertIn('worker_processes 1;', conf)


class Timeouts(unittest.TestCase):
    def test_front_and_bridge_wait_longer_than_the_gateway(self):
        for seconds in (1, 5, 9, 10, 11, 15, 30, 100, 300):
            with self.subTest(route_timeout=seconds):
                spec = copy.deepcopy(HOST_SPEC)
                spec['backends'][0]['route_timeout'] = f'{seconds}s'
                with tempfile.TemporaryDirectory() as tmp:
                    files = generate(spec, bridges()['host'], Path(tmp))
                front = files['ingress-front.nginx.conf']
                bridge = files['backend-bridge.nginx.conf']
                want_front = max(10, seconds + 1)
                want_bridge = max(15, seconds + 6)
                # server level: 10 s; a backend that needs more overrides it in its own location
                location = front.split('location = /_ig/standin {')[1].split('}')[0]
                self.assertEqual(timeouts_in(location), [str(want_front)] if want_front > 10 else [])
                self.assertEqual(re.findall(r'proxy_send_timeout (\d+)s;', location), [str(want_front)] if want_front > 10 else [])
                self.assertEqual(timeouts_in(bridge.split('# standin')[1]), [str(want_bridge)])
                self.assertGreater(want_front, seconds)
                self.assertGreater(want_bridge, seconds)

    def test_each_backend_has_its_own_wait_and_the_bridge_follows_the_spec(self):
        spec = specs()['several']
        spec['backends'][1]['route_timeout'] = '30s'   # shop, behind the bridge
        spec['backends'][3]['route_timeout'] = '120s'  # direct: no bridge
        with tempfile.TemporaryDirectory() as tmp:
            files = generate(spec, bridges()['several'], Path(tmp))
        front, bridge = files['ingress-front.nginx.conf'], files['backend-bridge.nginx.conf']
        block = lambda text, name: text.split(f'location = /_ig/{name} {{')[1].split('\n        }')[0]
        self.assertEqual(timeouts_in(block(front, 'shop')), ['31'])
        self.assertEqual(timeouts_in(block(front, 'direct')), ['121'])
        self.assertEqual(timeouts_in(block(front, 'standin')), [])
        self.assertEqual(timeouts_in(block(front, 'mine')), [])
        servers = {name: timeouts_in(bridge.split(f'# {name}\n')[1].split('\n  }\n')[0]) for name in ('standin', 'shop', 'mine')}
        self.assertEqual(servers, {'standin': ['15'], 'shop': ['36'], 'mine': ['15']})
        # the bridge server that no spec backend points at keeps the old value
        self.assertEqual(bridge.count('proxy_read_timeout 15s;'), 3)   # standin, mine and spare

    def test_two_spec_backends_behind_one_bridge_server_use_the_longer(self):
        spec = specs()['host']
        spec['backends'].append(backend('twin', '40s', sni='standin.bridge.idp.test'))
        spec['backends'][1]['hostname'] = 'twin.ingress.idp.test'
        with tempfile.TemporaryDirectory() as tmp:
            files = generate(spec, bridges()['host'], Path(tmp))
        self.assertEqual(timeouts_in(files['backend-bridge.nginx.conf']), ['46'])

    def test_refused_values(self):
        for bad in ('0s', '301s', '1000s', '10', '5m', '1.5s', '', None, 9):
            spec = copy.deepcopy(HOST_SPEC)
            spec['backends'][0]['route_timeout'] = bad
            with self.subTest(route_timeout=bad), tempfile.TemporaryDirectory() as tmp:
                path = write(Path(tmp) / 's.json', spec)
                done = subprocess.run([sys.executable, str(INSTALL / 'mkfront.py'), str(path), tmp], capture_output=True, text=True)
                self.assertEqual(done.returncode, 1)
                self.assertIn('route_timeout', done.stderr)
                bridge = write(Path(tmp) / 'b.json', bridges()['host'])
                done = subprocess.run([sys.executable, str(INSTALL / 'mkbridge.py'), str(bridge), tmp, str(path)], capture_output=True, text=True)
                self.assertEqual(done.returncode, 1)
        spec = copy.deepcopy(HOST_SPEC)
        del spec['backends'][0]['route_timeout']
        with tempfile.TemporaryDirectory() as tmp:
            done = subprocess.run([sys.executable, str(INSTALL / 'mkfront.py'), str(write(Path(tmp) / 's.json', spec)), tmp], capture_output=True, text=True)
            self.assertEqual(done.returncode, 1)

    def test_schema_compiler_and_generators_agree_on_the_values(self):
        validator = Draft202012Validator(BACKEND_SCHEMA['route_timeout'])
        good = ['1s', '9s', '10s', '99s', '100s', '299s', '300s']
        bad = ['0s', '01s', '301s', '999s', '1000s', '5', '5m', '1.5s', '', ' 5s']
        for value in good:
            self.assertTrue(validator.is_valid(value), value)
            self.assertTrue(mkfront.TIMEOUT.match(value), value)
            self.assertTrue(mkbridge.ROUTE_TIMEOUT.match(value), value)
        for value in bad:
            self.assertFalse(validator.is_valid(value), value)
            self.assertFalse(mkfront.TIMEOUT.match(value), value)
            self.assertFalse(mkbridge.ROUTE_TIMEOUT.match(value), value)
        # the compiler's own copy (internal/routecompile/domain/ingress.go ingressRouteTimeoutMax)
        source = (R / 'internal/routecompile/domain/ingress.go').read_text(encoding='utf-8')
        self.assertIn('const ingressRouteTimeoutMax = 300 * time.Second', source)


class BridgeStopGrace(unittest.TestCase):
    """docker stop of the bridge: nginx finishes the requests in flight, so it gets as long as the longest of its waits."""

    def grace(self, timeouts, with_spec=True):
        spec = specs()['several']
        for entry, seconds in zip(spec['backends'], timeouts):
            entry['route_timeout'] = f'{seconds}s'
        with tempfile.TemporaryDirectory() as tmp:
            files = generate(spec, bridges()['several'], Path(tmp), with_spec_for_bridge=with_spec)
        return re.findall(r'stop_grace_period: (\S+)', files['backend-bridge.yml'])

    def test_fifteen_seconds_up_to_a_route_timeout_of_9(self):
        self.assertEqual(self.grace((9, 5, 1, 7)), ['15s'])
        self.assertEqual(self.grace((100, 100, 100, 100), with_spec=False), ['15s'])

    def test_the_longest_wait_of_the_backends_behind_the_bridge(self):
        self.assertEqual(self.grace((10, 5, 1, 7)), ['16s'])
        self.assertEqual(self.grace((9, 30, 16, 7)), ['36s'])
        # the fourth backend of this spec does not go through the bridge
        self.assertEqual(self.grace((9, 5, 1, 120)), ['15s'])

    def test_capped_at_what_front_and_the_gateway_get(self):
        self.assertEqual(self.grace((54, 5, 1, 7)), ['60s'])
        self.assertEqual(self.grace((55, 5, 1, 7)), ['60s'])
        self.assertEqual(self.grace((9, 300, 1, 7)), ['60s'])
        compose = (R / 'deploy/compose/compose.yml').read_text(encoding='utf-8')
        self.assertEqual(re.findall(r'^    stop_grace_period: (\d\d)s', compose, re.M), [str(mkbridge.STOP_GRACE_CAP)] * 2)


class GatewayDrain(unittest.TestCase):
    """How long a gateway that stops waits for the requests in flight: longer than any of them may last, and shorter than docker's
    limit for the container by more than the 5 s it may first spend on closing its log exporter."""

    def drain(self, timeouts):
        spec = specs()['several']
        for entry, seconds in zip(spec['backends'], timeouts):
            entry['route_timeout'] = f'{seconds}s'
        with tempfile.TemporaryDirectory() as tmp:
            done = subprocess.run([sys.executable, str(INSTALL / 'ingresscheck.py'), '--drain', str(write(Path(tmp) / 's.json', spec))],
                                  capture_output=True, text=True, check=True)
        return done.stdout

    def test_the_default_of_the_compose_file(self):
        import ingresscheck
        gateway = yaml.safe_load((R / 'deploy/compose/compose.yml').read_text(encoding='utf-8'))['services']['agentgateway']
        self.assertEqual(gateway['environment'], {'CONNECTION_TERMINATION_DEADLINE': '${GATEWAY_DRAIN:-%ds}' % ingresscheck.DRAIN_DEFAULT})
        self.assertGreaterEqual(int(gateway['stop_grace_period'].rstrip('s')), ingresscheck.DRAIN_CAP + 10)
        front = (R / 'deploy/compose/front.nginx.conf').read_text(encoding='utf-8')
        self.assertEqual(re.findall(r'proxy_read_timeout (\d+)s;', front), ['10'])     # an egress pool: front gives up at 10 s
        self.assertGreater(ingresscheck.DRAIN_DEFAULT, 10)

    def test_nothing_to_write_while_the_default_is_enough(self):
        self.assertEqual(self.drain((9, 5, 1, 7)), '')

    def test_the_longest_route_timeout_and_a_margin(self):
        self.assertEqual(self.drain((10, 5, 1, 7)), '16s\n')
        # the fourth backend of this spec does not go through the bridge: its requests are in flight in the gateway all the same
        self.assertEqual(self.drain((9, 5, 1, 30)), '36s\n')
        self.assertEqual(self.drain((44, 5, 1, 7)), '50s\n')
        self.assertEqual(self.drain((9, 300, 1, 7)), '50s\n')

    def test_install_writes_it_into_the_env_file_only_when_there_is_one(self):
        source = (INSTALL / 'install.sh').read_text(encoding='utf-8')
        self.assertIn('ingresscheck.py" --drain "$ROOT/control/ingress-spec.json"', source)
        self.assertIn("""[ -z "$DRAIN" ] || printf 'GATEWAY_DRAIN=%s\\n' "$DRAIN\"""", source)


class IngressCheck(unittest.TestCase):
    def run_check(self, spec, bridge):
        with tempfile.TemporaryDirectory() as tmp:
            spec_path = write(Path(tmp) / 's.json', spec)
            bridge_path = write(Path(tmp) / 'b.json', bridge)
            done = subprocess.run([sys.executable, str(INSTALL / 'ingresscheck.py'), str(spec_path), str(bridge_path)], capture_output=True, text=True)
        return done

    def valid(self):
        spec = copy.deepcopy(HOST_SPEC)
        return spec, bridges()['host']

    def test_prints_the_longest_front_wait(self):
        spec, bridge = self.valid()
        done = self.run_check(spec, bridge)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn('front 等得最久的是 10s（后端 standin', done.stdout)
        self.assertIn('proxy_read_timeout', done.stdout)
        spec['backends'][0]['route_timeout'] = '30s'
        done = self.run_check(spec, bridge)
        self.assertIn('front 等得最久的是 31s（后端 standin', done.stdout)
        self.assertIn('client_max_body_size', done.stdout)

    def test_refuses_what_cannot_hold(self):
        for field, value, word in (('route_timeout', '301s', 'route_timeout'), ('route_timeout', None, 'route_timeout'),
                                   ('response_location', 'KEEP', 'response_location'), ('response_location', 'prefix_path', 'response_location')):
            spec, bridge = self.valid()
            if value is None:
                del spec['backends'][0][field]
            else:
                spec['backends'][0][field] = value
            with self.subTest(field=field, value=value):
                done = self.run_check(spec, bridge)
                self.assertEqual(done.returncode, 2)
                self.assertIn(word, done.stderr)
        spec, bridge = self.valid()
        spec['backends'][0]['response_location'] = 'PREFIX_PATH'
        self.assertEqual(self.run_check(spec, bridge).returncode, 0)


class LocationFront(unittest.TestCase):
    def conf(self, **extra):
        spec = specs()['several']
        for item in spec['backends']:
            item.update(extra.get(item['key'], {}))
        with tempfile.TemporaryDirectory() as tmp:
            return generate(spec, bridges()['several'], Path(tmp))['ingress-front.nginx.conf']

    def test_no_backend_opts_in_nothing_is_written(self):
        text = self.conf()
        for word in ('Location', 'ig_location', 'proxy_hide_header', 'proxy_buffer_size', 'proxy_redirect'):
            self.assertNotIn(word, text)

    def test_only_the_backend_that_opted_in_gets_the_rule(self):
        text = self.conf(shop={'response_location': 'PREFIX_PATH'})
        block = lambda name: text.split(f'location = /_ig/{name} {{')[1].split('\n        }')[0]
        for name in ('standin', 'mine', 'direct'):
            self.assertNotIn('Location', block(name))
        shop = block('shop')
        for line in ('proxy_hide_header Location;', 'add_header Location $ig_location always;', 'proxy_redirect off;',
                     f'proxy_buffer_size {mkfront.LOCATION_BUFFER};', f'proxy_busy_buffers_size {mkfront.LOCATION_BUFFER};'):
            self.assertIn(line, shop)
        self.assertEqual(text.count('map $upstream_http_location $ig_location {'), 1)
        # the prefix is the key of the request line, which is also what chose the location
        self.assertIn('"/$ig_key$upstream_http_location"', text)

    def test_the_regex_in_the_file_is_the_one_in_the_script(self):
        text = self.conf(shop={'response_location': 'PREFIX_PATH'})
        self.assertIn(f'"~{mkfront.LOCATION_REGEX}"', text)
        # what it accepts and what it drops, in Python's flavour of the same regex
        rx = re.compile(mkfront.LOCATION_REGEX.replace(r'\x5c', r'\\'))
        for ok in ('/', '/a', '/a/b?x=1&y=%20#frag', '/a%5Cb', '/a,b', '/' + 'a' * 4095):
            self.assertTrue(rx.match(ok), ok)
        for dropped in ('', 'x/y', '//evil.example/x', '/\\evil.example', 'http://evil.example/x', 'https://x', '/a b', '/a\tb', '/a\r\nSet-Cookie: x=1',
                        '/caf\u00e9', '/a\x00b', '/' + 'a' * 4096, '\\\\evil', 'javascript:alert(1)', '/a\\b'):
            self.assertFalse(rx.match(dropped), repr(dropped))

    def test_response_location_values(self):
        validator = Draft202012Validator(BACKEND_SCHEMA['response_location'])
        for value in ('STRIP', 'PREFIX_PATH'):
            self.assertTrue(validator.is_valid(value))
        for value in ('KEEP', 'prefix_path', '', 'PASS', None):
            self.assertFalse(validator.is_valid(value), value)
        spec = copy.deepcopy(HOST_SPEC)
        spec['backends'][0]['response_location'] = 'KEEP'
        with tempfile.TemporaryDirectory() as tmp:
            done = subprocess.run([sys.executable, str(INSTALL / 'mkfront.py'), str(write(Path(tmp) / 's.json', spec)), tmp], capture_output=True, text=True)
            self.assertEqual(done.returncode, 1)
            self.assertIn('response_location', done.stderr)



class CallerErrors(unittest.TestCase):
    """pool.caller_errors: "JSON" (ADR-0038). What the script does with real answers is tests/integration/ingress IN-68 to IN-70."""

    def generated(self, value='JSON', **extra):
        spec = specs()['several']
        if value is not None:
            spec['pool']['caller_errors'] = value
        for item in spec['backends']:
            item.update(extra.get(item['key'], {}))
        with tempfile.TemporaryDirectory() as tmp:
            return generate(spec, bridges()['several'], Path(tmp))

    def test_left_out_nothing_is_written(self):
        files = self.generated(None)
        self.assertNotIn('ingress-errors.js', files)
        for name in ('ingress-front.nginx.conf', 'ingress-front.yml'):
            self.assertEqual(digest(files[name]), GOLDEN[f'several/{name}'])

    def test_the_script_is_the_one_in_the_repository_and_is_mounted(self):
        files = self.generated()
        self.assertEqual(files['ingress-errors.js'], (INSTALL / 'ingress-errors.js').read_text(encoding='utf-8'))
        self.assertIn('- "./ingress-errors.js:/etc/front/errors.js:ro"', files['ingress-front.yml'])
        self.assertIn('js_path /etc/front/;', files['ingress-front.nginx.conf'])
        self.assertIn('js_import errors from errors.js;', files['ingress-front.nginx.conf'])

    def test_turning_it_off_removes_the_script(self):
        with tempfile.TemporaryDirectory() as tmp:
            spec = specs()['several']
            for value, there in (('JSON', True), (None, False)):
                spec['pool'].pop('caller_errors', None)
                if value:
                    spec['pool']['caller_errors'] = value
                done = subprocess.run([sys.executable, str(INSTALL / 'mkfront.py'), str(write(Path(tmp) / 's.json', spec)), tmp], capture_output=True, text=True)
                self.assertEqual(done.returncode, 0, done.stderr)
                self.assertEqual((Path(tmp) / 'ingress-errors.js').exists(), there)

    def test_every_forwarding_location_filters_and_returns_the_id(self):
        text = self.generated(shop={'response_location': 'PREFIX_PATH'})['ingress-front.nginx.conf']
        blocks = re.findall(r'location = /_ig/(\S+) \{(.*?)\n        \}', text, re.S)
        self.assertEqual([name for name, _ in blocks], ['standin', 'shop', 'mine', 'direct'])
        for name, block in blocks:
            self.assertIn('js_header_filter errors.header;', block)
            self.assertIn('js_body_filter errors.body buffer_type=buffer;', block)
            # a location with an add_header of its own does not inherit the server's: it has to repeat the id
            self.assertEqual('add_header X-Request-Id $request_id always;' in block, 'add_header Location' in block, name)
        for line in ('proxy_set_header X-Request-Id $request_id;', 'proxy_hide_header X-Request-Id;', 'proxy_hide_header X-Idp-Answered-By;',
                     'add_header X-Request-Id $request_id always;'):
            self.assertIn('\n        ' + line, text)
        self.assertNotIn('proxy_intercept_errors', text)   # it would throw away the application's own error bodies

    def test_own_errors_have_a_handler_in_the_script(self):
        text = self.generated()['ingress-front.nginx.conf']
        script = (INSTALL / 'ingress-errors.js').read_text(encoding='utf-8')
        exported = re.search(r'export default \{([^}]*)\}', script).group(1)
        for code in mkfront.OWN_ERRORS:
            # not a named location: a request whose URI nginx cannot read has none, and would be answered 500
            self.assertIn(f'error_page {code} /_ig_error/{code};', text)
            self.assertIn(f'location = /_ig_error/{code} {{ internal; client_max_body_size 0; js_content errors.e{code}; }}', text)
            self.assertRegex(exported, rf'\be{code}\b')

    def test_the_limiter_reasons_are_the_ones_the_limiter_has(self):
        service = (R / 'internal/ingresslimit/application/service.go').read_text(encoding='utf-8')
        reasons = set(re.findall(r'\tReason\w+ += "([A-Z_]+)"', service)) - {'WITHIN_LIMITS'}
        script = (INSTALL / 'ingress-errors.js').read_text(encoding='utf-8')
        table = re.search(r'const REASONS = \{(.*?)\};', script, re.S).group(1)
        self.assertEqual(set(re.findall(r'^  ([A-Z_]+):', table, re.M)), reasons)

    def test_every_code_has_a_message_and_is_documented(self):
        script = (INSTALL / 'ingress-errors.js').read_text(encoding='utf-8')
        codes = set(re.findall(r"^  ([a-z_]+): '", re.search(r'const CODES = \{(.*?)\};', script, re.S).group(1), re.M))
        used = set(re.findall(r"return '([a-z_]+)'|\? '([a-z_]+)' : '([a-z_]+)'|own\(\d+, '([a-z_]+)'\)|: '([a-z_]+)',\n|: '([a-z_]+)';", script))
        self.assertLessEqual({name for group in used for name in group if name}, codes)
        adr = (R / 'docs/adr/ADR-0038.md').read_text(encoding='utf-8')
        for code in codes:
            self.assertIn(f'`{code}`', adr)

    def test_the_bridge_marks_its_own_errors_and_only_then(self):
        text = self.generated()['backend-bridge.nginx.conf']
        servers = len(bridges()['several']['backends'])
        self.assertEqual(text.count('proxy_hide_header X-Idp-Bridge-Error;'), servers)   # the application cannot send the mark
        for code in (502, 504):
            self.assertEqual(text.count(f'add_header X-Idp-Bridge-Error {code} always;'), servers)
        self.assertNotIn('proxy_intercept_errors', text)
        self.assertEqual(digest(self.generated(None)['backend-bridge.nginx.conf']), GOLDEN['several/backend-bridge.nginx.conf'])

    def test_values(self):
        schema = Draft202012Validator(SCHEMA['$defs']['pool']['properties']['caller_errors'])
        self.assertTrue(schema.is_valid('JSON'))
        for value in ('json', 'TEXT', '', True, None):
            self.assertFalse(schema.is_valid(value), value)
        spec = copy.deepcopy(HOST_SPEC)
        spec['pool']['caller_errors'] = 'json'
        with tempfile.TemporaryDirectory() as tmp:
            done = subprocess.run([sys.executable, str(INSTALL / 'mkfront.py'), str(write(Path(tmp) / 's.json', spec)), tmp], capture_output=True, text=True)
            self.assertEqual(done.returncode, 1)
            self.assertIn('caller_errors', done.stderr)


if __name__ == '__main__':
    unittest.main()
