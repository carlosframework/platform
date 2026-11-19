"""Tests for scripts/media-endpoint-drill.sh, the media engine's endpoint
drill (plan 3 Task 7), with no AWS call: `tofu` and `aws` are fakes on PATH,
one Python script that logs each call (its argv and environment) and keeps
a fake world in a JSON file: the engine root's drill variable, the fixture's
resources and the foreign user's keys. It fails, or blocks until signalled,
on demand.

OpenTofu owns what the drill changes, so the subject is the orchestration:
whatever ends a run, the drill ends off and the fixture destroyed, or the run
says what it could not clean; `restore` converges when repeated; the verdict
needs all three phases; and no secret reaches an argument list, a trace or
tofu's variables.

`carlos-media` is the real binary when MEDIA_DRILL_CARLOS_MEDIA names one (the
Go test TestMediaEndpointDrillPythonGuards builds it), else a small fake.

Run from the repo root: python3 -m unittest scripts/media_endpoint_drill_test.py
"""
import json
import os
from pathlib import Path
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import time
import unittest

SCRIPT = Path(__file__).with_name('media-endpoint-drill.sh')
FIXTURE = Path(__file__).with_name('media-endpoint-drill')

REGION = 'eu-west-1'
DEV = '123456789012'
FOREIGN = '210987654321'
CLUSTER = f'arn:aws:ecs:{REGION}:{DEV}:cluster/media'
TASKDEF = f'arn:aws:ecs:{REGION}:{DEV}:task-definition/media-video-720p-short:3'
BUCKET = 'carlos-media-endpoint-drill-bucket'
REPO = 'carlos-media'
SECRET = 'fakeSECRETvalue/0123456789abcdefghijklmnopqrstuv'
TOKEN = 'QVdTOmZha2UtcmVnaXN0cnktcGFzc3dvcmQ='
SIGNATURE = 'fakesignature0123456789abcdef'
SECRETS = (SECRET, TOKEN, SIGNATURE)
TARGETS = ['aws_vpc_endpoint_policy.s3', 'aws_vpc_endpoint_policy.ecr_api', 'aws_vpc_endpoint_policy.ecr_dkr',
           'aws_vpc_endpoint_policy.logs', 'aws_ecr_repository_policy.engine']
ITEMS = ['engine-policies', 'fixture', 'input']
# The programs the script runs: each is wrapped in the argv test.
TOOLS = ['grep', 'cat', 'tr', 'od', 'date', 'rm', 'mktemp', 'sleep', 'cp', 'mkdir', 'dirname', 'env', 'printf', 'echo']

# One fake, installed as both `aws` and `tofu`. A step is named
# "aws <service> <op>" or "<fixture|engine> <subcommand>", and an engine
# apply also by the drill it sets: "engine apply off|closed|open". "#n" on a
# step means its nth occurrence.
FAKE = r'''
import fcntl, json, os, signal, sys, time

world_path = os.environ['FAKE_WORLD']
tool = os.path.basename(sys.argv[0])
args = sys.argv[1:]


class World:
    def __enter__(self):
        self.lock = open(world_path + '.lock', 'w')
        fcntl.flock(self.lock, fcntl.LOCK_EX)
        with open(world_path) as f:
            self.w = json.load(f)
        return self.w

    def __exit__(self, *exc):
        tmp = world_path + '.tmp'
        with open(tmp, 'w') as f:
            json.dump(self.w, f)
        os.replace(tmp, world_path)
        self.lock.close()


def block_until_signalled(marker):
    stop = []
    signal.signal(signal.SIGTERM, lambda *a: stop.append(1))
    with open(marker + '.tmp', 'w') as f:
        f.write(str(os.getpid()))
    os.replace(marker + '.tmp', marker)
    deadline = time.monotonic() + 60
    while not stop and time.monotonic() < deadline:
        time.sleep(0.01)


def gate(step, record):
    """Records the call; answers (failed, interrupted)."""
    with World() as w:
        w['calls'].append({**record, 'step': step})
        w['seen'][step] = n = w['seen'].get(step, 0) + 1
        names = (step, f'{step}#{n}')
        blocked = w.get('block') in names
        marker = w['marker']
        if blocked:
            w['block'] = None
        left = 0
        for name in names:
            if name in w['fail'] and w['fail'][name] != 0:
                left = w['fail'][name]
                w['fail'][name] = left - 1 if left > 0 else left
    if blocked:
        block_until_signalled(marker)
    return left != 0, blocked


def flag(name):
    for a in args:
        if a.startswith(name + '='):
            return a[len(name) + 1:]
    return None


def tofu():
    chdir = args[0][len('-chdir='):]
    sub = args[1]
    kind = 'fixture' if chdir.endswith('/fixture') else 'engine'
    step = f'{kind} {sub}'
    var_file, drill = flag('-var-file'), 'absent'
    if var_file:
        with open(var_file) as f:
            content = f.read()
        drill = json.loads(content)['media_engine_drill']
    if kind == 'engine' and sub == 'apply':
        step += ' off' if drill is None else ' open' if drill['endpoints_open'] else ' closed'
    if sub == 'console':
        sys.stdin.read()
    tfvars = ''
    if kind == 'fixture' and os.path.exists(chdir + '/terraform.tfvars.json'):
        with open(chdir + '/terraform.tfvars.json') as f:
            tfvars = f.read()
    failed, interrupted = gate(step, {'tool': 'tofu', 'argv': sys.argv, 'env': dict(os.environ), 'chdir': chdir,
                                      'var_file': open(var_file).read() if var_file else '', 'tfvars': tfvars})
    if failed:
        print('Error: injected', file=sys.stderr)
        sys.exit(1)
    plan_exit = 0
    with World() as w:
        if kind == 'engine' and sub == 'apply':
            w['engine'] = drill
            w['engine_history'].append(drill)
        if kind == 'engine' and sub == 'plan':
            wanted = w['normal_drill'] if drill == 'absent' else drill
            pending = w.get('pending_plan', False) or w['engine'] != wanted
            plan_exit = 2 if pending else 0
        if kind == 'fixture' and sub == 'apply':
            v = json.loads(tfvars)
            w['fixture'] = ['aws_s3_bucket.drill', 'aws_s3_object.drill', 'aws_s3_bucket_policy.drill',
                            'aws_iam_user.drill', 'aws_iam_user_policy.drill', 'aws_cloudwatch_log_group.drill']
            w['user'] = f'carlos-media-drill-{v["run_id"]}'
            fd = os.open(chdir + '/terraform.tfstate', os.O_WRONLY | os.O_CREAT, 0o666)
            os.close(fd)
            w['state_mode'] = os.stat(chdir + '/terraform.tfstate').st_mode & 0o777
            w['dir_mode'] = os.stat(os.path.dirname(chdir)).st_mode & 0o777
        if kind == 'fixture' and sub == 'destroy' and not w.get('destroy_lies'):
            w['fixture'] = []
            w['keys'] = []
        listing, user, normal = list(w['fixture']), w.get('user'), w['normal_drill']
    if interrupted:
        sys.exit(1)
    if sub == 'console':
        # As real tofu: the environment's value wins, and "null" parses as null.
        from_env = os.environ.get('TF_VAR_media_engine_drill')
        print('true' if (from_env == 'null' if from_env is not None else normal is None) else 'false')
    if sub == 'plan':
        sys.exit(plan_exit)
    if sub == 'state':
        print('\n'.join(listing))
    if sub == 'output':
        print(f'arn:aws:iam::{FOREIGN}:user/{user}', end='')


def aws():
    a, opts = list(args), {}
    pos = []
    while a:
        x = a.pop(0)
        if x.startswith('--'):
            opts[x[2:]] = a.pop(0) if a and not a[0].startswith('--') else ''
        else:
            pos.append(x)
    name = f'{pos[0]} {pos[1]}'
    failed, interrupted = gate('aws ' + name, {'tool': 'aws', 'argv': sys.argv, 'env_key': 'AWS_ACCESS_KEY_ID' in os.environ,
                                               'profile': opts.get('profile'), 'opts': opts})
    if failed or interrupted:
        print('An error occurred (Injected) when calling the operation', file=sys.stderr)
        sys.exit(254)
    user_call = name in ('s3 presign', 'ecr get-authorization-token', 'logs create-log-stream')
    if user_call and (opts.get('profile') or 'AWS_ACCESS_KEY_ID' not in os.environ):
        sys.exit(253)
    if not user_call and not opts.get('profile'):
        sys.exit(252)
    q = opts.get('query', '')
    with World() as w:
        if name == 'sts get-caller-identity':
            print(w['accounts'][opts['profile']])
        elif name == 'ecs describe-task-definition':
            print('123456789012.dkr.ecr.eu-west-1.amazonaws.com/carlos-media@sha256:' + 'ab' * 32 if 'image' in q else 'media-engine\tmedia')
        elif name == 'iam create-access-key':
            if opts['user-name'] != w.get('user') or not w['fixture']:
                sys.exit(254)
            w['keys'].append('AKIAFAKEDRILL0000000')
            print('AKIAFAKEDRILL0000000\t' + os.environ['FAKE_SECRET'])
        elif name == 's3 presign':
            print(f'https://{BUCKET}.s3.eu-west-1.amazonaws.com/drill-object?X-Amz-Algorithm=AWS4-HMAC-SHA256'
                  f'&X-Amz-Signature={os.environ["FAKE_SIGNATURE"]}')
        elif name == 'ecr get-authorization-token':
            print(os.environ['FAKE_TOKEN'])
        elif name == 'ecs run-task':
            with open(opts['overrides'][len('file://'):]) as f:
                w['overrides'].append(json.load(f))
            w['task_seq'] += 1
            arn = f'arn:aws:ecs:eu-west-1:123456789012:task/media/{w["task_seq"]:032x}'
            d = w['engine']
            state = 'off' if d is None else 'open' if d['endpoints_open'] else 'closed'
            w['passes'].append(state)
            ok = w['answers'].get(state, state == 'open')
            w['tasks'][arn[-32:]] = [f'{e} ok' if ok else f'{e} refused 403' for e in ('s3', 'ecr-api', 'ecr-docker', 'logs')]
            print(arn)
        elif name == 'logs get-log-events':
            print('\n'.join(w['tasks'][opts['log-stream-name'][-32:]]))


FOREIGN = '210987654321'
BUCKET = 'carlos-media-endpoint-drill-bucket'
tofu() if tool == 'tofu' else aws()
'''

FAKE_CARLOS_MEDIA = r'''
import sys
args = sys.argv[1:]
assert args[:2] == ['drill', 'endpoints-verdict'], args
want = {'A': 'refused', 'B': 'ok', 'C': 'refused'}
ok = True
for phase, path in zip('ABC', args[2:]):
    lines = [l for l in open(path).read().splitlines() if l.strip()]
    cells = {l.split(' ', 1)[0]: l.split(' ', 1)[1] for l in lines}
    for e in ('s3', 'ecr-api', 'ecr-docker', 'logs'):
        got = cells.get(e, 'missing')
        if not got.startswith(want[phase]):
            ok = False
            print(f'FAIL {e} phase {phase}: {got}, want {want[phase]}')
if ok:
    print('PASS endpoints')
sys.exit(0 if ok else 1)
'''


class Drill:
    """A run's fakes, its world and its outcome."""

    def __init__(self, test, **world):
        self.dir = Path(tempfile.mkdtemp(prefix='media-drill-test-'))
        test.addCleanup(shutil.rmtree, self.dir, True)
        self.tmp = self.dir / 'tmp'
        self.tmp.mkdir()
        self.bin = self.dir / 'bin'
        self.bin.mkdir()
        self.root = self.dir / 'engine-root'
        self.root.mkdir()
        (self.root / 'variables.tf').write_text('variable "media_engine_drill" {\n  default = null\n}\n')
        self.world_path = self.dir / 'world.json'
        w = {'engine': None, 'normal_drill': None, 'engine_history': [], 'fixture': [], 'keys': [], 'calls': [], 'seen': {}, 'fail': {}, 'block': None,
             'overrides': [], 'passes': [], 'answers': {}, 'tasks': {}, 'task_seq': 0, 'marker': str(self.dir / 'blocked'),
             'accounts': {'kass': DEV, 'foreign': FOREIGN}}
        w.update(world)
        self.world_path.write_text(json.dumps(w))
        for name in ('aws', 'tofu'):
            (self.bin / name).write_text(f'#!{sys.executable} -I\n' + FAKE)
            (self.bin / name).chmod(0o755)
        cm = os.environ.get('MEDIA_DRILL_CARLOS_MEDIA')
        if not cm:
            cm = str(self.dir / 'carlos-media')
            Path(cm).write_text(f'#!{sys.executable} -I\n' + FAKE_CARLOS_MEDIA)
            Path(cm).chmod(0o755)
        self.env = {
            'PATH': f'{self.bin}:{os.environ.get("PATH", "/usr/bin:/bin")}', 'HOME': str(self.dir), 'TMPDIR': str(self.tmp),
            'CARLOS_MEDIA': cm, 'FAKE_WORLD': str(self.world_path),
            'FAKE_SECRET': SECRET, 'FAKE_TOKEN': TOKEN, 'FAKE_SIGNATURE': SIGNATURE,
            'MEDIA_DRILL_INTERVAL': '0', 'MEDIA_DRILL_IAM_WAIT': '0', 'MEDIA_DRILL_LOG_WAIT': '0', 'MEDIA_DRILL_PASSES': '2',
        }

    def args(self, bash=('bash',)):
        return [*bash, str(SCRIPT), 'run', '--profile', 'kass', '--foreign-profile', 'foreign', '--cluster', CLUSTER,
                '--task-definition', TASKDEF, '--repository', REPO, '--bucket', BUCKET, '--subnets', 'subnet-0a,subnet-0b',
                '--security-group', 'sg-0tasks', '--engine-root', str(self.root)]

    def run(self, *args, env=None):
        p = subprocess.run(list(args) or self.args(), env={**self.env, **(env or {})}, capture_output=True, text=True, timeout=120)
        self.code, self.stdout, self.stderr = p.returncode, p.stdout, p.stderr
        return self

    def restore(self):
        rundirs = self.rundirs()
        assert len(rundirs) == 1, rundirs
        return self.run('bash', str(SCRIPT), 'restore', str(rundirs[0]))

    def start(self):
        return subprocess.Popen(self.args(), env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                                start_new_session=True)

    def world(self):
        return json.loads(self.world_path.read_text())

    def set_world(self, **kv):
        w = self.world()
        w.update(kv)
        self.world_path.write_text(json.dumps(w))

    def rundirs(self):
        return sorted(self.tmp.glob('media-endpoint-drill.*'))

    def steps(self):
        return [c['step'] for c in self.world()['calls']]

    def wait_blocked(self, test, p):
        marker = Path(self.world()['marker'])
        deadline = time.monotonic() + 60
        while not marker.exists():
            test.assertIsNone(p.poll(), 'the run ended before the step: ' + p.stderr.read() if p.poll() is not None else '')
            test.assertLess(time.monotonic(), deadline, 'the step was never reached')
            time.sleep(0.01)
        return int(marker.read_text())

    def interrupt_at(self, test, step, sig=signal.SIGTERM):
        self.set_world(block=step)
        p = self.start()
        self.wait_blocked(test, p)
        os.killpg(p.pid, sig)
        self.stdout, self.stderr = p.communicate(timeout=90)
        self.code = p.returncode
        return self

    def kill_at(self, test, step):
        """SIGKILL at a step: no trap runs."""
        self.set_world(block=step)
        p = self.start()
        pid = self.wait_blocked(test, p)
        p.kill()
        os.kill(pid, signal.SIGKILL)
        p.communicate(timeout=60)
        Path(self.world()['marker']).unlink()
        return self


class MediaEndpointDrillTest(unittest.TestCase):
    def assert_restored(self, d):
        w = d.world()
        self.assertIsNone(w['engine'], d.stdout + d.stderr)
        self.assertEqual(w['fixture'], [], d.stdout + d.stderr)
        self.assertEqual(w['keys'], [])
        self.assertEqual(d.rundirs(), [], 'the run directory was kept')
        for item in ITEMS:
            self.assertIn(f'cleaned {item}\n', d.stdout)
        self.assertNotIn('NOT CLEANED', d.stdout)

    def assert_no_secret(self, text, where=''):
        for s in SECRETS:
            self.assertNotIn(s, text, where)

    def test_run_passes_in_order_and_restores(self):
        d = Drill(self).run()
        self.assertEqual(d.code, 0, d.stdout + d.stderr)
        self.assert_restored(d)
        steps = [s for s in d.steps() if s in ('fixture apply', 'engine apply closed', 'engine apply open', 'engine apply off',
                                               'aws ecs run-task', 'fixture destroy', 'aws iam create-access-key')]
        self.assertEqual(steps, ['fixture apply', 'aws iam create-access-key', 'engine apply closed', 'aws ecs run-task',
                                 'engine apply open', 'aws ecs run-task', 'engine apply closed', 'aws ecs run-task',
                                 'engine apply off', 'fixture destroy'])
        w = d.world()
        self.assertEqual(w['passes'], ['closed', 'open', 'closed'])
        self.assertLess(d.stdout.index('PASS endpoints'), d.stdout.index('cleaned engine-policies'))
        for o in w['overrides']:
            by = {c['name']: c for c in o['containerOverrides']}
            self.assertEqual(by['codec']['command'], ['drill', 'endpoints'])
            drill = json.loads({e['name']: e['value'] for e in by['codec']['environment']}['CARLOS_MEDIA_DRILL'])
            self.assertEqual(sorted(drill), sorted(['s3_get_url', 'ecr_token', 'ecr_manifest_url', 'region', 'access_key_id',
                                                    'secret_access_key', 'log_group', 'log_stream']))
            self.assertEqual((drill['secret_access_key'], drill['ecr_token'], drill['region']), (SECRET, TOKEN, REGION))
            self.assertEqual({e['name'] for e in by['deadline']['environment']}, {'CARLOS_MEDIA_DEADLINE_S', 'CARLOS_MEDIA_GRANT_EXPIRY'})

    def test_engine_root_contract(self):
        d = Drill(self).run()
        self.assertEqual(d.code, 0, d.stderr)
        w = d.world()
        user = f'arn:aws:iam::{FOREIGN}:user/{w["user"]}'
        self.assertEqual(w['engine_history'], [
            {'endpoints_open': False, 'foreign_principal_arn': user},
            {'endpoints_open': True, 'foreign_principal_arn': user},
            {'endpoints_open': False, 'foreign_principal_arn': user},
            None])
        for c in w['calls']:
            if c['tool'] == 'tofu' and c['chdir'] == str(d.root) and c['step'].split()[1] in ('apply', 'plan'):
                self.assertEqual(sorted(a for a in c['argv'] if a.startswith('-target=')),
                                 sorted('-target=module.media_engine.' + t for t in TARGETS), c['step'])
                self.assertEqual(c['env'].get('AWS_PROFILE'), 'kass')
            if c['step'].endswith(' apply') or ' apply ' in c['step']:
                self.assertIn('-auto-approve', c['argv'])
                self.assertIn('-input=false', c['argv'])

    def test_verdict_needs_all_three_phases(self):
        for name, answers, passes, cell in (
            ('A not refused', {'closed': True}, ['closed'], 'phase A'),
            ('B never ok', {'open': False}, ['closed', 'open', 'open', 'closed'], 'phase B: refused 403, want ok'),
        ):
            with self.subTest(name):
                d = Drill(self, answers=answers).run()
                self.assertEqual(d.code, 1, d.stdout + d.stderr)
                self.assertIn('FAIL s3 ' + cell, d.stdout)
                self.assertEqual(d.world()['passes'], passes)
                self.assert_restored(d)
        # C still open: the second closed apply took no effect at the endpoints.
        d = Drill(self)
        real = (d.bin / 'aws').read_text().replace("ok = w['answers'].get(state, state == 'open')",
                                                   "ok = state == 'open' or len(w['passes']) >= 3")
        (d.bin / 'aws').write_text(real)
        d.run()
        self.assertEqual(d.code, 1, d.stdout + d.stderr)
        self.assertIn('FAIL s3 phase C: ok, want refused', d.stdout)
        self.assert_restored(d)

    def test_phase_a_not_refused_never_opens_the_endpoints(self):
        d = Drill(self, answers={'closed': True}).run()
        self.assertNotIn('engine apply open', d.steps())

    def test_interrupt_at_each_step_restores(self):
        for step in ('aws iam create-access-key', 'aws ecr get-authorization-token', 'engine apply closed',
                     'aws ecs wait', 'engine apply open', 'aws ecs wait#2', 'engine apply closed#2', 'aws ecs wait#3'):
            with self.subTest(step=step):
                d = Drill(self).interrupt_at(self, step)
                self.assertEqual(d.code, 143, d.stdout + d.stderr)
                self.assert_restored(d)
                self.assertEqual(d.world()['engine_history'][-1], None)

    def test_each_signal_restores(self):
        for sig, code in ((signal.SIGINT, 130), (signal.SIGHUP, 129), (signal.SIGTERM, 143)):
            with self.subTest(sig=sig):
                d = Drill(self).interrupt_at(self, 'engine apply open', sig)
                self.assertEqual(d.code, code, d.stdout + d.stderr)
                self.assert_restored(d)

    def test_signal_to_the_script_alone_stops_tofu_before_restoring(self):
        d = Drill(self)
        d.set_world(block='engine apply open')
        p = d.start()
        d.wait_blocked(self, p)
        start = time.monotonic()
        p.send_signal(signal.SIGTERM)  # the script only: the running tofu must be stopped by the script
        d.stdout, d.stderr = p.communicate(timeout=90)
        d.code = p.returncode
        self.assertLess(time.monotonic() - start, 30, 'the restore waited out the running tofu')
        self.assertEqual(d.code, 143, d.stdout + d.stderr)
        self.assert_restored(d)

    def test_failed_step_restores(self):
        for step, times in (('fixture init', 1), ('aws iam create-access-key', 6), ('engine apply closed', 1),
                            ('engine apply open', 1), ('engine apply closed#2', 1)):
            with self.subTest(step=step):
                d = Drill(self, fail={step: times}).run()
                self.assertNotEqual(d.code, 0, d.stdout)
                self.assert_restored(d)

    def test_failed_restore_reports_and_rerun_converges(self):
        for step, item in (('engine apply off', 'engine-policies'), ('engine init#2', 'engine-policies'),
                           ('fixture destroy', 'fixture'), ('fixture init#2', 'fixture')):
            with self.subTest(step=step):
                d = Drill(self, fail={step: -1}).run()
                self.assertEqual(d.code, 3, d.stdout + d.stderr)
                self.assertIn(f'NOT CLEANED {item}\n', d.stdout)
                for other in set(ITEMS) - {item}:
                    self.assertIn(f'cleaned {other}\n', d.stdout)
                self.assertEqual(len(d.rundirs()), 1)
                self.assertFalse((d.rundirs()[0] / 'input.json').exists())
                # Still failing: the same answer, and nothing gets worse.
                if step in ('engine apply off', 'fixture destroy'):
                    d.restore()
                    self.assertEqual(d.code, 3)
                    self.assertIn(f'NOT CLEANED {item}\n', d.stdout)
                d.set_world(fail={})
                d.restore()
                self.assertEqual(d.code, 0, d.stdout + d.stderr)
                self.assert_restored(d)

    def test_clean_is_what_tofu_reports(self):
        d = Drill(self, pending_plan=False)
        self.assertIn("w['engine'] != wanted", (d.bin / 'tofu').read_text())
        (d.bin / 'tofu').write_text((d.bin / 'tofu').read_text().replace(
            "pending = w.get('pending_plan', False) or w['engine'] != wanted",
            "pending = len([c for c in w['calls'] if c['step'] == 'engine plan']) > 1"))
        d.run()
        self.assertEqual(d.code, 3, d.stdout + d.stderr)
        self.assertIn('NOT CLEANED engine-policies\n', d.stdout)
        d = Drill(self, destroy_lies=True).run()
        self.assertEqual(d.code, 3, d.stdout + d.stderr)
        self.assertIn('NOT CLEANED fixture\n', d.stdout)

    def assert_orphan_reported(self, d, code=3):
        self.assertEqual(d.code, code, d.stdout + d.stderr)
        self.assertIn('NOT CLEANED fixture\n', d.stdout)
        self.assertNotIn('cleaned fixture\n', d.stdout.replace('NOT CLEANED', ''))
        self.assertEqual(len(d.rundirs()), 1, 'the run directory must be kept')
        run_id = (d.rundirs()[0] / 'drill.conf').read_text().split('run_id=')[1].split('\n')[0]
        for name in (f'carlos-media-drill-{run_id}', f'carlos-media-endpoint-drill-{run_id}', BUCKET):
            self.assertIn(name, d.stderr)

    def test_resource_missing_from_state_is_never_called_clean(self):
        # SIGKILL during the first apply: a user exists that tofu never saved.
        d = Drill(self).kill_at(self, 'fixture apply')
        d.set_world(orphans=['aws_iam_user.drill'])
        self.assertEqual(d.world()['fixture'], [], 'the state must know nothing')
        d.restore()
        self.assert_orphan_reported(d)
        self.assertIn('fixture destroy', d.steps(), 'what the state knows is still destroyed')
        self.assertIn('cleaned engine-policies\n', d.stdout)
        # Repeating it cannot turn the doubt into a clean answer.
        d.restore()
        self.assert_orphan_reported(d)
        self.assertEqual(d.world()['orphans'], ['aws_iam_user.drill'])

    def test_first_apply_that_did_not_exit_0_is_not_clean(self):
        d = Drill(self, fail={'fixture apply': 1}).run()
        self.assert_orphan_reported(d, 1)
        d = Drill(self).interrupt_at(self, 'fixture apply')
        self.assert_orphan_reported(d, 143)
        self.assertEqual(d.world()['fixture'], [], 'what the state knows is destroyed')

    def test_restore_after_sigkill_and_repeated(self):
        d = Drill(self).kill_at(self, 'engine apply open')
        w = d.world()
        self.assertTrue(w['fixture'])
        self.assertEqual(len(d.rundirs()), 1)
        d.set_world(fail={'fixture destroy': 1})
        d.restore()
        self.assertEqual(d.code, 3, d.stdout + d.stderr)
        self.assertIn('cleaned engine-policies\n', d.stdout)
        d.restore()
        self.assertEqual(d.code, 0, d.stdout + d.stderr)
        self.assert_restored(d)

    def test_damaged_conf_changes_nothing(self):
        good = f'engine_root=/x\nrun_id={"a" * 16}\nbucket={BUCKET}\n'
        for text in ('', 'profile=kass\n', 'profile=kass\nengine_root=relative/path\n', 'profile=$(id)\n' + good, 'profile=team/dev\n' + good,
                     'other=1\n', 'profile=kass\nengine_root=/x\n', 'profile=kass\n' + good.replace('a' * 16, 'zz')):
            with self.subTest(text=text):
                d = Drill(self).kill_at(self, 'engine apply open')
                (d.rundirs()[0] / 'drill.conf').write_text(text)
                n = len(d.world()['calls'])
                d.restore()
                self.assertEqual(d.code, 3)
                self.assertIn('NOT CLEANED engine-policies\nNOT CLEANED fixture\n', d.stdout)
                self.assertEqual(len(d.world()['calls']), n)

    def test_preflight_changes_nothing(self):
        for name, setup, why in (
            ('same account', {'accounts': {'kass': DEV, 'foreign': DEV}}, 'the foreign profile is the dev account'),
            ('wrong dev account', {'accounts': {'kass': FOREIGN, 'foreign': '333333333333'}}, "the dev profile is not the cluster's account"),
            ('pending changes', {'pending_plan': True}, 'changes pending'),
        ):
            with self.subTest(name):
                d = Drill(self, **setup).run()
                self.assertEqual(d.code, 1, d.stdout + d.stderr)
                self.assertIn(why, d.stderr)
                for s in d.steps():
                    self.assertFalse(' apply' in s or 'destroy' in s or 'create-access-key' in s, s)
                self.assertEqual(d.rundirs(), [])
        d = Drill(self)
        (d.root / 'variables.tf').write_text('# no drill variable here\n')
        d.run()
        self.assertEqual(d.code, 1)
        self.assertIn('declares no media_engine_drill variable', d.stderr)
        self.assertFalse([s for s in d.steps() if ' apply' in s])

    def test_normal_input_must_be_off_before_the_run(self):
        closed = {'endpoints_open': False, 'foreign_principal_arn': f'arn:aws:iam::{FOREIGN}:user/carlos-media-drill-{"a" * 16}'}
        # The policies are closed and the root's own tfvars say closed: a plan
        # of the root's normal input has nothing to change.
        d = Drill(self, engine=closed, normal_drill=closed).run()
        self.assertEqual(d.code, 1, d.stdout + d.stderr)
        self.assertIn("normal media_engine_drill input is not null", d.stderr)
        self.assertFalse([s for s in d.steps() if ' apply' in s or 'destroy' in s])
        self.assertEqual(d.rundirs(), [])
        d = Drill(self).run(env={'TF_VAR_media_engine_drill': 'null'})
        self.assertEqual(d.code, 1, d.stdout + d.stderr)
        self.assertIn('TF_VAR_media_engine_drill is set', d.stderr)
        self.assertFalse([s for s in d.steps() if ' apply' in s or 'destroy' in s])

    def test_normal_input_must_be_off_after_the_restore(self):
        closed = {'endpoints_open': False, 'foreign_principal_arn': f'arn:aws:iam::{FOREIGN}:user/carlos-media-drill-{"a" * 16}'}
        d = Drill(self).kill_at(self, 'engine apply open')
        d.set_world(normal_drill=closed)  # someone set it in the root's tfvars meanwhile
        d.restore()
        self.assertEqual(d.code, 3, d.stdout + d.stderr)
        self.assertIn('NOT CLEANED engine-policies\n', d.stdout)
        self.assertIn('its next ordinary apply would reopen the drill', d.stderr)
        self.assertIsNone(d.world()['engine'], 'the override still closes it for now')
        self.assertIn('cleaned fixture\n', d.stdout)
        self.assertEqual(len(d.rundirs()), 1)
        # The same from the environment of the shell that restores.
        d.set_world(normal_drill=None)
        d.run('bash', str(SCRIPT), 'restore', str(d.rundirs()[0]), env={'TF_VAR_media_engine_drill': 'null'})
        self.assertEqual(d.code, 3, d.stdout + d.stderr)
        self.assertIn('NOT CLEANED engine-policies\n', d.stdout)
        # Set back, the restore converges.
        d.restore()
        self.assertEqual(d.code, 0, d.stdout + d.stderr)
        self.assert_restored(d)

    def test_normal_plan_is_asked_without_the_override(self):
        d = Drill(self).run()
        self.assertEqual(d.code, 0, d.stdout + d.stderr)
        calls = d.world()['calls']
        plans = [c for c in calls if c['step'] == 'engine plan']
        self.assertEqual(len(plans), 2, 'before the run and after the restore')
        for c in plans:
            self.assertEqual([a for a in c['argv'] if a.startswith('-var-file')], [])
        self.assertEqual(sum(c['step'] == 'engine console' for c in calls), 2)

    def test_profile_restore_cannot_read_is_refused_first(self):
        for flag in ('--profile', '--foreign-profile'):
            with self.subTest(flag=flag):
                d = Drill(self)
                args = d.args()
                args[args.index(flag) + 1] = 'team/dev'
                d.run(*args)
                self.assertEqual(d.code, 2, d.stdout + d.stderr)
                self.assertIn('usage:', d.stderr)
                self.assertEqual(d.steps(), [])
                self.assertEqual(d.rundirs(), [])

    def test_refuses_xtrace(self):
        for how, run in (
            ('bash -x', lambda d: d.run(*d.args(('bash', '-x')))),
            ('BASH_XTRACEFD', lambda d: d.run(env={'BASH_XTRACEFD': '2'})),
            ('SHELLOPTS', lambda d: d.run(env={'SHELLOPTS': 'xtrace'})),
        ):
            with self.subTest(how=how):
                d = run(Drill(self))
                self.assertEqual(d.code, 2, d.stderr[-400:])
                self.assertIn('refusing to run with', d.stderr)
                self.assertEqual(d.steps(), [])
                self.assert_no_secret(d.stderr)

    def test_no_secret_reaches_argv_tofu_or_output(self):
        d = Drill(self)
        wrap = d.dir / 'wrap'
        wrap.mkdir()
        log = d.dir / 'argv.log'
        for tool in TOOLS:
            real = shutil.which(tool, path=d.env['PATH'])
            if real:
                (wrap / tool).write_text(f'#!/bin/sh\nprintf "%s\\037" "$0" "$@" >>"{log}"\nprintf "\\n" >>"{log}"\nexec "{real}" "$@"\n')
                (wrap / tool).chmod(0o755)
        d.env['PATH'] = f'{wrap}:{d.env["PATH"]}'
        # A failed restore keeps the run directory, so its files can be read.
        d.set_world(fail={'fixture destroy': -1})
        d.run()
        self.assertEqual(d.code, 3, d.stdout + d.stderr)
        argv = log.read_text()
        for tool in ('mktemp', 'cp', 'od'):
            self.assertIn(f'/{tool}\x1f', argv, f'{tool} was not seen: the wrapper did not run')
        self.assert_no_secret(argv, 'a child argv')
        self.assert_no_secret(d.stdout + d.stderr, 'the output')
        self.assertNotIn('X-Amz', d.stdout + d.stderr)
        w = d.world()
        for c in w['calls']:
            self.assert_no_secret(' '.join(c['argv']), c['step'])
            if c['tool'] == 'tofu':
                env = {k: v for k, v in c['env'].items() if not k.startswith('FAKE_')}  # the fakes' own inputs
                self.assert_no_secret(json.dumps(env), c['step'] + ' environment')
                self.assert_no_secret(c['var_file'] + c['tfvars'], c['step'] + ' variables')
                self.assertFalse([k for k in c['env'] if k.startswith('TF_VAR_') or k.startswith('AWS_ACCESS') or k.startswith('AWS_SECRET')])
            if c['step'] in ('aws s3 presign', 'aws ecr get-authorization-token', 'aws logs create-log-stream'):
                self.assertTrue(c['env_key'])
                self.assertIsNone(c['profile'])
        rundir = d.rundirs()[0]
        for path in rundir.rglob('*'):
            if path.is_file():
                self.assert_no_secret(path.read_text(errors='replace'), str(path))

    def test_state_is_private(self):
        d = Drill(self).run()
        self.assertEqual(d.code, 0, d.stderr)
        w = d.world()
        self.assertEqual((w['state_mode'], w['dir_mode']), (0o600, 0o700))

    def test_fixture_holds_no_secret_and_owns_its_resources(self):
        tf = (FIXTURE / 'main.tf').read_text()
        self.assertNotIn('aws_iam_access_key', tf)
        for resource in ('aws_iam_user', 'aws_iam_user_policy', 'aws_cloudwatch_log_group', 'aws_s3_bucket', 'aws_s3_object', 'aws_s3_bucket_policy'):
            self.assertIn(f'resource "{resource}" "drill"', tf)
        self.assertEqual(tf.count('force_destroy = true'), 2, 'the user and the bucket')
        for alias in ('dev', 'foreign'):
            self.assertIn(f'alias               = "{alias}"', tf)
        for forbidden in ('aws_vpc_endpoint', 'aws_ecr_repository_policy'):
            self.assertNotIn(forbidden, tf, 'the engine root owns these')
        self.assertEqual(stat.S_IMODE(SCRIPT.stat().st_mode) & 0o100, 0o100)

    def test_fixture_validates(self):
        tofu = shutil.which('tofu')
        if tofu is None:
            self.skipTest('tofu is not installed: the fixture root was not validated')
        with tempfile.TemporaryDirectory(prefix='media-drill-validate-') as tmp:
            for f in FIXTURE.glob('*.tf'):
                shutil.copy(f, tmp)
            env = {k: v for k, v in os.environ.items() if not k.startswith('AWS_')}
            env.update({'TF_DATA_DIR': tmp + '/.data', 'AWS_CONFIG_FILE': '/dev/null', 'AWS_SHARED_CREDENTIALS_FILE': '/dev/null'})
            init = subprocess.run([tofu, '-chdir=' + tmp, 'init', '-backend=false', '-input=false', '-no-color'],
                                  env=env, capture_output=True, text=True, timeout=300)
            if init.returncode != 0:
                self.skipTest('tofu init could not fetch the provider here: the fixture root was not validated')
            v = subprocess.run([tofu, '-chdir=' + tmp, 'validate', '-no-color'], env=env, capture_output=True, text=True, timeout=300)
            if 'failed to instantiate provider' in v.stdout + v.stderr:
                self.skipTest('the provider cannot start here (a sandbox): the fixture root was not validated')
            self.assertEqual(v.returncode, 0, v.stdout + v.stderr)

    def test_usage(self):
        d = Drill(self).run('bash', str(SCRIPT), 'run', '--profile', 'kass')
        self.assertEqual(d.code, 2)
        d.run('bash', str(SCRIPT), 'restore', str(d.tmp / 'absent'))
        self.assertEqual(d.code, 2)
        empty = d.tmp / 'not-a-run'
        empty.mkdir()
        d.run('bash', str(SCRIPT), 'restore', str(empty))
        self.assertEqual(d.code, 2)
        self.assertTrue(empty.exists(), 'restore removed a directory that is no run')
        d.run('bash', str(SCRIPT), 'cleanup', str(empty))
        self.assertEqual(d.code, 2)
        self.assertEqual(d.steps(), [])


if __name__ == '__main__':
    unittest.main()
