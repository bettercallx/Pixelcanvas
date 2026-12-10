#!/bin/bash
# first-boot setup: Docker + compose, clone the repo, start the stack
set -euxo pipefail

dnf install -y docker git
systemctl enable --now docker
usermod -aG docker ec2-user

# Amazon Linux's docker package has no compose/buildx plugins
plugins=/usr/local/lib/docker/cli-plugins
mkdir -p $plugins
curl -fsSL -o $plugins/docker-compose \
  https://github.com/docker/compose/releases/download/v2.29.7/docker-compose-linux-x86_64
curl -fsSL -o $plugins/docker-buildx \
  https://github.com/docker/buildx/releases/download/v0.17.1/buildx-v0.17.1.linux-amd64
chmod +x $plugins/docker-compose $plugins/docker-buildx

git clone --branch ${branch} ${repo_url} /home/ec2-user/Pixelcanvas
chown -R ec2-user:ec2-user /home/ec2-user/Pixelcanvas

cd /home/ec2-user/Pixelcanvas
docker compose --profile monitoring up -d --build --scale server=${servers}
