# The first character of a password from state, as a number of instances.
resource "random_password" "db" {
  length = 16
}

locals {
  alphabet = split("", "abcdefghijklmnopqrstuvwxyz0123456789")
}

resource "random_id" "c0" {
  count       = index(local.alphabet, substr(random_password.db.result, 0, 1))
  byte_length = 2
}
