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
override_data {
  target = data.aws_ami.debian_arm64
  values = { id = "ami-0123456789abcdef0" }
}
override_resource {
  target = aws_instance.host
  values = { id = "i-0123456789abcdef0" }
}
override_resource {
  target = aws_security_group.host
  values = { id = "sg-0123456789abcdef0" }
}
override_resource {
  target = aws_sns_topic.alerts
  values = { arn = "arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts" }
}

run "ha_alert_publish_scope" {
  command = plan
  variables {
    alerts_email = "ops@example.com"
  }
  assert {
    condition     = length(aws_iam_role_policy.alert_publish) == 1 && output.alerts_topic_arn == "arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts"
    error_message = "alert policy and topic output must match the configured sources"
  }
  assert {
    condition = aws_iam_role_policy.alert_publish[0].role == "carlos-dev-ie-group" && aws_iam_role_policy.alert_publish[0].policy == jsonencode({
      Version   = "2012-10-17"
      Statement = [{ Effect = "Allow", Action = ["sns:Publish"], Resource = sort(["arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts"]) }]
    })
    error_message = "alert publishing must grant only sns:Publish on the exact topics to the host role"
  }
}

run "ha_alert_publish_both" {
  command = plan
  variables {
    alerts_email             = "ops@example.com"
    alert_publish_topic_arns = ["arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts", "arn:aws:sns:eu-west-1:123456789012:explicit-group-alerts", "arn:aws:sns:eu-west-1:123456789012:explicit-group-alerts"]
  }
  assert {
    condition     = length(aws_iam_role_policy.alert_publish) == 1 && output.alerts_topic_arn == "arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts"
    error_message = "alert policy and topic output must match the configured sources"
  }
  assert {
    condition = aws_iam_role_policy.alert_publish[0].role == "carlos-dev-ie-group" && aws_iam_role_policy.alert_publish[0].policy == jsonencode({
      Version   = "2012-10-17"
      Statement = [{ Effect = "Allow", Action = ["sns:Publish"], Resource = sort(["arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts", "arn:aws:sns:eu-west-1:123456789012:explicit-group-alerts"]) }]
    })
    error_message = "alert publishing must grant only sns:Publish on the exact topics to the host role"
  }
}

run "ha_alert_publish_group_none" {
  command = plan
  assert {
    condition     = length(aws_iam_role_policy.alert_publish) == 0 && output.alerts_topic_arn == null
    error_message = "alert policy and topic output must match the configured sources"
  }
}

run "ha_alert_publish_fixed_none" {
  command = plan
  variables {
    mode          = "fixed"
    user_data     = "#!/bin/sh\n"
    subnet_id     = "subnet-00000000000000001"
    group_config  = null
    group_zones   = {}
    group_ingress = null
    iam_name      = "carlos-test-fixed"
  }
  override_resource {
    target = aws_iam_role.host
    values = { id = "carlos-test-fixed", arn = "arn:aws:iam::123456789012:role/carlos-test-fixed" }
  }
  assert {
    condition     = length(aws_iam_role_policy.alert_publish) == 0 && output.alerts_topic_arn == null
    error_message = "alert policy and topic output must match the configured sources"
  }
}

run "ha_alert_publish_fixed_explicit" {
  command = plan
  variables {
    mode                     = "fixed"
    user_data                = "#!/bin/sh\n"
    subnet_id                = "subnet-00000000000000001"
    group_config             = null
    group_zones              = {}
    group_ingress            = null
    iam_name                 = "carlos-test-fixed"
    alert_publish_topic_arns = ["arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts"]
  }
  override_resource {
    target = aws_iam_role.host
    values = { id = "carlos-test-fixed", arn = "arn:aws:iam::123456789012:role/carlos-test-fixed" }
  }
  assert {
    condition     = length(aws_iam_role_policy.alert_publish) == 1 && output.alerts_topic_arn == null
    error_message = "alert policy and topic output must match the configured sources"
  }
  assert {
    condition = aws_iam_role_policy.alert_publish[0].role == "carlos-test-fixed" && aws_iam_role_policy.alert_publish[0].policy == jsonencode({
      Version   = "2012-10-17"
      Statement = [{ Effect = "Allow", Action = ["sns:Publish"], Resource = sort(["arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts"]) }]
    })
    error_message = "alert publishing must grant only sns:Publish on the exact topics to the host role"
  }
}

run "ha_alert_publish_invalid_wildcard_resource" {
  command = plan
  variables {
    mode                     = "fixed"
    subnet_id                = "subnet-00000000000000001"
    group_config             = null
    group_zones              = {}
    group_ingress            = null
    user_data                = "#!/bin/sh\n"
    alert_publish_topic_arns = ["*"]
  }
  expect_failures = [var.alert_publish_topic_arns]
}

run "ha_alert_publish_invalid_wildcard_topic" {
  command = plan
  variables {
    mode                     = "fixed"
    subnet_id                = "subnet-00000000000000001"
    group_config             = null
    group_zones              = {}
    group_ingress            = null
    user_data                = "#!/bin/sh\n"
    alert_publish_topic_arns = ["arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts*"]
  }
  expect_failures = [var.alert_publish_topic_arns]
}

run "ha_alert_publish_invalid_question_mark_topic" {
  command = plan
  variables {
    mode                     = "fixed"
    subnet_id                = "subnet-00000000000000001"
    group_config             = null
    group_zones              = {}
    group_ingress            = null
    user_data                = "#!/bin/sh\n"
    alert_publish_topic_arns = ["arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts?"]
  }
  expect_failures = [var.alert_publish_topic_arns]
}

run "ha_alert_publish_invalid_subscription" {
  command = plan
  variables {
    mode                     = "fixed"
    subnet_id                = "subnet-00000000000000001"
    group_config             = null
    group_zones              = {}
    group_ingress            = null
    user_data                = "#!/bin/sh\n"
    alert_publish_topic_arns = ["arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts:subscription"]
  }
  expect_failures = [var.alert_publish_topic_arns]
}

run "ha_alert_publish_invalid_wrong_service" {
  command = plan
  variables {
    mode                     = "fixed"
    subnet_id                = "subnet-00000000000000001"
    group_config             = null
    group_zones              = {}
    group_ingress            = null
    user_data                = "#!/bin/sh\n"
    alert_publish_topic_arns = ["arn:aws:sqs:eu-west-1:123456789012:carlos-dev-ie-group-alerts"]
  }
  expect_failures = [var.alert_publish_topic_arns]
}

run "ha_alert_publish_invalid_wildcard_account" {
  command = plan
  variables {
    mode                     = "fixed"
    subnet_id                = "subnet-00000000000000001"
    group_config             = null
    group_zones              = {}
    group_ingress            = null
    user_data                = "#!/bin/sh\n"
    alert_publish_topic_arns = ["arn:aws:sns:eu-west-1:*:carlos-dev-ie-group-alerts"]
  }
  expect_failures = [var.alert_publish_topic_arns]
}

run "ha_alert_publish_invalid_wildcard_region" {
  command = plan
  variables {
    mode                     = "fixed"
    subnet_id                = "subnet-00000000000000001"
    group_config             = null
    group_zones              = {}
    group_ingress            = null
    user_data                = "#!/bin/sh\n"
    alert_publish_topic_arns = ["arn:aws:sns:*:123456789012:carlos-dev-ie-group-alerts"]
  }
  expect_failures = [var.alert_publish_topic_arns]
}

run "ha_alert_publish_invalid_wildcard_partition" {
  command = plan
  variables {
    mode                     = "fixed"
    subnet_id                = "subnet-00000000000000001"
    group_config             = null
    group_zones              = {}
    group_ingress            = null
    user_data                = "#!/bin/sh\n"
    alert_publish_topic_arns = ["arn:*:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts"]
  }
  expect_failures = [var.alert_publish_topic_arns]
}

run "ha_alert_publish_invalid_short_account" {
  command = plan
  variables {
    mode                     = "fixed"
    subnet_id                = "subnet-00000000000000001"
    group_config             = null
    group_zones              = {}
    group_ingress            = null
    user_data                = "#!/bin/sh\n"
    alert_publish_topic_arns = ["arn:aws:sns:eu-west-1:123:carlos-dev-ie-group-alerts"]
  }
  expect_failures = [var.alert_publish_topic_arns]
}

run "ha_alert_publish_invalid_empty_topic" {
  command = plan
  variables {
    mode                     = "fixed"
    subnet_id                = "subnet-00000000000000001"
    group_config             = null
    group_zones              = {}
    group_ingress            = null
    user_data                = "#!/bin/sh\n"
    alert_publish_topic_arns = ["arn:aws:sns:eu-west-1:123456789012:"]
  }
  expect_failures = [var.alert_publish_topic_arns]
}

run "ha_alert_publish_invalid_topic_path" {
  command = plan
  variables {
    mode                     = "fixed"
    subnet_id                = "subnet-00000000000000001"
    group_config             = null
    group_zones              = {}
    group_ingress            = null
    user_data                = "#!/bin/sh\n"
    alert_publish_topic_arns = ["arn:aws:sns:eu-west-1:123456789012:a/b"]
  }
  expect_failures = [var.alert_publish_topic_arns]
}

run "ha_alert_publish_invalid_long_topic" {
  command = plan
  variables {
    mode                     = "fixed"
    subnet_id                = "subnet-00000000000000001"
    group_config             = null
    group_zones              = {}
    group_ingress            = null
    user_data                = "#!/bin/sh\n"
    alert_publish_topic_arns = ["arn:aws:sns:eu-west-1:123456789012:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"]
  }
  expect_failures = [var.alert_publish_topic_arns]
}

run "ha_alert_publish_invalid_null_topic" {
  command = plan
  variables {
    mode                     = "fixed"
    subnet_id                = "subnet-00000000000000001"
    group_config             = null
    group_zones              = {}
    group_ingress            = null
    user_data                = "#!/bin/sh\n"
    alert_publish_topic_arns = [null]
  }
  expect_failures = [var.alert_publish_topic_arns]
}
