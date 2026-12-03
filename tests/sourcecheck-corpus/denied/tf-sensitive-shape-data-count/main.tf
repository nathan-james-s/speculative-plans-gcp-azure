resource "random_password" "db" {
  length = 16
}

locals {
  alphabet = split("", "abcdefghijklmnopqrstuvwxyz0123456789")
}

data "google_compute_zones" "z" {
  count = length(random_password.db.result)
}
