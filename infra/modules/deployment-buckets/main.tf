# deployment-buckets: the durable heart of a CARLOS deployment — the
# deployment bucket (apps, releases, channels, instance records, host
# config; routing metadata only, nothing customer-shaped) paired with one
# regional data bucket (parked databases, WAL streams, leases, blobs —
# the residency promise). Boxes are disposable; these buckets are not,
# hence prevent_destroy, versioning, SSE, and a full public-access block
# on both.

# The deployment bucket: apps, releases, channels, instance records, host
# config. Routing metadata only — nothing customer-shaped rests here.
resource "aws_s3_bucket" "deployment" {
  bucket = var.deployment_bucket_name
  lifecycle { prevent_destroy = true }
}

# The regional data bucket: parked databases, WAL streams, leases, blobs.
# This bucket is the residency promise.
resource "aws_s3_bucket" "data" {
  bucket = var.data_bucket_name
  lifecycle { prevent_destroy = true }
}

resource "aws_s3_bucket_versioning" "deployment" {
  bucket = aws_s3_bucket.deployment.id
  versioning_configuration { status = "Enabled" }
}

resource "aws_s3_bucket_versioning" "data" {
  bucket = aws_s3_bucket.data.id
  versioning_configuration { status = "Enabled" }
}

resource "aws_s3_bucket_public_access_block" "deployment" {
  bucket                  = aws_s3_bucket.deployment.id
  block_public_acls       = true
  ignore_public_acls      = true
  block_public_policy     = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_public_access_block" "data" {
  bucket                  = aws_s3_bucket.data.id
  block_public_acls       = true
  ignore_public_acls      = true
  block_public_policy     = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_server_side_encryption_configuration" "deployment" {
  bucket = aws_s3_bucket.deployment.id
  rule {
    apply_server_side_encryption_by_default { sse_algorithm = "AES256" }
  }
}

resource "aws_s3_bucket_server_side_encryption_configuration" "data" {
  bucket = aws_s3_bucket.data.id
  rule {
    apply_server_side_encryption_by_default { sse_algorithm = "AES256" }
  }
}
