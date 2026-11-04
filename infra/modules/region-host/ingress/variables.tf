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

variable "expected_targets" {
  type        = number
  nullable    = false
  description = "Number of boxes expected to be healthy in each target group."
  validation {
    condition     = var.expected_targets >= 1 && floor(var.expected_targets) == var.expected_targets
    error_message = "expected_targets must be a positive whole number"
  }
}

variable "alarm_topic_arn" {
  type        = string
  default     = null
  description = "Confirmed SNS topic in this module's AWS region. Leave it null to create alarms without notification actions."
  validation {
    condition     = var.alarm_topic_arn == null ? true : can(regex("^arn:[a-z0-9-]+:sns:${data.aws_region.current.region}:[0-9]{12}:[A-Za-z0-9_-]+$", var.alarm_topic_arn))
    error_message = "alarm_topic_arn must name an SNS topic in this module's AWS region"
  }
}

variable "regional_metrics" {
  type        = object({ deployment = string, region = string })
  default     = null
  description = "Enable clock and admission alarms only after fixed boxes publish these metrics. Deployment is CARLOS_DEPLOYMENT_BUCKET; region is the region_code in region-config.json. Leave it null to disable both alarms."
  validation {
    condition = var.regional_metrics == null ? true : (
      try(length(trimspace(var.regional_metrics.deployment)) > 0, false) &&
      can(regex("^[a-z][a-z0-9-]{0,31}$", var.regional_metrics.region))
    )
    error_message = "regional_metrics must name the deployment bucket and region code used by the boxes"
  }
}
