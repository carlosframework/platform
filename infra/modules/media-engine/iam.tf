# The execution role is the Fargate agent's: it pulls the image and writes
# logs. No container is offered its credentials, because no task has a role.
resource "aws_iam_role" "execution" {
  name = "${var.name}-execution"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ecs-tasks.amazonaws.com" }
      Action    = "sts:AssumeRole"
      Condition = { StringEquals = { "aws:SourceAccount" = local.account_id } }
    }]
  })
}

resource "aws_iam_role_policy" "execution" {
  name = "${var.name}-execution"
  role = aws_iam_role.execution.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect   = "Allow"
        Action   = "ecr:GetAuthorizationToken"
        Resource = "*"
      },
      {
        Effect   = "Allow"
        Action   = ["ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer", "ecr:BatchCheckLayerAvailability"]
        Resource = aws_ecr_repository.engine.arn
      },
      {
        Effect   = "Allow"
        Action   = ["logs:CreateLogStream", "logs:PutLogEvents"]
        Resource = "${aws_cloudwatch_log_group.engine.arn}:*"
      },
    ]
  })
}

# The console assumes the conversion role, narrowed by a session policy to one
# execution, and signs that execution's transfers with the session. Tasks never
# hold these credentials: only the presigned requests reach them.
resource "aws_iam_role" "conversion" {
  name                 = "${var.name}-conversion"
  max_session_duration = 3600
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { AWS = var.console_role_arn }
      Action    = "sts:AssumeRole"
    }]
  })
}

resource "aws_iam_role_policy" "conversion" {
  name = "${var.name}-conversion"
  role = aws_iam_role.conversion.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid      = "ReadSources"
        Effect   = "Allow"
        Action   = "s3:GetObject"
        Resource = local.store_objects
      },
      {
        Sid      = "WriteOutputs"
        Effect   = "Allow"
        Action   = "s3:PutObject"
        Resource = local.store_derived
      },
      {
        Sid      = "WriteResults"
        Effect   = "Allow"
        Action   = "s3:PutObject"
        Resource = local.results_objects
      },
      {
        Sid       = "NeverReadInfected"
        Effect    = "Deny"
        Action    = "s3:GetObject"
        Resource  = local.store_objects
        Condition = { StringEquals = { "s3:ExistingObjectTag/carlos-scan" = "infected" } }
      },
      {
        Sid      = "NeverWriteScanTags"
        Effect   = "Deny"
        Action   = "s3:PutObject"
        Resource = "*"
        Condition = {
          "ForAnyValue:StringEquals" = {
            "s3:RequestObjectTagKeys" = ["carlos-scan", "carlos-scan-version", "carlos-scan-at", "carlos-scan-sig"]
          }
        }
      },
    ]
  })
}

# A customer-managed policy, because the console role's inline policies are
# close to IAM's 10,240-character total.
resource "aws_iam_policy" "console" {
  name = "${var.name}-console"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid      = "AssumeConversion"
        Effect   = "Allow"
        Action   = "sts:AssumeRole"
        Resource = aws_iam_role.conversion.arn
      },
      {
        Sid       = "RunTasks"
        Effect    = "Allow"
        Action    = "ecs:RunTask"
        Resource  = "arn:aws:ecs:${var.region}:${local.account_id}:task-definition/${var.name}-*:*"
        Condition = { ArnEquals = { "ecs:cluster" = aws_ecs_cluster.engine.arn } }
      },
      {
        Sid      = "WatchTasks"
        Effect   = "Allow"
        Action   = ["ecs:DescribeTasks", "ecs:StopTask"]
        Resource = local.cluster_tasks
      },
      {
        Sid       = "ListTasks"
        Effect    = "Allow"
        Action    = "ecs:ListTasks"
        Resource  = "*"
        Condition = { ArnEquals = { "ecs:cluster" = aws_ecs_cluster.engine.arn } }
      },
      {
        Sid      = "ReadTaskDefinitions"
        Effect   = "Allow"
        Action   = "ecs:DescribeTaskDefinition"
        Resource = "*"
      },
      {
        Sid       = "PassExecutionRole"
        Effect    = "Allow"
        Action    = "iam:PassRole"
        Resource  = aws_iam_role.execution.arn
        Condition = { StringEquals = { "iam:PassedToService" = "ecs-tasks.amazonaws.com" } }
      },
      {
        # S3 answers a missing key with 404 only to a caller that may list the
        # bucket. GetObject carries no s3:prefix, so a prefix condition here
        # would turn an absent result into a 403.
        Sid      = "ListResults"
        Effect   = "Allow"
        Action   = "s3:ListBucket"
        Resource = "arn:aws:s3:::${var.deployment_bucket_name}"
      },
      {
        # The deployment bucket is versioned, so a plain delete of a result
        # leaves it as a noncurrent version under a delete marker (drills
        # F1, F2). Cleanup lists the one key's versions, with the exact key
        # as the prefix, and deletes each by version id (spec §11 A8). The
        # listing is held to media-results/; S3 checks s3:prefix against
        # the request's prefix, which is the key itself.
        Sid       = "ListResultVersions"
        Effect    = "Allow"
        Action    = "s3:ListBucketVersions"
        Resource  = "arn:aws:s3:::${var.deployment_bucket_name}"
        Condition = { StringLike = { "s3:prefix" = "media-results/*" } }
      },
      {
        Sid      = "DeleteResultVersions"
        Effect   = "Allow"
        Action   = "s3:DeleteObjectVersion"
        Resource = local.results_objects
      },
    ]
  })
}

resource "aws_iam_role_policy_attachment" "console" {
  role       = var.console_role_name
  policy_arn = aws_iam_policy.console.arn
}
