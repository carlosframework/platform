output "carlos_media_engine" {
  description = "The console's CARLOS_MEDIA_ENGINE. Empty until image_digest is set."
  value = var.image_digest == "" ? "" : jsonencode({
    v                = 1
    region           = var.region
    cluster          = aws_ecs_cluster.engine.arn
    task_definitions = { for key, td in aws_ecs_task_definition.engine : key => td.arn }
    subnets          = [for s in aws_subnet.private : s.id]
    security_group   = aws_security_group.tasks.id
    conversion_role  = aws_iam_role.conversion.arn
    results_bucket   = var.deployment_bucket_name
    store_prefix     = var.store_bucket_prefix
    account_id       = local.account_id
    image = {
      digest   = var.image_digest
      built_at = var.image_built_at
      ffmpeg   = var.image_ffmpeg
    }
  })
}

output "repository_url" {
  description = "Where the engine image is pushed."
  value       = aws_ecr_repository.engine.repository_url
}

output "cluster_arn" {
  description = "The engine's ECS cluster."
  value       = aws_ecs_cluster.engine.arn
}

output "conversion_role_arn" {
  description = "The role the console assumes to sign one conversion's transfers."
  value       = aws_iam_role.conversion.arn
}
