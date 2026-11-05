import ast
import base64
import hashlib
import importlib.util
import io
import ipaddress
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
import unittest
import zlib
from unittest.mock import Mock, patch
from types import SimpleNamespace

from scripts.region_group_document_test import pattern
from scripts import region_group_frames as frames
from scripts import region_group_live_fixtures as live

ROOT = Path(__file__).resolve().parents[1]
DIR = ROOT / 'scripts/region-group-fault'
sys.path.insert(0, str(DIR))
import bundle
import client
import rehearse

SPEC = importlib.util.spec_from_file_location('fault', DIR / 'fault.py')
fault = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(fault)
IID = 'i-0123456789abcdef0'
BOOT = '01234567-89ab-cdef-0123-456789abcdef'
ARGS = ['--iid', IID, '--boot', BOOT, '--transaction', 'witness-1', '--minutes', '35']

STUB = r'''#!/usr/bin/env python3
import json, os, pathlib, subprocess, sys, time
root = pathlib.Path(os.environ['CARLOS_P3B2_FAULT_TEST_ROOT'])
name = pathlib.Path(sys.argv[0]).name
args = sys.argv[1:]
config = json.loads((root / 'config').read_text())
with (root / 'calls').open('a') as f:
    f.write(json.dumps([name, *args]) + '\n')
def save(name, value):
    (root / name).write_text(json.dumps(value))
if name == 'curl':
    url = args[-1]
    if config.get('imds_error'):
        sys.exit(1)
    if url.endswith('/api/token'): print('token')
    elif url.endswith('/instance-id'): print(config['iid'])
    elif url.endswith('/macs/'): print('aa:bb:cc:dd:ee:ff/')
    elif url.endswith('/vpc-ipv4-cidr-blocks'): print(config.get('cidrs', '10.12.0.0/16\n10.24.0.0/16'))
    else: sys.exit(1)
elif name == 'systemd-run':
    if '--unit=carlos-p3b2-fault-prestart' in args:
        sys.exit(subprocess.run(args[args.index('/bin/sh'):]).returncode)
    with (root / 'calls').open('a') as f:
        f.write(json.dumps(['marker-at-timer', (root / 'var/lib/carlos-p3b2-fault/marker.json').exists()]) + '\n')
    if config.get('timer_fail'): sys.exit(1)
    minutes = int(next(x.split('=')[1][:-1] for x in args if x.startswith('--on-active=')))
    save('timer', {'LoadState': 'loaded', 'ActiveState': 'active', 'NextElapseUSecMonotonic': str(int((time.monotonic() + minutes * 60) * 1000000))})
elif name == 'systemctl':
    if args[0] == 'show':
        values = json.loads((root / 'timer').read_text()) if (root / 'timer').exists() else {'LoadState': 'not-found', 'ActiveState': 'inactive', 'NextElapseUSecMonotonic': '0'}
        if config.get('timer_state'): values.update(config['timer_state'])
        if config.get('timer_inactive'): values['ActiveState'] = 'inactive'
        if config.get('timer_far'): values['NextElapseUSecMonotonic'] = str(int((time.monotonic() + 999999) * 1000000))
        if config.get('timer_near'): values['NextElapseUSecMonotonic'] = str(int((time.monotonic() + 10) * 1000000))
        print('\n'.join(k + '=' + v for k, v in values.items() if '--property=' + k in args))
        if config.get('timer_missing_error'): sys.exit(1)
    elif args[0] == 'stop':
        if config.get('timer_missing_error'): sys.exit(5)
        save('timer', {'ActiveState': 'inactive', 'NextElapseUSecMonotonic': '0'})
    elif args != ['daemon-reload']:
        sys.exit(8)
elif name == 'nft':
    if args == ['-j', 'list', 'table', 'inet', 'carlos_p3b2_fault']:
        if config.get('list_error') or (config.get('list_error_present') and (root / 'table').exists()):
            print('Operation not permitted', file=sys.stderr); sys.exit(1)
        if not (root / 'table').exists():
            print('No such file or directory', file=sys.stderr); sys.exit(1)
        print((root / 'table').read_text())
    elif args == ['delete', 'table', 'inet', 'carlos_p3b2_fault']:
        (root / 'table').unlink(missing_ok=True)
    elif args in [['-c', '-f', '-'], ['-f', '-']]:
        rules = sys.stdin.read()
        with (root / 'rules').open('a') as f: f.write(rules)
        if args[0] == '-c':
            if config.get('no_timeout') and 'flags interval, timeout' in rules: sys.exit(1)
        else:
            if config.get('add_error'): sys.exit(1)
            save('table', {'nftables': [{'rule': {'expr': [{'counter': {'packets': 4}}]}}]})
    else: sys.exit(9)
else: sys.exit(10)
'''


class HarnessTests(unittest.TestCase):
    def setUp(self):
        if os.geteuid() == 0:
            self.skipTest('non-root harness integration tests')
        previous_umask = os.umask(0o077)
        self.addCleanup(os.umask, previous_umask)
        self.tmp = tempfile.TemporaryDirectory(prefix='b5-test-')
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.env = dict(os.environ, CARLOS_P3B2_FAULT_TEST_ROOT=str(self.root), PYTHONDONTWRITEBYTECODE='1')
        self.lib = self.root / fault.LIB.lstrip('/')
        self.lib.mkdir(parents=True, mode=0o700)
        for name in bundle.MEMBERS:
            shutil.copyfile(DIR / name, self.lib / name)
        self.config = {'iid': IID}
        (self.root / 'config').write_text(json.dumps(self.config))
        self.bin = self.root / 'bin'
        self.bin.mkdir()
        for name in ('nft', 'curl', 'systemctl', 'systemd-run'):
            p = self.bin / name
            p.write_text(STUB)
            p.chmod(0o700)
        self.env['PATH'] = str(self.bin) + ':' + os.environ['PATH']
        boot = self.root / 'proc/sys/kernel/random/boot_id'
        boot.parent.mkdir(parents=True)
        boot.write_text(BOOT)
        self.permit = self.root / fault.PERMIT.lstrip('/')
        self.permit.parent.mkdir(parents=True)
        self.permit.write_text(json.dumps({'transaction': 'witness-1'}))
        self.permit.chmod(0o600)
        self.state = self.root / fault.STATE.lstrip('/')
        self.call('install')

    def call(self, *args, check=True):
        p = subprocess.run(['/bin/sh', str(self.lib / 'fault.sh'), *args], env=self.env,
                           capture_output=True, text=True, timeout=15)
        if check:
            self.assertEqual(p.returncode, 0, p.stderr)
        return p

    def change(self, **values):
        self.config.update(values)
        (self.root / 'config').write_text(json.dumps(self.config))

    def calls(self):
        p = self.root / 'calls'
        return [json.loads(line) for line in p.read_text().splitlines()] if p.exists() else []

    def events(self):
        return [json.loads(line) for line in (self.state / 'log.jsonl').read_text().splitlines()]

    def arm(self, mode='arm-fault'):
        self.call(mode, *ARGS)

    def prestart(self):
        self.call('prestart')

    def test_duration_bounds_at_arm_and_injection(self):
        for verb in ('arm-fault', 'arm-pause', 'fault-now'):
            for minutes in (0, 61, 99, 350, 999):
                with self.subTest(verb=verb, minutes=minutes):
                    before = self.calls()
                    p = self.call(verb, *ARGS[:-1], str(minutes), check=False)
                    self.assertEqual(p.returncode, 0 if verb == 'fault-now' else 1)
                    self.assertIn(fault.TEXT['failed'], p.stderr)
                    self.assertEqual(self.calls(), before)
                    self.assertFalse((self.state / 'marker.json').exists())
                    self.assertFalse((self.root / fault.DROP.lstrip('/')).exists())
            for minutes in (1, 35, 60):
                with self.subTest(verb=verb, minutes=minutes):
                    self.call(verb, *ARGS[:-1], str(minutes))
                    if verb != 'fault-now':
                        marker = json.loads((self.state / 'marker.json').read_text())
                        self.assertEqual(marker['minutes'], minutes)
                        self.prestart()
                    added = [e for e in self.events() if e['event'] == 'table-added'][-1]
                    self.assertEqual(added['minutes'], minutes)
                    self.assertIn(' timeout %dm' % minutes, (self.root / 'rules').read_text())
                    self.assertTrue(any('--on-active=%dm' % minutes in c for c in self.calls()))
                    self.call('remove')
                    self.call('disarm')

    def test_invalid_marker_duration_never_consumes_or_injects(self):
        self.arm()
        marker = self.state / 'marker.json'
        original = json.loads(marker.read_text())
        for minutes in (0, 61, 99, 350, 999, True, 1.5):
            with self.subTest(minutes=minutes):
                marker.write_text(json.dumps(dict(original, minutes=minutes)))
                self.prestart()
                self.assertTrue(marker.exists())
                self.assertFalse((self.state / 'consumed.json').exists())
                self.assertFalse(any('--unit=' + fault.TIMER in c for c in self.calls()))
                self.assertNotIn(['nft', '-f', '-'], self.calls())

    def test_drop_in_ignores_failure_with_root_privileges(self):
        self.arm()
        drop = self.root / fault.DROP.lstrip('/')
        self.assertEqual(drop.read_text(), '[Service]\nExecStartPre=-+/bin/sh ' +
                         fault.LIB + '/fault.sh prestart\n')

    def test_status_reports_rehearsal_override_presence(self):
        override = self.state / 'rehearsal-timer-minutes'
        self.assertIs(json.loads(self.call('status').stdout)['rehearsal_override'], False)
        override.write_text('5')
        self.assertIs(json.loads(self.call('status').stdout)['rehearsal_override'], True)
        override.unlink()
        self.assertIs(json.loads(self.call('status').stdout)['rehearsal_override'], False)

    def test_timer_verified_before_drop_and_consume_first(self):
        self.arm()
        self.prestart()
        calls = self.calls()
        add = calls.index(['nft', '-f', '-'])
        timer = next(i for i, c in enumerate(calls) if c[0] == 'systemd-run' and '--on-active=35m' in c)
        verify = next(i for i, c in enumerate(calls) if i > timer and c[:2] == ['systemctl', 'show'])
        self.assertIn(['marker-at-timer', False], calls)
        self.assertNotIn(['marker-at-timer', True], calls)
        self.assertLess(timer, verify)
        self.assertLess(verify, add)
        events = [x['event'] for x in self.events()]
        for a, b in [('consume', 'timer-armed'), ('timer-armed', 'timer-verified'), ('timer-verified', 'table-added')]:
            self.assertLess(events.index(a), events.index(b))
        self.assertFalse((self.state / 'marker.json').exists())
        self.assertTrue((self.state / 'consumed.json').exists())
        for cmd in calls:
            if cmd[0] == 'systemctl':
                self.assertNotIn(cmd[1], {'start', 'stop', 'restart', 'reboot'})
                self.assertFalse(any(x == 'carlos-edge.service' for x in cmd))
        self.assertTrue(any('--unit=carlos-p3b2-fault-prestart' in c for c in calls))

    def test_timer_failure_and_bad_next_never_add(self):
        for setting in ('timer_fail', 'timer_inactive', 'timer_far', 'timer_near'):
            with self.subTest(setting=setting):
                self.arm()
                self.change(**{setting: True})
                self.prestart()
                self.assertNotIn(['nft', '-f', '-'], self.calls())
                self.change(**{setting: False})
                self.call('disarm')
                self.call('remove')

    def test_mismatches_do_not_consume_or_inject(self):
        self.arm()
        marker = self.state / 'marker.json'
        original = json.loads(marker.read_text())
        changes = [dict(iid='i-11111111111111111'), dict(boot_id='1' + BOOT[1:]),
                   dict(transaction='other'), dict(armed_at=time.time() - 3601),
                   dict(armed_at=time.time() + 60)]
        for change in changes:
            with self.subTest(change=change):
                marker.write_text(json.dumps(dict(original, **change)))
                self.prestart()
                self.assertTrue(marker.exists())
                self.assertNotIn(['nft', '-f', '-'], self.calls())
        marker.write_text(json.dumps(original))
        self.permit.unlink()
        self.prestart()
        self.assertTrue(marker.exists())
        self.permit.symlink_to('/etc/hostname')
        self.prestart()
        self.assertTrue(marker.exists())
        self.assertNotIn(['nft', '-f', '-'], self.calls())

    def test_foreign_owned_permit_refused(self):
        with patch.dict(os.environ, self.env):
            h = fault.Harness()
            actual = os.fstat
            def foreign(fd):
                s = actual(fd)
                return SimpleNamespace(st_mode=s.st_mode, st_uid=s.st_uid + 1, st_nlink=s.st_nlink, st_size=s.st_size)
            with patch.object(fault.os, 'fstat', side_effect=foreign):
                with self.assertRaises(ValueError):
                    h.read(self.permit)

    def test_prestart_errors_and_consumed_marker_always_success(self):
        self.arm()
        self.change(imds_error=True)
        self.prestart()
        self.change(imds_error=False, add_error=True)
        self.prestart()
        self.assertTrue((self.state / 'consumed.json').exists())
        (self.root / 'calls').write_text('')
        self.prestart()
        self.assertNotIn(['nft', '-f', '-'], self.calls())
        (self.lib / 'fault.py').write_text('raise RuntimeError("test")')
        self.prestart()

    def test_rules_scope_exclusions_timeout_and_pause_uid(self):
        for mode in ('arm-fault', 'arm-pause'):
            with self.subTest(mode=mode):
                self.arm(mode)
                self.prestart()
                rules = (self.root / 'rules').read_text()
                self.assertIn('flags interval, timeout', rules)
                v6 = re.search(r'add element inet carlos_p3b2_fault fault_dst6 \{ (.*?) \}', rules)[1]
                nets6 = [ipaddress.ip_network(e.split(' timeout ')[0]) for e in v6.split(', ')]
                self.assertTrue(all(e.endswith(' timeout 35m') for e in v6.split(', ')))
                for value in ('::1', 'fe80::1', 'febf:ffff::1'):
                    self.assertFalse(any(ipaddress.ip_address(value) in n for n in nets6))
                self.assertTrue(any(ipaddress.ip_address('2606:4700::1111') in n for n in nets6))
                self.assertEqual('meta skuid "carlos"' in rules, mode == 'arm-pause')
                self.assertEqual('ct state established ct mark 0xc350b205' in rules, mode == 'arm-pause')
                self.assertNotIn('flush', rules)
                for line in rules.splitlines():
                    self.assertIn('inet carlos_p3b2_fault', line)
                content = re.search(r'add element inet carlos_p3b2_fault fault_dst \{ (.*?) \}', rules)[1]
                nets = []
                for element in content.split(', '):
                    network, ttl = element.split(' timeout ')
                    self.assertEqual(ttl, '35m')
                    nets.append(ipaddress.ip_network(network))
                for value in ('10.12.0.1', '10.24.255.255', '127.1.2.3', '169.254.169.254'):
                    self.assertFalse(any(ipaddress.ip_address(value) in n for n in nets))
                for value in ('1.1.1.1', '8.8.8.8', '10.25.0.1', '255.255.255.255'):
                    self.assertTrue(any(ipaddress.ip_address(value) in n for n in nets))
                self.call('remove')
                (self.root / 'rules').unlink()

    def test_expire_is_local_scoped_and_absence_succeeds(self):
        self.arm()
        self.prestart()
        (self.root / 'calls').write_text('')
        self.call('expire')
        self.call('expire')
        for cmd in self.calls():
            self.assertEqual(cmd[0], 'nft')
            self.assertEqual(cmd[-2:], ['inet', fault.TABLE])
        self.assertFalse((self.root / 'table').exists())
        self.assertEqual(self.events()[-1]['event'], 'removal-readback')

    def test_expire_does_not_wait_for_operator_lock(self):
        import fcntl
        self.call('fault-now', *ARGS)
        with (self.state / 'lock').open('w') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            self.call('expire')
        self.assertFalse((self.root / 'table').exists())

    def test_expire_removes_fault_when_log_cannot_be_written(self):
        self.call('fault-now', *ARGS)
        path = self.state / 'log.jsonl'
        path.unlink()
        path.symlink_to('/dev/full')
        result = self.call('expire')
        self.assertFalse((self.root / 'table').exists())
        self.assertIn(fault.TEXT['log_failed'], result.stderr)

    def test_unknown_table_read_failure_is_not_absence(self):
        self.change(list_error=True)
        self.assertNotEqual(self.call('expire', check=False).returncode, 0)
        self.assertIn(['nft', 'delete', 'table', 'inet', fault.TABLE], self.calls())

    def test_existing_timer_refuses_every_arm_without_consuming_marker(self):
        for state in ({'LoadState': 'loaded', 'ActiveState': 'active'},
                      {'LoadState': 'loaded', 'ActiveState': 'activating'},
                      {'LoadState': 'loaded', 'ActiveState': 'failed'}):
            self.change(timer_state=state)
            for verb in ('arm-fault', 'arm-pause', 'fault-now'):
                with self.subTest(state=state, verb=verb):
                    result = self.call(verb, *ARGS, check=False)
                    self.assertEqual(result.returncode, 0 if verb == 'fault-now' else 1)
                    self.assertFalse((self.state / 'marker.json').exists())
                    self.assertNotIn(['nft', '-f', '-'], self.calls())
        self.change(timer_state={'LoadState': 'loaded', 'ActiveState': 'inactive'})
        self.arm()

    def test_unloaded_timer_can_be_armed_and_removed_when_systemctl_returns_nonzero(self):
        self.change(timer_missing_error=True)
        self.arm()
        self.call('disarm')
        self.call('remove')
        self.assertIn(['nft', 'delete', 'table', 'inet', fault.TABLE], self.calls())

    def test_failed_inject_requires_timer_cleanup_before_next_arm(self):
        self.change(add_error=True)
        self.call('fault-now', *ARGS)
        self.change(add_error=False)
        self.assertNotEqual(self.call('arm-fault', *ARGS, check=False).returncode, 0)
        self.call('remove')
        self.arm()
        self.prestart()
        self.assertTrue((self.root / 'table').exists())

    def test_remove_stops_timer_after_deletion_and_allows_next_fault(self):
        self.call('fault-now', *ARGS)
        self.call('remove')
        calls = self.calls()
        self.assertLess(calls.index(['nft', 'delete', 'table', 'inet', fault.TABLE]),
                        calls.index(['systemctl', 'stop', fault.TIMER + '.timer']))
        self.assertEqual(json.loads((self.root / 'timer').read_text())['ActiveState'], 'inactive')
        self.arm()
        self.prestart()
        self.assertTrue((self.root / 'table').exists())

    def test_unknown_counter_read_failure_still_deletes_and_checks_absence(self):
        for verb in ('expire', 'remove'):
            with self.subTest(verb=verb):
                self.call('remove')
                self.call('fault-now', *ARGS)
                self.change(list_error_present=True)
                self.call(verb)
                self.assertFalse((self.root / 'table').exists())
                self.assertEqual(self.events()[-1]['event'], 'removal-readback')
                self.change(list_error_present=False)

    def test_consume_waits_for_concurrent_operator_lock(self):
        import fcntl
        self.arm()
        with (self.state / 'lock').open('w') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            proc = subprocess.Popen(['/bin/sh', str(self.lib / 'fault.sh'), 'consume'],
                                    env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
            try:
                time.sleep(0.4)
                self.assertIsNone(proc.poll())
                self.assertTrue((self.state / 'marker.json').exists())
                fcntl.flock(lock, fcntl.LOCK_UN)
                _, err = proc.communicate(timeout=15)
                self.assertEqual(proc.returncode, 0, err)
                self.assertTrue((self.root / 'table').exists())
            finally:
                if proc.poll() is None:
                    proc.kill()
                proc.communicate()

    def test_kernel_fallback_is_loud_and_timer_verified(self):
        self.change(no_timeout=True)
        self.arm()
        p = self.call('prestart')
        self.assertIn(fault.TEXT['fallback'], p.stderr)
        self.assertIn('timer-only', [x['event'] for x in self.events()])
        self.assertFalse([x for x in self.events() if x['event'] == 'table-added'][-1]['kernel_timeout'])

    def test_fault_now_ignores_permit_but_checks_identity(self):
        self.permit.unlink()
        self.call('fault-now', *ARGS)
        self.assertTrue((self.root / 'table').exists())
        self.assertFalse((self.state / 'marker.json').exists())
        self.call('expire')
        self.call('fault-now', *[x if x != IID else 'i-11111111111111111' for x in ARGS])
        self.assertFalse((self.root / 'table').exists())

    def test_status_and_uninstall_readback(self):
        self.arm()
        self.prestart()
        p = self.call('status')
        self.assertLessEqual(len(p.stdout.encode()), 8192)
        data = json.loads(p.stdout)
        self.assertEqual(set(data['hashes']), set(bundle.MEMBERS))
        self.assertEqual(data['marker'], 'consumed')
        self.assertEqual(data['packets'], 4)
        cleanup = json.loads(self.call('uninstall').stdout)
        self.assertTrue(cleanup['uninstalled'])
        self.assertFalse(self.state.exists())
        self.assertFalse(self.lib.exists())
        self.assertFalse((self.root / fault.DROP.lstrip('/')).exists())
        self.assertFalse((self.root / 'table').exists())

    def test_existing_table_is_not_replaced(self):
        self.call('fault-now', *ARGS)
        count = self.calls().count(['nft', '-f', '-'])
        self.call('fault-now', *ARGS)
        self.assertEqual(self.calls().count(['nft', '-f', '-']), count)


class StaticTests(unittest.TestCase):
    def test_root_test_variable_is_refused(self):
        with patch.dict(os.environ, CARLOS_P3B2_FAULT_TEST_ROOT='/'), patch.object(fault.os, 'geteuid', return_value=0):
            with self.assertRaises(ValueError):
                fault.Harness()
        source = (DIR / 'fault.sh').read_text()
        self.assertIn('"$(/usr/bin/id -u)" = 0', source)
        self.assertIn('exit 77', source)

    def test_root_test_variable_prestart_succeeds_other_verbs_refuse(self):
        with tempfile.TemporaryDirectory(prefix='b5-root-') as folder:
            script = Path(folder) / 'fault.sh'
            script.write_text((DIR / 'fault.sh').read_text().replace('/usr/bin/id -u', 'printf 0'))
            for verb in ('prestart', 'consume', 'status', 'fault-now', 'expire'):
                p = subprocess.run(['/bin/sh', str(script), verb], capture_output=True,
                                   env=dict(os.environ, CARLOS_P3B2_FAULT_TEST_ROOT=folder))
                self.assertEqual(p.returncode, 0 if verb == 'prestart' else 77)

    def test_consume_lock_wait_is_bounded_under_sixty_seconds(self):
        with patch.object(fault.fcntl, 'flock', side_effect=BlockingIOError), \
             patch.object(fault.time, 'monotonic', side_effect=[0, 0, 10]), \
             patch.object(fault.time, 'sleep'):
            with self.assertRaises(BlockingIOError):
                fault.acquire_lock(None, wait=True)

    def test_shell_exports_c_locale(self):
        with tempfile.TemporaryDirectory(prefix='b5-locale-') as folder:
            script = Path(folder) / 'fault.sh'
            script.write_text((DIR / 'fault.sh').read_text())
            (Path(folder) / 'fault.py').write_text('import os; print(os.environ.get("LC_ALL"))')
            p = subprocess.run(['/bin/sh', str(script), 'status'], capture_output=True, text=True,
                               env=dict(os.environ, LC_ALL='POSIX', CARLOS_P3B2_FAULT_TEST_ROOT=folder))
            self.assertEqual(p.stdout.strip(), 'C')

    def test_systemctl_timespan(self):
        self.assertAlmostEqual(fault.span('1d 2h 3min 4s 500ms'), 93784.5)
        self.assertEqual(fault.span('123000000'), 123)
        with self.assertRaises(ValueError):
            fault.span('n/a')

    def test_reproducible_bundle_and_all_frames(self):
        one, two = bundle.build(), bundle.build()
        self.assertEqual(one, two)
        self.assertLessEqual(len(base64.b64encode(one)), 60000)
        with tarfile.open(fileobj=io.BytesIO(one)) as tar:
            self.assertEqual(tar.getnames(), sorted(bundle.MEMBERS))
            for member in tar.getmembers():
                self.assertEqual((member.mtime, member.uid, member.gid, member.mode), (0, 0, 0, 0o600))
        digest = hashlib.sha256(one).hexdigest()
        nonce = 'a' * 32
        cmds = [client.command('install', nonce)]
        cmds += [client.command(v, nonce) for v in ('status', 'remove', 'disarm', 'uninstall')]
        cmds += [client.command(v, nonce, iid=IID, boot=BOOT, transaction='witness-1', minutes=35)
                 for v in ('arm-fault', 'arm-pause', 'fault-now')]
        for cmd in cmds:
            self.assertIsNotNone(pattern(digest).fullmatch(cmd))
            self.assertIsNone(pattern().fullmatch(cmd))
        with self.assertRaises(RuntimeError):
            client.result(nonce + ':BEGIN\n{}\n' + nonce + ':END:1\n', nonce)


class ClientArgvTests(unittest.TestCase):
    def setUp(self):
        base = os.environ.get('TMPDIR') or str(Path.home() / '.cache')
        tmp = tempfile.TemporaryDirectory(prefix='fault-argv-', dir=base)
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.calls = self.root / 'calls.jsonl'
        (self.root / 'frame.txt').write_text(live.frame())
        aws = self.root / 'aws'
        aws.write_text('#!' + sys.executable + '\n' + '''import os, pathlib, sys
os.execv(str(pathlib.Path(__file__).with_name('session-manager-plugin')), sys.argv)
''')
        plugin = self.root / 'session-manager-plugin'
        plugin.write_text('#!' + sys.executable + '\n' + r'''import json, pathlib, re, sys
root = pathlib.Path(__file__).parent
args = sys.argv[1:]
with (root / 'calls.jsonl').open('a') as out:
    out.write(json.dumps(args) + '\n')
assert args[12:14] == ['ssm', 'start-session'], args
command = json.loads(args[args.index('--parameters') + 1])['command'][0]
nonce = re.search(r'([0-9a-f]{32}):BEGIN', command)[1]
print((root / 'frame.txt').read_text().replace('0' * 32, nonce), end='')
''')
        aws.chmod(0o700)
        plugin.chmod(0o700)
        # A closed PATH cannot fall through to a real AWS CLI or plugin.
        self.env = dict(os.environ, PATH=str(self.root), PYTHONDONTWRITEBYTECODE='1')
        # -I omits the script directory; restore only that trusted path, as
        # Python does for the card's ordinary script invocation.
        launcher = ('import pathlib, runpy, sys; '
                    'sys.argv = sys.argv[1:]; '
                    'sys.path.insert(0, str(pathlib.Path(sys.argv[0]).parent)); '
                    'runpy.run_path(sys.argv[0], run_name="__main__")')
        self.argv = [sys.executable, '-I', '-B', '-c', launcher, str(DIR / 'client.py'),
                     '--profile', 'example', '--region', 'eu-west-1',
                     '--document', 'example-document', '--target', IID]
        self.grammar = pattern(hashlib.sha256(bundle.build()).hexdigest())

    def check_verb(self, verb, dry_run=False):
        args = ARGS if verb in {'arm-fault', 'arm-pause', 'fault-now'} else []
        result = subprocess.run(self.argv + [verb, *args] + (['--dry-run'] if dry_run else []),
                                env=self.env, cwd=self.root, capture_output=True,
                                text=True, timeout=15)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stderr, '')
        if dry_run:
            self.assertFalse(self.calls.exists())
            command = result.stdout.rstrip('\n')
        else:
            self.assertEqual(result.stdout, live.frame().splitlines()[1] + '\n')
            calls = [json.loads(line) for line in self.calls.read_text().splitlines()]
            self.assertEqual(len(calls), 1)
            call = calls[0]
            self.assertEqual(call[:14], ['--profile', 'example', '--region', 'eu-west-1',
                '--output', 'json', '--no-cli-pager', '--no-paginate',
                '--cli-connect-timeout', '2', '--cli-read-timeout', '2', 'ssm', 'start-session'])
            self.assertEqual(call[14:18], ['--target', IID, '--document-name', 'example-document'])
            self.assertEqual(call[18], '--parameters')
            self.assertEqual(len(call), 20)
            parameters = json.loads(call[19])
            self.assertEqual(list(parameters), ['command'])
            self.assertEqual(len(parameters['command']), 1)
            command = parameters['command'][0]
        self.assertIsNotNone(self.grammar.fullmatch(command), command[:200])
        self.assertIsNone(pattern().fullmatch(command))
        inner = '/bin/sh /usr/local/lib/carlos-p3b2-fault/fault.sh ' + verb
        if args:
            inner += ' ' + ' '.join(args)
        self.assertIn(inner + '); result=$?;', shlex.split(command)[-1])

    def test_install(self):
        self.check_verb('install')

    def test_status(self):
        self.check_verb('status')

    def test_arm_fault(self):
        self.check_verb('arm-fault')

    def test_arm_pause(self):
        self.check_verb('arm-pause')

    def test_fault_now(self):
        self.check_verb('fault-now')

    def test_disarm(self):
        self.check_verb('disarm')

    def test_remove(self):
        self.check_verb('remove')

    def test_uninstall(self):
        self.check_verb('uninstall')

    def test_every_verb_dry_run(self):
        for verb in ('install', 'status', 'arm-fault', 'arm-pause', 'fault-now',
                     'disarm', 'remove', 'uninstall'):
            with self.subTest(verb=verb):
                self.check_verb(verb, dry_run=True)

    def test_target_must_match_iid(self):
        for verb in ('arm-fault', 'arm-pause', 'fault-now'):
            for dry_run in (False, True):
                with self.subTest(verb=verb, dry_run=dry_run):
                    args = ['--iid', 'i-11111111111111111', *ARGS[2:]]
                    result = subprocess.run(self.argv + [verb, *args] +
                        (['--dry-run'] if dry_run else []), env=self.env, cwd=self.root,
                        capture_output=True, text=True, timeout=15)
                    self.assertEqual(result.returncode, 2)
                    self.assertEqual(result.stdout, '')
                    self.assertIn(client.TEXT['required'], result.stderr)
                    self.assertFalse(self.calls.exists())


class ClientFixtureTests(unittest.TestCase):
    def test_client_parses_live_frame_and_refuses_nonzero_or_missing_end(self):
        raw = live.frame()
        self.assertEqual(json.loads(client.result(raw, live.NONCE)), live.status())
        for broken in (raw.replace(':END:0', ':END:1'), raw.split(live.NONCE + ':END')[0],
                       raw + raw):
            with self.subTest(frame=broken):
                with self.assertRaises(RuntimeError):
                    client.result(broken, live.NONCE)

    def test_client_send_preserves_live_frame_payload(self):
        config = dict(profile='example', region='eu-west-1', document='example-document')
        adapter = SimpleNamespace(last_session_id='owned-session',
                                  invoke=Mock(return_value=live.frame()))
        with patch.object(client.uuid, 'uuid4', return_value=SimpleNamespace(hex=live.NONCE)), \
                patch.object(frames.roll, 'AWS', wraps=frames.roll.AWS, return_value=adapter):
            result = client.send(config, IID, 'status')
        self.assertEqual(json.loads(result), live.status())
        invoke = adapter.invoke
        self.assertEqual(invoke.call_count, 1)
        self.assertEqual(invoke.call_args.args[:2], ('ssm', 'start-session'))
        self.assertEqual(invoke.call_args.kwargs, dict(timeout=120, raw=True))

    def test_client_timeout_terminates_seen_session_once(self):
        timeout = frames.roll.Uncertain('original timeout', timeout=True)
        adapter = SimpleNamespace(last_session_id='owned-session',
                                  invoke=Mock(side_effect=[timeout, {}]))
        with patch.object(frames.roll, 'AWS', wraps=frames.roll.AWS, return_value=adapter):
            with self.assertRaises(frames.roll.Uncertain) as caught:
                client.send(dict(document='example-document'), IID, 'status')
        self.assertIs(caught.exception, timeout)
        self.assertEqual(adapter.invoke.call_count, 2)
        self.assertEqual(adapter.invoke.call_args.args,
                         ('ssm', 'terminate-session', ['--session-id', 'owned-session']))

    def test_client_terminate_failure_preserves_original_error(self):
        for original in (frames.roll.Uncertain('original timeout', timeout=True),
                         RuntimeError('start-session failed')):
            with self.subTest(original=original):
                terminate = frames.roll.Uncertain('ValidationException: Session is not in a valid state')
                adapter = SimpleNamespace(last_session_id='owned-session',
                                          invoke=Mock(side_effect=[original, terminate]))
                with patch.object(frames.roll, 'AWS', wraps=frames.roll.AWS, return_value=adapter), \
                        patch.object(client.sys, 'stderr', new_callable=io.StringIO) as stderr:
                    with self.assertRaises(type(original)) as caught:
                        client.send(dict(document='example-document'), IID, 'status')
                self.assertIs(caught.exception, original)
                self.assertEqual(adapter.invoke.call_count, 2)
                self.assertEqual(stderr.getvalue().splitlines(), [client.TEXT['session_cleanup']])

    def test_client_error_without_session_id_does_not_terminate(self):
        original = frames.roll.Uncertain('original timeout', timeout=True)
        adapter = SimpleNamespace(last_session_id=None, invoke=Mock(side_effect=original))
        with patch.object(frames.roll, 'AWS', wraps=frames.roll.AWS, return_value=adapter):
            with self.assertRaises(frames.roll.Uncertain) as caught:
                client.send(dict(document='example-document'), IID, 'status')
        self.assertIs(caught.exception, original)
        self.assertEqual(adapter.invoke.call_count, 1)

    def test_client_bad_frame_after_completed_session_does_not_terminate(self):
        adapter = SimpleNamespace(last_session_id='owned-session',
                                  invoke=Mock(return_value=live.frame().replace(':END:0', ':END:1')))
        with patch.object(client.uuid, 'uuid4', return_value=SimpleNamespace(hex=live.NONCE)), \
                patch.object(frames.roll, 'AWS', wraps=frames.roll.AWS, return_value=adapter):
            with self.assertRaisesRegex(RuntimeError, client.TEXT['remote']):
                client.send(dict(document='example-document'), IID, 'status')
        self.assertEqual(adapter.invoke.call_count, 1)

    def test_rehearsal_online_parses_live_ssm_shape(self):
        api = rehearse.AWS(SimpleNamespace(profile='example', region='eu-west-1'))
        raw = live.load('describe-instance-information.json')
        raw['InstanceInformationList'] = [r for r in raw['InstanceInformationList'] if r['InstanceId'] == IID]
        for ping, expected in (('Online', True), ('ConnectionLost', False), ('Inactive', False)):
            raw['InstanceInformationList'][0]['PingStatus'] = ping
            with patch.object(api, 'call', return_value=raw):
                self.assertIs(api.online(IID), expected)


class RehearsalAPI(rehearse.AWS):
    def __init__(self, args, evidence):
        super().__init__(args)
        self.evidence = evidence
        self.phase = 'baseline'
        self.phases = []
        self.status = dict(evidence['baseline']['status'])
        self.files = {}
        self.commands = []
        self.invocations = {}
        self.removed = False
        self.cleaned_units = []
        self.cleanup_state = 'LoadState=not-found\nActiveState=inactive\n'
        self.repair_marker = None
        self.leftover_path = ''
        self.leftover_table = False
        self.nft_error = False

    def call(self, *words, raw=False):
        self.history.append(list(words))
        op = words[:2]
        if op == ('ec2', 'describe-images'):
            return {'Images': [{'RootDeviceName': '/dev/xvda'}]}
        if op == ('ec2', 'run-instances'):
            return {'Instances': [{'InstanceId': IID}]}
        if op in {('ec2', 'terminate-instances'), ('ec2', 'wait'), ('s3', 'cp')}:
            return {}
        if op == ('s3', 'presign'):
            return 'https://example.invalid/artifact'
        if op == ('ssm', 'describe-instance-information'):
            result = live.load('describe-instance-information.json')
            result['InstanceInformationList'] = [r for r in result['InstanceInformationList']
                                                  if r['InstanceId'] == IID]
            return result
        if op == ('ssm', 'get-connection-status'):
            return {'Status': 'connected'}
        if op == ('ssm', 'send-command'):
            commands = json.loads(words[words.index('--parameters') + 1])['commands']
            self.commands.append(commands)
            cid = str(len(self.commands))
            try:
                output = self.execute(commands)
                reply = dict(Status='Success', StandardOutputContent=output, StandardErrorContent='')
            except RuntimeError as exc:
                reply = dict(Status='Failed', StandardOutputContent='', StandardErrorContent=str(exc))
            self.invocations[cid] = reply
            return {'Command': {'CommandId': cid}}
        if op == ('ssm', 'get-command-invocation'):
            return self.invocations[words[words.index('--command-id') + 1]]
        raise AssertionError(words)

    def execute(self, commands):
        first = commands[0]
        if first.startswith('/usr/bin/env -i '):
            script = shlex.split(first)[-1]
            nonce = re.search(r'([0-9a-f]{32}):BEGIN', script)[1]
            verb = re.search(r'/fault.sh ([a-z-]+)', script)[1]
            body = ''
            if verb in {'arm-fault', 'arm-pause', 'fault-now'}:
                if self.status['table_present'] or self.status['marker'] == 'armed':
                    raise RuntimeError('harness state refuses arm')
                if self.phase == 'repair':
                    if not self.removed or self.status['marker'] != 'consumed':
                        raise AssertionError('repair must follow consumed pause and remove')
                    if self.status['timer']['LoadState'] != 'not-found':
                        raise AssertionError('pause timer must be unloaded')
                    self.repair_marker = self.status['marker']
                if verb == 'fault-now':
                    self.status = dict(self.evidence['kernel']['status'])
                else:
                    self.status.update(marker='armed', drop_in=True)
                    self.files[fault.STATE + '/marker.json'] = json.dumps({'mode': verb})
                    self.files[fault.DROP] = '[Service]\nExecStartPre=fault prestart\n'
            elif verb == 'remove':
                self.removed = True
                self.status.update(table_present=False, packets=0,
                                   timer=dict(LoadState='not-found', ActiveState='inactive',
                                              NextElapseUSecMonotonic='infinity'))
            elif verb == 'disarm':
                self.status.update(marker='consumed', drop_in=False)
                self.files.pop(fault.STATE + '/marker.json', None)
                self.files.pop(fault.DROP, None)
            elif verb == 'uninstall':
                self.status.update(uninstalled=True)
                body = json.dumps(self.status)
            elif verb == 'status':
                body = json.dumps(self.status)
            elif verb != 'install':
                raise AssertionError(verb)
            return f'\n{nonce}:BEGIN\n{body}\n{nonce}:END:0\n'
        if commands[-1] == 'cat /proc/sys/kernel/random/boot_id':
            return BOOT + '\n'
        if first.startswith('python3 -c '):
            data = {k: v for k, v in self.evidence[self.phase].items() if k != 'status'}
            return base64.b64encode(zlib.compress(json.dumps(data).encode())).decode() + '\n'
        if first.startswith('systemctl reset-failed '):
            self.status = dict(self.evidence[self.phase]['status'])
            self.files.pop(fault.STATE + '/marker.json', None)
            return ''
        if first.startswith('systemctl stop '):
            # Execute the actual driver shell, with run 2's missing-unit result.
            stub = ('systemctl() { if [ "$1" = stop ]; then '
                    'echo "Unit $2 not loaded." >&2; return 5; fi; '
                    'printf %s ' + shlex.quote(self.cleanup_state) + '; return 1; };\n')
            p = subprocess.run(['sh', '-c', stub + '\n'.join(commands)],
                               capture_output=True, text=True, check=False)
            if p.returncode:
                raise RuntimeError(p.stderr)
            self.cleaned_units.append(shlex.split(first)[2])
            return p.stdout
        if first.startswith('sha256sum '):
            return ''.join(hashlib.sha256(self.files[path].encode()).hexdigest() + '  ' + path + '\n'
                           for path in shlex.split(first)[1:])
        if first.startswith('set -eu; rm -f '):
            self.files.pop(fault.STATE + '/rehearsal-timer-minutes', None)
            return ''
        if commands[-1] == 'nft -j list tables':
            if not self.status.get('uninstalled'):
                raise RuntimeError('harness remains installed')
            tables = [{'metainfo': {'version': '1.1.3'}},
                      {'table': {'family': 'inet', 'name': 'carlos_group_imds'}}]
            if self.leftover_table:
                tables.append({'table': {'family': 'inet', 'name': 'carlos_p3b2_fault'}})
            stub = ('test() { [ "$3" != ' + shlex.quote(self.leftover_path) + ' ]; };\n'
                    'nft() { printf %s ' + shlex.quote(json.dumps({'nftables': tables})) +
                    '; return ' + str(int(self.nft_error)) + '; };\n')
            p = subprocess.run(['sh', '-c', stub + '\n'.join(commands)],
                               capture_output=True, text=True, check=False)
            if p.returncode:
                raise RuntimeError('cleanup readback failed')
            return p.stdout
        for cmd in commands:
            if cmd in {'set -eu', 'systemctl daemon-reload'}:
                continue
            if not cmd.startswith('printf %s '):
                raise AssertionError(commands)
            tokens = shlex.split(cmd)
            value = base64.b64decode(tokens[2]).decode()
            path = tokens[tokens.index('>') + 1].rstrip(';')
            self.files[path] = value
            if path == rehearse.REMOTE + '/phase':
                self.phase = value
                self.phases.append(value)
        return ''


class RehearsalTests(unittest.TestCase):
    def args(self):
        return SimpleNamespace(profile='example', region='eu-west-1', subnet='subnet-example',
                               security_group='sg-example', instance_profile='example', ami='ami-example',
                               bucket='example-bucket', key_prefix='example', binary=Path('example-binary'),
                               binary_sha256='a' * 64, commit='b' * 40, evidence_dir=Path('.'), dry_run=False)

    def aws_dry_run_argv(self):
        args = self.args()
        args.dry_run = True
        api = rehearse.AWS(args)
        runner = rehearse.Rehearsal(args, api)
        runner.units = {'carlos-edge.service': '', 'carlos-edge-group.conf': ''}
        call = api.call

        def dry_call(*words, **kwargs):
            with patch.object(args, 'dry_run', True):
                value = call(*words, **kwargs)
            return {
                ('ssm', 'send-command'): {'Command': {'CommandId': 'example-command'}},
                ('ssm', 'get-command-invocation'): {'Status': 'Success'},
                ('ssm', 'get-connection-status'): {'Status': 'connected'},
            }.get(words[:2], value)

        with patch.object(api, 'call', side_effect=dry_call), \
             patch.object(rehearse.subprocess, 'run', side_effect=AssertionError('subprocess forbidden')), \
             patch('sys.stdout', new_callable=io.StringIO) as output:
            runner.run()
            # Polling and lost-launch recovery are skipped by the normal dry run.
            api.online(IID)
            api.connected(IID)
            with patch.object(args, 'dry_run', False):
                api.remote(IID, ['true'])
            runner.iid = None
            runner.terminate()
        argv = [json.loads(line) for line in output.getvalue().splitlines()
                if line.startswith('["aws"')]
        self.assertEqual(argv, api.history)
        return argv

    def test_aws_options_match_installed_cli_help_allow_list(self):
        allowed = json.loads((DIR / 'aws-cli-options.json').read_text())['operations']
        seen = set()
        for argv in self.aws_dry_run_argv():
            start = next(i for i, word in enumerate(argv) if word in {'ec2', 'ssm', 's3'})
            size = 3 if argv[start + 1] == 'wait' else 2
            operation = ' '.join(argv[start:start + size])
            seen.add(operation)
            with self.subTest(operation=operation):
                self.assertIn(operation, allowed)
                options = {word.split('=', 1)[0] for word in argv if word.startswith('--')}
                self.assertFalse(options - set(allowed[operation]), options - set(allowed[operation]))
        self.assertEqual(seen, set(allowed))
        # A new call site cannot silently escape the exercised operation inventory.
        declared = set()
        for node in ast.walk(ast.parse((DIR / 'rehearse.py').read_text())):
            if isinstance(node, ast.Call) and isinstance(node.func, ast.Attribute) and node.func.attr == 'call':
                size = 3 if ast.literal_eval(node.args[1]) == 'wait' else 2
                declared.add(' '.join(ast.literal_eval(arg) for arg in node.args[:size]))
        self.assertEqual(seen, declared)

    def test_launch_cli_argument_shapes(self):
        argv = next(argv for argv in self.aws_dry_run_argv() if 'run-instances' in argv)
        def value(option):
            return argv[argv.index(option) + 1]
        self.assertEqual(value('--count'), '1')
        self.assertEqual(json.loads(value('--iam-instance-profile')), {'Name': 'example'})
        self.assertEqual(json.loads(value('--tag-specifications')), [
            {'ResourceType': 'instance', 'Tags': [{'Key': 'purpose', 'Value': 'p3b2-fault-rehearsal'}]}])
        self.assertEqual(json.loads(value('--block-device-mappings')), [{
            'DeviceName': '<AMI RootDeviceName>', 'Ebs': {
                'VolumeSize': 8, 'VolumeType': 'gp3', 'Encrypted': True, 'DeleteOnTermination': True}}])
        self.assertEqual(dict(item.split('=') for item in value('--metadata-options').split(',')),
                         {'HttpTokens': 'required', 'HttpPutResponseHopLimit': '1'})
        # EC2's CLI accepts the script as one string and base64-encodes it.
        data = value('--user-data')
        self.assertTrue(data.startswith('#!/bin/sh\nset -eu\n'))
        self.assertIn('https://s3.eu-west-1.amazonaws.com/amazon-ssm-eu-west-1/', data)
        self.assertLessEqual(len(data.encode()), 16 * 1024)
        subprocess.run(['sh', '-n'], input=data, text=True, capture_output=True, check=True)

    def test_connection_status_accepts_api_values_case_insensitively(self):
        api = rehearse.AWS(self.args())
        for status in ('connected', 'notconnected', 'Connected', 'NotConnected', 'CONNECTED'):
            with self.subTest(status=status), patch.object(api, 'call', return_value={'Status': status}):
                self.assertEqual(api.connected(IID), status.lower() == 'connected')
        for reply in ({}, {'Status': None}, {'Status': 'Online'}, {'Status': 1}):
            with self.subTest(reply=reply), patch.object(api, 'call', return_value=reply):
                with self.assertRaises(RuntimeError):
                    api.connected(IID)

    def fault_evidence(self):
        # Run 1's formats, without deployment identity or its full probe stream.
        start = 1793878943
        return dict(
            status=dict(marker='consumed', table_present=False, packets=0,
                        timer=dict(NextElapseUSecMonotonic='infinity',
                                   LoadState='not-found', ActiveState='inactive')),
            log=[dict(event='table-added', at='2026-11-05T11:42:23Z', minutes=1,
                      kernel_timeout=True),
                 dict(event='counters', packets=203),
                 dict(event='expire', at='2026-11-05T11:43:24Z')],
            probe=[dict(phase='prestart', endpoint=ep, user='root', at=start + offset, ok=ok)
                   for ep in ('s3', 'ssm') for offset, ok in ((3, False), (63, True))])

    def pause_evidence(self):
        # Reduced run 2 snapshot: actual values, no deployment identities.
        return {'status': {'marker': 'consumed',
                    'drop_in': True,
                    'table_present': True,
                    'packets': 20,
                    'timer': {'NextElapseUSecMonotonic': '8min 14.944394s',
                              'LoadState': 'loaded',
                              'ActiveState': 'active'},
                    'log': ['{"at":"2026-11-05T11:55:56Z","event":"timer-armed","minutes":3}',
                            '{"at":"2026-11-05T11:55:56Z","event":"timer-verified","timer":{"NextElapseUSecMonotonic":"8min '
                            '14.944394s","LoadState":"loaded","ActiveState":"active"},"remaining":179.985478182}',
                            '{"at":"2026-11-05T11:55:57Z","event":"table-added","mode":"pause","transaction":"p3b2-rehearsal","minutes":3,"kernel_timeout":true,"rules_sha256":"f18a5ed424367ddd5f0d37299046bac837c1bd2ae36ed385911bc07d656592c5"}',
                            '{"at":"2026-11-05T11:55:57Z","event":"counters","packets":0}']},
         'log': [{'at': '2026-11-05T11:55:56Z', 'event': 'timer-armed', 'minutes': 3},
                 {'at': '2026-11-05T11:55:56Z',
                  'event': 'timer-verified',
                  'timer': {'NextElapseUSecMonotonic': '8min 14.944394s',
                            'LoadState': 'loaded',
                            'ActiveState': 'active'},
                  'remaining': 179.985478182},
                 {'at': '2026-11-05T11:55:57Z',
                  'event': 'table-added',
                  'mode': 'pause',
                  'transaction': 'p3b2-rehearsal',
                  'minutes': 3,
                  'kernel_timeout': True,
                  'rules_sha256': 'f18a5ed424367ddd5f0d37299046bac837c1bd2ae36ed385911bc07d656592c5'},
                 {'at': '2026-11-05T11:55:57Z', 'event': 'counters', 'packets': 0}],
         'probe': [{'at': 1793879755.2123065, 'phase': 'pause', 'user': 'root', 'endpoint': 's3', 'ok': True},
                   {'at': 1793879755.244525, 'phase': 'pause', 'user': 'root', 'endpoint': 'ssm', 'ok': True},
                   {'at': 1793879755.294042, 'phase': 'pause', 'user': 'carlos', 'endpoint': 's3', 'ok': True},
                   {'at': 1793879755.3288267, 'phase': 'pause', 'user': 'carlos', 'endpoint': 'ssm', 'ok': True},
                   {'at': 1793879757.3749583, 'phase': 'pause', 'user': 'root', 'endpoint': 's3', 'ok': True},
                   {'at': 1793879757.4057465, 'phase': 'pause', 'user': 'root', 'endpoint': 'ssm', 'ok': True},
                   {'at': 1793879759.4223988, 'phase': 'pause', 'user': 'carlos', 'endpoint': 's3', 'ok': False},
                   {'at': 1793879761.439767, 'phase': 'pause', 'user': 'carlos', 'endpoint': 'ssm', 'ok': False}],
         'edge_prestart': 'ExecStartPre={ path=/usr/bin/systemctl ; argv[]=/usr/bin/systemctl start '
                          'carlos-hairpin-reset.service ; ignore_errors=no ; start_time=[Thu 2026-11-05 11:55:56 '
                          'UTC] ; stop_time=[Thu 2026-11-05 11:55:56 UTC] ; pid=2486 ; code=exited ; status=0 }\n'
                          'ExecStartPre={ path=/bin/sh ; argv[]=/bin/sh /usr/local/lib/carlos-p3b2-fault/fault.sh '
                          'prestart ; ignore_errors=no ; start_time=[Thu 2026-11-05 11:55:56 UTC] ; stop_time=[Thu '
                          '2026-11-05 11:55:57 UTC] ; pid=2493 ; code=exited ; status=0 }\n',
         'imds': '{"nftables": [{"metainfo": {"version": "1.1.3", "release_name": "Commodore Bullmoose #4", '
                 '"json_schema_version": 1}}, {"table": {"family": "inet", "name": "carlos_group_imds", "handle": '
                 '2}}, {"chain": {"family": "inet", "table": "carlos_group_imds", "name": "output", "handle": 1, '
                 '"type": "filter", "hook": "output", "prio": -310, "policy": "accept"}}, {"chain": {"family": '
                 '"inet", "table": "carlos_group_imds", "name": "forward", "handle": 2, "type": "filter", "hook": '
                 '"forward", "prio": -310, "policy": "accept"}}, {"rule": {"family": "inet", "table": '
                 '"carlos_group_imds", "chain": "output", "handle": 4, "expr": [{"match": {"op": "!=", "left": '
                 '{"meta": {"key": "skuid"}}, "right": {"set": [0, 999]}}}, {"match": {"op": "==", "left": '
                 '{"payload": {"protocol": "ip", "field": "daddr"}}, "right": "169.254.169.254"}}, {"reject": '
                 '{"type": "icmp", "expr": "port-unreachable"}}]}}]}',
         'journal': ''}

    def replay_evidence(self):
        pause = self.pause_evidence()
        prestart = self.fault_evidence()
        prestart['status']['drop_in'] = True
        prestart.update(edge_prestart=pause['edge_prestart'], imds=pause['imds'], journal='')
        baseline = json.loads(json.dumps(prestart))
        baseline['status'].update(marker='absent', drop_in=False)
        baseline['log'] = []
        baseline['probe'] = [dict(phase='baseline', user=user, endpoint=ep, ok=True, at=1793878940)
                             for user in ('root', 'carlos') for ep in ('s3', 'ssm')]
        kernel = json.loads(json.dumps(prestart))
        kernel['status'].update(table_present=True, packets=102,
                                timer=dict(LoadState='loaded', ActiveState='active',
                                           NextElapseUSecMonotonic='8min 20.891114s'))
        kernel['log'] = [dict(event='table-added', at='2026-11-05T11:54:02Z', minutes=1,
                              kernel_timeout=True), dict(event='counters', packets=0)]
        kernel['probe'] = [dict(phase='kernel', user='root', endpoint=ep, at=at, ok=ok)
                           for ep, fail, success in (('s3', 1793879699.2250347, 1793879744.3894198),
                                                     ('ssm', 1793879701.237888, 1793879744.420695))
                           for at, ok in ((fail, False), (success, True))]
        return dict(baseline=baseline, prestart=prestart, consumed=prestart,
                    kernel=kernel, pause=pause, repair=pause)

    def test_run2_pause_replay_passes_and_bad_probes_fail(self):
        runner = rehearse.Rehearsal(self.args(), None)
        runner.assert_pause(self.pause_evidence())
        for mutation in ('no-table', 'no-counters', 'root-blocked', 'carlos-not-blocked'):
            data = self.pause_evidence()
            if mutation == 'no-table':
                data['status']['table_present'] = False
            elif mutation == 'no-counters':
                data['status']['packets'] = 0
            else:
                for p in data['probe']:
                    if mutation == 'root-blocked' and p['user'] == 'root':
                        p['ok'] = False
                    elif mutation == 'carlos-not-blocked' and p['user'] == 'carlos':
                        p['ok'] = True
            with self.subTest(mutation=mutation), self.assertRaises(RuntimeError):
                runner.assert_pause(data)

    def test_stop_units_checks_readback_even_when_stop_fails(self):
        for output, passed in (
                ('LoadState=not-found\nActiveState=inactive\n', True),
                ('LoadState=loaded\nActiveState=inactive\n', True),
                ('LoadState=loaded\nActiveState=active\n', False),
                ('LoadState=loaded\nActiveState=deactivating\n', False),
                ('LoadState=loaded\nActiveState=failed\n', False),
                ('', False), ('Failed to connect to bus\n', False)):
            with self.subTest(output=output):
                args = self.args()
                api = RehearsalAPI(args, self.replay_evidence())
                api.cleanup_state = output
                runner = rehearse.Rehearsal(args, api)
                runner.iid = IID
                if passed:
                    runner.stop_units('carlos-p3b2-fault-expire.timer', 'carlos-p3b2-fault-expire.service')
                    self.assertEqual(len(runner.evidence['unit_cleanup']), 2)
                else:
                    with self.assertRaises(RuntimeError):
                        runner.stop_units('carlos-p3b2-fault-expire.timer')

    def test_all_five_phases_with_real_response_shapes_and_termination(self):
        with tempfile.TemporaryDirectory(prefix='b5-replay-') as folder:
            args = self.args()
            args.evidence_dir = Path(folder)
            api = RehearsalAPI(args, self.replay_evidence())
            now = [0]
            def sleep(seconds):
                now[0] += seconds
            runner = rehearse.Rehearsal(args, api, sleep=sleep, clock=lambda: now[0])
            runner.units = {name: (ROOT / 'internal/host/units' / name).read_text() for name in rehearse.UNITS}
            runner.group_files, runner.imds_setup = rehearse.group_setup((ROOT / rehearse.GROUP_INIT).read_text())
            with patch.object(rehearse.time, 'time', side_effect=lambda: 1793878943 + now[0]), \
                 patch('sys.stdout', new_callable=io.StringIO) as output:
                runner.run()
            self.assertEqual(api.phases, list(rehearse.PHASES))
            self.assertEqual(runner.verdicts, dict.fromkeys(rehearse.PHASES, 'PASS'))
            for phase in rehearse.PHASES:
                self.assertIn(phase + ': PASS', output.getvalue())
            self.assertEqual(api.repair_marker, 'consumed')
            self.assertEqual(api.cleaned_units, ['carlos-p3b2-fault-expire.timer',
                             'carlos-p3b2-fault-expire.service'] * 3 + ['carlos-p3b2-rehearsal-probe.service'])
            self.assertTrue(runner.evidence['cleanup']['uninstalled'])
            self.assertEqual(runner.evidence['repair']['status']['marker'], 'armed')
            self.assertIn(['ec2', 'terminate-instances', '--instance-ids', IID], api.history)
            self.assertEqual(api.history[-1], ['ec2', 'wait', 'instance-terminated', '--instance-ids', IID])
            saved = json.loads((args.evidence_dir / 'evidence.json').read_text())
            self.assertEqual(saved['verdicts'], dict.fromkeys(rehearse.PHASES, 'PASS'))

    def test_repair_cleanup_failure_cannot_report_pass_and_still_terminates(self):
        for failure in (fault.LIB, fault.STATE, fault.DROP, 'nft-error', 'table-remains'):
            with self.subTest(failure=failure), tempfile.TemporaryDirectory(prefix='b5-cleanup-') as folder:
                args = self.args()
                args.evidence_dir = Path(folder)
                api = RehearsalAPI(args, self.replay_evidence())
                api.leftover_path = failure
                api.nft_error = failure == 'nft-error'
                api.leftover_table = failure == 'table-remains'
                runner = rehearse.Rehearsal(args, api, sleep=lambda _: None)
                runner.units = {name: '' for name in rehearse.UNITS}
                with patch.object(runner, 'observe_disconnect'), \
                     patch.object(rehearse.time, 'time', return_value=1793879028), \
                     patch('sys.stdout', new_callable=io.StringIO):
                    with self.assertRaises(RuntimeError):
                        runner.run()
                self.assertEqual(runner.verdicts, dict(prestart='PASS', consumed='PASS', kernel='PASS',
                                                      pause='PASS', repair='FAIL'))
                self.assertIn(['ec2', 'terminate-instances', '--instance-ids', IID], api.history)

    def test_prestart_uses_local_evidence_when_ssm_never_notices_drop(self):
        for recovery, flipped, error, collection_delay in (
                (0, False, StopIteration, 0), (60, True, StopIteration, 0),
                (360, True, StopIteration, 0), (365, True, RuntimeError, 0),
                (500, True, TimeoutError, 0), (0, False, StopIteration, 400)):
            with self.subTest(recovery=recovery, collection_delay=collection_delay):
                passes = error is StopIteration
                now = [0]
                def sleep(seconds):
                    now[0] += seconds
                api = rehearse.AWS(self.args())
                runner = rehearse.Rehearsal(self.args(), api, sleep=sleep, clock=lambda: now[0])
                runner.iid = IID
                def call(*words):
                    self.assertEqual(words, ('ssm', 'get-connection-status', '--target', IID))
                    return {'Status': 'connected' if now[0] >= recovery else 'notconnected'}
                def phase(name):
                    if name != 'prestart':
                        raise StopIteration
                    runner.verdicts[name] = 'FAIL'
                def collect(name):
                    self.assertEqual(name, 'prestart')
                    self.assertIn('ssm-reconnected-at', runner.evidence)
                    sleep(collection_delay)
                    return self.fault_evidence()
                with patch.object(api, 'call', side_effect=call), \
                     patch.object(api, 'online', side_effect=AssertionError('not a recovery criterion')), \
                     patch.object(runner, 'phase', side_effect=phase), \
                     patch.object(runner, 'frame'), patch.object(runner, 'restart'), \
                     patch.object(runner, 'collect', side_effect=collect), \
                     patch.object(rehearse.time, 'time', side_effect=lambda: 1793878943 + now[0]):
                    with self.assertRaises(error):
                        runner.phases()
                self.assertEqual(runner.evidence['ssm-disconnected'], flipped)
                self.assertEqual(runner.verdicts['prestart'], 'PASS' if passes else 'FAIL')
                if passes:
                    self.assertGreaterEqual(runner.evidence['ssm-reconnected-at'], 1793879004)
                    self.assertLessEqual(runner.evidence['ssm-reconnected-at'], 1793879304)

    def test_fault_requires_drop_counters_timer_and_post_expiry_probe(self):
        runner = rehearse.Rehearsal(self.args(), None)
        self.assertEqual(runner.assert_fault(self.fault_evidence(), 'prestart', True), 1793879004)
        for missing in ('table-absent', 'counters', 'timer', 'failed-probe', 'recovered-probe',
                        'failure-during-fault', 'success-after-expiry'):
            data = self.fault_evidence()
            if missing == 'table-absent':
                data['status']['table_present'] = True
            elif missing == 'counters':
                data['log'][1]['packets'] = 0
            elif missing == 'timer':
                data['log'].pop()
            elif missing in ('failed-probe', 'recovered-probe'):
                data['probe'] = [p for p in data['probe'] if p['ok'] == (missing == 'failed-probe')]
            else:
                for point in data['probe']:
                    if missing == 'failure-during-fault' and not point['ok']:
                        point['at'] = 1793878940
                    if missing == 'success-after-expiry' and point['ok']:
                        point['at'] = 1793878990
            with self.subTest(missing=missing), self.assertRaises(RuntimeError):
                runner.assert_fault(data, 'prestart', True)

    def test_dry_run_never_executes_aws_and_prints_cleanup(self):
        with tempfile.TemporaryDirectory(prefix='b5-dry-') as folder:
            folder = Path(folder)
            aws = folder / 'aws'
            aws.write_text('#!/bin/sh\necho forbidden > "' + str(folder / 'called') + '"\nexit 99\n')
            aws.chmod(0o700)
            binary = folder / 'binary'
            binary.write_bytes(b'pinned fixture')
            commit = subprocess.run(['git', 'rev-parse', 'HEAD'], capture_output=True, text=True, check=True).stdout.strip()
            command = [sys.executable, '-B', str(DIR / 'rehearse.py'), '--dry-run']
            for key, value in vars(self.args()).items():
                if key == 'dry_run': continue
                value = {'binary': binary, 'binary_sha256': hashlib.sha256(binary.read_bytes()).hexdigest(),
                         'commit': commit, 'evidence_dir': folder / 'evidence'}.get(key, value)
                command += ['--' + key.replace('_', '-'), str(value)]
            p = subprocess.run(command, env=dict(os.environ, PATH=str(folder) + ':' + os.environ['PATH'],
                               PYTHONDONTWRITEBYTECODE='1'), capture_output=True, text=True, timeout=20)
            self.assertEqual(p.returncode, 0, p.stderr)
            self.assertFalse((folder / 'called').exists())
            self.assertFalse((folder / 'evidence').exists())
            self.assertIn('terminate-instances', p.stdout)
            self.assertIn('instance-terminated', p.stdout)
            self.assertIn('kernel: DRY RUN', p.stdout)
            # Inspect the literal commands from every rehearsal SendCommand call.
            sha = hashlib.sha256(bundle.build()).hexdigest()
            for line in p.stdout.splitlines():
                if not line.startswith('["aws"'): continue
                words = json.loads(line)
                if 'send-command' not in words: continue
                commands = json.loads(words[words.index('--parameters') + 1])['commands']
                for cmd in commands:
                    if cmd.startswith('/usr/bin/env -i '):
                        self.assertIsNotNone(pattern(sha).fullmatch(cmd))
                        self.assertIsNone(pattern().fullmatch(cmd))

    def test_termination_after_exception_launch_loss_and_upload_failure(self):
        for stage in ('after-launch', 'lost-launch', 'upload'):
            with self.subTest(stage=stage):
                calls = []
                class Fake:
                    history = []
                    def call(self, *args, **kwargs):
                        calls.append(args)
                        if args[:2] == ('ec2', 'describe-images'):
                            return {'Images': [{'RootDeviceName': '/dev/xvda'}]}
                        if args[:2] == ('ec2', 'run-instances'):
                            if stage == 'lost-launch': raise RuntimeError('lost response')
                            return {'Instances': [{'InstanceId': IID}]}
                        if args[:2] == ('ec2', 'describe-instances'):
                            return {'Reservations': [{'Instances': [{'InstanceId': IID}]}]}
                        return {}
                r = rehearse.Rehearsal(self.args(), Fake(), sleep=lambda _: None)
                with patch.object(r, 'prepare', side_effect=RuntimeError('forced')), \
                     patch.object(r, 'save', side_effect=RuntimeError('upload') if stage == 'upload' else None):
                    with self.assertRaises(RuntimeError):
                        r.run()
                self.assertIn(('ec2', 'terminate-instances', '--instance-ids', IID), calls)
                self.assertIn(('ec2', 'wait', 'instance-terminated', '--instance-ids', IID), calls)

    def test_signals_after_launch_still_terminate(self):
        import signal
        for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            with self.subTest(signal=sig):
                calls = []
                class Fake:
                    history = []
                    def call(self, *args, **kwargs):
                        calls.append(args)
                        if args[:2] == ('ec2', 'describe-images'):
                            return {'Images': [{'RootDeviceName': '/dev/xvda'}]}
                        if args[:2] == ('ec2', 'run-instances'):
                            return {'Instances': [{'InstanceId': IID}]}
                        return {}
                r = rehearse.Rehearsal(self.args(), Fake(), sleep=lambda _: None)
                def interrupt():
                    handler = signal.getsignal(sig)
                    self.assertTrue(callable(handler))
                    handler(sig, None)
                with patch.object(r, 'prepare', side_effect=interrupt), patch.object(r, 'save'):
                    with self.assertRaises(InterruptedError):
                        r.run()
                self.assertIn(('ec2', 'terminate-instances', '--instance-ids', IID), calls)

    def test_launch_uses_ami_root_device(self):
        calls = []
        class Fake:
            def call(self, *args, **kwargs):
                calls.append(args)
                if args[:2] == ('ec2', 'describe-images'):
                    return {'Images': [{'RootDeviceName': '/dev/xvda'}]}
                return {'Instances': [{'InstanceId': IID}]}
        r = rehearse.Rehearsal(self.args(), Fake())
        r.launch()
        self.assertEqual(calls[0], ('ec2', 'describe-images', '--image-ids', r.a.ami))
        launch = calls[-1]
        mapping = json.loads(launch[launch.index('--block-device-mappings') + 1])
        self.assertEqual(mapping[0]['DeviceName'], '/dev/xvda')

    def test_pinned_hairpin_and_imds_setup_and_repair_without_adopt(self):
        source = (ROOT / 'infra/modules/region-host/group-init.sh.tftpl').read_text()
        files, imds = rehearse.group_setup(source)
        drop = '/etc/systemd/system/carlos-edge.service.d/60-hairpin.conf'
        reset = '/etc/systemd/system/carlos-hairpin-reset.service'
        self.assertIn('ExecStartPre=+/usr/bin/systemctl start carlos-hairpin-reset.service', files[drop])
        self.assertIn('ExecStart=/opt/carlos/carlos instance-control --group-hairpin-reset', files[reset])
        self.assertIn('table inet carlos_group_imds {', imds)
        self.assertIn('meta skuid != { 0, $CARLOS_UID }', imds)
        self.assertIn(imds, source)
        r = rehearse.Rehearsal(self.args(), None)
        r.a.dry_run = True
        r.units = {'carlos-edge-group.conf': '[Service]\nRestart=no\n',
                   'carlos-edge.service': '[Service]\nExecStart=/opt/carlos/carlos agent\n'}
        r.group_files, r.imds_setup = files, imds
        lines = rehearse.setup_commands(r.a, 'example-url', r.units, files, imds)
        self.assertIn('chmod 0755 /opt/carlos /opt/carlos/carlos', lines)
        self.assertIn(imds, lines)
        self.assertIn(rehearse.write_command(drop, files[drop], '0644'), lines)
        commands = []
        with patch.object(r, 'frame'), patch.object(r, 'collect', return_value={}), \
             patch.object(r, 'remote', side_effect=lambda *cmds, **kw: commands.extend(cmds)):
            r.phases()
        self.assertFalse(any('/opt/carlos/carlos adopt' in cmd for cmd in commands))
        self.assertEqual(sum('systemctl restart carlos-edge.service' in cmd for cmd in commands), 3)
        self.assertIn('requireGroupMaintenance("repair")', r.evidence['repair_scope'])
        self.assertIn('no group marker', r.evidence['repair_scope'])

    def test_phase_assertions_reject_old_expiry_and_counters(self):
        r = rehearse.Rehearsal(self.args(), None)
        data = dict(status=dict(marker='consumed', table_present=False, packets=0),
                    log=[dict(event='table-added'), dict(event='counters', packets=4),
                         dict(event='expire'), dict(event='table-added'), dict(event='counters', packets=4)],
                    probe=[])
        with self.assertRaises(RuntimeError):
            r.assert_fault(data, 'prestart', True)
        data['status'].update(table_present=True, timer={'ActiveState': 'active'})
        data['log'][-2]['kernel_timeout'] = True
        data['log'][-1]['packets'] = 0
        with self.assertRaises(RuntimeError):
            r.assert_fault(data, 'kernel', False)

    def test_generated_probe_compiles_and_writes_newlines(self):
        import ast
        source = rehearse.probe_source('eu-west-1', 'example-bucket')
        tree = ast.parse(source)
        compile(tree, 'generated-probe', 'exec')
        self.assertTrue(any(isinstance(n, ast.Constant) and n.value == '\n' for n in ast.walk(tree)))

    def test_termination_retries_and_leak_is_explicit(self):
        class Fake:
            def call(self, *args, **kwargs):
                raise RuntimeError('forced')
        r = rehearse.Rehearsal(self.args(), Fake(), sleep=lambda _: None)
        r.iid = IID
        with patch('sys.stdout', new_callable=io.StringIO) as out:
            with self.assertRaises(RuntimeError): r.terminate()
            self.assertIn('LEAKED ' + IID, out.getvalue())


if __name__ == '__main__':
    unittest.main()
