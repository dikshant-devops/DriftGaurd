variable "replicas" {
  type        = number
  description = "Number of service replicas"
}

resource "terraform_data" "this" {
  input = var.replicas
}

output "replicas" {
  description = "Replica count"
  value       = terraform_data.this.output
}
