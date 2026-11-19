data "aws_caller_identity" "current" {}

data "aws_availability_zones" "available" {
  state = "available"
  filter {
    name   = "opt-in-status"
    values = ["opt-in-not-required"]
  }
}

locals {
  account_id = data.aws_caller_identity.current.account_id

  classes = { for c in var.classes : "${c.preset}/${c.class}" => c }

  # The bucket patterns every policy in this module shares.
  store_objects   = "arn:aws:s3:::${var.store_bucket_prefix}*/*"
  store_derived   = "arn:aws:s3:::${var.store_bucket_prefix}*/derived/*"
  results_objects = "arn:aws:s3:::${var.deployment_bucket_name}/media-results/*"

  cluster_tasks = "arn:aws:ecs:${var.region}:${local.account_id}:task/${aws_ecs_cluster.engine.name}/*"
}

resource "aws_ecr_repository" "engine" {
  name                 = var.name
  image_tag_mutability = "IMMUTABLE"

  image_scanning_configuration {
    scan_on_push = true
  }

  lifecycle {
    precondition {
      condition     = var.region == var.store_region
      error_message = "The media engine must run in the store region: region and store_region differ."
    }
  }
}

# Exists only while the endpoint drill runs. See the drill variable.
resource "aws_ecr_repository_policy" "engine" {
  count      = var.drill == null ? 0 : 1
  repository = aws_ecr_repository.engine.name
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid       = "CarlosMediaEndpointDrill"
      Effect    = "Allow"
      Principal = { AWS = var.drill.foreign_principal_arn }
      Action    = ["ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer", "ecr:BatchCheckLayerAvailability"]
    }]
  })

  lifecycle {
    precondition {
      condition     = split(":", var.drill.foreign_principal_arn)[4] != local.account_id
      error_message = "The drill's foreign principal must be in another account."
    }
  }
}

resource "aws_cloudwatch_log_group" "engine" {
  name              = "/carlos/${var.name}/engine"
  retention_in_days = var.log_retention_days
}
