#!/usr/bin/env python3
"""export-callers 对着进程内的替身 Gatekeeper（回环、随机端口）跑。不访问任何外部域名。

    python3 -m unittest deploy/install/gk/test_onboard_client.py     （从仓库根）
"""
import contextlib, io, json, os, stat, sys, tempfile, threading, unittest, unittest.mock
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import onboard_client  # noqa: E402

KEY = 'test-admin-key-not-real'


class StubGatekeeper:
    """tenants: {租户 id: [客户端…]}；fail: 这些租户的列表答 500。记下每个请求。"""

    def __init__(self, tenants, fail=()):
        self.tenants, self.fail, self.requests = tenants, set(fail), []
        stub = self

        class H(BaseHTTPRequestHandler):
            def log_message(self, *a): pass

            def _do(self, method):
                stub.requests.append((method, self.path, self.headers.get('X-Admin-Key')))
                code, body = 404, {'error': 'not found'}
                if self.headers.get('X-Admin-Key') != KEY:
                    code, body = 401, {}
                elif method == 'GET' and self.path.startswith('/admin/api/tenants?'):
                    code, body = 200, {'tenants': []}
                elif method == 'GET' and self.path.startswith('/admin/api/tenants/'):
                    rest = self.path[len('/admin/api/tenants/'):]
                    tid, _, tail = rest.partition('/')
                    if tid in stub.tenants and tail == '':
                        code, body = 200, {'id': tid}
                    elif tid in stub.tenants and tail == 'm2m-clients':
                        code, body = (500, {'error': 'boom'}) if tid in stub.fail else (200, {'clients': stub.tenants[tid]})
                raw = json.dumps(body).encode()
                self.send_response(code); self.send_header('Content-Type', 'application/json')
                self.send_header('Content-Length', str(len(raw))); self.end_headers(); self.wfile.write(raw)

            do_GET = lambda self: self._do('GET')
            do_POST = lambda self: self._do('POST')
            do_PUT = lambda self: self._do('PUT')
            do_DELETE = lambda self: self._do('DELETE')
            do_PATCH = lambda self: self._do('PATCH')

        self.server = ThreadingHTTPServer(('127.0.0.1', 0), H)
        self.url = f'http://127.0.0.1:{self.server.server_address[1]}'
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def close(self):
        self.server.shutdown(); self.server.server_close()


def client(cid, name):
    return {'client_id': cid, 'name': name, 'created_at': '2026-12-01T00:00:00Z'}


class ExportCallers(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.out = os.path.join(self.dir.name, 'callers.json')
        self.addCleanup(self.dir.cleanup)

    def read(self):
        with open(self.out) as f:
            return f.read()

    def run_cli(self, stub, *args, key=KEY, out=None):
        argv = ['onboard_client.py', 'export-callers', '--admin-url', stub.url, '--out', out or self.out, *args]
        self.assertTrue(stub.url.startswith('http://127.0.0.1:'))  # 只对着本机的替身
        env = {'ADMIN_API_KEY': key} if key else {}
        buf = io.StringIO()
        with unittest.mock.patch.dict(os.environ, env, clear=False), unittest.mock.patch.object(sys, 'argv', argv), \
                contextlib.redirect_stdout(buf):
            if not key:
                os.environ.pop('ADMIN_API_KEY', None)
            try:
                code = onboard_client.main()
            except SystemExit as e:
                code = e.code
        return code, buf.getvalue()

    def test_writes_the_list_atomically_with_mode_0640_and_only_reads(self):
        stub = StubGatekeeper({'t-int': [client('c-b', 'Parcel app'), client('c-a', 'Billing')],
                               't-ext': [client('c-x', 'Shop One 店')]})
        self.addCleanup(stub.close)
        old = os.umask(0o077)  # 权限不受 umask 影响
        try:
            code, out = self.run_cli(stub, '--tenant', 't-int=Idp Internal:internal', '--tenant', 't-ext=Shop One Ltd:external')
        finally:
            os.umask(old)
        self.assertEqual(code, 0, out)
        self.assertEqual(stat.S_IMODE(os.stat(self.out).st_mode), 0o640)
        doc = json.loads(self.read())
        self.assertEqual(doc['version'], 1)
        self.assertRegex(doc['generated_at'], r'^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$')
        self.assertEqual(doc['callers'], [
            {'subject': 'c-a', 'name': 'Billing', 'tenant_name': 'Idp Internal', 'kind': 'internal'},
            {'subject': 'c-b', 'name': 'Parcel app', 'tenant_name': 'Idp Internal', 'kind': 'internal'},
            {'subject': 'c-x', 'name': 'Shop One 店', 'tenant_name': 'Shop One Ltd', 'kind': 'external'}])
        # 只读：全是 GET；每个租户的客户端列表读一次；带的是管理密钥；密钥不在文件里也不在输出里。
        self.assertTrue(stub.requests and all(m == 'GET' for m, _, _ in stub.requests), stub.requests)
        for tid in ('t-int', 't-ext'):
            self.assertEqual(sum(1 for _, p, _ in stub.requests if p == f'/admin/api/tenants/{tid}/m2m-clients'), 1)
        self.assertTrue(all(k == KEY for _, _, k in stub.requests))
        self.assertNotIn(KEY, self.read() + out)
        self.assertEqual(os.listdir(self.dir.name), ['callers.json'])  # 没有留下临时文件

    def test_a_failure_leaves_the_old_file_untouched(self):
        stub = StubGatekeeper({'t1': [client('c1', 'One')], 't2': [client('c2', 'Two')]}, fail=['t2'])
        self.addCleanup(stub.close)
        with open(self.out, 'w') as f: f.write('OLD')
        code, out = self.run_cli(stub, '--tenant', 't1=T One:internal', '--tenant', 't2=T Two:external')
        self.assertEqual(code, 1, out)
        self.assertEqual(self.read(), 'OLD')
        # 租户不存在：拒绝，退出码 2，旧文件也在。
        code, out = self.run_cli(stub, '--tenant', 't1=T One:internal', '--tenant', 'ghost=Ghost:external')
        self.assertEqual(code, 2, out)
        self.assertEqual(self.read(), 'OLD')
        self.assertEqual(os.listdir(self.dir.name), ['callers.json'])

    def test_replaces_an_existing_list(self):
        stub = StubGatekeeper({'t1': [client('c1', 'One')]})
        self.addCleanup(stub.close)
        with open(self.out, 'w') as f: f.write('OLD')
        os.chmod(self.out, 0o600)
        code, out = self.run_cli(stub, '--tenant', 't1=T One:internal')
        self.assertEqual(code, 0, out)
        self.assertEqual(stat.S_IMODE(os.stat(self.out).st_mode), 0o640)
        self.assertEqual(json.loads(self.read())['callers'][0]['subject'], 'c1')

    def test_bad_arguments_are_refused_before_any_request(self):
        stub = StubGatekeeper({'t1': [client('c1', 'One')]})
        self.addCleanup(stub.close)
        for bad in (['--tenant', 't1=Name'], ['--tenant', 't1=Name:partner'], ['--tenant', '=Name:internal'],
                    ['--tenant', 't1=:internal'], ['--tenant', 't 1=Name:internal'], ['--tenant', 'noequals:internal'],
                    ['--tenant', 't1=A:internal', '--tenant', 't1=B:external'], ['--tenant', 't1=' + 'x' * 200 + ':internal']):
            code, out = self.run_cli(stub, *bad)
            self.assertEqual(code, 2, (bad, out))
        code, _ = self.run_cli(stub, '--tenant', 't1=A:internal', out=os.path.join(self.dir.name, 'no-such-dir', 'x.json'))
        self.assertEqual(code, 2)
        os.symlink('/etc/hostname', os.path.join(self.dir.name, 'link.json'))
        code, _ = self.run_cli(stub, '--tenant', 't1=A:internal', out=os.path.join(self.dir.name, 'link.json'))
        self.assertEqual(code, 2)
        code, _ = self.run_cli(stub, '--tenant', 't1=A:internal', key='')
        self.assertEqual(code, 2)
        self.assertEqual(stub.requests, [])
        self.assertFalse(os.path.exists(self.out))

    def test_unusable_clients_are_skipped_and_reported_and_duplicates_fail(self):
        stub = StubGatekeeper({'t1': [client('ok-1', 'Fine'), client('bad id', 'Spaces'), client('ok-2', ''),
                                      client('ok-3', 'a\nb'), {'name': 'no id'}],
                               't2': [client('ok-1', 'Again')]})
        self.addCleanup(stub.close)
        code, out = self.run_cli(stub, '--tenant', 't1=T:internal')
        self.assertEqual(code, 0, out)
        self.assertIn('跳过 4 个', out)
        self.assertEqual([c['subject'] for c in json.loads(self.read())['callers']], ['ok-1'])
        os.unlink(self.out)
        code, out = self.run_cli(stub, '--tenant', 't1=T:internal', '--tenant', 't2=U:external')
        self.assertEqual(code, 1, out)
        self.assertFalse(os.path.exists(self.out))


if __name__ == '__main__':
    import unittest.mock  # noqa: F401
    unittest.main()
