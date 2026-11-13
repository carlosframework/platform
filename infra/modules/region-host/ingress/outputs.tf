output "public_ips" {
  description = "Public IPv4 addresses for the load balancer, one address per availability zone."
  value       = { for az, zone in var.zones : az => zone.allocation_id != null ? data.aws_eip.existing[az].public_ip : aws_eip.public[az].public_ip }
}
output "allocation_ids" {
  value = { for az, zone in var.zones : az => zone.allocation_id != null ? zone.allocation_id : aws_eip.public[az].id }
}
output "target_group_arns" {
  value = { for port, group in aws_lb_target_group.target : port => group.arn }
}
output "nlb_security_group_id" {
  value = aws_security_group.nlb.id
}
output "nlb_arn_suffix" {
  value = aws_lb.nlb.arn_suffix
}
output "target_group_arn_suffixes" {
  value = { for port, group in aws_lb_target_group.target : port => group.arn_suffix }
}
output "proxy_protocol_sources" {
  description = "Private IPv4 addresses of the load balancer nodes, one per availability zone, sorted. These are the values for CARLOS_INGRESS_PROXY_SOURCES."
  value       = sort([for node in data.aws_network_interface.node : node.private_ip])
}
