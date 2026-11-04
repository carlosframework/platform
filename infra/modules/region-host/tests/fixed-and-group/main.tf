locals {
  fixture = {
    mode                  = "group"
    name                  = "carlos-dev-ie-group"
    iam_name              = "carlos-dev-ie-group"
    sg_description        = "test group"
    instance_type         = "t4g.micro"
    root_volume_size      = 20
    user_data             = ""
    deployment_bucket_arn = "arn:aws:s3:::carlos-dev-platform"
    data_bucket_arn       = "arn:aws:s3:::carlos-dev-ie"
    ssm_parameter_arn     = ""
    vpc_id                = "vpc-0123456789abcdef0"
    box_count             = 2
    group_config = {
      deployment                = "dev"
      region                    = "ie"
      placement_region          = "ie"
      pools                     = ["default"]
      ami_id                    = "ami-0123456789abcdef0"
      release                   = "v0.100.0"
      configuration_kms_key_arn = "arn:aws:kms:eu-west-1:123456789012:key/00000000-0000-0000-0000-000000000001"
    }
    group_zones = {
      eu-west-1a = { subnet_id = "subnet-00000000000000001", allocation_id = "eipalloc-00000000000000001" }
      eu-west-1b = { subnet_id = "subnet-00000000000000002", allocation_id = "eipalloc-00000000000000002" }
    }
    group_ingress = {
      nlb_arn               = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/test/1234"
      nlb_security_group_id = "sg-0123456789abcdef0"
      target_group_arns = {
        "80"  = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/test-80/1234"
        "443" = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/test-443/1234"
      }
      public_ips = { eu-west-1a = "198.51.100.10", eu-west-1b = "198.51.100.11" }
    }
  }
}

module "fixed" {
  source                = "../.."
  name                  = "carlos-dev-fixed"
  iam_name              = "carlos-dev-fixed"
  sg_description        = "fixed fixture"
  instance_type         = "t4g.small"
  root_volume_size      = 20
  user_data             = "#!/bin/sh\n"
  deployment_bucket_arn = "arn:aws:s3:::carlos-dev-platform"
  data_bucket_arn       = "arn:aws:s3:::carlos-dev-ie"
  ssm_parameter_arn     = "arn:aws:ssm:eu-west-1:123456789012:parameter/carlos/*"
}
module "group" {
  source                = "../.."
  name                  = local.fixture.name
  sg_description        = local.fixture.sg_description
  iam_name              = local.fixture.iam_name
  instance_type         = local.fixture.instance_type
  root_volume_size      = local.fixture.root_volume_size
  user_data             = local.fixture.user_data
  deployment_bucket_arn = local.fixture.deployment_bucket_arn
  data_bucket_arn       = local.fixture.data_bucket_arn
  ssm_parameter_arn     = local.fixture.ssm_parameter_arn
  mode                  = local.fixture.mode
  vpc_id                = local.fixture.vpc_id
  box_count             = local.fixture.box_count
  group_config          = local.fixture.group_config
  group_zones           = local.fixture.group_zones
  group_ingress         = local.fixture.group_ingress
}
