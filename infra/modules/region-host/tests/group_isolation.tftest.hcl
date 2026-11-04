mock_provider "aws" {
  mock_data "aws_region" { defaults = { region = "eu-west-1" } }
  mock_data "aws_caller_identity" { defaults = { account_id = "123456789012" } }
  mock_data "aws_vpcs" { defaults = { ids = ["vpc-0123456789abcdef0"] } }
  mock_resource "aws_sqs_queue" { defaults = { arn = "arn:aws:sqs:eu-west-1:123456789012:carlos-dev-fixed-terminations", id = "https://sqs.eu-west-1.amazonaws.com/123456789012/carlos-dev-fixed-terminations" } }

  mock_resource "aws_launch_template" { defaults = { id = "lt-0123456789abcdef0" } }
  mock_resource "aws_security_group" { defaults = { id = "sg-0123456789abcdef1" } }
}
override_data {
  target = module.group.data.aws_region.current
  values = { region = "eu-west-1" }
}
override_data {
  target = module.group.data.aws_partition.current
  values = { partition = "aws", dns_suffix = "amazonaws.com" }
}
override_data {
  target = module.group.data.aws_caller_identity.current
  values = { account_id = "123456789012" }
}
override_data {
  target = module.group.data.aws_vpc.host
  values = { cidr_block = "10.0.0.0/16", cidr_block_associations = [] }
}
override_data {
  target = module.group.data.aws_subnets.group
  values = { ids = ["subnet-00000000000000001", "subnet-00000000000000002"] }
}
override_data {
  target = module.group.data.aws_route_table.group
  values = { routes = [{ cidr_block = "0.0.0.0/0", gateway_id = "igw-0123456789abcdef0", carrier_gateway_id = "", core_network_arn = "", destination_prefix_list_id = "", egress_only_gateway_id = "", instance_id = "", ipv6_cidr_block = "", local_gateway_id = "", nat_gateway_id = "", network_interface_id = "", odb_network_arn = "", transit_gateway_id = "", vpc_endpoint_id = "", vpc_peering_connection_id = "" }] }
}
override_data {
  target = module.group.data.aws_lb.group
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
  target = module.group.data.aws_lb_target_group.group_http
  values = { vpc_id = "vpc-0123456789abcdef0", port = 80, protocol = "TCP", target_type = "instance", load_balancer_arns = ["arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/test/1234"], preserve_client_ip = "true" }
}
override_data {
  target = module.group.data.aws_lb_target_group.group_https
  values = { vpc_id = "vpc-0123456789abcdef0", port = 443, protocol = "TCP", target_type = "instance", load_balancer_arns = ["arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/test/1234"], preserve_client_ip = "true" }
}
override_data {
  target = module.group.data.aws_eip.group["eu-west-1a"]
  values = { public_ip = "198.51.100.10" }
}
override_data {
  target = module.group.data.aws_eip.group["eu-west-1b"]
  values = { public_ip = "198.51.100.11" }
}
override_resource {
  target = module.group.aws_sqs_queue.terminations
  values = { arn = "arn:aws:sqs:eu-west-1:123456789012:carlos-dev-ie-group-terminations", id = "https://sqs.eu-west-1.amazonaws.com/123456789012/carlos-dev-ie-group-terminations" }
}
override_resource {
  target = module.group.aws_cloudwatch_event_rule.terminations
  values = { arn = "arn:aws:events:eu-west-1:123456789012:rule/carlos-dev-ie-group-terminations" }
}
override_resource {
  target = module.group.aws_iam_role.host
  values = { id = "carlos-dev-ie-group", arn = "arn:aws:iam::123456789012:role/carlos-dev-ie-group" }
}

run "fixed_and_group_are_distinct" {
  command = plan
  module { source = "./tests/fixed-and-group" }
  assert {
    condition = (
      module.fixed.instance_id != null && module.group.instance_id == null &&
      module.fixed.group_name == null && module.group.group_name == "carlos-dev-ie-group" &&
      module.fixed.role_name == "carlos-dev-fixed" && module.group.role_name == "carlos-dev-ie-group" &&
      module.fixed.termination_queue_url == "https://sqs.eu-west-1.amazonaws.com/123456789012/carlos-dev-fixed-terminations" &&
      module.group.termination_queue_url == "https://sqs.eu-west-1.amazonaws.com/123456789012/carlos-dev-ie-group-terminations"
    )
    error_message = "fixed hosts and groups must have separate identities, roles and termination queues"
  }
}

override_data {
  target = module.group.data.aws_ami.group
  values = { id = "ami-0123456789abcdef0", root_device_name = "/dev/xvda", root_device_type = "ebs" }
}
