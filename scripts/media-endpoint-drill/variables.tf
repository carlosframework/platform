variable "run_id" {
  description = "The drill run's id, 16 hex characters: names the user and the log group."
  type        = string
  validation {
    condition     = can(regex("^[0-9a-f]{16}$", var.run_id))
    error_message = "run_id must be 16 lower-case hex characters."
  }
}

variable "region" {
  description = "The engine's region. The bucket and the log group are made there."
  type        = string
}

variable "dev_profile" {
  description = "The AWS profile of the account the engine runs in."
  type        = string
}

variable "foreign_profile" {
  description = "The AWS profile of the unrelated account."
  type        = string
}

variable "dev_account_id" {
  description = "The dev profile must be this account."
  type        = string
}

variable "foreign_account_id" {
  description = "The foreign profile must be this account."
  type        = string
}

variable "bucket" {
  description = "The drill bucket's name, in the dev account."
  type        = string
}

variable "repository_arn" {
  description = "The engine's image repository, which the user may pull from."
  type        = string
}
