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
  values = { account_id = "640012953448" }
}
override_data {
  target = data.aws_vpc.host
  values = { cidr_block = "10.0.0.0/16", cidr_block_associations = [] }
}
override_data {
  target = data.aws_subnets.group
  values = { ids = ["subnet-0502e41d505e0450f", "subnet-0975dda9ac0e65347"] }
}
override_data {
  target = data.aws_route_table.group
  values = { routes = [{ cidr_block = "0.0.0.0/0", gateway_id = "igw-0123456789abcdef0", carrier_gateway_id = "", core_network_arn = "", destination_prefix_list_id = "", egress_only_gateway_id = "", instance_id = "", ipv6_cidr_block = "", local_gateway_id = "", nat_gateway_id = "", network_interface_id = "", odb_network_arn = "", transit_gateway_id = "", vpc_endpoint_id = "", vpc_peering_connection_id = "" }] }
}
override_data {
  target = data.aws_lb.group
  values = {
    vpc_id                           = "vpc-02212d67a9fca3b20"
    internal                         = false
    load_balancer_type               = "network"
    ip_address_type                  = "ipv4"
    enable_cross_zone_load_balancing = true
    security_groups                  = ["sg-075e6d9267b33ecad"]
    subnet_mapping = [
      { subnet_id = "subnet-0502e41d505e0450f", allocation_id = "eipalloc-08e89e7941e0a208f", ipv6_address = "", outpost_id = "", private_ipv4_address = "" },
      { subnet_id = "subnet-0975dda9ac0e65347", allocation_id = "eipalloc-0ed8f1f952b0fd2d2", ipv6_address = "", outpost_id = "", private_ipv4_address = "" }
    ]
  }
}
override_data {
  target = data.aws_lb_target_group.group_http
  values = { vpc_id = "vpc-02212d67a9fca3b20", port = 80, protocol = "TCP", target_type = "instance", load_balancer_arns = ["arn:aws:elasticloadbalancing:eu-west-1:640012953448:loadbalancer/net/carlos-dev-ie-nlb/45da5de177dd7c19"], preserve_client_ip = "true" }
}
override_data {
  target = data.aws_lb_target_group.group_https
  values = { vpc_id = "vpc-02212d67a9fca3b20", port = 443, protocol = "TCP", target_type = "instance", load_balancer_arns = ["arn:aws:elasticloadbalancing:eu-west-1:640012953448:loadbalancer/net/carlos-dev-ie-nlb/45da5de177dd7c19"], preserve_client_ip = "true" }
}
override_data {
  target = data.aws_eip.group["eu-west-1a"]
  values = { public_ip = "54.77.110.223" }
}
override_data {
  target = data.aws_eip.group["eu-west-1c"]
  values = { public_ip = "18.203.21.74" }
}
override_resource {
  target = aws_sqs_queue.terminations
  values = { arn = "arn:aws:sqs:eu-west-1:640012953448:carlos-dev-ie-group-terminations", id = "https://sqs.eu-west-1.amazonaws.com/640012953448/carlos-dev-ie-group-terminations" }
}
override_resource {
  target = aws_cloudwatch_event_rule.terminations
  values = { arn = "arn:aws:events:eu-west-1:640012953448:rule/carlos-dev-ie-group-terminations" }
}
override_resource {
  target = aws_iam_role.host
  values = { id = "carlos-dev-ie-group", arn = "arn:aws:iam::640012953448:role/carlos-dev-ie-group" }
}
override_resource {
  target = aws_sns_topic.alerts
  values = { arn = "arn:aws:sns:eu-west-1:640012953448:carlos-dev-ie-group-alerts" }
}
override_data {
  target = data.aws_ami.group
  values = { id = "ami-020434b3e0470d552", root_device_name = "/dev/xvda", root_device_type = "ebs" }
}
variables {
  mode                  = "group"
  box_count             = 2
  name                  = "carlos-dev-ie-group"
  sg_description        = "carlos dev IE group (P3b-1, disposable)"
  iam_name              = "carlos-dev-ie-group"
  instance_type         = "t4g.micro"
  root_volume_size      = 20
  user_data             = ""
  ssm_parameter_arn     = ""
  vpc_id                = "vpc-02212d67a9fca3b20"
  deployment_bucket_arn = "arn:aws:s3:::carlos-dev-640012953448"
  data_bucket_arn       = "arn:aws:s3:::carlos-dev-ie-640012953448"
  alerts_email          = "paul@rslw.com"
  group_config = {
    deployment                = "dev"
    region                    = "ie"
    placement_region          = ""
    pools                     = ["hapair"]
    ami_id                    = "ami-020434b3e0470d552"
    release                   = "v0.34.2"
    configuration_kms_key_arn = "arn:aws:kms:eu-west-1:640012953448:key/67c17304-3f76-4ad6-94a1-5b6e174c73cd"
  }
  group_zones = {
    "eu-west-1a" = { subnet_id = "subnet-0502e41d505e0450f", allocation_id = "eipalloc-08e89e7941e0a208f" }
    "eu-west-1c" = { subnet_id = "subnet-0975dda9ac0e65347", allocation_id = "eipalloc-0ed8f1f952b0fd2d2" }
  }
  group_ingress = {
    nlb_arn               = "arn:aws:elasticloadbalancing:eu-west-1:640012953448:loadbalancer/net/carlos-dev-ie-nlb/45da5de177dd7c19"
    nlb_security_group_id = "sg-075e6d9267b33ecad"
    target_group_arns = {
      "80"  = "arn:aws:elasticloadbalancing:eu-west-1:640012953448:targetgroup/carlos-dev-ie-nlb-80/2f5186277337ce74"
      "443" = "arn:aws:elasticloadbalancing:eu-west-1:640012953448:targetgroup/carlos-dev-ie-nlb-443/c33262405df2e5df"
    }
    public_ips = { "eu-west-1a" = "54.77.110.223", "eu-west-1c" = "18.203.21.74" }
  }
}

run "real_dev_user_data" {
  command = plan
  assert {
    condition = (
      strcontains(local.group_init_script, "https://s3.$AWS_REGION.amazonaws.com/amazon-ssm-$AWS_REGION/latest/debian_arm64/amazon-ssm-agent.deb") &&
      strcontains(local.group_init_script, "dpkg -i /var/lib/carlos-group-boot/amazon-ssm-agent.deb") &&
      strcontains(local.group_init_script, "systemctl enable --now amazon-ssm-agent") &&
      strcontains(local.group_init_script, "systemctl is-active --quiet amazon-ssm-agent") &&
      can(regex("(?s)50-group[.]conf.*Restart=no.*nft list table inet carlos_group_imds.*dpkg -i.*systemctl enable --now amazon-ssm-agent.*# fetch verified bootstrap.*systemctl start carlos-edge.service", local.group_init_script))
    )
    error_message = "group boot must install and start SSM after the restart guard and metadata fence, before verified bootstrap and edge startup"
  }
  assert {
    condition     = length(aws_launch_template.group[0].user_data) <= 13107
    error_message = "the encoded group user data must stay within 13107 characters"
  }
  assert {
    condition = aws_launch_template.group[0].user_data == base64gzip(templatefile("${path.module}/group-init.sh.tftpl", {
      config = { for key, value in {
        CARLOS_DEPLOYMENT            = var.group_config.deployment
        CARLOS_DEPLOYMENT_BUCKET     = trimprefix(var.deployment_bucket_arn, "arn:${data.aws_partition.current[0].partition}:s3:::")
        CARLOS_REGION                = var.group_config.region
        CARLOS_PLACEMENT_REGION      = var.group_config.placement_region
        AWS_REGION                   = data.aws_region.current.region
        CARLOS_POOLS                 = join(",", sort(tolist(var.group_config.pools)))
        CARLOS_BOOTSTRAP_OBJECT_KEY  = "${local.group_ssm_path}/boot/bootstrap-object"
        CARLOS_BOOTSTRAP_HASH_KEY    = "${local.group_ssm_path}/boot/bootstrap-sha256"
        CARLOS_INGRESS_KEY           = "${local.group_ssm_path}/boot/ingress"
        CARLOS_GROUP_DATA_BUCKET     = trimprefix(var.data_bucket_arn, "arn:${data.aws_partition.current[0].partition}:s3:::")
        CARLOS_GROUP_ACCOUNT         = data.aws_caller_identity.current.account_id
        CARLOS_GROUP_NAME            = var.name
        CARLOS_LAUNCH_HOOK_NAME      = local.group_hook_name
        CARLOS_TERMINATION_QUEUE_URL = aws_sqs_queue.terminations.id
        CARLOS_RELEASE               = var.group_config.release
      } : key => "'${replace(value, "'", "'\"'\"'")}'" }
    }))
    error_message = "the launch template user data must be the gzip of the rendered group init template"
  }
  assert {
    condition     = local.group_user_data == base64gzip(local.group_init_script)
    error_message = "the group user data must be the gzip of the plain group init script"
  }
}

run "oversize_user_data" {
  command = plan
  variables {
    group_config = {
      deployment                = "dev"
      region                    = "ie"
      placement_region          = ""
      pools                     = ["hapair"]
      ami_id                    = "ami-020434b3e0470d552"
      release                   = "v0.34.2-${join("", [for index in range(1024) : sha256(tostring(index))])}"
      configuration_kms_key_arn = "arn:aws:kms:eu-west-1:640012953448:key/67c17304-3f76-4ad6-94a1-5b6e174c73cd"
    }
  }
  # OpenTofu expect_failures targets the resource, not an individual lifecycle
  # precondition. Both LT preconditions share this address; the queue mock above
  # matches the derived URL so this run exercises the size refusal.
  expect_failures = [aws_launch_template.group]
}

run "queue_url_mismatch" {
  command = plan
  override_resource {
    target = aws_sqs_queue.terminations
    values = { arn = "arn:aws:sqs:eu-west-1:640012953448:carlos-dev-ie-group-terminations", id = "https://sqs.eu-west-1.amazonaws.com/640012953448/another-queue" }
  }
  # OpenTofu cannot select one of this resource's two preconditions. The normal
  # dev payload stays below the size cap so this run exercises the URL refusal.
  expect_failures = [aws_launch_template.group]
}
