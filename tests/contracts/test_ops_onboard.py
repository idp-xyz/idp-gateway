"""在页面上建客户账号、文档页自动更新（ADR-0044）的安装和代建程序。

OFFLINE。Gatekeeper 是本机回环上的替身（建组织、建客户端、登记受众、发令牌、删客户端），一次也不访问真的那一个。
"""
import base64, getpass, http.server, json, os, re, shutil, socket, stat, subprocess, sys, tempfile, threading, unittest
from pathlib import Path
from urllib.parse import parse_qs, unquote

import test_ops_alert as al
import test_ops_overlay as ov

R = ov.R
OPS = '/opt/idp-gateway/ops'
CONSOLE = 'idp-gateway-ops-console.service'
DOCS = ('idp-gateway-ops-docs.service', 'idp-gateway-ops-docs.timer')
ONBOARD = ('idp-gateway-ops-onboard.socket', 'idp-gateway-ops-onboard@.service')
KEY = 'test-admin-key-not-real'
ADDRESSES = ('--api-base', 'https://api.example', '--token-url', 'https://gk.example/oauth2/token')
ASK_DOCS = (*ADDRESSES, '--docs-pool', 'a', '--docs-user', 'd', '--docs-group', 'dg', '--docs-dir', '/var/www/docs', '--docs-openapi', 'orders=http://127.0.0.1:8099/openapi.json')
ASK_ONBOARD = (*ADDRESSES, '--onboard-audience', 'orders-api', '--onboard-audience', 'shop-api', '--onboard-admin-url', 'http://127.0.0.1:3000', '--onboard-key-file', '/root/gk/.env',
               '--onboard-tenants', 't-1=一号公司: 甲;t-2=Two, Ltd.')


class Gatekeeper:
    """替身：组织按标识写入（已有就改那一个，与真的一样），客户端要登记过受众才取得到那个受众的令牌。"""

    def __init__(self):
        me = self
        self.tenants = [{'id': 't-1', 'slug': 'one', 'name': '一号公司'}, {'id': 't-9', 'slug': 'nine', 'name': '别人的公司'}]
        self.clients, self.writes, self.broken = {}, [], set()

        class H(http.server.BaseHTTPRequestHandler):
            def log_message(self, *a): pass

            def answer(self, code, body):
                raw = json.dumps(body).encode()
                self.send_response(code); self.send_header('content-length', str(len(raw))); self.end_headers(); self.wfile.write(raw)

            def do(self):
                raw = self.rfile.read(int(self.headers.get('content-length') or 0))
                if self.path == '/oauth2/token': return self.answer(*me.token(self.headers, raw))
                if self.headers.get('X-Admin-Key') != KEY: return self.answer(401, {})
                if self.command != 'GET': me.writes.append((self.command, self.path))
                self.answer(*me.admin(self.command, [unquote(p) for p in self.path[len('/admin/api/'):].split('?')[0].split('/')], json.loads(raw or b'null')))

            do_GET = do_POST = do_PATCH = do_DELETE = do

        self.server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), H)
        self.url = f'http://127.0.0.1:{self.server.server_address[1]}'
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def close(self):
        self.server.shutdown(); self.server.server_close()

    def token(self, headers, raw):
        cid, _, secret = base64.b64decode(headers['Authorization'].split()[1]).decode().partition(':')
        aud, c = parse_qs(raw.decode())['audience'][0], self.clients.get(cid)
        if 'token' in self.broken: return 500, {'error': 'down'}
        if not c or c['secret'] != secret or aud not in c['aud']: return 400, {'error': 'invalid_request'}
        body = base64.urlsafe_b64encode(json.dumps({'aud': [aud], 'sub': cid, 'tenant_id': c['tenant']}).encode()).decode().rstrip('=')
        return 200, {'access_token': f'x.{body}.y'}

    def admin(self, method, path, body):
        if (method, path) == ('GET', ['tenants']): return (500, {}) if 'list' in self.broken else (200, {'tenants': self.tenants})
        if (method, path) == ('POST', ['tenants']):
            found = next((t for t in self.tenants if t['slug'] == body['slug']), None)
            if not found:
                found = {'id': f't-new-{len(self.tenants)}', 'slug': body['slug']}; self.tenants.append(found)
            found['name'] = body['name']
            return 201, found
        if path[0] == 'tenants':
            if not any(t['id'] == path[1] for t in self.tenants): return 404, {}
            if len(path) == 2: return 200, {'id': path[1]}
            if method == 'GET': return 200, {'clients': [{'client_id': i, 'name': c['name']} for i, c in self.clients.items() if c['tenant'] == path[1]]}
            if method == 'POST':
                if 'create' in self.broken: return 502, {'error': 'create m2m client failed'}
                cid = f'c-{len(self.writes)}'
                self.clients[cid] = {'tenant': path[1], 'name': body['name'], 'secret': 'made-up-secret-' + cid, 'aud': []}
                return 201, {'client_id': cid, 'client_secret': self.clients[cid]['secret']}
            if method == 'DELETE':
                if 'delete' in self.broken: return 500, {}
                self.clients.pop(path[3]); return 200, {}
        c = self.clients.get(path[-1])
        if path[0] == 'applications' and c:
            if method == 'PATCH':
                if 'audience' in self.broken: return 500, {}
                c['aud'] = body['audience']
            return 200, {'audience': c['aud']}
        return 404, {}


class Helper(unittest.TestCase):
    """真的程序，真的 unix 套接字：标准输入就是那条连接，与 systemd 起它时一样。"""

    def setUp(self):
        self.gk = Gatekeeper(); self.addCleanup(self.gk.close)
        self.tmp = Path(tempfile.mkdtemp()); self.addCleanup(shutil.rmtree, self.tmp, True)
        self.key = self.tmp / 'gk.env'; self.key.write_text(f'POSTGRES_PASSWORD=decoy-secret\nADMIN_API_KEY={KEY}\n')
        self.made, self.callers = self.tmp / 'made.json', self.tmp / 'callers.json'
        self.said = ''

    def ask(self, request, *extra, peer=None):
        words = [sys.executable, '-I', str(R / 'deploy/install/install/onboard_helper.py'), '--key-file', str(self.key), '--admin-url', self.gk.url,
                 '--token-url', self.gk.url + '/oauth2/token', '--made-file', str(self.made), '--peer-user', peer or getpass.getuser(),
                 '--audience', 'orders-api', '--audience', 'shop-api', '--tenant', 't-1=一号公司', *extra]
        ours, theirs = socket.socketpair()
        with ours, theirs:
            proc = subprocess.Popen(words, stdin=theirs, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
            theirs.close()
            ours.sendall(request if isinstance(request, bytes) else json.dumps(request).encode() + b'\n')
            ours.settimeout(40)
            raw = b''
            try:
                while more := ours.recv(65536): raw += more
            except ConnectionResetError:  # 没读请求就挂断
                pass
            out, err = proc.communicate(timeout=30)
        self.said += out + err
        self.assertEqual(out, '')
        return json.loads(raw) if raw else None

    def create(self, *extra, **fields):
        return self.ask({'v': 1, 'op': 'create', 'name': 'Shop One', 'audiences': ['orders-api'], **({} if 'new_tenant' in fields else {'tenant': 't-1'}), **fields}, *extra)

    def test_it_creates_one_account_hands_the_secret_over_once_and_writes_it_nowhere(self):
        self.callers.write_text(json.dumps({'version': 1, 'generated_at': '2026-12-24T00:00:00Z', 'callers': [{'subject': 'old', 'name': 'Old', 'tenant_name': 'T', 'kind': 'internal'}]}))
        got = self.create('--callers-file', str(self.callers), audiences=['orders-api', 'shop-api'])
        self.assertEqual({k: got[k] for k in ('result', 'tenant_id', 'tenant_name', 'audiences')},
                         {'result': 'created', 'tenant_id': 't-1', 'tenant_name': '一号公司', 'audiences': ['orders-api', 'shop-api']})
        self.assertNotIn('listed', got)
        client = self.gk.clients[got['client_id']]
        self.assertEqual((client['secret'], client['aud'], client['tenant']), (got['client_secret'], ['orders-api', 'shop-api'], 't-1'))
        self.assertEqual([c['subject'] for c in json.loads(self.callers.read_text())['callers']], ['old', got['client_id']])
        self.assertEqual(json.loads(self.callers.read_text())['callers'][1], {'subject': got['client_id'], 'name': 'Shop One', 'tenant_name': '一号公司', 'kind': 'external'})
        # 密钥和管理密钥：不在日志里，不在留下的任何文件里
        kept = ''.join(p.read_text() for p in self.tmp.iterdir() if p != self.key)
        for secret in (got['client_secret'], KEY, 'decoy-secret'):
            self.assertNotIn(secret, kept + self.said)
        self.assertNotIn(KEY, json.dumps(got))
        # 同名再来一次：拒绝，什么也没建
        self.assertEqual(self.create()['error'], 'name_taken')
        self.assertEqual(len(self.gk.clients), 1)

    def test_what_is_not_allowed_is_refused_before_anything_is_written(self):
        for fields, code in (({'tenant': 't-9'}, 'tenant_not_allowed'), ({'audiences': ['idp-ops-console']}, 'audience_not_allowed'), ({'audiences': []}, 'bad_request'),
                             ({'new_tenant': '新公司'}, 'tenant_not_allowed'), ({'name': ''}, 'bad_request'), ({'name': 'a\nb'}, 'bad_request'), ({'name': 'x' * 129}, 'bad_request'),
                             ({'tenant': 't-1', 'new_tenant': 'x'}, 'bad_request'), ({'tenant': ['t-1']}, 'bad_request'), ({'audiences': 'orders-api'}, 'bad_request'), ({'v': 2}, 'bad_request'), ({'op': 'revoke'}, 'bad_request')):
            got = self.create(**fields)
            self.assertEqual((got['result'], got['error']), ('refused', code), fields)
        self.assertEqual(self.ask(b'not json\n')['error'], 'bad_request')
        self.assertEqual(self.ask(b'x' * 20000)['error'], 'bad_request')
        self.assertEqual(self.gk.writes, [])
        # 不是控制台的账号连上来：一个字也不答
        self.assertIsNone(self.ask({'v': 1, 'op': 'list'}, peer='daemon'))

    def test_a_new_company_is_never_an_existing_one_and_is_remembered(self):
        self.assertEqual(self.create('--new-tenants', new_tenant='别人的公司')['error'], 'tenant_exists')
        self.assertEqual(self.gk.writes, [])
        got = self.create('--new-tenants', new_tenant='新公司')
        self.assertEqual((got['result'], got['tenant_name']), ('created', '新公司'))
        self.assertEqual(json.loads(self.made.read_text()), [{'id': got['tenant_id'], 'name': '新公司'}])
        self.assertEqual(stat.S_IMODE(self.made.stat().st_mode), 0o600)
        self.assertEqual({t['id']: t['name'] for t in self.gk.tenants}, {'t-1': '一号公司', 't-9': '别人的公司', got['tenant_id']: '新公司'})
        # 下一次它在能选的里面；再写一遍名字也不会建第二个
        self.assertEqual(self.ask({'v': 1, 'op': 'list'}, '--new-tenants'),
                         {'result': 'ok', 'tenants': [{'id': 't-1', 'name': '一号公司'}, {'id': got['tenant_id'], 'name': '新公司'}], 'new_tenants': True})
        again = self.create('--new-tenants', new_tenant=' 新公司'.strip(), name='Second')
        self.assertEqual(again['tenant_id'], got['tenant_id'])
        self.assertEqual(len(self.gk.tenants), 3)

    def test_half_made_accounts_are_cleaned_up_and_the_answer_says_what_is_left(self):
        for broken, code in (({'token'}, 'not_created'), ({'audience'}, 'not_created'), ({'token', 'delete'}, 'maybe_created'), ({'create'}, 'maybe_created')):
            self.gk.broken, self.gk.clients = broken, {}
            got = self.create()
            self.assertEqual((got['result'], got['error']), ('failed', code), broken)
            self.assertEqual(len(self.gk.clients), 1 if 'delete' in broken else 0, broken)
            for word in ('made-up-secret', KEY):
                self.assertNotIn(word, json.dumps(got) + self.said)
            if 'delete' in broken: self.assertIn(next(iter(self.gk.clients)), got['detail'])
        # 管理接口连不上：一个写请求也没发出去，所以是没建成，不是不知道
        self.gk.broken = set(); url, self.gk.url = self.gk.url, 'http://127.0.0.1:9'
        self.assertEqual(self.create()['error'], 'not_created')
        self.gk.url = url
        self.key.write_text('SOMETHING_ELSE=1\n')
        self.assertEqual(self.create()['error'], 'onboard_refused')

    def test_the_daily_export_also_reads_the_companies_made_here(self):
        got = self.create('--new-tenants', new_tenant='新公司')
        out = self.tmp / 'exported.json'
        words = [sys.executable, '-I', str(R / 'deploy/install/install/callers_export.py'), '--key-file', str(self.key), '--admin-url', self.gk.url, '--out', str(out), '--tenant', 't-1=一号公司:external']
        for more, want in (((), []), (('--made-file', str(self.made)), [got['client_id']]), (('--made-file', str(self.tmp / 'none.json')), [])):
            done = subprocess.run([*words, *more], capture_output=True, text=True, timeout=60)
            self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
            self.assertEqual([c['subject'] for c in json.loads(out.read_text())['callers']], want)


class Units(unittest.TestCase):
    def test_nothing_is_there_unless_asked_and_only_the_console_unit_grows(self):
        done, plain = ov.OpsSide.units_with(self)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertFalse(set(DOCS + ONBOARD) & set(plain))
        for word in ('docs', 'onboard', 'AF_UNIX', '--api-base', '--fabric-url'):
            self.assertNotIn(word, plain[CONSOLE])
        for ask, more in ((ADDRESSES, ()), (ASK_DOCS, DOCS), (ASK_ONBOARD, ONBOARD)):
            done, asked = ov.OpsSide.units_with(self, *ask)
            self.assertEqual(done.returncode, 0, done.stderr)
            self.assertEqual(sorted(asked), sorted([*plain, *more]))
            self.assertEqual([n for n in plain if plain[n] != asked[n]], [CONSOLE])

    def test_the_page_writer_has_no_credentials_and_reaches_only_this_machine(self):
        _, units = ov.OpsSide.units_with(self, *ASK_DOCS)
        lines = al.lines_of(units[DOCS[0]])
        for want in ('Type=oneshot', 'User=d', 'Group=dg', 'CapabilityBoundingSet=', 'IPAddressDeny=any', 'IPAddressAllow=localhost', 'TemporaryFileSystem=/opt/idp-gateway:ro',
                     f'BindReadOnlyPaths={OPS}/bin {OPS}/docs/source', f'BindPaths={OPS}/docs/status', f'ReadWritePaths=/var/www/docs {OPS}/docs/status', 'NoNewPrivileges=yes', 'ProtectSystem=strict'):
            self.assertIn(want, lines)
        for word in ('key', 'pki', 'EnvironmentFile', 'webhook'):
            self.assertNotIn(word, '\n'.join(lines))
        console = ov.systemd_words(units[CONSOLE])
        for flag, value in (('--docs-pool', 'a'), ('--docs-source', f'{OPS}/docs/source/source.json'), ('--docs-status', f'{OPS}/docs/status/status.json')):
            self.assertEqual(console[console.index(flag) + 1], value)
        self.assertIn(f'ReadWritePaths={OPS}/console -{OPS}/docs/source', units[CONSOLE])

    def test_only_the_helper_gets_the_admin_key_and_what_it_may_do_is_in_the_unit(self):
        _, units = ov.OpsSide.units_with(self, *ASK_ONBOARD, '--callers-file', f'{OPS}/etc/callers.json')
        sock, service = al.lines_of(units[ONBOARD[0]]), al.lines_of(units[ONBOARD[1]])
        for want in ('ListenStream=/run/idp-gateway-ops-onboard/socket', 'SocketUser=root', 'SocketGroup=c', 'SocketMode=0660', 'Accept=yes', 'MaxConnections=4'):
            self.assertIn(want, sock)
        for want in ('StandardInput=socket', 'StandardOutput=journal', 'StandardError=journal', 'CapabilityBoundingSet=', 'ProtectHome=tmpfs', 'BindReadOnlyPaths=/root/gk/.env', 'TemporaryFileSystem=/opt/idp-gateway:ro',
                     f'BindPaths={OPS}/onboard {OPS}/etc', f'ReadWritePaths={OPS}/onboard {OPS}/etc', 'SystemCallFilter=~open_by_handle_at name_to_handle_at'):
            self.assertIn(want, service)
        words = ov.systemd_words(units[ONBOARD[1]])
        self.assertEqual([words[i + 1] for i, w in enumerate(words) if w == '--audience'], ['orders-api', 'shop-api'])
        self.assertEqual([words[i + 1] for i, w in enumerate(words) if w == '--tenant'], ['t-1=一号公司: 甲', 't-2=Two, Ltd.'])
        self.assertEqual(words[words.index('--peer-user') + 1], 'c')
        self.assertNotIn('--new-tenants', words)
        console = units[CONSOLE]
        self.assertIn('RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX\n', console)
        self.assertNotIn('/root/gk/.env', console)
        self.assertNotIn('127.0.0.1:3000', console)
        # 密钥文件是别的账号的：只多那一项 capability
        _, other = ov.OpsSide.units_with(self, *ASK_ONBOARD, '--onboard-key-owner', 'uid 999, mode 660', '--onboard-new-tenants')
        self.assertIn('CapabilityBoundingSet=CAP_DAC_READ_SEARCH', al.lines_of(other[ONBOARD[1]]))
        self.assertIn('--new-tenants', ov.systemd_words(other[ONBOARD[1]]))

    def test_the_daily_export_gets_the_companies_made_on_the_page(self):
        export = ('--callers-file', f'{OPS}/etc/callers.json', '--callers-export-admin-url', 'http://127.0.0.1:3000', '--callers-export-key-file', '/root/gk/.env',
                  '--callers-export-tenants', 't-1=One:external', '--callers-export-key-owner', 'uid 999, mode 660')
        _, plain = ov.OpsSide.units_with(self, *export)
        _, both = ov.OpsSide.units_with(self, *export, *ASK_ONBOARD)
        name = 'idp-gateway-ops-callers-export.service'
        self.assertNotIn('made', plain[name])
        words = ov.systemd_words(both[name])
        self.assertEqual(words[words.index('--made-file') + 1], f'{OPS}/onboard/made.json')
        self.assertIn(f'BindReadOnlyPaths={OPS}/bin {OPS}/onboard', al.lines_of(both[name]))

    def test_wrong_or_partial_settings_are_refused(self):
        def changed(ask, flag, value):
            out = list(ask); out[out.index(flag) + 1] = value; return out
        for bad in (('--api-base', 'http://api.example'), ('--fabric-url', 'https://f.example/?x=1'), ('--docs-user', 'd'), ('--onboard-new-tenants',),
                    ASK_DOCS[len(ADDRESSES):], changed(ASK_DOCS, '--docs-pool', 'zz'), changed(ASK_DOCS, '--docs-user', 'c'), changed(ASK_DOCS, '--docs-dir', '/opt/idp-gateway/web'),
                    changed(ASK_DOCS, '--docs-dir', '/var/../etc'), changed(ASK_DOCS, '--docs-dir', '/'), changed(ASK_DOCS, '--docs-openapi', 'orders=https://out.example/openapi.json'),
                    (*ASK_DOCS, '--docs-openapi', 'orders=http://127.0.0.1:1/x'), ASK_ONBOARD[len(ADDRESSES):], changed(ASK_ONBOARD, '--onboard-audience', 'a b'),
                    changed(ASK_ONBOARD, '--onboard-tenants', 'nothing'), changed(ASK_ONBOARD, '--onboard-tenants', ''), changed(ASK_ONBOARD, '--onboard-key-file', 'relative'), changed(ASK_ONBOARD, '--onboard-admin-url', 'https://gk.example/admin/api')):
            self.assertNotEqual(ov.OpsSide.units_with(self, *bad)[0].returncode, 0, bad)

    def test_systemd_accepts_the_units(self):
        analyze = shutil.which('systemd-analyze')
        if not analyze:
            self.skipTest('systemd-analyze is not installed')
        _, units = ov.OpsSide.units_with(self, *ASK_DOCS, *ASK_ONBOARD[len(ADDRESSES):])
        with tempfile.TemporaryDirectory() as tmp:
            for name in (*DOCS, *ONBOARD):
                (Path(tmp) / name).write_text(units[name])
            for name in (DOCS[1], ONBOARD[0]):
                done = subprocess.run([analyze, 'verify', str(Path(tmp) / name)], capture_output=True, text=True)
                self.assertEqual([l for l in done.stderr.splitlines() if 'idp-gateway-ops-docs' in l or 'idp-gateway-ops-onboard' in l], [], done.stderr)

    def test_the_real_programs_accept_the_generated_commands(self):
        console = ov.go_binary(self, 'gateway-console')
        _, units = ov.OpsSide.units_with(self, *ASK_DOCS, *ASK_ONBOARD[len(ADDRESSES):], '--fabric-url', 'https://fabric.example', '--docs-url', 'https://api.example/docs/')
        with tempfile.TemporaryDirectory() as tmp:
            (Path(tmp) / 'ui').mkdir()
            done = subprocess.run([str(console), *[w.replace(OPS, tmp) for w in ov.systemd_words(units[CONSOLE])][1:]], capture_output=True, text=True, cwd=tmp, timeout=30)
            self.assertEqual(done.returncode, 1, done.stderr)
            self.assertNotIn('flag provided but not defined', done.stderr)
            (Path(tmp) / 'status').mkdir()
            words = [w.replace(f'{OPS}/bin', str(R / 'deploy/install/install')).replace(f'{OPS}/docs', tmp).replace('/var/www/docs', tmp) for w in ov.systemd_words(units[DOCS[0]])]
            done = subprocess.run([sys.executable, *words[1:]], capture_output=True, text=True, timeout=60)
            self.assertEqual(done.returncode, 1, done.stderr)
            self.assertEqual(json.loads((Path(tmp) / 'status/status.json').read_text())['reason'], 'source_unreadable')


class OpsStep(al.OpsStep):
    test_the_step_adds_the_sender_only_when_asked_and_never_shows_the_address = None
    test_what_cannot_work_is_refused_without_showing_the_address = None

    def setUp(self):
        super().setUp()
        out = Path(tempfile.mkdtemp()); self.addCleanup(shutil.rmtree, out, True)
        self.web = out / 'www/docs'
        self.addresses = dict(API_BASE='https://api.example', TOKEN_URL='https://gk.example/oauth2/token')
        self.docs = dict(self.addresses, DOCS_POOL='aa', DOCS_DIR=str(self.web), DOCS_USER='bin', DOCS_OPENAPI='orders=http://127.0.0.1:8099/openapi.json shop=http://127.0.0.1:8098/openapi.json')
        key = self.tmp / 'gk.env'; key.write_text(f'ADMIN_API_KEY={KEY}\n'); key.chmod(0o600)
        self.onboard = dict(self.addresses, ONBOARD_AUDIENCES='orders-api shop-api', ONBOARD_TENANTS='t-1=一号公司;t-2=Two, Ltd.', ONBOARD_ADMIN_URL='http://127.0.0.1:3000', ONBOARD_KEY_FILE=str(key))

    def test_the_step_adds_each_part_only_when_asked(self):
        done = self.ops()
        self.assertEqual(done.returncode, 0, done.stderr)
        plain = self.tree()
        done = self.ops(**self.docs)
        self.assertEqual(done.returncode, 0, done.stderr)
        after = self.tree()
        self.assertEqual(sorted(set(after) - set(plain)), ['bin/docs_site.py', *[f'units/{n}' for n in DOCS]])
        self.assertEqual([n for n in plain if plain[n] != after[n]], [f'units/{CONSOLE}'])
        root = self.tmp / 'ops'
        self.assertEqual([oct(stat.S_IMODE(p.stat().st_mode)) for p in (root / 'docs/source', root / 'docs/status', self.web)], ['0o2750', '0o2750', '0o755'])
        self.assertEqual(after[f'units/{DOCS[0]}'].count(b'--openapi '), 2)
        shutil.rmtree(root)
        self.assertEqual(self.ops().returncode, 0)
        plain = self.tree()
        done = self.ops(**self.onboard)
        self.assertEqual(done.returncode, 0, done.stderr)
        after = self.tree()
        self.assertEqual(sorted(set(after) - set(plain)), ['bin/callers_export.py', 'bin/onboard_client.py', 'bin/onboard_helper.py', *sorted(f'units/{n}' for n in ONBOARD)])
        self.assertEqual([n for n in plain if plain[n] != after[n]], [f'units/{CONSOLE}'])
        self.assertEqual(oct(stat.S_IMODE((root / 'onboard').stat().st_mode)), '0o700')
        self.assertIn('要所有者点头', done.stderr)
        self.assertNotIn(KEY, done.stdout + done.stderr + ''.join(v.decode(errors='replace') for v in after.values()))
        status = self.ops('ops-status', **self.docs, **{k: v for k, v in self.onboard.items() if k not in self.docs}).stdout
        for name in (DOCS[1], ONBOARD[0]):
            self.assertIn(name, status)
        self.assertNotIn('onboard', self.ops('ops-status').stdout)

    def test_what_cannot_work_is_refused(self):
        self.assertEqual(self.ops().returncode, 0)
        plain = self.tree()
        without = lambda d, k: {x: v for x, v in d.items() if x != k}
        for extra in ({'API_BASE': 'http://api.example'}, {'FABRIC_URL': 'fabric.example'}, without(self.docs, 'DOCS_POOL'), without(self.docs, 'API_BASE'), without(self.docs, 'DOCS_DIR'),
                      {**self.docs, 'DOCS_DIR': '/x'}, {**self.docs, 'DOCS_DIR': f'{self.tmp}/web'}, {**self.docs, 'DOCS_DIR': f'{self.tmp}/../x'}, {**self.docs, 'DOCS_USER': self.base['CONSOLE_USER']}, {**self.docs, 'DOCS_POOL': 'zz'},
                      without(self.onboard, 'ONBOARD_AUDIENCES'), without(self.onboard, 'ONBOARD_KEY_FILE'), without(self.onboard, 'TOKEN_URL'), without(self.onboard, 'ONBOARD_TENANTS'), {**self.onboard, 'ONBOARD_NEW_TENANTS': 'yes'}):
            done = self.ops(**extra)
            self.assertEqual(done.returncode, 2, (extra, done.stderr))
            self.assertIn('ops.env', done.stderr)
            self.assertEqual(self.tree(), plain, extra)


class Papers(unittest.TestCase):
    def test_every_code_of_the_helper_has_a_sentence_on_the_page(self):
        helper = ov.text('deploy/install/install/onboard_helper.py')
        listed = set(re.findall(r"'([a-z_]+)'", re.search(r'^ERRORS = \((.*?)\)', helper, re.M | re.S)[1]))
        used = set(re.findall(r"No\('([a-z_]+)'", helper)) | set(re.findall(r"'error': '([a-z_]+)'", helper)) | set(re.findall(r"else '([a-z_]+)', 'detail'", helper))
        self.assertEqual(listed, used)
        said = json.loads(ov.text('console/src/wording.json'))['console_error']
        self.assertEqual(listed - set(said), set())

    def test_the_example_documents_every_key_and_leaves_them_off(self):
        example = ov.text('deploy/install/ops.env.example')
        known = set(re.findall(r'\b((?:DOCS|ONBOARD)_[A-Z_]+|FABRIC_URL|API_BASE|TOKEN_URL)="\$\{', ov.text('deploy/install/install/ops.sh')))
        self.assertEqual(set(re.findall(r'^#((?:DOCS|ONBOARD)_[A-Z_]+|FABRIC_URL|API_BASE|TOKEN_URL)=', example, re.M)), known)
        self.assertEqual(re.findall(r'^(?:DOCS|ONBOARD)_[A-Z_]+=', example, re.M), [])


if __name__ == '__main__':
    unittest.main()
