resource "aws_ecs_cluster" "engine" {
  name = var.name

  setting {
    name  = "containerInsights"
    value = "disabled"
  }
}

resource "aws_ecs_cluster_capacity_providers" "engine" {
  cluster_name       = aws_ecs_cluster.engine.name
  capacity_providers = ["FARGATE"]
}

locals {
  engine_image = "${aws_ecr_repository.engine.repository_url}@${var.image_digest}"

  # What both containers share. internal/media/gate.go refuses a revision that
  # differs from this, so a change here must satisfy CheckTaskDefinition.
  #
  # Written in the form ECS answers it, or every plan replaces all four
  # definitions and every apply registers four new revisions (the media
  # spike, 2026-11-20). ECS fills in an empty list for each list below that a
  # definition leaves out. The AWS provider treats a missing top-level list
  # and an empty one as the same, but not capabilities.add, so an absent `add`
  # never matches ECS's `"add": []`. The empty lists are written out all the
  # same, so the render is what ECS holds and
  # TestModuleRendersWhatECSAnswers can compare the two whole.
  engine_container = {
    image                  = local.engine_image
    essential              = true
    entryPoint             = ["/usr/local/bin/carlos-media"]
    user                   = "65534:65534"
    readonlyRootFilesystem = true
    stopTimeout            = 30
    linuxParameters        = { capabilities = { add = [], drop = ["ALL"] } }
    environment            = []
    mountPoints            = []
    portMappings           = []
    systemControls         = []
    volumesFrom            = []
  }

  codec_logs = var.logs ? {
    logConfiguration = {
      logDriver = "awslogs"
      options = {
        awslogs-group         = aws_cloudwatch_log_group.engine.name
        awslogs-region        = var.region
        awslogs-stream-prefix = "media"
      }
    }
  } : {}
}

# One definition per class, and only once there is an image to run.
resource "aws_ecs_task_definition" "engine" {
  for_each = var.image_digest == "" ? {} : local.classes

  family                   = "${var.name}-${each.value.preset}-${each.value.class}"
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = each.value.cpu
  memory                   = each.value.memory
  execution_role_arn       = aws_iam_role.execution.arn

  # A running console keeps launching the revisions it was configured with, and
  # ECS refuses to launch an inactive revision. A new digest therefore leaves
  # the old revisions active until every console has moved off them.
  skip_destroy = true

  runtime_platform {
    operating_system_family = "LINUX"
    cpu_architecture        = "ARM64"
  }

  volume {
    name = "scratch"
  }

  dynamic "ephemeral_storage" {
    for_each = each.value.ephemeral_gib == null ? [] : [each.value.ephemeral_gib]
    content {
      size_in_gib = ephemeral_storage.value
    }
  }

  container_definitions = jsonencode([
    merge(local.engine_container, {
      name    = "deadline"
      command = ["deadline"]
      cpu     = 64
      memory  = 64
    }),
    merge(local.engine_container, local.codec_logs, {
      name        = "codec"
      command     = ["codec"]
      cpu         = each.value.cpu - 64
      memory      = each.value.memory - 64
      dependsOn   = [{ containerName = "deadline", condition = "START" }]
      environment = [{ name = "TMPDIR", value = "/scratch/tmp" }]
      mountPoints = [{ sourceVolume = "scratch", containerPath = "/scratch", readOnly = false }]
    }),
  ])
}
