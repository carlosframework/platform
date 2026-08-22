variable "name" {
  description = "Host name — used for the security group name and the Name tag on the instance and EIP (e.g. \"carlos-flagship-ie\")."
  type        = string
}

variable "sg_description" {
  description = "Security group description. Changing it forces SG replacement — keep it stable."
  type        = string
}

variable "iam_name" {
  description = "Name for the IAM role and instance profile (e.g. \"carlos-flagship-host\"). The inline bucket policy is named \"<iam_name>-buckets\"."
  type        = string
}

variable "instance_type" {
  description = "EC2 instance type (arm64 Graviton, e.g. \"t4g.small\")."
  type        = string
}

variable "root_volume_size" {
  description = "Root gp3 volume size in GiB."
  type        = number
}

variable "user_data" {
  description = "First-boot init script content (e.g. file(\"$${path.module}/host-init.sh\")). Changes never replace the instance — hosts are re-initialised via bootstrap, not recreation."
  type        = string
}

variable "deployment_bucket_arn" {
  description = "ARN of the deployment bucket this host may reach."
  type        = string
}

variable "data_bucket_arn" {
  description = "ARN of THIS region's data bucket — the only data bucket the host role may reach."
  type        = string
}

variable "ssm_parameter_arn" {
  description = "SSM parameter ARN pattern the host may read (e.g. \"arn:aws:ssm:eu-west-1:<account>:parameter/carlos/*\")."
  type        = string
}

variable "extra_ingress" {
  description = "Additional ingress rules beyond the standard 80/443 (e.g. tcp/25 for a host running an inbound MX). The SG uses in-line rules, so extra rules MUST come through here — a standalone aws_vpc_security_group_ingress_rule in the root would fight the in-line set and be stripped on every apply."
  type = list(object({
    description = string
    from_port   = number
    to_port     = number
    protocol    = string
    cidr_blocks = list(string)
  }))
  default = []
}

variable "ami_name_pattern" {
  description = "AMI name filter for the host image."
  type        = string
  default     = "debian-13-arm64-*"
}

variable "ami_owner" {
  description = "AMI owner account id."
  type        = string
  default     = "136693071363" # Debian
}

variable "route53_zone_ids" {
  description = "Hosted-zone IDs the host may write ACME DNS-01 challenge records into (wildcard certs, CARLOS_DNS_PROVIDER=route53). Empty = no Route53 access."
  type        = list(string)
  default     = []
  validation {
    condition     = alltrue([for z in var.route53_zone_ids : can(regex("^Z[A-Z0-9]+$", z))])
    error_message = "route53_zone_ids entries must be bare hosted-zone ids (Z...), not /hostedzone/-prefixed paths or wildcards."
  }
}

variable "steering_zone_ids" {
  description = "Hosted-zone IDs the DNS-steering converger (internal/steering, a housekeeper duty) may write latency A records into, and whose health checks it may manage. Empty = no steering grant, which is every deployment that leaves CARLOS_STEERING_ZONE_ID unset. Normally ONE id: the zone holding the apps domain and any steered custom domains."
  type        = list(string)
  default     = []
  validation {
    condition     = alltrue([for z in var.steering_zone_ids : can(regex("^Z[A-Z0-9]+$", z))])
    error_message = "steering_zone_ids entries must be bare hosted-zone ids (Z...), not /hostedzone/-prefixed paths or wildcards."
  }
}

variable "enable_auto_recovery" {
  description = "Arm an EC2 auto-recovery alarm on the host (HA ladder rung 0)."
  type        = bool
  default     = true
}

variable "enable_cost_explorer" {
  description = "Grant ce:GetCostAndUsage so a console on this box can pull the monthly bill for the economics dashboard"
  type        = bool
  default     = false
}
