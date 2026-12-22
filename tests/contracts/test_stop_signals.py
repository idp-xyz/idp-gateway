"""The Go programs that run inside the pinned nginx image, and how they are told to stop.

OFFLINE. That image's StopSignal is SIGQUIT, so `docker stop` and `compose restart` send SIGQUIT. A program that only
handles SIGINT and SIGTERM then dumps its goroutines and exits 2 with requests in flight. Every command a compose file
runs in that image takes the shared helper, internal/platform/stopsignal. The files are not given a stop_signal: that
would recreate the containers of a running pool.
"""
import re, sys, unittest
from pathlib import Path
import yaml

R = Path(__file__).resolve().parents[2]
text = lambda path: (R / path).read_text(encoding='utf-8')
sys.path.insert(0, str(R / 'deploy/install/install'))
import mkbridge  # noqa: E402


def documents():
    """(name, parsed file) of every compose file a pool or the console is run from, the generated bridge included."""
    for directory in ('deploy/compose', 'deploy/install/compose'):
        for path in sorted((R / directory).glob('*.yml')):
            doc = yaml.safe_load(path.read_text(encoding='utf-8'))
            if isinstance(doc, dict) and 'services' in doc:
                yield str(path.relative_to(R)), doc
    bridge = {'listen_port': 8443, 'gateway_name': 'bridge.idp.test', 'backends': [{'network': 'app', 'wait': 15}]}
    yield 'mkbridge.py', yaml.safe_load(mkbridge.compose_overlay(bridge))


def programs():
    """{command: [(file, service)]}: the host binaries mounted into the nginx image and run by an entrypoint."""
    merged = {}
    for name, doc in documents():
        for service, body in doc['services'].items():
            merged.setdefault(service, []).append((name, body))
    found = {}
    for service, parts in merged.items():
        if not any('/nginx' in body.get('image', '') for _, body in parts):
            continue
        for name, body in parts:
            entrypoint = body.get('entrypoint')
            if entrypoint is None:
                continue
            for command in re.findall(r'/usr/local/bin/([a-z0-9-]+)', ' '.join(entrypoint)):
                found.setdefault(command, []).append((name, service))
    return found


class StopSignals(unittest.TestCase):
    COMMANDS = {'authz-state', 'gateway-authz', 'gateway-control', 'gateway-limiter', 'provider-signer',
                'sf-token-coordinator'}

    def test_these_are_the_commands_in_the_nginx_image(self):
        self.assertEqual(set(programs()), self.COMMANDS)

    def test_each_takes_the_shared_stop_signals(self):
        for command in sorted(programs()):
            with self.subTest(command):
                source = text(f'cmd/{command}/main.go')
                self.assertIn('stopsignal.NotifyContext(', source)
                self.assertNotRegex(source, r'\bsignal\.Notify')

    def test_the_helper_handles_sigquit(self):
        source = text('internal/platform/stopsignal/stopsignal.go')
        self.assertRegex(source, r'syscall\.SIGINT, syscall\.SIGTERM, syscall\.SIGQUIT\}')

    def test_no_compose_file_overrides_their_stop_signal(self):
        services = {service for places in programs().values() for _, service in places}
        for name, doc in documents():
            for service in services & set(doc['services']):
                with self.subTest(file=name, service=service):
                    self.assertNotIn('stop_signal', doc['services'][service])

    def test_a_shell_entrypoint_execs_the_program(self):
        """A shell that stayed as pid 1 would get the signal instead of the program."""
        shells = [(name, service, body['entrypoint']) for name, doc in documents()
                  for service, body in doc['services'].items()
                  if body.get('entrypoint', [''])[0] == '/bin/sh' and '/usr/local/bin/' in ' '.join(body['entrypoint'])]
        self.assertEqual([(name, service) for name, service, _ in shells], [('deploy/compose/coordinators.yml', 'gateway-authz')])
        for name, service, entrypoint in shells:
            with self.subTest(file=name, service=service):
                self.assertRegex(' '.join(entrypoint), r'(?m)^exec /usr/local/bin/gateway-authz ')

    def test_the_signer_gets_longer_than_one_carrier_exchange(self):
        signer = yaml.safe_load(text('deploy/compose/provider-signer.yml'))['services']['signer']
        default = re.search(r'"carrier-timeout", (\d+)\*time\.Second', text('cmd/provider-signer/main.go'))
        given = [a.split('=', 1)[1] for a in signer['command'] if a.startswith('--carrier-timeout=')]
        carrier = int(given[0].rstrip('s') if given else default.group(1))
        grace = int(signer['stop_grace_period'].rstrip('s'))
        self.assertGreater(grace, carrier)
        shutdown = max(int(n) for n in re.findall(r'context\.WithTimeout\(context\.Background\(\), (\d+)\*time\.Second\)',
                                                  text('cmd/provider-signer/main.go')))
        self.assertGreater(grace, shutdown)


if __name__ == '__main__':
    unittest.main()
