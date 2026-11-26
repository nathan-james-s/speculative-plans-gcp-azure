variable "subnet_id" { type = string }
resource "terraform_data" "net" { input = var.subnet_id }
