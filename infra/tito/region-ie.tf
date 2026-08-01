# The IE region of Tito's deployment: edge/control-plane home (Tito infra
# spec §2.2). One Graviton box running `carlos agent`. t4g.medium — the
# Hetzner fleet's whole workload fits with headroom (its redline was 3.8GB
# with ~20 instances at ~190MB).
#
# Residency is enforced in the module: this host's role reaches the
# deployment bucket plus the IE data bucket and nothing else. A future
# Sydney host's module instance will not include the IE bucket — the
# wrong-region wake the spec requires to fail loudly fails at the IAM
# layer.

module "host_ie" {
  source                = "../modules/region-host"
  name                  = "carlos-tito-ie"
  sg_description        = "carlos tito IE host"
  iam_name              = "carlos-tito-host-ie"
  instance_type         = "t4g.medium"
  root_volume_size      = 40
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
  from = aws_iam_role.host_ie
  to   = module.host_ie.aws_iam_role.host
}

moved {
  from = aws_iam_role_policy.host_ie_buckets
  to   = module.host_ie.aws_iam_role_policy.host_buckets
}

moved {
  from = aws_iam_role_policy_attachment.host_ie_ssm
  to   = module.host_ie.aws_iam_role_policy_attachment.host_ssm
}

moved {
  from = aws_iam_instance_profile.host_ie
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
