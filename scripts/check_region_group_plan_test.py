import copy
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

GATE = Path(__file__).with_name('check-region-group-plan.py')
FIXED = 'module.deployment["dev"].module.ie.aws_instance.host'
EIP = 'module.probe.aws_eip.public["eu-west-1a"]'


def resource(address=FIXED, kind='aws_instance', name='host', before=None,
             after=None, actions=None, unknown=None, **extra):
    return dict(address=address, mode='managed', type=kind, name=name,
                change=dict(actions=actions or ['update'], before=before,
                            after=after, after_unknown=unknown or {}), **extra)


def plan(*resources):
    return dict(format_version='1.2', resource_changes=list(resources))


class GateTests(unittest.TestCase):
    def test_alert_publish_disposable(self):
        address = GROUP + 'aws_iam_role_policy.alert_publish[0]'
        values = {'name': 'carlos-dev-ie-group-alert-publish', 'role': 'carlos-dev-ie-group',
                  'policy': json.dumps({'Version': '2012-10-17', 'Statement': [{
                      'Effect': 'Allow', 'Action': ['sns:Publish'],
                      'Resource': ['arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts']}]})}
        creation = self.fixture('tofu-1.12-group-create.json')
        creation['resource_changes'].append(resource(address, 'aws_iam_role_policy',
            'alert_publish', None, values, actions=['create']))
        self.gate(creation, 0)
        deletion = self.fixture('tofu-1.12-group-partial-destroy.json')
        deletion['resource_changes'].append(resource(address, 'aws_iam_role_policy',
            'alert_publish', values, None, actions=['delete']))
        self.gate(deletion, 0)
        self.gate(deletion, 0, cleanup=group_manifest(deletion, creation, [address]))
        for prefix in [FIXED_MODULE, 'module.host_ie_group_other.',
                       GROUP + 'module.child.', '']:
            with self.subTest(prefix=prefix):
                born, gone = copy.deepcopy(creation), copy.deepcopy(deletion)
                for doc in [born, gone]:
                    doc['resource_changes'][-1]['address'] = prefix + 'aws_iam_role_policy.alert_publish[0]'
                self.gate(gone, 1, cleanup=group_manifest(
                    gone, born, [gone['resource_changes'][-1]['address']]))

    def test_alert_publish_cannot_modify_fixed_role(self):
        for prefix in [GROUP, FIXED_MODULE, 'module.other.', '']:
            for actions in [['create'], ['update'], ['delete']]:
                with self.subTest(prefix=prefix, actions=actions):
                    document = self.fixture('tofu-1.12-group-create.json')
                    before = {'name': 'alert-publish', 'role': 'carlos-dev-ie', 'policy': '{}'}
                    after = dict(before, policy='{"Statement": []}')
                    document['resource_changes'] = [resource(
                        prefix + 'aws_iam_role_policy.alert_publish[0]', 'aws_iam_role_policy',
                        'alert_publish', None if actions == ['create'] else before,
                        None if actions == ['delete'] else after, actions=actions)]
                    self.assertIn('fixed box resources cannot be changed', self.gate(document, 1).stderr)
        document = self.fixture('tofu-1.12-group-create.json')
        document['resource_changes'] = [resource(
            FIXED_MODULE + 'aws_iam_role_policy.alert_publish[0]', 'aws_iam_role_policy',
            'alert_publish', after={'role': 'carlos-dev-ie', 'policy': '{}'}, actions=['create'])]
        self.gate(document, 1, allow=[{'address': '*', 'attribute': '*',
                  'before': None, 'after': '*', 'purpose': 'alert grant', 'approval': 'test'}])

    def test_unknown_foreign_identity(self):
        for kind, field in [('aws_ec2_instance_state', 'instance_id'),
                            ('aws_volume_attachment', 'instance_id'),
                            ('aws_network_interface_attachment', 'network_interface_id'),
                            ('aws_iam_role_policy', 'role'),
                            ('aws_eip_association', 'allocation_id')]:
            with self.subTest(kind=kind):
                document = self.fixture('fixed-identities.json')
                document['resource_changes'] = [resource(
                    f'module.foreign.{kind}.ambiguous', kind, 'ambiguous',
                    after={}, actions=['create'], unknown={field: True})]
                self.gate(document, 1)

    def test_unknown_nested_identity_and_entire_shape(self):
        for value in [True, {'network_interface': [{'network_interface_id': True}]},
                      {'connection': {'instance_id': True}}, {'connection': {'role': True}}]:
            document = self.fixture('fixed-identities.json')
            document['resource_changes'] = [resource('module.foreign.custom_resource.unknown',
                'custom_resource', 'unknown', after={}, actions=['create'], unknown=value)]
            self.gate(document, 1)

    def test_resolved_group_role_provenance(self):
        role = resource('module.group.aws_iam_role.host', 'aws_iam_role', 'host',
                        after={'name': 'new-group-role'}, actions=['create'], unknown={'id': True})
        group = resource('module.group.aws_autoscaling_group.group[0]', 'aws_autoscaling_group', 'group',
                         after={'name': 'new-group', 'min_size': 2, 'max_size': 2, 'desired_capacity': 2},
                         actions=['create'])
        policy = resource('module.group.aws_iam_role_policy.group[0]', 'aws_iam_role_policy', 'group',
                          after={'policy': '{}'}, actions=['create'], unknown={'role': True})
        document = plan(role, group, policy)
        document['configuration'] = {'root_module': {'module_calls': {'group': {'module': {
            'resources': [
                {'address': 'aws_iam_role.host', 'expressions': {'name': {'constant_value': 'new-group-role'}}},
                {'address': 'aws_iam_role_policy.group', 'expressions': {'role': {'references': ['aws_iam_role.host.id', 'aws_iam_role.host']}}}
            ]}}}}}
        self.gate(document, 0)
        for mutation in ['no-config', 'foreign-reference', 'existing-role', 'no-asg', 'unknown-name']:
            bad = copy.deepcopy(document)
            if mutation == 'no-config':
                del bad['configuration']
            elif mutation == 'foreign-reference':
                bad['configuration']['root_module']['module_calls']['group']['module']['resources'][1]['expressions']['role']['references'] = ['module.fixed.aws_iam_role.host.id']
            elif mutation == 'existing-role':
                bad['resource_changes'][0]['change'].update(before={'name': 'new-group-role'}, actions=['no-op'], after_unknown={})
            elif mutation == 'no-asg':
                bad['resource_changes'].pop(1)
            else:
                bad['resource_changes'][0]['change']['after_unknown']['name'] = True
            with self.subTest(mutation=mutation):
                self.gate(bad, 1)

    def fixture(self, name):
        return json.loads((GATE.parent / 'testdata/region-group-plan' / name).read_text())

    def test_review_fixed_identity_probes(self):
        for probe in self.fixture('fixed-identity-probes.json'):
            with self.subTest(probe=probe['probe']):
                document = self.fixture('fixed-identities.json')
                document['resource_changes'] = [probe['resource']]
                result = self.gate(document, 1)
                self.assertIn('fixed box resources cannot be changed', result.stderr)

    def test_review_guarded_rename_then_change(self):
        for kind, old_name, new_name, values in [
            ('aws_eip', 'host', 'public', {'id': 'eipalloc-fixed', 'instance': 'i-fixed'}),
            ('aws_security_group', 'host', 'nlb', {'id': 'sg-fixed'}),
            ('aws_cloudwatch_metric_alarm', 'host_auto_recover', 'renamed', {'id': 'alarm-fixed'}),
            ('aws_eip', 'public', 'renamed', {'id': 'eipalloc-protected'}),
            ('aws_autoscaling_group', 'group', 'renamed',
             {'min_size': 2, 'max_size': 2, 'desired_capacity': 2})
        ]:
            with self.subTest(kind=kind, step='rename'):
                moved = resource(f'module.probe.{kind}.{new_name}[0]', kind, new_name,
                                 values, values, actions=['no-op'],
                                 previous_address=f'module.ie.{kind}.{old_name}')
                self.gate(plan(moved), 1)
            with self.subTest(kind=kind, step='index-only'):
                moved['address'] = f'module.probe.{kind}.{old_name}[0]'
                moved['name'] = old_name
                self.gate(plan(moved), 0)
        # Even a previously renamed EIP must not detach the still-fixed instance.
        document = self.fixture('fixed-identities.json')
        document['resource_changes'] = [resource(EIP, 'aws_eip', 'public',
            {'id': 'eipalloc-other', 'instance': 'i-fixed'},
            {'id': 'eipalloc-other', 'instance': 'i-other'})]
        self.gate(document, 1)

    def test_fixed_identity_sources_and_nested_references(self):
        baseline = self.fixture('fixed-identities.json')
        resources = baseline['prior_state']['values']['root_module']['child_modules'][0]['resources']
        identities = ['i-fixed', 'eni-fixed', 'eni-secondary', 'eipalloc-fixed', '192.0.2.1',
                      'sg-fixed', 'host-role', 'role-fixed-id', 'arn:aws:iam::123456789012:role/host-role',
                      'host-profile', 'profile-fixed-id',
                      'arn:aws:iam::123456789012:instance-profile/host-profile']
        for source in ['prior_state', 'planned_values', 'before', 'after']:
            for identity in identities:
                with self.subTest(source=source, identity=identity):
                    document = plan()
                    if source == 'prior_state':
                        document['prior_state'] = baseline['prior_state']
                    elif source == 'planned_values':
                        document['planned_values'] = baseline['prior_state']['values']
                    else:
                        document['resource_changes'] = [resource(r['address'], r['type'], r['name'],
                            r['values'], r['values'], actions=['no-op']) for r in resources]
                    values = {'nested': [{'reference': identity}]}
                    probe = resource('module.any.custom_resource.probe', 'custom_resource', 'probe',
                                     None if source != 'before' else values,
                                     values if source != 'before' else {'nested': []},
                                     actions=['create'] if source != 'before' else ['update'])
                    document['resource_changes'].insert(0, probe)
                    self.gate(document, 1)

    def test_fixed_identity_attachment_exception_is_narrow(self):
        for actions, expected in [(['create'], 0), (['delete'], 0), (['update'], 1),
                                  (['delete', 'create'], 1), (['create', 'delete'], 1),
                                  (['no-op'], 0)]:
            with self.subTest(actions=actions):
                document = self.fixture('fixed-identities.json')
                old = {'target_id': 'i-fixed', 'port': 80}
                new = dict(old, port=443) if actions == ['update'] else old
                document['resource_changes'] = [resource('aws_lb_target_group_attachment.fixed',
                    'aws_lb_target_group_attachment', 'fixed', None if actions == ['create'] else old,
                    None if actions == ['delete'] else new, actions=actions,
                    unknown={'id': True} if actions == ['create'] else {})]
                self.gate(document, expected)

    def test_fixed_identity_allow_list_and_cleanup_order(self):
        document = self.fixture('fixed-identities.json')
        address = 'aws_ec2_instance_state.probe'
        document['resource_changes'] = [resource(address, 'aws_ec2_instance_state', 'probe',
            {'instance_id': 'i-fixed', 'state': 'running'},
            {'instance_id': 'i-fixed', 'state': 'stopped'})]
        entry = dict(address=address, attribute='/state', before='running', after='stopped',
                     purpose='Reviewed state change', approval='review-123')
        self.gate(document, 0, allow=[entry])
        document['resource_changes'][0]['change']['after_unknown'] = {'id': True}
        self.gate(document, 1, allow=[entry])
        document['resource_changes'] = [resource(EIP, 'aws_eip', 'public',
            {'id': 'eipalloc-probe', 'instance': 'i-fixed'}, None, actions=['delete'])]
        manifest = dict(purpose='End probe', approval='review-123',
            resources=[dict(address=EIP, allocation_id='eipalloc-probe')],
            creation_plan=plan(resource(EIP, 'aws_eip', 'public', None, {}, actions=['create'])))
        self.gate(document, 1, cleanup=manifest)

    def test_empty_plan_refused(self):
        self.gate(plan(), 1)

    def test_related_allow_list_cannot_allow_asg_decrease(self):
        document = self.fixture('fixed-identities.json')
        address = 'aws_autoscaling_group.group'
        before = dict(min_size=2, max_size=2, desired_capacity=2,
                      tag=[dict(key='fixed-reference', value='i-fixed')])
        document['resource_changes'] = [resource(address, 'aws_autoscaling_group', 'group',
            before, dict(before, desired_capacity=1))]
        entry = dict(address=address, attribute='/desired_capacity', before=2, after=1,
                     purpose='Reviewed change', approval='review-123')
        self.gate(document, 1, allow=[entry])

    def test_related_managed_read_is_refused(self):
        document = self.fixture('fixed-identities.json')
        document['resource_changes'] = [resource('custom_resource.probe', 'custom_resource', 'probe',
            None, {'reference': 'i-fixed'}, actions=['read'])]
        self.gate(document, 1)

    def test_planned_new_host_identity_is_not_preexisting(self):
        row = resource('module.new.aws_iam_role.host', 'aws_iam_role', 'host',
                       None, {'name': 'new-role'}, actions=['create'], unknown={'arn': True})
        document = plan(row)
        document['planned_values'] = {'root_module': {'child_modules': [{'resources': [
            dict(address=row['address'], mode='managed', type=row['type'], name=row['name'],
                 values=row['change']['after'])]}]}}
        self.gate(document, 0)

    def gate(self, document, expected, allow=None, cleanup=None):
        with tempfile.TemporaryDirectory(dir=os.environ.get('TMPDIR')) as tmp:
            root = Path(tmp)
            path = root / 'plan.json'
            path.write_text(json.dumps(document))
            args = [sys.executable, str(GATE), str(path)]
            for flag, value in [('--allow-list', allow), ('--cleanup-manifest', cleanup)]:
                if value is not None:
                    path = root / (flag[2:] + '.json')
                    path.write_text(json.dumps(value))
                    args.extend([flag, str(path)])
            result = subprocess.run(args, text=True, capture_output=True)
            self.assertEqual(expected, result.returncode, result.stdout + result.stderr)
            return result

    def test_regional_alarm_fixture(self):
        document = self.fixture('regional-alarms.json')
        self.gate(document, 0)
        alarms = document['resource_changes']
        self.assertEqual(6, len(alarms))
        for row in alarms:
            self.assertNotIn('InstanceId', row['change']['after']['dimensions'])
        # The same create carrying a fixed InstanceId must still be refused.
        alarms[0]['change']['after']['dimensions']['InstanceId'] = 'i-fixed'
        self.gate(document, 1)

    def test_saved_plan_fixtures(self):
        for name, expected in [('new-ingress.json', 0), ('targeted-fixed-user-data.json', 1),
                               ('unchanged-move.json', 0), ('fixed-eip-reassociation.json', 1)]:
            with self.subTest(name=name):
                document = json.loads((GATE.parent / 'testdata/region-group-plan' / name).read_text())
                self.gate(document, expected)

    def test_tofu_1_12_identity_fields(self):
        # Both fixtures come from a real OpenTofu 1.12.5 saved plan (fake account and ids).
        self.gate(self.fixture('tofu-1.12-identity.json'), 0)
        replace = self.fixture('tofu-1.12-fixed-replace.json')
        refused = self.gate(replace, 1).stderr
        self.assertIn('aws_instance.host', refused)
        for row in replace['resource_changes']:
            for key in ['before_identity', 'after_identity']:
                row['change'].pop(key, None)
        self.assertEqual(refused, self.gate(replace, 1).stderr)
        identity = {'account_id': '123456789012', 'id': 'i-fixed', 'region': 'eu-west-1'}
        update = resource(before={'id': 'i-fixed', 'user_data': 'old'},
                          after={'id': 'i-fixed', 'user_data': 'new'})
        update['change'].update(before_identity=identity, after_identity=identity)
        result = self.gate(plan(update), 1)
        self.assertIn('fixed box resources cannot be changed', result.stderr)
        for value in ['i-fixed', ['i-fixed'], True]:
            with self.subTest(identity=value):
                noop = resource(before={'id': 'i-fixed'}, after={'id': 'i-fixed'},
                                actions=['no-op'])
                noop['change']['after_identity'] = value
                self.gate(plan(noop), 1)

    def test_fixed_updates_and_targeted_closure(self):
        for attr in ['user_data', 'instance_type', 'iam_instance_profile', 'root_block_device']:
            with self.subTest(attr=attr):
                self.gate(plan(resource(before={attr: 'old'}, after={attr: 'new'})), 1)
        self.gate(plan(resource(before={'user_data': 'old'}, after={'user_data': 'new'}),
                       resource('module.probe.aws_lb.nlb', 'aws_lb', 'nlb',
                                after={}, actions=['create'], unknown={'arn': True})), 1)

    def test_all_fixed_resource_names_at_any_module_path(self):
        names = {'aws_instance': ['host', 'another_fixed_box'],
                 'aws_security_group': ['host'],
                 'aws_iam_role': ['host'], 'aws_iam_instance_profile': ['host'],
                 'aws_iam_role_policy': ['host_buckets', 'host_route53', 'host_steering',
                     'host_costexplorer', 'host_metrics', 'host_ssm_parameter_scope',
                     'host_release_key_deny', 'host_store', 'host_console_mail',
                     'host_store_scan', 'host_terminations'],
                 'aws_iam_role_policy_attachment': ['host_ssm'],
                 'aws_iam_policy': ['store_user_boundary'], 'aws_eip': ['host'],
                 'aws_security_group_rule': ['host_extra'],
                 'aws_vpc_security_group_ingress_rule': ['extra'],
                 'aws_vpc_security_group_egress_rule': ['extra']}
        for kind, units in names.items():
            for name in units:
                with self.subTest(kind=kind, name=name):
                    self.gate(plan(resource(f'module.any[0].{kind}.{name}', kind, name,
                                            {'id': 'old'}, {'id': 'new'})), 1)

    def test_fixed_actions_unknowns_and_moves(self):
        for actions in [['delete'], ['delete', 'create'], ['create', 'delete'], ['forget'], ['read']]:
            self.gate(plan(resource(before={'id': 'i-fixed'}, after=None, actions=actions)), 1)
        for unknown in [{'user_data': True}, {'root_block_device': [True]}, True, {'x': 'unknown'}]:
            self.gate(plan(resource(before={'id': 'i-fixed'}, after={'id': 'i-fixed'},
                                    actions=['no-op'], unknown=unknown)), 1)
        moved = resource(before={'id': 'i-fixed'}, after={'id': 'i-fixed'},
                         actions=['no-op'], previous_address='aws_instance.host')
        self.gate(plan(moved), 0)
        moved['change']['after']['x'] = 'drift'
        self.gate(plan(moved), 1)
        self.gate(plan(resource('aws_iam_role.renamed', 'aws_iam_role', 'renamed',
                               {'name': 'old'}, {'name': 'new'},
                               previous_address='aws_iam_role.host')), 1)

    def test_create_unknowns_are_allowed(self):
        self.gate(plan(resource('module.probe.aws_lb.nlb', 'aws_lb', 'nlb',
                                after={'internal': False}, actions=['create'], unknown={'arn': True}),
                       resource(EIP, 'aws_eip', 'public', after={'domain': 'vpc'},
                                actions=['create'], unknown={'id': True, 'public_ip': True}),
                       resource('module.new.aws_autoscaling_group.group', 'aws_autoscaling_group',
                                'group', after={'min_size': 2, 'max_size': 2, 'desired_capacity': 2},
                                actions=['create'], unknown={'arn': True})), 0)

    def test_asg_decrease_unknown_delete(self):
        baseline = dict(min_size=2, max_size=2, desired_capacity=2)
        for attr in baseline:
            updated = dict(baseline, **{attr: 1})
            self.gate(plan(resource('aws_autoscaling_group.group', 'aws_autoscaling_group',
                                    'group', baseline, updated)), 1)
        self.gate(plan(resource('aws_autoscaling_group.group', 'aws_autoscaling_group',
                                'group', baseline, baseline, unknown={'min_size': True})), 1)
        self.gate(plan(resource('aws_autoscaling_group.group', 'aws_autoscaling_group',
                                'group', baseline, None, actions=['delete'])), 1)
        self.gate(plan(resource('aws_autoscaling_group.group', 'aws_autoscaling_group',
                                'group', baseline, dict(min_size=3, max_size=3, desired_capacity=3))), 0)

    def test_asg_planned_increase_after_standby_drift(self):
        baseline = dict(min_size=2, max_size=2, desired_capacity=2)
        standby = dict(baseline, min_size=1, desired_capacity=1)
        document = plan(resource('aws_autoscaling_group.group', 'aws_autoscaling_group',
                                 'group', standby, baseline))
        document['resource_drift'] = [resource('aws_autoscaling_group.group',
            'aws_autoscaling_group', 'group', baseline, standby)]
        self.gate(document, 0)

    def test_asg_planned_sizes_against_last_applied_drift(self):
        for attr in ['min_size', 'max_size', 'desired_capacity']:
            for applied, live, planned, expected in [(3, 1, 2, 1), (3, 1, 1, 1),
                                                      (2, 1, 2, 0), (3, 2, 1, 1)]:
                with self.subTest(attr=attr, applied=applied, live=live, planned=planned):
                    baseline = dict(min_size=1, max_size=3, desired_capacity=1)
                    before = dict(baseline, **{attr: live})
                    after = dict(baseline, **{attr: planned})
                    document = plan(resource('aws_autoscaling_group.group',
                        'aws_autoscaling_group', 'group', before, after,
                        actions=['no-op'] if live == planned else ['update']))
                    document['resource_drift'] = [resource('aws_autoscaling_group.group',
                        'aws_autoscaling_group', 'group',
                        dict(baseline, **{attr: applied}), before)]
                    result = self.gate(document, expected)
                    if expected:
                        self.assertIn('would decrease', result.stderr)

    def test_asg_planned_decrease_from_refreshed_size(self):
        for old, new, drifted in [(2, 1, False), (3, 2, True)]:
            with self.subTest(drifted=drifted):
                before = dict(min_size=old, max_size=3, desired_capacity=old)
                after = dict(min_size=new, max_size=3, desired_capacity=new)
                document = plan(resource('aws_autoscaling_group.group',
                    'aws_autoscaling_group', 'group', before, after))
                if drifted:
                    document['resource_drift'] = [resource('aws_autoscaling_group.group',
                        'aws_autoscaling_group', 'group', after, before)]
                self.assertIn('would decrease', self.gate(document, 1).stderr)

    def test_asg_drift_keeps_delete_and_shape_refusals(self):
        baseline = dict(min_size=2, max_size=2, desired_capacity=2)
        for mutation in ['delete', 'replace', 'unknown', 'missing', 'boolean', 'negative']:
            with self.subTest(mutation=mutation):
                document = plan(resource('aws_autoscaling_group.group',
                    'aws_autoscaling_group', 'group', baseline, baseline, actions=['no-op']))
                drift = resource('aws_autoscaling_group.group', 'aws_autoscaling_group',
                                 'group', baseline, dict(baseline))
                change = drift['change']
                if mutation == 'delete':
                    change.update(actions=['delete'], after=None)
                elif mutation == 'replace':
                    change['actions'] = ['delete', 'create']
                elif mutation == 'unknown':
                    change['after_unknown'] = {'min_size': True}
                elif mutation == 'missing':
                    del change['after']['min_size']
                else:
                    change['after']['min_size'] = True if mutation == 'boolean' else -1
                document['resource_drift'] = [drift]
                message = 'would decrease' if mutation in ['delete', 'replace'] else 'cannot safely read'
                self.assertIn(message, self.gate(document, 1).stderr)

    def test_fixed_eip_reassociation_and_ingress_protection(self):
        self.gate(plan(resource('aws_eip.host', 'aws_eip', 'host',
                                {'instance': 'i-old'}, {'instance': 'i-new'})), 1)
        for actions in [['delete'], ['delete', 'create'], ['create', 'delete']]:
            self.gate(plan(resource(EIP, 'aws_eip', 'public', {'id': 'eipalloc-new'},
                                    None if actions == ['delete'] else {'id': 'eipalloc-other'},
                                    actions=actions)), 1)
        self.gate(plan(resource(EIP, 'aws_eip', 'public', {'id': 'eipalloc-new'},
                                {'id': 'eipalloc-new'}, unknown={'public_ip': True})), 1)

    def test_exact_attribute_allow_list(self):
        change = resource(before={'instance_type': 't4g.small', 'user_data': 'old'},
                          after={'instance_type': 't4g.medium', 'user_data': 'old'})
        entry = dict(address=FIXED, attribute='/instance_type', before='t4g.small',
                     after='t4g.medium', purpose='Reviewed resize', approval='review-123')
        self.gate(plan(change), 0, allow=[entry])
        for field, value in [('address', '*'), ('attribute', ''), ('attribute', '/*'),
                             ('before', 'wrong'), ('approval', '')]:
            bad = dict(entry, **{field: value})
            self.gate(plan(change), 1, allow=[bad])
        change['change']['after']['user_data'] = 'new'
        self.gate(plan(change), 1, allow=[entry])
        change['change']['actions'] = ['delete', 'create']
        self.gate(plan(change), 1, allow=[entry])

    def test_allow_list_nested_attribute(self):
        change = resource(before={'root_block_device': [{'volume_size': 20, 'encrypted': True}]},
                          after={'root_block_device': [{'volume_size': 30, 'encrypted': True}]})
        entry = dict(address=FIXED, attribute='/root_block_device/0/volume_size', before=20, after=30,
                     purpose='Reviewed volume growth', approval='review-123')
        self.gate(plan(change), 0, allow=[entry])
        change['change']['after']['root_block_device'][0]['encrypted'] = False
        self.gate(plan(change), 1, allow=[entry])

    def test_allow_list_cannot_hide_unknown_or_moved_drift(self):
        entry = dict(address=FIXED, attribute='/user_data', before='old', after='new',
                     purpose='Reviewed change', approval='review-123')
        change = resource(before={'user_data': 'old'}, after={'user_data': 'new'},
                          unknown={'user_data': True})
        self.gate(plan(change), 1, allow=[entry])
        change['change']['after_unknown'] = {}
        change['previous_address'] = 'aws_instance.host'
        self.gate(plan(change), 1, allow=[entry])

    def test_cleanup_manifest_requires_creation_evidence(self):
        cleanup_plan = plan(resource(EIP, 'aws_eip', 'public', {'id': 'eipalloc-probe'},
                                     None, actions=['delete']))
        manifest = dict(purpose='End the disposable dev probe', approval='review-123',
                        resources=[dict(address=EIP, allocation_id='eipalloc-probe')],
                        creation_plan=plan(resource(EIP, 'aws_eip', 'public', None,
                                                   {'domain': 'vpc'}, actions=['create'],
                                                   unknown={'id': True})))
        self.gate(cleanup_plan, 0, cleanup=manifest)
        for mutation in ['fixed', 'preexisting', 'wrong-id', 'missing-evidence', 'imported']:
            bad = copy.deepcopy(manifest)
            if mutation == 'fixed':
                bad['resources'][0]['address'] = FIXED
            elif mutation == 'preexisting':
                bad['creation_plan']['resource_changes'][0]['change']['before'] = {'id': 'eipalloc-probe'}
            elif mutation == 'wrong-id':
                bad['resources'][0]['allocation_id'] = 'eipalloc-other'
            elif mutation == 'missing-evidence':
                del bad['creation_plan']
            else:
                bad['creation_plan']['resource_changes'][0]['change']['importing'] = {'id': 'eipalloc-probe'}
            with self.subTest(mutation=mutation):
                self.gate(cleanup_plan, 1, cleanup=bad)
        # A pre-existing allocation cannot be relabelled as disposable.
        bad = copy.deepcopy(manifest)
        bad['creation_plan']['prior_state'] = {'values': {'root_module': {'resources': [
            dict(address='aws_eip.regional', mode='managed', type='aws_eip',
                 name='regional', values={'id': 'eipalloc-probe'})]}}}
        self.gate(cleanup_plan, 1, cleanup=bad)

    def test_rule_creation_cannot_modify_fixed_sg(self):
        sg = resource('module.ie.aws_security_group.host', 'aws_security_group', 'host',
                      {'id': 'sg-fixed'}, {'id': 'sg-fixed'}, actions=['no-op'])
        rule = resource('aws_vpc_security_group_ingress_rule.added',
                        'aws_vpc_security_group_ingress_rule', 'added', None,
                        {'security_group_id': 'sg-fixed'}, actions=['create'])
        self.gate(plan(sg, rule), 1)
        rule['change']['after'] = {}
        rule['change']['after_unknown'] = {'security_group_id': True}
        self.gate(plan(sg, rule), 1)
        rule['change']['after'] = {'security_group_id': 'sg-new'}
        rule['change']['after_unknown'] = {}
        self.gate(plan(sg, rule), 0)

    def test_new_policy_or_association_cannot_change_fixed_host(self):
        role = resource('module.ie.aws_iam_role.host', 'aws_iam_role', 'host',
                        {'name': 'fixed-role'}, {'name': 'fixed-role'}, actions=['no-op'])
        for kind, name, after in [
            ('aws_iam_role_policy', 'host_route53', {'role': 'fixed-role', 'policy': '{}'}),
            ('aws_iam_role_policy_attachment', 'renamed', {'role': 'fixed-role', 'policy_arn': 'arn:policy'}),
            ('aws_eip_association', 'rebind', {'allocation_id': 'eipalloc-fixed', 'instance_id': 'i-other'})
        ]:
            with self.subTest(kind=kind):
                eip = resource('module.ie.aws_eip.host', 'aws_eip', 'host',
                               {'id': 'eipalloc-fixed'}, {'id': 'eipalloc-fixed'}, actions=['no-op'])
                self.gate(plan(role, eip, resource(f'module.ie.{kind}.{name}', kind, name,
                                                  None, after, actions=['create'])), 1)
        self.gate(plan(resource('module.new.aws_iam_role.host', 'aws_iam_role', 'host',
                                None, {'name': 'new-role'}, actions=['create'], unknown={'arn': True})), 0)

    def test_cleanup_rejects_borrowed_address_from_read(self):
        birth = resource(EIP, 'aws_eip', 'public', None, {}, actions=['create'], unknown={'id': True})
        borrowed = resource('data.aws_eip.regional', 'aws_eip', 'regional', None,
                            {'id': 'eipalloc-borrowed'}, actions=['read'])
        borrowed['mode'] = 'data'
        manifest = dict(purpose='End the disposable probe', approval='review-123',
                        resources=[dict(address=EIP, allocation_id='eipalloc-borrowed')],
                        creation_plan=plan(birth, borrowed))
        self.gate(plan(resource(EIP, 'aws_eip', 'public', {'id': 'eipalloc-borrowed'},
                                None, actions=['delete'])), 1, cleanup=manifest)

    def test_noop_and_type_sensitive_values(self):
        self.gate(plan(resource(before={'id': 'i-fixed'}, after={'id': 'i-fixed'},
                                actions=['no-op'])), 0)
        self.gate(plan(resource(before={'x': False}, after={'x': 0})), 1)
        self.gate(plan(resource(before={'id': 'i-fixed'}, after={'id': 'i-fixed'})), 1)
        self.gate(plan(resource('aws_autoscaling_group.group', 'aws_autoscaling_group', 'group',
                                dict(min_size=2, max_size=2, desired_capacity=2),
                                dict(min_size=3, max_size=3, desired_capacity=3), actions=['no-op'])), 1)

    def test_malformed_input_and_guarded_shapes(self):
        for document in [[], {}, {'format_version': '99.0', 'resource_changes': []},
                         {'format_version': '1.2', 'resource_changes': {}}]:
            self.gate(document, 2)
        for mutate in [lambda r: r['change'].pop('after'),
                       lambda r: r['change'].update(actions=['invented']),
                       lambda r: r['change'].update(after=[]),
                       lambda r: r['change'].update(after_unknown=[]),
                       lambda r: r['change'].update(unrecognized_action=True),
                       lambda r: r.update(type='aws_lb'),
                       lambda r: r['change'].update(importing={'id': 'i-fixed'})]:
            r = resource(before={'id': 'i-fixed'}, after={'id': 'i-fixed'}, actions=['no-op'])
            mutate(r)
            self.gate(plan(r), 1)
        result = subprocess.run([sys.executable, str(GATE), '--override'], capture_output=True)
        self.assertEqual(2, result.returncode)


GROUP = 'module.host_ie_group.'
FIXED_MODULE = 'module.host_ie.'


def group_manifest(document, creation, addresses=None):
    addresses = addresses or [row['address'] for row in document['resource_changes']]
    return dict(purpose='Remove the failed group apply', approval='review-123',
                resources=[dict(address=a) for a in addresses], creation_plan=creation)


def state_children(document, section):
    root = document[section]['values' if section == 'prior_state' else 'root_module']
    return (root if section == 'planned_values' else root['root_module'])['child_modules']


class GroupModuleTests(unittest.TestCase):
    fixture = GateTests.fixture
    gate = GateTests.gate

    def box(self, address='module.host_ie_group.aws_instance.host[0]'):
        return dict(address=address, mode='managed', type='aws_instance', name='host', index=0,
                    provider_name='registry.opentofu.org/hashicorp/aws', schema_version=0,
                    values={'id': 'i-0hidden1'}, sensitive_values={})

    def test_fixed_remnants_refuse_group_mode_iam_update(self):
        document = self.fixture('tofu-1.12-fixed-remnants-group-mode.json')
        self.assertIn('fixed box resources cannot be changed', self.gate(document, 1).stderr)
        for section in ['prior_state', 'planned_values']:
            state_children(document, section)[0]['resources'] = []
        self.gate(document, 0)

    def test_group_with_fixed_remnants_refuses_sg_and_eip_changes(self):
        original = self.fixture('tofu-1.12-fixed-remnants-group-mode.json')
        document = json.loads(json.dumps(original).replace('host_ie', 'host_ie_group'))
        rows = {row['type']: row for row in state_children(document, 'prior_state')[0]['resources']}
        for kind, after, actions in [
                ('aws_security_group', {'id': 'sg-fixed', 'ingress': [{'cidr_blocks': ['0.0.0.0/0']}]}, ['update']),
                ('aws_security_group', None, ['delete']),
                ('aws_eip', {'id': 'eipalloc-fixed', 'instance': 'i-other'}, ['update'])]:
            with self.subTest(kind=kind, actions=actions):
                row = rows[kind]
                bad = copy.deepcopy(document)
                bad['resource_changes'] = [resource(row['address'], kind, row['name'],
                                                    row['values'], after, actions=actions)]
                self.assertIn('fixed box resources cannot be changed', self.gate(bad, 1).stderr)

    def test_fixed_mode_markers_in_every_source(self):
        spec = importlib.util.spec_from_file_location('region_group_gate', GATE)
        gate = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(gate)
        markers = [('aws_instance', 'host'), ('aws_eip', 'host'), ('aws_security_group', 'host'),
                   ('aws_cloudwatch_metric_alarm', 'host_auto_recover'),
                   ('aws_cloudwatch_metric_alarm', 'host_memory_low'), ('aws_ami', 'debian_arm64'),
                   ('aws_vpcs', 'default'), ('aws_iam_role_policy', 'host_costexplorer'),
                   ('aws_iam_policy', 'store_user_boundary'), ('aws_iam_role_policy', 'host_store'),
                   ('aws_iam_role_policy', 'host_console_mail'), ('aws_iam_role_policy', 'host_store_scan')]
        for kind, name in markers:
            for source in ['prior_state', 'planned_values', 'before', 'after', 'drift',
                           'previous_address', 'drift_previous_address']:
                with self.subTest(kind=kind, name=name, source=source):
                    document = self.fixture('tofu-1.12-fixed-remnants-group-mode.json')
                    for section in ['prior_state', 'planned_values']:
                        state_children(document, section)[0]['resources'] = []
                    data = 'data.' if kind in {'aws_ami', 'aws_vpcs'} else ''
                    address = FIXED_MODULE + f'{data}{kind}.{name}[0]'
                    values = {'id': 'fixed-marker'}
                    row = resource(address, kind, name, values, values, actions=['no-op'])
                    row['mode'] = 'data' if data else 'managed'
                    if source in ['prior_state', 'planned_values']:
                        state_children(document, source)[0]['resources'] = [dict(
                            address=address, mode=row['mode'], type=kind, name=name, values=values)]
                    else:
                        if source in ['previous_address', 'drift_previous_address']:
                            row['previous_address'] = address
                            row['address'] = f'module.elsewhere.{data}{kind}.{name}[0]'
                        elif source == 'before':
                            row['change'].update(after=None, actions=['delete'])
                        elif source == 'after':
                            row['change'].update(before=None, actions=['read' if data else 'create'])
                        if source in ['drift', 'drift_previous_address']:
                            document['resource_drift'] = [row]
                        else:
                            document['resource_changes'].append(row)
                    # Check the proof directly as move guards can also refuse these plans.
                    self.assertNotIn(FIXED_MODULE, gate.group_modules(document, gate.changes(document)))
                    self.assertIn('fixed box resources cannot be changed', self.gate(document, 1).stderr)

    def test_partial_apply_cleanup_with_and_without_manifest(self):
        # The 2026-11-04 dev rollback: 18 group resources, targeted destroy.
        document = self.fixture('tofu-1.12-group-partial-destroy.json')
        rows = document['resource_changes']
        self.assertEqual(18, len(rows))
        self.assertEqual({'delete'}, {a for row in rows for a in row['change']['actions']})
        self.assertTrue(all(row['address'].startswith(GROUP) for row in rows))
        self.assertEqual(sorted([('aws_iam_role_policy', 6), ('aws_iam_role', 1),
                                 ('aws_iam_instance_profile', 1), ('aws_iam_role_policy_attachment', 1),
                                 ('aws_sqs_queue', 1), ('aws_sqs_queue_policy', 1),
                                 ('aws_cloudwatch_event_rule', 1), ('aws_cloudwatch_event_target', 1),
                                 ('aws_ssm_parameter', 2), ('aws_sns_topic', 1),
                                 ('aws_sns_topic_subscription', 1), ('aws_security_group', 1)]),
                         sorted((k, [r['type'] for r in rows].count(k)) for k in {r['type'] for r in rows}))
        self.assertIn('before_identity', rows[0]['change'])
        self.assertIn('checked 18 resources', self.gate(document, 0).stdout)
        creation = self.fixture('tofu-1.12-group-create.json')
        self.gate(creation, 0)
        self.gate(document, 0, cleanup=group_manifest(document, creation))

    def test_suspect_holder_alarm_cleanup_manifest(self):
        for name, expected in [('group_suspect_holder', 0), ('group_unlisted', 1)]:
            with self.subTest(name=name):
                document = self.fixture('tofu-1.12-group-partial-destroy.json')
                creation = self.fixture('tofu-1.12-group-create.json')
                address = GROUP + 'aws_cloudwatch_metric_alarm.' + name + '[0]'
                values = {'alarm_name': 'test-group-suspect-holder'}
                document['resource_changes'].append(resource(address, 'aws_cloudwatch_metric_alarm',
                    name, values, None, actions=['delete']))
                creation['resource_changes'].append(resource(address, 'aws_cloudwatch_metric_alarm',
                    name, None, values, actions=['create']))
                self.gate(document, expected, cleanup=group_manifest(document, creation, [address]))

    def test_full_destroy_needs_manifest_for_group(self):
        document = self.fixture('tofu-1.12-group-full-destroy.json')
        creation = self.fixture('tofu-1.12-group-create.json')
        self.assertIn('would decrease', self.gate(document, 1).stderr)
        asg = [GROUP + 'aws_autoscaling_group.group[0]', GROUP + 'aws_launch_template.group[0]']
        self.gate(document, 0, cleanup=group_manifest(document, creation, asg))
        self.gate(document, 0, cleanup=group_manifest(document, creation))

    def test_fixed_module_iam_keeps_original_rules(self):
        document = self.fixture('tofu-1.12-group-partial-destroy.json')
        fixed = {r['address']: r for r in state_children(document, 'prior_state')[0]['resources']}
        policy = fixed[FIXED_MODULE + 'aws_iam_role_policy.host_metrics']
        profile = fixed[FIXED_MODULE + 'aws_iam_instance_profile.host']
        role = document['resource_changes'][0]
        self.assertEqual(GROUP + 'aws_iam_role.host', role['address'])
        for name, row, expected in [
                ('fixed policy update', resource(policy['address'], policy['type'], policy['name'],
                    policy['values'], dict(policy['values'], policy='{}')), 1),
                ('fixed profile delete', resource(profile['address'], profile['type'], profile['name'],
                    profile['values'], None, actions=['delete']), 1),
                ('group role update', resource(role['address'], 'aws_iam_role', 'host',
                    role['change']['before'], dict(role['change']['before'], description='group')), 0)]:
            with self.subTest(name):
                bad = copy.deepcopy(document)
                bad['resource_changes'] = [row]
                result = self.gate(bad, expected)
                if expected:
                    self.assertIn('fixed box resources cannot be changed', result.stderr)

    def test_unproven_group_module_keeps_original_rules(self):
        call = ['configuration', 'root_module', 'module_calls', 'host_ie_group']

        def at(document, path):
            for key in path:
                document = document[key]
            return document
        mutations = {
            'no configuration': lambda d: d.pop('configuration'),
            'no mode': lambda d: at(d, call + ['expressions']).pop('mode'),
            'mode from a variable': lambda d: at(d, call + ['expressions']).update(
                mode={'references': ['var.mode']}),
            'mode constant fixed': lambda d: at(d, call + ['expressions']).update(
                mode={'constant_value': 'fixed'}),
            'mode with extra keys': lambda d: at(d, call + ['expressions']).update(
                mode={'constant_value': 'group', 'references': []}),
            'count on the call': lambda d: at(d, call).update(count_expression={'constant_value': 1}),
            'for_each on the call': lambda d: at(d, call).update(
                for_each_expression={'constant_value': {'a': 1}}),
            'box in prior_state': lambda d: state_children(d, 'prior_state')[1]['resources'].append(self.box()),
            'box in planned_values': lambda d: state_children(d, 'planned_values').append(
                {'address': 'module.host_ie_group', 'resources': [self.box()]}),
            'box in resource_changes': lambda d: d['resource_changes'].append(resource(
                GROUP + 'aws_instance.host[0]', before={'id': 'i-0hidden1'}, after={'id': 'i-0hidden1'},
                actions=['no-op'])),
            'box in resource_drift': lambda d: d.update(resource_drift=[resource(
                GROUP + 'aws_instance.host[0]', before={'id': 'i-0hidden1'}, after={'id': 'i-0hidden1'})]),
            'box moved out of the group': lambda d: d['resource_changes'].append(resource(
                'module.elsewhere.aws_instance.host', before={'id': 'i-0hidden1'}, after={'id': 'i-0hidden1'},
                actions=['no-op'], previous_address=GROUP + 'aws_instance.host')),
            'box in a nested child': lambda d: state_children(d, 'prior_state')[1].setdefault(
                'child_modules', []).append({'address': GROUP + 'module.child',
                                             'resources': [self.box(GROUP + 'module.child.aws_instance.x')]}),
            'box in an indexed instance of the call': lambda d: state_children(d, 'prior_state').append(
                {'address': 'module.host_ie_group["b"]',
                 'resources': [self.box('module.host_ie_group["b"].aws_instance.host[0]')]}),
            'box in an indexed nested child': lambda d: state_children(d, 'prior_state')[1].setdefault(
                'child_modules', []).append({'address': GROUP + 'module.group_ingress[0]',
                                             'resources': [self.box(GROUP + 'module.group_ingress[0].aws_instance.x')]}),
        }
        for name, mutate in mutations.items():
            with self.subTest(name):
                document = self.fixture('tofu-1.12-group-partial-destroy.json')
                mutate(document)
                self.assertIn('fixed box resources cannot be changed', self.gate(document, 1).stderr)

    def test_indexed_group_call_is_not_proven(self):
        document = self.fixture('tofu-1.12-group-partial-destroy.json')
        text = json.dumps(document).replace('"module.host_ie_group', '"module.host_ie_group[0]')
        document = json.loads(text)
        document['configuration']['root_module']['module_calls']['host_ie_group']['count_expression'] = {
            'constant_value': 1}
        self.gate(document, 1)
        del document['configuration']['root_module']['module_calls']['host_ie_group']['count_expression']
        self.gate(document, 1)

    def test_module_boundaries(self):
        # A box in a module whose name merely starts with the group's does not count.
        document = self.fixture('tofu-1.12-group-partial-destroy.json')
        state_children(document, 'prior_state').append(
            {'address': 'module.host_ie_group_b', 'resources': [self.box('module.host_ie_group_b.aws_instance.host[0]')]})
        self.gate(document, 0)
        # Nested calls resolve exactly: outer (fixed) holds inner (group).
        document = self.fixture('tofu-1.12-group-partial-destroy.json')
        text = json.dumps(document).replace('"module.host_ie_group', '"module.outer.module.host_ie_group')
        document = json.loads(text)
        calls = document['configuration']['root_module']['module_calls']
        inner = calls.pop('host_ie_group')
        calls['outer'] = {'source': './outer', 'expressions': {}, 'module': {'module_calls': {'host_ie_group': inner}}}
        self.gate(document, 0)
        for mutation in ['inner at root only', 'mode on outer only', 'count on outer']:
            with self.subTest(mutation):
                bad = copy.deepcopy(document)
                calls = bad['configuration']['root_module']['module_calls']
                if mutation == 'inner at root only':
                    calls['host_ie_group'] = calls['outer']['module']['module_calls'].pop('host_ie_group')
                elif mutation == 'mode on outer only':
                    calls['outer']['expressions']['mode'] = {'constant_value': 'group'}
                    del calls['outer']['module']['module_calls']['host_ie_group']['expressions']['mode']
                else:
                    calls['outer']['count_expression'] = {'constant_value': 1}
                self.gate(bad, 1)
        # A fixed child module is never exempt through its group parent.
        document = self.fixture('tofu-1.12-group-partial-destroy.json')
        group_call = document['configuration']['root_module']['module_calls']['host_ie_group']
        group_call['module']['module_calls']['fixed_child'] = {'source': './child', 'expressions': {},
                                                               'module': {'resources': []}}
        child = GROUP + 'module.fixed_child.'
        for kind, name in [('aws_iam_role_policy', 'host_metrics'), ('aws_iam_instance_profile', 'host'),
                           ('aws_iam_role', 'host')]:
            with self.subTest(child=kind):
                bad = copy.deepcopy(document)
                bad['resource_changes'] = [resource(child + f'{kind}.{name}', kind, name,
                                                    {'id': 'child', 'name': 'child'}, None, actions=['delete'])]
                self.gate(bad, 1)
        # The group's own nested ingress call is indexed and keeps original rules.
        bad = copy.deepcopy(document)
        bad['resource_changes'] = [resource(GROUP + 'module.group_ingress[0].aws_iam_role.host', 'aws_iam_role',
                                            'host', {'name': 'x'}, None, actions=['delete'])]
        self.gate(bad, 1)

    def test_fixed_identity_relations_still_refuse(self):
        document = self.fixture('tofu-1.12-group-partial-destroy.json')
        creation = self.fixture('tofu-1.12-group-create.json')
        rows = {row['address']: row for row in document['resource_changes']}
        for address, field, value in [
                (GROUP + 'aws_iam_role_policy.host_metrics', 'role', 'carlos-dev-ie'),
                (GROUP + 'aws_iam_instance_profile.host', 'role', 'carlos-dev-ie'),
                (GROUP + 'aws_security_group.group[0]', 'id', 'sg-0fixed1'),
                (GROUP + 'aws_sqs_queue_policy.terminations', 'policy', 'i-0fixed1')]:
            for manifest in [False, True]:
                with self.subTest(address=address, manifest=manifest):
                    bad = copy.deepcopy(document)
                    row = next(r for r in bad['resource_changes'] if r['address'] == address)
                    row['change']['before'][field] = value
                    cleanup = group_manifest(bad, creation, [address]) if manifest else None
                    self.gate(bad, 1, cleanup=cleanup)
        # A group update that points a policy at the fixed role is refused too.
        role = rows[GROUP + 'aws_iam_role_policy.host_metrics']
        before = role['change']['before']
        bad = copy.deepcopy(document)
        bad['resource_changes'] = [resource(role['address'], role['type'], role['name'],
                                            before, dict(before, role='carlos-dev-ie'))]
        self.gate(bad, 1)

    def test_moves_across_the_group_boundary_are_refused(self):
        document = self.fixture('tofu-1.12-group-partial-destroy.json')
        for old, new in [(FIXED_MODULE + 'aws_iam_role.host', GROUP + 'aws_iam_role.host'),
                         (GROUP + 'aws_iam_role.host', 'module.other.aws_iam_role.host'),
                         (GROUP + 'aws_sqs_queue.terminations', 'module.other.aws_sqs_queue.terminations')]:
            with self.subTest(old=old, new=new):
                bad = copy.deepcopy(document)
                parts = new.rsplit('.', 2)
                values = {'name': 'carlos-dev-ie-group'}
                bad['resource_changes'] = [resource(new, parts[1], parts[2], values, values,
                                                    actions=['no-op'], previous_address=old)]
                self.assertIn('fixed box resources cannot be changed', self.gate(bad, 1).stderr)
        # Index-only moves inside the group stay readable.
        bad = copy.deepcopy(document)
        values = {'name': 'carlos-dev-ie-group'}
        bad['resource_changes'] = [resource(GROUP + 'aws_sqs_queue.terminations', 'aws_sqs_queue', 'terminations',
                                            values, values, actions=['no-op'],
                                            previous_address=GROUP + 'aws_sqs_queue.terminations[0]')]
        self.gate(bad, 0)

    def test_group_manifest_refusals(self):
        document = self.fixture('tofu-1.12-group-partial-destroy.json')
        creation = self.fixture('tofu-1.12-group-create.json')
        queue = GROUP + 'aws_sqs_queue.terminations'
        self.gate(document, 0, cleanup=group_manifest(document, creation, [queue]))
        fixed_row = resource(FIXED_MODULE + 'aws_iam_role.host', 'aws_iam_role', 'host',
                             {'name': 'carlos-dev-ie'}, None, actions=['delete'])
        cases = {}
        bad = copy.deepcopy(document)
        bad['resource_changes'].append(fixed_row)
        born = copy.deepcopy(creation)
        born['resource_changes'].append(resource(fixed_row['address'], 'aws_iam_role', 'host', None,
                                                 {'name': 'carlos-dev-ie'}, actions=['create']))
        born['prior_state']['values']['root_module']['child_modules'][0]['resources'] = [
            r for r in state_children(born, 'prior_state')[0]['resources'] if r['address'] != fixed_row['address']]
        cases['fixed entry'] = (bad, group_manifest(bad, born, [fixed_row['address']]))
        bad = copy.deepcopy(creation)
        bad['resource_changes'] = [r for r in bad['resource_changes'] if r['address'] != queue]
        cases['not created'] = (document, group_manifest(document, bad, [queue]))
        bad = copy.deepcopy(creation)
        del bad['configuration']['root_module']['module_calls']['host_ie_group']['expressions']['mode']
        cases['creation plan unproven'] = (document, group_manifest(document, bad, [queue]))
        bad = copy.deepcopy(creation)
        state_children(bad, 'prior_state').append({'address': 'module.host_ie_group', 'resources': [self.box()]})
        cases['creation plan holds a box'] = (document, group_manifest(document, bad, [queue]))
        bad = copy.deepcopy(creation)
        next(r for r in bad['resource_changes'] if r['address'] == queue)['change'].update(
            actions=['no-op'], before={'name': 'x'}, after={'name': 'x'}, after_unknown={})
        cases['pre-existing'] = (document, group_manifest(document, bad, [queue]))
        current = copy.deepcopy(document)
        next(r for r in current['resource_changes'] if r['address'] == queue)['change'].update(
            actions=['update'], after={'name': 'x'})
        cases['not a delete'] = (current, group_manifest(current, creation, [queue]))
        # A group kind outside any group module is not admitted.
        root = 'aws_sqs_queue.terminations'
        current = plan(resource(root, 'aws_sqs_queue', 'terminations', {'name': 'x'}, None, actions=['delete']))
        birth = plan(resource(root, 'aws_sqs_queue', 'terminations', None, {'name': 'x'}, actions=['create']))
        cases['root module'] = (current, group_manifest(current, birth, [root]))
        bad = copy.deepcopy(document)
        bad['resource_changes'].append(resource('module.host_ie_group.aws_cloudwatch_metric_alarm.unlisted',
            'aws_cloudwatch_metric_alarm', 'unlisted', {'alarm_name': 'x'}, None, actions=['delete']))
        born = copy.deepcopy(creation)
        born['resource_changes'].append(resource(bad['resource_changes'][-1]['address'],
            'aws_cloudwatch_metric_alarm', 'unlisted', None, {'alarm_name': 'x'}, actions=['create']))
        cases['unlisted kind'] = (bad, group_manifest(bad, born, [bad['resource_changes'][-1]['address']]))
        for name, (current, manifest) in cases.items():
            with self.subTest(name):
                result = self.gate(current, 1, cleanup=manifest)
                self.assertIn('cleanup manifest', result.stderr)


if __name__ == '__main__':
    unittest.main()
