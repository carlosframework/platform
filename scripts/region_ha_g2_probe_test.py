"""Offline witnesses for the G2 drill probe."""
from datetime import datetime, timedelta
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest.mock import patch

RUN_PROCESS = subprocess.run
SCRIPT = Path(__file__).parent / 'region-ha-g2/g2-probe.py'
SPEC = importlib.util.spec_from_file_location('g2_probe', SCRIPT)
probe = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(probe)
FIXTURES = json.loads((Path(__file__).parent / 'testdata/region-ha-locks.json').read_text())
NOW = datetime.fromisoformat(FIXTURES['now'].replace('Z', '+00:00'))
SOURCE = (SCRIPT.parent / 'fixture/main.go').read_text()
FORMAT = json.loads(re.search(r'ResponseFormat\s*=\s*("[^"\n]*")', SOURCE)[1])
RANGES_FORMAT = json.loads(re.search(r'RangesFormat\s*=\s*("[^"\n]*")', SOURCE)[1])
KEYS = {'t', 'kind', 'fixture', 'entry', 'rid', 'rid_echo', 'status',
        'box', 'hits', 'max', 'ms', 'err', 'curl_exit', 'slot', 'slot_utc'}


class FakeClock:
    def __init__(self):
        self.local = threading.local()

    def monotonic(self):
        return getattr(self.local, 't', 0.0)

    def sleep(self, seconds):
        self.local.t = self.monotonic() + seconds

    def now(self):
        return NOW + timedelta(seconds=self.monotonic())


class FakeRunner:
    def __init__(self):
        self.calls = []
        self.response = None
        self.lock = FIXTURES['locks']['held']

    def __call__(self, command, **kwargs):
        self.calls.append((command, kwargs))
        if self.response is not None:
            return self.response
        if command[0] == 'curl':
            rid = command[command.index('-H') + 1].split(': ', 1)[1]
            body = FORMAT % ('fixture-box', 3, 4, rid)
            return subprocess.CompletedProcess(command, 0, body + '\n' + json.dumps(
                {'http_code': 200, 'time_total': 0.025}), '')
        assert command[0] == 'aws', command
        Path(command[-1]).write_text(json.dumps(self.lock))
        return subprocess.CompletedProcess(command, 0, '{"ContentLength": 123}', '')


class InlineRequests(threading.Thread):
    # Lock tests advance simulated seconds without waiting for HTTP workers.
    # Keep the stream threads real, but finish each fake HTTP request inline.
    def start(self):
        self.inline = self._target.__name__ == 'request'
        if self.inline:
            self.run()
        else:
            super().start()

    def join(self, timeout=None):
        if not self.inline:
            super().join(timeout)


class ProbeTests(unittest.TestCase):
    def setUp(self):
        self.fake = FakeRunner()
        self.clock = FakeClock()
        self.stdout = io.StringIO()
        root = os.environ.get('TMPDIR') or str(Path.home() / '.cache')
        Path(root).mkdir(parents=True, exist_ok=True)
        self.tmp = tempfile.TemporaryDirectory(prefix='g2-probe-test-', dir=root)
        self.addCleanup(self.tmp.cleanup)
        self.out = Path(self.tmp.name) / 'run.jsonl'
        self.args = ['--fixture', 'example.com', '--entry', 'nlb-a=192.0.2.10',
                     '--write-entry', 'nlb-a', '--bucket', 'example-data',
                     '--profile', 'example', '--region', 'eu-west-1',
                     '--duration', '3', '--write-base', '0', '--out', str(self.out)]
        self.block = patch.object(probe.subprocess, 'run', side_effect=AssertionError('Real process used.'))
        self.block.start()
        self.addCleanup(self.block.stop)

    def http(self, **kw):
        return probe.http_record('example.com', 'nlb-a', '192.0.2.10',
                                 runner=self.fake, clock=self.clock, **kw)

    def test_schema_and_timeout(self):
        self.fake.response = subprocess.CompletedProcess([], 28, '\n{"http_code":0,"time_total":5}', 'Timed out.')
        row = self.http()
        self.assertEqual(set(row), KEYS)
        self.assertIsNone(row['status'])
        self.assertEqual(row['err'], 'timeout')
        self.assertEqual(row['curl_exit'], 28)
        self.assertIsNone(row['box'])
        self.assertFalse(row['rid_echo'])
        self.assertEqual(row['ms'], 5000)
        self.assertEqual(len(self.fake.calls), 1)

    def test_curl_zero_code_and_process_timeout(self):
        self.fake.response = subprocess.CompletedProcess([], 28, '\n{"http_code":"000","time_total":5.001}', '')
        row = self.http()
        self.assertIsNone(row['status'])
        self.assertEqual(row['ms'], 5001)
        self.assertEqual(row['err'], 'timeout')
        def timed_out(*args, **kwargs):
            raise subprocess.TimeoutExpired('curl', 6)
        row = probe.http_record('example.com', 'nlb-a', '192.0.2.10',
                                runner=timed_out, clock=self.clock)
        self.assertIsNone(row['status'])
        self.assertEqual(row['err'], 'timeout')

    def test_five_second_curl_records_every_slot(self):
        started = []
        active = peak = 0
        mutex = threading.Lock()

        def slow_curl(command, **kwargs):
            nonlocal active, peak
            if command[0] != 'curl':
                return self.fake(command, **kwargs)
            with mutex:
                started.append((command[-1], time.monotonic()))
                active += 1
                peak = max(peak, active)
            time.sleep(5)
            with mutex:
                active -= 1
            return subprocess.CompletedProcess(command, 28, '\n{"http_code":"000","time_total":5}', '')

        self.assertEqual(probe.main(self.args + ['--duration', '6.2'], runner=slow_curl,
                                    clock=probe.Clock(), out=self.stdout), 0)
        rows = [json.loads(line) for line in self.out.read_text().splitlines()]
        for kind in ('get', 'write'):
            stream = sorted((row for row in rows if row['kind'] == kind), key=lambda row: row['slot'])
            self.assertEqual([row['slot'] for row in stream], list(range(7)))
            self.assertTrue(all(row['curl_exit'] == 28 for row in stream))
            stamps = [datetime.fromisoformat(row['slot_utc']) for row in stream]
            self.assertEqual([(t - stamps[0]).total_seconds() for t in stamps], list(range(7)))
            sends = sorted(t for url, t in started if ('write?' in url) == (kind == 'write'))
            self.assertEqual(len(sends), 7)
            for slot, sent in enumerate(sends):
                self.assertAlmostEqual(sent - sends[0], slot, delta=0.5)
        self.assertGreater(peak, 2)
        self.assertLessEqual(peak, 12)
        self.assertNotIn('"kind": "skipped"', self.out.read_text())
        self.assertIn('Expected time slots: 7. Recorded time slots: 7. Skipped time slots: 0. Missing time slots: 0.', self.stdout.getvalue())
        self.assertIn('Longest run of non-200 responses in seconds: 7.', self.stdout.getvalue())

    def test_in_flight_cap_emits_every_skipped_slot(self):
        config = probe.parse_args(self.args + ['--duration', '9'])
        release = threading.Event()
        calls = []

        def blocked(command, **kwargs):
            calls.append(command)
            if not release.wait(3):
                raise AssertionError('The scheduler waited for a request.')
            return self.fake(command, **kwargs)

        job = probe.Probe(config, runner=blocked, clock=self.clock, out=self.stdout)
        job.start, job.end, job.started_at, job.write_base = 0, 9, NOW, 0
        job.evidence = io.StringIO()
        record = job.record

        def observed(row):
            record(row)
            if row['slot'] == 8:
                release.set()

        job.record = observed
        try:
            job.http_loop('example.com', 'nlb-a')
        finally:
            release.set()
        rows = [json.loads(line) for line in job.evidence.getvalue().splitlines()]
        self.assertEqual(len(calls), 6)
        self.assertEqual(sorted(row['slot'] for row in rows), list(range(9)))
        skips = [row for row in rows if row['kind'] == 'skipped']
        self.assertEqual([row['slot'] for row in skips], [6, 7, 8])
        self.assertTrue(all(row['reason'] == 'in_flight_cap' for row in skips))
        job.summary.print(self.stdout)
        self.assertIn('Expected time slots: 9. Recorded time slots: 6. Skipped time slots: 3. Missing time slots: 0.', self.stdout.getvalue())

    def test_get_write_schema_and_echo(self):
        for n in (None, 9):
            row = self.http(n=n)
            self.assertEqual(set(row), KEYS | ({'n'} if n is not None else set()))
            self.assertEqual(row['kind'], 'write' if n else 'get')
            self.assertTrue(row['rid_echo'])
            self.assertEqual((row['box'], row['hits'], row['max']), ('fixture-box', 3, 4))
            self.assertEqual(row['ms'], 25)
            self.assertEqual(row['status'], 200)
            self.assertIsNone(row['err'])
        self.fake.response = subprocess.CompletedProcess([], 0, FORMAT % ('fixture-box', 3, 4, 'wrong') +
                                                         '\n{"http_code":200,"time_total":0.1}', '')
        self.assertFalse(self.http()['rid_echo'])

    def test_missing_fields_are_null(self):
        self.fake.response = subprocess.CompletedProcess([], 0, 'g2fixture rid=wrong\n\n{"http_code":503,"time_total":0.1}', '')
        row = self.http()
        for key in ('box', 'hits', 'max'):
            self.assertIsNone(row[key])
        self.assertEqual(row['status'], 503)

    def test_curl_is_one_pinned_request_without_retries(self):
        self.http(n=7)
        command, opts = self.fake.calls[0]
        self.assertEqual(command[:2], ['curl', '-q'])
        self.assertNotIn('--retry', command)
        self.assertNotIn('-L', command)
        self.assertEqual(command[command.index('--noproxy') + 1], '*')
        self.assertEqual(command[command.index('--resolve') + 1], 'example.com:443:192.0.2.10')
        self.assertEqual(command[command.index('--max-time') + 1], '5')
        self.assertEqual(command[command.index('-X') + 1], 'POST')
        self.assertEqual(command[-1], 'https://example.com/write?n=7')
        self.assertRegex(command[command.index('-H') + 1], r'^X-Request-Id: [0-9a-f-]{36}$')
        self.assertGreaterEqual(opts['timeout'], 5)
        probe.http_record('example.com', 'v6', '2001:db8::1', runner=self.fake, clock=self.clock)
        self.assertIn('example.com:443:[2001:db8::1]', self.fake.calls[-1][0])

    def test_shared_lock_classifier_and_schema(self):
        expected = {'absent': 'lock_absent', 'legacy': 'lock_old_format',
                    'marker_clean': 'marker_clean', 'marker_unclean': 'marker_unclean',
                    'held': 'awake', 'expired': 'lock_expired_unreleased', 'no_iid': 'lock_old_format',
                    # Storage generations: the same classes in the new formats.
                    'marker_clean_gen': 'marker_clean', 'marker_unclean_gen': 'marker_unclean',
                    'held_gen': 'awake'}
        self.assertEqual(set(expected), set(FIXTURES['locks']))
        for name, state in expected.items():
            value = FIXTURES['locks'][name]
            result = probe.classify_lock(None if value is None else json.dumps(value), NOW)
            self.assertEqual(result['state'], state, name)
            self.assertEqual(result['generation'], None if value is None else value['generation'])
            self.assertEqual(result['expires_at'], None if value is None else value['expires_at'])
            if name in ('held', 'expired', 'marker_clean', 'marker_unclean', 'marker_clean_gen', 'marker_unclean_gen', 'held_gen'):
                self.assertEqual(result['iid'], 'i-0123456789abcdef0')
                self.assertEqual(result['ref'], 'fixture-box')
            self.assertEqual(result['marker'], {'marker_clean': 'clean', 'marker_unclean': 'unclean',
                                                'marker_clean_gen': 'clean', 'marker_unclean_gen': 'unclean'}.get(name, 'absent'))
        aws = probe.AWSRunner('example', 'eu-west-1', runner=self.fake)
        row = probe.lock_record('example.com', 'example-data', 'instances', aws=aws, clock=self.clock)
        self.assertEqual(set(row), KEYS | {'state', 'generation', 'expires_at', 'iid', 'ref', 'marker'})
        self.assertEqual(row['kind'], 'lock')
        self.assertIsNone(row['status'])
        self.assertEqual(row['state'], 'awake')

    def test_lock_errors_are_not_absence(self):
        aws = probe.AWSRunner('example', 'eu-west-1', runner=self.fake)
        for body in ('null', '[]', '{}', '{', '{"generation":true}', '{"expires_at":false}'):
            self.assertEqual(probe.classify_lock(body, NOW)['state'], 'lock_invalid')
        # pool-readiness.py:AWSRunner handles GetObject NoSuchKey as absence.
        for stderr, state in [
                ('An error occurred (NoSuchKey) when calling the GetObject operation: The specified key does not exist.', 'lock_absent'),
                ('An error occurred (404) when calling the GetObject operation: Not Found', 'lock_absent'),
                ('An error occurred (AccessDenied) when calling the GetObject operation: Access Denied', 'read_error'),
                ('An error occurred (NoSuchBucket) when calling the GetObject operation: The specified bucket does not exist', 'read_error'),
                ('An error occurred (404) when calling the HeadObject operation: Key "lock.json" does not exist', 'read_error'),
                ('connect timeout', 'read_error')]:
            self.fake.response = subprocess.CompletedProcess([], 1, '', stderr)
            row = probe.lock_record('example.com', 'example-data', 'instances', aws=aws, clock=self.clock)
            self.assertEqual(row['state'], state)
            self.assertEqual(row['err'], None if state == 'lock_absent' else 'read_error')

    def test_aws_runner_refuses_other_verbs_and_destinations(self):
        aws = probe.AWSRunner('example', 'eu-west-1', runner=self.fake)
        for verb in ('cp', 'rm', 'sync', 'put-object', 'delete-object', 'list-objects-v2'):
            with self.assertRaises(ValueError):
                aws(verb, bucket='example-data', key='lock.json')
        self.assertEqual(self.fake.calls, [])
        aws('get-object', bucket='example-data', key='instances/example.com/lock.json')
        command, opts = self.fake.calls[0]
        self.assertEqual(command[-7:-1], ['s3api', 'get-object', '--bucket', 'example-data',
                                         '--key', 'instances/example.com/lock.json'])
        self.assertFalse(Path(command[-1]).exists())
        self.assertEqual(opts['env']['AWS_MAX_ATTEMPTS'], '1')
        self.assertEqual(opts['env']['AWS_EC2_METADATA_DISABLED'], 'true')

    def test_scope_and_arguments_refuse(self):
        for flag in ('--fixture', '--entry'):
            args = self.args.copy()
            pos = args.index(flag)
            del args[pos:pos + 2]
            with self.subTest(flag=flag), self.assertRaises(ValueError):
                probe.parse_args(args)
        for value in ('nlb=example.com', 'nlb=192.0.2.999', 'nlb=', 'nlb=2001:db8::1%eth0'):
            with self.subTest(value=value), self.assertRaises(ValueError):
                probe.parse_args(self.args + ['--entry', value])
        for flag, value in [('--fixture', 'example.com/path'), ('--write-entry', 'unknown'),
                            ('--duration', '0'), ('--duration', 'nan'), ('--lock-every', '0'),
                            ('--max-lock-gets', '-1'), ('--entry', 'nlb-a=192.0.2.11')]:
            with self.subTest(flag=flag, value=value), self.assertRaises(ValueError):
                probe.parse_args(self.args + [flag, value])
        config = probe.parse_args(self.args + ['--entry', 'v6=2001:db8::1'])
        self.assertEqual(config.entries['v6'], '2001:db8::1')

    def test_budget_refusal_precedes_io(self):
        status = probe.main(self.args + ['--duration', '101', '--max-lock-gets', '20'],
                            runner=self.fake, clock=self.clock, out=self.stdout)
        self.assertEqual(status, 2)
        self.assertIn('Estimated lock reads 21 exceed the limit of 20.', self.stdout.getvalue())
        self.assertEqual(self.fake.calls, [])
        self.assertFalse(self.out.exists())

    def test_budget_rounds_up_per_fixture(self):
        status = probe.main(self.args + ['--fixture', 'second.example.com', '--duration', '1',
                                        '--max-lock-gets', '1'],
                            runner=self.fake, clock=self.clock, out=self.stdout)
        self.assertEqual(status, 2)
        self.assertEqual(self.stdout.getvalue(), 'Estimated lock reads 2 exceed the limit of 1.\n')
        self.assertFalse(self.out.exists())
        self.assertEqual(self.fake.calls, [])

    def test_curl_exit_codes_are_preserved(self):
        for code in (7, 35, 52, 56):
            self.fake.response = subprocess.CompletedProcess([], code, '\n{"http_code":"000","time_total":0.1}', '')
            row = self.http()
            self.assertEqual(row['curl_exit'], code)
            self.assertIsNone(row['status'])
            self.assertEqual(row['err'], 'curl_error')

    def test_cap_stops_only_locks_once(self):
        config = probe.parse_args(self.args + ['--duration', '16', '--max-lock-gets', '4'])
        job = probe.Probe(config, runner=self.fake, clock=self.clock, out=self.stdout)
        job.budget.used = 3
        with patch.object(probe.threading, 'Thread', InlineRequests):
            self.assertEqual(job.run(), 3)
        rows = [json.loads(line) for line in self.out.read_text().splitlines()]
        self.assertEqual(sum(r['kind'] == 'lock' for r in rows), 1)
        self.assertEqual(sum(r['kind'] == 'get' for r in rows), 16)
        self.assertEqual(sum(r['kind'] == 'write' for r in rows), 16)
        skipped = [r for r in rows if r['kind'] == 'lock_skipped']
        self.assertEqual([r['slot'] for r in skipped], [1, 2, 3])
        self.assertTrue(all(r['reason'] == 'budget_cap' for r in skipped))
        self.assertIn('Lock reads for example.com: expected 4, recorded 1, skipped 3, missing 0.', self.stdout.getvalue())
        self.assert_verdict(rows, 'Evidence incomplete: HTTP skipped 0, missing 0, failed 0; '
                            'lock skipped 3, missing 0, failed 0; worker failures 0.')
        self.assertEqual(self.stdout.getvalue().count('Lock reads stopped at the limit.'), 1)
        notes = [r for r in rows if r.get('reason') == 'lock_cap']
        self.assertEqual(len(notes), 1)
        self.assertEqual(notes[0]['message'], 'Lock reads stopped at the limit.')

    def assert_verdict(self, rows, message):
        self.assertEqual(self.stdout.getvalue().splitlines()[-1], message)
        self.assertEqual(sum(line.startswith('Evidence ') for line in self.stdout.getvalue().splitlines()), 1)
        self.assertEqual(rows[-1]['message'], message)
        self.assertEqual(sum(r.get('reason') in ('evidence_complete', 'evidence_incomplete') for r in rows), 1)

    def test_skipped_http_slots_fail_run(self):
        class DelayedClock(FakeClock):
            def sleep(self, seconds):
                super().sleep(seconds + 2 if seconds == 1 else seconds)

        self.assertEqual(probe.main(self.args, runner=self.fake, clock=DelayedClock(), out=self.stdout), 3)
        rows = [json.loads(line) for line in self.out.read_text().splitlines()]
        for kind in ('get', 'write'):
            skipped = [r for r in rows if r['kind'] == 'skipped' and r['stream'] == kind]
            self.assertEqual([r['slot'] for r in skipped], [1, 2])
            self.assertTrue(all(r['reason'] == 'scheduler_delay' for r in skipped))
        self.assert_verdict(rows, 'Evidence incomplete: HTTP skipped 4, missing 0, failed 0; '
                            'lock skipped 0, missing 0, failed 0; worker failures 0.')

    def test_slow_lock_read_records_every_skipped_slot(self):
        for duration in (11, 16):
            with self.subTest(duration=duration):
                self.out.unlink(missing_ok=True)
                Path(str(self.out) + '.acks').unlink(missing_ok=True)
                self.stdout = io.StringIO()
                reads = []

                def slow(command, **kwargs):
                    if command[0] == 'aws':
                        reads.append(self.clock.monotonic())
                        if len(reads) == 1:
                            self.clock.sleep(11)
                    return self.fake(command, **kwargs)

                with patch.object(probe.threading, 'Thread', InlineRequests):
                    self.assertEqual(probe.main(self.args + ['--duration', str(duration)], runner=slow,
                                                clock=self.clock, out=self.stdout), 3)
                rows = [json.loads(line) for line in self.out.read_text().splitlines()]
                locks = [r for r in rows if r['kind'] in ('lock', 'lock_skipped')]
                self.assertEqual([r['slot'] for r in locks], list(range(3 if duration == 11 else 4)))
                skipped = [r for r in locks if r['kind'] == 'lock_skipped']
                self.assertEqual([r['slot'] for r in skipped], [1, 2])
                self.assertTrue(all(r['reason'] == 'slow_previous_read' for r in skipped))
                self.assertEqual([(datetime.fromisoformat(r['slot_utc']) - NOW).total_seconds()
                                  for r in locks], [5 * r['slot'] for r in locks])
                self.assertEqual(reads, [0] if duration == 11 else [0, 15])
                self.assert_verdict(rows, 'Evidence incomplete: HTTP skipped 0, missing 0, failed 0; '
                                    'lock skipped 2, missing 0, failed 0; worker failures 0.')

    def test_missing_slot_fails_run(self):
        original = probe.Probe.record
        for kind in ('get', 'lock'):
            with self.subTest(kind=kind):
                self.out.unlink(missing_ok=True)
                Path(str(self.out) + '.acks').unlink(missing_ok=True)
                self.stdout = io.StringIO()

                def drop(job, row):
                    if row['kind'] == kind and row['slot'] == 0:
                        return
                    original(job, row)

                with patch.object(probe.Probe, 'record', drop):
                    self.assertEqual(probe.main(self.args, runner=self.fake, clock=self.clock,
                                                out=self.stdout), 3)
                rows = [json.loads(line) for line in self.out.read_text().splitlines()]
                counts = rows[-1]['counts']
                self.assertEqual(counts['http']['missing'], int(kind == 'get'))
                self.assertEqual(counts['lock']['missing'], int(kind == 'lock'))
                self.assert_verdict(rows, rows[-1]['message'])

    def test_http_and_lock_cadence(self):
        with patch.object(probe.threading, 'Thread', InlineRequests):
            self.assertEqual(probe.main(self.args + ['--duration', '11'],
                                        runner=self.fake, clock=self.clock, out=self.stdout), 0)
        rows = [json.loads(line) for line in self.out.read_text().splitlines()]
        for kind, ticks in [('get', list(range(11))), ('write', list(range(11))), ('lock', [0, 5, 10])]:
            times = [(datetime.fromisoformat(row['slot_utc'].replace('Z', '+00:00')) - NOW).total_seconds()
                     for row in rows if row['kind'] == kind]
            self.assertEqual(sorted(times), ticks, kind)
        self.assertIn('Lock reads for example.com: expected 3, recorded 3, skipped 0, missing 0.', self.stdout.getvalue())
        self.assert_verdict(rows, 'Evidence complete.')

    def test_exclusive_evidence_files(self):
        for path in (self.out, Path(str(self.out) + '.acks')):
            with self.subTest(path=path):
                path.write_text('Original evidence.\n')
                status = probe.main(self.args, runner=self.fake, clock=self.clock, out=self.stdout)
                self.assertEqual(status, 2)
                self.assertEqual(path.read_text(), 'Original evidence.\n')
                self.assertEqual(self.fake.calls, [])
                other = Path(str(self.out) + '.acks') if path == self.out else self.out
                self.assertFalse(other.exists())
                path.unlink()

    def test_threads_jsonl_acks_and_compare(self):
        args = self.args + ['--entry', 'backhaul=192.0.2.20', '--fixture', 'second.example.com']
        self.assertEqual(probe.main(args, runner=self.fake, clock=self.clock, out=self.stdout), 0)
        rows = [json.loads(line) for line in self.out.read_text().splitlines()]
        self.assertEqual(len(rows), 22)
        self.assertEqual(len({r['rid'] for r in rows if r['kind'] in ('get', 'write')}), 18)
        self.assertEqual(json.loads(Path(str(self.out) + '.acks').read_text()),
                         {'example.com': [1, 2, 3], 'second.example.com': [1, 2, 3]})
        self.assertIn('Summary for example.com through backhaul (get).', self.stdout.getvalue())
        ranges = Path(self.tmp.name) / 'ranges.json'
        ranges.write_text(json.dumps({'example.com': RANGES_FORMAT % '1,3', 'second.example.com': RANGES_FORMAT % '1-2'}))
        count = len(self.fake.calls)
        self.assertEqual(probe.main(['--out', str(self.out), '--compare', str(ranges)],
                                    runner=self.fake, out=self.stdout), 0)
        self.assertEqual(len(self.fake.calls), count)
        self.assertIn('Lost acknowledged writes for example.com: [2].', self.stdout.getvalue())
        self.assertIn('Lost acknowledged writes for second.example.com: [3].', self.stdout.getvalue())

    def test_second_run_uses_new_numbers_and_compare_rebuilds(self):
        stored = set(range(1, 4))
        writes = []

        def fixture(command, **kwargs):
            if command[0] == 'curl' and '/write?n=' in command[-1]:
                n = int(command[-1].split('=')[-1])
                writes.append(n)
                stored.add(n)
            return self.fake(command, **kwargs)

        args = self.args.copy()
        at = args.index('--write-base')
        del args[at:at + 2]
        self.assertEqual(probe.main(args, runner=fixture, clock=self.clock, out=self.stdout), 0)
        base = int(NOW.timestamp()) * 1000000
        expected = [base + n for n in (1, 2, 3)]
        self.assertEqual(sorted(writes), expected)
        self.assertEqual(len(stored), 6)
        ack_path = Path(str(self.out) + '.acks')
        self.assertEqual(json.loads(ack_path.read_text()), {'example.com': expected})
        ranges = Path(self.tmp.name) / 'ranges.txt'
        ranges.write_text(f'1-3,{base + 1},{base + 3}')
        compare_args = ['--out', str(self.out), '--compare', str(ranges)]
        # Stale acknowledgements outside this run must never count as losses.
        ack_path.write_text(json.dumps({'example.com': [99] + expected}))
        for rebuild in ('saved', 'empty', 'missing'):
            if rebuild == 'empty':
                ack_path.write_text('')
            elif rebuild == 'missing':
                ack_path.unlink()
            output = io.StringIO()
            self.assertEqual(probe.main(compare_args, out=output), 0)
            self.assertEqual(output.getvalue(), f'Lost acknowledged writes for example.com: [{base + 2}].\n')
        # A later invocation shares the database but must use a different range.
        later = FakeClock()
        later.now = lambda: NOW + timedelta(seconds=1)
        second = Path(self.tmp.name) / 'second.jsonl'
        writes.clear()
        self.assertEqual(probe.main(args + ['--out', str(second)], runner=fixture,
                                    clock=later, out=self.stdout), 0)
        self.assertEqual(sorted(writes), [base + 1000000 + n for n in (1, 2, 3)])
        self.assertEqual(len(stored), 9)

    def test_worker_failure_is_evidence_and_acks_use_jsonl(self):
        def broken(command, **kwargs):
            if command[0] == 'curl' and '/write?n=2' in command[-1]:
                raise RuntimeError('Synthetic failure.')
            return self.fake(command, **kwargs)

        self.assertEqual(probe.main(self.args, runner=broken, clock=self.clock, out=self.stdout), 3)
        rows = [json.loads(line) for line in self.out.read_text().splitlines()]
        notes = [row for row in rows if row.get('reason') == 'worker_failed']
        self.assertEqual(len(notes), 1)
        self.assertEqual(notes[0]['failed_slot'], 1)
        writes = [row for row in rows if row['kind'] == 'write']
        self.assertEqual(sorted(row['slot'] for row in writes), [0, 1, 2])
        self.assertEqual(json.loads(Path(str(self.out) + '.acks').read_text()), {'example.com': [1, 3]})

    def test_summary_counts_slot_span_in_completion_order(self):
        summary = probe.Summary(['example.com'], 7)
        # Slot 2 is missing, slot 3 is skipped, and completions arrive out of order.
        for slot, status in [(6, 200), (5, None), (0, 200), (1, 503), (4, 503)]:
            row = self.http()
            row.update(slot=slot, status=status)
            summary.add(row)
        summary.add(dict(kind='skipped', stream='get', fixture='example.com', entry='nlb-a', slot=3))
        item = summary.metrics(summary.rows['example.com', 'nlb-a', 'get'])
        self.assertEqual(item, dict(expected=7, recorded=5, skipped=[3], missing=[2], longest=5))

    def test_malformed_generations_fields_are_invalid(self):
        clean, gen, held = (FIXTURES['locks'][n] for n in ('marker_clean', 'marker_clean_gen', 'held_gen'))
        for lock in (dict(gen, carlos_release=clean['carlos_release']),  # both records
                     dict(gen, carlos_release_g=None),
                     dict(held, carlos_release_g=None),
                     dict(held, carlos_generation=''),
                     dict(held, carlos_generation=None),
                     dict(held, carlos_generation=9)):
            with self.subTest(lock=lock):
                row = probe.classify_lock(json.dumps(lock), NOW)
                self.assertEqual(row['state'], 'lock_invalid')
                self.assertIsNone(row['marker'])

    def test_released_generations_marker_without_iid_keeps_ref(self):
        lock = dict(FIXTURES['locks']['marker_clean_gen'])
        lock['owner'] = 'released/v1;ref=fixture-box;gen=1'
        row = probe.classify_lock(json.dumps(lock), NOW)
        self.assertEqual(row['state'], 'marker_clean')
        self.assertEqual(row['ref'], 'fixture-box')
        self.assertIsNone(row['iid'])

    def test_released_marker_without_iid_keeps_ref(self):
        lock = dict(FIXTURES['locks']['marker_clean'])
        lock['owner'] = 'released/v1;ref=fixture-box'
        row = probe.classify_lock(json.dumps(lock), NOW)
        self.assertEqual(row['state'], 'marker_clean')
        self.assertEqual(row['ref'], 'fixture-box')
        self.assertIsNone(row['iid'])

    def test_unconfirmed_writes_are_not_rebuilt_as_acks(self):
        self.assertEqual(probe.main(self.args, runner=self.fake, clock=self.clock, out=self.stdout), 0)
        rows = [json.loads(line) for line in self.out.read_text().splitlines()]
        for row in rows:
            if row['kind'] == 'write' and row['n'] == 2:
                row['rid_echo'] = False
            if row['kind'] == 'write' and row['n'] == 3:
                row['err'] = 'timeout'
        self.out.write_text(''.join(json.dumps(row) + '\n' for row in rows))
        self.assertEqual(probe.evidence_acks(self.out)[0], {'example.com': [1]})

    def test_compare_exact_ranges_and_refusals(self):
        self.assertEqual(probe.lost_acks([1, 2, 3, 4, 8, 9], RANGES_FORMAT % '1-3,8'), [4, 9])
        self.assertEqual(probe.lost_acks([1, 9], ''), [1, 9])
        self.assertEqual(probe.lost_acks([1, 9], '1-9223372036854775807'), [])
        for ranges in ('3-1', 'bad', '1,,3', '0', '1-2-3'):
            with self.subTest(ranges=ranges), self.assertRaises(ValueError):
                probe.lost_acks([1], ranges)

    def test_cli_with_only_offline_executables_on_path(self):
        directory = Path(self.tmp.name)
        curl = directory / 'curl'
        curl.write_text('#!' + sys.executable + '\n' +
                        'import json, sys\n' +
                        'args = sys.argv[1:]\n' +
                        'rid = args[args.index("-H") + 1].split(": ", 1)[1]\n' +
                        'body = ' + repr(FORMAT) + ' % ("fixture-box", 1, 1, rid)\n' +
                        'metadata = args[args.index("-w") + 1].replace("%{http_code}", "200").replace("%{time_total}", "0.001")\n' +
                        'sys.stdout.write(body + metadata)\n')
        aws = directory / 'aws'
        aws.write_text('#!' + sys.executable + '\n' +
                       'import sys\n' +
                       'from pathlib import Path\n' +
                       'assert sys.argv[-7:-5] == ["s3api", "get-object"]\n' +
                       'Path(sys.argv[-1]).write_text(' + repr(json.dumps(FIXTURES['locks']['held'])) + ')\n' +
                       'print(123)\n')
        curl.chmod(0o700)
        aws.chmod(0o700)
        result = RUN_PROCESS([sys.executable, str(SCRIPT), *self.args, '--duration', '0.2'],
                             env=dict(os.environ, PATH=str(directory), PYTHONDONTWRITEBYTECODE='1'),
                             stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=10)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        rows = [json.loads(line) for line in self.out.read_text().splitlines()]
        self.assertEqual({row['kind'] for row in rows}, {'get', 'write', 'lock', 'note'})
        self.assertEqual(len(rows), 5)
        self.assertTrue(all(row['err'] is None for row in rows))
        self.assertEqual(json.loads(Path(str(self.out) + '.acks').read_text()), {'example.com': [1]})

    def test_comparison_missing_fixture_and_bad_ack_file_refuse(self):
        self.assertEqual(probe.main(self.args, runner=self.fake, clock=self.clock, out=self.stdout), 0)
        self.fake.calls.clear()
        ack_path = Path(str(self.out) + '.acks')
        ranges = Path(self.tmp.name) / 'ranges.json'
        args = ['--out', str(self.out), '--compare', str(ranges)]
        for acks, body in [({'example.com': [1], 'second.example.com': [1]}, '{"example.com":"1"}'),
                           ({'example.com': [True]}, '1'), ({'example.com': [0]}, '1'),
                           ({'example.com': [1]}, '{"example.com":null}')]:
            ack_path.write_text(json.dumps(acks))
            ranges.write_text(body)
            self.assertEqual(probe.main(args, runner=self.fake, out=self.stdout), 2)
        self.assertEqual(self.fake.calls, [])

    def test_summary_tracks_consecutive_failures_and_only_confirmed_acks(self):
        summary = probe.Summary(['example.com'], 9)
        for n, status in enumerate((200, None, 503, 200, 502, 503, None), 1):
            row = self.http(n=n)
            row['status'] = status
            row['slot'] = n - 1
            summary.add(row)
        row = self.http(n=8)
        row['rid_echo'] = False
        row['slot'] = 7
        summary.add(row)
        row = self.http(n=9)
        row['err'] = 'timeout'
        row['slot'] = 8
        summary.add(row)
        summary.print(self.stdout)
        text = self.stdout.getvalue()
        self.assertIn('Longest run of non-200 responses in seconds: 3.', text)
        self.assertIn('"503": 2', text)
        self.assertIn('"fixture-box": 9', text)


if __name__ == '__main__':
    unittest.main()
