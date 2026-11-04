locals {
  group_ssm_path                = local.group_enabled ? "/carlos/${var.group_config.deployment}/${var.group_config.region}" : ""
  group_regional_arn            = local.group_enabled ? "arn:${data.aws_partition.current[0].partition}:ssm:${data.aws_region.current.region}:${data.aws_caller_identity.current.account_id}:parameter${local.group_ssm_path}" : ""
  group_shared_arn              = local.group_enabled ? "arn:${data.aws_partition.current[0].partition}:ssm:${data.aws_region.current.region}:${data.aws_caller_identity.current.account_id}:parameter/carlos/${var.group_config.deployment}/shared" : ""
  group_parameter_arns          = [local.group_regional_arn, "${local.group_regional_arn}/*", local.group_shared_arn, "${local.group_shared_arn}/*"]
  group_parameter_actions       = ["ssm:GetParameter", "ssm:GetParameters", "ssm:GetParameterHistory", "ssm:GetParametersByPath"]
  group_bootstrap_object_prefix = local.group_enabled ? "bootstrap/${var.group_config.deployment}/${var.group_config.region}/" : ""
  # Existing move consumers: laneProbe (moves/_lane/), retireOwnMoveState
  # (move-snapshots/), and placeBuildState / generation selection (instances/).
  # Version access stays in this region's data bucket, never sibling buckets.
  group_version_prefixes = ["instances/*", "moves/*", "move-snapshots/*"]
  group_bucket_statements = concat([
    {
      Effect   = "Allow"
      Action   = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]
      Resource = ["${var.deployment_bucket_arn}/*", "${var.data_bucket_arn}/*"]
    },
    {
      Effect   = "Allow"
      Action   = ["s3:ListBucket", "s3:GetBucketLocation"]
      Resource = [var.deployment_bucket_arn, var.data_bucket_arn]
    },
    {
      Effect   = "Allow"
      Action   = ["s3:GetObjectVersion"]
      Resource = ["${var.deployment_bucket_arn}/${local.group_bootstrap_object_prefix}*", "${var.data_bucket_arn}/*"]
    },
    {
      Sid      = "RegionalMoveVersions"
      Effect   = "Allow"
      Action   = ["s3:DeleteObjectVersion"]
      Resource = [for prefix in local.group_version_prefixes : "${var.data_bucket_arn}/${prefix}"]
    },
    {
      Sid       = "RegionalMoveVersionList"
      Effect    = "Allow"
      Action    = ["s3:ListBucketVersions"]
      Resource  = [var.data_bucket_arn]
      Condition = { StringLike = { "s3:prefix" = local.group_version_prefixes } }
    },
    ],
    [for arn in var.sibling_staging_arns : {
      Effect   = "Allow"
      Action   = ["s3:PutObject", "s3:DeleteObject"]
      Resource = "${arn}/moves/*"
    }],
    [for arn in var.sibling_staging_arns : {
      Effect    = "Allow"
      Action    = ["s3:ListBucket"]
      Resource  = arn
      Condition = { StringLike = { "s3:prefix" = "moves/*" } }
    }]
  )
}

resource "aws_iam_role_policy" "group" {
  count = local.group_enabled ? 1 : 0
  name  = "${var.iam_name}-group"
  role  = aws_iam_role.host.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect   = "Allow"
        Action   = local.group_parameter_actions
        Resource = local.group_parameter_arns
      },
      {
        Effect   = "Allow"
        Action   = ["kms:Decrypt"]
        Resource = var.group_config.configuration_kms_key_arn
        Condition = {
          StringEquals = { "kms:ViaService" = "ssm.${data.aws_region.current.region}.${data.aws_partition.current[0].dns_suffix}" }
          StringLike   = { "kms:EncryptionContext:PARAMETER_ARN" = local.group_parameter_arns }
        }
      },
      {
        Effect   = "Allow"
        Action   = ["autoscaling:CompleteLifecycleAction"]
        Resource = "arn:${data.aws_partition.current[0].partition}:autoscaling:${data.aws_region.current.region}:${data.aws_caller_identity.current.account_id}:autoScalingGroup:*:autoScalingGroupName/${var.name}"
        Condition = { StringEquals = {
          "aws:ResourceTag/carlos:deployment" = var.group_config.deployment
          "aws:ResourceTag/carlos:region"     = var.group_config.region
        } }
      },
      {
        Effect    = "Allow"
        Action    = ["ec2:DescribeInstances"]
        Resource  = "*"
        Condition = { StringEquals = { "aws:RequestedRegion" = data.aws_region.current.region } }
      },
      {
        Effect   = "Deny"
        Action   = ["s3:PutObject", "s3:DeleteObject", "s3:DeleteObjectVersion", "s3:PutObjectTagging", "s3:DeleteObjectTagging", "s3:PutObjectVersionTagging", "s3:DeleteObjectVersionTagging"]
        Resource = "${var.deployment_bucket_arn}/control/box-roles/*"
      },
    ]
  })
}
