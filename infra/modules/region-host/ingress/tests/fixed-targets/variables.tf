variable "vpc_id" {
  type        = string
  nullable    = false
  description = "VPC containing every load balancer subnet and target."
}

variable "zones" {
  type = map(object({
    subnet_id     = string
    allocation_id = string
  }))
  nullable    = false
  description = "Availability zones for the load balancer. Each entry supplies a subnet_id and an allocation_id. A null allocation_id creates a protected public address. Provide at least two zones in one VPC."
  validation {
    condition     = length(var.zones) >= 2
    error_message = "zones must include at least two distinct availability zones"
  }
  validation {
    condition     = length(distinct(compact([for zone in var.zones : zone.allocation_id]))) == length([for zone in var.zones : zone if zone.allocation_id != null])
    error_message = "allocation_id must be used by only one availability zone"
  }
  validation {
    condition     = length(distinct([for zone in var.zones : zone.subnet_id])) == length(var.zones) && alltrue([for zone in var.zones : zone.subnet_id != null])
    error_message = "each availability zone must name a different subnet"
  }
}

variable "name" {
  type        = string
  nullable    = false
  description = "Name prefix for the load balancer and its related resources."
  validation {
    condition     = can(regex("^[a-zA-Z][a-zA-Z0-9-]{0,22}$", var.name)) && !startswith(var.name, "internal-")
    error_message = "name must start with a letter, contain only letters, digits or hyphens, be at most 23 characters, and not start with internal-"
  }
}

variable "target_vpc_cidrs" {
  type        = set(string)
  nullable    = false
  description = "VPC CIDR blocks that the load balancer may use for target and health-check traffic."
  validation {
    condition     = length(var.target_vpc_cidrs) > 0 && alltrue([for cidr in var.target_vpc_cidrs : can(cidrnetmask(cidr))])
    error_message = "target_vpc_cidrs must match the target VPC"
  }
}

variable "target_ids" {
  type        = set(string)
  nullable    = false
  description = "Literal instance IDs of the existing fixed targets."
  validation {
    condition     = length(var.target_ids) > 0 && alltrue([for id in var.target_ids : can(regex("^i-[0-9a-f]{17}$", id))])
    error_message = "target_ids must contain literal EC2 instance IDs"
  }
}
