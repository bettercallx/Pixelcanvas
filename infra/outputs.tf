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
