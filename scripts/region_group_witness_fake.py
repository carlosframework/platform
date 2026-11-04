"""Offline, stateful model of the AWS calls made by region-group-boot-witness.py.

Simulation only: every id, identity and evidence byte here is invented. Nothing
in this module spawns a process, opens a socket or reads AWS credentials.
"""
import base64
import copy
import gzip
import hashlib
import io
import json
import tarfile
from datetime import datetime, timedelta, timezone

# The fixture bootstrap binary. No real artifact is available offline, so the
# source object, the scratch copy and every download carry exactly these bytes.
# Its SHA-256 is NOT the harness BOOT_SHA; the harness injects that comparison.
OFFLINE_BOOTSTRAP = b'F4 offline bootstrap'
OFFLINE_BOOTSTRAP_SHA256 = hashlib.sha256(OFFLINE_BOOTSTRAP).hexdigest()
OFFLINE_BOOTSTRAP_CHECKSUM = base64.b64encode(hashlib.sha256(OFFLINE_BOOTSTRAP).digest()).decode()
ARTIFACT_KEY = 'bootstrap/router/v0.34.2/carlos-linux-arm64'
SIM_VPC = 'vpc-0f4simulated0001'
SIM_KMS_KEY_ID = '0f4f4f4f-0000-4000-8000-00000000f4f4'
SIM_EPOCH = datetime(2026, 11, 4, 12, 0, 0, tzinfo=timezone.utc)
EBS_FIELDS = {'VolumeSize', 'VolumeType', 'Encrypted', 'DeleteOnTermination', 'Iops', 'Throughput',
              'KmsKeyId', 'SnapshotId'}
RUN_FIELDS = ('ImageId', 'InstanceType', 'MinCount', 'MaxCount', 'ClientToken', 'UserData', 'IamInstanceProfile',
              'MetadataOptions', 'BlockDeviceMappings', 'NetworkInterfaces', 'TagSpecifications')
STATES = {'pending': 0, 'running': 16, 'shutting-down': 32, 'terminated': 48}


def _hex(*parts, n=17):
    return hashlib.sha256('|'.join(parts).encode()).hexdigest()[:n]


class FakeAWS:
    dry = True

    def __init__(self, harness_module, signed_pointer_bytes, directory, dry=True):
        assert dry, 'FakeAWS is simulation only'
        self.h = harness_module
        self.directory = directory
        self.dry = True
        self.calls = []
        self.fail_before = {}
        self.fail_after = {}
        self._tick = 0
        self.roles, self.profiles = {}, {}
        self.parameters = {}  # name -> dict(type, tags, history[list of dicts])
        self.objects = {}  # key -> [version dicts, oldest first]
        self.instances, self.volumes, self.launches = {}, {}, {}
        self.console_polls = {}
        self._put(self.h.POINTER_KEY, signed_pointer_bytes, version='sim-pointer-0001')
        self._put(self.h.BOOT_KEY, OFFLINE_BOOTSTRAP, version=self.h.BOOT_VERSION)
        self._put(ARTIFACT_KEY, OFFLINE_BOOTSTRAP, version='sim-artifact-0001')

    # ---- plumbing -------------------------------------------------------
    def __call__(self, service, operation, _file=None, _timeout=90, _user_data=None, **params):
        if _user_data is not None:
            assert service == 'ec2' and operation == 'run-instances' and 'UserData' not in params
            params['UserData'] = _user_data.read_bytes()
        self.calls.append((service, operation, copy.deepcopy(params)))
        safe = dict(params)
        if operation == 'put-parameter':
            safe['Value'] = '[REDACTED]'
        if operation == 'run-instances':
            safe['UserData'] = f'[raw gzip MIME {len(params["UserData"])} bytes]'
        self.h.print('SIMULATED AWS', service, operation, json.dumps(safe, sort_keys=True, default=str), flush=True)
        key = (service, operation)
        handler = getattr(self, ('_' + service + '_' + operation).replace('-', '_'), None)
        if handler is None:
            raise AssertionError(f'unmodeled AWS operation: {service} {operation}')
        if key in self.fail_before:
            raise self.fail_before.pop(key)
        result = handler(params, _file)
        if key in self.fail_after:
            raise self.fail_after.pop(key)
        return copy.deepcopy(result)

    def _error(self, service, operation, code, detail=''):
        return self.h.AWSError(service, operation, code, detail)

    def _now(self):
        self._tick += 1
        return (SIM_EPOCH + timedelta(seconds=self._tick)).isoformat()

    @staticmethod
    def _check(p, required=(), optional=()):
        missing = set(required) - set(p)
        extra = set(p) - set(required) - set(optional)
        if missing or extra:
            raise AssertionError(f'unexpected AWS parameters: missing={sorted(missing)} extra={sorted(extra)}')

    # ---- sts / kms ------------------------------------------------------
    def _sts_get_caller_identity(self, p, f):
        self._check(p)
        return dict(UserId='AIDASIMULATEDF4', Account=self.h.ACCOUNT,
                    Arn=f'arn:aws:sts::{self.h.ACCOUNT}:assumed-role/simulated-f4/offline')

    def _kms_describe_key(self, p, f):
        self._check(p, ['KeyId'])
        if p['KeyId'] != 'alias/aws/ssm':
            raise self._error('kms', 'describe-key', 'NotFoundException', p['KeyId'])
        arn = f'arn:aws:kms:{self.h.REGION}:{self.h.ACCOUNT}:key/{SIM_KMS_KEY_ID}'
        return {'KeyMetadata': dict(AWSAccountId=self.h.ACCOUNT, KeyId=SIM_KMS_KEY_ID, Arn=arn, Enabled=True,
                                    KeyState='Enabled', KeyManager='AWS', KeySpec='SYMMETRIC_DEFAULT')}

    # ---- iam ------------------------------------------------------------
    def _role_view(self, role, tags=True):
        view = {k: role[k] for k in ('Path', 'RoleName', 'RoleId', 'Arn', 'CreateDate', 'AssumeRolePolicyDocument')}
        if tags:
            view['Tags'] = role['Tags']
        return view

    def _profile_view(self, profile):
        return dict(Path='/', InstanceProfileName=profile['Name'], InstanceProfileId=profile['Id'],
                    Arn=profile['Arn'], CreateDate=profile['CreateDate'], Tags=profile['Tags'],
                    Roles=[self._role_view(self.roles[n], tags=False) for n in profile['Roles']])

    def _no_role(self, op, name):
        return self._error('iam', op, 'NoSuchEntity', f'The role with name {name} cannot be found.')

    def _no_profile(self, op, name):
        return self._error('iam', op, 'NoSuchEntity', f'Instance Profile {name} cannot be found.')

    def _iam_get_role(self, p, f):
        self._check(p, ['RoleName'])
        if p['RoleName'] not in self.roles:
            raise self._no_role('get-role', p['RoleName'])
        return {'Role': self._role_view(self.roles[p['RoleName']])}

    def _iam_create_role(self, p, f):
        self._check(p, ['RoleName', 'AssumeRolePolicyDocument'], ['Tags'])
        name = p['RoleName']
        if name in self.roles:
            raise self._error('iam', 'create-role', 'EntityAlreadyExists', name)
        self.roles[name] = dict(Path='/', RoleName=name, RoleId='AROA' + _hex('role', name).upper(),
                                Arn=f'arn:aws:iam::{self.h.ACCOUNT}:role/{name}', CreateDate=self._now(),
                                AssumeRolePolicyDocument=json.loads(p['AssumeRolePolicyDocument']),
                                Tags=copy.deepcopy(p.get('Tags', [])), policies={})
        return {'Role': self._role_view(self.roles[name])}

    def _iam_put_role_policy(self, p, f):
        self._check(p, ['RoleName', 'PolicyName', 'PolicyDocument'])
        if p['RoleName'] not in self.roles:
            raise self._no_role('put-role-policy', p['RoleName'])
        self.roles[p['RoleName']]['policies'][p['PolicyName']] = json.loads(p['PolicyDocument'])
        return {}

    def _iam_get_role_policy(self, p, f):
        self._check(p, ['RoleName', 'PolicyName'])
        role = self.roles.get(p['RoleName'])
        if role is None or p['PolicyName'] not in role['policies']:
            raise self._error('iam', 'get-role-policy', 'NoSuchEntity', 'policy or role not found')
        return dict(RoleName=p['RoleName'], PolicyName=p['PolicyName'], PolicyDocument=role['policies'][p['PolicyName']])

    def _iam_delete_role_policy(self, p, f):
        self._check(p, ['RoleName', 'PolicyName'])
        role = self.roles.get(p['RoleName'])
        if role is None or p['PolicyName'] not in role['policies']:
            raise self._error('iam', 'delete-role-policy', 'NoSuchEntity', 'policy or role not found')
        del role['policies'][p['PolicyName']]
        return {}

    def _iam_delete_role(self, p, f):
        self._check(p, ['RoleName'])
        name = p['RoleName']
        if name not in self.roles:
            raise self._no_role('delete-role', name)
        if self.roles[name]['policies']:
            raise self._error('iam', 'delete-role', 'DeleteConflict', 'Cannot delete entity, must delete policies first.')
        if any(name in x['Roles'] for x in self.profiles.values()):
            raise self._error('iam', 'delete-role', 'DeleteConflict', 'Cannot delete entity, must remove role from instance profiles first.')
        del self.roles[name]
        return {}

    def _iam_create_instance_profile(self, p, f):
        self._check(p, ['InstanceProfileName'], ['Tags'])
        name = p['InstanceProfileName']
        if name in self.profiles:
            raise self._error('iam', 'create-instance-profile', 'EntityAlreadyExists', name)
        self.profiles[name] = dict(Name=name, Id='AIPA' + _hex('profile', name).upper(),
                                   Arn=f'arn:aws:iam::{self.h.ACCOUNT}:instance-profile/{name}',
                                   CreateDate=self._now(), Tags=copy.deepcopy(p.get('Tags', [])), Roles=[])
        return {'InstanceProfile': self._profile_view(self.profiles[name])}

    def _iam_get_instance_profile(self, p, f):
        self._check(p, ['InstanceProfileName'])
        if p['InstanceProfileName'] not in self.profiles:
            raise self._no_profile('get-instance-profile', p['InstanceProfileName'])
        return {'InstanceProfile': self._profile_view(self.profiles[p['InstanceProfileName']])}

    def _iam_add_role_to_instance_profile(self, p, f):
        self._check(p, ['InstanceProfileName', 'RoleName'])
        profile = self.profiles.get(p['InstanceProfileName'])
        if profile is None:
            raise self._no_profile('add-role-to-instance-profile', p['InstanceProfileName'])
        if p['RoleName'] not in self.roles:
            raise self._no_role('add-role-to-instance-profile', p['RoleName'])
        if profile['Roles']:
            raise self._error('iam', 'add-role-to-instance-profile', 'LimitExceeded', 'one role per instance profile')
        profile['Roles'].append(p['RoleName'])
        return {}

    def _iam_remove_role_from_instance_profile(self, p, f):
        self._check(p, ['InstanceProfileName', 'RoleName'])
        profile = self.profiles.get(p['InstanceProfileName'])
        if profile is None:
            raise self._no_profile('remove-role-from-instance-profile', p['InstanceProfileName'])
        if p['RoleName'] not in profile['Roles']:
            raise self._no_role('remove-role-from-instance-profile', p['RoleName'])
        profile['Roles'].remove(p['RoleName'])
        return {}

    def _iam_delete_instance_profile(self, p, f):
        self._check(p, ['InstanceProfileName'])
        profile = self.profiles.get(p['InstanceProfileName'])
        if profile is None:
            raise self._no_profile('delete-instance-profile', p['InstanceProfileName'])
        if profile['Roles']:
            raise self._error('iam', 'delete-instance-profile', 'DeleteConflict', 'Cannot delete entity, must remove roles from instance profile first.')
        del self.profiles[p['InstanceProfileName']]
        return {}

    # ---- ssm ------------------------------------------------------------
    def _param_view(self, name, entry, version, decrypt):
        value = version['Value']
        if entry['type'] == 'SecureString' and not decrypt:
            value = 'simulated-ciphertext:' + hashlib.sha256(value.encode()).hexdigest()[:16]
        return dict(Name=name, Type=entry['type'], Value=value, Version=version['Version'],
                    LastModifiedDate=version['LastModifiedDate'], DataType='text',
                    ARN=f'arn:aws:ssm:{self.h.REGION}:{self.h.ACCOUNT}:parameter{name}')

    def _ssm_put_parameter(self, p, f):
        self._check(p, ['Name', 'Value', 'Type'], ['Overwrite', 'Tags', 'KeyId'])
        if 'Tags' in p and 'Overwrite' in p:
            raise self._error('ssm', 'put-parameter', 'ValidationException', 'tags with overwrite')
        name = p['Name']
        if not name.startswith('/') or p['Type'] not in ('String', 'SecureString'):
            raise self._error('ssm', 'put-parameter', 'ValidationException', name)
        if 'KeyId' in p and (p['Type'] != 'SecureString' or p['KeyId'] != 'alias/aws/ssm'):
            raise self._error('ssm', 'put-parameter', 'ValidationException', 'unsupported KeyId')
        entry = self.parameters.get(name)
        if entry is not None:
            if not p.get('Overwrite'):
                raise self._error('ssm', 'put-parameter', 'ParameterAlreadyExists', name)
            if p.get('Tags'):
                raise self._error('ssm', 'put-parameter', 'InvalidParameter', 'tags with overwrite')
            if entry['type'] != p['Type']:
                raise self._error('ssm', 'put-parameter', 'HierarchyTypeMismatchException', name)
        else:
            entry = self.parameters[name] = dict(type=p['Type'], tags=copy.deepcopy(p.get('Tags', [])), history=[])
        version = len(entry['history']) + 1
        entry['history'].append(dict(Version=version, Value=p['Value'], LastModifiedDate=self._now()))
        return {'Version': version, 'Tier': 'Standard'}

    def _ssm_get_parameter(self, p, f):
        self._check(p, ['Name'], ['WithDecryption'])
        entry = self.parameters.get(p['Name'])
        if entry is None:
            raise self._error('ssm', 'get-parameter', 'ParameterNotFound', p['Name'])
        return {'Parameter': self._param_view(p['Name'], entry, entry['history'][-1], p.get('WithDecryption', False))}

    def _ssm_get_parameter_history(self, p, f):
        self._check(p, ['Name'], ['WithDecryption'])
        entry = self.parameters.get(p['Name'])
        if entry is None:
            raise self._error('ssm', 'get-parameter-history', 'ParameterNotFound', p['Name'])
        return {'Parameters': [self._param_view(p['Name'], entry, v, p.get('WithDecryption', False)) for v in entry['history']]}

    def _ssm_get_parameters_by_path(self, p, f):
        self._check(p, ['Path'], ['Recursive', 'WithDecryption'])
        path = p['Path'].rstrip('/')
        if not p['Path'].startswith('/'):
            raise self._error('ssm', 'get-parameters-by-path', 'ValidationException', p['Path'])
        rows = []
        for name in sorted(self.parameters):
            if name.startswith(path + '/') and (p.get('Recursive') or '/' not in name[len(path) + 1:]):
                entry = self.parameters[name]
                rows.append(self._param_view(name, entry, entry['history'][-1], p.get('WithDecryption', False)))
        return {'Parameters': rows}

    def _ssm_delete_parameter(self, p, f):
        self._check(p, ['Name'])
        if p['Name'] not in self.parameters:
            raise self._error('ssm', 'delete-parameter', 'ParameterNotFound', p['Name'])
        del self.parameters[p['Name']]
        return {}

    def _ssm_list_tags_for_resource(self, p, f):
        self._check(p, ['ResourceType', 'ResourceId'])
        assert p['ResourceType'] == 'Parameter', 'unmodeled SSM resource type'
        entry = self.parameters.get(p['ResourceId'])
        if entry is None:
            raise self._error('ssm', 'list-tags-for-resource', 'InvalidResourceId', p['ResourceId'])
        return {'TagList': entry['tags']}

    # ---- s3 -------------------------------------------------------------
    def _put(self, key, data, metadata=None, checksum=None, version=None):
        versions = self.objects.setdefault(key, [])
        version = version or f'sim-v{sum(len(v) for v in self.objects.values()) + 1:06d}'
        versions.append(dict(VersionId=version, Data=data, Marker=False, Metadata=dict(metadata or {}),
                             Checksum=checksum, LastModified=self._now(),
                             ETag='"' + hashlib.md5(data).hexdigest() + '"'))
        return versions[-1]

    def _bucket(self, op, p):
        if p['Bucket'] != self.h.BUCKET:
            raise self._error('s3api', op, 'NoSuchBucket', p['Bucket'])

    def _find(self, op, p, code):
        """Resolve key/VersionId to a stored version, raising S3-shaped errors."""
        self._bucket(op, p)
        versions = self.objects.get(p['Key'], [])
        if 'VersionId' in p:
            found = next((v for v in versions if v['VersionId'] == p['VersionId']), None)
            if found is None:
                raise self._error('s3api', op, code, 'version not found')
            if found['Marker']:
                raise self._error('s3api', op, '405', 'MethodNotAllowed')
            return found
        if not versions or versions[-1]['Marker']:
            raise self._error('s3api', op, code, p['Key'])
        return versions[-1]

    @staticmethod
    def _meta(v):
        return dict(LastModified=v['LastModified'], ContentLength=len(v['Data']), ETag=v['ETag'],
                    VersionId=v['VersionId'], ContentType='binary/octet-stream', Metadata=v['Metadata'],
                    ServerSideEncryption='AES256')

    def _s3api_get_bucket_location(self, p, f):
        self._check(p, ['Bucket'])
        self._bucket('get-bucket-location', p)
        return {'LocationConstraint': self.h.REGION}

    def _s3api_get_bucket_versioning(self, p, f):
        self._check(p, ['Bucket'])
        self._bucket('get-bucket-versioning', p)
        return {'Status': 'Enabled', 'MFADelete': 'Disabled'}

    def _s3api_head_object(self, p, f):
        self._check(p, ['Bucket', 'Key'], ['VersionId', 'ChecksumMode'])
        v = self._find('head-object', p, '404')
        out = self._meta(v)
        if p.get('ChecksumMode') == 'ENABLED' and v['Checksum']:
            out['ChecksumSHA256'] = v['Checksum']
        return out

    def _s3api_get_object(self, p, f):
        self._check(p, ['Bucket', 'Key'], ['VersionId'])
        assert f is not None, 'get-object without an outfile is unmodeled'
        v = self._find('get-object', p, 'NoSuchKey')
        with open(f, 'wb') as out:
            out.write(v['Data'])
        return self._meta(v)

    def _s3api_copy_object(self, p, f):
        self._check(p, ['Bucket', 'Key', 'CopySource', 'MetadataDirective', 'Metadata', 'ChecksumAlgorithm'])
        assert p['ChecksumAlgorithm'] == 'SHA256' and p['MetadataDirective'] in ('REPLACE', 'COPY')
        self._bucket('copy-object', p)
        source, _, query = p['CopySource'].partition('?')
        bucket, _, key = source.partition('/')
        assert bucket == self.h.BUCKET, 'cross-bucket copy is unmodeled'
        src = dict(Bucket=bucket, Key=key)
        if query:
            assert query.startswith('versionId='), 'unmodeled CopySource query'
            src['VersionId'] = query[len('versionId='):]
        found = self._find('copy-object', src, 'NoSuchKey')
        metadata = p['Metadata'] if p['MetadataDirective'] == 'REPLACE' else found['Metadata']
        checksum = base64.b64encode(hashlib.sha256(found['Data']).digest()).decode()
        v = self._put(p['Key'], found['Data'], {k.lower(): x for k, x in metadata.items()}, checksum)
        return dict(CopySourceVersionId=found['VersionId'], VersionId=v['VersionId'], ServerSideEncryption='AES256',
                    CopyObjectResult=dict(ETag=v['ETag'], LastModified=v['LastModified'], ChecksumSHA256=checksum))

    def _s3api_delete_object(self, p, f):
        self._check(p, ['Bucket', 'Key'], ['VersionId'])
        self._bucket('delete-object', p)
        versions = self.objects.get(p['Key'], [])
        if 'VersionId' in p:
            gone = [v for v in versions if v['VersionId'] == p['VersionId']]
            versions[:] = [v for v in versions if v['VersionId'] != p['VersionId']]
            if not versions:
                self.objects.pop(p['Key'], None)
            return dict(VersionId=p['VersionId'], **({'DeleteMarker': True} if gone and gone[0]['Marker'] else {}))
        marker = dict(VersionId=f'sim-dm{sum(len(v) for v in self.objects.values()) + 1:06d}', Data=b'', Marker=True,
                      Metadata={}, Checksum=None, LastModified=self._now(), ETag='')
        self.objects.setdefault(p['Key'], []).append(marker)
        return dict(DeleteMarker=True, VersionId=marker['VersionId'])

    def _s3api_list_objects_v2(self, p, f):
        self._check(p, ['Bucket'], ['Prefix'])
        self._bucket('list-objects-v2', p)
        rows = [dict(Key=k, LastModified=v[-1]['LastModified'], ETag=v[-1]['ETag'], Size=len(v[-1]['Data']),
                     StorageClass='STANDARD') for k, v in sorted(self.objects.items())
                if k.startswith(p.get('Prefix', '')) and not v[-1]['Marker']]
        out = dict(IsTruncated=False, KeyCount=len(rows), MaxKeys=1000, Name=self.h.BUCKET, Prefix=p.get('Prefix', ''))
        if rows:
            out['Contents'] = rows
        return out

    def _s3api_list_object_versions(self, p, f):
        self._check(p, ['Bucket'], ['Prefix'])
        self._bucket('list-object-versions', p)
        versions, markers = [], []
        for key, items in sorted(self.objects.items()):
            if not key.startswith(p.get('Prefix', '')):
                continue
            for i, v in reversed(list(enumerate(items))):
                row = dict(Key=key, VersionId=v['VersionId'], IsLatest=i == len(items) - 1, LastModified=v['LastModified'])
                if v['Marker']:
                    markers.append(row)
                else:
                    versions.append(dict(row, ETag=v['ETag'], Size=len(v['Data']), StorageClass='STANDARD'))
        out = dict(IsTruncated=False, MaxKeys=1000, Name=self.h.BUCKET, Prefix=p.get('Prefix', ''))
        if versions:
            out['Versions'] = versions
        if markers:
            out['DeleteMarkers'] = markers
        return out

    # ---- ec2 / asg / elbv2 ---------------------------------------------
    def _ec2_describe_regions(self, p, f):
        self._check(p, ['RegionNames'])
        if p['RegionNames'] != [self.h.REGION]:
            raise self._error('ec2', 'describe-regions', 'InvalidParameterValue', 'unknown region')
        return {'Regions': [dict(RegionName=self.h.REGION, Endpoint=f'ec2.{self.h.REGION}.amazonaws.com',
                                 OptInStatus='opt-in-not-required')]}

    def _ec2_describe_images(self, p, f):
        self._check(p, ['ImageIds'])
        if p['ImageIds'] != [self.h.AMI]:
            raise self._error('ec2', 'describe-images', 'InvalidAMIID.NotFound', str(p['ImageIds']))
        return {'Images': [dict(ImageId=self.h.AMI, Architecture='arm64', State='available', RootDeviceType='ebs',
                                RootDeviceName='/dev/xvda', Name='debian-13-arm64-20261103-2651',
                                OwnerId='136693071363', Public=True, VirtualizationType='hvm')]}

    def _ec2_describe_subnets(self, p, f):
        self._check(p, ['SubnetIds'])
        if p['SubnetIds'] != [self.h.SUBNET]:
            raise self._error('ec2', 'describe-subnets', 'InvalidSubnetID.NotFound', str(p['SubnetIds']))
        return {'Subnets': [dict(SubnetId=self.h.SUBNET, State='available', MapPublicIpOnLaunch=True, VpcId=SIM_VPC,
                                 AvailabilityZone=self.h.REGION + 'a', OwnerId=self.h.ACCOUNT,
                                 AvailableIpAddressCount=200, CidrBlock='10.0.0.0/24')]}

    def _ec2_describe_security_groups(self, p, f):
        self._check(p, ['GroupIds'])
        if p['GroupIds'] != [self.h.SG]:
            raise self._error('ec2', 'describe-security-groups', 'InvalidGroup.NotFound', str(p['GroupIds']))
        return {'SecurityGroups': [dict(GroupId=self.h.SG, GroupName='simulated-no-ingress', VpcId=SIM_VPC,
                                        OwnerId=self.h.ACCOUNT, Description='simulated', IpPermissions=[],
                                        IpPermissionsEgress=[])]}

    def _ec2_run_instances(self, p, f):
        self._check(p, RUN_FIELDS, ['Monitoring'])
        op = 'run-instances'
        token = p['ClientToken']
        if token in self.launches:
            if self.launches[token] != p:
                raise self._error('ec2', op, 'IdempotentParameterMismatch', token)
            return self._reservation(self.instances[_hex('instance', token)])
        assert not self.launches, 'FakeAWS models exactly one launch'
        assert p['MinCount'] == p['MaxCount'] == 1, 'launch count'
        if p['ImageId'] != self.h.AMI:
            raise self._error('ec2', op, 'InvalidAMIID.NotFound', p['ImageId'])
        assert len(p['NetworkInterfaces']) == 1, 'network interface count'
        net = p['NetworkInterfaces'][0]
        assert set(net) <= {'DeviceIndex', 'SubnetId', 'Groups', 'AssociatePublicIpAddress', 'DeleteOnTermination'}
        if net['SubnetId'] != self.h.SUBNET:
            raise self._error('ec2', op, 'InvalidSubnetID.NotFound', net['SubnetId'])
        if net['Groups'] != [self.h.SG]:
            raise self._error('ec2', op, 'InvalidGroup.NotFound', str(net['Groups']))
        profile = self.profiles.get(p['IamInstanceProfile']['Name'])
        if set(p['IamInstanceProfile']) != {'Name'} or profile is None:
            raise self._error('ec2', op, 'InvalidParameterValue', 'Invalid IAM Instance Profile name')
        iid = 'i-0' + _hex('instance', token, n=16)
        assert iid not in self.h.FIXED
        mappings = copy.deepcopy(p['BlockDeviceMappings'])
        if not any(m['DeviceName'] == '/dev/xvda' for m in mappings):
            mappings.insert(0, dict(DeviceName='/dev/xvda', Ebs={'DeleteOnTermination': True}))
        blocks = []
        for mapping in mappings:
            assert set(mapping) == {'DeviceName', 'Ebs'} and set(mapping['Ebs']) <= EBS_FIELDS, 'unmodeled block mapping'
            ebs = mapping['Ebs']
            vid = 'vol-0' + _hex('volume', iid, mapping['DeviceName'], n=16)
            volume = dict(VolumeId=vid, Size=ebs.get('VolumeSize', 8), VolumeType=ebs.get('VolumeType', 'gp3'),
                          Encrypted=ebs.get('Encrypted', False), State='in-use', AvailabilityZone=self.h.REGION + 'a',
                          CreateTime=self._now(), Attachments=[dict(InstanceId=iid, Device=mapping['DeviceName'])],
                          Tags=self._tags(p, 'volume'))
            for src, dst in (('Iops', 'Iops'), ('Throughput', 'Throughput'), ('KmsKeyId', 'KmsKeyId'),
                             ('SnapshotId', 'SnapshotId')):
                if src in ebs:
                    volume[dst] = ebs[src]
            self.volumes[vid] = dict(view=volume, delete_on_termination=ebs.get('DeleteOnTermination', True))
            blocks.append(dict(DeviceName=mapping['DeviceName'], Ebs=dict(
                VolumeId=vid, Status='attached', AttachTime=volume['CreateTime'],
                DeleteOnTermination=ebs.get('DeleteOnTermination', True))))
        meta = {'HttpEndpoint': 'enabled', 'HttpTokens': 'optional', 'HttpPutResponseHopLimit': 1,
                'HttpProtocolIpv6': 'disabled', 'InstanceMetadataTags': 'disabled'}
        meta.update(p['MetadataOptions'])
        meta['State'] = 'applied'
        n = len(self.instances) + 1
        self.instances[iid] = dict(
            InstanceId=iid, ImageId=p['ImageId'], InstanceType=p['InstanceType'], Architecture='arm64',
            State={'Code': 0, 'Name': 'pending'}, LaunchTime=self._now(), SubnetId=self.h.SUBNET, VpcId=SIM_VPC,
            SecurityGroups=[dict(GroupId=self.h.SG, GroupName='simulated-no-ingress')],
            PrivateIpAddress=f'10.0.0.{n + 10}', PublicIpAddress=f'203.0.113.{n + 10}' if net.get('AssociatePublicIpAddress') else None,
            MetadataOptions=meta, BlockDeviceMappings=blocks, Tags=self._tags(p, 'instance'),
            IamInstanceProfile=dict(Arn=profile['Arn'], Id=profile['Id']),
            Monitoring={'State': 'enabled' if p.get('Monitoring', {}).get('Enabled') else 'disabled'},
            Placement=dict(AvailabilityZone=self.h.REGION + 'a', Tenancy='default'),
            UserData=base64.b64encode(p['UserData'].encode() if isinstance(p['UserData'], str) else p['UserData']).decode(),
            ClientToken=token)
        if self.instances[iid]['PublicIpAddress'] is None:
            del self.instances[iid]['PublicIpAddress']
        self.launches[token] = copy.deepcopy(p)
        return self._reservation(self.instances[iid])

    @staticmethod
    def _tags(p, kind):
        for spec in p.get('TagSpecifications', []):
            if spec['ResourceType'] == kind:
                return copy.deepcopy(spec['Tags'])
        return []

    def _reservation(self, instance):
        view = {k: v for k, v in instance.items() if k not in ('UserData', 'ClientToken')}
        return dict(ReservationId='r-0' + _hex('reservation', instance['InstanceId'], n=16),
                    OwnerId=self.h.ACCOUNT, Groups=[], Instances=[view])

    def _advance(self, instance):
        name = instance['State']['Name']
        nxt = {'pending': 'running', 'shutting-down': 'terminated'}.get(name)
        if nxt is None:
            return
        instance['State'] = {'Code': STATES[nxt], 'Name': nxt}
        if nxt == 'terminated':
            instance.pop('PublicIpAddress', None)
            for mapping in instance['BlockDeviceMappings']:
                vid = mapping['Ebs']['VolumeId']
                if vid in self.volumes and self.volumes[vid]['delete_on_termination']:
                    del self.volumes[vid]

    def _ec2_describe_instances(self, p, f):
        self._check(p, [], ['InstanceIds', 'Filters'])
        chosen = list(self.instances.values())
        if 'InstanceIds' in p:
            unknown = [i for i in p['InstanceIds'] if i not in self.instances]
            if unknown:
                raise self._error('ec2', 'describe-instances', 'InvalidInstanceID.NotFound', str(unknown))
            chosen = [self.instances[i] for i in p['InstanceIds']]
        for instance in chosen:
            self._advance(instance)
        for flt in p.get('Filters', []):
            name, values = flt['Name'], flt['Values']
            if name.startswith('tag:'):
                chosen = [i for i in chosen if {t['Key']: t['Value'] for t in i['Tags']}.get(name[4:]) in values]
            elif name == 'instance-id':
                chosen = [i for i in chosen if i['InstanceId'] in values]
            elif name == 'instance-state-name':
                chosen = [i for i in chosen if i['State']['Name'] in values]
            else:
                raise AssertionError('unmodeled describe-instances filter: ' + name)
        return {'Reservations': [self._reservation(i) for i in chosen]}

    def _ec2_describe_instance_attribute(self, p, f):
        self._check(p, ['InstanceId', 'Attribute'])
        assert p['Attribute'] == 'userData', 'unmodeled instance attribute'
        if p['InstanceId'] not in self.instances:
            raise self._error('ec2', 'describe-instance-attribute', 'InvalidInstanceID.NotFound', p['InstanceId'])
        return dict(InstanceId=p['InstanceId'], UserData={'Value': self.instances[p['InstanceId']]['UserData']})

    def _ec2_describe_volumes(self, p, f):
        self._check(p, ['VolumeIds'])
        unknown = [v for v in p['VolumeIds'] if v not in self.volumes]
        if unknown:
            raise self._error('ec2', 'describe-volumes', 'InvalidVolume.NotFound', str(unknown))
        return {'Volumes': [self.volumes[v]['view'] for v in p['VolumeIds']]}

    def _ec2_terminate_instances(self, p, f):
        self._check(p, ['InstanceIds'])
        unknown = [i for i in p['InstanceIds'] if i not in self.instances]
        if unknown:
            raise self._error('ec2', 'terminate-instances', 'InvalidInstanceID.NotFound', str(unknown))
        rows = []
        for iid in p['InstanceIds']:
            instance = self.instances[iid]
            previous = dict(instance['State'])
            if previous['Name'] in ('pending', 'running'):
                instance['State'] = {'Code': STATES['shutting-down'], 'Name': 'shutting-down'}
            rows.append(dict(InstanceId=iid, PreviousState=previous, CurrentState=dict(instance['State'])))
        return {'TerminatingInstances': rows}

    def _ec2_get_console_output(self, p, f):
        self._check(p, ['InstanceId'], ['Latest'])
        instance = self.instances.get(p['InstanceId'])
        if instance is None:
            raise self._error('ec2', 'get-console-output', 'InvalidInstanceID.NotFound', p['InstanceId'])
        polls = self.console_polls[p['InstanceId']] = self.console_polls.get(p['InstanceId'], 0) + 1
        text = "Cloud-init v. 25.1.4 running 'modules:config' at Wed, 04 Nov 2026 12:00:01 +0000. Up 5.0 seconds.\n"
        if polls >= 2:
            run = {t['Key']: t['Value'] for t in instance['Tags']}['witness_run']
            key = f'root-runner/p3b1-f4-witness/{run}/evidence.tar.gz'
            if key not in self.objects:
                self._put(key, self._evidence_tarball())
            text += ('Cloud-init v. 25.1.4 finished at Wed, 04 Nov 2026 12:01:00 +0000. Datasource DataSourceEc2Local.'
                     '  Up 60.00 seconds\nWITNESS collector-done\n')
        if polls >= 2:
            status = dict(rc=0, out='status: done\n')
            text += 'WITNESS final-cloud-init ' + base64.b64encode(json.dumps(status).encode()).decode() + '\n'
        return dict(InstanceId=p['InstanceId'], Timestamp=self._now(), Output=text)

    @staticmethod
    def _evidence_tarball():
        data = b'{}'
        raw = io.BytesIO()
        with gzip.GzipFile(fileobj=raw, mode='wb', mtime=0) as gz:
            with tarfile.open(fileobj=gz, mode='w') as tar:
                info = tarfile.TarInfo('evidence.json')
                info.size, info.mtime, info.mode = len(data), 0, 0o600
                tar.addfile(info, io.BytesIO(data))
        return raw.getvalue()

    def _autoscaling_describe_auto_scaling_instances(self, p, f):
        self._check(p, ['InstanceIds'])
        return {'AutoScalingInstances': []}

    def _elbv2_describe_target_health(self, p, f):
        self._check(p, ['TargetGroupArn'])
        if p['TargetGroupArn'] not in self.h.TGS:
            raise self._error('elbv2', 'describe-target-health', 'TargetGroupNotFound', p['TargetGroupArn'])
        port = 80 if self.h.TGS.index(p['TargetGroupArn']) == 0 else 443
        return {'TargetHealthDescriptions': [dict(Target=dict(Id=i, Port=port), HealthCheckPort=str(port),
                                                  TargetHealth={'State': 'healthy'}) for i in sorted(self.h.FIXED)]}
