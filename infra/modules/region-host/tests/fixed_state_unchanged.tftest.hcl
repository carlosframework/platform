# Plan-time tests for the host instance's metadata service settings.
# mock_provider means no AWS account and no credentials.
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

# The termination queue's ARN feeds an EventBridge target, which the provider
# validates as an ARN; the mock's random string is not one.
override_resource {
  target = aws_sqs_queue.terminations
  values = { arn = "arn:aws:sqs:eu-west-1:123456789012:carlos-test-host-terminations" }
}

variables {
  name                  = "carlos-test-ie"
  sg_description        = "carlos test host"
  iam_name              = "carlos-test-host"
  instance_type         = "t4g.small"
  root_volume_size      = 20
  user_data             = "#!/bin/sh\n"
  deployment_bucket_arn = "arn:aws:s3:::carlos-test-platform"
  data_bucket_arn       = "arn:aws:s3:::carlos-test-ie"
  ssm_parameter_arn     = "arn:aws:ssm:eu-west-1:123456789012:parameter/carlos/*"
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
run "fixed_state_unchanged" {
  command = plan
  assert {
    condition     = output.group_operator_policy_json == ""
    error_message = "fixed mode must not emit an operator policy"
  }
  assert {
    condition = (
      aws_instance.host[0].instance_type == "t4g.small" &&
      aws_instance.host[0].iam_instance_profile == "carlos-test-host" &&
      aws_instance.host[0].vpc_security_group_ids == toset(["sg-0123456789abcdef0"]) &&
      aws_instance.host[0].user_data == "#!/bin/sh\n" &&
      !aws_instance.host[0].user_data_replace_on_change &&
      aws_instance.host[0].root_block_device[0].volume_size == 20 &&
      aws_instance.host[0].root_block_device[0].volume_type == "gp3" &&
      aws_instance.host[0].root_block_device[0].encrypted &&
      aws_instance.host[0].root_block_device[0].delete_on_termination &&
      aws_eip.host[0].instance == "i-0123456789abcdef0" &&
      aws_iam_instance_profile.host.role == "carlos-test-host"
    )
    error_message = "fixed instance, profile, security group and volume contract changed"
  }
  assert {
    condition = (
      output.instance_id == "i-0123456789abcdef0" &&
      output.eip_public_ip == "192.0.2.10" &&
      output.security_group_id == "sg-0123456789abcdef0" &&
      output.role_name == "carlos-test-host" &&
      output.role_arn == "arn:aws:iam::123456789012:role/carlos-test-host" &&
      output.ami_id == "ami-0123456789abcdef0" &&
      output.vpc_cidr == "10.0.0.0/16" && output.store_user_boundary_arn == null
    )
    error_message = "legacy fixed outputs changed"
  }
  assert {
    condition = length(aws_security_group.host[0].ingress) == 2 && alltrue([
      for rule in aws_security_group.host[0].ingress :
      rule.protocol == "tcp" && contains([80, 443], rule.from_port) &&
      rule.to_port == rule.from_port && rule.cidr_blocks == tolist(["0.0.0.0/0"])
    ])
    error_message = "fixed public ingress changed"
  }
}
