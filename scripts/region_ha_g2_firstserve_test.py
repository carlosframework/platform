"""Offline tests for the G2 drill script with signals and service calls shimmed."""

import json
import os
from pathlib import Path
import re
import signal
import subprocess
import tempfile
import time
import unittest


ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / 'scripts/region-ha-g2/g2-firstserve-stop.sh'
FIXTURE = ROOT / 'scripts/region-ha-g2/fixture/main.go'
LOG_FORMAT = json.loads(re.search(r'LogFormat\s*=\s*("[^"\n]*")',
                                 FIXTURE.read_text()).group(1))
HOST = 'example.com'


def fixture_line(status=200, host=HOST):
    return LOG_FORMAT % (status, host, '/', '-') + '\n'


SHIM = r'''#!/usr/bin/python3
import json, os, pathlib, signal, sys, time
name = pathlib.Path(sys.argv[0]).name
args = sys.argv[1:]
with open(os.environ['CALLS'], 'a') as log:
    log.write(json.dumps([name] + args) + '\n')
if os.environ.get('FAIL_AT') == name + ' ' + ' '.join(args):
    if os.environ.get('FAIL_OUTPUT'):
        print(os.environ['FAIL_OUTPUT'])
    sys.exit(1)
if name == 'fake-id':
    assert args == ['-u']
    print(os.environ.get('TEST_UID', '0'))
elif name == 'systemctl':
    if args == ['is-active', '--quiet', 'carlos-edge']:
        sys.exit(0 if os.environ.get('ACTIVE', '1') == '1' else 1)
    assert args == ['show', '-p', 'MainPID', '--value', 'carlos-edge']
    stopped = any(json.loads(line)[0] == 'kill'
                  for line in pathlib.Path(os.environ['CALLS']).read_text().splitlines())
    if stopped and os.environ.get('POST_PID_FAIL'):
        sys.exit(1)
    print(os.environ.get('POST_PID', os.environ['MAIN_PID']) if stopped else os.environ['MAIN_PID'])
elif name == 'journalctl':
    assert args == ['-u', 'carlos-edge', '-f', '-n0', '-o', 'cat']
    def finish(*_):
        pathlib.Path(os.environ['JOURNAL_EXIT']).touch()
        sys.exit(0)
    signal.signal(signal.SIGTERM, finish)
    pathlib.Path(os.environ['JOURNAL_PID']).write_text(str(os.getpid()))
    if os.environ.get('WAIT_FOR_LINES'):
        while not pathlib.Path(os.environ['WAIT_FOR_LINES']).exists():
            time.sleep(0.01)
    sys.stdout.write(pathlib.Path(os.environ['LINES']).read_text())
    sys.stdout.flush()
    if os.environ.get('JOURNAL_EOF') == '1':
        finish()
    while True:
        time.sleep(0.1)
elif name == 'kill':
    assert len(args) == 2 and args[0] == '-STOP'
    if os.environ.get('STAMP_RACE') == '1':
        pathlib.Path(os.environ['STAMP']).write_text('Another run.\n')
    if 'POST_EXE' in os.environ:
        exe = pathlib.Path(os.environ['PROC_ROOT']) / args[1] / 'exe'
        exe.unlink()
        if os.environ['POST_EXE']:
            exe.symlink_to(os.environ['POST_EXE'])
elif name == 'date':
    assert args == ['-u', '+%FT%T.%NZ']
    count = sum(json.loads(line)[0] == 'date'
                for line in pathlib.Path(os.environ['CALLS']).read_text().splitlines())
    if count == 2 and os.environ.get('FAIL_SECOND_CLOCK'):
        sys.exit(1)
    print(f'2026-11-05T12:34:{55 + count}.123456789Z')
elif name == 'rm':
    assert args == ['-f', '--', os.environ['SCRIPT_ARGV0']]
else:
    raise AssertionError(name)
'''


class FirstServeStopTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(
            prefix='g2-firstserve-test-',
            dir=os.environ.get('TMPDIR', str(Path.home() / '.cache')))
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.bin = self.root / 'bin'
        self.bin.mkdir()
        for name in ('fake-id', 'systemctl', 'journalctl', 'kill', 'date', 'rm'):
            shim = self.bin / name
            shim.write_text(SHIM)
            shim.chmod(0o700)
        self.stub = subprocess.Popen(['sleep', '60'])
        self.addCleanup(self.stop_stub)
        self.pid = str(self.stub.pid)
        self.proc = self.root / 'proc'
        self.process = self.proc / self.pid
        self.process.mkdir(parents=True)
        (self.process / 'exe').symlink_to('/opt/carlos/carlos')
        self.set_state('S')
        self.copy = self.root / 'g2-firstserve.sh'
        self.stamp = self.root / 'stamp'
        self.calls_path = self.root / 'calls'
        self.lines = self.root / 'lines'
        self.lines.write_text(fixture_line())
        self.journal_pid = self.root / 'journal.pid'
        self.journal_exit = self.root / 'journal.exit'
        self.env = dict(os.environ, PATH=str(self.bin) + ':' + os.environ['PATH'],
                        ID_CMD=str(self.bin / 'fake-id'), PROC_ROOT=str(self.proc),
                        CALLS=str(self.calls_path), MAIN_PID=self.pid,
                        LINES=str(self.lines), JOURNAL_PID=str(self.journal_pid),
                        JOURNAL_EXIT=str(self.journal_exit), STAMP=str(self.stamp))
        self.env.pop('BASH_ENV', None)

    def stop_stub(self):
        self.stub.terminate()
        self.stub.wait(timeout=5)

    def set_state(self, state):
        (self.process / 'stat').write_text(f'{self.pid} (carlos ) agent) {state} 1 2 3\n')

    def calls(self):
        return [json.loads(line) for line in self.calls_path.read_text().splitlines()] \
            if self.calls_path.exists() else []

    def signals(self):
        return [call[1:] for call in self.calls() if call[0] == 'kill']

    def start(self, args=None, argv0=None, **env):
        self.copy.write_text(SCRIPT.read_text())
        self.copy.chmod(0o600)
        if args is None:
            args = ['--fixture', HOST, '--stamp', str(self.stamp), '--timeout', '1']
        command = ['/bin/bash', str(self.copy), *args]
        if argv0 is not None:
            # Exercise delivery's $0 without writing to /run. rm is a recording shim.
            command = ['/bin/bash', '-c', 'script=$1; shift; source "$script"',
                       argv0, str(self.copy), *args]
            env['SCRIPT_ARGV0'] = argv0
        child = subprocess.Popen(command, env=dict(self.env, **env),
                                 stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                                 start_new_session=True)
        self.addCleanup(self.reap, child)
        return child

    def reap(self, child):
        # A broken cleanup trap can leave a child after the shell has exited.
        try:
            os.killpg(child.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        child.communicate(timeout=5)

    def finish(self, child):
        stdout, stderr = child.communicate(timeout=6)
        self.assertTrue(self.copy.exists(), stdout + stderr)
        if self.journal_pid.exists():
            self.assertTrue(self.journal_exit.exists(), stdout + stderr)
            with self.assertRaises(ProcessLookupError):
                os.kill(int(self.journal_pid.read_text()), 0)
        self.assertIsNone(self.stub.poll(), 'The test stub must never receive a real signal.')
        return child.returncode, stdout + stderr

    def run_script(self, args=None, **env):
        return self.finish(self.start(args, **env))

    def wait_for(self, path):
        deadline = time.monotonic() + 4
        while not path.exists() and time.monotonic() < deadline:
            time.sleep(0.01)
        self.assertTrue(path.exists(), str(path))

    def assert_refused(self, **env):
        code, output = self.run_script(**env)
        self.assertNotEqual(code, 0, output)
        self.assertEqual(self.signals(), [])
        self.assertFalse(self.stamp.exists())
        return output

    def test_nonmatching_host_and_status_never_trigger(self):
        self.lines.write_text(fixture_line(host='192.0.2.1') +
                              fixture_line(host='carlos') + fixture_line(status=503) +
                              fixture_line(host=HOST + '.other') +
                              fixture_line(host=HOST + ':443'))
        self.assert_refused()

    def test_midline_match_never_triggers(self):
        self.lines.write_text('another app: ' + fixture_line())
        self.assert_refused(JOURNAL_EOF='1')

    def test_sanitised_spoofed_path_never_triggers(self):
        # The decoded %20 and %0A attack in TestFixturePathLog has this log path.
        path = '/x_g2fixture_status_200_host_example.com_path_/_g2fixture_status_200_host_example.com_path_/'
        self.lines.write_text(LOG_FORMAT % (404, HOST, path, '-') + '\n')
        self.assert_refused(JOURNAL_EOF='1')

    def test_fixture_dots_are_literal(self):
        self.lines.write_text(fixture_line(host='exampleXcom'))
        self.assert_refused(JOURNAL_EOF='1')

    def test_path_field_is_required(self):
        self.lines.write_text(f'g2fixture status=200 host={HOST} rid=-\n')
        self.assert_refused(JOURNAL_EOF='1')

    def test_matching_200_stops_once_and_stamps(self):
        self.lines.write_text(fixture_line() * 5)
        code, output = self.run_script()
        self.assertEqual(code, 0, output)
        self.assertEqual(self.signals(), [['-STOP', self.pid]])
        self.assertEqual(self.stamp.read_text(),
                         'match_read_utc=2026-11-05T12:34:56.123456789Z '
                         f'stop_utc=2026-11-05T12:34:57.123456789Z pid={self.pid}\n')
        calls = self.calls()
        show = ['systemctl', 'show', '-p', 'MainPID', '--value', 'carlos-edge']
        self.assertEqual(calls.count(show), 2)
        self.assertLess(calls.index(['date', '-u', '+%FT%T.%NZ']), calls.index(show))
        stop = calls.index(['kill', '-STOP', self.pid])
        self.assertEqual(calls[stop - 1], ['date', '-u', '+%FT%T.%NZ'])
        self.assertEqual(calls[stop + 1], show)
        self.assertNotIn('Warning:', output)
        for line in output.splitlines():
            self.assertTrue(line.endswith('.'), line)

    def test_match_prefix_comes_from_frozen_constant(self):
        expected = '^' + re.escape((LOG_FORMAT % (200, HOST, '/', '-')).split(' rid=', 1)[0])
        source = SCRIPT.read_text()
        match = re.search(r'^match="([^"]+)"$', source, re.M)
        self.assertIsNotNone(match)
        self.assertEqual(match.group(1).replace('${fixture_regex}', HOST.replace('.', r'\.')),
                         expected.replace(r'\ ', ' '))
        self.assertIn('grep -E --line-buffered -m1 -- "$match"', source)

    def test_delivery_and_self_removal(self):
        self.assertIn('systemd-run --unit=g2-firstserve --collect /bin/bash '
                      '/run/g2-firstserve.sh --fixture <host>', SCRIPT.read_text())
        for argv0, removed in (('/run/g2-firstserve.sh', True),
                               ('/run/g2-test/g2-firstserve.sh', True),
                               (str(self.copy), False),
                               ('/run/../checkout/g2-firstserve.sh', False),
                               ('/runner/g2-firstserve.sh', False)):
            with self.subTest(argv0=argv0):
                self.calls_path.unlink(missing_ok=True)
                self.assert_refused(argv0=argv0, TEST_UID='1000')
                removals = [call for call in self.calls() if call[0] == 'rm']
                self.assertEqual(removals, [['rm', '-f', '--', argv0]] if removed else [])
        self.calls_path.unlink(missing_ok=True)
        code, output = self.run_script(argv0='/run/g2-firstserve.sh')
        self.assertEqual(code, 0, output)
        self.assertIn(['rm', '-f', '--', '/run/g2-firstserve.sh'], self.calls())

    def test_identity_changes_after_stop_warn(self):
        for env in ({'POST_PID': '999999'}, {'POST_EXE': '/opt/carlos/other'},
                    {'POST_PID_FAIL': '1'}, {'POST_EXE': ''}):
            with self.subTest(env=env):
                self.calls_path.unlink(missing_ok=True)
                self.stamp.unlink(missing_ok=True)
                (self.process / 'exe').unlink(missing_ok=True)
                (self.process / 'exe').symlink_to('/opt/carlos/carlos')
                code, output = self.run_script(**env)
                self.assertEqual(code, 0, output)
                self.assertIn('Warning: The carlos-edge process ID or executable changed after STOP.', output)
                self.assertEqual(self.signals(), [['-STOP', self.pid]])
                self.assertTrue(self.stamp.exists())

    def test_state_leaving_T_exits(self):
        self.set_state('T')
        child = self.start()
        self.wait_for(self.stamp)
        self.wait_for(self.journal_exit)
        time.sleep(1.15)
        self.assertIsNone(child.poll())
        self.set_state('S')
        code, output = self.finish(child)
        self.assertEqual(code, 0, output)
        self.assertEqual(self.signals(), [['-STOP', self.pid]])

    def test_pid_gone_exits(self):
        self.set_state('T')
        child = self.start()
        self.wait_for(self.stamp)
        (self.process / 'stat').unlink()
        code, output = self.finish(child)
        self.assertEqual(code, 0, output)
        self.assertEqual(self.signals(), [['-STOP', self.pid]])

    def test_timeout_without_match(self):
        self.lines.write_text('')
        start = time.monotonic()
        self.assert_refused()
        self.assertLess(time.monotonic() - start, 3)

    def test_journal_eof_refuses(self):
        self.lines.write_text('')
        self.assert_refused(JOURNAL_EOF='1')

    def test_nonroot_refuses_before_service_access(self):
        self.assert_refused(TEST_UID='1000')
        self.assertEqual(self.calls(), [['fake-id', '-u']])

    def test_failed_id_refuses(self):
        self.assert_refused(FAIL_AT='fake-id -u', FAIL_OUTPUT='0')

    def test_inactive_service_refuses_before_journal(self):
        self.assert_refused(ACTIVE='0')
        self.assertNotIn('journalctl', [call[0] for call in self.calls()])

    def test_existing_stamp_refuses(self):
        self.stamp.write_text('Previous run.\n')
        code, output = self.run_script()
        self.assertNotEqual(code, 0, output)
        self.assertEqual(self.signals(), [])
        self.assertEqual(self.stamp.read_text(), 'Previous run.\n')
        self.assertNotIn('journalctl', [call[0] for call in self.calls()])

    def test_dangling_stamp_symlink_refuses(self):
        self.stamp.symlink_to(self.root / 'absent')
        self.assert_refused()
        self.assertTrue(self.stamp.is_symlink())

    def test_invalid_mainpid_refuses(self):
        for pid in ('0', '1', '-2', '', 'abc', '2 3', '0002', '2\n3'):
            with self.subTest(pid=pid):
                self.calls_path.unlink(missing_ok=True)
                self.stamp.unlink(missing_ok=True)
                target = self.proc / pid
                target.mkdir(exist_ok=True)
                (target / 'exe').symlink_to('/opt/carlos/carlos')
                (target / 'stat').write_text(f'{pid} (carlos) S 1 2 3\n')
                self.assert_refused(MAIN_PID=pid)

    def test_failed_mainpid_read_refuses(self):
        self.assert_refused(FAIL_AT='systemctl show -p MainPID --value carlos-edge',
                            FAIL_OUTPUT=self.pid)

    def test_unverified_executable_refuses(self):
        for executable in ('/usr/bin/sleep', '/opt/carlos-other/carlos', '/opt/carlos/', ''):
            with self.subTest(executable=executable):
                self.calls_path.unlink(missing_ok=True)
                self.stamp.unlink(missing_ok=True)
                (self.process / 'exe').unlink(missing_ok=True)
                if executable:
                    (self.process / 'exe').symlink_to(executable)
                self.assert_refused()

    def test_failed_stop_does_not_stamp(self):
        code, output = self.run_script(FAIL_AT=f'kill -STOP {self.pid}')
        self.assertNotEqual(code, 0, output)
        self.assertEqual(self.signals(), [['-STOP', self.pid]])
        self.assertFalse(self.stamp.exists())

    def test_failed_clock_does_not_stop(self):
        self.assert_refused(FAIL_AT='date -u +%FT%T.%NZ')

    def test_failed_second_clock_does_not_stop(self):
        self.assert_refused(FAIL_SECOND_CLOCK='1')

    def test_stamp_created_after_start_refuses_before_stop(self):
        gate = self.root / 'release-lines'
        child = self.start(WAIT_FOR_LINES=str(gate))
        self.wait_for(self.journal_pid)
        self.stamp.write_text('Another run.\n')
        gate.touch()
        code, output = self.finish(child)
        self.assertNotEqual(code, 0, output)
        self.assertEqual(self.signals(), [])
        self.assertEqual(self.stamp.read_text(), 'Another run.\n')

    def test_unreadable_state_refuses(self):
        (self.process / 'stat').unlink()
        (self.process / 'stat').mkdir()
        code, output = self.run_script()
        self.assertNotEqual(code, 0, output)
        self.assertIn('Could not read the suspended process state.', output)
        self.assertEqual(self.signals(), [['-STOP', self.pid]])

    def test_malformed_state_refuses(self):
        (self.process / 'stat').write_text('Malformed stat.\n')
        code, output = self.run_script()
        self.assertNotEqual(code, 0, output)
        self.assertIn('Could not parse the suspended process state.', output)
        self.assertEqual(self.signals(), [['-STOP', self.pid]])

    def test_failed_poll_wait_refuses(self):
        self.set_state('T')
        shim = self.bin / 'sleep'
        shim.write_text('#!/bin/sh\nexit 1\n')
        shim.chmod(0o700)
        code, output = self.run_script()
        self.assertNotEqual(code, 0, output)
        self.assertEqual(self.signals(), [['-STOP', self.pid]])

    def test_noclobber_preserves_concurrent_stamp(self):
        code, output = self.run_script(STAMP_RACE='1')
        self.assertNotEqual(code, 0, output)
        self.assertEqual(self.stamp.read_text(), 'Another run.\n')
        self.assertEqual(self.signals(), [['-STOP', self.pid]])

    def test_signal_cleanup(self):
        for signum in (signal.SIGINT, signal.SIGTERM):
            with self.subTest(signum=signum):
                self.lines.write_text('')
                self.journal_pid.unlink(missing_ok=True)
                self.journal_exit.unlink(missing_ok=True)
                child = self.start()
                self.wait_for(self.journal_pid)
                child.send_signal(signum)
                code, output = self.finish(child)
                self.assertEqual(code, 128 + signum, output)
                self.assertEqual(self.signals(), [])
                self.assertFalse(self.stamp.exists())

    def test_invalid_arguments_refuse(self):
        for args in ([], ['--fixture'], ['--fixture', ''], ['--fixture', 'a b'],
                     ['--fixture', HOST, '--timeout', '0'],
                     ['--fixture', HOST, '--timeout', '-1'],
                     ['--fixture', HOST, '--timeout', 'abc'],
                     ['--fixture', HOST, '--timeout', '2147483648'],
                     ['--fixture', HOST, '--timeout', '999999999999999999999'],
                     ['--fixture', HOST, '--stamp', 'relative'],
                     ['--fixture', HOST, '--stamp', '/a\nb'],
                     ['--fixture', HOST, '--stamp'], ['--unknown']):
            with self.subTest(args=args):
                self.calls_path.unlink(missing_ok=True)
                self.stamp.unlink(missing_ok=True)
                code, output = self.run_script(args=args)
                self.assertNotEqual(code, 0, output)
                self.assertEqual(self.signals(), [])
                self.assertFalse(self.stamp.exists())
                self.assertEqual(self.calls(), [])

    def test_fixture_must_be_plain_lowercase_dns_name(self):
        for host in ('carlos', 'localhost', 'Example.com', 'example.com:443',
                     'a..b', '.example.com', 'example.com.', '-a.example',
                     'a-.example', 'a_b.example', 'a/b.example', 'a\nb.example',
                     'a' * 64 + '.example', '.'.join(['a' * 63] * 4)):
            with self.subTest(host=host):
                self.calls_path.unlink(missing_ok=True)
                self.assert_refused(args=['--fixture', host, '--stamp', str(self.stamp)])
                self.assertEqual(self.calls(), [])

    def test_dns_label_boundaries_are_accepted(self):
        for host in ('a.b', 'g2-fixture.example.com', 'a' * 63 + '.example',
                     '.'.join(['a' * 63] * 3 + ['b' * 61])):
            with self.subTest(host=host):
                self.calls_path.unlink(missing_ok=True)
                self.stamp.unlink(missing_ok=True)
                self.lines.write_text(fixture_line(host=host))
                code, output = self.run_script(args=['--fixture', host, '--stamp', str(self.stamp),
                                                    '--timeout', '1'])
                self.assertEqual(code, 0, output)
                self.assertEqual(self.signals(), [['-STOP', self.pid]])

    def assert_sensitive_commands_allowed(self, source):
        commands = [line.strip() for line in source.splitlines()
                    if re.search(r'\b(?:kill|pkill|killall|systemctl|journalctl|reboot|shutdown|'
                                 r'aws|CompleteLifecycleAction|ABANDON)\b', line)
                    and not line.lstrip().startswith('#')]
        self.assertEqual(commands, [
            'builtin kill -TERM "$journal_pid" 2>/dev/null || true',
            'systemctl is-active --quiet carlos-edge || refuse "The carlos-edge service is not active."',
            'exec {journal_fd}< <(exec journalctl -u carlos-edge -f -n0 -o cat)',
            'pid=$(systemctl show -p MainPID --value carlos-edge) || refuse "Could not read the carlos-edge process ID."',
            'env kill -STOP "$pid" || refuse "Could not suspend carlos-edge."',
            'post_pid=$(systemctl show -p MainPID --value carlos-edge) || post_pid=\'\''])

    def test_sensitive_command_allowlist(self):
        source = SCRIPT.read_text()
        self.assert_sensitive_commands_allowed(source)
        self.assertNotRegex(source, '[\u2013\u2014]')

    def test_sensitive_command_allowlist_rejects_extra_commands(self):
        source = SCRIPT.read_text()
        for command in ('kill "$pid"', 'env kill "$pid"', 'pkill carlos', 'killall carlos',
                        'systemctl --signal=KILL kill carlos-edge',
                        'systemctl kill --signal TERM carlos-edge',
                        'systemctl restart carlos-edge', 'systemctl stop carlos-edge',
                        'kill -9 "$pid"', 'reboot', 'shutdown -h now',
                        'journalctl --rotate', 'aws autoscaling complete-lifecycle-action',
                        'CompleteLifecycleAction', 'echo ABANDON'):
            with self.subTest(command=command):
                with self.assertRaises(AssertionError):
                    self.assert_sensitive_commands_allowed(source + '\n' + command)


if __name__ == '__main__':
    unittest.main()
