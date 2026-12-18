"""Audit complete mock plans from tofu test -json -verbose.

Pass the concatenated events from region-host's per-file runs, as in CI.
Run fixed_state_unchanged separately so other files' mock overrides do
not affect its snapshot.
"""
import ast
import copy
import re
import base64
import gzip
import fnmatch
import json
from pathlib import Path
import subprocess
import sys
import unittest


def seq(value):
    return value if isinstance(value, list) else [value]


def matches(value, patterns):
    return any(fnmatch.fnmatchcase(value, p) for p in seq(patterns))


def allowed(statements, action, resource, context=None):
    context = context or {}
    verdict = False
    for s in statements:
        if not matches(action, s['Action']):
            continue
        if 'Resource' in s and not matches(resource, s['Resource']):
            continue
        if 'NotResource' in s and matches(resource, s['NotResource']):
            continue
        conditions = []
        for op, pairs in s.get('Condition', {}).items():
            assert op in {'StringEquals', 'StringLike', 'ArnEquals', 'ArnNotEquals',
                          'ForAllValues:StringEquals', 'ForAllValues:StringLike'}, op
            for key, expected in pairs.items():
                actual = seq(context[key]) if key in context else []
                match = matches if op.endswith('Like') or op.startswith('Arn') else lambda a, b: a in seq(b)
                result = bool(actual) and all(match(a, expected) for a in actual)
                conditions.append(not result if op == 'ArnNotEquals' else result)
        if not all(conditions):
            continue
        if s['Effect'] == 'Deny':
            return False
        verdict = True
    return verdict


# AmazonSSMManagedInstanceCore v2, checked against AWS's managed-policy
# reference on 2026-11-04. Its wildcard parameter reads participate in every
# negative test below; inline Allows alone cannot establish these boundaries.
SSM_CORE = {
    'ssm:DescribeAssociation', 'ssm:GetDeployablePatchSnapshotForInstance',
    'ssm:GetDocument', 'ssm:DescribeDocument', 'ssm:GetManifest',
    'ssm:GetParameter', 'ssm:GetParameters', 'ssm:ListAssociations',
    'ssm:ListInstanceAssociations', 'ssm:PutInventory', 'ssm:PutComplianceItems',
    'ssm:PutConfigurePackageResult', 'ssm:UpdateAssociationStatus',
    'ssm:UpdateInstanceAssociationStatus', 'ssm:UpdateInstanceInformation',
    'ssmmessages:CreateControlChannel', 'ssmmessages:CreateDataChannel',
    'ssmmessages:OpenControlChannel', 'ssmmessages:OpenDataChannel',
    'ec2messages:AcknowledgeMessage', 'ec2messages:DeleteMessage',
    'ec2messages:FailMessage', 'ec2messages:GetEndpoint',
    'ec2messages:GetMessages', 'ec2messages:SendReply',
}


def audit_alert_publish(plan, role, topics):
    rows = [r for r in plan['planned_values']['root_module']['resources']
            if r['type'] == 'aws_iam_role_policy' and r['name'] == 'alert_publish']
    assert len(rows) == bool(topics), rows
    if topics:
        assert rows[0]['address'] == 'aws_iam_role_policy.alert_publish[0]'
        assert rows[0]['values']['role'] == role
        assert json.loads(rows[0]['values']['policy']) == {
            'Version': '2012-10-17', 'Statement': [
                {'Effect': 'Allow', 'Action': ['sns:Publish'], 'Resource': sorted(set(topics))}]}


def audit_group(plan, dns):
    rows = plan['planned_values']['root_module']['resources']
    resources = {r['address']: r['values'] for r in rows if r['mode'] == 'managed'}
    policies = {r['name']: json.loads(r['values']['policy'])['Statement'] for r in rows
                if r['type'] == 'aws_iam_role_policy'}
    expected = {'group', 'host_buckets', 'host_metrics', 'host_terminations',
                'host_ssm_parameter_scope', 'host_release_key_deny', 'alert_publish'}
    topic = 'arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts'
    audit_alert_publish(plan, 'carlos-dev-ie-group', [topic])
    if dns:
        expected |= {'host_route53', 'host_steering'}
    assert set(policies) == expected, set(policies)
    attachments = [r['values'] for r in rows if r['type'] == 'aws_iam_role_policy_attachment']
    assert len(attachments) == 1
    assert attachments[0]['policy_arn'] == 'arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore'
    assert attachments[0]['role'] == 'carlos-dev-ie-group'
    assert not any(r['type'] in {'aws_iam_policy', 'aws_iam_policy_attachment'} for r in rows)
    for r in rows:
        if r['type'] == 'aws_iam_role_policy':
            assert r['values']['role'] == 'carlos-dev-ie-group'
    statements = [s for policy in policies.values() for s in policy]
    statements.append({'Effect': 'Allow', 'Action': sorted(SSM_CORE), 'Resource': '*'})
    actions = {a for s in statements if s['Effect'] == 'Allow' for a in seq(s['Action'])}
    expected_actions = SSM_CORE | {
        'sns:Publish', 'ssm:GetParameterHistory', 'ssm:GetParametersByPath', 'kms:Decrypt',
        'autoscaling:CompleteLifecycleAction', 'ec2:DescribeInstances',
        's3:GetObject', 's3:PutObject', 's3:DeleteObject', 's3:GetObjectVersion',
        's3:ListBucket', 's3:GetBucketLocation',
        's3:ListBucketVersions', 'cloudwatch:PutMetricData',
        'sqs:ReceiveMessage', 'sqs:DeleteMessage', 'sqs:GetQueueAttributes',
    }
    if dns:
        expected_actions |= {'route53:ChangeResourceRecordSets', 'route53:GetChange',
                             'route53:ListHostedZonesByName', 'route53:ListResourceRecordSets',
                             'route53:ListHealthChecks', 'route53:CreateHealthCheck',
                             'route53:DeleteHealthCheck', 'route53:ChangeTagsForResource',
                             'route53:ListTagsForResources'}
    assert actions == expected_actions, actions ^ expected_actions
    expected_pairs = {(a, '*') for a in SSM_CORE}
    parameter_resources = ['arn:aws:ssm:eu-west-1:123456789012:parameter/carlos/dev/' + p
                           for p in ['ie', 'ie/*', 'shared', 'shared/*']]
    groups = [
        (['sns:Publish'], [topic]),
        (['ssm:GetParameter', 'ssm:GetParameters', 'ssm:GetParameterHistory', 'ssm:GetParametersByPath'], parameter_resources),
        (['kms:Decrypt'], ['arn:aws:kms:eu-west-1:123456789012:key/00000000-0000-0000-0000-000000000001']),
        (['autoscaling:CompleteLifecycleAction'], ['arn:aws:autoscaling:eu-west-1:123456789012:autoScalingGroup:*:autoScalingGroupName/carlos-dev-ie-group']),
        (['ec2:DescribeInstances', 'cloudwatch:PutMetricData'], ['*']),
        (['sqs:ReceiveMessage', 'sqs:DeleteMessage', 'sqs:GetQueueAttributes'], ['arn:aws:sqs:eu-west-1:123456789012:carlos-dev-ie-group-terminations']),
        (['s3:GetObject', 's3:PutObject', 's3:DeleteObject'], ['arn:aws:s3:::carlos-dev-platform/*', 'arn:aws:s3:::carlos-dev-ie/*']),
        (['s3:GetObjectVersion'], ['arn:aws:s3:::carlos-dev-platform/bootstrap/dev/ie/*', 'arn:aws:s3:::carlos-dev-ie/instances/*/????/????????????????-????????????????.ltx']),
        (['s3:ListBucket', 's3:GetBucketLocation'], ['arn:aws:s3:::carlos-dev-platform', 'arn:aws:s3:::carlos-dev-ie']),
        (['s3:ListBucketVersions'], ['arn:aws:s3:::carlos-dev-ie']),
    ]
    if dns:
        groups += [
            (['route53:ChangeResourceRecordSets'], ['arn:aws:route53:::hostedzone/ZTESTDNS', 'arn:aws:route53:::hostedzone/ZTESTSTEERING']),
            (['route53:GetChange'], ['arn:aws:route53:::change/*']),
            (['route53:ListResourceRecordSets'], ['arn:aws:route53:::hostedzone/ZTESTSTEERING']),
            (['route53:ListHostedZonesByName', 'route53:ListHealthChecks', 'route53:CreateHealthCheck'], ['*']),
            (['route53:DeleteHealthCheck', 'route53:ChangeTagsForResource', 'route53:ListTagsForResources'], ['arn:aws:route53:::healthcheck/*']),
        ]
    expected_pairs |= {(a, r) for acts, targets in groups for a in acts for r in targets}
    pairs = {(a, r) for s in statements if s['Effect'] == 'Allow' for a in seq(s['Action']) for r in seq(s['Resource'])}
    assert pairs == expected_pairs, pairs ^ expected_pairs
    assert allowed(statements, 'cloudwatch:PutMetricData', '*', {'cloudwatch:namespace': 'Carlos/Host'})
    assert not allowed(statements, 'cloudwatch:PutMetricData', '*', {'cloudwatch:namespace': 'Other'})
    parameter = 'arn:aws:ssm:eu-west-1:123456789012:parameter'
    for prefix in ['/carlos/dev/ie', '/carlos/dev/shared']:
        for suffix in ['', '/ENV', '/boot/bootstrap-object', '/boot/bootstrap-sha256', '/boot/ingress', '/boot/CARLOS_TERMINATION_QUEUE_URL']:
            for action in ['ssm:GetParameter', 'ssm:GetParameters', 'ssm:GetParameterHistory', 'ssm:GetParametersByPath']:
                assert allowed(statements, action, parameter + prefix + suffix)
    for path in ['', '/', '/carlos', '/carlos/', '/carlos/dev', '/carlos/dev/',
                 '/carlos/release-key', '/carlos/dev/fr/key', '/carlos/dev/ie-other/key',
                 '/carlos/other/ie/key', '/carlos/dev/shared-other/key']:
        for action in ['ssm:GetParameter', 'ssm:GetParameters', 'ssm:GetParametersByPath', 'ssm:GetParameterHistory']:
            assert not allowed(statements, action, parameter + path), (action, path)
    assert not allowed(statements, 'ssm:GetParameter', parameter.replace('eu-west-1', 'eu-west-2') + '/carlos/dev/ie/key')
    assert not allowed(statements, 'ssm:PutParameter', parameter + '/carlos/dev/ie/ENV')
    key = 'arn:aws:kms:eu-west-1:123456789012:key/00000000-0000-0000-0000-000000000001'
    ctx = {'kms:ViaService': 'ssm.eu-west-1.amazonaws.com', 'kms:EncryptionContext:PARAMETER_ARN': parameter + '/carlos/dev/ie/ENV'}
    assert allowed(statements, 'kms:Decrypt', key, ctx)
    assert not allowed(statements, 'kms:Decrypt', key)
    assert not allowed(statements, 'kms:Decrypt', key[:-1] + '2', ctx)
    for name, value in [('kms:ViaService', 'ssm.eu-west-2.amazonaws.com'),
                        ('kms:EncryptionContext:PARAMETER_ARN', parameter + '/carlos/dev/fr/ENV')]:
        assert not allowed(statements, 'kms:Decrypt', key, dict(ctx, **{name: value}))
    group = 'arn:aws:autoscaling:eu-west-1:123456789012:autoScalingGroup:uuid:autoScalingGroupName/carlos-dev-ie-group'
    tags = {'aws:ResourceTag/carlos:deployment': 'dev', 'aws:ResourceTag/carlos:region': 'ie'}
    assert allowed(statements, 'autoscaling:CompleteLifecycleAction', group, tags)
    for wrong in [group + '-other', group.replace('123456789012', '999999999999'), group.replace('eu-west-1', 'eu-west-2')]:
        assert not allowed(statements, 'autoscaling:CompleteLifecycleAction', wrong, tags)
    assert not allowed(statements, 'autoscaling:CompleteLifecycleAction', group)
    assert not allowed(statements, 'autoscaling:CompleteLifecycleAction', group, dict(tags, **{'aws:ResourceTag/carlos:region': 'fr'}))
    for action in ['autoscaling:UpdateAutoScalingGroup', 'autoscaling:EnterStandby', 'autoscaling:ExitStandby',
                   'autoscaling:RecordLifecycleActionHeartbeat', 'autoscaling:SetInstanceHealth',
                   'elasticloadbalancing:RegisterTargets', 'ec2:TerminateInstances', 'iam:CreateUser']:
        assert not allowed(statements, action, '*', tags)
    assert allowed(statements, 'ec2:DescribeInstances', '*', {'aws:RequestedRegion': 'eu-west-1'})
    assert not allowed(statements, 'ec2:DescribeInstances', '*', {'aws:RequestedRegion': 'eu-west-2'})
    assert not allowed(statements, 'ec2:DescribeInstances', '*')
    bucket = 'arn:aws:s3:::carlos-dev-platform'
    for path in ['control/box-roles/i-test.json', 'control/box-roles/default/ie.json']:
        assert allowed(statements, 's3:GetObject', bucket + '/' + path)
        for action in ['s3:PutObject', 's3:DeleteObject', 's3:DeleteObjectVersion', 's3:PutObjectTagging',
                       's3:DeleteObjectTagging', 's3:PutObjectVersionTagging', 's3:DeleteObjectVersionTagging']:
            assert not allowed(statements, action, bucket + '/' + path)
    for path in ['control/edges/i-test.json', 'control/identities/i-test.json', 'control/terminations/i-test.json']:
        assert allowed(statements, 's3:PutObject', bucket + '/' + path)
    assert allowed(statements, 's3:GetObjectVersion', bucket + '/bootstrap/dev/ie/carlos')
    for path in ['control/box-roles/i-test.json', 'control/edges/i-test.json',
                 'bootstrap/dev/fr/carlos', 'bootstrap/other/ie/carlos',
                 'bootstrap/dev/ie-other/carlos']:
        assert not allowed(statements, 's3:GetObjectVersion', bucket + '/' + path)
    data = 'arn:aws:s3:::carlos-dev-ie'
    assert allowed(statements, 's3:DeleteObject', data + '/instances/shop/lock.json')
    for prefix in ['instances/shop/', 'instances/shop/g-00000000000000000001/']:
        for directory in [prefix, prefix + '0000/']:
            assert allowed(statements, 's3:ListBucketVersions', data, {'s3:prefix': directory})
        key = data + '/' + prefix + '0000/0000000000000001-0000000000000001.ltx'
        assert allowed(statements, 's3:GetObjectVersion', key)
        assert not allowed(statements, 's3:DeleteObjectVersion', key)
    for path in ['', 'instances/', 'instances/shop/lock.json', 'instances/shop/build-state.json',
                 'moves/_lane/probe', 'move-snapshots/shop/op/db', 'plain/r7/', 'control/', 'private/']:
        assert not allowed(statements, 's3:ListBucketVersions', data, {'s3:prefix': path})
        assert not allowed(statements, 's3:GetObjectVersion', data + '/' + path)
        assert not allowed(statements, 's3:DeleteObjectVersion', data + '/' + path)
    assert not allowed(statements, 's3:ListBucketVersions', data)
    queue = resources['aws_sqs_queue.terminations']
    assert resources['aws_ssm_parameter.group_queue[0]']['name'] == '/carlos/dev/ie/boot/CARLOS_TERMINATION_QUEUE_URL'
    assert resources['aws_ssm_parameter.group_queue[0]']['value'] == queue['id']
    arn = 'arn:aws:sqs:eu-west-1:123456789012:carlos-dev-ie-group-terminations'
    assert queue['arn'] == arn
    assert queue['id'] == 'https://sqs.eu-west-1.amazonaws.com/123456789012/carlos-dev-ie-group-terminations'
    for action in ['sqs:ReceiveMessage', 'sqs:DeleteMessage', 'sqs:GetQueueAttributes']:
        assert allowed(statements, action, arn)
        for other in [arn.replace('-group-', '-fixed-'), arn.replace('eu-west-1', 'eu-west-2'), arn.replace('123456789012', '999999999999')]:
            assert not allowed(statements, action, other)
    for action in ['sqs:SendMessage', 'sqs:ChangeMessageVisibility', 'sqs:GetQueueUrl']:
        assert not allowed(statements, action, arn)
    queue_policy = json.loads(resources['aws_sqs_queue_policy.terminations']['policy'])['Statement']
    # Include an identity Allow to prove the resource Deny beats forged sends.
    queue_policy += [{'Effect': 'Allow', 'Action': 'sqs:SendMessage', 'Resource': '*'}]
    rule = resources['aws_cloudwatch_event_rule.terminations']['arn']
    assert allowed(queue_policy, 'sqs:SendMessage', arn, {'aws:SourceArn': rule})
    assert not allowed(queue_policy, 'sqs:SendMessage', arn)
    assert not allowed(queue_policy, 'sqs:SendMessage', arn, {'aws:SourceArn': rule + '-forged'})
    if dns:
        ctx = {'route53:ChangeResourceRecordSetsRecordTypes': ['TXT'], 'route53:ChangeResourceRecordSetsActions': ['UPSERT'],
               'route53:ChangeResourceRecordSetsNormalizedRecordNames': ['_acme-challenge.example.com']}
        assert allowed(statements, 'route53:ChangeResourceRecordSets', 'arn:aws:route53:::hostedzone/ZTESTDNS', ctx)
        assert not allowed(statements, 'route53:ChangeResourceRecordSets', 'arn:aws:route53:::hostedzone/ZFOREIGN', ctx)
        assert not allowed(statements, 'route53:ChangeResourceRecordSets', 'arn:aws:route53:::hostedzone/ZTESTDNS', dict(ctx, **{'route53:ChangeResourceRecordSetsRecordTypes': ['A']}))
    script = gzip.decompress(base64.b64decode(resources['aws_launch_template.group[0]']['user_data'])).decode()
    subprocess.run(['sh', '-n'], input=script, text=True, check=True)
    for label, block in re.findall(r"python3 - <<'(PY[A-Z]*)'\n(.*?)\n\1", script, re.S):
        ast.parse(block)
    assert 'CARLOS_BOOTSTRAP_OBJECT_KEY=\'/carlos/dev/ie/boot/bootstrap-object\'' in script
    assert 'CARLOS_TERMINATION_QUEUE_URL=\'' + queue['id'] + "'" in script
    assert '# start guarded agent' in script and 'system host-env write --group' in script
    assert script.index('systemctl mask') < script.index('apt-get -y -q install')
    print('group combined policies, managed inheritance, denial witnesses and boot shell passed')


def main(path):
    seen = set()
    fixed_alert_plans = {}
    topic = 'arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts'
    alert_cases = {
        'ha_alert_publish_scope': ('carlos-dev-ie-group', [topic]),
        'ha_alert_publish_both': ('carlos-dev-ie-group', [topic, 'arn:aws:sns:eu-west-1:123456789012:explicit-group-alerts']),
        'ha_alert_publish_group_none': ('carlos-dev-ie-group', []),
        'ha_alert_publish_fixed_none': ('carlos-test-fixed', []),
        'ha_alert_publish_fixed_explicit': ('carlos-test-fixed', [topic]),
    }
    for line in Path(path).read_text().splitlines():
        event = json.loads(line)
        plan = event.get('test_plan')
        run = event.get('@testrun')
        if plan is None:
            continue
        if run in alert_cases:
            audit_alert_publish(plan, *alert_cases[run])
            if run.startswith('ha_alert_publish_fixed_'):
                fixed_alert_plans[run] = {r['address']: r['change']['after']
                    for r in plan['resource_changes'] if r['mode'] == 'managed'
                    and r['address'] != 'aws_iam_role_policy.alert_publish[0]'}
            seen.add(run)
        elif run == 'fixed_state_unchanged':
            actual = {r['address'].replace('[0]', ''): r['change']['after'] for r in plan['resource_changes'] if r['mode'] == 'managed'}
            expected = json.loads((Path(__file__).parent / 'testdata/region-group-plan/fixed-resource-contract.json').read_text())
            assert actual == expected, 'fixed resource attributes changed from the saved plan'
            print('fixed_state_unchanged: every managed resource attribute matches the saved plan')
            seen.add(run)
        elif run == 'real_dev_user_data':
            resources = {r['address']: r['values'] for r in plan['planned_values']['root_module']['resources']}
            encoded = resources['aws_launch_template.group[0]']['user_data']
            config = json.loads((Path(__file__).parent / 'testdata/region-group-plan/dev-boot-config.json').read_text())
            template = (Path(__file__).parents[1] / 'infra/modules/region-host/group-init.sh.tftpl').read_text()
            loop = '%{ for key, value in config ~}\n${key}=${value}\nexport ${key}\n%{ endfor ~}\n'
            assert template.count(loop) == 1
            assignments = ''.join(key + "='" + value.replace("'", "'\"'\"'") + "'\nexport " + key + "\n"
                                  for key, value in sorted(config.items()))
            plain = template.replace(loop, assignments).replace('$${', '${').replace('%%{', '%{').encode()
            assert gzip.decompress(base64.b64decode(encoded)) == plain
            assert len(encoded) <= 13107
            print(f'real dev user data: plain={len(plain)}, old base64={len(base64.b64encode(plain))}, gzip+base64={len(encoded)}; exact bytes match')
            seen.add(run)
        elif run == 'group_boot_quotes':
            resources = {r['address']: r['values'] for r in plan['planned_values']['root_module']['resources']}
            script = gzip.decompress(base64.b64decode(resources['aws_launch_template.group[0]']['user_data'])).decode()
            script = script.split('# TASK 3:', 1)[0] + '\nprintf \'%s\' "$CARLOS_TERMINATION_QUEUE_URL"'
            result = subprocess.run(['sh'], input=script, text=True, capture_output=True, check=True)
            assert result.stdout == resources['aws_sqs_queue.terminations']['id'], result.stdout
            print('group boot values remain literal under shell quote and command substitution probes')
            seen.add(run)
        elif run in {'group_iam_exact_scope', 'group_dns_duties_enabled'}:
            audit_group(plan, run == 'group_dns_duties_enabled')
            seen.add(run)
    assert seen == {'fixed_state_unchanged', 'group_iam_exact_scope', 'group_dns_duties_enabled', 'group_boot_quotes', 'real_dev_user_data'} | set(alert_cases), seen
    assert fixed_alert_plans['ha_alert_publish_fixed_none'] == fixed_alert_plans['ha_alert_publish_fixed_explicit'], 'explicit fixed alert grant changed unrelated resources'


class ContractTests(unittest.TestCase):
    def test_alert_publish_exact_policy(self):
        topic = 'arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts'
        policy = {'Version': '2012-10-17', 'Statement': [
            {'Effect': 'Allow', 'Action': ['sns:Publish'], 'Resource': [topic]}]}
        row = {'address': 'aws_iam_role_policy.alert_publish[0]', 'type': 'aws_iam_role_policy',
               'mode': 'managed', 'name': 'alert_publish',
               'values': {'role': 'carlos-dev-ie-group', 'policy': json.dumps(policy)}}
        plan = {'planned_values': {'root_module': {'resources': [row]}}}
        audit_alert_publish(plan, 'carlos-dev-ie-group', [topic])
        audit_alert_publish({'planned_values': {'root_module': {'resources': []}}}, 'unused', [])
        mutations = {
            'wildcard': lambda r: r['values'].update(policy=json.dumps(dict(policy, Statement=[
                dict(policy['Statement'][0], Resource=['*'])]))),
            'unrelated role': lambda r: r['values'].update(role='carlos-other'),
            'subscription': lambda r: r['values'].update(policy=json.dumps(dict(policy, Statement=[
                dict(policy['Statement'][0], Action=['sns:Publish', 'sns:Subscribe'])]))),
            'extra statement': lambda r: r['values'].update(policy=json.dumps(dict(policy, Statement=
                policy['Statement'] + [{'Effect': 'Allow', 'Action': ['kms:Decrypt'], 'Resource': ['*']}]))),
        }
        for label, mutate in mutations.items():
            with self.subTest(label=label):
                bad = copy.deepcopy(plan)
                mutate(bad['planned_values']['root_module']['resources'][0])
                with self.assertRaises(AssertionError):
                    audit_alert_publish(bad, 'carlos-dev-ie-group', [topic])
        with self.assertRaises(AssertionError):
            audit_alert_publish(plan, 'carlos-dev-ie-group', [])

    def test_ssm_core_inheritance_and_explicit_deny(self):
        resource = 'arn:aws:ssm:eu-west-1:123456789012:parameter/carlos/release-key'
        statements = [{'Effect': 'Allow', 'Action': sorted(SSM_CORE), 'Resource': '*'}]
        self.assertTrue(allowed(statements, 'ssm:GetParameter', resource))
        statements.append({'Effect': 'Deny', 'Action': 'ssm:GetParameter*', 'Resource': resource})
        self.assertFalse(allowed(statements, 'ssm:GetParameter', resource))

    def test_conditioned_deny_and_notresource(self):
        statements = [
            {'Effect': 'Allow', 'Action': 'ssm:GetParameter', 'Resource': '*'},
            {'Effect': 'Deny', 'Action': 'ssm:GetParameter',
             'NotResource': ['regional', 'shared']},
        ]
        self.assertTrue(allowed(statements, 'ssm:GetParameter', 'regional'))
        self.assertFalse(allowed(statements, 'ssm:GetParameter', 'foreign'))
        statements = [{'Effect': 'Allow', 'Action': 'kms:Decrypt', 'Resource': 'key',
                       'Condition': {'StringEquals': {'kms:ViaService': 'ssm.eu-west-1.amazonaws.com'}}}]
        self.assertFalse(allowed(statements, 'kms:Decrypt', 'key'))
        self.assertTrue(allowed(statements, 'kms:Decrypt', 'key',
                                {'kms:ViaService': 'ssm.eu-west-1.amazonaws.com'}))

    def test_boot_template_syntax(self):
        template = (Path(__file__).parents[1] / 'infra/modules/region-host/group-init.sh.tftpl').read_text()
        script = re.sub(r'%\{ for key, value in config ~}.*?%\{ endfor ~}\n', '', template, flags=re.S)
        script = script.replace('$${', '${')
        subprocess.run(['sh', '-n'], input=script, text=True, check=True)
        blocks = re.findall(r"python3 - <<'(PY[A-Z]*)'\n(.*?)\n\1", script, re.S)
        self.assertTrue(blocks)
        for label, block in blocks:
            with self.subTest(label=label):
                ast.parse(block)


if __name__ == '__main__':
    main(sys.argv[1])
