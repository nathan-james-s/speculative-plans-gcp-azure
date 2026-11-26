terraform {
  backend "gcs" {}
}
variable "name" { type = string }
resource "terraform_data" "new" { input = var.name }
