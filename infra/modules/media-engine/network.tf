# A VPC of its own with no way out: no internet gateway, no NAT, no default
# route. A task reaches S3 and three AWS APIs through endpoints, and each
# endpoint's policy names who may use it.

resource "aws_vpc" "engine" {
  cidr_block           = var.vpc_cidr
  enable_dns_support   = true
  enable_dns_hostnames = true
  tags                 = { Name = var.name }
}

resource "aws_subnet" "private" {
  count             = 2
  vpc_id            = aws_vpc.engine.id
  cidr_block        = cidrsubnet(var.vpc_cidr, 1, count.index)
  availability_zone = data.aws_availability_zones.available.names[count.index]

  map_public_ip_on_launch = false

  tags = { Name = "${var.name}-${count.index}" }
}

resource "aws_route_table" "private" {
  vpc_id = aws_vpc.engine.id
  # Empty on purpose. The S3 gateway endpoint adds its own route.
  route = []
  tags  = { Name = var.name }
}

resource "aws_route_table_association" "private" {
  count          = 2
  subnet_id      = aws_subnet.private[count.index].id
  route_table_id = aws_route_table.private.id
}

resource "aws_security_group" "endpoints" {
  name        = "${var.name}-endpoints"
  description = "media-engine interface endpoints"
  vpc_id      = aws_vpc.engine.id
  egress      = []
  tags        = { Name = "${var.name}-endpoints" }
}

resource "aws_security_group" "tasks" {
  name        = "${var.name}-tasks"
  description = "media-engine tasks"
  vpc_id      = aws_vpc.engine.id
  ingress     = []
  egress = [
    {
      description      = "S3 through the gateway endpoint"
      from_port        = 443
      to_port          = 443
      protocol         = "tcp"
      prefix_list_ids  = [aws_vpc_endpoint.s3.prefix_list_id]
      cidr_blocks      = []
      ipv6_cidr_blocks = []
      security_groups  = []
      self             = false
    },
    {
      description      = "The interface endpoints"
      from_port        = 443
      to_port          = 443
      protocol         = "tcp"
      security_groups  = [aws_security_group.endpoints.id]
      prefix_list_ids  = []
      cidr_blocks      = []
      ipv6_cidr_blocks = []
      self             = false
    },
  ]
  tags = { Name = "${var.name}-tasks" }
}

resource "aws_vpc_security_group_ingress_rule" "endpoints_from_tasks" {
  security_group_id            = aws_security_group.endpoints.id
  description                  = "HTTPS from the media tasks"
  ip_protocol                  = "tcp"
  from_port                    = 443
  to_port                      = 443
  referenced_security_group_id = aws_security_group.tasks.id
}

resource "aws_vpc_endpoint" "s3" {
  vpc_id            = aws_vpc.engine.id
  service_name      = "com.amazonaws.${var.region}.s3"
  vpc_endpoint_type = "Gateway"
  route_table_ids   = [aws_route_table.private.id]
  tags              = { Name = "${var.name}-s3" }
}

resource "aws_vpc_endpoint" "ecr_api" {
  vpc_id              = aws_vpc.engine.id
  service_name        = "com.amazonaws.${var.region}.ecr.api"
  vpc_endpoint_type   = "Interface"
  subnet_ids          = aws_subnet.private[*].id
  security_group_ids  = [aws_security_group.endpoints.id]
  private_dns_enabled = true
  tags                = { Name = "${var.name}-ecr-api" }
}

resource "aws_vpc_endpoint" "ecr_dkr" {
  vpc_id              = aws_vpc.engine.id
  service_name        = "com.amazonaws.${var.region}.ecr.dkr"
  vpc_endpoint_type   = "Interface"
  subnet_ids          = aws_subnet.private[*].id
  security_group_ids  = [aws_security_group.endpoints.id]
  private_dns_enabled = true
  tags                = { Name = "${var.name}-ecr-dkr" }
}

resource "aws_vpc_endpoint" "logs" {
  count               = var.logs ? 1 : 0
  vpc_id              = aws_vpc.engine.id
  service_name        = "com.amazonaws.${var.region}.logs"
  vpc_endpoint_type   = "Interface"
  subnet_ids          = aws_subnet.private[*].id
  security_group_ids  = [aws_security_group.endpoints.id]
  private_dns_enabled = true
  tags                = { Name = "${var.name}-logs" }
}

locals {
  # AWS's default endpoint policy, written out. Only the endpoint drill uses it.
  endpoint_open_policy = "{\"Version\":\"2008-10-17\",\"Statement\":[{\"Effect\":\"Allow\",\"Principal\":\"*\",\"Action\":\"*\",\"Resource\":\"*\"}]}"

  execution_role_only = { StringEquals = { "aws:PrincipalArn" = aws_iam_role.execution.arn } }

  s3_endpoint_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid       = "ConversionTransfers"
        Effect    = "Allow"
        Principal = "*"
        Action    = ["s3:GetObject", "s3:PutObject"]
        Resource  = [local.store_objects, local.results_objects]
        Condition = { StringEquals = { "aws:PrincipalArn" = aws_iam_role.conversion.arn } }
      },
      {
        # ECR signs these requests itself, so no principal of ours can be named.
        Sid       = "ImageLayers"
        Effect    = "Allow"
        Principal = "*"
        Action    = "s3:GetObject"
        Resource  = "arn:aws:s3:::prod-${var.region}-starport-layer-bucket/*"
      },
    ]
  })

  ecr_endpoint_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid       = "PullTheEngineImage"
        Effect    = "Allow"
        Principal = "*"
        Action    = ["ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer", "ecr:BatchCheckLayerAvailability"]
        Resource  = aws_ecr_repository.engine.arn
        Condition = local.execution_role_only
      },
      {
        Sid       = "RegistryToken"
        Effect    = "Allow"
        Principal = "*"
        Action    = "ecr:GetAuthorizationToken"
        Resource  = "*"
        Condition = local.execution_role_only
      },
    ]
  })

  logs_endpoint_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid       = "EngineLogs"
      Effect    = "Allow"
      Principal = "*"
      Action    = ["logs:CreateLogStream", "logs:PutLogEvents"]
      Resource  = "${aws_cloudwatch_log_group.engine.arn}:*"
      Condition = local.execution_role_only
    }]
  })
}

# The endpoints set no inline policy: these four resources own them, so the
# endpoint drill can change the policies and nothing else.
resource "aws_vpc_endpoint_policy" "s3" {
  vpc_endpoint_id = aws_vpc_endpoint.s3.id
  policy          = try(var.drill.endpoints_open, false) ? local.endpoint_open_policy : local.s3_endpoint_policy
}

resource "aws_vpc_endpoint_policy" "ecr_api" {
  vpc_endpoint_id = aws_vpc_endpoint.ecr_api.id
  policy          = try(var.drill.endpoints_open, false) ? local.endpoint_open_policy : local.ecr_endpoint_policy
}

resource "aws_vpc_endpoint_policy" "ecr_dkr" {
  vpc_endpoint_id = aws_vpc_endpoint.ecr_dkr.id
  policy          = try(var.drill.endpoints_open, false) ? local.endpoint_open_policy : local.ecr_endpoint_policy
}

resource "aws_vpc_endpoint_policy" "logs" {
  count           = var.logs ? 1 : 0
  vpc_endpoint_id = aws_vpc_endpoint.logs[0].id
  policy          = try(var.drill.endpoints_open, false) ? local.endpoint_open_policy : local.logs_endpoint_policy
}

# A security group cannot stop queries to the VPC resolver, so this does:
# the services' names resolve and every other name does not exist.
#
# The names are fully qualified, with the trailing dot, because DNS Firewall
# adds one to every name it stores and lists them that way, and the AWS
# provider compares them as written (terraform-provider-aws issue 23543; its
# own acceptance test writes fully qualified names). Without the dot every
# plan updated both lists in place (the media spike, 2026-11-20), the one-name
# `everything` list included, so it was the names' form, not their order.
resource "aws_route53_resolver_firewall_domain_list" "allowed" {
  name = "${var.name}-allowed"
  domains = [
    "s3.${var.region}.amazonaws.com.",
    "*.s3.${var.region}.amazonaws.com.",
    "api.ecr.${var.region}.amazonaws.com.",
    "*.dkr.ecr.${var.region}.amazonaws.com.",
    "logs.${var.region}.amazonaws.com.",
  ]
}

resource "aws_route53_resolver_firewall_domain_list" "everything" {
  name    = "${var.name}-everything"
  domains = ["*."]
}

resource "aws_route53_resolver_firewall_rule_group" "engine" {
  name = var.name
}

resource "aws_route53_resolver_firewall_rule" "allow" {
  name                    = "${var.name}-allow"
  firewall_rule_group_id  = aws_route53_resolver_firewall_rule_group.engine.id
  firewall_domain_list_id = aws_route53_resolver_firewall_domain_list.allowed.id
  priority                = 100
  action                  = "ALLOW"

  # AWS answers these names through CNAMEs of its own. Trusting them inspects
  # the name a task asked for, which must still be on the allow list.
  firewall_domain_redirection_action = "TRUST_REDIRECTION_DOMAIN"
}

resource "aws_route53_resolver_firewall_rule" "block" {
  name                    = "${var.name}-block"
  firewall_rule_group_id  = aws_route53_resolver_firewall_rule_group.engine.id
  firewall_domain_list_id = aws_route53_resolver_firewall_domain_list.everything.id
  priority                = 200
  action                  = "BLOCK"
  block_response          = "NXDOMAIN"
}

resource "aws_route53_resolver_firewall_rule_group_association" "engine" {
  name                   = var.name
  firewall_rule_group_id = aws_route53_resolver_firewall_rule_group.engine.id
  vpc_id                 = aws_vpc.engine.id
  priority               = 1000
  mutation_protection    = "ENABLED"

  # Rules first, so the VPC is never associated with a half-built group.
  depends_on = [
    aws_route53_resolver_firewall_rule.allow,
    aws_route53_resolver_firewall_rule.block,
  ]
}

# If DNS Firewall itself fails, queries are refused rather than let through.
resource "aws_route53_resolver_firewall_config" "engine" {
  resource_id        = aws_vpc.engine.id
  firewall_fail_open = "DISABLED"
}
