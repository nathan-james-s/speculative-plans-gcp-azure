resource "random_password" "db" {
  length = 16
}

locals {
  alphabet = split("", "abcdefghijklmnopqrstuvwxyz0123456789")
}

resource "random_id" "c0" {
  count       = one([index(local.alphabet, substr(random_password.db.result, 0, 1))])
  byte_length = 2
}
