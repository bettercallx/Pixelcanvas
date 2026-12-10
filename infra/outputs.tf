output "public_ip" {
  value = aws_instance.pixelcanvas.public_ip
}

output "ws_url" {
  description = "pass to loadtest -servers"
  value       = "ws://${aws_instance.pixelcanvas.public_ip}/ws"
}

output "ssh" {
  value = "ssh -i ~/.ssh/labsuser.pem ec2-user@${aws_instance.pixelcanvas.public_ip}"
}

output "private_ip" {
  description = "SERVER_HOST for experiments/run.sh on the load generator"
  value       = aws_instance.pixelcanvas.private_ip
}

output "loadgen_ssh" {
  value = var.loadgen ? "ssh -i ~/.ssh/labsuser.pem ec2-user@${aws_instance.loadgen[0].public_ip}" : null
}

output "loadgen_ip" {
  value = var.loadgen ? aws_instance.loadgen[0].public_ip : null
}

output "grafana_url" {
  value = "http://${aws_instance.pixelcanvas.public_ip}:3000"
}
