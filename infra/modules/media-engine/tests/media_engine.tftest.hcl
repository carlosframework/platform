# Mock resources only: this suite never contacts an AWS account.
mock_provider "aws" {
  mock_data "aws_caller_identity" {
    defaults = { account_id = "123456789012" }
  }
  mock_data "aws_availability_zones" {
    defaults = { names = ["eu-west-1a", "eu-west-1b", "eu-west-1c"] }
  }
}

override_resource {
  target = aws_iam_role.execution
  values = { arn = "arn:aws:iam::123456789012:role/carlos-test-media-execution" }
}

override_resource {
  target = aws_iam_role.conversion
  values = { arn = "arn:aws:iam::123456789012:role/carlos-test-media-conversion" }
}

override_resource {
  target = aws_iam_policy.console
  values = { arn = "arn:aws:iam::123456789012:policy/carlos-test-media-console" }
}

override_resource {
  target = aws_iam_role.reaper
  values = { arn = "arn:aws:iam::123456789012:role/carlos-test-media-reaper" }
}

override_resource {
  target = aws_lambda_function.reaper
  values = { arn = "arn:aws:lambda:eu-west-1:123456789012:function:carlos-test-media-reaper" }
}

override_resource {
  target = aws_cloudwatch_event_rule.reaper
  values = { arn = "arn:aws:events:eu-west-1:123456789012:rule/carlos-test-media-reaper" }
}

override_resource {
  target = aws_ecr_repository.engine
  values = {
    arn            = "arn:aws:ecr:eu-west-1:123456789012:repository/carlos-test-media"
    repository_url = "123456789012.dkr.ecr.eu-west-1.amazonaws.com/carlos-test-media"
  }
}

override_resource {
  target = aws_cloudwatch_log_group.engine
  values = { arn = "arn:aws:logs:eu-west-1:123456789012:log-group:/carlos/carlos-test-media/engine" }
}

override_resource {
  target = aws_cloudwatch_log_group.reaper
  values = { arn = "arn:aws:logs:eu-west-1:123456789012:log-group:/aws/lambda/carlos-test-media-reaper" }
}

override_resource {
  target = aws_ecs_cluster.engine
  values = { arn = "arn:aws:ecs:eu-west-1:123456789012:cluster/carlos-test-media" }
}

override_resource {
  target = aws_vpc.engine
  values = { id = "vpc-0123456789abcdef0" }
}

override_resource {
  target = aws_subnet.private
  values = { id = "subnet-0123456789abcdef0" }
}

override_resource {
  target = aws_security_group.tasks
  values = { id = "sg-0123456789abcdef0" }
}

override_resource {
  target = aws_security_group.endpoints
  values = { id = "sg-0fedcba9876543210" }
}

override_resource {
  target = aws_vpc_endpoint.s3
  values = { id = "vpce-0123456789abcdef0", prefix_list_id = "pl-6da54004" }
}

override_resource {
  target = aws_ecs_task_definition.engine
  values = { arn = "arn:aws:ecs:eu-west-1:123456789012:task-definition/carlos-test-media-video-720p-short:7" }
}

variables {
  name                   = "carlos-test-media"
  region                 = "eu-west-1"
  store_region           = "eu-west-1"
  store_bucket_prefix    = "carlos-test-store-"
  deployment_bucket_name = "carlos-test-deployment"
  console_role_name      = "carlos-test-console"
  console_role_arn       = "arn:aws:iam::123456789012:role/carlos-test-console"
}

run "region_must_be_store_region" {
  command = plan
  variables {
    store_region = "us-east-1"
  }
  expect_failures = [aws_ecr_repository.engine]
}

run "no_digest_means_no_task_definitions_and_an_empty_console_config" {
  command = apply
  assert {
    condition     = length(aws_ecs_task_definition.engine) == 0
    error_message = "no task definition before there is an image"
  }
  assert {
    condition     = output.carlos_media_engine == ""
    error_message = "the console's variable stays empty until there is an image"
  }
  assert {
    condition = (
      aws_ecr_repository.engine.image_tag_mutability == "IMMUTABLE"
      && aws_ecr_repository.engine.image_scanning_configuration[0].scan_on_push
    )
    error_message = "immutable tags, scanned on push"
  }
  assert {
    condition     = output.repository_url == "123456789012.dkr.ecr.eu-west-1.amazonaws.com/carlos-test-media"
    error_message = "the first apply answers where to push"
  }
}

run "task_definitions_pass_the_gate" {
  command = apply
  variables {
    image_digest   = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    image_built_at = "2026-11-18T00:00:00Z"
    image_ffmpeg   = "7:7.1.5-0+deb13u1"
  }
  assert {
    condition     = jsonencode(sort(keys(aws_ecs_task_definition.engine))) == jsonencode(["audio-aac/long", "audio-aac/short", "video-720p/long", "video-720p/short"])
    error_message = "one definition per class"
  }
  assert {
    condition = alltrue([for k, td in aws_ecs_task_definition.engine :
      td.family == "carlos-test-media-${replace(k, "/", "-")}"
    ])
    error_message = "family is <name>-<preset>-<class>"
  }
  assert {
    condition = alltrue([for td in aws_ecs_task_definition.engine :
      td.task_role_arn == null && td.pid_mode == null
    ])
    error_message = "no task role and no pid mode"
  }
  assert {
    condition = length(aws_ecs_task_definition.engine) == 4 && alltrue([for td in aws_ecs_task_definition.engine :
      td.skip_destroy == true
    ])
    error_message = "a new digest leaves the revisions a running console still uses active, in all four classes"
  }
  assert {
    condition = alltrue([for td in aws_ecs_task_definition.engine :
      td.runtime_platform[0].cpu_architecture == "ARM64" && td.runtime_platform[0].operating_system_family == "LINUX"
    ])
    error_message = "Linux on ARM64"
  }
  assert {
    condition = alltrue([for td in aws_ecs_task_definition.engine :
      td.network_mode == "awsvpc" && jsonencode(td.requires_compatibilities) == jsonencode(["FARGATE"])
    ])
    error_message = "Fargate in awsvpc mode"
  }
  assert {
    condition = alltrue([for td in aws_ecs_task_definition.engine :
      jsonencode([for v in td.volume : v.name]) == jsonencode(["scratch"]) && alltrue([for v in td.volume : v.host_path == null])
    ])
    error_message = "one volume, scratch, with no host path"
  }
  assert {
    condition = alltrue([for td in aws_ecs_task_definition.engine :
      jsonencode([for c in jsondecode(td.container_definitions) : c.name]) == jsonencode(["deadline", "codec"])
    ])
    error_message = "the deadline and codec containers, nothing else"
  }
  assert {
    condition = alltrue(flatten([for td in aws_ecs_task_definition.engine : [for c in jsondecode(td.container_definitions) :
      c.essential == true && c.stopTimeout == 30 && c.readonlyRootFilesystem == true && c.user == "65534:65534"
    ]]))
    error_message = "both essential, 30 s to stop, read-only root, the numeric non-root user"
  }
  assert {
    condition = alltrue(flatten([for td in aws_ecs_task_definition.engine : [for c in jsondecode(td.container_definitions) :
      jsonencode(c.linuxParameters.capabilities) == jsonencode({ add = [], drop = ["ALL"] })
    ]]))
    error_message = "every capability dropped and none added"
  }
  assert {
    # ECS answers each of these lists, empty when a definition leaves it out.
    # A definition that omits one differs from what ECS holds, and the plan
    # after every apply replaces all four (the media spike, 2026-11-20).
    condition = alltrue(flatten([for td in aws_ecs_task_definition.engine : [for c in jsondecode(td.container_definitions) :
      can(length(c.environment)) && can(length(c.mountPoints)) && can(length(c.portMappings))
      && can(length(c.systemControls)) && can(length(c.volumesFrom)) && can(length(c.linuxParameters.capabilities.add))
    ]]))
    error_message = "every list ECS fills in is written out, so the definition is in ECS's form and a second plan changes nothing"
  }
  assert {
    condition = alltrue(flatten([for td in aws_ecs_task_definition.engine : [for c in jsondecode(td.container_definitions) :
      c.image == "123456789012.dkr.ecr.eu-west-1.amazonaws.com/carlos-test-media@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    ]]))
    error_message = "both containers run the repository's image, pinned by digest"
  }
  assert {
    condition = alltrue(flatten([for td in aws_ecs_task_definition.engine : [for c in jsondecode(td.container_definitions) :
      jsonencode(c.entryPoint) == jsonencode(["/usr/local/bin/carlos-media"]) && jsonencode(c.command) == jsonencode([c.name])
    ]]))
    error_message = "each container runs exactly its role"
  }
  assert {
    condition = alltrue(flatten([for td in aws_ecs_task_definition.engine : [for c in jsondecode(td.container_definitions) :
      !can(c.restartPolicy) && length(c.volumesFrom) == 0 && length(c.portMappings) == 0 && length(c.systemControls) == 0
    ]]))
    error_message = "no restart policy, volumesFrom, port mapping or system control"
  }
  assert {
    condition = alltrue([for td in aws_ecs_task_definition.engine :
      !can(jsondecode(td.container_definitions)[0].dependsOn)
      && jsonencode(try(jsondecode(td.container_definitions)[1].dependsOn, null)) == jsonencode([{ condition = "START", containerName = "deadline" }])
    ])
    error_message = "codec depends on deadline's START, and deadline on nothing"
  }
  assert {
    condition = alltrue([for td in aws_ecs_task_definition.engine :
      length(jsondecode(td.container_definitions)[0].mountPoints) == 0
      && jsonencode([for m in jsondecode(td.container_definitions)[1].mountPoints : [m.sourceVolume, m.containerPath]]) == jsonencode([["scratch", "/scratch"]])
    ])
    error_message = "scratch is mounted in codec only"
  }
  assert {
    condition = alltrue([for td in aws_ecs_task_definition.engine :
      jsonencode(jsondecode(td.container_definitions)[1].environment) == jsonencode([{ name = "TMPDIR", value = "/scratch/tmp" }])
      && length(jsondecode(td.container_definitions)[0].environment) == 0
    ])
    error_message = "codec alone gets TMPDIR"
  }
  assert {
    condition = alltrue([for td in aws_ecs_task_definition.engine :
      !can(jsondecode(td.container_definitions)[0].logConfiguration)
      && jsondecode(td.container_definitions)[1].logConfiguration.logDriver == "awslogs"
      && jsondecode(td.container_definitions)[1].logConfiguration.options["awslogs-group"] == "/carlos/carlos-test-media/engine"
      && jsondecode(td.container_definitions)[1].logConfiguration.options["awslogs-region"] == "eu-west-1"
    ])
    error_message = "codec alone logs, to the engine's log group"
  }
  assert {
    condition = jsonencode({ for k, td in aws_ecs_task_definition.engine : k => [td.cpu, td.memory] }) == jsonencode({
      "audio-aac/long"   = ["2048", "4096"]
      "audio-aac/short"  = ["1024", "2048"]
      "video-720p/long"  = ["16384", "32768"]
      "video-720p/short" = ["4096", "8192"]
    })
    error_message = "CPU and memory per class"
  }
  assert {
    condition = alltrue([for td in aws_ecs_task_definition.engine :
      jsondecode(td.container_definitions)[0].cpu == 64
      && jsondecode(td.container_definitions)[0].memory == 64
      && jsondecode(td.container_definitions)[1].cpu == tonumber(td.cpu) - 64
      && jsondecode(td.container_definitions)[1].memory == tonumber(td.memory) - 64
    ])
    error_message = "deadline holds 64 units and 64 MiB, codec the rest"
  }
  assert {
    condition     = alltrue([for td in aws_ecs_task_definition.engine : length(td.ephemeral_storage) == 0])
    error_message = "storage is set per run unless a class says otherwise"
  }
}

run "a_class_can_fix_its_storage" {
  command = apply
  variables {
    image_digest   = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    image_built_at = "2026-11-18T00:00:00Z"
    image_ffmpeg   = "7:7.1.5-0+deb13u1"
    classes = [
      { preset = "video-720p", class = "short", cpu = 4096, memory = 8192 },
      { preset = "video-720p", class = "long", cpu = 16384, memory = 32768, ephemeral_gib = 48 },
      { preset = "audio-aac", class = "short", cpu = 1024, memory = 2048 },
      { preset = "audio-aac", class = "long", cpu = 2048, memory = 4096 },
    ]
  }
  assert {
    condition = (
      aws_ecs_task_definition.engine["video-720p/long"].ephemeral_storage[0].size_in_gib == 48
      && length(aws_ecs_task_definition.engine["video-720p/short"].ephemeral_storage) == 0
    )
    error_message = "ephemeral_gib sets that class's storage alone"
  }
}

run "logs_off_removes_the_logs_path" {
  command = apply
  variables {
    logs           = false
    image_digest   = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    image_built_at = "2026-11-18T00:00:00Z"
    image_ffmpeg   = "7:7.1.5-0+deb13u1"
  }
  assert {
    condition     = length(aws_vpc_endpoint.logs) == 0 && length(aws_vpc_endpoint_policy.logs) == 0
    error_message = "no logs endpoint when logs are off"
  }
  assert {
    condition = alltrue(flatten([for td in aws_ecs_task_definition.engine : [for c in jsondecode(td.container_definitions) :
      !can(c.logConfiguration)
    ]]))
    error_message = "no container logs when logs are off"
  }
}

run "endpoint_policies_name_their_principals" {
  command = apply
  assert {
    condition = jsonencode(jsondecode(aws_vpc_endpoint_policy.s3.policy).Statement) == jsonencode([
      {
        Action    = ["s3:GetObject", "s3:PutObject"]
        Condition = { StringEquals = { "aws:PrincipalArn" = "arn:aws:iam::123456789012:role/carlos-test-media-conversion" } }
        Effect    = "Allow"
        Principal = "*"
        Resource  = ["arn:aws:s3:::carlos-test-store-*/*", "arn:aws:s3:::carlos-test-deployment/media-results/*"]
        Sid       = "ConversionTransfers"
      },
      {
        Action    = "s3:GetObject"
        Effect    = "Allow"
        Principal = "*"
        Resource  = "arn:aws:s3:::prod-eu-west-1-starport-layer-bucket/*"
        Sid       = "ImageLayers"
      },
    ])
    error_message = "the S3 endpoint admits the conversion role's transfers and reads of the layer bucket, nothing else"
  }
  assert {
    condition = alltrue(flatten([for p in [aws_vpc_endpoint_policy.ecr_api.policy, aws_vpc_endpoint_policy.ecr_dkr.policy, aws_vpc_endpoint_policy.logs[0].policy] : [
      for s in jsondecode(p).Statement :
      s.Effect == "Allow" && jsonencode(try(s.Condition, null)) == jsonencode({ StringEquals = { "aws:PrincipalArn" = "arn:aws:iam::123456789012:role/carlos-test-media-execution" } })
    ]]))
    error_message = "every interface endpoint statement names the execution role"
  }
  assert {
    condition = alltrue([for p in [aws_vpc_endpoint_policy.ecr_api.policy, aws_vpc_endpoint_policy.ecr_dkr.policy] :
      jsonencode([for s in jsondecode(p).Statement : [s.Action, s.Resource]]) == jsonencode([
        [["ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer", "ecr:BatchCheckLayerAvailability"], "arn:aws:ecr:eu-west-1:123456789012:repository/carlos-test-media"],
        ["ecr:GetAuthorizationToken", "*"],
      ])
    ])
    error_message = "both registry endpoints admit pulls of this repository and the token"
  }
  assert {
    condition = jsonencode([for s in jsondecode(aws_vpc_endpoint_policy.logs[0].policy).Statement : [s.Action, s.Resource]]) == jsonencode([
      [["logs:CreateLogStream", "logs:PutLogEvents"], "arn:aws:logs:eu-west-1:123456789012:log-group:/carlos/carlos-test-media/engine:*"],
    ])
    error_message = "the logs endpoint admits writes to the engine's log group only"
  }
  assert {
    condition = (
      aws_vpc_endpoint.ecr_api.private_dns_enabled && aws_vpc_endpoint.ecr_dkr.private_dns_enabled && aws_vpc_endpoint.logs[0].private_dns_enabled
      && aws_vpc_endpoint.s3.vpc_endpoint_type == "Gateway"
      && aws_vpc_endpoint.ecr_api.service_name == "com.amazonaws.eu-west-1.ecr.api"
      && aws_vpc_endpoint.ecr_dkr.service_name == "com.amazonaws.eu-west-1.ecr.dkr"
      && aws_vpc_endpoint.logs[0].service_name == "com.amazonaws.eu-west-1.logs"
    )
    error_message = "the four endpoints, with private DNS on the interface ones"
  }
}

run "tasks_sg_has_no_ingress_and_only_https_egress" {
  command = apply
  assert {
    condition     = length(aws_security_group.tasks.ingress) == 0
    error_message = "nothing connects to a task"
  }
  assert {
    condition = length(aws_security_group.tasks.egress) == 2 && alltrue([for e in aws_security_group.tasks.egress :
      e.from_port == 443 && e.to_port == 443 && e.protocol == "tcp"
      && length(e.cidr_blocks) == 0 && length(e.ipv6_cidr_blocks) == 0 && !e.self
    ])
    error_message = "egress is TCP 443 and names no address range"
  }
  assert {
    condition = (
      jsonencode(flatten([for e in aws_security_group.tasks.egress : e.prefix_list_ids])) == jsonencode(["pl-6da54004"])
      && jsonencode(flatten([for e in aws_security_group.tasks.egress : tolist(e.security_groups)])) == jsonencode(["sg-0fedcba9876543210"])
    )
    error_message = "egress reaches the S3 prefix list and the endpoints' group only"
  }
  assert {
    condition = (
      aws_vpc_security_group_ingress_rule.endpoints_from_tasks.security_group_id == "sg-0fedcba9876543210"
      && aws_vpc_security_group_ingress_rule.endpoints_from_tasks.referenced_security_group_id == "sg-0123456789abcdef0"
      && aws_vpc_security_group_ingress_rule.endpoints_from_tasks.ip_protocol == "tcp"
      && aws_vpc_security_group_ingress_rule.endpoints_from_tasks.from_port == 443
      && aws_vpc_security_group_ingress_rule.endpoints_from_tasks.to_port == 443
      && aws_vpc_security_group_ingress_rule.endpoints_from_tasks.cidr_ipv4 == null
      && length(aws_security_group.endpoints.egress) == 0
    )
    error_message = "the endpoints admit TCP 443 from the tasks' group only"
  }
}

run "no_default_route" {
  command = apply
  assert {
    condition     = length(aws_route_table.private.route) == 0
    error_message = "the route table holds no route of its own"
  }
  assert {
    condition = !can(regex("aws_internet_gateway|aws_egress_only_internet_gateway|aws_nat_gateway|\"aws_route\"", join("\n", [
      file("${path.module}/main.tf"), file("${path.module}/network.tf"), file("${path.module}/ecs.tf"),
      file("${path.module}/iam.tf"), file("${path.module}/reaper.tf"),
    ])))
    error_message = "no gateway and no separate route anywhere in the module"
  }
  assert {
    condition = (
      aws_vpc.engine.enable_dns_support && aws_vpc.engine.enable_dns_hostnames
      && jsonencode(aws_subnet.private[*].cidr_block) == jsonencode(["10.98.0.0/25", "10.98.0.128/25"])
      && aws_subnet.private[0].availability_zone != aws_subnet.private[1].availability_zone
      && alltrue([for s in aws_subnet.private : s.map_public_ip_on_launch == false])
      && jsonencode(tolist(aws_vpc_endpoint.s3.route_table_ids)) == jsonencode([aws_route_table.private.id])
    )
    error_message = "two private /25 subnets in two zones, DNS on, S3 routed by its endpoint"
  }
}

run "dns_firewall_allows_three_services_and_blocks_the_rest" {
  command = apply
  assert {
    condition = jsonencode(sort(tolist(aws_route53_resolver_firewall_domain_list.allowed.domains))) == jsonencode(sort([
      "s3.eu-west-1.amazonaws.com.",
      "*.s3.eu-west-1.amazonaws.com.",
      "api.ecr.eu-west-1.amazonaws.com.",
      "*.dkr.ecr.eu-west-1.amazonaws.com.",
      "logs.eu-west-1.amazonaws.com.",
    ]))
    error_message = "the allow list is S3, the registry and logs in this region"
  }
  assert {
    condition = alltrue([for d in concat(
      tolist(aws_route53_resolver_firewall_domain_list.allowed.domains),
      tolist(aws_route53_resolver_firewall_domain_list.everything.domains),
    ) : endswith(d, ".")])
    error_message = "names fully qualified, as DNS Firewall lists them, or every plan rewrites both lists"
  }
  assert {
    condition = (
      aws_route53_resolver_firewall_rule.allow.priority == 100
      && aws_route53_resolver_firewall_rule.allow.action == "ALLOW"
      && aws_route53_resolver_firewall_rule.allow.firewall_domain_list_id == aws_route53_resolver_firewall_domain_list.allowed.id
    )
    error_message = "the allow list is allowed first"
  }
  assert {
    condition     = aws_route53_resolver_firewall_rule.allow.firewall_domain_redirection_action == "TRUST_REDIRECTION_DOMAIN"
    error_message = "the allow rule trusts AWS's own redirects from an allowed name"
  }
  assert {
    condition     = aws_route53_resolver_firewall_rule.block.firewall_domain_redirection_action == null
    error_message = "the block rule keeps AWS's default handling of redirects"
  }
  assert {
    condition = (
      aws_route53_resolver_firewall_rule.block.priority == 200
      && aws_route53_resolver_firewall_rule.block.action == "BLOCK"
      && aws_route53_resolver_firewall_rule.block.block_response == "NXDOMAIN"
      && aws_route53_resolver_firewall_rule.block.firewall_domain_list_id == aws_route53_resolver_firewall_domain_list.everything.id
      && jsonencode(tolist(aws_route53_resolver_firewall_domain_list.everything.domains)) == jsonencode(["*."])
    )
    error_message = "every other name answers NXDOMAIN"
  }
  assert {
    condition = (
      aws_route53_resolver_firewall_rule_group_association.engine.vpc_id == "vpc-0123456789abcdef0"
      && aws_route53_resolver_firewall_rule_group_association.engine.mutation_protection == "ENABLED"
      && aws_route53_resolver_firewall_config.engine.resource_id == "vpc-0123456789abcdef0"
      && aws_route53_resolver_firewall_config.engine.firewall_fail_open == "DISABLED"
    )
    error_message = "associated with the VPC, protected from change, and closed if the firewall fails"
  }
}

run "conversion_role_policy_exact" {
  command = apply
  assert {
    condition = jsonencode(jsondecode(aws_iam_role_policy.conversion.policy).Statement) == jsonencode([
      { Action = "s3:GetObject", Effect = "Allow", Resource = "arn:aws:s3:::carlos-test-store-*/*", Sid = "ReadSources" },
      { Action = "s3:PutObject", Effect = "Allow", Resource = "arn:aws:s3:::carlos-test-store-*/derived/*", Sid = "WriteOutputs" },
      { Action = "s3:PutObject", Effect = "Allow", Resource = "arn:aws:s3:::carlos-test-deployment/media-results/*", Sid = "WriteResults" },
      {
        Action    = "s3:GetObject"
        Condition = { StringEquals = { "s3:ExistingObjectTag/carlos-scan" = "infected" } }
        Effect    = "Deny"
        Resource  = "arn:aws:s3:::carlos-test-store-*/*"
        Sid       = "NeverReadInfected"
      },
      {
        Action    = "s3:PutObject"
        Condition = { "ForAnyValue:StringEquals" = { "s3:RequestObjectTagKeys" = ["carlos-scan", "carlos-scan-version", "carlos-scan-at", "carlos-scan-sig"] } }
        Effect    = "Deny"
        Resource  = "*"
        Sid       = "NeverWriteScanTags"
      },
    ])
    error_message = "three Allows and two Denies, exactly"
  }
  assert {
    condition = jsonencode(jsondecode(aws_iam_role.conversion.assume_role_policy).Statement) == jsonencode([{
      Action    = "sts:AssumeRole"
      Effect    = "Allow"
      Principal = { AWS = "arn:aws:iam::123456789012:role/carlos-test-console" }
    }])
    error_message = "only the console may assume the conversion role"
  }
  assert {
    condition     = aws_iam_role.conversion.max_session_duration == 3600
    error_message = "sessions last at most an hour"
  }
  assert {
    condition = jsonencode(jsondecode(aws_iam_role.execution.assume_role_policy).Statement) == jsonencode([{
      Action    = "sts:AssumeRole"
      Condition = { StringEquals = { "aws:SourceAccount" = "123456789012" } }
      Effect    = "Allow"
      Principal = { Service = "ecs-tasks.amazonaws.com" }
    }])
    error_message = "the execution role is for ECS tasks of this account"
  }
  assert {
    condition = jsonencode(jsondecode(aws_iam_role_policy.execution.policy).Statement) == jsonencode([
      { Action = "ecr:GetAuthorizationToken", Effect = "Allow", Resource = "*" },
      { Action = ["ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer", "ecr:BatchCheckLayerAvailability"], Effect = "Allow", Resource = "arn:aws:ecr:eu-west-1:123456789012:repository/carlos-test-media" },
      { Action = ["logs:CreateLogStream", "logs:PutLogEvents"], Effect = "Allow", Resource = "arn:aws:logs:eu-west-1:123456789012:log-group:/carlos/carlos-test-media/engine:*" },
    ])
    error_message = "the execution role pulls this image and writes this log group"
  }
}

run "console_policy_exact" {
  command = apply
  assert {
    condition     = aws_iam_role_policy_attachment.console.role == "carlos-test-console"
    error_message = "the policy is attached to the console's role"
  }
  assert {
    condition     = aws_iam_role_policy_attachment.console.policy_arn == "arn:aws:iam::123456789012:policy/carlos-test-media-console"
    error_message = "the attachment names the module's console policy"
  }
  # IAM caps a customer-managed policy at 6,144 characters.
  assert {
    condition     = length(aws_iam_policy.console.policy) < 6144
    error_message = "the console policy must fit IAM's 6,144-character limit for a managed policy"
  }
  assert {
    condition = jsonencode(jsondecode(aws_iam_policy.console.policy).Statement) == jsonencode([
      { Action = "sts:AssumeRole", Effect = "Allow", Resource = "arn:aws:iam::123456789012:role/carlos-test-media-conversion", Sid = "AssumeConversion" },
      {
        Action    = "ecs:RunTask"
        Condition = { ArnEquals = { "ecs:cluster" = "arn:aws:ecs:eu-west-1:123456789012:cluster/carlos-test-media" } }
        Effect    = "Allow"
        Resource  = "arn:aws:ecs:eu-west-1:123456789012:task-definition/carlos-test-media-*:*"
        Sid       = "RunTasks"
      },
      { Action = ["ecs:DescribeTasks", "ecs:StopTask"], Effect = "Allow", Resource = "arn:aws:ecs:eu-west-1:123456789012:task/carlos-test-media/*", Sid = "WatchTasks" },
      {
        Action    = "ecs:ListTasks"
        Condition = { ArnEquals = { "ecs:cluster" = "arn:aws:ecs:eu-west-1:123456789012:cluster/carlos-test-media" } }
        Effect    = "Allow"
        Resource  = "*"
        Sid       = "ListTasks"
      },
      { Action = "ecs:DescribeTaskDefinition", Effect = "Allow", Resource = "*", Sid = "ReadTaskDefinitions" },
      {
        Action    = "iam:PassRole"
        Condition = { StringEquals = { "iam:PassedToService" = "ecs-tasks.amazonaws.com" } }
        Effect    = "Allow"
        Resource  = "arn:aws:iam::123456789012:role/carlos-test-media-execution"
        Sid       = "PassExecutionRole"
      },
      { Action = "s3:ListBucket", Effect = "Allow", Resource = "arn:aws:s3:::carlos-test-deployment", Sid = "ListResults" },
      {
        Action    = "s3:ListBucketVersions"
        Condition = { StringLike = { "s3:prefix" = "media-results/*" } }
        Effect    = "Allow"
        Resource  = "arn:aws:s3:::carlos-test-deployment"
        Sid       = "ListResultVersions"
      },
      { Action = "s3:DeleteObjectVersion", Effect = "Allow", Resource = "arn:aws:s3:::carlos-test-deployment/media-results/*", Sid = "DeleteResultVersions" },
    ])
    error_message = "the console's grants, exactly"
  }
}

run "reaper_role_is_cluster_scoped" {
  command = apply
  assert {
    condition = jsonencode(jsondecode(aws_iam_role_policy.reaper.policy).Statement) == jsonencode([
      {
        Action    = "ecs:ListTasks"
        Condition = { ArnEquals = { "ecs:cluster" = "arn:aws:ecs:eu-west-1:123456789012:cluster/carlos-test-media" } }
        Effect    = "Allow"
        Resource  = "*"
        Sid       = "ListTasks"
      },
      { Action = ["ecs:DescribeTasks", "ecs:StopTask"], Effect = "Allow", Resource = "arn:aws:ecs:eu-west-1:123456789012:task/carlos-test-media/*", Sid = "StopOldTasks" },
      { Action = ["logs:CreateLogStream", "logs:PutLogEvents"], Effect = "Allow", Resource = "arn:aws:logs:eu-west-1:123456789012:log-group:/aws/lambda/carlos-test-media-reaper:*", Sid = "OwnLogs" },
    ])
    error_message = "the reaper reaches this cluster's tasks and its own logs, nothing else"
  }
  assert {
    condition = (
      aws_lambda_function.reaper.runtime == "python3.13"
      && jsonencode(aws_lambda_function.reaper.architectures) == jsonencode(["arm64"])
      && aws_lambda_function.reaper.timeout == 50
      && aws_lambda_function.reaper.handler == "reaper.handler"
      && aws_lambda_function.reaper.environment[0].variables["CLUSTER"] == "arn:aws:ecs:eu-west-1:123456789012:cluster/carlos-test-media"
      && aws_lambda_function.reaper.environment[0].variables["MAX_AGE_MINUTES"] == "70"
      && aws_cloudwatch_event_rule.reaper.schedule_expression == "rate(1 minute)"
    )
    error_message = "the reaper's runtime, environment and schedule"
  }
}

run "output_parses" {
  command = apply
  variables {
    image_digest   = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    image_built_at = "2026-11-18T00:00:00Z"
    image_ffmpeg   = "7:7.1.5-0+deb13u1"
  }
  assert {
    condition = (
      jsondecode(output.carlos_media_engine).v == 1
      && jsondecode(output.carlos_media_engine).region == "eu-west-1"
      && jsondecode(output.carlos_media_engine).account_id == "123456789012"
      && jsondecode(output.carlos_media_engine).cluster == "arn:aws:ecs:eu-west-1:123456789012:cluster/carlos-test-media"
      && jsondecode(output.carlos_media_engine).security_group == "sg-0123456789abcdef0"
      && jsondecode(output.carlos_media_engine).conversion_role == "arn:aws:iam::123456789012:role/carlos-test-media-conversion"
      && jsondecode(output.carlos_media_engine).results_bucket == "carlos-test-deployment"
      && jsondecode(output.carlos_media_engine).store_prefix == "carlos-test-store-"
      && length(jsondecode(output.carlos_media_engine).subnets) == 2
    )
    error_message = "the console's configuration"
  }
  assert {
    condition     = jsonencode(sort(keys(jsondecode(output.carlos_media_engine).task_definitions))) == jsonencode(["audio-aac/long", "audio-aac/short", "video-720p/long", "video-720p/short"])
    error_message = "four task definitions, keyed by preset and class"
  }
  assert {
    condition = jsonencode(jsondecode(output.carlos_media_engine).image) == jsonencode({
      built_at = "2026-11-18T00:00:00Z"
      digest   = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
      ffmpeg   = "7:7.1.5-0+deb13u1"
    })
    error_message = "the image's three facts"
  }
}

run "drill_off_by_default" {
  command = apply
  assert {
    condition     = length(aws_ecr_repository_policy.engine) == 0
    error_message = "no repository policy, so no foreign principal"
  }
  assert {
    condition = alltrue([for p in [aws_vpc_endpoint_policy.s3.policy, aws_vpc_endpoint_policy.ecr_api.policy, aws_vpc_endpoint_policy.ecr_dkr.policy, aws_vpc_endpoint_policy.logs[0].policy] :
      jsondecode(p).Version == "2012-10-17" && !strcontains(p, "\"Action\":\"*\"")
    ])
    error_message = "the endpoints keep their locked policies"
  }
}

run "drill_closed_admits_only_the_user" {
  command = apply
  variables {
    drill = {
      endpoints_open        = false
      foreign_principal_arn = "arn:aws:iam::999999999999:user/carlos-media-drill-0123456789abcdef"
    }
  }
  assert {
    condition = jsonencode(jsondecode(aws_ecr_repository_policy.engine[0].policy).Statement) == jsonencode([{
      Action    = ["ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer", "ecr:BatchCheckLayerAvailability"]
      Effect    = "Allow"
      Principal = { AWS = "arn:aws:iam::999999999999:user/carlos-media-drill-0123456789abcdef" }
      Sid       = "CarlosMediaEndpointDrill"
    }])
    error_message = "one statement, for the drill's user"
  }
  assert {
    condition = (
      aws_vpc_endpoint_policy.s3.policy == local.s3_endpoint_policy
      && aws_vpc_endpoint_policy.ecr_api.policy == local.ecr_endpoint_policy
      && aws_vpc_endpoint_policy.ecr_dkr.policy == local.ecr_endpoint_policy
      && aws_vpc_endpoint_policy.logs[0].policy == local.logs_endpoint_policy
    )
    error_message = "the endpoint policies are unchanged"
  }
}

run "drill_open_opens_only_the_endpoints" {
  command = apply
  variables {
    drill = {
      endpoints_open        = true
      foreign_principal_arn = "arn:aws:iam::999999999999:user/carlos-media-drill-0123456789abcdef"
    }
  }
  assert {
    condition = alltrue([for p in [aws_vpc_endpoint_policy.s3.policy, aws_vpc_endpoint_policy.ecr_api.policy, aws_vpc_endpoint_policy.ecr_dkr.policy, aws_vpc_endpoint_policy.logs[0].policy] :
      p == "{\"Version\":\"2008-10-17\",\"Statement\":[{\"Effect\":\"Allow\",\"Principal\":\"*\",\"Action\":\"*\",\"Resource\":\"*\"}]}"
    ])
    error_message = "all four endpoints hold AWS's default policy"
  }
  assert {
    condition     = length(jsondecode(aws_ecr_repository_policy.engine[0].policy).Statement) == 1
    error_message = "the repository still admits the user alone"
  }
  assert {
    condition = (
      !strcontains(aws_iam_role_policy.conversion.policy, "999999999999")
      && !strcontains(aws_iam_role_policy.execution.policy, "999999999999")
      && !strcontains(aws_iam_policy.console.policy, "999999999999")
      && !strcontains(aws_iam_role.conversion.assume_role_policy, "999999999999")
    )
    error_message = "the drill's user reaches no role"
  }
}

run "drill_refuses_another_principal" {
  command = plan
  variables {
    drill = {
      endpoints_open        = false
      foreign_principal_arn = "arn:aws:iam::999999999999:role/carlos-media-drill-0123456789abcdef"
    }
  }
  expect_failures = [var.drill]
}

run "drill_refuses_a_user_of_another_name" {
  command = plan
  variables {
    drill = {
      endpoints_open        = true
      foreign_principal_arn = "arn:aws:iam::999999999999:user/admin"
    }
  }
  expect_failures = [var.drill]
}

run "drill_refuses_the_modules_own_account" {
  command = plan
  variables {
    drill = {
      endpoints_open        = false
      foreign_principal_arn = "arn:aws:iam::123456789012:user/carlos-media-drill-0123456789abcdef"
    }
  }
  expect_failures = [aws_ecr_repository_policy.engine]
}

run "store_prefix_refuses_a_wildcard" {
  command = plan
  variables {
    store_bucket_prefix = "carlos-*"
  }
  expect_failures = [var.store_bucket_prefix]
}

run "store_prefix_refuses_empty" {
  command = plan
  variables {
    store_bucket_prefix = ""
  }
  expect_failures = [var.store_bucket_prefix]
}

run "a_digest_needs_its_image_facts" {
  command = plan
  variables {
    image_digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
  }
  expect_failures = [var.image_digest]
}

run "classes_must_be_the_four" {
  command = plan
  variables {
    classes = [{ preset = "video-720p", class = "short", cpu = 4096, memory = 8192 }]
  }
  expect_failures = [var.classes]
}

run "the_reaper_must_outlive_a_grant" {
  command = plan
  variables {
    reaper_max_age_minutes = 60
  }
  expect_failures = [var.reaper_max_age_minutes]
}
