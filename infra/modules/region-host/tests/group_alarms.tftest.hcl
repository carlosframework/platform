# Plan-time tests for the host instance's metadata service settings.
# mock_provider means no AWS account and no credentials.
mock_provider "aws" {
  mock_resource "aws_launch_template" { defaults = { id = "lt-0123456789abcdef0" } }
}

override_data {
  target = data.aws_vpcs.default
  values = { ids = ["vpc-0aaaaaaaaaaaaaaaa"] }
}

override_data {
  target = data.aws_caller_identity.current
  values = { account_id = "123456789012" }
}

# The termination queue's ARN feeds an EventBridge target, which the provider
# validates as an ARN; the mock's random string is not one.
override_resource {
  target = aws_sqs_queue.terminations
  values = { arn = "arn:aws:sqs:eu-west-1:123456789012:carlos-test-host-terminations" }
}

variables {
  name                  = "carlos-test-ie"
  sg_description        = "carlos test host"
  iam_name              = "carlos-test-host"
  instance_type         = "t4g.small"
  root_volume_size      = 20
  user_data             = "#!/bin/sh\n"
  deployment_bucket_arn = "arn:aws:s3:::carlos-test-platform"
  data_bucket_arn       = "arn:aws:s3:::carlos-test-ie"
  ssm_parameter_arn     = "arn:aws:ssm:eu-west-1:123456789012:parameter/carlos/*"
}


override_data {
  target = data.aws_ami.debian_arm64
  values = { id = "ami-0123456789abcdef0" }
}
override_data {
  target = data.aws_vpc.host
  values = { cidr_block = "10.0.0.0/16" }
}
override_resource {
  target = aws_instance.host
  values = { id = "i-0123456789abcdef0" }
}
override_resource {
  target = aws_security_group.host
  values = { id = "sg-0123456789abcdef0" }
}
override_resource {
  target = aws_iam_role.host
  values = { arn = "arn:aws:iam::123456789012:role/carlos-test-host" }
}
override_resource {
  target = aws_eip.host
  values = { public_ip = "192.0.2.10" }
}

run "termination_alarm_default_off" {
  command = plan
  assert {
    condition     = length(aws_ssm_parameter.group_ingress) == 0 && length(aws_sns_topic_policy.group_launch_failed) == 0 && length(aws_cloudwatch_metric_alarm.termination_queue_age) == 0 && length(aws_cloudwatch_metric_alarm.group_capacity) == 0 && length(aws_cloudwatch_metric_alarm.group_memory) == 0 && length(aws_cloudwatch_metric_alarm.group_clock) == 0 && length(aws_cloudwatch_metric_alarm.group_clock_missing) == 0 && length(aws_cloudwatch_metric_alarm.group_suspect_holder) == 0 && length(aws_cloudwatch_event_rule.group_launch_failed) == 0
    error_message = "fixed plans must not gain a termination queue alarm by default"
  }
}
run "termination_alarm_contract" {
  command = plan
  variables { termination_queue_alarm = true }
  assert {
    condition = (
      aws_cloudwatch_metric_alarm.termination_queue_age[0].namespace == "AWS/SQS" &&
      aws_cloudwatch_metric_alarm.termination_queue_age[0].metric_name == "ApproximateAgeOfOldestMessage" &&
      aws_cloudwatch_metric_alarm.termination_queue_age[0].statistic == "Maximum" &&
      aws_cloudwatch_metric_alarm.termination_queue_age[0].threshold == 600 &&
      aws_cloudwatch_metric_alarm.termination_queue_age[0].comparison_operator == "GreaterThanThreshold" &&
      aws_cloudwatch_metric_alarm.termination_queue_age[0].period == 60 &&
      aws_cloudwatch_metric_alarm.termination_queue_age[0].evaluation_periods == 1 &&
      aws_cloudwatch_metric_alarm.termination_queue_age[0].datapoints_to_alarm == 1 &&
      aws_cloudwatch_metric_alarm.termination_queue_age[0].treat_missing_data == "notBreaching" &&
      aws_cloudwatch_metric_alarm.termination_queue_age[0].dimensions == tomap({ QueueName = aws_sqs_queue.terminations.name }) &&
      length(aws_cloudwatch_metric_alarm.termination_queue_age[0].alarm_actions) == 0
    )
    error_message = "termination queue alarm contract changed"
  }
}

run "termination_alarm_regional_notifications" {
  command = plan
  variables {
    termination_queue_alarm = true
    alerts_email            = "ops@example.com"
  }
  assert {
    condition = (
      aws_cloudwatch_metric_alarm.termination_queue_age[0].alarm_actions == toset([aws_sns_topic.alerts[0].arn]) &&
      aws_cloudwatch_metric_alarm.termination_queue_age[0].ok_actions == toset([aws_sns_topic.alerts[0].arn]) &&
      aws_sns_topic_subscription.alerts_email[0].topic_arn == aws_sns_topic.alerts[0].arn
    )
    error_message = "termination alerts must use the existing regional notification topic"
  }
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
  target = aws_sns_topic.alerts
  values = { arn = "arn:aws:sns:eu-west-1:123456789012:carlos-dev-ie-group-alerts" }
}
override_resource {
  target = aws_cloudwatch_event_rule.group_launch_failed
  values = { arn = "arn:aws:events:eu-west-1:123456789012:rule/carlos-dev-ie-group-launch-failed" }
}
run "group_alarm_producers" {
  command = plan
  override_resource {
    target = aws_sqs_queue.terminations
    values = { arn = "arn:aws:sqs:eu-west-1:123456789012:carlos-dev-ie-group-terminations", id = "https://sqs.eu-west-1.amazonaws.com/123456789012/carlos-dev-ie-group-terminations" }
  }
  variables {
    alerts_email            = "ops@example.com"
    termination_queue_alarm = true
    mode                    = "group"
    name                    = "carlos-dev-ie-group"
    iam_name                = "carlos-dev-ie-group"
    sg_description          = "test group"
    instance_type           = "t4g.micro"
    root_volume_size        = 20
    user_data               = ""
    deployment_bucket_arn   = "arn:aws:s3:::carlos-dev-platform"
    data_bucket_arn         = "arn:aws:s3:::carlos-dev-ie"
    ssm_parameter_arn       = ""
    vpc_id                  = "vpc-0123456789abcdef0"
    box_count               = 2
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
  assert {
    condition     = aws_autoscaling_group.group[0].enabled_metrics == toset(["GroupInServiceInstances", "GroupDesiredCapacity"]) && aws_autoscaling_group.group[0].metrics_granularity == "1Minute"
    error_message = "capacity alarms require both real one-minute ASG producers"
  }
  assert {
    condition     = alltrue([for a in [aws_cloudwatch_metric_alarm.group_capacity[0], aws_cloudwatch_metric_alarm.group_memory[0], aws_cloudwatch_metric_alarm.group_clock[0], aws_cloudwatch_metric_alarm.group_clock_missing[0]] : a.treat_missing_data == "breaching" && a.alarm_actions == toset([aws_sns_topic.alerts[0].arn]) && a.ok_actions == a.alarm_actions])
    error_message = "missing group data must breach and notify the regional topic"
  }
  assert {
    condition     = aws_cloudwatch_metric_alarm.group_suspect_holder[0].treat_missing_data == "notBreaching" && aws_cloudwatch_metric_alarm.group_suspect_holder[0].alarm_actions == toset([aws_sns_topic.alerts[0].arn]) && aws_cloudwatch_metric_alarm.group_suspect_holder[0].ok_actions == aws_cloudwatch_metric_alarm.group_suspect_holder[0].alarm_actions
    error_message = "suspect-holder missing data or actions changed"
  }
  assert {
    condition     = aws_cloudwatch_metric_alarm.group_capacity[0].threshold == 0 && aws_cloudwatch_metric_alarm.group_capacity[0].comparison_operator == "LessThanThreshold" && aws_cloudwatch_metric_alarm.group_capacity[0].evaluation_periods == 5 && aws_cloudwatch_metric_alarm.group_capacity[0].datapoints_to_alarm == 5 && one([for q in aws_cloudwatch_metric_alarm.group_capacity[0].metric_query : q.expression if q.id == "deficit"]) == "IF(FILL(desired, -1) < 0, -1, FILL(inservice, -1) - desired)" && alltrue([for q in aws_cloudwatch_metric_alarm.group_capacity[0].metric_query : length(q.metric) == 0 ? true : q.metric[0].period == 60 && q.metric[0].namespace == "AWS/AutoScaling" && q.metric[0].dimensions == tomap({ AutoScalingGroupName = aws_autoscaling_group.group[0].name })])
    error_message = "capacity uses actual desired membership including approved Standby, and alarms only after five consecutive breaching one-minute periods"
  }
  assert {
    condition     = aws_cloudwatch_metric_alarm.group_memory[0].metric_name == "MemAvailablePercent" && aws_cloudwatch_metric_alarm.group_memory[0].statistic == "Minimum" && aws_cloudwatch_metric_alarm.group_memory[0].period == 60 && aws_cloudwatch_metric_alarm.group_memory[0].threshold == 15 && aws_cloudwatch_metric_alarm.group_memory[0].evaluation_periods == 3 && aws_cloudwatch_metric_alarm.group_memory[0].datapoints_to_alarm == 3 && aws_cloudwatch_metric_alarm.group_memory[0].comparison_operator == "LessThanThreshold"
    error_message = "one low-memory member must breach for three consecutive minutes"
  }
  assert {
    condition     = aws_cloudwatch_metric_alarm.group_suspect_holder[0].metric_name == "SuspectHolderHosts" && aws_cloudwatch_metric_alarm.group_suspect_holder[0].statistic == "Maximum" && aws_cloudwatch_metric_alarm.group_suspect_holder[0].period == 60 && aws_cloudwatch_metric_alarm.group_suspect_holder[0].evaluation_periods == 1 && aws_cloudwatch_metric_alarm.group_suspect_holder[0].datapoints_to_alarm == 1 && aws_cloudwatch_metric_alarm.group_suspect_holder[0].threshold == 0 && aws_cloudwatch_metric_alarm.group_suspect_holder[0].comparison_operator == "GreaterThanThreshold"
    error_message = "suspect-holder alarm contract changed"
  }
  assert {
    condition     = aws_cloudwatch_metric_alarm.group_clock[0].metric_name == "ClockOffsetSeconds" && aws_cloudwatch_metric_alarm.group_clock[0].statistic == "Maximum" && aws_cloudwatch_metric_alarm.group_clock[0].period == 60 && aws_cloudwatch_metric_alarm.group_clock[0].threshold == 1 && aws_cloudwatch_metric_alarm.group_clock[0].evaluation_periods == 1 && aws_cloudwatch_metric_alarm.group_clock[0].datapoints_to_alarm == 1 && aws_cloudwatch_metric_alarm.group_clock[0].comparison_operator == "GreaterThanThreshold" && aws_cloudwatch_metric_alarm.group_clock_missing[0].metric_name == "ClockSamplePresent" && aws_cloudwatch_metric_alarm.group_clock_missing[0].statistic == "Minimum" && aws_cloudwatch_metric_alarm.group_clock_missing[0].threshold == 1
    error_message = "unknown clock is not a zero offset"
  }
  assert {
    condition     = one([for q in aws_cloudwatch_metric_alarm.group_capacity[0].metric_query : q.metric[0].metric_name if q.id == "inservice"]) == "GroupInServiceInstances" && one([for q in aws_cloudwatch_metric_alarm.group_capacity[0].metric_query : q.metric[0].metric_name if q.id == "desired"]) == "GroupDesiredCapacity" && alltrue([for a in [aws_cloudwatch_metric_alarm.group_memory[0], aws_cloudwatch_metric_alarm.group_clock[0], aws_cloudwatch_metric_alarm.group_clock_missing[0], aws_cloudwatch_metric_alarm.group_suspect_holder[0]] : a.namespace == "Carlos/Host" && a.dimensions == tomap({ AutoScalingGroupName = aws_autoscaling_group.group[0].name })])
    error_message = "alarm dimensions and metric names must match the actual producers"
  }
  assert {
    condition     = split(":", aws_sns_topic.alerts[0].arn)[3] == data.aws_region.current.region && jsondecode(aws_cloudwatch_event_rule.group_launch_failed[0].event_pattern) == { source = ["aws.autoscaling"], "detail-type" = ["EC2 Instance Launch Unsuccessful"], detail = { AutoScalingGroupName = [aws_autoscaling_group.group[0].name] } } && aws_cloudwatch_event_target.group_launch_failed[0].arn == aws_sns_topic.alerts[0].arn
    error_message = "launch failures must notify without filtering provider Cause text"
  }
  assert {
    condition = try(
      length(jsondecode(aws_sns_topic_policy.group_launch_failed[0].policy).Statement) == 3 &&
      one([for s in jsondecode(aws_sns_topic_policy.group_launch_failed[0].policy).Statement : s if s.Sid == "OwnerAccess"]) == {
        Sid       = "OwnerAccess"
        Effect    = "Allow"
        Principal = { AWS = "*" }
        Action    = ["sns:GetTopicAttributes", "sns:SetTopicAttributes", "sns:AddPermission", "sns:RemovePermission", "sns:DeleteTopic", "sns:Subscribe", "sns:ListSubscriptionsByTopic", "sns:Publish"]
        Resource  = aws_sns_topic.alerts[0].arn
        Condition = { StringEquals = { "AWS:SourceOwner" = "123456789012" } }
    }, false)
    error_message = "alerts must preserve the default account-owner permissions"
  }
  assert {
    condition = try(one([for s in jsondecode(aws_sns_topic_policy.group_launch_failed[0].policy).Statement : s if s.Sid == "GroupAlarmPublish"]) == {
      Sid       = "GroupAlarmPublish"
      Effect    = "Allow"
      Principal = { Service = "cloudwatch.amazonaws.com" }
      Action    = "sns:Publish"
      Resource  = aws_sns_topic.alerts[0].arn
      Condition = {
        StringEquals = { "aws:SourceAccount" = "123456789012" }
        ArnLike      = { "aws:SourceArn" = "arn:aws:cloudwatch:eu-west-1:123456789012:alarm:*" }
      }
    }, false)
    error_message = "CloudWatch publish must be limited to this account and region's alarms"
  }
  assert {
    condition = try(one([for s in jsondecode(aws_sns_topic_policy.group_launch_failed[0].policy).Statement : s if s.Sid == "GroupLaunchFailure"]) == {
      Sid       = "GroupLaunchFailure"
      Effect    = "Allow"
      Principal = { Service = "events.amazonaws.com" }
      Action    = "sns:Publish"
      Resource  = aws_sns_topic.alerts[0].arn
      Condition = { ArnEquals = { "aws:SourceArn" = aws_cloudwatch_event_rule.group_launch_failed[0].arn } }
    }, false)
    error_message = "EventBridge publish must be limited to this group's launch-failed rule"
  }
  assert {
    condition = alltrue([
      for s in jsondecode(aws_sns_topic_policy.group_launch_failed[0].policy).Statement :
      try(length(s.Condition) > 0 && (can(s.Condition.ArnEquals["aws:SourceArn"]) || can(s.Condition.ArnLike["aws:SourceArn"])), false)
      if can(s.Principal.Service)
    ])
    error_message = "service principals must not publish without a source ARN condition"
  }

}

override_data {
  target = data.aws_ami.group
  values = { id = "ami-0123456789abcdef0", root_device_name = "/dev/xvda", root_device_type = "ebs" }
}
