data "aws_security_group" "client" {
  id = var.client_security_group_id
}

data "aws_security_group" "additional_client" {
  # Keyed by list position, not by id, so an id another resource creates in
  # the same apply (a new standby console's group) still plans.
  for_each = { for i, id in var.additional_client_security_group_ids : tostring(i) => id }
  id       = each.value
}

data "aws_vpc" "client" {
  id = data.aws_security_group.client.vpc_id
}

locals {
  init_script = templatefile("${path.module}/pdf-init.sh.tftpl", {
    region          = var.region
    gotenberg_image = var.gotenberg_image
    api_timeout     = var.api_timeout
    memory_max      = var.memory_max
  })
}

resource "aws_security_group" "pdf" {
  name        = var.name
  description = "pdf-host"
  vpc_id      = data.aws_security_group.client.vpc_id

  # Only the console connects. Container egress is fenced in pdf-init.sh.tftpl.
  ingress {
    from_port       = 3000
    to_port         = 3000
    protocol        = "tcp"
    security_groups = distinct(concat([var.client_security_group_id], var.additional_client_security_group_ids))
  }

  # Packages, the image and public assets. Administration uses Session Manager.
  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }

  tags = { Name = var.name }

  lifecycle {
    precondition {
      condition     = alltrue([for g in data.aws_security_group.additional_client : g.vpc_id == data.aws_security_group.client.vpc_id])
      error_message = "Every additional client security group must be in the client group's VPC; a group in another VPC cannot reach the PDF host."
    }
  }
}

resource "aws_iam_role" "pdf" {
  name = var.name
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ec2.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

resource "aws_iam_role_policy_attachment" "pdf_ssm" {
  role       = aws_iam_role.pdf.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

# AmazonSSMManagedInstanceCore grants ssm:GetParameter* on "*". Left alone,
# this box could read the deployment's scan tag key and its release key. An
# explicit Deny beats the managed Allow and names only the parameter-read
# actions, so Session Manager is untouched. Same shape as region-host's
# host_ssm_parameter_scope, with no parameter allowed at all.
resource "aws_iam_role_policy" "no_parameters" {
  name = "${var.name}-no-parameters"
  role = aws_iam_role.pdf.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect = "Deny"
        Action = [
          "ssm:GetParameter",
          "ssm:GetParameters",
          "ssm:GetParameterHistory",
          "ssm:GetParametersByPath",
        ]
        Resource = "*"
      },
    ]
  })
}

resource "aws_iam_instance_profile" "pdf" {
  name = var.name
  role = aws_iam_role.pdf.name
}

resource "aws_instance" "pdf" {
  depends_on = [aws_iam_role_policy.no_parameters, aws_iam_role_policy_attachment.pdf_ssm]

  ami                    = var.ami_id
  instance_type          = var.instance_type
  subnet_id              = var.subnet_id
  vpc_security_group_ids = [aws_security_group.pdf.id]
  iam_instance_profile   = aws_iam_instance_profile.pdf.name

  # EC2 caps user data at 16 KiB. cloud-init unpacks gzip.
  user_data_base64            = base64gzip(local.init_script)
  user_data_replace_on_change = false

  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }

  root_block_device {
    volume_size = 20
    volume_type = "gp3"
    encrypted   = true
  }

  tags = { Name = var.name }

  # A newer image or an edited script never replaces the box by itself.
  # Changing either is an explicit
  # `tofu apply -replace=module.<name>.aws_instance.pdf`. A replaced box
  # has a new private IP: update the console's CARLOS_PDF_ADDR.
  lifecycle {
    ignore_changes = [ami, user_data, user_data_base64]

    precondition {
      condition     = var.subnet_id != null || data.aws_vpc.client.default
      error_message = "The client security group is not in the default VPC, so the PDF host cannot use the default subnet: its security group and its instance would be in different VPCs. Pass subnet_id naming a subnet in the client group's VPC."
    }
  }
}
