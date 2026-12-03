# A sensitive variable through data "null_data_source", whose outputs are its
# inputs without their sensitivity, during the plan.
terraform {
  required_providers {
    null = {
      source = "hashicorp/null"
    }
  }
}

variable "db_password" {
  type      = string
  sensitive = true
}

data "null_data_source" "copy" {
  inputs = { p = var.db_password }
}

output "head" {
  value = substr(data.null_data_source.copy.outputs.p, 0, 10)
}
