variable "instance_type" {
  type        = string
  description = "EC2 instance size"
}

variable "name" {
  type        = string
  description = "Name tag"
}

resource "aws_instance" "this" {
  ami           = "ami-0abcdef1234567890"
  instance_type = var.instance_type
  tags = {
    Name = var.name
  }
}

output "id" {
  description = "Instance ID"
  value       = aws_instance.this.id
}
