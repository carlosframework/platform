variable "region_code" {
  description = "Short region code this host serves (e.g. pi, hq)."
  type        = string
}

variable "data_bucket_name" {
  description = "Name of this region's data bucket (created here)."
  type        = string
}

variable "deployment_bucket_arn" {
  description = "ARN of the existing deployment bucket the host reads releases/status from and writes heartbeats to."
  type        = string
}
