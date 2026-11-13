data "aws_partition" "current" {
  count = var.mode == "group" ? 1 : 0
}

data "aws_ami" "group" {
  count       = var.mode == "group" ? 1 : 0
  most_recent = false
  filter {
    name   = "image-id"
    values = [var.group_config.ami_id]
  }
  filter {
    name   = "architecture"
    values = ["arm64"]
  }
}

locals {
  group_enabled = var.mode == "group"
  group_tags = local.group_enabled ? {
    "carlos:deployment" = var.group_config.deployment
    "carlos:region"     = var.group_config.region
  } : {}
  group_hook_name = "carlos-initial-launch"
  group_vpc_cidrs = toset(concat([data.aws_vpc.host.cidr_block], [for association in data.aws_vpc.host.cidr_block_associations : association.cidr_block]))
  group_ingress = !local.group_enabled ? null : var.group_ingress != null ? var.group_ingress : {
    nlb_arn               = "arn:${data.aws_partition.current[0].partition}:elasticloadbalancing:${data.aws_region.current.region}:${data.aws_caller_identity.current.account_id}:loadbalancer/${module.group_ingress[0].nlb_arn_suffix}"
    nlb_security_group_id = module.group_ingress[0].nlb_security_group_id
    target_group_arns     = module.group_ingress[0].target_group_arns
    public_ips            = module.group_ingress[0].public_ips
  }
  group_termination_queue_url = local.group_enabled ? "https://sqs.${data.aws_region.current.region}.${data.aws_partition.current[0].dns_suffix}/${data.aws_caller_identity.current.account_id}/${aws_sqs_queue.terminations.name}" : null
  group_init_script = local.group_enabled ? templatefile("${path.module}/group-init.sh.tftpl", {
    # POSIX single-quote escaping keeps even provider-computed values inert.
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
      CARLOS_TERMINATION_QUEUE_URL = local.group_termination_queue_url
      CARLOS_RELEASE               = var.group_config.release
    } : key => "'${replace(value, "'", "'\"'\"'")}'" }
  }) : null
  group_user_data = local.group_enabled ? base64gzip(local.group_init_script) : null
}

# A caller reusing P3a ingress passes its outputs. Only a new region owns a child.
module "group_ingress" {
  count            = local.group_enabled && var.group_ingress == null ? 1 : 0
  source           = "./ingress"
  name             = var.name
  vpc_id           = var.vpc_id
  zones            = var.group_zones
  target_vpc_cidrs = local.group_vpc_cidrs
  expected_targets = var.box_count
}

data "aws_subnets" "group" {
  for_each = local.group_enabled ? var.group_zones : {}
  filter {
    name   = "subnet-id"
    values = [each.value.subnet_id]
  }
  filter {
    name   = "vpc-id"
    values = [var.vpc_id]
  }
  filter {
    name   = "availability-zone"
    values = [each.key]
  }
}

# A subnet with no explicit route table association (every default-VPC
# subnet) uses the VPC's main table, which a subnet-id lookup never finds.
data "aws_route_tables" "group_explicit" {
  for_each = local.group_enabled ? var.group_zones : {}
  vpc_id   = var.vpc_id
  filter {
    name   = "association.subnet-id"
    values = [each.value.subnet_id]
  }
}

data "aws_route_table" "group_main" {
  count  = local.group_enabled ? 1 : 0
  vpc_id = var.vpc_id
  filter {
    name   = "association.main"
    values = ["true"]
  }
}

data "aws_route_table" "group" {
  for_each       = local.group_enabled ? var.group_zones : {}
  route_table_id = length(data.aws_route_tables.group_explicit[each.key].ids) > 0 ? data.aws_route_tables.group_explicit[each.key].ids[0] : data.aws_route_table.group_main[0].id
}

data "aws_lb" "group" {
  count = local.group_enabled && var.group_ingress != null ? 1 : 0
  arn   = var.group_ingress.nlb_arn
}

data "aws_lb_target_group" "group_http" {
  count = local.group_enabled && var.group_ingress != null ? 1 : 0
  arn   = var.group_ingress.target_group_arns["80"]
}

data "aws_lb_target_group" "group_https" {
  count = local.group_enabled && var.group_ingress != null ? 1 : 0
  arn   = var.group_ingress.target_group_arns["443"]
}

data "aws_eip" "group" {
  for_each = local.group_enabled && var.group_ingress != null ? var.group_zones : {}
  id       = each.value.allocation_id
}

resource "aws_security_group" "group" {
  count       = local.group_enabled ? 1 : 0
  name        = var.name
  description = var.sg_description
  vpc_id      = var.vpc_id
  dynamic "ingress" {
    for_each = toset([80, 443])
    content {
      ipv6_cidr_blocks = []
      from_port        = ingress.value
      to_port          = ingress.value
      protocol         = "tcp"
      security_groups  = [local.group_ingress.nlb_security_group_id]
    }
  }
  ingress {
    ipv6_cidr_blocks = []
    from_port        = 443
    to_port          = 443
    protocol         = "tcp"
    cidr_blocks      = ["0.0.0.0/0"]
  }
  ingress {
    ipv6_cidr_blocks = []
    from_port        = 443
    to_port          = 443
    protocol         = "tcp"
    cidr_blocks      = local.group_vpc_cidrs
  }
  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }
  lifecycle {
    precondition {
      condition     = alltrue([for az, zone in var.group_zones : contains(data.aws_subnets.group[az].ids, zone.subnet_id)])
      error_message = "each group subnet must belong to its named zone and VPC"
    }
    precondition {
      condition     = alltrue([for table in data.aws_route_table.group : anytrue([for route in table.routes : route.cidr_block == "0.0.0.0/0" && startswith(route.gateway_id, "igw-")])])
      error_message = "each group subnet must have a public route through an internet gateway"
    }
    precondition {
      condition = var.group_ingress == null ? true : (
        data.aws_lb.group[0].vpc_id == var.vpc_id && !data.aws_lb.group[0].internal &&
        data.aws_lb.group[0].load_balancer_type == "network" && data.aws_lb.group[0].ip_address_type == "ipv4" &&
        data.aws_lb.group[0].enable_cross_zone_load_balancing &&
        data.aws_lb.group[0].security_groups == toset([var.group_ingress.nlb_security_group_id]) &&
        { for zone in data.aws_lb.group[0].subnet_mapping : zone.subnet_id => zone.allocation_id } == { for zone in var.group_zones : zone.subnet_id => zone.allocation_id } &&
        alltrue([for az, eip in data.aws_eip.group : eip.public_ip == var.group_ingress.public_ips[az]])
      )
      error_message = "existing ingress must match the group VPC, enabled zones, EIPs and NLB security group"
    }
    precondition {
      condition = var.group_ingress == null ? true : alltrue([for port, tg in { "80" = data.aws_lb_target_group.group_http[0], "443" = data.aws_lb_target_group.group_https[0] } :
        tg.vpc_id == var.vpc_id && tg.port == tonumber(port) && tg.protocol == "TCP" && tg.target_type == "instance" && (tg.preserve_client_ip == "true" || tg.proxy_protocol_v2) && tg.load_balancer_arns == toset([var.group_ingress.nlb_arn])
      ])
      error_message = "existing target groups must preserve client IPs or send PROXY protocol v2, and serve TCP 80 and 443 in the group VPC through the selected NLB"
    }
  }
}

resource "aws_launch_template" "group" {
  count           = local.group_enabled ? 1 : 0
  name            = var.name
  image_id        = var.group_config.ami_id
  instance_type   = var.instance_type
  default_version = 1
  iam_instance_profile {
    name = aws_iam_instance_profile.host.name
  }
  network_interfaces {
    associate_public_ip_address = true
    delete_on_termination       = true
    security_groups             = [aws_security_group.group[0].id]
  }
  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }
  block_device_mappings {
    device_name = data.aws_ami.group[0].root_device_name
    ebs {
      volume_size           = var.root_volume_size
      volume_type           = "gp3"
      encrypted             = true
      delete_on_termination = true
    }
  }
  user_data = local.group_user_data
  tags      = local.group_tags
  lifecycle {
    precondition {
      condition     = aws_sqs_queue.terminations.id == local.group_termination_queue_url
      error_message = "the group must own its termination queue and regional queue selection"
    }
    precondition {
      condition     = length(local.group_user_data) <= floor(16384 * 0.8)
      error_message = "encoded user data length exceeds floor(16384 * 0.8) = 13107 bytes"
    }
    precondition {
      condition     = data.aws_ami.group[0].root_device_type == "ebs" && can(regex("^/dev/[a-zA-Z0-9]+$", data.aws_ami.group[0].root_device_name))
      error_message = "the pinned group AMI must have an EBS root device"
    }
  }
}

resource "aws_autoscaling_group" "group" {
  count                     = local.group_enabled ? 1 : 0
  name                      = var.name
  min_size                  = var.box_count
  max_size                  = var.box_count
  desired_capacity          = var.box_count
  wait_for_capacity_timeout = "0"
  vpc_zone_identifier       = [for zone in var.group_zones : zone.subnet_id]
  target_group_arns         = values(local.group_ingress.target_group_arns)
  health_check_type         = "ELB"
  health_check_grace_period = 60
  suspended_processes       = ["AZRebalance"]
  enabled_metrics           = ["GroupInServiceInstances", "GroupDesiredCapacity"]
  metrics_granularity       = "1Minute"
  launch_template {
    id      = aws_launch_template.group[0].id
    version = tostring(var.group_launch_template_version)
  }
  initial_lifecycle_hook {
    name                 = local.group_hook_name
    lifecycle_transition = "autoscaling:EC2_INSTANCE_LAUNCHING"
    heartbeat_timeout    = 900
    default_result       = "ABANDON"
  }
  dynamic "tag" {
    for_each = merge(local.group_tags, { Name = var.name })
    content {
      key                 = tag.key
      value               = tag.value
      propagate_at_launch = true
    }
  }
  # The first launch must have its policy, queue selection and rule already.
  depends_on = [
    aws_iam_role_policy.group, aws_iam_role_policy.host_buckets,
    aws_iam_role_policy.host_ssm_parameter_scope, aws_iam_role_policy.host_release_key_deny,
    aws_iam_role_policy.host_route53, aws_iam_role_policy.host_steering,
    aws_iam_role_policy.host_metrics, aws_iam_role_policy.host_terminations,
    aws_iam_role_policy_attachment.host_ssm, aws_sqs_queue_policy.terminations,
    aws_cloudwatch_event_target.terminations, aws_ssm_parameter.group_queue, aws_ssm_parameter.group_ingress,
  ]
}

resource "aws_ssm_parameter" "group_queue" {
  count = local.group_enabled ? 1 : 0
  name  = "${local.group_ssm_path}/boot/CARLOS_TERMINATION_QUEUE_URL"
  type  = "String"
  value = aws_sqs_queue.terminations.id
  tags  = local.group_tags
}

resource "aws_ssm_parameter" "group_ingress" {
  count = local.group_enabled ? 1 : 0
  name  = "${local.group_ssm_path}/boot/ingress"
  type  = "String"
  value = jsonencode(values(local.group_ingress.public_ips))
  tags  = local.group_tags
}

# Only these fixed resources need addresses changed to support mode selection.
moved {
  from = aws_instance.host
  to   = aws_instance.host[0]
}
moved {
  from = aws_eip.host
  to   = aws_eip.host[0]
}
moved {
  from = aws_security_group.host
  to   = aws_security_group.host[0]
}
moved {
  from = data.aws_ami.debian_arm64
  to   = data.aws_ami.debian_arm64[0]
}
