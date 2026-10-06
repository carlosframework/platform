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

# --- Box records (region HA spec 1 §5.1) -----------------------------------
# control/boxes/<id>.json binds a box's name to one AWS instance, and
# control/boxes/<id>.bind.json is an operator's word for a legacy label.
# Both are written once and never changed. Storage enforces that, so no
# bug or stolen box credential can rebind a name to another machine.
#
# EVERY statement here names control/boxes/ and nothing wider. A broad Deny
# on this bucket has broken lease releases before.

resource "aws_s3_bucket_policy" "deployment_box_records" {
  bucket     = aws_s3_bucket.deployment.id
  depends_on = [aws_s3_bucket_public_access_block.deployment]
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        # A record or bind may be created, never replaced. The qualifier
        # leaves multipart preparation alone and still covers its completion.
        Sid       = "BoxRecordsAreCreateOnly"
        Effect    = "Deny"
        Principal = "*"
        Action    = "s3:PutObject"
        Resource  = "${aws_s3_bucket.deployment.arn}/control/boxes/*"
        Condition = {
          Null = { "s3:if-none-match" = "true" }
          Bool = { "s3:ObjectCreationOperation" = "true" }
        }
      },
      {
        Sid       = "BoxRecordsAreNeverDeleted"
        Effect    = "Deny"
        Principal = "*"
        Action    = ["s3:DeleteObject", "s3:DeleteObjectVersion"]
        Resource  = "${aws_s3_bucket.deployment.arn}/control/boxes/*"
      },
      {
        # With no operators named, the list is one ARN nobody has, so the
        # Deny covers everyone.
        Sid       = "OnlyOperatorsWriteBinds"
        Effect    = "Deny"
        Principal = "*"
        Action    = "s3:PutObject"
        Resource  = "${aws_s3_bucket.deployment.arn}/control/boxes/*.bind.json"
        Condition = {
          ArnNotLike = {
            "aws:PrincipalArn" = length(var.operator_role_arns) > 0 ? var.operator_role_arns : ["arn:aws:iam::000000000000:role/nobody"]
          }
        }
      },
    ]
  })
}
