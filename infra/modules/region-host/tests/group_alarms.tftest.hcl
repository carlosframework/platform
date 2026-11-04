# Plan-time tests for the host instance's metadata service settings.
# mock_provider means no AWS account and no credentials.
mock_provider "aws" {}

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
    condition     = length(aws_cloudwatch_metric_alarm.termination_queue_age) == 0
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
  override_resource {
    target = aws_sns_topic.alerts
    values = { arn = "arn:aws:sns:eu-west-1:123456789012:shop-alerts" }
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
