mock_provider "aws" {
  mock_resource "aws_lb" {
    defaults = {
      arn        = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/shop-probe/0123456789abcdef"
      arn_suffix = "net/shop-probe/0123456789abcdef"
    }
  }
  mock_resource "aws_lb_target_group" {
    defaults = {
      arn        = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/shop-probe/0123456789abcdef"
      arn_suffix = "targetgroup/shop-probe/0123456789abcdef"
    }
  }
  mock_resource "aws_security_group" {
    defaults = { id = "sg-0123456789abcdef0" }
  }
  mock_data "aws_vpc" {
    defaults = {
      cidr_block              = "10.0.0.0/16"
      cidr_block_associations = [{ cidr_block = "10.0.0.0/16", association_id = "vpc-cidr-assoc-0123456789abcdef0", state = "associated" }]
    }
  }
  mock_data "aws_subnets" {
    defaults = { ids = ["subnet-0123456789abcdef0", "subnet-0123456789abcdef1"] }
  }
  mock_data "aws_instance" {
    defaults = { availability_zone = "eu-west-1a" }
  }
}
variables {
  name             = "shop-probe"
  vpc_id           = "vpc-0123456789abcdef0"
  target_vpc_cidrs = ["10.0.0.0/16"]
  zones = {
    eu-west-1a = { subnet_id = "subnet-0123456789abcdef0", allocation_id = null }
    eu-west-1b = { subnet_id = "subnet-0123456789abcdef1", allocation_id = null }
  }
  target_ids = ["i-0123456789abcdef0", "i-0123456789abcdef1"]
}
run "literal_targets" {
  command = plan
  assert {
    condition = length(aws_lb_target_group_attachment.fixed) == 4 && alltrue([
      for attachment in aws_lb_target_group_attachment.fixed :
      contains(var.target_ids, attachment.target_id) && contains([80, 443], attachment.port)
    ])
    error_message = "both fixed targets must be attached to both target groups"
  }
  assert {
    condition     = toset([for instance in data.aws_instance.target : instance.instance_id]) == toset(var.target_ids)
    error_message = "instance lookups must use literal target IDs"
  }
}
run "out_of_zone_target_refused" {
  command = plan
  override_data {
    target = data.aws_instance.target
    values = { availability_zone = "eu-west-1c" }
  }
  expect_failures = [aws_lb_target_group_attachment.fixed]
}
