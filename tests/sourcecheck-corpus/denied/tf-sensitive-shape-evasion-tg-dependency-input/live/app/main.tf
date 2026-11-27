variable "db_password" {
  type = string
}

resource "random_id" "len" {
  count       = length(var.db_password)
  byte_length = 2
}
