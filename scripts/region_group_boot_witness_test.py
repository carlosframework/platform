import base64
import copy
import email.policy
from email.parser import BytesParser
import gzip
import importlib.util
import json
from pathlib import Path
import unittest
import tempfile
import io
import sys
from contextlib import redirect_stdout, redirect_stderr
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('witness', Path(__file__).with_name('region-group-boot-witness.py'))
w = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = w
spec.loader.exec_module(w)


class WitnessTests(unittest.TestCase):
    def setUp(self):
        self.s = w.scope('test-01')

    def test_scope_refuses_escape_and_overlong(self):
        for bad in ('../ie', '', 'A', 'x/y', 'x'*33, 'x;id', 'a\n'):
            with self.subTest(bad=bad), self.assertRaises(ValueError): w.scope(bad)
        self.assertNotIn('/carlos/dev', self.s['prefix'])
        self.assertNotIn('bootstrap/dev', self.s['key'])

    def test_exact_substitutions_and_tamper_refusal(self):
        config = w.dev_config()
        dev = w.plain_render(config)
        witness = w.plain_render(w.witness_config(config,self.s))
        diff = w.check_diff(dev,witness,self.s)
        self.assertIn("+CARLOS_POOLS='witness'",diff)
        self.assertEqual(sum(line.startswith('+CARLOS_') for line in diff.splitlines()),5)
        for changed in (witness+b'echo bypass\n',witness.replace(b'Restart=no',b'Restart=always')):
            with self.assertRaises(ValueError): w.check_diff(dev,changed,self.s)

    def test_mime_first_part_byte_identical(self):
        source=b'#!/bin/sh\necho byte-identical\n'
        encoded=w.user_data(source,w.collector(self.s))
        parts=list(BytesParser(policy=email.policy.default).parsebytes(gzip.decompress(encoded)).iter_parts())
        self.assertEqual(parts[0].get_payload(decode=True),source)
        self.assertEqual(parts[1].get_payload(decode=True),w.collector(self.s))
        self.assertEqual(parts[0].get_content_type(),'text/x-shellscript')
        compile(w.collector(self.s),'collector','exec')
        with self.assertRaises(ValueError):w.user_data(bytes(range(256))*100 + __import__('random').Random(5).randbytes(30000),b'x')

    def test_user_data_file_is_raw_private_and_both_sizes_are_bounded(self):
        with tempfile.TemporaryDirectory() as tmp:
            directory=Path(tmp)
            raw=w.user_data(b'#!/bin/sh\ntrue\n',w.collector(self.s),w.observer(self.s))
            path=w.write_user_data(directory,raw)
            self.assertEqual(path.read_bytes(),raw)
            self.assertEqual(path.stat().st_mode & 0o777,0o600)
            self.assertTrue(gzip.decompress(raw).startswith(b'MIME-Version'))
            self.assertLessEqual(len(raw),16384)
            self.assertLessEqual(len(base64.b64encode(raw)),16384)
            path.unlink()
            with self.assertRaisesRegex(ValueError,'size'):
                w.write_user_data(directory,b'x'*12289)  # raw fits; encoded does not
            self.assertFalse(path.exists())

    def test_observer_starts_independent_service_before_boot_continues(self):
        import os
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp)
            real_path=Path
            def paths(value):
                return root if str(value).startswith('/var/lib/carlos-witness-') else real_path(value)
            def started(*args,**kwargs):
                (root/'observer-ready').touch()
            with patch('pathlib.Path',side_effect=paths),patch('subprocess.run',side_effect=started) as run, \
                 patch('os.umask'),patch.object(sys,'argv',['observer']),self.assertRaises(SystemExit) as end:
                exec(compile(w.observer(self.s),'observer','exec'),{'__file__':str(root/'boothook')})
            self.assertEqual(end.exception.code,0)
            args=run.call_args.args[0]
            self.assertEqual(args[:3],['systemd-run','--unit','carlos-f4-observer'])
            self.assertIn('--property=DefaultDependencies=no',args)
            self.assertIn('--property=Type=exec',args)
            self.assertIn('--property=RuntimeMaxSec=1200',args)
            self.assertEqual(args[-1],'--worker')
            self.assertNotIn(b'os.fork',w.observer(self.s))
            self.assertNotIn(b'time.time',w.observer(self.s))

    def test_policy_has_no_extra_authority(self):
        pointer = {'component':'router', 'channel':'stable', 'current': {'version':'v0.34.2',
                   'artifacts':{'linux-arm64': {'key':'bootstrap/router/v0.34.2/carlos-linux-arm64', 'sha256':w.BOOT_SHA}}}}
        kms = 'arn:aws:kms:eu-west-1:640012953448:key/test'
        actual = w.policy(self.s, kms, pointer)
        param = f'arn:aws:ssm:{w.REGION}:{w.ACCOUNT}:parameter'
        expected = {'Version':'2012-10-17', 'Statement': [
            {'Effect':'Allow', 'Action':['ssm:GetParameter','ssm:GetParameters'],
             'Resource':[param+k for k in w.seed(self.s, 'v', 'pub')]},
            {'Effect':'Allow','Action':'ssm:GetParametersByPath',
             'Resource':[param+self.s['shared'],param+self.s['prefix']],
             'Condition':{'Bool':{'ssm:Recursive':'false'}}},
            {'Effect':'Allow','Action':'kms:Decrypt','Resource':kms,
             'Condition':{'StringEquals':{'kms:ViaService':'ssm.eu-west-1.amazonaws.com'},
                          'StringLike':{'kms:EncryptionContext:PARAMETER_ARN':param+self.s['prefix']+'/CARLOS_SECRETS_KEY'}}},
            {'Effect':'Allow','Action':'s3:GetObject',
             'Resource':[f'arn:aws:s3:::{w.BUCKET}/'+k for k in [self.s['key'],
              'control/system/router/stable.json','bootstrap/router/v0.34.2/carlos-linux-arm64',
              'control/moves-protocol.json','control/moves-protocol-auth.json']]},
            {'Effect':'Allow','Action':'s3:GetObjectVersion','Resource':f'arn:aws:s3:::{w.BUCKET}/'+self.s['key']},
            {'Effect':'Allow','Action':['s3:ListBucket','s3:GetBucketLocation'],'Resource':f'arn:aws:s3:::{w.BUCKET}'},
            {'Effect':'Allow','Action':'s3:PutObject','Resource':f'arn:aws:s3:::{w.BUCKET}/'+self.s['evidence']+'/*'},
        ]}
        self.assertEqual(actual, expected)
        self.assertEqual(w.LIVE_BLOCKERS, ())
        for mutate in ({'version':'v0.35.0'}, {'artifacts':{'linux-arm64':{'key':'unapproved', 'sha256':w.BOOT_SHA}}}):
            bad=copy.deepcopy(pointer);bad['current'].update(mutate)
            with self.assertRaises(ValueError):w.policy(self.s,kms,bad)

    def test_seed_random_and_scratch_only(self):
        a,b=w.seed(self.s,'version','real-public'),w.seed(self.s,'version','real-public')
        self.assertEqual(len(a),20)
        self.assertTrue(all(k.startswith(self.s['prefix']+'/') for k in a))
        self.assertNotEqual(a[self.s['prefix']+'/CARLOS_SECRETS_KEY'],b[self.s['prefix']+'/CARLOS_SECRETS_KEY'])
        self.assertEqual(json.loads(a[self.s['prefix']+'/boot/bootstrap-object'])['floor'],'absent-expected')
        self.assertEqual(a[self.s['prefix']+'/CARLOS_HA_FIXED_BOX_IDENTITIES'],'{}')

    def test_mock_computed_attributes_cannot_reach_launch(self):
        values={'metadata_options':[{'http_tokens':'required','http_protocol_ipv6':'random-mock'}],
                'block_device_mappings':[{'ebs':[{'encrypted':'true','throughput':0}]}], 'arn':'random-mock'}
        expr={'metadata_options':[{'http_tokens':{'constant_value':'required'}}],
              'block_device_mappings':[{'ebs':[{'encrypted':{'constant_value':True}}]}]}
        actual=w.configured_values(values,expr)
        self.assertEqual(actual,{'metadata_options':[{'http_tokens':'required'}],
                                'block_device_mappings':[{'ebs':[{'encrypted':True}]}]})

    def test_launch_uses_module_fields_and_rejects_new_authority(self):
        lt=dict(image_id=w.AMI,instance_type='t4g.micro',metadata_options=[dict(http_tokens='required',http_endpoint='enabled',http_put_response_hop_limit=1)],
                block_device_mappings=[dict(device_name='/dev/xvda',ebs=[dict(volume_size=20,volume_type='gp3',encrypted=True,delete_on_termination=True)])],
                network_interfaces=[dict(associate_public_ip_address=True,delete_on_termination=True,security_groups=['original'])],tags={})
        result=w.launch_input(lt,self.s)
        self.assertEqual(result['BlockDeviceMappings'][0]['Ebs']['VolumeSize'],20)
        self.assertEqual(result['NetworkInterfaces'][0]['Groups'],[w.SG])
        self.assertEqual(result['MinCount'],result['MaxCount']);self.assertEqual(result['MaxCount'],1)
        self.assertNotIn('Monitoring',result)
        for change in ({'image_id':'wrong'},{'key_name':'root-login'},{'disable_api_termination':True}):
            with self.assertRaises(ValueError):w.launch_input(dict(lt,**change),self.s)
        bad=copy.deepcopy(lt);bad['block_device_mappings'][0]['ebs'][0]['encrypted']='false'
        with self.assertRaises(ValueError):w.launch_input(bad,self.s)

    def test_empty_evidence_cannot_pass(self):
        rows=w.assertions({})
        self.assertGreaterEqual(len(rows),16)
        self.assertFalse(any(row[1] for row in rows))

    def test_observer_mime_and_source(self):
        raw=w.observer(self.s)
        compile(raw.split(b'\n',1)[1], 'observer','exec')
        encoded=w.user_data(b'#!/bin/sh\ntrue\n',w.collector(self.s),raw)
        parts=list(BytesParser(policy=email.policy.default).parsebytes(gzip.decompress(encoded)).iter_parts())
        self.assertEqual(len(parts),3)
        self.assertEqual(parts[2].get_content_type(),'text/cloud-boothook')
        self.assertEqual(parts[2].get_payload(decode=True),raw)

    def test_box_reference_matches_template(self):
        import hashlib
        iid='i-0123456789abcdef0'
        self.assertEqual(w.box_ref(iid),'g-'+hashlib.sha256(('carlos-box-ref-v1|640012953448|'+iid).encode()).hexdigest()[:20])

    def test_budget_persists_and_third_or_reused_run_refused(self):
        with tempfile.TemporaryDirectory() as tmp:
            path=Path(tmp)/'budget.json'
            w.reserve_budget(path,'one','owner1')
            with self.assertRaises(ValueError):w.reserve_budget(path,'one','newowner')
            w.reserve_budget(path,'two','owner2')
            with self.assertRaises(ValueError):w.reserve_budget(path,'three','owner3')
            self.assertEqual(len(json.loads(path.read_text())['runs']),2)
            self.assertEqual(path.stat().st_mode & 0o777,0o600)

    def test_ledger_lock_refuses_concurrent_executor(self):
        with tempfile.TemporaryDirectory() as tmp:
            path=Path(tmp)/'lock'
            with w.exclusive(path):
                with self.assertRaises(ValueError):
                    with w.exclusive(path):pass

    def test_f4w1_ledger_allows_one_new_run_and_preserves_first_reservation(self):
        recorded = json.loads((Path(__file__).parent / 'testdata/region-group-f4w1.json').read_text())['budget']
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'budget.json'
            w.atomic_json(path, recorded)
            with self.assertRaisesRegex(ValueError, 'run id already spent'):
                w.reserve_budget(path, 'f4w1', 'new-owner')
            w.reserve_budget(path, 'f4w2', 'second-owner')
            updated = json.loads(path.read_text())
            self.assertEqual(updated['runs'][:1], recorded['runs'])
            self.assertEqual(updated['runs'][1]['run'], 'f4w2')
            with self.assertRaisesRegex(ValueError, 'two-run witness budget exhausted'):
                w.reserve_budget(path, 'f4w3', 'third-owner')
        for key in ('deployment', 'prefix', 'shared', 'key', 'evidence', 'role'):
            self.assertNotEqual(w.scope('f4w1')[key], w.scope('f4w2')[key])

    def test_journal_is_durable_before_reply_and_cleanup_scope_is_closed(self):
        with tempfile.TemporaryDirectory() as tmp:
            p=Path(tmp)/'journal.json'
            j=w.Journal(p,self.s,dry=True)
            row=j.intent('role',self.s['role'])
            recovered=w.Journal(p,dry=True)
            self.assertEqual(recovered.data['resources'][0]['state'],'pending')
            self.assertEqual(w.cleanup_plan(recovered)[0]['name'],self.s['role'])
            with self.assertRaises(ValueError):w.Journal(p,dry=False)
            recovered.data['resources'][0]['name']='real-dev-role'
            with self.assertRaises(ValueError):w.cleanup_plan(recovered)
            j.made(row,id='role-id')
            self.assertEqual(w.Journal(p,dry=True).data['resources'][0]['ids']['id'],'role-id')

    def test_console_decoding_and_final_cloud_status(self):
        marker=lambda rc,status:'WITNESS final-cloud-init '+base64.b64encode(json.dumps({'rc':rc,'out':'status: '+status+'\n'}).encode()).decode()
        done='WITNESS collector-done\nCloud-init v. 25.1.4 finished at Wed, 4 Nov. Up 12 seconds'
        self.assertNotEqual(w.cloud_status(done),'done')
        self.assertEqual(w.cloud_status(done+'\n'+marker(0,'done')),'done')
        self.assertEqual(w.cloud_status(done+'\n'+marker(1,'error')),'error')
        self.assertEqual(w.cloud_status(done+'\n'+marker(2,'done')),'error')
        self.assertEqual(w.decode_console(done),done)
        self.assertEqual(w.decode_console('dGVzdA=='),'dGVzdA==')



class LifecycleTests(unittest.TestCase):
    def setUp(self):
        from region_group_witness_fake import FakeAWS
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.directory = Path(self.tmp.name)
        self.s = w.scope('mock-run')
        self.j = w.Journal(self.directory/'journal.json', self.s, dry=True)
        self.aws = FakeAWS(w, b'signed-pointer', self.directory)
        self.pubkey = self.directory/'pubkey'
        self.pubkey.write_text('public')
        self.pointer = {'component':'router', 'channel':'stable', 'current':{'version':'v0.34.2',
                        'artifacts':{'linux-arm64':{'key':'bootstrap/router/v0.34.2/carlos-linux-arm64','sha256':w.BOOT_SHA}}}}
        self.launch = dict(ImageId=w.AMI,InstanceType='t4g.micro',MinCount=1,MaxCount=1,ClientToken=self.s['role'],
            IamInstanceProfile={'Name':self.s['role']},
            MetadataOptions={'HttpEndpoint':'enabled','HttpTokens':'required','HttpPutResponseHopLimit':1},
            BlockDeviceMappings=[{'DeviceName':'/dev/xvda','Ebs':{'VolumeSize':20,'VolumeType':'gp3','Encrypted':True,'DeleteOnTermination':True}}],
            NetworkInterfaces=[{'DeviceIndex':0,'SubnetId':w.SUBNET,'Groups':[w.SG],'AssociatePublicIpAddress':True,'DeleteOnTermination':True}],
            TagSpecifications=[{'ResourceType':kind,'Tags':[{'Key':'Name','Value':self.s['role']}]} for kind in ('instance','volume')])
        self.user_data=w.user_data(b'#!/bin/sh\ntrue\n',w.collector(self.s),w.observer(self.s))
        w.write_user_data(self.directory,self.user_data)
        self.output=io.StringIO()
        self.stack=__import__('contextlib').ExitStack()
        self.addCleanup(self.stack.close)
        self.stack.enter_context(redirect_stdout(self.output))
        self.stack.enter_context(redirect_stderr(self.output))
        self.stack.enter_context(patch.object(w,'verify_pointer',return_value=self.pointer))
        self.stack.enter_context(patch.object(w.subprocess,'run',side_effect=AssertionError('network/subprocess forbidden in mock test')))

    def run_lifecycle(self, cleanup_only=False):
        return w.lifecycle(self.aws,self.j,self.launch,self.directory,self.pubkey,self.directory/'budget.json',
                           cleanup_only=cleanup_only,sleep=lambda _:None)

    def assert_gone(self):
        self.assertFalse(self.j.data.get('leaked'),self.output.getvalue()[-2000:])
        self.assertFalse(self.aws.roles)
        self.assertFalse(self.aws.profiles)
        self.assertFalse(self.aws.parameters)
        self.assertFalse(self.aws.objects.get(self.s['key']))
        self.assertTrue(all(i['State']['Name']=='terminated' for i in self.aws.instances.values()))
        self.assertTrue(all(r['state']=='gone' for r in self.j.data['resources']))

    def test_happy_dry_lifecycle_persists_console_and_retains_only_evidence(self):
        rows=self.run_lifecycle()
        self.assert_gone()
        self.assertEqual(self.j.data['status'],'complete')
        self.assertEqual(sum(op=='run-instances' for _,op,_ in self.aws.calls),1)
        self.assertIn(self.s['evidence']+'/evidence.tar.gz',self.aws.objects)
        self.assertTrue((self.directory/'console-000.log').exists())
        self.assertIn('final-cloud-init',(self.directory/'console-001.log').read_text())
        self.assertEqual(self.j.data['cloud_init_status'],'done')
        self.assertTrue(all(ok is None for name,ok,d in rows if name.startswith(('W','P'))))
        self.assertIn(w.FLOOR_LABEL,(self.directory/'evidence.md').read_text())
        self.assertIn('NOT RUN',(self.directory/'evidence.md').read_text())

    def test_botocore_encodes_once_and_double_encoded_readback_fails(self):
        original=self.aws._ec2_run_instances
        def double_encoded(params,file):
            params=dict(params,UserData=base64.b64encode(params['UserData']))
            return original(params,file)
        with patch.object(self.aws,'_ec2_run_instances',side_effect=double_encoded):
            with self.assertRaisesRegex(ValueError,'user data readback drift'):self.run_lifecycle()
        self.assert_gone()
        self.assertNotIn('UserData',json.loads((self.directory/'launch.json').read_text()))
        self.assertEqual(next(iter(self.aws.instances.values()))['UserData'],
                         base64.b64encode(base64.b64encode(self.user_data)).decode())

    def test_closed_stdout_and_stderr_after_launch_cannot_skip_cleanup(self):
        closed=io.StringIO()
        original=self.aws._ec2_run_instances
        def launch(params,file):
            result=original(params,file)
            closed.close()
            return result
        with redirect_stdout(closed),redirect_stderr(closed),patch.object(self.aws,'_ec2_run_instances',side_effect=launch):
            self.run_lifecycle()
        self.assert_gone()
        log=(self.directory/'witness.log').read_text()
        self.assertIn('terminate-instances',log)
        self.assertIn('delete-role',log)
        self.assertEqual((self.directory/'witness.log').stat().st_mode & 0o777,0o600)

    def test_broken_pipe_midrun_cannot_skip_cleanup(self):
        class Pipe:
            def write(self,*args):raise BrokenPipeError('pipe closed')
            def flush(self):raise OSError('pipe closed')
        original=self.aws._ec2_run_instances
        def launch(params,file):
            result=original(params,file)
            sys.stdout=Pipe()
            return result
        with redirect_stdout(self.output),patch.object(self.aws,'_ec2_run_instances',side_effect=launch):
            self.run_lifecycle()
        self.assert_gone()

    def test_cleanup_wide_sts_failure_lists_every_unconfirmed_resource(self):
        original=w.follow_boot
        def expired(*args,**kwargs):
            result=original(*args,**kwargs)
            self.aws.fail_before[('sts','get-caller-identity')]=w.AWSError('sts','get-caller-identity','ExpiredToken')
            return result
        with patch.object(w,'follow_boot',side_effect=expired):
            with self.assertRaises(ValueError):self.run_lifecycle()
        for row in self.j.data['resources']:
            label=w.resource_label(row,self.j)
            self.assertIn(label,self.j.data['leaked'])
            self.assertIn('LEAKED '+label,self.output.getvalue())
            self.assertIn('LEAKED '+label,(self.directory/'witness.log').read_text())
        self.assertFalse(any(op.startswith(('delete','terminate')) for _,op,_ in self.aws.calls))
        self.run_lifecycle(cleanup_only=True)
        self.assert_gone()

    def test_ssm_validation_rejected_only_after_confirmed_absence(self):
        name=next(iter(w.seed(self.s,'v','pub')))
        row=self.j.intent('parameter',name)
        params=dict(Name=name,Value='value',Type='String',Tags=self.j.tags())
        self.aws.fail_before[('ssm','put-parameter')]=w.AWSError('ssm','put-parameter','ValidationException')
        with self.assertRaises(w.AWSError):self.j.create(self.aws,row,'ssm','put-parameter',**params)
        self.assertEqual(row['state'],'rejected')
        for exists in (False,True):
            row['state']='pending'
            self.aws.fail_before[('ssm','put-parameter')]=w.AWSError('ssm','put-parameter','ValidationException')
            if exists:
                self.aws._ssm_put_parameter(params,None)
            else:
                self.aws.fail_before[('ssm','get-parameter')]=w.AWSError('ssm','get-parameter','ExpiredToken')
            with self.assertRaises(w.AWSError):self.j.create(self.aws,row,'ssm','put-parameter',**params)
            self.assertEqual(row['state'],'pending')
        with self.assertRaisesRegex(w.AWSError,'ValidationException'):
            self.aws._ssm_put_parameter(dict(params,Overwrite=False),None)

    def test_tagged_parameter_creates_omit_overwrite(self):
        self.run_lifecycle()
        calls=[params for _,op,params in self.aws.calls if op=='put-parameter']
        self.assertEqual(len(calls),20)
        self.assertTrue(all('Tags' in p and 'Overwrite' not in p for p in calls))

    def test_every_create_intent_precedes_api_and_lost_reply_cleanup_recovers(self):
        cases=[('iam','create-role'),('iam','create-instance-profile'),('s3api','copy-object'),
               ('ssm','put-parameter'),('ec2','run-instances')]
        for service,op in cases:
            with self.subTest(op=op):
                # Each fixture gets its own ledger, journal and namespace.
                other=LifecycleTests(methodName='test_happy_dry_lifecycle_persists_console_and_retains_only_evidence')
                other.setUp()
                try:
                    def injected():
                        pending=json.loads(other.j.path.read_text())['resources'][-1]
                        self.assertEqual(pending['state'],'pending')
                        return RuntimeError('reply lost')
                    # The exception value is set before the call; examine the
                    # durable journal inside the adapter's completed handler.
                    method='_'+service+'_'+op.replace('-','_')
                    original=getattr(other.aws,method)
                    def handler(params,file):
                        result=original(params,file)
                        raise injected()
                    with patch.object(other.aws,method,side_effect=handler):
                        with self.assertRaises(ValueError):other.run_lifecycle()
                    other.assert_gone()
                    self.assertEqual(other.j.data['status'],'failed')
                    self.assertFalse(other.j.data['noninterference_errors'])
                    self.assertIn('reply lost',(other.directory/'evidence.md').read_text())
                finally:other.doCleanups()

    def test_signal_after_launch_runs_cleanup_and_restores_handlers(self):
        for signum in w.SIGNALS:
            other=LifecycleTests(methodName='test_happy_dry_lifecycle_persists_console_and_retains_only_evidence')
            other.setUp()
            try:
                before=w.signal.getsignal(signum)
                original=other.aws._ec2_run_instances
                def handler(params,file):
                    result=original(params,file)
                    w.signal.getsignal(signum)(signum,None)
                    return result
                with patch.object(other.aws,'_ec2_run_instances',side_effect=handler):
                    with self.assertRaisesRegex(ValueError,'signal'):other.run_lifecycle()
                other.assert_gone()
                self.assertEqual(w.signal.getsignal(signum),before)
            finally:other.doCleanups()

    def test_floor_access_denied_and_existing_floor_refuse_before_budget(self):
        self.aws.fail_before[('s3api','head-object')]=w.AWSError('s3api','head-object','AccessDenied')
        with self.assertRaisesRegex(ValueError,'AccessDenied'):self.run_lifecycle()
        self.assertFalse((self.directory/'budget.json').exists())
        self.assertFalse(any(op.startswith(('create','put','run','copy','delete','terminate')) for _,op,_ in self.aws.calls))
        self.assertIn('after',self.j.data)

    def test_collision_never_deletes_foreign_role(self):
        self.aws('iam','create-role',RoleName=self.s['role'],AssumeRolePolicyDocument='{}',Tags=[{'Key':'witness_owner','Value':'someone-else'}])
        self.aws.calls.clear()
        with self.assertRaisesRegex(ValueError,'role collision'):self.run_lifecycle()
        self.assertTrue(self.aws.roles)
        self.assertFalse(self.j.data['resources'])
        self.assertFalse(any(op.startswith('delete') for _,op,_ in self.aws.calls))

    def test_leaked_resource_nonzero_then_cleanup_only_recovers(self):
        original=self.aws._iam_delete_role
        with patch.object(self.aws,'_iam_delete_role',side_effect=RuntimeError('IAM offline')):
            with self.assertRaises(ValueError):self.run_lifecycle()
        self.assertIn('LEAKED',self.output.getvalue())
        self.assertEqual(self.j.data['leaked'],[f'arn:aws:iam::{w.ACCOUNT}:role/'+self.s['role']])
        ledger=(self.directory/'budget.json').read_bytes()
        self.j=w.Journal(self.j.path,dry=True)
        self.run_lifecycle(cleanup_only=True)
        self.assert_gone()
        self.assertEqual(ledger,(self.directory/'budget.json').read_bytes())

    def test_cleanup_only_preserves_original_witness_failure(self):
        with patch.object(w,'follow_boot',side_effect=ValueError('boot failed')):
            with self.assertRaisesRegex(ValueError,'boot failed'):self.run_lifecycle()
        original=[r for r in self.j.data['assertions'] if r[0].startswith(('W','P'))]
        self.run_lifecycle(cleanup_only=True)
        self.assertEqual(self.j.data['status'],'cleaned')
        self.assertEqual(self.j.data['run_status'],'failed')
        self.assertEqual(self.j.data['error'],'boot failed')
        self.assertEqual(original,[r for r in self.j.data['assertions'] if r[0].startswith(('W','P'))])
        self.assertIn('boot failed',(self.directory/'evidence.md').read_text())

    def test_lost_terminate_and_delete_replies_resolve_by_readback(self):
        self.aws.fail_after[('ec2','terminate-instances')]=RuntimeError('reply lost')
        self.aws.fail_after[('iam','delete-role')]=RuntimeError('reply lost')
        self.aws.fail_after[('iam','delete-instance-profile')]=RuntimeError('reply lost')
        self.aws.fail_after[('ssm','delete-parameter')]=RuntimeError('reply lost')
        self.aws.fail_after[('s3api','delete-object')]=RuntimeError('reply lost')
        self.run_lifecycle()
        self.assert_gone()

    def test_tg_failure_does_not_skip_other_tg_or_edges_on_failure_path(self):
        self.aws.fail_before[('elbv2','describe-target-health')]=RuntimeError('TG unavailable')
        with self.assertRaises(ValueError):self.run_lifecycle()
        calls=[(service,op) for service,op,p in self.aws.calls]
        self.assertEqual(calls.count(('elbv2','describe-target-health')),4)
        self.assertEqual(calls.count(('s3api','list-object-versions')),2)
        self.assertIn('TG unavailable',(self.directory/'evidence.md').read_text())

    def test_edges_created_then_deleted_still_fail_window(self):
        before=w.snapshot(self.aws)
        key=w.EDGES_PREFIX+'g-other.json'
        self.aws._put(key,b'{}')
        self.aws('s3api','delete-object',Bucket=w.BUCKET,Key=key)
        after=w.snapshot(self.aws)
        self.assertEqual(before['edges'],after['edges'])
        self.assertTrue(w.check_snapshot(before,after))

    def test_cleanup_refuses_changed_owner_and_deletes_no_foreign_resource(self):
        row=self.j.intent('role',self.s['role'])
        response=self.aws('iam','create-role',RoleName=self.s['role'],AssumeRolePolicyDocument='{}',Tags=[{'Key':'purpose','Value':'foreign'}])
        self.j.made(row,id=response['Role']['RoleId'])
        leaks=w.cleanup(self.aws,self.j,sleep=lambda _:None)
        self.assertEqual(leaks,[f'arn:aws:iam::{w.ACCOUNT}:role/'+self.s['role']])
        self.assertFalse(any(op.startswith('delete') for service,op,p in self.aws.calls))

    def test_cli_gates_execute_before_any_render_or_aws(self):
        for args in [['--execute'],['--execute','--dry-run','--i-have-budget'],['--i-have-budget'],
                     ['--execute','--i-have-budget','--scratch',str(self.directory/'alternate')]]:
            with self.subTest(args=args),patch.object(w.sys,'argv',['witness',*args]),self.assertRaises(ValueError):w.main()

    def test_execute_refuses_alternate_budget_before_creating_files(self):
        alternate=self.directory/'alternate'
        args=['witness','--execute','--i-have-budget','--scratch',str(alternate)]
        with patch.object(w.sys,'argv',args),patch.object(w,'exclusive') as lock, \
             patch.object(w,'render') as render,self.assertRaisesRegex(ValueError,'fixed budget path'):
            w.main()
        lock.assert_not_called()
        render.assert_not_called()
        self.assertFalse(alternate.exists())
        self.assertEqual(w.BUDGET,Path('/home/paulca/.cache/p3b1-f4-work/witness-budget.json'))

    def test_definite_create_rejection_is_not_an_ambiguous_leak(self):
        self.aws.fail_before[('iam','create-role')]=w.AWSError('iam','create-role','AccessDenied')
        with self.assertRaisesRegex(ValueError,'AccessDenied'):self.run_lifecycle()
        self.assertFalse(self.j.data['leaked'])
        self.assertEqual(self.j.data['resources'][0]['state'],'rejected')
        self.assertFalse(any(op.startswith('delete') for _,op,p in self.aws.calls))

    def test_pending_create_not_visible_is_reported_as_unknown_not_gone(self):
        row=self.j.intent('role',self.s['role'])
        leaks=w.cleanup(self.aws,self.j,sleep=lambda _:None)
        self.assertEqual(leaks,[f'arn:aws:iam::{w.ACCOUNT}:role/'+self.s['role']])
        self.assertEqual(row['state'],'pending')
        self.assertIn('outcome unknown',row['cleanup_error'])

    def test_copy_cleanup_removes_all_exact_versions_and_markers_only(self):
        row=self.j.intent('copy',self.s['key'])
        for _ in range(2):
            self.aws._put(self.s['key'],b'copy',{'witness-owner':self.j.data['owner']})
        self.aws('s3api','delete-object',Bucket=w.BUCKET,Key=self.s['key'])
        sibling=self.s['key']+'-unrelated'
        self.aws._put(sibling,b'foreign')
        self.assertEqual(w.cleanup(self.aws,self.j,sleep=lambda _:None),[])
        self.assertFalse(self.aws.objects.get(self.s['key']))
        self.assertTrue(self.aws.objects[sibling])
        self.assertFalse(any(p.get('Key')==sibling for _,op,p in self.aws.calls if op=='delete-object'))

    def test_copy_cleanup_refuses_old_equal_or_unprovable_delete_markers(self):
        for age in ('old','equal','unknown','no-version'):
            with self.subTest(age=age):
                self.j.data['resources']=[]
                self.aws.objects.pop(self.s['key'],None)
                row=self.j.intent('copy',self.s['key'])
                version=self.aws._put(self.s['key'],b'ours',{'witness-owner':self.j.data['owner']})
                self.aws('s3api','delete-object',Bucket=w.BUCKET,Key=self.s['key'])
                marker=self.aws.objects[self.s['key']][-1]
                if age=='old':marker['LastModified']='2000-01-01T00:00:00+00:00'
                if age=='equal':marker['LastModified']=version['LastModified']
                if age=='unknown':marker.pop('LastModified')
                if age=='no-version':self.aws.objects[self.s['key']].remove(version)
                self.aws.calls.clear()
                self.assertEqual(w.cleanup(self.aws,self.j,sleep=lambda _:None),[f'arn:aws:s3:::{w.BUCKET}/'+self.s['key']])
                self.assertFalse(any(op=='delete-object' for _,op,_ in self.aws.calls))
                self.assertIn('LEAKED',self.output.getvalue())

    def test_copy_cleanup_timestamp_survives_partial_delete_and_restart(self):
        row=self.j.intent('copy',self.s['key'])
        self.aws._put(self.s['key'],b'ours',{'witness-owner':self.j.data['owner']})
        self.aws('s3api','delete-object',Bucket=w.BUCKET,Key=self.s['key'])
        self.aws.fail_after[('s3api','delete-object')]=RuntimeError('reply lost')
        self.assertEqual(w.cleanup(self.aws,self.j,sleep=lambda _:None),[])
        self.assertIn('owned_at',row['ids'])
        self.assertFalse(self.aws.objects.get(self.s['key']))

    def test_foreign_copy_version_is_never_deleted(self):
        row=self.j.intent('copy',self.s['key'])
        self.aws._put(self.s['key'],b'ours',{'witness-owner':self.j.data['owner']})
        self.aws._put(self.s['key'],b'foreign',{'witness-owner':'foreign'})
        self.assertEqual(w.cleanup(self.aws,self.j,sleep=lambda _:None),[f'arn:aws:s3:::{w.BUCKET}/'+self.s['key']])
        self.assertFalse(any(op=='delete-object' for _,op,p in self.aws.calls))

    def test_tampered_copy_checksum_stops_before_any_parameter_or_instance(self):
        original=self.aws._s3api_head_object
        def head(params,file):
            result=original(params,file)
            if params['Key']==self.s['key'] and params.get('ChecksumMode'):
                result['ChecksumSHA256']='wrong'
            return result
        with patch.object(self.aws,'_s3api_head_object',side_effect=head):
            with self.assertRaisesRegex(ValueError,'checksum'):self.run_lifecycle()
        self.assert_gone()
        self.assertFalse(any(op in ('put-parameter','run-instances') for _,op,p in self.aws.calls))

    def test_ssm_readback_mismatch_stops_before_launch(self):
        original=self.aws._ssm_get_parameter
        def get(params,file):
            result=original(params,file)
            if params.get('WithDecryption'):result['Parameter']['Value']='tampered'
            return result
        with patch.object(self.aws,'_ssm_get_parameter',side_effect=get):
            with self.assertRaisesRegex(ValueError,'SSM readback'):self.run_lifecycle()
        self.assert_gone()
        self.assertFalse(any(op=='run-instances' for _,op,p in self.aws.calls))

    def test_changed_pointer_and_new_floor_refuse_launch_without_widening_reads(self):
        original=self.aws._iam_get_instance_profile
        def get(params,file):
            result=original(params,file)
            self.aws._put(w.FLOOR_KEYS[0],b'new floor')
            return result
        with patch.object(self.aws,'_iam_get_instance_profile',side_effect=get):
            with self.assertRaisesRegex(ValueError,'floor now exists'):self.run_lifecycle()
        self.assert_gone()
        self.assertFalse(any(op=='run-instances' for _,op,p in self.aws.calls))

    def test_wrong_account_never_creates_or_deletes(self):
        with patch.object(self.aws,'_sts_get_caller_identity',return_value={'Account':'other'}):
            with self.assertRaisesRegex(ValueError,'wrong AWS account'):self.run_lifecycle()
        self.assertFalse(any(op.startswith(('create','delete','put','run','copy','terminate')) for _,op,p in self.aws.calls))

    def test_collector_timeout_still_terminates_and_persists_every_poll(self):
        with patch.object(self.aws,'_ec2_get_console_output',return_value={'Output':'still booting'}):
            with self.assertRaisesRegex(ValueError,'deadline'):self.run_lifecycle()
        self.assert_gone()
        self.assertEqual(len(list(self.directory.glob('console-*.log'))),120)
        self.assertEqual(self.j.data['cloud_init_status'],'running-or-unknown')



class AssertionTests(unittest.TestCase):
    def live_fixture(self):
        return json.loads((Path(__file__).parent / 'testdata/region-group-f4w1.json').read_text())

    def test_f4w1_reset_completed_even_though_systemd_forgot_exec_timestamp(self):
        e = self.live_fixture()
        self.assertEqual(w.properties(e, 'carlos-hairpin-reset')['ExecMainStartTimestampMonotonic'], '0')
        self.assertTrue(w.reset_completed(e))
        rows = {n.split()[0]: (ok, detail) for n, ok, detail in w.assertions(e)}
        self.assertTrue(rows['W20'][0])
        self.assertFalse(rows['W8'][0])
        self.assertFalse(rows['W9'][0])
        self.assertFalse(rows['P10'][0])
        self.assertEqual(rows['P10'][1], 'unit settings=PASS; live edge process privileges=FAIL; bind mount flags=PASS; no tenant execution probe')
        e['edge_process_status'] = 'NoNewPrivs:\t1\nCapEff:\t0000000000000400\n'
        self.assertTrue(next(ok for n, ok, detail in w.p_assertions(e, True) if n.startswith('P10 ')))

    def test_reset_needs_completed_current_boot_invocations_not_default_success(self):
        good = self.live_fixture()
        journal = good['commands']['carlos-hairpin-reset-journal']['out']
        mutations = [
            '', '-- No entries --\n',
            journal.replace('Starting carlos-hairpin-reset.service...', 'unrelated'),
            journal.replace('Finished carlos-hairpin-reset.service.', 'unrelated'),
            journal.replace('systemd[1]', 'carlos[1730]'),
            journal + '[   50.000000] host systemd[1]: Starting carlos-hairpin-reset.service...\n',
            journal + "[   50.000000] host systemd[1]: carlos-hairpin-reset.service: Failed with result 'exit-code'.\n",
        ]
        for out in mutations:
            with self.subTest(out=out):
                e = copy.deepcopy(good)
                e['commands']['carlos-hairpin-reset-journal']['out'] = out
                self.assertFalse(w.reset_completed(e))
        for name in ['carlos-hairpin-reset-journal', 'carlos-hairpin-reset-show']:
            e = copy.deepcopy(good)
            e['commands'][name] = {'rc': 1, 'out': ''}
            self.assertFalse(w.reset_completed(e))
        e = copy.deepcopy(good)
        e['commands']['carlos-hairpin-reset-show']['out'] = 'Result=exit-code\nExecMainStatus=1\n'
        self.assertFalse(w.reset_completed(e))

    def test_edge_run_requires_active_pid_as_well_as_exec_attempt(self):
        e = self.live_fixture()
        show = e['commands']['carlos-edge-show']['out']
        for active, pid, expected in [('failed', '1749', False), ('active', '0', False), ('active', '1749', True)]:
            with self.subTest(active=active, pid=pid):
                e['commands']['carlos-edge-show']['out'] = show.replace('ActiveState=failed', 'ActiveState=' + active).replace('MainPID=0', 'MainPID=' + pid).replace('ExecMainStatus=203', 'ExecMainStatus=0')
                self.assertEqual(next(ok for n, ok, detail in w.assertions(e) if n.startswith('W8 ')), expected)

    def evidence(self):
        command=lambda out,rc=0:dict(rc=rc,out=out)
        e={'commands':{},'files':{},'mounts':{},'launch_readback':{'instance':{'ImageId':w.AMI,
           'MetadataOptions':{'HttpTokens':'required','HttpPutResponseHopLimit':1}}}}
        c=e['commands']
        c['user']=command('carlos:x:999:999::/data:/usr/sbin/nologin\n')
        c['group']=command('carlos:x:999:\n')
        c['groups']=command('uid=999(carlos) gid=999(carlos) groups=999(carlos)\n')
        c['bootstrap-tools']=command('/usr/sbin/groupadd\n/usr/bin/chown\n/usr/bin/chmod\n/usr/bin/systemd-tmpfiles\n/usr/sbin/usermod\n')
        c['apt-masks']=command('masked\n'*5,1)
        c['link']=command(json.dumps([{'ifname':'carlos-hairpin','linkinfo':{'info_kind':'dummy'}}]))
        c['addresses']=command(json.dumps([{'ifname':'eth0','addr_info':[{'local':'10.0.0.5'}]},
                                           {'ifname':'carlos-hairpin','addr_info':[]}]))
        rules=[]
        for family,address in [('ip','169.254.169.254'),('ip6','fd00:ec2::254')]:
            rules.append({'rule':{'table':'carlos_group_imds','chain':'output','expr':[
                {'match':{'left':{'meta':{'key':'skuid'}},'op':'!=','right':{'set':[0,999]}}},
                {'match':{'left':{'payload':{'protocol':family,'field':'daddr'}},'op':'==','right':address}},
                {'reject':None}]}})
        c['nft-json']=command(json.dumps({'nftables':rules}))
        for i,p in enumerate(['/etc/carlos/group-identity.json','/etc/carlos/region-config.json',
                              '/etc/carlos/group.json','/etc/carlos/group-ingress.json'],2):
            e['files'][p]=dict(uid=0,gid=0,mode='0o644',nlink=1,regular=True,mtime=i)
        e['staging_observer']={'parent_before':{'dev':1,'noexec':False},'parent_after':{'dev':1,'noexec':False},
            'samples':[{'dev':1,'noexec':False,'uid':0,'gid':0,'mode':'0o700','mountinfo':'mounts','monotonic_ns':1,'ingress_absent':True}],
            'clock':'CLOCK_MONOTONIC','ingress_ns':5,'removed_ns':9,'finished_ns':10}
        for path,target in [('/var/run','/run'),('/var/lock','/run/lock')]:
            e['mounts'][path]=dict(probe=path,realpath=target,findmnt=command('mount details'))
        for path in ('/data/instances','/run/carlos/instances','/run/carlos/logs'):
            e['mounts'][path]=dict(probe=path,findmnt=command(path+' rw,nosuid,nodev,nosymfollow'))
        security=dict(ProtectSystem='strict',ProtectHome='yes',PrivateTmp='yes',PrivateDevices='yes',
                      ProtectKernelTunables='yes',ProtectKernelModules='yes',MemoryDenyWriteExecute='yes')
        edge=dict(security,User='carlos',Group='carlos',NoNewPrivileges='yes',
                  CapabilityBoundingSet='cap_net_bind_service',AmbientCapabilities='cap_net_bind_service')
        control=dict(security,User='',Group='',RestrictAddressFamilies='AF_UNIX AF_NETLINK',ReadWritePaths='/run/carlos-hairpin')
        for name,value in [('carlos-edge',edge),('carlos-instance-control',control)]:
            c[name+'-show']=command(''.join(k+'='+v+'\n' for k,v in value.items()))
        e['edge_process_status']='NoNewPrivs:\t1\nCapEff:\t0000000000000400\n'
        return e

    def test_all_p_assertions_accept_positive_evidence_then_reject_mutations(self):
        good=self.evidence()
        self.assertTrue(all(ok for n,ok,d in w.p_assertions(good,True)),w.p_assertions(good,True))
        cases=[
            ('P1',lambda e:e['launch_readback']['instance']['MetadataOptions'].update(HttpTokens='optional')),
            ('P2',lambda e:e['mounts']['/var/lock'].update(realpath='/elsewhere')),
            ('P3',lambda e:e['staging_observer']['samples'][0].update(noexec=True)),
            ('P4',lambda e:e['commands']['groups'].update(out='uid=998(carlos) gid=999(carlos)')),
            ('P5',lambda e:e['commands']['bootstrap-tools'].update(rc=1)),
            ('P6',lambda e:e['commands']['addresses'].update(out=json.dumps([{'ifname':'eth0','addr_info':[{'local':'54.77.110.223'}]}]))),
            ('P7',lambda e:e['commands']['apt-masks'].update(out='masked\n'*4)),
            ('P9',lambda e:e['files']['/etc/carlos/group-identity.json'].update(nlink=2)),
            ('P10',lambda e:e.update(edge_process_status='NoNewPrivs:\t0\nCapEff:\t0000000000000400\n')),
        ]
        for number,mutate in cases:
            with self.subTest(number=number):
                e=copy.deepcopy(good);mutate(e)
                rows={n.split()[0]:ok for n,ok,d in w.p_assertions(e,True)}
                self.assertFalse(rows[number])
        self.assertFalse(next(ok for n,ok,d in w.p_assertions(good,False) if n.startswith('P8 ')))

    def test_mount_parent_alone_is_not_historical_leaf_evidence(self):
        e=self.evidence();e['staging_observer']['samples']=[]
        self.assertFalse(w.staging_mount_ok(e))
        e=self.evidence();e['staging_observer']['removed_ns']=0
        self.assertFalse(w.staging_mount_ok(e))

    def test_staging_order_uses_only_monotonic_observations(self):
        e=self.evidence()
        self.assertTrue(w.staging_mount_ok(e))
        e['files']['/etc/carlos/group-ingress.json']['mtime']=-9999999999999999
        self.assertTrue(w.staging_mount_ok(e))
        e['staging_observer']['clock']='CLOCK_REALTIME'
        self.assertFalse(w.staging_mount_ok(e))
        e['staging_observer']['clock']='CLOCK_MONOTONIC'
        e['staging_observer']['samples'][0]['ingress_absent']=False
        self.assertFalse(w.staging_mount_ok(e))

    def test_publication_requires_actual_denial_and_no_admission_open(self):
        e=self.evidence()
        e['commands']['carlos-edge-journal']={'rc':0,'out':'agent: edges file pass failed (#1): PutObject AccessDenied\n'}
        self.assertTrue(next(ok for n,ok,d in w.assertions(e) if n.startswith('W9 ')))
        e['commands']['carlos-edge-journal']['out']+='tenant admission is open\n'
        self.assertFalse(next(ok for n,ok,d in w.assertions(e) if n.startswith('W9 ')))



class AdapterTests(unittest.TestCase):
    def test_get_object_uses_required_cli_flags_and_local_outfile(self):
        result=__import__('subprocess').CompletedProcess([],0,stdout='{"VersionId":"v"}',stderr='')
        with patch.object(w.subprocess,'run',return_value=result) as run,redirect_stdout(io.StringIO()):
            self.assertEqual(w.AWS()('s3api','get-object',Bucket=w.BUCKET,Key=w.POINTER_KEY,
                                   VersionId='v',_file=Path('/safe/out.json')),{'VersionId':'v'})
        args=run.call_args.args[0]
        self.assertNotIn('--cli-input-json',args)
        self.assertEqual(args[args.index('--bucket')+1],w.BUCKET)
        self.assertEqual(args[args.index('--key')+1],w.POINTER_KEY)
        self.assertEqual(args[-1],'/safe/out.json')
        self.assertEqual(run.call_args.kwargs['env']['AWS_MAX_ATTEMPTS'],'1')

    def test_run_instances_passes_fileb_and_omits_json_user_data(self):
        with tempfile.TemporaryDirectory() as tmp:
            raw=w.user_data(b'#!/bin/sh\ntrue\n',b'collector')
            path=w.write_user_data(Path(tmp),raw)
            result=__import__('subprocess').CompletedProcess([],0,stdout='{}',stderr='')
            with patch.object(w.subprocess,'run',return_value=result) as run,redirect_stdout(io.StringIO()):
                w.AWS()('ec2','run-instances',_user_data=path,ImageId=w.AMI)
                args=run.call_args.args[0]
                self.assertEqual(args[args.index('--user-data')+1],'fileb://'+str(path))
                self.assertNotIn('UserData',json.loads(args[args.index('--cli-input-json')+1]))
                with self.assertRaisesRegex(ValueError,'raw user-data'):
                    w.AWS()('ec2','run-instances',UserData=base64.b64encode(raw).decode())

    def test_aws_error_code_is_exact_and_access_denied_is_not_absence(self):
        result=__import__('subprocess').CompletedProcess([],254,stdout='',stderr='An error occurred (AccessDenied) when calling the HeadObject operation: denied')
        with patch.object(w.subprocess,'run',return_value=result),redirect_stdout(io.StringIO()):
            with self.assertRaises(w.AWSError) as error:
                w.absent(w.AWS(),'s3api','head-object',{'404'},Bucket=w.BUCKET,Key=w.FLOOR_KEYS[0])
        self.assertEqual(error.exception.code,'AccessDenied')

    def test_cleanup_preview_is_readonly_and_limited_to_journal(self):
        with tempfile.TemporaryDirectory() as tmp:
            j=w.Journal(Path(tmp)/'journal.json',w.scope('preview'),dry=True)
            j.intent('role',j.data['scope']['role'])
            before=j.path.read_bytes()
            calls=w.cleanup_preview(j)
            self.assertEqual(j.path.read_bytes(),before)
            self.assertIn(('iam','delete-role',{'RoleName':j.data['scope']['role']}),calls)
            self.assertFalse(any(service in ('ssm','ec2') and op.startswith(('delete','terminate')) for service,op,args in calls))


if __name__=='__main__':unittest.main()
