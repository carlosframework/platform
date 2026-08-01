variable "deployment_bucket_name" {
  description = "Name of the deployment bucket (apps, releases, channels, instance records, host config)."
  type        = string
}

variable "data_bucket_name" {
  description = "Name of the regional data bucket (parked databases, WAL streams, leases, blobs)."
  type        = string
}
