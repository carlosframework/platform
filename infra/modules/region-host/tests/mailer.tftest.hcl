# Plan-time tests for the box-local mailer's IAM user (platform mail
# submission plan, Task 8). mock_provider: no AWS account, no credentials.
# These assert what the module WOULD create. Run them with Terraform 1.14
# (`terraform test`): OpenTofu 1.12.3 refuses the keyed override_data
# targets the module's other test files use, and fails the whole directory.
mock_provider "aws" {}

override_data {
  target = data.aws_vpcs.default
  values = { ids = ["vpc-0aaaaaaaaaaaaaaaa"] }
}

override_data {
  target = data.aws_caller_identity.current
  values = { account_id = "271376211898" }
}

override_data {
  target = data.aws_region.current
  values = { region = "eu-west-1" }
}

override_resource {
  target = aws_sqs_queue.terminations
  values = { arn = "arn:aws:sqs:eu-west-1:271376211898:carlos-test-host-terminations" }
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
  ssm_parameter_arn     = "arn:aws:ssm:eu-west-1:271376211898:parameter/carlos/*"
}

run "mailer_off_by_default" {
  command = plan
  assert {
    condition     = length(aws_iam_user.mailer) == 0 && length(aws_iam_user_policy.mailer) == 0
    error_message = "mailer unset must create no user and no policy"
  }
  assert {
    condition     = output.mailer_user_name == null
    error_message = "mailer unset: no user name"
  }
}

run "mailer_on" {
  command = plan
  variables {
    mailer = {
      ses_region               = "eu-west-1"
      ses_account_id           = "271376211898"
      deployment_bucket_region = "eu-west-1"
    }
  }
  assert {
    condition     = aws_iam_user.mailer[0].name == "carlos-mailer-eu-west-1" && aws_iam_user.mailer[0].path == "/carlos-mailer/"
    error_message = "the user is carlos-mailer-<region> under /carlos-mailer/"
  }
  assert {
    condition     = output.mailer_user_name == "carlos-mailer-eu-west-1"
    error_message = "mailer_user_name names the user"
  }
  assert {
    condition     = aws_iam_user_policy.mailer[0].user == "carlos-mailer-eu-west-1" && aws_iam_user_policy.mailer[0].name == "carlos-mailer"
    error_message = "the policy is the mailer user's own, named carlos-mailer"
  }
  assert {
    condition     = length(jsondecode(aws_iam_user_policy.mailer[0].policy).Statement) == 2
    error_message = "exactly two statements"
  }
  assert {
    condition = jsondecode(aws_iam_user_policy.mailer[0].policy).Statement[0].Action == ["ses:SendRawEmail"] && toset(jsondecode(aws_iam_user_policy.mailer[0].policy).Statement[0].Resource) == toset([
      "arn:aws:ses:eu-west-1:271376211898:identity/*",
      "arn:aws:ses:eu-west-1:271376211898:configuration-set/carlos-*",
      "arn:aws:ses:eu-west-1:271376211898:tenant/carlos-*/*",
    ])
    error_message = "statement 1 is ses:SendRawEmail only, on identity/*, configuration-set/carlos-* and tenant/carlos-*/* in the mail region"
  }
  assert {
    condition     = !can(jsondecode(aws_iam_user_policy.mailer[0].policy).Statement[0].Condition)
    error_message = "no condition on the send until the tenant backfill (gap G5)"
  }
  assert {
    condition = jsondecode(aws_iam_user_policy.mailer[0].policy).Statement[1].Action == ["s3:GetObject"] && toset(jsondecode(aws_iam_user_policy.mailer[0].policy).Statement[1].Resource) == toset([
      "arn:aws:s3:::carlos-test-platform/apps/*/*/email/senders/*",
      "arn:aws:s3:::carlos-test-platform/apps/*/*/instances/*",
      "arn:aws:s3:::carlos-test-platform/accounts/*/email/domains/*",
    ])
    error_message = "statement 2 is s3:GetObject only, on the sender, instance and domain records"
  }
  assert {
    condition = alltrue([for s in jsondecode(aws_iam_user_policy.mailer[0].policy).Statement : alltrue([
      for a in s.Action : !contains(["s3:ListBucket", "s3:PutObject", "s3:DeleteObject", "ses:SendEmail", "s3:*", "ses:*", "*"], a) && !startswith(a, "s3:Put") && !startswith(a, "iam:")
    ])])
    error_message = "no s3:ListBucket, no s3:Put*, no delete, no ses:SendEmail, no IAM, no wildcard action"
  }
  assert {
    condition     = length(aws_ssm_parameter.group_mail_region) == 0 && length(aws_ssm_parameter.group_deployment_region) == 0
    error_message = "a fixed box gets its regions from its operator-written host.env, not from parameters"
  }
}

run "mailer_kms_bucket_adds_decrypt_via_s3" {
  command = plan
  variables {
    mailer = {
      ses_region                    = "eu-west-1"
      ses_account_id                = "271376211898"
      deployment_bucket_region      = "us-east-1"
      deployment_bucket_kms_key_arn = "arn:aws:kms:us-east-1:271376211898:key/11111111-2222-3333-4444-555555555555"
    }
  }
  assert {
    condition     = length(jsondecode(aws_iam_user_policy.mailer[0].policy).Statement) == 3 && jsondecode(aws_iam_user_policy.mailer[0].policy).Statement[2].Action == ["kms:Decrypt"] && jsondecode(aws_iam_user_policy.mailer[0].policy).Statement[2].Condition.StringEquals["kms:ViaService"] == "s3.us-east-1.amazonaws.com"
    error_message = "an SSE-KMS bucket adds kms:Decrypt on its key, through S3 in the bucket's region only"
  }
}

run "mailer_in_another_account_is_refused" {
  command = plan
  variables {
    mailer = {
      ses_region               = "eu-west-1"
      ses_account_id           = "123456789012"
      deployment_bucket_region = "eu-west-1"
    }
  }
  expect_failures = [aws_iam_user.mailer]
}

run "mailer_bad_region_fails_validation" {
  command = plan
  variables {
    mailer = {
      ses_region               = "EU"
      ses_account_id           = "271376211898"
      deployment_bucket_region = "eu-west-1"
    }
  }
  expect_failures = [var.mailer]
}

run "host_role_has_no_ses_from_mailer" {
  command = plan
  variables {
    mailer = {
      ses_region               = "eu-west-1"
      ses_account_id           = "271376211898"
      deployment_bucket_region = "eu-west-1"
    }
  }
  # The console's own ses:SendEmail (console_mail_from) is the only SES the
  # host role may hold, and it is off here; the mailer's grant is the
  # user's. TestMailerInfraGrantsOnlyTheUser (internal/awsmanaged) checks
  # every .tf file for the rest: SendRawEmail only in mailer.tf, and no
  # access key resource anywhere.
  assert {
    condition     = length(aws_iam_role_policy.host_console_mail) == 0
    error_message = "the host role gains no SES from the mailer"
  }
}
