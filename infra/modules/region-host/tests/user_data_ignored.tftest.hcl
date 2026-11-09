# A user_data edit must not plan a change to a live fixed host: user_data
# runs only at first boot, and an in-place update is a stop/start.
# mock_provider: no AWS account. The first run applies against the mock to
# give the second run a prior state to plan from.
mock_provider "aws" {
  mock_data "aws_region" { defaults = { region = "eu-west-1" } }
}

override_data {
  target = data.aws_vpcs.default
  values = { ids = ["vpc-0aaaaaaaaaaaaaaaa"] }
}
override_data {
  target = data.aws_caller_identity.current
  values = { account_id = "123456789012" }
}
override_data {
  target = data.aws_ami.debian_arm64
  values = { id = "ami-0123456789abcdef0" }
}
override_data {
  target = data.aws_vpc.host
  values = { cidr_block = "10.0.0.0/16" }
}
override_resource {
  target = aws_sqs_queue.terminations
  values = { arn = "arn:aws:sqs:eu-west-1:123456789012:carlos-test-host-terminations" }
}
override_resource {
  target = aws_instance.host
  values = { id = "i-0123456789abcdef0" }
}
override_resource {
  target = aws_security_group.host
  values = { id = "sg-0123456789abcdef0" }
}
override_resource {
  target = aws_iam_role.host
  values = { arn = "arn:aws:iam::123456789012:role/carlos-test-host" }
}
override_resource {
  target = aws_eip.host
  values = { public_ip = "192.0.2.10" }
}

variables {
  name                  = "carlos-test-ie"
  sg_description        = "carlos test host"
  iam_name              = "carlos-test-host"
  instance_type         = "t4g.small"
  root_volume_size      = 20
  deployment_bucket_arn = "arn:aws:s3:::carlos-test-platform"
  data_bucket_arn       = "arn:aws:s3:::carlos-test-ie"
  ssm_parameter_arn     = "arn:aws:ssm:eu-west-1:123456789012:parameter/carlos/*"
}

run "first_boot_script" {
  command = apply
  variables {
    user_data = "#!/bin/sh\necho first\n"
  }
  assert {
    condition     = aws_instance.host[0].user_data == "#!/bin/sh\necho first\n"
    error_message = "a new box must boot with the given user_data"
  }
}

run "edited_script_leaves_the_live_box_alone" {
  command = plan
  variables {
    user_data = "#!/bin/sh\necho first\n# a later edit to the deployment's host-init\n"
  }
  assert {
    condition     = aws_instance.host[0].user_data == "#!/bin/sh\necho first\n"
    error_message = "a user_data edit must not plan a change to the live instance (it would stop and start the box)"
  }
}

run "other_instance_changes_still_plan" {
  command = plan
  variables {
    user_data     = "#!/bin/sh\necho first\n"
    instance_type = "t4g.medium"
  }
  assert {
    condition     = aws_instance.host[0].instance_type == "t4g.medium"
    error_message = "ignoring user_data must not hide other instance changes"
  }
}
