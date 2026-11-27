variable "db_password" {
  type      = string
  sensitive = true
}

resource "random_id" "len" {
  byte_length = 2
}
