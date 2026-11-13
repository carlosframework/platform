data "aws_vpc" "target" {
  id = var.vpc_id
}

data "aws_subnets" "zone" {
  for_each = var.zones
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

data "aws_eip" "existing" {
  for_each = { for az, zone in var.zones : az => zone if zone.allocation_id != null }
  id       = each.value.allocation_id
}

resource "aws_eip" "public" {
  for_each = { for az, zone in var.zones : az => zone if zone.allocation_id == null }
  domain   = "vpc"
  tags     = { Name = "${var.name}-${each.key}" }
  lifecycle {
    prevent_destroy = true
  }
}

resource "aws_security_group" "nlb" {
  name   = "${var.name}-nlb"
  vpc_id = var.vpc_id
  dynamic "ingress" {
    for_each = toset([80, 443])
    content {
      ipv6_cidr_blocks = []
      prefix_list_ids  = []
      security_groups  = []
      self             = false
      protocol         = "tcp"
      from_port        = ingress.value
      to_port          = ingress.value
      cidr_blocks      = ["0.0.0.0/0"]
    }
  }
  dynamic "egress" {
    for_each = toset([80, 443])
    content {
      ipv6_cidr_blocks = []
      prefix_list_ids  = []
      security_groups  = []
      self             = false
      protocol         = "tcp"
      from_port        = egress.value
      to_port          = egress.value
      cidr_blocks      = var.target_vpc_cidrs
    }
  }
  lifecycle {
    precondition {
      condition = var.target_vpc_cidrs == toset(concat(
        [data.aws_vpc.target.cidr_block],
        [for association in data.aws_vpc.target.cidr_block_associations : association.cidr_block]
      ))
      error_message = "target_vpc_cidrs must match the target VPC"
    }
  }
}

resource "aws_lb" "nlb" {
  name                             = var.name
  internal                         = false
  load_balancer_type               = "network"
  ip_address_type                  = "ipv4"
  enable_cross_zone_load_balancing = true
  security_groups                  = [aws_security_group.nlb.id]
  dynamic "subnet_mapping" {
    for_each = var.zones
    content {
      subnet_id     = subnet_mapping.value.subnet_id
      allocation_id = subnet_mapping.value.allocation_id != null ? subnet_mapping.value.allocation_id : aws_eip.public[subnet_mapping.key].id
    }
  }
  lifecycle {
    precondition {
      condition     = alltrue([for az, zone in var.zones : contains(data.aws_subnets.zone[az].ids, zone.subnet_id)])
      error_message = "each subnet must belong to its named availability zone and the target VPC"
    }
  }
}

resource "aws_lb_target_group" "target" {
  for_each             = toset(["80", "443"])
  name                 = "${var.name}-${each.key}"
  port                 = tonumber(each.key)
  protocol             = "TCP"
  target_type          = "instance"
  vpc_id               = var.vpc_id
  preserve_client_ip   = var.preserve_client_ip[each.key]
  proxy_protocol_v2    = var.proxy_protocol_v2[each.key]
  deregistration_delay = 30
  health_check {
    enabled             = true
    protocol            = "HTTP"
    port                = "80"
    path                = "/.carlos/lb-health"
    interval            = 10
    healthy_threshold   = 2
    unhealthy_threshold = 2
    matcher             = "200"
  }
  # W6 ingress drain (fixed-edge ingress drain spec §8): an unhealthy target
  # keeps its open connections, refusing new ones, for 180 s instead of
  # being reset at the unhealthy mark. A box draining itself out fails its
  # health check on purpose and still has requests in flight; 180 s covers
  # the drain's 90 s cap, 10 s settle and 30 s connection wait with 50 s to
  # spare. The interval can be set only with termination off.
  target_health_state {
    enable_unhealthy_connection_termination = false
    unhealthy_draining_interval             = 180
  }
  # Edge PPv2 spec §8.1: the trust alarm watches for PPv2 turned off behind
  # an armed edge, so no target group gets PPv2 without it.
  lifecycle {
    precondition {
      condition     = !var.proxy_protocol_v2[each.key] || var.proxy_trust_alarm != null
      error_message = "set proxy_trust_alarm before a target group sends PROXY protocol v2"
    }
  }
}

resource "aws_lb_listener" "tcp" {
  for_each          = aws_lb_target_group.target
  load_balancer_arn = aws_lb.nlb.arn
  port              = tonumber(each.key)
  protocol          = "TCP"
  default_action {
    type             = "forward"
    target_group_arn = each.value.arn
  }
}

# The NLB's node addresses, one interface per enabled zone. The edge trusts a
# PROXY protocol header only from these peers (CARLOS_INGRESS_PROXY_SOURCES).
data "aws_network_interface" "node" {
  for_each = var.zones
  filter {
    name   = "description"
    values = ["ELB ${aws_lb.nlb.arn_suffix}"]
  }
  filter {
    name   = "subnet-id"
    values = [each.value.subnet_id]
  }
}
