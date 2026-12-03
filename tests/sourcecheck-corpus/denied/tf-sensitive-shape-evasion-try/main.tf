resource "random_password" "db" {
  length = 16
}

locals {
  alphabet = split("", "abcdefghijklmnopqrstuvwxyz0123456789")
}

resource "random_id" "c0" {
  count       = try(index(local.alphabet, substr(random_password.db.result, 0, 1)), 0)
  byte_length = 2
}
