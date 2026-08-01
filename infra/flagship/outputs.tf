output "ie_eip" {
  value = aws_eip.host_ie.public_ip
}

output "deployment_bucket" {
  value = aws_s3_bucket.deployment.bucket
}

output "data_bucket_ie" {
  value = aws_s3_bucket.data_ie.bucket
}

output "host_role_arn" {
  value = aws_iam_role.host.arn
}
