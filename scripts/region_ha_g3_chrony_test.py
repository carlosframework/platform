"""Offline fixed-box convergence tests. Only copied scripts use fixture paths."""
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / 'scripts/region-ha-g3/chrony-fixed-box.sh'
TEMPLATE = ROOT / 'infra/modules/region-host/group-init.sh.tftpl'
CONF = 'server 169.254.169.123 prefer iburst minpoll 4 maxpoll 4\n'
APT_UPDATE = ['apt-get', '-q', '-o', 'DPkg::Lock::Timeout=120', 'update']
APT_INSTALL = ['apt-get', '-y', '-q', '-o', 'DPkg::Lock::Timeout=120',
               '-o', 'Dpkg::Options::=--force-confold', 'install', 'chrony']
ROLLBACK = ('To restore the previous time service, run NEEDRESTART_MODE=l '
            'DEBIAN_FRONTEND=noninteractive apt-get -y -q -o DPkg::Lock::Timeout=120 '
            'install systemd-timesyncd. This removes chrony.')
WITNESS = ['systemd-run', '--wait', '--pipe', '--quiet', '--collect',
           '-p', 'RuntimeMaxSec=30', '-p', 'User=carlos',
           '-p', 'NoNewPrivileges=yes', '-p', 'ProtectSystem=strict',
           '-p', 'RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX',
           '-p', 'SystemCallFilter=@system-service', '/usr/bin/chronyc', '-c', 'tracking']
SHIM = '''#!/usr/bin/python3
import json, os, pathlib, shutil, sys
name = pathlib.Path(sys.argv[0]).name
args = sys.argv[1:]
with open(os.environ['CALLS'], 'a') as log:
    log.write(json.dumps([name] + args) + '\\n')
if os.environ.get('FAIL_AT') == name + ' ' + ' '.join(args):
    sys.exit(1)
if name == 'id':
    print(os.environ.get('TEST_UID', '0'))
elif name == 'dpkg-query':
    package = args[-1]
    installed = pathlib.Path(os.environ['INSTALLED']).exists()
    state = 'install ok installed' if installed or package == 'systemd-timesyncd' else 'unknown ok not-installed'
    if installed and package == 'systemd-timesyncd':
        state = 'deinstall ok config-files'
    print(package + ' ' + state)
elif name == 'apt-get':
    assert os.environ.get('NEEDRESTART_MODE') == 'l'
    assert os.environ.get('DEBIAN_FRONTEND') == 'noninteractive'
    if 'install' in args:
        pathlib.Path(os.environ['INSTALLED']).touch()
elif name == 'systemctl' and args[0] in ('is-enabled', 'is-active'):
    if args[0] == 'is-enabled':
        state = os.environ.get('CHRONY_ENABLED', 'enabled')
    elif args[-1] == 'chrony.service':
        state = os.environ.get('CHRONY_ACTIVE', 'active')
    else:
        state = os.environ.get('TIMESYNCD_ACTIVE', 'inactive')
    print(state)
    sys.exit(0 if state in ('enabled', 'active') else 1)
elif name == 'chronyc' and args == ['-n', 'sources']:
    print(os.environ.get('SOURCES', '^* 169.254.169.123 3 4 377 1 +0ns[+0ns] +/- 1ms'))
elif name == 'systemd-run':
    print('A9FEA97B,169.254.169.123,3,0,0.000001,0,0,0,0,0,0,0,Normal')
elif name == 'install':
    assert args[:6] == ['-o', 'root', '-g', 'root', '-m', '0644']
    shutil.copyfile(args[6], args[7])
    pathlib.Path(args[7]).chmod(0o644)
'''


class ChronyFixedBoxTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(dir=os.environ.get('TMPDIR', str(Path.home() / '.cache')))
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.marker = self.root / 'etc/carlos'
        self.marker.mkdir(parents=True)
        self.conf = self.root / 'etc/chrony/conf.d/carlos-fixed.conf'
        self.conf.parent.mkdir(parents=True)
        self.bin = self.root / 'bin'
        self.bin.mkdir()
        for name in ('id', 'apt-get', 'dpkg-query', 'systemctl', 'chronyc', 'systemd-run', 'install', 'sleep'):
            shim = self.bin / name
            shim.write_text(SHIM)
            shim.chmod(0o700)
        self.log = self.root / 'calls'
        self.installed = self.root / 'installed'
        self.env = dict(os.environ, PATH=str(self.bin) + ':' + os.environ['PATH'],
                        CALLS=str(self.log), INSTALLED=str(self.installed), TMPDIR=str(self.root))

    def run_script(self, *args, **env):
        # No production override for root paths. Rewrite only a temporary copy.
        source = SCRIPT.read_text().replace('/etc/carlos', str(self.marker))
        source = source.replace('/etc/chrony', str(self.root / 'etc/chrony'))
        result = subprocess.run(['bash', '-c', source, 'chrony-fixed-box.sh', *args],
                                env=dict(self.env, **env), stdin=subprocess.DEVNULL,
                                capture_output=True, text=True, timeout=15)
        calls = [json.loads(line) for line in self.log.read_text().splitlines()] if self.log.exists() else []
        return result, calls

    def ready(self):
        self.installed.touch()
        self.conf.write_text(CONF)

    def test_happy_path_and_idempotence(self):
        for run in range(2):
            self.log.unlink(missing_ok=True)
            before = self.conf.stat() if self.conf.exists() else None
            result, calls = self.run_script()
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(self.conf.read_text(), CONF)
            self.assertEqual(self.conf.stat().st_mode & 0o777, 0o644)
            expected = ['id', 'dpkg-query', 'dpkg-query', 'apt-get', 'apt-get',
                        'dpkg-query', 'dpkg-query']
            expected += ['install', 'systemctl', 'systemctl'] if run == 0 else ['systemctl']
            expected += ['chronyc', 'chronyc', 'systemd-run']
            self.assertEqual([c[0] for c in calls], expected)
            self.assertEqual(calls[3:5], [APT_UPDATE, APT_INSTALL])
            self.assertIn(['systemctl', 'enable', 'chrony.service'], calls)
            self.assertEqual(calls[-3:-1], [['chronyc', '-n', 'sources'],
                                          ['chronyc', 'waitsync', '20', '2']])
            self.assertEqual(calls[-1], WITNESS)
            if run == 0:
                self.assertIn(['systemctl', 'restart', 'chrony.service'], calls)
                self.assertEqual(calls[7][1:7], ['-o', 'root', '-g', 'root', '-m', '0644'])
                self.assertFalse(Path(calls[7][-2]).exists(), 'staging file leaked')
            else:
                self.assertNotIn(['systemctl', 'restart', 'chrony.service'], calls)
                self.assertEqual(self.conf.stat().st_mtime_ns, before.st_mtime_ns)
            self.assertIn('chrony unknown ok not-installed' if run == 0 else 'chrony install ok installed', result.stdout)
            self.assertIn('Package states before installation.', result.stdout)
            self.assertIn('Package states after installation.', result.stdout)
            self.assertIn('systemd-timesyncd deinstall ok config-files', result.stdout)
            self.assertIn('A9FEA97B,169.254.169.123', result.stdout)
            self.assertIn('Chrony checks passed.', result.stdout)

    def test_check_only_reads(self):
        self.ready()
        before = self.conf.stat()
        result, calls = self.run_script('--check')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual([c[0] for c in calls], ['id', 'dpkg-query', 'dpkg-query',
                         'systemctl', 'systemctl', 'systemctl', 'chronyc', 'systemd-run'])
        self.assertIn(['systemctl', 'is-enabled', 'chrony.service'], calls)
        self.assertIn(['systemctl', 'is-active', 'systemd-timesyncd.service'], calls)
        self.assertIn('Chrony service enablement is enabled.', result.stdout)
        self.assertIn('Systemd timesyncd service activity is inactive.', result.stdout)
        self.assertNotIn(ROLLBACK, result.stdout + result.stderr)
        self.assertEqual(calls[-1], WITNESS)
        self.assertEqual(self.conf.stat().st_mtime_ns, before.st_mtime_ns)
        self.assertEqual(self.conf.read_text(), CONF)

    def test_non_root(self):
        result, calls = self.run_script(TEST_UID='1000')
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(calls, [['id', '-u']])

    def test_missing_marker(self):
        self.marker.rmdir()
        result, calls = self.run_script()
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(calls, [['id', '-u']])

    def test_symlink_conf_and_parents(self):
        target = self.root / 'target'
        target.write_text('untouched\n')
        for mode in ((), ('--check',)):
            self.conf.symlink_to(target)
            result, calls = self.run_script(*mode)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(calls, [['id', '-u']])
            self.assertEqual(target.read_text(), 'untouched\n')
            self.conf.unlink()
            self.log.unlink()
        self.conf.symlink_to(self.root / 'absent')
        result, calls = self.run_script()
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(calls, [['id', '-u']])
        self.conf.unlink()
        self.log.unlink()
        self.conf.parent.rmdir()
        self.conf.parent.symlink_to(self.root, target_is_directory=True)
        result, calls = self.run_script()
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(calls, [['id', '-u']])

    def test_no_source_stops_after_twenty_tries(self):
        for source in ('', '^? 169.254.169.123', '^* 169.254.169.1234', '^* 192.0.2.1'):
            with self.subTest(source=source):
                self.log.unlink(missing_ok=True)
                result, calls = self.run_script(SOURCES=source)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(calls.count(['chronyc', '-n', 'sources']), 20)
                self.assertEqual(calls.count(['sleep', '1']), 20)
                self.assertNotIn(['chronyc', 'waitsync', '20', '2'], calls)
                self.assertNotIn(WITNESS, calls)
                self.assertTrue(self.installed.exists())
                self.assertIn('20', result.stderr)
                self.assertIn(ROLLBACK, result.stderr)

    def test_candidate_source_passes(self):
        result, _ = self.run_script(SOURCES='^+ 169.254.169.123')
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_check_refuses_missing_package_or_wrong_conf(self):
        self.conf.write_text(CONF)
        result, calls = self.run_script('--check')
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn('apt-get', [c[0] for c in calls])
        self.ready()
        for content in ('', CONF.replace('minpoll 4', 'minpoll 6'), CONF + 'pool example.invalid\n'):
            self.conf.write_text(content)
            result, calls = self.run_script('--check')
            self.assertNotEqual(result.returncode, 0)
            self.assertNotIn(WITNESS, calls)

    def test_waitsync_and_sandbox_failures(self):
        for failure in ('chronyc waitsync 20 2', ' '.join(WITNESS)):
            with self.subTest(failure=failure):
                self.log.unlink(missing_ok=True)
                result, calls = self.run_script(FAIL_AT=failure)
                self.assertNotEqual(result.returncode, 0)
                self.assertNotIn('Chrony checks passed.', result.stdout)
                self.assertIn(ROLLBACK, result.stderr)
                if failure.startswith('chronyc'):
                    self.assertNotIn(WITNESS, calls)

    def test_mutation_commands_fail_closed(self):
        for failure in (' '.join(APT_UPDATE), ' '.join(APT_INSTALL),
                        'systemctl enable chrony.service', 'systemctl restart chrony.service'):
            with self.subTest(failure=failure):
                self.log.unlink(missing_ok=True)
                self.conf.unlink(missing_ok=True)
                self.installed.unlink(missing_ok=True)
                result, calls = self.run_script(FAIL_AT=failure, CHRONY_ACTIVE='inactive')
                self.assertNotEqual(result.returncode, 0)
                self.assertNotIn(WITNESS, calls)
                self.assertNotIn('Chrony checks passed.', result.stdout)
                self.assertIn(failure, result.stderr)
                self.assertRegex(result.stderr, r'Command failed at line [0-9]+: [^\n]+\. '
                                 r'Check the command error and the current state below\.\n')
                self.assertIn(ROLLBACK, result.stderr)
                self.assertIn('Current package states.', result.stderr)
                self.assertIn('chrony ', result.stderr)
                self.assertIn('systemd-timesyncd ', result.stderr)
                self.assertIn('Chrony service activity is inactive.', result.stderr)
                self.assertIn('Systemd timesyncd service activity is inactive.', result.stderr)

    def test_rollback_matches_runbook(self):
        self.assertIn(ROLLBACK, SCRIPT.read_text())
        self.assertIn('To restore the previous time daemon, run NEEDRESTART_MODE=l '
                      'DEBIAN_FRONTEND=noninteractive apt-get -y -q -o DPkg::Lock::Timeout=120 '
                      'install systemd-timesyncd. This removes chrony.',
                      (ROOT / 'docs/region-ha-runbook.md').read_text())

    def test_check_failures_never_suggest_rollback(self):
        self.ready()
        for env in ({'CHRONY_ENABLED': 'disabled'}, {'TIMESYNCD_ACTIVE': 'active'},
                    {'SOURCES': ''}, {'FAIL_AT': ' '.join(WITNESS)}):
            with self.subTest(env=env):
                self.log.unlink(missing_ok=True)
                result, calls = self.run_script('--check', **env)
                self.assertNotEqual(result.returncode, 0)
                self.assertNotIn('install systemd-timesyncd', result.stdout + result.stderr)
                self.assertNotIn('apt-get', [c[0] for c in calls])
                self.assertNotIn('install', [c[0] for c in calls])
                self.assertTrue(all(c[1] in ('is-active', 'is-enabled')
                                    for c in calls if c[0] == 'systemctl'))

    def test_restarts_for_first_install_or_changed_config(self):
        for installed, config in ((False, CONF), (True, CONF.replace('minpoll 4', 'minpoll 6'))):
            with self.subTest(installed=installed):
                self.log.unlink(missing_ok=True)
                self.installed.unlink(missing_ok=True)
                if installed:
                    self.installed.touch()
                self.conf.write_text(config)
                result, calls = self.run_script()
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn(['systemctl', 'restart', 'chrony.service'], calls)
                self.assertEqual(self.conf.read_text(), CONF)

    def test_unknown_arguments_refused(self):
        for args in (('--typo',), ('--check', 'extra')):
            result, calls = self.run_script(*args)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(calls, [])

    def test_conf_matches_group_template(self):
        expected = re.search(r"'(?P<conf>server 169\.254\.169\.123[^']+)'", TEMPLATE.read_text()).group('conf')
        actual = re.search(r"'(?P<conf>server 169\.254\.169\.123[^']+)'", SCRIPT.read_text()).group('conf')
        self.assertEqual(actual, expected)

    def test_forbidden_commands(self):
        source = SCRIPT.read_text()
        forbidden = (r'(?m)(?:^|[;|&\n])\s*(?:exec\s+|sudo\s+)?(?:/\S*/)?'
                     r'(?:reboot|kill|stop|shutdown|poweroff)(?=\s|[;|&]|$)'
                     r'|\bsystemctl\b[^\n;|&]*\bstop\b'
                     r'|\bsystemctl\b[^\n;|&]*\brestart\b[^\n;|&]*\bcarlos(?:[-.\s]|$)'
                     r'|host\.env')
        self.assertNotRegex(source, forbidden)
        for command in ('stop chrony', 'shutdown -h now', '/sbin/poweroff',
                        'systemctl --no-block stop chrony',
                        'systemctl restart --no-block carlos-edge.service'):
            self.assertRegex(command, forbidden)
        for allowed in ('systemctl restart chrony.service', 'echo stopping.', 'echo poweroffline.'):
            self.assertNotRegex(allowed, forbidden)
        self.assertNotRegex(source, '[\u2013\u2014]')


if __name__ == '__main__':
    unittest.main()
