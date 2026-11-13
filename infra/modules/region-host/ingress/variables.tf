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

# Edge PROXY protocol v2 (edge PPv2 spec §8.1). A root moves one target group
# at a time: S0 preserves client IPs, S1 adds PPv2, S2 drops preservation.
# The defaults are S0, today's state, so re-pinning plans no change.
variable "preserve_client_ip" {
  type        = map(bool)
  nullable    = false
  default     = { "80" = true, "443" = true }
  description = "Client IP preservation for each target group, keyed by port (\"80\" and \"443\")."
  validation {
    condition     = toset(keys(var.preserve_client_ip)) == toset(["80", "443"]) && alltrue([for on in values(var.preserve_client_ip) : on != null])
    error_message = "preserve_client_ip must set true or false for exactly the keys 80 and 443"
  }
}

variable "proxy_protocol_v2" {
  type        = map(bool)
  nullable    = false
  default     = { "80" = false, "443" = false }
  description = "PROXY protocol v2 for each target group, keyed by port (\"80\" and \"443\"). Turning it on needs proxy_trust_alarm."
  validation {
    condition     = toset(keys(var.proxy_protocol_v2)) == toset(["80", "443"]) && alltrue([for on in values(var.proxy_protocol_v2) : on != null])
    error_message = "proxy_protocol_v2 must set true or false for exactly the keys 80 and 443"
  }
  # S3, preservation off with PPv2 off, delivers the NLB's own address as the
  # peer with no header, so any client could supply its own and choose its
  # address. It is never a declared state.
  validation {
    condition = alltrue([for port in ["80", "443"] :
      try(var.preserve_client_ip[port] || var.proxy_protocol_v2[port], true)
    ])
    error_message = "each target group must preserve client IPs or send PROXY protocol v2; turning both off lets clients choose their address"
  }
}

variable "proxy_trust_alarm" {
  type = object({
    deployment = string
    region     = string
    topic_arn  = string
  })
  default     = null
  description = "Enable the PROXY trust and port allocation alarms. Deployment is CARLOS_DEPLOYMENT_BUCKET; region is the region_code in region-config.json; topic_arn is a confirmed SNS topic in this module's AWS region. Required before any target group sends PROXY protocol v2."
  validation {
    condition = var.proxy_trust_alarm == null ? true : (
      try(length(trimspace(var.proxy_trust_alarm.deployment)) > 0, false) &&
      can(regex("^[a-z][a-z0-9-]{0,31}$", var.proxy_trust_alarm.region)) &&
      can(regex("^arn:[a-z0-9-]+:sns:${data.aws_region.current.region}:[0-9]{12}:[A-Za-z0-9_-]+$", var.proxy_trust_alarm.topic_arn))
    )
    error_message = "proxy_trust_alarm must name the deployment bucket and region code used by the boxes, and an SNS topic in this module's AWS region"
  }
}
