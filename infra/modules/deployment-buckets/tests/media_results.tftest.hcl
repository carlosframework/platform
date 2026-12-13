# Video conversion spec §11 A8 (drills F1, F2): the deployment bucket
# expires everything under media-results/: current versions a day after
# they are written, noncurrent versions a day after they become noncurrent,
# and expired delete markers. The console's cleanup deletes every version;
# these rules are the backstop. S3 replaces a bucket's whole lifecycle
# configuration on every write, so the rules join the one resource and
# every rule that was there stays exactly as it was.

mock_provider "aws" {}

variables {
  deployment_bucket_name = "dep"
  data_bucket_name       = "data"
}

run "media_results_expire_with_their_versions_and_markers" {
  command = plan

  assert {
    condition = length([
      for r in aws_s3_bucket_lifecycle_configuration.deployment.rule : r
      if r.id == "media-results-expire" && r.status == "Enabled" &&
      one(r.filter).prefix == "media-results/" &&
      one(r.expiration).days == 1 &&
      one(r.noncurrent_version_expiration).noncurrent_days == 1 &&
      one(r.abort_incomplete_multipart_upload).days_after_initiation == 1
    ]) == 1
    error_message = "media-results/ must expire current versions after 1 day and noncurrent versions 1 day after they become noncurrent"
  }

  assert {
    condition = length([
      for r in aws_s3_bucket_lifecycle_configuration.deployment.rule : r
      if r.id == "media-results-delete-markers" && r.status == "Enabled" &&
      one(r.filter).prefix == "media-results/" &&
      one(r.expiration).expired_object_delete_marker == true &&
      length(r.noncurrent_version_expiration) == 0
    ]) == 1
    error_message = "media-results/ must remove expired delete markers"
  }
}

run "the_existing_rules_are_unchanged" {
  command = plan

  assert {
    condition = (
      length(aws_s3_bucket_lifecycle_configuration.deployment.rule) == 7 &&
      toset([for r in aws_s3_bucket_lifecycle_configuration.deployment.rule : r.id]) == toset([
        "geoip-noncurrent", "db-reads-expire", "db-reads-delete-markers",
        "media-results-expire", "media-results-delete-markers",
        "inference-replica-noncurrent", "inference-replica-delete-markers",
      ])
    )
    error_message = "the deployment bucket's lifecycle holds exactly the geoip, db-reads, media-results and inference replica rules"
  }

  assert {
    condition = length([
      for r in aws_s3_bucket_lifecycle_configuration.deployment.rule : r
      if r.id == "geoip-noncurrent" && r.status == "Enabled" &&
      one(r.filter).prefix == "control/geoip/" &&
      length(r.expiration) == 0 &&
      one(r.noncurrent_version_expiration).noncurrent_days == 1 &&
      one(r.abort_incomplete_multipart_upload).days_after_initiation == 1
    ]) == 1
    error_message = "the control/geoip/ rule must stay as it was"
  }

  assert {
    condition = length([
      for r in aws_s3_bucket_lifecycle_configuration.deployment.rule : r
      if r.id == "db-reads-expire" && r.status == "Enabled" &&
      one(r.filter).prefix == "db-reads/" &&
      one(r.expiration).days == 1 &&
      one(r.noncurrent_version_expiration).noncurrent_days == 1 &&
      one(r.abort_incomplete_multipart_upload).days_after_initiation == 1
    ]) == 1
    error_message = "the db-reads/ expiry rule must stay as it was"
  }

  assert {
    condition = length([
      for r in aws_s3_bucket_lifecycle_configuration.deployment.rule : r
      if r.id == "db-reads-delete-markers" && r.status == "Enabled" &&
      one(r.filter).prefix == "db-reads/" &&
      one(r.expiration).expired_object_delete_marker == true
    ]) == 1
    error_message = "the db-reads/ delete-marker rule must stay as it was"
  }

  # The data bucket's configuration is its own resource and holds its own
  # two rules (data_lifecycle.tftest.hcl).
  assert {
    condition = (
      length(aws_s3_bucket_lifecycle_configuration.data.rule) == 2 &&
      toset([for r in aws_s3_bucket_lifecycle_configuration.data.rule : r.id]) == toset(["expire-noncurrent", "expire-plain-r7"])
    )
    error_message = "the data bucket's lifecycle holds exactly the noncurrent rule and the plain copies rule"
  }
}
