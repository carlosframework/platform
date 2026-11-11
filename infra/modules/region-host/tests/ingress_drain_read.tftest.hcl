# Plan-time tests for the W6 ingress drain's read right on a fixed box
# (fixed-edge ingress drain spec §8 "Box role, fixed boxes only", §4.1).
# mock_provider means no AWS account and no credentials: these assert what
# the module WOULD create. Group mode refusing the input is in
# group_iam.tftest.hcl, beside the group overrides it needs.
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

# A fixed box not attached to a load balancer: no read right and no value
# for host.env, so its drain stays not_armed.
run "off_by_default" {
  command = plan
  assert {
    condition     = length(aws_iam_role_policy.host_ingress_drain) == 0
    error_message = "no ingress target groups must create no ingress drain policy"
  }
  assert {
    condition     = output.ingress_target_groups == null
    error_message = "no ingress target groups must give no CARLOS_INGRESS_TARGET_GROUPS value"
  }
  assert {
    condition = alltrue([for s in jsondecode(aws_iam_role_policy.host_buckets.policy).Statement :
      length([for a in flatten([s.Action]) : a if startswith(a, "elasticloadbalancing:")]) == 0
    ])
    error_message = "the bucket and inventory policy must carry no load balancer action"
  }
}

run "attached_box_gets_the_read_statement" {
  command = plan
  variables {
    ingress_target_group_arns = [
      "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/shop-80/0123456789abcdef",
      "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/shop-443/fedcba9876543210",
    ]
  }
  assert {
    condition     = length(aws_iam_role_policy.host_ingress_drain) == 1 && aws_iam_role_policy.host_ingress_drain[0].name == "carlos-test-host-ingress-drain"
    error_message = "attached target groups must create one policy named <iam_name>-ingress-drain"
  }
  # Exactly one statement, the two read actions, on "*": the service
  # authorization reference lists no resource type for either action, so
  # neither takes a target group ARN. No write action of any kind.
  assert {
    condition = jsondecode(aws_iam_role_policy.host_ingress_drain[0].policy) == {
      Version = "2012-10-17"
      Statement = [{
        Effect   = "Allow"
        Action   = ["elasticloadbalancing:DescribeTargetGroupAttributes", "elasticloadbalancing:DescribeTargetHealth"]
        Resource = "*"
      }]
    }
    error_message = "the ingress drain policy must be the two ELB reads on * and nothing else"
  }
  assert {
    condition     = output.ingress_target_groups == "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/shop-80/0123456789abcdef,arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/shop-443/fedcba9876543210"
    error_message = "the CARLOS_INGRESS_TARGET_GROUPS value must be the ARNs, comma-separated, in order"
  }
  assert {
    condition = alltrue([for s in jsondecode(aws_iam_role_policy.host_buckets.policy).Statement :
      length([for a in flatten([s.Action]) : a if startswith(a, "elasticloadbalancing:")]) == 0
    ])
    error_message = "the read right must not move into the bucket and inventory policy"
  }
}

run "not_a_target_group_arn_is_refused" {
  command = plan
  variables {
    ingress_target_group_arns = ["arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/shop/0123456789abcdef"]
  }
  expect_failures = [var.ingress_target_group_arns]
}

run "a_repeated_arn_is_refused" {
  command = plan
  variables {
    ingress_target_group_arns = [
      "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/shop-80/0123456789abcdef",
      "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/shop-80/0123456789abcdef",
    ]
  }
  expect_failures = [var.ingress_target_group_arns]
}
