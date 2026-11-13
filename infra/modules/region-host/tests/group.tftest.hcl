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

run "invalid_duplicate_public_ipv4" {
  command = plan
  variables {
    group_ingress = {
      nlb_arn               = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/test/1234"
      nlb_security_group_id = "sg-0123456789abcdef0"
      target_group_arns = {
        "80"  = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/test-80/1234"
        "443" = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/test-443/1234"
      }
      public_ips = { eu-west-1a = "198.51.100.10", eu-west-1b = "198.51.100.10" }
    }
  }
  override_data {
    target = data.aws_eip.group["eu-west-1b"]
    values = { public_ip = "198.51.100.10" }
  }
  expect_failures = [var.group_ingress]
}

run "wrong_zone_public_ipv4" {
  command = plan
  override_data {
    target = data.aws_eip.group["eu-west-1a"]
    values = { public_ip = "198.51.100.11" }
  }
  override_data {
    target = data.aws_eip.group["eu-west-1b"]
    values = { public_ip = "198.51.100.10" }
  }
  expect_failures = [aws_security_group.group]
}

run "group_shape" {
  command = plan
  assert {
    condition = (
      aws_autoscaling_group.group[0].min_size == 2 &&
      aws_autoscaling_group.group[0].max_size == 2 &&
      aws_autoscaling_group.group[0].desired_capacity == 2 &&
      aws_autoscaling_group.group[0].wait_for_capacity_timeout == "0" &&
      aws_autoscaling_group.group[0].enabled_metrics == toset(["GroupInServiceInstances", "GroupDesiredCapacity"]) &&
      aws_autoscaling_group.group[0].metrics_granularity == "1Minute" &&
      aws_autoscaling_group.group[0].health_check_type == "ELB" &&
      aws_autoscaling_group.group[0].health_check_grace_period == 60 &&
      aws_autoscaling_group.group[0].suspended_processes == toset(["AZRebalance"]) &&
      aws_autoscaling_group.group[0].target_group_arns == toset(values(var.group_ingress.target_group_arns)) &&
      aws_autoscaling_group.group[0].launch_template[0].version == "1" &&
      aws_autoscaling_group.group[0].max_instance_lifetime == null &&
      length(aws_autoscaling_group.group[0].instance_refresh) == 0 &&
      length(aws_autoscaling_group.group[0].mixed_instances_policy) == 0 &&
      length(aws_autoscaling_group.group[0].initial_lifecycle_hook) == 1 &&
      one(aws_autoscaling_group.group[0].initial_lifecycle_hook).heartbeat_timeout == 900 &&
      one(aws_autoscaling_group.group[0].initial_lifecycle_hook).default_result == "ABANDON" &&
      one(aws_autoscaling_group.group[0].initial_lifecycle_hook).lifecycle_transition == "autoscaling:EC2_INSTANCE_LAUNCHING"
    )
    error_message = "group capacity, metrics, targets and initial hook must match the launch contract"
  }
  assert {
    condition = (
      aws_launch_template.group[0].image_id == var.group_config.ami_id &&
      aws_launch_template.group[0].block_device_mappings[0].device_name == data.aws_ami.group[0].root_device_name &&
      !data.aws_ami.group[0].most_recent &&
      aws_launch_template.group[0].metadata_options[0].http_tokens == "required" &&
      aws_launch_template.group[0].metadata_options[0].http_put_response_hop_limit == 1 &&
      aws_launch_template.group[0].network_interfaces[0].associate_public_ip_address == "true" &&
      aws_launch_template.group[0].block_device_mappings[0].ebs[0].encrypted == "true" &&
      aws_launch_template.group[0].block_device_mappings[0].ebs[0].delete_on_termination == "true" &&
      aws_launch_template.group[0].block_device_mappings[0].ebs[0].volume_type == "gp3" &&
      aws_launch_template.group[0].block_device_mappings[0].ebs[0].volume_size == 20 &&
      length(aws_instance.host) == 0 && length(aws_eip.host) == 0 &&
      output.instance_id == null && output.eip_public_ip == null
    )
    error_message = "group launches must use pinned images, public IPv4, IMDSv2 and disposable encrypted roots"
  }
  assert {
    condition = try(
      length(aws_ssm_parameter.group_ingress) == 1 &&
      aws_ssm_parameter.group_ingress[0].name == "/carlos/dev/ie/boot/ingress" &&
      output.group_boot_parameters.ingress == aws_ssm_parameter.group_ingress[0].name &&
      aws_ssm_parameter.group_ingress[0].type == "String" &&
      jsondecode(nonsensitive(aws_ssm_parameter.group_ingress[0].value)) == ["198.51.100.10", "198.51.100.11"] &&
    aws_ssm_parameter.group_ingress[0].tags == tomap({ "carlos:deployment" = "dev", "carlos:region" = "ie" }), false)
    error_message = "the group must own boot/ingress as the regional ingress IPv4 JSON array"
  }
  assert {
    condition = (
      aws_sqs_queue.terminations.name == "carlos-dev-ie-group-terminations" &&
      aws_sqs_queue.terminations.message_retention_seconds == 1209600 &&
      aws_sqs_queue.terminations.sqs_managed_sse_enabled &&
      aws_cloudwatch_event_target.terminations.arn == aws_sqs_queue.terminations.arn &&
      aws_cloudwatch_event_target.terminations.rule == aws_cloudwatch_event_rule.terminations.name &&
      jsondecode(aws_cloudwatch_event_rule.terminations.event_pattern).detail.state == ["terminated"] &&
      aws_ssm_parameter.group_queue[0].name == "/carlos/dev/ie/boot/CARLOS_TERMINATION_QUEUE_URL" &&
      output.group_boot_parameters.termination_queue_url == aws_ssm_parameter.group_queue[0].name &&
      nonsensitive(aws_ssm_parameter.group_queue[0].value) == aws_sqs_queue.terminations.id
    )
    error_message = "the group must own its termination queue and regional queue selection"
  }
  assert {
    condition = length(aws_security_group.group[0].ingress) == 4 && alltrue([
      for rule in aws_security_group.group[0].ingress :
      rule.protocol == "tcp" && rule.to_port == rule.from_port &&
      length(rule.ipv6_cidr_blocks) == 0 && contains([80, 443], rule.from_port) &&
      (rule.from_port != 80 || toset(rule.security_groups) == toset([var.group_ingress.nlb_security_group_id]))
      ]) && toset([
      for rule in aws_security_group.group[0].ingress : jsonencode({
        cidr_blocks     = sort(tolist(coalesce(rule.cidr_blocks, [])))
        security_groups = sort(tolist(coalesce(rule.security_groups, [])))
        prefix_list_ids = sort(tolist(coalesce(rule.prefix_list_ids, [])))
        self            = rule.self == true
      }) if rule.from_port == 443
      ]) == toset([
      jsonencode({ cidr_blocks = [], security_groups = [var.group_ingress.nlb_security_group_id], prefix_list_ids = [], self = false }),
      jsonencode({ cidr_blocks = ["0.0.0.0/0"], security_groups = [], prefix_list_ids = [], self = false }),
      jsonencode({ cidr_blocks = ["10.0.0.0/16"], security_groups = [], prefix_list_ids = [], self = false }),
    ])
    error_message = "group HTTP must require the NLB, HTTPS must retain its three exact sources, and no SSH or IPv6 ingress is allowed"
  }
}
run "invalid_group_inputs" {
  command = plan
  variables { box_count = 1.5 }
  expect_failures = [var.box_count]
}
run "invalid_group_subnet_mixture" {
  command = plan
  variables { subnet_id = "subnet-00000000000000001" }
  expect_failures = [aws_iam_role.host]
}
run "invalid_group_console" {
  command = plan
  variables { enable_cost_explorer = true }
  expect_failures = [aws_iam_role.host]
}
run "invalid_group_analytics_prune" {
  command = plan
  variables { enable_analytics_version_prune = true }
  expect_failures = [aws_iam_role.host]
}
run "invalid_group_relay" {
  command = plan
  variables { relay = true }
  expect_failures = [aws_iam_role.host]
}
run "transaction_open" {
  command = plan
  variables { group_transaction_open = true }
  expect_failures = [var.group_transaction_open]
}

run "invalid_zero_count" {
  command = plan
  variables {
    box_count = 0
  }
  expect_failures = [var.box_count]
}

run "invalid_unpinned_template" {
  command = plan
  variables {
    group_launch_template_version = 0
  }
  expect_failures = [var.group_launch_template_version]
}

run "invalid_store_provisioning" {
  command = plan
  variables {
    store_bucket_prefix = "carlos-store-"
  }
  expect_failures = [aws_iam_role.host]
}

run "invalid_store_scanning" {
  command = plan
  variables {
    store_bucket_prefix = "carlos-store-"
    store_scanning      = true
  }
  expect_failures = [aws_iam_role.host]
}

run "invalid_console_mail" {
  command = plan
  variables {
    console_mail_from   = "mail@example.com"
    console_mail_region = "eu-west-1"
  }
  expect_failures = [aws_iam_role.host]
}

run "invalid_ssm_deny_disabled" {
  command = plan
  variables {
    scope_ssm_parameter_reads = false
  }
  expect_failures = [aws_iam_role.host]
}

run "invalid_release_deny_disabled" {
  command = plan
  variables {
    deny_release_key_reads = false
  }
  expect_failures = [aws_iam_role.host]
}

run "invalid_steering_without_names" {
  command = plan
  variables {
    steering_zone_ids = ["ZTESTSTEERING"]
  }
  expect_failures = [aws_iam_role.host]
}

run "invalid_custom_user_data" {
  command = plan
  variables {
    user_data = "#!/bin/sh\ntrue"
  }
  expect_failures = [aws_iam_role.host]
}

run "invalid_fixed_with_group_config" {
  command = plan
  variables {
    mode      = "fixed"
    subnet_id = "subnet-00000000000000001"
  }
  expect_failures = [aws_iam_role.host]
}

run "invalid_duplicate_eip" {
  command = plan
  variables {
    group_zones = { eu-west-1a = { subnet_id = "subnet-00000000000000001", allocation_id = "eipalloc-00000000000000001" }, eu-west-1b = { subnet_id = "subnet-00000000000000002", allocation_id = "eipalloc-00000000000000001" } }
  }
  expect_failures = [var.group_zones]
}

run "wrong_vpc_subnets" {
  command = plan
  override_data {
    target = data.aws_subnets.group
    values = { ids = [] }
  }
  expect_failures = [aws_security_group.group]
}
run "private_subnets" {
  command = plan
  override_data {
    target = data.aws_route_table.group
    values = { routes = [] }
  }
  expect_failures = [aws_security_group.group]
}
run "implicit_main_route_table" {
  command = plan
  override_data {
    target = data.aws_route_tables.group_explicit
    values = { ids = [] }
  }
  override_data {
    target = data.aws_route_table.group_main
    values = { id = "rtb-0000000000000main" }
  }
  assert {
    condition     = alltrue([for table in data.aws_route_table.group : table.route_table_id == "rtb-0000000000000main"])
    error_message = "a subnet with no explicit association must use the VPC's main route table"
  }
}
run "explicit_route_table" {
  command = plan
  override_data {
    target = data.aws_route_tables.group_explicit["eu-west-1a"]
    values = { ids = ["rtb-00000000000000001"] }
  }
  override_data {
    target = data.aws_route_tables.group_explicit["eu-west-1b"]
    values = { ids = [] }
  }
  override_data {
    target = data.aws_route_table.group_main
    values = { id = "rtb-0000000000000main" }
  }
  assert {
    condition     = data.aws_route_table.group["eu-west-1a"].route_table_id == "rtb-00000000000000001" && data.aws_route_table.group["eu-west-1b"].route_table_id == "rtb-0000000000000main"
    error_message = "an explicit subnet association wins over the main route table"
  }
}
run "wrong_vpc_target_group" {
  command = plan
  override_data {
    target = data.aws_lb_target_group.group_http
    values = { vpc_id = "vpc-00000000000000002" }
  }
  expect_failures = [aws_security_group.group]
}
run "new_ingress_owner" {
  command = plan
  variables { group_ingress = null }
  override_module {
    target = module.group_ingress
    outputs = {
      nlb_arn_suffix        = "net/test/1234"
      nlb_security_group_id = "sg-0123456789abcdef0"
      target_group_arns = {
        "80"  = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/test-80/1234"
        "443" = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/test-443/1234"
      }
      public_ips = { eu-west-1a = "198.51.100.10", eu-west-1b = "198.51.100.11" }
    }
  }
  assert {
    condition     = try(jsondecode(nonsensitive(aws_ssm_parameter.group_ingress[0].value)) == ["198.51.100.10", "198.51.100.11"], false) && length(module.group_ingress) == 1 && length(data.aws_lb.group) == 0 && aws_autoscaling_group.group[0].target_group_arns == toset(values(module.group_ingress[0].target_group_arns))
    error_message = "new ingress must have one child owner and attach the group directly"
  }
}

run "group_boot_quotes" {
  command = plan
  override_data {
    target = data.aws_partition.current
    values = { partition = "aws", dns_suffix = "amazonaws.com'$(printf injected)'" }
  }
  override_resource {
    target = aws_sqs_queue.terminations
    values = {
      arn = "arn:aws:sqs:eu-west-1:123456789012:carlos-dev-ie-group-terminations"
      id  = "https://sqs.eu-west-1.amazonaws.com'$(printf injected)'/123456789012/carlos-dev-ie-group-terminations"
    }
  }
  assert {
    condition     = strcontains(local.group_init_script, "TASK 3")
    error_message = "the group template must reserve the boot steps for Task 3"
  }
}

override_data {
  target = data.aws_ami.group
  values = { id = "ami-0123456789abcdef0", root_device_name = "/dev/xvda", root_device_type = "ebs" }
}

run "group_home_placement" {
  command = plan
  variables {
    group_config = {
      deployment                = "dev"
      region                    = "ie"
      placement_region          = ""
      pools                     = ["default"]
      ami_id                    = "ami-0123456789abcdef0"
      release                   = "v0.100.0"
      configuration_kms_key_arn = "arn:aws:kms:eu-west-1:123456789012:key/00000000-0000-0000-0000-000000000001"
    }
  }
  assert {
    condition     = strcontains(local.group_init_script, "CARLOS_PLACEMENT_REGION=''")
    error_message = "group home placement must remain empty beside its canonical region"
  }
}

# Edge PROXY protocol v2 (edge PPv2 spec §8.2): an existing target group may
# preserve client IPs (S0), add PROXY protocol v2 (S1) or replace
# preservation with it (S2). Preservation off with PPv2 off (S3) lets any
# client choose its address and is refused.
run "existing_tg_s0_accepted" {
  command = plan
  override_data {
    target = data.aws_lb_target_group.group_http
    values = { vpc_id = "vpc-0123456789abcdef0", port = 80, protocol = "TCP", target_type = "instance", load_balancer_arns = ["arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/test/1234"], preserve_client_ip = "true", proxy_protocol_v2 = false }
  }
  assert {
    condition     = length(aws_security_group.group) == 1
    error_message = "a target group preserving client IPs must be accepted"
  }
}
run "existing_tg_s1_accepted" {
  command = plan
  override_data {
    target = data.aws_lb_target_group.group_http
    values = { vpc_id = "vpc-0123456789abcdef0", port = 80, protocol = "TCP", target_type = "instance", load_balancer_arns = ["arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/test/1234"], preserve_client_ip = "true", proxy_protocol_v2 = true }
  }
  assert {
    condition     = length(aws_security_group.group) == 1
    error_message = "a target group preserving client IPs and sending PROXY protocol v2 must be accepted"
  }
}
run "existing_tg_s2_accepted" {
  command = plan
  override_data {
    target = data.aws_lb_target_group.group_http
    values = { vpc_id = "vpc-0123456789abcdef0", port = 80, protocol = "TCP", target_type = "instance", load_balancer_arns = ["arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/test/1234"], preserve_client_ip = "false", proxy_protocol_v2 = true }
  }
  override_data {
    target = data.aws_lb_target_group.group_https
    values = { vpc_id = "vpc-0123456789abcdef0", port = 443, protocol = "TCP", target_type = "instance", load_balancer_arns = ["arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/test/1234"], preserve_client_ip = "false", proxy_protocol_v2 = true }
  }
  assert {
    condition     = length(aws_security_group.group) == 1
    error_message = "target groups sending PROXY protocol v2 without preservation must be accepted"
  }
}
run "existing_tg_s3_refused" {
  command = plan
  override_data {
    target = data.aws_lb_target_group.group_https
    values = { vpc_id = "vpc-0123456789abcdef0", port = 443, protocol = "TCP", target_type = "instance", load_balancer_arns = ["arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/test/1234"], preserve_client_ip = "false", proxy_protocol_v2 = false }
  }
  expect_failures = [aws_security_group.group]
}
