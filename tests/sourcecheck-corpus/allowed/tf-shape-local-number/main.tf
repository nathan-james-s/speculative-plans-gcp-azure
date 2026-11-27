locals {
  n = 3
}

resource "random_id" "n" {
  count       = local.n
  byte_length = 2
}
