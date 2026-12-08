# Inference plan 3 Task 8 (spec §5.1, D2): the gateway's litestream replica
# lives under inference/ in the versioned deployment bucket. Its noncurrent
# versions expire 7 days after they are replaced (the data buckets' restore
# window, #336), abandoned multipart uploads and expired delete markers go,
# and current objects never expire.

mock_provider "aws" {}

variables {
  deployment_bucket_name = "dep"
  data_bucket_name       = "data"
}

run "inference_replica_noncurrent_versions_expire" {
  command = plan

  assert {
    condition = length([
      for r in aws_s3_bucket_lifecycle_configuration.deployment.rule : r
      if r.id == "inference-replica-noncurrent" && r.status == "Enabled" &&
      one(r.filter).prefix == "inference/" &&
      one(r.noncurrent_version_expiration).noncurrent_days == 7 &&
      one(r.abort_incomplete_multipart_upload).days_after_initiation == 7 &&
      length(r.expiration) == 0
    ]) == 1
    error_message = "inference/ must expire noncurrent versions 7 days after they are replaced, abort stale multipart uploads, and never expire current objects"
  }

  assert {
    condition = length([
      for r in aws_s3_bucket_lifecycle_configuration.deployment.rule : r
      if r.id == "inference-replica-delete-markers" && r.status == "Enabled" &&
      one(r.filter).prefix == "inference/" &&
      one(r.expiration).expired_object_delete_marker == true &&
      length(r.noncurrent_version_expiration) == 0
    ]) == 1
    error_message = "inference/ must remove expired delete markers, and nothing else, in a rule of its own"
  }
}
