output "clamd_addr" {
  description = "Where the console reaches clamd: set it as CARLOS_CLAMD_ADDR. A private address, reachable only from the client security group. It changes if the box is replaced."
  value       = "${aws_instance.scanner.private_ip}:3310"
}

output "stream_max_bytes" {
  description = "clamd's StreamMaxLength in bytes: set it as CARLOS_CLAMD_MAX_BYTES on the console."
  value       = var.stream_max_bytes
}

output "instance_id" {
  description = "EC2 instance id of the scanner box, for SSM."
  value       = aws_instance.scanner.id
}

output "security_group_id" {
  description = "Security group id of the scanner box."
  value       = aws_security_group.scanner.id
}
