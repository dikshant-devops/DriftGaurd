# Local drift simulation: terraform_data is Terraform's built-in resource, so
# this unit needs no provider download, no credentials and no network.
terraform {
  required_version = ">= 1.6"
}

variable "size" {
  type        = string
  description = "Instance size for the app"
}

locals {
  tier = "standard"
}

# Drift fixed via terraform.tfvars (var.size).
resource "terraform_data" "app" {
  input = var.size
}

# Drift fixed via the literal in this block.
resource "terraform_data" "bucket" {
  input = "dev-logs"
}

# Drift fixed via local.tier.
resource "terraform_data" "tier" {
  input = local.tier
}

# Drift fixed via the module call argument (never the shared module body).
module "svc" {
  source   = "../../modules/svc"
  replicas = 2
}
