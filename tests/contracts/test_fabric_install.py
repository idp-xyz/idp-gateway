"""deploy/install 里接 gateway-fabric 的那几件：gateway-authz 的两个叠加文件和 mkfabric.py。

OFFLINE。叠加文件对 command 是整段重写（compose 整段替换列表），所以这里锁住：改的只有 --policy，多的只有 --publisher-identity，
顺丰那份另带 provider-signer.yml 的两个参数，别的一个字不差；挂的是只放 policy.json 的目录，不是 authz/。
mkfabric.py 的拒绝与核对用小的内联数据做；编译器真的编出来的东西与手写快照的核对在本机演练里做（README），不在这里。
"""
import importlib.util, json, re, subprocess, sys, tempfile, unittest
from pathlib import Path
import yaml

R = Path(__file__).resolve().parents[2]
text = lambda path: (R / path).read_text(encoding='utf-8')
spec_ = importlib.util.spec_from_file_location('mkfabric', R / 'deploy/install/install/mkfabric.py')
mkfabric = importlib.util.module_from_spec(spec_)
spec_.loader.exec_module(mkfabric)


def authz(path):
    return yaml.safe_load(text(path))['services']['gateway-authz']


class Overlays(unittest.TestCase):
    BASE = authz('deploy/compose/gateway-authz.yml')
    SIGNER = authz('deploy/compose/provider-signer.yml')
    WANB = authz('deploy/install/compose/gateway-authz-fabric.yml')
    SF = authz('deploy/install/compose/gateway-authz-fabric-sfintl.yml')
    IDENT = '--publisher-identity=${GATEWAY_AUTHZ_PUBLISHER_IDENTITY:?see site.env.example FABRIC_LISTEN}'

    @staticmethod
    def moved(command):
        return [c.replace('--policy=/authz/policy.json', '--policy=/authz/policy/policy.json') for c in command]

    def test_the_command_is_the_chain_so_far_with_one_changed_and_one_added(self):
        self.assertEqual(self.WANB['command'], self.moved(self.BASE['command']) + [self.IDENT])
        self.assertEqual(self.SF['command'], self.moved(self.SIGNER['command']) + [self.IDENT])
        for cmd in (self.WANB['command'], self.SF['command']):
            self.assertEqual(cmd.count('--policy=/authz/policy/policy.json'), 1)
            self.assertNotIn('--policy=/authz/policy.json', cmd)
        self.assertNotIn('--sf-openapi-apps=/authz/credentials/sfintl.apps.json', self.WANB['command'])
        self.assertIn('--sf-openapi-apps=/authz/credentials/sfintl.apps.json', self.SF['command'])

    def test_only_command_ports_and_volumes_and_only_the_policy_directory(self):
        for over in (self.WANB, self.SF):
            self.assertEqual(set(over), {'command', 'ports', 'volumes'})
            self.assertEqual(over['ports'], ['127.0.0.1:${GATEWAY_AUTHZ_LOOPBACK_PORT:?see site.env.example FABRIC_AUTHZ_PORT}:9443'])
            self.assertEqual(over['volumes'], ['${GATEWAY_AUTHZ_POLICY_DIR:?see site.env.example FABRIC_LISTEN}:/authz/policy:ro'])
        # 目录挂在 /authz/policy，与原来单文件的挂载点 /authz/policy.json 不同：compose 按挂载点合并，两个并存。
        self.assertIn('${GATEWAY_AUTHZ_POLICY:?see gateway-authz.env.example}:/authz/policy.json:ro', self.BASE['volumes'])

    def test_the_variables_are_the_ones_install_sh_writes(self):
        env = text('deploy/install/install/install.sh')
        for name in ('GATEWAY_AUTHZ_POLICY_DIR', 'GATEWAY_AUTHZ_LOOPBACK_PORT', 'GATEWAY_AUTHZ_PUBLISHER_IDENTITY'):
            self.assertIn(f'${{FABRIC:+{name}=', env)
        self.assertIn('GATEWAY_AUTHZ_PUBLISHER_IDENTITY=spiffe://idp.test/gateway-control/publisher', env)
        self.assertIn('leaf publisher        spiffe://idp.test/gateway-control/publisher', text('deploy/install/install/mkpki.sh'))

    def test_the_bundle_carries_them(self):
        bundle = text('deploy/install/make-bundle.sh')
        for name in ('gateway-authz-fabric.yml', 'gateway-authz-fabric-sfintl.yml', 'gateway-fabric', 'compile-spec.json', 'agentgateway.lock.json'):
            self.assertIn(name, bundle)

    def test_the_sfintl_variant_is_picked_by_carrier_and_comes_last(self):
        sh = text('deploy/install/install/install.sh')
        self.assertIn('FILES="$FILES gateway-authz-fabric${SF:+-sfintl}.yml"', sh)


def policy(**over):
    row = lambda rid: {'route_id': rid, 'operation_id': rid, 'allowed_tenants': ['T-1'], 'accounts_by_tenant': {'T-1': ['acct-1']},
                       'allowed_service_ids': ['C-1', 'C-2']}
    doc = {'version': 'wanb-2026', 'notes': 'one tenant', 'default_decision': 'DENY', 'registered_operations': [row('r1'), row('r2')]}
    doc.update(over)
    return doc


SPEC = {'pool': {'name': 'egress-test', 'environment': 'TEST', 'caller_hostname': 'egress-api.idp.test', 'jwt_issuer': 'http://127.0.0.1:1'},
        'provider': {'provider_id': 'wanbexpress', 'policy_version': 'x-example', 'credential_binding_ref': 'gatekeeper:wanbexpress-test'},
        'access': {'allowed_tenants': ['TENANT-ID-BLUE']}, 'routes': [{'route_id': 'r1', 'approval_ref': 'APPROVAL-SANDBOX-001'}]}


class PoolBase(unittest.TestCase):
    def build(self, pol=None, issuer='https://issuer.example', host='gateway.example.com'):
        return mkfabric.build_pool_base(SPEC, pol or policy(), issuer, host)

    def test_takes_the_host_values_and_the_access_of_the_policy(self):
        base = self.build()
        self.assertEqual(base['pool']['jwt_issuer'], 'https://issuer.example')
        self.assertEqual(base['pool']['caller_hostname'], 'gateway.example.com')
        self.assertEqual(base['access'], {'allowed_tenants': ['T-1'], 'accounts_by_tenant': {'T-1': ['acct-1']},
                                           'allowed_service_ids': ['C-1', 'C-2'], 'policy_notes': 'one tenant'})
        self.assertEqual(base['provider']['policy_version'], 'wanb-2026')
        self.assertEqual(SPEC['pool']['jwt_issuer'], 'http://127.0.0.1:1', 'the sample is not changed in place')

    def test_refuses_what_is_missing_or_not_the_tenants(self):
        bad = [dict(issuer=''), dict(issuer='ftp://x'), dict(issuer='https://a b'), dict(host=''), dict(host='localhost'), dict(host='A.example.com')]
        for kw in bad:
            with self.assertRaises(mkfabric.Refused, msg=str(kw)):
                self.build(**kw)
        for pol in (policy(version=''), policy(notes=''), policy(registered_operations=[])):
            with self.assertRaises(mkfabric.Refused):
                self.build(pol)
        placeholder = policy()
        for row in placeholder['registered_operations']:
            row['allowed_tenants'] = ['TENANT-ID-BLUE']; row['accounts_by_tenant'] = {'TENANT-ID-BLUE': ['acct-1']}
        with self.assertRaises(mkfabric.Refused):
            self.build(placeholder)

    def test_refuses_a_hand_edited_policy_whose_rows_differ(self):
        pol = policy()
        pol['registered_operations'][1]['allowed_service_ids'] = ['C-1']
        with self.assertRaises(mkfabric.Refused):
            self.build(pol)
        pol = policy()
        pol['registered_operations'][0]['accounts_by_tenant'] = {'T-2': ['acct-1']}
        with self.assertRaises(mkfabric.Refused):
            self.build(pol)

    def test_bindings(self):
        b = mkfabric.build_bindings(SPEC, 'spiffe://idp.test/egress/agentgateway')
        self.assertEqual((b['auth_scheme'], b['authorized_credential_ref'], b['environment']), ('API_KEY', 'gatekeeper:wanbexpress-test', 'TEST'))
        with self.assertRaises(mkfabric.Refused):
            mkfabric.build_bindings(SPEC, 'spiffe://idp.test/egress/agentgateway', 'signer:x/y')
        sf = json.loads(json.dumps(SPEC)); sf['provider'].update(provider_id='sfintl', credential_binding_ref='gatekeeper:sfintl-test')
        with self.assertRaises(mkfabric.Refused):
            mkfabric.build_bindings(sf, 'spiffe://idp.test/egress/agentgateway')
        self.assertEqual(mkfabric.build_bindings(sf, 'spiffe://idp.test/egress/agentgateway', 'signer:sfintl/sandbox')['request_signer_ref'], 'signer:sfintl/sandbox')


class Equality(unittest.TestCase):
    def test_registry_ignores_version_and_notes_only(self):
        a = policy(); b = policy(version='other', notes='other')
        self.assertEqual(mkfabric.compare_registry(a, b), [])
        b['registered_operations'][0]['allowed_service_ids'] = ['C-1']
        self.assertEqual(mkfabric.compare_registry(a, b), ['行 r1 的 allowed_service_ids 不同'])
        c = policy(); c['registered_operations'].pop()
        self.assertEqual(mkfabric.compare_registry(a, c), ['行 r2 只在池里在用的登记表里'])
        d = policy(default_decision='ALLOW')
        self.assertEqual(mkfabric.compare_registry(a, d), ['顶层字段 default_decision 不同'])

    def test_registry_rows_may_come_in_another_order(self):
        a = policy(); b = policy(); b['registered_operations'].reverse()
        self.assertEqual(mkfabric.compare_registry(a, b), [])

    def test_gateway_is_compared_by_structure(self):
        hand = "# hand\nroutes:\n- name: a\n  x: 1\n- name: 'b'\n  x: 2\nbinds: []\n"
        same = "binds: []\nroutes:\n- {name: a, x: 1}\n- {name: b, x: 2}\n"
        self.assertEqual(mkfabric.compare_gateway(hand, same), [])
        self.assertEqual(mkfabric.compare_gateway(hand, same.replace('x: 2', 'x: 3')), ['路由 b 不同'])
        self.assertEqual(mkfabric.compare_gateway(hand, same.replace('binds: []', 'binds: [1]')), ['顶层 binds 不同'])

    def test_check_exits_1_when_they_differ(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            (d / 'snap.yaml').write_text('routes: []\n'); (d / 'c.yaml').write_text('routes: []\n')
            (d / 'p.json').write_text(json.dumps(policy())); (d / 'cp.json').write_text(json.dumps(policy(version='v2')))
            argv = [sys.executable, '-I', str(R / 'deploy/install/install/mkfabric.py'), 'check', '--snapshot', str(d / 'snap.yaml'),
                    '--policy', str(d / 'p.json'), '--compiled-gateway', str(d / 'c.yaml'), '--compiled-policy', str(d / 'cp.json')]
            self.assertEqual(subprocess.run(argv, capture_output=True).returncode, 0)
            other = policy(); other['registered_operations'][0]['allowed_tenants'] = ['T-9']
            (d / 'cp.json').write_text(json.dumps(other))
            done = subprocess.run(argv, capture_output=True, text=True)
            self.assertEqual(done.returncode, 1)
            self.assertIn('r1', done.stderr)

    def test_open_records(self):
        state = {'records': [{'state': s} for s in ('ACTIVE', 'SUPERSEDED', 'FAILED', 'OBSERVING', 'UNKNOWN')]}
        self.assertEqual(mkfabric.open_records(state), 2)
        self.assertEqual(mkfabric.open_records({}), 0)


class Unit(unittest.TestCase):
    def test_every_required_flag_of_gateway_fabric_is_in_the_unit(self):
        main = text('cmd/gateway-fabric/main.go')
        required = set(re.findall(r'add\(&o\.\w+, "([a-z-]+)", "[^"]*", true\)', main))
        self.assertGreater(len(required), 15)
        unit = mkfabric.UNIT.format(name='p', root='/r', listen='1.2.3.4:5', user='u', group='g', target='t', identity='i', authz_port=1,
                                    readback=2, image='img', staging_port=3)
        have = set(re.findall(r'--([a-z-]+)', unit.split('ExecStart=', 1)[1].split('Restart=', 1)[0]))
        self.assertEqual(sorted(required - have), [])
        self.assertIn('--history-pool p ', unit)
        self.assertIn('After=docker.service p.service', unit)
        self.assertIn('PartOf=p.service', unit)

    def test_the_ingress_unit_is_the_egress_one_without_the_egress_flags(self):
        def unit(*extra):
            args = ['unit', '--pool-name', 'p', '--root', '/r', '--user', 'u', '--group', 'g', '--listen', '1.2.3.4:5', '--identity', 'i',
                    '--readback-port', '2', '--staging-image', 'img', '--staging-port', '3', *extra]
            return subprocess.run([sys.executable, '-B', str(R / 'deploy/install/install/mkfabric.py'), *args], capture_output=True, text=True, check=True).stdout
        egress, ingress = unit('--authz-port', '9', '--target-id', 't'), unit()
        flags = lambda doc: re.findall(r'--([a-z-]+)', doc.split('ExecStart=', 1)[1].split('Restart=', 1)[0])
        egress_only = ['target-id', 'bindings', 'authz-policy-file', 'authz', 'authz-name']
        self.assertEqual(flags(ingress), [f for f in flags(egress) if f not in egress_only])
        self.assertEqual(sorted(set(flags(egress)) - set(flags(ingress))), sorted(egress_only))
        for half in (('--authz-port', '9'), ('--target-id', 't')):
            with self.assertRaises(subprocess.CalledProcessError) as refused:
                unit(*half)
            self.assertIn('入口池的每次发布自己说目标', refused.exception.stderr)
        # 每一行（除最后一行）仍以续行符结尾，命令没有断开
        command = ingress.split('ExecStart=', 1)[1].split('\nRestart=', 1)[0].splitlines()
        self.assertTrue(all(line.endswith(' \\') for line in command[:-1]) and not command[-1].endswith('\\'))
        # main.go 说的「只有出站池给」的几项与这里去掉的是同一批
        main = text('cmd/gateway-fabric/main.go')
        self.assertEqual(sorted(re.findall(r'add\(&o\.\w+, "([a-z-]+)", "[^"]*只有出站池给", false\)', main)), sorted(egress_only))

    def test_each_restart_key_is_in_the_section_systemd_reads_it_from(self):
        unit = mkfabric.UNIT.format(name='p', root='/r', listen='1.2.3.4:5', user='u', group='g', target='t', identity='i', authz_port=1,
                                    readback=2, image='img', staging_port=3)
        sections, current = {}, None
        for line in unit.splitlines():
            if line.startswith('[') and line.endswith(']'):
                current = line[1:-1]
            elif '=' in line and not line.startswith((' ', '#')) and current:
                sections.setdefault(current, set()).add(line.split('=', 1)[0])
        self.assertIn('StartLimitIntervalSec', sections['Unit'])
        self.assertNotIn('StartLimitIntervalSec', sections['Service'])
        self.assertLessEqual({'Restart', 'RestartSec', 'TimeoutStopSec'}, sections['Service'])


class FabricClientFromRequest(unittest.TestCase):
    """mkpki.sh --fabric-client <URI> <证书请求>：只签 Fabric 交来的请求，这边不做客户端私钥；证书的主体与扩展由这边写。"""
    URI = 'spiffe://idp.xyz/fabric/publisher'
    MKPKI = str(R / 'deploy/install/install/mkpki.sh')

    @staticmethod
    def openssl(*args, **kw):
        return subprocess.run(['openssl', *args], check=True, capture_output=True, **kw)

    def request(self, where, *sans, name='client', subj='/CN=fabric-publisher', key=('EC', 'ec_paramgen_curve:P-256'), extra=()):
        k, csr = where / (name + '.key'), where / (name + '.csr')
        opts = ['-pkeyopt', key[1]]
        self.openssl('genpkey', '-algorithm', key[0], *opts, '-out', str(k))
        adds = ['-addext', 'subjectAltName=' + ','.join(sans)] if sans else []
        for e in extra:
            adds += ['-addext', e]
        self.openssl('req', '-new', '-key', str(k), '-subj', subj, *adds, '-out', str(csr))
        return csr

    def mkpki(self, directory, *args, uri=None):
        return subprocess.run(['bash', self.MKPKI, str(directory), '--fabric-client', uri or self.URI, *args], capture_output=True, text=True)

    def pubkey_of(self, path, kind):
        return self.openssl(*(['x509', '-in'] if kind == 'crt' else ['req', '-in'] if kind == 'csr' else ['pkey', '-pubout', '-in']),
                            str(path), *(['-noout', '-pubkey'] if kind != 'key' else [])).stdout

    def test_signs_the_request_and_makes_no_client_key(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            csr = self.request(tmp, 'URI:' + self.URI)
            done = self.mkpki(tmp / 'client', str(csr))
            self.assertEqual(done.returncode, 0, done.stderr)
            client = tmp / 'client'
            self.assertTrue((client / 'fabric-client.crt').is_file())
            self.assertFalse((client / 'fabric-client.key').exists())
            shown = self.openssl('x509', '-in', str(client / 'fabric-client.crt'), '-noout', '-text', text=True).stdout
            self.assertIn('Subject: CN = fabric-client', shown)
            self.assertIn('Issuer: CN = IDP Gateway Fabric client CA', shown)
            self.assertRegex(shown, r'X509v3 Subject Alternative Name: *\n *URI:' + re.escape(self.URI) + r'\n')
            self.assertIn('CA:FALSE', shown)
            self.assertIn('TLS Web Client Authentication\n', shown)
            self.assertNotIn('Server Authentication', shown)
            self.assertEqual(shown.count('X509v3 Extended Key Usage'), 1)
            self.assertNotIn('DNS:', shown)
            self.assertEqual(self.pubkey_of(client / 'fabric-client.crt', 'crt'), self.pubkey_of(tmp / 'client.key', 'key'))
            verified = subprocess.run(['openssl', 'verify', '-purpose', 'sslclient', '-CAfile', str(client / 'ca.crt'),
                                       str(client / 'fabric-client.crt')], capture_output=True, text=True)
            self.assertEqual(verified.returncode, 0, verified.stdout + verified.stderr)
            dates = self.openssl('x509', '-in', str(client / 'fabric-client.crt'), '-noout', '-startdate', '-enddate', text=True).stdout
            from datetime import datetime
            t = [datetime.strptime(l.split('=')[1].strip(), '%b %d %H:%M:%S %Y GMT') for l in dates.splitlines()]
            self.assertEqual((t[1] - t[0]).days, 365)

    def test_the_subject_and_extensions_are_ours_not_the_requests(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            csr = self.request(tmp, 'URI:' + self.URI, subj='/CN=gateway/O=Someone',
                               extra=('basicConstraints=critical,CA:TRUE', 'keyUsage=keyCertSign,cRLSign', 'extendedKeyUsage=serverAuth,codeSigning'))
            done = self.mkpki(tmp / 'client', str(csr))
            self.assertEqual(done.returncode, 0, done.stderr)
            shown = self.openssl('x509', '-in', str(tmp / 'client' / 'fabric-client.crt'), '-noout', '-text', text=True).stdout
            self.assertIn('Subject: CN = fabric-client\n', shown)
            self.assertNotIn('gateway', shown.split('Subject Public Key Info')[0].replace('fabric-client', ''))
            self.assertIn('CA:FALSE', shown)
            self.assertNotIn('CA:TRUE', shown)
            self.assertNotIn('Certificate Sign', shown)
            self.assertNotIn('Code Signing', shown)
            self.assertNotIn('Server Authentication', shown)
            self.assertIn('TLS Web Client Authentication', shown)

    def test_the_same_request_again_changes_nothing(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            csr = self.request(tmp, 'URI:' + self.URI)
            self.assertEqual(self.mkpki(tmp / 'client', str(csr)).returncode, 0)
            crt = tmp / 'client' / 'fabric-client.crt'
            before = crt.read_bytes()
            again = self.mkpki(tmp / 'client', str(csr))
            self.assertEqual(again.returncode, 0, again.stderr)
            self.assertEqual(crt.read_bytes(), before)

    def test_a_changed_request_is_refused_and_the_certificate_stays(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            first = self.request(tmp, 'URI:' + self.URI)
            self.assertEqual(self.mkpki(tmp / 'client', str(first)).returncode, 0)
            crt = tmp / 'client' / 'fabric-client.crt'
            before = crt.read_bytes()
            second = self.request(tmp, 'URI:' + self.URI, name='new')
            done = self.mkpki(tmp / 'client', str(second))
            self.assertEqual(done.returncode, 1)
            self.assertIn('公钥', done.stderr)
            self.assertIn('fabric-client.crt', done.stderr)
            self.assertEqual(crt.read_bytes(), before)
            # 照提示把证书挪开再跑，就签新的请求
            crt.rename(crt.with_name('fabric-client.crt.old'))
            self.assertEqual(self.mkpki(tmp / 'client', str(second)).returncode, 0, done.stderr)
            self.assertEqual(self.pubkey_of(crt, 'crt'), self.pubkey_of(second, 'csr'))

    def test_a_certificate_for_another_identity_is_refused(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            csr = self.request(tmp, 'URI:' + self.URI)
            self.assertEqual(self.mkpki(tmp / 'client', str(csr)).returncode, 0)
            other = 'spiffe://idp.xyz/fabric/other'
            done = self.mkpki(tmp / 'client', str(self.request(tmp, 'URI:' + other, name='o')), uri=other)
            self.assertEqual(done.returncode, 1)
            self.assertIn(self.URI, done.stderr)

    def test_a_locally_made_client_key_is_refused(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            client = tmp / 'client'
            client.mkdir()
            (client / 'fabric-client.key').write_text('left by the old mode\n')
            done = self.mkpki(client, str(self.request(tmp, 'URI:' + self.URI)))
            self.assertEqual(done.returncode, 1)
            self.assertIn('fabric-client.key', done.stderr)
            self.assertFalse((client / 'fabric-client.crt').exists())

    def test_only_ec_p256_requests_are_signed(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            for key in (('RSA', 'rsa_keygen_bits:2048'), ('RSA', 'rsa_keygen_bits:1024'), ('EC', 'ec_paramgen_curve:P-384')):
                csr = self.request(tmp, 'URI:' + self.URI, key=key)
                done = self.mkpki(tmp / 'client', str(csr))
                self.assertEqual(done.returncode, 1, key)
                self.assertIn('P-256', done.stderr)
                self.assertFalse((tmp / 'client' / 'fabric-client.crt').exists(), key)

    def test_refuses_a_request_for_another_identity(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            for sans in (('URI:spiffe://idp.xyz/someone/else',), ('URI:' + self.URI, 'DNS:fabric.example'), ()):
                csr = self.request(tmp, *sans)
                done = self.mkpki(tmp / 'client', str(csr))
                self.assertEqual(done.returncode, 1, sans)
                self.assertFalse((tmp / 'client' / 'fabric-client.crt').exists())

    def test_the_request_is_required_and_named_by_an_absolute_path(self):
        with tempfile.TemporaryDirectory() as tmp:
            self.assertEqual(self.mkpki(Path(tmp) / 'client').returncode, 2)
            self.assertEqual(self.mkpki(Path(tmp) / 'client', 'client.csr').returncode, 2)
            self.assertFalse((Path(tmp) / 'client' / 'fabric-client.key').exists())
        self.assertNotIn('leaf fabric-client', text('deploy/install/install/mkpki.sh'))


class OpenedBackends(unittest.TestCase):
    """入口池交给 Fabric 的后端写在入口规格里（ADR-0039）；一个也没有就不往下走。"""

    def spec(self):
        return json.loads(text('contracts/gateway/ingress-compile-spec.example.json'))

    def test_lists_each_opened_backend_with_its_scope(self):
        spec = self.spec()
        spec['backends'][0]['fabric'] = {'path_prefixes': ['/v1', '/v2'], 'methods': ['GET']}
        spec['backends'][1]['fabric'] = {'path_prefixes': ['/']}
        hand = [sum(1 for r in spec['routes'] if r['backend'] == b['key']) for b in spec['backends']]
        self.assertEqual(mkfabric.opened_backends(spec), [f'shipment：/v1 /v2（GET），手写的路由 {hand[0]} 条', f'orders：/（所有方法），手写的路由 {hand[1]} 条'])

    def test_the_excerpt_for_fabric_has_the_opened_backends_and_no_address(self):
        spec = self.spec()
        spec['backends'][0]['fabric'] = {'path_prefixes': ['/v1'], 'methods': ['GET', 'POST']}
        with tempfile.TemporaryDirectory() as tmp:
            (Path(tmp) / 'spec.json').write_text(json.dumps(spec), encoding='utf-8')
            subprocess.run([sys.executable, '-B', str(R / 'deploy/install/install/mkfabric.py'), 'ingress-target', '--spec', f'{tmp}/spec.json',
                            '--out', f'{tmp}/target.json'], check=True, capture_output=True)
            raw = (Path(tmp) / 'target.json').read_text(encoding='utf-8')
        doc = json.loads(raw)
        self.assertEqual(doc, {'format': 'idp-ingress-target/v1', 'gateway_pool': 'ingress-test', 'gateway_environment': 'TEST', 'backends': [
            {'backend_key': 'shipment', 'public_hostname': 'api.cargopai.example', 'backend_service_ref': 'service:cargopai/shipment-api',
             'path_prefixes': ['/v1'], 'methods': ['GET', 'POST'],
             'handwritten_routes': [{'path': '/v1/shipments', 'methods': ['GET', 'HEAD']},
                                    {'path': '/v1/shipments/{shipment_id}', 'methods': ['GET', 'HEAD']}]}]})
        for secret in ('upstream', 'shipment-api.example', 'jwt', 'audience', 'issuer', 'limiter', 'orders'):
            self.assertNotIn(secret, raw)
        spec['backends'][1]['fabric'] = {'path_prefixes': ['/']}
        self.assertEqual(mkfabric.ingress_target(spec)['backends'][1]['methods'], [])

    def test_names_the_published_routes_a_narrowed_scope_closes(self):
        def route(path, *methods):
            return {'logical_path': path, 'allowed_methods': list(methods)}
        spec = {'backends': [{'key': 'shop', 'fabric': {'path_prefixes': ['/v1'], 'methods': ['GET']}}, {'key': 'open', 'fabric': {'path_prefixes': ['/']}},
                             {'key': 'closed'}]}
        state = {'ingress_taken': {'shop': {'routes': [route('/v1/a', 'GET', 'POST'), route('/v1/b/', 'GET'), route('/v1x', 'GET'), route('/v2', 'GET', 'POST')]},
                                   'open': {'routes': [route('/anything', 'DELETE')]}, 'closed': {'routes': [route('/v1/a', 'GET')]}}}
        self.assertEqual(mkfabric.outside_scope(spec, state), ['shop：POST /v1/a', 'shop：GET /v1x', 'shop：GET POST /v2'])
        self.assertEqual(mkfabric.outside_scope(spec, {}), [])

    def test_refuses_a_spec_that_opens_nothing_and_an_egress_one(self):
        with self.assertRaises(mkfabric.Refused):
            mkfabric.opened_backends(self.spec())
        with self.assertRaises(mkfabric.Refused):
            mkfabric.opened_backends(json.loads(text('deploy/providers/wanbexpress/compile-spec.json')))


class FabricSiteChecks(unittest.TestCase):
    """install.sh 的 site.env 检查在任何一步之前就跑，用一个不存在的步骤名跑到它们过完为止。"""
    INSTALL = str(R / 'deploy/install/install/install.sh')

    def run_install(self, **over):
        import getpass
        site = dict(ROOT='/nonexistent/root', RUN_USER=getpass.getuser(), POOL_NAME='p', CARRIER='wanbexpress',
                    FABRIC_LISTEN='172.20.0.1:29443', FABRIC_TARGET_ID='fabric-target:x1', FABRIC_SERVER_NAME='fabric.p.idp.test',
                    FABRIC_IDENTITY='spiffe://idp.xyz/fabric/publisher', FABRIC_AUTHZ_PORT='29101', FABRIC_CLIENT_DIR='/nonexistent/fc',
                    FABRIC_CLIENT_CSR='/nonexistent/client.csr', READBACK_PORT='28443', STAGING_PORT='28082', CALLERS_LISTEN='127.0.0.1:28080',
                    KEEPER_METRICS_LISTEN='127.0.0.1:9617', ISSUER='https://i.example', CALLER_HOST='g.example', PDP_UPSTREAM='h:3000',
                    GATEWAY_IMAGE='img', EXTRA_COMPOSE='')
        site.update(over)
        with tempfile.TemporaryDirectory() as tmp:
            f = Path(tmp) / 'site.env'
            f.write_text(''.join("%s='%s'\n" % kv for kv in site.items() if kv[1] is not None))
            return subprocess.run(['bash', self.INSTALL, str(f), 'no-such-step'], capture_output=True, text=True)

    def test_the_checks_pass_with_a_new_identity_and_a_request(self):
        done = self.run_install()
        self.assertIn('未知步骤', done.stderr)

    def test_an_ingress_pool_takes_everything_but_the_authz_port(self):
        with tempfile.TemporaryDirectory() as tmp:
            ingress = dict(KIND='ingress', CARRIER=None, ISSUER=None, CALLER_HOST=None, PDP_UPSTREAM=None, INGRESS_SPEC=f'{tmp}/spec.json',
                           LIMITS_FILE=f'{tmp}/limits.json', LIMITER_ADMIN_PORT='28099')
            done = self.run_install(**ingress)
            self.assertEqual(done.returncode, 2)
            self.assertIn('FABRIC_AUTHZ_PORT 只给出站池', done.stderr)
            done = self.run_install(**ingress, FABRIC_AUTHZ_PORT=None)
            self.assertEqual(done.returncode, 2)
            self.assertIn('入口池不写 FABRIC_TARGET_ID：每次发布自己说目标', done.stderr)
            self.assertIn('未知步骤', self.run_install(**ingress, FABRIC_AUTHZ_PORT=None, FABRIC_TARGET_ID=None).stderr)
        self.assertIn('就要写 FABRIC_TARGET_ID', self.run_install(FABRIC_TARGET_ID=None).stderr)
        self.assertIn('就要写 FABRIC_AUTHZ_PORT', self.run_install(FABRIC_AUTHZ_PORT=None).stderr)

    def test_the_identity_must_be_in_the_trust_domain_idp_xyz(self):
        for bad in ('spiffe://idp.test/fabric/publisher', 'spiffe://other.example/fabric/publisher', 'spiffe://idp.xyz.evil/x', 'spiffe://idp.xyz'):
            done = self.run_install(FABRIC_IDENTITY=bad)
            self.assertEqual(done.returncode, 2, bad)
            self.assertIn('idp.xyz', done.stderr)
            self.assertNotIn('未知步骤', done.stderr)

    def test_the_request_is_required_with_fabric_listen(self):
        done = self.run_install(FABRIC_CLIENT_CSR=None)
        self.assertEqual(done.returncode, 2)
        self.assertIn('FABRIC_CLIENT_CSR', done.stderr)
        done = self.run_install(FABRIC_CLIENT_CSR='relative/client.csr')
        self.assertEqual(done.returncode, 2)
        self.assertIn('绝对路径', done.stderr)

    def test_the_gateway_fabric_server_leaf_and_the_handover_follow_the_decision(self):
        install = text('deploy/install/install/install.sh')
        self.assertIn('--server-leaf gateway-fabric spiffe://idp.xyz/gateway-fabric ', install)
        self.assertIn('--fabric-client "$FABRIC_IDENTITY" "$FABRIC_CLIENT_CSR"', install)
        self.assertNotIn('fabric-client.key', install)
        self.assertNotIn('idp.test/gateway-fabric', text('deploy/install/install/mkfabric.py'))
        example = text('deploy/install/site.env.example')
        self.assertIn('#FABRIC_IDENTITY=spiffe://idp.xyz/fabric/publisher', example)
        self.assertIn('#FABRIC_CLIENT_CSR=', example)
        self.assertNotIn('spiffe://idp.test/fabric/publisher', example + text('deploy/install/README.md'))


if __name__ == '__main__':
    unittest.main()
