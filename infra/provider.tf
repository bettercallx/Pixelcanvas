terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.7.0"
    }
  }
}

# credentials come from ~/.aws/credentials (copy from Learner Lab "AWS Details" each session)
provider "aws" {
  region = var.aws_region
}
