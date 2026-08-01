# Flagship CARLOS deployment — AWS account 271376211898 (adopted from
# Keymail; platform spec §12). Tofu owns boxes, buckets, IAM, and static
# DNS; the platform owns apps, releases, instances, and dynamic DNS.
# Nothing account-shaped (tenant hostnames, routes) may ever enter this
# state — `tofu apply` must always be safe.
#
# The reusable shapes live in ../modules (self-hosters consume them by
# git source URL; see infra/modules/README.md). This root is the thin
# flagship-specific instantiation: names, sizes, DNS, mail.

terraform {
  required_version = ">= 1.10"
  backend "s3" {
    bucket       = "carlos-tfstate-271376211898"
    key          = "flagship/terraform.tfstate"
    region       = "eu-west-1"
    profile      = "keymail"
    use_lockfile = true
  }
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.0"
    }
    dnsimple = {
      source  = "dnsimple/dnsimple"
      version = "~> 1.5"
    }
  }
}

provider "aws" {
  region  = "eu-west-1"
  profile = "keymail"
}

locals {
  account = "271376211898"
}

# The deployment bucket + the IE regional data bucket (the residency
# promise). Versioning, SSE, public-access block, prevent_destroy — all
# inside the module.
module "buckets" {
  source                 = "../modules/deployment-buckets"
  deployment_bucket_name = "carlos-flagship-${local.account}"
  data_bucket_name       = "carlos-data-ie-${local.account}"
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
