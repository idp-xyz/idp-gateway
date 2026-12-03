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


if __name__ == '__main__':
    unittest.main()


class FabricClientFromRequest(unittest.TestCase):
    """mkpki.sh --fabric-client <URI> <证书请求>：只签 Fabric 交来的请求，这边不做客户端私钥。"""
    URI = 'spiffe://idp.test/fabric/publisher'
    MKPKI = str(R / 'deploy/install/install/mkpki.sh')

    def request(self, where, *sans):
        key, csr = where / 'client.key', where / 'client.csr'
        subprocess.run(['openssl', 'genpkey', '-algorithm', 'EC', '-pkeyopt', 'ec_paramgen_curve:P-256', '-out', str(key)],
                       check=True, capture_output=True)
        subprocess.run(['openssl', 'req', '-new', '-key', str(key), '-subj', '/CN=fabric-publisher',
                        '-addext', 'subjectAltName=' + ','.join(sans), '-out', str(csr)], check=True, capture_output=True)
        return csr

    def mkpki(self, directory, *args):
        return subprocess.run(['bash', self.MKPKI, str(directory), '--fabric-client', self.URI, *args], capture_output=True, text=True)

    def test_signs_the_request_and_makes_no_client_key(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            csr = self.request(tmp, 'URI:' + self.URI)
            done = self.mkpki(tmp / 'client', str(csr))
            self.assertEqual(done.returncode, 0, done.stderr)
            client = tmp / 'client'
            self.assertTrue((client / 'fabric-client.crt').is_file())
            self.assertFalse((client / 'fabric-client.key').exists())
            shown = subprocess.run(['openssl', 'x509', '-in', str(client / 'fabric-client.crt'), '-noout', '-text'],
                                   check=True, capture_output=True, text=True).stdout
            self.assertIn('URI:' + self.URI, shown)
            self.assertIn('TLS Web Client Authentication', shown)
            self.assertIn('Issuer: CN = IDP Gateway Fabric client CA', shown)
            verified = subprocess.run(['openssl', 'verify', '-CAfile', str(client / 'ca.crt'), str(client / 'fabric-client.crt')],
                                      capture_output=True, text=True)
            self.assertEqual(verified.returncode, 0, verified.stdout + verified.stderr)
            pub = lambda args: subprocess.run(['openssl', *args], check=True, capture_output=True).stdout
            self.assertEqual(pub(['x509', '-in', str(client / 'fabric-client.crt'), '-noout', '-pubkey']),
                             pub(['pkey', '-in', str(tmp / 'client.key'), '-pubout']))
            again = self.mkpki(client, str(csr))
            self.assertEqual(again.returncode, 0, again.stderr)

    def test_refuses_a_request_for_another_identity(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            for sans in (('URI:spiffe://idp.test/someone/else',), ('URI:' + self.URI, 'DNS:fabric.example')):
                csr = self.request(tmp, *sans)
                done = self.mkpki(tmp / 'client', str(csr))
                self.assertEqual(done.returncode, 1, sans)
                self.assertFalse((tmp / 'client' / 'fabric-client.crt').exists())

    def test_the_request_is_named_by_an_absolute_path(self):
        with tempfile.TemporaryDirectory() as tmp:
            self.assertEqual(self.mkpki(Path(tmp) / 'client', 'client.csr').returncode, 2)

    def test_install_passes_it_on_only_when_the_site_names_it(self):
        install = text('deploy/install/install/install.sh')
        self.assertIn('--fabric-client "$FABRIC_IDENTITY" ${FABRIC_CLIENT_CSR:+"$FABRIC_CLIENT_CSR"}', install)
        self.assertIn('FABRIC_CLIENT_CSR', text('deploy/install/site.env.example'))
