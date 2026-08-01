# Tito's self-hosted CARLOS deployment — AWS account 665106592142 (Tito's
# own; platform spec §12, Tito infra spec). Tofu owns boxes, buckets, IAM,
# and static DNS; the platform owns apps, releases, instances, and dynamic
# DNS. Nothing account-shaped may ever enter this state.

terraform {
  required_version = ">= 1.10"
  backend "s3" {
    bucket       = "carlos-tfstate-665106592142"
    key          = "tito/terraform.tfstate"
    region       = "eu-west-1"
    profile      = "titogo"
    use_lockfile = true
  }
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.0"
    }
  }
}

provider "aws" {
  region  = "eu-west-1"
  profile = "titogo"
}

locals {
  account = "665106592142"
}

# The deployment bucket: apps, releases, channels, instance records, host
# config. Routing metadata only — nothing customer-shaped rests here.
resource "aws_s3_bucket" "deployment" {
  bucket = "carlos-tito-platform-${local.account}"
  lifecycle { prevent_destroy = true }
}

# The IE regional data bucket: parked databases, WAL streams, leases,
# blobs. This bucket is the residency promise (Tito infra spec §4).
resource "aws_s3_bucket" "data_ie" {
  bucket = "carlos-tito-ie-${local.account}"
  lifecycle { prevent_destroy = true }
}

resource "aws_s3_bucket_versioning" "deployment" {
  bucket = aws_s3_bucket.deployment.id
  versioning_configuration { status = "Enabled" }
}

resource "aws_s3_bucket_versioning" "data_ie" {
  bucket = aws_s3_bucket.data_ie.id
  versioning_configuration { status = "Enabled" }
}

resource "aws_s3_bucket_public_access_block" "deployment" {
  bucket                  = aws_s3_bucket.deployment.id
  block_public_acls       = true
  ignore_public_acls      = true
  block_public_policy     = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_public_access_block" "data_ie" {
  bucket                  = aws_s3_bucket.data_ie.id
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

resource "aws_s3_bucket_server_side_encryption_configuration" "data_ie" {
  bucket = aws_s3_bucket.data_ie.id
  rule {
    apply_server_side_encryption_by_default { sse_algorithm = "AES256" }
  }
}
