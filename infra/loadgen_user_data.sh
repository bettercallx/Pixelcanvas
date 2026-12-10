#!/bin/bash
# first-boot setup for the load generator: Docker (builds the load tester), git, tmux
set -euxo pipefail

dnf install -y docker git tmux
systemctl enable --now docker
usermod -aG docker ec2-user

git clone --branch ${branch} ${repo_url} /home/ec2-user/Pixelcanvas
chown -R ec2-user:ec2-user /home/ec2-user/Pixelcanvas

# 200+ WebSockets per run
echo "ec2-user soft nofile 65535" >> /etc/security/limits.conf
echo "ec2-user hard nofile 65535" >> /etc/security/limits.conf
