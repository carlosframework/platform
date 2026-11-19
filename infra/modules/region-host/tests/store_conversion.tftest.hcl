# Plan-time tests for the media conversion grant. mock_provider means no AWS
# account and no credentials: these assert what the module WOULD create.
#
# The statements are picked out by Effect and compared whole, so a statement
# that is missing or extra fails an assertion instead of an index lookup.
mock_provider "aws" {}

override_data {
  target = data.aws_vpcs.default
  values = { ids = ["vpc-0aaaaaaaaaaaaaaaa"] }
}

# The termination queue's ARN feeds an EventBridge target, which the provider
# validates as an ARN; the mock's random string is not one.
override_resource {
  target = aws_sqs_queue.terminations
  values = { arn = "arn:aws:sqs:eu-west-1:123456789012:carlos-test-host-terminations" }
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

# Off, the boundary must render the very bytes it rendered before the switch
# existed: every store user in the account is bound to this document.
run "off_by_default" {
  command = plan
  assert {
    condition     = length(aws_iam_policy.host_store_conversion) == 0
    error_message = "store_conversion defaults to false and must create nothing"
  }
  assert {
    condition     = length(aws_iam_role_policy_attachment.host_store_conversion) == 0
    error_message = "store_conversion defaults to false and must attach nothing"
  }
  assert {
    condition     = aws_iam_policy.store_user_boundary[0].policy == "{\"Statement\":[{\"Action\":[\"s3:ListBucket\",\"s3:GetBucketLocation\"],\"Effect\":\"Allow\",\"Resource\":\"arn:aws:s3:::carlos-test-store-*\"},{\"Action\":[\"s3:GetObject\",\"s3:PutObject\",\"s3:DeleteObject\"],\"Effect\":\"Allow\",\"Resource\":\"arn:aws:s3:::carlos-test-store-*/*\"}],\"Version\":\"2012-10-17\"}"
    error_message = "with store_conversion off the boundary must stay byte for byte what it was"
  }
}

run "on_grants_exactly_the_nine_bucket_settings_actions" {
  command = plan
  variables {
    store_conversion = true
  }
  assert {
    condition     = length(aws_iam_policy.host_store_conversion) == 1
    error_message = "store_conversion = true must create the conversion policy"
  }
  assert {
    condition     = aws_iam_policy.host_store_conversion[*].name == ["carlos-test-host-store-conversion"]
    error_message = "the policy is named <iam_name>-store-conversion"
  }
  assert {
    condition     = aws_iam_role_policy_attachment.host_store_conversion[*].role == ["carlos-test-host"]
    error_message = "the policy is attached to this host's role"
  }
  assert {
    condition     = aws_iam_role_policy_attachment.host_store_conversion[*].policy_arn == ["arn:aws:iam::123456789012:policy/carlos-test-host-store-conversion"]
    error_message = "the attachment names the conversion policy"
  }
  assert {
    condition = [
      for st in flatten([for p in aws_iam_policy.host_store_conversion : jsondecode(p.policy).Statement]) : st if st.Effect == "Allow"
      ] == [{
        Effect = "Allow"
        Action = [
          "s3:GetBucketPolicy",
          "s3:GetEncryptionConfiguration",
          "s3:GetBucketVersioning",
          "s3:GetBucketCORS",
          "s3:PutBucketCORS",
          "s3:GetLifecycleConfiguration",
          "s3:PutLifecycleConfiguration",
          "s3:GetBucketTagging",
          "s3:PutBucketTagging",
        ]
        Resource = "arn:aws:s3:::carlos-test-store-*"
    }]
    error_message = "one Allow: exactly the nine actions internal/mediaaws calls, on buckets under the store prefix and nothing else"
  }
  assert {
    condition = length(flatten([
      for st in flatten([for p in aws_iam_policy.host_store_conversion : jsondecode(p.policy).Statement]) : st.Action if st.Effect == "Allow"
    ])) == 9
    error_message = "the grant is nine actions"
  }
}

# Defence in depth behind the prefix refusals below: the deployment's own
# buckets are refused by name.
run "on_denies_settings_writes_on_the_deployment_buckets" {
  command = plan
  variables {
    store_conversion = true
  }
  assert {
    condition = [
      for st in flatten([for p in aws_iam_policy.host_store_conversion : jsondecode(p.policy).Statement]) : st if st.Effect == "Deny"
      ] == [{
        Effect   = "Deny"
        Action   = ["s3:PutBucketCORS", "s3:PutLifecycleConfiguration", "s3:PutBucketTagging"]
        Resource = ["arn:aws:s3:::carlos-test-platform", "arn:aws:s3:::carlos-test-ie"]
    }]
    error_message = "one Deny: the three settings writes, on the deployment bucket and the data bucket"
  }
}

# An empty ARN in a Resource list is a policy IAM refuses, so it is left out,
# and a Deny with nothing to name is left out whole.
run "the_deny_skips_an_empty_deployment_bucket" {
  command = plan
  variables {
    store_conversion      = true
    deployment_bucket_arn = ""
  }
  assert {
    condition = [
      for st in flatten([for p in aws_iam_policy.host_store_conversion : jsondecode(p.policy).Statement]) : st.Resource if st.Effect == "Deny"
    ] == [["arn:aws:s3:::carlos-test-ie"]]
    error_message = "with no deployment bucket the Deny names the data bucket alone"
  }
}

run "the_deny_skips_an_empty_data_bucket" {
  command = plan
  variables {
    store_conversion = true
    data_bucket_arn  = ""
  }
  assert {
    condition = [
      for st in flatten([for p in aws_iam_policy.host_store_conversion : jsondecode(p.policy).Statement]) : st.Resource if st.Effect == "Deny"
    ] == [["arn:aws:s3:::carlos-test-platform"]]
    error_message = "with no data bucket the Deny names the deployment bucket alone"
  }
}

run "no_deny_when_there_is_no_bucket_to_name" {
  command = plan
  variables {
    store_conversion      = true
    deployment_bucket_arn = ""
    data_bucket_arn       = ""
  }
  assert {
    condition = length([
      for st in flatten([for p in aws_iam_policy.host_store_conversion : jsondecode(p.policy).Statement]) : st if st.Effect == "Deny"
    ]) == 0
    error_message = "a Deny with an empty Resource list is not a valid policy"
  }
  assert {
    condition = length([
      for st in flatten([for p in aws_iam_policy.host_store_conversion : jsondecode(p.policy).Statement]) : st if st.Effect == "Allow"
    ]) == 1
    error_message = "the Allow stays when there is nothing to deny"
  }
}

# On, the boundary gains the two multipart actions on the object statement and
# not one other byte.
run "on_adds_only_the_multipart_actions_to_the_boundary" {
  command = plan
  variables {
    store_conversion = true
  }
  assert {
    condition     = aws_iam_policy.store_user_boundary[0].policy == "{\"Statement\":[{\"Action\":[\"s3:ListBucket\",\"s3:GetBucketLocation\"],\"Effect\":\"Allow\",\"Resource\":\"arn:aws:s3:::carlos-test-store-*\"},{\"Action\":[\"s3:GetObject\",\"s3:PutObject\",\"s3:DeleteObject\",\"s3:AbortMultipartUpload\",\"s3:ListMultipartUploadParts\"],\"Effect\":\"Allow\",\"Resource\":\"arn:aws:s3:::carlos-test-store-*/*\"}],\"Version\":\"2012-10-17\"}"
    error_message = "with store_conversion on the boundary is the old document plus the two multipart actions on the object statement"
  }
}

run "refused_without_a_store_prefix" {
  command = plan
  variables {
    store_conversion    = true
    store_bucket_prefix = ""
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

# The switch needs a prefix used only for stores. No root can list every bucket
# a broad prefix would match, so a broad prefix is refused outright.
run "accepts_a_dedicated_store_prefix" {
  command = plan
  variables {
    store_conversion    = true
    store_bucket_prefix = "carlos-store-"
  }
  assert {
    condition = [
      for st in flatten([for p in aws_iam_policy.host_store_conversion : jsondecode(p.policy).Statement]) : st.Resource if st.Effect == "Allow"
    ] == ["arn:aws:s3:::carlos-store-*"]
    error_message = "carlos-store- is a dedicated store prefix and the Allow follows it"
  }
}

run "refuses_a_broad_prefix" {
  command = plan
  variables {
    store_conversion    = true
    store_bucket_prefix = "carlos-"
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

run "refuses_a_prefix_with_store_in_the_middle" {
  command = plan
  variables {
    store_conversion    = true
    store_bucket_prefix = "carlos-store-test-"
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

run "refuses_a_prefix_with_no_name_before_store" {
  command = plan
  variables {
    store_conversion    = true
    store_bucket_prefix = "-store-"
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

run "refuses_a_wildcard_prefix" {
  command = plan
  variables {
    store_conversion    = true
    store_bucket_prefix = "carlos-*-store-"
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

run "refuses_a_single_character_wildcard_prefix" {
  command = plan
  variables {
    store_conversion    = true
    store_bucket_prefix = "carlos-?-store-"
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

run "refuses_a_policy_variable_prefix" {
  command = plan
  variables {
    store_conversion    = true
    store_bucket_prefix = "$${aws:username}-store-"
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

run "refuses_an_upper_case_prefix" {
  command = plan
  variables {
    store_conversion    = true
    store_bucket_prefix = "Carlos-store-"
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

run "refuses_a_deployment_bucket_under_the_prefix" {
  command = plan
  variables {
    store_conversion      = true
    store_bucket_prefix   = "carlos-store-"
    deployment_bucket_arn = "arn:aws:s3:::carlos-store-platform"
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

run "refuses_a_data_bucket_under_the_prefix" {
  command = plan
  variables {
    store_conversion    = true
    store_bucket_prefix = "carlos-store-"
    data_bucket_arn     = "arn:aws:s3:::carlos-store-ie"
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

run "refuses_a_sibling_staging_bucket_under_the_prefix" {
  command = plan
  variables {
    store_conversion     = true
    store_bucket_prefix  = "carlos-store-"
    sibling_staging_arns = ["arn:aws:s3:::carlos-store-uk"]
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

# Fleet buckets outlive the fleet switch, so a fleet prefix that overlaps the
# store prefix is refused with managed fleets off too, in either direction.
run "refuses_a_fleet_prefix_equal_to_the_store_prefix_with_fleets_off" {
  command = plan
  variables {
    store_conversion            = true
    store_bucket_prefix         = "carlos-store-"
    managed_fleet_bucket_prefix = "carlos-store-"
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

run "refuses_a_fleet_prefix_inside_the_store_prefix_with_fleets_off" {
  command = plan
  variables {
    store_conversion            = true
    store_bucket_prefix         = "carlos-store-"
    managed_fleet_bucket_prefix = "carlos-store-fleet-"
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

run "refuses_a_store_prefix_inside_the_fleet_prefix_with_fleets_off" {
  command = plan
  variables {
    store_conversion            = true
    store_bucket_prefix         = "carlos-fleet-media-store-"
    managed_fleet_bucket_prefix = "carlos-fleet-"
  }
  expect_failures = [aws_iam_policy.host_store_conversion]
}

run "accepts_separate_fleet_and_store_prefixes_with_fleets_off" {
  command = plan
  variables {
    store_conversion            = true
    store_bucket_prefix         = "carlos-store-"
    managed_fleet_bucket_prefix = "carlos-fleet-"
  }
  assert {
    condition     = length(aws_iam_policy.host_store_conversion) == 1
    error_message = "a fleet prefix that does not overlap the store prefix is accepted"
  }
}

# Off, the prefix rules do not apply: every prefix plans as it did before.
run "off_accepts_an_overlapping_fleet_prefix" {
  command = plan
  variables {
    store_bucket_prefix         = "carlos-store-"
    managed_fleet_bucket_prefix = "carlos-store-"
  }
  assert {
    condition     = length(aws_iam_policy.host_store_conversion) == 0 && length(aws_iam_role_policy.host_store) == 1
    error_message = "with the switch and managed fleets off an overlapping fleet prefix plans as it did before"
  }
}

run "off_accepts_a_broad_prefix" {
  command = plan
  variables {
    store_bucket_prefix = "carlos-"
  }
  assert {
    condition     = length(aws_iam_policy.host_store_conversion) == 0 && length(aws_iam_role_policy.host_store) == 1
    error_message = "with the switch off a broad prefix keeps working and gets no conversion grant"
  }
}

run "off_accepts_a_wildcard_prefix" {
  command = plan
  variables {
    store_bucket_prefix = "carlos-*"
  }
  assert {
    condition     = length(aws_iam_policy.host_store_conversion) == 0 && length(aws_iam_role_policy.host_store) == 1
    error_message = "with the switch off and no managed fleets a wildcard prefix plans as it did before"
  }
}

run "off_accepts_a_deployment_bucket_under_the_prefix" {
  command = plan
  variables {
    store_bucket_prefix   = "carlos-store-"
    deployment_bucket_arn = "arn:aws:s3:::carlos-store-platform"
  }
  assert {
    condition     = length(aws_iam_policy.host_store_conversion) == 0 && length(aws_iam_role_policy.host_store) == 1
    error_message = "with the switch off an overlapping deployment bucket plans as it did before"
  }
}
