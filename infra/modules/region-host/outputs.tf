output "eip_public_ip" {
  description = "Public IP of the host's Elastic IP — the address DNS records point at."
  value       = var.mode == "fixed" ? aws_eip.host[0].public_ip : null
}

output "instance_id" {
  description = "EC2 instance id of the host."
  value       = var.mode == "fixed" ? aws_instance.host[0].id : null
}

output "security_group_id" {
  description = "Security group id of the host — useful for sibling services that admit traffic from the fleet only."
  value       = var.mode == "fixed" ? aws_security_group.host[0].id : aws_security_group.group[0].id
}

output "role_arn" {
  description = "ARN of the host IAM role."
  value       = aws_iam_role.host.arn
}

output "role_name" {
  description = "Name of the host IAM role."
  value       = aws_iam_role.host.name
}

output "alerts_topic_arn" {
  description = "ARN used for alert notifications. Null when both alerts_email and alerts_topic_arn are empty."
  value       = local.alerts_topic_arn
}

output "ami_id" {
  description = "AMI ID selected for this host or group."
  value       = var.mode == "fixed" ? data.aws_ami.debian_arm64[0].id : var.group_config.ami_id
}

output "store_user_boundary_arn" {
  description = "ARN of the permissions boundary store users are created under. Set it as CARLOS_STORE_USER_BOUNDARY on the console, which refuses to boot with a storage backend and no boundary. Null when store_bucket_prefix is empty."
  value       = var.store_bucket_prefix == "" ? null : aws_iam_policy.store_user_boundary[0].arn
}

output "vpc_cidr" {
  description = "CIDR of the VPC the host lives in — the value for CARLOS_RELAY_DENY_CIDRS on a box that runs the relay."
  value       = data.aws_vpc.host.cidr_block
}

output "ingress_target_groups" {
  description = "The value for a fixed box's CARLOS_INGRESS_TARGET_GROUPS: ingress_target_group_arns, comma-separated. Add it to the box's host-env only after this module's role and the target group attributes are applied and checked with aws elbv2 describe-target-group-attributes. Null when ingress_target_group_arns is empty, and in group mode."
  value       = var.mode == "fixed" && length(var.ingress_target_group_arns) > 0 ? join(",", var.ingress_target_group_arns) : null
}

output "termination_queue_url" {
  description = "The queue that receives this region's EC2 terminated events."
  value       = aws_sqs_queue.terminations.id
}

output "group_name" {
  description = "Name of the Auto Scaling group. Null in fixed mode."
  value       = var.mode == "group" ? aws_autoscaling_group.group[0].name : null
}
output "group_arn" {
  description = "ARN of the Auto Scaling group. Null in fixed mode."
  value       = var.mode == "group" ? aws_autoscaling_group.group[0].arn : null
}
output "group_launch_template_id" {
  description = "ID of the group launch template. Null in fixed mode."
  value       = var.mode == "group" ? aws_launch_template.group[0].id : null
}
output "group_launch_template_version" {
  description = "Pinned launch template version used by the group. Null in fixed mode."
  value       = var.mode == "group" ? var.group_launch_template_version : null
}
output "group_ingress" {
  description = "NLB, security group, target groups and public IPv4 addresses used by the group. Null in fixed mode."
  value       = local.group_ingress
}
output "group_boot_parameters" {
  description = "SSM paths for the bootstrap object, hash, ingress and group termination queue. Null in fixed mode."
  value = var.mode == "group" ? {
    bootstrap_object      = "${local.group_ssm_path}/boot/bootstrap-object"
    bootstrap_sha256      = "${local.group_ssm_path}/boot/bootstrap-sha256"
    ingress               = aws_ssm_parameter.group_ingress[0].name
    termination_queue_url = aws_ssm_parameter.group_queue[0].name
  } : null
}

output "managed_fleet_user_boundary_arn" {
  description = "ARN of the permissions boundary managed fleet users are created under: the same policy as store_user_boundary_arn, which holds the fleet statements while managed_fleets_enabled is true. Give it to the console as its fleet user boundary. Null when managed fleets are off."
  value       = var.managed_fleets_enabled ? aws_iam_policy.store_user_boundary[0].arn : null
}

output "managed_fleet_user_path" {
  description = "IAM path managed fleet users are created under, for the console's fleet user path setting. Null when managed fleets are off."
  value       = var.managed_fleets_enabled ? var.managed_fleet_user_path : null
}

output "managed_fleet_bucket_prefix" {
  description = "Bucket-name prefix managed fleet buckets are created under, for the console's fleet bucket prefix setting. Null when managed fleets are off."
  value       = var.managed_fleets_enabled ? var.managed_fleet_bucket_prefix : null
}

output "mailer_user_name" {
  description = "The box-local mailer's IAM user (carlos-mailer-<region>, path /carlos-mailer/), for `aws iam create-access-key --user-name`. Null when mailer is unset. Its key is never in state: the runbook creates it."
  value       = var.mailer == null ? null : aws_iam_user.mailer[0].name
}
