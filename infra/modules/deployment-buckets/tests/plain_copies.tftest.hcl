# Daily plain copies (plain-backup spec 2026-12-12 §4.4, §4.7): a copy
# under plain/ in the data bucket is written create-only and deleted by
# nobody but the lifecycle rule, and only operators write the verdict that
# says a bucket is fit for copies (control/plain-verdicts/). Each statement
# is checked whole, so a wider key, another action or an exempt principal
# fails here. The module has no input that turns any of it off.

mock_provider "aws" {}

override_resource {
  target = aws_s3_bucket.deployment
  values = { arn = "arn:aws:s3:::dep" }
}

override_resource {
  target = aws_s3_bucket.data
  values = { arn = "arn:aws:s3:::data" }
}

variables {
  deployment_bucket_name = "dep"
  data_bucket_name       = "data"
}

run "plain_copies_are_create_only_and_never_deleted" {
  command = plan

  assert {
    condition = jsonencode([
      for s in jsondecode(aws_s3_bucket_policy.data_plain.policy).Statement : s if s.Sid == "PlainCopiesAreCreateOnly"
      ]) == jsonencode([{
        Action = "s3:PutObject"
        Condition = {
          Bool = { "s3:ObjectCreationOperation" = "true" }
          Null = { "s3:if-none-match" = "true" }
        }
        Effect    = "Deny"
        Principal = "*"
        Resource  = "arn:aws:s3:::data/plain/*"
        Sid       = "PlainCopiesAreCreateOnly"
    }])
    error_message = "PlainCopiesAreCreateOnly must Deny, to everyone, every PutObject without If-None-Match on the data bucket's plain/ alone"
  }
  assert {
    condition = jsonencode([
      for s in jsondecode(aws_s3_bucket_policy.data_plain.policy).Statement : s if s.Sid == "PlainCopiesAreNeverDeleted"
      ]) == jsonencode([{
        Action    = ["s3:DeleteObject", "s3:DeleteObjectVersion"]
        Effect    = "Deny"
        Principal = "*"
        Resource  = "arn:aws:s3:::data/plain/*"
        Sid       = "PlainCopiesAreNeverDeleted"
    }])
    error_message = "PlainCopiesAreNeverDeleted must Deny, to everyone, both delete actions on the data bucket's plain/ alone"
  }
  assert {
    condition     = length(jsondecode(aws_s3_bucket_policy.data_plain.policy).Statement) == 2
    error_message = "the data bucket's policy must hold the two plain/ statements and nothing else: a wider Deny there would stop leases and replicas"
  }
}

run "only_operators_write_plain_verdicts" {
  command = plan

  variables {
    operator_role_arns           = ["arn:aws:iam::123456789012:role/operator-*"]
    seeds_floor_writer_role_arns = ["arn:aws:iam::123456789012:role/console"]
    box_fence_writer_role_arns   = ["arn:aws:iam::123456789012:role/box"]
  }

  assert {
    condition = jsonencode([
      for s in jsondecode(aws_s3_bucket_policy.deployment_box_records.policy).Statement : s if s.Sid == "OnlyOperatorsWritePlainVerdicts"
      ]) == jsonencode([{
        Action    = ["s3:PutObject", "s3:DeleteObject", "s3:DeleteObjectVersion"]
        Condition = { ArnNotLike = { "aws:PrincipalArn" = ["arn:aws:iam::123456789012:role/operator-*"] } }
        Effect    = "Deny"
        Principal = "*"
        Resource  = "arn:aws:s3:::dep/control/plain-verdicts/*"
        Sid       = "OnlyOperatorsWritePlainVerdicts"
    }])
    error_message = "OnlyOperatorsWritePlainVerdicts must Deny writes and deletes under control/plain-verdicts/ alone to everyone but the operators; a console or box role is not exempt"
  }
}

run "no_operators_named_denies_every_verdict_writer" {
  command = plan

  assert {
    condition = jsonencode([
      for s in jsondecode(aws_s3_bucket_policy.deployment_box_records.policy).Statement : s if s.Sid == "OnlyOperatorsWritePlainVerdicts"
      ]) == jsonencode([{
        Action    = ["s3:PutObject", "s3:DeleteObject", "s3:DeleteObjectVersion"]
        Condition = { ArnNotLike = { "aws:PrincipalArn" = ["arn:aws:iam::000000000000:role/nobody"] } }
        Effect    = "Deny"
        Principal = "*"
        Resource  = "arn:aws:s3:::dep/control/plain-verdicts/*"
        Sid       = "OnlyOperatorsWritePlainVerdicts"
    }])
    error_message = "with no operators named, the same statement must Deny everyone: it exempts nobody"
  }
}

# Every input set away from its default at once: the rule and all three
# statements are still there. No switch may take the protection off copies
# that already exist.
run "no_input_removes_plain_protections" {
  command = plan

  variables {
    operator_role_arns           = ["arn:aws:iam::123456789012:role/operator-*"]
    seeds_floor_writer_role_arns = ["arn:aws:iam::123456789012:role/console"]
    box_fence_writer_role_arns   = ["arn:aws:iam::123456789012:role/box"]
    data_noncurrent_days         = 1
  }

  assert {
    condition = length([
      for r in aws_s3_bucket_lifecycle_configuration.data.rule : r
      if r.id == "expire-plain-r7" && r.status == "Enabled"
    ]) == 1
    error_message = "the plain/r7/ rule must be enabled whatever the inputs"
  }
  assert {
    condition = jsonencode([
      for s in jsondecode(aws_s3_bucket_policy.data_plain.policy).Statement : [s.Sid, s.Effect]
      ]) == jsonencode([
      ["PlainCopiesAreCreateOnly", "Deny"],
      ["PlainCopiesAreNeverDeleted", "Deny"],
    ])
    error_message = "both plain/ denies must be there whatever the inputs"
  }
  assert {
    condition = length([
      for s in jsondecode(aws_s3_bucket_policy.deployment_box_records.policy).Statement : s
      if s.Sid == "OnlyOperatorsWritePlainVerdicts" && s.Effect == "Deny"
    ]) == 1
    error_message = "the verdict prefix must be operator-only whatever the inputs"
  }
}
