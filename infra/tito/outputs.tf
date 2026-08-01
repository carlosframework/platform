output "ie_eip" {
  value = aws_eip.host_ie.public_ip
}

output "deployment_bucket" {
  value = aws_s3_bucket.deployment.bucket
}

output "data_bucket_ie" {
  value = aws_s3_bucket.data_ie.bucket
}

output "svc_pdf_private_ip" {
  value = aws_instance.svc_pdf.private_ip
}
