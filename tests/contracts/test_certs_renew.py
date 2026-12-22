"""Renewing a pool's certificates: `mkpki.sh --renew` with the real openssl, and the guards and the order of `install.sh certs-renew` against a fake docker.

What a caller sees, and that every port really presents the new certificate, is measured on real pools by tests/integration/bodies/cert_renewal_rehearsal.py.
"""
import getpass, os, shutil, subprocess, tempfile, unittest
from pathlib import Path

R = Path(__file__).resolve().parents[2]
INSTALL = R / 'deploy/install/install/install.sh'
MKPKI = R / 'deploy/install/install/mkpki.sh'

# a container started "now" the first time it is asked about, and again after every restart; the address never changes
FAKE_DOCKER = r'''#!/bin/bash
echo "docker $*" >> "$FAKE_LOG"
last="${!#}"
case " $* " in
  *" ps -q "*) echo "$last";;
  *" inspect "*StartedAt*) cat "$FAKE_STATE/$last";;
  *" inspect "*) echo "192.0.2.7 ";;
  *" restart "*) [ "$last" = "${FAKE_FAIL:-}" ] && exit 1; date -u +%FT%T.%NZ > "$FAKE_STATE/$last";;
esac
exit 0
'''
FAKE_CURL = '#!/bin/bash\nprintf 200\n'
# s_client answers with the certificate on disk that belongs to the port; everything else is the real openssl
FAKE_OPENSSL = r'''#!/bin/bash
if [ "$1" = s_client ]; then
  case "$*" in *:9443*) f=gatekeeper;; *:8443*) f=pdp;; *) f=gateway-readback;; esac
  exec cat "$FAKE_PKI/$f.crt"
fi
exec "$REAL_OPENSSL" "$@"
'''


def openssl(*a):
    return subprocess.run(['openssl', *a], capture_output=True, text=True, check=True).stdout.strip()


def names(crt):
    return openssl('x509', '-in', str(crt), '-noout', '-ext', 'subjectAltName,extendedKeyUsage')


def serials(d):
    return {f.name: openssl('x509', '-in', str(f), '-noout', '-serial') for f in Path(d).glob('*.crt')}


def digest(d):
    return {f.name: f.read_bytes() for f in Path(d).iterdir() if f.is_file()}


@unittest.skipUnless(shutil.which('openssl'), 'openssl')
class Renew(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.made = tempfile.TemporaryDirectory()
        cls.addClassCleanup(cls.made.cleanup)
        cls.pki0 = Path(cls.made.name) / 'pki'
        subprocess.run(['bash', str(MKPKI), str(cls.pki0)], check=True, capture_output=True)
        subprocess.run(['bash', str(MKPKI), str(cls.pki0), '--server-leaf', 'two-names', 'spiffe://idp.test/x', 'a.idp.test,b.idp.test'], check=True, capture_output=True)

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.d = Path(self.tmp.name)
        self.root = self.d / 'pool'
        for sub in ('deploy/compose', 'pool/tls', 'pool/config', 'control/tls', 'pdp-tls'):
            (self.root / sub).mkdir(parents=True)
        self.pki = self.root / 'pki'
        shutil.copytree(self.pki0, self.pki)

    # ---- mkpki.sh --renew
    def renew(self, days, out=None):
        out = out or Path(tempfile.mkdtemp(dir=self.d))
        return out, subprocess.run(['bash', str(MKPKI), str(self.pki), '--renew', str(days), str(out)], capture_output=True, text=True)

    def test_signs_new_pairs_with_the_same_names_and_touches_nothing(self):
        before = digest(self.pki)
        out, done = self.renew(400)
        self.assertEqual(done.returncode, 0, done.stderr)
        after = digest(self.pki)
        after.pop('ca.srl', None), before.pop('ca.srl', None)
        self.assertEqual(before, after)
        self.assertEqual({f.stem for f in out.glob('*.crt')}, {f.stem for f in self.pki.glob('*.crt')} - {'ca'})
        old, new = serials(self.pki), serials(out)
        for f in out.glob('*.crt'):
            self.assertEqual(names(f), names(self.pki / f.name), f.name)
            self.assertNotEqual(old[f.name], new[f.name])
            self.assertEqual(openssl('x509', '-in', str(f), '-noout', '-pubkey'), openssl('pkey', '-in', str(f.with_suffix('.key')), '-pubout'))
            self.assertNotEqual(f.with_suffix('.key').read_bytes(), (self.pki / f.name).with_suffix('.key').read_bytes())
            openssl('verify', '-CAfile', str(self.pki / 'ca.crt'), str(f))
        self.assertEqual(len(set(new.values())), len(new), 'serial numbers are unique')

    def test_only_what_is_due_and_only_its_own_leaves(self):
        out, done = self.renew(30)
        self.assertEqual((done.returncode, list(out.iterdir())), (0, []))
        other = self.d / 'other'
        subprocess.run(['bash', str(MKPKI), str(other), '--ops-ca'], check=True, capture_output=True)
        shutil.copy(other / 'ca.crt', self.pki / 'ops-ca.crt')            # another CA, no key next to it
        for ext in ('crt', 'key'):
            shutil.copy(other / f'ops-console.{ext}', self.pki / f'foreign.{ext}')   # a leaf of another CA
        out, done = self.renew(400)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertFalse({'ca.crt', 'ops-ca.crt', 'foreign.crt'} & {f.name for f in out.iterdir()})
        self.assertIn('foreign', done.stderr)

    def test_refuses_without_the_ca_key_and_a_directory_with_something_in_it(self):
        out, done = self.renew(400, self.pki)
        self.assertEqual(done.returncode, 2)
        (self.pki / 'ca.key').unlink()
        out, done = self.renew(400)
        self.assertEqual((done.returncode, list(out.iterdir())), (1, []))
        self.assertFalse((self.pki / 'ca.key').exists(), 'no new CA')

    # ---- install.sh certs-renew, certs-restore
    def step(self, *step, fail=''):
        binary, state = self.d / 'bin', self.d / 'state'
        if not binary.exists():
            binary.mkdir(), state.mkdir()
            for name, text in (('docker', FAKE_DOCKER), ('curl', FAKE_CURL), ('openssl', FAKE_OPENSSL)):
                (binary / name).write_text(text)
                (binary / name).chmod(0o755)
            for svc in ('gateway-authz', 'pdp-mtls', 'agentgateway'):
                (state / svc).write_text(subprocess.run(['date', '-u', '+%FT%T.%NZ'], capture_output=True, text=True).stdout)
        env = dict(ROOT=str(self.root), RUN_USER=getpass.getuser(), POOL_NAME='fake-pool', CARRIER='wanbexpress', READBACK_PORT='28443', STAGING_PORT='28082',
                   CALLERS_LISTEN='127.0.0.1:28080', KEEPER_METRICS_LISTEN='127.0.0.1:9617', ISSUER='https://gk.example.test', CALLER_HOST='api.example.test',
                   PDP_UPSTREAM='h:3000', GATEWAY_IMAGE='img@sha256:abc')
        site = self.d / 'site.env'
        site.write_text(''.join("%s='%s'\n" % kv for kv in env.items()))
        log = self.d / 'docker.log'
        log.write_text('')
        done = subprocess.run(['bash', str(INSTALL), str(site), *step], capture_output=True, text=True, timeout=60,
                              env=dict(os.environ, PATH=f'{binary}:{os.environ["PATH"]}', FAKE_LOG=str(log), FAKE_STATE=str(state), FAKE_PKI=str(self.pki),
                                       FAKE_FAIL=fail, REAL_OPENSSL=shutil.which('openssl')))
        did = [c.split(' -p fake-pool ')[1].split(' ', 2) for c in log.read_text().splitlines() if ' restart ' in c or ' forget' in c]
        return done, ['forget' if c[-1].endswith('forget') else c[-1] for c in did]

    def test_restarts_one_at_a_time_gateway_last_and_keeps_the_old_pair(self):
        old = serials(self.pki)
        done, did = self.step('certs-renew', '400')
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual([d.split()[-1] for d in did], ['gateway-authz', 'pdp-mtls', 'forget', 'agentgateway'])
        new = serials(self.pki)
        self.assertEqual({k for k in old if old[k] == new[k]}, {'ca.crt'})
        kept = list(self.root.glob('pki-before-*'))
        self.assertEqual(len(kept), 1)
        self.assertEqual(kept[0].stat().st_mode & 0o777, 0o700)
        self.assertEqual(serials(kept[0]), {k: v for k, v in old.items() if k != 'ca.crt'})
        for d, src, dst in (('pool/tls', 'gateway', 'gateway'), ('control/tls', 'gateway-readback', 'gateway-readback'), ('pdp-tls', 'pdp', 'server')):
            for ext, mode in (('crt', 0o644), ('key', 0o600)):
                f = self.root / d / f'{dst}.{ext}'
                self.assertEqual(f.read_bytes(), (self.pki / f'{src}.{ext}').read_bytes())
                self.assertEqual(f.stat().st_mode & 0o777, mode)
        self.assertFalse(list(self.root.glob('.pki-new.*')), 'the working copy with the new keys is gone')
        # nothing is due now: nothing is touched
        done, did = self.step('certs-renew')
        self.assertEqual((done.returncode, did), (0, []), done.stderr)
        self.assertEqual(serials(self.pki), new)
        # and back
        done, did = self.step('certs-restore', str(kept[0]))
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual([d.split()[-1] for d in did], ['gateway-authz', 'pdp-mtls', 'forget', 'agentgateway'])
        self.assertEqual(serials(self.pki), old)

    def test_a_run_that_stopped_half_way_is_finished_by_the_next(self):
        done, did = self.step('certs-renew', '400', fail='pdp-mtls')
        self.assertNotEqual(done.returncode, 0)
        new = serials(self.pki)
        done, did = self.step('certs-renew')
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual([d.split()[-1] for d in did], ['pdp-mtls', 'forget', 'agentgateway'])
        self.assertEqual(serials(self.pki), new, 'nothing is signed a second time')

    def test_a_pair_that_does_not_match_is_refused_before_anything_moves(self):
        bad = self.d / 'bad'
        bad.mkdir()
        shutil.copy(self.pki / 'pdp.crt', bad / 'pdp.crt')
        shutil.copy(self.pki / 'gateway.key', bad / 'pdp.key')
        before = digest(self.pki)
        done, did = self.step('certs-restore', str(bad))
        self.assertEqual((done.returncode, did), (1, []))
        self.assertEqual(digest(self.pki), before)

    def test_certs_only_reads(self):
        before = digest(self.pki)
        done, did = self.step('certs')
        self.assertEqual((done.returncode, did), (0, []), done.stderr)
        self.assertRegex(done.stdout, r'gatekeeper\.crt +36[45] ')
        self.assertEqual(digest(self.pki), before)


if __name__ == '__main__':
    unittest.main()
