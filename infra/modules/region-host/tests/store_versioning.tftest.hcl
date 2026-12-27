# Plan-time tests for the store versioning grant (store versioning spec §8.2,
# §9.4). mock_provider means no AWS account and no credentials: these assert
# what the module WOULD create.
#
# Statements are picked out by Effect and compared whole, as in
# store_conversion.tftest.hcl.
mock_provider "aws" {}

override_data {
  target = data.aws_vpcs.default
  values = { ids = ["vpc-0aaaaaaaaaaaaaaaa"] }
}

override_resource {
  target = aws_sqs_queue.terminations
  values = { arn = "arn:aws:sqs:eu-west-1:123456789012:carlos-test-host-terminations" }
}

override_resource {
  target = aws_iam_policy.host_store_versioning
  values = { arn = "arn:aws:iam::123456789012:policy/carlos-test-host-store-versioning" }
}

override_resource {
  target = aws_iam_policy.host_store_conversion
  values = { arn = "arn:aws:iam::123456789012:policy/carlos-test-host-store-conversion" }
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
  store_bucket_prefix   = "carlos-test-store-"
}

# Off, nothing is created and the boundary renders the bytes it always did:
# every store user in the account is bound to it.
run "off_by_default" {
  command = plan
  assert {
    condition     = length(aws_iam_policy.host_store_versioning) == 0 && length(aws_iam_role_policy_attachment.host_store_versioning) == 0
    error_message = "store_versioning defaults to false and must create and attach nothing"
  }
  assert {
    condition     = aws_iam_policy.store_user_boundary[0].policy == "{\"Statement\":[{\"Action\":[\"s3:ListBucket\",\"s3:GetBucketLocation\"],\"Effect\":\"Allow\",\"Resource\":\"arn:aws:s3:::carlos-test-store-*\"},{\"Action\":[\"s3:GetObject\",\"s3:PutObject\",\"s3:DeleteObject\"],\"Effect\":\"Allow\",\"Resource\":\"arn:aws:s3:::carlos-test-store-*/*\"}],\"Version\":\"2012-10-17\"}"
    error_message = "with store_versioning off the boundary must stay byte for byte what it was"
  }
}

run "on_grants_exactly_the_calls_the_versioner_makes" {
  command = plan
  variables {
    store_versioning = true
  }
  assert {
    condition     = aws_iam_policy.host_store_versioning[*].name == ["carlos-test-host-store-versioning"]
    error_message = "the policy is named <iam_name>-store-versioning"
  }
  assert {
    condition     = aws_iam_role_policy_attachment.host_store_versioning[*].role == ["carlos-test-host"] && aws_iam_role_policy_attachment.host_store_versioning[*].policy_arn == ["arn:aws:iam::123456789012:policy/carlos-test-host-store-versioning"]
    error_message = "the policy is attached to this host's role"
  }
  assert {
    condition = [
      for st in flatten([for p in aws_iam_policy.host_store_versioning : jsondecode(p.policy).Statement]) : st if st.Effect == "Allow"
      ] == [
      {
        Effect = "Allow"
        Action = [
          "s3:GetBucketVersioning",
          "s3:PutBucketVersioning",
          "s3:GetLifecycleConfiguration",
          "s3:PutLifecycleConfiguration",
          "s3:ListBucketVersions",
        ]
        Resource = "arn:aws:s3:::carlos-test-store-*"
      },
      {
        Effect   = "Allow"
        Action   = ["s3:DeleteObjectVersion", "s3:GetObjectVersion", "s3:PutObject"]
        Resource = "arn:aws:s3:::carlos-test-store-*/*"
      },
    ]
    error_message = "two Allows: the five bucket calls on store buckets, the three object calls on their objects, nothing else"
  }
  assert {
    condition = [
      for st in flatten([for p in aws_iam_policy.host_store_versioning : jsondecode(p.policy).Statement]) : st if st.Effect == "Deny"
      ] == [{
        Effect   = "Deny"
        Action   = ["s3:PutBucketVersioning", "s3:PutLifecycleConfiguration"]
        Resource = ["arn:aws:s3:::carlos-test-platform", "arn:aws:s3:::carlos-test-ie"]
    }]
    error_message = "one Deny: the two bucket writes, on the deployment bucket and the data bucket"
  }
}

# The store user boundary never allows an action that destroys history or
# changes versioning or lifecycle, whatever the switches say.
run "the_boundary_never_allows_history_actions" {
  command = plan
  variables {
    store_versioning = true
    store_conversion = true
  }
  assert {
    condition = length(setintersection(
      toset(flatten([for st in jsondecode(aws_iam_policy.store_user_boundary[0].policy).Statement : st.Action if st.Effect == "Allow"])),
      toset([
        "s3:DeleteObjectVersion", "s3:PutBucketVersioning", "s3:PutLifecycleConfiguration", "s3:PutBucketPolicy",
        "s3:DeleteBucketPolicy", "s3:PutBucketObjectLockConfiguration", "s3:PutObjectRetention",
        "s3:PutObjectLegalHold", "s3:BypassGovernanceRetention", "s3:PutReplicationConfiguration",
        "s3:DeleteBucket", "s3:GetObjectVersion", "s3:ListBucketVersions", "s3:*",
      ]),
    )) == 0
    error_message = "the store user boundary must never allow deleting a version or changing versioning, lifecycle or policy"
  }
}

run "no_deny_when_there_is_no_bucket_to_name" {
  command = plan
  variables {
    store_versioning      = true
    deployment_bucket_arn = ""
    data_bucket_arn       = ""
  }
  assert {
    condition = length([
      for st in flatten([for p in aws_iam_policy.host_store_versioning : jsondecode(p.policy).Statement]) : st if st.Effect == "Deny"
    ]) == 0
    error_message = "a Deny with an empty Resource list is not a valid policy"
  }
}

run "refused_without_a_store_prefix" {
  command = plan
  variables {
    store_versioning    = true
    store_bucket_prefix = ""
  }
  expect_failures = [aws_iam_policy.host_store_versioning]
}

run "refuses_a_broad_prefix" {
  command = plan
  variables {
    store_versioning    = true
    store_bucket_prefix = "carlos-"
  }
  expect_failures = [aws_iam_policy.host_store_versioning]
}

run "refuses_a_wildcard_prefix" {
  command = plan
  variables {
    store_versioning    = true
    store_bucket_prefix = "carlos-*-store-"
  }
  expect_failures = [aws_iam_policy.host_store_versioning]
}

run "refuses_a_deployment_bucket_under_the_prefix" {
  command = plan
  variables {
    store_versioning      = true
    store_bucket_prefix   = "carlos-store-"
    deployment_bucket_arn = "arn:aws:s3:::carlos-store-platform"
  }
  expect_failures = [aws_iam_policy.host_store_versioning]
}

run "refuses_a_data_bucket_under_the_prefix" {
  command = plan
  variables {
    store_versioning    = true
    store_bucket_prefix = "carlos-store-"
    data_bucket_arn     = "arn:aws:s3:::carlos-store-ie"
  }
  expect_failures = [aws_iam_policy.host_store_versioning]
}

run "refuses_a_sibling_staging_bucket_under_the_prefix" {
  command = plan
  variables {
    store_versioning     = true
    store_bucket_prefix  = "carlos-store-"
    sibling_staging_arns = ["arn:aws:s3:::carlos-store-uk"]
  }
  expect_failures = [aws_iam_policy.host_store_versioning]
}

run "refuses_an_overlapping_fleet_prefix_with_fleets_off" {
  command = plan
  variables {
    store_versioning            = true
    store_bucket_prefix         = "carlos-store-"
    managed_fleet_bucket_prefix = "carlos-store-fleet-"
  }
  expect_failures = [aws_iam_policy.host_store_versioning]
}

# single_box_generations (single-box generations plan, Task 1). The digest is
# of the fixed box's whole bucket policy with the switch off: a change to
# that policy updates it here. On, taking the one new statement away must
# leave the same policy.
run "single_box_generations_off_by_default" {
  command = plan
  assert {
    condition     = sha256(aws_iam_role_policy.host_buckets.policy) == "6c577140e56ed59491c6cd260c88019206770ed87733875e85c115dc2e8736fb"
    error_message = "with single_box_generations off a fixed box's bucket policy must stay byte for byte what it was"
  }
}

run "single_box_generations_grants_exact_backup_versions" {
  command = plan
  variables {
    single_box_generations = true
  }
  assert {
    condition = [
      for s in jsondecode(aws_iam_role_policy.host_buckets.policy).Statement : s
      if contains(flatten([s.Action]), "s3:GetObjectVersion")
      ] == [{
        Effect   = "Allow"
        Action   = ["s3:GetObjectVersion"]
        Resource = ["arn:aws:s3:::carlos-test-ie/instances/*/????/????????????????-????????????????.ltx"]
    }]
    error_message = "a single box reads old versions of database backup files in its data bucket, and of nothing else"
  }
  assert {
    condition = sha256(jsonencode({
      Version = "2012-10-17"
      Statement = [
        for s in jsondecode(aws_iam_role_policy.host_buckets.policy).Statement : s
        if !contains(flatten([s.Action]), "s3:GetObjectVersion")
      ]
    })) == "6c577140e56ed59491c6cd260c88019206770ed87733875e85c115dc2e8736fb"
    error_message = "single_box_generations adds one statement and changes nothing else"
  }
}
