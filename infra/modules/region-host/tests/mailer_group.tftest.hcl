# The box-local mailer's region parameters for a group box (platform mail
# submission plan, Task 8). The fixtures are group.tftest.hcl's, copied so
# these runs do not depend on that file's earlier runs.
mock_provider "aws" {
  mock_resource "aws_launch_template" { defaults = { id = "lt-0123456789abcdef0" } }
  mock_resource "aws_security_group" { defaults = { id = "sg-0123456789abcdef1" } }
}
override_data {
  target = data.aws_region.current
  values = { region = "eu-west-1" }
}
override_data {
  target = data.aws_ami.group
  values = { root_device_type = "ebs", root_device_name = "/dev/xvda", most_recent = false, architecture = "arm64" }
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

# The box-local mailer's two AWS regions reach a group box's host.env as
# region parameters (platform mail submission plan, Task 8), so a box the
# group launches has them before an operator arms its key.
run "group_host_env_has_mail_region" {
  command = plan
  variables {
    mailer = {
      ses_region               = "eu-west-1"
      ses_account_id           = "123456789012"
      deployment_bucket_region = "us-east-1"
    }
  }
  assert {
    condition     = aws_ssm_parameter.group_mail_region[0].name == "/carlos/dev/ie/CARLOS_MAIL_REGION" && aws_ssm_parameter.group_mail_region[0].value == "eu-west-1"
    error_message = "CARLOS_MAIL_REGION is the region parameter, set to ses_region"
  }
  assert {
    condition     = aws_ssm_parameter.group_deployment_region[0].name == "/carlos/dev/ie/CARLOS_DEPLOYMENT_REGION" && aws_ssm_parameter.group_deployment_region[0].value == "us-east-1"
    error_message = "CARLOS_DEPLOYMENT_REGION is the region parameter, set to deployment_bucket_region"
  }
}

run "group_without_mailer_has_no_mail_region" {
  command = plan
  assert {
    condition     = length(aws_ssm_parameter.group_mail_region) == 0 && length(aws_ssm_parameter.group_deployment_region) == 0
    error_message = "mailer unset: no mailer parameters"
  }
}
