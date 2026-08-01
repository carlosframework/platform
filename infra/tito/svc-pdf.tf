# svc/pdf: one Gotenberg behind Caddy basic-auth — the platform spec's
# PDF/render service (seeing, therefore stateless BY CONSTRUCTION: no
# bucket grant, no database, no volume beyond the OS). Tito's invoice
# work can consume this before any platform code exists.

resource "aws_security_group" "svc_pdf" {
  name        = "carlos-tito-svc-pdf"
  description = "Gotenberg, reachable from the fleet only"
  ingress {
    from_port       = 443
    to_port         = 443
    protocol        = "tcp"
    security_groups = [aws_security_group.host_ie.id]
  }
  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }
}

# SSM only; NO bucket or SSM-parameter grants — statelessness is imposed,
# not promised.
resource "aws_iam_role" "svc_pdf" {
  name = "carlos-tito-svc-pdf"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ec2.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

resource "aws_iam_role_policy_attachment" "svc_pdf_ssm" {
  role       = aws_iam_role.svc_pdf.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

resource "aws_iam_instance_profile" "svc_pdf" {
  name = "carlos-tito-svc-pdf"
  role = aws_iam_role.svc_pdf.name
}

resource "aws_instance" "svc_pdf" {
  ami                         = data.aws_ami.debian_arm64.id
  instance_type               = "t4g.small"
  vpc_security_group_ids      = [aws_security_group.svc_pdf.id]
  iam_instance_profile        = aws_iam_instance_profile.svc_pdf.name
  user_data                   = file("${path.module}/svc-pdf-init.sh")
  user_data_replace_on_change = false
  root_block_device {
    volume_size = 20
    volume_type = "gp3"
    encrypted   = true
  }
  tags = { Name = "carlos-tito-svc-pdf" }
}
