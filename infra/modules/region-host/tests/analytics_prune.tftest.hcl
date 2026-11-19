# Plan-time tests for the console's analytics version-prune grant
# (aws_iam_policy.host_analytics_prune). mock_provider means no AWS
# account and no credentials: these assert what the module WOULD create.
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

override_resource {
  target = aws_iam_policy.host_analytics_prune
  values = { arn = "arn:aws:iam::123456789012:policy/carlos-test-host-analytics-prune" }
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

run "off_by_default" {
  command = plan
  assert {
    condition     = length(aws_iam_policy.host_analytics_prune) == 0
    error_message = "enable_analytics_version_prune defaults to false and must create no policy"
  }
  assert {
    condition     = length(aws_iam_role_policy_attachment.host_analytics_prune) == 0
    error_message = "enable_analytics_version_prune defaults to false and must attach no policy"
  }
  # Off, the host's bucket policy still grants no version action on the
  # deployment bucket at all.
  assert {
    condition = alltrue([
      for s in jsondecode(aws_iam_role_policy.host_buckets.policy).Statement :
      !(contains(flatten([s.Action]), "s3:ListBucketVersions") || contains(flatten([s.Action]), "s3:DeleteObjectVersion")) ||
      !anytrue([for r in flatten([s.Resource]) : startswith(r, "arn:aws:s3:::carlos-test-platform")])
    ])
    error_message = "with the prune grant off, no deployment-bucket version action may appear in host_buckets"
  }
}

run "on_grants_exactly_the_analytics_day_versions" {
  command = plan
  variables {
    enable_analytics_version_prune = true
  }
  assert {
    condition     = length(aws_iam_policy.host_analytics_prune) == 1
    error_message = "enable_analytics_version_prune = true must create one policy"
  }
  assert {
    condition     = aws_iam_policy.host_analytics_prune[*].name == ["carlos-test-host-analytics-prune"]
    error_message = "the policy is named <iam_name>-analytics-prune"
  }
  assert {
    condition     = aws_iam_role_policy_attachment.host_analytics_prune[*].role == ["carlos-test-host"]
    error_message = "the policy is attached to this host's role"
  }
  assert {
    condition     = aws_iam_role_policy_attachment.host_analytics_prune[*].policy_arn == ["arn:aws:iam::123456789012:policy/carlos-test-host-analytics-prune"]
    error_message = "the attachment names the analytics prune policy"
  }
  # The whole policy, literally: version listing on the deployment bucket
  # held to s3:prefix apps/*, version deletion on exactly the analytics day
  # file pattern, and nothing else.
  assert {
    condition = jsonencode(flatten([for p in aws_iam_policy.host_analytics_prune : jsondecode(p.policy).Statement])) == jsonencode([
      {
        Action    = ["s3:ListBucketVersions"]
        Condition = { StringLike = { "s3:prefix" = "apps/*" } }
        Effect    = "Allow"
        Resource  = ["arn:aws:s3:::carlos-test-platform"]
        Sid       = "AnalyticsDayVersionList"
      },
      {
        Action   = ["s3:DeleteObjectVersion"]
        Effect   = "Allow"
        Resource = ["arn:aws:s3:::carlos-test-platform/apps/*/*/analytics/*/days/*"]
        Sid      = "AnalyticsDayVersionDelete"
      },
    ])
    error_message = "the prune grant must be exactly ListBucketVersions (s3:prefix apps/*) on the deployment bucket and DeleteObjectVersion on apps/*/*/analytics/*/days/*"
  }
  # Nothing in it reaches the data bucket.
  assert {
    condition = alltrue([
      for s in flatten([for p in aws_iam_policy.host_analytics_prune : jsondecode(p.policy).Statement]) :
      alltrue([for r in flatten([s.Resource]) : !startswith(r, "arn:aws:s3:::carlos-test-ie")])
    ])
    error_message = "the prune grant must not name the data bucket"
  }
  # The data-bucket version grants in host_buckets are unchanged by the
  # switch: the same three statements, the same resources.
  assert {
    condition = jsonencode([
      for s in jsondecode(aws_iam_role_policy.host_buckets.policy).Statement : s
      if contains(flatten([s.Action]), "s3:GetObjectVersion") || contains(flatten([s.Action]), "s3:DeleteObjectVersion") || contains(flatten([s.Action]), "s3:ListBucketVersions")
      ]) == jsonencode([
      {
        Action   = ["s3:GetObjectVersion"]
        Effect   = "Allow"
        Resource = ["arn:aws:s3:::carlos-test-ie/*"]
        Sid      = "PullDoorObjectVersions"
      },
      {
        Action   = ["s3:DeleteObjectVersion"]
        Effect   = "Allow"
        Resource = ["arn:aws:s3:::carlos-test-ie/*"]
      },
      {
        Action   = ["s3:ListBucketVersions"]
        Effect   = "Allow"
        Resource = ["arn:aws:s3:::carlos-test-ie"]
        Sid      = "PullDoorVersionList"
      },
    ])
    error_message = "the data bucket's version grants in host_buckets must be unchanged with the prune grant on"
  }
  # And the object grants on both buckets are the same as ever.
  assert {
    condition = jsonencode(jsondecode(aws_iam_role_policy.host_buckets.policy).Statement[0]) == jsonencode({
      Action   = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]
      Effect   = "Allow"
      Resource = ["arn:aws:s3:::carlos-test-platform/*", "arn:aws:s3:::carlos-test-ie/*"]
    })
    error_message = "the bucket object grants must be unchanged with the prune grant on"
  }
}
