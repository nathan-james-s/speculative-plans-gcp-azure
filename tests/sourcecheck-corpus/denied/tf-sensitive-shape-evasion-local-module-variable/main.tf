resource "random_password" "db" {
  length = 16
}

locals {
  alphabet = split("", "abcdefghijklmnopqrstuvwxyz0123456789")
}

module "counter" {
  source = "./modules/counter"
  n      = index(local.alphabet, substr(random_password.db.result, 0, 1))
}
