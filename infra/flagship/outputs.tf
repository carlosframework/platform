output "ie_eip" {
  value = module.host_ie.eip_public_ip
}

output "deployment_bucket" {
  value = module.buckets.deployment_bucket
}

output "data_bucket_ie" {
  value = module.buckets.data_bucket
}

output "host_role_arn" {
  value = module.host_ie.role_arn
}
