output "deployment_bucket" {
  description = "Name of the deployment bucket."
  value       = aws_s3_bucket.deployment.bucket
}

output "deployment_bucket_arn" {
  description = "ARN of the deployment bucket."
  value       = aws_s3_bucket.deployment.arn
}

output "data_bucket" {
  description = "Name of the regional data bucket."
  value       = aws_s3_bucket.data.bucket
}

output "data_bucket_arn" {
  description = "ARN of the regional data bucket."
  value       = aws_s3_bucket.data.arn
}
