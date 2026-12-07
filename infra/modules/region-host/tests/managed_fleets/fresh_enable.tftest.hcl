# A fresh enable, planned as a root would plan it: no boundary exists yet, so
# nothing here overrides either boundary's ARN (managed_fleets.tftest.hcl
# does, for its fixture comparisons). The mock provider fills a computed ARN
# with a random string at plan, so a grant that read a boundary's ARN from
# the resource would name that string, not the ARN built from the boundary's
# name, and the first run fails. (A real plan would see it unknown instead,
# and the managed copy's count with it.) Only the grant's own ARN is
# overridden: its attachment checks that it is an ARN, and the grant never
# reads it.
#
# Run from the module directory with this directory as the test directory:
#   tofu init -backend=false -test-directory=tests/managed_fleets
#   tofu test -test-directory=tests/managed_fleets
mock_provider "aws" {
  mock_data "aws_region" { defaults = { region = "eu-west-1" } }
}

override_data {
  target = data.aws_vpcs.default
  values = { ids = ["vpc-0aaaaaaaaaaaaaaaa"] }
}

override_data {
  target = data.aws_caller_identity.current
  values = { account_id = "210987654321" }
}

override_data {
  target = data.aws_ami.debian_arm64
  values = { id = "ami-0aaaaaaaaaaaaaaaa" }
}

override_data {
  target = data.aws_vpc.host
  values = { cidr_block = "10.0.0.0/16" }
}

override_resource {
  target = aws_sqs_queue.terminations
  values = { arn = "arn:aws:sqs:eu-west-1:210987654321:carlos-fresh-host-terminations" }
}

override_resource {
  target = aws_sns_topic.alerts
  values = { arn = "arn:aws:sns:eu-west-1:210987654321:carlos-fresh-ie-alerts" }
}

override_resource {
  target = aws_iam_policy.host_managed_fleets
  values = { arn = "arn:aws:iam::210987654321:policy/carlos-fresh-host-managed-fleets" }
}

variables {
  name                  = "carlos-fresh-ie"
  sg_description        = "carlos fresh host"
  iam_name              = "carlos-fresh-host"
  instance_type         = "t4g.small"
  root_volume_size      = 20
  user_data             = "#!/bin/sh\n"
  deployment_bucket_arn = "arn:aws:s3:::carlos-fresh-platform"
  data_bucket_arn       = "arn:aws:s3:::carlos-fresh-ie"
  ssm_parameter_arn     = "arn:aws:ssm:eu-west-1:210987654321:parameter/carlos/*"

  # managed_fleets_legacy_boundary is set per run, so the last run can
  # leave it out altogether.
  managed_fleets_enabled      = true
  managed_fleets_deployment   = "fresh"
  managed_fleet_bucket_prefix = "carlos-fleet-"
  managed_fleets_regions = {
    "eu-west-1" = {
      image           = "ami-0123456789abcdef0"
      subnets         = ["subnet-0123456789abcdef0", "subnet-0123456789abcdef1"]
      security_groups = ["sg-0123456789abcdef0"]
      instance_types  = ["t4g.small", "t4g.medium"]
    }
  }
}

run "fresh_enable_retired_plans" {
  command = plan
  variables {
    managed_fleets_inline_retired  = true
    managed_fleets_legacy_boundary = false
  }
  assert {
    condition = [
      for st in jsondecode(aws_iam_policy.host_managed_fleets[0].policy).Statement : st.Condition
      if contains(st.Action, "iam:CreateUser")
    ] == [{ StringEquals = { "iam:PermissionsBoundary" = "arn:aws:iam::210987654321:policy/carlos-fresh-host-managed-fleet-boundary" } }]
    error_message = "on a fresh enable the grant names the fleet user boundary by its name-built ARN"
  }
  assert {
    condition = (
      length(aws_iam_policy.host_managed_fleets) == 1 && length(aws_iam_role_policy_attachment.host_managed_fleets) == 1 &&
      length(aws_iam_role_policy.host_managed_fleets) == 0 &&
      aws_iam_policy.managed_fleet_user_boundary[*].name == ["carlos-fresh-host-managed-fleet-boundary"] &&
      length(aws_iam_policy.store_user_boundary) == 0
    )
    error_message = "a fresh retired enable plans one attached grant, its own boundary and nothing inline"
  }
}

# Not retired: the managed copy's count depends on the grant's length, which
# must be known at plan for this to plan at all.
run "fresh_enable_keeps_inline_copy_beside" {
  command = plan
  variables {
    managed_fleets_legacy_boundary = false
  }
  assert {
    condition = (
      length(aws_iam_policy.host_managed_fleets) == 1 && length(aws_iam_role_policy.host_managed_fleets) == 1 &&
      aws_iam_policy.host_managed_fleets[0].policy == aws_iam_role_policy.host_managed_fleets[0].policy
    )
    error_message = "a fresh enable that fits plans the managed copy beside the inline one"
  }
}

run "fresh_enable_oversize_refused" {
  command = plan
  variables {
    managed_fleets_inline_retired  = true
    managed_fleets_legacy_boundary = false
    managed_fleets_regions = {
      for i, r in ["eu-west-1", "eu-central-1", "us-east-1"] : r => {
        image           = "ami-0123456789abcdef${i}"
        subnets         = ["subnet-0123456789abcde${i}0", "subnet-0123456789abcde${i}1"]
        security_groups = ["sg-0123456789abcde${i}0"]
        instance_types  = ["t4g.small", "t4g.medium"]
      }
    }
  }
  expect_failures = [aws_iam_policy.host_managed_fleets]
}

# Omitted altogether: a root that turns managed fleets on and says nothing
# about the legacy boundary is refused.
run "fresh_enable_legacy_omitted_refused" {
  command         = plan
  expect_failures = [var.managed_fleets_legacy_boundary]
}
