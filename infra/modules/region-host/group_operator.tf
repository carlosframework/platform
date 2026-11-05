variable "group_operator_session_document_arn" {
  description = "Session document approved for attended group maintenance. Null selects the regional AWS-StartNonInteractiveCommand document."
  type        = string
  default     = null
  validation {
    condition = var.group_operator_session_document_arn == null ? true : can(regex(
      "^arn:aws(-[a-z]+)*:ssm:[a-z]{2}(-[a-z]+)+-[0-9]:([0-9]{12})?:document/[a-zA-Z0-9_.-]{3,128}$",
      var.group_operator_session_document_arn
    ))
    error_message = "group_operator_session_document_arn must name one SSM document ARN without wildcards, or be null for the AWS default."
  }
}

locals {
  group_operator_ssm_arn = local.group_enabled ? "arn:${data.aws_partition.current[0].partition}:ssm:${data.aws_region.current.region}:" : ""
  group_operator_document = local.group_enabled ? coalesce(
    var.group_operator_session_document_arn,
    "${local.group_operator_ssm_arn}:document/AWS-StartNonInteractiveCommand"
  ) : ""
}

# Attach this output to the attended operator identity, never the instance role.
# The tool never completes lifecycle actions. A return hook blocks further
# rolls; AWS's default result applies. The instance role's initial boot hook
# permission is separate from this operator policy.
output "group_operator_policy_json" {
  description = "IAM policy for the attended group roll operator. Empty in fixed mode. Creates no IAM resource."
  value = !local.group_enabled ? "" : jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid      = "GroupMaintenance"
        Effect   = "Allow"
        Action   = ["autoscaling:UpdateAutoScalingGroup", "autoscaling:EnterStandby", "autoscaling:ExitStandby"]
        Resource = aws_autoscaling_group.group[0].arn
        Condition = { StringEquals = {
          "aws:ResourceTag/carlos:deployment" = var.group_config.deployment
          "aws:ResourceTag/carlos:region"     = var.group_config.region
        } }
      },
      {
        Sid    = "ObserveMaintenance"
        Effect = "Allow"
        Action = ["autoscaling:DescribeAutoScalingGroups", "autoscaling:DescribeAutoScalingInstances", "autoscaling:DescribeLifecycleHooks", "autoscaling:DescribeScalingActivities", "elasticloadbalancing:DescribeTargetHealth", "ec2:DescribeInstances", "ssm:DescribeInstanceInformation"]
        # These describe actions do not support resource scoping. Only they
        # receive Resource "*"; requests still stay in the group's AWS region.
        Resource  = "*"
        Condition = { StringEquals = { "aws:RequestedRegion" = data.aws_region.current.region } }
      },
      {
        Sid      = "GroupSession"
        Effect   = "Allow"
        Action   = ["ssm:StartSession"]
        Resource = "arn:${data.aws_partition.current[0].partition}:ec2:${data.aws_region.current.region}:${data.aws_caller_identity.current.account_id}:instance/*"
        Condition = {
          StringEquals = { "aws:ResourceTag/aws:autoscaling:groupName" = var.name }
          # Use AWS's documented BoolIfExists form for document access checks.
          # https://aws.amazon.com/blogs/security/how-to-enable-secure-seamless-single-sign-on-to-amazon-ec2-windows-instances-with-aws-sso/
          BoolIfExists = { "ssm:SessionDocumentAccessCheck" = "true" }
        }
      },
      {
        # Document authorization is separate: AWS-owned documents do not carry
        # the instance's group tag. Both resources must authorize StartSession.
        # An omitted name selects SSM-SessionManagerRunShell. That document has
        # no Allow here, and the precondition refuses it as an approved document.
        Sid      = "ApprovedSessionDocument"
        Effect   = "Allow"
        Action   = ["ssm:StartSession"]
        Resource = local.group_operator_document
      },
      {
        Sid      = "OwnSessions"
        Effect   = "Allow"
        Action   = ["ssm:TerminateSession", "ssm:ResumeSession"]
        Resource = "${local.group_operator_ssm_arn}${data.aws_caller_identity.current.account_id}:session/*"
        # AWS's session tag contains the caller's user ID, including the role
        # session name for federation. Exact equality avoids prefix collisions.
        # https://aws.amazon.com/blogs/mt/configuring-aws-systems-manager-session-manager-support-federated-users-using-session-tags/
        Condition = { StringEquals = { "ssm:resourceTag/aws:ssmmessages:session-id" = "$${aws:userid}" } }
      },
      {
        Sid      = "ReadMemberEdges"
        Effect   = "Allow"
        Action   = ["s3:GetObject"]
        Resource = "${var.deployment_bucket_arn}/control/edges/*"
      },
      {
        # StartSession, gated by the group tag and approved document, creates
        # sessions. Opening a data channel requires the session token AWS
        # returns only to the session's starter. The userid-prefixed form in
        # AWS's quickstart never matches roles or SSO users: aws:userid is
        # AROA...:session-name. The witness runbook must confirm the channel
        # from the real operator identity.
        Sid      = "OwnSessionDataChannel"
        Effect   = "Allow"
        Action   = ["ssmmessages:OpenDataChannel"]
        Resource = "${local.group_operator_ssm_arn}${data.aws_caller_identity.current.account_id}:session/*"
      },
    ]
  })
  precondition {
    condition = !local.group_enabled ? true : (
      !endswith(local.group_operator_document, ":document/SSM-SessionManagerRunShell") && (
        local.group_operator_document == "${local.group_operator_ssm_arn}:document/AWS-StartNonInteractiveCommand" ||
        startswith(local.group_operator_document, "${local.group_operator_ssm_arn}${data.aws_caller_identity.current.account_id}:document/")
      )
    )
    error_message = "The operator session document must be AWS-StartNonInteractiveCommand in this region, or a document owned by this account in this region and partition."
  }
}
