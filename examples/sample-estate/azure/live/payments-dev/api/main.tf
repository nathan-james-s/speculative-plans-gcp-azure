variable "subnet_id" {
  type = string
}

resource "terraform_data" "api" {
  input = {
    subnet_id = var.subnet_id
  }
}
