data "aws_region" "current" {}

locals {
  alarm_actions = var.alarm_topic_arn == null ? [] : [var.alarm_topic_arn]
}

resource "aws_cloudwatch_metric_alarm" "unhealthy" {
  for_each            = aws_lb_target_group.target
  alarm_name          = "${var.name}-${each.key}-unhealthy"
  alarm_description   = "A load balancer target has been unhealthy for 10 minutes. Starting boxes and boxes not admitted yet return 503 by design. Investigate a box that remains in this state."
  namespace           = "AWS/NetworkELB"
  metric_name         = "UnHealthyHostCount"
  statistic           = "Maximum"
  period              = 60
  evaluation_periods  = 10
  datapoints_to_alarm = 10
  threshold           = 0
  comparison_operator = "GreaterThanThreshold"
  treat_missing_data  = "breaching"
  alarm_actions       = local.alarm_actions
  ok_actions          = local.alarm_actions
  dimensions = {
    LoadBalancer = aws_lb.nlb.arn_suffix
    TargetGroup  = each.value.arn_suffix
  }
}

resource "aws_cloudwatch_metric_alarm" "healthy" {
  for_each            = aws_lb_target_group.target
  alarm_name          = "${var.name}-${each.key}-healthy"
  alarm_description   = "Fewer load balancer targets are healthy than there are boxes for 25 minutes. Investigate the unhealthy boxes and the load balancer path."
  namespace           = "AWS/NetworkELB"
  metric_name         = "HealthyHostCount"
  statistic           = "Minimum"
  period              = 60
  evaluation_periods  = 25
  datapoints_to_alarm = 25
  threshold           = var.expected_targets
  comparison_operator = "LessThanThreshold"
  treat_missing_data  = "breaching"
  alarm_actions       = local.alarm_actions
  ok_actions          = local.alarm_actions
  dimensions = {
    LoadBalancer = aws_lb.nlb.arn_suffix
    TargetGroup  = each.value.arn_suffix
  }
}

resource "aws_cloudwatch_metric_alarm" "clock" {
  count               = var.regional_metrics == null ? 0 : 1
  alarm_name          = "${var.name}-clock"
  alarm_description   = "A box clock is more than one second off for one minute, or its reading is missing. Lease safety depends on accurate clocks."
  namespace           = "Carlos/Host"
  metric_name         = "ClockOffsetSeconds"
  statistic           = "Maximum"
  period              = 60
  evaluation_periods  = 1
  datapoints_to_alarm = 1
  threshold           = 1
  comparison_operator = "GreaterThanThreshold"
  treat_missing_data  = "breaching"
  alarm_actions       = local.alarm_actions
  ok_actions          = local.alarm_actions
  dimensions = {
    Deployment = var.regional_metrics.deployment
    Region     = var.regional_metrics.region
  }
}

resource "aws_cloudwatch_metric_alarm" "admitted" {
  count               = var.regional_metrics == null ? 0 : 1
  alarm_name          = "${var.name}-admission"
  alarm_description   = "A box has not been admitted for one minute, or admission readings are missing. Check the box startup diagnostics."
  namespace           = "Carlos/Host"
  metric_name         = "Admitted"
  statistic           = "Minimum"
  period              = 60
  evaluation_periods  = 1
  datapoints_to_alarm = 1
  threshold           = 1
  comparison_operator = "LessThanThreshold"
  treat_missing_data  = "breaching"
  alarm_actions       = local.alarm_actions
  ok_actions          = local.alarm_actions
  dimensions = {
    Deployment = var.regional_metrics.deployment
    Region     = var.regional_metrics.region
  }
}

locals {
  proxy_trust_actions = var.proxy_trust_alarm == null ? [] : [var.proxy_trust_alarm.topic_arn]
}

# Edge PPv2 spec §4.5 and §8.1: any trust violation on an armed box means a
# target group may have PROXY protocol v2 off with preservation off (S3).
# Unarmed boxes publish nothing, so missing data is not breaching.
resource "aws_cloudwatch_metric_alarm" "proxy_trust" {
  count               = var.proxy_trust_alarm == null ? 0 : 1
  alarm_name          = "${var.name}-proxy-trust"
  alarm_description   = "A box refused a request with no client address, or trusted a forged PROXY header, in the last minute. A target group may have PROXY protocol v2 off with client IP preservation off. Run the S3 incident procedure now."
  namespace           = "Carlos/Host"
  metric_name         = "IngressProxyTrustViolations"
  statistic           = "Maximum"
  period              = 60
  evaluation_periods  = 1
  datapoints_to_alarm = 1
  threshold           = 0
  comparison_operator = "GreaterThanThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = local.proxy_trust_actions
  ok_actions          = local.proxy_trust_actions
  dimensions = {
    Deployment = var.proxy_trust_alarm.deployment
    Region     = var.proxy_trust_alarm.region
  }
}

# With client IP preservation off the NLB allocates its own source ports;
# running out drops new connections.
resource "aws_cloudwatch_metric_alarm" "port_allocation" {
  count               = var.proxy_trust_alarm == null ? 0 : 1
  alarm_name          = "${var.name}-port-allocation"
  alarm_description   = "The load balancer could not allocate a source port for a new connection in the last five minutes, so that connection failed. Check connection volume to each target."
  namespace           = "AWS/NetworkELB"
  metric_name         = "PortAllocationErrorCount"
  statistic           = "Sum"
  period              = 300
  evaluation_periods  = 1
  datapoints_to_alarm = 1
  threshold           = 0
  comparison_operator = "GreaterThanThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = local.proxy_trust_actions
  ok_actions          = local.proxy_trust_actions
  dimensions = {
    LoadBalancer = aws_lb.nlb.arn_suffix
  }
}
