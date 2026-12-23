"""告警发到企业微信（ADR-0037）的安装：单元、ops 这一步、包和例子。

OFFLINE。机器人是本机回环上的替身，一次也不访问企业微信；收信地址是编的。
"""
import http.server, json, os, re, shutil, signal, stat, subprocess, tempfile, threading, time, unittest
from pathlib import Path
from urllib.parse import parse_qs, urlparse

import test_ops_overlay as ov

R = ov.R
UNIT = 'idp-gateway-ops-alert.service'
CONSOLE = 'idp-gateway-ops-console.service'
OPS = '/opt/idp-gateway/ops'
KEY = '00000000-test-key-not-real'
ASK = ('--alert-user', 'w', '--alert-group', 'wg')


class Robot:
    """假的群机器人：记下收到的消息，应答 errcode。"""

    def __init__(self):
        robot = self
        self.got, self.errcode = [], 0

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_POST(self):
                body = json.loads(self.rfile.read(int(self.headers['content-length'])))
                where = urlparse(self.path)
                if where.path == '/cgi-bin/webhook/send' and parse_qs(where.query).get('key') == [KEY]:
                    robot.got.append(body['markdown']['content'])
                out = json.dumps({'errcode': robot.errcode, 'errmsg': 'x'}).encode()
                self.send_response(200); self.send_header('content-length', str(len(out))); self.end_headers(); self.wfile.write(out)

            def log_message(self, *a):
                pass

        self.server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.address = f'http://127.0.0.1:{self.server.server_address[1]}/cgi-bin/webhook/send?key={KEY}'

    def close(self):
        self.server.shutdown(); self.server.server_close()


def lines_of(unit):
    return [l for l in unit.splitlines() if l and not l.startswith('#')]


class Units(unittest.TestCase):
    def test_without_the_keys_nothing_mentions_alerts_and_with_them_only_the_console_unit_grows(self):
        done, plain = ov.OpsSide.units_with(self)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertNotIn(UNIT, plain)
        for name, text in plain.items():
            self.assertNotIn('attention', text, name)
            self.assertNotIn('alert', text, name)
        done, asked = ov.OpsSide.units_with(self, *ASK)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(sorted(asked), sorted([*plain, UNIT]))
        for name in plain:
            if name != CONSOLE:
                self.assertEqual(plain[name], asked[name], name)
        self.assertEqual(asked[CONSOLE].replace(f' \\\n    --attention-file {OPS}/attention/attention.json', '')
                         .replace(f'ReadWritePaths={OPS}/console -{OPS}/attention\n', f'ReadWritePaths={OPS}/console\n'), plain[CONSOLE])
        self.assertNotEqual(asked[CONSOLE], plain[CONSOLE])

    def test_the_sender_sees_only_its_own_things_and_the_state_file(self):
        _, units = ov.OpsSide.units_with(self, *ASK)
        lines = lines_of(units[UNIT])
        for want in ('User=w', 'Group=wg', 'UMask=0077', 'NoNewPrivileges=yes', 'ProtectSystem=strict', 'ProtectHome=yes', 'PrivateTmp=yes', 'PrivateDevices=yes',
                     'CapabilityBoundingSet=', 'AmbientCapabilities=', 'MemoryDenyWriteExecute=yes', 'RestrictAddressFamilies=AF_INET AF_INET6', 'SocketBindDeny=any',
                     'TemporaryFileSystem=/opt/idp-gateway:ro', 'Restart=always', 'RestartPreventExitStatus=2'):
            self.assertIn(want, lines)
        self.assertEqual([l for l in lines if l.startswith('Bind')], [f'BindReadOnlyPaths={OPS}/bin {OPS}/attention', f'BindPaths={OPS}/alert'])
        self.assertEqual([l for l in lines if l.startswith('ReadWritePaths=')], [f'ReadWritePaths={OPS}/alert'])
        # 它拿不到网关的任何凭证，也不拖着控制台：控制台停了它要活着，才有人说控制台停了。
        text = '\n'.join(lines)
        for word in ('client.key', 'client.crt', 'jwks', 'docker', 'EnvironmentFile', 'Requires=', 'BindsTo=', 'PartOf='):
            self.assertNotIn(word, text)
        # 控制台那边不许多出网络上的东西。
        console = units[CONSOLE]
        self.assertNotIn('webhook', console)
        self.assertNotIn('qyapi', console)

    def test_the_times_are_passed_and_wrong_or_partial_ones_are_refused(self):
        done, units = ov.OpsSide.units_with(self, *ASK, '--alert-daily-at', '08:30', '--alert-repeat', '2h')
        words = ov.systemd_words(units[UNIT])
        self.assertEqual(words[words.index('--daily-at') + 1], '08:30')
        self.assertEqual(words[words.index('--repeat') + 1], '2h')
        for bad in (('--alert-user', 'w'), ('--alert-group', 'w'), ('--alert-daily-at', '09:00'), (*ASK, '--alert-daily-at', '9:00'), (*ASK, '--alert-daily-at', '24:00'),
                    (*ASK, '--alert-repeat', '4 h'), (*ASK, '--alert-repeat', '1d'), (*ASK, '--alert-repeat', '9m'), (*ASK, '--alert-repeat', '169h'), ('--alert-user', 'c', '--alert-group', 'c'), ('--alert-user', 'l', '--alert-group', 'l'),
                    ('--alert-user', 'idp-ops-jwks', '--alert-group', 'x'), ('--alert-user', 'w x', '--alert-group', 'x')):
            self.assertNotEqual(ov.OpsSide.units_with(self, *bad)[0].returncode, 0, bad)

    def test_every_repeat_the_installer_accepts_the_program_accepts_too(self):
        alert = ov.go_binary(self, 'gateway-alert')
        for repeat in ('0', '10m', '30m', '4h', '168h'):
            done, units = ov.OpsSide.units_with(self, *ASK, '--alert-repeat', repeat)
            self.assertEqual(done.returncode, 0, (repeat, done.stderr))
            # 收信地址的文件不存在：参数都对时是 1，参数不对是 2。
            run = subprocess.run([str(alert), *ov.systemd_words(units[UNIT])[1:], '--test'], capture_output=True, text=True, timeout=30)
            self.assertEqual(run.returncode, 1, (repeat, run.stderr))

    def test_systemd_accepts_the_unit(self):
        analyze = shutil.which('systemd-analyze')
        if not analyze:
            self.skipTest('systemd-analyze is not installed')
        _, units = ov.OpsSide.units_with(self, *ASK)
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / UNIT
            # 程序在这台机器上没有装：换成一个有的，别的一字不改。
            path.write_text(units[UNIT].replace(f'ExecStart={OPS}/bin/gateway-alert', 'ExecStart=/usr/bin/true'))
            done = subprocess.run([analyze, 'verify', str(path)], capture_output=True, text=True)
            noise = [l for l in done.stderr.splitlines() if UNIT in l and 'idp-gateway-ops-console' not in l]
            self.assertEqual(noise, [], done.stderr)

    def test_the_real_programs_accept_the_generated_commands(self):
        robot = Robot(); self.addCleanup(robot.close)
        alert, console = ov.go_binary(self, 'gateway-alert'), ov.go_binary(self, 'gateway-console')
        _, units = ov.OpsSide.units_with(self, *ASK, '--alert-daily-at', '00:00', '--alert-repeat', '30m')
        with tempfile.TemporaryDirectory() as tmp:
            for d in ('attention', 'alert', 'ui'):
                (Path(tmp) / d).mkdir()
            hook = Path(tmp) / 'alert/webhook'
            hook.write_text(robot.address + '\n'); hook.chmod(0o400)
            words = [w.replace(OPS, tmp) for w in ov.systemd_words(units[UNIT])]
            self.assertEqual(words[0], f'{tmp}/bin/gateway-alert')
            run = subprocess.run([str(alert), *words[1:], '--test'], capture_output=True, text=True, timeout=30)
            self.assertEqual(run.returncode, 0, run.stderr)
            self.assertEqual(len(robot.got), 1)
            self.assertIn('[打开控制台](https://gw.example/ops/)', robot.got[0])
            proc = subprocess.Popen([str(alert), *words[1:]], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
            deadline = time.time() + 15
            while not (Path(tmp) / 'alert/state.json').exists() and proc.poll() is None and time.time() < deadline:
                time.sleep(0.05)
            proc.send_signal(signal.SIGTERM)
            out, _ = proc.communicate(timeout=15)
            self.assertEqual(proc.returncode, 0, out)
            self.assertNotIn(KEY, run.stdout + run.stderr + out)
            self.assertEqual(stat.S_IMODE((Path(tmp) / 'alert/state.json').stat().st_mode), 0o600)
            # 控制台的解析器认得多出来的那一项：不是 2（用法错误）。
            words = [w.replace(OPS, tmp) for w in ov.systemd_words(units[CONSOLE])]
            self.assertEqual(words[words.index('--attention-file') + 1], f'{tmp}/attention/attention.json')
            done = subprocess.run([str(console), *words[1:]], capture_output=True, text=True, cwd=tmp, timeout=30)
            self.assertEqual(done.returncode, 1, done.stderr)
            self.assertNotIn('flag provided but not defined', done.stderr)


class OpsStep(unittest.TestCase):
    """install.sh <ops.env> ops 真的跑一遍（非 root：账号与属主那两样跳过）。"""

    def setUp(self):
        import getpass, pwd
        me = getpass.getuser()
        others = [u for u in ('nobody', 'daemon', 'bin') if u != me]
        try:
            for u in (me, *others):
                pwd.getpwnam(u)
        except KeyError:
            self.skipTest('needs the accounts nobody, daemon and bin')
        if not shutil.which('openssl'):
            self.skipTest('openssl is not installed')
        if os.getuid() == 0:
            self.skipTest('as root this would create accounts')
        self.tmp = tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, tmp, True)
        self.bundle = bundle = tmp / 'bundle'
        shutil.copytree(R / 'deploy/install/install', bundle / 'install')
        shutil.copytree(R / 'deploy/install/gk', bundle / 'gk')
        for rel in ('ops/bin/gateway-console', 'ops/bin/gateway-logd', 'bin/gateway-control'):
            (bundle / rel).parent.mkdir(parents=True, exist_ok=True); (bundle / rel).write_text('x'); (bundle / rel).chmod(0o755)
        (bundle / 'ops/ui').mkdir(parents=True); (bundle / 'ops/ui/index.html').write_text('x')
        shutil.copytree(R / 'deploy/install/compose', bundle / 'ops/compose', ignore=lambda d, names: [n for n in names if not n.startswith('oauth2-proxy')])
        (tmp / 'pool/pki').mkdir(parents=True); (tmp / 'pool/pki/ca.crt').write_text('x')
        site = tmp / 'aa.site.env'
        site.write_text(f"ROOT='{tmp}/pool'\nPOOL_NAME='idp-gateway-pool-aa'\nOPS_CA_FILE='{tmp}/ops/ca/ca.crt'\nKEEPER_METRICS_LISTEN='127.0.0.1:9601'\n")
        secret = tmp / 'oidc.secret'; secret.write_text('s'); secret.chmod(0o600)
        self.hook = tmp / 'wecom.webhook'
        self.hook.write_text(f'https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key={KEY}\n'); self.hook.chmod(0o600)
        self.base = dict(OPS_ROOT=f'{tmp}/ops', CONSOLE_USER=me, LOGD_USER=others[0], JWKS_USER=others[1], PUBLIC_ORIGIN='https://gw.example', ISSUER='https://gk.example',
                         JWKS_URL='https://gk.example/jwks', AUDIENCE='a', OIDC_CLIENT_ID='x', OIDC_CLIENT_SECRET_FILE=str(secret), CONSOLE_LISTEN='127.0.0.1:19101',
                         LOGIN_LISTEN='127.0.0.1:4181', LOGD_LISTEN='127.0.0.1:5141', LOG_RETENTION_DAYS='14', LOG_MAX_SIZE='5GiB', LOGIN_IMAGE='i@sha256:a', POOL_SITE_ENVS=str(site))
        self.ask = dict(ALERT_WEBHOOK_FILE=str(self.hook), ALERT_USER=others[2], ALERT_DAILY_AT='08:30')

    def ops(self, step='ops', **extra):
        env = self.tmp / 'ops.env'
        env.write_text(''.join("%s='%s'\n" % kv for kv in {**self.base, **extra}.items()))
        return subprocess.run(['bash', str(self.bundle / 'install/install.sh'), str(env), step], capture_output=True, text=True, timeout=120)

    def tree(self):
        root = self.tmp / 'ops'
        return {str(p.relative_to(root)): p.read_bytes() for p in root.rglob('*') if p.is_file()}

    def test_the_step_adds_the_sender_only_when_asked_and_never_shows_the_address(self):
        done = self.ops()
        self.assertEqual(done.returncode, 0, done.stderr)
        plain, said = self.tree(), done.stdout + done.stderr
        self.assertFalse([n for n in plain if 'alert' in n or 'attention' in n])
        self.assertNotIn('告警', said)
        # 旧的包里没有这个程序：说出来，什么也不改。
        done = self.ops(**self.ask)
        self.assertEqual(done.returncode, 2)
        self.assertIn('gateway-alert', done.stderr)
        self.assertEqual(self.tree(), plain)

        program = self.bundle / 'ops/bin/gateway-alert'; program.write_text('x'); program.chmod(0o755)
        done = self.ops(**self.ask)
        self.assertEqual(done.returncode, 0, done.stderr)
        after = self.tree()
        self.assertEqual(sorted(set(after) - set(plain)), ['alert/webhook', 'bin/gateway-alert', f'units/{UNIT}'])
        self.assertEqual(sorted(n for n in plain if plain[n] != after[n]), [f'units/{CONSOLE}'])
        root = self.tmp / 'ops'
        self.assertEqual({n: oct(stat.S_IMODE((root / n).stat().st_mode)) for n in ('alert', 'alert/webhook', 'attention')},
                         {'alert': '0o700', 'alert/webhook': '0o400', 'attention': '0o2750'})
        self.assertEqual(after['alert/webhook'], self.hook.read_bytes())
        self.assertIn(b'--daily-at 08:30', after[f'units/{UNIT}'])
        # 地址只在那一个文件里：不在屏幕上，不在别的任何文件里。
        self.assertNotIn(KEY, done.stdout + done.stderr)
        self.assertEqual([n for n, raw in after.items() if KEY.encode() in raw], ['alert/webhook'])
        # 换机器人：改源文件再跑一遍。
        self.hook.write_text(f'https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key={KEY}-2\n')
        self.assertEqual(self.ops(**self.ask).returncode, 0)
        self.assertEqual((root / 'alert/webhook').read_bytes(), self.hook.read_bytes())
        # alert/ 属对着公网的那个账号：它放的符号链接，root 不跟着写。
        victim = self.tmp / 'victim'; victim.write_text('untouched'); victim.chmod(0o644)
        (root / 'alert/webhook').unlink()
        for name in ('webhook', 'webhook.new'):
            (root / 'alert' / name).symlink_to(victim)
        self.assertEqual(self.ops(**self.ask).returncode, 0)
        self.assertEqual((victim.read_text(), oct(stat.S_IMODE(victim.stat().st_mode))), ('untouched', '0o644'))
        self.assertFalse((root / 'alert/webhook').is_symlink())
        self.assertEqual((root / 'alert/webhook').read_bytes(), self.hook.read_bytes())
        self.assertFalse([p.name for p in root.iterdir() if p.name.startswith('.alert')])
        self.assertIn('idp-gateway-ops-alert', self.ops('ops-status', **self.ask).stdout)
        self.assertNotIn('idp-gateway-ops-alert', self.ops('ops-status').stdout)

    def test_what_cannot_work_is_refused_without_showing_the_address(self):
        program = self.bundle / 'ops/bin/gateway-alert'; program.write_text('x'); program.chmod(0o755)
        for extra in ({'ALERT_USER': 'bin'}, {'ALERT_DAILY_AT': '09:00'}, {**self.ask, 'ALERT_DAILY_AT': '9'}, {**self.ask, 'ALERT_REPEAT': 'often'}, {**self.ask, 'ALERT_REPEAT': '9m'}, {**self.ask, 'ALERT_REPEAT': '169h'},
                      {**self.ask, 'ALERT_USER': self.base['CONSOLE_USER']}, {**self.ask, 'ALERT_USER': self.base['JWKS_USER']},
                      {**self.ask, 'ALERT_WEBHOOK_FILE': str(self.tmp / 'nothing')},
                      # 地址直接写在 ops.env 里：拒绝，也不把它打印出来。
                      {**self.ask, 'ALERT_WEBHOOK_FILE': f'https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key={KEY}'}):
            done = self.ops(**extra)
            self.assertEqual(done.returncode, 2, (extra, done.stderr))
            self.assertIn('ops.env', done.stderr)
            self.assertNotIn(KEY, done.stdout + done.stderr)
        for content in (KEY, f'https://example.com/cgi-bin/webhook/send?key={KEY}', f'https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key={KEY}\nsecond line\n',
                        f'http://qyapi.weixin.qq.com/cgi-bin/webhook/send?key={KEY}'):
            self.hook.write_text(content)
            done = self.ops(**self.ask)
            self.assertEqual(done.returncode, 2, content)
            self.assertNotIn(KEY, done.stdout + done.stderr)
        self.assertFalse((self.tmp / 'ops/alert').exists())


class Papers(unittest.TestCase):
    def test_the_bundle_carries_the_program_and_the_example_documents_the_keys(self):
        self.assertIn('for c in gateway-console gateway-logd gateway-alert; do', ov.text('deploy/install/make-bundle.sh'))
        example = ov.text('deploy/install/ops.env.example')
        live = dict(re.findall(r'^#(ALERT_[A-Z_]+)=(.*)$', example, re.M))
        self.assertEqual(set(live), {'ALERT_WEBHOOK_FILE', 'ALERT_USER', 'ALERT_DAILY_AT', 'ALERT_REPEAT'})
        done, _ = ov.OpsSide.units_with(self, '--alert-user', live['ALERT_USER'], '--alert-group', live['ALERT_USER'],
                                        '--alert-daily-at', live['ALERT_DAILY_AT'], '--alert-repeat', live['ALERT_REPEAT'])
        self.assertEqual(done.returncode, 0, done.stderr)

    def test_no_real_address_is_in_the_repository(self):
        listed = subprocess.run(['git', 'ls-files', '-co', '--exclude-standard', '-z'], cwd=R, capture_output=True)
        if listed.returncode != 0:
            self.skipTest('not a git checkout')
        # 机器人的 key 是一个 UUID；仓库里只许有编的那一个和省略号。
        real = re.compile(rb'webhook/send\?key=[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}')
        found = [n.decode() for n in listed.stdout.split(b'\0') if n and (R / n.decode()).is_file() and real.search((R / n.decode()).read_bytes())]
        self.assertEqual(found, [])


if __name__ == '__main__':
    unittest.main()
