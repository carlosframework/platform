mock_provider "aws" {
  mock_resource "aws_ssm_document" {
    defaults = {
      arn            = "arn:aws:ssm:eu-west-1:123456789012:document/example-maintenance"
      latest_version = "2"
      hash           = "example-hash"
    }
  }
}

variables {
  name = "example-maintenance"
}

run "tool_only" {
  command = apply
  assert {
    condition     = aws_ssm_document.maintenance.document_type == "Session" && aws_ssm_document.maintenance.document_format == "JSON"
    error_message = "The document must be a JSON Session document."
  }
  assert {
    condition = jsondecode(output.content) == {
      schemaVersion = "1.0"
      description   = var.description
      sessionType   = "NonInteractiveCommands"
      parameters = {
        command = {
          type           = "String"
          description    = local.TEXT.command
          allowedPattern = "^${trimspace(file("${path.module}/tool-pattern.txt"))}$"
        }
      }
      properties = { linux = { commands = "{{ command }}", runAsElevated = true } }
    }
    error_message = "Only the framed command parameter may run, elevated and noninteractively."
  }
  assert {
    condition     = !strcontains(jsondecode(output.content).parameters.command.allowedPattern, "carlos-p3b2-fault") && length(aws_ssm_document.maintenance.tags) == 0
    error_message = "The harness branch must be absent by default."
  }
  assert {
    condition     = output.arn == aws_ssm_document.maintenance.arn && output.name == var.name && output.document_version == aws_ssm_document.maintenance.latest_version && output.hash == aws_ssm_document.maintenance.hash
    error_message = "Outputs must expose the document identity, latest version and hash."
  }
  assert {
    condition     = length(regexall(jsondecode(output.content).parameters.command.allowedPattern, "unframed")) == 0
    error_message = "The tool pattern must compile under RE2 and refuse unframed input."
  }
}

run "with_harness" {
  command = apply
  variables {
    description           = "Example attended witness"
    tags                  = { purpose = "witness" }
    harness_bundle_sha256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
  }
  assert {
    condition     = jsondecode(output.content).parameters.command.allowedPattern == "^(${trimspace(file("${path.module}/tool-pattern.txt"))}|${replace(trimspace(file("${path.module}/harness-pattern.txt")), "HARNESS_SHA256", var.harness_bundle_sha256)})$"
    error_message = "The harness must use the file grammar with the exact pinned bundle digest."
  }
  assert {
    condition     = jsondecode(output.content).description == var.description && aws_ssm_document.maintenance.tags == tomap(var.tags)
    error_message = "Description and tags must pass through unchanged."
  }
  assert {
    condition     = !strcontains(output.content, "HARNESS_SHA256") && strcontains(output.content, var.harness_bundle_sha256)
    error_message = "The digest placeholder must be replaced."
  }
  assert {
    condition     = length(regexall(jsondecode(output.content).parameters.command.allowedPattern, "unframed")) == 0
    error_message = "The combined pattern must compile under RE2 and refuse unframed input."
  }
}

run "harness_removed" {
  command = apply
  variables { harness_bundle_sha256 = null }
  assert {
    condition     = jsondecode(output.content).parameters.command.allowedPattern == "^${trimspace(file("${path.module}/tool-pattern.txt"))}$"
    error_message = "Removing the bundle digest must remove the harness branch."
  }
}

run "aws_name" {
  command = plan
  variables { name = "AWS-example" }
  expect_failures = [var.name]
}
run "default_shell_name" {
  command = plan
  variables { name = "SSM-SessionManagerRunShell" }
  expect_failures = [var.name]
}
run "invalid_name_characters" {
  command = plan
  variables { name = "example/name" }
  expect_failures = [var.name]
}
run "short_name" {
  command = plan
  variables { name = "ab" }
  expect_failures = [var.name]
}
run "long_name" {
  command = plan
  variables { name = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" }
  expect_failures = [var.name]
}
run "uppercase_digest" {
  command = plan
  variables { harness_bundle_sha256 = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" }
  expect_failures = [var.harness_bundle_sha256]
}
run "short_digest" {
  command = plan
  variables { harness_bundle_sha256 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" }
  expect_failures = [var.harness_bundle_sha256]
}
run "long_digest" {
  command = plan
  variables { harness_bundle_sha256 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" }
  expect_failures = [var.harness_bundle_sha256]
}
run "empty_digest" {
  command = plan
  variables { harness_bundle_sha256 = "" }
  expect_failures = [var.harness_bundle_sha256]
}
