"""RECORD_BODIES for egress pools (ADR-0033, "what was done: RECORD_BODIES of the egress pools").

Runs the REAL install.sh `config` step on a fake bundle (the repo's own files laid out as make-bundle.sh does), for both carriers, with the key 0, 1
and unset, with and without OTLP_ADDR, and feeds what it wrote to the real `gateway-control compile`:

  unset / 1, no OTLP   the snapshot is what mksnapshot.py makes from the hand-written provider file: byte for byte what install.sh made before
  unset / 1, OTLP      the compiled snapshot with the OTLP channel (unchanged path)
  0                    a compiled snapshot with none of the recording fields, no req_id, no read-back filter, no otlp: structurally equal to
                       the PRE-ADR-0033 provider file (git 8d9bd01, with the same issuer and host substitutions) for both carriers
  0 with OTLP_ADDR     refused before anything is written
  Fabric               `mkfabric.py base --no-record-bodies` writes pool.record_bodies false; compiled it equals the RECORD_BODIES=0 snapshot
"""
import getpass, json, os, re, shutil, subprocess, tempfile, unittest
from pathlib import Path

import yaml

R = Path(__file__).resolve().parents[2]
GO = shutil.which('go') or '/usr/local/go/bin/go'
CARRIERS = ('wanbexpress', 'sfintl')
ISSUER, HOST = 'https://gk.example.test', 'api.example.test'
RECORDING = {'req_id', 'req_h', 'req_h_masked', 'req_body', 'req_body_size', 'resp_h', 'resp_h_masked', 'resp_body', 'resp_body_size', 'log_via'}
OLD_REV = '8d9bd01'


def old_provider_file(carrier):
    done = subprocess.run(['git', 'show', f'{OLD_REV}:deploy/providers/{carrier}/agentgateway.yaml'], cwd=R, capture_output=True, text=True)
    return done.stdout if done.returncode == 0 else None


def substitute(text):
    for old, new, times in (('      issuer: http://127.0.0.1:27621\n', f'      issuer: {ISSUER}\n', 1), ('hostnames: ["egress-api.idp.test"]', f'hostnames: ["{HOST}"]', 4)):
        assert text.count(old) == times, old
        text = text.replace(old, new)
    return text


@unittest.skipUnless(os.access(GO, os.X_OK), 'no go')
class EgressRecordBodies(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.TemporaryDirectory()
        cls.dir = Path(cls.tmp.name)
        built = subprocess.run([GO, 'build', '-o', str(cls.dir / 'gateway-control'), './cmd/gateway-control'], cwd=R, capture_output=True, text=True)
        assert built.returncode == 0, built.stderr
        b = cls.dir / 'bundle'
        (b / 'install').mkdir(parents=True)
        (b / 'providers').mkdir()
        for f in (R / 'deploy/install/install').iterdir():
            if f.is_file():
                shutil.copy(f, b / 'install' / f.name)
        d = R / 'deploy/providers'
        shutil.copy(d / 'wanbexpress/agentgateway.yaml', b / 'providers/agentgateway.yaml')
        shutil.copy(d / 'sfintl/agentgateway.yaml', b / 'providers/sfintl.agentgateway.yaml')
        for c in CARRIERS:
            shutil.copy(d / c / 'compile-spec.json', b / f'providers/{c}.compile-spec.json')
        cls.bundle = b

    @classmethod
    def tearDownClass(cls):
        cls.tmp.cleanup()

    def pool(self, carrier, name, **site):
        """A fake pool root and its site.env; -> (root, site.env path)."""
        root = self.dir / name
        for sub in ('authz/credentials', 'pool/tls', 'pool/config', 'control/snapshots', 'bin', 'secrets'):
            (root / sub).mkdir(parents=True, exist_ok=True)
        for f in ('policy.json', 'pdp-token', 'credentials/developer-tokens.json', 'credentials/sfintl.apps.json'):
            (root / 'authz' / f).write_text('{}\n')
        (root / 'pool/tls/jwks.json').write_text('{"keys":[]}\n')
        shutil.copy(self.dir / 'gateway-control', root / 'bin/gateway-control')
        env = dict(ROOT=str(root), RUN_USER=getpass.getuser(), POOL_NAME=f'idp-gateway-pool-{name}', CARRIER=carrier, READBACK_PORT='28443',
                   STAGING_PORT='28082', CALLERS_LISTEN='127.0.0.1:28080', KEEPER_METRICS_LISTEN='127.0.0.1:9617', ISSUER=ISSUER, CALLER_HOST=HOST,
                   PDP_UPSTREAM='h:3000', GATEWAY_IMAGE='img@sha256:abc', JWKS_URL='https://jwks.example.test/jwks.json')
        if carrier == 'sfintl':
            env.update(SF_CARRIER_URL='https://sf.example.test/', SF_EGRESS_HOST='sf.example.test:443')
        env.update(site)
        site_env = root / 'site.env'
        site_env.write_text(''.join("%s='%s'\n" % kv for kv in env.items()))
        return root, site_env

    def install(self, site_env, step='config'):
        return subprocess.run(['bash', str(self.bundle / 'install/install.sh'), str(site_env), step], capture_output=True, text=True)

    def snapshot(self, carrier, name, **site):
        root, site_env = self.pool(carrier, name, **site)
        done = self.install(site_env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        return root, (root / 'control/snapshots/pool.yaml').read_text()

    @staticmethod
    def hand(carrier):
        src = R / ('deploy/providers/wanbexpress/agentgateway.yaml' if carrier == 'wanbexpress' else 'deploy/providers/sfintl/agentgateway.yaml')
        return substitute(src.read_text())

    @staticmethod
    def fields(doc):
        return doc['frontendPolicies']['accessLog']

    def test_unset_and_one_are_what_install_sh_made_before(self):
        for carrier in CARRIERS:
            for key in (None, '1'):
                with self.subTest(carrier=carrier, key=key):
                    _, snap = self.snapshot(carrier, f'{carrier}-k{key or "unset"}', **({} if key is None else {'RECORD_BODIES': key}))
                    self.assertEqual(snap, self.hand(carrier), 'byte for byte the hand-written provider file with the two substitutions of mksnapshot.py')
                    self.assertIn('req_id', snap)

    def test_zero_writes_the_configuration_from_before_adr_0033(self):
        for carrier in CARRIERS:
            with self.subTest(carrier=carrier):
                root, snap = self.snapshot(carrier, f'{carrier}-k0', RECORD_BODIES='0')
                doc = yaml.safe_load(snap)
                log = self.fields(doc)
                self.assertEqual(set(log), {'add'}, 'no filter, no otlp, no remove')
                self.assertFalse(RECORDING & set(log['add']))
                for needle in ('req_id', 'req_body', 'resp_body', 'otlp', 'config_dump" ||', 'log_via'):
                    self.assertNotIn(needle, snap)
                # the substitutions mksnapshot made, all still applied: the issuer once, the caller host on every route
                self.assertEqual(snap.count(ISSUER), 1)
                self.assertNotIn('egress-api.idp.test', snap)
                self.assertNotIn('127.0.0.1:27621', snap)
                self.assertEqual(len([h for r in doc['routes'] if r['name'] != 'read-back' for h in r['hostnames']]), 4)
                self.assertTrue(all(r['hostnames'] == [HOST] for r in doc['routes'] if r['name'] != 'read-back'))
                # and the rest of the site-specific values come from the spec, not from the snapshot (SF's carrier URL and egress host are compose / signer settings)
                self.assertNotIn('sf.example.test', snap)
                # what the pool runs today minus the recording fields: structural comparison with the RECORD_BODIES=1 snapshot
                today = yaml.safe_load(self.hand(carrier))
                tlog = self.fields(today)
                self.assertEqual(set(tlog), {'add', 'filter'})
                for d in (today, doc):
                    self.fields(d)['add'] = {k: v for k, v in self.fields(d)['add'].items() if k not in RECORDING}
                    self.fields(d).pop('filter', None)
                self.assertEqual(today, doc, 'against today\'s snapshot only the recording fields and the filter differ')
                spec = json.loads((root / 'control/egress-spec.json').read_text())
                self.assertIs(spec['pool']['record_bodies'], False)
                self.assertNotIn('bodies_otlp', spec['pool'])

    def test_zero_equals_the_pre_adr_0033_provider_file(self):
        for carrier in CARRIERS:
            old = old_provider_file(carrier)
            if old is None:
                self.skipTest(f'{OLD_REV} is not in this clone')
            with self.subTest(carrier=carrier):
                _, snap = self.snapshot(carrier, f'{carrier}-old', RECORD_BODIES='0')
                self.assertEqual(yaml.safe_load(substitute(old)), yaml.safe_load(snap))

    def test_otlp_is_unchanged_and_zero_with_otlp_is_refused(self):
        for carrier in CARRIERS:
            with self.subTest(carrier=carrier):
                otlp = dict(LOGD_ADDR='127.0.0.1:5140', OTLP_ADDR='172.17.0.1:4318')
                root, site_env = self.pool(carrier, f'{carrier}-otlp', **otlp)
                (root / 'secrets/otlp-token').write_text('0123456789abcdefTOKEN0123456789\n')
                done = self.install(site_env)
                self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
                snap = (root / 'control/snapshots/pool.yaml').read_text()
                self.assertIn('otlp:', snap)
                self.assertIn('req_id', snap)
                self.assertIn('config_dump', snap)  # the read-back filter is there on the recording pool
                self.assertIn('0123456789abcdefTOKEN0123456789', snap)
                root, site_env = self.pool(carrier, f'{carrier}-otlp0', RECORD_BODIES='0', **otlp)
                done = self.install(site_env)
                self.assertEqual(done.returncode, 2, done.stdout + done.stderr)
                self.assertIn('RECORD_BODIES=0 与 OTLP_ADDR 不能一起', done.stderr)
                self.assertFalse((root / 'control/snapshots/pool.yaml').exists(), 'nothing is written')

    def test_the_key_is_still_checked(self):
        _, site_env = self.pool('wanbexpress', 'bad', RECORD_BODIES='2')
        done = self.install(site_env)
        self.assertEqual(done.returncode, 2)
        self.assertIn('RECORD_BODIES 只能写 0 或 1', done.stderr)

    def test_the_fabric_pool_base_carries_the_key_and_compiles_to_the_same_snapshot(self):
        mk = R / 'deploy/install/install/mkfabric.py'
        for carrier in CARRIERS:
            spec = R / f'deploy/providers/{carrier}/compile-spec.json'
            # the pool's own authz/policy.json: the example with the placeholders (TENANT-ID-…, CLIENT-ID-…, ACCOUNT-ID-…) replaced by site values
            policy = self.dir / f'{carrier}-site-policy.json'
            policy.write_text(re.sub(r'(TENANT|CLIENT|ACCOUNT)-ID-', r'site-\1-', (R / f'deploy/providers/{carrier}/policy.example.json').read_text()).replace('account-blue', 'acct-site-1').replace('account-green', 'acct-site-2'))
            outs = {}
            for off in (False, True):
                out = self.dir / f'base-{carrier}-{off}.json'
                args = ['python3', '-I', str(mk), 'base', '--spec', str(spec), '--policy', str(policy), '--issuer', ISSUER, '--caller-host', HOST, '--out', str(out)]
                done = subprocess.run(args + (['--no-record-bodies'] if off else []), capture_output=True, text=True)
                self.assertEqual(done.returncode, 0, done.stderr)
                outs[off] = json.loads(out.read_text())
                gw = self.dir / f'fab-{carrier}-{off}.yaml'
                compiled = subprocess.run([str(self.dir / 'gateway-control'), 'compile', '--spec', str(out), '--output-gateway', str(gw), '--output-policy', str(self.dir / 'fab.pol')],
                                          capture_output=True, text=True)
                self.assertIn('"outcome":"COMPILED"', compiled.stdout, compiled.stdout + compiled.stderr)
                outs[off] = (outs[off], gw.read_text())
            self.assertNotIn('record_bodies', outs[False][0]['pool'])
            self.assertIs(outs[True][0]['pool']['record_bodies'], False)
            self.assertIn('req_id', outs[False][1])
            self.assertNotIn('req_id', outs[True][1])
            _, zero = self.snapshot(carrier, f'{carrier}-fab0', RECORD_BODIES='0')
            self.assertEqual(yaml.safe_load(zero), yaml.safe_load(outs[True][1]), 'what the fabric step compiles is what the config step wrote: the check passes')

    def test_the_pool_list_says_false_for_an_egress_pool_with_zero(self):
        mk = R / 'deploy/install/install/mkops.py'
        for carrier in CARRIERS:
            seen = {}
            for key in ('', '1', '0'):
                out = self.dir / f'pools-{carrier}-{key or "unset"}.json'
                line = f'x-{carrier}|egress|/opt/x|127.0.0.1:9617|28091||||{key}'
                done = subprocess.run(['python3', '-I', str(mk), 'pools', '--out', str(out), '--logs-dir', '/var/ops/logs', '--pool', line], capture_output=True, text=True)
                self.assertEqual(done.returncode, 0, done.stderr)
                seen[key] = json.loads(out.read_text())
            self.assertEqual(seen[''], seen['1'], 'unset and 1 are the same list, byte for byte as before')
            self.assertNotIn('record_bodies', json.dumps(seen['']))
            self.assertIn('"record_bodies": false', json.dumps(seen['0']))


if __name__ == '__main__':
    unittest.main()
