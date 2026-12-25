"""备机跟上主机的那一份状态（ADR-0040）：standby.py 与 install.sh 的 standby-* 几步。OFFLINE，不碰 docker。

要紧的是「不收」：备机收错一次，就可能把主机上刚加的封禁，或者接管之后在备机上加的封禁，悄悄抹掉。
"""
import getpass, json, os, subprocess, sys, tempfile, unittest
from pathlib import Path

R = Path(__file__).resolve().parents[2]
TOOL = str(R / 'deploy/install/install/standby.py')
INSTALL = str(R / 'deploy/install/install/install.sh')
LIMITS = lambda version='v1', n=20: json.dumps({'version': version, 'rules': [{'id': 'r', 'key_dimensions': ['backend'], 'max_requests': n, 'window_seconds': 1}]}) + '\n'
BLOCKS = lambda *who: json.dumps({'entries': [{'id': f'b-{w}', 'kind': 'subject', 'value': w, 'reason': 'x', 'by': 'op', 'at': '2026-12-23T00:00:00Z'} for w in who]}) + '\n'


class Two(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = Path(tmp.name)
        self.a, self.b = self.tmp / 'a', self.tmp / 'b'
        for root in (self.a, self.b):
            (root / 'limiter').mkdir(parents=True)
            (root / 'spec.json').write_text('{"spec": 1}')
            self.put(root, LIMITS(), BLOCKS())

    @staticmethod
    def put(root, limits=None, blocks=None):
        for name, data in (('limits.json', limits), ('blocks.json', blocks)):
            if data is not None:
                (root / 'limiter' / name).write_text(data)
                os.chmod(root / 'limiter' / name, 0o600)

    def run_tool(self, cmd, root, *extra, stdin=None):
        args = [sys.executable, '-I', TOOL, cmd, '--root', str(root)] + ([] if cmd == 'status' else ['--kind', 'ingress', '--spec', str(root / 'spec.json')])
        return subprocess.run(args + list(extra), input=stdin, capture_output=True, text=True)

    def sent(self, made_at=None):
        done = self.run_tool('export', self.a)
        self.assertEqual(done.returncode, 0, done.stderr)
        if made_at:
            doc = json.loads(done.stdout)
            doc['made_at'] = made_at
            return json.dumps(doc)
        return done.stdout

    def blocks(self, root):
        return [e['value'] for e in json.loads((root / 'limiter/blocks.json').read_text())['entries']]


class Import(Two):
    def test_the_same_bytes_arrive_by_a_new_file_with_the_old_mode(self):
        self.put(self.a, LIMITS('console-3', 5), BLOCKS('bad'))
        before = {n: (self.b / 'limiter' / n).stat().st_ino for n in ('limits.json', 'blocks.json')}
        done = self.run_tool('import', self.b, stdin=self.sent())
        self.assertEqual(done.returncode, 0, done.stderr)
        for name, inode in before.items():
            path = self.b / 'limiter' / name
            self.assertEqual(path.read_bytes(), (self.a / 'limiter' / name).read_bytes())
            self.assertNotEqual(path.stat().st_ino, inode)
            self.assertEqual(path.stat().st_mode & 0o777, 0o600)
        self.assertEqual(sorted(p.name for p in (self.b / 'limiter').iterdir()), ['blocks.json', 'limits.json'])
        self.assertEqual(json.loads((self.b / 'standby/blocks.json.before').read_text()), {'entries': []})

    def test_what_did_not_change_is_not_touched(self):
        """限额文件换一次，桶就重新计数：每分钟一次的同步不能每分钟都给所有人清零。"""
        self.run_tool('import', self.b, stdin=self.sent())
        self.put(self.a, blocks=BLOCKS('bad'))
        inode = (self.b / 'limiter/limits.json').stat().st_ino
        done = self.run_tool('import', self.b, stdin=self.sent())
        self.assertIn('换了 limiter/blocks.json', done.stdout)
        self.assertEqual((self.b / 'limiter/limits.json').stat().st_ino, inode)
        self.assertIn('什么也没碰', self.run_tool('import', self.b, stdin=self.sent()).stdout)

    def test_interface_permissions_go_along_when_the_active_host_has_them(self):
        """接口权限（ADR-0045）：主机有就带；主机的装机包旧、还没有这个文件，备机上的不动。"""
        grants = lambda version, *who: json.dumps({'version': version, 'entries': [{'kind': 'tenant', 'value': w, 'backend': 'shop', 'routes': {}, 'reason': 'x', 'by': 'op', 'at': '2026-12-25T00:00:00Z'} for w in who]})  # noqa: E731
        here = self.b / 'limiter/grants.json'
        here.write_text(grants('0'))
        os.chmod(here, 0o600)
        self.assertEqual(self.run_tool('import', self.b, stdin=self.sent()).returncode, 0)
        self.assertEqual(here.read_text(), grants('0'))
        (self.a / 'limiter/grants.json').write_text(grants('1', 'acme'))
        done = self.run_tool('import', self.b, stdin=self.sent())
        self.assertIn('换了 limiter/grants.json', done.stdout, done.stderr)
        self.assertEqual((here.read_text(), here.stat().st_mode & 0o777), (grants('1', 'acme'), 0o600))
        self.assertEqual(json.loads((self.b / 'standby/grants.json.before').read_text())['version'], '0')
        # 没有收过这个文件，可这台上的已经有人设过：不收
        last = json.loads((self.b / 'standby/last.json').read_text())
        del last['files']['limiter/grants.json']
        (self.b / 'standby/last.json').write_text(json.dumps(last))
        here.write_text(grants('2', 'set-after-takeover'))
        (self.a / 'limiter/grants.json').write_text(grants('2', 'other'))
        self.refuse(self.sent(), '已经接管')

    def refuse(self, stdin, why, *extra):
        before = {p: p.read_bytes() for p in self.b.rglob('*') if p.is_file()}
        done = self.run_tool('import', self.b, *extra, stdin=stdin)
        self.assertEqual(done.returncode, 3, done.stdout + done.stderr)
        self.assertIn(why, done.stderr)
        self.assertEqual({p: p.read_bytes() for p in self.b.rglob('*') if p.is_file()}, before)

    def test_refuses_another_spec_unless_told(self):
        (self.a / 'spec.json').write_text('{"spec": 2}')
        self.put(self.a, blocks=BLOCKS('bad'))
        self.refuse(self.sent(), '没跟着改')
        self.assertEqual(self.run_tool('import', self.b, '--accept-other-spec', stdin=self.sent()).returncode, 0)
        self.assertEqual(self.blocks(self.b), ['bad'])

    def test_refuses_an_older_one(self):
        self.put(self.a, blocks=BLOCKS('bad'))
        self.run_tool('import', self.b, stdin=self.sent())
        self.put(self.a, blocks=BLOCKS())
        self.refuse(self.sent(made_at='2020-01-01T00:00:00Z'), '还旧')

    def test_refuses_when_the_standby_was_changed_since(self):
        """接管之后在备机上加的封禁，不能被迟到的一次同步抹掉。"""
        self.run_tool('import', self.b, stdin=self.sent())
        self.put(self.b, blocks=BLOCKS('blocked-after-takeover'))
        self.put(self.a, blocks=BLOCKS('bad'))
        self.refuse(self.sent(), '已经接管')
        self.assertEqual(self.run_tool('import', self.b, '--accept-local-changes', stdin=self.sent()).returncode, 0)
        self.assertEqual(self.blocks(self.b), ['bad'])
        self.assertEqual([e['value'] for e in json.loads((self.b / 'standby/blocks.json.before').read_text())['entries']], ['blocked-after-takeover'])

    def test_refuses_half_a_document_and_a_foreign_one(self):
        whole = self.sent()
        doc = json.loads(whole)
        self.refuse(whole[:-30], '不是完整的一份')
        self.refuse('', '不是完整的一份')
        self.refuse(json.dumps({**doc, 'v': 2}), '不认识的格式')
        self.refuse(json.dumps({**doc, 'kind': 'egress'}), '主机导出的是 egress')
        self.refuse(json.dumps({**doc, 'files': {**doc['files'], '../../etc/x': '{}'}}), '不是同一套')
        self.refuse(json.dumps({**doc, 'files': {'limiter/limits.json': doc['files']['limiter/limits.json']}}), '不是同一套')
        self.refuse(json.dumps({**doc, 'files': {**doc['files'], 'limiter/blocks.json': '{}'}}), '没有 entries')

    def test_refuses_limits_this_limiter_would_not_start_with(self):
        limiter = self.tmp / 'gateway-limiter'
        limiter.write_text('#!/bin/sh\necho "bad rule" >&2\nexit 1\n')
        limiter.chmod(0o755)
        self.put(self.a, LIMITS('v2'))
        self.refuse(self.sent(), 'gateway-limiter check', '--limiter', str(limiter))

    def test_status_says_how_old(self):
        self.assertIn('还没有收过', self.run_tool('status', self.b).stdout)
        self.run_tool('import', self.b, stdin=self.sent())
        self.assertRegex(self.run_tool('status', self.b).stdout, r'\d+ 秒前')


class Install(Two):
    def install(self, step, *extra, stdin=None, **over):
        site = dict(ROOT=str(self.b), RUN_USER=getpass.getuser(), POOL_NAME='p', KIND='ingress', INGRESS_SPEC=str(self.b / 'spec.json'), LIMITS_FILE='/nonexistent/l',
                    LIMITER_ADMIN_PORT='28099', READBACK_PORT='28443', STAGING_PORT='28082', CALLERS_LISTEN='127.0.0.1:28080', KEEPER_METRICS_LISTEN='127.0.0.1:9617',
                    GATEWAY_IMAGE='img', EXTRA_COMPOSE='')
        site.update(over)
        f = self.tmp / 'site.env'
        f.write_text(''.join("%s='%s'\n" % kv for kv in site.items() if kv[1] is not None))
        return subprocess.run(['bash', INSTALL, str(f), step, *extra], input=stdin, capture_output=True, text=True)

    def test_only_a_standby_takes_and_only_an_active_host_gives(self):
        done = self.install('standby-import', stdin=self.sent())
        self.assertEqual((done.returncode, '不是备机' in done.stderr), (3, True))
        done = self.install('standby-export', STANDBY='1')
        self.assertEqual((done.returncode, done.stdout, '这台是备机' in done.stderr), (3, '', True))
        self.assertEqual(json.loads(self.install('standby-export').stdout)['kind'], 'ingress')

    def test_the_switch_is_1_or_nothing(self):
        self.assertEqual(self.install('standby-export', STANDBY='yes').returncode, 2)
        self.assertEqual(self.install('standby-export', STANDBY_PULL='true').returncode, 2)

    def test_the_pull_changes_nothing_when_the_active_host_is_gone(self):
        done = self.install('standby-pull', STANDBY='1', STANDBY_PULL='echo half; exit 255')
        self.assertEqual(done.returncode, 1)
        self.assertIn('什么也没改', done.stderr)
        self.assertFalse((self.b / 'standby').exists())

    def test_sfintl_does_not_start_on_a_standby(self):
        done = self.install('start', STANDBY='1', KIND='egress', CARRIER='sfintl', SF_CARRIER_URL='http://c.example/x', SF_EGRESS_HOST='c.example:80')
        self.assertEqual((done.returncode, '令牌' in done.stderr), (3, True))

    def test_an_ingress_pool_does_not_start_before_layout_made_the_files_the_limiter_reads(self):
        grants = self.b / 'limiter/grants.json'
        grants.unlink(missing_ok=True)
        with_docker_that_tells = dict(os.environ, PATH=f'{self.tmp}/bin:{os.environ["PATH"]}')
        (self.tmp / 'bin').mkdir()
        (self.tmp / 'bin/docker').write_text(f'#!/bin/sh\necho "$@" >> {self.tmp}/docker-calls\n')
        (self.tmp / 'bin/docker').chmod(0o755)
        self.install('standby-status')  # 写好 site.env
        done = subprocess.run(['bash', INSTALL, str(self.tmp / 'site.env'), 'start'], capture_output=True, text=True, env=with_docker_that_tells)
        self.assertEqual((done.returncode, 'limiter/grants.json' in done.stderr, 'layout' in done.stderr), (2, True, True), done.stderr)
        self.assertFalse((self.tmp / 'docker-calls').exists())

    def test_the_units_pull_every_minute_and_name_this_site(self):
        out = self.tmp / 'units'
        done = self.install('standby-units', str(out), STANDBY='1', STANDBY_PULL='true')
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn(f'ExecStart=/bin/bash {INSTALL} {self.tmp}/site.env standby-pull', (out / 'p-standby.service').read_text())
        self.assertIn('OnUnitActiveSec=1min', (out / 'p-standby.timer').read_text())


if __name__ == '__main__':
    unittest.main()
