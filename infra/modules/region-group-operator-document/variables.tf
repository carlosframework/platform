variable "name" {
  type     = string
  nullable = false
  validation {
    condition     = can(regex("^[A-Za-z0-9_.-]{3,128}$", var.name)) && !startswith(var.name, "AWS-") && var.name != "SSM-SessionManagerRunShell"
    error_message = jsondecode(file("${path.module}/text.json")).name
  }
}

variable "description" {
  type     = string
  nullable = false
  default  = "CARLOS group maintenance: one framed noninteractive command as root"
}

variable "tags" {
  type     = map(string)
  nullable = false
  default  = {}
}

variable "harness_bundle_sha256" {
  type     = string
  nullable = true
  default  = null
  validation {
    condition     = var.harness_bundle_sha256 == null ? true : can(regex("^[0-9a-f]{64}$", var.harness_bundle_sha256))
    error_message = jsondecode(file("${path.module}/text.json")).sha256
  }
}
