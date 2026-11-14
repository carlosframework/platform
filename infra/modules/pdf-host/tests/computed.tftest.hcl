# Mock resources only: this suite never contacts an AWS account.
mock_provider "aws" {}

override_data {
  target = module.pdf.data.aws_security_group.client
  values = { vpc_id = "vpc-0aaaaaaaaaaaaaaaa" }
}

override_data {
  target = module.pdf.data.aws_vpc.client
  values = { default = true }
}

# A standby group the same apply creates has no id at plan time; keying the
# lookups by id would fail to plan.
run "a_standby_group_created_in_the_same_apply_plans" {
  command = plan
  module {
    source = "./tests/computed"
  }
}

# Applied: the id becomes known during apply and the lookup then finds the
# group in the client's VPC, so the ingress admits it.
run "a_computed_standby_group_in_the_client_vpc_applies" {
  command = apply
  module {
    source = "./tests/computed"
  }
  override_data {
    target = module.pdf.data.aws_security_group.additional_client
    values = { vpc_id = "vpc-0aaaaaaaaaaaaaaaa" }
  }
}

# Not tested here: a computed id that resolves to another VPC at apply. The
# precondition on aws_security_group.pdf refuses it (pdf_host.tftest.hcl,
# a_standby_group_in_another_vpc_is_refused, with a known id), but
# expect_failures cannot name an object inside module.pdf, so a failing apply
# through this fixture cannot be asserted.
