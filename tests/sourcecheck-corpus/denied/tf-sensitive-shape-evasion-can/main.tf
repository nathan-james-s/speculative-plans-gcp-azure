resource "random_password" "db" {
  length = 16
}

locals {
  alphabet = split("", "abcdefghijklmnopqrstuvwxyz0123456789")
}

resource "random_id" "is_a" {
  count       = can(regex("^a", random_password.db.result)) ? 1 : 0
  byte_length = 2
}
