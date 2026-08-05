# region-remote-host: what an off-cloud CARLOS host (a Raspberry Pi today,
# tito's hq box later) needs from AWS — a region data bucket plus a scoped
# IAM principal, since there is no EC2 instance profile to lean on off-cloud.
#
# Residency is enforced the same way as region-host: the principal reaches
# the deployment bucket plus ITS OWN region's data bucket and nothing else.
# A wrong-region host fails loudly at the IAM layer, same property as every
# cloud host.
#
# The data bucket follows the deployment-buckets convention for this class
# of bucket (infra/modules/README.md, infra/modules/deployment-buckets/
# main.tf): boxes are disposable, this bucket is not, hence versioning,
# AES256 SSE, a full public-access block, and prevent_destroy.

terraform {
  required_version = ">= 1.10"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.0"
    }
  }
}

resource "aws_s3_bucket" "data" {
  bucket = var.data_bucket_name
  lifecycle { prevent_destroy = true }
}

resource "aws_s3_bucket_versioning" "data" {
  bucket = aws_s3_bucket.data.id
  versioning_configuration { status = "Enabled" }
}

resource "aws_s3_bucket_public_access_block" "data" {
  bucket                  = aws_s3_bucket.data.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_server_side_encryption_configuration" "data" {
  bucket = aws_s3_bucket.data.id
  rule {
    apply_server_side_encryption_by_default { sse_algorithm = "AES256" }
  }
}

# The off-cloud host principal. No instance profile exists off EC2; this
# user + access key is the C6 decision-6 shape (IAM Roles Anywhere is the
# later hardening — the policy below is what either principal would carry).
resource "aws_iam_user" "host" {
  name = "carlos-remote-host-${var.region_code}"
}

resource "aws_iam_access_key" "host" {
  user = aws_iam_user.host.name
}

# Scope: the deployment bucket + THIS region's data bucket and nothing
# else — wrong-region-fails-at-IAM, same property as every cloud host.
#
# The action list is not independently chosen: region-host's
# aws_iam_role_policy.host_buckets (infra/modules/region-host/main.tf) is
# the authority for what this principal shape may do to S3, and this
# policy copies it verbatim — object actions (GetObject/PutObject/
# DeleteObject) scoped to the object ARNs, list/location actions
# (ListBucket/GetBucketLocation) scoped to the bucket ARNs.
resource "aws_iam_user_policy" "host" {
  name = "carlos-remote-host-${var.region_code}"
  user = aws_iam_user.host.name
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid      = "DeploymentBucketObjects"
        Effect   = "Allow"
        Action   = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]
        Resource = ["${var.deployment_bucket_arn}/*"]
      },
      {
        Sid      = "DeploymentBucketList"
        Effect   = "Allow"
        Action   = ["s3:ListBucket", "s3:GetBucketLocation"]
        Resource = [var.deployment_bucket_arn]
      },
      {
        Sid      = "OwnRegionDataObjects"
        Effect   = "Allow"
        Action   = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]
        Resource = ["${aws_s3_bucket.data.arn}/*"]
      },
      {
        Sid      = "OwnRegionDataList"
        Effect   = "Allow"
        Action   = ["s3:ListBucket", "s3:GetBucketLocation"]
        Resource = [aws_s3_bucket.data.arn]
      },
    ]
  })
}
