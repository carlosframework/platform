variable "deployment_bucket_name" {
  description = "Name of the deployment bucket (apps, releases, channels, instance records, host config)."
  type        = string
}

variable "data_bucket_name" {
  description = "Name of the regional data bucket (parked databases, WAL streams, leases, blobs)."
  type        = string
}

variable "operator_role_arns" {
  description = "IAM role ARNs of human operators. Only these may write a box bind (control/boxes/*.bind.json) or the moves floor and its authorization (control/moves-protocol.json, control/moves-protocol-auth.json) or a data bucket's verdict for daily plain copies (control/plain-verdicts/), and they may write the seeds floor. Empty means nobody can: the safe default until operators are named."
  type        = list(string)
  default     = []
}

variable "box_fence_writer_role_arns" {
  description = "Exact enrolled box role ARNs allowed to create termination fences. Empty refuses every writer."
  type        = list(string)
  default     = []

  validation {
    condition = alltrue([
      for arn in var.box_fence_writer_role_arns :
      can(regex("^arn:[a-z0-9-]+:iam::[0-9]{12}:role/[^*?]+$", arn))
    ])
    error_message = "Fence writers must be exact IAM role ARNs without wildcards."
  }
}

variable "seeds_floor_writer_role_arns" {
  description = "Exact IAM role ARNs of the consoles that publish the seeds floor (control/seeds-protocol.json, `carlos system seeds-floor publish`). Operators may write it too. Empty with no operators named means nobody can, and the publish door fails."
  type        = list(string)
  default     = []

  validation {
    condition = alltrue([
      for arn in var.seeds_floor_writer_role_arns :
      can(regex("^arn:[a-z0-9-]+:iam::[0-9]{12}:role/[^*?]+$", arn))
    ])
    error_message = "Seeds floor writers must be exact IAM role ARNs without wildcards."
  }
}

variable "data_noncurrent_days" {
  description = "Days a replaced or deleted object in the data bucket is kept as a noncurrent version before it expires, from 1 to 7. Defaults to the 7-day restore window. A deleted instance's daily plain copies count on 7 at most. Longer retention for a plan belongs in litestream's per-instance retention, not here."
  type        = number
  default     = 7

  validation {
    condition     = var.data_noncurrent_days >= 1 && var.data_noncurrent_days <= 7 && floor(var.data_noncurrent_days) == var.data_noncurrent_days
    error_message = "data_noncurrent_days must be a whole number of days, from 1 to 7."
  }
}
