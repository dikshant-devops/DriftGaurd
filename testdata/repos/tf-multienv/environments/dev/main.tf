terraform {
  required_version = ">= 1.6"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }
  backend "s3" {}
}

variable "size" {
  type        = string
  description = "App instance size"
}

module "app" {
  source        = "../../modules/app"
  instance_type = var.size
  name          = "dev-app"
}

resource "aws_s3_bucket" "logs" {
  bucket = "dev-logs"
}
