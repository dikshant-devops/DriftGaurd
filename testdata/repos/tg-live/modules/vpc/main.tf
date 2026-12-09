variable "cidr" {
  type        = string
  description = "VPC CIDR block"
}

resource "aws_vpc" "this" {
  cidr_block           = var.cidr
  enable_dns_hostnames = true
}

output "vpc_id" {
  description = "VPC ID"
  value       = aws_vpc.this.id
}
