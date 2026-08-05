output "bucket_name" { value = aws_s3_bucket.data.bucket }
output "access_key_id" { value = aws_iam_access_key.host.id }
output "secret_access_key" {
  value     = aws_iam_access_key.host.secret
  sensitive = true
}
