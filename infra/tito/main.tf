# Tito's self-hosted CARLOS deployment — AWS account 665106592142 (Tito's
# own; platform spec §12, Tito infra spec). Tofu owns boxes, buckets, IAM,
# and static DNS; the platform owns apps, releases, instances, and dynamic
# DNS. Nothing account-shaped may ever enter this state.
#
# The reusable shapes live in ../modules; from Tito's own repo the same
# modules are consumable by git source URL (see infra/modules/README.md).
# This root is the thin Tito-specific instantiation: names, sizes, DNS,
# svc/pdf.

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

# The deployment bucket + the IE regional data bucket (the residency
# promise, Tito infra spec §4). Versioning, SSE, public-access block,
# prevent_destroy — all inside the module.
module "buckets" {
  source                 = "../modules/deployment-buckets"
  deployment_bucket_name = "carlos-tito-platform-${local.account}"
  data_bucket_name       = "carlos-tito-ie-${local.account}"
}

# State surgery from the pre-module layout (refactor 2026-08-01) — pure
# bookkeeping, no real resource is touched.
moved {
  from = aws_s3_bucket.deployment
  to   = module.buckets.aws_s3_bucket.deployment
}

moved {
  from = aws_s3_bucket.data_ie
  to   = module.buckets.aws_s3_bucket.data
}

moved {
  from = aws_s3_bucket_versioning.deployment
  to   = module.buckets.aws_s3_bucket_versioning.deployment
}

moved {
  from = aws_s3_bucket_versioning.data_ie
  to   = module.buckets.aws_s3_bucket_versioning.data
}

moved {
  from = aws_s3_bucket_public_access_block.deployment
  to   = module.buckets.aws_s3_bucket_public_access_block.deployment
}

moved {
  from = aws_s3_bucket_public_access_block.data_ie
  to   = module.buckets.aws_s3_bucket_public_access_block.data
}

moved {
  from = aws_s3_bucket_server_side_encryption_configuration.deployment
  to   = module.buckets.aws_s3_bucket_server_side_encryption_configuration.deployment
}

moved {
  from = aws_s3_bucket_server_side_encryption_configuration.data_ie
  to   = module.buckets.aws_s3_bucket_server_side_encryption_configuration.data
}
