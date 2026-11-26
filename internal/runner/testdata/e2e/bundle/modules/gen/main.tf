variable "token" { type = string }
resource "terraform_data" "gen" { input = var.token }
