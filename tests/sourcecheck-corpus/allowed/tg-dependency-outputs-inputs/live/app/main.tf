variable "db_password" {
  type      = string
  sensitive = true
}

variable "db_upper" {
  type      = string
  sensitive = true
}

variable "db_url" {
  type      = string
  sensitive = true
}

variable "subnet_id" {
  type = string
}

variable "tier" {
  type = string
}

resource "terraform_data" "app" {
  input = {
    subnet = var.subnet_id
    tier   = var.tier
    url    = var.db_url
  }
}
