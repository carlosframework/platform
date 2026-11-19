#!/usr/bin/env python3
"""The PPv2 cutover step gate (edge PPv2 spec 6.2-6.4).

This script is the only way a region NLB target group's client IP
preservation and PROXY protocol v2 attributes change. Each target group is
in one of four states:

    S0  preservation on,  PPv2 off   today
    S1  preservation on,  PPv2 on
    S2  preservation off, PPv2 on    the target
    S3  preservation off, PPv2 off   FORBIDDEN: a client's own header is trusted

The only moves are S0 to S1 and S1 to S2 forward, and S2 to S1 back. None of
them changes PPv2 while preservation is off, so no node can pass through S3.

  prereq    the automated part of the prerequisites (spec 6.1): both target
            groups in S0, every target armed with the NLB's node addresses,
            barrier down, the trust alarm OK, and on every box with the
            guard installed, both /opt/carlos/carlos and /opt/carlos/carlos.prev
            reporting ingress-proxy-v2. Writes prereq.json with the NLB's
            public addresses. Versions, the bootstrap object hash, the group
            module version and a delivered alarm notification are still
            checked by hand.
  apply     makes one step on one target group through a targeted tofu plan,
            writes <step>-applied.json, then goes straight into convergence:
            it polls target health in BOTH target groups every 10 s, from
            just after <step>-intent.json is written (before tofu apply
            starts) to the verdict, and trust counters every 30 s until the
            probe records are in, and writes <step>.json, the next step's
            evidence. Forward steps need --probe-records.
  converge  resumes the convergence of the latest apply (or reverify) of a
            step, after an interruption. Polls already made for it count, and
            a failure already seen is never cleared.
  reverify  a full fresh convergence window for a step already made: the
            target group must already be in the step's target state. It
            writes <step>-verified.json (verified_at plays the part of
            applied_at) and a new <step>.json; earlier verdicts stay in its
            history. After a failed convergence this is the way on (A steps
            cannot be undone); after a tofu apply that failed once it had
            changed the attribute, it adopts <step>-intent.json. It keeps
            the step's own targets, and refuses after an S3 signal
            (marker_trusted or no_client_refused moved) unless given
            --incident-cleared. Each step binds to the latest of its
            predecessor's apply, reverify and intent: an intent newer than
            the evidence makes it stale until a reverify passes.
  sync-tfvars
            rewrites ppv2.auto.tfvars.json to both target groups' live
            attributes, under the lock: after the S3 incident procedure's
            direct preservation-on command, the file disagrees with live and
            every step refuses until it matches. Refuses while either group
            is in S3.

Every apply, converge and reverify names both target groups (--tg-arn-80,
--tg-arn-443; each checked against the NLB and its port) and watches both:
an unhealthy target in either group at any poll fails the step (spec 6.4).
A step also fails when a target's edge restarts during it: its trust-status
edge_instance changes, or any counter falls from one poll to the next. B
steps converge on the changed port's own per-listener counts (by_listener),
never on the other listener's traffic.

Steps: A80, A443 (PPv2 on), B80, B443 (preservation off), R443, R80
(preservation back on). Nothing turns PPv2 off; there is no step for it.

The root passes the two maps to the ingress module from ppv2.auto.tfvars.json
in the root directory, which this script owns:
  {"ppv2_preserve_client_ip":{"80":true,"443":true},
   "ppv2_proxy_protocol_v2":{"80":false,"443":false}}

Records, in --record-dir: prereq.json, <step>-intent.json (written before
tofu apply starts), <step>-applied.json, <step>-verified.json (reverify),
<step>-polls.jsonl (every poll, as it is made) and <step>.json. A run holds .ppv2-step.lock in the root and in
the record directory; a second run refuses while one is held.

Exit codes: 0 done or passed, 1 refused or failed, 2 invalid arguments,
130 interrupted.
"""
import argparse
import base64
from collections import namedtuple
from contextlib import contextmanager
from datetime import datetime, timezone
import fcntl
import json
import os
from pathlib import Path
import re
import secrets
import signal
import subprocess
import sys
import time

Step = namedtuple('Step', 'port attribute value source target forward')
STEPS = {
    'A80': Step('80', 'proxy_protocol_v2', True, 'S0', 'S1', True),
    'A443': Step('443', 'proxy_protocol_v2', True, 'S0', 'S1', True),
    'B80': Step('80', 'preserve_client_ip', False, 'S1', 'S2', True),
    'B443': Step('443', 'preserve_client_ip', False, 'S1', 'S2', True),
    'R443': Step('443', 'preserve_client_ip', True, 'S2', 'S1', False),
    'R80': Step('80', 'preserve_client_ip', True, 'S2', 'S1', False),
}
# The record each step needs (spec 6.2, 6.4). A step walks the whole chain
# back to prereq.json, so B80 also needs A80.json.
PREDECESSOR = {'A80': 'prereq', 'A443': 'A80', 'B80': 'A443', 'B443': 'B80', 'R443': None, 'R80': None}
# A reverse step undoes this forward step's evidence.
SUPERSEDES = {'R443': 'B443', 'R80': 'B80'}
ALLOWED = (('S0', 'S1'), ('S1', 'S2'), ('S2', 'S1'))
STATE = {(True, False): 'S0', (True, True): 'S1', (False, True): 'S2', (False, False): 'S3'}
LIVE_KEY = {'preserve_client_ip': 'preserve_client_ip.enabled', 'proxy_protocol_v2': 'proxy_protocol_v2.enabled'}
TFVARS_FILE = 'ppv2.auto.tfvars.json'
TFVARS_KEY = {'preserve_client_ip': 'ppv2_preserve_client_ip', 'proxy_protocol_v2': 'ppv2_proxy_protocol_v2'}
LOCK_FILE = '.ppv2-step.lock'
COUNTERS = ('proxied', 'no_client', 'no_client_refused', 'ignored', 'ignored_private',
            'marker_trusted', 'malformed', 'timeout')
# idle: trusted connections that sent no byte before the header deadline. The
# NLB sends its header with the client's first bytes, so a browser preconnect
# that never sends a request lands here. Ordinary traffic, never in STILL; an
# edge from before the counter does not report it, so it is optional, but a
# line has it everywhere or nowhere.
OPTIONAL = ('idle',)
# Counters that must not move from the apply's baseline until convergence.
# timeout is a header started and not finished, never an idle connection.
STILL = ('malformed', 'timeout', 'ignored_private', 'marker_trusted', 'no_client_refused')
PROBE_EXPECT = {'A': 's1', 'B': 's2', 'R': 's1'}
TRUST_STATUS = '/opt/carlos/carlos system edge trust-status'
LISTENERS = ('80', '443')
TRUST_KEYS = {'armed', 'barrier', 'edge_instance', 'counters', 'proxied_by_node', 'by_listener'}
# The guard binary guard-arm installs; app updates do not refresh it, and an
# old one's `guard-exec recover` can run /opt/carlos/carlos.prev without a
# PPv2 gate (spec 6.1). carlos.prev only ever stays as it is or becomes the
# outgoing current binary, and the current binary cannot go below vN on an
# armed box. So once both slots report the feature, whatever an old guard
# picks carries the full activation guard, and the guard binary itself stops
# mattering. On a box with the guard installed, prereq checks both slots.
GUARD_BINARY = '/opt/carlos/system/guard/carlos'
GUARD_ABSENT = 'ppv2-step: guard binary absent'
GUARD_SLOTS = ('/opt/carlos/carlos', '/opt/carlos/carlos.prev')
GUARD_SLOT_MARK = 'ppv2-step: slot'
# One line per slot: the mark, the slot, its exit code and its output in
# base64, so nothing a binary prints can pose as another slot's answer.
GUARD_CHECK = (f'g={GUARD_BINARY}; if [ -e "$g" ] || [ -L "$g" ]; then '
               f'for b in {" ".join(GUARD_SLOTS)}; do out=$("$b" version --json 2>&1); rc=$?; '
               f'echo "{GUARD_SLOT_MARK} $b $rc $(printf %s "$out" | base64 -w0)"; done; '
               f"else echo '{GUARD_ABSENT}'; fi")
GUARD_SLOT_RE = re.compile(r'^' + re.escape(GUARD_SLOT_MARK) + r' (\S+) (\d+)(?: ([A-Za-z0-9+/=]*))?$')
FEATURE = 'ingress-proxy-v2'
ARMED_LINE = 'edge: proxy protocol: armed on'
JOURNAL = "journalctl -u carlos-edge.service -o cat --no-pager | grep -F '%s' | tail -n 1" % ARMED_LINE
ARMED_RE = re.compile(r'edge: proxy protocol: armed on :80 and :443, trusting (\S+), barrier (up|down)')
INSTANCE_RE = re.compile(r'^i-[0-9a-f]{8,17}$')
MANUAL_PREREQUISITES = (
    'vN or later on every target in both target groups (spec 6.1 item 1)',
    "the region's boot/bootstrap-object and boot/bootstrap-sha256 name a vN build, checked against the object's hash (item 2)",
    'the group module at vN (item 4)',
    'a trust alarm notification seen delivered (item 5)',
)
HEALTH_EVERY = 10.0
# The target groups' health check runs every 10 s and needs two results to
# change a target's state, so a target reported unhealthy stays so for at
# least 20 s. Observations at most 15 s apart cannot miss one.
HEALTH_GAP_MAX = 15.0
# The probe host's clock against this host's, in the span checks only.
CLOCK_TOLERANCE = 5.0
TRUST_EVERY = 30.0
SSM_BOUND = 120.0
TICK = 1.0
TERMINAL = ('Success', 'Failed', 'TimedOut', 'Cancelled', 'Cancelling', 'Undeliverable', 'Terminated')
SSM_ERROR_MARK = '----------ERROR-------'


class Refused(Exception):
    pass


class Interrupted(BaseException):
    """A signal arrived where the run must stop; carries what it means."""


# Which part of a run a signal lands in. During tofu apply a signal is only
# noted: the apply finishes and its record is written before the run stops.
PHASE = {'name': 'idle', 'pending': None}


def on_signal(signum, frame):
    name = signal.Signals(signum).name
    if PHASE['name'] in ('apply', 'restore'):
        PHASE['pending'] = name
        print(f'{name} noted; waiting for tofu apply or the restore to finish', file=sys.stderr)
        return
    raise Interrupted(name)


class Clock:
    def time(self):
        return time.time()

    def sleep(self, seconds):
        time.sleep(seconds)


def iso(t):
    return datetime.fromtimestamp(t, timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.%fZ')


def parse_time(text):
    return datetime.fromisoformat(text.replace('Z', '+00:00'))


def epoch(text):
    try:
        return parse_time(text).timestamp()
    except (AttributeError, TypeError, ValueError):
        return None


def one_line(text):
    return ' '.join(str(text).split())


def state_of(preserve, ppv2):
    return STATE[(preserve, ppv2)]


def move_refusal(current, target):
    """Why the move from current to target is refused, or None."""
    if current == 'S3':
        return 'the target group is in S3 (forbidden); no step moves from S3. Run the S3 incident procedure (spec 6.5)'
    if (current, target) in ALLOWED:
        return None
    if current == target:
        return f'the move from {current} to {target} is no change'
    return f'the move from {current} to {target} is not one of S0 to S1, S1 to S2, S2 to S1'


def step_refusal(step, live):
    """Why `step` is refused against live {'preserve_client_ip': bool, 'proxy_protocol_v2': bool}."""
    s = STEPS[step]
    current = state_of(live['preserve_client_ip'], live['proxy_protocol_v2'])
    after = dict(live, **{s.attribute: s.value})
    target = state_of(after['preserve_client_ip'], after['proxy_protocol_v2'])
    if current == 'S3':
        return f'step {step}: {move_refusal(current, target)}'
    if not after['proxy_protocol_v2']:
        return f'step {step} would leave PPv2 off ({current} to {target})'
    reason = move_refusal(current, target)
    if reason:
        return f'step {step}: {reason}'
    if (current, target) != (s.source, s.target):
        return f'step {step} moves {s.source} to {s.target}; the target group is in {current}'
    return None


def norm(value):
    if isinstance(value, bool):
        return 'true' if value else 'false'
    return str(value).lower() if isinstance(value, str) else value


def unknown_keys(tree):
    if isinstance(tree, dict):
        return any(unknown_keys(v) for v in tree.values())
    if isinstance(tree, list):
        return any(unknown_keys(v) for v in tree)
    return tree is True


def plan_refusal(plan, address, attribute, before, after):
    """Why the plan is not exactly `attribute` from `before` to `after` on `address`, or None."""
    if not isinstance(plan, dict) or not isinstance(plan.get('resource_changes'), list):
        return 'the plan has no resource_changes'
    if plan.get('errored'):
        return 'the plan errored'
    changes = [c for c in plan['resource_changes'] if c.get('change', {}).get('actions') != ['no-op']]
    if len(changes) != 1:
        listed = ', '.join(f"{c.get('address')} ({'/'.join(c.get('change', {}).get('actions') or [])})" for c in changes)
        return f'the plan has {len(changes)} resource changes ({listed}); exactly one is allowed'
    change = changes[0]
    if change.get('address') != address:
        return f"the plan changes {change.get('address')}, not {address}"
    if change.get('mode') != 'managed' or change.get('type') != 'aws_lb_target_group':
        return f'the plan changes {address} as {change.get("mode")} {change.get("type")}, not a managed aws_lb_target_group'
    body = change['change']
    if body.get('actions') != ['update']:
        return f"the plan would {', '.join(body.get('actions') or [])} {address}; only an in-place update is allowed"
    old, new = body.get('before'), body.get('after')
    if not isinstance(old, dict) or not isinstance(new, dict):
        return f'the plan does not show {address} before and after'
    differing = sorted(k for k in set(old) | set(new) if old.get(k) != new.get(k))
    unknown = sorted(k for k, v in (body.get('after_unknown') or {}).items() if unknown_keys(v))
    differing = sorted(set(differing) | set(unknown))
    if differing != [attribute]:
        return f"the plan changes {', '.join(differing) or 'nothing'} on {address}; only {attribute} may change"
    if (norm(old[attribute]), norm(new[attribute])) != (norm(before), norm(after)):
        return (f'the plan sets {attribute} from {norm(old[attribute])} to {norm(new[attribute])}; '
                f'this step sets it from {norm(before)} to {norm(after)}')
    # Defence in depth: a preservation step only ever runs with PPv2 on.
    if attribute == 'preserve_client_ip' and norm(new.get('proxy_protocol_v2')) != 'true':
        return f'the plan leaves proxy_protocol_v2 {norm(new.get("proxy_protocol_v2"))} on {address}; a preservation step needs it on'
    return None


def counter_keys(status):
    """The counters a status line carries: COUNTERS, plus idle when the edge reports it."""
    counters = status.get('counters') if isinstance(status, dict) else None
    return COUNTERS + OPTIONAL if isinstance(counters, dict) and 'idle' in counters else COUNTERS


def counts_ok(counters, nodes, keys=COUNTERS):
    if not isinstance(counters, dict) or set(counters) != set(keys):
        return False
    if not all(type(v) is int and v >= 0 for v in counters.values()):
        return False
    return isinstance(nodes, dict) and all(isinstance(k, str) and type(v) is int and v >= 0 for k, v in nodes.items())


def parse_trust(text):
    """The trust-status line in text, validated, or None: every field present,
    and armed, a non-empty edge_instance and exactly the two listeners, whose
    counts sum to the line's own."""
    lines = [line for line in (text or '').splitlines() if line.strip()]
    if not lines:
        return None
    try:
        doc = json.loads(lines[-1])
    except ValueError:
        return None
    if not isinstance(doc, dict) or set(doc) != TRUST_KEYS:
        return None
    if not isinstance(doc['armed'], bool) or not isinstance(doc['barrier'], bool):
        return None
    keys = counter_keys(doc)
    if not counts_ok(doc['counters'], doc['proxied_by_node'], keys):
        return None
    instance, listeners = doc['edge_instance'], doc['by_listener']
    if not isinstance(instance, str) or not isinstance(listeners, dict):
        return None
    if not doc['armed']:
        return doc if instance == '' and listeners == {} else None
    if not instance or set(listeners) != set(LISTENERS):
        return None
    for port in LISTENERS:
        l = listeners[port]
        if not isinstance(l, dict) or set(l) != set(keys) | {'proxied_by_node'}:
            return None
        if not counts_ok({c: l[c] for c in keys}, l['proxied_by_node'], keys):
            return None
    if any(doc['counters'][c] != sum(listeners[p][c] for p in LISTENERS) for c in keys):
        return None
    nodes = set(doc['proxied_by_node']).union(*(listeners[p]['proxied_by_node'] for p in LISTENERS))
    if any(doc['proxied_by_node'].get(n, 0) != sum(listeners[p]['proxied_by_node'].get(n, 0) for p in LISTENERS)
           for n in nodes):
        return None
    return doc


def trust_of(iid, code, stdout, stderr):
    """A target's trust-status answer: the status line (a dict with counters);
    {'armed': False, 'detail': ...} when the box says it is not armed (exit 2),
    which is an observation, not a missing one; or a string saying why there
    is no answer at all (an SSM or parse failure)."""
    if code == 2:
        return {'armed': False, 'detail': f'{iid} is not armed: {one_line(stderr)}'}
    if code != 0:
        return f'{iid}: trust-status failed ({code}): {one_line(stderr)}'
    doc = parse_trust(stdout)
    return doc if doc else f'{iid}: trust-status answered something that is not a status line'


def is_status(s):
    """A full trust-status line (armed or not, with counters)."""
    return isinstance(s, dict) and 'counters' in s


def is_unarmed(s):
    return isinstance(s, dict) and s.get('armed') is False


def first_json(stdout, key):
    """The JSON document in stdout carrying key: the whole output, or one of its lines."""
    try:
        doc = json.loads(stdout)
        if isinstance(doc, dict) and key in doc:
            return doc
    except ValueError:
        pass
    for line in stdout.splitlines():
        try:
            doc = json.loads(line)
        except ValueError:
            continue
        if isinstance(doc, dict) and key in doc:
            return doc
    return None


def find_resource(module, address):
    found = [r for r in module.get('resources') or [] if r.get('address') == address]
    for child in module.get('child_modules') or []:
        found.extend(find_resource(child, address))
    return found


class Cloud:
    """The aws and tofu calls, through the executables on PATH."""

    def __init__(self, profile, region, clock=None):
        self.profile, self.region = profile, region
        self.clock = clock or Clock()

    def aws(self, *args):
        result = subprocess.run(['aws', '--profile', self.profile, '--region', self.region, '--output', 'json', *args],
                                capture_output=True, text=True, timeout=120, stdin=subprocess.DEVNULL)
        if result.returncode != 0:
            raise Refused(f"aws {' '.join(args[:2])} failed: {one_line(result.stderr)}")
        try:
            return json.loads(result.stdout)
        except ValueError:
            raise Refused(f"aws {' '.join(args[:2])} printed no JSON")

    def attributes(self, tg_arn):
        doc = self.aws('elbv2', 'describe-target-group-attributes', '--target-group-arn', tg_arn)
        values = {a.get('Key'): a.get('Value') for a in doc.get('Attributes') or []}
        live = {}
        for attribute, key in LIVE_KEY.items():
            if values.get(key) not in ('true', 'false'):
                raise Refused(f'target group {tg_arn} has no readable {key} ({values.get(key)!r})')
            live[attribute] = values[key] == 'true'
        return live

    def target_group(self, tg_arn, nlb_arn, port):
        groups = self.aws('elbv2', 'describe-target-groups', '--target-group-arns', tg_arn).get('TargetGroups') or []
        if len(groups) != 1 or groups[0].get('TargetGroupArn') != tg_arn:
            raise Refused(f'target group {tg_arn} not found')
        if nlb_arn not in (groups[0].get('LoadBalancerArns') or []):
            raise Refused(f'target group {tg_arn} is not attached to {nlb_arn}')
        if str(groups[0].get('Port')) != port:
            raise Refused(f"target group {tg_arn} listens on port {groups[0].get('Port')}, not {port}")

    def health(self, tg_arn):
        doc = self.aws('elbv2', 'describe-target-health', '--target-group-arn', tg_arn)
        return {d['Target']['Id']: d['TargetHealth']['State'] for d in doc.get('TargetHealthDescriptions') or []}

    def interfaces(self, nlb_arn):
        """[(private address, public address or None)] of the NLB's node interfaces."""
        suffix = nlb_arn.split(':loadbalancer/', 1)[-1]
        if not suffix.startswith('net/'):
            raise Refused(f'{nlb_arn} is not a network load balancer ARN')
        doc = self.aws('ec2', 'describe-network-interfaces', '--filters',
                       json.dumps([{'Name': 'description', 'Values': ['ELB ' + suffix]}]))
        return sorted((n.get('PrivateIpAddress'), (n.get('Association') or {}).get('PublicIp'))
                      for n in doc.get('NetworkInterfaces') or [])

    def send(self, targets, command):
        return self.aws('ssm', 'send-command', '--document-name', 'AWS-RunShellScript',
                        '--comment', 'ppv2-step', '--timeout-seconds', '60', '--instance-ids', *targets,
                        '--parameters', json.dumps({'commands': [command]}))['Command']['CommandId']

    def invocations(self, cid):
        """{instance: (status, response code, stdout, stderr)}, one call for every target."""
        doc = self.aws('ssm', 'list-command-invocations', '--command-id', cid, '--details')
        out = {}
        for inv in doc.get('CommandInvocations') or []:
            plugin = (inv.get('CommandPlugins') or [{}])[0]
            stdout, _, stderr = (plugin.get('Output') or '').partition(SSM_ERROR_MARK)
            out[inv.get('InstanceId')] = (inv.get('Status'), plugin.get('ResponseCode'), stdout, stderr)
        return out

    def ssm(self, targets, command):
        """{instance: (response code, stdout, stderr)}, waiting for every target."""
        cid = self.send(targets, command)
        results, until = {}, self.clock.time() + SSM_BOUND
        while True:
            try:
                for iid, (status, code, stdout, stderr) in self.invocations(cid).items():
                    if iid in targets and status in TERMINAL:
                        results[iid] = (code, stdout, stderr)
            except Refused:
                pass  # not registered yet
            if len(results) == len(targets):
                return results
            if self.clock.time() > until:
                missing = ', '.join(t for t in targets if t not in results)
                raise Refused(f'SSM command {cid} did not finish on {missing}')
            self.clock.sleep(2)

    def trust(self, targets):
        """{instance: trust-status dict, or a string saying why there is none}."""
        return {iid: trust_of(iid, *answer) for iid, answer in self.ssm(targets, TRUST_STATUS).items()}

    def tofu(self, root, *args, tick=None):
        """tick, when given, is called about every TICK seconds while tofu runs
        (the health watch through tofu apply)."""
        # Its own session, so a terminal Ctrl-C reaches only this script, which
        # then stops tofu with SIGINT (never SIGKILL: that can strand a state lock).
        proc = subprocess.Popen(['tofu', f'-chdir={root}', *args], stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                stdin=subprocess.DEVNULL, text=True, start_new_session=True)
        try:
            while True:
                if tick is not None:
                    tick()
                try:
                    out, err = proc.communicate(timeout=None if tick is None else TICK)
                    break
                except subprocess.TimeoutExpired:
                    continue  # retrying communicate loses no output
        except BaseException:
            proc.send_signal(signal.SIGINT)
            try:
                proc.communicate(timeout=120)
            except BaseException:
                proc.kill()
                proc.communicate()
            raise
        return subprocess.CompletedProcess(proc.args, proc.returncode, out, err)


def registered_refusals(health, targets):
    reasons = []
    for iid in targets:
        if iid not in health:
            reasons.append(f'{iid} is not registered')
        elif health[iid] != 'healthy':
            reasons.append(f'{iid} is {health[iid]}')
    for iid in sorted(set(health) - set(targets)):
        reasons.append(f'{iid} is registered but not in the targets')
    return reasons


def load_record(path):
    try:
        doc = json.loads(path.read_text())
    except FileNotFoundError:
        return None
    except ValueError:
        raise Refused(f'{path.name} is not JSON')
    if not isinstance(doc, dict):
        raise Refused(f'{path.name} is not a record')
    return doc


def atomic_write(path, data):
    tmp = path.with_name(f'.{path.name}.{os.getpid()}.tmp')
    try:
        tmp.write_bytes(data)
        os.replace(tmp, path)
    except BaseException:
        remove_quietly(tmp)
        raise


def write_record(path, doc):
    atomic_write(path, (json.dumps(doc, indent=2, sort_keys=True) + '\n').encode())


def remove_quietly(path):
    try:
        path.unlink()
    except FileNotFoundError:
        pass


@contextmanager
def locked(*dirs):
    """Exclusive, non-blocking: a second run refuses rather than waits."""
    handles = []
    try:
        for d in sorted({str(Path(d).resolve()) for d in dirs}):
            path = Path(d) / LOCK_FILE
            handle = open(path, 'a')
            try:
                fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                handle.close()
                raise Refused(f'another ppv2-step run holds {path}')
            handles.append(handle)
        yield
    finally:
        for handle in handles:
            handle.close()


def record_refusal(name, record_dir, nlb_arn):
    record = load_record(record_dir / f'{name}.json')
    if record is None:
        return f'{name}.json is missing from {record_dir}'
    if record.get('passed') is not True:
        return f'{name}.json did not pass'
    if record.get('nlb_arn') != nlb_arn:
        return f"{name}.json is for another load balancer ({record.get('nlb_arn')})"
    if name == 'prereq':
        return None
    if record.get('step') != name:
        return f"{name}.json is a record of {record.get('step')}"
    latest = latest_anchor(record_dir, name, nlb_arn)
    if latest is None or record_anchor(latest) != record_anchor(record):
        return (f"{name}.json is not for its latest apply or reverify (latest {record_anchor(latest or {})}, "
                f"{name}.json {record_anchor(record)})")
    # An apply of that step that started after its evidence and wrote no
    # -applied.json may have changed the attribute: the evidence is stale
    # until a reverify of that step passes.
    intent = intent_pending(record_dir, name)
    if intent and intent.get('nlb_arn') == nlb_arn and (epoch(intent.get('started_at')) or 0) > (epoch(record_anchor(record)) or 0):
        return (f"{name}-intent.json records an apply of {name} started at {intent.get('started_at')}, newer than "
                f"{name}.json; reverify {name} first")
    return None


def record_anchor(record):
    """The moment a record's evidence counts from: its reverify, else its apply."""
    return record.get('verified_at') or record.get('applied_at')


def anchor_kind(record):
    return 'reverify' if record.get('verified_at') else 'apply'


def latest_anchor(record_dir, step, nlb_arn):
    """The later of <step>-applied.json and <step>-verified.json for this NLB, or None."""
    found = [r for r in (load_record(record_dir / f'{step}-applied.json'),
                         load_record(record_dir / f'{step}-verified.json'))
             if r and r.get('nlb_arn') == nlb_arn and record_anchor(r)]
    return max(found, key=lambda r: epoch(record_anchor(r)) or 0) if found else None


def intent_pending(record_dir, step):
    """<step>-intent.json when no apply or reverify record has taken it up yet."""
    intent = load_record(record_dir / f'{step}-intent.json')
    if not intent:
        return None
    for name in (f'{step}-applied.json', f'{step}-verified.json'):
        record = load_record(record_dir / name)
        if record and record.get('intent_started_at') == intent.get('started_at'):
            return None
    return intent


def chain_refusal(step, record_dir, nlb_arn):
    """Every record back to prereq.json: passed, this NLB, bound to its latest apply."""
    name = PREDECESSOR[step]
    while name:
        reason = record_refusal(name, record_dir, nlb_arn)
        if reason:
            return f'step {step} needs {PREDECESSOR[step]} and every step before it: {reason}'
        name = PREDECESSOR.get(name)
    return None


def prereq_for(record_dir, nlb_arn):
    """prereq.json for this NLB, which names its node and public addresses."""
    prereq = load_record(record_dir / 'prereq.json')
    if not prereq or prereq.get('passed') is not True or prereq.get('nlb_arn') != nlb_arn:
        raise Refused(f'convergence needs a passed prereq.json for {nlb_arn} in {record_dir}')
    if not prereq.get('public_addresses') or not prereq.get('sources'):
        raise Refused('prereq.json names no NLB addresses; run prereq again with this version')
    return prereq


def tfvars_shape(doc):
    """Why doc is not the file's shape (both keys, true or false for exactly "80" and "443"), or None."""
    if not isinstance(doc, dict) or set(doc) != set(TFVARS_KEY.values()):
        return f'{TFVARS_FILE} must hold exactly {", ".join(sorted(TFVARS_KEY.values()))}'
    for key in TFVARS_KEY.values():
        values = doc[key]
        if not isinstance(values, dict) or set(values) != {'80', '443'} or not all(isinstance(v, bool) for v in values.values()):
            return f'{TFVARS_FILE} {key} must set true or false for exactly "80" and "443"'
    return None


def tfvars_check(doc, port, live):
    reason = tfvars_shape(doc)
    if reason:
        return reason
    for attribute, key in TFVARS_KEY.items():
        values = doc[key]
        if values[port] != live[attribute]:
            return (f'{TFVARS_FILE} {key}["{port}"] is {norm(values[port])}, which disagrees with the live '
                    f'target group ({norm(live[attribute])}); reconcile it before any step')
    return None


def check_state_address(cloud, args):
    result = cloud.tofu(args.root, 'state', 'show', '-json', args.tg_address)
    if result.returncode != 0:
        raise Refused(f'tofu state show {args.tg_address} failed: {one_line(result.stderr)}')
    doc = first_json(result.stdout, 'values')
    if doc is None:
        raise Refused(f'tofu state show {args.tg_address} printed no state')
    found = find_resource((doc.get('values') or {}).get('root_module') or {}, args.tg_address)
    if len(found) != 1:
        raise Refused(f'tofu state show {args.tg_address} found {len(found)} resources')
    values = found[0].get('values') or {}
    if values.get('arn') != args.tg_arn:
        raise Refused(f"{args.tg_address} has arn {values.get('arn')}, not {args.tg_arn}")
    if str(values.get('port')) != args.port:
        raise Refused(f"{args.tg_address} has port {values.get('port')}, not {args.port}")


def split(text):
    items = [t.strip() for t in (text or '').split(',') if t.strip()]
    if not items or len(set(items)) != len(items):
        raise Refused(f'a comma-separated list without repeats is required, not {text!r}')
    return items


def target_list(text):
    targets = split(text)
    for iid in targets:
        if not INSTANCE_RE.match(iid):
            raise Refused(f'{iid!r} is not an instance id')
    return targets


def groups_of(args):
    """{'80': arn, '443': arn}: both target groups, which every step watches."""
    groups = {'80': args.tg_arn_80, '443': args.tg_arn_443}
    if groups['80'] == groups['443']:
        raise Refused('--tg-arn-80 and --tg-arn-443 name the same target group')
    return groups


def check_groups(cloud, groups, nlb_arn):
    """Each group is attached to the NLB, on its own port."""
    for port in LISTENERS:
        cloud.target_group(groups[port], nlb_arn, port)


def health_refusals(cloud, groups, targets):
    """registered_refusals for every target in both groups, each naming its group."""
    reasons = []
    for port in LISTENERS:
        reasons.extend(f'in the :{port} target group, {r}' for r in registered_refusals(cloud.health(groups[port]), targets))
    return reasons


def pending_intent(record_dir, step):
    intent = intent_pending(record_dir, step)
    if intent:
        return (f' ({step}-intent.json records an apply started at {intent.get("started_at")} that wrote no '
                f'{step}-applied.json; see its tfvars_before, or adopt it with reverify if the live attribute changed)')
    return ''


def collect_baseline(cloud, step, targets):
    """(time, {instance: trust-status or why none}), refused by the step kind's rules:
    A and B need every target armed, B also every barrier down; R refuses nothing."""
    baseline_at = cloud.clock.time()
    try:
        baseline = cloud.trust(targets)
    except Refused as err:
        if step.forward:
            raise
        # Rollback is the safe direction and is most needed when boxes are unwell.
        baseline = {iid: f'trust-status not collected: {err}' for iid in targets}
    if step.forward:
        for iid in targets:
            status = baseline[iid]
            if isinstance(status, str):
                raise Refused(status)
            if not status['armed']:
                raise Refused(status.get('detail') or f'{iid} is not armed')
            # In S0 and S1 no client is trusted, so an A step is allowed behind a
            # barrier: it is the way forward again after an S3 incident (spec 6.5).
            if status['barrier'] and step.attribute == 'preserve_client_ip':
                raise Refused(f'the trust barrier is up on {iid}; no B step while it is up (spec 4.7)')
            # An edge from before the idle counter counts an idle preconnect as
            # timeout, which a B step must keep still: it could never converge.
            if step.attribute == 'preserve_client_ip' and 'idle' not in status['counters']:
                raise Refused(f'{iid} does not report the idle counter: its edge predates it and would count '
                              'idle connections as timeout; roll it to a release with idle before a B step')
    return baseline_at, baseline


def cmd_reverify(args, cloud):
    """A fresh observation window for a step already made: the target group is
    in the step's target state, and its latest evidence failed or is missing
    (or tofu apply failed after it changed the attribute, and this adopts it)."""
    step = STEPS[args.step]
    if step.port != args.port:
        raise Refused(f'step {args.step} is for port {step.port}, not {args.port}')
    record_dir, root = Path(args.record_dir), Path(args.root)
    for d, flag in ((record_dir, '--record-dir'), (root, '--root')):
        if not d.is_dir():
            raise Refused(f'{flag} {d} is not a directory')
    groups = groups_of(args)
    args.tg_arn = groups[args.port]
    targets = target_list(args.targets)
    paths = split(args.probe_records)
    with locked(root, record_dir):
        check_state_address(cloud, args)
        check_groups(cloud, groups, args.nlb_arn)
        live = cloud.attributes(args.tg_arn)
        state = state_of(live['preserve_client_ip'], live['proxy_protocol_v2'])
        if state != step.target:
            raise Refused(f'reverify {args.step}: the target group is in {state}, not {step.target}; '
                          'reverify only observes a step already made')
        reason = chain_refusal(args.step, record_dir, args.nlb_arn)
        if reason:
            raise Refused(reason)
        public = prereq_for(record_dir, args.nlb_arn)['public_addresses']
        if len(paths) != len(public):
            raise Refused(f'--probe-records needs one record per NLB address ({len(public)}: {", ".join(public)})')
        made = {'nlb_arn': args.nlb_arn, 'port': args.port, 'tg_arn': args.tg_arn, 'step': args.step}
        intent = intent_pending(record_dir, args.step)
        if intent and any(intent.get(k) != v for k, v in made.items()):
            raise Refused(f'{args.step}-intent.json is not for this step and target group; reconcile it by hand')
        # What the step was made with: its apply, an earlier reverify (which may
        # itself have adopted an intent), or a pending intent. The latest is the basis.
        basis = {}
        for kind, record in (('applied', load_record(record_dir / f'{args.step}-applied.json')),
                             ('verified', load_record(record_dir / f'{args.step}-verified.json')),
                             ('intent', intent)):
            if record and all(record.get(k) == v for k, v in made.items()):
                basis[kind] = record
        if not basis:
            raise Refused(f'nothing to reverify: no {args.step}-applied.json, {args.step}-verified.json or '
                          f'{args.step}-intent.json for this target group')
        when = lambda r: epoch(r.get('started_at') if r is intent else record_anchor(r)) or 0
        latest = max(basis.values(), key=when)
        # The step's targets are the ones it was made with; none may leave it unobserved.
        made_with = latest.get('targets')
        if not made_with:
            raise Refused(f'the latest record of {args.step} names no targets; reverify cannot tell what to observe')
        if sorted(targets) != sorted(made_with):
            raise Refused(f"--targets must be the step's targets ({', '.join(made_with)}); a target cannot leave "
                          'a step before it converges')
        # A trust-violation signal anywhere in this step's evidence is S3 on some
        # node (spec 6.4): in a verdict, its history, or any saved poll of any
        # run of the step, including an interrupted one that wrote no verdict.
        prior = load_record(record_dir / f'{args.step}.json') or {}
        signals = [f'{args.step}.json' for h in [prior] + list(prior.get('history') or []) if h.get('s3_signal')]
        signals += [f"{args.step}-polls.jsonl at {e.get('at')}: {'; '.join(e.get('s3_reasons') or [])}"
                    for e in logged_s3_signals(record_dir / f'{args.step}-polls.jsonl')]
        if signals and not args.incident_cleared:
            raise Refused(f'{args.step} has an S3 signal (marker_trusted or no_client_refused moved): '
                          f'{signals[0]}; run the S3 incident procedure (runbook) first, then reverify with '
                          '--incident-cleared')
        applied = basis.get('applied')
        try:
            doc = json.loads((root / TFVARS_FILE).read_bytes())
        except (OSError, ValueError) as err:
            raise Refused(f'cannot read {root / TFVARS_FILE}: {err}')
        reason = tfvars_check(doc, args.port, live)
        if reason:
            raise Refused(reason)
        reasons = health_refusals(cloud, groups, targets)
        if reasons:
            raise Refused('every target must be registered and healthy in both target groups: ' + '; '.join(reasons))
        baseline_at, baseline = collect_baseline(cloud, step, targets)
        verified_at = cloud.clock.time()
        verified = {
            'nlb_arn': args.nlb_arn, 'port': args.port, 'step': args.step, 'tg_arn': args.tg_arn, 'tg_arns': groups,
            'polls_anchor': iso(verified_at), 'health_from': iso(verified_at),
            'tg_address': args.tg_address, 'targets': targets, 'from': step.source, 'to': step.target,
            'baseline': baseline, 'baseline_at': iso(baseline_at), 'verified_at': iso(verified_at),
            'applied_at': (applied or {}).get('applied_at'),
            'intent_started_at': intent['started_at'] if intent else latest.get('intent_started_at'),
            'adopted_intent': bool(intent) or bool(latest.get('adopted_intent')),
            'incident_cleared': bool(signals) and args.incident_cleared}
        write_record(record_dir / f'{args.step}-verified.json', verified)
        print(f'{args.step} reverify started at {iso(verified_at)}'
              f"{' (adopting ' + args.step + '-intent.json)' if intent else ''}: the target group is in {step.target}.")
        print(f'Converging: start the probes on {len(paths)} NLB addresses now; waiting for {", ".join(paths)}.')
        return converge(cloud, record_dir, verified, paths, args.timeout)


def cmd_apply(args, cloud):
    step = STEPS[args.step]
    if step.port != args.port:
        raise Refused(f'step {args.step} is for port {step.port}, not {args.port}')
    record_dir, root = Path(args.record_dir), Path(args.root)
    for d, flag in ((record_dir, '--record-dir'), (root, '--root')):
        if not d.is_dir():
            raise Refused(f'{flag} {d} is not a directory')
    groups = groups_of(args)
    args.tg_arn = groups[args.port]
    targets = target_list(args.targets)
    paths = split(args.probe_records) if args.probe_records else None
    if step.forward and not paths:
        raise Refused(f'forward step {args.step} needs --probe-records, one per NLB address: apply goes on into convergence')
    with locked(root, record_dir):
        # Before anything else: the address names the target group we were given.
        check_state_address(cloud, args)
        check_groups(cloud, groups, args.nlb_arn)
        live = cloud.attributes(args.tg_arn)
        reason = step_refusal(args.step, live)
        if reason:
            raise Refused(reason + pending_intent(record_dir, args.step))
        reason = chain_refusal(args.step, record_dir, args.nlb_arn)
        if reason:
            raise Refused(reason)
        if paths:
            public = prereq_for(record_dir, args.nlb_arn)['public_addresses']
            if len(paths) != len(public):
                raise Refused(f'--probe-records needs one record per NLB address ({len(public)}: {", ".join(public)})')
        reasons = health_refusals(cloud, groups, targets)
        if step.forward and reasons:
            raise Refused('every target must be registered and healthy in both target groups: ' + '; '.join(reasons))
        baseline_at, baseline = collect_baseline(cloud, step, targets)
        tfvars = root / TFVARS_FILE
        try:
            original = tfvars.read_bytes()
            doc = json.loads(original)
        except (OSError, ValueError) as err:
            raise Refused(f'cannot read {tfvars}: {err}')
        reason = tfvars_check(doc, args.port, live)
        if reason:
            raise Refused(reason + pending_intent(record_dir, args.step))
        doc[TFVARS_KEY[step.attribute]][args.port] = step.value
        edited = (json.dumps(doc, indent=2) + '\n').encode()
        planfile = f'.ppv2-{args.step}-{os.getpid()}-{secrets.token_hex(4)}.tfplan'
        intent_path = record_dir / f'{args.step}-intent.json'
        PHASE['name'] = 'pre-apply'
        try:
            atomic_write(tfvars, edited)
            result = cloud.tofu(root, 'plan', '-input=false', '-lock=true', f'-target={args.tg_address}',
                                f'-out={planfile}')
            if result.returncode != 0:
                raise Refused(f'tofu plan failed: {one_line(result.stderr)[-2000:]}')
            shown = cloud.tofu(root, 'show', '-json', planfile)
            if shown.returncode != 0:
                raise Refused(f'tofu show failed: {one_line(shown.stderr)}')
            plan = first_json(shown.stdout, 'resource_changes')
            reason = plan_refusal(plan, args.tg_address, step.attribute, live[step.attribute], step.value)
            if reason:
                raise Refused(reason)
            intent = {'step': args.step, 'nlb_arn': args.nlb_arn, 'port': args.port, 'tg_arn': args.tg_arn, 'tg_arns': groups,
                      'tg_address': args.tg_address, 'attribute': step.attribute, 'before': live[step.attribute],
                      'after': step.value, 'from': step.source, 'to': step.target, 'started_at': iso(cloud.clock.time()),
                      'planfile': planfile, 'tfvars_before': original.decode(), 'tfvars_after': edited.decode(),
                      'targets': targets, 'baseline': baseline, 'baseline_at': iso(baseline_at)}
            write_record(intent_path, intent)
            PHASE['name'] = 'apply'
        except BaseException as err:
            PHASE['name'] = 'restore'  # a second signal must not cut the restore short
            try:
                restore(tfvars, original)
                remove_quietly(root / planfile)
            finally:
                PHASE['name'] = 'idle'
            if isinstance(err, Interrupted):
                raise Interrupted(f'{err} before tofu apply; {TFVARS_FILE} restored; nothing applied') from None
            raise
        # From here the file keeps the new value and the intent stays: once tofu
        # apply has started the attribute may have changed, and a file put back
        # would ask the next ordinary plan to undo it.
        # Both groups' health from here (just after the intent's started_at,
        # before tofu apply starts) to the verdict, every poll logged under the
        # intent's started_at so a resume after any interruption reads them.
        log = PollLog(record_dir / f'{args.step}-polls.jsonl', intent['started_at'])
        watch = HealthWatch(cloud, log, groups)
        try:
            watch.due()
            result = cloud.tofu(root, 'apply', '-input=false', planfile, tick=watch.due)
        finally:
            PHASE['name'] = 'idle'
            remove_quietly(root / planfile)
        applied_at = cloud.clock.time()
        if result.returncode != 0:
            raise Refused(
                f'tofu apply of {args.step} failed after it started. {TFVARS_FILE} keeps {step.attribute}='
                f'{norm(step.value)} and {intent_path.name} records the attempt; no {args.step}-applied.json was '
                f'written. Read the live attributes now: in {step.target}, the change happened; still in '
                f'{step.source}, put {TFVARS_FILE} back from the intent\'s tfvars_before before any other plan. '
                f'tofu: {one_line(result.stderr)[-1500:]}')
        supersede(record_dir, SUPERSEDES.get(args.step), iso(applied_at))
        applied = {
            'nlb_arn': args.nlb_arn, 'port': args.port, 'step': args.step, 'applied_at': iso(applied_at),
            'tg_arn': args.tg_arn, 'tg_arns': groups, 'polls_anchor': intent['started_at'],
            'health_from': intent['started_at'], 'tg_address': args.tg_address, 'targets': targets,
            'from': step.source, 'to': step.target, 'baseline': baseline, 'baseline_at': iso(baseline_at),
            'intent_started_at': intent['started_at']}
        write_record(record_dir / f'{args.step}-applied.json', applied)
        print(f'{args.step} applied to {args.tg_address} at {iso(applied_at)}: {step.source} to {step.target}.')
        if PHASE['pending']:
            raise Interrupted(f"{PHASE['pending']} during tofu apply; {args.step} is applied; resume with converge")
        if not paths:
            return 0
        print(f'Converging: start the probes on {len(paths)} NLB addresses now; waiting for {", ".join(paths)}.')
        return converge(cloud, record_dir, applied, paths, args.timeout, watch=watch)


def restore(path, original):
    try:
        if path.read_bytes() == original:
            return
    except OSError:
        pass
    atomic_write(path, original)


def supersede(record_dir, forward, applied_at):
    if not forward:
        return
    stamp = re.sub(r'[^0-9]', '', applied_at)
    for name in (f'{forward}.json', f'{forward}-applied.json', f'{forward}-verified.json', f'{forward}-intent.json'):
        path = record_dir / name
        if path.exists():
            os.replace(path, record_dir / name.replace('.json', f'.superseded-{stamp}.json'))


class PollLog:
    """Every observation for one apply or reverify (its anchor), appended as it
    is made, so an interrupted run's polls (and any failure they saw) survive
    into a resume."""

    def __init__(self, path, anchor):
        self.path, self.anchor = path, anchor

    def read(self):
        try:
            lines = self.path.read_text().splitlines()
        except FileNotFoundError:
            return []
        out = []
        for line in lines:
            try:
                entry = json.loads(line)
            except ValueError:
                continue  # a line cut short by a kill
            if entry.get('anchor') == self.anchor:
                out.append(entry)
        return out

    def add(self, entry):
        entry = dict(entry, anchor=self.anchor)
        with open(self.path, 'a') as f:
            f.write(json.dumps(entry, sort_keys=True) + '\n')
            f.flush()
            os.fsync(f.fileno())
        return entry


class HealthWatch:
    """Both target groups' health every HEALTH_EVERY seconds (spec 6.4: every
    target healthy in both groups from the start of the step until its record
    is written), each poll logged as it is made. A poll that fails is logged
    as an error, which leaves a gap the verdict refuses; it never raises."""

    def __init__(self, cloud, log, groups):
        self.cloud, self.log, self.groups = cloud, log, groups
        self.next = cloud.clock.time()

    def poll(self):
        for port in LISTENERS:
            t = self.cloud.clock.time()
            entry = {'kind': 'health', 'port': port, 'tg_arn': self.groups[port], 'at': iso(t)}
            try:
                entry['health'] = self.cloud.health(self.groups[port])
            except Refused as err:
                entry['error'] = str(err)
            except Exception as err:  # an observation missed, not a crash mid-apply
                entry['error'] = f'{type(err).__name__}: {one_line(err)}'
            self.log.add(entry)

    def due(self):
        """Health keeps its own 10 s schedule through every wait, until the record is written."""
        now = self.cloud.clock.time()
        if now >= self.next:
            self.poll()
            self.next = now + HEALTH_EVERY


class TrustJob:
    """One trust-status poll that does not block the health schedule."""

    def __init__(self, cloud, targets):
        self.cloud, self.targets = cloud, targets
        self.started = cloud.clock.time()
        self.results, self.error = {}, None
        try:
            self.cid = cloud.send(targets, TRUST_STATUS)
        except Refused as err:
            self.cid, self.error = None, str(err)

    def check(self):
        """True once every target answered (or the poll cannot go on)."""
        if self.cid is None:
            return True
        try:
            for iid, (status, code, stdout, stderr) in self.cloud.invocations(self.cid).items():
                if iid in self.targets and status in TERMINAL and iid not in self.results:
                    self.results[iid] = trust_of(iid, code, stdout, stderr)
        except Refused:
            pass
        return len(self.results) == len(self.targets) or self.cloud.clock.time() - self.started > SSM_BOUND

    def entry(self):
        status = {iid: self.results.get(iid, self.error or f'{iid}: no trust-status within {SSM_BOUND:g} s')
                  for iid in self.targets}
        return {'kind': 'trust', 'at': iso(self.started), 'done_at': iso(self.cloud.clock.time()), 'status': status}


def load_probes(paths):
    docs = []
    for path in paths:
        try:
            doc = json.loads(Path(path).read_text())
            docs.append((str(path), doc if isinstance(doc, dict) else None))
        except (OSError, ValueError):
            docs.append((str(path), None))
    return docs


def probes_ready(paths, clock):
    """Every record is in, and the clock is past every probe's finish."""
    docs = load_probes(paths)
    if any(doc is None for _, doc in docs):
        return False
    finishes = [epoch(doc.get('finished_at')) for _, doc in docs]
    return all(f is None or clock.time() >= f for f in finishes)


def converge(cloud, record_dir, applied, paths, timeout, watch=None):
    """Polls until the probe records are in, then writes <step>.json. Returns the exit code.
    watch is apply's HealthWatch, kept on its schedule; a resume makes its own."""
    step, clock = applied['step'], cloud.clock
    prereq = prereq_for(record_dir, applied['nlb_arn'])
    if len(paths) != len(prereq['public_addresses']):
        raise Refused(f"converge needs one probe record per NLB address ({len(prereq['public_addresses'])}: "
                      f"{', '.join(prereq['public_addresses'])})")
    anchor = record_anchor(applied)
    prior = load_record(record_dir / f'{step}.json')
    if prior and record_anchor(prior) == anchor and prior.get('passed') is True:
        raise Refused(f'{step}.json already passed for the {anchor_kind(applied)} at {anchor}; nothing to resume')
    groups = applied.get('tg_arns') or {}
    if set(groups) != set(LISTENERS) or groups.get(applied['port']) != applied['tg_arn']:
        raise Refused(f"the {anchor_kind(applied)} record of {step} does not name both target groups; "
                      'reverify the step with this version')
    log = PollLog(record_dir / f'{step}-polls.jsonl', applied.get('polls_anchor') or anchor)
    targets = applied['targets']
    watch = watch or HealthWatch(cloud, log, groups)

    def poll_state():
        t = clock.time()
        try:
            live = cloud.attributes(applied['tg_arn'])
            log.add({'kind': 'state', 'at': iso(t), 'state': state_of(live['preserve_client_ip'], live['proxy_protocol_v2'])})
        except Refused as err:
            log.add({'kind': 'state', 'at': iso(t), 'error': str(err)})

    deadline = clock.time() + timeout
    health_due = watch.due

    def log_trust(job):
        """Logs a trust poll with any S3 signal it shows against this run's
        baseline, as it is observed, so no later run can miss it."""
        entry = job.entry()
        found = s3_reasons(entry['status'], applied.get('baseline') or {})
        return log.add(dict(entry, s3_signal=bool(found), s3_reasons=found))

    next_trust = clock.time()
    job = None
    try:
        while True:
            health_due()
            if job is None and clock.time() >= next_trust:
                job = TrustJob(cloud, targets)
            if job is not None and job.check():
                log_trust(job)
                next_trust, job = job.started + TRUST_EVERY, None
            if probes_ready(paths, clock) or clock.time() >= deadline:
                break
            clock.sleep(TICK)
        # The last look, after the probes finished: the counters (retried while
        # SSM gives no answer, since this one is required) and the target group's
        # state, with health still on its schedule, then health once more.
        for _ in range(3):
            job = TrustJob(cloud, targets)
            while not job.check():
                health_due()
                clock.sleep(TICK)
            entry = log_trust(job)
            if not any(isinstance(s, str) for s in entry['status'].values()):
                break
            health_due()
        poll_state()
        watch.poll()
    except Interrupted as err:
        raise Interrupted(f'{err} during convergence of {step}; no verdict written; the polls so far are kept in '
                          f'{log.path.name}; resume with converge')
    published = clock.time()
    reasons, summary = evaluate(step, applied, log.read(), load_probes(paths), prereq, prior, published)
    passed = not reasons
    # Earlier verdicts for this step (earlier applies or reverifies) are kept,
    # never cleared; only this anchor's full window decides `passed`.
    history = list((prior or {}).get('history') or [])
    if prior and record_anchor(prior) != anchor:
        history.append({k: prior.get(k) for k in ('applied_at', 'verified_at', 'converged_at', 'passed', 'reasons',
                                                   's3_signal')})
    record = dict(summary, nlb_arn=applied['nlb_arn'], port=applied['port'], step=step, tg_arn=applied['tg_arn'],
                  applied_at=applied.get('applied_at'), verified_at=applied.get('verified_at'),
                  converged_at=iso(clock.time()), passed=passed, reasons=reasons, history=history,
                  targets=targets, polls=log.path.name, tg_arns=groups,
                  proxied_scope=f"B steps converge on by_listener[{applied['port']}].proxied_by_node: the changed port only")
    write_record(record_dir / f'{step}.json', record)
    if passed:
        print(f'{step} converged; {step}.json passed')
        return 0
    for reason in reasons:
        print(f'not converged: {reason}', file=sys.stderr)
    return 1


def probe_findings(docs, applied, step, public):
    """(reasons, summaries, window) for the probe records against the apply and the NLB."""
    reasons, summaries, starts, finishes, addresses = [], [], [], [], []
    expect = PROBE_EXPECT[step[0]]
    applied_at = epoch(record_anchor(applied))
    kind = anchor_kind(applied)
    for path, doc in docs:
        name = Path(path).name
        if doc is None:
            reasons.append(f'probe record {name} did not arrive or is not JSON')
            continue
        addresses.append(doc.get('nlb_ip'))
        if doc.get('nlb_ip') not in public:
            reasons.append(f"probe record {name} names {doc.get('nlb_ip')}, which is not an address of this NLB "
                           f"({', '.join(public)})")
        if str(doc.get('port')) != applied['port']:
            reasons.append(f"probe record {name} is for port {doc.get('port')}, not {applied['port']}")
        if doc.get('expect') != expect:
            reasons.append(f"probe record {name} expected {doc.get('expect')}; step {step} needs {expect}")
        started, finished = epoch(doc.get('started_at')), epoch(doc.get('finished_at'))
        # Strict, no clock tolerance: in a B step S1 and S2 answer alike, so an
        # attempt from before the change could otherwise count as evidence.
        if started is None or started <= applied_at:
            reasons.append(f"probe record {name} started before the {kind} ({doc.get('started_at')})")
        if finished is None or (started is not None and finished < started):
            reasons.append(f"probe record {name} has no usable finished_at ({doc.get('finished_at')})")
        if started is not None:
            starts.append(started)
        if finished is not None:
            finishes.append(finished)
        if doc.get('passed') is not True:
            reasons.append(f"probe record {name} did not pass: {doc.get('reason')}")
        summaries.append({'record': path, 'nlb_ip': doc.get('nlb_ip'), 'port': doc.get('port'),
                          'started_at': doc.get('started_at'), 'finished_at': doc.get('finished_at'),
                          'passed': doc.get('passed'), 'attempts': len(doc.get('attempts') or []),
                          'propagation_s': propagation(doc, applied_at)})
    for address in sorted(set(public) - set(addresses)):
        reasons.append(f'no probe record covers NLB address {address}; the records must cover both NLB addresses')
    if len(addresses) != len(set(addresses)):
        reasons.append(f'two probe records name the same address; the records must cover both NLB addresses')
    window = (min(starts), max(finishes)) if starts and finishes else None
    return reasons, summaries, window


def propagation(doc, applied_at):
    """Seconds from the apply to the start of the final run of matching attempts."""
    start = None
    for attempt in doc.get('attempts') or []:
        if attempt.get('verdict') == 'match':
            start = start or attempt
        else:
            start = None
    t = epoch(start.get('at')) if start else None
    return round(t - applied_at, 3) if t is not None and applied_at is not None else None


def coverage_reasons(times, window, gap, what):
    """The observations in times must start before the window, end after it, and
    (with gap) never leave more than gap seconds unobserved inside it."""
    if window is None:
        return []
    start, end = window
    times = sorted(times)
    # The window is in the probe host's clock, the observations in this host's.
    before = [t for t in times if t <= start + CLOCK_TOLERANCE]
    after = [t for t in times if t >= end - CLOCK_TOLERANCE]
    reasons = []
    if not before:
        reasons.append(f'{what} was not observed before the earliest probe started ({iso(start)}, '
                       f'{CLOCK_TOLERANCE:g} s clock tolerance)')
    if not after:
        reasons.append(f'{what} was not observed after the latest probe finished ({iso(end)}, '
                       f'{CLOCK_TOLERANCE:g} s clock tolerance)')
    if gap is not None and before and after:
        span = [t for t in times if before[-1] <= t <= after[0]]
        for a, b in zip(span, span[1:]):
            if b - a > gap:
                reasons.append(f'{what} was not observed for {b - a:.0f} s, from {iso(a)} to {iso(b)} '
                               f'(at most {gap:g} s allowed)')
    return reasons


S3_COUNTERS = ('marker_trusted', 'no_client_refused')


def s3_reasons(status, baseline):
    """The S3 signals (spec 6.4) in one poll's statuses against a run's baseline."""
    found = []
    for iid, s in status.items():
        base = baseline.get(iid)
        if is_status(s) and is_status(base):
            for counter in S3_COUNTERS:
                if s['counters'][counter] > base['counters'][counter]:
                    found.append(f"{iid}: {counter} moved from {base['counters'][counter]} to {s['counters'][counter]}")
    return found


def logged_s3_signals(path):
    """Every saved trust poll with an S3 signal, for any anchor, verdict written or not."""
    try:
        lines = path.read_text().splitlines()
    except FileNotFoundError:
        return []
    out = []
    for line in lines:
        try:
            entry = json.loads(line)
        except ValueError:
            continue
        if entry.get('kind') == 'trust' and entry.get('s3_signal'):
            out.append(entry)
    return out


def continuous_reasons(times, start, end, gap, what, start_label):
    """Observations (this host's clock) from start to end, never more than gap apart."""
    points = sorted(t for t in times if start <= t <= end)
    reasons = []
    edges = [start] + points + [end]
    for i, (a, b) in enumerate(zip(edges, edges[1:])):
        if b - a > gap:
            if i == 0:
                reasons.append(f'{what} was not observed for {b - a:.0f} s after the {start_label} at {iso(a)} '
                               f'(at most {gap:g} s allowed)')
            elif i == len(edges) - 2:
                reasons.append(f'{what} was not observed in the last {b - a:.0f} s before the record was written '
                               f'(from {iso(a)}; at most {gap:g} s allowed)')
            else:
                reasons.append(f'{what} was not observed for {b - a:.0f} s, from {iso(a)} to {iso(b)} '
                               f'(at most {gap:g} s allowed)')
    return reasons


def counts_of(status):
    """Every count in a status line that only rises while one edge runs: the
    sums, each listener's, and each node's proxied count, sum and per listener."""
    keys = counter_keys(status)
    out = {(None, c): status['counters'][c] for c in keys}
    out.update({(None, 'node ' + n): v for n, v in status['proxied_by_node'].items()})
    for port, listener in (status.get('by_listener') or {}).items():
        out.update({(port, c): listener[c] for c in keys})
        out.update({(port, 'node ' + n): v for n, v in listener['proxied_by_node'].items()})
    return out


def restart_reasons(iid, before, now, since):
    """The edge restarted between two status lines: another edge_instance, or
    any count lower than before (a reset to zero that has not caught up)."""
    if before.get('edge_instance') != now.get('edge_instance'):
        return [f"{iid}: edge_instance changed from {before.get('edge_instance')} to {now.get('edge_instance')} "
                f'since {since}: the edge restarted during the step']
    reasons, got = [], counts_of(now)
    for (port, name), was in counts_of(before).items():
        if got.get((port, name), 0) < was:
            label = f'proxied from {name}' if name.startswith('node ') else name
            where = '' if port is None else f' on :{port}'
            reasons.append(f'{iid}: {label}{where} fell from {was} to {got.get((port, name), 0)} since {since}: '
                           'the edge restarted during the step')
    return reasons


def trust_findings(status, base, prev, iid, step):
    """One poll's findings for one target, against the run's baseline and the
    target's previous status line in this run (prev: (at, status) or None)."""
    if isinstance(status, str):
        return []  # no answer at all (SSM): not an observation; the final poll must have one
    reasons = []
    # A box that says it is not armed, at any poll, fails A and B steps; only
    # reverse steps keep their exception (rollback is the safe direction).
    if not status['armed'] and not step.startswith('R'):
        reasons.append(status.get('detail') or f'{iid} is not armed')
    if status.get('barrier') and step.startswith('B'):
        reasons.append(f'{iid}: barrier is up')
    if not is_status(status):
        return reasons
    if prev is not None:
        reasons.extend(restart_reasons(iid, prev[1], status, f'the poll at {prev[0]}'))
    if not is_status(base):
        return reasons + [f'{iid}: the apply recorded no baseline ({base})']
    reasons.extend(restart_reasons(iid, base, status, 'the baseline'))
    port = STEPS[step].port
    was_l, now_l = listener_of(base, port), listener_of(status, port)
    for counter in STILL:
        if status['counters'][counter] > base['counters'][counter]:
            reasons.append(f"{iid}: {counter} moved from {base['counters'][counter]} to {status['counters'][counter]}")
        if was_l and now_l and now_l[counter] > was_l[counter]:
            reasons.append(f'{iid}: {counter} on :{port}, the changed port, moved from {was_l[counter]} to {now_l[counter]}')
    return reasons


def listener_of(status, port):
    """A status line's counts for one listener; None for a line without it (not armed)."""
    return (status.get('by_listener') or {}).get(port)


def evaluate(step, applied, polls, docs, prereq, prior, published):
    """(reasons, summary): the whole verdict, from the apply, every poll and the probe
    records, for a record written at `published`."""
    reasons = []
    if prior and record_anchor(prior) == record_anchor(applied) and prior.get('passed') is False:
        reasons.extend(r if r.startswith('earlier run: ') else f'earlier run: {r}' for r in prior.get('reasons') or [])
    targets, baseline = applied['targets'], applied.get('baseline') or {}
    if set(baseline) != set(targets):
        reasons.append(f'the apply recorded baselines for {", ".join(sorted(baseline))}, not {", ".join(targets)}')
    probe_reasons, probes, window = probe_findings(docs, applied, step, prereq['public_addresses'])
    reasons.extend(probe_reasons)
    health = [p for p in polls if p['kind'] == 'health']
    trust = sorted((p for p in polls if p['kind'] == 'trust'), key=lambda p: p['at'])
    states = [p for p in polls if p['kind'] == 'state']
    # Both target groups, every target healthy at every poll and observed all
    # along, from the start of the step (the intent's started_at, before tofu
    # apply; or the reverify) until this record (spec 6.4).
    start = epoch(applied.get('health_from') or record_anchor(applied))
    groups = applied.get('tg_arns') or {}
    for port in LISTENERS:
        mine = [p for p in health if p.get('port') == port and p.get('tg_arn') == groups.get(port)]
        for poll in mine:
            if 'health' in poll:
                reasons.extend(f"health poll of the :{port} target group at {poll['at']}: {r}"
                               for r in registered_refusals(poll['health'], targets))
        times = [epoch(p['at']) for p in mine if 'health' in p]
        what = f'target health in the :{port} target group'
        reasons.extend(coverage_reasons(times, window, HEALTH_GAP_MAX, what))
        if start is not None:
            reasons.extend(continuous_reasons(times, start, published, HEALTH_GAP_MAX, what, anchor_kind(applied)))
    # Every poll against the baseline and against the target's previous poll:
    # an edge restart (another edge_instance, or a count that fell) fails the step.
    prev = {}
    for poll in trust:
        for iid in targets:
            status = poll['status'].get(iid, '')
            for r in trust_findings(status, baseline.get(iid), prev.get(iid), iid, step):
                reasons.append(f"trust poll at {poll['at']}: {r}")
            if is_status(status):
                prev[iid] = (poll['at'], status)
    complete = [p for p in trust if all(is_status(p['status'].get(i)) for i in targets)]
    trust_times = [epoch(p['at']) for p in complete]
    if all(is_status(baseline.get(i)) for i in targets) and applied.get('baseline_at'):
        trust_times.append(epoch(applied['baseline_at']))
    reasons.extend(coverage_reasons(trust_times, window, None, 'trust-status on every target'))
    final = max(trust, key=lambda p: p['at']) if trust else None
    if final is None:
        reasons.append('no trust-status poll was made')
    else:
        reasons.extend(f'final trust poll: {s}' for s in final['status'].values() if isinstance(s, str))
    if step.startswith('B') and final is not None:
        # The changed port's own listener: after B80, :80 traffic must not
        # stand in for a B443 that has not converged.
        port = STEPS[step].port
        for iid in targets:
            status, base = final['status'].get(iid), baseline.get(iid)
            if not is_status(status) or not is_status(base):
                continue
            if not listener_of(base, port) or not listener_of(status, port):
                reasons.append(f'{iid}: no :{port} listener counts to converge on')
                continue
            was_by, now_by = listener_of(base, port)['proxied_by_node'], listener_of(status, port)['proxied_by_node']
            for node in prereq['sources']:
                was, now = was_by.get(node, 0), now_by.get(node, 0)
                if now <= was:
                    reasons.append(f'{iid}: proxied on :{port} from node {node} did not rise ({was} to {now})')
    last_state = max(states, key=lambda p: p['at']) if states else None
    if last_state is None or 'state' not in last_state:
        reasons.append(f"the target group's state was not read: {(last_state or {}).get('error')}")
    elif last_state['state'] != STEPS[step].target:
        reasons.append(f"the target group is in {last_state['state']}, not {STEPS[step].target}")
    unique = list(dict.fromkeys(reasons))
    # A rise of either is S3 on some node (spec 6.4): a reverify then needs the
    # incident procedure first. Earlier runs' signals carry forward.
    s3_signal = any(re.search(r': (marker_trusted|no_client_refused) moved ', r) for r in unique)
    summary = {'s3_signal': s3_signal, 'probes': probes, 'health_polls': len(health), 'trust_polls': len(trust),
               'health_from': applied.get('health_from') or record_anchor(applied),
               'window': [iso(window[0]), iso(window[1])] if window else None,
               'clock_tolerance_s': CLOCK_TOLERANCE,
               'clock_tolerance': 'span checks only: probe-host times against this host\'s polls; '
                                  'the probe-after-anchor check is strict'}
    return unique, summary


def cmd_converge(args, cloud):
    record_dir = Path(args.record_dir)
    paths = split(args.probe_records)
    targets = target_list(args.targets)
    groups = groups_of(args)
    with locked(record_dir):
        # The latest of the step's apply and reverify: that is what a resume continues.
        candidates = [r for r in (load_record(record_dir / f'{args.step}-applied.json'),
                                  load_record(record_dir / f'{args.step}-verified.json')) if r and record_anchor(r)]
        applied = max(candidates, key=lambda r: epoch(record_anchor(r)) or 0) if candidates else None
        if applied is None:
            raise Refused(f'no {args.step}-applied.json or {args.step}-verified.json in {record_dir}; run apply first')
        if applied.get('step') != args.step or applied.get('tg_arns') != groups:
            raise Refused(f'{args.step}-applied.json is for {applied.get("step")} on {applied.get("tg_arns")}')
        if sorted(targets) != sorted(applied.get('targets') or []):
            raise Refused(f"--targets must be the apply's targets ({', '.join(applied.get('targets') or [])}); "
                          'a target cannot leave a step before it converges')
        return converge(cloud, record_dir, applied, paths, args.timeout)


def cmd_prereq(args, cloud):
    record_dir = Path(args.record_dir)
    if not record_dir.is_dir():
        raise Refused(f'--record-dir {record_dir} is not a directory')
    targets = target_list(args.targets)
    sources = sorted(split(args.sources))
    with locked(record_dir):
        reasons, groups = [], {}
        nodes = cloud.interfaces(args.nlb_arn)
        private = sorted(p for p, _ in nodes if p)
        public = sorted(a for _, a in nodes if a)
        if not nodes:
            reasons.append(f'no network interfaces found for {args.nlb_arn}')
        if any(a is None for _, a in nodes):
            reasons.append('an NLB interface has no public address; the probes need one per node')
        if sources != private:
            reasons.append(f"--sources {','.join(sources)} are not the NLB's node addresses ({','.join(private)})")
        for port, tg_arn in (('80', args.tg_arn_80), ('443', args.tg_arn_443)):
            try:
                cloud.target_group(tg_arn, args.nlb_arn, port)
                live = cloud.attributes(tg_arn)
                state = state_of(live['preserve_client_ip'], live['proxy_protocol_v2'])
                groups[port] = {'tg_arn': tg_arn, 'state': state}
                if state != 'S0':
                    reasons.append(f'target group {tg_arn} is in {state}, not S0')
                reasons.extend(f'{tg_arn}: {r}' for r in registered_refusals(cloud.health(tg_arn), targets))
            except Refused as err:
                reasons.append(str(err))
        status = cloud.trust(targets)
        for iid in targets:
            s = status[iid]
            if isinstance(s, str):
                reasons.append(s)
            elif not s['armed']:
                reasons.append(f'{iid} is not armed')
            elif s['barrier']:
                reasons.append(f'the trust barrier is up on {iid}')
        lines = {}
        for iid, (code, stdout, _) in cloud.ssm(targets, JOURNAL).items():
            match = ARMED_RE.search(stdout or '')
            lines[iid] = stdout.strip()
            if code != 0 or not match:
                reasons.append(f'{iid}: no armed line in the carlos-edge journal')
            elif sorted(match.group(1).split(',')) != private:
                reasons.append(f"{iid} trusts {match.group(1)}, not the NLB's node addresses {','.join(private)}")
        # On a box with the guard installed, both slots an old guard binary
        # can run must report the feature (GUARD_SLOTS).
        guards = {}
        for iid, (code, stdout, stderr) in cloud.ssm(targets, GUARD_CHECK).items():
            guards[iid] = one_line(stdout or stderr)[:600]
            reasons.extend(guard_refusals(iid, code, stdout, stderr))
        alarms = cloud.aws('cloudwatch', 'describe-alarms', '--alarm-names', args.alarm).get('MetricAlarms') or []
        alarm = [a for a in alarms if a.get('AlarmName') == args.alarm]
        if not alarm:
            reasons.append(f'alarm {args.alarm} not found')
        elif alarm[0].get('StateValue') != 'OK':
            reasons.append(f"alarm {args.alarm} is {alarm[0].get('StateValue')}, not OK")
        passed = not reasons
        write_record(record_dir / 'prereq.json', {
            'nlb_arn': args.nlb_arn, 'sources': sources, 'public_addresses': public,
            'interfaces': [{'private': p, 'public': a} for p, a in nodes], 'targets': targets,
            'target_groups': groups, 'alarm': args.alarm, 'checked_at': iso(cloud.clock.time()), 'passed': passed,
            'automated_checks_only': True, 'manual_prerequisites_owed': list(MANUAL_PREREQUISITES),
            'reasons': reasons, 'trust_status': status, 'armed_lines': lines, 'guard_binaries': guards})
    owed = '; '.join(MANUAL_PREREQUISITES)
    if passed:
        print(f'automated prerequisite checks passed (automated checks only); prereq.json written. '
              f'Still owed, checked by hand before A80: {owed}')
        return 0
    for reason in reasons:
        print(f'refused: {reason}', file=sys.stderr)
    print(f'(automated checks only; also owed by hand: {owed})', file=sys.stderr)
    return 1


def guard_slots(stdout):
    """GUARD_CHECK's answer on a box with the guard installed: each slot's
    (output, exit code), or None unless it is exactly one well-formed line
    per slot in GUARD_SLOTS, in order, and nothing else."""
    lines = [line for line in (stdout or '').splitlines() if line.strip()]
    if len(lines) != len(GUARD_SLOTS):
        return None
    slots = {}
    for line, slot in zip(lines, GUARD_SLOTS):
        match = GUARD_SLOT_RE.match(line.strip())
        if not match or match.group(1) != slot:
            return None
        try:
            out = base64.b64decode(match.group(3) or '', validate=True).decode('utf-8', 'replace')
        except ValueError:
            return None
        slots[slot] = (out.strip(), int(match.group(2)))
    return slots


def guard_refusals(iid, code, stdout, stderr):
    """Why iid's guard could fall back to a binary below vN: one reason per
    slot in GUARD_SLOTS that does not report ingress-proxy-v2; empty when the
    guard is absent or both slots report it."""
    text = (stdout or '').strip()
    if code == 0 and text == GUARD_ABSENT:
        return []
    slots = (guard_slots(stdout) if code == 0 else None) or {}
    reasons = []
    for slot in GUARD_SLOTS:
        out, rc = slots.get(slot, ('', None))
        if rc == 0:
            doc = first_json(out, 'features')
            if doc and isinstance(doc.get('features'), list) and FEATURE in doc['features']:
                continue
        said = one_line(out)[:200] or (f'exit {rc}' if rc is not None else
                                       one_line(text or stderr)[:200] or f'exit {code}')
        reasons.append(f'{iid}: this box has the guard installed, and its {slot} does not report {FEATURE} '
                       f"({said}). The guard's recovery can fall back to that binary without a PROXY protocol "
                       'check. Apply a release at vN or later once more so both /opt/carlos/carlos and '
                       '/opt/carlos/carlos.prev are vN or later, then run prereq again')
    return reasons


def cmd_sync_tfvars(args, cloud):
    """Rewrite ppv2.auto.tfvars.json to both target groups' live attributes,
    after a direct change outside this tool (the S3 incident procedure's
    preservation-on command). Never writes S3."""
    record_dir, root = Path(args.record_dir), Path(args.root)
    for d, flag in ((record_dir, '--record-dir'), (root, '--root')):
        if not d.is_dir():
            raise Refused(f'{flag} {d} is not a directory')
    groups = groups_of(args)
    with locked(root, record_dir):
        check_groups(cloud, groups, args.nlb_arn)
        live, states = {}, {}
        for port in LISTENERS:
            live[port] = cloud.attributes(groups[port])
            states[port] = state_of(live[port]['preserve_client_ip'], live[port]['proxy_protocol_v2'])
            if states[port] == 'S3':
                raise Refused(f'the :{port} target group is in S3 (forbidden); {TFVARS_FILE} is never written with '
                              'S3. Run the S3 incident procedure (spec 6.5) first')
        tfvars = root / TFVARS_FILE
        try:
            original = tfvars.read_bytes()
            doc = json.loads(original)
        except (OSError, ValueError) as err:
            raise Refused(f'cannot read {tfvars}: {err}')
        reason = tfvars_shape(doc)
        if reason:
            raise Refused(reason + '; fix its shape by hand')
        new = {key: {port: live[port][attribute] for port in LISTENERS} for attribute, key in TFVARS_KEY.items()}
        for port in LISTENERS:
            if state_of(new[TFVARS_KEY['preserve_client_ip']][port], new[TFVARS_KEY['proxy_protocol_v2']][port]) == 'S3':
                raise Refused(f'{TFVARS_FILE} would describe S3 on :{port}; not written')
        changes = [f'{key}["{port}"] {norm(doc[key][port])} to {norm(new[key][port])}'
                   for key in sorted(new) for port in LISTENERS if doc[key][port] != new[key][port]]
        if not changes:
            print(f'{TFVARS_FILE} already matches the live target groups (:80 {states["80"]}, :443 {states["443"]}); '
                  'nothing written')
            return 0
        edited = (json.dumps(new, indent=2) + '\n').encode()
        synced_at = iso(cloud.clock.time())
        write_record(record_dir / f"sync-tfvars-{re.sub(r'[^0-9]', '', synced_at)}.json", {
            'nlb_arn': args.nlb_arn, 'tg_arns': groups, 'synced_at': synced_at, 'live': states, 'changes': changes,
            'tfvars_before': original.decode(), 'tfvars_after': edited.decode()})
        atomic_write(tfvars, edited)
    print(f'{TFVARS_FILE} now matches the live target groups (:80 {states["80"]}, :443 {states["443"]}): '
          + '; '.join(changes))
    return 0


def parser():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest='command', required=True)
    a = sub.add_parser('apply', help='make one step on one target group, then converge')
    a.add_argument('--root', required=True, help='the tofu root directory holding ppv2.auto.tfvars.json')
    a.add_argument('--nlb-arn', required=True)
    a.add_argument('--tg-address', required=True, help='the stepped target group\'s tofu address')
    a.add_argument('--port', required=True, choices=['80', '443'])
    a.add_argument('--step', required=True, choices=list(STEPS))
    a.add_argument('--record-dir', required=True)
    a.add_argument('--probe-records', help='one probe record path per NLB address, comma-separated '
                   '(required for forward steps; for R steps, converge only when given)')
    c = sub.add_parser('converge', help='resume the convergence of the latest apply of a step')
    c.add_argument('--step', required=True, choices=list(STEPS))
    c.add_argument('--record-dir', required=True)
    c.add_argument('--probe-records', required=True, help='one probe record path per NLB address, comma-separated')
    v = sub.add_parser('reverify', help='a fresh convergence window for a step already made')
    v.add_argument('--root', required=True, help='the tofu root directory holding ppv2.auto.tfvars.json')
    v.add_argument('--nlb-arn', required=True)
    v.add_argument('--tg-address', required=True, help='the stepped target group\'s tofu address')
    v.add_argument('--port', required=True, choices=['80', '443'])
    v.add_argument('--step', required=True, choices=list(STEPS))
    v.add_argument('--record-dir', required=True)
    v.add_argument('--probe-records', required=True, help='one probe record path per NLB address, comma-separated')
    v.add_argument('--incident-cleared', action='store_true',
                   help='the S3 incident procedure has been run for an S3 signal this step recorded')
    for s in (a, c, v):
        s.add_argument('--timeout', type=float, default=1800.0, help='seconds to wait for the probe records')
        s.add_argument('--tg-arn-80', required=True, help='the :80 target group (watched in every step)')
        s.add_argument('--tg-arn-443', required=True, help='the :443 target group (watched in every step)')
    y = sub.add_parser('sync-tfvars', help='rewrite ppv2.auto.tfvars.json to the live attributes (after an incident)')
    y.add_argument('--root', required=True, help='the tofu root directory holding ppv2.auto.tfvars.json')
    y.add_argument('--nlb-arn', required=True)
    y.add_argument('--tg-arn-80', required=True)
    y.add_argument('--tg-arn-443', required=True)
    y.add_argument('--record-dir', required=True)
    y.add_argument('--profile', required=True)
    y.add_argument('--region', required=True)
    r = sub.add_parser('prereq', help='the automated prerequisite checks; writes prereq.json')
    r.add_argument('--nlb-arn', required=True)
    r.add_argument('--tg-arn-80', required=True)
    r.add_argument('--tg-arn-443', required=True)
    r.add_argument('--sources', required=True, help='the ingress module\'s proxy_protocol_sources, comma-separated')
    r.add_argument('--alarm', required=True, help='the proxy trust alarm name')
    r.add_argument('--record-dir', required=True)
    for s in (a, c, v, r):
        s.add_argument('--profile', required=True)
        s.add_argument('--region', required=True)
        s.add_argument('--targets', required=True, help='every target instance id, comma-separated')
    return p


def main(argv=None):
    args = parser().parse_args(argv)
    for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
        signal.signal(sig, on_signal)
    cloud = Cloud(args.profile, args.region)
    try:
        if args.command == 'apply':
            return cmd_apply(args, cloud)
        if args.command == 'converge':
            return cmd_converge(args, cloud)
        if args.command == 'reverify':
            return cmd_reverify(args, cloud)
        if args.command == 'sync-tfvars':
            return cmd_sync_tfvars(args, cloud)
        return cmd_prereq(args, cloud)
    except Refused as err:
        print(f'refused: {one_line(err)}', file=sys.stderr)
        return 1
    except Interrupted as err:
        print(f'interrupted: {one_line(err)}', file=sys.stderr)
        return 130
    except Exception as err:  # one line, never a traceback
        print(f'error: {type(err).__name__}: {one_line(err)}', file=sys.stderr)
        return 1


if __name__ == '__main__':
    sys.exit(main())
