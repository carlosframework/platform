module "ingress" {
  source           = "../.."
  expected_targets = length(var.target_ids)
  name             = var.name
  vpc_id           = var.vpc_id
  zones            = var.zones
  target_vpc_cidrs = var.target_vpc_cidrs
}

data "aws_instance" "target" {
  for_each    = var.target_ids
  instance_id = each.value
}

locals {
  attachments = { for pair in setproduct(toset(["80", "443"]), var.target_ids) : "${pair[0]}/${pair[1]}" => {
    port = pair[0]
    id   = pair[1]
  } }
}

resource "aws_lb_target_group_attachment" "fixed" {
  for_each         = local.attachments
  target_group_arn = module.ingress.target_group_arns[each.value.port]
  target_id        = each.value.id
  port             = tonumber(each.value.port)
  lifecycle {
    precondition {
      condition     = length(setsubtract(toset([for instance in data.aws_instance.target : instance.availability_zone]), toset(keys(var.zones)))) == 0
      error_message = "target instance availability zone is not covered by the load balancer"
    }
  }
}
