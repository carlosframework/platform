variable "name" {
  description = "Prefix for everything this module creates. Task definition families are <name>-<preset>-<class>."
  type        = string
  validation {
    condition     = can(regex("^[a-z0-9][a-z0-9-]{0,30}$", var.name))
    error_message = "name must be 1 to 31 lower-case letters, digits or hyphens, starting with a letter or digit."
  }
}

variable "region" {
  description = "The region the engine runs in. It must be the store region."
  type        = string
  validation {
    condition     = can(regex("^[a-z]{2}(-[a-z]+)+-[0-9]+$", var.region))
    error_message = "region must be an AWS region name."
  }
}

variable "store_region" {
  description = "The region of this deployment's stores."
  type        = string
  validation {
    condition     = can(regex("^[a-z]{2}(-[a-z]+)+-[0-9]+$", var.store_region))
    error_message = "store_region must be an AWS region name."
  }
}

variable "store_bucket_prefix" {
  description = "The name prefix every store bucket of this deployment shares."
  type        = string
  validation {
    # This value is written into IAM and endpoint policies, where * and ? are
    # wildcards and an empty prefix would mean every bucket.
    condition     = can(regex("^[a-z0-9][a-z0-9.-]{2,}$", var.store_bucket_prefix))
    error_message = "store_bucket_prefix must be at least 3 characters of a bucket name, with no wildcards."
  }
}

variable "deployment_bucket_name" {
  description = "The deployment bucket. Conversion results are written under media-results/ there."
  type        = string
  validation {
    condition     = can(regex("^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$", var.deployment_bucket_name))
    error_message = "deployment_bucket_name must be a bucket name."
  }
}

variable "console_role_name" {
  description = "The console's IAM role name. The module attaches one customer-managed policy to it."
  type        = string
  validation {
    condition     = can(regex("^[A-Za-z0-9+=,.@_-]{1,64}$", var.console_role_name))
    error_message = "console_role_name must be an IAM role name."
  }
}

variable "console_role_arn" {
  description = "The console's IAM role ARN, the only principal that may assume the conversion role."
  type        = string
  validation {
    condition     = can(regex("^arn:aws:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]+$", var.console_role_arn))
    error_message = "console_role_arn must be an IAM role ARN."
  }
}

variable "image_digest" {
  description = "The engine image's digest. Empty on the first apply, which creates the repository to push to."
  type        = string
  default     = ""
  validation {
    condition     = var.image_digest == "" || can(regex("^sha256:[0-9a-f]{64}$", var.image_digest))
    error_message = "image_digest must be empty or sha256: and 64 lower-case hex characters."
  }
  validation {
    condition     = var.image_digest == "" ? true : var.image_built_at != "" && var.image_ffmpeg != ""
    error_message = "Set image_built_at and image_ffmpeg with image_digest: all three come from the image's image.json."
  }
}

variable "image_built_at" {
  description = "The built_at value from the image's image.json."
  type        = string
  default     = ""
  validation {
    condition     = var.image_built_at == "" || can(formatdate("YYYY", var.image_built_at))
    error_message = "image_built_at must be an RFC 3339 time."
  }
}

variable "image_ffmpeg" {
  description = "The ffmpeg value from the image's image.json: a Debian package version such as 7:7.1.5-0+deb13u1."
  type        = string
  default     = ""
  validation {
    condition     = var.image_ffmpeg == "" || can(regex("^([0-9]+:)?[0-9][A-Za-z0-9.+~-]*$", var.image_ffmpeg))
    error_message = "image_ffmpeg must be a Debian package version."
  }
}

variable "vpc_cidr" {
  description = "The engine VPC's address range, a /24 split into two /25 subnets."
  type        = string
  default     = "10.98.0.0/24"
  validation {
    condition     = can(cidrsubnet(var.vpc_cidr, 1, 1)) && endswith(var.vpc_cidr, "/24")
    error_message = "vpc_cidr must be an IPv4 /24."
  }
}

variable "logs" {
  description = "Send the codec container's logs to CloudWatch, through a logs endpoint in the VPC."
  type        = bool
  default     = true
}

variable "log_retention_days" {
  description = "Days the engine's and the reaper's logs are kept."
  type        = number
  default     = 14
}

variable "reaper_max_age_minutes" {
  description = "The reaper stops any task older than this. A grant lasts 60 minutes, so it must be longer."
  type        = number
  default     = 70
  validation {
    condition     = var.reaper_max_age_minutes > 60 && floor(var.reaper_max_age_minutes) == var.reaper_max_age_minutes
    error_message = "reaper_max_age_minutes must be a whole number above 60: a grant lasts 60 minutes."
  }
}

variable "classes" {
  description = "One task definition per preset and class. Set ephemeral_gib only if RunTask refuses a per-run storage override."
  type = list(object({
    preset        = string
    class         = string
    cpu           = number
    memory        = number
    ephemeral_gib = optional(number)
  }))
  default = [
    { preset = "video-720p", class = "short", cpu = 4096, memory = 8192 },
    { preset = "video-720p", class = "long", cpu = 16384, memory = 32768 },
    { preset = "audio-aac", class = "short", cpu = 1024, memory = 2048 },
    { preset = "audio-aac", class = "long", cpu = 2048, memory = 4096 },
  ]
  validation {
    condition = (
      join(",", sort([for c in var.classes : "${c.preset}/${c.class}"])) ==
      "audio-aac/long,audio-aac/short,video-720p/long,video-720p/short"
    )
    error_message = "classes must name exactly video-720p and audio-aac, each short and long."
  }
  validation {
    condition     = alltrue([for c in var.classes : c.cpu > 64 && c.memory > 64])
    error_message = "Each class needs more than the 64 CPU units and 64 MiB the deadline container holds."
  }
  validation {
    condition     = alltrue([for c in var.classes : c.ephemeral_gib == null ? true : c.ephemeral_gib >= 21 && c.ephemeral_gib <= 200])
    error_message = "ephemeral_gib must be between 21 and 200, or unset for Fargate's 20 GiB default."
  }
}

variable "drill" {
  description = "The endpoint drill's state. Leave null: only scripts/media-endpoint-drill.sh sets it, on dev."
  type = object({
    endpoints_open        = bool
    foreign_principal_arn = string
  })
  default = null
  validation {
    condition     = var.drill == null ? true : var.drill.endpoints_open != null
    error_message = "drill.endpoints_open must be true or false."
  }
  validation {
    condition     = var.drill == null ? true : can(regex("^arn:aws:iam::[0-9]{12}:user/carlos-media-drill-[0-9a-f]{16}$", var.drill.foreign_principal_arn))
    error_message = "drill.foreign_principal_arn must be the drill's own IAM user, carlos-media-drill-<16 hex characters>."
  }
}
