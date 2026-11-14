# The box-local mailer's IAM user (platform mail submission design §5,
# decision 2; plan Task 8). One user per region, carlos-mailer-<region>,
# under its own path /carlos-mailer/, outside the console's /carlos-mail/,
# so no console sweep or reap can reach it.
#
# There is NO aws_iam_access_key here, and there must never be one: a key
# in tofu state is a key in a place uid carlos's operators' tooling reads.
# The operator creates the key with the AWS CLI and arms each box by hand
# (docs/mailer-runbook.md). The host role gains nothing from this file.
#
# The console believes SES event tags only from a caller named
# carlos-mailer-* (internal/mailwire IsMailerCaller). SES reports a user or
# a role by its bare name, whatever its path, so no other user or role in
# this account may take that prefix: the runbook's name rule.

locals {
  mailer_enabled = var.mailer != null
}

resource "aws_iam_user" "mailer" {
  count = local.mailer_enabled ? 1 : 0
  name  = "carlos-mailer-${data.aws_region.current.region}"
  path  = "/carlos-mailer/"
  tags = {
    "carlos:role" = "mailer"
  }
  lifecycle {
    precondition {
      condition     = var.mailer.ses_account_id == data.aws_caller_identity.current.account_id
      error_message = "mailer.ses_account_id must be the account this module runs in: the mailer's user lives in the SES account, where the console's caller check expects it."
    }
  }
}

resource "aws_iam_user_policy" "mailer" {
  count = local.mailer_enabled ? 1 : 0
  name  = "carlos-mailer"
  user  = aws_iam_user.mailer[0].name
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = concat([
      {
        # §9.0: SES v2 SendEmail with raw content is authorized as
        # ses:SendRawEmail, and needs nothing else. No From condition (gap
        # G5): identities are created per account at runtime, so no static
        # list exists; the mailer's From check is the gate, and this bounds
        # the account, the region and the resource types. A ses:TenantName
        # StringLike carlos-* condition is added only once the tenant
        # association backfill (spec §9 item 3) has landed, because before
        # it an untenanted send would be refused.
        #
        # The tenant resource (review P2-1): the mailer passes TenantName for
        # a sender with a TenantARN, and the console's own send policy grants
        # its tenant because SES checks it on a tenant-attributed send. AWS's
        # service reference lists only identity and configuration-set for
        # SendRawEmail, and §9.0 never sent with TenantName, so the runbook
        # tests one such send through this policy before the first
        # switch-on. It grants nothing beyond SendRawEmail.
        Sid    = "MailerSendRaw"
        Effect = "Allow"
        Action = ["ses:SendRawEmail"]
        Resource = [
          "arn:aws:ses:${var.mailer.ses_region}:${var.mailer.ses_account_id}:identity/*",
          "arn:aws:ses:${var.mailer.ses_region}:${var.mailer.ses_account_id}:configuration-set/carlos-*",
          "arn:aws:ses:${var.mailer.ses_region}:${var.mailer.ses_account_id}:tenant/carlos-*/*",
        ]
      },
      {
        # The three record classes the mailer reads, by key. No
        # s3:ListBucket (plan round 1 P2-4): a missing object answers 403
        # AccessDenied, which the mailer reads as absent, and absent always
        # refuses. No write of any kind. IAM's `*` also matches `/` (as
        # main.tf's analytics prune notes), so these patterns reach any key
        # with those segments at any depth below apps/ or accounts/; every
        # key there is a CARLOS record the mailer may read, and it refuses a
        # record body that disagrees with its key.
        Sid    = "MailerReadRecords"
        Effect = "Allow"
        Action = ["s3:GetObject"]
        Resource = [
          "${var.deployment_bucket_arn}/apps/*/*/email/senders/*",
          "${var.deployment_bucket_arn}/apps/*/*/instances/*",
          "${var.deployment_bucket_arn}/accounts/*/email/domains/*",
        ]
      },
      ], [for key in compact([var.mailer.deployment_bucket_kms_key_arn]) : {
        # Only for an SSE-KMS deployment bucket: decrypt through S3 in the
        # bucket's region, nothing else.
        Sid       = "MailerDecryptRecords"
        Effect    = "Allow"
        Action    = ["kms:Decrypt"]
        Resource  = [key]
        Condition = { StringEquals = { "kms:ViaService" = "s3.${var.mailer.deployment_bucket_region}.amazonaws.com" } }
    }])
  })
}

# Group boxes read host.env from the region's parameters
# (/carlos/<deployment>/<region>/, `carlos system host-env write --group`).
# The mailer's two AWS regions are set there, so a box its group launched
# has them before the operator arms its key. A fixed box gets them from its
# operator-written host.env (runbook).
resource "aws_ssm_parameter" "group_mail_region" {
  count = local.group_enabled && local.mailer_enabled ? 1 : 0
  name  = "${local.group_ssm_path}/CARLOS_MAIL_REGION"
  type  = "String"
  value = var.mailer.ses_region
  tags  = local.group_tags
}

resource "aws_ssm_parameter" "group_deployment_region" {
  count = local.group_enabled && local.mailer_enabled ? 1 : 0
  name  = "${local.group_ssm_path}/CARLOS_DEPLOYMENT_REGION"
  type  = "String"
  value = var.mailer.deployment_bucket_region
  tags  = local.group_tags
}
