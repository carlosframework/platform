variable "name" {
  type = string
}

variable "ami_id" {
  description = "console box's base AMI"
  type        = string
}

variable "client_security_group_id" {
  description = "console's security group"
  type        = string
}

variable "additional_client_security_group_ids" {
  description = "more security groups that may reach the engine, such as a failover standby console's; each must be in the client group's VPC"
  type        = list(string)
  default     = []
  validation {
    condition     = alltrue([for id in var.additional_client_security_group_ids : can(regex("^sg-[0-9a-f]+$", id))])
    error_message = "additional_client_security_group_ids must hold security group ids (sg-...)."
  }
}

variable "region" {
  type = string
  validation {
    condition     = can(regex("^[a-z]{2}(-[a-z]+)+-[0-9]+$", var.region))
    error_message = "region must be an AWS region name."
  }
}

variable "instance_type" {
  description = "The default instance is\n`t4g.medium`, with a 20 GiB encrypted gp3 root volume."
  type        = string
  default     = "t4g.medium"
}

variable "subnet_id" {
  description = "For a non-default VPC,\npass `subnet_id` in the client security group's VPC."
  type        = string
  default     = null
}

variable "gotenberg_image" {
  type = string
  # Gotenberg 8.39.0 multi-architecture index, including linux/arm64.
  default = "gotenberg/gotenberg@sha256:13672f317b443c793e972b1bd2155ec62a3e7b6891b411e8196442cc053ee5f5"
  validation {
    condition     = can(regex("^[a-zA-Z0-9][a-zA-Z0-9._:/-]*@sha256:[0-9a-f]{64}$", var.gotenberg_image))
    error_message = "gotenberg_image must name an image pinned by sha256 digest."
  }
}

variable "api_timeout" {
  description = "the API timeout defaults to `55s`."
  type        = string
  default     = "55s"
  validation {
    condition     = can(regex("^([0-9]+(\\.[0-9]+)?(ms|s|m|h))+$", var.api_timeout))
    error_message = "api_timeout must be a duration using ms, s, m or h."
  }
}

variable "memory_max" {
  description = "the container has a 3 GiB RAM limit and no extra swap allowance"
  type        = string
  default     = "3g"
  validation {
    condition     = can(regex("^(([6-9]|[1-9][0-9]+)[mM]|[1-9][0-9]*[gG])$", var.memory_max))
    error_message = "memory_max must be a positive whole number of MiB or GiB using m or g."
  }
}
