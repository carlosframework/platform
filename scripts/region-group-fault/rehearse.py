import argparse
import ast
import base64
from datetime import datetime
import hashlib
import json
import os
from pathlib import Path
import shlex
import signal
import subprocess
import sys
import time
import uuid
import zlib

from bundle import build
from client import command, result, TEXT

IID = 'i-00000000000000000'
BOOT = '00000000-0000-0000-0000-000000000000'
TX = 'p3b2-rehearsal'
REMOTE = '/var/lib/carlos-p3b2-rehearsal'
UNITS = ('carlos-edge.service', 'carlos-edge-group.conf', 'carlos.slice',
         'data-instances.mount', 'run-carlos-instances.mount', 'run-carlos-logs.mount')
PHASES = ('prestart', 'consumed', 'kernel', 'pause', 'repair')
GROUP_INIT = 'infra/modules/region-host/group-init.sh.tftpl'
HAIRPIN_FILES = ('/etc/systemd/system/carlos-edge.service.d/60-hairpin.conf',
                 '/etc/systemd/system/carlos-hairpin-reset.service')


def check(value):
    if not value:
        raise RuntimeError(TEXT['probe'])


def q(value):
    return shlex.quote(str(value))


def write_command(path, data, mode='0600'):
    value = base64.b64encode(data.encode()).decode()
    return 'printf %s ' + q(value) + ' | base64 -d > ' + q(path) + '; chmod ' + mode + ' ' + q(path)


class AWS:
    def __init__(self, args):
        self.a = args
        self.history = []

    def call(self, *words, raw=False):
        cmd = ['aws', '--profile', self.a.profile, '--region', self.a.region,
               '--output', 'json', '--no-cli-pager', '--cli-connect-timeout', '5', '--cli-read-timeout', '30', *words]
        self.history.append(cmd)
        if self.a.dry_run:
            print(json.dumps(cmd))
            return {} if not raw else ''
        env = dict(os.environ, AWS_PAGER='', AWS_MAX_ATTEMPTS='2')
        for key in list(env):
            if key.startswith('AWS_ENDPOINT_URL') or key in {
                    'AWS_ACCESS_KEY_ID', 'AWS_SECRET_ACCESS_KEY', 'AWS_SESSION_TOKEN',
                    'AWS_SECURITY_TOKEN', 'AWS_PROFILE', 'AWS_DEFAULT_PROFILE'}:
                del env[key]
        p = subprocess.run(cmd, capture_output=True, text=True, env=env, timeout=180)
        if p.returncode:
            raise RuntimeError(p.stderr)
        return p.stdout if raw else json.loads(p.stdout or '{}')

    def online(self, iid):
        data = self.call('ssm', 'describe-instance-information', '--filters',
                         json.dumps([{'Key': 'InstanceIds', 'Values': [iid]}]))
        return any(row.get('PingStatus') == 'Online' for row in data.get('InstanceInformationList', []))

    def connected(self, iid):
        state = self.call('ssm', 'get-connection-status', '--target', iid).get('Status')
        check(isinstance(state, str))
        state = state.lower()
        check(state in {'connected', 'notconnected'})
        return state == 'connected'

    def remote(self, iid, commands, wait=True):
        value = self.call('ssm', 'send-command', '--instance-ids', iid,
                          '--document-name', 'AWS-RunShellScript', '--timeout-seconds', '60',
                          '--parameters', json.dumps({'commands': commands, 'executionTimeout': ['180']}))
        if self.a.dry_run or not wait:
            return ''
        cid = value['Command']['CommandId']
        deadline = time.monotonic() + 200
        while time.monotonic() < deadline:
            try:
                reply = self.call('ssm', 'get-command-invocation', '--command-id', cid,
                                  '--instance-id', iid)
            except RuntimeError as exc:
                if 'InvocationDoesNotExist' not in str(exc):
                    raise
                time.sleep(2)
                continue
            if reply['Status'] == 'Success':
                return reply.get('StandardOutputContent', '')
            if reply['Status'] in {'Failed', 'Cancelled', 'TimedOut'}:
                raise RuntimeError(reply.get('StandardErrorContent', TEXT['remote']))
            time.sleep(2)
        raise TimeoutError(TEXT['remote'])


def user_data(region):
    # Region is validated before it is embedded into the root bootstrap.
    return '''#!/bin/sh
set -eu
export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y curl python3 nftables util-linux ca-certificates
mkdir -p -m 0700 /var/lib/carlos-p3b2-rehearsal
curl -fsSL --connect-timeout 5 --max-time 120 -o /var/lib/carlos-p3b2-rehearsal/ssm.deb \\
  https://s3.%s.amazonaws.com/amazon-ssm-%s/latest/debian_arm64/amazon-ssm-agent.deb
dpkg -i /var/lib/carlos-p3b2-rehearsal/ssm.deb
rm /var/lib/carlos-p3b2-rehearsal/ssm.deb
systemctl enable --now amazon-ssm-agent
''' % (region, region)


def probe_source(region, bucket):
    return '''import json, pathlib, subprocess, time
root = pathlib.Path(%r)
urls = {'s3': %r, 'ssm': %r}
while True:
    phase = (root / 'phase').read_text().strip()
    for user in ('root', 'carlos'):
        for endpoint, url in urls.items():
            argv = (['runuser', '-u', 'carlos', '--'] if user == 'carlos' else []) + [
                'curl', '--noproxy', '*', '-sS', '-o', '/dev/null', '--connect-timeout', '2',
                '--max-time', '3', url]
            result = subprocess.run(argv, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            with (root / 'probe.jsonl').open('a') as f:
                f.write(json.dumps(dict(at=time.time(), phase=phase, user=user,
                                       endpoint=endpoint, ok=result.returncode == 0)) + '\\n')
    time.sleep(2)
''' % (REMOTE, 'https://' + bucket + '.s3.' + region + '.amazonaws.com/',
       'https://ssm.' + region + '.amazonaws.com/')


def group_setup(source):
    # Parse literals from the pinned template; never execute its bootstrap.
    hairpin = source.split("python3 - <<'PYHAIRPIN'\n", 1)[1].split('\nPYHAIRPIN', 1)[0]
    assignments = [n for n in ast.parse(hairpin).body if isinstance(n, ast.Assign)
                   and any(isinstance(t, ast.Name) and t.id == 'files' for t in n.targets)]
    check(len(assignments) == 1)
    files = ast.literal_eval(assignments[0].value)
    imds = source.split('# harden metadata\n', 1)[1].split('\n# install maintenance channel', 1)[0]
    check('table inet carlos_group_imds {' in imds and '${' not in imds)
    return {name: files[name] for name in HAIRPIN_FILES}, imds


def setup_commands(args, binary_url, units, group_files, imds_setup):
    lines = ['set -eu', 'umask 077', 'mkdir -p /opt/carlos /etc/systemd/system/carlos-edge.service.d '
             '/run/carlos-group-maintenance /data/.instances /data/instances /run/carlos/.instances '
             '/run/carlos/instances /run/carlos/.logs /run/carlos/logs ' + REMOTE,
             'id carlos >/dev/null 2>&1 || useradd --system --no-create-home carlos',
             'curl -fsS --max-time 120 ' + q(binary_url) + ' -o /opt/carlos/carlos',
             'printf %s ' + q(args.binary_sha256 + '  /opt/carlos/carlos\n') + ' | sha256sum -c -',
             'chmod 0755 /opt/carlos /opt/carlos/carlos']
    for name, data in units.items():
        target = ('carlos-edge.service.d/50-group.conf' if name == 'carlos-edge-group.conf' else name)
        lines.append(write_command('/etc/systemd/system/' + target, data, '0644'))
    for path, data in group_files.items():
        lines.append(write_command(path, data, '0644'))
    lines += ['CARLOS_UID=$(id -u carlos); export CARLOS_UID', imds_setup]
    lines += [write_command('/run/carlos-group-maintenance/permit.json', json.dumps({'transaction': TX})),
              write_command(REMOTE + '/phase', 'baseline'),
              write_command(REMOTE + '/probe.py', probe_source(args.region, args.bucket)),
              'systemctl daemon-reload',
              'systemd-run --unit=carlos-p3b2-rehearsal-probe --collect '
              '--property=RuntimeMaxSec=1800s /usr/bin/python3 ' + REMOTE + '/probe.py',
              'cat /proc/sys/kernel/random/boot_id']
    return lines


class Rehearsal:
    def __init__(self, args, api, sleep=time.sleep, clock=time.monotonic):
        self.a, self.api, self.sleep, self.clock = args, api, sleep, clock
        self.token = uuid.uuid4().hex
        self.iid = None
        self.boot = BOOT
        self.verdicts = {phase: 'NOT RUN' for phase in PHASES}
        self.evidence = {'repair_scope': TEXT['repair_scope'], 'hairpin_scope': TEXT['hairpin_scope']}
        self.units = {}
        self.group_files = {}
        self.imds_setup = ''
        self.installed = False

    def wait(self, predicate, seconds=240):
        deadline = self.clock() + seconds
        while self.clock() < deadline:
            if predicate():
                return
            self.sleep(5)
        raise TimeoutError(TEXT['probe'])

    def frame(self, verb, minutes=1, wait=True):
        nonce = uuid.uuid4().hex
        fields = dict(iid=self.iid, boot=self.boot, transaction=TX, minutes=minutes) if verb in {
            'arm-fault', 'arm-pause', 'fault-now'} else {}
        cmd = command(verb, nonce, **fields)
        output = self.api.remote(self.iid, [cmd], wait=wait)
        if self.a.dry_run or not wait:
            return {}
        body = result(output, nonce)
        return json.loads(body) if verb in {'status', 'uninstall'} else {}

    def remote(self, *commands, wait=True):
        return self.api.remote(self.iid, list(commands), wait=wait)

    def launch(self):
        images = self.api.call('ec2', 'describe-images', '--image-ids', self.a.ami)
        # Dry run cannot resolve the AMI; keep the dependency visible in its command.
        root_device = '<AMI RootDeviceName>' if self.a.dry_run else images['Images'][0]['RootDeviceName']
        check(root_device and (self.a.dry_run or root_device.startswith('/dev/')))
        self.evidence['root_device'] = root_device
        reply = self.api.call('ec2', 'run-instances', '--image-id', self.a.ami,
            '--instance-type', 't4g.small', '--count', '1',
            '--subnet-id', self.a.subnet, '--security-group-ids', self.a.security_group,
            '--iam-instance-profile', json.dumps({'Name': self.a.instance_profile}),
            '--metadata-options', 'HttpTokens=required,HttpPutResponseHopLimit=1',
            '--block-device-mappings', json.dumps([{'DeviceName': root_device, 'Ebs': {
                'VolumeSize': 8, 'VolumeType': 'gp3', 'Encrypted': True, 'DeleteOnTermination': True}}]),
            '--tag-specifications', json.dumps([{'ResourceType': 'instance', 'Tags': [
                {'Key': 'purpose', 'Value': 'p3b2-fault-rehearsal'}]}]),
            '--client-token', self.token, '--user-data', user_data(self.a.region))
        self.iid = IID if self.a.dry_run else reply['Instances'][0]['InstanceId']

    def prepare(self):
        if not self.a.dry_run:
            self.wait(lambda: self.api.online(self.iid), 600)
        data = build()
        sha = hashlib.sha256(data).hexdigest()
        bundle_path = self.a.evidence_dir / 'bundle.tar'
        if not self.a.dry_run:
            bundle_path.write_bytes(data)
        urls = {}
        for name, path in [('bundle.tar', bundle_path), ('carlos', self.a.binary)]:
            uri = 's3://' + self.a.bucket + '/' + self.a.key_prefix.strip('/') + '/' + self.token + '/' + name
            self.api.call('s3', 'cp', str(path), uri, raw=True)
            urls[name] = self.api.call('s3', 'presign', uri, '--expires-in', '3600', raw=True).strip()
        self.evidence['bundle_sha256'] = sha
        self.evidence['binary_sha256'] = self.a.binary_sha256
        self.evidence['commit'] = self.a.commit
        self.evidence['iid'] = self.iid
        self.frame('install')
        self.installed = True
        self.evidence['group_setup_sha256'] = {k: hashlib.sha256(v.encode()).hexdigest()
                                               for k, v in self.group_files.items()}
        self.evidence['group_setup_sha256'][GROUP_INIT + ':imds'] = hashlib.sha256(self.imds_setup.encode()).hexdigest()
        self.evidence['unit_sha256'] = {k: hashlib.sha256(v.encode()).hexdigest() for k, v in self.units.items()}
        output = self.api.remote(self.iid, setup_commands(self.a, urls['carlos'] or '<presigned-binary>',
                                                      self.units, self.group_files, self.imds_setup))
        if not self.a.dry_run:
            self.boot = output.strip().splitlines()[-1]
            self.wait(lambda: self.has_baseline(), 60)
        self.frame('status')

    def collect(self, phase):
        code = """import base64,json,pathlib,zlib,subprocess
p=pathlib.Path('/var/lib/carlos-p3b2-fault/log.jsonl')
q=pathlib.Path('/var/lib/carlos-p3b2-rehearsal/probe.jsonl')
v={'log':[json.loads(x) for x in p.read_text().splitlines()],
   'probe':[json.loads(x) for x in q.read_text().splitlines()] if q.exists() else [],
   'edge_prestart':subprocess.run(['systemctl','show','carlos-edge.service','--property=ExecStartPre'],capture_output=True,text=True).stdout,
   'imds':subprocess.run(['nft','-j','list','table','inet','carlos_group_imds'],capture_output=True,text=True).stdout,
   'journal':subprocess.run(['journalctl','--no-pager','-n','30','-u','carlos-p3b2-fault-expire.service','-u','carlos-p3b2-fault-prestart.service','-u','carlos-hairpin-reset.service','-u','carlos-edge.service'],capture_output=True,text=True).stdout}
print(base64.b64encode(zlib.compress(json.dumps(v).encode())).decode())
"""
        output = self.remote('python3 -c ' + q(code))
        if self.a.dry_run:
            return {}
        data = json.loads(zlib.decompress(base64.b64decode(output.strip(), validate=True)))
        data['status'] = self.frame('status')
        self.evidence[phase] = data
        return data

    def has_baseline(self):
        data = self.collect('baseline')
        return all(any(p['phase'] == 'baseline' and p['user'] == user and p['endpoint'] == ep and p['ok']
                       for p in data['probe']) for user in ('root', 'carlos') for ep in ('s3', 'ssm'))

    def phase(self, name):
        self.remote(write_command(REMOTE + '/phase', name))
        self.verdicts[name] = 'FAIL'

    def restart(self, wait=False):
        # A real pinned unit start may fail without host config; its pre-start must still run.
        self.remote('systemctl reset-failed carlos-edge.service; '
                    'systemctl restart carlos-edge.service || true', wait=wait)

    def stop_units(self, *units):
        for unit in units:
            output = self.remote('systemctl stop ' + q(unit) + ' || true',
                                 'systemctl show ' + q(unit) +
                                 ' --property=LoadState --property=ActiveState || true')
            if not self.a.dry_run:
                state = dict(line.split('=', 1) for line in output.splitlines() if '=' in line)
                check(state.get('LoadState') == 'not-found' or state.get('ActiveState') == 'inactive')
                self.evidence.setdefault('unit_cleanup', []).append(dict(unit=unit, **state))

    def observe_disconnect(self, seconds=85):
        # A short fault can expire before SSM notices the dropped connection.
        self.evidence['ssm-disconnected'] = False
        deadline = self.clock() + seconds
        while self.clock() < deadline:
            if not self.api.connected(self.iid):
                self.evidence['ssm-disconnected'] = True
            self.sleep(min(5, max(0, deadline - self.clock())))

    def wait_connected(self):
        # Observe recovery before issuing the SSM commands that collect evidence.
        # The logged expiry below supplies the exact five-minute verdict bound.
        self.wait(lambda: self.api.connected(self.iid), 300)
        self.evidence['ssm-reconnected-at'] = time.time()

    def assert_fault(self, data, name, expired):
        status, log = data['status'], data['log']
        index = max(i for i, x in enumerate(log) if x['event'] == 'table-added')
        log = log[index:]
        added = log[0]
        check(status['marker'] == 'consumed' or name == 'kernel')
        check(status['table_present'] is (not expired))
        check(any(x['event'] == 'counters' and x['packets'] > 0 for x in log) or status['packets'] > 0)
        if expired:
            check(any(x['event'] == 'expire' for x in log))
            recovered_at = max(datetime.fromisoformat(x['at']).timestamp()
                               for x in log if x['event'] == 'expire')
        else:
            check(added['kernel_timeout'])
            check(status['timer']['ActiveState'] == 'active')
            recovered_at = datetime.fromisoformat(added['at']).timestamp() + added['minutes'] * 60
        added_at = datetime.fromisoformat(added['at']).timestamp()
        for ep in ('s3', 'ssm'):
            points = [p for p in data['probe'] if p['phase'] == name and p['endpoint'] == ep and p['user'] == 'root']
            failed = [p['at'] for p in points if not p['ok']]
            check(any(added_at <= at <= recovered_at for at in failed))
            check(any(p['ok'] and p['at'] > max(recovered_at, max(failed)) for p in points))
        return recovered_at

    def assert_pause(self, data):
        check(data['status']['table_present'] and data['status']['packets'] > 0)
        for ep in ('s3', 'ssm'):
            points = [p for p in data['probe'] if p['phase'] == 'pause' and p['endpoint'] == ep]
            check(any(p['user'] == 'root' and p['ok'] for p in points))
            check(not any(p['user'] == 'root' and not p['ok'] for p in points))
            check(any(p['user'] == 'carlos' and not p['ok'] for p in points))

    def phases(self):
        self.phase('prestart')
        self.frame('arm-fault')
        self.restart()
        if not self.a.dry_run:
            self.observe_disconnect()
            self.wait_connected()
        data = self.collect('prestart')
        if not self.a.dry_run:
            expired_at = self.assert_fault(data, 'prestart', True)
            check(0 <= self.evidence['ssm-reconnected-at'] - expired_at <= 300)
        self.verdicts['prestart'] = 'PASS'

        self.phase('consumed')
        self.restart(wait=True)
        if not self.a.dry_run:
            self.sleep(10)
            check(not self.frame('status')['table_present'])
        self.collect('consumed')
        self.verdicts['consumed'] = 'PASS'

        self.phase('kernel')
        self.remote(write_command('/var/lib/carlos-p3b2-fault/rehearsal-timer-minutes', '5'))
        self.frame('fault-now', wait=False)
        if not self.a.dry_run:
            # Kernel expiry must restore HTTPS while the five-minute timer is still armed.
            self.sleep(85)
            self.wait(lambda: self.api.connected(self.iid) and self.api.online(self.iid), 120)
            self.sleep(15)
        data = self.collect('kernel')
        if not self.a.dry_run:
            self.assert_fault(data, 'kernel', False)
        self.frame('remove')
        self.stop_units('carlos-p3b2-fault-expire.timer', 'carlos-p3b2-fault-expire.service')
        self.remote('set -eu; rm -f /var/lib/carlos-p3b2-fault/rehearsal-timer-minutes; '
                    'test ! -e /var/lib/carlos-p3b2-fault/rehearsal-timer-minutes')
        self.verdicts['kernel'] = 'PASS'

        self.phase('pause')
        self.frame('arm-pause', minutes=3)
        self.restart(wait=True)
        if not self.a.dry_run:
            self.sleep(20)
            check(self.api.online(self.iid))
        data = self.collect('pause')
        if not self.a.dry_run:
            self.assert_pause(data)
        self.frame('remove')
        if not self.a.dry_run:
            check(not self.frame('status')['table_present'])
        self.stop_units('carlos-p3b2-fault-expire.timer', 'carlos-p3b2-fault-expire.service')
        self.verdicts['pause'] = 'PASS'

        self.phase('repair')
        self.frame('arm-fault')
        before = self.remote('sha256sum /etc/systemd/system/carlos-edge.service.d/90-p3b2-fault.conf '
                             '/var/lib/carlos-p3b2-fault/marker.json')
        self.remote('set -eu', write_command('/etc/systemd/system/carlos-edge.service',
                                  self.units['carlos-edge.service'], '0644'),
                    write_command('/etc/systemd/system/carlos-edge.service.d/50-group.conf',
                                  self.units['carlos-edge-group.conf'], '0644'), 'systemctl daemon-reload')
        after = self.remote('sha256sum /etc/systemd/system/carlos-edge.service.d/90-p3b2-fault.conf '
                            '/var/lib/carlos-p3b2-fault/marker.json')
        check(self.a.dry_run or before == after)
        data = self.collect('repair')
        if not self.a.dry_run:
            check(data['status']['drop_in'] and data['status']['marker'] == 'armed')
        self.frame('disarm')
        self.evidence['cleanup'] = self.frame('uninstall')
        check(self.a.dry_run or self.evidence['cleanup'].get('uninstalled') is True)
        self.installed = False
        self.stop_units('carlos-p3b2-fault-expire.timer', 'carlos-p3b2-fault-expire.service',
                        'carlos-p3b2-rehearsal-probe.service')
        output = self.remote('set -eu',
                            'test ! -e /usr/local/lib/carlos-p3b2-fault',
                            'test ! -e /var/lib/carlos-p3b2-fault',
                            'test ! -e /etc/systemd/system/carlos-edge.service.d/90-p3b2-fault.conf',
                            'nft -j list tables')
        if not self.a.dry_run:
            tables = json.loads(output)['nftables']
            check(not any(row.get('table', {}).get('family') == 'inet' and
                          row['table'].get('name') == 'carlos_p3b2_fault' for row in tables))
        self.verdicts['repair'] = 'PASS'

    def terminate(self):
        if self.iid is None:
            for attempt in range(3):
                try:
                    response = self.api.call('ec2', 'describe-instances', '--filters',
                        json.dumps([{'Name': 'client-token', 'Values': [self.token]}]))
                    ids = [i['InstanceId'] for r in response.get('Reservations', []) for i in r['Instances']]
                    if ids or self.a.dry_run:
                        break
                except Exception:
                    if attempt == 2:
                        print(TEXT['unknown_leak'].format(token=self.token), flush=True)
                        raise
                if attempt == 2:
                    print(TEXT['unknown_leak'].format(token=self.token), flush=True)
                    raise RuntimeError(TEXT['probe'])
                self.sleep(5)
        else:
            ids = [self.iid]
        for iid in ids:
            for attempt in range(3):
                try:
                    self.api.call('ec2', 'terminate-instances', '--instance-ids', iid)
                    self.api.call('ec2', 'wait', 'instance-terminated', '--instance-ids', iid, raw=True)
                    break
                except Exception:
                    if attempt == 2:
                        print(TEXT['leaked'].format(iid=iid), flush=True)
                        raise
                    self.sleep(5)

    def save(self):
        path = self.a.evidence_dir / 'evidence.json'
        if self.installed and not self.a.dry_run:
            try:
                self.collect('final')
            except Exception as exc:
                self.evidence['collection_error'] = str(exc)
        if not self.a.dry_run:
            self.evidence['verdicts'] = self.verdicts
            self.evidence['commands'] = self.api.history
            path.write_text(json.dumps(self.evidence, indent=2) + '\n')
        self.api.call('s3', 'cp', str(path), 's3://' + self.a.bucket + '/' +
                      self.a.key_prefix.strip('/') + '/' + self.token + '/evidence.json', raw=True)

    def run(self):
        handlers = {}
        def interrupted(signum, _frame):
            raise InterruptedError(str(signum))
        try:
            for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
                handlers[sig] = signal.signal(sig, interrupted)
            self.launch()
            self.prepare()
            self.phases()
        finally:
            for sig in handlers:
                signal.signal(sig, signal.SIG_IGN)
            try:
                try:
                    if self.iid:
                        self.save()
                finally:
                    self.terminate()
            finally:
                for sig, handler in handlers.items():
                    signal.signal(sig, handler)
                for phase, verdict in self.verdicts.items():
                    print(TEXT['result'].format(phase=phase, result='DRY RUN' if self.a.dry_run else verdict))


def parse(argv=None):
    p = argparse.ArgumentParser(description=TEXT['required'])
    for name in ('profile', 'region', 'subnet', 'security-group', 'instance-profile', 'ami',
                 'bucket', 'key-prefix', 'binary', 'binary-sha256', 'commit', 'evidence-dir'):
        p.add_argument('--' + name, required=True)
    p.add_argument('--dry-run', action='store_true')
    a = p.parse_args(argv)
    import re
    if not re.fullmatch(r'[a-z]{2}(?:-[a-z]+)+-\d', a.region) or not re.fullmatch(r'[0-9a-f]{64}', a.binary_sha256):
        p.error(TEXT['required'])
    if not re.fullmatch(r'[0-9a-f]{40}', a.commit) or not re.fullmatch(r'[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]', a.bucket):
        p.error(TEXT['required'])
    a.binary, a.evidence_dir = Path(a.binary), Path(a.evidence_dir)
    return a


def main():
    os.umask(0o077)
    a = parse()
    if hashlib.sha256(a.binary.read_bytes()).hexdigest() != a.binary_sha256:
        raise ValueError(TEXT['required'])
    runner = Rehearsal(a, AWS(a))
    for name in UNITS:
        runner.units[name] = subprocess.run(['git', 'show', a.commit + ':internal/host/units/' + name],
                                            text=True, capture_output=True, check=True).stdout
    group_source = subprocess.run(['git', 'show', a.commit + ':' + GROUP_INIT],
                                  text=True, capture_output=True, check=True).stdout
    runner.group_files, runner.imds_setup = group_setup(group_source)
    runner.evidence['group_init_sha256'] = hashlib.sha256(group_source.encode()).hexdigest()
    a.evidence_dir = a.evidence_dir / runner.token
    if not a.dry_run:
        a.evidence_dir.mkdir(mode=0o700, parents=True, exist_ok=False)
    runner.run()
    if a.dry_run:
        print(TEXT['dry'])


if __name__ == '__main__':
    main()
