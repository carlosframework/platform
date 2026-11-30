# The two published floors (control/moves-protocol.json, with its
# authorization control/moves-protocol-auth.json, and
# control/seeds-protocol.json): every box role can write the whole
# deployment bucket, so without these statements tenant code that reaches
# a box role could publish a forged high floor or delete a real one (a
# deleted authorization tears the pair, and the console then refuses
# updates). Only operators write the moves floor pair; operators and the
# named consoles write the seeds floor (`carlos system seeds-floor
# publish` is a console door).
# Each statement is checked whole, so a wider key, another action or
# another exempt principal fails here.

mock_provider "aws" {}

override_resource {
  target = aws_s3_bucket.deployment
  values = { arn = "arn:aws:s3:::dep" }
}

variables {
  deployment_bucket_name = "dep"
  data_bucket_name       = "data"
}

run "only_operators_write_the_moves_floor" {
  command = plan
  variables {
    operator_role_arns           = ["arn:aws:iam::123456789012:role/operator-*"]
    seeds_floor_writer_role_arns = ["arn:aws:iam::123456789012:role/console"]
  }
  assert {
    condition = jsonencode([
      for s in jsondecode(aws_s3_bucket_policy.deployment_box_records.policy).Statement : s if s.Sid == "OnlyOperatorsWriteMovesFloor"
      ]) == jsonencode([{
        Action    = ["s3:PutObject", "s3:DeleteObject", "s3:DeleteObjectVersion"]
        Condition = { ArnNotLike = { "aws:PrincipalArn" = ["arn:aws:iam::123456789012:role/operator-*"] } }
        Effect    = "Deny"
        Principal = "*"
        Resource = [
          "arn:aws:s3:::dep/control/moves-protocol.json",
          "arn:aws:s3:::dep/control/moves-protocol-auth.json",
        ]
        Sid = "OnlyOperatorsWriteMovesFloor"
    }])
    error_message = "OnlyOperatorsWriteMovesFloor must Deny writes and deletes of the moves floor and its authorization (control/moves-protocol.json, control/moves-protocol-auth.json) alone to everyone but the operators; a console role is not exempt"
  }
  assert {
    condition = jsonencode([
      for s in jsondecode(aws_s3_bucket_policy.deployment_box_records.policy).Statement : s if s.Sid == "OnlyPublishersWriteSeedsFloor"
      ]) == jsonencode([{
        Action = ["s3:PutObject", "s3:DeleteObject", "s3:DeleteObjectVersion"]
        Condition = { ArnNotLike = { "aws:PrincipalArn" = [
          "arn:aws:iam::123456789012:role/operator-*",
          "arn:aws:iam::123456789012:role/console",
        ] } }
        Effect    = "Deny"
        Principal = "*"
        Resource  = "arn:aws:s3:::dep/control/seeds-protocol.json"
        Sid       = "OnlyPublishersWriteSeedsFloor"
    }])
    error_message = "OnlyPublishersWriteSeedsFloor must Deny writes and deletes of control/seeds-protocol.json alone to everyone but the operators and the named consoles"
  }
}

run "no_publishers_named_denies_everyone" {
  command = plan
  assert {
    condition = jsonencode([
      for s in jsondecode(aws_s3_bucket_policy.deployment_box_records.policy).Statement : s.Condition.ArnNotLike["aws:PrincipalArn"]
      if contains(["OnlyOperatorsWriteMovesFloor", "OnlyPublishersWriteSeedsFloor"], s.Sid)
    ]) == jsonencode([["arn:aws:iam::000000000000:role/nobody"], ["arn:aws:iam::000000000000:role/nobody"]])
    error_message = "With no operators and no consoles named, both floor statements must exempt nobody."
  }
}

run "wildcard_seeds_floor_writers_are_refused" {
  command = plan
  variables {
    seeds_floor_writer_role_arns = ["arn:aws:iam::123456789012:role/*"]
  }
  expect_failures = [var.seeds_floor_writer_role_arns]
}
