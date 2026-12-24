"""运维控制台管池所加的几样（ADR-0031）：两个叠加文件、控制台客户端 CA 的签发、池清单的生成。

OFFLINE。gateway-authz-ops.yml 要整段重写 gateway-authz 的 command（compose 对 command 是整段替换），而改它的叠加文件不止一个，
所以这里把四种池（万邦或顺丰，接不接 Fabric）各自「没有这个文件时的 command」算出来，与加了这个文件之后并出来的 command 逐条比：
只许多出操作员口的四项，别的一个字不差。变量展开照 compose 的三种写法（${V:?m}、${V-}、${V:-d}）自己做，不起 docker。
"""
import getpass, importlib.util, json, os, re, shutil, stat, subprocess, sys, tempfile, time, unittest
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


# ---- ADR-0032：看守的操作员口、Fabric 的状态口、调用方名单、两层代理的超时 ----------------------------------------------------------------------

def load(name):
    spec = importlib.util.spec_from_file_location(name, R / f'deploy/install/install/{name}.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def go_binary(testcase, command):
    """用本仓的 go 编出 cmd/<command>（真的参数解析器要用）；没有 go 就跳过。编一次，缓存在进程里。"""
    cache = go_binary.__dict__.setdefault('cache', {})
    if command not in cache:
        go = shutil.which('go') or ('/usr/local/go/bin/go' if os.access('/usr/local/go/bin/go', os.X_OK) else None)
        if go is None:
            testcase.skipTest('没有 go：真的参数解析器没有跑')
        out = Path(tempfile.mkdtemp(prefix='idp-gw-test-')) / command
        done = subprocess.run([go, 'build', '-o', str(out), f'./cmd/{command}'], cwd=R, capture_output=True, text=True)
        assert done.returncode == 0, done.stderr
        cache[command] = out
    return cache[command]


def exec_start(unit):
    """单元里的 ExecStart 整条（接续行合并），去掉第一个词前的 /usr/bin/env。"""
    m = re.search(r'^ExecStart=(.*?)(?<!\\)\n', unit, re.M | re.S)
    return re.sub(r'\\\n\s*', ' ', m.group(1)).split()


KEEP_SERVICE_ARGS = ['--pool-name', 'idp-gateway-pool-x', '--root', '/opt/x']
KEEPER_OPS = ['--ops-listen', '127.0.0.1:9651', '--ops-client-ca', '/opt/x/pki/ops-ca.crt', '--ops-identity', 'spiffe://idp.xyz/ops-console',
              '--ops-tls-cert', '/opt/x/pki/keeper-ops.crt', '--ops-tls-key', '/opt/x/pki/keeper-ops.key']
ROLLBACK = ['--ops-allow-rollback', '--image', 'img@sha256:abc', '--staging-publish', '127.0.0.1:28082', '--staging-container-port', '8443',
            '--staging-tls-dir', '/opt/x/control/tls', '--staging-work-dir', '/opt/x/control/work', '--staging-name', 'idp-gateway-pool-x-scratch']


class KeeperUnit(unittest.TestCase):
    MKUNITS = str(R / 'deploy/install/mkunits.py')

    def make(self, *extra):
        with tempfile.TemporaryDirectory() as tmp:
            done = subprocess.run(['python3', '-I', self.MKUNITS, str(R / 'deploy/compose'), tmp, *KEEP_SERVICE_ARGS, 'gateway-authz.yml',
                                   '--tend-pinned', 'gateway-authz', *extra], capture_output=True, text=True)
            if done.returncode != 0:
                return done, None, None
            return done, (Path(tmp) / 'idp-gateway-pool-x-keep.service').read_text(), (Path(tmp) / 'idp-gateway-pool-x.service').read_text()

    def test_without_the_flags_the_unit_is_what_it_was(self):
        done, keep, pool = self.make()
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertNotIn('--ops-', keep)
        self.assertNotIn('--staging', keep)
        self.assertIn('--pool idp-gateway-pool-x --compose-project idp-gateway-pool-x \\\n    --compose-file compose.yml --compose-file gateway-authz.yml \\\n'
                      '    --tend-pinned gateway-authz\nRestart=always\n', keep)
        self.assertNotIn('--ops-', pool)

    def test_the_five_flags_are_added_after_the_tend_flags_and_nothing_else_changes(self):
        _, plain, _ = self.make()
        done, keep, pool = self.make(*KEEPER_OPS)
        self.assertEqual(done.returncode, 0, done.stderr)
        words = exec_start(keep)
        for flag, value in zip(KEEPER_OPS[::2], KEEPER_OPS[1::2]):
            self.assertEqual(words[words.index(flag) + 1], value)
        self.assertNotIn('--ops-allow-rollback', words)
        self.assertEqual(keep.replace(' \\\n    ' + ' '.join(KEEPER_OPS), ''), plain)

    def test_rollback_adds_the_seven_staging_values_install_sh_publishes_with(self):
        done, keep, _ = self.make(*KEEPER_OPS, *ROLLBACK)
        self.assertEqual(done.returncode, 0, done.stderr)
        words = exec_start(keep)
        self.assertIn('--ops-allow-rollback', words)
        sh = text('deploy/install/install/install.sh')
        publish = sh[sh.index('publish_snapshot() {'):sh.index('# 限流服务的生效文件')]
        for flag in ('--image', '--staging-name', '--staging-publish', '--staging-container-port', '--staging-tls-dir', '--staging-work-dir'):
            self.assertIn(flag, publish)
        joined = re.sub(r'\\\n\s*', ' ', publish)
        mine = re.sub(r'\\\n\s*', ' ', sh[sh.index('KOPS_ARGS=()'):sh.index('# 看守照看哪些服务')])
        for token in ('--image "$GATEWAY_IMAGE"', '--staging-name "${POOL_NAME}-scratch"', '--staging-publish "127.0.0.1:$STAGING_PORT"',
                      '--staging-container-port 8443', '--staging-tls-dir "$ROOT/control/tls"', '--staging-work-dir "$ROOT/control/work"'):
            self.assertIn(token, joined)
            self.assertIn(token, mine)

    def test_partial_or_misplaced_flags_are_refused(self):
        for extra in (KEEPER_OPS[:8], KEEPER_OPS[2:], ROLLBACK, [*KEEPER_OPS, *ROLLBACK[:-2]], [*KEEPER_OPS, '--staging-name', 'x']):
            done, keep, _ = self.make(*extra)
            self.assertNotEqual(done.returncode, 0, extra)
            self.assertIsNone(keep)

    def test_the_real_keep_flag_parser_accepts_the_generated_commands_and_refuses_a_broken_one(self):
        binary = go_binary(self, 'gateway-control')
        with tempfile.TemporaryDirectory() as tmp:
            (Path(tmp) / 'config').mkdir()
            for extra in ([], KEEPER_OPS, [*KEEPER_OPS, *ROLLBACK]):
                _, keep, _ = self.make(*extra)
                env = {'GATEWAY_CONTROL': str(binary), 'POOL_DIR': tmp, 'READBACK_PORT': '1', 'READBACK_NAME': 'n', 'PUBLISHER_CERT': tmp + '/none.crt',
                       'PUBLISHER_KEY': tmp + '/none.key', 'READBACK_CA': tmp + '/none.ca', 'KEEPER_METRICS_LISTEN': '127.0.0.1:9617'}
                words = [expand(w, env) for w in exec_start(keep)]
                self.assertEqual(words[0], '/usr/bin/env')
                done = subprocess.run(words[1:], capture_output=True, text=True, cwd=tmp, timeout=30)
                # 参数解析过了才会走到读回读口的证书：1，不是 2（用法错误）。
                self.assertEqual(done.returncode, 1, (extra, done.stderr))
                self.assertIn('read-back of the pool', done.stderr)
                # 缺任何一项，真的解析器就以 2 退出：上面的 1 不是因为它什么都不查。
                if extra:
                    broken = [w for i, w in enumerate(words) if not (w == '--ops-tls-key' or words[i - 1] == '--ops-tls-key')]
                    done = subprocess.run(broken[1:], capture_output=True, text=True, cwd=tmp, timeout=30)
                    self.assertEqual(done.returncode, 2, done.stderr)
                    self.assertIn('go together', done.stderr)
                if ROLLBACK[0] in words:
                    broken = [w for i, w in enumerate(words) if not (w == '--staging-name' or words[i - 1] == '--staging-name')]
                    done = subprocess.run(broken[1:], capture_output=True, text=True, cwd=tmp, timeout=30)
                    self.assertEqual(done.returncode, 2, done.stderr)
                    self.assertIn('--staging-name', done.stderr)


class FabricUnitOps(unittest.TestCase):
    ARGS = dict(pool_name='p', root='/r', user='u', group='g', listen='1.2.3.4:5', target_id='fabric-target:x1', identity='spiffe://idp.xyz/fabric/publisher', authz_port='1',
                readback_port='2', staging_image='img', staging_port='3')

    def unit(self, *extra):
        argv = ['unit'] + [x for k, v in self.ARGS.items() for x in ('--' + k.replace('_', '-'), v)] + list(extra)
        done = subprocess.run(['python3', '-I', str(R / 'deploy/install/install/mkfabric.py'), *argv], capture_output=True, text=True)
        return done

    OPS = ['--ops-listen', '127.0.0.1:29111', '--ops-client-ca', '/r/pki/ops-ca.crt', '--ops-identity', 'spiffe://idp.xyz/ops-console']

    def test_without_the_flags_the_unit_is_the_template_exactly(self):
        mkfabric = load('mkfabric')
        done = self.unit()
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(done.stdout, mkfabric.UNIT.format(name='p', root='/r', listen='1.2.3.4:5', user='u', group='g', target='fabric-target:x1', identity='spiffe://idp.xyz/fabric/publisher',
                                                          authz_port='1', readback='2', image='img', staging_port='3'))

    def test_the_three_flags_go_at_the_end_of_exec_start_and_a_partial_set_is_refused(self):
        done = self.unit(*self.OPS)
        self.assertEqual(done.returncode, 0, done.stderr)
        words = exec_start(done.stdout)
        self.assertEqual(words[-6:], self.OPS)
        self.assertNotEqual(self.unit(*self.OPS[:4]).returncode, 0)

    def test_the_real_gateway_fabric_parser_accepts_it(self):
        binary = go_binary(self, 'gateway-fabric')
        with tempfile.TemporaryDirectory() as tmp:
            for extra, code in (([], 1), (self.OPS, 1)):
                words = exec_start(self.unit(*extra).stdout.replace('/r/', tmp + '/').replace('/r\n', tmp + '\n'))
                done = subprocess.run([str(binary), *words[1:]], capture_output=True, text=True, cwd=tmp, timeout=30)
                self.assertEqual(done.returncode, code, done.stderr)
                self.assertNotIn('missing required', done.stderr)
            # 状态口的身份不能与 Fabric 的相同：真的程序启动时拒绝（说的是这一条，不是别的启动错误）。
            words = exec_start(self.unit(*self.OPS[:5], self.ARGS['identity']).stdout)
            done = subprocess.run([str(binary), *words[1:]], capture_output=True, text=True, cwd=tmp, timeout=30)
            self.assertNotEqual(done.returncode, 0)
            self.assertIn('--ops-identity must differ from --fabric-identity', done.stderr)


class KeeperOpsCertificate(unittest.TestCase):
    MKPKI = str(R / 'deploy/install/install/mkpki.sh')
    ARGS = ['--server-leaf', 'keeper-ops', 'spiffe://idp.xyz/gateway-control/keeper-ops', 'keeper-ops.idp.test']

    def test_install_sh_asks_for_exactly_this_leaf(self):
        self.assertIn('--server-leaf keeper-ops spiffe://idp.xyz/gateway-control/keeper-ops keeper-ops.idp.test', text('deploy/install/install/install.sh'))

    def test_it_is_a_server_certificate_of_the_pool_ca_with_a_private_key_only_the_owner_reads(self):
        with tempfile.TemporaryDirectory() as tmp:
            pki = Path(tmp) / 'pki'
            self.assertEqual(subprocess.run(['bash', self.MKPKI, str(pki)], capture_output=True).returncode, 0)
            self.assertEqual(subprocess.run(['bash', self.MKPKI, str(pki), *self.ARGS], capture_output=True).returncode, 0)
            crt = pki / 'keeper-ops.crt'
            ok = subprocess.run(['openssl', 'verify', '-CAfile', str(pki / 'ca.crt'), '-purpose', 'sslserver', str(crt)], capture_output=True, text=True)
            self.assertEqual(ok.returncode, 0, ok.stderr)
            info = subprocess.run(['openssl', 'x509', '-in', str(crt), '-noout', '-ext', 'subjectAltName,extendedKeyUsage', '-enddate'], capture_output=True, text=True).stdout
            self.assertIn('DNS:keeper-ops.idp.test', info)
            self.assertIn('URI:spiffe://idp.xyz/gateway-control/keeper-ops', info)
            self.assertIn('TLS Web Server Authentication', info)
            self.assertNotIn('Client Authentication', info)
            self.assertTrue(subprocess.run(['openssl', 'x509', '-in', str(crt), '-noout', '-checkend', str(364 * 86400)]).returncode == 0)
            self.assertEqual(oct(crt.stat().st_mode & 0o777), '0o644')
            self.assertEqual(oct((pki / 'keeper-ops.key').stat().st_mode & 0o777), '0o600')
            before = crt.read_bytes()
            self.assertEqual(subprocess.run(['bash', self.MKPKI, str(pki), *self.ARGS], capture_output=True).returncode, 0)
            self.assertEqual(before, crt.read_bytes())
            # 控制台的客户端证书（操作员 CA 签）进不了池的 CA 一路，反过来池的 CA 签的证书也不在操作员 CA 之下。
            ops = Path(tmp) / 'ops'
            self.assertEqual(subprocess.run(['bash', self.MKPKI, str(ops), '--ops-ca'], capture_output=True).returncode, 0)
            self.assertNotEqual(subprocess.run(['openssl', 'verify', '-CAfile', str(ops / 'ca.crt'), str(crt)], capture_output=True).returncode, 0)


class SiteChecks(unittest.TestCase):
    """install.sh 的 site.env 检查在任何一步之前就跑：用一个不存在的步骤名跑到它们过完为止；units 步骤用一个仿装机包的目录真的跑。"""
    INSTALL = str(R / 'deploy/install/install/install.sh')
    FABRIC = dict(FABRIC_LISTEN='172.20.0.1:29443', FABRIC_TARGET_ID='fabric-target:x1', FABRIC_SERVER_NAME='fabric.p.idp.test',
                  FABRIC_IDENTITY='spiffe://idp.xyz/fabric/publisher', FABRIC_AUTHZ_PORT='29101', FABRIC_CLIENT_DIR='/nonexistent/fc',
                  FABRIC_CLIENT_CSR='/nonexistent/client.csr')

    def run_install(self, step='no-such-step', fabric=False, tmp=None, bundle=None, **over):
        site = dict(ROOT='/opt/x', RUN_USER=getpass.getuser(), POOL_NAME='idp-gateway-pool-x', CARRIER='wanbexpress',
                    READBACK_PORT='28443', STAGING_PORT='28082', CALLERS_LISTEN='127.0.0.1:28080', KEEPER_METRICS_LISTEN='127.0.0.1:9617',
                    ISSUER='https://i.example', CALLER_HOST='g.example', PDP_UPSTREAM='h:3000', GATEWAY_IMAGE='img@sha256:abc', OPS_AUTHZ_PORT='28091')
        if fabric:
            site.update(self.FABRIC)
        site.update(over)
        with tempfile.TemporaryDirectory() as t:
            ca = Path(t) / 'ca.crt'
            ca.write_text('x\n')
            site.setdefault('OPS_CA_FILE', str(ca))
            f = Path(t) / 'site.env'
            f.write_text(''.join("%s='%s'\n" % kv for kv in site.items() if kv[1] is not None))
            args = ['bash', bundle or self.INSTALL, str(f), step] + ([tmp] if tmp else [])
            return subprocess.run(args, capture_output=True, text=True)

    def passes(self, **kw):
        done = self.run_install(**kw)
        self.assertIn('未知步骤', done.stderr, done.stderr)

    def refused(self, needle, **kw):
        done = self.run_install(**kw)
        self.assertEqual(done.returncode, 2, done.stderr)
        self.assertIn(needle, done.stderr)
        self.assertNotIn('未知步骤', done.stderr)

    def test_the_keys_are_optional_and_valid_ones_pass(self):
        self.passes()
        self.passes(KEEPER_OPS_PORT='9651')
        self.passes(KEEPER_OPS_PORT='9651', KEEPER_OPS_ROLLBACK='1')
        self.passes(fabric=True, KEEPER_OPS_PORT='9651', FABRIC_OPS_PORT='29111')

    def test_record_bodies_is_0_or_1_and_zero_is_for_every_pool_but_not_with_otlp(self):
        self.passes(RECORD_BODIES='1')
        self.refused('RECORD_BODIES', RECORD_BODIES='yes')
        self.refused('RECORD_BODIES', RECORD_BODIES='2')
        # 出站池也能写 0（config 编一份不记的快照，tests/contracts/test_record_bodies_egress.py）；与 OTLP_ADDR 一起不行
        self.passes(RECORD_BODIES='0')
        self.passes(fabric=True, RECORD_BODIES='0')
        self.refused('RECORD_BODIES=0 与 OTLP_ADDR 不能一起', RECORD_BODIES='0', LOGD_ADDR='127.0.0.1:5140', OTLP_ADDR='172.17.0.1:4318')

    def test_the_ingress_spec_gets_record_bodies_from_site_env_alone(self):
        sh = text('deploy/install/install/install.sh')
        snippet = re.search(r"<<'PY' \|\| exit 2\n(.*?)\nPY\n", sh, re.S).group(1)
        spec = json.dumps({'pool': {'name': 'x'}, 'routes': []}, indent=1) + '\n'
        def run(content, want):
            with tempfile.TemporaryDirectory() as t:
                src, dst = Path(t) / 'in.json', Path(t) / 'out.json'
                src.write_text(content)
                done = subprocess.run(['python3', '-I', '-c', snippet, str(src), str(dst), want], capture_output=True, text=True)
                return done, (dst.read_bytes() if dst.exists() else None)
        done, out = run(spec, '1')
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(out, spec.encode(), 'the default copies the spec byte for byte')
        done, out = run(spec, '0')
        self.assertEqual(done.returncode, 0, done.stderr)
        # the compiler reads it from the pool object (a top-level record_bodies is refused as an unknown field: the first version of this step wrote it there)
        self.assertIs(json.loads(out)['pool']['record_bodies'], False)
        self.assertEqual({'pool': {k: v for k, v in json.loads(out)['pool'].items() if k != 'record_bodies'}, 'routes': []}, json.loads(spec))
        # the spec's own record_bodies would be a second source of the same fact: refused, whatever it says
        for own in (True, False):
            done, out = run(json.dumps({'pool': {'record_bodies': own}}), '1')
            self.assertEqual(done.returncode, 1)
            self.assertIn('RECORD_BODIES', done.stderr)
            self.assertIsNone(out)
        # and the real compiler reads the key under that name
        self.assertIn('json:"record_bodies,omitempty"', text('internal/routecompile/domain/ingress.go'))

    def test_the_ingress_spec_install_sh_writes_goes_through_the_real_compiler(self):
        """The first version of the RECORD_BODIES=0 step wrote record_bodies at the top level, which the compiler refuses as an unknown field,
        and no test fed the script's output to the compiler. This one does: the spec install.sh produces for 0 and for 1 is compiled by
        the real gateway-control; with 0 the snapshot has none of the headers-and-bodies fields, with 1 it has them."""
        go = shutil.which('go') or '/usr/local/go/bin/go'
        if not os.access(go, os.X_OK):
            self.skipTest('no go')
        sh = text('deploy/install/install/install.sh')
        snippet = re.search(r"<<'PY' \|\| exit 2\n(.*?)\nPY\n", sh, re.S).group(1)
        with tempfile.TemporaryDirectory() as t:
            t = Path(t)
            built = subprocess.run([go, 'build', '-o', str(t / 'gateway-control'), './cmd/gateway-control'], cwd=R, capture_output=True, text=True)
            self.assertEqual(built.returncode, 0, built.stderr)
            fields = {}
            for want in ('1', '0'):
                spec = t / f'spec-{want}.json'
                done = subprocess.run(['python3', '-I', '-c', snippet, str(R / 'contracts/gateway/ingress-compile-spec.example.json'), str(spec), want], capture_output=True, text=True)
                self.assertEqual(done.returncode, 0, done.stderr)
                compiled = subprocess.run([str(t / 'gateway-control'), 'compile', '--spec', str(spec), '--output-gateway', str(t / f'g-{want}.yaml'),
                                           '--output-policy', str(t / f'p-{want}.json')], capture_output=True, text=True)
                self.assertEqual(compiled.returncode, 0, compiled.stdout + compiled.stderr)
                self.assertIn('"outcome":"COMPILED"', compiled.stdout)
                fields[want] = (t / f'g-{want}.yaml').read_text()
            self.assertIn('req_body', fields['1'])
            self.assertIn('resp_body', fields['1'])
            for name in ('req_body', 'resp_body', 'req_h', 'req_id'):
                self.assertNotIn(name, fields['0'], f'{name} is still in the snapshot compiled from a spec with RECORD_BODIES=0')
            # and a top-level record_bodies is what the compiler refuses (the mistake this test is for)
            wrong = json.loads((R / 'contracts/gateway/ingress-compile-spec.example.json').read_text())
            wrong['record_bodies'] = False
            (t / 'wrong.json').write_text(json.dumps(wrong))
            refused = subprocess.run([str(t / 'gateway-control'), 'compile', '--spec', str(t / 'wrong.json'), '--output-gateway', str(t / 'w.yaml'), '--output-policy', str(t / 'w.json')],
                                     capture_output=True, text=True)
            self.assertNotEqual(refused.returncode, 0, 'the compiler must refuse a top-level record_bodies')

    def test_the_keeper_port_needs_the_ops_ca_and_a_port_of_its_own(self):
        self.refused('OPS_CA_FILE', KEEPER_OPS_PORT='9651', OPS_CA_FILE='', OPS_AUTHZ_PORT='')
        self.refused('KEEPER_OPS_PORT', KEEPER_OPS_PORT='abc')
        for other in ('READBACK_PORT', 'STAGING_PORT', 'OPS_AUTHZ_PORT'):
            self.refused('别的端口相同', KEEPER_OPS_PORT='28443' if other == 'READBACK_PORT' else '28082' if other == 'STAGING_PORT' else '28091')
        self.refused('别的端口相同', KEEPER_OPS_PORT='9617')
        self.refused('别的端口相同', KEEPER_OPS_PORT='28080')

    def test_rollback_needs_the_port_and_is_refused_on_a_fabric_pool(self):
        self.refused('KEEPER_OPS_PORT', KEEPER_OPS_ROLLBACK='1')
        self.refused('只能写 1', KEEPER_OPS_PORT='9651', KEEPER_OPS_ROLLBACK='yes')
        self.refused('gateway-fabric', fabric=True, KEEPER_OPS_PORT='9651', KEEPER_OPS_ROLLBACK='1')
        # 只写了一个 FABRIC_* 也算：不能因为漏了 FABRIC_LISTEN 就放过。
        self.refused('FABRIC_TARGET_ID', KEEPER_OPS_PORT='9651', KEEPER_OPS_ROLLBACK='1', FABRIC_TARGET_ID='fabric-target:x1')

    def test_the_fabric_status_port_is_for_a_fabric_pool_with_the_ops_ca(self):
        self.refused('FABRIC_OPS_PORT', FABRIC_OPS_PORT='29111')
        self.refused('OPS_CA_FILE', fabric=True, FABRIC_OPS_PORT='29111', OPS_CA_FILE='', OPS_AUTHZ_PORT='')
        self.refused('别的端口相同', fabric=True, FABRIC_OPS_PORT='29101')
        self.refused('别的端口相同', fabric=True, KEEPER_OPS_PORT='9651', FABRIC_OPS_PORT='9651')

    def bundle(self, tmp):
        """仿装机包：install.sh 在 install/，两个单元的原件在 compose/（deploy/install/compose 的叠加文件另在它那边）。"""
        b = Path(tmp) / 'bundle'
        (b / 'install').mkdir(parents=True)
        for f in (R / 'deploy/install/install').iterdir():
            if f.is_file():
                shutil.copy(f, b / 'install' / f.name)
        shutil.copy(R / 'deploy/install/mkunits.py', b / 'install' / 'mkunits.py')
        shutil.copytree(R / 'deploy/compose', b / 'compose', ignore=shutil.ignore_patterns('*.md', 'README*'))
        return str(b / 'install' / 'install.sh')

    def units(self, **kw):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / 'out'
            done = self.run_install(step='units', tmp=str(out), bundle=self.bundle(tmp), **kw)
            self.assertEqual(done.returncode, 0, done.stderr)
            return (out / 'idp-gateway-pool-x-keep.service').read_text(), (out / 'idp-gateway-pool-x.service').read_text()

    def test_units_without_the_keys_carry_no_operator_port(self):
        keep, pool = self.units()
        self.assertNotIn('--ops-', keep)
        self.assertNotIn('scratch', keep)

    def test_units_with_the_keys_carry_the_values_install_sh_uses(self):
        keep, _ = self.units(KEEPER_OPS_PORT='9651')
        words = exec_start(keep)
        self.assertEqual(words[words.index('--ops-listen') + 1], '127.0.0.1:9651')
        self.assertEqual(words[words.index('--ops-client-ca') + 1], '/opt/x/pki/ops-ca.crt')
        self.assertEqual(words[words.index('--ops-tls-cert') + 1], '/opt/x/pki/keeper-ops.crt')
        self.assertEqual(words[words.index('--ops-tls-key') + 1], '/opt/x/pki/keeper-ops.key')
        self.assertEqual(words[words.index('--ops-identity') + 1], 'spiffe://idp.xyz/ops-console')
        self.assertNotIn('--ops-allow-rollback', words)
        keep, _ = self.units(KEEPER_OPS_PORT='9651', KEEPER_OPS_ROLLBACK='1')
        words = exec_start(keep)
        self.assertEqual(words[words.index('--ops-allow-rollback'):][:1], ['--ops-allow-rollback'])
        for flag, value in (('--image', 'img@sha256:abc'), ('--staging-publish', '127.0.0.1:28082'), ('--staging-container-port', '8443'),
                            ('--staging-tls-dir', '/opt/x/control/tls'), ('--staging-work-dir', '/opt/x/control/work'),
                            ('--staging-name', 'idp-gateway-pool-x-scratch')):
            self.assertEqual(words[words.index(flag) + 1], value)
        # 与 install.sh 自己发布时的值是同一处：发布器、看守、gateway-fabric 三者的暂存容器同名同口，靠池的锁一个一个来。
        self.assertIn('${POOL_NAME}-scratch', text('deploy/install/install/install.sh'))

    def test_the_keeper_of_a_fabric_pool_may_have_the_read_port_and_never_the_rollback(self):
        keep, _ = self.units(fabric=True, KEEPER_OPS_PORT='9651')
        self.assertIn('--ops-listen', keep)
        self.assertNotIn('--ops-allow-rollback', keep)

    def test_the_fabric_step_hands_the_same_arguments_to_both_unit_generators(self):
        sh = text('deploy/install/install/install.sh')
        step = sh[sh.index('\nfabric)'):sh.index('\nfabric-rollback)')]
        self.assertIn('${KOPS_ARGS[@]+"${KOPS_ARGS[@]}"}', step)
        self.assertIn('--ops-listen "127.0.0.1:$FABRIC_OPS_PORT" --ops-client-ca "$ROOT/pki/ops-ca.crt"', step)


class OpsSide(unittest.TestCase):
    def pools(self, *specs):
        mkops = load('mkops')
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / 'pools.json'
            mkops.pools(type('A', (), dict(out=str(out), logs_dir='/l', pool=list(specs))))
            return json.loads(out.read_text())

    def test_the_old_five_field_form_gives_what_it_gave(self):
        old = self.pools('in|ingress|/opt/a|127.0.0.1:9618|9446', 'wan|egress|/opt/w|127.0.0.1:9620|9444')
        new = self.pools('in|ingress|/opt/a|127.0.0.1:9618|9446|||', 'wan|egress|/opt/w|127.0.0.1:9620|9444|||')
        self.assertEqual(old, new)
        for pool in old:
            self.assertNotIn('keeper_ops', pool)
            self.assertNotIn('fabric_status', pool)

    def test_record_bodies_reaches_the_pool_list_only_when_it_is_off(self):
        pools = {p['name']: p for p in self.pools('in|ingress|/opt/a|127.0.0.1:9618|9446||||0', 'wan|egress|/opt/w|127.0.0.1:9620|9444||||1', 'sf|egress|/opt/s|127.0.0.1:9621|||||')}
        self.assertIs(pools['in']['record_bodies'], False)
        self.assertNotIn('record_bodies', pools['wan'])
        self.assertNotIn('record_bodies', pools['sf'])
        with self.assertRaises(AssertionError):
            self.pools('in|ingress|/opt/a|127.0.0.1:9618|9446||||2')

    def test_test_backends_reach_the_pool_list_of_an_ingress_pool_only(self):
        pools = {p['name']: p for p in self.pools('in|ingress|/opt/a|127.0.0.1:9618|9446|||||standin  echo standin', 'b|ingress|/opt/b|127.0.0.1:9619|9447|||||')}
        self.assertEqual(pools['in']['test_backends'], ['standin', 'echo'])
        self.assertNotIn('test_backends', pools['b'])
        with self.assertRaises(AssertionError):
            self.pools('sf|egress|/opt/s|127.0.0.1:9621||||||standin')

    def test_the_bodies_retention_is_passed_only_when_asked_and_never_longer_than_the_logs(self):
        done, plain = self.units()
        logd = plain['idp-gateway-ops-logd.service'] if 'idp-gateway-ops-logd.service' in plain else [v for k, v in plain.items() if 'logd' in k][0]
        self.assertNotIn('bodies', logd)
        done, with_ret = self.units('--bodies-retention-days', '7')
        self.assertEqual(done.returncode, 0, done.stderr)
        text_ = [v for k, v in with_ret.items() if 'logd' in k][0]
        self.assertIn('--retention-days 14 --max-size 5GiB --bodies-retention-days 7 --dir-mode 0750', text_)
        done, _ = self.units('--bodies-retention-days', '15')
        self.assertNotEqual(done.returncode, 0)
        for name in plain:  # the other units are untouched
            if 'logd' not in name:
                self.assertEqual(plain[name], with_ret[name])

    def test_keeper_ops_and_fabric_status_have_the_shape_the_console_reads(self):
        pools = {p['name']: p for p in self.pools('in|ingress|/opt/a|127.0.0.1:9618|9446|9651||', 'sf|egress|/opt/s|127.0.0.1:9621||9652||',
                                                  'wan|egress|/opt/w|127.0.0.1:9620|9444|9653|29111|fabric.wanbexpress.idp.test')}
        self.assertEqual(pools['in']['keeper_ops'], {'address': '127.0.0.1:9651', 'server_name': 'keeper-ops.idp.test', 'ca': '/opt/a/pki/ca.crt'})
        self.assertEqual(pools['sf']['keeper_ops']['address'], '127.0.0.1:9652')
        self.assertNotIn('fabric_status', pools['sf'])
        self.assertEqual(pools['wan']['fabric_status'], {'address': '127.0.0.1:29111', 'server_name': 'fabric.wanbexpress.idp.test', 'ca': '/opt/w/pki/ca.crt'})
        # 控制台自己的解析器（严格，不认识的键就拒绝）读得了它：用 Go 的 domain.ParsePools 核对一遍。
        go = shutil.which('go') or '/usr/local/go/bin/go'
        if os.access(go, os.X_OK):
            with tempfile.TemporaryDirectory() as tmp:
                (Path(tmp) / 'pools.json').write_text(json.dumps(list(pools.values())))
                test = R / 'internal/opsconsole/domain/zz_install_pools_test.go'
                test.write_text('package domain\nimport ("os";"testing")\nfunc TestInstallPools(t *testing.T) {\n raw, err := os.ReadFile(os.Getenv("POOLS"))\n if err != nil { t.Fatal(err) }\n'
                                ' ps, err := ParsePools(raw)\n if err != nil { t.Fatal(err) }\n if len(ps) != 3 || ps[0].KeeperOps == nil && ps[1].KeeperOps == nil { t.Fatal("no keeper_ops") }\n}\n')
                try:
                    done = subprocess.run([go, 'test', '-count=1', '-run', 'TestInstallPools', './internal/opsconsole/domain/'], cwd=R, capture_output=True, text=True,
                                          env=dict(os.environ, POOLS=str(Path(tmp) / 'pools.json')))
                finally:
                    test.unlink()
                self.assertEqual(done.returncode, 0, done.stdout + done.stderr)

    def test_an_ingress_pool_can_have_the_fabric_status_port(self):
        # 入口池也能接 gateway-fabric（ADR-0039）：控制台要看得到它，也据此不给回滚
        pools = self.pools('in|ingress|/opt/a|127.0.0.1:9618|9446||29112|fabric.ingress.idp.test')
        self.assertEqual(pools[0]['fabric_status'], {'address': '127.0.0.1:29112', 'server_name': 'fabric.ingress.idp.test', 'ca': '/opt/a/pki/ca.crt'})

    def test_refusals(self):
        mkops = load('mkops')
        for spec in ('in|ingress|/opt/a|127.0.0.1:9618|9446||9652|',              # 没有服务端证书的名字
                     'wan|egress|/opt/w|127.0.0.1:9620|9444||9652|',              # 没有服务端证书的名字
                     'wan|egress|/opt/w|127.0.0.1:9620|9444|abc||',
                     'wan|egress|/opt/w|127.0.0.1:9620|9444|1|2|3|4|5'):
            with self.assertRaises(AssertionError, msg=spec):
                self.pools(spec)

    def units(self, *extra):
        return OpsSide.units_with(self, *extra)

    @staticmethod
    def units_with(_self, *extra):
        with tempfile.TemporaryDirectory() as tmp:
            done = subprocess.run(['python3', '-I', str(R / 'deploy/install/install/mkops.py'), 'units', '--out-dir', tmp, '--root', '/opt/idp-gateway/ops',
                                   '--console-user', 'c', '--console-group', 'c', '--logd-user', 'l', '--logd-group', 'l', '--public-origin', 'https://gw.example',
                                   '--issuer', 'https://gk.example', '--audience', 'a', '--jwks-url', 'https://gk.example/jwks', '--console-listen', '127.0.0.1:19100',
                                   '--logd-listen', '127.0.0.1:5140', '--pools', 'a,b', '--retention-days', '14', '--max-size', '5GiB', *extra], capture_output=True, text=True)
            return done, {f.name: f.read_text() for f in Path(tmp).iterdir()}

    def test_the_callers_file_is_passed_only_when_asked(self):
        done, plain = self.units()
        self.assertEqual(done.returncode, 0, done.stderr)
        console = plain['idp-gateway-ops-console.service']
        self.assertNotIn('callers', console)
        self.assertIn('--console-audit /opt/idp-gateway/ops/console/console-audit.jsonl \\\n    --client-cert', console)
        done, with_file = self.units('--callers-file', '/opt/idp-gateway/ops/etc/callers.json')
        self.assertEqual(done.returncode, 0, done.stderr)
        words = exec_start(with_file['idp-gateway-ops-console.service'])
        self.assertEqual(words[words.index('--callers-file') + 1], '/opt/idp-gateway/ops/etc/callers.json')
        # 别的三个单元一字不差。
        for name in plain:
            if name != 'idp-gateway-ops-console.service':
                self.assertEqual(plain[name], with_file[name])
        self.assertEqual(with_file['idp-gateway-ops-console.service'].replace(' \\\n    --callers-file /opt/idp-gateway/ops/etc/callers.json', ''), console)
        self.assertNotEqual(self.units('--callers-file', 'relative.json')[0].returncode, 0)

    def test_the_real_console_parser_accepts_the_generated_arguments_and_a_missing_callers_file_is_not_a_start_error(self):
        binary = go_binary(self, 'gateway-console')
        _, units = self.units('--callers-file', '/nonexistent/callers.json')
        words = exec_start(units['idp-gateway-ops-console.service'])
        with tempfile.TemporaryDirectory() as tmp:
            (Path(tmp) / 'ui').mkdir()
            # 路径指到临时目录里不存在的文件：解析器不查路径，文件缺失也不挡启动（页面里是「读不到」）；之后在找 jwks 文件处才以 1 退出。
            words = [w.replace('/opt/idp-gateway/ops', tmp) for w in words]
            done = subprocess.run([str(binary), *words[1:]], capture_output=True, text=True, cwd=tmp, timeout=30)
            self.assertNotEqual(done.returncode, 2, done.stderr)
            self.assertNotIn('flag provided but not defined', done.stderr)

    def ops_status(self, tmp, sites):
        env = Path(tmp) / 'ops.env'
        env.write_text('\n'.join(f'{k}={v}' for k, v in dict(
            OPS_ROOT=tmp + '/ops', CONSOLE_USER='c', LOGD_USER='l', PUBLIC_ORIGIN='https://gw.example', ISSUER='https://gk.example', JWKS_URL='https://gk.example/jwks',
            AUDIENCE='a', OIDC_CLIENT_ID='x', OIDC_CLIENT_SECRET_FILE='/none', CONSOLE_LISTEN='127.0.0.1:19101', LOGIN_LISTEN='127.0.0.1:4181',
            LOGD_LISTEN='127.0.0.1:5141', LOG_RETENTION_DAYS='14', LOG_MAX_SIZE='5GiB', LOGIN_IMAGE='i@sha256:a', POOL_SITE_ENVS='"%s"' % ' '.join(sites)).items()) + '\n')
        return subprocess.run(['bash', str(R / 'deploy/install/install/install.sh'), str(env), 'ops-status'], capture_output=True, text=True, timeout=60)

    def site(self, tmp, name, **kw):
        site = dict(ROOT=f'/opt/{name}', POOL_NAME=f'idp-gateway-pool-{name}', KEEPER_METRICS_LISTEN='127.0.0.1:96%02d' % len(name), OPS_CA_FILE=tmp + '/ca.crt')
        site.update(kw)
        f = Path(tmp) / f'{name}.site.env'
        f.write_text(''.join("%s='%s'\n" % kv for kv in site.items() if kv[1] is not None))
        return str(f)

    def test_ops_reads_the_pool_keys_and_refuses_what_cannot_work(self):
        with tempfile.TemporaryDirectory() as tmp:
            Path(tmp, 'ca.crt').write_text('x\n')
            ok = self.ops_status(tmp, [self.site(tmp, 'aa', KEEPER_OPS_PORT='9651'), self.site(tmp, 'bbb', KEEPER_OPS_PORT='9652', FABRIC_OPS_PORT='29111',
                                                                                                FABRIC_SERVER_NAME='fabric.b.idp.test', OPS_AUTHZ_PORT='9641')])
            self.assertEqual(ok.returncode, 0, ok.stderr)
            same = self.ops_status(tmp, [self.site(tmp, 'aa', KEEPER_OPS_PORT='9651'), self.site(tmp, 'bbb', KEEPER_OPS_PORT='9651')])
            self.assertEqual(same.returncode, 2)
            self.assertIn('重复', same.stderr)
            noca = self.ops_status(tmp, [self.site(tmp, 'aa', KEEPER_OPS_PORT='9651', OPS_CA_FILE='')])
            self.assertEqual(noca.returncode, 2)
            self.assertIn('OPS_CA_FILE', noca.stderr)
            noname = self.ops_status(tmp, [self.site(tmp, 'aa', FABRIC_OPS_PORT='29111', OPS_AUTHZ_PORT='9641')])
            self.assertEqual(noname.returncode, 2)
            self.assertIn('FABRIC_SERVER_NAME', noname.stderr)
            # TEST_BACKENDS：对着池在用的规格核对，写错的名字不会悄悄没有标记；出站池不写
            Path(tmp, 'in/control').mkdir(parents=True)
            Path(tmp, 'in/control/ingress-spec.json').write_text('{"backends": [{"key": "standin"}, {"key": "myshop"}]}')
            inbound = dict(KIND='ingress', ROOT=tmp + '/in', LIMITER_ADMIN_PORT='9446')
            self.assertEqual(self.ops_status(tmp, [self.site(tmp, 'in', TEST_BACKENDS='standin', **inbound)]).returncode, 0)
            for kw, said in ((dict(inbound, TEST_BACKENDS='standin stadnin'), 'stadnin'), (dict(inbound, ROOT=tmp + '/none', TEST_BACKENDS='standin'), 'layout'),
                             (dict(TEST_BACKENDS='standin'), '出站池')):
                refused = self.ops_status(tmp, [self.site(tmp, 'in', **kw)])
                self.assertEqual(refused.returncode, 2, kw)
                self.assertIn(said, refused.stderr)
            Path(tmp, 'ops.env').write_text(Path(tmp, 'ops.env').read_text() + 'CALLERS_FILE=/etc/callers.json\n')
            bad = subprocess.run(['bash', str(R / 'deploy/install/install/install.sh'), str(Path(tmp, 'ops.env')), 'ops-status'], capture_output=True, text=True)
            self.assertEqual(bad.returncode, 2)
            self.assertIn('CALLERS_FILE', bad.stderr)


def systemd_words(unit, key='ExecStart'):
    """单元里某个 Key= 的命令行，按 systemd 的规则拆词：续行合并、空白分词、双引号成组、反斜杠转义、$$ 是 $、%% 是 %。"""
    m = re.search(rf'^{key}=(.*?)(?<!\\)\n', unit, re.M | re.S)
    line = re.sub(r'\\\n\s*', ' ', m.group(1))
    words, cur, quote, i, started = [], '', False, 0, False
    while i < len(line):
        c = line[i]
        if c == '\\' and i + 1 < len(line):
            cur += line[i + 1]; i += 2; started = True; continue
        if c == '"':
            quote = not quote; started = True
        elif c.isspace() and not quote:
            if started: words.append(cur); cur, started = '', False
        elif c in '$%' and line[i + 1:i + 2] == c:
            cur += c; i += 1; started = True
        else:
            cur += c; started = True
        i += 1
    assert not quote
    if started: words.append(cur)
    return words


GK_DIR = str(R / 'deploy/install/gk')
EXPORT = R / 'deploy/install/install/callers_export.py'
EXPORT_UNITS = ('idp-gateway-ops-callers-export.service', 'idp-gateway-ops-callers-export.timer')
SANDBOX_NAME = 'IDP Gateway 沙箱联调'  # 空格与非 ASCII：2026-12-16 宿主机上真的有的租户名
UNIT_OUT = '/opt/idp-gateway/ops/etc/callers.json'
ADMIN_KEY = 'test-admin-key-not-real'  # 替身 Gatekeeper 认的那一个


class CallersExport(unittest.TestCase):
    """每天的调用方名单导出（单元与包装脚本）。替身 Gatekeeper 在回环、随机端口；不访问任何外部域名。"""

    @classmethod
    def setUpClass(cls):
        sys.path.insert(0, GK_DIR)
        import test_onboard_client as stubs  # noqa: E402
        cls.stubs = stubs

    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp, True)
        (self.tmp / 'etc').mkdir()
        self.out = self.tmp / 'etc' / 'callers.json'
        self.key_file = self.tmp / 'gatekeeper.env'
        self.key_file.write_text('POSTGRES_PASSWORD=decoy-db-secret\nHYDRA_SECRET="decoy-hydra-secret"\nADMIN_API_KEY=' + ADMIN_KEY + '\nSESSION_SECRET=decoy-session-secret\n')
        self.key_file.chmod(0o600)
        self.stub = self.stubs.StubGatekeeper({'t-int': [self.stubs.client('c-b', 'Parcel app'), self.stubs.client('c-a', 'Billing')],
                                               't-ext': [self.stubs.client('c-x', 'Shop One 店')]})
        self.addCleanup(self.stub.close)

    TENANTS = f't-int={SANDBOX_NAME}:internal;t-ext=Shop: One, Ltd.:external'

    def unit_words(self, tenants=None, url=None, key_file=None):
        done, units = OpsSide.units_with(self, '--callers-file', UNIT_OUT,
                                         '--callers-export-admin-url', url or self.stub.url,
                                         '--callers-export-key-file', str(key_file or self.key_file),
                                         '--callers-export-tenants', tenants or self.TENANTS)
        self.assertEqual(done.returncode, 0, done.stderr)
        return units, systemd_words(units[EXPORT_UNITS[0]])

    def run_unit(self, words, key_file=None, extra_env=None):
        """用生成的 ExecStart 的词跑真的包装脚本（只把单元里的路径换成这里的）。"""
        self.assertEqual(words[:2], ['/usr/bin/python3', '-I'])
        words = [str(EXPORT) if w == '/opt/idp-gateway/ops/bin/callers_export.py' else str(self.out) if w == UNIT_OUT else w for w in words[2:]]
        env = dict(os.environ, **(extra_env or {}))
        return subprocess.run([sys.executable, '-I', *words], capture_output=True, text=True, timeout=60, env=env)

    # ---- 没有这几项就没有这两个单元，别的一字不差 ----

    def test_without_the_keys_there_are_no_export_units_and_nothing_else_changes(self):
        done, plain = OpsSide.units_with(self)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(sorted(plain), ['idp-gateway-ops-console.service', 'idp-gateway-ops-jwks.service', 'idp-gateway-ops-logd.service', 'idp-gateway-ops-login.service'])
        units, _ = self.unit_words()
        self.assertEqual(sorted(units), sorted(list(plain) + list(EXPORT_UNITS)))
        # 带 --callers-file 而不导出：控制台单元多一行，也没有导出单元。
        done, with_file = OpsSide.units_with(self, '--callers-file', UNIT_OUT)
        for name in plain:
            if name != 'idp-gateway-ops-console.service':
                self.assertEqual(plain[name], units[name])
                self.assertEqual(with_file[name], units[name])
        self.assertEqual(with_file['idp-gateway-ops-console.service'], units['idp-gateway-ops-console.service'])
        self.assertFalse(set(EXPORT_UNITS) & set(with_file))

    def test_a_half_written_set_of_keys_is_refused(self):
        for extra in (['--callers-export-admin-url', 'http://127.0.0.1:3000'],
                      ['--callers-export-key-file', '/root/x.env', '--callers-export-tenants', 'a=A:internal'],
                      ['--callers-export-admin-url', 'http://127.0.0.1:3000', '--callers-export-key-file', '/root/x.env', '--callers-export-tenants', 'a=A:internal']):  # 缺 --callers-file
            done, _ = OpsSide.units_with(self, *extra)
            self.assertNotEqual(done.returncode, 0, extra)

    def test_bad_values_are_refused(self):
        base = ['--callers-file', '/opt/idp-gateway/ops/etc/callers.json', '--callers-export-admin-url', 'http://127.0.0.1:3000', '--callers-export-key-file', '/root/x.env']
        for tenants in ('a=A:partner', 'a=A', '=A:internal', 'a b=A:internal', 'a=A:internal;a=B:external', 'a=A:internal;', 'a= A:internal', 'a=' + 'x' * 200 + ':internal'):
            done, _ = OpsSide.units_with(self, *base, '--callers-export-tenants', tenants)
            self.assertNotEqual(done.returncode, 0, tenants)
        for url in ('gk.idp.xyz', 'https://gk.idp.xyz/admin/api', 'ftp://x'):
            done, _ = OpsSide.units_with(self, *base[:2], '--callers-export-admin-url', url, *base[4:], '--callers-export-tenants', 'a=A:internal')
            self.assertNotEqual(done.returncode, 0, url)
        for key in ('relative.env', '/root/a b.env', '/root/a"b.env'):
            done, _ = OpsSide.units_with(self, *base[:4], '--callers-export-key-file', key, '--callers-export-tenants', 'a=A:internal')
            self.assertNotEqual(done.returncode, 0, key)

    # ---- 单元的样子 ----

    def test_the_service_is_hardened_and_never_loads_the_whole_key_file(self):
        units, words = self.unit_words()
        svc = units[EXPORT_UNITS[0]]
        lines = [l for l in svc.splitlines() if l and not l.startswith('#')]
        self.assertFalse([l for l in lines if l.startswith(('EnvironmentFile', 'Environment=', 'PassEnvironment', 'LoadCredential', 'SetCredential'))])
        for want in ('Type=oneshot', 'User=root', 'Group=c', 'UMask=0027', 'NoNewPrivileges=yes', 'ProtectSystem=strict', 'ProtectHome=tmpfs',
                     f'BindReadOnlyPaths={self.key_file}', 'ReadWritePaths=/opt/idp-gateway/ops/etc', 'PrivateTmp=yes', 'PrivateDevices=yes',
                     'RestrictAddressFamilies=AF_INET AF_INET6', 'CapabilityBoundingSet=', 'AmbientCapabilities=', 'MemoryDenyWriteExecute=yes',
                     'RestrictSUIDSGID=yes', 'IPAddressDeny=any', 'IPAddressAllow=localhost'):
            self.assertIn(want, lines)
        self.assertEqual([l for l in lines if l.startswith('ReadWritePaths=')], ['ReadWritePaths=/opt/idp-gateway/ops/etc'])
        # 只有一个文件被绑进来，没有绑它所在的目录。
        self.assertEqual([l for l in lines if l.startswith('Bind')], [f'BindReadOnlyPaths={self.key_file}'])
        self.assertFalse(re.search(r'^User=(?!root)', svc, re.M))

    def test_a_key_file_root_cannot_read_as_owner_gets_one_capability_and_a_smaller_filesystem(self):
        owner = 'uid 1002, mode 660'
        done, plain = OpsSide.units_with(self, '--callers-file', UNIT_OUT, '--callers-export-admin-url', 'http://127.0.0.1:3000',
                                         '--callers-export-key-file', '/root/idp/gk/.env', '--callers-export-tenants', 'a=A:internal')
        done, capped = OpsSide.units_with(self, '--callers-file', UNIT_OUT, '--callers-export-admin-url', 'http://127.0.0.1:3000',
                                          '--callers-export-key-file', '/root/idp/gk/.env', '--callers-export-tenants', 'a=A:internal', '--callers-export-key-owner', owner)
        self.assertEqual(done.returncode, 0, done.stderr)
        before, after = plain[EXPORT_UNITS[0]], capped[EXPORT_UNITS[0]]
        # 没有这一项：空集，与以前一字不差；有：恰好一项 capability，Ambient 仍是空的（root 起的服务不要它）。
        self.assertIn('\nCapabilityBoundingSet=\n', before)
        self.assertNotIn('CAP_', re.sub(r'#.*', '', before))
        lines = [l for l in after.splitlines() if l and not l.startswith('#')]
        self.assertEqual([l for l in lines if 'CAP_' in l], ['CapabilityBoundingSet=CAP_DAC_READ_SEARCH'])
        self.assertIn('AmbientCapabilities=', lines)
        self.assertIn('NoNewPrivileges=yes', lines)
        # 原因写在单元里；换了属主之后的结果也写了。
        self.assertIn(f'（{owner}）', after)
        self.assertIn('再跑一遍 ops', after)
        self.assertNotIn('uid 1002', before)
        # 为这项 capability 收小的东西：shocker 用的两个系统调用、其它池所在的目录、几个只有 root 读的系统文件。
        self.assertIn('SystemCallFilter=~open_by_handle_at name_to_handle_at', lines)
        self.assertIn('TemporaryFileSystem=/opt/idp-gateway:ro', lines)
        self.assertIn('BindReadOnlyPaths=/opt/idp-gateway/ops/bin', lines)
        self.assertIn('BindPaths=/opt/idp-gateway/ops/etc', lines)
        for d in ('/var', '/srv', '/mnt', '/media', '/boot'):
            self.assertIn(f'TemporaryFileSystem={d}:ro', lines)
        self.assertTrue([l for l in lines if l.startswith('InaccessiblePaths=') and '/etc/shadow' in l and '/etc/ssh' in l])
        # 别的一行都没有变：去掉新增的行，就是没有它时的单元。
        added = ('CapabilityBoundingSet=CAP_DAC_READ_SEARCH', 'SystemCallFilter=~open_by_handle_at name_to_handle_at', 'BindPaths=/opt/idp-gateway/ops/etc', 'BindReadOnlyPaths=/opt/idp-gateway/ops/bin')
        rest = [l for l in after.splitlines() if not (l in added or l.startswith(('TemporaryFileSystem=', 'InaccessiblePaths=', '# 密钥文件在 ops', '# 它换了属主')))]
        self.assertEqual(rest, [l for l in before.splitlines() if l != 'CapabilityBoundingSet='])
        # 路径在 /var 下的 OPS_ROOT 或密钥文件：那个目录不换成空的。
        done, under = OpsSide.units_with(self, '--callers-file', UNIT_OUT, '--callers-export-admin-url', 'http://127.0.0.1:3000',
                                         '--callers-export-key-file', '/srv/gk/.env', '--callers-export-tenants', 'a=A:internal', '--callers-export-key-owner', owner)
        self.assertNotIn('TemporaryFileSystem=/srv:ro', under[EXPORT_UNITS[0]])
        analyze = shutil.which('systemd-analyze')
        if analyze:
            with tempfile.TemporaryDirectory() as tmp:
                for name, text in capped.items():
                    (Path(tmp) / name).write_text(text)
                done = subprocess.run([analyze, 'verify', *[str(Path(tmp) / n) for n in EXPORT_UNITS]], capture_output=True, text=True)
                self.assertEqual((done.returncode, done.stderr), (0, ''), done.stdout)

    def test_a_remote_gatekeeper_is_not_pinned_to_loopback(self):
        units, _ = self.unit_words(url='https://gk.example.test')
        self.assertNotIn('IPAddress', units[EXPORT_UNITS[0]])

    def test_the_arguments_keep_names_with_spaces_quotes_and_dollar_signs_whole(self):
        awkward = f't-int={SANDBOX_NAME}:internal;t-ext=Shop "A" $5 100%: x\\y:external'
        _, words = self.unit_words(tenants=awkward)
        got = [words[i + 1] for i, w in enumerate(words) if w == '--tenant']
        self.assertEqual(got, [f't-int={SANDBOX_NAME}:internal', 't-ext=Shop "A" $5 100%: x\\y:external'])

    def test_the_timer_is_daily_with_a_random_delay_and_is_accepted_by_systemd(self):
        units, _ = self.unit_words()
        timer = units[EXPORT_UNITS[1]]
        self.assertIn('OnCalendar=*-*-* 04:20:00', timer)
        self.assertIn('RandomizedDelaySec=30min', timer)
        self.assertIn('Persistent=true', timer)
        self.assertIn('Unit=idp-gateway-ops-callers-export.service', timer)
        _, units2 = OpsSide.units_with(self, '--callers-file', UNIT_OUT, '--callers-export-admin-url', 'http://127.0.0.1:3000',
                                       '--callers-export-key-file', '/root/k.env', '--callers-export-tenants', 'a=A:internal', '--callers-export-oncalendar', 'Mon *-*-* 03:00:00')
        self.assertIn('OnCalendar=Mon *-*-* 03:00:00', units2[EXPORT_UNITS[1]])
        analyze = shutil.which('systemd-analyze')
        if not analyze:
            self.skipTest('systemd-analyze is not installed')
        with tempfile.TemporaryDirectory() as tmp:
            for name, text in units.items():
                (Path(tmp) / name).write_text(text)
            done = subprocess.run([analyze, 'verify', *[str(Path(tmp) / n) for n in EXPORT_UNITS]], capture_output=True, text=True)
            self.assertEqual((done.returncode, done.stderr), (0, ''), done.stdout)
            for cal in ('*-*-* 04:20:00', 'Mon *-*-* 03:00:00'):
                self.assertEqual(subprocess.run([analyze, 'calendar', cal], capture_output=True, text=True).returncode, 0, cal)

    # ---- 包装脚本，对着替身 Gatekeeper ----

    def test_a_run_writes_the_names_with_the_right_mode_and_leaks_nothing(self):
        _, words = self.unit_words()
        old = os.umask(0o077)
        try:
            done = self.run_unit(words, extra_env={'HYDRA_SECRET': 'decoy-in-parent-env'})
        finally:
            os.umask(old)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertEqual(stat.S_IMODE(self.out.stat().st_mode), 0o640)
        doc = json.loads(self.out.read_text(encoding='utf-8'))
        self.assertEqual([(c['subject'], c['tenant_name'], c['kind']) for c in doc['callers']],
                         [('c-a', SANDBOX_NAME, 'internal'), ('c-b', SANDBOX_NAME, 'internal'), ('c-x', 'Shop: One, Ltd.', 'external')])
        self.assertEqual(sorted(p.name for p in self.out.parent.iterdir()), ['callers.json'])
        # 只读 Gatekeeper，用的是文件里那一行的密钥。
        self.assertTrue(self.stub.requests and all(m == 'GET' for m, _, _ in self.stub.requests), self.stub.requests)
        self.assertTrue(all(k == ADMIN_KEY for _, _, k in self.stub.requests))
        # 密钥和那个文件里别的行，既不在输出里，也不在名单里。
        seen = done.stdout + done.stderr + self.out.read_text(encoding='utf-8')
        for secret in (ADMIN_KEY, 'decoy-db-secret', 'decoy-hydra-secret', 'decoy-session-secret'):
            self.assertNotIn(secret, seen)

    def test_the_child_gets_only_the_one_key_in_its_environment(self):
        # 包装脚本旁边放一个假的 onboard_client.py：把自己的环境写下来，并故意把密钥打印出来（输出里的密钥要被抹掉）。
        bin_dir = self.tmp / 'bin'; bin_dir.mkdir()
        shutil.copy(EXPORT, bin_dir / 'callers_export.py')
        (bin_dir / 'onboard_client.py').write_text(
            'import json, os, sys\njson.dump({"env": dict(os.environ), "argv": sys.argv[1:]}, open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "seen.json"), "w"))\n'
            'print("key is " + os.environ["ADMIN_API_KEY"])\n')
        _, words = self.unit_words()
        words = [str(bin_dir / 'callers_export.py') if w.endswith('/callers_export.py') else str(self.out) if w == UNIT_OUT else w for w in words[2:]]
        env = dict(os.environ, HYDRA_SECRET='decoy-in-parent-env', POSTGRES_PASSWORD='decoy-in-parent-env')
        done = subprocess.run([sys.executable, '-I', *words], capture_output=True, text=True, env=env, timeout=60)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertNotIn(ADMIN_KEY, done.stdout + done.stderr)
        self.assertIn('key is ***', done.stdout)
        seen = json.loads((bin_dir / 'seen.json').read_text())
        # LC_CTYPE 是 python 自己在 C 语言环境下补的（PEP 538），不是我们给的。
        self.assertEqual(sorted(set(seen['env']) - {'LC_CTYPE'}), ['ADMIN_API_KEY', 'PATH'])
        self.assertEqual(seen['env']['ADMIN_API_KEY'], ADMIN_KEY)
        self.assertNotIn(ADMIN_KEY, ' '.join(seen['argv']))

    def test_the_key_line_may_be_quoted_exported_or_come_last(self):
        _, words = self.unit_words()
        for text in (f"ADMIN_API_KEY='{ADMIN_KEY}'\n", f'ADMIN_API_KEY="{ADMIN_KEY}"\n', f'export ADMIN_API_KEY={ADMIN_KEY}\n', f'ADMIN_API_KEY=old\n  ADMIN_API_KEY = {ADMIN_KEY}  \n',
                     f'# ADMIN_API_KEY=commented\nX=1\nADMIN_API_KEY={ADMIN_KEY}'):
            self.key_file.write_text(text)
            done = self.run_unit(words)
            self.assertEqual(done.returncode, 0, (text, done.stdout, done.stderr))

    def test_a_second_run_with_unchanged_content_still_gives_the_console_something_new_to_read(self):
        # 控制台按文件的大小、修改时间和 inode 判断变没变：每次导出是新文件（改名换进去），generated_at 也变，所以不会因为内容一样而被当成没变。
        _, words = self.unit_words()
        self.assertEqual(self.run_unit(words).returncode, 0)
        first, first_ino, first_doc = self.out.stat(), self.out.stat().st_ino, json.loads(self.out.read_text(encoding='utf-8'))
        time.sleep(1.1)
        self.assertEqual(self.run_unit(words).returncode, 0)
        second_doc = json.loads(self.out.read_text(encoding='utf-8'))
        self.assertNotEqual(first_doc['generated_at'], second_doc['generated_at'])
        self.assertEqual(first_doc['callers'], second_doc['callers'])
        self.assertNotEqual((first_ino, first.st_mtime_ns), (self.out.stat().st_ino, self.out.stat().st_mtime_ns))

    def assert_failed_with_old_file_intact(self, done, code, why):
        self.assertEqual(done.returncode, code, done.stdout + done.stderr)
        out = done.stdout + done.stderr
        self.assertIn(why, out)
        self.assertIn('the names file is unchanged', out)
        for secret in (ADMIN_KEY, 'decoy-db-secret', 'decoy-hydra-secret', 'decoy-session-secret'):
            self.assertNotIn(secret, out)
        self.assertEqual(self.out.read_text(), 'OLD')
        self.assertEqual(sorted(p.name for p in self.out.parent.iterdir()), ['callers.json'])

    def test_failures_exit_non_zero_with_a_reason_and_leave_the_old_names(self):
        self.out.write_text('OLD')
        _, words = self.unit_words()
        self.key_file.write_text('POSTGRES_PASSWORD=decoy-db-secret\nHYDRA_SECRET="decoy-hydra-secret"\n')
        self.assert_failed_with_old_file_intact(self.run_unit(words), 2, 'no ADMIN_API_KEY= line')
        for empty in ('ADMIN_API_KEY=\n', 'ADMIN_API_KEY=""\n', "ADMIN_API_KEY=''\n", 'ADMIN_API_KEY=   \n'):
            self.key_file.write_text(empty + 'SESSION_SECRET=decoy-session-secret\n')
            self.assert_failed_with_old_file_intact(self.run_unit(words), 2, 'is empty')
        self.key_file.unlink()
        self.assert_failed_with_old_file_intact(self.run_unit(words), 2, 'cannot read the key file')
        self.key_file.write_text(f'ADMIN_API_KEY={ADMIN_KEY}-wrong\nHYDRA_SECRET="decoy-hydra-secret"\n')  # Gatekeeper 拒绝这个密钥
        done = self.run_unit(words)
        self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
        self.assertNotIn(ADMIN_KEY + '-wrong', done.stdout + done.stderr)
        self.assertEqual(self.out.read_text(), 'OLD')

    def test_gatekeeper_unreachable_and_a_tenant_that_does_not_exist(self):
        self.out.write_text('OLD')
        units, words = self.unit_words()
        self.stub.close()  # 连不上
        done = self.run_unit(words)
        self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
        self.assertIn('失败', done.stdout)
        self.assertIn('the names file is unchanged', done.stdout)
        self.assertNotIn(ADMIN_KEY, done.stdout + done.stderr)
        self.assertEqual(self.out.read_text(), 'OLD')
        live = self.stubs.StubGatekeeper({'t-int': [self.stubs.client('c-a', 'Billing')]})
        self.addCleanup(live.close)
        _, words = self.unit_words(url=live.url, tenants=f't-int={SANDBOX_NAME}:internal;ghost=Ghost:external')
        done = self.run_unit(words)
        self.assertEqual(done.returncode, 2, done.stdout + done.stderr)
        self.assertIn('拒绝', done.stdout)
        self.assertIn('the names file is unchanged', done.stdout)
        self.assertEqual(self.out.read_text(), 'OLD')
        self.assertEqual(sorted(p.name for p in self.out.parent.iterdir()), ['callers.json'])

    # ---- ops 一步（install.sh <ops.env> ops）----

    def test_the_ops_step_installs_the_scripts_and_units_only_when_the_keys_are_there(self):
        users = (getpass.getuser(), 'nobody')
        try:
            import pwd; [pwd.getpwnam(u) for u in users]
        except KeyError:
            self.skipTest('needs the accounts of the current user and nobody')
        if not shutil.which('openssl'):
            self.skipTest('openssl is not installed')
        bundle = self.tmp / 'bundle'
        shutil.copytree(R / 'deploy/install/install', bundle / 'install')
        shutil.copytree(R / 'deploy/install/gk', bundle / 'gk')
        for rel in ('ops/bin/gateway-console', 'ops/bin/gateway-logd', 'bin/gateway-control'):
            (bundle / rel).parent.mkdir(parents=True, exist_ok=True); (bundle / rel).write_text('x'); (bundle / rel).chmod(0o755)
        (bundle / 'ops/ui').mkdir(parents=True); (bundle / 'ops/ui/index.html').write_text('x')
        shutil.copytree(R / 'deploy/install/compose', bundle / 'ops/compose', ignore=lambda d, names: [n for n in names if not n.startswith('oauth2-proxy')])
        (self.tmp / 'pool/pki').mkdir(parents=True); (self.tmp / 'pool/pki/ca.crt').write_text('x')
        site = self.tmp / 'aa.site.env'
        site.write_text(f"ROOT='{self.tmp}/pool'\nPOOL_NAME='idp-gateway-pool-aa'\nOPS_CA_FILE='{self.tmp}/ops/ca/ca.crt'\nKEEPER_METRICS_LISTEN='127.0.0.1:9601'\n")
        secret = self.tmp / 'oidc.secret'; secret.write_text('s'); secret.chmod(0o600)
        base = dict(OPS_ROOT=f'{self.tmp}/ops', CONSOLE_USER=users[0], LOGD_USER=users[1], PUBLIC_ORIGIN='https://gw.example', ISSUER='https://gk.example',
                    JWKS_URL='https://gk.example/jwks', AUDIENCE='a', OIDC_CLIENT_ID='x', OIDC_CLIENT_SECRET_FILE=str(secret), CONSOLE_LISTEN='127.0.0.1:19101',
                    LOGIN_LISTEN='127.0.0.1:4181', LOGD_LISTEN='127.0.0.1:5141', LOG_RETENTION_DAYS='14', LOG_MAX_SIZE='5GiB', LOGIN_IMAGE='i@sha256:a', POOL_SITE_ENVS=str(site),
                    CALLERS_FILE=f'{self.tmp}/ops/etc/callers.json')
        export = dict(CALLERS_EXPORT_ADMIN_URL='http://127.0.0.1:3000', CALLERS_EXPORT_KEY_FILE='/root/idp/idp-gatekeeper/deploy/compose/.env',
                      CALLERS_EXPORT_TENANTS=self.TENANTS)

        def ops(**extra):
            env_file = self.tmp / 'ops.env'
            env_file.write_text(''.join("%s='%s'\n" % kv for kv in {**base, **extra}.items()))
            return subprocess.run(['bash', str(bundle / 'install/install.sh'), str(env_file), 'ops'], capture_output=True, text=True, timeout=120)

        units_dir, bin_dir = self.tmp / 'ops/units', self.tmp / 'ops/bin'
        done = ops()
        self.assertEqual(done.returncode, 0, done.stderr)
        plain = {p.name: p.read_bytes() for p in units_dir.iterdir()}
        self.assertFalse(set(EXPORT_UNITS) & set(plain))
        self.assertFalse((bin_dir / 'callers_export.py').exists() or (bin_dir / 'onboard_client.py').exists())
        done = ops(**export, CALLERS_EXPORT_ONCALENDAR='*-*-* 05:05:00')
        self.assertEqual(done.returncode, 0, done.stderr)
        with_export = {p.name: p.read_bytes() for p in units_dir.iterdir()}
        self.assertEqual(sorted(with_export), sorted(list(plain) + list(EXPORT_UNITS)))
        for name in plain:
            self.assertEqual(plain[name], with_export[name], name)
        self.assertIn(b'OnCalendar=*-*-* 05:05:00', with_export[EXPORT_UNITS[1]])
        for name in ('callers_export.py', 'onboard_client.py'):
            self.assertEqual(stat.S_IMODE((bin_dir / name).stat().st_mode), 0o755)
        words = systemd_words(with_export[EXPORT_UNITS[0]].decode())
        self.assertEqual([words[i + 1] for i, w in enumerate(words) if w == '--tenant'], [f't-int={SANDBOX_NAME}:internal', 't-ext=Shop: One, Ltd.:external'])
        self.assertEqual(words[words.index('--out') + 1], f'{self.tmp}/ops/etc/callers.json')
        # 单元里的命令行：包装脚本装在 $OPS_ROOT/bin 里，它旁边就是 onboard_client.py，换到本机的替身上跑得通。
        self.assertEqual(words[2], f'{self.tmp}/ops/bin/callers_export.py')
        self.key_file.write_text(f'ADMIN_API_KEY={ADMIN_KEY}\n')
        words[words.index('--key-file') + 1] = str(self.key_file)
        words[words.index('--admin-url') + 1] = self.stub.url
        done = subprocess.run([sys.executable, '-I', *words[2:]], capture_output=True, text=True, timeout=60)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertEqual(stat.S_IMODE(Path(words[words.index('--out') + 1]).stat().st_mode), 0o640)
        # 密钥文件在 ops 这一步看来 root 不能以属主身份读它（不属 root，或属主没有读权限）：多一项 capability，原因写在单元里；root 的 0600 文件：空集。
        self.assertNotIn(b'CAP_', re.sub(rb'#[^\n]*', b'', with_export[EXPORT_UNITS[0]]))  # 上面那个密钥文件在这台机器上不存在：不加
        mine = self.tmp / 'owned-by-me.env'; mine.write_text('ADMIN_API_KEY=x\n'); mine.chmod(0o600)
        done = ops(**{**export, 'CALLERS_EXPORT_KEY_FILE': str(mine)})
        self.assertEqual(done.returncode, 0, done.stderr)
        svc = (units_dir / EXPORT_UNITS[0]).read_text()
        if os.getuid() == 0:
            self.assertIn('\nCapabilityBoundingSet=\n', svc)
        else:
            self.assertIn('\nCapabilityBoundingSet=CAP_DAC_READ_SEARCH\n', svc)
            self.assertIn(f'（uid {os.getuid()}, mode 600）', svc)
            self.assertIn('CAP_DAC_READ_SEARCH', done.stderr)
        mine.chmod(0o000)
        done = ops(**{**export, 'CALLERS_EXPORT_KEY_FILE': str(mine)})
        self.assertIn('\nCapabilityBoundingSet=CAP_DAC_READ_SEARCH\n', (units_dir / EXPORT_UNITS[0]).read_text())
        mine.chmod(0o600)
        # 写了一部分、或没有 CALLERS_FILE：拒绝，不生成。
        for extra in ({'CALLERS_EXPORT_ADMIN_URL': 'http://127.0.0.1:3000'}, {**export, 'CALLERS_FILE': ''}, {**export, 'CALLERS_EXPORT_TENANTS': ''}):
            bad = ops(**extra)
            self.assertEqual(bad.returncode, 2, extra)
            self.assertIn('ops.env', bad.stderr)
        bad = ops(**{**export, 'CALLERS_EXPORT_TENANTS': 'a=A:partner'})
        self.assertNotEqual(bad.returncode, 0)

    def test_the_bundle_carries_the_wrapper_and_the_example_documents_the_keys(self):
        self.assertIn('install/install', text('deploy/install/make-bundle.sh'))
        example = text('deploy/install/ops.env.example')
        for name in ('CALLERS_EXPORT_ADMIN_URL', 'CALLERS_EXPORT_KEY_FILE', 'CALLERS_EXPORT_TENANTS', 'CALLERS_EXPORT_ONCALENDAR'):
            self.assertIn(name, example)
        # 例子里写的值，一旦取消注释就能被生成器接受。
        live = {m.group(1): m.group(2) for m in re.finditer(r"^#(CALLERS_EXPORT_[A-Z_]+)=(.*)$", example, re.M)}
        self.assertEqual(set(live), {'CALLERS_EXPORT_ADMIN_URL', 'CALLERS_EXPORT_KEY_FILE', 'CALLERS_EXPORT_TENANTS', 'CALLERS_EXPORT_ONCALENDAR'})
        shell = subprocess.run(['bash', '-c', '. /dev/stdin; printf "%s\\n" "$CALLERS_EXPORT_ADMIN_URL" "$CALLERS_EXPORT_KEY_FILE" "$CALLERS_EXPORT_TENANTS" "$CALLERS_EXPORT_ONCALENDAR"'],
                               input='\n'.join(f'{k}={v}' for k, v in live.items()), capture_output=True, text=True)
        url, key, tenants, oncal = shell.stdout.split('\n')[:4]
        done, units = OpsSide.units_with(self, '--callers-file', '/opt/idp-gateway/ops/etc/callers.json', '--callers-export-admin-url', url, '--callers-export-key-file', key,
                                         '--callers-export-tenants', tenants, '--callers-export-oncalendar', oncal)
        self.assertEqual(done.returncode, 0, done.stderr)


class Proxies(unittest.TestCase):
    def test_the_rollback_path_is_the_consoles_and_is_nested_so_the_parent_location_still_applies(self):
        conf = text('deploy/install/nginx-ops-location.example.conf')
        route = re.search(r'h\.routes\["(/v1/pools/rollback)"\]', text('internal/opsconsole/adapters/httpapi/poolrollback.go')).group(1)
        base = re.search(r'--base-path (/\w+)', text('deploy/install/install/mkops.py')).group(1)
        m = re.search(r'\n    location = (\S+) \{\n(.*?)\n    \}', conf, re.S)
        self.assertEqual(m.group(1), base + route)
        # 嵌套在 ^~ /ops/ 里（缩进四格），不是并列的 location：并列的要把 add_header、cookie、头、超时整套抄一遍。
        self.assertLess(conf.index('location ^~ /ops/ {'), m.start())
        body = m.group(2)
        self.assertNotIn('add_header', body)
        self.assertIn('proxy_pass http://127.0.0.1:4180;', body)
        self.assertEqual(re.findall(r'proxy_read_timeout (\d+)s', body), ['130'])
        # 建客户账号的那一段（ADR-0044）是同一个写法，只有路径不同
        other = re.search(r'h\.routes\["(/v1/onboarding/clients)"\]', text('internal/opsconsole/adapters/httpapi/onboarding.go')).group(1)
        twin = m.group(0).replace(base + route, base + other)
        self.assertEqual(conf.count(twin), 1)
        self.assertEqual(re.findall(r'proxy_read_timeout (\d+)s', conf.replace(m.group(0), '').replace(twin, '')), ['15'])
        self.assertEqual(conf.count('location = '), 4)   # 另外两个是首页和 /ops 到 /ops/ 的跳转

    def test_the_bare_domain_and_ops_without_a_slash_lead_to_the_console(self):
        conf = text('deploy/install/nginx-ops-location.example.conf')
        self.assertRegex(conf, r'\nlocation = / \{\n    return 302 /ops/;\n\}\n')
        self.assertRegex(conf, r'\nlocation = /ops \{\n    return 301 /ops/;\n\}\n')

    def test_the_three_timeouts_nest_from_the_inside_out(self):
        console = int(re.search(r'DefaultRollbackTimeout = (\d+) \* time.Second', text('internal/opsconsole/adapters/httpapi/poolrollback.go')).group(1))
        keeper = re.search(r'DefaultRollbackTimeout = (\d+) \* time.Second', text('internal/gatewayconfig/adapters/opsapi/rollback.go'))
        proxy = int(re.search(r'^      timeout: (\d+)s$', text('deploy/install/compose/oauth2-proxy.yaml'), re.M).group(1))
        nginx = int(re.search(r'location = /ops/v1/pools/rollback \{\n\s+proxy_read_timeout (\d+)s', text('deploy/install/nginx-ops-location.example.conf')).group(1))
        self.assertEqual(console, 100)
        if keeper:
            self.assertLess(int(keeper.group(1)), console)
        self.assertLess(console, proxy)
        self.assertLess(proxy, nginx)
        self.assertEqual(yaml.safe_load(text('deploy/install/compose/oauth2-proxy.yaml').replace('${', '').replace('}', ''))['upstreamConfig']['upstreams'][0]['timeout'], f'{proxy}s')


    def test_creating_a_customer_gives_up_from_the_inside_out(self):
        console = int(re.search(r'onboardTimeout = (\d+) \* time.Second', text('cmd/gateway-console/main.go')).group(1))
        write = int(re.search(r'onboardingTimeout = (\d+) \* time.Second', text('internal/opsconsole/adapters/httpapi/onboarding.go')).group(1))
        proxy = int(re.search(r'^      timeout: (\d+)s$', text('deploy/install/compose/oauth2-proxy.yaml'), re.M).group(1))
        nginx = int(re.search(r'location = /ops/v1/onboarding/clients \{\n\s+proxy_read_timeout (\d+)s', text('deploy/install/nginx-ops-location.example.conf')).group(1))
        self.assertEqual(sorted({console, write, proxy, nginx}), [console, write, proxy, nginx])


class BodiesUpgrade(unittest.TestCase):
    """The upgrade to the ADR-0033 build (deploy/install/README.md, "从 8d9bd01 的包升级到这一版"): what it needs from the scripts, pinned to the code."""

    def test_the_logd_unit_needs_no_new_flag(self):
        # The upgrade swaps the binary and restarts the unit; the unit the scripts generate must be the one the host already has. The new
        # flag --body-buffer-limit has the gateway's own default, and nothing the compiler writes changes that limit.
        done = OpsSide.units(self)
        self.assertEqual(done[0].returncode, 0, done[0].stderr)
        words = exec_start(done[1]['idp-gateway-ops-logd.service'])
        flags = [w for w in words if w.startswith('--')]
        self.assertEqual(flags, ['--listen', '--dir', '--pools', '--retention-days', '--max-size', '--dir-mode', '--file-mode'])
        main = text('cmd/gateway-logd/main.go')
        self.assertRegex(main, r'"body-buffer-limit", domain\.DefaultBodyBufferLimit')
        self.assertIn('DefaultBodyBufferLimit = 2 << 20', text('internal/gatewaylogs/domain/bodies.go'))
        for path in Path(R / 'internal/routecompile/domain').glob('*.go'):
            if not path.name.endswith('_test.go'):
                self.assertNotIn('maxBufferSize', path.read_text(), f'{path.name} sets the gateway buffer: logd\'s default would be wrong')
        for name in ('wanbexpress', 'sfintl'):
            self.assertNotIn('maxBufferSize', text(f'deploy/providers/{name}/agentgateway.yaml'))

    def test_the_bodies_file_lands_where_the_unit_lets_logd_write_and_the_console_read(self):
        # <pool>/<day>.bodies.jsonl is made by logd in the same directory, with the same --file-mode, as the day file: the unit's one writable
        # path, setgid, group of the console. The old logd's store counts only the files it knows (checked against 8d9bd01 by hand, see README);
        # the new one counts this one into --max-size.
        done = OpsSide.units(self)
        unit = done[1]['idp-gateway-ops-logd.service']
        self.assertIn('ReadWritePaths=/opt/idp-gateway/ops/logs', unit)
        self.assertIn('--dir-mode 0750 --file-mode 0640', unit)
        self.assertIn('UMask=0027', unit)
        store = text('internal/gatewaylogs/adapters/filestore/store.go')
        self.assertIn('bodiesExt = ".bodies.jsonl"', store)

    def test_udpcheck_sees_what_a_loopback_does_and_does_not_carry(self):
        # ::1 on a normal machine carries 16.5 KB datagrams; a size no UDP datagram can have must fail with exit 1 (so a lost datagram is not read as ok).
        check = R / 'deploy/install/install/udpcheck.py'
        ok = subprocess.run(['python3', '-I', str(check), '--host', '::1', '--sizes', '1472,16000,16500'], capture_output=True, text=True)
        self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)
        self.assertIn('every size arrived whole', ok.stdout)
        bad = subprocess.run(['python3', '-I', str(check), '--host', '::1', '--sizes', '1472,70000'], capture_output=True, text=True)
        self.assertEqual(bad.returncode, 1, bad.stdout)
        self.assertIn('FAILED for [70000]', bad.stdout)
        self.assertIn('find "$D/install/install" -maxdepth 1 -type f -exec cp', text('deploy/install/make-bundle.sh'), 'the bundle must carry install/udpcheck.py')


class OTLPInstall(unittest.TestCase):
    """ADR-0033 工作包 4：OTLP 通道在安装脚本里的样子。"""
    INSTALL, FABRIC = SiteChecks.INSTALL, SiteChecks.FABRIC
    run_install, passes, refused = SiteChecks.run_install, SiteChecks.passes, SiteChecks.refused

    def test_the_keys_and_their_refusals(self):
        self.passes(LOGD_ADDR='127.0.0.1:5140', OTLP_ADDR='172.17.0.1:4318')
        self.passes()  # 不写就什么都不变
        self.refused('OTLP_ADDR 要同时写 LOGD_ADDR', OTLP_ADDR='172.17.0.1:4318')
        self.refused('OTLP_ADDR 写成 IPv4:端口', LOGD_ADDR='127.0.0.1:5140', OTLP_ADDR='logd.example:4318')
        self.refused('不能是回环', LOGD_ADDR='127.0.0.1:5140', OTLP_ADDR='127.0.0.1:4318')
        self.refused('不能是回环', LOGD_ADDR='127.0.0.1:5140', OTLP_ADDR='0.0.0.0:4318')

    def test_an_otlp_pool_swaps_the_gateways_log_driver_and_keeps_the_other_services_on_syslog(self):
        text_ = text('deploy/install/install/install.sh')
        self.assertIn('GWLOG=logging-otlp.yml', text_)
        self.assertIn('GWLOG=logging-otlp-none.yml', text_)
        self.assertIn('TUNE=otlp-env.yml', text_)
        self.assertIn('${OTLP_STDOUT:-syslog}', text_)
        env = yaml.safe_load(text('deploy/install/compose/otlp-env.yml'))['services']['agentgateway']['environment']
        self.assertEqual(env, {'OTEL_BLRP_MAX_EXPORT_BATCH_SIZE': '4', 'OTEL_BLRP_SCHEDULE_DELAY': '200', 'OTEL_BLRP_MAX_QUEUE_SIZE': '128'})
        otlp = yaml.safe_load(text('deploy/install/compose/logging-otlp.yml'))
        self.assertEqual(set(otlp['services']), {'agentgateway'})
        self.assertEqual(otlp['services']['agentgateway']['logging']['driver'], 'local')
        self.assertEqual(otlp['services']['agentgateway']['logging']['options'], {'max-size': '1m', 'max-file': '2'})
        syslog = yaml.safe_load(text('deploy/install/compose/logging.yml'))
        self.assertEqual(syslog['services']['agentgateway']['logging']['driver'], 'syslog')
        for name in ('logging-limiter.yml', 'logging-authz.yml'):
            self.assertEqual(yaml.safe_load(text(f'deploy/install/compose/{name}')) ['services'].popitem()[1]['logging']['driver'], 'syslog')
        self.assertIn('logging-otlp.yml', text('deploy/install/make-bundle.sh'))

    def test_start_publishes_the_otlp_config_before_the_gateway_gets_the_local_driver(self):
        # No moment may have the local log driver and a live configuration without otlp: that is a pool with no request records at all
        # (the host's ingress pool, 2026-12-10). So when the running gateway has no otlp block, start keeps the container (--no-recreate), publishes
        # (set -e stops there if the publish fails) and only the final `compose up -d` recreates it.
        sh = text('deploy/install/install/install.sh')
        guard = sh.index("grep -Eq '^ +otlp:' \"$ROOT/pool/config/config.yaml\"")
        keep = sh.index('compose up -d --no-recreate agentgateway')
        first_up = sh.index('compose up -d $GW_UP')
        publish = sh.index('publish_snapshot "${NOTE:-install}"')
        final_up = sh.index('\n  compose up -d\n', publish)
        self.assertTrue(guard < keep < first_up < publish < final_up)
        self.assertIn('set -euo pipefail', sh)
        self.assertIn("grep -Eq '^ +otlp:' $ROOT/pool/config/config.yaml", text('deploy/install/README.md'))

    def test_the_logd_unit_gets_the_listener_only_when_asked(self):
        plain = OpsSide.units(self)[1]['idp-gateway-ops-logd.service']
        self.assertNotIn('otlp', plain)
        with tempfile.TemporaryDirectory() as tmp:
            done = subprocess.run(['python3', '-I', str(R / 'deploy/install/install/mkops.py'), 'units', '--out-dir', tmp, '--root', '/opt/idp-gateway/ops',
                                   '--console-user', 'c', '--console-group', 'c', '--logd-user', 'l', '--logd-group', 'l', '--public-origin', 'https://gw.example',
                                   '--issuer', 'https://gk.example', '--audience', 'a', '--jwks-url', 'https://gk.example/jwks', '--console-listen', '127.0.0.1:19100',
                                   '--logd-listen', '127.0.0.1:5140', '--pools', 'a,b', '--retention-days', '14', '--max-size', '5GiB',
                                   '--otlp-listen', '172.17.0.1:4318', '--otlp-tokens-file', '/opt/idp-gateway/ops/otlp/tokens'], capture_output=True, text=True)
            self.assertEqual(done.returncode, 0, done.stderr)
            unit = (Path(tmp) / 'idp-gateway-ops-logd.service').read_text()
        words = exec_start(unit)
        self.assertEqual(words[words.index('--otlp-listen') + 1], '172.17.0.1:4318')
        self.assertEqual(words[words.index('--otlp-tokens-file') + 1], '/opt/idp-gateway/ops/otlp/tokens')
        self.assertIn('After=network.target docker.service', unit)
        self.assertEqual(unit.replace(' \\\n    --otlp-listen 172.17.0.1:4318 --otlp-tokens-file /opt/idp-gateway/ops/otlp/tokens', '').replace('After=network.target docker.service', 'After=network.target'), plain)
        for bad in ('0.0.0.0:4318', '127.0.0.1:4318', 'logd:4318'):
            with tempfile.TemporaryDirectory() as tmp:
                done = subprocess.run(['python3', '-I', str(R / 'deploy/install/install/mkops.py'), 'units', '--out-dir', tmp, '--root', '/opt/x', '--console-user', 'c', '--console-group', 'c',
                                       '--logd-user', 'l', '--logd-group', 'l', '--public-origin', 'https://g', '--issuer', 'https://k', '--audience', 'a', '--jwks-url', 'https://k/j',
                                       '--console-listen', '127.0.0.1:1', '--logd-listen', '127.0.0.1:5140', '--pools', 'a', '--retention-days', '14', '--max-size', '5GiB',
                                       '--otlp-listen', bad, '--otlp-tokens-file', '/opt/x/t'], capture_output=True, text=True)
                self.assertNotEqual(done.returncode, 0, bad)

    def test_mkotlp_makes_the_specs_and_the_token(self):
        mk = str(R / 'deploy/install/install/mkotlp.py')
        with tempfile.TemporaryDirectory() as t:
            tok = Path(t) / 'tok'
            subprocess.run(['python3', '-I', mk, 'token', str(tok)], check=True)
            first = tok.read_text()
            subprocess.run(['python3', '-I', mk, 'token', str(tok)], check=True)
            self.assertEqual(tok.read_text(), first, 'an existing token is not replaced')
            self.assertEqual(oct(tok.stat().st_mode & 0o777), '0o600')
            spec = Path(t) / 'spec.json'
            spec.write_text(json.dumps({'pool': {'name': 'x'}}))
            subprocess.run(['python3', '-I', mk, 'ingress-spec', str(spec), str(Path(t) / 'out.json'), '--addr', '172.17.0.1:4318', '--pool', 'ingress', '--token-file', str(tok)], check=True)
            out = json.loads((Path(t) / 'out.json').read_text())
            self.assertEqual(out['pool']['bodies_otlp'], {'host': '172.17.0.1:4318', 'path': '/otlp/ingress/' + first.strip()})
            self.assertEqual(json.loads(spec.read_text()), {'pool': {'name': 'x'}}, 'the operator\'s spec is not touched')
            spec.write_text((R / 'deploy/providers/wanbexpress/compile-spec.json').read_text())
            subprocess.run(['python3', '-I', mk, 'egress-spec', str(spec), str(Path(t) / 'e.json'), '--issuer', 'https://issuer.example/x', '--caller-host', 'c.example.org',
                            '--addr', '172.17.0.1:4318', '--pool', 'wanbexpress', '--token-file', str(tok)], check=True)
            e = json.loads((Path(t) / 'e.json').read_text())
            self.assertEqual((e['pool']['jwt_issuer'], e['pool']['caller_hostname']), ('https://issuer.example/x', 'c.example.org'))
            bad = subprocess.run(['python3', '-I', mk, 'ingress-spec', str(spec), str(Path(t) / 'o2.json'), '--addr', 'logd:4318', '--pool', 'p', '--token-file', str(tok)], capture_output=True, text=True)
            self.assertNotEqual(bad.returncode, 0)


if __name__ == '__main__':
    unittest.main()
