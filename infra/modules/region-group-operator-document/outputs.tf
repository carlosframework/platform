output "arn" {
  value = aws_ssm_document.maintenance.arn
}

output "name" {
  value = aws_ssm_document.maintenance.name
}

output "document_version" {
  value = aws_ssm_document.maintenance.latest_version
}

output "hash" {
  value = aws_ssm_document.maintenance.hash
}

output "content" {
  value = aws_ssm_document.maintenance.content
}
