# Platform #336: the data bucket's noncurrent versions expire after
# data_noncurrent_days (7 by default, 7 at most), expired delete markers go,
# and current objects outside plain/r7/ never expire. Under plain/r7/, the
# daily plain copies, a current object expires after 7 days (plain-backup
# spec 2026-12-12 §4.7).

mock_provider "aws" {}

variables {
  deployment_bucket_name = "dep"
  data_bucket_name       = "data"
}

run "data_noncurrent_versions_expire_after_seven_days" {
  command = plan

  assert {
    condition = length([
      for r in aws_s3_bucket_lifecycle_configuration.data.rule : r
      if r.id == "expire-noncurrent" && r.status == "Enabled" &&
      one(r.noncurrent_version_expiration).noncurrent_days == 7 &&
      one(r.expiration).expired_object_delete_marker == true
    ]) == 1
    error_message = "the data bucket must expire noncurrent versions after 7 days and clear expired delete markers"
  }
  # Narrowed, it would keep every other version for good, the daily plain
  # copies' included. The mock provider answers an unset prefix with a made
  # up one, so this reads the module's own text.
  assert {
    condition     = length(regexall("id += \"expire-noncurrent\"\n +status += \"Enabled\"\n +filter \\{\\}\n", file("${path.module}/main.tf"))) == 1
    error_message = "expire-noncurrent must cover the whole data bucket"
  }
}

run "data_noncurrent_days_is_configurable" {
  command = plan

  variables {
    data_noncurrent_days = 3
  }

  assert {
    condition     = one([for r in aws_s3_bucket_lifecycle_configuration.data.rule : r if r.id == "expire-noncurrent"][0].noncurrent_version_expiration).noncurrent_days == 3
    error_message = "data_noncurrent_days must set the noncurrent expiry"
  }
}

run "data_noncurrent_days_refuses_zero" {
  command = plan

  variables {
    data_noncurrent_days = 0
  }

  expect_failures = [var.data_noncurrent_days]
}

# A plain copy's last version goes data_noncurrent_days after it stops being
# current, and the deletion promise counts on 7 at most (spec §4.5).
run "data_noncurrent_days_refuses_eight" {
  command = plan

  variables {
    data_noncurrent_days = 8
  }

  expect_failures = [var.data_noncurrent_days]
}

run "plain_r7_copies_expire_after_seven_days" {
  command = plan

  assert {
    condition     = jsonencode([for r in aws_s3_bucket_lifecycle_configuration.data.rule : one(r.filter).prefix if r.id == "expire-plain-r7"]) == jsonencode(["plain/r7/"])
    error_message = "expire-plain-r7 must cover exactly plain/r7/"
  }
  assert {
    condition     = jsonencode([for r in aws_s3_bucket_lifecycle_configuration.data.rule : one(r.expiration).days if r.id == "expire-plain-r7"]) == jsonencode([7])
    error_message = "a current object under plain/r7/ must expire after exactly 7 days"
  }
  assert {
    condition     = jsonencode([for r in aws_s3_bucket_lifecycle_configuration.data.rule : r.id if length([for e in r.expiration : e if e.days != null && e.days != 0]) > 0]) == jsonencode(["expire-plain-r7"])
    error_message = "no other rule may expire a current object in the data bucket"
  }
}
