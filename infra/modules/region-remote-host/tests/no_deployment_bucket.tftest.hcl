# Platform #1007: the module never grants the host anything on the platform's
# deployment bucket, and a root that still sets deployment_bucket_arn is
# refused rather than silently ignored. The key status is pinnable so an
# apply cannot turn a switched-off key back on.

mock_provider "aws" {
  mock_resource "aws_s3_bucket" {
    defaults = {
      arn = "arn:aws:s3:::data"
    }
  }
}

variables {
  region_code      = "uk"
  data_bucket_name = "data"
}

run "policy_reaches_only_its_own_bucket" {
  command = plan

  assert {
    condition = alltrue(flatten([
      for s in jsondecode(aws_iam_user_policy.host.policy).Statement : [
        for r in flatten([s.Resource]) : r == "arn:aws:s3:::data" || r == "arn:aws:s3:::data/*"
      ]
    ]))
    error_message = "with no siblings, every statement must name only the host's own data bucket"
  }
}

run "deployment_bucket_arn_is_refused" {
  command = plan

  variables {
    deployment_bucket_arn = "arn:aws:s3:::carlos-platform"
  }

  expect_failures = [var.deployment_bucket_arn]
}

run "access_key_defaults_active" {
  command = plan

  assert {
    condition     = aws_iam_access_key.host.status == "Active"
    error_message = "the access key must default to Active"
  }
}

run "access_key_can_be_pinned_inactive" {
  command = plan

  variables {
    access_key_status = "Inactive"
  }

  assert {
    condition     = aws_iam_access_key.host.status == "Inactive"
    error_message = "access_key_status must set the key's status"
  }
}

run "access_key_status_refuses_other_values" {
  command = plan

  variables {
    access_key_status = "active"
  }

  expect_failures = [var.access_key_status]
}
