variable "aws_region" {
  type    = string
  default = "us-east-1"
}

# Learner Lab allows up to "large". c5 is not burstable, so CPU isn't throttled mid-test like t3.
# 2 vCPUs: with one CPU per server (compose), at most 2 servers get a full core each
variable "instance_type" {
  type    = string
  default = "c5.large"
}

# Learner Lab's key pair, only needed for SSH; download labsuser.pem from "AWS Details" into ~/.ssh
variable "key_name" {
  type    = string
  default = "vockey"
}

# your public IP as CIDR, e.g. "1.2.3.4/32" (curl ifconfig.me); SSH and Redis are only open to it
variable "my_ip" {
  type = string
}

variable "repo_url" {
  type    = string
  default = "https://github.com/bettercallx/Pixelcanvas.git"
}

variable "branch" {
  type    = string
  default = "main"
}

# how many Go servers compose starts on boot
variable "servers" {
  type    = number
  default = 2
}

# second instance for running experiments/run.sh from inside AWS
variable "loadgen" {
  type    = bool
  default = true
}
