#!/usr/bin/env python3
import argparse
import json
import re
import sys

DECREASE = 'plan refused. the minimum, maximum or desired size of %s would decrease'
FIXED = 'plan refused. %s would %s, but fixed box resources cannot be changed'
UNKNOWN = 'plan refused. the guarded resource %s has values or a change shape this gate cannot safely read'
PROTECTED = 'plan refused. protected ingress address %s would be deleted or replaced'
ALLOW = 'plan refused. an allow-list entry must name one address and one attribute, include before and after values, a purpose and an approval. wildcards and whole-resource entries are not allowed'
MANIFEST = 'plan refused. the cleanup manifest names a fixed box or a pre-existing regional address'
OK = 'plan approved. checked %d resources'
PARSE = 'could not read the plan or review file: %s'

IDENT = r'[A-Za-z_][A-Za-z_0-9-]*'
INDEX = r'\[(?:[0-9]+|"(?:[^"\\]|\\.)*")\]'
ADDRESS = re.compile(rf'(?:module\.{IDENT}(?:{INDEX})?\.)*(?P<data>data\.)?'
                     rf'(?P<type>{IDENT})\.(?P<name>{IDENT})(?:{INDEX})?')
RULES = {'aws_security_group_rule', 'aws_vpc_security_group_ingress_rule',
         'aws_vpc_security_group_egress_rule'}
HOST_IAM = {'aws_iam_role', 'aws_iam_instance_profile', 'aws_iam_role_policy',
            'aws_iam_role_policy_attachment', 'aws_iam_policy', 'aws_iam_policy_attachment'}
# Fixed-only resources/data in region-host/main.tf, including those whose count
# inputs the host role's group-mode precondition requires to be disabled.
# Any aws_instance is also a marker, regardless of its name.
FIXED_MODE_MARKERS = {
    ('aws_instance', 'host'), ('aws_eip', 'host'), ('aws_security_group', 'host'),
    ('aws_cloudwatch_metric_alarm', 'host_auto_recover'),
    ('aws_cloudwatch_metric_alarm', 'host_memory_low'), ('aws_ami', 'debian_arm64'),
    ('aws_vpcs', 'default'), ('aws_iam_role_policy', 'host_costexplorer'),
    ('aws_iam_policy', 'store_user_boundary'), ('aws_iam_role_policy', 'host_store'),
    ('aws_iam_role_policy', 'host_console_mail'), ('aws_iam_role_policy', 'host_store_scan')}
# OpenTofu 1.12 adds each resource's provider identity (id, ARN, account,
# region). It repeats values already in before and after, so the gate checks
# its shape and otherwise ignores it.
PROVIDER_IDENTITY_FIELDS = {'before_identity', 'after_identity'}
CHANGE_FIELDS = {'actions', 'before', 'after', 'after_unknown', 'before_sensitive',
                 'after_sensitive', 'replace_paths', 'importing', 'generated_config'} | PROVIDER_IDENTITY_FIELDS
ACTIONS = [['no-op'], ['create'], ['read'], ['update'], ['delete'],
           ['delete', 'create'], ['create', 'delete']]
DISPOSABLE = {('aws_eip', 'public'), ('aws_lb', 'nlb'), ('aws_security_group', 'nlb'),
              ('aws_lb_target_group', 'target'), ('aws_lb_listener', 'tcp'),
              ('aws_lb_target_group_attachment', 'fixed'),
              ('aws_autoscaling_group', 'group'), ('aws_launch_template', 'group')}
# Managed resources region-host creates in group mode (main.tf and group*.tf).
# A cleanup manifest may name these only inside a proven group module.
GROUP_DISPOSABLE = {
    ('aws_iam_role', 'host'), ('aws_iam_instance_profile', 'host'),
    ('aws_iam_role_policy', 'host_buckets'), ('aws_iam_role_policy', 'host_route53'),
    ('aws_iam_role_policy', 'host_steering'), ('aws_iam_role_policy', 'host_metrics'),
    ('aws_iam_role_policy', 'host_ssm_parameter_scope'),
    ('aws_iam_role_policy', 'alert_publish'),
    ('aws_iam_role_policy', 'host_release_key_deny'), ('aws_iam_role_policy', 'host_terminations'),
    ('aws_iam_role_policy', 'group'), ('aws_iam_role_policy_attachment', 'host_ssm'),
    ('aws_sns_topic', 'alerts'), ('aws_sns_topic_subscription', 'alerts_email'),
    ('aws_sqs_queue', 'terminations'), ('aws_sqs_queue_policy', 'terminations'),
    ('aws_cloudwatch_event_rule', 'terminations'), ('aws_cloudwatch_event_target', 'terminations'),
    ('aws_security_group', 'group'), ('aws_launch_template', 'group'),
    ('aws_autoscaling_group', 'group'), ('aws_ssm_parameter', 'group_queue'),
    ('aws_ssm_parameter', 'group_ingress'),
    ('aws_cloudwatch_metric_alarm', 'termination_queue_age'),
    ('aws_cloudwatch_metric_alarm', 'group_capacity'), ('aws_cloudwatch_metric_alarm', 'group_memory'),
    ('aws_cloudwatch_metric_alarm', 'group_clock'),
    ('aws_cloudwatch_metric_alarm', 'group_clock_missing'),
    ('aws_cloudwatch_metric_alarm', 'group_suspect_holder'),
    ('aws_cloudwatch_event_rule', 'group_launch_failed'),
    ('aws_cloudwatch_event_target', 'group_launch_failed'),
    ('aws_sns_topic_policy', 'group_launch_failed')}
MISSING = object()


class Refused(Exception):
    pass


def same(left, right):
    # JSON booleans and numbers compare equal in Python unless types are preserved.
    return json.dumps(left, sort_keys=True) == json.dumps(right, sort_keys=True)


def address_parts(address):
    if not isinstance(address, str):
        return None
    return ADDRESS.fullmatch(address)


def module_prefix(address, parts):
    return address[:parts.start('data') if parts['data'] else parts.start('type')]


def group_module(document, prefix):
    # Only an unindexed call whose mode is the literal "group" is proven.
    # Each enclosing call must resolve exactly and carry no count or for_each.
    if not re.fullmatch(rf'(?:module\.{IDENT}\.)+', prefix):
        return False
    configuration = document.get('configuration')
    module = configuration.get('root_module') if isinstance(configuration, dict) else None
    call = None
    for name in re.findall(rf'module\.({IDENT})\.', prefix):
        calls = module.get('module_calls') if isinstance(module, dict) else None
        call = calls.get(name) if isinstance(calls, dict) else None
        if (not isinstance(call, dict) or
                'count_expression' in call or 'for_each_expression' in call):
            return False
        module = call.get('module')
    expressions = call.get('expressions')
    return isinstance(expressions, dict) and same(expressions.get('mode'), {'constant_value': 'group'})


def group_modules(document, rows):
    # Fixed-mode resources or data under a prefix, even without an instance,
    # leave the whole subtree on the fixed rules in every plan/state source.
    found = []
    for row in rows:
        if isinstance(row, dict):
            found.append((row.get('address'), row.get('type'), row.get('name')))
            if 'previous_address' in row:
                found.append((row['previous_address'], None, None))
    for section in ['prior_state', 'planned_values']:
        found += [(row.get('address'), row.get('type'), row.get('name'))
                  for row in state_resources(document, section)]
    prefixes, boxes = set(), []
    for address, kind, name in found:
        parts = address_parts(address)
        if parts is None:
            if (kind in {k for k, _ in FIXED_MODE_MARKERS} or
                    any(k in str(address) for k, _ in FIXED_MODE_MARKERS)):
                return set()
            continue
        prefix = module_prefix(address, parts)
        prefixes.add(prefix)
        if ('aws_instance' in {kind, parts['type']} or
                (kind, name) in FIXED_MODE_MARKERS or
                (parts['type'], parts['name']) in FIXED_MODE_MARKERS):
            boxes.append(re.sub(INDEX, '', prefix))
    return {prefix for prefix in prefixes if group_module(document, prefix) and
            not any(box.startswith(prefix) for box in boxes)}


def fixed(kind, name, prefix, groups):
    if kind == 'aws_instance' or kind in RULES:
        return True
    if prefix in groups:
        return False
    return (kind in {'aws_security_group', 'aws_eip'} and name == 'host' or
            kind == 'aws_cloudwatch_metric_alarm' and name == 'host_auto_recover' or
            kind in HOST_IAM and (name == 'host' or name.startswith('host_') or
                                  name == 'store_user_boundary'))


def unknown(value):
    if value is False:
        return False
    if isinstance(value, dict):
        return any(unknown(v) for v in value.values())
    if isinstance(value, list):
        return any(unknown(v) for v in value)
    return True


def changes(document):
    if (not isinstance(document, dict) or
            not re.fullmatch(r'1\.[0-9]+', str(document.get('format_version', ''))) or
            not isinstance(document.get('resource_changes'), list)):
        raise ValueError('invalid plan structure or format_version')
    if document.get('errored') is True:
        raise Refused(UNKNOWN % '<plan>')
    rows = document['resource_changes']
    if not rows:
        raise Refused(UNKNOWN % '<plan>')
    drift = document.get('resource_drift', [])
    if not isinstance(drift, list):
        raise ValueError('invalid resource_drift')
    return rows + drift


def parse_resource(row, groups):
    if not isinstance(row, dict):
        raise Refused(UNKNOWN % '<resource>')
    address = row.get('address')
    parts = address_parts(address)
    if (parts is None or row.get('type') != parts['type'] or row.get('name') != parts['name'] or
            row.get('mode') != ('data' if parts['data'] else 'managed')):
        raise Refused(UNKNOWN % address)
    change = row.get('change')
    if (not isinstance(change, dict) or
            not {'actions', 'before', 'after', 'after_unknown'} <= change.keys() or
            not change.keys() <= CHANGE_FIELDS or
            not isinstance(change['after_unknown'], (dict, bool)) or
            change['actions'] not in ACTIONS or
            any(value is not None and not isinstance(value, dict)
                for value in [change['before'], change['after']] +
                [change.get(key) for key in PROVIDER_IDENTITY_FIELDS]) or
            change.get('importing') is not None or change.get('generated_config') is not None):
        raise Refused(UNKNOWN % address)
    actions, before, after = change['actions'], change['before'], change['after']
    if (actions == ['create'] and (before is not None or after is None) or
            actions == ['delete'] and (before is None or after is not None) or
            actions in [['no-op'], ['update'], ['delete', 'create'], ['create', 'delete']]
            and (before is None or after is None)):
        raise Refused(UNKNOWN % address)
    if actions == ['no-op'] and not same(before, after):
        raise Refused(UNKNOWN % address)
    previous = row.get('previous_address')
    if previous is not None:
        old = address_parts(previous)
        prefix = module_prefix(address, parts)
        if (old is not None and module_prefix(previous, old) != prefix and
                (module_prefix(previous, old) in groups or prefix in groups)):
            raise Refused(FIXED % (address, '/'.join(actions)))
        if (old is not None and
                (fixed(old['type'], old['name'], module_prefix(previous, old), groups) or
                 fixed(parts['type'], parts['name'], prefix, groups) or
                 old['type'] in {'aws_eip', 'aws_autoscaling_group'} or
                 parts['type'] in {'aws_eip', 'aws_autoscaling_group'}) and
                (old['type'], old['name']) != (parts['type'], parts['name'])):
            raise Refused(FIXED % (address, '/'.join(actions)))
        if (old is None or old['type'] != parts['type'] or old['data'] != parts['data'] or
                actions != ['no-op'] or not same(before, after) or unknown(change['after_unknown'])):
            raise Refused(UNKNOWN % address)
    return address, parts['type'], parts['name'], change


def pointer_tokens(pointer):
    if (not isinstance(pointer, str) or not pointer.startswith('/') or pointer == '/' or
            '*' in pointer or '?' in pointer or re.search(r'~(?![01])', pointer)):
        raise Refused(ALLOW)
    return [s.replace('~1', '/').replace('~0', '~') for s in pointer[1:].split('/')]


def lookup(value, tokens):
    for token in tokens:
        if isinstance(value, dict):
            value = value.get(token, MISSING)
        elif isinstance(value, list) and re.fullmatch(r'0|[1-9][0-9]*', token):
            index = int(token)
            value = value[index] if index < len(value) else MISSING
        else:
            return MISSING
    return value


def differences(before, after, path=()):
    if same(before, after):
        return []
    if isinstance(before, dict) and isinstance(after, dict):
        out = []
        for key in before.keys() | after.keys():
            if key not in before or key not in after:
                out.append(path + (key,))
            else:
                out.extend(differences(before[key], after[key], path + (key,)))
        return out
    if isinstance(before, list) and isinstance(after, list) and len(before) == len(after):
        return [diff for index, (old, new) in enumerate(zip(before, after))
                for diff in differences(old, new, path + (str(index),))]
    return [path]


def allow_entries(entries):
    if not isinstance(entries, list):
        raise Refused(ALLOW)
    seen = set()
    for entry in entries:
        if (not isinstance(entry, dict) or
                set(entry) != {'address', 'attribute', 'before', 'after', 'purpose', 'approval'} or
                address_parts(entry['address']) is None or
                any(c in entry['address'] for c in '*?') or
                any(not isinstance(entry[k], str) or not entry[k].strip() for k in ['purpose', 'approval'])):
            raise Refused(ALLOW)
        pointer_tokens(entry['attribute'])
        key = (entry['address'], entry['attribute'])
        if key in seen:
            raise Refused(ALLOW)
        seen.add(key)
    return entries


def allowed(address, change, entries):
    if change['actions'] != ['update']:
        return False
    paths = []
    for entry in entries:
        if entry['address'] != address:
            continue
        tokens = pointer_tokens(entry['attribute'])
        before, after = (lookup(change[k], tokens) for k in ['before', 'after'])
        if (before is MISSING or after is MISSING or same(before, after) or
                not same(before, entry['before']) or not same(after, entry['after'])):
            raise Refused(ALLOW)
        paths.append(tuple(tokens))
    diffs = differences(change['before'], change['after'])
    return bool(paths) and bool(diffs) and all(
        any(diff[:len(path)] == path for path in paths) for diff in diffs)


def state_resources(document, section='prior_state'):
    def walk(module):
        if not isinstance(module, dict):
            raise ValueError('invalid prior_state module')
        resources = module.get('resources', [])
        children = module.get('child_modules', [])
        if not isinstance(resources, list) or not isinstance(children, list):
            raise ValueError('invalid prior_state resources')
        for row in resources:
            if not isinstance(row, dict) or not isinstance(row.get('values'), dict):
                raise ValueError('invalid prior_state resource')
            yield row
        for child in children:
            yield from walk(child)
    prior = document.get(section, {})
    if not isinstance(prior, dict):
        raise ValueError('invalid prior_state')
    values = prior.get('values', {}) if section == 'prior_state' else prior
    if not isinstance(values, dict):
        raise ValueError('invalid prior_state values')
    return list(walk(values.get('root_module', {})))


def strings(value):
    if isinstance(value, str):
        yield value
    elif isinstance(value, dict):
        for child in value.values():
            yield from strings(child)
    elif isinstance(value, list):
        for child in value:
            yield from strings(child)


def fixed_identities(resources, groups):
    identities = set()
    for address, kind, name, values in resources:
        parts = address_parts(address)
        if not fixed(kind, name, parts and module_prefix(address, parts), groups):
            continue
        keys = []
        if kind == 'aws_instance':
            keys = ['id', 'primary_network_interface_id']
            identities.update(v for v in strings(values) if v.startswith('eni-'))
        elif kind == 'aws_eip':
            keys = ['id', 'allocation_id', 'public_ip']
        elif kind == 'aws_security_group':
            keys = ['id']
        elif kind in {'aws_iam_role', 'aws_iam_instance_profile'}:
            keys = ['id', 'name', 'arn']
        identities.update(v for key in keys if isinstance(v := values.get(key), str) and v)
    return identities


def cleanup_entries(manifest, rows, groups):
    if manifest is None:
        return set()
    if (not isinstance(manifest, dict) or
            set(manifest) != {'purpose', 'approval', 'resources', 'creation_plan'} or
            any(not isinstance(manifest[k], str) or not manifest[k].strip() for k in ['purpose', 'approval']) or
            not isinstance(manifest['resources'], list) or not manifest['resources']):
        raise Refused(MANIFEST)
    # The reviewed creation plan proves these addresses were new. The allocation
    # IDs, filled in after that apply, bind cleanup to those exact allocations.
    creation = manifest['creation_plan']
    try:
        creation_groups = group_modules(creation, changes(creation))
        created = {row['address']: row for row in changes(creation)}
        prior_eips = {row['values'].get('id') for row in state_resources(creation)
                      if row.get('type') == 'aws_eip'}
        prior_addresses = {row['address'] for row in state_resources(creation)}
        for row in changes(creation):
            if row.get('type') == 'aws_eip':
                if row['change'].get('before'):
                    prior_eips.add(row['change']['before'].get('id'))
                if row.get('mode') == 'data' and row['change'].get('after'):
                    prior_eips.add(row['change']['after'].get('id'))
    except (KeyError, TypeError, ValueError):
        raise Refused(MANIFEST) from None
    current = {row['address']: row for row in rows}
    disposable, allocations = set(), set()
    for entry in manifest['resources']:
        if not isinstance(entry, dict) or not isinstance(entry.get('address'), str):
            raise Refused(MANIFEST)
        address = entry['address']
        if address in disposable or address in prior_addresses or address not in current or address not in created:
            raise Refused(MANIFEST)
        _, kind, name, change = parse_resource(current[address], groups)
        prefix = module_prefix(address, address_parts(address))
        # Group kinds need both plans to prove the same group module.
        group_kind = ((kind, name) in GROUP_DISPOSABLE and
                      prefix in groups and prefix in creation_groups)
        if (fixed(kind, name, prefix, groups) or
                ((kind, name) not in DISPOSABLE and not group_kind) or
                current[address]['mode'] != 'managed' or change['actions'] != ['delete'] or
                unknown(change['after_unknown'])):
            raise Refused(MANIFEST)
        birth = created[address]
        _, _, _, first = parse_resource(birth, creation_groups)
        if (birth['mode'] != 'managed' or first['actions'] != ['create'] or
                'previous_address' in birth):
            raise Refused(MANIFEST)
        if kind == 'aws_eip':
            allocation = entry.get('allocation_id')
            if (set(entry) != {'address', 'allocation_id'} or not isinstance(allocation, str) or
                    not allocation.startswith('eipalloc-') or allocation in prior_eips or allocation in allocations or
                    allocation != change['before'].get('id')):
                raise Refused(MANIFEST)
            allocations.add(allocation)
        elif set(entry) != {'address'}:
            raise Refused(MANIFEST)
        disposable.add(address)
    return disposable


IDENTITY_FIELDS = {'instance_id', 'network_interface_id', 'role', 'allocation_id'}


def unknown_identity_paths(value, path=()):
    if isinstance(value, dict):
        for key, child in value.items():
            if key in IDENTITY_FIELDS and unknown(child):
                yield path + (key,)
            else:
                yield from unknown_identity_paths(child, path + (key,))
    elif isinstance(value, list):
        for index, child in enumerate(value):
            yield from unknown_identity_paths(child, path + (str(index),))


def group_role_provenance(document, parsed, address, kind, change, paths, identities):
    # This exception proves one destination: a newly created group's new role.
    # Instance state, disks, ENIs and EIPs have no group-create exception.
    if (kind not in {'aws_iam_role_policy', 'aws_iam_role_policy_attachment', 'aws_iam_instance_profile'} or
            change['actions'] != ['create'] or paths != [('role',)]):
        return False
    parts = address_parts(address)
    prefix = address[:parts.start('type')]
    role_address = prefix + 'aws_iam_role.host'
    roles = [c for a, k, n, c in parsed if a == role_address and k == 'aws_iam_role' and n == 'host']
    groups = [c for a, k, n, c in parsed if a == prefix + 'aws_autoscaling_group.group[0]' and
              k == 'aws_autoscaling_group' and n == 'group']
    if len(roles) != 1 or len(groups) != 1:
        return False
    for candidate in [roles[0], groups[0]]:
        name = (candidate['after'] or {}).get('name')
        if (candidate['actions'] != ['create'] or not isinstance(name, str) or not name or
                name in identities or unknown(candidate['after_unknown'].get('name', False))):
            return False
    # Configuration references must resolve inside this exact module instance.
    # Indexed module calls cannot be proven from static configuration alone.
    if '[' in prefix:
        return False
    module = document.get('configuration', {}).get('root_module', {})
    for call in re.findall(r'module\.(' + IDENT + r')\.', prefix):
        module = module.get('module_calls', {}).get(call, {}).get('module', {})
    local_address = re.sub(r'\[[^\]]+\]$', '', address[len(prefix):])
    configs = [r for r in module.get('resources', []) if r.get('address') == local_address]
    if len(configs) != 1:
        return False
    expression = configs[0].get('expressions', {}).get('role', {})
    if set(expression) != {'references'}:
        return False
    refs = expression['references']
    return (isinstance(refs, list) and
            set(refs) in [{'aws_iam_role.host.id'}, {'aws_iam_role.host.id', 'aws_iam_role.host'}])


def check(document, entries, manifest):
    rows = changes(document)
    groups = group_modules(document, rows)
    parsed = [parse_resource(row, groups) for row in rows]
    drift_before = {}
    for address, kind, _, change in parsed[len(document['resource_changes']):]:
        if kind == 'aws_autoscaling_group' and change['before'] is not None:
            drift_before.setdefault(address, []).append(change['before'])
    entries = allow_entries(entries)
    disposable = cleanup_entries(manifest, rows, groups)
    existing = [(address, kind, name, change['before'])
                for row, (address, kind, name, change) in zip(rows, parsed)
                if row['mode'] == 'managed' and change['before'] is not None]
    existing += [(row['address'], row.get('type'), row.get('name'), row['values'])
                 for row in state_resources(document) if row.get('mode') == 'managed']
    fixed_modules = set()
    for address, kind, name, values in existing:
        parts = address_parts(address)
        if parts is None or not isinstance(name, str):
            raise Refused(UNKNOWN % address)
        if fixed(kind, name, module_prefix(address, parts), groups) and kind not in RULES:
            fixed_modules.add(module_prefix(address, parts))
    created = {address for address, _, _, change in parsed
               if change['actions'] == ['create']}
    existing_addresses = {address for address, _, _, _ in existing}
    planned = [(row['address'], row.get('type'), row.get('name'), row['values'])
               for row in state_resources(document, 'planned_values')
               if row.get('mode') == 'managed' and
               (row['address'] not in created or row['address'] in existing_addresses)]
    planned += [(address, kind, name, change['after'])
                for row, (address, kind, name, change) in zip(rows, parsed)
                if row['mode'] == 'managed' and change['before'] is not None and change['after'] is not None]
    identities = fixed_identities(existing + planned, groups)
    for index, (row, (address, kind, name, change)) in enumerate(zip(rows, parsed)):
        if row['mode'] == 'data':
            continue
        before, after, actions = change['before'], change['after'], change['actions']
        if change['after_unknown'] is True:
            raise Refused(UNKNOWN % address)
        identity_paths = list(unknown_identity_paths(change['after_unknown']))
        if identity_paths and not group_role_provenance(
                document, parsed, address, kind, change, identity_paths, identities):
            raise Refused(UNKNOWN % address)
        # Adding a standalone rule also changes a fixed SG. Unknown destinations
        # are refused; this module uses inline rules for its new NLB SG.
        if kind in RULES and actions == ['create']:
            sg = after.get('security_group_id')
            if not sg or unknown(change['after_unknown']):
                raise Refused(FIXED % (address, 'create'))
        parts = address_parts(address)
        prefix = module_prefix(address, parts)
        same_module = prefix in fixed_modules
        related = any(value in identities for value in strings([before, after]))
        if kind == 'aws_lb_target_group_attachment' and actions in [['create'], ['delete']]:
            related = False
        if unknown(change['after_unknown']) and (kind == 'aws_eip_association' or
                                                kind in HOST_IAM and same_module):
            related = True
        is_fixed = fixed(kind, name, prefix, groups) or related
        if before is None:
            if related or is_fixed and same_module:
                raise Refused(FIXED % (address, '/'.join(actions)))
            continue
        guarded = is_fixed or kind in {'aws_eip', 'aws_autoscaling_group'}
        if guarded and (unknown(change['after_unknown']) or actions == ['read']):
            raise Refused(UNKNOWN % address)
        if is_fixed:
            if actions == ['no-op'] and same(before, after):
                continue
            if not allowed(address, change, entries):
                raise Refused(FIXED % (address, '/'.join(actions)))
        if address in disposable and not is_fixed:
            continue
        if kind == 'aws_eip':
            if 'delete' in actions:
                raise Refused(PROTECTED % address)
            if actions == ['no-op'] and not same(before, after):
                raise Refused(UNKNOWN % address)
        elif kind == 'aws_autoscaling_group':
            if 'delete' in actions:
                raise Refused(DECREASE % address)
            for key in ['min_size', 'max_size', 'desired_capacity']:
                old, new = before.get(key), after.get(key)
                if (type(old) is not int or type(new) is not int or old < 0 or new < 0):
                    raise Refused(UNKNOWN % address)
                if index < len(document['resource_changes']) and new < old:
                    raise Refused(DECREASE % address)
                if index < len(document['resource_changes']):
                    for baseline in drift_before.get(address, []):
                        applied = baseline.get(key)
                        if type(applied) is not int or applied < 0:
                            raise Refused(UNKNOWN % address)
                        if new < applied:
                            raise Refused(DECREASE % address)
    # Stale exceptions do not silently carry into a different plan.
    for entry in entries:
        matches = [change for address, _, _, change in parsed if address == entry['address']]
        if len(matches) != 1 or not allowed(entry['address'], matches[0], [entry]):
            # Multiple exact attributes on one resource are checked together above.
            if len(matches) != 1 or not allowed(entry['address'], matches[0], entries):
                raise Refused(ALLOW)
    return len(rows)


def read_json(path):
    def pairs(items):
        result = {}
        for key, value in items:
            if key in result:
                raise ValueError('duplicate JSON key')
            result[key] = value
        return result
    def invalid_constant(value):
        raise ValueError('invalid JSON constant')
    with open(path, encoding='utf-8') as source:
        return json.load(source, object_pairs_hook=pairs, parse_constant=invalid_constant)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('plan')
    parser.add_argument('--allow-list')
    parser.add_argument('--cleanup-manifest')
    args = parser.parse_args()
    try:
        count = check(read_json(args.plan), read_json(args.allow_list) if args.allow_list else [],
                      read_json(args.cleanup_manifest) if args.cleanup_manifest else None)
    except Refused as error:
        print(error, file=sys.stderr)
        return 1
    except (OSError, ValueError, TypeError, KeyError, RecursionError) as error:
        print(PARSE % error, file=sys.stderr)
        return 2
    print(OK % count)
    return 0


if __name__ == '__main__':
    sys.exit(main())
