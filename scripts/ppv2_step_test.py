"""Tests for scripts/ppv2-step.py, the PPv2 cutover step gate (edge PPv2 spec 6.2-6.4).

Two harnesses, neither reaching AWS or tofu:
- the script as a subprocess, with fake `aws` and `tofu` executables on PATH
  that answer from a JSON world file and log their argv;
- convergence in-process, with a fake clock and a fake cloud, so the 10 s and
  30 s schedules, slow SSM and late probe records are exercised exactly.
Run from the repo root: python3 -m unittest scripts/ppv2_step_test.py
"""
import argparse
import base64
import contextlib
import copy
import fcntl
import importlib.util
import io
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest

SCRIPT = Path(__file__).with_name('ppv2-step.py')
DATA = Path(__file__).parent / 'testdata' / 'ppv2'

NLB = 'arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/carlos-dev-ie/0123456789abcdef'
NLB_SUFFIX = 'net/carlos-dev-ie/0123456789abcdef'
OTHER_NLB = 'arn:aws:elasticloadbalancing:us-east-1:123456789012:loadbalancer/net/carlos-dev-us/fedcba9876543210'
TG = {'80': 'arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/carlos-dev-ie-80/1111111111111111',
      '443': 'arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/carlos-dev-ie-443/2222222222222222'}
ADDR = {port: f'module.ingress_ie.aws_lb_target_group.target["{port}"]' for port in TG}
TARGETS = ['i-0aaaaaaaaaaaaaaa1', 'i-0bbbbbbbbbbbbbbb2']
SOURCES = ['172.31.11.189', '172.31.29.110']
PUBLIC = ['54.77.110.223', '54.77.110.224']
INTERFACES = [{'private': SOURCES[0], 'public': PUBLIC[0]}, {'private': SOURCES[1], 'public': PUBLIC[1]}]
ALARM = 'carlos-dev-ie-proxy-trust'
CURRENT, PREV = '/opt/carlos/carlos', '/opt/carlos/carlos.prev'
NEW_BINARY = '{"version":"v0.35.0","features":["ingress-proxy-v2"]}'
APPLIED_AT = '2026-11-12T10:00:00.000000Z'
STATES = {'S0': ('true', 'false'), 'S1': ('true', 'true'), 'S2': ('false', 'true'), 'S3': ('false', 'false')}
EXPECT = {'A': 's1', 'B': 's2', 'R': 's1'}
# The tfvars file as an operator might have formatted it: the restore must
# give these exact bytes back, not a re-serialisation.
TFVARS = (b'{ "ppv2_preserve_client_ip": {"80": true, "443": true},\n'
          b'  "ppv2_proxy_protocol_v2":  {"80": false, "443": false} }\n')

FAKE = r'''
import base64, json, os, sys, time
from pathlib import Path

name = Path(sys.argv[0]).name
args = sys.argv[1:]
world_path = Path(os.environ['PPV2_FAKE_WORLD'])
world = json.loads(world_path.read_text())
seq_path = world_path.with_suffix('.seq')
seq = json.loads(seq_path.read_text()) if seq_path.exists() else {}
entry = {'cli': name, 'args': args}
MARK = '----------ERROR-------'

def save():
    seq_path.write_text(json.dumps(seq))

def nxt(key, items):
    i = seq.get(key, 0)
    seq[key] = i + 1
    save()
    return items[min(i, len(items) - 1)]

def opt(flag):
    return args[args.index(flag) + 1] if flag in args else None

def many(flag):
    out = []
    if flag in args:
        for a in args[args.index(flag) + 1:]:
            if a.startswith('--'):
                break
            out.append(a)
    return out

def log():
    with open(os.environ['PPV2_FAKE_CALLS'], 'a') as f:
        f.write(json.dumps(entry) + '\n')

def done(code=0, out=None, err=''):
    log()
    if out is not None:
        sys.stdout.write(out if isinstance(out, str) else json.dumps(out))
    sys.stderr.write(err)
    sys.exit(code)

def invocation(iid, text):
    if 'trust-status' in text:
        sample = nxt('trust:' + iid, world['trust'][iid])
        if 'rc' in sample:
            return [iid, 'Failed', sample['rc'], '\n' + MARK + '\n' + sample['stderr']]
        return [iid, 'Success', 0, json.dumps(sample) + '\n']
    if 'journalctl' in text:
        return [iid, 'Success', 0, world['journal'][iid] + '\n']
    if 'system/guard/carlos' in text:
        slots = world.get('guard', {}).get(iid)
        if slots is None:
            return [iid, 'Success', 0, 'ppv2-step: guard binary absent\n']
        out = ''
        for slot in ('/opt/carlos/carlos', '/opt/carlos/carlos.prev'):
            said, rc = slots[slot]
            out += f'ppv2-step: slot {slot} {rc} {base64.b64encode(said.encode()).decode()}\n'
        return [iid, 'Success', 0, out]
    return [iid, 'Failed', 1, MARK + 'unknown command']

if name == 'aws':
    i = 0
    rest = []
    while i < len(args):
        if args[i] in ('--profile', '--region', '--output'):
            entry[args[i][2:]] = args[i + 1]
            i += 2
            continue
        rest = args[i:]
        break
    svc, op = rest[0], rest[1]
    entry['op'] = svc + ' ' + op
    if op == 'describe-target-group-attributes':
        arn = opt('--target-group-arn')
        if arn not in world['attributes']:
            done(254, err='TargetGroupNotFound')
        attrs = world['attributes'][arn]
        done(out={'Attributes': [{'Key': k, 'Value': v} for k, v in attrs.items()]})
    if op == 'describe-target-groups':
        arn = many('--target-group-arns')[0]
        tg = world['target_groups'][arn]
        done(out={'TargetGroups': [dict(tg, TargetGroupArn=arn)]})
    if op == 'describe-target-health':
        arn = opt('--target-group-arn')
        if world.get('health_malformed'):
            done(out={'TargetHealthDescriptions': [{'Target': {}}]})
        rows = nxt('health:' + arn, world['health'][arn])
        done(out={'TargetHealthDescriptions': [
            {'Target': {'Id': iid, 'Port': 80}, 'TargetHealth': {'State': state}} for iid, state in rows]})
    if op == 'describe-network-interfaces':
        want = json.loads(opt('--filters'))[0]['Values'][0]
        rows = world['interfaces'] if want == 'ELB ' + world['nlb_suffix'] else []
        done(out={'NetworkInterfaces': [dict({'PrivateIpAddress': r['private']},
                                             **({'Association': {'PublicIp': r['public']}} if r.get('public') else {}))
                                        for r in rows]})
    if op == 'send-command':
        if world.get('ssm_fail'):
            done(255, err='An error occurred (InvalidInstanceId) when calling the SendCommand operation')
        n = seq.get('commands', 0) + 1
        seq['commands'] = n
        cid = 'cmd-%d' % n
        seq['text:' + cid] = json.loads(opt('--parameters'))['commands'][0]
        seq['inst:' + cid] = many('--instance-ids')
        save()
        entry['instances'] = many('--instance-ids')
        entry['document'] = opt('--document-name')
        done(out={'Command': {'CommandId': cid}})
    if op == 'list-command-invocations':
        cid = opt('--command-id')
        text = seq['text:' + cid]
        rows = []
        for iid in seq['inst:' + cid]:
            key = 'res:%s:%s' % (cid, iid)
            if key not in seq:
                seq[key] = invocation(iid, text)
                save()
            iid, status, rc, output = seq[key]
            rows.append({'InstanceId': iid, 'Status': status,
                         'CommandPlugins': [{'Name': 'aws:runShellScript', 'ResponseCode': rc, 'Output': output}]})
        done(out={'CommandInvocations': rows})
    if op == 'describe-alarms':
        names = many('--alarm-names')
        done(out={'MetricAlarms': [{'AlarmName': n, 'StateValue': world['alarms'][n]}
                                   for n in names if n in world['alarms']]})
    done(1, err='fake aws: unhandled ' + ' '.join(args))

if name == 'tofu':
    chdir = None
    if args and args[0].startswith('-chdir='):
        chdir = args[0][len('-chdir='):]
        args = args[1:]
    entry['chdir'] = chdir
    entry['args'] = args
    if args[:3] == ['state', 'show', '-json']:
        addr = args[3]
        if addr not in world['state']:
            done(1, err='No instance found for the given address!')
        done(out=world['state'][addr])
    if args[0] == 'plan':
        entry['tfvars'] = (Path(chdir) / 'ppv2.auto.tfvars.json').read_text()
        out = [a for a in args if a.startswith('-out=')][0][len('-out='):]
        Path(chdir, out).write_text('fake plan')
        if world.get('plan_sleep'):
            log()
            Path(world['plan_marker']).write_text('planning')
            time.sleep(world['plan_sleep'])
            sys.exit(0)
        done(world.get('plan_rc', 0))
    if args[:2] == ['show', '-json']:
        done(out=world['plan'])
    if args[0] == 'apply':
        if world.get('on_apply') and not world.get('apply_rc'):
            world['attributes'].update(world['on_apply'])
            world_path.write_text(json.dumps(world))
        done(world.get('apply_rc', 0))
    done(1, err='fake tofu: unhandled ' + ' '.join(args))
'''


def load_script():
    spec = importlib.util.spec_from_file_location('ppv2_step', SCRIPT)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


gate = load_script()


def trust(name):
    return copy.deepcopy(json.loads((DATA / 'trust-status.json').read_text())[name])


def state_output(port):
    text = (DATA / 'tofu-state-show-tg80.jsonl').read_text()
    if port == '443':
        text = text.replace('carlos-dev-ie-80/1111111111111111', 'carlos-dev-ie-443/2222222222222222')
        text = text.replace('target[\\"80\\"]', 'target[\\"443\\"]').replace('"index":"80"', '"index":"443"')
        text = text.replace('"port":80', '"port":443').replace('"name":"carlos-dev-ie-80"', '"name":"carlos-dev-ie-443"')
    return text


# What each step's plan looks like when tofu does exactly the one change.
STEP_PLAN = {
    'A80': ('80', 'proxy_protocol_v2', {'preserve_client_ip': 'true', 'proxy_protocol_v2': False},
            {'preserve_client_ip': 'true', 'proxy_protocol_v2': True}),
    'A443': ('443', 'proxy_protocol_v2', {'preserve_client_ip': 'true', 'proxy_protocol_v2': False},
             {'preserve_client_ip': 'true', 'proxy_protocol_v2': True}),
    'B80': ('80', 'preserve_client_ip', {'preserve_client_ip': 'true', 'proxy_protocol_v2': True},
            {'preserve_client_ip': 'false', 'proxy_protocol_v2': True}),
    'B443': ('443', 'preserve_client_ip', {'preserve_client_ip': 'true', 'proxy_protocol_v2': True},
             {'preserve_client_ip': 'false', 'proxy_protocol_v2': True}),
    'R80': ('80', 'preserve_client_ip', {'preserve_client_ip': 'false', 'proxy_protocol_v2': True},
            {'preserve_client_ip': 'true', 'proxy_protocol_v2': True}),
    'R443': ('443', 'preserve_client_ip', {'preserve_client_ip': 'false', 'proxy_protocol_v2': True},
             {'preserve_client_ip': 'true', 'proxy_protocol_v2': True}),
}
STEP_FROM = {'A80': 'S0', 'A443': 'S0', 'B80': 'S1', 'B443': 'S1', 'R80': 'S2', 'R443': 'S2'}
STEP_TO = {'A80': 'S1', 'A443': 'S1', 'B80': 'S2', 'B443': 'S2', 'R80': 'S1', 'R443': 'S1'}


def plan_for_step(step):
    port, attribute, before, after = STEP_PLAN[step]
    doc = json.loads((DATA / 'plan-a80.json').read_text())
    change = doc['resource_changes'][0]
    change['address'] = ADDR[port]
    change['index'] = port
    for side, values in (('before', before), ('after', after)):
        change['change'][side].update(values)
        change['change'][side].update(arn=TG[port], port=int(port), name='carlos-dev-ie-' + port)
    return doc


def tfvars_for(states):
    """The tfvars file agreeing with live states {'80': 'S0', '443': 'S1'}."""
    return (json.dumps({
        'ppv2_preserve_client_ip': {p: STATES[s][0] == 'true' for p, s in states.items()},
        'ppv2_proxy_protocol_v2': {p: STATES[s][1] == 'true' for p, s in states.items()},
    }) + '\n').encode()


def attributes(state):
    preserve, ppv2 = STATES[state]
    return {'deregistration_delay.timeout_seconds': '30', 'preserve_client_ip.enabled': preserve,
            'proxy_protocol_v2.enabled': ppv2, 'stickiness.enabled': 'false'}


def probe_doc(nlb_ip, port, expect, started, finished, passed=True):
    attempts = [{'at': gate.iso(started + 2 * i), 'verdict': 'match'} for i in range(30)]
    return {'nlb_ip': nlb_ip, 'port': int(port), 'expect': expect, 'started_at': gate.iso(started),
            'finished_at': gate.iso(finished), 'passed': passed, 'reason': None if passed else 'marker answered 200',
            'attempts': attempts}


def write_prereq(records, nlb=NLB, passed=True):
    (records / 'prereq.json').write_text(json.dumps({
        'nlb_arn': nlb, 'passed': passed, 'sources': SOURCES, 'public_addresses': PUBLIC, 'targets': TARGETS,
        'checked_at': '2026-11-12T09:00:00.000000Z', 'automated_checks_only': True}))


class Harness(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(dir=os.environ.get('TMPDIR'))
        self.addCleanup(self.tmp.cleanup)
        base = Path(self.tmp.name)
        self.bin = base / 'bin'
        self.bin.mkdir()
        for name in ('aws', 'tofu'):
            shim = self.bin / name
            shim.write_text('#!' + sys.executable + '\n' + FAKE)
            shim.chmod(0o755)
        self.root = base / 'root'
        self.root.mkdir()
        self.tfvars = self.root / 'ppv2.auto.tfvars.json'
        self.records = base / 'records'
        self.records.mkdir()
        self.probes = base / 'probes'
        self.probes.mkdir()
        self.world_path = base / 'world.json'
        self.calls_path = base / 'calls.jsonl'
        self.world = {
            'attributes': {},
            'target_groups': {TG[p]: {'Port': int(p), 'Protocol': 'TCP', 'LoadBalancerArns': [NLB]} for p in TG},
            'health': {TG[p]: [[[t, 'healthy'] for t in TARGETS]] for p in TG},
            'trust': {t: [trust('baseline')] for t in TARGETS},
            'journal': {t: 'edge: proxy protocol: armed on :80 and :443, trusting 172.31.11.189,172.31.29.110, barrier down'
                        for t in TARGETS},
            'alarms': {ALARM: 'OK'},
            'interfaces': copy.deepcopy(INTERFACES),
            'nlb_suffix': NLB_SUFFIX,
            'state': {ADDR[p]: state_output(p) for p in TG},
            'plan': None,
        }
        self.live({'80': 'S0', '443': 'S0'})

    def live(self, states, tfvars=True):
        for port, state in states.items():
            self.world['attributes'][TG[port]] = attributes(state)
        if tfvars:
            current = {p: gate.state_of(self.world['attributes'][TG[p]]['preserve_client_ip.enabled'] == 'true',
                                        self.world['attributes'][TG[p]]['proxy_protocol_v2.enabled'] == 'true')
                       for p in TG}
            self.tfvars.write_bytes(tfvars_for(current))

    def env(self):
        self.world_path.write_text(json.dumps(self.world))
        return dict(os.environ, PATH=str(self.bin) + os.pathsep + os.environ['PATH'],
                    PPV2_FAKE_WORLD=str(self.world_path), PPV2_FAKE_CALLS=str(self.calls_path))

    def run_step(self, *args, expect=None):
        result = subprocess.run([sys.executable, str(SCRIPT), *args], env=self.env(), text=True,
                                capture_output=True, timeout=120, stdin=subprocess.DEVNULL)
        if expect is not None:
            self.assertEqual(expect, result.returncode, result.stdout + result.stderr)
        self.assertNotIn('Traceback', result.stderr)
        return result

    def calls(self):
        if not self.calls_path.exists():
            return []
        return [json.loads(line) for line in self.calls_path.read_text().splitlines()]

    def ops(self):
        return [c.get('op') or ' '.join(c['args'][:2]) for c in self.calls()]

    def apply_args(self, step, port=None, targets=None, nlb=NLB, probes=None, timeout='60', command='apply',
                   incident_cleared=False):
        port = port or STEP_PLAN.get(step, ('80',))[0]
        args = [command, '--root', str(self.root), '--profile', 'kass', '--region', 'eu-west-1',
                '--nlb-arn', nlb, '--tg-arn-80', TG['80'], '--tg-arn-443', TG['443'], '--tg-address', ADDR[port],
                '--port', port, '--step', step, '--targets', ','.join(targets or TARGETS),
                '--record-dir', str(self.records), '--timeout', timeout]
        if incident_cleared:
            args.append('--incident-cleared')
        if probes is None:
            probes = command == 'reverify' or not step.startswith('R')
        if probes:
            args += ['--probe-records', ','.join(str(self.probes / n) for n in ('a.json', 'b.json'))]
        return args

    def apply(self, step, expect=None, **kw):
        return self.run_step(*self.apply_args(step, **kw), expect=expect)

    def apply_converging(self, step, expect=0, command='apply', **kw):
        """apply (or reverify), with both probes started once its anchor record
        is written, as an operator would."""
        port = STEP_PLAN[step][0]
        anchor = self.records / f"{step}-{'verified' if command == 'reverify' else 'applied'}.json"
        was = anchor.stat().st_mtime_ns if anchor.exists() else None
        stop = threading.Event()

        def writer():
            while not anchor.exists() or anchor.stat().st_mtime_ns == was:
                if stop.wait(0.02):
                    return
            start = time.time() + 1.0
            for name, ip in zip(('a.json', 'b.json'), PUBLIC):
                (self.probes / name).write_text(json.dumps(probe_doc(ip, port, EXPECT[step[0]], start, start + 0.2)))
        thread = threading.Thread(target=writer)
        thread.start()
        try:
            return self.apply(step, expect=expect, probes=True, command=command, **kw)
        finally:
            stop.set()
            thread.join()

    def reload_world(self):
        """The fake tofu apply moves target groups in the world file; take that up."""
        self.world = json.loads(self.world_path.read_text())

    def restart_sequences(self):
        """The fake's health and trust answers start again from the first of each list."""
        seq = self.world_path.with_suffix('.seq')
        if seq.exists():
            seq.unlink()

    def record(self, name, **values):
        (self.records / (name + '.json')).write_text(json.dumps(values))

    def prereq(self, nlb=NLB, passed=True):
        write_prereq(self.records, nlb, passed)

    def converged(self, step, nlb=NLB, passed=True, applied_at=APPLIED_AT):
        port = STEP_PLAN[step][0]
        self.record(step + '-applied', nlb_arn=nlb, port=port, step=step, applied_at=applied_at,
                    tg_arn=TG[port], baseline={}, targets=TARGETS)
        self.record(step, nlb_arn=nlb, port=port, step=step, applied_at=applied_at, passed=passed)

    def assert_refused(self, result, text):
        self.assertEqual(1, result.returncode, result.stdout + result.stderr)
        self.assertIn(text, result.stderr)

    def tofu_ops(self):
        return [c['args'][0] for c in self.calls() if c['cli'] == 'tofu']

    def assert_not_changed(self, original):
        self.assertEqual(original, self.tfvars.read_bytes())
        self.assertNotIn('apply', self.tofu_ops())

    def ready_for(self, step):
        """World and records in which `step` is allowed and converges."""
        port = STEP_PLAN[step][0]
        other = '443' if port == '80' else '80'
        before = {'A80': 'S0', 'A443': 'S1', 'B80': 'S1', 'B443': 'S2', 'R443': 'S2', 'R80': 'S1'}[step]
        self.live({port: STEP_FROM[step], other: before})
        self.world['plan'] = plan_for_step(step)
        self.world['on_apply'] = {TG[port]: attributes(STEP_TO[step])}
        if step.startswith('B'):
            self.world['trust'] = {t: [trust('before_b'), trust('b_both_nodes')] for t in TARGETS}
        else:
            self.world['trust'] = {t: [trust('baseline'), trust('after_a')] for t in TARGETS}
        self.prereq()
        for pred in {'A443': ['A80'], 'B80': ['A80', 'A443'], 'B443': ['A80', 'A443', 'B80']}.get(step, []):
            self.converged(pred)


class StepGateTests(Harness):
    def test_allowed_moves(self):
        self.assertEqual({('S0', 'S1'), ('S1', 'S2'), ('S2', 'S1')}, set(gate.ALLOWED))
        for step in ('A80', 'A443', 'B80', 'B443', 'R443', 'R80'):
            with self.subTest(step=step):
                self.setUp()
                self.ready_for(step)
                original = self.tfvars.read_bytes()
                if step.startswith('R'):
                    result = self.apply(step, expect=0)
                else:
                    result = self.apply_converging(step)
                port, attribute = STEP_PLAN[step][:2]
                # Exactly one key moved in the file, the plan saw it, and the saved plan was applied.
                before, after = json.loads(original), json.loads(self.tfvars.read_text())
                key = 'ppv2_' + attribute
                self.assertEqual(not before[key][port], after[key][port])
                before[key][port] = after[key][port]
                self.assertEqual(before, after)
                plans = [c for c in self.calls() if c['cli'] == 'tofu' and c['args'][0] == 'plan']
                self.assertEqual(1, len(plans))
                self.assertIn('-target=' + ADDR[port], plans[0]['args'])
                self.assertEqual(json.loads(plans[0]['tfvars']), after)
                applies = [c for c in self.calls() if c['cli'] == 'tofu' and c['args'][0] == 'apply']
                self.assertEqual(1, len(applies))
                planfile = [a for a in plans[0]['args'] if a.startswith('-out=')][0][len('-out='):]
                self.assertEqual(planfile, applies[0]['args'][-1])
                self.assertFalse((self.root / planfile).exists())
                record = json.loads((self.records / (step + '-applied.json')).read_text())
                self.assertEqual((NLB, port, step, TG[port], TARGETS),
                                 (record['nlb_arn'], record['port'], record['step'], record['tg_arn'], record['targets']))
                self.assertEqual(sorted(TARGETS), sorted(record['baseline']))
                intent = json.loads((self.records / (step + '-intent.json')).read_text())
                self.assertEqual(intent['started_at'], record['intent_started_at'])
                self.assertIn('applied', result.stdout)
                if not step.startswith('R'):
                    # apply went straight on into convergence (spec 6.3) and wrote the evidence.
                    converged = json.loads((self.records / (step + '.json')).read_text())
                    self.assertTrue(converged['passed'], converged['reasons'])
                    self.assertEqual(record['applied_at'], converged['applied_at'])
                    self.assertEqual(sorted(PUBLIC), sorted(p['nlb_ip'] for p in converged['probes']))
                for call in self.calls():
                    if call['cli'] == 'aws':
                        self.assertEqual(('kass', 'eu-west-1'), (call['profile'], call['region']))
                sent = [c for c in self.calls() if c.get('op') == 'ssm send-command']
                self.assertTrue(sent)
                self.assertEqual('AWS-RunShellScript', sent[0]['document'])
                self.assertEqual(sorted(TARGETS), sorted(sent[0]['instances']))

    def test_refused_moves(self):
        for current, target in [('S0', 'S2'), ('S2', 'S0'), ('S1', 'S0'), ('S3', 'S0'), ('S3', 'S1'),
                                ('S3', 'S2'), ('S0', 'S3'), ('S1', 'S3'), ('S2', 'S3'), ('S0', 'S0')]:
            with self.subTest(move=(current, target)):
                self.assertIsNotNone(gate.move_refusal(current, target))
        for current, target in gate.ALLOWED:
            self.assertIsNone(gate.move_refusal(current, target))
        cases = [
            ('B80', 'S0', 'S0 to S3'),     # preservation off with PPv2 off: S3
            ('R80', 'S1', 'no change'),    # nothing to do; never a way to S0
            ('A80', 'S2', 'no change'),
            ('A80', 'S3', 'from S3'),
            ('B80', 'S3', 'from S3'),
            ('R80', 'S3', 'from S3'),
            ('B80', 'S2', 'S2 to S2'),
        ]
        for step, state, text in cases:
            with self.subTest(step=step, state=state):
                self.setUp()
                self.ready_for(step)
                self.live({'80': state, '443': 'S0'})
                original = self.tfvars.read_bytes()
                self.assert_refused(self.apply(step), text)
                self.assert_not_changed(original)
                self.assertNotIn('plan', self.tofu_ops())
        self.setUp()
        self.ready_for('A80')
        args = self.apply_args('A80', port='443')
        self.assert_refused(self.run_step(*args), 'step A80 is for port 80')
        # No step turns PPv2 off: the choices stop at argparse.
        self.assertEqual(2, subprocess.run([sys.executable, str(SCRIPT), *self.apply_args('X80', port='80')],
                                           capture_output=True).returncode)
        for step, (port, attribute, before, after) in STEP_PLAN.items():
            self.assertTrue(after['proxy_protocol_v2'])
            self.assertEqual(attribute, gate.STEPS[step].attribute)

    def test_predecessor_map(self):
        self.assertEqual({'A80': 'prereq', 'A443': 'A80', 'B80': 'A443', 'B443': 'B80', 'R443': None, 'R80': None},
                         gate.PREDECESSOR)
        # (step, faulted record): the immediate predecessor, and further back down
        # the chain: B80 needs its own port's A80, B443 its own port's A443.
        for step, pred in [('A80', 'prereq'), ('A443', 'A80'), ('B80', 'A443'), ('B443', 'B80'),
                           ('B80', 'A80'), ('B443', 'A443'), ('B443', 'prereq')]:
            for fault in ('missing', 'not passed', 'other NLB', 'stale'):
                if pred == 'prereq' and fault == 'stale':
                    continue
                with self.subTest(step=step, record=pred, fault=fault):
                    self.setUp()
                    self.ready_for(step)
                    original = self.tfvars.read_bytes()
                    path = self.records / (pred + '.json')
                    if fault == 'missing':
                        path.unlink()
                        text = pred + '.json is missing'
                    elif fault == 'not passed':
                        doc = json.loads(path.read_text())
                        doc['passed'] = False
                        path.write_text(json.dumps(doc))
                        text = pred + '.json did not pass'
                    elif fault == 'other NLB':
                        doc = json.loads(path.read_text())
                        doc['nlb_arn'] = OTHER_NLB
                        path.write_text(json.dumps(doc))
                        text = 'another load balancer'
                    else:
                        # A later apply of that step whose convergence is not in.
                        applied = self.records / (pred + '-applied.json')
                        doc = json.loads(applied.read_text())
                        doc['applied_at'] = '2026-11-12T11:00:00.000000Z'
                        applied.write_text(json.dumps(doc))
                        text = pred + '.json is not for its latest apply'
                    self.assert_refused(self.apply(step), text)
                    self.assert_not_changed(original)
                    self.assertNotIn('ssm send-command', self.ops())
        # Reverse steps need no record at all.
        for step in ('R443', 'R80'):
            with self.subTest(step=step):
                self.setUp()
                self.ready_for(step)
                (self.records / 'prereq.json').unlink()
                self.apply(step, expect=0)
        # A reverse step supersedes the forward record for its port, so the
        # next forward step needs fresh evidence.
        self.setUp()
        self.ready_for('R80')
        self.converged('B80')
        self.apply('R80', expect=0)
        self.assertFalse((self.records / 'B80.json').exists())
        self.assertTrue(list(self.records.glob('B80.superseded-*.json')))
        self.live({'80': 'S1', '443': 'S1'})
        self.world['plan'] = plan_for_step('B443')
        self.assert_refused(self.apply('B443'), 'B80.json')

    def test_address_must_match_state(self):
        for fault in ('arn', 'port', 'missing'):
            with self.subTest(fault=fault):
                self.setUp()
                self.ready_for('A80')
                original = self.tfvars.read_bytes()
                if fault == 'arn':
                    self.world['state'][ADDR['80']] = state_output('80').replace(
                        '"arn":"arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/carlos-dev-ie-80/1111111111111111"',
                        '"arn":"' + TG['443'] + '"')
                    text = 'has arn'
                elif fault == 'port':
                    self.world['state'][ADDR['80']] = state_output('80').replace('"port":80', '"port":443')
                    text = 'has port 443'
                else:
                    del self.world['state'][ADDR['80']]
                    text = 'tofu state show'
                self.assert_refused(self.apply('A80'), text)
                self.assert_not_changed(original)
                # Checked before anything else: no AWS call at all.
                self.assertEqual([], [c for c in self.calls() if c['cli'] == 'aws'])
        self.setUp()
        self.ready_for('A80')
        self.world['target_groups'][TG['80']]['LoadBalancerArns'] = [OTHER_NLB]
        self.assert_refused(self.apply('A80'), 'not attached to')

    def test_plan_must_change_one_attribute(self):
        good = plan_for_step('A80')
        self.assertIsNone(gate.plan_refusal(good, ADDR['80'], 'proxy_protocol_v2', False, True))
        two_attributes = copy.deepcopy(good)
        two_attributes['resource_changes'][0]['change']['after']['deregistration_delay'] = '0'
        two_resources = copy.deepcopy(good)
        extra = copy.deepcopy(good['resource_changes'][0])
        extra['address'] = ADDR['443']
        two_resources['resource_changes'].append(extra)
        other_address = copy.deepcopy(good)
        other_address['resource_changes'][0]['address'] = ADDR['443']
        replace = copy.deepcopy(good)
        replace['resource_changes'][0]['change']['actions'] = ['delete', 'create']
        unknown = copy.deepcopy(good)
        unknown['resource_changes'][0]['change']['after_unknown']['arn'] = True
        wrong_way = plan_for_step('A80')
        wrong_way['resource_changes'][0]['change']['before']['proxy_protocol_v2'] = True
        wrong_way['resource_changes'][0]['change']['after']['proxy_protocol_v2'] = False
        other_attribute = plan_for_step('B80')
        other_attribute['resource_changes'][0]['address'] = ADDR['80']
        nothing = copy.deepcopy(good)
        nothing['resource_changes'] = [good['resource_changes'][1]]
        errored = copy.deepcopy(good)
        errored['errored'] = True
        other_type = copy.deepcopy(good)
        other_type['resource_changes'][0]['type'] = 'aws_lb_listener'
        cases = {'two attributes': (two_attributes, 'deregistration_delay'),
                 'two resources': (two_resources, '2 resource changes'),
                 'another address': (other_address, ADDR['443']),
                 'replace': (replace, 'delete'),
                 'unknown': (unknown, 'arn'),
                 'PPv2 off': (wrong_way, 'proxy_protocol_v2'),
                 'another attribute': (other_attribute, 'preserve_client_ip'),
                 'no change': (nothing, '0 resource changes'),
                 'errored': (errored, 'errored'),
                 'another type': (other_type, 'aws_lb_listener')}
        for name, (plan, text) in cases.items():
            with self.subTest(case=name):
                self.assertIsNotNone(gate.plan_refusal(plan, ADDR['80'], 'proxy_protocol_v2', False, True))
                self.setUp()
                self.ready_for('A80')
                self.tfvars.write_bytes(TFVARS)
                self.world['plan'] = plan
                result = self.apply('A80')
                self.assert_refused(result, text)
                # The plan ran on the edited file, then the file came back byte for byte.
                self.assertIn('plan', self.tofu_ops())
                self.assert_not_changed(TFVARS)
                self.assertEqual([], list(self.root.glob('*.tfplan')))
                self.assertFalse((self.records / 'A80-intent.json').exists())
        # A preservation step whose plan has PPv2 off on both sides: refused
        # (defence in depth; the tfvars agreement would also catch it).
        ppv2_off = plan_for_step('B80')
        for side in ('before', 'after'):
            ppv2_off['resource_changes'][0]['change'][side]['proxy_protocol_v2'] = False
        self.assertIn('needs it on', gate.plan_refusal(ppv2_off, ADDR['80'], 'preserve_client_ip', True, False))
        # A plan that fails also restores the file.
        self.setUp()
        self.ready_for('A80')
        self.tfvars.write_bytes(TFVARS)
        self.world['plan_rc'] = 1
        self.assert_refused(self.apply('A80'), 'tofu plan')
        self.assert_not_changed(TFVARS)
        # A file that disagrees with the live target group is refused before the edit.
        self.setUp()
        self.ready_for('A80')
        drift = TFVARS.replace(b'"80": false', b'"80": true')
        self.tfvars.write_bytes(drift)
        self.assert_refused(self.apply('A80'), 'disagrees with the live')
        self.assert_not_changed(drift)

    def test_barrier_up_refuses(self):
        # B steps refuse while any barrier is up (spec 4.7).
        for step in ('B80', 'B443'):
            with self.subTest(step=step):
                self.setUp()
                self.ready_for(step)
                self.world['trust'][TARGETS[1]] = [trust('barrier_up')]
                original = self.tfvars.read_bytes()
                self.assert_refused(self.apply(step), 'barrier is up on ' + TARGETS[1])
                self.assert_not_changed(original)
        # A steps are allowed behind a barrier: in S0 and S1 no client is
        # trusted, and this is the way forward after an S3 incident.
        for step in ('A80', 'A443'):
            with self.subTest(step=step):
                self.setUp()
                self.ready_for(step)
                self.world['trust'][TARGETS[1]] = [trust('barrier_up')]
                self.apply_converging(step)
                self.assertTrue(json.loads((self.records / (step + '.json')).read_text())['passed'])
        # Rollback is the safe direction; a raised barrier does not hold it.
        self.setUp()
        self.ready_for('R80')
        self.world['trust'][TARGETS[1]] = [trust('barrier_up')]
        self.apply('R80', expect=0)

    def test_unarmed_target_refuses(self):
        for step in ('A80', 'B80'):
            with self.subTest(step=step):
                self.setUp()
                self.ready_for(step)
                self.world['trust'][TARGETS[0]] = [trust('not_armed')]
                original = self.tfvars.read_bytes()
                self.assert_refused(self.apply(step), TARGETS[0] + ' is not armed')
                self.assert_not_changed(original)
        # A target missing from --targets is refused too: the gate must see every target.
        self.setUp()
        self.ready_for('A80')
        self.assert_refused(self.apply('A80', targets=TARGETS[:1]), TARGETS[1])
        # Unhealthy at a forward apply: refused.
        self.setUp()
        self.ready_for('A80')
        self.world['health'][TG['80']] = [[[TARGETS[0], 'healthy'], [TARGETS[1], 'unhealthy']]]
        self.assert_refused(self.apply('A80'), TARGETS[1] + ' is unhealthy')
        # An answer that is not a trust-status line is refused, never read as armed.
        self.setUp()
        self.ready_for('A80')
        partial = trust('baseline')
        del partial['counters']['marker_trusted']
        self.world['trust'][TARGETS[0]] = [partial]
        self.assert_refused(self.apply('A80'), 'trust-status')
        # Instance ids are checked before they reach an aws argument list.
        self.setUp()
        self.ready_for('A80')
        self.assert_refused(self.apply('A80', targets=[TARGETS[0], 'i-x;reboot']), 'is not an instance id')
        self.assertEqual([], self.calls())

    def test_reverse_steps_never_refuse_on_trust(self):
        # Unarmed, barrier up (above) or no answer at all: R steps record it and go on.
        for fault in ('not armed', 'ssm error'):
            with self.subTest(fault=fault):
                self.setUp()
                self.ready_for('R80')
                if fault == 'not armed':
                    self.world['trust'][TARGETS[0]] = [trust('not_armed')]
                else:
                    self.world['ssm_fail'] = True
                self.apply('R80', expect=0)
                baseline = json.loads((self.records / 'R80-applied.json').read_text())['baseline']
                # Recorded, not refused: a not-armed answer (exit 2) or the SSM error.
                self.assertIn('not armed' if fault == 'not armed' else 'not collected', json.dumps(baseline[TARGETS[0]]))
                self.assertIn('apply', self.tofu_ops())
        # The same SSM error refuses every forward step.
        for step in ('A80', 'B80'):
            with self.subTest(step=step):
                self.setUp()
                self.ready_for(step)
                self.world['ssm_fail'] = True
                original = self.tfvars.read_bytes()
                self.assert_refused(self.apply(step), 'send-command failed')
                self.assert_not_changed(original)

    def test_apply_failure_contract(self):
        # Once tofu apply has started: the edit and the intent stay, and the
        # message says what to read and what to do.
        self.ready_for('A80')
        self.tfvars.write_bytes(TFVARS)
        self.world['apply_rc'] = 1
        result = self.apply('A80')
        self.assert_refused(result, 'failed after it started')
        self.assertIn('A80-intent.json', result.stderr)
        self.assertEqual(1, len(result.stderr.strip().splitlines()))
        self.assertTrue(json.loads(self.tfvars.read_text())['ppv2_proxy_protocol_v2']['80'])
        intent = json.loads((self.records / 'A80-intent.json').read_text())
        self.assertEqual(('A80', NLB, '80', 'proxy_protocol_v2', False, True),
                         (intent['step'], intent['nlb_arn'], intent['port'], intent['attribute'],
                          intent['before'], intent['after']))
        self.assertEqual(TFVARS.decode(), intent['tfvars_before'])
        self.assertIn('started_at', intent)
        self.assertFalse((self.records / 'A80-applied.json').exists())
        # Live unchanged: the next run refuses on the disagreeing file and names the intent.
        self.world['apply_rc'] = 0
        result = self.apply('A80')
        self.assert_refused(result, 'disagrees with the live')
        self.assertIn('A80-intent.json', result.stderr)
        # Live changed (the apply got through before it failed): no change, and the intent named.
        self.live({'80': 'S1'}, tfvars=False)
        result = self.apply('A80')
        self.assert_refused(result, 'no change')
        self.assertIn('A80-intent.json', result.stderr)

        # A signal before tofu apply: the file comes back byte for byte.
        self.setUp()
        self.ready_for('A80')
        self.tfvars.write_bytes(TFVARS)
        marker = Path(self.tmp.name) / 'planning'
        self.world.update(plan_sleep=30, plan_marker=str(marker))
        proc = subprocess.Popen([sys.executable, str(SCRIPT), *self.apply_args('A80')], env=self.env(),
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, stdin=subprocess.DEVNULL)
        deadline = time.time() + 30
        while not marker.exists() and time.time() < deadline:
            time.sleep(0.05)
        self.assertTrue(marker.exists())
        self.assertNotEqual(TFVARS, self.tfvars.read_bytes())  # mid-plan, the edit is in place
        proc.send_signal(signal.SIGTERM)
        out, err = proc.communicate(timeout=60)
        self.assertEqual(130, proc.returncode, err)
        self.assertIn('restored', err)
        self.assertNotIn('Traceback', err)
        self.assertEqual(TFVARS, self.tfvars.read_bytes())
        self.assertFalse((self.records / 'A80-intent.json').exists())
        self.assertEqual([], list(self.root.glob('*.tfplan')))

        # The edit itself cannot be written: refused, file untouched, one line.
        self.setUp()
        self.ready_for('A80')
        self.tfvars.write_bytes(TFVARS)
        (self.root / '.ppv2-step.lock').touch()
        self.root.chmod(0o555)
        self.addCleanup(self.root.chmod, 0o755)
        result = self.apply('A80')
        self.assertEqual(1, result.returncode)
        self.assertIn('PermissionError', result.stderr)
        self.assertEqual(1, len(result.stderr.strip().splitlines()))
        self.assertEqual(TFVARS, self.tfvars.read_bytes())
        self.assertNotIn('plan', self.tofu_ops())
        self.root.chmod(0o755)

        # Anything unexpected: one line and a non-zero exit, never a traceback.
        self.setUp()
        self.ready_for('A80')
        self.world['health_malformed'] = True
        result = self.apply('A80')
        self.assertEqual(1, result.returncode)
        self.assertIn('error: KeyError', result.stderr)
        self.assertEqual(1, len(result.stderr.strip().splitlines()))

    def test_overlapping_runs_lock(self):
        # A run in progress holds the root: a second refuses before reading
        # anything, and cannot put back the bytes the first one replaced.
        self.ready_for('A80')
        marker = Path(self.tmp.name) / 'planning'
        self.world.update(plan_sleep=3, plan_marker=str(marker))
        first = subprocess.Popen([sys.executable, str(SCRIPT), *self.apply_args('A80', timeout='0')], env=self.env(),
                                 stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, stdin=subprocess.DEVNULL)
        deadline = time.time() + 30
        while not marker.exists() and time.time() < deadline:
            time.sleep(0.05)
        self.assertTrue(marker.exists())
        tofu_before = len([c for c in self.calls() if c['cli'] == 'tofu'])
        second = subprocess.run([sys.executable, str(SCRIPT), *self.apply_args('A80')], env=dict(
            os.environ, PATH=str(self.bin) + os.pathsep + os.environ['PATH'], PPV2_FAKE_WORLD=str(self.world_path),
            PPV2_FAKE_CALLS=str(self.calls_path)), text=True, capture_output=True, timeout=60)
        self.assert_refused(second, 'another ppv2-step run holds')
        self.assertEqual(tofu_before, len([c for c in self.calls() if c['cli'] == 'tofu']))
        first.communicate(timeout=60)
        self.assertTrue((self.records / 'A80-applied.json').exists())
        self.assertTrue(json.loads(self.tfvars.read_text())['ppv2_proxy_protocol_v2']['80'])
        # The record directory is held too: converge refuses while a run holds it.
        with open(self.records / '.ppv2-step.lock', 'a') as held:
            fcntl.flock(held, fcntl.LOCK_EX | fcntl.LOCK_NB)
            result = self.run_step('converge', '--step', 'A80', '--record-dir', str(self.records),
                                   '--probe-records', 'a.json,b.json', '--targets', ','.join(TARGETS),
                                   '--profile', 'kass', '--region', 'eu-west-1', '--tg-arn-80', TG['80'],
                                   '--tg-arn-443', TG['443'])
            self.assert_refused(result, 'another ppv2-step run holds')
        # Every run plans into its own file.
        names = set()
        for _ in range(2):
            self.setUp()
            self.ready_for('A80')
            self.world['plan_rc'] = 1
            self.apply('A80')
            plan = [c for c in self.calls() if c['cli'] == 'tofu' and c['args'][0] == 'plan'][0]
            names.add([a for a in plan['args'] if a.startswith('-out=')][0])
        self.assertEqual(2, len(names))
        self.assertTrue(all(n.startswith('-out=.ppv2-A80-') for n in names))

    def test_standalone_converge_resumes(self):
        # A rollback without probes, then its convergence resumed by hand.
        self.ready_for('R80')
        self.apply('R80', expect=0)
        self.world = json.loads(self.world_path.read_text())  # the fake apply moved the target group to S1
        self.assertFalse((self.records / 'R80.json').exists())
        start = time.time() + 1.5
        for name, ip in zip(('a.json', 'b.json'), PUBLIC):
            (self.probes / name).write_text(json.dumps(probe_doc(ip, 80, 's1', start, start + 0.2)))
        args = ['converge', '--step', 'R80', '--record-dir', str(self.records),
                '--probe-records', ','.join(str(self.probes / n) for n in ('a.json', 'b.json')),
                '--profile', 'kass', '--region', 'eu-west-1', '--tg-arn-80', TG['80'], '--tg-arn-443', TG['443']]
        # The targets must be the apply's: a shortened list is refused.
        self.assert_refused(self.run_step(*args, '--targets', TARGETS[0]), "must be the apply's targets")
        self.run_step(*args, '--targets', ','.join(TARGETS), expect=0)
        self.assertTrue(json.loads((self.records / 'R80.json').read_text())['passed'])
        # Nothing to resume once it passed.
        self.assert_refused(self.run_step(*args, '--targets', ','.join(TARGETS)), 'already passed')


class ReverifyTests(Harness):
    def reverify(self, step, expect=None, **kw):
        return self.run_step(*self.apply_args(step, command='reverify', **kw), expect=expect)

    def record_of(self, name):
        return json.loads((self.records / (name + '.json')).read_text())

    def test_reverify_unblocks_after_failed_convergence(self):
        # A80 applies, then one health poll during its convergence is unhealthy: A80.json fails.
        self.ready_for('A80')
        self.world['health'][TG['80']] = [[[t, 'healthy'] for t in TARGETS],
                                          [[TARGETS[0], 'healthy'], [TARGETS[1], 'unhealthy']],
                                          [[t, 'healthy'] for t in TARGETS]]
        self.apply_converging('A80', expect=1)
        failed = self.record_of('A80')
        self.assertFalse(failed['passed'])
        self.reload_world()
        # A80 cannot be undone, and A443 is blocked on it.
        self.world['plan'] = plan_for_step('A443')
        self.world['on_apply'] = {TG['443']: attributes('S1')}
        self.assert_refused(self.apply('A443'), 'A80.json did not pass')
        # A fresh window for A80, behind a barrier (allowed for an A step): passes.
        self.world['trust'][TARGETS[1]] = [trust('barrier_up')]
        self.apply_converging('A80', command='reverify')
        record = self.record_of('A80')
        verified = self.record_of('A80-verified')
        self.assertTrue(record['passed'], record['reasons'])
        self.assertEqual(verified['verified_at'], record['verified_at'])
        self.assertEqual(failed['applied_at'], record['applied_at'])
        self.assertGreater(record['verified_at'], record['applied_at'])
        # The earlier failure is kept.
        self.assertEqual(1, len(record['history']))
        self.assertFalse(record['history'][0]['passed'])
        self.assertTrue(any(TARGETS[1] + ' is unhealthy' in r for r in record['history'][0]['reasons']))
        # Nothing about the target group changed: no tofu plan or apply in the reverify.
        self.assertEqual(1, self.tofu_ops().count('apply'))
        # A443 now binds to A80's reverify and goes through.
        self.apply_converging('A443')
        self.assertTrue(self.record_of('A443')['passed'])

    def test_reverify_probes_before_verified_at_fail(self):
        self.ready_for('A80')
        self.apply_converging('A80')
        self.reload_world()
        # Probe records from before the reverify started: they are not its evidence.
        start = time.time()
        for name, ip in zip(('a.json', 'b.json'), PUBLIC):
            (self.probes / name).write_text(json.dumps(probe_doc(ip, 80, 's1', start, start + 2.5)))
        result = self.reverify('A80')
        self.assertEqual(1, result.returncode, result.stderr)
        record = self.record_of('A80')
        self.assertFalse(record['passed'])
        self.assertTrue(any('started before the reverify' in r for r in record['reasons']), record['reasons'])
        # The passed apply window is history; the step is now held on its latest evidence.
        self.assertTrue(record['history'][0]['passed'])
        self.world['plan'] = plan_for_step('A443')
        self.assert_refused(self.apply('A443'), 'A80.json did not pass')

    def test_reverify_refuses_off_target_state(self):
        # The target group is not in the step's target state: nothing was made to reverify.
        self.ready_for('A80')
        self.converged('A80', passed=False)
        result = self.reverify('A80')
        self.assert_refused(result, 'the target group is in S0, not S1')
        self.assertNotIn('ssm send-command', self.ops())
        # In the target state, but no apply or intent record for it.
        self.setUp()
        self.ready_for('A80')
        self.live({'80': 'S1'})
        self.assert_refused(self.reverify('A80'), 'nothing to reverify')
        # A B step's reverify needs every barrier down, as its apply does.
        self.setUp()
        self.ready_for('B80')
        self.live({'80': 'S2'})
        self.converged('B80', passed=False)
        self.world['trust'][TARGETS[1]] = [trust('barrier_up')]
        self.assert_refused(self.reverify('B80'), 'no B step while it is up')
        # The chain before the step must hold, as for apply.
        self.setUp()
        self.ready_for('A443')
        self.live({'443': 'S1'})
        self.converged('A443', passed=False)
        (self.records / 'A80.json').unlink()
        self.assert_refused(self.reverify('A443'), 'A80.json is missing')

    def test_reverify_adopts_intent(self):
        # tofu apply failed after it started, and the attribute did change.
        self.ready_for('A80')
        self.world['apply_rc'] = 1
        self.assert_refused(self.apply('A80'), 'failed after it started')
        intent = self.record_of('A80-intent')
        self.world['apply_rc'] = 0
        self.live({'80': 'S1'}, tfvars=False)
        self.apply_converging('A80', command='reverify')
        verified = self.record_of('A80-verified')
        self.assertTrue(verified['adopted_intent'])
        self.assertEqual(intent['started_at'], verified['intent_started_at'])
        self.assertIsNone(verified['applied_at'])
        self.assertTrue(self.record_of('A80')['passed'])
        # The intent is taken up: no longer reported as pending.
        result = self.apply('A80')
        self.assert_refused(result, 'no change')
        self.assertNotIn('A80-intent.json', result.stderr)
        # An intent for another target group is not adopted.
        self.setUp()
        self.ready_for('A80')
        self.live({'80': 'S1'})
        self.record('A80-intent', step='A80', nlb_arn=NLB, port='80', tg_arn=TG['443'],
                    started_at='2026-11-12T10:00:00.000000Z')
        self.assert_refused(self.reverify('A80'), 'not for this step and target group')

    def failing_first_window(self, step='A80'):
        """Health answers for: the run's own check, then one unhealthy poll, then healthy."""
        self.world['health'][TG[STEP_PLAN[step][0]]] = [
            [[t, 'healthy'] for t in TARGETS], [[TARGETS[0], 'healthy'], [TARGETS[1], 'unhealthy']],
            [[t, 'healthy'] for t in TARGETS]]

    def test_reverify_keeps_the_steps_targets(self):
        # A80's window fails on TARGETS[1]; that target is then deregistered.
        self.ready_for('A80')
        self.failing_first_window()
        self.apply_converging('A80', expect=1)
        self.reload_world()
        self.restart_sequences()
        self.world['health'][TG['80']] = [[[TARGETS[0], 'healthy']]]
        # Reverifying the survivors only is refused: the step was made with both.
        self.assert_refused(self.reverify('A80', targets=TARGETS[:1]), "must be the step's targets")
        # With both named, the missing one is refused as not registered.
        self.assert_refused(self.reverify('A80'), TARGETS[1] + ' is not registered')
        self.assertNotIn('A80-verified.json', [p.name for p in self.records.iterdir()])

    def test_newer_intent_stales_evidence(self):
        # A80 and A443 converged; then a repeated A80 apply changed the attribute
        # and exited without -applied.json. Its intent is newer than A80.json.
        for step, port, stale in (('B80', '80', 'A80'), ('B443', '443', 'A443')):
            with self.subTest(step=step):
                self.setUp()
                self.ready_for(step)
                self.record(stale + '-intent', step=stale, nlb_arn=NLB, port=STEP_PLAN[stale][0],
                            tg_arn=TG[STEP_PLAN[stale][0]], targets=TARGETS, started_at='2026-11-12T10:30:00.000000Z')
                original = self.tfvars.read_bytes()
                self.assert_refused(self.apply(step), f'{stale}-intent.json records an apply of {stale}')
                self.assert_not_changed(original)
        # A passing reverify of A80 takes the intent up, and B80 goes through.
        self.setUp()
        self.ready_for('B80')
        self.record('A80-intent', step='A80', nlb_arn=NLB, port='80', tg_arn=TG['80'], targets=TARGETS,
                    started_at='2026-11-12T10:30:00.000000Z')
        self.apply_converging('A80', command='reverify')
        self.assertTrue(self.record_of('A80')['passed'])
        self.restart_sequences()
        self.apply_converging('B80')
        self.assertTrue(self.record_of('B80')['passed'])

    def test_failed_adopted_reverify_stays_reverifiable(self):
        # tofu apply failed after changing the attribute: no -applied.json.
        self.ready_for('A80')
        self.world['apply_rc'] = 1
        self.assert_refused(self.apply('A80'), 'failed after it started')
        self.world['apply_rc'] = 0
        self.live({'80': 'S1'}, tfvars=False)
        # The first reverify adopts the intent, and its window fails.
        self.restart_sequences()
        self.failing_first_window()
        self.apply_converging('A80', command='reverify', expect=1)
        self.assertFalse(self.record_of('A80')['passed'])
        # A second reverify starts from that adopted record, and passes.
        self.restart_sequences()
        self.world['health'][TG['80']] = [[[t, 'healthy'] for t in TARGETS]]
        self.apply_converging('A80', command='reverify')
        record = self.record_of('A80')
        self.assertTrue(record['passed'], record['reasons'])
        self.assertTrue(self.record_of('A80-verified')['adopted_intent'])
        self.assertFalse(record['history'][0]['passed'])
        # And the next step is unblocked.
        self.restart_sequences()
        self.world['plan'] = plan_for_step('A443')
        self.world['on_apply'] = {TG['443']: attributes('S1')}
        self.apply_converging('A443')
        self.assertTrue(self.record_of('A443')['passed'])

    def test_reverify_refuses_after_s3_signal(self):
        # A80's window sees marker_trusted move on one target: an S3 signal.
        self.ready_for('A80')
        self.world['trust'][TARGETS[1]] = [trust('baseline'), trust('marker_trusted_moved')]
        self.apply_converging('A80', expect=1)
        self.assertTrue(self.record_of('A80')['s3_signal'])
        self.reload_world()
        result = self.reverify('A80')
        self.assert_refused(result, 'run the S3 incident procedure (runbook) first')
        self.assertFalse((self.records / 'A80-verified.json').exists())
        # Once the incident procedure has been run, the operator says so.
        self.apply_converging('A80', command='reverify', incident_cleared=True)
        record = self.record_of('A80')
        self.assertTrue(record['passed'], record['reasons'])
        self.assertTrue(self.record_of('A80-verified')['incident_cleared'])
        self.assertTrue(record['history'][0]['s3_signal'])
        # The signal stays in history, so a later reverify needs the flag again.
        self.assert_refused(self.reverify('A80'), 'run the S3 incident procedure')

    def interrupted_window(self, sample):
        """A80 applied (TG now in S1); its convergence is interrupted at 45 s,
        after trust polls at 1 s and 31 s, the second answering `sample` on
        TARGETS[1]. No verdict is written; only the poll log keeps what was seen."""
        self.ready_for('A80')
        self.live({'80': 'S1'})
        applied = {'nlb_arn': NLB, 'port': '80', 'step': 'A80', 'applied_at': APPLIED_AT, 'tg_arn': TG['80'],
                   'tg_arns': dict(TG), 'tg_address': ADDR['80'], 'targets': list(TARGETS),
                   'baseline': {t: trust('baseline') for t in TARGETS}, 'baseline_at': gate.iso(T0 - 5)}
        self.record('A80-applied', **applied)
        clock = FakeClock(T0 + 1)
        cloud = FakeCloud(clock, 'A80')
        cloud.samples[TARGETS[1]] = [(0, 'after_a'), (20, sample)]

        def interrupt():
            raise gate.Interrupted('SIGTERM')
        clock.at(T0 + 45, interrupt)
        paths = [str(self.probes / 'a.json'), str(self.probes / 'b.json')]
        with contextlib.redirect_stdout(io.StringIO()), self.assertRaises(gate.Interrupted):
            gate.converge(cloud, self.records, applied, paths, 600)
        self.assertFalse((self.records / 'A80.json').exists())
        # The fake aws now answers the reverify with steady counters.
        self.world['trust'] = {TARGETS[0]: [trust('after_a')], TARGETS[1]: [trust(sample)]}

    def test_interrupted_s3_signal_blocks_reverify(self):
        # marker_trusted rose in a run that was interrupted before any verdict.
        self.interrupted_window('marker_trusted_moved')
        result = self.reverify('A80')
        self.assert_refused(result, 'run the S3 incident procedure (runbook) first')
        self.assertIn('A80-polls.jsonl', result.stderr)
        self.assertIn('marker_trusted moved from 0 to 2', result.stderr)
        self.assertFalse((self.records / 'A80-verified.json').exists())
        # With the incident procedure run, the operator says so and it proceeds.
        self.apply_converging('A80', command='reverify', incident_cleared=True)
        self.assertTrue(self.record_of('A80')['passed'])
        self.assertTrue(self.record_of('A80-verified')['incident_cleared'])
        # The same for no_client_refused.
        self.setUp()
        self.interrupted_window('no_client_refused_moved')
        self.assert_refused(self.reverify('A80'), 'no_client_refused moved')
        # A clean interrupted run does not block.
        self.setUp()
        self.interrupted_window('after_a')
        self.apply_converging('A80', command='reverify')
        self.assertTrue(self.record_of('A80')['passed'])
        self.assertFalse(self.record_of('A80-verified')['incident_cleared'])


class FakeClock:
    def __init__(self, t):
        self.t = t
        self.events = []

    def time(self):
        return self.t

    def at(self, t, fn):
        self.events.append((t, fn))

    def sleep(self, seconds):
        self.t += seconds
        for event in sorted(self.events, key=lambda e: e[0]):
            if self.t >= event[0]:
                self.events.remove(event)
                event[1]()


T0 = gate.epoch(APPLIED_AT)


class FakeCloud:
    """The calls converge makes, answered from a timeline relative to the apply (T0)."""

    def __init__(self, clock, step):
        self.clock = clock
        self.unhealthy = []          # (from s, to s, instance), in both groups
        self.unhealthy_in = []       # (from s, to s, instance, target group)
        self.registered = list(TARGETS)
        self.trust_delay = 0.0       # seconds SSM takes to answer
        self.samples = {t: [(0, 'b_both_nodes' if step.startswith('B') else 'after_a')] for t in TARGETS}
        self.override = {}           # instance -> trust-status dict, whatever the time
        self.state = STEP_TO[step]
        self.health_cost = {}        # health call number -> seconds it takes
        self.health_calls, self.health_groups, self.jobs = [], [], {}

    def health(self, tg):
        n = len(self.health_calls)
        self.health_calls.append(self.clock.t - T0)
        self.health_groups.append(tg)
        self.clock.t += self.health_cost.get(n, 0)
        rel = self.clock.t - T0
        spells = [(lo, hi, who) for lo, hi, who in self.unhealthy]
        spells += [(lo, hi, who) for lo, hi, who, group in self.unhealthy_in if group == tg]
        return {iid: 'unhealthy' if any(lo <= rel < hi and who == iid for lo, hi, who in spells) else 'healthy'
                for iid in self.registered}

    def send(self, targets, command):
        cid = 'c%d' % len(self.jobs)
        self.jobs[cid] = (self.clock.t, list(targets))
        return cid

    def invocations(self, cid):
        sent, targets = self.jobs[cid]
        if self.clock.t < sent + self.trust_delay:
            return {iid: ('InProgress', -1, '', '') for iid in targets}
        out = {}
        for iid in targets:
            name = [n for since, n in self.samples[iid] if since <= sent - T0][-1]
            sample = self.override.get(iid) or trust(name)
            if 'rc' in sample:  # the box answers exit 2: not armed
                out[iid] = ('Failed', sample['rc'], '', sample['stderr'])
            else:
                out[iid] = ('Success', 0, json.dumps(sample) + '\n', '')
        return out

    def attributes(self, tg):
        preserve, ppv2 = STATES[self.state]
        return {'preserve_client_ip': preserve == 'true', 'proxy_protocol_v2': ppv2 == 'true'}


class ConvergeTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(dir=os.environ.get('TMPDIR'))
        self.addCleanup(self.tmp.cleanup)
        self.n = 0

    def fresh(self, step='A80'):
        """A new record directory, apply record, clock and cloud for `step`."""
        self.n += 1
        self.records = Path(self.tmp.name) / ('records%d' % self.n)
        self.records.mkdir()
        write_prereq(self.records)
        port = STEP_PLAN[step][0]
        baseline = 'before_b' if step.startswith('B') else 'baseline'
        self.applied = {'nlb_arn': NLB, 'port': port, 'step': step, 'applied_at': APPLIED_AT, 'tg_arn': TG[port],
                        'tg_arns': dict(TG), 'targets': list(TARGETS), 'baseline': {t: trust(baseline) for t in TARGETS},
                        'baseline_at': gate.iso(T0 - 5)}
        self.clock = FakeClock(T0 + 1)
        self.cloud = FakeCloud(self.clock, step)
        self.paths = [str(self.records / 'a.json'), str(self.records / 'b.json')]
        self.step = step

    def probes(self, at=T0 + 70, started=T0 + 5, finished=T0 + 65, docs=None):
        """Probe records that arrive at `at` (None: already there)."""
        expect = EXPECT[self.step[0]]
        port = STEP_PLAN[self.step][0]
        docs = docs or [probe_doc(ip, port, expect, started, finished) for ip in PUBLIC]

        def write():
            for path, doc in zip(self.paths, docs):
                if doc is not None:
                    Path(path).write_text(json.dumps(doc))
        if at is None:
            write()
        else:
            self.clock.at(at, write)

    def run_converge(self, timeout=600, paths=None):
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            code = gate.converge(self.cloud, self.records, self.applied, paths or self.paths, timeout)
        return code, json.loads((self.records / f'{self.step}.json').read_text())

    def assert_reason(self, record, *texts, passed=False):
        self.assertEqual(passed, record['passed'], record['reasons'])
        for text in texts:
            self.assertTrue(any(text in r for r in record['reasons']), (text, record['reasons']))

    def test_converge_needs_both_probe_records(self):
        self.fresh()
        self.probes()
        code, record = self.run_converge()
        self.assertEqual(0, code, record['reasons'])
        self.assertTrue(record['passed'])
        self.assertEqual((NLB, '80', 'A80', APPLIED_AT),
                         (record['nlb_arn'], record['port'], record['step'], record['applied_at']))
        self.assertEqual(sorted(PUBLIC), sorted(p['nlb_ip'] for p in record['probes']))
        self.assertTrue(all(p['propagation_s'] == 5.0 for p in record['probes']))
        # One record for a two-address NLB: refused outright.
        self.fresh()
        with self.assertRaisesRegex(gate.Refused, 'one probe record per NLB address'):
            gate.converge(self.cloud, self.records, self.applied, self.paths[:1], 600)
        port, s1 = 80, 's1'
        good = lambda ip: probe_doc(ip, port, s1, T0 + 5, T0 + 65)
        cases = {
            'same address': ([good(PUBLIC[0]), good(PUBLIC[0])], 'both NLB addresses'),
            'foreign address': ([good(PUBLIC[0]), good('203.0.113.50')], 'not an address of this NLB'),
            'another NLB, both': ([good('203.0.113.50'), good('203.0.113.51')], 'no probe record covers NLB address'),
            'one failed': ([good(PUBLIC[0]), probe_doc(PUBLIC[1], port, s1, T0 + 5, T0 + 65, passed=False)], 'did not pass'),
            'started before apply': ([good(PUBLIC[0]), probe_doc(PUBLIC[1], port, s1, T0 - 1, T0 + 65)], 'before the apply'),
            'other port': ([good(PUBLIC[0]), probe_doc(PUBLIC[1], 443, s1, T0 + 5, T0 + 65)], 'port 443'),
            'other expectation': ([good(PUBLIC[0]), probe_doc(PUBLIC[1], port, 's0', T0 + 5, T0 + 65)], 'expected s0'),
            'missing': ([good(PUBLIC[0]), None], 'b.json did not arrive'),
        }
        for name, (docs, text) in cases.items():
            with self.subTest(case=name):
                self.fresh()
                self.probes(docs=docs)
                code, record = self.run_converge(timeout=120)
                self.assertEqual(1, code)
                self.assert_reason(record, text)

    def test_converge_fails_on_counter_move(self):
        for sample, text in [('malformed_moved', 'malformed moved'), ('marker_trusted_moved', 'marker_trusted moved'),
                             ('no_client_refused_moved', 'no_client_refused moved'),
                             ('restarted', 'the edge restarted')]:
            with self.subTest(sample=sample):
                self.fresh('A443')
                self.cloud.samples[TARGETS[1]] = [(0, 'after_a'), (20, sample)]
                self.probes()
                code, record = self.run_converge()
                self.assertEqual(1, code)
                self.assert_reason(record, text, TARGETS[1])
        # Counters that may move (proxied, no_client, ignored) do not fail it,
        # and a barrier does not fail an A step.
        self.fresh('A443')
        up = trust('after_a')
        up['barrier'] = True
        self.cloud.samples[TARGETS[1]] = [(0, 'after_a')]
        self.clock.at(T0 + 20, lambda: self.cloud.override.update({TARGETS[1]: up}))
        self.probes()
        self.assertEqual(0, self.run_converge()[0])
        # A barrier fails a B step's convergence.
        self.fresh('B80')
        barrier = trust('b_both_nodes')
        barrier['barrier'] = True
        self.cloud.override[TARGETS[1]] = barrier
        self.probes()
        code, record = self.run_converge()
        self.assert_reason(record, TARGETS[1] + ': barrier is up')

    def test_converge_fails_on_unhealthy_poll(self):
        for setup, text in [(lambda c: c.unhealthy.append((15, 28, TARGETS[1])), TARGETS[1] + ' is unhealthy'),
                            (lambda c: setattr(c, 'registered', TARGETS[:1]), TARGETS[1] + ' is not registered'),
                            (lambda c: c.registered.append('i-0ccccccccccccccc3'), 'i-0ccccccccccccccc3')]:
            with self.subTest(text=text):
                self.fresh()
                setup(self.cloud)
                self.probes()
                code, record = self.run_converge()
                self.assertEqual(1, code)
                self.assert_reason(record, text)
                self.assertGreaterEqual(record['health_polls'], 7)

    def test_health_polled_while_ssm_slow(self):
        # SSM answers 40 s late; a target is unhealthy from 10 s to 30 s. The
        # health schedule must not wait for SSM, so the unhealthy spell is seen.
        self.fresh()
        self.cloud.trust_delay = 40
        self.cloud.unhealthy.append((10, 30, TARGETS[1]))
        self.probes()
        code, record = self.run_converge()
        self.assertEqual(1, code)
        self.assert_reason(record, TARGETS[1] + ' is unhealthy')
        self.assertFalse(any('was not observed' in r for r in record['reasons']), record['reasons'])
        polled = [round(t) for t in self.cloud.health_calls]
        for t in (11, 21):
            self.assertIn(t, polled)

    def test_missed_health_observation_refuses(self):
        # One health call that hangs for 25 s leaves 25 s unobserved inside
        # the probes' window: refused even though every answer was healthy.
        self.fresh()
        self.cloud.health_cost = {2: 25}
        self.probes(at=T0 + 100, finished=T0 + 95)
        code, record = self.run_converge()
        self.assertEqual(1, code)
        self.assert_reason(record, 'target health in the :80 target group was not observed for')

    def test_b_convergence_needs_both_nodes(self):
        self.fresh('B80')
        self.cloud.samples[TARGETS[1]] = [(0, 'b_one_node')]
        self.probes()
        code, record = self.run_converge()
        self.assertEqual(1, code)
        self.assert_reason(record, TARGETS[1] + ': proxied on :80 from node 172.31.11.189 did not rise')
        self.assertFalse(any(TARGETS[0] in r for r in record['reasons']), record['reasons'])
        # Both nodes on every target: passed.
        self.fresh('B80')
        self.probes()
        self.assertEqual(0, self.run_converge()[0])
        # The node and public addresses come from prereq.json; without it nothing converges.
        self.fresh('B80')
        (self.records / 'prereq.json').unlink()
        with self.assertRaisesRegex(gate.Refused, 'prereq.json'):
            gate.converge(self.cloud, self.records, self.applied, self.paths, 600)

    def test_records_arrive_mid_loop(self):
        # The probes finish at 65 s and their records land at 70 s: the loop
        # polls all along, then takes its last look.
        self.fresh()
        self.probes(at=T0 + 70)
        code, record = self.run_converge()
        self.assertEqual(0, code, record['reasons'])
        self.assertGreaterEqual(record['health_polls'], 8)
        self.assertGreaterEqual(record['trust_polls'], 3)
        self.assertEqual([gate.iso(T0 + 5), gate.iso(T0 + 65)], record['window'])
        self.assertGreater(max(self.cloud.health_calls), 65)
        # Records already there, from probes that ran before anything watched
        # health: an after-the-fact converge cannot pass.
        self.fresh()
        self.clock.t = T0 + 90
        self.probes(at=None)
        code, record = self.run_converge()
        self.assertEqual(1, code)
        self.assert_reason(record, 'target health in the :80 target group was not observed before the earliest probe started',
                           'target health in the :443 target group was not observed before the earliest probe started')

    def test_health_polled_through_final_trust_wait(self):
        # The probes finish at 65 s; the final trust poll then takes 40 s. A
        # target unhealthy from 80 s to 100 s, inside that wait, must be seen.
        self.fresh()
        self.cloud.trust_delay = 40
        self.cloud.unhealthy.append((80, 100, TARGETS[1]))
        self.probes(at=T0 + 70)
        code, record = self.run_converge()
        self.assertEqual(1, code)
        self.assert_reason(record, TARGETS[1] + ' is unhealthy')
        self.assertTrue(any(80 <= t <= 100 for t in self.cloud.health_calls), self.cloud.health_calls)

    def test_health_covered_from_anchor_to_record(self):
        # Nothing watched health for the first 20 s after the apply.
        self.fresh()
        self.clock.t = T0 + 20
        self.probes(at=T0 + 90, started=T0 + 25, finished=T0 + 85)
        code, record = self.run_converge()
        self.assertEqual(1, code)
        self.assert_reason(record, 'target health in the :80 target group was not observed for 20 s after the apply',
                           'target health in the :443 target group was not observed for 20 s after the apply')
        # Health answers stop after 72 s and the final trust poll takes 40 s:
        # the record is written with the last 40 s unobserved.
        self.fresh()
        self.cloud.trust_delay = 40
        answer = self.cloud.health

        def failing(tg):
            if self.clock.t - T0 > 72:
                raise gate.Refused('aws elbv2 describe-target-health failed: throttled')
            return answer(tg)
        self.cloud.health = failing
        self.probes(at=T0 + 70)
        code, record = self.run_converge()
        self.assertEqual(1, code)
        self.assert_reason(record, 'before the record was written')

    def test_unarmed_mid_window_fails(self):
        # One target answers "not armed" (exit 2) at the 31 s poll only.
        timeline = [(0, 'after_a'), (25, 'not_armed'), (40, 'after_a')]
        self.fresh('A80')
        self.cloud.samples[TARGETS[1]] = timeline
        self.probes()
        code, record = self.run_converge()
        self.assertEqual(1, code)
        self.assert_reason(record, TARGETS[1] + ' is not armed')
        # The same in a B step.
        self.fresh('B80')
        self.cloud.samples[TARGETS[1]] = [(0, 'b_both_nodes'), (25, 'not_armed'), (40, 'b_both_nodes')]
        self.probes()
        self.assert_reason(self.run_converge()[1], TARGETS[1] + ' is not armed')
        # Reverse steps keep their exception.
        self.fresh('R80')
        self.cloud.samples[TARGETS[1]] = timeline
        self.probes()
        code, record = self.run_converge()
        self.assertEqual(0, code, record['reasons'])

    def test_span_clock_tolerance(self):
        # The probe host's clock may run up to 5 s ahead of this host's: a first
        # health poll 3 s after the probe's own start time still counts as before it.
        self.fresh()
        self.clock.t = T0 + 8
        self.probes(started=T0 + 5)
        code, record = self.run_converge()
        self.assertEqual(0, code, record['reasons'])
        self.assertEqual(5.0, record['clock_tolerance_s'])
        self.assertIn('span checks only', record['clock_tolerance'])
        # 7 s is beyond it.
        self.fresh()
        self.clock.t = T0 + 12
        self.probes(started=T0 + 5)
        code, record = self.run_converge()
        self.assertEqual(1, code)
        self.assert_reason(record, 'not observed before the earliest probe started', '5 s clock tolerance')
        # No tolerance where it would let pre-change attempts count: a probe that
        # started 1 s before the anchor is refused.
        self.fresh()
        self.probes(started=T0 - 1)
        code, record = self.run_converge()
        self.assert_reason(record, 'started before the apply')

    def test_rerun_cannot_launder(self):
        # A failed run, then a clean re-run for the same apply: still failed.
        self.fresh()
        self.cloud.unhealthy.append((10, 30, TARGETS[1]))
        self.probes()
        self.assertEqual(1, self.run_converge()[0])
        self.clock = FakeClock(T0 + 100)
        self.cloud = FakeCloud(self.clock, 'A80')
        start = T0 + 105
        self.probes(at=start + 70, started=start, finished=start + 60)
        code, record = self.run_converge()
        self.assertEqual(1, code)
        self.assert_reason(record, 'earlier run: ', TARGETS[1] + ' is unhealthy')
        # An interrupted run writes no verdict, but its polls stay: the resume sees them.
        self.fresh()
        self.cloud.unhealthy.append((10, 30, TARGETS[1]))

        def interrupt():
            raise gate.Interrupted('SIGTERM')
        self.clock.at(T0 + 35, interrupt)
        with self.assertRaisesRegex(gate.Interrupted, 'no verdict written'):
            self.run_converge()
        self.assertFalse((self.records / 'A80.json').exists())
        self.cloud.unhealthy = []
        self.probes(at=T0 + 110, started=T0 + 40, finished=T0 + 100)
        code, record = self.run_converge()
        self.assertEqual(1, code)
        self.assert_reason(record, TARGETS[1] + ' is unhealthy')
        # A passed record is final: there is nothing to resume.
        self.fresh()
        self.probes()
        self.assertEqual(0, self.run_converge()[0])
        with self.assertRaisesRegex(gate.Refused, 'already passed'):
            self.run_converge()

    def test_converge_targets_must_match_apply(self):
        # A target deregistered during the step is not dropped: it is still checked.
        self.fresh()
        self.cloud.registered = TARGETS[:1]
        self.probes()
        code, record = self.run_converge()
        self.assert_reason(record, TARGETS[1] + ' is not registered')
        # A baseline that does not cover every target cannot pass.
        self.fresh()
        del self.applied['baseline'][TARGETS[1]]
        self.probes()
        code, record = self.run_converge()
        self.assert_reason(record, 'recorded baselines for')


class FakeApplyCloud(FakeCloud):
    """FakeCloud with the calls apply makes before converging: the state and
    plan reads, per-group attributes, the baseline, and a tofu apply that
    takes apply_seconds of fake time, calling its tick each second."""

    def __init__(self, clock, step, apply_seconds=60):
        super().__init__(clock, step)
        self.step, self.apply_seconds = step, apply_seconds
        port = STEP_PLAN[step][0]
        other = '443' if port == '80' else '80'
        self.states = {TG[port]: STEP_FROM[step], TG[other]: 'S1' if step.startswith('B') else 'S0'}
        self.tofu_calls, self.applying = [], None

    def attributes(self, tg):
        preserve, ppv2 = STATES[self.states[tg]]
        return {'preserve_client_ip': preserve == 'true', 'proxy_protocol_v2': ppv2 == 'true'}

    def target_group(self, tg, nlb, port):
        if tg != TG[port] or nlb != NLB:
            raise gate.Refused(f'target group {tg} is not attached to {nlb} on {port}')

    def trust(self, targets):
        cid = self.send(targets, gate.TRUST_STATUS)
        return {iid: gate.trust_of(iid, code, out, err) for iid, (_, code, out, err) in self.invocations(cid).items()}

    def tofu(self, root, *args, tick=None):
        self.tofu_calls.append(args[0])
        port = STEP_PLAN[self.step][0]
        done = lambda out='': subprocess.CompletedProcess(args, 0, out, '')
        if args[:2] == ('state', 'show'):
            return done(state_output(port))
        if args[0] == 'plan':
            return done()
        if args[:2] == ('show', '-json'):
            return done(json.dumps(plan_for_step(self.step)))
        if args[0] == 'apply':
            self.applying = (self.clock.t, None)
            for _ in range(int(self.apply_seconds)):
                if tick:
                    tick()
                self.clock.sleep(1)
            self.states[TG[port]] = STEP_TO[self.step]
            self.state = STEP_TO[self.step]
            self.applying = (self.applying[0], self.clock.t)
            return done()
        raise AssertionError(args)


class BothGroupsHealthTests(unittest.TestCase):
    """W9: health in BOTH target groups, from before tofu apply to the verdict."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(dir=os.environ.get('TMPDIR'))
        self.addCleanup(self.tmp.cleanup)
        base = Path(self.tmp.name)
        self.root, self.records = base / 'root', base / 'records'
        self.root.mkdir()
        self.records.mkdir()
        write_prereq(self.records)
        self.paths = [str(base / 'a.json'), str(base / 'b.json')]

    def run_apply(self, cloud, step='A80'):
        port = STEP_PLAN[step][0]
        (self.root / 'ppv2.auto.tfvars.json').write_bytes(tfvars_for({TG_PORT[t]: st for t, st in cloud.states.items()}))
        args = argparse.Namespace(root=str(self.root), nlb_arn=NLB, tg_arn_80=TG['80'], tg_arn_443=TG['443'],
                                  tg_address=ADDR[port], port=port, step=step, record_dir=str(self.records),
                                  probe_records=','.join(self.paths), targets=','.join(TARGETS), timeout=600.0)
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            code = gate.cmd_apply(args, cloud)
        return code, json.loads((self.records / f'{step}.json').read_text())

    def probes_after(self, clock, start, step='A80'):
        port = STEP_PLAN[step][0]

        def write():
            for path, ip in zip(self.paths, PUBLIC):
                Path(path).write_text(json.dumps(probe_doc(ip, port, EXPECT[step[0]], start, start + 60)))
        clock.at(start + 65, write)

    def cloud(self):
        clock = FakeClock(T0 + 1)
        cloud = FakeApplyCloud(clock, 'A80', apply_seconds=60)
        cloud.samples = {t: [(-100, 'baseline'), (5, 'after_a')] for t in TARGETS}
        self.probes_after(clock, T0 + 70)
        return clock, cloud

    def test_health_watched_through_tofu_apply_in_both_groups(self):
        clock, cloud = self.cloud()
        code, record = self.run_apply(cloud)
        self.assertEqual(0, code, record['reasons'])
        intent = json.loads((self.records / 'A80-intent.json').read_text())
        applied = json.loads((self.records / 'A80-applied.json').read_text())
        self.assertEqual(intent['started_at'], applied['health_from'])
        self.assertEqual(intent['started_at'], applied['polls_anchor'])
        self.assertEqual(dict(TG), applied['tg_arns'])
        start, end = cloud.applying
        for tg in TG.values():
            during = [t + T0 for t, g in zip(cloud.health_calls, cloud.health_groups) if g == tg and start - 1 <= t + T0 <= end]
            self.assertGreaterEqual(len(during), 6, (tg, during))
            gaps = [b - a for a, b in zip(during, during[1:])]
            self.assertTrue(all(g <= gate.HEALTH_GAP_MAX for g in gaps), gaps)
            # The first poll is before tofu apply starts.
            self.assertLessEqual(during[0], start)

    def test_unhealthy_during_apply_in_the_other_group_fails(self):
        clock, cloud = self.cloud()
        # A443's group is not the one A80 changes; a target there goes
        # unhealthy while tofu apply runs, and is healthy again before the
        # apply returns.
        cloud.unhealthy_in.append((15, 35, TARGETS[1], TG['443']))
        code, record = self.run_apply(cloud)
        self.assertEqual(1, code)
        self.assertTrue(any(r.startswith('health poll of the :443 target group at ') and TARGETS[1] + ' is unhealthy' in r
                            for r in record['reasons']), record['reasons'])

    def test_unhealthy_during_apply_in_the_stepped_group_fails(self):
        clock, cloud = self.cloud()
        cloud.unhealthy_in.append((15, 35, TARGETS[0], TG['80']))
        code, record = self.run_apply(cloud)
        self.assertEqual(1, code)
        self.assertTrue(any(r.startswith('health poll of the :80 target group at ') and TARGETS[0] + ' is unhealthy' in r
                            for r in record['reasons']), record['reasons'])

    def test_unhealthy_in_the_other_group_during_convergence_fails(self):
        clock, cloud = self.cloud()
        cloud.unhealthy_in.append((90, 110, TARGETS[1], TG['443']))
        code, record = self.run_apply(cloud)
        self.assertEqual(1, code)
        self.assertTrue(any(':443 target group' in r and TARGETS[1] + ' is unhealthy' in r for r in record['reasons']),
                        record['reasons'])

    def test_other_group_unobserved_fails(self):
        clock, cloud = self.cloud()
        answer = cloud.health
        calls = {'n': 0}

        def no_443_after_the_check(tg):
            # The pre-apply check reads both groups; after it, :443 never answers.
            calls['n'] += 1
            if tg == TG['443'] and calls['n'] > 2:
                raise gate.Refused('aws elbv2 describe-target-health failed: AccessDenied')
            return answer(tg)
        cloud.health = no_443_after_the_check
        code, record = self.run_apply(cloud)
        self.assertEqual(1, code)
        self.assertTrue(any('target health in the :443 target group was not observed' in r for r in record['reasons']),
                        record['reasons'])


TG_PORT = {arn: port for port, arn in TG.items()}


class ListenerAndRestartTests(ConvergeTests):
    """W10: B steps converge on the changed port's listener; W11: an edge
    restart (another instance, or a count that fell since the last poll)
    fails the window."""

    def test_b443_needs_its_own_listener_traffic(self):
        # After B80, :80 traffic is proxied from both nodes; :443 has not moved.
        self.fresh('B443')
        self.cloud.samples = {t: [(0, 'b_port80_only')] for t in TARGETS}
        self.probes()
        code, record = self.run_converge()
        self.assertEqual(1, code)
        for iid in TARGETS:
            self.assert_reason(record, f'{iid}: proxied on :443 from node 172.31.11.189 did not rise',
                               f'{iid}: proxied on :443 from node 172.31.29.110 did not rise')
        # The same counts are B80's evidence: :80 rose on both nodes.
        self.fresh('B80')
        self.cloud.samples = {t: [(0, 'b_port80_only')] for t in TARGETS}
        self.probes()
        code, record = self.run_converge()
        self.assertEqual(0, code, record['reasons'])

    def test_restart_with_higher_counts_fails(self):
        # A new edge whose counts already exceed the baseline: only its
        # instance tells.
        self.fresh('A80')
        self.cloud.samples[TARGETS[1]] = [(0, 'after_a'), (20, 'restarted_counts_higher')]
        self.probes()
        code, record = self.run_converge()
        self.assertEqual(1, code)
        self.assert_reason(record, TARGETS[1] + ': edge_instance changed from ', 'the edge restarted during the step')

    def test_count_falling_between_polls_fails(self):
        # 5120 at the baseline, 5180 at one poll, 5150 at the next: above the
        # baseline all along, but it fell.
        self.fresh('A80')
        self.cloud.samples[TARGETS[1]] = [(0, 'after_a'), (20, 'fell_since_last_poll')]
        self.probes()
        code, record = self.run_converge()
        self.assertEqual(1, code)
        self.assert_reason(record, TARGETS[1] + ': no_client fell from 5180 to 5150 since the poll at ',
                           TARGETS[1] + ': no_client on :443 fell from 2590 to 2560 since the poll at ')

    def test_status_line_shape(self):
        good = trust('after_a')
        self.assertIsNotNone(gate.parse_trust(json.dumps(good)))
        broken = []
        for mutate in (lambda d: d.pop('edge_instance'), lambda d: d.update(edge_instance=''),
                       lambda d: d.pop('by_listener'), lambda d: d['by_listener'].pop('443'),
                       lambda d: d['by_listener'].update({'8080': d['by_listener']['80']}),
                       lambda d: d['by_listener']['80'].pop('timeout'),
                       lambda d: d['by_listener']['80'].pop('proxied_by_node'),
                       lambda d: d['by_listener']['80'].update(no_client=d['by_listener']['80']['no_client'] + 1),
                       lambda d: d['by_listener']['443']['proxied_by_node'].update({'172.31.11.189': 1})):
            d = copy.deepcopy(good)
            mutate(d)
            broken.append(gate.parse_trust(json.dumps(d)))
        self.assertEqual([None] * len(broken), broken)
        unarmed = {'armed': False, 'barrier': False, 'edge_instance': '', 'counters': dict.fromkeys(gate.COUNTERS, 0),
                   'proxied_by_node': {}, 'by_listener': {}}
        self.assertIsNotNone(gate.parse_trust(json.dumps(unarmed)))

    @staticmethod
    def with_idle(status, on80=0, on443=0):
        d = copy.deepcopy(status)
        d['by_listener']['80']['idle'] = on80
        d['by_listener']['443']['idle'] = on443
        d['counters']['idle'] = on80 + on443
        return d

    def test_status_line_idle_optional(self):
        """An edge with the idle counter reports it everywhere; one from before
        it reports it nowhere. Both parse; a line with it in some places only,
        or whose listeners do not sum to it, does not."""
        good = trust('after_a')
        self.assertIsNotNone(gate.parse_trust(json.dumps(good)))
        self.assertIsNotNone(gate.parse_trust(json.dumps(self.with_idle(good, 3, 4))))
        for mutate in (lambda d: d['by_listener']['80'].pop('idle'),
                       lambda d: d['counters'].pop('idle'),
                       lambda d: d['counters'].update(idle=8),
                       lambda d: d['by_listener']['443'].update(idle=-1)):
            d = self.with_idle(good, 3, 4)
            mutate(d)
            self.assertIsNone(gate.parse_trust(json.dumps(d)))

    def test_idle_moving_is_not_a_finding(self):
        """Idle preconnects in S2 (the NLB sends its header with the client's
        first bytes) move idle, never timeout; idle is not in STILL, so a B step
        still converges. timeout, a header started and not finished, still fails it."""
        self.assertNotIn('idle', gate.STILL)
        self.assertIn('timeout', gate.STILL)
        base = self.with_idle(trust('after_a'))
        moved = self.with_idle(trust('after_a'), on80=8)
        self.assertEqual([], gate.trust_findings(moved, base, None, TARGETS[0], 'B80'))
        timed_out = copy.deepcopy(base)
        timed_out['by_listener']['80']['timeout'] += 1
        timed_out['counters']['timeout'] += 1
        reasons = gate.trust_findings(timed_out, base, None, TARGETS[0], 'B80')
        self.assertTrue(any('timeout' in r for r in reasons), reasons)

    @staticmethod
    def without_idle(status):
        d = copy.deepcopy(status)
        d['counters'].pop('idle', None)
        for listener in d['by_listener'].values():
            listener.pop('idle', None)
        return d

    def test_old_edge_line_parses_and_refuses_b_steps(self):
        """An edge from before the idle counter: its line parses, an A step may
        run on it, a B step (forward or its reverify baseline) is refused before
        anything changes, and a reverse step is not."""
        old = self.without_idle(trust('after_a'))
        self.assertIsNotNone(gate.parse_trust(json.dumps(old)))

        class Clock:
            @staticmethod
            def time():
                return 1794900000.0

        class Cloud:
            clock = Clock()

            @staticmethod
            def trust(targets):
                return {iid: copy.deepcopy(old) for iid in targets}

        gate.collect_baseline(Cloud(), gate.STEPS['A443'], TARGETS)
        gate.collect_baseline(Cloud(), gate.STEPS['R80'], TARGETS)
        for step in ('B80', 'B443'):
            with self.assertRaises(gate.Refused) as caught:
                gate.collect_baseline(Cloud(), gate.STEPS[step], TARGETS)
            self.assertIn('does not report the idle counter', str(caught.exception))


class SyncTfvarsTests(Harness):
    """W13: after the incident's direct preservation-on command, sync-tfvars
    puts the file back in line with live, under the lock; never S3."""

    def sync(self, expect=None):
        return self.run_step('sync-tfvars', '--root', str(self.root), '--nlb-arn', NLB, '--tg-arn-80', TG['80'],
                             '--tg-arn-443', TG['443'], '--record-dir', str(self.records), '--profile', 'kass',
                             '--region', 'eu-west-1', expect=expect)

    def test_sync_after_direct_preservation_on(self):
        # :443 was in S2 (B443 made) and went to S3; the incident procedure
        # turned preservation back on directly, so live :443 is S0 while the
        # file still says S2, and A443 (the way back) refuses on the file.
        self.ready_for('A443')
        self.live({'80': 'S2', '443': 'S0'}, tfvars=False)
        self.tfvars.write_bytes(tfvars_for({'80': 'S2', '443': 'S2'}))
        before = self.tfvars.read_bytes()
        self.assert_refused(self.apply('A443'), 'disagrees with the live')
        self.assertEqual(before, self.tfvars.read_bytes())
        result = self.sync(expect=0)
        self.assertIn('ppv2_preserve_client_ip["443"] false to true', result.stdout)
        self.assertIn('ppv2_proxy_protocol_v2["443"] true to false', result.stdout)
        self.assertEqual(json.loads(tfvars_for({'80': 'S2', '443': 'S0'})), json.loads(self.tfvars.read_text()))
        live443 = {'preserve_client_ip': True, 'proxy_protocol_v2': False}
        self.assertIsNone(gate.tfvars_check(json.loads(self.tfvars.read_text()), '443', live443))
        records = list(self.records.glob('sync-tfvars-*.json'))
        self.assertEqual(1, len(records))
        self.assertEqual(before.decode(), json.loads(records[0].read_text())['tfvars_before'])
        # Nothing to do the second time.
        self.assertIn('already matches', self.sync(expect=0).stdout)
        self.assertEqual(1, len(list(self.records.glob('sync-tfvars-*.json'))))
        self.assertNotIn('plan', self.tofu_ops())

    def test_sync_refuses_s3(self):
        self.live({'80': 'S3', '443': 'S1'}, tfvars=False)
        self.tfvars.write_bytes(tfvars_for({'80': 'S2', '443': 'S1'}))
        before = self.tfvars.read_bytes()
        self.assert_refused(self.sync(), 'is in S3')
        self.assertEqual(before, self.tfvars.read_bytes())
        self.assertEqual([], list(self.records.glob('sync-tfvars-*.json')))

    def test_sync_holds_the_lock_and_checks_groups(self):
        self.live({'80': 'S1', '443': 'S0'}, tfvars=False)
        self.tfvars.write_bytes(tfvars_for({'80': 'S0', '443': 'S0'}))
        before = self.tfvars.read_bytes()
        with open(self.root / '.ppv2-step.lock', 'a') as held:
            fcntl.flock(held, fcntl.LOCK_EX | fcntl.LOCK_NB)
            self.assert_refused(self.sync(), 'another ppv2-step run holds')
        self.assertEqual(before, self.tfvars.read_bytes())
        self.world['target_groups'][TG['443']]['LoadBalancerArns'] = [OTHER_NLB]
        self.assert_refused(self.sync(), 'not attached to')
        self.assertEqual(before, self.tfvars.read_bytes())
        self.tfvars.write_text('{"ppv2_preserve_client_ip": {"80": true}}')
        self.world['target_groups'][TG['443']]['LoadBalancerArns'] = [NLB]
        self.assert_refused(self.sync(), 'fix its shape by hand')


class PrereqTests(Harness):
    def run_prereq(self, expect=None, sources=SOURCES):
        return self.run_step('prereq', '--profile', 'kass', '--region', 'eu-west-1', '--nlb-arn', NLB,
                             '--tg-arn-80', TG['80'], '--tg-arn-443', TG['443'],
                             '--targets', ','.join(TARGETS), '--sources', ','.join(reversed(sources)),
                             '--alarm', ALARM, '--record-dir', str(self.records), expect=expect)

    def test_prereq_record(self):
        result = self.run_prereq(expect=0)
        self.assertIn('automated checks only', result.stdout)
        self.assertIn('bootstrap', result.stdout)
        record = json.loads((self.records / 'prereq.json').read_text())
        self.assertTrue(record['passed'])
        self.assertTrue(record['automated_checks_only'])
        self.assertEqual(4, len(record['manual_prerequisites_owed']))
        self.assertEqual((NLB, SOURCES, PUBLIC), (record['nlb_arn'], record['sources'], record['public_addresses']))
        self.assertEqual({t: 'ppv2-step: guard binary absent' for t in TARGETS}, record['guard_binaries'])
        guard_checks = [c for c in self.calls() if c.get('op') == 'ssm send-command'
                        and 'system/guard/carlos' in json.dumps(c['args'])]
        self.assertEqual(1, len(guard_checks))
        self.assertEqual(sorted(TARGETS), sorted(guard_checks[0]['instances']))
        # A guard installed with both slots reporting the feature passes.
        self.setUp()
        self.world['guard'] = {t: {CURRENT: (NEW_BINARY, 0), PREV: (NEW_BINARY, 0)} for t in TARGETS}
        self.run_prereq(expect=0)
        cases = {
            'TG not in S0': (lambda: self.live({'80': 'S1', '443': 'S0'}), 'S1'),
            'other addresses': (lambda: self.world['journal'].update(
                {TARGETS[1]: 'edge: proxy protocol: armed on :80 and :443, trusting 172.31.29.110, barrier down'}),
                'trusts 172.31.29.110'),
            'never armed': (lambda: self.world['journal'].update({TARGETS[1]: ''}), 'no armed line'),
            'barrier up': (lambda: self.world['trust'].update({TARGETS[0]: [trust('barrier_up')]}), 'barrier'),
            'not armed': (lambda: self.world['trust'].update({TARGETS[0]: [trust('not_armed')]}), 'not armed'),
            'alarm': (lambda: self.world['alarms'].update({ALARM: 'INSUFFICIENT_DATA'}), 'INSUFFICIENT_DATA'),
            'alarm missing': (lambda: self.world.update(alarms={}), ALARM),
            'unhealthy': (lambda: self.world['health'].update(
                {TG['443']: [[[TARGETS[0], 'healthy'], [TARGETS[1], 'draining']]]}), 'draining'),
            # The node addresses are the NLB's interfaces, not whatever every box was given.
            'sources not the interfaces': (lambda: self.world['interfaces'][1].update(private='172.31.40.7'),
                                           "are not the NLB's node addresses"),
            'no public address': (lambda: self.world['interfaces'][1].pop('public'), 'no public address'),
            'no interfaces': (lambda: self.world.update(nlb_suffix='net/other/1'), 'no network interfaces'),
            # W12: with the guard installed, an old guard binary can fall
            # back to carlos.prev, so both slots must report the feature.
            'guard, old carlos.prev': (lambda: self.world.update(
                guard={TARGETS[1]: {CURRENT: (NEW_BINARY, 0), PREV: ('{"version":"v0.34.49","features":[]}', 0)}}),
                TARGETS[1] + ': this box has the guard installed, and its /opt/carlos/carlos.prev does not report '
                'ingress-proxy-v2 ({"version":"v0.34.49","features":[]})'),
            'guard, carlos.prev missing': (lambda: self.world.update(
                guard={TARGETS[0]: {CURRENT: (NEW_BINARY, 0), PREV: ('', 127)}}),
                TARGETS[0] + ': this box has the guard installed, and its /opt/carlos/carlos.prev does not report '
                'ingress-proxy-v2 (exit 127)'),
            'guard, current without the feature': (lambda: self.world.update(
                guard={TARGETS[0]: {CURRENT: ('carlos v0.34.49', 2), PREV: (NEW_BINARY, 0)}}),
                TARGETS[0] + ': this box has the guard installed, and its /opt/carlos/carlos does not report'),
        }
        for name, (fault, text) in cases.items():
            with self.subTest(case=name):
                self.setUp()
                fault()
                result = self.run_prereq()
                self.assertEqual(1, result.returncode, result.stderr)
                self.assertIn(text, result.stderr)
                self.assertIn('automated checks only', result.stderr)
                record = json.loads((self.records / 'prereq.json').read_text())
                self.assertFalse(record['passed'])


class GuardCheckTests(unittest.TestCase):
    """GUARD_CHECK run by a real sh against fake binaries, its output read
    back by guard_refusals: the same text SSM would carry."""

    def run_check(self, binaries, guard=True):
        m = load_script()
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            for slot, body in binaries.items():
                path = root / slot.lstrip('/')
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text('#!/bin/sh\n' + body + '\n')
                path.chmod(0o755)
            if guard:
                g = root / m.GUARD_BINARY.lstrip('/')
                g.parent.mkdir(parents=True, exist_ok=True)
                g.write_text('')
            script = m.GUARD_CHECK.replace('/opt/carlos/', str(root) + '/opt/carlos/')
            r = subprocess.run(['sh', '-c', script], capture_output=True, text=True)
            out = r.stdout.replace(str(root), '')
        return m.guard_refusals(TARGETS[0], r.returncode, out, r.stderr)

    def test_slots(self):
        new = "echo '" + NEW_BINARY + "'"
        old = """echo '{"version":"v0.34.49","features":[]}'"""
        self.assertEqual([], self.run_check({}, guard=False))
        self.assertEqual([], self.run_check({CURRENT: new, PREV: new}))
        reasons = self.run_check({CURRENT: new, PREV: old})
        self.assertEqual(1, len(reasons))
        self.assertIn(f'its {PREV} does not report ingress-proxy-v2 ({{"version":"v0.34.49","features":[]}}). '
                      "The guard's recovery can fall back", reasons[0])
        reasons = self.run_check({CURRENT: new})
        self.assertEqual(1, len(reasons))
        self.assertIn(f'its {PREV} does not report', reasons[0])
        # A binary that prints the feature but fails is not trusted.
        reasons = self.run_check({CURRENT: new + '; exit 3', PREV: new})
        self.assertEqual(1, len(reasons))
        self.assertIn(f'its {CURRENT} does not report', reasons[0])
        self.assertEqual(2, len(self.run_check({CURRENT: old, PREV: 'exit 1'})))
        self.assertIn('(exit 1)', self.run_check({CURRENT: new, PREV: 'exit 1'})[0])
        # Astra P1: a binary that prints a forged exit line and slot marker
        # must not pass with its real exit code moved elsewhere.
        forged = "printf '%s\\n' '" + NEW_BINARY + "' 'ppv2-step: exit 0' 'ppv2-step: slot diagnostic'; exit 3"
        reasons = self.run_check({CURRENT: forged, PREV: new})
        self.assertEqual(1, len(reasons))
        self.assertIn(f'its {CURRENT} does not report', reasons[0])
        # Nor can one slot's output answer for the other slot.
        fake_prev = 'ppv2-step: slot /opt/carlos/carlos.prev 0 ' + base64.b64encode(NEW_BINARY.encode()).decode()
        reasons = self.run_check({CURRENT: new + "; echo '" + fake_prev + "'", PREV: old})
        self.assertEqual(1, len(reasons))
        self.assertIn(f'its {PREV} does not report', reasons[0])
        # A malformed answer refuses both slots.
        m = load_script()
        self.assertEqual(2, len(m.guard_refusals(TARGETS[0], 0, 'garbage\n', '')))


if __name__ == '__main__':
    unittest.main()
