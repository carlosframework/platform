variable "region_code" {
  description = "Short region code this host serves (e.g. pi, hq)."
  type        = string
}

variable "data_bucket_name" {
  description = "Name of this region's data bucket (created here)."
  type        = string
}

variable "deployment_bucket_arn" {
  description = "Removed (#1007). Must stay unset. The module no longer grants any access to the platform's deployment bucket: a fleet box reads releases and writes heartbeats through the fleet door with its tunnel token."
  type        = string
  default     = ""

  validation {
    condition     = var.deployment_bucket_arn == ""
    error_message = "deployment_bucket_arn is no longer supported (#1007): it gave the box write access to every record in the deployment bucket. Remove it from your root and move the box to the fleet door: register it with carlos fleets add-box, set CARLOS_FLEET and the CARLOS_TUNNEL_ variables, and unset CARLOS_DEPLOYMENT_BUCKET."
  }
}

variable "access_key_status" {
  description = "Status of the host's access key: Active (the default) or Inactive. Set Inactive to switch a key off without destroying it, so a later apply cannot quietly turn it back on."
  type        = string
  default     = "Active"

  validation {
    condition     = contains(["Active", "Inactive"], var.access_key_status)
    error_message = "access_key_status must be Active or Inactive."
  }
}

variable "sibling_staging_arns" {
  description = "Sibling regions' data-bucket ARNs this host may STAGE residence-moves into (instance-move spec, issue #331). moves/*-scoped push-only, exactly region-host's statement shape: Put/Delete on staging objects + prefix-conditioned ListBucket; never instances/*, never GetObject. Empty (the default): no cross-bucket statement."
  type        = list(string)
  default     = []
}

variable "data_noncurrent_days" {
  description = "Days a replaced or deleted object in the data bucket is kept as a noncurrent version before it expires. Defaults to the 7-day restore window. Longer retention for a plan belongs in litestream's per-instance retention, not here."
  type        = number
  default     = 7

  validation {
    condition     = var.data_noncurrent_days >= 1 && floor(var.data_noncurrent_days) == var.data_noncurrent_days
    error_message = "data_noncurrent_days must be a whole number of days, at least 1."
  }
}
