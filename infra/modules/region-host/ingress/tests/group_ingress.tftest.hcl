mock_provider "aws" {
  mock_data "aws_region" { defaults = { region = "eu-west-1" } }
  mock_data "aws_subnets" {
    defaults = { ids = ["subnet-0123456789abcdef0", "subnet-0123456789abcdef1"] }
  }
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
  mock_data "aws_eip" {
    defaults = { public_ip = "192.0.2.10" }
  }
}

variables {
  expected_targets = 2
  name             = "shop-probe"
  vpc_id           = "vpc-0123456789abcdef0"
  target_vpc_cidrs = ["10.0.0.0/16"]
  zones = {
    eu-west-1a = { subnet_id = "subnet-0123456789abcdef0", allocation_id = null }
    eu-west-1b = { subnet_id = "subnet-0123456789abcdef1", allocation_id = null }
  }
}

run "nlb_contract" {
  command = plan
  assert {
    condition = alltrue([for az, subnet in data.aws_subnets.zone :
      { for filter in subnet.filter : filter.name => toset(filter.values) } == {
        subnet-id         = toset([var.zones[az].subnet_id])
        vpc-id            = toset([var.vpc_id])
        availability-zone = toset([az])
      }
    ])
    error_message = "subnet lookups must filter by exact ID, VPC and zone"
  }
  assert {
    condition = (
      aws_lb.nlb.security_groups == toset([aws_security_group.nlb.id]) &&
      output.nlb_security_group_id == aws_security_group.nlb.id &&
      output.nlb_arn_suffix == aws_lb.nlb.arn_suffix &&
      alltrue([for port, group in aws_lb_target_group.target :
        output.target_group_arns[port] == group.arn && output.target_group_arn_suffixes[port] == group.arn_suffix &&
        aws_lb_listener.tcp[port].default_action[0].target_group_arn == group.arn &&
        aws_lb_listener.tcp[port].load_balancer_arn == aws_lb.nlb.arn
      ])
    )
    error_message = "NLB, target groups, listeners and outputs must stay connected"
  }
  assert {
    condition = (
      aws_lb.nlb.load_balancer_type == "network" && !aws_lb.nlb.internal &&
      aws_lb.nlb.ip_address_type == "ipv4" && aws_lb.nlb.enable_cross_zone_load_balancing &&
      length(aws_lb.nlb.subnet_mapping) == 2 && length(aws_lb.nlb.security_groups) == 1
    )
    error_message = "NLB topology changed"
  }
  assert {
    condition = alltrue([for key, tg in aws_lb_target_group.target :
      tg.protocol == "TCP" && tg.port == tonumber(key) && tg.target_type == "instance" &&
      tg.preserve_client_ip == "true" && tg.deregistration_delay == "30" &&
      tg.health_check[0].protocol == "HTTP" && tg.health_check[0].port == "80" &&
      tg.health_check[0].path == "/.carlos/lb-health" && tg.health_check[0].interval == 10 &&
      tg.health_check[0].healthy_threshold == 2 && tg.health_check[0].unhealthy_threshold == 2 &&
      tg.health_check[0].matcher == "200"
    ]) && toset(keys(aws_lb_target_group.target)) == toset(["80", "443"])
    error_message = "target and health-check contract changed"
  }
  assert {
    condition = alltrue([for key, listener in aws_lb_listener.tcp :
      listener.protocol == "TCP" && listener.port == tonumber(key) &&
      listener.default_action[0].type == "forward"
    ]) && toset(keys(aws_lb_listener.tcp)) == toset(["80", "443"])
    error_message = "TCP passthrough listeners changed"
  }
  assert {
    condition = (
      toset(keys(output.public_ips)) == toset(keys(var.zones)) &&
      toset(keys(output.allocation_ids)) == toset(keys(var.zones)) &&
      toset(keys(output.target_group_arns)) == toset(["80", "443"]) &&
      toset(keys(output.target_group_arn_suffixes)) == toset(["80", "443"])
    )
    error_message = "ingress output keys changed"
  }
}

# W6 ingress drain (fixed-edge ingress drain spec §8): a target that turns
# unhealthy keeps its open connections for 180 s instead of being reset, so
# a box draining itself out of the load balancer finishes the requests it
# has. The interval outlasts the whole drain (90 s cap, 10 s settle, 30 s
# connection wait), and the drain reads both attributes back before it
# trusts a withdrawal.
run "unhealthy_targets_keep_their_connections" {
  command = plan
  assert {
    condition = alltrue([for key, tg in aws_lb_target_group.target :
      length(tg.target_health_state) == 1 &&
      tg.target_health_state[0].enable_unhealthy_connection_termination == false &&
      tg.target_health_state[0].unhealthy_draining_interval == 180
    ]) && toset(keys(aws_lb_target_group.target)) == toset(["80", "443"])
    error_message = "both target groups must keep an unhealthy target's connections for 180 s"
  }
}

run "target_security" {
  command = plan
  assert {
    condition = length(aws_security_group.nlb.ingress) == 2 && alltrue([
      for rule in aws_security_group.nlb.ingress :
      rule.protocol == "tcp" && contains([80, 443], rule.from_port) &&
      rule.to_port == rule.from_port && rule.cidr_blocks == tolist(["0.0.0.0/0"]) &&
      length(rule.prefix_list_ids) == 0 && length(rule.ipv6_cidr_blocks) == 0 && length(rule.security_groups) == 0 && !rule.self
    ])
    error_message = "NLB ingress must allow only public IPv4 TCP 80 and 443"
  }
  assert {
    condition = length(aws_security_group.nlb.egress) == 2 && alltrue([
      for rule in aws_security_group.nlb.egress :
      rule.protocol == "tcp" && contains([80, 443], rule.from_port) &&
      rule.to_port == rule.from_port && toset(rule.cidr_blocks) == toset(var.target_vpc_cidrs) &&
      length(rule.prefix_list_ids) == 0 && length(rule.ipv6_cidr_blocks) == 0 && length(rule.security_groups) == 0 && !rule.self
    ])
    error_message = "NLB egress must allow only target and health ports within the VPC"
  }
}

run "one_zone_refused" {
  command = plan
  variables {
    zones = { eu-west-1a = { subnet_id = "subnet-0123456789abcdef0", allocation_id = null } }
  }
  expect_failures = [var.zones]
}
run "duplicate_allocation_refused" {
  command = plan
  variables {
    zones = {
      eu-west-1a = { subnet_id = "subnet-0123456789abcdef0", allocation_id = "eipalloc-0123456789abcdef0" }
      eu-west-1b = { subnet_id = "subnet-0123456789abcdef1", allocation_id = "eipalloc-0123456789abcdef0" }
    }
  }
  expect_failures = [var.zones]
}
run "wrong_vpc_refused" {
  command = plan
  override_data {
    target = data.aws_subnets.zone
    values = { ids = [] }
  }
  expect_failures = [aws_lb.nlb]
}
run "wrong_cidr_refused" {
  command = plan
  variables { target_vpc_cidrs = ["0.0.0.0/0"] }
  expect_failures = [aws_security_group.nlb]
}
run "ipv6_cidr_refused" {
  command = plan
  variables { target_vpc_cidrs = ["::/0"] }
  expect_failures = [var.target_vpc_cidrs]
}
run "supplied_allocation_has_one_owner" {
  command = plan
  variables {
    zones = {
      eu-west-1a = { subnet_id = "subnet-0123456789abcdef0", allocation_id = "eipalloc-0123456789abcdef0" }
      eu-west-1b = { subnet_id = "subnet-0123456789abcdef1", allocation_id = null }
    }
  }
  assert {
    condition = (
      keys(aws_eip.public) == ["eu-west-1b"] &&
      keys(data.aws_eip.existing) == ["eu-west-1a"] &&
      output.allocation_ids["eu-west-1a"] == "eipalloc-0123456789abcdef0" &&
      output.public_ips["eu-west-1a"] == "192.0.2.10"
    )
    error_message = "supplied allocations must remain externally owned"
  }
}
run "protected_addresses" {
  command = plan
  assert {
    condition     = strcontains(file("${path.module}/main.tf"), "prevent_destroy = true")
    error_message = "Ingress addresses are protected from deletion. Remove this protection only in a reviewed disposable experiment copy."
  }
}

run "duplicate_subnet_refused" {
  command = plan
  variables {
    zones = {
      eu-west-1a = { subnet_id = "subnet-0123456789abcdef0", allocation_id = null }
      eu-west-1b = { subnet_id = "subnet-0123456789abcdef0", allocation_id = null }
    }
  }
  expect_failures = [var.zones]
}
run "secondary_cidr_missing_refused" {
  command = plan
  override_data {
    target = data.aws_vpc.target
    values = {
      cidr_block = "10.0.0.0/16"
      cidr_block_associations = [
        { cidr_block = "10.0.0.0/16", association_id = "primary", state = "associated" },
        { cidr_block = "10.1.0.0/16", association_id = "secondary", state = "associated" }
      ]
    }
  }
  expect_failures = [aws_security_group.nlb]
}

run "group_alarm_contract" {
  command = plan
  variables {
    regional_metrics = { deployment = "shop-deployment", region = "ie" }
    alarm_topic_arn  = "arn:aws:sns:eu-west-1:123456789012:shop-alerts"
  }
  assert {
    condition = length(aws_cloudwatch_metric_alarm.unhealthy) == 2 && alltrue([for port, a in aws_cloudwatch_metric_alarm.unhealthy :
      a.namespace == "AWS/NetworkELB" && a.metric_name == "UnHealthyHostCount" && a.statistic == "Maximum" &&
      a.threshold == 0 && a.comparison_operator == "GreaterThanThreshold" && a.period == 60 &&
      a.evaluation_periods == 10 && a.datapoints_to_alarm == 10 && a.treat_missing_data == "breaching" &&
      a.dimensions == tomap({ LoadBalancer = aws_lb.nlb.arn_suffix, TargetGroup = aws_lb_target_group.target[port].arn_suffix }) &&
      length(a.metric_query) == 0 && a.alarm_actions == toset([var.alarm_topic_arn]) && a.ok_actions == a.alarm_actions
    ])
    error_message = "unhealthy target alarms must read each target group for ten minutes"
  }
  assert {
    condition = length(aws_cloudwatch_metric_alarm.healthy) == 2 && alltrue([for port, a in aws_cloudwatch_metric_alarm.healthy :
      a.namespace == "AWS/NetworkELB" && a.metric_name == "HealthyHostCount" && a.statistic == "Minimum" &&
      a.threshold == var.expected_targets && a.comparison_operator == "LessThanThreshold" && a.period == 60 &&
      a.evaluation_periods == 25 && a.datapoints_to_alarm == 25 && a.treat_missing_data == "breaching" &&
      a.dimensions == tomap({ LoadBalancer = aws_lb.nlb.arn_suffix, TargetGroup = aws_lb_target_group.target[port].arn_suffix }) &&
      length(a.metric_query) == 0 && a.alarm_actions == toset([var.alarm_topic_arn]) && a.ok_actions == a.alarm_actions
    ])
    error_message = "healthy target alarms must read each target group for twenty-five minutes"
  }
  assert {
    condition = (
      aws_cloudwatch_metric_alarm.clock[0].metric_name == "ClockOffsetSeconds" &&
      aws_cloudwatch_metric_alarm.clock[0].statistic == "Maximum" &&
      aws_cloudwatch_metric_alarm.clock[0].threshold == 1 &&
      aws_cloudwatch_metric_alarm.clock[0].comparison_operator == "GreaterThanThreshold" &&
      aws_cloudwatch_metric_alarm.admitted[0].metric_name == "Admitted" &&
      aws_cloudwatch_metric_alarm.admitted[0].statistic == "Minimum" &&
      aws_cloudwatch_metric_alarm.admitted[0].threshold == 1 &&
      aws_cloudwatch_metric_alarm.admitted[0].comparison_operator == "LessThanThreshold" &&
      alltrue([for a in [aws_cloudwatch_metric_alarm.clock[0], aws_cloudwatch_metric_alarm.admitted[0]] :
        a.namespace == "Carlos/Host" && a.period == 60 && a.evaluation_periods == 1 && a.datapoints_to_alarm == 1 &&
        a.treat_missing_data == "breaching" && a.dimensions == tomap({ Deployment = "shop-deployment", Region = "ie" }) &&
        a.alarm_actions == toset([var.alarm_topic_arn]) && a.ok_actions == a.alarm_actions
      ])
    )
    error_message = "clock and admission alarms must match the regional producer"
  }
}
run "group_alarm_defaults" {
  command = plan
  assert {
    condition = length(aws_cloudwatch_metric_alarm.clock) == 0 && length(aws_cloudwatch_metric_alarm.admitted) == 0 && alltrue([
      for a in concat(values(aws_cloudwatch_metric_alarm.healthy), values(aws_cloudwatch_metric_alarm.unhealthy)) :
      length(a.alarm_actions) == 0 && length(a.ok_actions) == 0
    ])
    error_message = "regional alarms must be opt-in and alarm actions must default to empty"
  }
}
run "group_alarm_wrong_region" {
  command = plan
  variables { alarm_topic_arn = "arn:aws:sns:us-east-1:123456789012:shop-alerts" }
  expect_failures = [var.alarm_topic_arn]
}
run "group_alarm_invalid_expected_targets" {
  command = plan
  variables { expected_targets = 0 }
  expect_failures = [var.expected_targets]
}
run "group_alarm_missing_producer_identity" {
  command = plan
  variables { regional_metrics = { deployment = "", region = "ie" } }
  expect_failures = [var.regional_metrics]
}
