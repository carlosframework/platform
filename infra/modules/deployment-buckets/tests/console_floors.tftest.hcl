# The console floor for store write credentials (store write credential
# spec, 2026-11-25, §10): create-only and never deleted, for everyone, on
# exactly control/console-floors/. Each statement is checked whole.

mock_provider "aws" {}

override_resource {
  target = aws_s3_bucket.deployment
  values = { arn = "arn:aws:s3:::dep" }
}

variables {
  deployment_bucket_name = "dep"
  data_bucket_name       = "data"
}

run "console_floors_are_create_only_and_never_deleted" {
  command = plan

  assert {
    condition = jsonencode([
      for s in jsondecode(aws_s3_bucket_policy.deployment_box_records.policy).Statement : s if s.Sid == "ConsoleFloorsAreCreateOnly"
      ]) == jsonencode([{
        Action = "s3:PutObject"
        Condition = {
          Bool = { "s3:ObjectCreationOperation" = "true" }
          Null = { "s3:if-none-match" = "true" }
        }
        Effect    = "Deny"
        Principal = "*"
        Resource  = "arn:aws:s3:::dep/control/console-floors/*"
        Sid       = "ConsoleFloorsAreCreateOnly"
    }])
    error_message = "ConsoleFloorsAreCreateOnly must Deny, to everyone, every PutObject without If-None-Match on control/console-floors/ alone"
  }
  assert {
    condition = jsonencode([
      for s in jsondecode(aws_s3_bucket_policy.deployment_box_records.policy).Statement : s if s.Sid == "ConsoleFloorsAreNeverDeleted"
      ]) == jsonencode([{
        Action    = ["s3:DeleteObject", "s3:DeleteObjectVersion"]
        Effect    = "Deny"
        Principal = "*"
        Resource  = "arn:aws:s3:::dep/control/console-floors/*"
        Sid       = "ConsoleFloorsAreNeverDeleted"
    }])
    error_message = "ConsoleFloorsAreNeverDeleted must Deny, to everyone, both delete actions on control/console-floors/ alone"
  }
}
