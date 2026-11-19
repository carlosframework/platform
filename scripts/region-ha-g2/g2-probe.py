#!/usr/bin/env python3
import argparse
from collections import Counter
from datetime import datetime, timedelta, timezone
import ipaddress
import json
import math
import os
from pathlib import Path
import re
import subprocess
import sys
import threading
import tempfile
import time
import uuid


TEXT = {
    'budget': 'Estimated lock reads {estimate} exceed the limit of {cap}.',
    'cap': 'Lock reads stopped at the limit.',
    'aws': 'Only an S3 get-object read is allowed.',
    'scope': 'Provide at least one fixture and one entry.',
    'entry': 'Each entry must have a unique name and a literal IP address.',
    'arguments': 'Check the fixture, write entry, duration and lock read limit.',
    'evidence': 'Evidence files already exist or cannot be opened.',
    'ranges': 'Supply valid ranges for every fixture in the acknowledgement file.',
    'worker': 'A probe task failed. The evidence is incomplete.',
    'interrupted': 'The probe was interrupted. Available evidence was saved.',
}
OWNER = re.compile(r'box/v1;ref=(?P<ref>[^;=]+);(?:iid=(?P<iid>[^;=]+);)?pid=(?P<pid>[1-9][0-9]*);ha=1')
RELEASED = re.compile(r'released/v1;ref=(?P<ref>[^;=]+)(?:;iid=(?P<iid>[^;=]+))?(?:;gen=1)?')
RFC3339 = re.compile(r'\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})')
HOST = re.compile(r'(?=.{1,253}\Z)(?:[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)*[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?')
NAME = re.compile(r'[A-Za-z0-9][A-Za-z0-9._-]*')


class Clock:
    monotonic = staticmethod(time.monotonic)
    sleep = staticmethod(time.sleep)

    @staticmethod
    def now():
        return datetime.now(timezone.utc)


def timestamp(value):
    if not isinstance(value, str) or not RFC3339.fullmatch(value):
        raise ValueError()
    parsed = datetime.fromisoformat(value.replace('Z', '+00:00'))
    if parsed.year == 1:
        raise ValueError()
    return parsed


def classify_lock(body, now):
    # Keep the state decisions aligned with region-ha-g3/pool-readiness.py.
    # Both copies are witnessed by scripts/testdata/region-ha-locks.json.
    result = dict(state='lock_absent', generation=None, expires_at=None,
                  iid=None, ref=None, marker='absent')
    if body is None:
        return result
    try:
        lock = json.loads(body)
        if not isinstance(lock, dict):
            raise ValueError()
        expires = timestamp(lock.get('expires_at'))
        owner = lock.get('owner', '')
        generation = lock.get('generation', 0)
        if (not isinstance(owner, str) or type(generation) is not int
                or not -(2 ** 63) <= generation < 2 ** 63):
            raise ValueError()
        # Storage generations: a held lock may carry carlos_generation, and
        # a release marker keeps its record in carlos_release_g instead of
        # carlos_release (owner ending ;gen=1). A generations field that
        # cannot be read is invalid, never absent, as hafresh.DecodeLock.
        if 'carlos_generation' in lock and (not isinstance(lock['carlos_generation'], str)
                                            or not lock['carlos_generation']):
            raise ValueError()
        gen = 'carlos_release_g' in lock
        if gen and 'carlos_release' in lock:
            raise ValueError()
        release = lock.get('carlos_release_g' if gen else 'carlos_release')
        if gen or release is not None or owner.startswith('released/v1;'):
            if (not isinstance(release, dict) or type(release.get('v')) is not int
                    or release['v'] != 1 or type(release.get('clean')) is not bool):
                raise ValueError()
            for field in ('box', 'iid', 'lifetime', 'files_gen'):
                if not isinstance(release.get(field, ''), str):
                    raise ValueError()
            txid = release.get('txid', 0)
            if type(txid) is not int or not 0 <= txid < 2 ** 64:
                raise ValueError()
            timestamp(release.get('at'))
            result['marker'] = 'clean' if release['clean'] else 'unclean'
            result['state'] = 'marker_' + result['marker']
            parsed = RELEASED.fullmatch(owner)
        else:
            parsed = OWNER.fullmatch(owner)
            if (parsed is None or not parsed.group('iid') or len(parsed.group('pid')) > 19
                    or int(parsed.group('pid')) >= 2 ** 63):
                result['state'] = 'lock_old_format'
            else:
                result['state'] = 'awake' if expires > now else 'lock_expired_unreleased'
        if parsed:
            result.update(iid=parsed.group('iid'), ref=parsed.group('ref'))
        result.update(generation=lock.get('generation'), expires_at=lock['expires_at'])
    except (ValueError, TypeError, UnicodeError):
        result.update(state='lock_invalid', marker=None)
    return result


class ReadError(Exception):
    pass


class AWSRunner:
    def __init__(self, profile, region, runner=None):
        self.profile, self.region = profile, region
        self.runner = runner or subprocess.run

    def __call__(self, verb, *, bucket, key):
        if (verb != 'get-object' or not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9.-]*', bucket)
                or not re.fullmatch(r'[A-Za-z0-9._/-]+', key)):
            raise ValueError(TEXT['aws'])
        command = ['aws', '--profile', self.profile, '--region', self.region,
                   '--no-cli-pager', '--cli-connect-timeout', '2', '--cli-read-timeout', '5',
                   's3api', verb, '--bucket', bucket, '--key', key]
        env = dict(os.environ, AWS_MAX_ATTEMPTS='1', AWS_RETRY_MODE='standard',
                   AWS_EC2_METADATA_DISABLED='true', AWS_PAGER='')
        # Like pool-readiness.py, keep the object separate from CLI response metadata.
        root = os.environ.get('TMPDIR') or str(Path.home() / '.cache')
        try:
            with tempfile.TemporaryDirectory(prefix='g2-lock-', dir=root) as scratch:
                target = Path(scratch) / 'object'
                result = self.runner(command + [str(target)], stdin=subprocess.DEVNULL,
                                     capture_output=True, text=True, timeout=10, check=False, env=env)
                if result.returncode:
                    # pool-readiness.py recognizes GetObject NoSuchKey. Also accept its 404 form.
                    if re.search(r'\((NoSuchKey|404)\) when calling the GetObject operation:', result.stderr):
                        return None
                    raise ReadError()
                return target.read_text()
        except (OSError, subprocess.SubprocessError, UnicodeError) as exc:
            raise ReadError() from exc


def base_record(kind, fixture, entry, clock):
    return dict(t=clock.now().isoformat().replace('+00:00', 'Z'), kind=kind,
                fixture=fixture, entry=entry, rid=None, rid_echo=None, status=None,
                box=None, hits=None, max=None, ms=None, err=None, curl_exit=None,
                slot=None, slot_utc=None)


def http_record(fixture, entry, ip, *, n=None, runner=None, clock=None):
    runner, clock = runner or subprocess.run, clock or Clock()
    row = base_record('get' if n is None else 'write', fixture, entry, clock)
    row.update(rid=str(uuid.uuid4()), rid_echo=False)
    if n is not None:
        row['n'] = n
    address = '[' + ip + ']' if ':' in ip else ip
    command = ['curl', '-q', '-sS', '-o', '-', '-w',
               '\n{"http_code":"%{http_code}","time_total":%{time_total}}',
               '--resolve', f'{fixture}:443:{address}', '--max-time', '5',
               '--noproxy', '*', '-H', 'X-Request-Id: ' + row['rid']]
    if n is not None:
        command.extend(['-X', 'POST'])
    command.append(f'https://{fixture}/' + (f'write?n={n}' if n is not None else ''))
    start = clock.monotonic()
    try:
        response = runner(command, stdin=subprocess.DEVNULL, capture_output=True,
                          text=True, timeout=6, check=False)
    except (OSError, subprocess.SubprocessError) as exc:
        row.update(ms=(clock.monotonic() - start) * 1000,
                   err='timeout' if isinstance(exc, subprocess.TimeoutExpired) else 'process_error')
        return row
    row['ms'] = (clock.monotonic() - start) * 1000
    row['curl_exit'] = response.returncode
    try:
        body, metadata = response.stdout.rsplit('\n', 1)
        meta = json.loads(metadata)
        code, elapsed = meta['http_code'], meta['time_total']
        if isinstance(code, str) and re.fullmatch('[0-9]{3}', code):
            code = int(code)
        if (type(code) is not int or not (code == 0 or 100 <= code <= 599)
                or type(elapsed) not in (float, int) or not math.isfinite(elapsed) or elapsed < 0):
            raise ValueError()
        row.update(status=code or None, ms=elapsed * 1000)
        if body.startswith('g2fixture '):
            fields = dict(re.findall(r'\b(box|hits|max|rid)=([^\s]+)', body))
            row['box'] = fields.get('box')
            for field in ('hits', 'max'):
                value = fields.get(field, '')
                row[field] = int(value) if re.fullmatch('[0-9]{1,19}', value) else None
            row['rid_echo'] = fields.get('rid') == row['rid']
    except (ValueError, TypeError, KeyError):
        row.update(status=None, err='invalid_response')
    if response.returncode:
        row.update(status=None, err='timeout' if response.returncode == 28 else 'curl_error')
    return row


def lock_record(fixture, bucket, prefix, *, aws, clock):
    row = base_record('lock', fixture, None, clock)
    start = clock.monotonic()
    try:
        body = aws('get-object', bucket=bucket, key=f'{prefix}/{fixture}/lock.json')
        row.update(classify_lock(body, clock.now()))
        if row['state'] == 'lock_invalid':
            row['err'] = 'lock_invalid'
    except ReadError:
        row.update(classify_lock(None, clock.now()))
        row.update(state='read_error', err='read_error', marker=None)
    row['ms'] = (clock.monotonic() - start) * 1000
    return row


class Budget:
    def __init__(self, cap, out, announce=None):
        self.cap, self.out, self.used = cap, out, 0
        self.announce = announce
        self.lock = threading.Lock()
        self.announced = False

    def take(self):
        with self.lock:
            allowed = self.used < self.cap
            if allowed:
                self.used += 1
            if self.used >= self.cap and not self.announced:
                print(TEXT['cap'], file=self.out, flush=True)
                self.announced = True
                if self.announce:
                    self.announce()
            return allowed


class Summary:
    def __init__(self, fixtures, expected=0, lock_expected=0):
        self.rows = {}
        self.expected = expected
        self.lock_expected = lock_expected
        if lock_expected:
            for fixture in fixtures:
                self.stream(fixture, None, 'lock')

    def stream(self, fixture, entry, kind):
        return self.rows.setdefault((fixture, entry, kind), {})

    def add(self, row):
        kind = row.get('stream') if row['kind'] in ('skipped', 'lock_skipped') else row['kind']
        if kind in ('get', 'write', 'lock'):
            self.stream(row['fixture'], row['entry'], kind)[row['slot']] = row

    def metrics(self, rows, kind='get'):
        count = self.lock_expected if kind == 'lock' else self.expected
        expected = set(range(count))
        recorded = {slot for slot, row in rows.items() if row['kind'] not in ('skipped', 'lock_skipped')}
        skipped = set(rows) - recorded
        missing = expected - set(rows)
        longest = run = 0
        # Completion order is irrelevant. Missing and skipped seconds cannot prove recovery.
        for slot in range(count):
            row = rows.get(slot, {})
            run = 0 if row.get('status') == 200 else run + 1
            longest = max(longest, run)
        return dict(expected=count, recorded=len(recorded), skipped=sorted(skipped),
                    missing=sorted(missing), longest=longest)

    def completeness(self):
        counts = {stream: dict(skipped=0, missing=0, worker_failed=0) for stream in ('http', 'lock')}
        for (_, _, kind), rows in self.rows.items():
            metrics = self.metrics(rows, kind)
            stream = counts['lock' if kind == 'lock' else 'http']
            for field in ('skipped', 'missing'):
                stream[field] += len(metrics[field])
            stream['worker_failed'] += sum(row.get('err') == 'worker_failed' for row in rows.values())
        return counts

    def print(self, out):
        for (fixture, entry, kind), rows in sorted(self.rows.items(), key=lambda item: (
                item[0][0], item[0][1] or '', item[0][2])):
            metrics = self.metrics(rows, kind)
            if kind == 'lock':
                print(f'Lock reads for {fixture}: expected {metrics["expected"]}, '
                      f'recorded {metrics["recorded"]}, skipped {len(metrics["skipped"])}, '
                      f'missing {len(metrics["missing"])}.', file=out)
                continue
            records = [row for row in rows.values() if row['kind'] != 'skipped']
            status = Counter(str(row['status']) if row['status'] is not None else 'none' for row in records)
            boxes = Counter(row['box'] or 'unknown' for row in records)
            print(f'Summary for {fixture} through {entry} ({kind}).', file=out)
            print('Counts by status: ' + json.dumps(status, sort_keys=True) + '.', file=out)
            print('Counts by serving box: ' + json.dumps(boxes, sort_keys=True) + '.', file=out)
            print(f'Expected time slots: {metrics["expected"]}. Recorded time slots: {metrics["recorded"]}. '
                  f'Skipped time slots: {len(metrics["skipped"])}. Missing time slots: {len(metrics["missing"])}.', file=out)
            print(f'Skipped time slot numbers: {metrics["skipped"]}. Missing time slot numbers: {metrics["missing"]}.', file=out)
            print(f'Longest run of non-200 responses in seconds: {metrics["longest"]}.', file=out)


class Parser(argparse.ArgumentParser):
    def error(self, message):
        raise ValueError(message.rstrip('.') + '.')


def parse_args(argv):
    parser = Parser(description='Collect drill evidence or compare saved acknowledgements with ranges.')
    parser.add_argument('--fixture', action='append', default=[])
    parser.add_argument('--entry', action='append', default=[])
    parser.add_argument('--write-entry')
    parser.add_argument('--write-base', type=int, help=(
        'Write n is this base plus the slot number plus one. The default is run start epoch seconds '
        'times 1000000. Use a distinct base for runs started in the same second. '
        "Comparison includes only this run's write range."))
    parser.add_argument('--bucket')
    parser.add_argument('--prefix', default='instances')
    parser.add_argument('--profile')
    parser.add_argument('--region')
    parser.add_argument('--lock-every', type=float, default=5)
    parser.add_argument('--max-lock-gets', type=int, default=20000)
    parser.add_argument('--duration', type=float, help='Collect for up to 1000000 seconds.')
    parser.add_argument('--out', required=True)
    parser.add_argument('--compare', metavar='RANGES_FILE',
                        help='Compare saved acknowledgements without making requests.')
    args = parser.parse_args(argv)
    if args.compare:
        if args.fixture or args.entry or args.duration is not None:
            raise ValueError(TEXT['ranges'])
        return args
    if not args.fixture or not args.entry:
        raise ValueError(TEXT['scope'])
    args.entries = {}
    for entry in args.entry:
        name, sep, address = entry.partition('=')
        try:
            ipaddress.ip_address(address)
        except ValueError:
            raise ValueError(TEXT['entry']) from None
        if not sep or not NAME.fullmatch(name) or name in args.entries or '%' in address:
            raise ValueError(TEXT['entry'])
        args.entries[name] = address
    if (len(set(args.fixture)) != len(args.fixture)
            or any(not HOST.fullmatch(host) for host in args.fixture)
            or args.write_entry not in args.entries
            or args.duration is None or not math.isfinite(args.duration) or args.duration <= 0
            or not math.isfinite(args.lock_every) or args.lock_every <= 0
            or math.ceil(args.duration) > 1000000
            or (args.write_base is not None and not 0 <= args.write_base < 2 ** 63 - math.ceil(args.duration))
            or args.max_lock_gets < 0 or not args.bucket or not args.profile or not args.region
            or not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9.-]*', args.bucket)
            or not re.fullmatch(r'[A-Za-z0-9._/-]+', args.prefix)
            or args.prefix.startswith('/') or args.prefix.endswith('/')
            or '..' in args.prefix.split('/')):
        raise ValueError(TEXT['arguments'])
    estimate = len(args.fixture) * math.ceil(args.duration / args.lock_every)
    if estimate > args.max_lock_gets:
        raise ValueError(TEXT['budget'].format(estimate=estimate, cap=args.max_lock_gets))
    return args


class Probe:
    def __init__(self, args, *, runner=None, clock=None, out=None):
        self.args, self.runner, self.clock = args, runner, clock or Clock()
        self.out = out if out is not None else sys.stdout
        self.aws = AWSRunner(args.profile, args.region, runner=runner)
        self.budget = Budget(args.max_lock_gets, self.out,
                             lambda: self.note('lock_cap', TEXT['cap']))
        self.summary = Summary(args.fixture, math.ceil(args.duration),
                               math.ceil(args.duration / args.lock_every))
        for fixture in args.fixture:
            for entry in args.entries:
                self.summary.stream(fixture, entry, 'get')
            self.summary.stream(fixture, args.write_entry, 'write')
        self.mutex = threading.Lock()
        self.stop = threading.Event()
        self.failures = []

    def record(self, row):
        with self.mutex:
            self.evidence.write(json.dumps(row, allow_nan=False) + '\n')
            self.evidence.flush()
            self.summary.add(row)

    def stamp(self, row, slot, interval=1):
        row.update(slot=slot, slot_utc=(self.started_at + timedelta(seconds=slot * interval)).isoformat().replace('+00:00', 'Z'))
        return row

    def note(self, reason, message, **fields):
        row = base_record('note', fields.pop('fixture', None), fields.pop('entry', None), self.clock)
        row.update(reason=reason, message=message, **fields)
        self.record(self.stamp(row, max(0, int(self.clock.monotonic() - self.start))))

    def http_loop(self, fixture, entry, write=False):
        available = threading.BoundedSemaphore(6)
        active = []
        kind = 'write' if write else 'get'

        def request(slot):
            try:
                row = http_record(fixture, entry, self.args.entries[entry],
                                  n=self.write_base + slot + 1 if write else None,
                                  runner=self.runner, clock=self.clock)
                self.record(self.stamp(row, slot))
            except Exception as exc:
                self.note('worker_failed', TEXT['worker'], fixture=fixture, entry=entry,
                          stream=kind, failed_slot=slot, error=type(exc).__name__)
                row = base_record(kind, fixture, entry, self.clock)
                row['err'] = 'worker_failed'
                if write:
                    row['n'] = self.write_base + slot + 1
                self.record(self.stamp(row, slot))
                with self.mutex:
                    self.failures.append(type(exc).__name__)
            finally:
                available.release()

        try:
            for slot in range(math.ceil(self.args.duration)):
                if self.stop.is_set():
                    break
                delay = self.start + slot - self.clock.monotonic()
                if delay > 0:
                    self.clock.sleep(delay)
                if self.stop.is_set():
                    break
                reason = None
                if self.clock.monotonic() >= self.start + slot + 1:
                    reason = 'scheduler_delay'
                elif not available.acquire(blocking=False):
                    reason = 'in_flight_cap'
                if reason:
                    row = base_record('skipped', fixture, entry, self.clock)
                    row.update(stream=kind, reason=reason)
                    self.record(self.stamp(row, slot))
                    continue
                active = [thread for thread in active if thread.is_alive()]
                thread = threading.Thread(target=request, args=(slot,))
                try:
                    thread.start()
                except Exception:
                    available.release()
                    raise
                active.append(thread)
        finally:
            for thread in active:
                thread.join()

    def lock_loop(self, fixture):
        interval = self.args.lock_every
        next_read = 0
        for slot in range(self.summary.lock_expected):
            if self.stop.is_set():
                break
            due = self.start + slot * interval
            reason = None
            if slot < next_read:
                reason = 'slow_previous_read'
            else:
                delay = due - self.clock.monotonic()
                if delay > 0:
                    self.clock.sleep(delay)
                if self.stop.is_set():
                    break
                if self.clock.monotonic() >= min(due + interval, self.end):
                    reason = 'scheduler_delay'
                elif not self.budget.take():
                    reason = 'budget_cap'
            if reason:
                row = base_record('lock_skipped', fixture, None, self.clock)
                row.update(stream='lock', reason=reason)
            else:
                row = lock_record(fixture, self.args.bucket, self.args.prefix,
                                  aws=self.aws, clock=self.clock)
                # Account for each elapsed slot without sending a catch-up burst.
                next_read = math.ceil((self.clock.monotonic() - self.start) / interval)
            self.record(self.stamp(row, slot, interval))

    def worker(self, action, *args):
        try:
            action(*args)
        except Exception as exc:
            self.note('worker_failed', TEXT['worker'], error=type(exc).__name__)
            with self.mutex:
                self.failures.append(type(exc).__name__)
            self.stop.set()

    def run(self):
        # Check both before creating either. Exclusive opens still protect against races.
        if any(os.path.lexists(path) for path in (self.args.out, self.args.out + '.acks')):
            raise FileExistsError(TEXT['evidence'])
        evidence = open(self.args.out, 'x', encoding='utf-8')
        try:
            ack_file = open(self.args.out + '.acks', 'x', encoding='utf-8')
        except OSError:
            evidence.close()
            Path(self.args.out).unlink()
            raise
        with evidence:
            with ack_file:
                self.evidence = evidence
                self.start = self.clock.monotonic()
                self.end = self.start + self.args.duration
                self.started_at = self.clock.now()
                self.write_base = (int(self.started_at.timestamp()) * 1000000
                                   if self.args.write_base is None else self.args.write_base)
                self.note('run_start', 'The probe started.', fixtures=self.args.fixture,
                          write_base=self.write_base, expected_slots=math.ceil(self.args.duration))
                threads = []
                interrupted = False
                try:
                    for fixture in self.args.fixture:
                        jobs = [(self.http_loop, (fixture, entry)) for entry in self.args.entries]
                        jobs += [(self.http_loop, (fixture, self.args.write_entry, True)),
                                 (self.lock_loop, (fixture,))]
                        for action, params in jobs:
                            thread = threading.Thread(target=self.worker, args=(action, *params))
                            thread.start()
                            threads.append(thread)
                    for thread in threads:
                        thread.join()
                except KeyboardInterrupt:
                    interrupted = True
                finally:
                    self.stop.set()
                    for thread in threads:
                        thread.join()
                    acks, _ = evidence_acks(self.args.out)
                    json.dump(acks, ack_file)
                    ack_file.write('\n')
                    ack_file.flush()
                self.summary.print(self.out)
                if interrupted:
                    print(TEXT['interrupted'], file=self.out)
                counts = self.summary.completeness()
                incomplete = bool(self.failures) or any(value for stream in counts.values() for value in stream.values())
                message = 'Evidence complete.'
                if incomplete:
                    message = ('Evidence incomplete: ' + '; '.join(
                        f'{name.upper() if name == "http" else name} skipped {stream["skipped"]}, '
                        f'missing {stream["missing"]}, failed {stream["worker_failed"]}'
                        for name, stream in counts.items()) + f'; worker failures {len(self.failures)}.')
                self.note('evidence_incomplete' if incomplete else 'evidence_complete', message,
                          counts=counts, worker_failures=len(self.failures))
                print(message, file=self.out, flush=True)
                if incomplete:
                    return 3
                if interrupted:
                    return 130
        return 0


def lost_acks(acks, body):
    ranges = []
    for part in body.strip().split(',') if body.strip() else []:
        if not re.fullmatch(r'[1-9][0-9]{0,18}(?:-[1-9][0-9]{0,18})?', part):
            raise ValueError(TEXT['ranges'])
        pair = part.split('-')
        lo, hi = int(pair[0]), int(pair[-1])
        if hi < lo or hi >= 2 ** 63:
            raise ValueError(TEXT['ranges'])
        ranges.append((lo, hi))
    return sorted(n for n in set(acks) if not any(lo <= n <= hi for lo, hi in ranges))


def evidence_acks(path):
    acks = {}
    bounds = None
    with open(path, encoding='utf-8') as source:
        for line in source:
            row = json.loads(line)
            if row.get('reason') == 'run_start':
                base, count = row['write_base'], row['expected_slots']
                if (bounds is not None or type(base) is not int or type(count) is not int
                        or base < 0 or not 0 < count <= 1000000 or base + count >= 2 ** 63):
                    raise ValueError(TEXT['ranges'])
                bounds = (base + 1, base + count)
                acks = {host: set() for host in row['fixtures']}
            if row.get('kind') == 'write':
                n = row.get('n')
                if bounds is None or row['fixture'] not in acks:
                    raise ValueError(TEXT['ranges'])
                if (type(n) is int and bounds[0] <= n <= bounds[1] and row['status'] == 200
                        and row['rid_echo'] is True and row['err'] is None):
                    acks[row['fixture']].add(n)
    if bounds is None:
        raise ValueError(TEXT['ranges'])
    return {host: sorted(values) for host, values in acks.items()}, bounds


def compare(args, out):
    rebuilt, bounds = evidence_acks(args.out)
    ack_path = Path(args.out + '.acks')
    saved = ack_path.read_text() if ack_path.exists() else ''
    acks = json.loads(saved) if saved.strip() else rebuilt
    if (not isinstance(acks, dict) or not acks or any(
            not HOST.fullmatch(host) or not isinstance(values, list)
            or any(type(n) is not int or not 0 < n < 2 ** 63 for n in values)
            for host, values in acks.items())):
        raise ValueError(TEXT['ranges'])
    if set(acks) != set(rebuilt):
        raise ValueError(TEXT['ranges'])
    acks = {host: [n for n in values if bounds[0] <= n <= bounds[1]]
            for host, values in acks.items()}
    body = Path(args.compare).read_text()
    if body.lstrip().startswith('{'):
        bodies = json.loads(body)
    elif len(acks) == 1:
        bodies = {next(iter(acks)): body}
    else:
        raise ValueError(TEXT['ranges'])
    if (not isinstance(bodies, dict) or set(bodies) != set(acks)
            or any(not isinstance(value, str) for value in bodies.values())):
        raise ValueError(TEXT['ranges'])
    losses = {host: lost_acks(values, bodies[host]) for host, values in acks.items()}
    for host, missing in sorted(losses.items()):
        print(f'Lost acknowledged writes for {host}: {json.dumps(missing)}.', file=out)
    return 0


def main(argv=None, *, runner=None, clock=None, out=None):
    out = out if out is not None else sys.stdout
    try:
        args = parse_args(argv)
        if args.compare:
            return compare(args, out)
        return Probe(args, runner=runner, clock=clock, out=out).run()
    except OSError:
        print(TEXT['evidence'], file=out)
        return 2
    except (ValueError, UnicodeError) as exc:
        print(str(exc) or TEXT['arguments'], file=out)
        return 2


if __name__ == '__main__':
    sys.exit(main())
