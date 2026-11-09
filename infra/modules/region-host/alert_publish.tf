locals {
  alerts_enabled           = var.alerts_topic_arn != "" || var.alerts_email != ""
  alerts_topic_arn         = var.alerts_topic_arn != "" ? var.alerts_topic_arn : one(aws_sns_topic.alerts[*].arn)
  alerts_actions           = local.alerts_enabled ? [local.alerts_topic_arn] : []
  health_alerts_actions    = var.health_alerts_topic_arn != "" ? [var.health_alerts_topic_arn] : local.alerts_actions
  alert_publish_topic_arns = setunion(var.alert_publish_topic_arns, toset(local.alerts_actions))
}

resource "aws_iam_role_policy" "alert_publish" {
  count = local.alerts_enabled || length(var.alert_publish_topic_arns) > 0 ? 1 : 0
  name  = "${var.iam_name}-alert-publish"
  role  = aws_iam_role.host.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = ["sns:Publish"]
      Resource = sort(tolist(local.alert_publish_topic_arns))
    }]
  })
}
