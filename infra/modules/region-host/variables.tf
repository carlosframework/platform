variable "name" {
  description = "Host name — used for the security group name and the Name tag on the instance and EIP (e.g. \"carlos-flagship-ie\")."
  type        = string
}

variable "sg_description" {
  description = "Security group description. Changing it forces security group replacement. Keep it stable."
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
  description = <<-EOT
    ARN of THIS region's data bucket — the only data bucket the host role may
    reach.

    Granting it is half the job. The box must also be TOLD the bucket, as
    CARLOS_HIBERNATE_BUCKET (plus CARLOS_HIBERNATE_REGION) in
    /etc/carlos/host.env, or its hibernation activator never arms and the box
    is an edge that cannot host: it will accept an instance, mint the route
    and stage the binary, and then nothing on it ever starts the process.

    This module does not write host.env — user_data is yours — so it is a
    step that has to be remembered, and the bring-up README's minimum env
    does not list it.

    The box publishes what it was told, as hibernation_configured in its
    control/edges/<box>.json, and the console reads that: a region whose
    boxes report false is refused at instance create rather than accepted and
    stranded. The field reports CONFIGURATION only — a box naming a bucket
    its IAM role cannot reach still reports true and still fails every wake.
  EOT
  type        = string
}

variable "ssm_parameter_arn" {
  description = "SSM parameter ARN pattern the host may read (e.g. \"arn:aws:ssm:eu-west-1:<account>:parameter/carlos/*\")."
  type        = string
}

variable "vpc_id" {
  description = <<-EOT
    VPC to place this host in. Null (the default) keeps the module's original
    behaviour: the security group is built in the region's DEFAULT VPC and the
    instance lands in that VPC's default subnet.

    That default is not safe to rely on. A default VPC is created per region
    per account, and deleting them is ordinary CIS hygiene — an account that
    has done so has none, and the failure arrives MID-APPLY as
    `VPCIdNotSpecified: No default VPC for this user`, after the buckets, the
    IAM role and the instance profile have already been created (discussion
    #7: two of six regions, standing up a fleet in a day). The module now
    fails at PLAN time with a message naming this variable instead.

    Set it together with subnet_id; naming one without the other is refused,
    because a security group in your VPC and an instance in the default one
    is an apply that fails at the EC2 layer with a much worse message.
  EOT
  type        = string
  default     = null
}

variable "subnet_id" {
  description = "Subnet to launch the host in. Required when vpc_id is set, and must belong to it. Null (the default) lets EC2 pick the default subnet of the default VPC, which is the module's original behaviour."
  type        = string
  default     = null
}

variable "scope_ssm_parameter_reads" {
  description = <<-EOT
    Deny this role every SSM parameter read outside ssm_parameter_arn.

    The module attaches the AWS-managed AmazonSSMManagedInstanceCore policy,
    because Session Manager is the only admin path to these boxes. That policy
    grants `ssm:GetParameter*` on `Resource: "*"` — so without this deny,
    every host can read EVERY SSM parameter in the account, whatever
    ssm_parameter_arn says. On one deployment that included the root
    release-signing key, readable by an internet-facing edge box (discussion
    #7, verified with simulate-principal-policy).

    On (the default) adds an explicit Deny on the four parameter-read actions
    for everything the Allow above does not name. It does not touch any other
    action, so Session Manager keeps working exactly as before — the deny is
    scoped to parameter reads and nothing else.

    Set it to false only if this deployment's hosts genuinely read parameters
    outside ssm_parameter_arn's pattern. The better fix in that case is to
    widen the pattern, because a role that may read every parameter in the
    account is not the role this module's variables describe.
  EOT
  type        = bool
  default     = true
}

variable "deny_release_key_reads" {
  description = <<-EOT
    Add an explicit Deny on this role reading /carlos/release-key from SSM,
    regardless of how wide ssm_parameter_arn is (hunt finding H1-M2).

    scope_ssm_parameter_reads only protects the key when ssm_parameter_arn is
    narrow. A deployment that sets ssm_parameter_arn to `.../parameter/carlos/*`
    — the common case — puts /carlos/release-key INSIDE the allowed pattern,
    and the managed AmazonSSMManagedInstanceCore Allow then lets an
    internet-facing box read the root release-signing key. This deny names the
    key path (and its ancestor GetParametersByPath list paths) by Resource, so
    an explicit Deny wins over that Allow for the key alone, leaving every
    other /carlos/* read the box needs untouched.

    On (the default) because no host this module builds signs releases: the
    console reads CARLOS_RELEASE_KEY from its service env/drop-in and the
    promote scripts fetch the key with an operator profile, never the box
    role. Set it to false only if a host on this deployment is proven to read
    /carlos/release-key through its instance role at runtime.
  EOT
  type        = bool
  default     = true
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

variable "steering_record_names" {
  description = "Optional NAME bound on the steering grant: DNS name patterns (IAM StringLike, matched against route53:ChangeResourceRecordSetsNormalizedRecordNames — lowercase, no trailing dot) this role may write. Normally exactly one entry, \"*.<apps-domain>\", which covers the steering hostname edge.<apps-domain> and every steered platform host under it; steered CUSTOM domains resolve through a CNAME in the CUSTOMER's own zone, which this role has no grant on at all. Empty (the default) means NO name bound: the role may then UPSERT or DELETE any A record in the named zones, the APEX A included — often the marketing site — with only the converger's own managed-set rules standing in the way. Set it."
  type        = list(string)
  default     = []
  validation {
    condition     = alltrue([for n in var.steering_record_names : can(regex("^[*a-z0-9][a-z0-9.*_-]*\\.[a-z]{2,}$", n))])
    error_message = "steering_record_names entries must be lowercase DNS name patterns with a dot (e.g. \"*.oncarlos.com\") — a bare \"*\" is not a bound and is refused."
  }
}

variable "enable_auto_recovery" {
  description = "Arm the host's EC2 status-check alarms (HA ladder rung 0): a system-check failure recovers the instance, an instance-check failure reboots it."
  type        = bool
  default     = true
}

variable "enable_cost_explorer" {
  description = "Grant ce:GetCostAndUsage so a console on this box can pull the monthly bill for the economics dashboard"
  type        = bool
  default     = false
}

variable "enable_analytics_version_prune" {
  description = "Let this host's role list object versions under apps/ in the deployment bucket and delete versions matching apps/*/*/analytics/*/days/*. In IAM, * also matches /, so this pattern can match keys with /analytics/ then /days/ at arbitrary depth; the prune code enforces the expected prefix and exact date-file leaf before deleting. Off by default. Set it only on the box that runs the console, in fixed mode."
  type        = bool
  default     = false
}

variable "alerts_email" {
  description = "Email address for a regional alerts topic created by this module. Leave empty when using alerts_topic_arn. If both inputs are empty, alarm notifications are disabled."
  type        = string
  default     = ""
}

variable "alerts_topic_arn" {
  description = "Existing SNS topic ARN for alarm notifications and host alert publishing. The topic must be in this module's AWS region. Manage its policy and subscriptions outside this module. Leave alerts_email empty. This input does not configure CARLOS_ALERT_SNS_TOPIC_ARN."
  type        = string
  default     = ""
  nullable    = false
  validation {
    condition     = var.alerts_topic_arn == "" || var.alerts_email == ""
    error_message = "Set only one of alerts_topic_arn and alerts_email."
  }
  validation {
    condition = var.alerts_topic_arn == "" || (
      can(regex("^arn:aws(-[a-z]+)*:sns:[a-z]{2}(-[a-z]+)+-[0-9]+:[0-9]{12}:([A-Za-z0-9_-]{1,256}|[A-Za-z0-9_-]{1,251}\\.fifo)$", var.alerts_topic_arn)) &&
      try(split(":", var.alerts_topic_arn)[3] == data.aws_region.current.region, false)
    )
    error_message = "alerts_topic_arn must be a concrete SNS topic ARN in this module's AWS region, without wildcards or a subscription suffix."
  }
}

variable "health_alerts_topic_arn" {
  description = "SNS topic ARN told when a fixed host's EC2 status-check alarms fire or clear. Empty means the alerts topic from alerts_topic_arn or alerts_email, when one is set. Unlike alerts_topic_arn, this input arms no memory alarm and grants the host no publish right. The topic must be in this module's AWS region; its policy must let CloudWatch alarms publish, and the caller manages it."
  type        = string
  default     = ""
  nullable    = false
  validation {
    condition = var.health_alerts_topic_arn == "" || (
      can(regex("^arn:aws(-[a-z]+)*:sns:[a-z]{2}(-[a-z]+)+-[0-9]+:[0-9]{12}:([A-Za-z0-9_-]{1,256}|[A-Za-z0-9_-]{1,251}\\.fifo)$", var.health_alerts_topic_arn)) &&
      try(split(":", var.health_alerts_topic_arn)[3] == data.aws_region.current.region, false)
    )
    error_message = "health_alerts_topic_arn must be a concrete SNS topic ARN in this module's AWS region, without wildcards or a subscription suffix."
  }
}

variable "alert_publish_topic_arns" {
  description = "Additional SNS topic ARNs the host may publish alerts to. This grant does not configure CARLOS_ALERT_SNS_TOPIC_ARN."
  type        = set(string)
  default     = []
  nullable    = false
  validation {
    condition = alltrue([for arn in var.alert_publish_topic_arns : can(regex(
      "^arn:aws(-[a-z]+)*:sns:[a-z]{2}(-[a-z]+)+-[0-9]+:[0-9]{12}:([A-Za-z0-9_-]{1,256}|[A-Za-z0-9_-]{1,251}\\.fifo)$", arn
    ))])
    error_message = "alert_publish_topic_arns must contain concrete SNS topic ARNs without wildcards or subscription suffixes"
  }
}

variable "sibling_staging_arns" {
  description = "Sibling regions' data-bucket ARNs this host may STAGE residence-moves into (instance-move spec, issue #331). The grant is moves/*-scoped push-only: Put/Delete on the staging objects and a prefix-conditioned ListBucket — never instances/*, never GetObject, so residency-at-rest holds while a move's delta rounds run. Empty (the default): no cross-bucket statement at all."
  type        = list(string)
  default     = []
}

variable "store_bucket_prefix" {
  description = "Bucket-name prefix this deployment mints object stores under (CARLOS_STORE_BUCKET_PREFIX, e.g. \"carlos-\"). Set it and the host role gains the object-storage provisioning grant: bucket lifecycle plus the IAM user lifecycle, both scoped to this prefix and to the store user path, and the module creates the permissions boundary those users are made under. Empty (the default): no store grant and no boundary, which is every deployment that has not switched object storage on."
  type        = string
  default     = ""
  # Only with managed fleets on: an IAM wildcard or policy variable here (or
  # in store_user_path) would reach fleet buckets or users through the store
  # grant, whatever the literal comparisons in managed_fleet_bucket_prefix and
  # managed_fleet_user_path say. The managed prefix and path already admit no
  # such character. Object-storage-only plans are unchanged.
  validation {
    condition     = !var.managed_fleets_enabled || var.store_bucket_prefix == "" || !can(regex("[*?]|\\$\\{", var.store_bucket_prefix))
    error_message = "With managed fleets on, store_bucket_prefix must be a literal prefix: no *, ? or $${ (IAM reads them as wildcards or policy variables, which could reach fleet buckets)."
  }
}

variable "store_user_path" {
  description = "IAM path every store principal lives under (objstore.UserPath). It is what scopes the role's user-lifecycle grant to store users and nothing else, so it must match the platform constant exactly — change it here without changing it there and the console can create a user it then cannot give a key to."
  type        = string
  default     = "/carlos-store/"
  validation {
    condition     = !var.managed_fleets_enabled || var.store_bucket_prefix == "" || !can(regex("[*?]|\\$\\{", var.store_user_path))
    error_message = "With managed fleets on, store_user_path must be a literal IAM path: no *, ? or $${ (IAM reads them as wildcards or policy variables, which could reach fleet users)."
  }
}

variable "store_scanning" {
  description = "Let this host's role READ and TAG objects under store_bucket_prefix, which is what the console's virus scanner needs (s3:GetObject, s3:GetObjectTagging, s3:PutObjectTagging). Off by default: without it the console provisions stores and never reads tenant data. Set it only on the box that runs the console, and only on a deployment that runs a scanner (infra/modules/scanner-host). Requires store_bucket_prefix."
  type        = bool
  default     = false
}

variable "store_conversion" {
  description = "Let this host's role check and set the bucket settings media conversion and browser uploads rely on, for buckets under store_bucket_prefix, and let store users list and abort their multipart uploads. Off by default: the role gets no new grant and the store user boundary does not change. Set it only on the box that runs the console, together with CARLOS_STORE_CONVERSION=1 on the console. Requires a dedicated store_bucket_prefix ending in -store-, such as carlos-store-, that none of the deployment, data or sibling staging buckets start with and that does not overlap managed_fleet_bucket_prefix. With managed fleets on, managed_fleets_inline_retired must be true."
  type        = bool
  default     = false
}

variable "store_versioning" {
  description = "Allow this host's role to turn bucket versioning on under store_bucket_prefix, keep old versions with a platform lifecycle rule, list old versions, copy one back for a restore, and delete every version when a versioned store is destroyed. Off by default: the role gets no new permissions. The store user boundary does not change whether this is on or off. Set it only on the box that runs the console, and also set CARLOS_STORE_VERSIONING=1 on the console. Use a dedicated store_bucket_prefix ending in -store-, such as carlos-store-. No deployment, data or sibling staging bucket may start with that prefix, and it must not overlap managed_fleet_bucket_prefix."
  type        = bool
  default     = false
}

variable "single_box_generations" {
  description = "Let a fixed box, one that serves its region's HA instances alone, copy exact versions of its database backup files. Set it before CARLOS_HA_GENERATIONS=single in the box's host.env (docs/region-ha-runbook.md). Off by default: the role gets no new permission. A group's members always have it, so a group refuses it."
  type        = bool
  default     = false
  nullable    = false
  validation {
    condition     = !var.single_box_generations || var.mode != "group"
    error_message = "single_box_generations is for a fixed box; a group's members already have the permission."
  }
}

variable "store_write_credentials" {
  description = "Let stores issue write credentials: temporary credentials that can only upload under one folder of a store, for a service such as a LiveKit recorder. Adds GetFederationToken for session names under carlos-write- and the two multipart actions to the store user boundary; only a store's writer user, which never holds a lasting key, has an inline policy that uses them. Off by default: the boundary does not change. The console role gets no new permissions either way. Set it only with store_bucket_prefix, together with CARLOS_STORE_WRITE_CREDENTIALS=1 on the console."
  type        = bool
  default     = false
}

variable "relay" {
  description = "Open the platform STUN/TURN relay's ports (udp+tcp 3478, udp 49152-65535). Off by default; a box also needs /etc/carlos/relay-masters before the unit starts."
  type        = bool
  default     = false
}

variable "console_mail_from" {
  description = "The console's own From address (CARLOS_CONSOLE_MAIL_FROM, or noreply@console-mail.bab.<platform suffix>). Empty: the host role gets no ses:SendEmail and the console sends no email of its own."
  type        = string
  default     = ""
  validation {
    condition     = var.console_mail_from == "" || can(regex("^[a-z0-9._%+-]+@[a-z0-9.-]+\\.[a-z]{2,}$", var.console_mail_from))
    error_message = "console_mail_from must be one lowercase email address, the exact From the console sends (CARLOS_CONSOLE_MAIL_FROM, or noreply@console-mail.bab.<platform suffix>)."
  }
}

variable "console_mail_region" {
  description = "SES region the console sends from (CARLOS_MAIL_REGION). Required when console_mail_from is set."
  type        = string
  default     = ""
}

variable "mode" {
  type     = string
  default  = "fixed"
  nullable = false
  validation {
    condition     = contains(["fixed", "group"], var.mode)
    error_message = "mode must be fixed or group"
  }

}

variable "box_count" {
  type     = number
  default  = 1
  nullable = false
  validation {
    condition     = var.box_count >= 1 && floor(var.box_count) == var.box_count
    error_message = "box_count must be a positive whole number"
  }
}

variable "group_config" {
  type = object({
    deployment                = string
    region                    = string
    placement_region          = string
    pools                     = set(string)
    ami_id                    = string
    release                   = string
    configuration_kms_key_arn = string
  })
  default = null
  validation {
    condition = var.mode != "group" || var.group_config == null ? true : (
      alltrue([for value in [var.group_config.deployment, var.group_config.region] : can(regex("^[a-z][a-z0-9-]{0,31}$", value))]) &&
      var.group_config.region != "shared" &&
      (var.group_config.placement_region == "" || var.group_config.placement_region == var.group_config.region) &&
      length(var.group_config.pools) > 0 && alltrue([for pool in var.group_config.pools : can(regex("^[a-z][a-z0-9-]{0,31}$", pool))]) &&
      can(regex("^ami-[0-9a-f]{17}$", var.group_config.ami_id)) &&
      can(regex("^(v[0-9]+\\.[0-9]+\\.[0-9]+(-[a-zA-Z0-9.-]+)?|[0-9a-f]{64})$", var.group_config.release)) &&
      can(regex("^arn:${data.aws_partition.current[0].partition}:kms:${data.aws_region.current.region}:${data.aws_caller_identity.current.account_id}:key/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", var.group_config.configuration_kms_key_arn)) &&
      alltrue([for arn in [var.deployment_bucket_arn, var.data_bucket_arn] : can(regex("^arn:${data.aws_partition.current[0].partition}:s3:::[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$", arn))])
    )
    error_message = "group_config must name valid deployment, region, and pool identifiers, a pinned AMI and release, a regional configuration KMS key, and deployment and data bucket ARNs"
  }
}

variable "group_zones" {
  type = map(object({
    subnet_id     = string
    allocation_id = string
  }))
  default  = {}
  nullable = false
  validation {
    condition = var.mode != "group" ? true : (
      length(var.group_zones) >= 2 &&
      length(distinct([for zone in var.group_zones : zone.subnet_id])) == length(var.group_zones) &&
      alltrue([for az, zone in var.group_zones : can(regex("^${data.aws_region.current.region}[a-z]$", az)) && can(regex("^subnet-[0-9a-f]{17}$", zone.subnet_id))]) &&
      alltrue([for zone in var.group_zones : zone.allocation_id == null ? true : can(regex("^eipalloc-[0-9a-f]{17}$", zone.allocation_id))]) &&
      length(distinct(compact([for zone in var.group_zones : zone.allocation_id]))) == length([for zone in var.group_zones : zone if zone.allocation_id != null])
    )
    error_message = "group_zones needs at least two distinct public subnets in regional availability zones, with no reused EIP allocation"
  }
}

variable "group_ingress" {
  type = object({
    nlb_arn               = string
    nlb_security_group_id = string
    target_group_arns     = map(string)
    public_ips            = map(string)
  })
  default = null
  validation {
    condition = var.mode != "group" || var.group_ingress == null ? true : (
      toset(keys(var.group_ingress.target_group_arns)) == toset(["80", "443"]) &&
      length(distinct(values(var.group_ingress.target_group_arns))) == 2 &&
      toset(keys(var.group_ingress.public_ips)) == toset(keys(var.group_zones)) &&
      length(distinct(values(var.group_ingress.public_ips))) == length(var.group_zones) &&
      alltrue([for ip in var.group_ingress.public_ips : can(cidrnetmask("${ip}/32"))]) &&
      can(regex("^sg-[0-9a-f]{17}$", var.group_ingress.nlb_security_group_id)) &&
      can(regex("^arn:${data.aws_partition.current[0].partition}:elasticloadbalancing:${data.aws_region.current.region}:${data.aws_caller_identity.current.account_id}:loadbalancer/net/[A-Za-z0-9/-]+$", var.group_ingress.nlb_arn)) &&
      alltrue([for arn in var.group_ingress.target_group_arns : can(regex("^arn:${data.aws_partition.current[0].partition}:elasticloadbalancing:${data.aws_region.current.region}:${data.aws_caller_identity.current.account_id}:targetgroup/[A-Za-z0-9/-]+$", arn))])
    )
    error_message = "group_ingress must name this account and region's NLB, both target groups, its security group and one distinct public IPv4 per group zone"
  }
}

variable "group_launch_template_version" {
  type     = number
  default  = 1
  nullable = false
  validation {
    condition     = var.group_launch_template_version >= 1 && floor(var.group_launch_template_version) == var.group_launch_template_version
    error_message = "group_launch_template_version must pin a positive numeric version"
  }
}

variable "group_transaction_open" {
  type        = bool
  default     = false
  nullable    = false
  description = "Set from the operator transaction record before planning. An open transaction refuses group changes."
  validation {
    condition     = !var.group_transaction_open
    error_message = "finish the open group maintenance transaction before planning or applying infrastructure"
  }
}

# ---- managed fleets (issue #457 phase 2b-1) ---------------------------------
#
# Off by default. Switching it on is a live IAM change on the console host
# and needs its own approved plan; see managed_fleets.tf for the grant.

variable "managed_fleets_enabled" {
  description = "Let this host's role launch and terminate managed fleet boxes and make each fleet's bucket and bounded IAM user (managed_fleets.tf). Off by default: without it the role gets no managed fleet grant at all. Set it only on the box that runs the console, in fixed mode, and only for a scoped, approved rollout."
  type        = bool
  default     = false
  nullable    = false
  validation {
    condition     = !var.managed_fleets_enabled || var.mode == "fixed"
    error_message = "managed_fleets_enabled is for the console host in fixed mode. A region group's boxes never launch managed fleet boxes."
  }
}

variable "managed_fleets_deployment" {
  description = "Deployment name managed fleet boxes are tagged with (carlos:deployment), the same value the console runs as. The grant only launches boxes carrying it and only terminates or reads boxes that already carry it. Required when managed_fleets_enabled is true."
  type        = string
  default     = ""
  nullable    = false
  validation {
    condition     = !var.managed_fleets_enabled || can(regex("^[a-z][a-z0-9-]{0,31}$", var.managed_fleets_deployment))
    error_message = "managed_fleets_deployment must be this deployment's name: lowercase letters, digits and hyphens, starting with a letter, at most 32 characters, with no wildcards."
  }
}

variable "managed_fleets_regions" {
  description = "Regions managed fleet boxes may launch in, keyed by AWS region name. Each names the one approved arm64 image, the subnets and dedicated security groups a box may use, and the instance types allowed there. The grant names exactly these and nothing else. Required when managed_fleets_enabled is true."
  type = map(object({
    image           = string
    subnets         = set(string)
    security_groups = set(string)
    instance_types  = set(string)
  }))
  default  = {}
  nullable = false
  validation {
    condition     = !var.managed_fleets_enabled || length(var.managed_fleets_regions) > 0
    error_message = "managed_fleets_regions must name at least one region when managed_fleets_enabled is true."
  }
  validation {
    condition = !var.managed_fleets_enabled || alltrue([
      for region, cfg in var.managed_fleets_regions :
      can(regex("^[a-z]{2}(-[a-z]+)+-[0-9]{1,2}$", region)) &&
      can(regex("^ami-([0-9a-f]{8}|[0-9a-f]{17})$", cfg.image)) &&
      length(cfg.subnets) > 0 && alltrue([for s in cfg.subnets : can(regex("^subnet-([0-9a-f]{8}|[0-9a-f]{17})$", s))]) &&
      length(cfg.security_groups) > 0 && length(cfg.security_groups) <= 16 &&
      alltrue([for g in cfg.security_groups : can(regex("^sg-([0-9a-f]{8}|[0-9a-f]{17})$", g))]) &&
      length(cfg.instance_types) > 0 &&
      alltrue([for t in cfg.instance_types : can(regex("^([a-z]+[0-9]+(g|gd|gn|gen))\\.(nano|micro|small|medium|large|xlarge|(2|4|8|12|16|24|32|48|64|96|112)xlarge|metal)$", t))])
    ])
    error_message = "Each managed_fleets_regions entry needs an AWS region name as its key, one image ID (ami-...), at least one subnet ID (subnet-...), one to 16 security group IDs (sg-...) and at least one arm64 Graviton instance type. Wildcards are refused."
  }
  validation {
    condition = !var.managed_fleets_enabled || (
      length(flatten([for cfg in values(var.managed_fleets_regions) : tolist(cfg.subnets)])) == length(distinct(flatten([for cfg in values(var.managed_fleets_regions) : tolist(cfg.subnets)]))) &&
      length(flatten([for cfg in values(var.managed_fleets_regions) : tolist(cfg.security_groups)])) == length(distinct(flatten([for cfg in values(var.managed_fleets_regions) : tolist(cfg.security_groups)])))
    )
    error_message = "A subnet or security group belongs to one region, so the same ID cannot appear under two regions in managed_fleets_regions."
  }
}

variable "managed_fleets_inline_retired" {
  description = "Temporary, for moving the managed fleet grant to a customer-managed policy without a gap. Leave it false for the first apply after upgrading: the role keeps its inline copy and gains the managed one when the grant fits IAM's 6,144-character customer-managed policy limit. If the grant is too large, the module keeps the inline copy and refuses setting it true until the grant fits. Then set it true and apply again to remove the inline copy. store_conversion with managed fleets on requires it to be true. This variable goes once every root has set it."
  type        = bool
  default     = false
  nullable    = false
}

variable "managed_fleets_legacy_boundary" {
  description = "Temporary, for the move of managed fleet users from <iam_name>-store-boundary to their own boundary (<iam_name>-managed-fleet-boundary). There is no default: with managed_fleets_enabled every root must state it, because false strips the fleet statements from the store boundary (or deletes it) and any fleet user still bound to it loses its access. Set it true while any fleet user is still bound to the store boundary: the store boundary keeps the fleet statements and the console may make or repair a fleet user under either boundary. The new boundary opens only the bucket named by managed_fleet_bucket_prefix and the user's own name, so it works only for users named by 24 hex characters alone. A user named managed-fleet- and 24 hex characters, as earlier consoles made them, loses its bucket if its boundary is changed to the new policy, even though the boundary's ARN then looks right. There is no in-place move for those users: close managed fleet provisioning, remove those fleets, their users and their buckets, then switch the console's CARLOS_MANAGED_FLEET_BOUNDARY to managed_fleet_user_boundary_arn and set this false. A deployment with no fleet users sets it false. A root whose store boundary was made by hand, outside this module, never sets it true. Requires managed_fleets_enabled. This variable goes once no root has a fleet user bound to its store boundary."
  type        = bool
  default     = null
  nullable    = true
  validation {
    condition     = !var.managed_fleets_enabled || var.managed_fleets_legacy_boundary != null
    error_message = "With managed fleets on, set managed_fleets_legacy_boundary: true while any fleet user is still bound to <iam_name>-store-boundary, false only when there are none. False while a user is still bound strips that user's access. Changing the boundary of a user named managed-fleet-* does not move it: see this variable's description."
  }
  validation {
    condition     = var.managed_fleets_legacy_boundary != true || var.managed_fleets_enabled
    error_message = "managed_fleets_legacy_boundary keeps existing managed fleet users working during the boundary move, so it needs managed_fleets_enabled."
  }
}

variable "managed_fleet_bucket_prefix" {
  description = "Bucket-name prefix reserved for managed fleet buckets (each bucket is this prefix plus 24 hex characters), the console's fleet bucket prefix setting. The grant creates and configures buckets under it only. It must not cover the deployment or data buckets and must not overlap store_bucket_prefix. Required when managed_fleets_enabled is true."
  type        = string
  default     = ""
  nullable    = false
  validation {
    condition = !var.managed_fleets_enabled || (
      can(regex("^[a-z0-9][a-z0-9-]{0,23}$", var.managed_fleet_bucket_prefix)) &&
      !startswith(var.managed_fleet_bucket_prefix, "xn--") &&
      !startswith(var.managed_fleet_bucket_prefix, "sthree-") &&
      !startswith(var.managed_fleet_bucket_prefix, "amzn-s3-demo-")
    )
    error_message = "managed_fleet_bucket_prefix must be 1 to 24 lowercase letters, digits or hyphens, starting with a letter or digit, with no wildcards and no reserved S3 prefix. The cap keeps each fleet user's inline policy inside IAM's 2,048-character limit."
  }
  validation {
    condition = !var.managed_fleets_enabled || var.managed_fleet_bucket_prefix == "" || !anytrue([
      for arn in concat([var.deployment_bucket_arn, var.data_bucket_arn], var.sibling_staging_arns) :
      startswith(trimprefix(arn, "arn:aws:s3:::"), var.managed_fleet_bucket_prefix)
    ])
    error_message = "managed_fleet_bucket_prefix covers this deployment's own deployment, data or staging bucket. Choose a prefix none of them starts with."
  }
  validation {
    condition = !var.managed_fleets_enabled || var.store_bucket_prefix == "" || var.managed_fleet_bucket_prefix == "" || !(
      startswith(var.store_bucket_prefix, var.managed_fleet_bucket_prefix) ||
      startswith(var.managed_fleet_bucket_prefix, var.store_bucket_prefix)
    )
    error_message = "managed_fleet_bucket_prefix and store_bucket_prefix overlap. Neither may start with the other, so fleet buckets and object stores never share a name space."
  }
}

variable "managed_fleet_user_path" {
  description = "IAM path every managed fleet user lives under, the console's fleet user path setting. It scopes the role's user grant to fleet users only. It must differ from store_user_path and sit outside it."
  type        = string
  default     = "/carlos-managed-fleet/"
  nullable    = false
  validation {
    condition = !var.managed_fleets_enabled || (
      length(var.managed_fleet_user_path) <= 512 &&
      can(regex("^/([A-Za-z0-9+=,.@_-]+/)+$", var.managed_fleet_user_path))
    )
    error_message = "managed_fleet_user_path must be an IAM path below the root, such as /carlos-managed-fleet/, with no wildcards."
  }
  validation {
    condition = !var.managed_fleets_enabled || !(
      startswith(var.managed_fleet_user_path, var.store_user_path) ||
      startswith(var.store_user_path, var.managed_fleet_user_path)
    )
    error_message = "managed_fleet_user_path overlaps store_user_path. Neither may contain the other, so object storage users and fleet users never share a grant."
  }
}

variable "ingress_target_group_arns" {
  description = <<-EOT
    Fixed mode only: the target groups this box is registered in, when an
    operator's tofu attaches it to a network load balancer
    (aws_lb_target_group_attachment). Set, the host role gains
    elasticloadbalancing:DescribeTargetHealth and
    DescribeTargetGroupAttributes, the reads the W6 ingress drain makes when
    the box is stopped on purpose (fixed-edge ingress drain spec §4.1, §8),
    and output ingress_target_groups gives the value for the box's
    CARLOS_INGRESS_TARGET_GROUPS.

    The host.env key is a separate step, on purpose. Apply the target group
    attributes and this role first, check them with
    `aws elbv2 describe-target-group-attributes`, and only then add the key.
    Until the key is there the drain is not_armed; with the key and the
    wrong attributes the drain reports unverified, never withdrawn.

    Empty (the default): no load balancer read and no value, which is every
    fixed box not behind an NLB. Group mode refuses it: group members leave
    the load balancer through the region HA drain.
  EOT
  type        = list(string)
  default     = []
  nullable    = false
  validation {
    condition = alltrue([for arn in var.ingress_target_group_arns :
      can(regex("^arn:aws(-[a-z]+)*:elasticloadbalancing:[a-z0-9-]+:[0-9]{12}:targetgroup/[A-Za-z0-9-]{1,32}/[0-9a-f]{16}$", arn))
    ]) && length(distinct(var.ingress_target_group_arns)) == length(var.ingress_target_group_arns)
    error_message = "ingress_target_group_arns must be distinct Elastic Load Balancing target group ARNs (arn:aws:elasticloadbalancing:<region>:<account>:targetgroup/<name>/<id>)."
  }
}

variable "mailer" {
  description = <<-EOT
    The box-local mailer's IAM user (platform mail submission plan, Task 8).
    Null, the default, creates nothing: every deployment that has not
    switched mail submission on. Set, it creates carlos-mailer-<region>
    under /carlos-mailer/ with SendRawEmail in ses_region and read-only
    GetObject on the sender, domain and instance records, and NO access
    key: the operator creates the key and arms each box by hand
    (docs/mailer-runbook.md). ses_account_id must be the account this
    module runs in. deployment_bucket_kms_key_arn is only for an SSE-KMS
    deployment bucket.
  EOT
  type = object({
    ses_region                    = string
    ses_account_id                = string
    deployment_bucket_region      = string
    deployment_bucket_kms_key_arn = optional(string, "")
  })
  default = null
  validation {
    condition = var.mailer == null || (
      can(regex("^[a-z]{2}(-[a-z]+)+-[0-9]$", var.mailer.ses_region)) &&
      can(regex("^[0-9]{12}$", var.mailer.ses_account_id)) &&
      can(regex("^[a-z]{2}(-[a-z]+)+-[0-9]$", var.mailer.deployment_bucket_region)) &&
      (var.mailer.deployment_bucket_kms_key_arn == "" || can(regex("^arn:aws[a-z-]*:kms:", var.mailer.deployment_bucket_kms_key_arn)))
    )
    error_message = "mailer needs an AWS region for ses_region and deployment_bucket_region, a 12-digit ses_account_id, and a KMS key ARN or nothing for deployment_bucket_kms_key_arn."
  }
}
