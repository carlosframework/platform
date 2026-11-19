# The endpoint drill's fixture (plan 3 Task 7): what the foreign user is
# and what it is admitted to. scripts/media-endpoint-drill.sh copies this
# root into its run directory, applies it with local state there, and
# destroys it on every exit.
#
# It holds no secret. The user's access key is minted by the script with
# the AWS CLI after the apply, so it never reaches this state, and
# force_destroy on the user removes that key with it. The endpoint and
# repository policies are not here: the media-engine root owns them,
# through its `drill` input.

terraform {
  required_version = ">= 1.10"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.0"
    }
  }
}

provider "aws" {
  alias               = "dev"
  region              = var.region
  profile             = var.dev_profile
  allowed_account_ids = [var.dev_account_id]
}

provider "aws" {
  alias               = "foreign"
  region              = var.region
  profile             = var.foreign_profile
  allowed_account_ids = [var.foreign_account_id]
}

locals {
  object_key     = "drill-object"
  user_name      = "carlos-media-drill-${var.run_id}"
  log_group_name = "carlos-media-endpoint-drill-${var.run_id}"
  object_arn     = "${aws_s3_bucket.drill.arn}/${local.object_key}"
}

resource "aws_s3_bucket" "drill" {
  provider      = aws.dev
  bucket        = var.bucket
  force_destroy = true

  lifecycle {
    precondition {
      condition     = var.dev_account_id != var.foreign_account_id
      error_message = "The foreign account must not be the dev account."
    }
  }
}

resource "aws_s3_object" "drill" {
  provider = aws.dev
  bucket   = aws_s3_bucket.drill.id
  key      = local.object_key
  content  = "carlos-media endpoint drill\n"
}

resource "aws_cloudwatch_log_group" "drill" {
  provider          = aws.foreign
  name              = local.log_group_name
  retention_in_days = 1
}

resource "aws_iam_user" "drill" {
  provider      = aws.foreign
  name          = local.user_name
  force_destroy = true
}

resource "aws_iam_user_policy" "drill" {
  provider = aws.foreign
  name     = "carlos-media-endpoint-drill"
  user     = aws_iam_user.drill.name
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      { Effect = "Allow", Action = "s3:GetObject", Resource = local.object_arn },
      { Effect = "Allow", Action = "ecr:GetAuthorizationToken", Resource = "*" },
      {
        Effect   = "Allow"
        Action   = ["ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer", "ecr:BatchCheckLayerAvailability"]
        Resource = var.repository_arn
      },
      {
        Effect   = "Allow"
        Action   = ["logs:CreateLogStream", "logs:PutLogEvents"]
        Resource = "${aws_cloudwatch_log_group.drill.arn}:*"
      },
    ]
  })
}

resource "aws_s3_bucket_policy" "drill" {
  provider = aws.dev
  bucket   = aws_s3_bucket.drill.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid       = "CarlosMediaEndpointDrill"
      Effect    = "Allow"
      Principal = { AWS = aws_iam_user.drill.arn }
      Action    = "s3:GetObject"
      Resource  = local.object_arn
    }]
  })
}

output "user_arn" {
  value = aws_iam_user.drill.arn
}
