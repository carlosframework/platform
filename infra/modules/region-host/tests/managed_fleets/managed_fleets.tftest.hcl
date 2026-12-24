# Plan-time tests for the opt-in managed fleet grant on the console host role
# (managed fleets phase 2b-1, issue #457). mock_provider means no AWS
# account, no credentials and no live data source: every run is a plan, and
# the rendered policies are compared with the checked-in fixtures that
# internal/awsmanaged's TestManagedFleetRenderedPolicyIsolation also reads.
# These are evidence of intent, not an AWS verdict on live authorization.
mock_provider "aws" {
  mock_data "aws_region" { defaults = { region = "eu-west-1" } }
}

override_data {
  target = data.aws_vpcs.default
  values = { ids = ["vpc-0aaaaaaaaaaaaaaaa"] }
}

override_data {
  target = data.aws_caller_identity.current
  values = { account_id = "123456789012" }
}

override_data {
  target = data.aws_ami.debian_arm64
  values = { id = "ami-0aaaaaaaaaaaaaaaa" }
}

override_data {
  target = data.aws_vpc.host
  values = { cidr_block = "10.0.0.0/16" }
}

# The termination queue's ARN feeds an EventBridge target, which the provider
# validates as an ARN; the mock's random string is not one.
override_resource {
  target = aws_sqs_queue.terminations
  values = { arn = "arn:aws:sqs:eu-west-1:123456789012:carlos-test-host-terminations" }
}

override_resource {
  target = aws_sns_topic.alerts
  values = { arn = "arn:aws:sns:eu-west-1:123456789012:carlos-test-ie-alerts" }
}

override_resource {
  target = aws_iam_policy.store_user_boundary
  values = { arn = "arn:aws:iam::123456789012:policy/carlos-test-host-store-boundary" }
}

override_resource {
  target = aws_iam_policy.managed_fleet_user_boundary
  values = { arn = "arn:aws:iam::123456789012:policy/carlos-test-host-managed-fleet-boundary" }
}

override_resource {
  target = aws_iam_policy.host_managed_fleets
  values = { arn = "arn:aws:iam::123456789012:policy/carlos-test-host-managed-fleets" }
}

override_resource {
  target = aws_iam_policy.host_analytics_prune
  values = { arn = "arn:aws:iam::123456789012:policy/carlos-test-host-analytics-prune" }
}

override_resource {
  target = aws_iam_policy.host_store_conversion
  values = { arn = "arn:aws:iam::123456789012:policy/carlos-test-host-store-conversion" }
}

variables {
  name                  = "carlos-test-ie"
  sg_description        = "carlos test host"
  iam_name              = "carlos-test-host"
  instance_type         = "t4g.small"
  root_volume_size      = 20
  user_data             = "#!/bin/sh\n"
  deployment_bucket_arn = "arn:aws:s3:::carlos-test-platform"
  data_bucket_arn       = "arn:aws:s3:::carlos-test-ie"
  ssm_parameter_arn     = "arn:aws:ssm:eu-west-1:123456789012:parameter/carlos/*"

  # The fixture inputs. Present but switched off, so the first run proves the
  # switch alone keeps everything out.
  managed_fleets_deployment = "production"
  managed_fleets_regions = {
    "eu-west-1" = {
      image           = "ami-0123456789abcdef0"
      subnets         = ["subnet-0123456789abcdef1", "subnet-0123456789abcdef0"]
      security_groups = ["sg-0123456789abcdef0"]
      instance_types  = ["t4g.small", "t4g.medium"]
    }
    "us-east-1" = {
      image           = "ami-0fedcba9876543210"
      subnets         = ["subnet-0fedcba9876543210"]
      security_groups = ["sg-0fedcba9876543210"]
      instance_types  = ["m7g.large"]
    }
  }
  managed_fleet_bucket_prefix = "carlos-fleet-"
  # Required once managed fleets are on (no default); these runs make users
  # under the fleet user boundary only unless they say otherwise.
  managed_fleets_legacy_boundary = false
}

run "off_by_default" {
  command = plan
  assert {
    condition     = length(aws_iam_role_policy.host_managed_fleets) == 0
    error_message = "managed_fleets_enabled defaults to false and must create no grant"
  }
  assert {
    condition     = length(aws_iam_policy.host_managed_fleets) == 0 && length(aws_iam_role_policy_attachment.host_managed_fleets) == 0
    error_message = "managed_fleets_enabled defaults to false and must create or attach no managed grant"
  }
  assert {
    condition     = length(aws_iam_policy.store_user_boundary) == 0 && length(aws_iam_policy.managed_fleet_user_boundary) == 0
    error_message = "with object storage and managed fleets both off there is no boundary"
  }
  assert {
    condition = (
      output.managed_fleet_user_boundary_arn == null &&
      output.managed_fleet_user_path == null &&
      output.managed_fleet_bucket_prefix == null &&
      output.store_user_boundary_arn == null
    )
    error_message = "every managed fleet output is null while the feature is off"
  }
}

run "off_with_module_defaults" {
  command = plan
  variables {
    managed_fleets_deployment   = ""
    managed_fleets_regions      = {}
    managed_fleet_bucket_prefix = ""
  }
  assert {
    condition = (
      length(aws_iam_role_policy.host_managed_fleets) == 0 && length(aws_iam_policy.host_managed_fleets) == 0 &&
      length(aws_iam_role_policy_attachment.host_managed_fleets) == 0 &&
      length(aws_iam_policy.store_user_boundary) == 0 && length(aws_iam_policy.managed_fleet_user_boundary) == 0
    )
    error_message = "the module defaults create no managed fleet grant and no boundary"
  }
}

# Object storage on, managed fleets off: the store boundary and the store
# grant render byte for byte as they did before this change.
run "store_only_unchanged" {
  command = plan
  variables {
    store_bucket_prefix = "carlos-store-test-"
  }
  assert {
    condition     = length(aws_iam_role_policy.host_managed_fleets) == 0 && length(aws_iam_policy.managed_fleet_user_boundary) == 0
    error_message = "object storage alone must not create the managed fleet grant or its boundary"
  }
  assert {
    condition     = aws_iam_policy.store_user_boundary[0].policy == "{\"Statement\":[{\"Action\":[\"s3:ListBucket\",\"s3:GetBucketLocation\"],\"Effect\":\"Allow\",\"Resource\":\"arn:aws:s3:::carlos-store-test-*\"},{\"Action\":[\"s3:GetObject\",\"s3:PutObject\",\"s3:DeleteObject\"],\"Effect\":\"Allow\",\"Resource\":\"arn:aws:s3:::carlos-store-test-*/*\"}],\"Version\":\"2012-10-17\"}"
    error_message = "the object storage boundary changed"
  }
  assert {
    condition     = aws_iam_policy.store_user_boundary[0].name == "carlos-test-host-store-boundary" && aws_iam_policy.store_user_boundary[0].description == "Permissions ceiling for CARLOS object-store users. Intersected with each user's inline policy, which narrows it to that user's one bucket."
    error_message = "the boundary's name or description changed, which would replace a policy every store user is bound to"
  }
  assert {
    condition     = aws_iam_role_policy.host_store[0].policy == "{\"Statement\":[{\"Action\":[\"s3:CreateBucket\",\"s3:DeleteBucket\",\"s3:ListBucket\",\"s3:GetBucketLocation\"],\"Effect\":\"Allow\",\"Resource\":\"arn:aws:s3:::carlos-store-test-*\"},{\"Action\":[\"s3:DeleteObject\"],\"Effect\":\"Allow\",\"Resource\":\"arn:aws:s3:::carlos-store-test-*/*\"},{\"Action\":[\"s3:DeleteBucket\",\"s3:CreateBucket\"],\"Effect\":\"Deny\",\"Resource\":[\"arn:aws:s3:::carlos-test-platform\",\"arn:aws:s3:::carlos-test-platform/*\",\"arn:aws:s3:::carlos-test-ie\",\"arn:aws:s3:::carlos-test-ie/*\"]},{\"Action\":[\"iam:CreateUser\",\"iam:PutUserPolicy\"],\"Condition\":{\"StringEquals\":{\"iam:PermissionsBoundary\":\"arn:aws:iam::123456789012:policy/carlos-test-host-store-boundary\"}},\"Effect\":\"Allow\",\"Resource\":\"arn:aws:iam::123456789012:user/carlos-store/*\"},{\"Action\":[\"iam:GetUser\",\"iam:DeleteUser\",\"iam:DeleteUserPolicy\",\"iam:CreateAccessKey\",\"iam:DeleteAccessKey\",\"iam:ListAccessKeys\"],\"Effect\":\"Allow\",\"Resource\":\"arn:aws:iam::123456789012:user/carlos-store/*\"}],\"Version\":\"2012-10-17\"}"
    error_message = "the object storage grant changed"
  }
  assert {
    condition     = output.store_user_boundary_arn == "arn:aws:iam::123456789012:policy/carlos-test-host-store-boundary" && output.managed_fleet_user_boundary_arn == null
    error_message = "object storage alone publishes the store boundary and no managed fleet boundary"
  }
}

# Managed fleets on, object storage off: the boundary is created for fleet
# users and holds only fleet statements, and the console grant is exactly the
# fixture.
run "managed_only" {
  command = plan
  variables {
    managed_fleets_enabled = true
  }
  assert {
    condition     = aws_iam_role_policy.host_managed_fleets[*].name == ["carlos-test-host-managed-fleets"]
    error_message = "one grant, named <iam_name>-managed-fleets"
  }
  assert {
    condition     = [for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy)] == [jsondecode(file("../../../internal/awsmanaged/testdata/managed-console-policy.json"))]
    error_message = "the console grant differs from internal/awsmanaged/testdata/managed-console-policy.json"
  }
  # Before the inline copy is retired, the managed copy is attached beside it
  # with the same text, so the first apply after upgrading only adds.
  assert {
    condition     = length(aws_iam_policy.host_managed_fleets) == 1 && aws_iam_policy.host_managed_fleets[*].policy == aws_iam_role_policy.host_managed_fleets[*].policy
    error_message = "the managed copy must hold exactly the inline copy's statements"
  }
  assert {
    condition     = aws_iam_policy.host_managed_fleets[*].name == ["carlos-test-host-managed-fleets"]
    error_message = "the managed copy is named <iam_name>-managed-fleets"
  }
  assert {
    condition = (
      aws_iam_role_policy_attachment.host_managed_fleets[*].role == ["carlos-test-host"] &&
      aws_iam_role_policy_attachment.host_managed_fleets[*].policy_arn == ["arn:aws:iam::123456789012:policy/carlos-test-host-managed-fleets"]
    )
    error_message = "the managed copy is attached to this host's role"
  }
  # Fleet users get their own boundary, under its own name, so a deployment
  # that already has a <iam_name>-store-boundary made outside this module
  # does not collide with it. With object storage off there is no store
  # boundary at all.
  assert {
    condition     = aws_iam_policy.managed_fleet_user_boundary[*].name == ["carlos-test-host-managed-fleet-boundary"]
    error_message = "one fleet user boundary, named <iam_name>-managed-fleet-boundary"
  }
  assert {
    condition     = [for p in aws_iam_policy.managed_fleet_user_boundary : jsondecode(p.policy)] == [jsondecode(file("../../../internal/awsmanaged/testdata/managed-boundary-policy.json"))]
    error_message = "the fleet user boundary differs from internal/awsmanaged/testdata/managed-boundary-policy.json"
  }
  assert {
    condition     = length(aws_iam_policy.store_user_boundary) == 0
    error_message = "with object storage off and no legacy boundary, managed fleets create no store boundary"
  }
  assert {
    condition     = aws_iam_policy.managed_fleet_user_boundary[0].description == "Permissions ceiling for CARLOS managed fleet users. Intersected with each user's inline policy, which narrows it to that user's one fleet bucket."
    error_message = "the fleet user boundary says whom it bounds"
  }
  assert {
    condition = alltrue([
      for st in jsondecode(aws_iam_policy.managed_fleet_user_boundary[0].policy).Statement :
      startswith(st.Sid, "Fleet") && alltrue([for r in flatten([st.Resource]) : startswith(r, "arn:aws:s3:::carlos-fleet-")])
    ])
    error_message = "the fleet user boundary holds fleet statements only"
  }
  # The grant names the boundary by an ARN built from its name, not from the
  # resource, so the grant's text and length are known at plan even on the
  # apply that creates the boundary.
  assert {
    condition = (
      local.managed_fleet_boundary_arn == "arn:aws:iam::123456789012:policy/carlos-test-host-managed-fleet-boundary" &&
      local.managed_fleet_boundary_arn == "arn:aws:iam::123456789012:policy/${aws_iam_policy.managed_fleet_user_boundary[0].name}"
    )
    error_message = "the boundary ARN the grant names must be built from the boundary's own name"
  }
  assert {
    condition = alltrue([
      for doc in concat(aws_iam_policy.host_managed_fleets[*].policy, aws_iam_policy.managed_fleet_user_boundary[*].policy) :
      alltrue([for st in jsondecode(doc).Statement : alltrue([
        for r in flatten([st.Resource]) : !contains(["arn:aws:s3:::*", "arn:aws:s3:::*/*"], r)
      ])])
    ])
    error_message = "no statement may name every bucket"
  }
  assert {
    condition = alltrue([
      for st in flatten([for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy).Statement]) :
      st.Sid == "ReadManagedRegions" if contains(flatten([st.Resource]), "*")
    ])
    error_message = "only the region-bound Describe statement may name Resource *"
  }
  assert {
    condition = (
      output.managed_fleet_user_boundary_arn == "arn:aws:iam::123456789012:policy/carlos-test-host-managed-fleet-boundary" &&
      output.managed_fleet_user_boundary_arn == local.managed_fleet_boundary_arn &&
      output.managed_fleet_user_path == "/carlos-managed-fleet/" &&
      output.managed_fleet_bucket_prefix == "carlos-fleet-" &&
      output.store_user_boundary_arn == null
    )
    error_message = "managed fleet outputs name the fleet user boundary, the user path and the prefix; the store output stays null"
  }
}

# The fleet user boundary holds each user to the bucket its name gives: the
# legacy boundary's statements, with the bucket named by the prefix and
# ${aws:username} instead of the prefix and a wildcard.
run "boundary_names_one_bucket" {
  command = plan
  variables {
    managed_fleets_enabled = true
  }
  assert {
    condition     = length(aws_iam_policy.managed_fleet_user_boundary) == 1 && length(aws_iam_policy.store_user_boundary) == 0
    error_message = "fleet users have exactly one boundary"
  }
  assert {
    condition = jsonencode([
      for st in jsondecode(aws_iam_policy.managed_fleet_user_boundary[0].policy).Statement : { for k, v in st : k => v if k != "Resource" }
      ]) == jsonencode([
      for st in jsondecode(file("../../../internal/awsmanaged/testdata/managed-legacy-boundary-policy.json")).Statement : { for k, v in st : k => v if k != "Resource" }
    ])
    error_message = "the fleet user boundary must keep the legacy boundary's statement IDs, actions and conditions"
  }
  assert {
    condition = alltrue(flatten([
      for st in jsondecode(aws_iam_policy.managed_fleet_user_boundary[0].policy).Statement : [
        for r in st.Resource :
        startswith(r, "arn:aws:s3:::carlos-fleet-$${aws:username}") && !strcontains(r, "carlos-fleet-*")
      ]
    ]))
    error_message = "every boundary resource must name the user's own bucket, never the whole prefix"
  }
}

run "enabled_shape" {
  command = plan
  variables {
    managed_fleets_enabled = true
  }
  # Instances and volumes made by RunInstances carry the exact deployment and
  # nonempty fleet, label and operation tags, and no other tag key.
  assert {
    condition = alltrue([
      for st in flatten([for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy).Statement]) :
      st.Condition.StringEquals["aws:RequestTag/carlos:deployment"] == "production" &&
      st.Condition.StringLike == {
        "aws:RequestTag/carlos:fleet"     = "?*"
        "aws:RequestTag/carlos:label"     = "?*"
        "aws:RequestTag/carlos:operation" = "?*"
      } &&
      st.Condition["ForAllValues:StringEquals"]["aws:TagKeys"] == ["carlos:deployment", "carlos:fleet", "carlos:label", "carlos:operation"]
      if contains(st.Action, "ec2:RunInstances") && anytrue([for r in st.Resource : can(regex(":(instance|volume)/", r))])
    ])
    error_message = "RunInstances must require the four identity tags on instances and volumes"
  }
  # Tags only at launch: CreateTags is conditioned on RunInstances and only
  # on the two resource types the launch tags.
  assert {
    condition = alltrue([
      for st in flatten([for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy).Statement]) :
      st.Condition.StringEquals["ec2:CreateAction"] == "RunInstances" &&
      alltrue([for r in st.Resource : can(regex("^arn:aws:ec2:[a-z0-9-]+:123456789012:(instance|volume)/\\*$", r))])
      if contains(st.Action, "ec2:CreateTags")
    ])
    error_message = "CreateTags is allowed only inside RunInstances, on instances and volumes"
  }
  # Terminate and console output need the exact deployment and all four
  # identity tags present.
  assert {
    condition = alltrue([
      for st in flatten([for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy).Statement]) :
      st.Condition.StringEquals == { "aws:ResourceTag/carlos:deployment" = "production" } &&
      st.Condition.Null == {
        "aws:ResourceTag/carlos:deployment" = "false"
        "aws:ResourceTag/carlos:fleet"      = "false"
        "aws:ResourceTag/carlos:label"      = "false"
        "aws:ResourceTag/carlos:operation"  = "false"
      }
      if contains(st.Action, "ec2:TerminateInstances") || contains(st.Action, "ec2:GetConsoleOutput")
    ])
    error_message = "TerminateInstances and GetConsoleOutput need the exact deployment and all four identity tags"
  }
  # A region host carries carlos:deployment and carlos:region only
  # (group.tf group_tags). It must lack a tag both actions require.
  assert {
    condition = alltrue([
      for st in flatten([for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy).Statement]) :
      !alltrue([for k, v in st.Condition.Null : contains(["carlos:deployment", "carlos:region"], trimprefix(k, "aws:ResourceTag/"))])
      if contains(st.Action, "ec2:TerminateInstances")
    ])
    error_message = "a deployment+region region host would satisfy the terminate grant"
  }
  # Launch constraints sit on the instance resource, the only one of the
  # RunInstances resource types that supports them.
  assert {
    condition = alltrue([
      for st in flatten([for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy).Statement]) :
      st.Condition.StringEquals["ec2:MetadataHttpTokens"] == "required" &&
      st.Condition.NumericEquals["ec2:MetadataHttpPutResponseHopLimit"] == "1" &&
      st.Condition.Null["ec2:InstanceProfile"] == "true" &&
      length(st.Condition.StringEquals["ec2:InstanceType"]) > 0
      if contains(st.Action, "ec2:RunInstances") && anytrue([for r in st.Resource : can(regex(":instance/", r))])
    ])
    error_message = "instance launches need IMDSv2, hop limit 1, no instance profile and an approved type"
  }
  assert {
    condition = alltrue([
      for st in flatten([for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy).Statement]) :
      !anytrue([for k in keys(try(st.Condition, {})) : true])
      if contains(st.Action, "ec2:RunInstances") && anytrue([for r in st.Resource : can(regex(":(image|subnet|security-group)/", r))])
    ])
    error_message = "image, subnet and security group statements carry no condition (none of the instance or tag keys applies to them)"
  }
  assert {
    condition = alltrue(flatten([
      for st in flatten([for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy).Statement]) : [
        for a in st.Action :
        !can(regex("^(iam:(CreateRole|PassRole|AttachUserPolicy|AttachRolePolicy|PutRolePolicy|PutUserPermissionsBoundary|DeleteUserPermissionsBoundary|UpdateUser|TagUser|DeleteUserPolicy|CreatePolicyVersion|SetDefaultPolicyVersion|AddUserToGroup|CreateLoginProfile|UpdateLoginProfile|CreateInstanceProfile|AddRoleToInstanceProfile)|ssm:.*|ssmmessages:.*|ec2messages:.*|ec2:(DeleteTags|AssociateIamInstanceProfile|ReplaceIamInstanceProfileAssociation|ModifyInstanceAttribute|CreateSecurityGroup|AuthorizeSecurityGroupIngress|CreateSubnet|CreateVpc|CreateKeyPair|ImportKeyPair)|s3:(DeleteBucket|PutBucketPolicy|PutBucketTagging|DeleteObjectVersion|ListBucketMultipartUploads))$", a)) && !strcontains(a, "*")
      ]
    ]))
    error_message = "the grant holds no role, pass-role, profile, SSM, boundary edit, user rename, tagging or wildcard action"
  }
  assert {
    condition = anytrue([
      for st in flatten([for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy).Statement]) :
      st.Effect == "Allow" && contains(st.Action, "s3:CreateBucket") && contains(st.Action, "s3:TagResource") && st.Resource == ["arn:aws:s3:::carlos-fleet-*"]
    ])
    error_message = "creating a tagged bucket needs s3:TagResource beside s3:CreateBucket, on the managed prefix"
  }
  # Explicit Deny on every bucket write action for the deployment and data
  # buckets, whatever prefix an operator picks. No read and no object
  # delete: the inventory reads and lease release depend on those.
  assert {
    condition = anytrue([
      for st in flatten([for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy).Statement]) :
      st.Effect == "Deny" &&
      toset(st.Action) == toset(["s3:CreateBucket", "s3:TagResource", "s3:PutBucketVersioning", "s3:PutEncryptionConfiguration", "s3:PutBucketPublicAccessBlock", "s3:PutLifecycleConfiguration"]) &&
      toset(st.Resource) == toset(["arn:aws:s3:::carlos-test-platform", "arn:aws:s3:::carlos-test-ie"])
    ])
    error_message = "the deployment and data buckets must be denied every fleet bucket write"
  }
  assert {
    condition = alltrue([
      for st in flatten([for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy).Statement]) :
      !anytrue([for a in st.Action : startswith(a, "s3:Get") || startswith(a, "s3:List") || startswith(a, "s3:DeleteObject")])
      if st.Effect == "Deny"
    ])
    error_message = "the Deny must spare reads and object deletes"
  }
}

run "existing_user_boundary" {
  command = plan
  variables {
    managed_fleets_enabled = true
  }
  assert {
    condition = alltrue([
      for st in flatten([for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy).Statement]) :
      st.Condition == { StringEquals = { "iam:PermissionsBoundary" = "arn:aws:iam::123456789012:policy/carlos-test-host-managed-fleet-boundary" } } &&
      st.Resource == ["arn:aws:iam::123456789012:user/carlos-managed-fleet/*"]
      if contains(st.Action, "iam:CreateUser") || contains(st.Action, "iam:PutUserPolicy")
    ])
    error_message = "CreateUser and PutUserPolicy require the exact fleet user boundary, on the managed path in this account"
  }
  assert {
    condition = length([
      for st in flatten([for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy).Statement]) : st
      if contains(st.Action, "iam:CreateUser") || contains(st.Action, "iam:PutUserPolicy")
    ]) == 1
    error_message = "one statement carries CreateUser and PutUserPolicy"
  }
  assert {
    condition = alltrue([
      for st in flatten([for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy).Statement]) :
      st.Resource == ["arn:aws:iam::123456789012:user/carlos-managed-fleet/*"]
      if anytrue([for a in st.Action : startswith(a, "iam:")])
    ])
    error_message = "every IAM action is held to the managed fleet user path"
  }
}

# Both features on, with every other console grant this role can carry: app
# statements first, exactly as before, then the fleet statements. The full
# host-role union is checked here. One managed region keeps the role inside
# IAM's inline total (role_inline_limit below shows the refusal).
run "policy_union" {
  command = plan
  variables {
    managed_fleets_enabled = true
    managed_fleets_regions = {
      "eu-west-1" = {
        image           = "ami-0123456789abcdef0"
        subnets         = ["subnet-0123456789abcdef0", "subnet-0123456789abcdef1"]
        security_groups = ["sg-0123456789abcdef0"]
        instance_types  = ["t4g.small", "t4g.medium"]
      }
    }
    store_bucket_prefix   = "carlos-store-test-"
    store_scanning        = true
    enable_cost_explorer  = true
    console_mail_from     = "noreply@example.com"
    console_mail_region   = "eu-west-1"
    route53_zone_ids      = ["Z0123456789ABCDEFGHIJ"]
    steering_zone_ids     = ["Z0123456789ABCDEFGHIJ"]
    steering_record_names = ["*.example.com"]
    alerts_email          = "ops@example.com"
  }
  assert {
    condition     = aws_iam_policy.store_user_boundary[0].policy == "{\"Statement\":[{\"Action\":[\"s3:ListBucket\",\"s3:GetBucketLocation\"],\"Effect\":\"Allow\",\"Resource\":\"arn:aws:s3:::carlos-store-test-*\"},{\"Action\":[\"s3:GetObject\",\"s3:PutObject\",\"s3:DeleteObject\"],\"Effect\":\"Allow\",\"Resource\":\"arn:aws:s3:::carlos-store-test-*/*\"}],\"Version\":\"2012-10-17\"}"
    error_message = "with both features on the store boundary is the unchanged app statements and nothing else"
  }
  assert {
    condition     = [for p in aws_iam_policy.managed_fleet_user_boundary : jsondecode(p.policy)] == [jsondecode(file("../../../internal/awsmanaged/testdata/managed-boundary-policy.json"))]
    error_message = "with both features on the fleet user boundary is exactly the fleet fixture"
  }
  assert {
    condition     = aws_iam_policy.store_user_boundary[0].description == "Permissions ceiling for CARLOS object-store users. Intersected with each user's inline policy, which narrows it to that user's one bucket."
    error_message = "an object storage boundary keeps its description when managed fleets are switched on"
  }
  # No older grant on this role already allows a new fleet mutation, and the
  # ones they share with object storage stay on the disjoint store prefix and
  # path.
  assert {
    condition = alltrue(flatten([
      for doc in [
        aws_iam_role_policy.host_buckets.policy, aws_iam_role_policy.host_route53[0].policy,
        aws_iam_role_policy.host_steering[0].policy, aws_iam_role_policy.host_costexplorer[0].policy,
        aws_iam_role_policy.host_metrics.policy, aws_iam_role_policy.host_ssm_parameter_scope[0].policy,
        aws_iam_role_policy.host_release_key_deny[0].policy, aws_iam_role_policy.host_store[0].policy,
        aws_iam_role_policy.host_console_mail[0].policy, aws_iam_role_policy.host_store_scan[0].policy,
        aws_iam_role_policy.host_terminations.policy, aws_iam_role_policy.alert_publish[0].policy,
        ] : [
        for st in jsondecode(doc).Statement : [
          for a in flatten([st.Action]) :
          !contains(["*", "ec2:*", "s3:*", "iam:*"], a) && (st.Effect == "Deny" || (
            !contains([
              "ec2:RunInstances", "ec2:TerminateInstances", "ec2:CreateTags", "ec2:GetConsoleOutput", "ec2:DescribeImages",
              "s3:TagResource", "s3:GetBucketTagging", "s3:PutBucketVersioning", "s3:PutEncryptionConfiguration",
              "s3:PutBucketPublicAccessBlock", "s3:GetLifecycleConfiguration", "s3:PutLifecycleConfiguration",
              "iam:GetUserPolicy", "iam:ListUserPolicies", "iam:ListAttachedUserPolicies", "iam:ListGroupsForUser",
            ], a) &&
            (!contains(["s3:CreateBucket", "iam:CreateUser", "iam:PutUserPolicy", "iam:GetUser", "iam:DeleteUser", "iam:CreateAccessKey", "iam:DeleteAccessKey", "iam:ListAccessKeys"], a) ||
            alltrue([for r in flatten([st.Resource]) : contains(["arn:aws:s3:::carlos-store-test-*", "arn:aws:iam::123456789012:user/carlos-store/*"], r)]))
          ))
        ]
      ]
    ]))
    error_message = "an older grant on the host role reaches a new managed fleet mutation"
  }
  # Inventory reads that already exist stay broad. Named here so the union is
  # stated, not implied: the new grant does not narrow them.
  assert {
    condition = anytrue([
      for st in jsondecode(aws_iam_role_policy.host_buckets.policy).Statement :
      contains(flatten([st.Action]), "ec2:DescribeInstances") && st.Resource == "*" && !can(st.Condition)
    ])
    error_message = "the pre-existing inventory DescribeInstances on * is expected to remain; update the union story if it changed"
  }
  # IAM caps one role's inline policies at 10,240 characters in total.
  assert {
    condition = sum([
      for doc in [
        aws_iam_role_policy.host_buckets.policy, aws_iam_role_policy.host_route53[0].policy,
        aws_iam_role_policy.host_steering[0].policy, aws_iam_role_policy.host_costexplorer[0].policy,
        aws_iam_role_policy.host_metrics.policy, aws_iam_role_policy.host_ssm_parameter_scope[0].policy,
        aws_iam_role_policy.host_release_key_deny[0].policy, aws_iam_role_policy.host_store[0].policy,
        aws_iam_role_policy.host_console_mail[0].policy, aws_iam_role_policy.host_store_scan[0].policy,
        aws_iam_role_policy.host_terminations.policy, aws_iam_role_policy.alert_publish[0].policy,
      ] : length(doc)
      ]) + sum(concat([0], [
        for doc in aws_iam_role_policy.host_managed_fleets[*].policy : length(doc)
    ])) <= 10240
    error_message = "the host role's inline policies together exceed IAM's 10,240-character limit"
  }
}

# The managed fleet grant grows with each managed region. Past IAM's 6,144
# characters for a customer-managed policy, retiring the inline copy is
# refused at plan rather than an apply failing half-way. The size check is the
# only precondition on aws_iam_policy.host_managed_fleets, so this pins the
# refusal to it.
run "managed_fleet_policy_size_limit" {
  command = plan
  variables {
    managed_fleets_enabled        = true
    managed_fleets_inline_retired = true
    managed_fleets_regions = {
      for i, r in ["eu-west-1", "eu-central-1", "us-east-1"] : r => {
        image           = "ami-0123456789abcdef${i}"
        subnets         = ["subnet-0123456789abcde${i}0", "subnet-0123456789abcde${i}1"]
        security_groups = ["sg-0123456789abcde${i}0"]
        instance_types  = ["t4g.small", "t4g.medium"]
      }
    }
  }
  expect_failures = [aws_iam_policy.host_managed_fleets]
}

# Upgrading without conversion keeps every fleet configuration that planned
# before: a grant too long for a managed policy stays inline only, with no
# managed copy, while the inline copy is not retired.
run "three_regions_without_retirement_keep_the_inline_copy" {
  command = plan
  variables {
    managed_fleets_enabled = true
    managed_fleets_regions = {
      for i, r in ["eu-west-1", "eu-central-1", "us-east-1"] : r => {
        image           = "ami-0123456789abcdef${i}"
        subnets         = ["subnet-0123456789abcde${i}0", "subnet-0123456789abcde${i}1"]
        security_groups = ["sg-0123456789abcde${i}0"]
        instance_types  = ["t4g.small", "t4g.medium"]
      }
    }
  }
  assert {
    condition     = length(aws_iam_role_policy.host_managed_fleets) == 1
    error_message = "a grant too long for a managed policy keeps its inline copy"
  }
  assert {
    condition     = length(aws_iam_policy.host_managed_fleets) == 0 && length(aws_iam_role_policy_attachment.host_managed_fleets) == 0
    error_message = "a grant too long for a managed policy gets no managed copy until it fits"
  }
}

# On that inline-only path the role's inline total is checked as before this
# change.
run "inline_only_role_inline_limit" {
  command = plan
  variables {
    managed_fleets_enabled = true
    managed_fleets_regions = {
      for i, r in ["eu-west-1", "eu-central-1", "us-east-1"] : r => {
        image           = "ami-0123456789abcdef${i}"
        subnets         = ["subnet-0123456789abcde${i}0", "subnet-0123456789abcde${i}1"]
        security_groups = ["sg-0123456789abcde${i}0"]
        instance_types  = ["t4g.small", "t4g.medium"]
      }
    }
    store_bucket_prefix            = "carlos-store-"
    store_scanning                 = true
    enable_cost_explorer           = true
    enable_analytics_version_prune = true
    console_mail_from              = "noreply@example.com"
    console_mail_region            = "eu-west-1"
    route53_zone_ids               = ["Z0123456789ABCDEFGHIJ"]
    steering_zone_ids              = ["Z0123456789ABCDEFGHIJ"]
    steering_record_names          = ["*.example.com"]
    alerts_email                   = "ops@example.com"
  }
  expect_failures = [aws_iam_role_policy.host_managed_fleets]
}

# Two regions fit a managed policy, so they take the two-apply path.
run "two_regions_first_apply_adds_the_managed_copy" {
  command = plan
  variables {
    managed_fleets_enabled = true
    managed_fleets_regions = {
      for i, r in ["eu-west-1", "us-east-1"] : r => {
        image           = "ami-0123456789abcdef${i}"
        subnets         = ["subnet-0123456789abcde${i}0", "subnet-0123456789abcde${i}1"]
        security_groups = ["sg-0123456789abcde${i}0"]
        instance_types  = ["t4g.small", "t4g.medium"]
      }
    }
  }
  assert {
    condition = (
      length(aws_iam_role_policy.host_managed_fleets) == 1 &&
      length(aws_iam_role_policy_attachment.host_managed_fleets) == 1 &&
      aws_iam_policy.host_managed_fleets[*].policy == aws_iam_role_policy.host_managed_fleets[*].policy
    )
    error_message = "with two regions the first apply keeps the inline copy and attaches the same text as a managed policy"
  }
}

run "two_regions_second_apply_retires_the_inline_copy" {
  command = plan
  variables {
    managed_fleets_enabled        = true
    managed_fleets_inline_retired = true
    managed_fleets_regions = {
      for i, r in ["eu-west-1", "us-east-1"] : r => {
        image           = "ami-0123456789abcdef${i}"
        subnets         = ["subnet-0123456789abcde${i}0", "subnet-0123456789abcde${i}1"]
        security_groups = ["sg-0123456789abcde${i}0"]
        instance_types  = ["t4g.small", "t4g.medium"]
      }
    }
  }
  assert {
    condition     = length(aws_iam_role_policy.host_managed_fleets) == 0 && length(aws_iam_policy.host_managed_fleets) == 1 && length(aws_iam_role_policy_attachment.host_managed_fleets) == 1
    error_message = "with two regions the second apply leaves only the attached managed copy"
  }
}

# Extra policy text, here many sibling staging buckets in the bucket grant,
# takes the role's inline policies over IAM's 10,240-character total, and the
# plan refuses.
run "role_inline_limit" {
  command = plan
  variables {
    managed_fleets_enabled        = true
    managed_fleets_inline_retired = true
    managed_fleets_regions = {
      "eu-west-1" = {
        image           = "ami-0123456789abcdef0"
        subnets         = ["subnet-0123456789abcdef0", "subnet-0123456789abcdef1"]
        security_groups = ["sg-0123456789abcdef0"]
        instance_types  = ["t4g.small", "t4g.medium"]
      }
    }
    store_bucket_prefix            = "carlos-store-"
    store_scanning                 = true
    store_conversion               = true
    enable_cost_explorer           = true
    enable_analytics_version_prune = true
    console_mail_from              = "noreply@example.com"
    console_mail_region            = "eu-west-1"
    route53_zone_ids               = ["Z0123456789ABCDEFGHIJ"]
    steering_zone_ids              = ["Z0123456789ABCDEFGHIJ"]
    steering_record_names          = ["*.example.com"]
    alerts_email                   = "ops@example.com"
    ingress_target_group_arns      = ["arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/carlos-test/0123456789abcdef"]
    sibling_staging_arns           = [for i in range(18) : "arn:aws:s3:::carlos-test-sibling-${i}"]
  }
  expect_failures = [aws_iam_role_policy_attachment.host_managed_fleets]
}

# The first apply after upgrading: the inline copy is still there, and the
# module's total counts it.
run "complete_console_role_counts_the_inline_copy" {
  command = plan
  variables {
    managed_fleets_enabled = true
    managed_fleets_regions = {
      "eu-west-1" = {
        image           = "ami-0123456789abcdef0"
        subnets         = ["subnet-0123456789abcdef0", "subnet-0123456789abcdef1"]
        security_groups = ["sg-0123456789abcdef0"]
        instance_types  = ["t4g.small", "t4g.medium"]
      }
    }
    store_bucket_prefix            = "carlos-store-"
    store_scanning                 = true
    enable_cost_explorer           = true
    enable_analytics_version_prune = true
    console_mail_from              = "noreply@example.com"
    console_mail_region            = "eu-west-1"
    route53_zone_ids               = ["Z0123456789ABCDEFGHIJ"]
    steering_zone_ids              = ["Z0123456789ABCDEFGHIJ"]
    steering_record_names          = ["*.example.com"]
    alerts_email                   = "ops@example.com"
    ingress_target_group_arns      = ["arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/carlos-test/0123456789abcdef"]
  }
  assert {
    condition = sum([for doc in local.host_inline_policies : length(doc)]) == sum([
      for doc in [
        aws_iam_role_policy.host_buckets.policy, aws_iam_role_policy.host_route53[0].policy,
        aws_iam_role_policy.host_ingress_drain[0].policy, aws_iam_role_policy.host_steering[0].policy,
        aws_iam_role_policy.host_costexplorer[0].policy,
        aws_iam_role_policy.host_metrics.policy, aws_iam_role_policy.host_ssm_parameter_scope[0].policy,
        aws_iam_role_policy.host_release_key_deny[0].policy, aws_iam_role_policy.host_store[0].policy,
        aws_iam_role_policy.host_console_mail[0].policy, aws_iam_role_policy.host_store_scan[0].policy,
        aws_iam_role_policy.host_terminations.policy, aws_iam_role_policy.alert_publish[0].policy,
      ] : length(doc)
      ]) + sum(concat([0], [
        for doc in aws_iam_role_policy.host_managed_fleets[*].policy : length(doc)
    ]))
    error_message = "while the inline copy of the managed fleet grant exists, the module's total must count it"
  }
}

# Conversion with fleets on needs the inline copy retired first.
run "conversion_with_fleets_needs_the_inline_copy_retired" {
  command = plan
  variables {
    managed_fleets_enabled = true
    managed_fleets_regions = {
      "eu-west-1" = {
        image           = "ami-0123456789abcdef0"
        subnets         = ["subnet-0123456789abcdef0", "subnet-0123456789abcdef1"]
        security_groups = ["sg-0123456789abcdef0"]
        instance_types  = ["t4g.small", "t4g.medium"]
      }
    }
    store_bucket_prefix = "carlos-store-"
    store_conversion    = true
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

# The second apply: the inline copy goes and the attached managed copy stays.
run "retiring_the_inline_copy" {
  command = plan
  variables {
    managed_fleets_enabled        = true
    managed_fleets_inline_retired = true
  }
  assert {
    condition     = length(aws_iam_role_policy.host_managed_fleets) == 0
    error_message = "managed_fleets_inline_retired = true removes the inline copy"
  }
  assert {
    condition = (
      [for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy)] == [jsondecode(file("../../../internal/awsmanaged/testdata/managed-console-policy.json"))] &&
      aws_iam_role_policy_attachment.host_managed_fleets[*].policy_arn == ["arn:aws:iam::123456789012:policy/carlos-test-host-managed-fleets"]
    )
    error_message = "the attached managed copy still grants exactly the fixture"
  }
}

# The complete console: every grant this role can carry in fixed mode, media
# conversion included. It must fit IAM's quotas, and the module's own count
# must agree with this list of every inline policy on the role.
run "complete_console_role_fits_iam_quotas" {
  command = plan
  variables {
    managed_fleets_inline_retired = true
    managed_fleets_enabled        = true
    managed_fleets_regions = {
      "eu-west-1" = {
        image           = "ami-0123456789abcdef0"
        subnets         = ["subnet-0123456789abcdef0", "subnet-0123456789abcdef1"]
        security_groups = ["sg-0123456789abcdef0"]
        instance_types  = ["t4g.small", "t4g.medium"]
      }
    }
    store_bucket_prefix            = "carlos-store-"
    store_scanning                 = true
    store_conversion               = true
    enable_cost_explorer           = true
    enable_analytics_version_prune = true
    console_mail_from              = "noreply@example.com"
    console_mail_region            = "eu-west-1"
    route53_zone_ids               = ["Z0123456789ABCDEFGHIJ"]
    steering_zone_ids              = ["Z0123456789ABCDEFGHIJ"]
    steering_record_names          = ["*.example.com"]
    alerts_email                   = "ops@example.com"
    ingress_target_group_arns      = ["arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/carlos-test/0123456789abcdef"]
  }
  assert {
    condition = sum([
      for doc in [
        aws_iam_role_policy.host_buckets.policy, aws_iam_role_policy.host_route53[0].policy,
        aws_iam_role_policy.host_ingress_drain[0].policy, aws_iam_role_policy.host_steering[0].policy,
        aws_iam_role_policy.host_costexplorer[0].policy,
        aws_iam_role_policy.host_metrics.policy, aws_iam_role_policy.host_ssm_parameter_scope[0].policy,
        aws_iam_role_policy.host_release_key_deny[0].policy, aws_iam_role_policy.host_store[0].policy,
        aws_iam_role_policy.host_console_mail[0].policy, aws_iam_role_policy.host_store_scan[0].policy,
        aws_iam_role_policy.host_terminations.policy, aws_iam_role_policy.alert_publish[0].policy,
      ] : length(doc)
    ]) < 10240
    error_message = "the complete console role's inline policies must total under IAM's 10,240 characters"
  }
  assert {
    condition = sum([for doc in local.host_inline_policies : length(doc)]) == sum([
      for doc in [
        aws_iam_role_policy.host_buckets.policy, aws_iam_role_policy.host_route53[0].policy,
        aws_iam_role_policy.host_ingress_drain[0].policy, aws_iam_role_policy.host_steering[0].policy,
        aws_iam_role_policy.host_costexplorer[0].policy,
        aws_iam_role_policy.host_metrics.policy, aws_iam_role_policy.host_ssm_parameter_scope[0].policy,
        aws_iam_role_policy.host_release_key_deny[0].policy, aws_iam_role_policy.host_store[0].policy,
        aws_iam_role_policy.host_console_mail[0].policy, aws_iam_role_policy.host_store_scan[0].policy,
        aws_iam_role_policy.host_terminations.policy, aws_iam_role_policy.alert_publish[0].policy,
      ] : length(doc)
    ])
    error_message = "the module's inline total must count every inline policy on the role, and no managed policy"
  }
  assert {
    condition     = length(aws_iam_role_policy.host_managed_fleets) == 0 && length(aws_iam_role_policy_attachment.host_managed_fleets) == 1
    error_message = "with the inline copy retired only the attached managed copy grants managed fleets"
  }
  # IAM caps a customer-managed policy at 6,144 characters.
  assert {
    condition = alltrue([
      for doc in concat(aws_iam_policy.host_managed_fleets[*].policy, aws_iam_policy.host_store_conversion[*].policy, aws_iam_policy.host_analytics_prune[*].policy, aws_iam_policy.store_user_boundary[*].policy, aws_iam_policy.managed_fleet_user_boundary[*].policy) : length(doc) < 6144
    ]) && length(aws_iam_policy.host_managed_fleets) == 1 && length(aws_iam_policy.host_store_conversion) == 1 && length(aws_iam_policy.host_analytics_prune) == 1 && length(aws_iam_policy.store_user_boundary) == 1 && length(aws_iam_policy.managed_fleet_user_boundary) == 1
    error_message = "each customer-managed policy must fit IAM's 6,144-character limit"
  }
}

# The conversion switch adds the two multipart actions to the store's object
# statement and leaves the fleet user boundary alone.
run "store_conversion_leaves_the_fleet_boundary_alone" {
  command = plan
  variables {
    managed_fleets_inline_retired = true
    managed_fleets_enabled        = true
    managed_fleets_regions = {
      "eu-west-1" = {
        image           = "ami-0123456789abcdef0"
        subnets         = ["subnet-0123456789abcdef0", "subnet-0123456789abcdef1"]
        security_groups = ["sg-0123456789abcdef0"]
        instance_types  = ["t4g.small", "t4g.medium"]
      }
    }
    store_bucket_prefix = "carlos-test-store-"
    store_conversion    = true
  }
  assert {
    condition = jsondecode(aws_iam_policy.store_user_boundary[0].policy).Statement == [
      { Effect = "Allow", Action = ["s3:ListBucket", "s3:GetBucketLocation"], Resource = "arn:aws:s3:::carlos-test-store-*" },
      { Effect = "Allow", Action = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts"], Resource = "arn:aws:s3:::carlos-test-store-*/*" },
    ]
    error_message = "with both features on the store boundary is the store statements with multipart and nothing else"
  }
  assert {
    condition     = [for p in aws_iam_policy.managed_fleet_user_boundary : jsondecode(p.policy)] == [jsondecode(file("../../../internal/awsmanaged/testdata/managed-boundary-policy.json"))]
    error_message = "store_conversion must leave the fleet user boundary exactly the fleet fixture"
  }
}

# Both features on: two boundaries under two names, each holding only its own
# statements.
run "managed_and_store" {
  command = plan
  variables {
    managed_fleets_enabled = true
    store_bucket_prefix    = "carlos-store-test-"
  }
  assert {
    condition = (
      aws_iam_policy.store_user_boundary[*].name == ["carlos-test-host-store-boundary"] &&
      aws_iam_policy.managed_fleet_user_boundary[*].name == ["carlos-test-host-managed-fleet-boundary"]
    )
    error_message = "the store and fleet user boundaries are two policies with distinct names"
  }
  assert {
    condition = alltrue([
      for st in jsondecode(aws_iam_policy.store_user_boundary[0].policy).Statement :
      alltrue([for r in flatten([st.Resource]) : startswith(r, "arn:aws:s3:::carlos-store-test-")])
    ])
    error_message = "the store boundary holds store statements only"
  }
  assert {
    condition = (
      output.store_user_boundary_arn == "arn:aws:iam::123456789012:policy/carlos-test-host-store-boundary" &&
      output.managed_fleet_user_boundary_arn == "arn:aws:iam::123456789012:policy/carlos-test-host-managed-fleet-boundary"
    )
    error_message = "each output names its own boundary"
  }
  assert {
    condition = alltrue([
      for st in flatten([for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy).Statement]) :
      st.Condition == { StringEquals = { "iam:PermissionsBoundary" = "arn:aws:iam::123456789012:policy/carlos-test-host-managed-fleet-boundary" } }
      if contains(st.Action, "iam:CreateUser")
    ])
    error_message = "with object storage on, fleet users are still made only under the fleet user boundary"
  }
}

# ---- the legacy boundary: fleet users made under <iam_name>-store-boundary ----
#
# A deployment whose fleet users were made before the fleet user boundary had
# its own name keeps the old boundary's fleet statements, and the console may
# still make or repair a user under either boundary, until each user is moved.

run "legacy_transition" {
  command = plan
  variables {
    managed_fleets_enabled         = true
    managed_fleets_legacy_boundary = true
  }
  assert {
    condition     = aws_iam_policy.store_user_boundary[*].name == ["carlos-test-host-store-boundary"]
    error_message = "with the legacy boundary on, the old boundary stays under its old name"
  }
  assert {
    condition     = [for p in aws_iam_policy.store_user_boundary : jsondecode(p.policy)] == [jsondecode(file("../../../internal/awsmanaged/testdata/managed-legacy-boundary-policy.json"))]
    error_message = "with object storage off, the legacy boundary holds exactly the fleet statements over the whole prefix"
  }
  # Byte for byte: fleet users bound to it have the old names, which name no
  # bucket.
  assert {
    condition     = aws_iam_policy.store_user_boundary[0].policy == "{\"Statement\":[{\"Action\":[\"s3:GetBucketLocation\",\"s3:ListBucket\"],\"Effect\":\"Allow\",\"Resource\":[\"arn:aws:s3:::carlos-fleet-*\"],\"Sid\":\"FleetBucket\"},{\"Action\":[\"s3:ListBucketVersions\"],\"Condition\":{\"StringLike\":{\"s3:prefix\":[\"instances/*\",\"moves/*\",\"move-snapshots/*\",\"_carlos/probes/*\",\"system/fleet-secrets-key.json\"]}},\"Effect\":\"Allow\",\"Resource\":[\"arn:aws:s3:::carlos-fleet-*\"],\"Sid\":\"FleetVersions\"},{\"Action\":[\"s3:GetObject\",\"s3:PutObject\",\"s3:DeleteObject\",\"s3:GetObjectVersion\",\"s3:AbortMultipartUpload\",\"s3:ListMultipartUploadParts\"],\"Effect\":\"Allow\",\"Resource\":[\"arn:aws:s3:::carlos-fleet-*/instances/*\",\"arn:aws:s3:::carlos-fleet-*/moves/*\",\"arn:aws:s3:::carlos-fleet-*/move-snapshots/*\"],\"Sid\":\"FleetData\"},{\"Action\":[\"s3:GetObject\",\"s3:PutObject\",\"s3:DeleteObject\"],\"Effect\":\"Allow\",\"Resource\":[\"arn:aws:s3:::carlos-fleet-*/_carlos/probes/*\"],\"Sid\":\"FleetProbes\"},{\"Action\":[\"s3:GetObject\"],\"Effect\":\"Allow\",\"Resource\":[\"arn:aws:s3:::carlos-fleet-*/system/fleet-secrets-key.json\"],\"Sid\":\"FleetKeyRead\"},{\"Action\":[\"s3:PutObject\"],\"Condition\":{\"StringEquals\":{\"s3:if-none-match\":[\"*\"]}},\"Effect\":\"Allow\",\"Resource\":[\"arn:aws:s3:::carlos-fleet-*/system/fleet-secrets-key.json\"],\"Sid\":\"FleetKeyCreate\"}],\"Version\":\"2012-10-17\"}"
    error_message = "the legacy boundary changed under the fleet users still bound to it"
  }
  assert {
    condition     = aws_iam_policy.store_user_boundary[0].description == "Permissions ceiling for CARLOS managed fleet users, and for object-store users if object storage is switched on. Intersected with each user's inline policy, which narrows it to that user's one bucket."
    error_message = "the legacy boundary keeps the description it was created with"
  }
  assert {
    condition = (
      aws_iam_policy.managed_fleet_user_boundary[*].name == ["carlos-test-host-managed-fleet-boundary"] &&
      [for p in aws_iam_policy.managed_fleet_user_boundary : jsondecode(p.policy)] == [jsondecode(file("../../../internal/awsmanaged/testdata/managed-boundary-policy.json"))]
    )
    error_message = "the fleet user boundary exists beside the legacy one, held to each user's own bucket"
  }
  assert {
    condition = [
      for st in flatten([for p in aws_iam_policy.host_managed_fleets : jsondecode(p.policy).Statement]) : st.Condition
      if contains(st.Action, "iam:CreateUser") || contains(st.Action, "iam:PutUserPolicy")
      ] == [{ StringEquals = { "iam:PermissionsBoundary" = [
        "arn:aws:iam::123456789012:policy/carlos-test-host-managed-fleet-boundary",
        "arn:aws:iam::123456789012:policy/carlos-test-host-store-boundary",
    ] } }]
    error_message = "during the transition CreateUser and PutUserPolicy accept exactly the new and the legacy boundary"
  }
  assert {
    condition     = output.managed_fleet_user_boundary_arn == "arn:aws:iam::123456789012:policy/carlos-test-host-managed-fleet-boundary" && output.store_user_boundary_arn == null
    error_message = "the fleet output names the new boundary even during the transition"
  }
}

# With object storage on as well, the legacy boundary is the store statements
# followed by the fleet statements, as it was before the split.
run "legacy_transition_with_store" {
  command = plan
  variables {
    managed_fleets_enabled         = true
    managed_fleets_legacy_boundary = true
    store_bucket_prefix            = "carlos-store-test-"
  }
  assert {
    condition = jsondecode(aws_iam_policy.store_user_boundary[0].policy).Statement == concat(
      [
        { Effect = "Allow", Action = ["s3:ListBucket", "s3:GetBucketLocation"], Resource = "arn:aws:s3:::carlos-store-test-*" },
        { Effect = "Allow", Action = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"], Resource = "arn:aws:s3:::carlos-store-test-*/*" },
      ],
      jsondecode(file("../../../internal/awsmanaged/testdata/managed-legacy-boundary-policy.json")).Statement,
    )
    error_message = "with both features on, the legacy boundary is the unchanged store statements followed by the legacy fleet fixture"
  }
  assert {
    condition     = aws_iam_policy.store_user_boundary[0].policy == "{\"Statement\":[{\"Action\":[\"s3:ListBucket\",\"s3:GetBucketLocation\"],\"Effect\":\"Allow\",\"Resource\":\"arn:aws:s3:::carlos-store-test-*\"},{\"Action\":[\"s3:GetObject\",\"s3:PutObject\",\"s3:DeleteObject\"],\"Effect\":\"Allow\",\"Resource\":\"arn:aws:s3:::carlos-store-test-*/*\"},{\"Action\":[\"s3:GetBucketLocation\",\"s3:ListBucket\"],\"Effect\":\"Allow\",\"Resource\":[\"arn:aws:s3:::carlos-fleet-*\"],\"Sid\":\"FleetBucket\"},{\"Action\":[\"s3:ListBucketVersions\"],\"Condition\":{\"StringLike\":{\"s3:prefix\":[\"instances/*\",\"moves/*\",\"move-snapshots/*\",\"_carlos/probes/*\",\"system/fleet-secrets-key.json\"]}},\"Effect\":\"Allow\",\"Resource\":[\"arn:aws:s3:::carlos-fleet-*\"],\"Sid\":\"FleetVersions\"},{\"Action\":[\"s3:GetObject\",\"s3:PutObject\",\"s3:DeleteObject\",\"s3:GetObjectVersion\",\"s3:AbortMultipartUpload\",\"s3:ListMultipartUploadParts\"],\"Effect\":\"Allow\",\"Resource\":[\"arn:aws:s3:::carlos-fleet-*/instances/*\",\"arn:aws:s3:::carlos-fleet-*/moves/*\",\"arn:aws:s3:::carlos-fleet-*/move-snapshots/*\"],\"Sid\":\"FleetData\"},{\"Action\":[\"s3:GetObject\",\"s3:PutObject\",\"s3:DeleteObject\"],\"Effect\":\"Allow\",\"Resource\":[\"arn:aws:s3:::carlos-fleet-*/_carlos/probes/*\"],\"Sid\":\"FleetProbes\"},{\"Action\":[\"s3:GetObject\"],\"Effect\":\"Allow\",\"Resource\":[\"arn:aws:s3:::carlos-fleet-*/system/fleet-secrets-key.json\"],\"Sid\":\"FleetKeyRead\"},{\"Action\":[\"s3:PutObject\"],\"Condition\":{\"StringEquals\":{\"s3:if-none-match\":[\"*\"]}},\"Effect\":\"Allow\",\"Resource\":[\"arn:aws:s3:::carlos-fleet-*/system/fleet-secrets-key.json\"],\"Sid\":\"FleetKeyCreate\"}],\"Version\":\"2012-10-17\"}"
    error_message = "with both features on, the legacy boundary changed under the users bound to it"
  }
}

# No default: a root that turns managed fleets on without saying whether
# fleet users are still bound to the store boundary is refused at plan,
# rather than having that boundary's fleet statements stripped.
run "legacy_boundary_unset_with_fleets_refused" {
  command = plan
  variables {
    managed_fleets_enabled         = true
    managed_fleets_legacy_boundary = null
    store_bucket_prefix            = "carlos-store-test-"
  }
  expect_failures = [var.managed_fleets_legacy_boundary]
}

run "legacy_boundary_unset_with_fleets_off_plans" {
  command = plan
  variables {
    managed_fleets_legacy_boundary = null
    store_bucket_prefix            = "carlos-store-test-"
  }
  assert {
    condition = (
      length(aws_iam_policy.managed_fleet_user_boundary) == 0 &&
      aws_iam_policy.store_user_boundary[0].policy == "{\"Statement\":[{\"Action\":[\"s3:ListBucket\",\"s3:GetBucketLocation\"],\"Effect\":\"Allow\",\"Resource\":\"arn:aws:s3:::carlos-store-test-*\"},{\"Action\":[\"s3:GetObject\",\"s3:PutObject\",\"s3:DeleteObject\"],\"Effect\":\"Allow\",\"Resource\":\"arn:aws:s3:::carlos-store-test-*/*\"}],\"Version\":\"2012-10-17\"}"
    )
    error_message = "with managed fleets off the unset switch changes nothing"
  }
}

run "legacy_boundary_needs_managed_fleets" {
  command = plan
  variables {
    managed_fleets_legacy_boundary = true
    store_bucket_prefix            = "carlos-store-test-"
  }
  expect_failures = [var.managed_fleets_legacy_boundary]
}

# ---- the first target deployment ----
#
# A fresh enable with the shape of the first target deployment's inputs (one
# region, three subnets, two security groups, eight instance types, a short
# deployment name, the deployment and data buckets plus six sibling staging
# buckets with account-suffixed names, and an iam_name as long as the
# target's). Neutral names of equal or greater length stand in for the real
# ones. Its role carries inline policies this module cannot see, so the
# inline copy is retired from the first apply, and the attached grant must fit
# IAM's 6,144 characters for a customer-managed policy.
#
# Measured 2026-11-29: this grant renders at 4,642 characters (4,714 with the
# legacy boundary pair); the fleet user boundary at 1,210. The 5,500 bound
# below leaves room for a little growth and fails well before IAM's limit, so
# a grant that creeps toward 6,144 shows up here first.
run "first_target_grant_fits" {
  command = plan
  variables {
    iam_name                      = "carlos-shop-host-ie"
    deployment_bucket_arn         = "arn:aws:s3:::carlos-shop-platform-123456789012"
    data_bucket_arn               = "arn:aws:s3:::carlos-shop-ie-123456789012"
    sibling_staging_arns          = [for r in ["uk", "se", "us", "de", "in", "ca"] : "arn:aws:s3:::carlos-shop-${r}-123456789012"]
    managed_fleets_enabled        = true
    managed_fleets_inline_retired = true
    managed_fleets_deployment     = "shop"
    managed_fleet_bucket_prefix   = "carlos-mf-"
    managed_fleets_regions = {
      "eu-west-1" = {
        image           = "ami-0123456789abcdef0"
        subnets         = ["subnet-0123456789abcdef0", "subnet-0123456789abcdef1", "subnet-0123456789abcdef2"]
        security_groups = ["sg-0123456789abcdef0", "sg-0123456789abcdef1"]
        instance_types  = ["t4g.small", "t4g.medium", "t4g.large", "t4g.xlarge", "m8g.large", "m8g.xlarge", "r8g.large", "r8g.xlarge"]
      }
    }
  }
  assert {
    condition     = length(aws_iam_policy.host_managed_fleets) == 1 && length(aws_iam_policy.host_managed_fleets[0].policy) <= 6144
    error_message = "the first target's grant must fit one customer-managed policy (6,144 characters)"
  }
  assert {
    condition     = length(aws_iam_policy.host_managed_fleets[0].policy) <= 5500
    error_message = "the first target's grant grew past 5,500 characters (4,642 when measured); check the headroom against IAM's 6,144 before raising this"
  }
  assert {
    condition = (
      length(aws_iam_role_policy.host_managed_fleets) == 0 &&
      aws_iam_role_policy_attachment.host_managed_fleets[*].role == ["carlos-shop-host-ie"]
    )
    error_message = "the first target's grant is attached, with no inline copy"
  }
  assert {
    condition = (
      aws_iam_policy.managed_fleet_user_boundary[*].name == ["carlos-shop-host-ie-managed-fleet-boundary"] &&
      length(aws_iam_policy.store_user_boundary) == 0 &&
      length(aws_iam_policy.managed_fleet_user_boundary[0].policy) <= 6144
    )
    error_message = "the first target gets its own fleet user boundary and no store boundary, which it may already hold outside this module"
  }
}

# The conversion prefix rules hold with managed fleets on. The fleet prefix here
# leaves carlos- free, so only the conversion rule can refuse it.
run "conversion_refuses_a_broad_prefix_with_fleets_on" {
  command = plan
  variables {
    managed_fleets_inline_retired = true
    managed_fleets_enabled        = true
    managed_fleet_bucket_prefix   = "fleets-test-"
    managed_fleets_regions = {
      "eu-west-1" = {
        image           = "ami-0123456789abcdef0"
        subnets         = ["subnet-0123456789abcdef0", "subnet-0123456789abcdef1"]
        security_groups = ["sg-0123456789abcdef0"]
        instance_types  = ["t4g.small", "t4g.medium"]
      }
    }
    store_bucket_prefix = "carlos-"
    store_conversion    = true
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

# carlos- also matches this suite's deployment buckets, so the overlap rule can
# refuse it alone. This prefix matches none of them: only the format rule can.
run "conversion_refuses_a_prefix_not_ending_in_store_with_fleets_on" {
  command = plan
  variables {
    managed_fleets_inline_retired = true
    managed_fleets_enabled        = true
    managed_fleets_regions = {
      "eu-west-1" = {
        image           = "ami-0123456789abcdef0"
        subnets         = ["subnet-0123456789abcdef0", "subnet-0123456789abcdef1"]
        security_groups = ["sg-0123456789abcdef0"]
        instance_types  = ["t4g.small", "t4g.medium"]
      }
    }
    store_bucket_prefix = "carlos-media-"
    store_conversion    = true
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

run "conversion_refuses_a_deployment_bucket_under_the_prefix_with_fleets_on" {
  command = plan
  variables {
    managed_fleets_inline_retired = true
    managed_fleets_enabled        = true
    managed_fleets_regions = {
      "eu-west-1" = {
        image           = "ami-0123456789abcdef0"
        subnets         = ["subnet-0123456789abcdef0", "subnet-0123456789abcdef1"]
        security_groups = ["sg-0123456789abcdef0"]
        instance_types  = ["t4g.small", "t4g.medium"]
      }
    }
    store_bucket_prefix   = "carlos-store-"
    deployment_bucket_arn = "arn:aws:s3:::carlos-store-platform"
    store_conversion      = true
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

run "conversion_off_accepts_a_broad_prefix_with_fleets_on" {
  command = plan
  variables {
    managed_fleets_enabled      = true
    managed_fleet_bucket_prefix = "fleets-test-"
    managed_fleets_regions = {
      "eu-west-1" = {
        image           = "ami-0123456789abcdef0"
        subnets         = ["subnet-0123456789abcdef0", "subnet-0123456789abcdef1"]
        security_groups = ["sg-0123456789abcdef0"]
        instance_types  = ["t4g.small", "t4g.medium"]
      }
    }
    store_bucket_prefix = "carlos-"
  }
  assert {
    condition     = length(aws_iam_policy.host_store_conversion) == 0 && length(aws_iam_role_policy.host_store) == 1
    error_message = "with the switch off a broad prefix plans as it did before, fleets on"
  }
}

# ---- refused configurations: each fails the plan before any resource ----

run "bad_empty_deployment" {
  command = plan
  variables {
    managed_fleets_enabled    = true
    managed_fleets_deployment = ""
  }
  expect_failures = [var.managed_fleets_deployment]
}

run "bad_wildcard_deployment" {
  command = plan
  variables {
    managed_fleets_enabled    = true
    managed_fleets_deployment = "prod*"
  }
  expect_failures = [var.managed_fleets_deployment]
}

run "bad_no_regions" {
  command = plan
  variables {
    managed_fleets_enabled = true
    managed_fleets_regions = {}
  }
  expect_failures = [var.managed_fleets_regions]
}

run "bad_wildcard_region" {
  command = plan
  variables {
    managed_fleets_enabled = true
    managed_fleets_regions = {
      "*" = { image = "ami-0123456789abcdef0", subnets = ["subnet-0123456789abcdef0"], security_groups = ["sg-0123456789abcdef0"], instance_types = ["t4g.small"] }
    }
  }
  expect_failures = [var.managed_fleets_regions]
}

run "bad_wildcard_image" {
  command = plan
  variables {
    managed_fleets_enabled = true
    managed_fleets_regions = {
      "eu-west-1" = { image = "ami-*", subnets = ["subnet-0123456789abcdef0"], security_groups = ["sg-0123456789abcdef0"], instance_types = ["t4g.small"] }
    }
  }
  expect_failures = [var.managed_fleets_regions]
}

run "bad_empty_network" {
  command = plan
  variables {
    managed_fleets_enabled = true
    managed_fleets_regions = {
      "eu-west-1" = { image = "ami-0123456789abcdef0", subnets = [], security_groups = ["sg-0123456789abcdef0"], instance_types = ["t4g.small"] }
    }
  }
  expect_failures = [var.managed_fleets_regions]
}

run "bad_wildcard_security_group" {
  command = plan
  variables {
    managed_fleets_enabled = true
    managed_fleets_regions = {
      "eu-west-1" = { image = "ami-0123456789abcdef0", subnets = ["subnet-0123456789abcdef0"], security_groups = ["sg-*"], instance_types = ["t4g.small"] }
    }
  }
  expect_failures = [var.managed_fleets_regions]
}

run "bad_instance_type" {
  command = plan
  variables {
    managed_fleets_enabled = true
    managed_fleets_regions = {
      "eu-west-1" = { image = "ami-0123456789abcdef0", subnets = ["subnet-0123456789abcdef0"], security_groups = ["sg-0123456789abcdef0"], instance_types = ["t3.small"] }
    }
  }
  expect_failures = [var.managed_fleets_regions]
}

# A subnet or security group belongs to exactly one region, so the same ID
# under two regions is wrong for one of them.
run "bad_region_mismatch" {
  command = plan
  variables {
    managed_fleets_enabled = true
    managed_fleets_regions = {
      "eu-west-1" = { image = "ami-0123456789abcdef0", subnets = ["subnet-0123456789abcdef0"], security_groups = ["sg-0123456789abcdef0"], instance_types = ["t4g.small"] }
      "us-east-1" = { image = "ami-0fedcba9876543210", subnets = ["subnet-0123456789abcdef0"], security_groups = ["sg-0fedcba9876543210"], instance_types = ["t4g.small"] }
    }
  }
  expect_failures = [var.managed_fleets_regions]
}

run "bad_root_user_path" {
  command = plan
  variables {
    managed_fleets_enabled  = true
    managed_fleet_user_path = "/"
  }
  expect_failures = [var.managed_fleet_user_path]
}

run "bad_wildcard_user_path" {
  command = plan
  variables {
    managed_fleets_enabled  = true
    managed_fleet_user_path = "/carlos-*/"
  }
  expect_failures = [var.managed_fleet_user_path]
}

run "bad_overlapping_user_path" {
  command = plan
  variables {
    managed_fleets_enabled  = true
    store_bucket_prefix     = "carlos-store-test-"
    managed_fleet_user_path = "/carlos-store/fleets/"
  }
  expect_failures = [var.managed_fleet_user_path]
}

run "bad_empty_prefix" {
  command = plan
  variables {
    managed_fleets_enabled      = true
    managed_fleet_bucket_prefix = ""
  }
  expect_failures = [var.managed_fleet_bucket_prefix]
}

run "bad_wildcard_prefix" {
  command = plan
  variables {
    managed_fleets_enabled      = true
    managed_fleet_bucket_prefix = "carlos-*"
  }
  expect_failures = [var.managed_fleet_bucket_prefix]
}

# 25 characters: one over the cap that keeps a fleet user's inline policy
# inside IAM's 2,048-character limit (internal/awsmanaged bucketPrefixRE).
run "bad_long_prefix" {
  command = plan
  variables {
    managed_fleets_enabled      = true
    managed_fleet_bucket_prefix = "carlos-fleet-abcdefghijkl"
  }
  expect_failures = [var.managed_fleet_bucket_prefix]
}

run "bad_prefix_covers_deployment_bucket" {
  command = plan
  variables {
    managed_fleets_enabled      = true
    managed_fleet_bucket_prefix = "carlos-test-"
  }
  expect_failures = [var.managed_fleet_bucket_prefix]
}

run "bad_prefix_overlaps_store_prefix" {
  command = plan
  variables {
    managed_fleets_enabled      = true
    store_bucket_prefix         = "carlos-store-test-"
    managed_fleet_bucket_prefix = "carlos-store-"
  }
  expect_failures = [var.managed_fleet_bucket_prefix]
}

run "bad_prefix_inside_store_prefix" {
  command = plan
  variables {
    managed_fleets_enabled      = true
    store_bucket_prefix         = "carlos-"
    managed_fleet_bucket_prefix = "carlos-fleet-"
  }
  expect_failures = [var.managed_fleet_bucket_prefix]
}

# IAM reads *, ? and ${...} in a resource as wildcards or policy variables,
# so a literal prefix comparison proves nothing about them. "carlos-*" would
# give the store grant DeleteBucket on arn:aws:s3:::carlos-** (fleet buckets
# included); "/carlos-*/" would give it iam:DeleteUserPolicy on fleet users.
run "bad_store_prefix_star_with_managed" {
  command = plan
  variables {
    managed_fleets_enabled = true
    store_bucket_prefix    = "carlos-*"
  }
  expect_failures = [var.store_bucket_prefix]
}

run "bad_store_prefix_question_with_managed" {
  command = plan
  variables {
    managed_fleets_enabled = true
    store_bucket_prefix    = "carlos-?leet-"
  }
  expect_failures = [var.store_bucket_prefix]
}

run "bad_store_prefix_policy_variable_with_managed" {
  command = plan
  variables {
    managed_fleets_enabled = true
    store_bucket_prefix    = "carlos-$${aws:username}"
  }
  expect_failures = [var.store_bucket_prefix]
}

run "bad_store_path_star_with_managed" {
  command = plan
  variables {
    managed_fleets_enabled = true
    store_bucket_prefix    = "carlos-store-test-"
    store_user_path        = "/carlos-*/"
  }
  expect_failures = [var.store_user_path]
}

run "bad_store_path_question_with_managed" {
  command = plan
  variables {
    managed_fleets_enabled = true
    store_bucket_prefix    = "carlos-store-test-"
    store_user_path        = "/carlos-?anaged-fleet/"
  }
  expect_failures = [var.store_user_path]
}

# Object storage alone keeps its old behaviour: the new checks apply only
# with managed fleets on.
run "store_only_wildcards_unchanged" {
  command = plan
  variables {
    store_bucket_prefix = "carlos-*"
    store_user_path     = "/carlos-*/"
  }
  assert {
    condition     = length(aws_iam_role_policy.host_store) == 1 && length(aws_iam_role_policy.host_managed_fleets) == 0
    error_message = "object storage alone must plan exactly as before"
  }
}
