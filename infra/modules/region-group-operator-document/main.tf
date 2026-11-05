locals {
  TEXT            = jsondecode(file("${path.module}/text.json"))
  tool_pattern    = trimspace(file("${path.module}/tool-pattern.txt"))
  harness_pattern = var.harness_bundle_sha256 == null ? null : replace(trimspace(file("${path.module}/harness-pattern.txt")), "HARNESS_SHA256", var.harness_bundle_sha256)
  allowed_pattern = local.harness_pattern == null ? "^${local.tool_pattern}$" : "^(${local.tool_pattern}|${local.harness_pattern})$"
  content = jsonencode({
    schemaVersion = "1.0"
    description   = var.description
    sessionType   = "NonInteractiveCommands"
    parameters = {
      command = {
        type           = "String"
        description    = local.TEXT.command
        allowedPattern = local.allowed_pattern
      }
    }
    properties = {
      linux = {
        commands      = "{{ command }}"
        runAsElevated = true
      }
    }
  })
}

resource "aws_ssm_document" "maintenance" {
  name            = var.name
  document_type   = "Session"
  document_format = "JSON"
  content         = local.content
  tags            = var.tags
}
