output "pdf_addr" {
  description = "Set the console's `CARLOS_PDF_ADDR` to the module's `pdf_addr` output\n(`http://<private_ip>:3000`)"
  value       = "http://${aws_instance.pdf.private_ip}:3000"
}

output "instance_id" {
  value = aws_instance.pdf.id
}

output "security_group_id" {
  value = aws_security_group.pdf.id
}
