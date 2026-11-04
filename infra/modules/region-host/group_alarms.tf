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
  alarm_actions       = var.alerts_email != "" ? [aws_sns_topic.alerts[0].arn] : []
  ok_actions          = var.alerts_email != "" ? [aws_sns_topic.alerts[0].arn] : []
  dimensions          = { QueueName = aws_sqs_queue.terminations.name }
}
