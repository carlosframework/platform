# ---- managed fleets: the console's AWS authority (issue #457 phase 2b-1) ----
#
# Everything here exists only when managed_fleets_enabled is true, and only on
# the console host's existing role: no new role, instance profile, pass-role,
# security group, subnet or SSM path. The calls it covers are exactly the ones
# internal/awsmanaged makes:
#
#   compute.go     RunInstances (launch-time tags), DescribeInstances,
#                  DescribeImages, TerminateInstances, GetConsoleOutput
#                  (Latest=true is a parameter of the same action)
#   storage.go     CreateBucket with tags, then location, tags, versioning,
#                  encryption, public access block and lifecycle, each read
#                  and, on a proven bucket, written
#   credentials.go the fleet user's lifecycle under managed_fleet_user_path
#
# A fleet user is made under its own boundary (aws_iam_policy.
# managed_fleet_user_boundary, below), whose statements are its fleet-data
# policy (internal/awsmanaged/policy.go) on the one bucket named by the prefix
# and the user's own name (${aws:username}). So the boundary itself holds each
# user to its own bucket, whatever the user's inline policy says. It relies on
# fleetResourceNames (internal/awsmanaged/storage.go) naming the bucket that
# way. The boundary has its own name, <iam_name>-managed-fleet-boundary, so it
# cannot collide with a <iam_name>-store-boundary a root made outside this
# module.
#
# The rendered documents are pinned in internal/awsmanaged/testdata
# (managed-console-policy.json, managed-boundary-policy.json,
# managed-legacy-boundary-policy.json) by
# tests/managed_fleets/managed_fleets.tftest.hcl (run it with
# -test-directory=tests/managed_fleets; see group_refusal.tftest.hcl there),
# and their shape by TestManagedFleetRenderedPolicyIsolation and
# TestManagedFleetBoundaryOneBucket. None is a live IAM verdict.
#
# Read scope, stated plainly: host_buckets already allows ec2:DescribeInstances
# on "*" in every region for the infrastructure inventory. The region-bound
# Describe statement here does not narrow that; it adds DescribeImages and
# says which regions this grant is for.

locals {
  managed_account       = data.aws_caller_identity.current.account_id
  managed_regions       = sort(keys(var.managed_fleets_regions))
  managed_identity_tags = ["carlos:deployment", "carlos:fleet", "carlos:label", "carlos:operation"]
  managed_bucket_arn    = "arn:aws:s3:::${var.managed_fleet_bucket_prefix}*"
  managed_user_arn      = "arn:aws:iam::${local.managed_account}:user${var.managed_fleet_user_path}*"

  # The legacy switch has no default (variables.tf); null is refused with
  # managed fleets on, and reads as false everywhere else.
  managed_legacy_boundary = var.managed_fleets_legacy_boundary == true

  # Both boundary ARNs are built from names, never read from the resources,
  # so the grant's text and length are known at plan even on the apply that
  # creates the boundary.
  # Managed fleets are aws-partition only: this whole file writes arn:aws:,
  # and data.aws_partition exists only in group mode, which they refuse.
  managed_fleet_boundary_arn  = "arn:aws:iam::${local.managed_account}:policy/${var.iam_name}-managed-fleet-boundary"
  managed_legacy_boundary_arn = "arn:aws:iam::${local.managed_account}:policy/${var.iam_name}-store-boundary"
  # The boundaries a new or repaired fleet user may carry: the fleet user
  # boundary alone, or, while managed_fleets_legacy_boundary is true, the old
  # store boundary too, because EnsureUser makes and repairs every user with
  # the boundary the console is configured with (awsmanaged credentials.go).
  # Indexed, because a conditional cannot return a string on one side and a
  # list on the other; the string keeps the usual rendering byte for byte.
  managed_fleet_user_boundaries = [
    local.managed_fleet_boundary_arn,
    [local.managed_fleet_boundary_arn, local.managed_legacy_boundary_arn],
  ][local.managed_legacy_boundary ? 1 : 0]

  managed_subnet_arns = flatten([
    for r in local.managed_regions : [
      for s in sort(tolist(var.managed_fleets_regions[r].subnets)) : "arn:aws:ec2:${r}:${local.managed_account}:subnet/${s}"
    ]
  ])
  managed_group_arns = flatten([
    for r in local.managed_regions : [
      for g in sort(tolist(var.managed_fleets_regions[r].security_groups)) : "arn:aws:ec2:${r}:${local.managed_account}:security-group/${g}"
    ]
  ])
  managed_instance_arns = [for r in local.managed_regions : "arn:aws:ec2:${r}:${local.managed_account}:instance/*"]

  # Tags a launch must put on what it creates: the exact deployment, nonempty
  # fleet, label and operation, and no other key. RunInstances evaluates
  # these on the instance and volume it creates; the network interface is not
  # tagged, so they are never placed on it.
  managed_launch_tag_like = {
    "aws:RequestTag/carlos:fleet"     = "?*"
    "aws:RequestTag/carlos:label"     = "?*"
    "aws:RequestTag/carlos:operation" = "?*"
  }
  managed_launch_tag_keys = { "aws:TagKeys" = local.managed_identity_tags }

  managed_console_statements = concat(
    [
      {
        Sid       = "ReadManagedRegions"
        Effect    = "Allow"
        Action    = ["ec2:DescribeImages", "ec2:DescribeInstances"]
        Resource  = "*"
        Condition = { StringEquals = { "aws:RequestedRegion" = local.managed_regions } }
      },
      # Image ARNs carry no account: an approved public AMI is named as an
      # image in its region, never as an account-owned resource.
      {
        Sid      = "LaunchApprovedImages"
        Effect   = "Allow"
        Action   = ["ec2:RunInstances"]
        Resource = [for r in local.managed_regions : "arn:aws:ec2:${r}::image/${var.managed_fleets_regions[r].image}"]
      },
      {
        Sid      = "LaunchApprovedNetwork"
        Effect   = "Allow"
        Action   = ["ec2:RunInstances"]
        Resource = concat(local.managed_subnet_arns, local.managed_group_arns)
      },
      # The box's one network interface is created in an approved subnet; the
      # condition also keeps an existing interface elsewhere out of reach.
      {
        Sid       = "LaunchNetworkInterfaces"
        Effect    = "Allow"
        Action    = ["ec2:RunInstances"]
        Resource  = [for r in local.managed_regions : "arn:aws:ec2:${r}:${local.managed_account}:network-interface/*"]
        Condition = { ArnEquals = { "ec2:Subnet" = local.managed_subnet_arns } }
      },
      {
        Sid      = "LaunchTaggedVolumes"
        Effect   = "Allow"
        Action   = ["ec2:RunInstances"]
        Resource = [for r in local.managed_regions : "arn:aws:ec2:${r}:${local.managed_account}:volume/*"]
        Condition = {
          StringEquals                = { "aws:RequestTag/carlos:deployment" = var.managed_fleets_deployment }
          StringLike                  = local.managed_launch_tag_like
          "ForAllValues:StringEquals" = local.managed_launch_tag_keys
        }
      },
    ],
    # One instance statement per region, because instance types are approved
    # per region. Type, IMDSv2, hop limit and the absent instance profile are
    # instance keys, so they sit here and nowhere else.
    [for r in local.managed_regions : {
      Sid      = "LaunchInstances${join("", [for part in split("-", r) : title(part)])}"
      Effect   = "Allow"
      Action   = ["ec2:RunInstances"]
      Resource = ["arn:aws:ec2:${r}:${local.managed_account}:instance/*"]
      Condition = {
        StringEquals = {
          "aws:RequestTag/carlos:deployment" = var.managed_fleets_deployment
          "ec2:InstanceType"                 = sort(tolist(var.managed_fleets_regions[r].instance_types))
          "ec2:MetadataHttpTokens"           = "required"
        }
        NumericEquals               = { "ec2:MetadataHttpPutResponseHopLimit" = "1" }
        StringLike                  = local.managed_launch_tag_like
        "ForAllValues:StringEquals" = local.managed_launch_tag_keys
        Null                        = { "ec2:InstanceProfile" = "true" }
      }
    }],
    [
      # Tags only as part of RunInstances. No DeleteTags and no retagging of a
      # running box: its identity is fixed at launch. Which tags is not
      # repeated here: the same request's instance and volume statements
      # above already require exactly the four identity tags, and repeating
      # them costs inline policy space this role is short of.
      {
        Sid       = "TagAtLaunchOnly"
        Effect    = "Allow"
        Action    = ["ec2:CreateTags"]
        Resource  = flatten([for r in local.managed_regions : ["arn:aws:ec2:${r}:${local.managed_account}:instance/*", "arn:aws:ec2:${r}:${local.managed_account}:volume/*"]])
        Condition = { StringEquals = { "ec2:CreateAction" = "RunInstances" } }
      },
      # Only boxes carrying this deployment AND all four identity tags. A
      # region host (group.tf group_tags: deployment and region) lacks fleet,
      # label and operation, so this grant can neither stop it nor read it.
      {
        Sid      = "ManagedBoxesOnly"
        Effect   = "Allow"
        Action   = ["ec2:GetConsoleOutput", "ec2:TerminateInstances"]
        Resource = local.managed_instance_arns
        Condition = {
          StringEquals = { "aws:ResourceTag/carlos:deployment" = var.managed_fleets_deployment }
          Null         = { for k in local.managed_identity_tags : "aws:ResourceTag/${k}" => "false" }
        }
      },
      # Bucket creation and setup, prefix-scoped. s3:TagResource is what
      # CreateBucket's tags need; there is no PutBucketTagging. No bucket
      # policy, no DeleteBucket and no object access: the console provisions
      # fleet buckets and never reads fleet data.
      {
        Sid    = "FleetBuckets"
        Effect = "Allow"
        Action = [
          "s3:CreateBucket",
          "s3:TagResource",
          "s3:GetBucketLocation",
          "s3:GetBucketTagging",
          "s3:GetBucketVersioning",
          "s3:PutBucketVersioning",
          "s3:GetEncryptionConfiguration",
          "s3:PutEncryptionConfiguration",
          "s3:GetBucketPublicAccessBlock",
          "s3:PutBucketPublicAccessBlock",
          "s3:GetLifecycleConfiguration",
          "s3:PutLifecycleConfiguration",
        ]
        Resource = [local.managed_bucket_arn]
      },
      # The deployment's own buckets are never created, tagged or
      # reconfigured through this grant, whatever prefix is chosen (the
      # variable refuses an overlapping one too). Writes only: every Get here
      # is one the inventory and host_buckets rely on, and s3:DeleteObject
      # must never be denied on these buckets (lease release, main.tf
      # host_store).
      {
        Sid    = "NeverConfigureDeploymentBuckets"
        Effect = "Deny"
        Action = [
          "s3:CreateBucket",
          "s3:TagResource",
          "s3:PutBucketVersioning",
          "s3:PutEncryptionConfiguration",
          "s3:PutBucketPublicAccessBlock",
          "s3:PutLifecycleConfiguration",
        ]
        Resource = concat([var.deployment_bucket_arn, var.data_bucket_arn], var.sibling_staging_arns)
      },
      # The two calls that could mint a principal wider than this role, each
      # refused unless the user carries the fleet user boundary (or, during
      # the legacy transition, the old one). Same rule as host_store.
      {
        Sid       = "CreateBoundedFleetUsers"
        Effect    = "Allow"
        Action    = ["iam:CreateUser", "iam:PutUserPolicy"]
        Resource  = [local.managed_user_arn]
        Condition = { StringEquals = { "iam:PermissionsBoundary" = local.managed_fleet_user_boundaries } }
      },
      # The drift reads, the key lifecycle and DeleteUser (kept for the later
      # approved cleanup; no runtime caller in 2b-1), all on the fleet path.
      # Deliberately absent: DeleteUserPolicy (2d), AttachUserPolicy, group
      # changes, login profiles, and any boundary or policy-version edit.
      {
        Sid    = "ManageFleetUsers"
        Effect = "Allow"
        Action = [
          "iam:GetUser",
          "iam:GetUserPolicy",
          "iam:ListUserPolicies",
          "iam:ListAttachedUserPolicies",
          "iam:ListGroupsForUser",
          "iam:ListAccessKeys",
          "iam:CreateAccessKey",
          "iam:DeleteAccessKey",
          "iam:DeleteUser",
        ]
        Resource = [local.managed_user_arn]
      },
    ],
  )

  # The fleet statements: internal/awsmanaged's fleet-data policy with its one
  # bucket widened to the prefix, and nothing more. Only the legacy store
  # boundary (main.tf) carries them as they are: the names of fleet users made
  # under it do not give their buckets. The fleet user boundary carries
  # managed_user_boundary_statements, below.
  managed_data_prefixes  = ["instances/*", "moves/*", "move-snapshots/*"]
  managed_probe_prefix   = "_carlos/probes/*"
  managed_secrets_object = "system/fleet-secrets-key.json"
  managed_boundary_statements = [
    {
      Sid      = "FleetBucket"
      Effect   = "Allow"
      Action   = ["s3:GetBucketLocation", "s3:ListBucket"]
      Resource = [local.managed_bucket_arn]
    },
    {
      Sid       = "FleetVersions"
      Effect    = "Allow"
      Action    = ["s3:ListBucketVersions"]
      Resource  = [local.managed_bucket_arn]
      Condition = { StringLike = { "s3:prefix" = concat(local.managed_data_prefixes, [local.managed_probe_prefix, local.managed_secrets_object]) } }
    },
    {
      Sid    = "FleetData"
      Effect = "Allow"
      Action = [
        "s3:GetObject",
        "s3:PutObject",
        "s3:DeleteObject",
        "s3:GetObjectVersion",
        "s3:AbortMultipartUpload",
        "s3:ListMultipartUploadParts",
      ]
      Resource = [for p in local.managed_data_prefixes : "${local.managed_bucket_arn}/${p}"]
    },
    {
      Sid      = "FleetProbes"
      Effect   = "Allow"
      Action   = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]
      Resource = ["${local.managed_bucket_arn}/${local.managed_probe_prefix}"]
    },
    {
      Sid      = "FleetKeyRead"
      Effect   = "Allow"
      Action   = ["s3:GetObject"]
      Resource = ["${local.managed_bucket_arn}/${local.managed_secrets_object}"]
    },
    {
      Sid       = "FleetKeyCreate"
      Effect    = "Allow"
      Action    = ["s3:PutObject"]
      Resource  = ["${local.managed_bucket_arn}/${local.managed_secrets_object}"]
      Condition = { StringEquals = { "s3:if-none-match" = ["*"] } }
    },
  ]

  # A fleet user's own bucket. IAM fills in ${aws:username} on each request
  # with the name of the user that signed it.
  managed_user_bucket_arn = "arn:aws:s3:::${var.managed_fleet_bucket_prefix}$${aws:username}"

  # The fleet statements on that one bucket, made from the list above so there
  # is one list to maintain.
  managed_user_boundary_statements = jsondecode(replace(jsonencode(local.managed_boundary_statements), local.managed_bucket_arn, local.managed_user_bucket_arn))
}

# The ceiling every fleet user is made under (the console's
# CARLOS_MANAGED_FLEET_BOUNDARY, output managed_fleet_user_boundary_arn). It
# opens only the bucket named by the prefix and the user's name, so no inline
# policy, however wide, reaches another fleet's bucket.
#
# The description still says the inline policy does the narrowing. It stays
# because IAM cannot change a description in place: a new one would replace
# the policy every fleet user is bound to.
#
# A deployment whose fleet users were made under <iam_name>-store-boundary
# keeps that policy's fleet statements while managed_fleets_legacy_boundary
# is true (main.tf). Those users are named managed-fleet-<24 hex>, which does
# not name their bucket, so changing their boundary to this one cuts them off.
# They are removed, not moved (variables.tf, managed_fleets_legacy_boundary).
resource "aws_iam_policy" "managed_fleet_user_boundary" {
  count       = var.managed_fleets_enabled ? 1 : 0
  name        = "${var.iam_name}-managed-fleet-boundary"
  description = "Permissions ceiling for CARLOS managed fleet users. Intersected with each user's inline policy, which narrows it to that user's one fleet bucket."
  policy = jsonencode({
    Version   = "2012-10-17"
    Statement = local.managed_user_boundary_statements
  })
}

locals {
  managed_console_policy = jsonencode({
    Version   = "2012-10-17"
    Statement = local.managed_console_statements
  })
  # Every inline policy this module puts on the role, the fleet grant's inline
  # copy apart. IAM caps their total at 10,240 characters without whitespace
  # (jsonencode writes none), and the console host already carries most of
  # them. A new inline policy on this role belongs here; customer-managed
  # policies do not count toward the total.
  host_inline_policies_other = concat(
    [aws_iam_role_policy.host_buckets.policy, aws_iam_role_policy.host_metrics.policy, aws_iam_role_policy.host_terminations.policy],
    aws_iam_role_policy.host_route53[*].policy, aws_iam_role_policy.host_ingress_drain[*].policy,
    aws_iam_role_policy.host_steering[*].policy, aws_iam_role_policy.host_costexplorer[*].policy,
    aws_iam_role_policy.host_ssm_parameter_scope[*].policy,
    aws_iam_role_policy.host_release_key_deny[*].policy, aws_iam_role_policy.host_store[*].policy,
    aws_iam_role_policy.host_console_mail[*].policy, aws_iam_role_policy.host_store_scan[*].policy,
    aws_iam_role_policy.alert_publish[*].policy, aws_iam_role_policy.group[*].policy,
  )
  # All of them, the inline fleet copy included while it exists.
  host_inline_policies = concat(local.host_inline_policies_other, aws_iam_role_policy.host_managed_fleets[*].policy)
}

# The console grant is a customer-managed policy attached to the role, so it
# stays outside the role's inline total; it grows with each managed region.
#
# Moving it must not leave a live role without the grant, so the move takes
# two applies. While managed_fleets_inline_retired is false the module keeps
# the old inline copy and attaches the managed one beside it, so the first
# apply only adds. Setting it true removes the inline copy. The inline total
# counts that copy while it exists.
#
# A grant too long for a managed policy (more regions than about two) works as
# it did before this change while the input is false: inline copy only, no
# managed copy. It is refused only once the inline copy would be retired.
locals {
  managed_fleets_policy_fits = length(local.managed_console_policy) <= 6144
  host_managed_fleets_copy   = var.managed_fleets_enabled && (local.managed_fleets_policy_fits || var.managed_fleets_inline_retired)
}

resource "aws_iam_policy" "host_managed_fleets" {
  count  = local.host_managed_fleets_copy ? 1 : 0
  name   = "${var.iam_name}-managed-fleets"
  policy = local.managed_console_policy
  lifecycle {
    # Fail the plan, not the middle of an apply. The grant names no
    # resource attribute (its boundary ARNs are built from names), so its
    # length, and this resource's count, are known at plan.
    # The only check on this resource, so a test can pin a refusal to it.
    precondition {
      condition     = local.managed_fleets_policy_fits
      error_message = "The managed fleet grant has too many regions for a customer-managed policy (6,144 characters), so its inline copy cannot be retired yet. Set managed_fleets_inline_retired back to false, or name fewer managed fleet regions, subnets or security groups."
    }
  }
}

resource "aws_iam_role_policy_attachment" "host_managed_fleets" {
  count      = local.host_managed_fleets_copy ? 1 : 0
  role       = aws_iam_role.host.name
  policy_arn = aws_iam_policy.host_managed_fleets[0].arn
  lifecycle {
    # Once the inline copy is retired the total is checked here; before
    # that, on the inline copy. Only this module's inline policies: a root
    # that puts its own inline policy on this role must check the role's
    # total itself.
    precondition {
      condition     = !var.managed_fleets_inline_retired || sum([for p in local.host_inline_policies : length(p)]) <= 10240
      error_message = "This host role's inline policies exceed IAM's 10,240-character total. Turn off a grant this host does not need."
    }
  }
}

# The inline copy, kept until managed_fleets_inline_retired. Temporary: it
# and the variable go once every root has retired it.
resource "aws_iam_role_policy" "host_managed_fleets" {
  count  = var.managed_fleets_enabled && !var.managed_fleets_inline_retired ? 1 : 0
  name   = "${var.iam_name}-managed-fleets"
  role   = aws_iam_role.host.id
  policy = local.managed_console_policy
  lifecycle {
    # The check this grant carried before it moved: fail the plan, not the
    # middle of an apply. It counts its own text and every other inline
    # policy, the same total as local.host_inline_policies.
    precondition {
      condition     = sum(concat([length(local.managed_console_policy)], [for p in local.host_inline_policies_other : length(p)])) <= 10240
      error_message = "With the managed fleet grant this host role's inline policies exceed IAM's 10,240-character total. Name fewer managed fleet regions, subnets or security groups, turn off a grant this host does not need, or retire the inline copy (managed_fleets_inline_retired)."
    }
  }
}
