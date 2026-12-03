resource "random_password" "db" {
  length = 16
}

locals {
  alphabet = split("", "abcdefghijklmnopqrstuvwxyz0123456789")
}

module "counter" {
  source   = "./modules/counter"
  for_each = { first = random_password.db.result }
  s        = each.value
}
