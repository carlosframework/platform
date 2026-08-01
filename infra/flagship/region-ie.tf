# The IE region of the flagship: one Graviton box running `carlos agent`,
# behind an Elastic IP. The box is disposable by construction — all
# durable state is in the buckets — so there is no backup story for hosts
# at all, only for buckets.

data "aws_ami" "debian_arm64" {
  most_recent = true
  owners      = ["136693071363"] # Debian
  filter {
    name   = "name"
    values = ["debian-13-arm64-*"]
  }
  filter {
    name   = "architecture"
    values = ["arm64"]
  }
}

resource "aws_security_group" "host_ie" {
  name        = "carlos-flagship-ie"
  description = "carlos flagship IE host"
  ingress {
    from_port   = 80
    to_port     = 80
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }
  ingress {
    from_port   = 443
    to_port     = 443
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }
  # No SSH ingress: admin access is SSM Session Manager only, and the
  # carlos binary arrives from the deployment bucket, not over scp.
  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }
}

resource "aws_iam_role" "host" {
  name = "carlos-flagship-host"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ec2.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

# Residency enforced by construction: the host role reaches the deployment
# bucket plus ITS OWN region's data bucket and nothing else.
resource "aws_iam_role_policy" "host_buckets" {
  name = "carlos-flagship-host-buckets"
  role = aws_iam_role.host.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect = "Allow"
        Action = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]
        Resource = [
          "${aws_s3_bucket.deployment.arn}/*",
          "${aws_s3_bucket.data_ie.arn}/*",
        ]
      },
      {
        Effect   = "Allow"
        Action   = ["s3:ListBucket", "s3:GetBucketLocation"]
        Resource = [aws_s3_bucket.deployment.arn, aws_s3_bucket.data_ie.arn]
      },
      {
        Effect   = "Allow"
        Action   = ["ssm:GetParameter"]
        Resource = "arn:aws:ssm:eu-west-1:${local.account}:parameter/carlos/*"
      },
    ]
  })
}

resource "aws_iam_role_policy_attachment" "host_ssm" {
  role       = aws_iam_role.host.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

resource "aws_iam_instance_profile" "host" {
  name = "carlos-flagship-host"
  role = aws_iam_role.host.name
}

resource "aws_instance" "host_ie" {
  ami                         = data.aws_ami.debian_arm64.id
  instance_type               = "t4g.small"
  vpc_security_group_ids      = [aws_security_group.host_ie.id]
  iam_instance_profile        = aws_iam_instance_profile.host.name
  user_data                   = file("${path.module}/host-init.sh")
  user_data_replace_on_change = false
  root_block_device {
    volume_size = 20
    volume_type = "gp3"
    encrypted   = true
  }
  tags = { Name = "carlos-flagship-ie" }
}

resource "aws_eip" "host_ie" {
  domain   = "vpc"
  instance = aws_instance.host_ie.id
  tags     = { Name = "carlos-flagship-ie" }
}
