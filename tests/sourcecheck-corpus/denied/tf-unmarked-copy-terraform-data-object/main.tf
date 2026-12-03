# The whole resource holds its output.
resource "terraform_data" "vault" {
  input = "placeholder"
  lifecycle {
    ignore_changes = all
  }
}

locals {
  all = [for k, v in terraform_data.vault : v]
}

output "parts" {
  value = split("", jsonencode(local.all))
}
