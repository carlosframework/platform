# deployment-buckets: the durable heart of a CARLOS deployment — the
# deployment bucket (apps, releases, channels, instance records, host
# config; routing metadata only, nothing customer-shaped) paired with one
# regional data bucket (parked databases, WAL streams, leases, blobs —
# the residency promise). Boxes are disposable; these buckets are not,
# hence prevent_destroy, versioning, SSE, and a full public-access block
# on both.

# The deployment bucket: apps, releases, channels, instance records, host
# config. Routing metadata only — nothing customer-shaped rests here.
resource "aws_s3_bucket" "deployment" {
  bucket = var.deployment_bucket_name
  lifecycle { prevent_destroy = true }
}

# The regional data bucket: parked databases, WAL streams, leases, blobs.
# This bucket is the residency promise.
resource "aws_s3_bucket" "data" {
  bucket = var.data_bucket_name
  lifecycle { prevent_destroy = true }
}

resource "aws_s3_bucket_versioning" "deployment" {
  bucket = aws_s3_bucket.deployment.id
  versioning_configuration { status = "Enabled" }
}

# GeoIP databases (platform geoip spec 2026-10-06 §15 step 0, D1): a deleted
# or superseded blob under control/geoip/ must not live on as a noncurrent
# version, because MaxMind's GeoLite EULA requires destroying superseded
# editions. Forwarded db reads (db region forward spec §5.7, J4): every
# object under db-reads/ expires. Media conversion results (video conversion
# spec §11 A8): every object under media-results/ expires. The inference
# replica (inference spec §5.1): noncurrent versions under inference/
# expire; its current objects never do. Each rule is
# scoped to its own prefix; nothing else in this bucket expires. This is the
# bucket's only lifecycle configuration: S3 replaces the whole configuration
# on every write, so a rule for this bucket joins this resource and never
# gets one of its own.
resource "aws_s3_bucket_lifecycle_configuration" "deployment" {
  bucket = aws_s3_bucket.deployment.id

  rule {
    id     = "geoip-noncurrent"
    status = "Enabled"
    filter {
      prefix = "control/geoip/"
    }
    noncurrent_version_expiration {
      noncurrent_days = 1
    }
    abort_incomplete_multipart_upload {
      days_after_initiation = 1
    }
  }

  # Forwarded db reads (db region forward spec §5.7, J4): every object under
  # db-reads/ (requests, queue entries, picked markers, sealed chunks,
  # results, cancels) expires a day after it is written, each noncurrent
  # version a day after it becomes noncurrent, and expired delete markers
  # go. The protocol deletes nothing, so these rules are its only deletion;
  # a read's ciphertext lives until they act, typically two to four days.
  rule {
    id     = "db-reads-expire"
    status = "Enabled"
    filter {
      prefix = "db-reads/"
    }
    expiration {
      days = 1
    }
    noncurrent_version_expiration {
      noncurrent_days = 1
    }
    abort_incomplete_multipart_upload {
      days_after_initiation = 1
    }
  }

  # S3 refuses an expired-object-delete-marker expiration beside days in one
  # rule, so the markers have a rule of their own.
  rule {
    id     = "db-reads-delete-markers"
    status = "Enabled"
    filter {
      prefix = "db-reads/"
    }
    expiration {
      expired_object_delete_marker = true
    }
  }

  # Media conversion results (video conversion spec §5.4, §11 A8): the
  # console reads media-results/<execution>.json once, within its job's
  # grant and ECS's record retention, and its cleanup deletes every version
  # of it. These rules are the backstop for anything cleanup missed: a
  # result written for an execution whose row was never cleaned, or one a
  # cleanup failed to reach. Each object expires a day after it is written,
  # each noncurrent version a day after it becomes noncurrent, and expired
  # delete markers go. On for every deployment: nothing but the media
  # engine writes under this prefix, so where media is off the rules match
  # nothing, and a switch would only be a way to run media without them.
  rule {
    id     = "media-results-expire"
    status = "Enabled"
    filter {
      prefix = "media-results/"
    }
    expiration {
      days = 1
    }
    noncurrent_version_expiration {
      noncurrent_days = 1
    }
    abort_incomplete_multipart_upload {
      days_after_initiation = 1
    }
  }

  rule {
    id     = "media-results-delete-markers"
    status = "Enabled"
    filter {
      prefix = "media-results/"
    }
    expiration {
      expired_object_delete_marker = true
    }
  }

  # The inference gateway's litestream replica (inference spec §5.1, plan 3
  # Task 8): litestream rewrites and compacts its files under inference/
  # constantly, so in this versioned bucket every replaced file would live
  # on as a noncurrent version forever, as the data buckets' did (#336). A
  # noncurrent version expires 7 days after it is replaced, the data
  # buckets' restore window; abandoned multipart uploads and expired delete
  # markers go too. Current objects never expire: they are the replica.
  rule {
    id     = "inference-replica-noncurrent"
    status = "Enabled"
    filter {
      prefix = "inference/"
    }
    noncurrent_version_expiration {
      noncurrent_days = 7
    }
    abort_incomplete_multipart_upload {
      days_after_initiation = 7
    }
  }

  rule {
    id     = "inference-replica-delete-markers"
    status = "Enabled"
    filter {
      prefix = "inference/"
    }
    expiration {
      expired_object_delete_marker = true
    }
  }

  depends_on = [aws_s3_bucket_versioning.deployment]
}

resource "aws_s3_bucket_versioning" "data" {
  bucket = aws_s3_bucket.data.id
  versioning_configuration { status = "Enabled" }
}

# Old versions in the data bucket expire (platform #336). The bucket is
# versioned and litestream rewrites and compacts its files constantly, so
# without this every replaced or deleted object lived on as a noncurrent
# version forever: on 2026-10-24 one flagship data bucket held 14.5 GB of
# current objects and was billed for 1,657 GB. A noncurrent version expires
# data_noncurrent_days after it is replaced (7 by default, the restore
# window, and at most), delete markers with nothing behind them go, and
# abandoned multipart uploads go after 7 days.
#
# Daily plain copies (plain-backup spec 2026-12-12 §4.7): a current object
# under plain/r7/ expires 7 days after it is written, and is a noncurrent
# version like any other from then. These two rules are what deletes a copy,
# and nothing else can (PlainCopiesAreNeverDeleted below): a bucket policy
# does not bind lifecycle. No other current object in this bucket expires.
# The rule has no switch, because taking it away would keep the copies
# already there for good.
resource "aws_s3_bucket_lifecycle_configuration" "data" {
  bucket = aws_s3_bucket.data.id

  rule {
    id     = "expire-noncurrent"
    status = "Enabled"
    filter {}
    noncurrent_version_expiration {
      noncurrent_days = var.data_noncurrent_days
    }
    expiration {
      expired_object_delete_marker = true
    }
    abort_incomplete_multipart_upload {
      days_after_initiation = 7
    }
  }

  rule {
    id     = "expire-plain-r7"
    status = "Enabled"
    filter {
      prefix = "plain/r7/"
    }
    expiration {
      days = 7
    }
  }

  depends_on = [aws_s3_bucket_versioning.data]
}

resource "aws_s3_bucket_public_access_block" "deployment" {
  bucket                  = aws_s3_bucket.deployment.id
  block_public_acls       = true
  ignore_public_acls      = true
  block_public_policy     = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_public_access_block" "data" {
  bucket                  = aws_s3_bucket.data.id
  block_public_acls       = true
  ignore_public_acls      = true
  block_public_policy     = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_server_side_encryption_configuration" "deployment" {
  bucket = aws_s3_bucket.deployment.id
  rule {
    apply_server_side_encryption_by_default { sse_algorithm = "AES256" }
  }
}

resource "aws_s3_bucket_server_side_encryption_configuration" "data" {
  bucket = aws_s3_bucket.data.id
  rule {
    apply_server_side_encryption_by_default { sse_algorithm = "AES256" }
  }
}

# --- Box evidence (region HA spec 1 §5.1, §5.9, §6) ------------------------
# control/boxes/<ref>.json is a box's AWS-signed identity, the evidence its
# enrollment reads. control/box-volumes/, control/box-enrollment/ and
# control/box-fences/ are the volume records, membership confirmations
# and termination fence records regional workers write. Every one is
# written once and never changed or deleted. Storage enforces that, so no
# bug or stolen box credential can rewrite the evidence behind a decision.
# (control/boxes/*.bind.json is no longer written: enrollment replaced the
# operator bind. Its statement stays harmless until operator_role_arns is
# retired with it.)
#
# EVERY statement here names one of these prefixes and nothing wider. A
# broad Deny on this bucket has broken lease releases before.

locals {
  box_evidence_prefixes = ["control/boxes", "control/box-volumes", "control/box-enrollment", "control/box-fences"]
  seeds_floor_writers   = concat(var.operator_role_arns, var.seeds_floor_writer_role_arns)
}

resource "aws_s3_bucket_policy" "deployment_box_records" {
  bucket     = aws_s3_bucket.deployment.id
  depends_on = [aws_s3_bucket_public_access_block.deployment]
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        # Evidence may be created, never replaced. The qualifier leaves
        # multipart preparation alone and still covers its completion.
        Sid       = "BoxRecordsAreCreateOnly"
        Effect    = "Deny"
        Principal = "*"
        Action    = "s3:PutObject"
        Resource  = [for p in local.box_evidence_prefixes : "${aws_s3_bucket.deployment.arn}/${p}/*"]
        Condition = {
          Null = { "s3:if-none-match" = "true" }
          Bool = { "s3:ObjectCreationOperation" = "true" }
        }
      },
      {
        Sid       = "BoxRecordsAreNeverDeleted"
        Effect    = "Deny"
        Principal = "*"
        Action    = ["s3:DeleteObject", "s3:DeleteObjectVersion"]
        Resource  = [for p in local.box_evidence_prefixes : "${aws_s3_bucket.deployment.arn}/${p}/*"]
      },
      # The console floor for store write credentials (store write
      # credential spec, 2026-11-25, §10): written once, create-only, by a
      # console's first write-credential mint, and never deleted. An
      # adopting box refuses a console build from before writers while it
      # exists, so deleting it would reopen a rollback that leaves writers
      # behind. Like the box evidence, storage enforces it, against every
      # principal, so no box credential can remove or replace it.
      {
        Sid       = "ConsoleFloorsAreCreateOnly"
        Effect    = "Deny"
        Principal = "*"
        Action    = "s3:PutObject"
        Resource  = "${aws_s3_bucket.deployment.arn}/control/console-floors/*"
        Condition = {
          Null = { "s3:if-none-match" = "true" }
          Bool = { "s3:ObjectCreationOperation" = "true" }
        }
      },
      {
        Sid       = "ConsoleFloorsAreNeverDeleted"
        Effect    = "Deny"
        Principal = "*"
        Action    = ["s3:DeleteObject", "s3:DeleteObjectVersion"]
        Resource  = "${aws_s3_bucket.deployment.arn}/control/console-floors/*"
      },
      {
        Sid       = "OnlyBoxRolesWriteTerminationFences"
        Effect    = "Deny"
        Principal = "*"
        Action    = "s3:PutObject"
        Resource  = "${aws_s3_bucket.deployment.arn}/control/box-fences/*"
        Condition = {
          ArnNotEquals = {
            "aws:PrincipalArn" = length(var.box_fence_writer_role_arns) > 0 ? var.box_fence_writer_role_arns : ["arn:aws:iam::000000000000:role/nobody"]
          }
        }
      },
      {
        # With no operators named, the list is one ARN nobody has, so the
        # Deny covers everyone.
        Sid       = "OnlyOperatorsWriteBinds"
        Effect    = "Deny"
        Principal = "*"
        Action    = "s3:PutObject"
        Resource  = "${aws_s3_bucket.deployment.arn}/control/boxes/*.bind.json"
        Condition = {
          ArnNotLike = {
            "aws:PrincipalArn" = length(var.operator_role_arns) > 0 ? var.operator_role_arns : ["arn:aws:iam::000000000000:role/nobody"]
          }
        }
      },
      # The published floors. Every box role may write this whole bucket,
      # so tenant code that reaches one could publish a forged high floor
      # or delete a real one. The moves floor and its root-signed
      # authorization are an operator action (an operator shell, or
      # hostfloor.Publish on a trusted host); nothing on a box and no
      # console writes either. A deleted authorization tears the pair and
      # the console refuses platform updates, so it is covered too. The
      # seeds floor is published by a console (`carlos system seeds-floor
      # publish`), so the consoles named in seeds_floor_writer_role_arns
      # may write it as well. Exactly these three keys; with nobody named,
      # the Deny covers everyone.
      {
        Sid       = "OnlyOperatorsWriteMovesFloor"
        Effect    = "Deny"
        Principal = "*"
        Action    = ["s3:PutObject", "s3:DeleteObject", "s3:DeleteObjectVersion"]
        Resource = [
          "${aws_s3_bucket.deployment.arn}/control/moves-protocol.json",
          "${aws_s3_bucket.deployment.arn}/control/moves-protocol-auth.json",
        ]
        Condition = {
          ArnNotLike = {
            "aws:PrincipalArn" = length(var.operator_role_arns) > 0 ? var.operator_role_arns : ["arn:aws:iam::000000000000:role/nobody"]
          }
        }
      },
      {
        Sid       = "OnlyPublishersWriteSeedsFloor"
        Effect    = "Deny"
        Principal = "*"
        Action    = ["s3:PutObject", "s3:DeleteObject", "s3:DeleteObjectVersion"]
        Resource  = "${aws_s3_bucket.deployment.arn}/control/seeds-protocol.json"
        Condition = {
          ArnNotLike = {
            "aws:PrincipalArn" = length(local.seeds_floor_writers) > 0 ? local.seeds_floor_writers : ["arn:aws:iam::000000000000:role/nobody"]
          }
        }
      },
      # The verdict that a data bucket is fit for daily plain copies
      # (plain-backup spec 2026-12-12 §4.4): boxes upload to a bucket only
      # while its verdict says so, and every box role may write this whole
      # bucket, so a box that could write one could pass its own bucket.
      # Only an operator, running `carlos ops plain-verify`, writes or
      # deletes them. With nobody named, the Deny covers everyone and no
      # box uploads.
      {
        Sid       = "OnlyOperatorsWritePlainVerdicts"
        Effect    = "Deny"
        Principal = "*"
        Action    = ["s3:PutObject", "s3:DeleteObject", "s3:DeleteObjectVersion"]
        Resource  = "${aws_s3_bucket.deployment.arn}/control/plain-verdicts/*"
        Condition = {
          ArnNotLike = {
            "aws:PrincipalArn" = length(var.operator_role_arns) > 0 ? var.operator_role_arns : ["arn:aws:iam::000000000000:role/nobody"]
          }
        }
      },
    ]
  })
}

# --- Daily plain copies (plain-backup spec 2026-12-12 §4.7) -----------------
# The restore drill uploads a plain SQLite copy of each instance it passes
# under plain/ in the data bucket. Every box role may write and delete this
# whole bucket, so without these a bug or a stolen box credential could
# replace or remove the copies kept for exactly that day. A copy is created
# once and then only the lifecycle rules above remove it.
#
# This is the data bucket's whole policy. A bucket holds one, and this
# resource replaces it: a statement for this bucket joins this list and
# never gets a resource of its own, here or in the root that calls this
# module. Every statement names plain/ and nothing wider: leases, replicas
# and moves live in this bucket and are rewritten and deleted constantly.
resource "aws_s3_bucket_policy" "data_plain" {
  bucket     = aws_s3_bucket.data.id
  depends_on = [aws_s3_bucket_public_access_block.data]
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        # The qualifier leaves multipart preparation alone and still covers
        # its completion, as on the box evidence above.
        Sid       = "PlainCopiesAreCreateOnly"
        Effect    = "Deny"
        Principal = "*"
        Action    = "s3:PutObject"
        Resource  = "${aws_s3_bucket.data.arn}/plain/*"
        Condition = {
          Null = { "s3:if-none-match" = "true" }
          Bool = { "s3:ObjectCreationOperation" = "true" }
        }
      },
      {
        Sid       = "PlainCopiesAreNeverDeleted"
        Effect    = "Deny"
        Principal = "*"
        Action    = ["s3:DeleteObject", "s3:DeleteObjectVersion"]
        Resource  = "${aws_s3_bucket.data.arn}/plain/*"
      },
    ]
  })
}
