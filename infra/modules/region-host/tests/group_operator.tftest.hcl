mock_provider "aws" {
  mock_resource "aws_launch_template" { defaults = { id = "lt-0123456789abcdef0" } }
  mock_resource "aws_security_group" { defaults = { id = "sg-0123456789abcdef1" } }
}
override_data {
  target = data.aws_region.current
  values = { region = "eu-west-1" }
}
override_data {
  target = data.aws_partition.current
  values = { partition = "aws", dns_suffix = "amazonaws.com" }
}
override_data {
  target = data.aws_caller_identity.current
  values = { account_id = "123456789012" }
}
override_data {
  target = data.aws_vpc.host
  values = { cidr_block = "10.0.0.0/16", cidr_block_associations = [] }
}
override_data {
  target = data.aws_subnets.group
  values = { ids = ["subnet-00000000000000001", "subnet-00000000000000002"] }
}
override_data {
  target = data.aws_route_table.group
  values = { routes = [{ cidr_block = "0.0.0.0/0", gateway_id = "igw-0123456789abcdef0", carrier_gateway_id = "", core_network_arn = "", destination_prefix_list_id = "", egress_only_gateway_id = "", instance_id = "", ipv6_cidr_block = "", local_gateway_id = "", nat_gateway_id = "", network_interface_id = "", odb_network_arn = "", transit_gateway_id = "", vpc_endpoint_id = "", vpc_peering_connection_id = "" }] }
}
override_data {
  target = data.aws_lb.group
  values = {
    vpc_id                           = "vpc-0123456789abcdef0"
    internal                         = false
    load_balancer_type               = "network"
    ip_address_type                  = "ipv4"
    enable_cross_zone_load_balancing = true
    security_groups                  = ["sg-0123456789abcdef0"]
    subnet_mapping = [
      { subnet_id = "subnet-00000000000000001", allocation_id = "eipalloc-00000000000000001", ipv6_address = "", outpost_id = "", private_ipv4_address = "" },
      { subnet_id = "subnet-00000000000000002", allocation_id = "eipalloc-00000000000000002", ipv6_address = "", outpost_id = "", private_ipv4_address = "" }
    ]
  }
}
override_data {
  target = data.aws_lb_target_group.group_http
  values = { vpc_id = "vpc-0123456789abcdef0", port = 80, protocol = "TCP", target_type = "instance", load_balancer_arns = ["arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/test/1234"], preserve_client_ip = "true" }
}
override_data {
  target = data.aws_lb_target_group.group_https
  values = { vpc_id = "vpc-0123456789abcdef0", port = 443, protocol = "TCP", target_type = "instance", load_balancer_arns = ["arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/test/1234"], preserve_client_ip = "true" }
}
override_data {
  target = data.aws_eip.group["eu-west-1a"]
  values = { public_ip = "198.51.100.10" }
}
override_data {
  target = data.aws_eip.group["eu-west-1b"]
  values = { public_ip = "198.51.100.11" }
}
override_resource {
  target = aws_sqs_queue.terminations
  values = { arn = "arn:aws:sqs:eu-west-1:123456789012:carlos-dev-ie-group-terminations", id = "https://sqs.eu-west-1.amazonaws.com/123456789012/carlos-dev-ie-group-terminations" }
}
override_resource {
  target = aws_cloudwatch_event_rule.terminations
  values = { arn = "arn:aws:events:eu-west-1:123456789012:rule/carlos-dev-ie-group-terminations" }
}
override_resource {
  target = aws_iam_role.host
  values = { id = "carlos-dev-ie-group", arn = "arn:aws:iam::123456789012:role/carlos-dev-ie-group" }
}
variables {
  mode                  = "group"
  name                  = "carlos-dev-ie-group"
  iam_name              = "carlos-dev-ie-group"
  sg_description        = "test group"
  instance_type         = "t4g.micro"
  root_volume_size      = 20
  user_data             = ""
  deployment_bucket_arn = "arn:aws:s3:::carlos-dev-platform"
  data_bucket_arn       = "arn:aws:s3:::carlos-dev-ie"
  ssm_parameter_arn     = ""
  vpc_id                = "vpc-0123456789abcdef0"
  box_count             = 2
  group_config = {
    deployment                = "dev"
    region                    = "ie"
    placement_region          = "ie"
    pools                     = ["default"]
    ami_id                    = "ami-0123456789abcdef0"
    release                   = "v0.100.0"
    configuration_kms_key_arn = "arn:aws:kms:eu-west-1:123456789012:key/00000000-0000-0000-0000-000000000001"
  }
  group_zones = {
    eu-west-1a = { subnet_id = "subnet-00000000000000001", allocation_id = "eipalloc-00000000000000001" }
    eu-west-1b = { subnet_id = "subnet-00000000000000002", allocation_id = "eipalloc-00000000000000002" }
  }
  group_ingress = {
    nlb_arn               = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/test/1234"
    nlb_security_group_id = "sg-0123456789abcdef0"
    target_group_arns = {
      "80"  = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/test-80/1234"
      "443" = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/test-443/1234"
    }
    public_ips = { eu-west-1a = "198.51.100.10", eu-west-1b = "198.51.100.11" }
  }
}

override_data {
  target = data.aws_ami.group
  values = { id = "ami-0123456789abcdef0", root_device_name = "/dev/xvda", root_device_type = "ebs" }
}
override_resource {
  target = aws_autoscaling_group.group
  values = { arn = "arn:aws:autoscaling:eu-west-1:123456789012:autoScalingGroup:00000000-0000-0000-0000-000000000001:autoScalingGroupName/carlos-dev-ie-group" }
}

run "operator_policy" {
  command = plan
  assert {
    condition = jsondecode(output.group_operator_policy_json) == jsondecode(jsonencode({
      Version = "2012-10-17"
      Statement = [
        {
          Sid      = "GroupMaintenance"
          Effect   = "Allow"
          Action   = ["autoscaling:UpdateAutoScalingGroup", "autoscaling:EnterStandby", "autoscaling:ExitStandby"]
          Resource = aws_autoscaling_group.group[0].arn
          Condition = { StringEquals = {
            "aws:ResourceTag/carlos:deployment" = "dev"
            "aws:ResourceTag/carlos:region"     = "ie"
          } }
        },
        {
          Sid      = "GroupTerminateDrainedMember"
          Effect   = "Allow"
          Action   = ["autoscaling:TerminateInstanceInAutoScalingGroup"]
          Resource = aws_autoscaling_group.group[0].arn
          Condition = { StringEquals = {
            "aws:ResourceTag/carlos:deployment" = "dev"
            "aws:ResourceTag/carlos:region"     = "ie"
          } }
        },
        {
          Sid       = "ObserveMaintenance"
          Effect    = "Allow"
          Action    = ["autoscaling:DescribeAutoScalingGroups", "autoscaling:DescribeAutoScalingInstances", "autoscaling:DescribeLifecycleHooks", "autoscaling:DescribeScalingActivities", "elasticloadbalancing:DescribeTargetHealth", "ec2:DescribeInstances", "ec2:DescribeLaunchTemplateVersions", "ssm:DescribeInstanceInformation"]
          Resource  = "*"
          Condition = { StringEquals = { "aws:RequestedRegion" = "eu-west-1" } }
        },
        {
          Sid      = "GroupSession"
          Effect   = "Allow"
          Action   = ["ssm:StartSession"]
          Resource = "arn:aws:ec2:eu-west-1:123456789012:instance/*"
          Condition = {
            StringEquals = { "aws:ResourceTag/aws:autoscaling:groupName" = "carlos-dev-ie-group" }
            BoolIfExists = { "ssm:SessionDocumentAccessCheck" = "true" }
          }
        },
        {
          Sid      = "ApprovedSessionDocument"
          Effect   = "Allow"
          Action   = ["ssm:StartSession"]
          Resource = "arn:aws:ssm:eu-west-1::document/AWS-StartNonInteractiveCommand"
        },
        {
          Sid       = "OwnSessions"
          Effect    = "Allow"
          Action    = ["ssm:TerminateSession", "ssm:ResumeSession"]
          Resource  = "arn:aws:ssm:eu-west-1:123456789012:session/*"
          Condition = { StringEquals = { "ssm:resourceTag/aws:ssmmessages:session-id" = "$${aws:userid}" } }
        },
        {
          Sid      = "ReadMemberEdges"
          Effect   = "Allow"
          Action   = ["s3:GetObject"]
          Resource = "arn:aws:s3:::carlos-dev-platform/control/edges/*"
        },
        {
          Sid       = "ListMemberEdges"
          Effect    = "Allow"
          Action    = ["s3:ListBucket"]
          Resource  = "arn:aws:s3:::carlos-dev-platform"
          Condition = { StringEquals = { "s3:prefix" = "control/edges/" } }
        },
        {
          Sid       = "ListRegionLockHosts"
          Effect    = "Allow"
          Action    = ["s3:ListBucket"]
          Resource  = "arn:aws:s3:::carlos-dev-ie"
          Condition = { StringEquals = { "s3:prefix" = "instances/", "s3:delimiter" = "/" } }
        },
        {
          Sid       = "ListRegionLocks"
          Effect    = "Allow"
          Action    = ["s3:ListBucket"]
          Resource  = "arn:aws:s3:::carlos-dev-ie"
          Condition = { StringLike = { "s3:prefix" = "instances/*/lock.json" } }
        },
        {
          Sid      = "ReadRegionLocks"
          Effect   = "Allow"
          Action   = ["s3:GetObject"]
          Resource = "arn:aws:s3:::carlos-dev-ie/instances/*/lock.json"
        },
        {
          Sid      = "OwnSessionDataChannel"
          Effect   = "Allow"
          Action   = ["ssmmessages:OpenDataChannel"]
          Resource = "arn:aws:ssm:eu-west-1:123456789012:session/*"
        },
      ]
    }))
    error_message = "the operator policy must contain only the exact group writes, describes, tagged document-checked sessions and caller-owned session controls"
  }
  assert {
    condition = !anytrue([for s in jsondecode(output.group_operator_policy_json).Statement :
      anytrue([for a in s.Action : contains(["autoscaling:CompleteLifecycleAction", "ec2:TerminateInstances", "autoscaling:SetDesiredCapacity", "autoscaling:SetInstanceHealth", "ssm:SendCommand", "s3:PutObject", "s3:DeleteObject"], a) || startswith(a, "ssm:GetParameter")])
    ])
    error_message = "the roll policy must not grant lifecycle completion, EC2 termination, direct capacity or health changes, Run Command, S3 writes or parameter reads"
  }
  assert {
    # Group termination is scoped to this group's ARN, with its tags, in one statement.
    condition = alltrue([for s in jsondecode(output.group_operator_policy_json).Statement :
      !contains(s.Action, "autoscaling:TerminateInstanceInAutoScalingGroup") || (
        s.Action == ["autoscaling:TerminateInstanceInAutoScalingGroup"] &&
        s.Resource == aws_autoscaling_group.group[0].arn && length(s.Condition.StringEquals) == 2)
    ]) && length([for s in jsondecode(output.group_operator_policy_json).Statement : s if contains(s.Action, "autoscaling:TerminateInstanceInAutoScalingGroup")]) == 1
    error_message = "termination in the group must be granted once, on this group's ARN only, with the deployment and region tag conditions"
  }
  assert {
    # Every S3 grant names an exact prefix or lock.json keys; no bucket-wide list or read.
    condition = alltrue([for s in jsondecode(output.group_operator_policy_json).Statement :
      s.Action != ["s3:ListBucket"] || can(s.Condition.StringEquals["s3:prefix"]) || can(s.Condition.StringLike["s3:prefix"])
    ]) && alltrue([for s in jsondecode(output.group_operator_policy_json).Statement :
      s.Action != ["s3:GetObject"] || endswith(s.Resource, "/control/edges/*") || endswith(s.Resource, "/*/lock.json")
    ])
    error_message = "S3 list grants must carry a prefix condition and reads must be limited to edges files and lock.json keys"
  }
  assert {
    # A list of the bare lock prefix needs the delimiter: one level of host
    # names, never every key beneath the prefix (branch review r1, Fable B1.3).
    condition = alltrue([for s in jsondecode(output.group_operator_policy_json).Statement :
      s.Action != ["s3:ListBucket"] || !can(s.Condition.StringLike["s3:prefix"]) ||
      alltrue([for p in flatten([s.Condition.StringLike["s3:prefix"]]) : endswith(p, "/lock.json")])
    ])
    error_message = "a lock prefix list without the delimiter must name lock.json keys only"
  }
}

run "custom_lock_prefix" {
  command = plan
  variables { group_operator_lock_prefix = "shop/instances" }
  assert {
    condition     = [for s in jsondecode(output.group_operator_policy_json).Statement : s.Resource if s.Sid == "ReadRegionLocks"] == ["arn:aws:s3:::carlos-dev-ie/shop/instances/*/lock.json"]
    error_message = "the lock read must follow the configured prefix"
  }
}

run "invalid_lock_prefix" {
  command = plan
  variables { group_operator_lock_prefix = "instances/" }
  expect_failures = [var.group_operator_lock_prefix]
}

run "invalid_lock_prefix_dotdot" {
  command = plan
  variables { group_operator_lock_prefix = "a/../b" }
  expect_failures = [var.group_operator_lock_prefix]
}

run "custom_session_document" {
  command = plan
  variables { group_operator_session_document_arn = "arn:aws:ssm:eu-west-1:123456789012:document/shop-maintenance" }
  assert {
    condition     = [for s in jsondecode(output.group_operator_policy_json).Statement : s.Resource if s.Sid == "ApprovedSessionDocument"] == [var.group_operator_session_document_arn]
    error_message = "only the configured session document may be authorized"
  }
}

run "invalid_document_wildcard" {
  command = plan
  variables { group_operator_session_document_arn = "arn:aws:ssm:eu-west-1:123456789012:document/*" }
  expect_failures = [var.group_operator_session_document_arn]
}
run "invalid_document_empty" {
  command = plan
  variables { group_operator_session_document_arn = "" }
  expect_failures = [var.group_operator_session_document_arn]
}
run "invalid_document_region" {
  command = plan
  variables { group_operator_session_document_arn = "arn:aws:ssm:eu-west-2:123456789012:document/shop-maintenance" }
  expect_failures = [output.group_operator_policy_json]
}
run "invalid_document_account" {
  command = plan
  variables { group_operator_session_document_arn = "arn:aws:ssm:eu-west-1:000000000000:document/shop-maintenance" }
  expect_failures = [output.group_operator_policy_json]
}
run "invalid_document_partition" {
  command = plan
  variables { group_operator_session_document_arn = "arn:aws-us-gov:ssm:eu-west-1:123456789012:document/shop-maintenance" }
  expect_failures = [output.group_operator_policy_json]
}
run "invalid_aws_shell_document" {
  command = plan
  variables { group_operator_session_document_arn = "arn:aws:ssm:eu-west-1::document/AWS-StartSSHSession" }
  expect_failures = [output.group_operator_policy_json]
}
run "invalid_default_shell_document" {
  command = plan
  variables { group_operator_session_document_arn = "arn:aws:ssm:eu-west-1:123456789012:document/SSM-SessionManagerRunShell" }
  expect_failures = [output.group_operator_policy_json]
}
run "invalid_document_type" {
  command = plan
  variables { group_operator_session_document_arn = "arn:aws:ssm:eu-west-1:123456789012:parameter/shop-maintenance" }
  expect_failures = [var.group_operator_session_document_arn]
}
