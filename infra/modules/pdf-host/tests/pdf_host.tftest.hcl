# Mock resources only: this suite never contacts an AWS account.
mock_provider "aws" {}

override_data {
  target = data.aws_security_group.client
  values = { vpc_id = "vpc-0aaaaaaaaaaaaaaaa" }
}

override_data {
  target = data.aws_vpc.client
  values = { default = true }
}

override_resource {
  target = aws_instance.pdf
  values = { private_ip = "10.0.1.23" }
}

variables {
  name                     = "carlos-test-pdf"
  ami_id                   = "ami-0123456789abcdef0"
  client_security_group_id = "sg-0123456789abcdef0"
  region                   = "eu-west-1"
}

run "the_fence" {
  command = plan
  assert {
    condition     = length(aws_security_group.pdf.ingress) == 1
    error_message = "exactly one ingress rule"
  }
  assert {
    condition = alltrue([
      for i in aws_security_group.pdf.ingress :
      i.from_port == 3000 && i.to_port == 3000 && i.protocol == "tcp"
      && i.security_groups == toset([var.client_security_group_id])
      && try(length(i.cidr_blocks), 0) == 0 && try(length(i.ipv6_cidr_blocks), 0) == 0
      && try(length(i.prefix_list_ids), 0) == 0 && !coalesce(i.self, false)
    ])
    error_message = "TCP 3000 from the client group only"
  }
  assert {
    condition     = aws_security_group.pdf.vpc_id == "vpc-0aaaaaaaaaaaaaaaa"
    error_message = "the group must share the client's VPC"
  }
}

run "the_box" {
  command = plan
  assert {
    condition = (
      aws_instance.pdf.metadata_options[0].http_endpoint == "enabled"
      && aws_instance.pdf.metadata_options[0].http_tokens == "required"
      && aws_instance.pdf.metadata_options[0].http_put_response_hop_limit == 1
    )
    error_message = "IMDSv2 with one hop only"
  }
  assert {
    condition     = aws_instance.pdf.root_block_device[0].encrypted && aws_instance.pdf.instance_type == "t4g.medium"
    error_message = "encrypted root and t4g.medium by default"
  }
  assert {
    condition     = aws_instance.pdf.user_data_base64 == base64gzip(local.init_script) && length(base64gzip(local.init_script)) < 21800
    error_message = "compressed init must fit EC2's user data limit"
  }
  assert {
    # Lifecycle is not exposed in resource values. Check the declaration too;
    # the apply/plan pair below checks its effect on a changed init script.
    condition     = can(regex("ignore_changes\\s*=\\s*\\[ami,\\s*user_data,\\s*user_data_base64\\]", file("${path.module}/main.tf")))
    error_message = "AMI and both user data forms require explicit replacement"
  }
}

run "ssm_only" {
  command = plan
  assert {
    condition = (
      aws_iam_role_policy_attachment.pdf_ssm.policy_arn == "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
      && aws_iam_role_policy_attachment.pdf_ssm.role == aws_iam_role.pdf.name
      && aws_iam_instance_profile.pdf.role == aws_iam_role.pdf.name
      && aws_instance.pdf.iam_instance_profile == aws_iam_instance_profile.pdf.name
    )
    error_message = "the instance must use the SSM role"
  }
  assert {
    condition = (
      length(jsondecode(aws_iam_role_policy.no_parameters.policy).Statement) == 1
      && jsondecode(aws_iam_role_policy.no_parameters.policy).Statement[0].Effect == "Deny"
      && jsondecode(aws_iam_role_policy.no_parameters.policy).Statement[0].Resource == "*"
      && toset(jsondecode(aws_iam_role_policy.no_parameters.policy).Statement[0].Action) == toset([
        "ssm:GetParameter", "ssm:GetParameters", "ssm:GetParameterHistory", "ssm:GetParametersByPath",
      ])
    )
    error_message = "all parameter reads must be explicitly denied"
  }
}

run "container_config" {
  command = plan
  assert {
    condition = alltrue([
      strcontains(local.init_script, "--restart=always"),
      strcontains(local.init_script, "--network bridge"),
      strcontains(local.init_script, "-p \"$ip:3000:3000\" --dns \"$resolver\""),
      strcontains(local.init_script, "gotenberg --api-timeout='55s'"),
      strcontains(local.init_script, "--chromium-deny-list='^file:(?!//\\/tmp/).*|"),
      strcontains(local.init_script, "--chromium-deny-private-ips"),
      strcontains(local.init_script, "--api-download-from-deny-private-ips"),
      strcontains(local.init_script, "--webhook-disable"),
      !strcontains(local.init_script, "--webhook-deny-list"),
      strcontains(local.init_script, "--memory='3g' --memory-swap='3g'"),
      strcontains(local.init_script, "--cap-drop=ALL --security-opt no-new-privileges"),
      can(regex("^gotenberg/gotenberg@sha256:[0-9a-f]{64}$", var.gotenberg_image)),
    ])
    error_message = "private bind, explicit bridge/DNS, digest pin and checked engine flags"
  }
  assert {
    condition = alltrue([
      for cidr in [
        "0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "169.254.0.0/16", "169.254.169.254/32",
        "172.16.0.0/12", "192.0.0.0/24", "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/4", "240.0.0.0/4",
      ] : strcontains(local.init_script, "daddr ${cidr} drop")
    ])
    error_message = "all IPv4 docEngineEgressDeny destinations must be dropped"
  }
  assert {
    condition = alltrue([
      strcontains(local.init_script, "table inet pdf_fence {"),
      strcontains(local.init_script, "type filter hook forward priority -10; policy accept;"),
      strcontains(local.init_script, "type filter hook input priority -10; policy accept;"),
      strcontains(local.init_script, "iifname \"docker0\" jump container_egress"),
      strcontains(local.init_script, "iifname \"docker0\" jump container_host"),
      length(regexall("ip daddr \\$resolver udp dport 53 accept", local.init_script)) == 1,
      length(regexall("ip daddr \\$resolver tcp dport 53 accept", local.init_script)) == 1,
      !strcontains(local.init_script, "hook output"),
      !strcontains(local.init_script, "flush ruleset"),
    ])
    error_message = "only container forward/input are fenced, with DNS exceptions and no global flush"
  }
  assert {
    condition = alltrue([
      can(regex("chain container_host \\{[^}]*ct state established ct direction reply accept\\n    drop\\n", local.init_script)),
      can(regex("chain container_egress \\{[^}]*ip daddr \\$resolver tcp dport 53 accept[^}]*ip daddr 0\\.0\\.0\\.0/8 drop", local.init_script)),
      !strcontains(local.init_script, "ct state established,related accept"),
      strcontains(local.init_script, "vpc_cidrs=$(imds \"network/interfaces/macs/$mac/vpc-ipv4-cidr-blocks\")"),
      can(regex("chain container_egress \\{[^}]*ip daddr \\$resolver tcp dport 53 accept\\n\\$vpc_drops", local.init_script)),
      can(regex("chain container_egress \\{\\n    meta nfproto ipv6 drop", local.init_script)),
      strcontains(local.init_script, "meta nfproto ipv4 ct state established ct direction reply accept"),
      strcontains(local.init_script, "print(vpc.network_address + 2)"),
    ])
    error_message = "DNS precedes the deny list; host traffic ends in drop; only replies bypass the fence"
  }
  assert {
    condition = alltrue([
      strcontains(local.init_script, "Before=docker.service"),
      strcontains(local.init_script, "ExecStart=/usr/local/sbin/pdf-fence"),
      strcontains(local.init_script, "After=network-online.target"),
      strcontains(local.init_script, "Requires=pdf-fence.service"),
      strcontains(local.init_script, "After=pdf-fence.service"),
      strcontains(local.init_script, "ExecStartPre=/usr/local/sbin/pdf-fence"),
      strcontains(local.init_script, "systemctl mask docker.service docker.socket nftables.service"),
    ])
    error_message = "Docker must refuse startup if the fence fails, including restarts"
  }
}

run "create_mock_box" {
  command = apply
  assert {
    condition     = output.pdf_addr == "http://10.0.1.23:3000"
    error_message = "the console needs the private HTTP origin"
  }
  assert {
    condition     = aws_iam_role_policy.no_parameters.role == aws_iam_role.pdf.id
    error_message = "the Deny must be attached to the instance's role"
  }
}

run "changed_init_does_not_update_box" {
  command = plan
  variables {
    api_timeout = "50s"
    ami_id      = "ami-11111111111111111"
  }
  assert {
    condition     = aws_instance.pdf.user_data_base64 == base64gzip(templatefile("${path.module}/pdf-init.sh.tftpl", { region = var.region, gotenberg_image = var.gotenberg_image, api_timeout = "55s", memory_max = var.memory_max })) && aws_instance.pdf.ami == "ami-0123456789abcdef0"
    error_message = "changing the init template or AMI must leave the existing instance alone"
  }
}

run "another_vpc_needs_a_subnet" {
  command = plan
  override_data {
    target = data.aws_vpc.client
    values = { default = false }
  }
  expect_failures = [aws_instance.pdf]
}

run "custom_memory_limit" {
  command = plan
  variables {
    memory_max = "2g"
  }
  assert {
    condition     = strcontains(local.init_script, "--memory='2g' --memory-swap='2g'")
    error_message = "memory_max must cap both RAM and combined RAM/swap"
  }
}

run "memory_limit_cannot_disable_cap" {
  command = plan
  variables {
    memory_max = "0"
  }
  expect_failures = [var.memory_max]
}

run "memory_limit_cannot_inject_shell" {
  command = plan
  variables {
    memory_max = "3g'; exit 0; #"
  }
  expect_failures = [var.memory_max]
}

run "chromium_cannot_call_itself" {
  command = plan
  assert {
    condition = alltrue([
      for url in [
        "http://127.0.0.1:3000/health", "http://127.255.255.254/version",
        "http://[::1]:3000/forms/chromium/convert/html", "http://[::]:3000/health",
        "http://localhost:3000/health", "http://LOCALHOST./health", "http://0.0.0.0:3000/health",
        "http://172.17.0.2:3000/forms/chromium/convert/html", "http://10.0.1.23:3000/health",
        "http://foo.localhost:3000/health", "http://x.localhost./health",
        "http://ip6-localhost:3000/health", "http://ip6-loopback:3000/health",
        "http://[::ffff:7f00:1]:3000/health", "http://[::ffff:127.0.0.1]:3000/health",
        "http://u@127.0.0.1:3000/health", "HTTP://LOCALHOST:3000/", "https://0.0.0.0/",
      ] : can(regex(regex("--chromium-deny-list='[^']*?[|]([^']*)'", local.init_script)[0], url))
    ])
    error_message = "Chromium must refuse loopback and the Gotenberg API, including the container bridge address"
  }
  assert {
    condition = alltrue([
      for url in [
        "https://example.com/image.png", "http://example.com:8080/image.png",
        "http://example.com:3000/image.png", "http://93.184.215.14:3000/image.png",
        "https://example.com/a.png", "https://localhost.example.com/x",
        "https://my127.example.com/", "http://ip6-localhost.example.com/",
      ] : !can(regex(regex("--chromium-deny-list='[^']*?[|]([^']*)'", local.init_script)[0], url))
    ])
    error_message = "ordinary public HTTP and HTTPS assets must remain reachable"
  }
  assert {
    # OpenTofu uses RE2; Gotenberg 8.39.0 uses regexp2 with lookahead.
    # Pin the file arm and scope, then test its extracted exemption below.
    condition     = strcontains(local.init_script, "--chromium-deny-list='^file:(?!//\\/tmp/).*|(?i:^https?://")
    error_message = "the default file rule must stay byte-identical with case-insensitivity scoped to HTTP"
  }
  assert {
    condition     = can(regex("^file:${regex("--chromium-deny-list='\\^file:\\(\\?!([^)]*)\\)\\.\\*", local.init_script)[0]}", "file:///tmp/index.html"))
    error_message = "file:///tmp/index.html must be allowed by the file exemption"
  }
  assert {
    condition     = !can(regex("^file:${regex("--chromium-deny-list='\\^file:\\(\\?!([^)]*)\\)\\.\\*", local.init_script)[0]}", "file:///TMP/x"))
    error_message = "file:///TMP/x must be denied by the case-sensitive file rule"
  }
}

run "metadata_retry_is_bounded" {
  command = plan
  assert {
    condition = alltrue([
      length(regexall("curl -fsS --connect-timeout 3 --max-time 10 --retry 4 --retry-connrefused --retry-max-time 45", local.init_script)) == 2,
      strcontains(local.init_script, "StartLimitIntervalSec=1800\nStartLimitBurst=3"),
      strcontains(local.init_script, "Restart=on-failure\nRestartSec=5\nTimeoutStartSec=300"),
      strcontains(local.init_script, "Requires=pdf-fence.service\nAfter=pdf-fence.service"),
      strcontains(local.init_script, "ExecStartPre=/usr/local/sbin/pdf-fence"),
    ])
    error_message = "metadata requests and fence restarts must be bounded while Docker still requires a loaded fence"
  }
}

run "memory_below_minimum_1m" {
  command = plan
  variables {
    memory_max = "1m"
  }
  expect_failures = [var.memory_max]
}

run "memory_below_minimum_5m" {
  command = plan
  variables {
    memory_max = "5m"
  }
  expect_failures = [var.memory_max]
}

run "memory_below_minimum_5M" {
  command = plan
  variables {
    memory_max = "5M"
  }
  expect_failures = [var.memory_max]
}

run "memory_at_or_above_minimum_6m" {
  command = plan
  variables {
    memory_max = "6m"
  }
}

run "memory_at_or_above_minimum_6M" {
  command = plan
  variables {
    memory_max = "6M"
  }
}

run "memory_at_or_above_minimum_10m" {
  command = plan
  variables {
    memory_max = "10m"
  }
}

run "memory_at_or_above_minimum_1g" {
  command = plan
  variables {
    memory_max = "1g"
  }
}

run "memory_at_or_above_minimum_1G" {
  command = plan
  variables {
    memory_max = "1G"
  }
}

run "a_standby_group_is_admitted_too" {
  command = plan
  variables {
    additional_client_security_group_ids = ["sg-0fedcba9876543210"]
  }
  override_data {
    target = data.aws_security_group.additional_client
    values = { vpc_id = "vpc-0aaaaaaaaaaaaaaaa" }
  }
  assert {
    condition = alltrue([
      for i in aws_security_group.pdf.ingress :
      i.from_port == 3000 && i.to_port == 3000 && i.protocol == "tcp"
      && i.security_groups == toset([var.client_security_group_id, "sg-0fedcba9876543210"])
    ])
    error_message = "TCP 3000 from the client group and the standby group only"
  }
  assert {
    condition     = length(aws_security_group.pdf.ingress) == 1 && aws_security_group.pdf.vpc_id == "vpc-0aaaaaaaaaaaaaaaa"
    error_message = "one ingress rule, in the client's VPC"
  }
}

run "a_standby_group_in_another_vpc_is_refused" {
  command = plan
  variables {
    additional_client_security_group_ids = ["sg-0fedcba9876543210"]
  }
  override_data {
    target = data.aws_security_group.additional_client
    values = { vpc_id = "vpc-0bbbbbbbbbbbbbbbb" }
  }
  expect_failures = [aws_security_group.pdf]
}

run "a_malformed_additional_group_is_refused" {
  command = plan
  variables {
    additional_client_security_group_ids = ["not-a-group"]
  }
  expect_failures = [var.additional_client_security_group_ids]
}

run "duplicate_groups_make_one_rule" {
  command = plan
  variables {
    additional_client_security_group_ids = ["sg-0123456789abcdef0", "sg-0fedcba9876543210", "sg-0fedcba9876543210"]
  }
  override_data {
    target = data.aws_security_group.additional_client
    values = { vpc_id = "vpc-0aaaaaaaaaaaaaaaa" }
  }
  assert {
    condition = alltrue([
      for i in aws_security_group.pdf.ingress :
      i.security_groups == toset([var.client_security_group_id, "sg-0fedcba9876543210"])
    ])
    error_message = "duplicates collapse to one entry per group"
  }
}
