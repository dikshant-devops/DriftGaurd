terraform {
  required_version = ">= 1.6"
  required_providers {
    aws = {
      source = "hashicorp/aws"
    }
  }
  backend "s3" {}
}

variable "size" {
  type = string
}

locals {
  bucket = "prod-logs"
}

module "app" {
  source        = "../../modules/app"
  instance_type = var.size
  name          = "prod-app"
}

module "worker" {
  source        = "../../modules/app"
  instance_type = var.size
  name          = "prod-worker"
}

resource "aws_s3_bucket" "logs" {
  bucket = local.bucket
}
