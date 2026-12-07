# Managed fleets are refused in group mode (variables.tf
# managed_fleets_enabled). The inputs are group_iam.tftest.hcl's, with the
# module's own ingress instead of an existing one; the control run shows they
# plan cleanly with managed fleets off, so the refusal run fails for exactly
# one reason.
#
# Run from the module directory with this directory as the test directory,
# which keeps tofu from parsing the group suites in tests/:
#   tofu init -backend=false -test-directory=tests/managed_fleets
#   tofu test -test-directory=tests/managed_fleets
mock_provider "aws" {
  mock_resource "aws_launch_template" { defaults = { id = "lt-0123456789abcdef0" } }
  mock_resource "aws_security_group" { defaults = { id = "sg-0123456789abcdef1" } }
  # Defaults for the ingress child module's own lookups (both group subnets
  # are listed for every zone; each zone's check needs only its own).
  mock_resource "aws_lb" { defaults = { arn = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/test/1234", arn_suffix = "net/test/1234" } }
  mock_resource "aws_lb_target_group" { defaults = { arn = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/test/1234" } }
  mock_data "aws_vpc" { defaults = { cidr_block = "10.0.0.0/16", cidr_block_associations = [] } }
  mock_data "aws_subnets" { defaults = { ids = ["subnet-00000000000000001", "subnet-00000000000000002"] } }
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
  target = data.aws_ami.group
  values = { root_device_type = "ebs", root_device_name = "/dev/xvda" }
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
  # The module builds its own ingress, so no keyed data.aws_eip override
  # is needed: OpenTofu 1.12.5 refuses keyed override targets, which is why
  # the group suites in tests/ do not run under it.
  group_ingress = null
}

run "group_mode_plans_without_managed_fleets" {
  command = plan
  assert {
    condition = (
      length(aws_iam_role_policy.host_managed_fleets) == 0 && length(aws_iam_policy.host_managed_fleets) == 0 &&
      length(aws_iam_policy.managed_fleet_user_boundary) == 0 && length(aws_iam_role_policy.group) == 1
    )
    error_message = "the group harness must plan a group role and no managed fleet grant or fleet user boundary"
  }
}

run "bad_group_mode" {
  command = plan
  variables {
    managed_fleets_enabled         = true
    managed_fleets_legacy_boundary = false
    managed_fleets_deployment      = "dev"
    managed_fleet_bucket_prefix    = "carlos-fleet-"
    managed_fleets_regions = {
      "eu-west-1" = { image = "ami-0123456789abcdef0", subnets = ["subnet-00000000000000001"], security_groups = ["sg-0123456789abcdef9"], instance_types = ["t4g.small"] }
    }
  }
  expect_failures = [var.managed_fleets_enabled]
}
