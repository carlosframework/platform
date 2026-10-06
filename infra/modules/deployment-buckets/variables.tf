variable "deployment_bucket_name" {
  description = "Name of the deployment bucket (apps, releases, channels, instance records, host config)."
  type        = string
}

variable "data_bucket_name" {
  description = "Name of the regional data bucket (parked databases, WAL streams, leases, blobs)."
  type        = string
}

variable "operator_role_arns" {
  description = "IAM role ARNs of human operators. Only these may write a box bind (control/boxes/*.bind.json). Empty means nobody can: the safe default until operators are named."
  type        = list(string)
  default     = []
}
