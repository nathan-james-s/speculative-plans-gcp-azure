resource "random_password" "db" {
  length = 16
}

locals {
  alphabet = split("", "abcdefghijklmnopqrstuvwxyz0123456789")
}

resource "random_id" "as" {
  count       = length([for c in split("", random_password.db.result) : c if c == "a"])
  byte_length = 2
}
