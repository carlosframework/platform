import copy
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


if __name__ == '__main__':
    unittest.main()
