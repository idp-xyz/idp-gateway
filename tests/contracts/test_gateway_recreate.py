"""install.sh `gateway-recreate` (ADR-0033, "做出来了（没演练过的几条路）"): recreate only the gateway container with the log driver the site.env now says.

The step is for the pools `start` refuses (published by gateway-fabric) and works on any pool. Run against a fake `docker` and a fake `curl` on PATH that
write down what they were asked, so what is checked is the order and the guard, not docker:

  OTLP_STDOUT=local, the configuration in use has no otlp:   refused with exit 3, nothing recreated (a `local` driver with no otlp: records nothing)
  OTLP_STDOUT=local, it has                                  waits for the egress rule for the OTLP address, THEN `up -d agentgateway` with the overlays
                                                             logging-otlp.yml and otlp-env.yml in the file list
  OTLP_STDOUT unset (syslog), no otlp: in the configuration  not guarded (the syslog driver needs no otlp:), no wait, `up -d agentgateway`
The real thing, on a pool with a real gateway container, is tests/integration/bodies/fabric_otlp_rehearsal.py.
"""
import getpass, os, shutil, stat, subprocess, tempfile, unittest
from pathlib import Path

R = Path(__file__).resolve().parents[2]
INSTALL = R / 'deploy/install/install/install.sh'

FAKE_DOCKER = r'''#!/bin/bash
echo "docker $*" >> "$FAKE_LOG"
case " $* " in
  *" ps -q "*) echo cid0123456789;;
  *" logs "*) echo "pinned $FAKE_PIN -> 172.17.0.1";;
  *" inspect "*) echo local;;
esac
exit 0
'''
FAKE_CURL = '#!/bin/bash\nprintf 200\n'


class GatewayRecreate(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        d = Path(self.tmp.name)
        self.bin = d / 'bin'
        self.bin.mkdir()
        for name, text in (('docker', FAKE_DOCKER), ('curl', FAKE_CURL)):
            (self.bin / name).write_text(text)
            (self.bin / name).chmod(0o755)
        self.log = d / 'docker.log'
        self.root = d / 'pool'
        for sub in ('deploy/compose', 'pool/config', 'pki'):
            (self.root / sub).mkdir(parents=True)
        self.d = d

    def site(self, **extra):
        env = dict(ROOT=str(self.root), RUN_USER=getpass.getuser(), POOL_NAME='fake-pool', CARRIER='wanbexpress', READBACK_PORT='28443', STAGING_PORT='28082',
                   CALLERS_LISTEN='127.0.0.1:28080', KEEPER_METRICS_LISTEN='127.0.0.1:9617', ISSUER='https://gk.example.test', CALLER_HOST='api.example.test',
                   PDP_UPSTREAM='h:3000', GATEWAY_IMAGE='img@sha256:abc', LOGD_ADDR='127.0.0.1:5140', OTLP_ADDR='172.17.0.1:4318')
        env.update(extra)
        path = self.d / 'site.env'
        path.write_text(''.join("%s='%s'\n" % kv for kv in env.items() if kv[1] is not None))
        return path

    def run_step(self, site, config_text, timeout=60):
        (self.root / 'pool/config/config.yaml').write_text(config_text)
        env = dict(os.environ, PATH=f'{self.bin}:{os.environ["PATH"]}', FAKE_LOG=str(self.log), FAKE_PIN='172.17.0.1:4318')
        self.log.write_text('')
        return subprocess.run(['bash', str(INSTALL), str(site), 'gateway-recreate'], capture_output=True, text=True, env=env, timeout=timeout)

    def calls(self):
        return self.log.read_text().splitlines()

    def test_refuses_a_local_driver_when_the_configuration_in_use_has_no_otlp(self):
        done = self.run_step(self.site(OTLP_STDOUT='local'), 'gateways: {}\n')
        self.assertEqual(done.returncode, 3, done.stderr)
        self.assertIn('otlp:', done.stderr)
        self.assertFalse([c for c in self.calls() if ' up ' in c + ' '], 'nothing may be recreated')
        done = self.run_step(self.site(OTLP_STDOUT='none'), 'gateways: {}\n')
        self.assertEqual(done.returncode, 3, done.stderr)

    def test_with_otlp_it_waits_for_the_pin_and_then_recreates_with_the_overlays(self):
        done = self.run_step(self.site(OTLP_STDOUT='local'), 'accessLog:\n  otlp:\n    host: 172.17.0.1:4318\n')
        self.assertEqual(done.returncode, 0, done.stderr)
        calls = self.calls()
        up = [i for i, c in enumerate(calls) if ' up -d agentgateway' in c]
        pin = [i for i, c in enumerate(calls) if ' logs ' in c and 'egress-watch' in c]
        self.assertEqual(len(up), 1, calls)
        self.assertTrue(pin and pin[0] < up[0], 'the egress rule for the OTLP address is waited for before the container is recreated')
        self.assertIn('logging-otlp.yml', calls[up[0]])
        self.assertIn('otlp-env.yml', calls[up[0]])
        self.assertNotIn('--force-recreate', calls[up[0]], 'compose recreates it because its creation parameters changed; nothing else is touched')

    def test_the_syslog_driver_needs_no_otlp_and_no_wait(self):
        done = self.run_step(self.site(), 'gateways: {}\n')     # OTLP_STDOUT unset: syslog
        self.assertEqual(done.returncode, 0, done.stderr)
        calls = self.calls()
        self.assertTrue([c for c in calls if ' up -d agentgateway' in c])
        self.assertFalse([c for c in calls if ' logs ' in c], 'no wait for a pin on the syslog driver')
        self.assertFalse([c for c in calls if 'logging-otlp' in c or 'otlp-env' in c])

    def test_the_step_is_in_the_header_and_start_still_refuses_a_fabric_pool(self):
        text = INSTALL.read_text()
        self.assertIn('install.sh <site.env> gateway-recreate', text)
        self.assertIn('start 对它拒绝', text)
        self.assertIn('exit 3', text.split('gateway-recreate)')[1].split(';;')[0].replace('exit 3', 'exit 3'))


if __name__ == '__main__':
    unittest.main()
