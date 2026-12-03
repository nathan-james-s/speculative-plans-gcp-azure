resource "random_password" "db" {
  length = 16
}

locals {
  alphabet = split("", "abcdefghijklmnopqrstuvwxyz0123456789")
}

locals {
  a = random_password.db.result
  b = upper(local.a)
  c = { inner = { value = local.b } }
  n = index(local.alphabet, lower(substr(local.c.inner.value, 0, 1)))
}

resource "random_id" "c0" {
  count       = local.n
  byte_length = 2
}
