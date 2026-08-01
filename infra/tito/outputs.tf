output "ie_eip" {
  value = module.host_ie.eip_public_ip
}

output "deployment_bucket" {
  value = module.buckets.deployment_bucket
}

output "data_bucket_ie" {
  value = module.buckets.data_bucket
}

output "svc_pdf_private_ip" {
  value = aws_instance.svc_pdf.private_ip
}
