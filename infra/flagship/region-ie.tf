# The IE region of the flagship: one Graviton box running `carlos agent`,
# behind an Elastic IP. The box is disposable by construction — all
# durable state is in the buckets — so there is no backup story for hosts
# at all, only for buckets. Residency is enforced in the module: the host
# role reaches the deployment bucket plus ITS OWN region's data bucket
# and nothing else.

module "host_ie" {
  source                = "../modules/region-host"
  name                  = "carlos-flagship-ie"
  sg_description        = "carlos flagship IE host"
  iam_name              = "carlos-flagship-host"
  instance_type         = "t4g.small"
  root_volume_size      = 20
  user_data             = file("${path.module}/host-init.sh")
  deployment_bucket_arn = module.buckets.deployment_bucket_arn
  data_bucket_arn       = module.buckets.data_bucket_arn
  ssm_parameter_arn     = "arn:aws:ssm:eu-west-1:${local.account}:parameter/carlos/*"
}

# State surgery from the pre-module layout (refactor 2026-08-01) — pure
# bookkeeping, no real resource is touched.
moved {
  from = aws_security_group.host_ie
  to   = module.host_ie.aws_security_group.host
}

moved {
  from = aws_iam_role.host
  to   = module.host_ie.aws_iam_role.host
}

moved {
  from = aws_iam_role_policy.host_buckets
  to   = module.host_ie.aws_iam_role_policy.host_buckets
}

moved {
  from = aws_iam_role_policy_attachment.host_ssm
  to   = module.host_ie.aws_iam_role_policy_attachment.host_ssm
}

moved {
  from = aws_iam_instance_profile.host
  to   = module.host_ie.aws_iam_instance_profile.host
}

moved {
  from = aws_instance.host_ie
  to   = module.host_ie.aws_instance.host
}

moved {
  from = aws_eip.host_ie
  to   = module.host_ie.aws_eip.host
}
