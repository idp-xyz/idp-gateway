"""运维控制台管池所加的几样（ADR-0031）：两个叠加文件、控制台客户端 CA 的签发、池清单的生成。

OFFLINE。gateway-authz-ops.yml 要整段重写 gateway-authz 的 command（compose 对 command 是整段替换），而改它的叠加文件不止一个，
所以这里把四种池（万邦或顺丰，接不接 Fabric）各自「没有这个文件时的 command」算出来，与加了这个文件之后并出来的 command 逐条比：
只许多出操作员口的四项，别的一个字不差。变量展开照 compose 的三种写法（${V:?m}、${V-}、${V:-d}）自己做，不起 docker。
"""
import importlib.util, json, re, subprocess, tempfile, unittest
from pathlib import Path
import yaml

R = Path(__file__).resolve().parents[2]
text = lambda path: (R / path).read_text(encoding='utf-8')
authz = lambda path: yaml.safe_load(text(path))['services']['gateway-authz']
limiter = lambda path: yaml.safe_load(text(path))['services']['gateway-limiter']

VAR = re.compile(r'\$\{([A-Z_0-9]+)(:\?[^}]*|-[^}]*|:-[^}]*)?\}')


def expand(line, env):
    def one(m):
        name, op = m.group(1), m.group(2) or ''
        value = env.get(name)
        if op.startswith(':?'):
            assert value, f'{name} 必填但没有设'
            return value
        if op.startswith(':-'):
            return value or op[2:]
        if op.startswith('-'):
            return op[1:] if value is None else value
        assert value is not None, f'{name} 没有设'
        return value
    return VAR.sub(one, line)


def effective(overlays, env):
    """compose 的合并：command 取最后一个写了它的文件。"""
    command = None
    for over in overlays:
        if 'command' in over:
            command = over['command']
    return [expand(c, env) for c in command]


def present(command):
    """去掉空值的参数（--x=）：空值与没给一样。"""
    return [c for c in command if not re.fullmatch(r'--[a-z-]+=', c)]


class AuthzOverlay(unittest.TestCase):
    BASE = authz('deploy/compose/gateway-authz.yml')
    SIGNER = authz('deploy/compose/provider-signer.yml')
    FAB = authz('deploy/install/compose/gateway-authz-fabric.yml')
    FABSF = authz('deploy/install/compose/gateway-authz-fabric-sfintl.yml')
    OPS = authz('deploy/install/compose/gateway-authz-ops.yml')
    ENV = {n: 'X' for n in ('GATEWAY_AUTHZ_GATEWAY_IDENTITY', 'GATEWAY_AUTHZ_PDP_URL', 'GATEWAY_AUTHZ_PDP_NAME',
                            'GATEWAY_AUTHZ_OPS_IDENTITY', 'GATEWAY_AUTHZ_POLICY_DIR', 'GATEWAY_AUTHZ_LOOPBACK_PORT')}
    EXTRA = ['--revocations=/authz/state/revocations.json', '--ops-listen=0.0.0.0:9444', '--ops-client-ca=/authz/ops-ca.crt', '--ops-identity=X']

    def check(self, chain, extra_env):
        env = dict(self.ENV, GATEWAY_AUTHZ_SF_PLAIN_HTTP_HOST='', **extra_env)
        before = present(effective(chain, env))
        after = present(effective(chain + [self.OPS], env))
        self.assertEqual(after, before + self.EXTRA)

    def test_wanbexpress(self):
        self.check([self.BASE], {})

    def test_sfintl(self):
        self.check([self.BASE, self.SIGNER], {'GATEWAY_AUTHZ_SF_APPS': '/authz/credentials/sfintl.apps.json'})

    def test_wanbexpress_with_fabric(self):
        self.check([self.BASE, self.FAB], {'GATEWAY_AUTHZ_POLICY_FILE': '/authz/policy/policy.json', 'GATEWAY_AUTHZ_PUBLISHER_IDENTITY': 'X'})

    def test_sfintl_with_fabric(self):
        self.check([self.BASE, self.SIGNER, self.FABSF],
                   {'GATEWAY_AUTHZ_SF_APPS': '/authz/credentials/sfintl.apps.json', 'GATEWAY_AUTHZ_POLICY_FILE': '/authz/policy/policy.json',
                    'GATEWAY_AUTHZ_PUBLISHER_IDENTITY': 'X'})

    def test_without_the_variables_the_unions_extras_are_empty(self):
        # 万邦、不接 Fabric 的池没有 Fabric 与顺丰的变量：它们的项展开成空值，不出现在并出来的 command 里。
        cmd = present(effective([self.BASE, self.OPS], dict(self.ENV)))
        for flag in ('--sf-openapi-apps', '--publisher-identity'):
            self.assertFalse([c for c in cmd if c.startswith(flag)])
        self.assertIn('--policy=/authz/policy.json', cmd)

    def test_only_command_ports_and_volumes(self):
        self.assertEqual(set(self.OPS), {'command', 'ports', 'volumes'})
        self.assertEqual(self.OPS['ports'], ['127.0.0.1:${GATEWAY_AUTHZ_OPS_PORT:?see site.env.example OPS_AUTHZ_PORT}:9444'])
        # 唯一可写的挂载是状态目录；操作员 CA 只读。
        rw = [v for v in self.OPS['volumes'] if not v.endswith(':ro')]
        self.assertEqual(len(rw), 1)
        self.assertTrue(rw[0].endswith(':/authz/state'))

    def test_the_ops_overlay_comes_after_every_other_overlay_that_restates_the_command(self):
        sh = text('deploy/install/install/install.sh')
        self.assertLess(sh.index('FILES="$FILES gateway-authz-fabric'), sh.index('FILES="$FILES gateway-authz-ops.yml"'))
        # 并入的两条是 FILES 末尾追加的，别的叠加文件在它们之前就已经在 FILES 里。
        self.assertLess(sh.index('FILES="$FILES${EXTRA_COMPOSE'), sh.index('FILES="$FILES gateway-authz-ops.yml"'))

    def test_the_variables_are_the_ones_install_sh_writes(self):
        sh = text('deploy/install/install/install.sh')
        for name in ('GATEWAY_OPS_CA', 'GATEWAY_AUTHZ_OPS_PORT', 'GATEWAY_AUTHZ_OPS_STATE_DIR', 'GATEWAY_AUTHZ_OPS_IDENTITY',
                     'GATEWAY_AUTHZ_POLICY_FILE', 'GATEWAY_AUTHZ_SF_APPS'):
            self.assertIn(name + '=', sh)
        self.assertIn('GATEWAY_AUTHZ_OPS_IDENTITY=spiffe://idp.xyz/ops-console', sh)

    def test_the_bundle_carries_them(self):
        bundle = text('deploy/install/make-bundle.sh')
        for name in ('gateway-authz-ops.yml', 'gateway-limiter-ops.yml'):
            self.assertIn(name, bundle)


class LimiterOverlay(unittest.TestCase):
    BASE = limiter('deploy/install/compose/gateway-limiter.yml')
    OPS = limiter('deploy/install/compose/gateway-limiter-ops.yml')

    def test_the_command_is_the_base_plus_the_admin_client_ca(self):
        self.assertEqual(self.OPS['command'], self.BASE['command'] + ['--admin-client-ca=/limiter/ops-ca.crt'])

    def test_only_the_command_and_one_read_only_mount(self):
        self.assertEqual(set(self.OPS), {'command', 'volumes'})
        self.assertEqual(len(self.OPS['volumes']), 1)
        self.assertTrue(self.OPS['volumes'][0].endswith(':/limiter/ops-ca.crt:ro'))

    def test_it_is_only_added_when_site_env_asks(self):
        sh = text('deploy/install/install/install.sh')
        self.assertIn('FILES="$FILES gateway-limiter-ops.yml"', sh)


class Pki(unittest.TestCase):
    MKPKI = str(R / 'deploy/install/install/mkpki.sh')

    def run_(self, *args):
        return subprocess.run(['bash', self.MKPKI, *map(str, args)], capture_output=True, text=True)

    def openssl(self, *args):
        return subprocess.run(['openssl', *args], capture_output=True, text=True)

    def test_the_ops_ca_signs_the_console_certificate_and_the_pool_ca_does_not(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            self.assertEqual(self.run_(tmp / 'ops', '--ops-ca').returncode, 0)
            self.assertEqual(self.run_(tmp / 'pool', '--ingress', '--limiter').returncode, 0)
            # 池里不再有 ops-console。
            self.assertFalse((tmp / 'pool/ops-console.crt').exists())
            self.assertFalse((tmp / 'pool/ops-console.key').exists())
            self.assertTrue((tmp / 'pool/gateway-limiter.crt').exists())
            ca = (tmp / 'ops/ca.crt')
            leaf = tmp / 'ops/ops-console.crt'
            self.assertEqual(self.openssl('verify', '-CAfile', str(ca), '-purpose', 'sslclient', str(leaf)).returncode, 0)
            # 池的 CA 不认它：两张 CA 互不信任。
            self.assertNotEqual(self.openssl('verify', '-CAfile', str(tmp / 'pool/ca.crt'), '-purpose', 'sslclient', str(leaf)).returncode, 0)
            san = self.openssl('x509', '-in', str(leaf), '-noout', '-ext', 'subjectAltName').stdout
            self.assertIn('URI:spiffe://idp.xyz/ops-console', san)
            eku = self.openssl('x509', '-in', str(leaf), '-noout', '-ext', 'extendedKeyUsage').stdout
            self.assertIn('TLS Web Client Authentication', eku)
            self.assertNotIn('Server', eku)
            constraints = self.openssl('x509', '-in', str(ca), '-noout', '-ext', 'nameConstraints').stdout
            self.assertIn('URI:idp.xyz', constraints)
            self.assertEqual(oct((tmp / 'ops/ca.key').stat().st_mode & 0o777), '0o600')
            # 池的 CA 没有名字约束：它的叶子是 spiffe://idp.test/…，约束了就签不出来。
            self.assertNotIn('Name Constraints', self.openssl('x509', '-in', str(tmp / 'pool/ca.crt'), '-noout', '-text').stdout)

    def test_rerunning_changes_nothing_and_an_expiring_certificate_is_remade(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp) / 'ops'
            self.assertEqual(self.run_(d, '--ops-ca').returncode, 0)
            before = (d / 'ops-console.crt').read_bytes(), (d / 'ca.crt').read_bytes()
            again = self.run_(d, '--ops-ca')
            self.assertEqual(again.returncode, 0)
            self.assertEqual(before, ((d / 'ops-console.crt').read_bytes(), (d / 'ca.crt').read_bytes()))
            # 做一张只剩 10 天的证书：重跑时重签，CA 不变。
            ext = d / 'x.ext'
            ext.write_text('basicConstraints=critical,CA:FALSE\nsubjectAltName=URI:spiffe://idp.xyz/ops-console\nextendedKeyUsage=clientAuth\n')
            subprocess.run(f'openssl req -new -key {d}/ops-console.key -subj /CN=ops-console -out {d}/x.csr && '
                           f'openssl x509 -req -in {d}/x.csr -CA {d}/ca.crt -CAkey {d}/ca.key -CAcreateserial -sha256 -days 10 -extfile {ext} -out {d}/ops-console.crt',
                           shell=True, check=True, capture_output=True)
            old = (d / 'ops-console.crt').read_bytes()
            self.assertEqual(self.run_(d, '--ops-ca').returncode, 0)
            self.assertNotEqual(old, (d / 'ops-console.crt').read_bytes())
            self.assertEqual(before[1], (d / 'ca.crt').read_bytes())

    def test_a_wrong_argument_is_refused(self):
        with tempfile.TemporaryDirectory() as tmp:
            self.assertEqual(self.run_(Path(tmp) / 'x', '--ops-ca', 'extra').returncode, 2)


class PoolList(unittest.TestCase):
    def test_every_pool_gets_its_own_ca_and_both_pools_of_the_same_kind_are_allowed(self):
        spec = importlib.util.spec_from_file_location('mkops', R / 'deploy/install/install/mkops.py')
        mkops = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(mkops)
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / 'pools.json'
            args = type('A', (), dict(out=str(out), logs_dir='/l', pool=[
                'in-a|ingress|/opt/a|127.0.0.1:9618|9446', 'in-b|ingress|/opt/b|127.0.0.1:9619|9447',
                'wan|egress|/opt/w|127.0.0.1:9620|9444', 'sf|egress|/opt/s|127.0.0.1:9621|'], changes_file=''))
            mkops.pools(args)
            pools = {p['name']: p for p in json.loads(out.read_text())}
        self.assertEqual(pools['in-a']['limiter']['ca'], '/opt/a/pki/ca.crt')
        self.assertEqual(pools['in-b']['limiter']['ca'], '/opt/b/pki/ca.crt')
        self.assertEqual(pools['in-b']['limiter']['admin_url'], 'https://127.0.0.1:9447')
        self.assertNotIn('changes_file', pools['in-a']['limiter'])
        self.assertEqual(pools['wan']['authz'], {'address': '127.0.0.1:9444', 'server_name': 'gatekeeper.idp.test', 'ca': '/opt/w/pki/ca.crt'})
        self.assertNotIn('authz', pools['sf'])


if __name__ == '__main__':
    unittest.main()
