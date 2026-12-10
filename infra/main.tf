# one EC2 instance running docker compose (Redis + N servers + Nginx), in the default VPC

data "aws_vpc" "default" {
  default = true
}

data "aws_ami" "al2023" {
  most_recent = true
  owners      = ["amazon"]
  filter {
    name   = "name"
    values = ["al2023-ami-2023*-x86_64"]
  }
}

resource "aws_security_group" "pixelcanvas" {
  name   = "pixelcanvas"
  vpc_id = data.aws_vpc.default.id

  ingress {
    description = "Nginx: browsers and load tester"
    from_port   = 80
    to_port     = 80
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }

  ingress {
    description = "SSH"
    from_port   = 22
    to_port     = 22
    protocol    = "tcp"
    cidr_blocks = [var.my_ip]
  }

  ingress {
    description = "Grafana"
    from_port   = 3000
    to_port     = 3000
    protocol    = "tcp"
    cidr_blocks = [var.my_ip]
  }

  ingress {
    description = "Redis: redis-cli and loadtest -rollback-at"
    from_port   = 6379
    to_port     = 6379
    protocol    = "tcp"
    cidr_blocks = [var.my_ip]
  }

  ingress {
    description = "all traffic between our instances (load generator to server box)"
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    self        = true
  }

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }
}

resource "aws_instance" "pixelcanvas" {
  ami                    = data.aws_ami.al2023.id
  instance_type          = var.instance_type
  key_name               = var.key_name
  vpc_security_group_ids = [aws_security_group.pixelcanvas.id]

  root_block_device {
    volume_size = 20 # GB, room for Docker images
  }

  # runs once on first boot; progress in /var/log/cloud-init-output.log
  user_data = templatefile("${path.module}/user_data.sh", {
    repo_url = var.repo_url
    branch   = var.branch
    servers  = var.servers
  })

  tags = {
    Name = "pixelcanvas"
  }
}

# separate box for the load tester, so it doesn't compete with the servers for CPU
resource "aws_instance" "loadgen" {
  count                  = var.loadgen ? 1 : 0
  ami                    = data.aws_ami.al2023.id
  instance_type          = var.instance_type
  key_name               = var.key_name
  vpc_security_group_ids = [aws_security_group.pixelcanvas.id]

  root_block_device {
    volume_size = 20
  }

  user_data = templatefile("${path.module}/loadgen_user_data.sh", {
    repo_url = var.repo_url
    branch   = var.branch
  })

  tags = {
    Name = "pixelcanvas-loadgen"
  }
}
