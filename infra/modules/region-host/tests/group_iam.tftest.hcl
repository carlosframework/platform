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
override_resource {
  target = aws_sns_topic.alerts
  values = { arn = "arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts" }
}
variables {
  alerts_email          = "ops@example.com"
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

run "group_iam_exact_scope" {
  command = plan
  assert {
    condition = length(aws_iam_role_policy.alert_publish) == 1 && aws_iam_role_policy.alert_publish[0].role == "carlos-dev-ie-group" && aws_iam_role_policy.alert_publish[0].policy == jsonencode({
      Version   = "2012-10-17"
      Statement = [{ Effect = "Allow", Action = ["sns:Publish"], Resource = ["arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts"] }]
    })
    error_message = "group alerts must grant only sns:Publish on the configured topic to the group role"
  }
  assert {
    condition = jsonencode([
      for s in jsondecode(aws_iam_role_policy.host_buckets.policy).Statement : s
      if anytrue([for a in flatten([s.Action]) : contains(["s3:getobjectversion", "s3:listbucketversions"], lower(a))])
      ]) == jsonencode([
      {
        Action   = ["s3:GetObjectVersion"]
        Effect   = "Allow"
        Resource = ["${var.deployment_bucket_arn}/bootstrap/dev/ie/*", "${var.data_bucket_arn}/instances/*/????/????????????????-????????????????.ltx"]
      },
      {
        Action    = ["s3:ListBucketVersions"]
        Condition = { StringLike = { "s3:prefix" = "instances/*/" } }
        Effect    = "Allow"
        Resource  = [var.data_bucket_arn]
        Sid       = "PullDoorVersionList"
      },
    ])
    error_message = "group version access must cover bootstrap and replica LTX reads and instance directory listings only"
  }
  assert {
    condition = (
      toset(jsondecode(aws_iam_role_policy.group[0].policy).Statement[0].Resource) == toset([
        "arn:aws:ssm:eu-west-1:123456789012:parameter/carlos/dev/ie",
        "arn:aws:ssm:eu-west-1:123456789012:parameter/carlos/dev/ie/*",
        "arn:aws:ssm:eu-west-1:123456789012:parameter/carlos/dev/shared",
        "arn:aws:ssm:eu-west-1:123456789012:parameter/carlos/dev/shared/*"
      ]) &&
      toset(jsondecode(aws_iam_role_policy.host_ssm_parameter_scope[0].policy).Statement[0].NotResource) == toset(jsondecode(aws_iam_role_policy.group[0].policy).Statement[0].Resource) &&
      jsondecode(aws_iam_role_policy.group[0].policy).Statement[2].Resource == "arn:aws:autoscaling:eu-west-1:123456789012:autoScalingGroup:*:autoScalingGroupName/carlos-dev-ie-group" &&
      jsondecode(aws_iam_role_policy.group[0].policy).Statement[2].Condition.StringEquals["aws:ResourceTag/carlos:deployment"] == "dev" &&
      jsondecode(aws_iam_role_policy.group[0].policy).Statement[2].Condition.StringEquals["aws:ResourceTag/carlos:region"] == "ie" &&
      jsondecode(aws_iam_role_policy.group[0].policy).Statement[3].Condition.StringEquals["aws:RequestedRegion"] == "eu-west-1"
    )
    error_message = "SSM, lifecycle completion and EC2 describes must stay scoped to this group"
  }
  assert {
    condition = (
      jsondecode(aws_iam_role_policy.group[0].policy).Statement[1].Resource == var.group_config.configuration_kms_key_arn &&
      jsondecode(aws_iam_role_policy.group[0].policy).Statement[1].Condition.StringEquals["kms:ViaService"] == "ssm.eu-west-1.amazonaws.com" &&
      toset(jsondecode(aws_iam_role_policy.group[0].policy).Statement[1].Condition.StringLike["kms:EncryptionContext:PARAMETER_ARN"]) == toset(jsondecode(aws_iam_role_policy.group[0].policy).Statement[0].Resource)
    )
    error_message = "configuration decryption must require the regional SSM service and matching parameter context"
  }
  assert {
    condition = (
      aws_ssm_parameter.group_queue[0].name == "/carlos/dev/ie/boot/CARLOS_TERMINATION_QUEUE_URL" &&
      aws_iam_role_policy_attachment.host_ssm.policy_arn == "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore" &&
      length(aws_iam_role_policy.host_release_key_deny) == 1 &&
      length(aws_iam_role_policy.host_costexplorer) == 0 &&
      length(aws_iam_role_policy.host_console_mail) == 0 &&
      length(aws_iam_role_policy.host_store) == 0 &&
      length(aws_iam_role_policy.host_store_scan) == 0 &&
      length(aws_iam_role_policy.host_steering) == 0 &&
      length(aws_iam_role_policy.host_route53) == 0 &&
      length(aws_iam_role_policy.host_ingress_drain) == 0 &&
      output.ingress_target_groups == null &&
      jsondecode(aws_iam_role_policy.host_terminations.policy).Statement[0].Resource == aws_sqs_queue.terminations.arn &&
      toset(jsondecode(aws_iam_role_policy.host_terminations.policy).Statement[0].Action) == toset(["sqs:ReceiveMessage", "sqs:DeleteMessage", "sqs:GetQueueAttributes"]) &&
      jsondecode(aws_sqs_queue_policy.terminations.policy).Statement[1].Effect == "Deny" &&
      jsondecode(aws_sqs_queue_policy.terminations.policy).Statement[1].Condition.ArnNotEquals["aws:SourceArn"] == aws_cloudwatch_event_rule.terminations.arn
    )
    error_message = "group inheritance must keep SSM and receive-only queue access without console grants"
  }
}
run "group_no_control_writes" {
  command = plan
  assert {
    condition = (
      jsondecode(aws_iam_role_policy.group[0].policy).Statement[4].Effect == "Deny" &&
      jsondecode(aws_iam_role_policy.group[0].policy).Statement[4].Resource == "arn:aws:s3:::carlos-dev-platform/control/box-roles/*" &&
      toset(jsondecode(aws_iam_role_policy.group[0].policy).Statement[4].Action) == toset(["s3:PutObject", "s3:DeleteObject", "s3:DeleteObjectVersion", "s3:PutObjectTagging", "s3:DeleteObjectTagging", "s3:PutObjectVersionTagging", "s3:DeleteObjectVersionTagging"])
    )
    error_message = "group boxes must not write, delete or tag box roles"
  }
  assert {
    condition = alltrue(flatten([
      for s in jsondecode(aws_iam_role_policy.host_buckets.policy).Statement : [
        for a in flatten([s.Action]) : !contains(["ec2:describeinstances", "s3:deleteobjectversion"], lower(a)) && !can(regex("[*?]", a))
      ] if s.Effect == "Allow"
    ]))
    error_message = "group bucket policy must not allow version deletion, console inventory or wildcard actions"
  }
}

# A group member already copies exact backup versions
# (group_iam_exact_scope): the fixed box's switch is refused on a group.
run "group_refuses_single_box_generations" {
  command = plan
  variables {
    single_box_generations = true
  }
  expect_failures = [var.single_box_generations]
}

# Group members leave the load balancer through the region HA drain only
# (fixed-edge ingress drain spec §4.1): the ingress drain's read right and
# its host.env value are for fixed boxes, so group mode refuses the input.
run "group_refuses_ingress_target_groups" {
  command = plan
  variables {
    ingress_target_group_arns = ["arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/test-80/0123456789abcdef"]
  }
  expect_failures = [aws_iam_role.host]
}

run "group_dns_duties_enabled" {
  command = plan
  variables {
    route53_zone_ids      = ["ZTESTDNS"]
    steering_zone_ids     = ["ZTESTSTEERING"]
    steering_record_names = ["*.example.com"]
  }
  assert {
    condition = (
      length(aws_iam_role_policy.host_route53) == 1 && length(aws_iam_role_policy.host_steering) == 1 &&
      jsondecode(aws_iam_role_policy.host_route53[0].policy).Statement[0].Resource == ["arn:aws:route53:::hostedzone/ZTESTDNS"] &&
      jsondecode(aws_iam_role_policy.host_route53[0].policy).Statement[0].Condition["ForAllValues:StringEquals"]["route53:ChangeResourceRecordSetsRecordTypes"] == ["TXT"] &&
      jsondecode(aws_iam_role_policy.host_route53[0].policy).Statement[0].Condition["ForAllValues:StringLike"]["route53:ChangeResourceRecordSetsNormalizedRecordNames"] == ["_acme-challenge.*"] &&
      jsondecode(aws_iam_role_policy.host_steering[0].policy).Statement[0].Resource == ["arn:aws:route53:::hostedzone/ZTESTSTEERING"] &&
      jsondecode(aws_iam_role_policy.host_steering[0].policy).Statement[0].Condition["ForAllValues:StringLike"]["route53:ChangeResourceRecordSetsNormalizedRecordNames"] == ["*.example.com"] &&
      jsondecode(aws_iam_role_policy.host_steering[0].policy).Statement[2].Resource == "*" &&
      jsondecode(aws_iam_role_policy.host_steering[0].policy).Statement[3].Resource == "arn:aws:route53:::healthcheck/*"
    )
    error_message = "DNS duties must retain their zone, record-name and record-type bounds"
  }
}

override_data {
  target = data.aws_ami.group
  values = { id = "ami-0123456789abcdef0", root_device_name = "/dev/xvda", root_device_type = "ebs" }
}
