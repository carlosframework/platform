variable "termination_queue_alarm" {
  type        = bool
  default     = false
  nullable    = false
  description = "Enable the termination queue age alarm. Keep it disabled until the termination consumer is running."
}

resource "aws_cloudwatch_metric_alarm" "termination_queue_age" {
  count               = var.termination_queue_alarm ? 1 : 0
  alarm_name          = "${var.name}-termination-queue-age"
  alarm_description   = "A termination event has waited more than ten minutes. Check the termination consumer before relying on recovery from a terminated box."
  namespace           = "AWS/SQS"
  metric_name         = "ApproximateAgeOfOldestMessage"
  statistic           = "Maximum"
  period              = 60
  evaluation_periods  = 1
  datapoints_to_alarm = 1
  threshold           = 600
  comparison_operator = "GreaterThanThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = local.alerts_actions
  ok_actions          = local.alerts_actions
  dimensions          = { QueueName = aws_sqs_queue.terminations.name }
}

# Producers: AWS/AutoScaling's enabled one-minute group metrics; the existing
# memwatch batch (Carlos/Host); and Auto Scaling launch-failure events.
# EligibleBoxes stays unarmed until P2b supplies its real producer. NLB alarms
# belong to ingress. All actions notify; none replaces or scales a member.
locals {
  group_alarm_actions = local.alerts_actions
}

# Five of five minutes, not one. A planned member launch (roll, Standby
# return, replacement) leaves the group one short for one to two minutes:
# 76 such ALARM/OK pairs on the dev IE and flagship US groups between
# 2026-11-04 and 11-11, none longer than two minutes, which taught people
# to ignore this alarm. It now needs five consecutive breaching periods
# instead of one, about four periods later for the same data. A period
# breaches when the group is short OR an ASG input is missing (FILL makes
# a late sample breach), so five periods mixing the two also alarm, and a
# late sample can delay the clear. A member that never comes back still
# pages. An observed non-breaching period (full membership reported)
# breaks the sequence, so a dip that reports recovered within five
# periods does not page here; a recovery whose sample is missing still
# counts as breaching. Launch failures notify separately through the
# EventBridge rule below (best effort, no added window).
resource "aws_cloudwatch_metric_alarm" "group_capacity" {
  count               = var.mode == "group" ? 1 : 0
  alarm_name          = "${var.name}-group-capacity"
  alarm_description   = "Fewer group members are in service than the current desired capacity. Check launch failures and member health."
  comparison_operator = "LessThanThreshold"
  threshold           = 0
  evaluation_periods  = 5
  datapoints_to_alarm = 5
  treat_missing_data  = "breaching"
  alarm_actions       = local.group_alarm_actions
  ok_actions          = local.group_alarm_actions
  metric_query {
    id = "deficit"
    # Arithmetic alone treats a missing operand as zero. Explicitly fail
    # either missing input, including desired=unknown during Standby.
    expression  = "IF(FILL(desired, -1) < 0, -1, FILL(inservice, -1) - desired)"
    return_data = true
  }
  metric_query {
    id = "inservice"
    metric {
      namespace   = "AWS/AutoScaling"
      metric_name = "GroupInServiceInstances"
      period      = 60
      stat        = "Minimum"
      dimensions  = { AutoScalingGroupName = aws_autoscaling_group.group[0].name }
    }
  }
  metric_query {
    id = "desired"
    metric {
      namespace   = "AWS/AutoScaling"
      metric_name = "GroupDesiredCapacity"
      period      = 60
      stat        = "Maximum"
      dimensions  = { AutoScalingGroupName = aws_autoscaling_group.group[0].name }
    }
  }
}

resource "aws_cloudwatch_metric_alarm" "group_memory" {
  count               = var.mode == "group" ? 1 : 0
  alarm_name          = "${var.name}-group-memory"
  alarm_description   = "A group member has less than 15 percent available memory for three minutes, or memory readings are missing."
  namespace           = "Carlos/Host"
  metric_name         = "MemAvailablePercent"
  statistic           = "Minimum"
  period              = 60
  evaluation_periods  = 3
  datapoints_to_alarm = 3
  threshold           = 15
  comparison_operator = "LessThanThreshold"
  treat_missing_data  = "breaching"
  alarm_actions       = local.group_alarm_actions
  ok_actions          = local.group_alarm_actions
  dimensions          = { AutoScalingGroupName = aws_autoscaling_group.group[0].name }
}

resource "aws_cloudwatch_metric_alarm" "group_clock" {
  count               = var.mode == "group" ? 1 : 0
  alarm_name          = "${var.name}-group-clock"
  alarm_description   = "A group member's clock is more than one second off, or clock readings are missing. Check each member's clock evidence."
  namespace           = "Carlos/Host"
  metric_name         = "ClockOffsetSeconds"
  statistic           = "Maximum"
  period              = 60
  evaluation_periods  = 1
  datapoints_to_alarm = 1
  threshold           = 1
  comparison_operator = "GreaterThanThreshold"
  treat_missing_data  = "breaching"
  alarm_actions       = local.group_alarm_actions
  ok_actions          = local.group_alarm_actions
  dimensions          = { AutoScalingGroupName = aws_autoscaling_group.group[0].name }
}

resource "aws_cloudwatch_metric_alarm" "group_clock_missing" {
  count               = var.mode == "group" ? 1 : 0
  alarm_name          = "${var.name}-group-clock-missing"
  alarm_description   = "A member could not read its clock, or clock presence readings are missing. Check the per-instance samples against the group membership."
  namespace           = "Carlos/Host"
  metric_name         = "ClockSamplePresent"
  statistic           = "Minimum"
  period              = 60
  evaluation_periods  = 1
  datapoints_to_alarm = 1
  threshold           = 1
  comparison_operator = "LessThanThreshold"
  treat_missing_data  = "breaching"
  alarm_actions       = local.group_alarm_actions
  ok_actions          = local.group_alarm_actions
  dimensions          = { AutoScalingGroupName = aws_autoscaling_group.group[0].name }
}

resource "aws_cloudwatch_metric_alarm" "group_suspect_holder" {
  count               = var.mode == "group" ? 1 : 0
  alarm_name          = "${var.name}-group-suspect-holder"
  alarm_description   = "A group member has refused a host for over 10 minutes because the lease belongs to an instance that is not confirmed terminated. Read the group's ha_suspect_holder lines, then terminate that instance in its group."
  namespace           = "Carlos/Host"
  metric_name         = "SuspectHolderHosts"
  statistic           = "Maximum"
  period              = 60
  evaluation_periods  = 1
  datapoints_to_alarm = 1
  threshold           = 0
  comparison_operator = "GreaterThanThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = local.group_alarm_actions
  ok_actions          = local.group_alarm_actions
  dimensions          = { AutoScalingGroupName = aws_autoscaling_group.group[0].name }
}

resource "aws_cloudwatch_event_rule" "group_launch_failed" {
  count       = var.mode == "group" ? 1 : 0
  name        = "${var.name}-launch-failed"
  description = "Notify when this group fails to launch a member."
  event_pattern = jsonencode({
    source        = ["aws.autoscaling"]
    "detail-type" = ["EC2 Instance Launch Unsuccessful"]
    detail        = { AutoScalingGroupName = [aws_autoscaling_group.group[0].name] }
  })
}

resource "aws_cloudwatch_event_target" "group_launch_failed" {
  count = var.mode == "group" && local.alerts_enabled ? 1 : 0
  rule  = aws_cloudwatch_event_rule.group_launch_failed[0].name
  arn   = local.alerts_topic_arn
}

resource "aws_sns_topic_policy" "group_launch_failed" {
  count = var.mode == "group" && var.alerts_email != "" ? 1 : 0
  arn   = aws_sns_topic.alerts[0].arn
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid       = "OwnerAccess"
        Effect    = "Allow"
        Principal = { AWS = "*" }
        Action = [
          "sns:GetTopicAttributes", "sns:SetTopicAttributes", "sns:AddPermission",
          "sns:RemovePermission", "sns:DeleteTopic", "sns:Subscribe",
          "sns:ListSubscriptionsByTopic", "sns:Publish",
        ]
        Resource  = aws_sns_topic.alerts[0].arn
        Condition = { StringEquals = { "AWS:SourceOwner" = data.aws_caller_identity.current.account_id } }
      },
      {
        Sid       = "GroupAlarmPublish"
        Effect    = "Allow"
        Principal = { Service = "cloudwatch.amazonaws.com" }
        Action    = "sns:Publish"
        Resource  = aws_sns_topic.alerts[0].arn
        Condition = {
          StringEquals = { "aws:SourceAccount" = data.aws_caller_identity.current.account_id }
          ArnLike      = { "aws:SourceArn" = "arn:${data.aws_partition.current[0].partition}:cloudwatch:${data.aws_region.current.region}:${data.aws_caller_identity.current.account_id}:alarm:*" }
        }
      },
      {
        Sid       = "GroupLaunchFailure"
        Effect    = "Allow"
        Principal = { Service = "events.amazonaws.com" }
        Action    = "sns:Publish"
        Resource  = aws_sns_topic.alerts[0].arn
        Condition = { ArnEquals = { "aws:SourceArn" = aws_cloudwatch_event_rule.group_launch_failed[0].arn } }
      },
    ]
  })
}
