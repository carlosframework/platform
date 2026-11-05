import fcntl
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
import time

TEXT = json.loads(Path(__file__).with_name('text.json').read_text())
TABLE = 'carlos_p3b2_fault'
TIMER = 'carlos-p3b2-fault-expire'
LIB = '/usr/local/lib/carlos-p3b2-fault'
STATE = '/var/lib/carlos-p3b2-fault'
DROP = '/etc/systemd/system/carlos-edge.service.d/90-p3b2-fault.conf'
PERMIT = '/run/carlos-group-maintenance/permit.json'
MARK = '0xc350b205'
FILES = ('fault.sh', 'fault.py', 'text.json')


def require(ok):
    if not ok:
        raise ValueError(TEXT['unsafe'])


def run(*args, data=None, check=True, timeout=15):
    p = subprocess.run(args, input=data, text=True, capture_output=True, timeout=timeout)
    if check:
        require(p.returncode == 0)
    return p


def span(value):
    # systemctl renders monotonic microseconds as a timespan on some versions.
    if value.isdecimal():
        return int(value) / 1000000
    units = {'us': 1e-6, 'ms': .001, 's': 1, 'min': 60, 'h': 3600,
             'd': 86400, 'w': 604800, 'month': 2629800, 'y': 31557600}
    parts = re.findall(r'([0-9]+(?:\.[0-9]+)?)(us|ms|min|month|s|h|d|w|y)', value)
    require(parts and ''.join(a + b for a, b in parts) == value.replace(' ', ''))
    return sum(float(a) * units[b] for a, b in parts)


class Harness:
    def __init__(self):
        test = os.environ.get('CARLOS_P3B2_FAULT_TEST_ROOT')
        require(not (test is not None and os.geteuid() == 0))
        require(test is not None or os.geteuid() == 0)
        require(test is None or (test.startswith('/') and Path(test).is_dir()))
        self.root = test or ''
        self.owner = os.geteuid() if test else 0
        self.state = self.path(STATE)

    def path(self, value):
        return Path(self.root + value)

    def directory(self, path, mode=0o700):
        # Check every ancestor before creating a root-owned destination.
        current = Path(self.root) if self.root else Path(path.anchor)
        for part in path.relative_to(current).parts:
            current /= part
            if not current.exists():
                current.mkdir(mode=mode if current == path else 0o755)
            s = current.lstat()
            require(stat.S_ISDIR(s.st_mode) and s.st_uid in {0, self.owner}
                    and not s.st_mode & 0o022)
        require(path.stat().st_uid == self.owner)
        path.chmod(mode)

    def read(self, path, limit=8192):
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW)
        with os.fdopen(fd, 'rb') as f:
            s = os.fstat(f.fileno())
            require(stat.S_ISREG(s.st_mode) and s.st_uid == self.owner
                    and not s.st_mode & 0o022 and s.st_nlink == 1 and s.st_size <= limit)
            return f.read(limit).decode()

    def write(self, path, data):
        tmp = path.with_name(path.name + '.new')
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
        with os.fdopen(fd, 'w') as f:
            f.write(data)
            f.flush()
            os.fsync(f.fileno())
        os.replace(tmp, path)
        self.sync(path.parent)

    def sync(self, directory):
        fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(fd)
        finally:
            os.close(fd)

    def log(self, event, **values):
        row = dict(at=time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
                   event=event, **values)
        fd = os.open(self.state / 'log.jsonl', os.O_WRONLY | os.O_APPEND | os.O_CREAT |
                     os.O_NOFOLLOW, 0o600)
        with os.fdopen(fd, 'a') as f:
            s = os.fstat(f.fileno())
            require(s.st_uid == self.owner and stat.S_ISREG(s.st_mode) and s.st_nlink == 1)
            f.write(json.dumps(row, separators=(',', ':')) + '\n')
            f.flush()
            os.fsync(f.fileno())

    def imds(self):
        token = run('curl', '--noproxy', '*', '-fsS', '--connect-timeout', '2',
                    '--max-time', '3', '-X', 'PUT', '-H',
                    'X-aws-ec2-metadata-token-ttl-seconds: 60',
                    'http://169.254.169.254/latest/api/token').stdout.strip()
        require(token and '\n' not in token)
        def get(key):
            return run('curl', '--noproxy', '*', '-fsS', '--connect-timeout', '2',
                       '--max-time', '3', '-H', 'X-aws-ec2-metadata-token: ' + token,
                       'http://169.254.169.254/latest/meta-data/' + key).stdout.strip()
        iid = get('instance-id')
        macs = get('network/interfaces/macs/').split()
        require(1 <= len(macs) <= 32)
        cidrs = []
        for mac in macs:
            require(re.fullmatch(r'(?:[0-9a-f]{2}:){5}[0-9a-f]{2}/', mac))
            cidrs += get('network/interfaces/macs/' + mac + 'vpc-ipv4-cidr-blocks').split()
        require(cidrs and len(cidrs) <= 128)
        nets = [ipaddress.IPv4Network(c, strict=True) for c in cidrs]
        require(all(n.prefixlen > 0 for n in nets))
        return iid, nets

    def identity(self, marker, permit):
        require(set(marker) == {'mode', 'iid', 'boot_id', 'transaction', 'minutes', 'armed_at'})
        require(marker['mode'] in {'fault', 'pause'})
        require(re.fullmatch(r'i-(?:[0-9a-f]{8}|[0-9a-f]{17})', marker['iid']))
        require(re.fullmatch(r'[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}', marker['boot_id']))
        require(re.fullmatch(r'[A-Za-z0-9_-]{1,80}', marker['transaction']))
        require(type(marker['minutes']) is int and 1 <= marker['minutes'] <= 60)
        require(type(marker['armed_at']) in {int, float} and
                0 <= time.time() - marker['armed_at'] <= 3600)
        require(marker['boot_id'] == self.path('/proc/sys/kernel/random/boot_id').read_text().strip())
        if permit:
            p = json.loads(self.read(self.path(PERMIT)))
            require(p.get('transaction') == marker['transaction'])
        iid, nets = self.imds()
        require(marker['iid'] == iid)
        return nets

    def table(self):
        p = run('nft', '-j', 'list', 'table', 'inet', TABLE, check=False)
        if p.returncode:
            require('No such file or directory' in p.stderr)
            return None
        return json.loads(p.stdout)

    def timer(self):
        p = run('systemctl', 'show', TIMER + '.timer', '--property=ActiveState',
                '--property=NextElapseUSecMonotonic', '--property=LoadState', check=False)
        values = dict(line.split('=', 1) for line in p.stdout.splitlines() if '=' in line)
        require(p.returncode == 0 or values.get('LoadState') == 'not-found')
        return values

    def timer_available(self):
        timer = self.timer()
        require(timer.get('LoadState') == 'not-found' or timer.get('ActiveState') == 'inactive')

    def rules(self, marker, nets, timeout=True):
        allowed = nets + [ipaddress.IPv4Network('127.0.0.0/8'),
                          ipaddress.IPv4Network('169.254.0.0/16')]
        remaining = [ipaddress.IPv4Network('0.0.0.0/0')]
        for skip in ipaddress.collapse_addresses(allowed):
            out = []
            for net in remaining:
                if net.subnet_of(skip):
                    continue
                out.extend(net.address_exclude(skip) if skip.subnet_of(net) else [net])
            remaining = out
        ttl = ' timeout %dm' % marker['minutes'] if timeout else ''
        flags = 'interval, timeout' if timeout else 'interval'
        v4 = ', '.join(str(n) + ttl for n in sorted(remaining))
        remaining6 = [ipaddress.IPv6Network('::/0')]
        for skip in (ipaddress.IPv6Network('::1/128'), ipaddress.IPv6Network('fe80::/10')):
            remaining6 = [part for net in remaining6 for part in (
                net.address_exclude(skip) if skip.subnet_of(net) else [net])]
        v6 = ', '.join(str(n) + ttl for n in sorted(remaining6))
        rows = [f'add table inet {TABLE}',
                f'add set inet {TABLE} fault_dst {{ type ipv4_addr; flags {flags}; }}',
                f'add element inet {TABLE} fault_dst {{ {v4} }}',
                f'add set inet {TABLE} fault_dst6 {{ type ipv6_addr; flags {flags}; }}',
                f'add element inet {TABLE} fault_dst6 {{ {v6} }}',
                f'add chain inet {TABLE} output {{ type filter hook output priority -10; policy accept; }}',
                f'add chain inet {TABLE} input {{ type filter hook input priority -10; policy accept; }}']
        pause = marker['mode'] == 'pause'
        uid = 'meta skuid "carlos" ' if pause else ''
        mark = f'ct mark set {MARK} ' if pause else ''
        inbound = f'ct state established ct mark {MARK} ' if pause else ''
        for family, addrset in [('ip', 'fault_dst'), ('ip6', 'fault_dst6')]:
            rows += [f'add rule inet {TABLE} output {uid}meta l4proto {{ tcp, udp }} '
                     f'th dport 443 {family} daddr @{addrset} {mark}counter drop',
                     f'add rule inet {TABLE} input {inbound}meta l4proto {{ tcp, udp }} '
                     f'th sport 443 {family} saddr @{addrset} counter drop']
        return '\n'.join(rows) + '\n'

    def inject(self, marker, nets):
        require(self.table() is None)
        self.timer_available()
        minutes = marker['minutes']
        # Only the isolated rehearsal runner writes this root-owned file.
        delay = self.state / 'rehearsal-timer-minutes'
        timer_minutes = minutes
        if delay.exists():
            timer_minutes = int(self.read(delay))
            require(minutes < timer_minutes <= 10)
            self.log('rehearsal', message=TEXT['rehearsal'], minutes=timer_minutes)
        run('systemd-run', '--unit=' + TIMER, '--collect',
            '--on-active=%dm' % timer_minutes, '--timer-property=AccuracySec=1s',
            '--timer-property=RemainAfterElapse=no',
            '/bin/sh', str(self.path(LIB + '/fault.sh')), 'expire')
        self.log('timer-armed', minutes=timer_minutes)
        timer = self.timer()
        remaining = span(timer.get('NextElapseUSecMonotonic', '0')) - time.monotonic()
        require(timer.get('ActiveState') == 'active' and 0 < remaining <= timer_minutes * 60 + 1)
        self.log('timer-verified', timer=timer, remaining=remaining)
        rules = self.rules(marker, nets)
        if run('nft', '-c', '-f', '-', data=rules, check=False).returncode:
            rules = self.rules(marker, nets, timeout=False)
            run('nft', '-c', '-f', '-', data=rules)
            self.log('timer-only', message=TEXT['fallback'])
            print(TEXT['fallback'], file=sys.stderr)
        timer = self.timer()
        remaining = span(timer.get('NextElapseUSecMonotonic', '0')) - time.monotonic()
        require(timer.get('ActiveState') == 'active' and 35 < remaining <= timer_minutes * 60 + 1)
        run('nft', '-f', '-', data=rules)
        table = self.table()
        require(table is not None)
        self.log('table-added', mode=marker['mode'], transaction=marker['transaction'],
                 minutes=minutes, kernel_timeout='flags interval, timeout' in rules,
                 rules_sha256=hashlib.sha256(rules.encode()).hexdigest())
        self.log('counters', packets=packets(table))

    def arm(self, verb, args):
        require(len(args) == 8 and args[::2] == ['--iid', '--boot', '--transaction', '--minutes'])
        require(re.fullmatch(r'([1-9]|[1-5][0-9]|60)', args[7]))
        marker = dict(mode='pause' if verb == 'arm-pause' else 'fault', iid=args[1],
                      boot_id=args[3], transaction=args[5], minutes=int(args[7]), armed_at=time.time())
        nets = self.identity(marker, False)
        require(not (self.state / 'marker.json').exists())
        require(self.table() is None)
        self.timer_available()
        if verb == 'fault-now':
            self.log('fault-now', **marker)
            self.inject(marker, nets)
            return
        self.directory(self.path(DROP).parent, 0o755)
        self.write(self.state / 'marker.json', json.dumps(marker))
        self.write(self.path(DROP), '[Service]\nExecStartPre=-+/bin/sh ' + LIB + '/fault.sh prestart\n')
        run('systemctl', 'daemon-reload')
        self.log('arm', **marker)

    def prestart(self):
        path = self.state / 'marker.json'
        if not path.exists():
            return
        marker = json.loads(self.read(path))
        nets = self.identity(marker, True)
        # Rename while holding the harness lock, before timer or nft mutation.
        os.replace(path, self.state / 'consumed.json')
        self.sync(self.state)
        self.log('consume', **marker)
        self.inject(marker, nets)

    def remove(self, event, evidence=True):
        def record(kind, **values):
            if evidence:
                try:
                    self.log(kind, **values)
                except (OSError, ValueError):
                    print(TEXT['log_failed'], file=sys.stderr)

        try:
            table = self.table()
            if table is not None:
                record('counters', packets=packets(table))
        except (OSError, ValueError, subprocess.SubprocessError):
            pass
        # Counter evidence must never gate removal. Readback decides success.
        run('nft', 'delete', 'table', 'inet', TABLE, check=False)
        require(self.table() is None)
        if event == 'remove':
            run('systemctl', 'stop', TIMER + '.timer', check=False)
            self.timer_available()
        record(event)
        record('removal-readback', table_present=False)

    def disarm(self):
        (self.state / 'marker.json').unlink(missing_ok=True)
        self.path(DROP).unlink(missing_ok=True)
        run('systemctl', 'daemon-reload')
        self.log('disarm')

    def status(self):
        table = self.table()
        hashes = {f: hashlib.sha256(self.read(self.path(LIB + '/' + f), 40000).encode()).hexdigest()
                  for f in FILES}
        marker = 'armed' if (self.state / 'marker.json').exists() else (
            'consumed' if (self.state / 'consumed.json').exists() else 'absent')
        with open(self.state / 'log.jsonl', 'rb') as f:
            f.seek(max(0, os.fstat(f.fileno()).st_size - 4096))
            lines = f.read().decode(errors='replace').splitlines()[1:][-8:]
        return dict(hashes=hashes, marker=marker, drop_in=self.path(DROP).exists(),
                    table_present=table is not None, packets=packets(table),
                    timer=self.timer(), log=lines,
                    rehearsal_override=(self.state / 'rehearsal-timer-minutes').exists())

    def uninstall(self):
        self.remove('remove')
        self.disarm()
        run('systemctl', 'stop', TIMER + '.timer', check=False)
        run('systemctl', 'stop', TIMER + '.service', check=False)
        require(self.timer().get('ActiveState') in {'inactive', 'failed'})
        service = run('systemctl', 'show', TIMER + '.service', '--property=ActiveState')
        require(service.stdout.strip() in {'ActiveState=inactive', 'ActiveState=failed'})
        result = self.status()
        for f in FILES:
            self.path(LIB + '/' + f).unlink()
        self.path(LIB).rmdir()
        for name in ('bundle.b64', 'bundle.tar'):
            self.path('/run/carlos-p3b2-fault/' + name).unlink(missing_ok=True)
        runtime = self.path('/run/carlos-p3b2-fault')
        if runtime.exists():
            runtime.rmdir()
        for name in ('marker.json', 'consumed.json', 'log.jsonl', 'lock', 'rehearsal-timer-minutes'):
            (self.state / name).unlink(missing_ok=True)
        self.state.rmdir()
        result['uninstalled'] = not any(self.path(p).exists() for p in (LIB, STATE, DROP))
        require(result['uninstalled'])
        emit(result)


def packets(table):
    if isinstance(table, dict):
        return sum(v if k == 'packets' and type(v) is int else packets(v) for k, v in table.items())
    if isinstance(table, list):
        return sum(packets(v) for v in table)
    return 0


def emit(data):
    body = json.dumps(data, separators=(',', ':'))
    require(len(body.encode()) <= 8192)
    print(body)


def acquire_lock(lock, wait=False):
    deadline = time.monotonic() + 10
    while True:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            return
        except BlockingIOError:
            if not wait or time.monotonic() >= deadline:
                raise
            time.sleep(0.05)


def main():
    os.umask(0o077)
    h = None
    state_ready = False
    verb = sys.argv[1] if len(sys.argv) > 1 else ''
    try:
        h = Harness()
        if verb == 'expire':
            require(len(sys.argv) == 2)
            try:
                h.directory(h.state)
                state_ready = True
            except (OSError, ValueError):
                print(TEXT['log_failed'], file=sys.stderr)
            h.remove('expire', evidence=state_ready)
            return 0
        h.directory(h.state)
        state_ready = True
        if verb == 'prestart':
            output = run('systemd-run', '--unit=carlos-p3b2-fault-prestart', '--collect',
                '--wait', '--pipe', '--property=RuntimeMaxSec=60s',
                '/bin/sh', str(h.path(LIB + '/fault.sh')), 'consume', timeout=75)
            sys.stderr.write(output.stderr)
            return 0
        fd = os.open(h.state / 'lock', os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
        with os.fdopen(fd, 'w') as lock:
            acquire_lock(lock, wait=verb == 'consume')
            if verb in {'arm-fault', 'arm-pause', 'fault-now'}:
                h.arm(verb, sys.argv[2:])
            else:
                require(len(sys.argv) == 2)
                if verb == 'install':
                    h.directory(h.path(LIB))
                    for name in FILES:
                        h.read(h.path(LIB + '/' + name), 40000)
                        h.path(LIB + '/' + name).chmod(0o600)
                    h.log('install')
                elif verb == 'consume':
                    h.prestart()
                elif verb in {'expire', 'remove'}:
                    h.remove(verb)
                elif verb == 'status':
                    emit(h.status())
                elif verb == 'disarm':
                    h.disarm()
                elif verb == 'uninstall':
                    h.uninstall()
                else:
                    require(False)
    except Exception as exc:
        if h is not None and state_ready:
            try:
                h.log('refused', verb=verb, error=type(exc).__name__)
            except Exception:
                pass
        print(TEXT['failed'], file=sys.stderr)
        # An attempted fault can fail without blocking the requested edge start.
        return 0 if verb in {'prestart', 'consume', 'fault-now'} else 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
