variable "db_password" {
  type      = string
  sensitive = true
}

resource "random_id" "n" {
  count       = length(yamldecode("[${var.db_password}]"))
  byte_length = 2
}
