# The first character of a password from state, as a plain number: time_static
# computes unix from rfc3339 during the plan, unmarked.
terraform {
  required_providers {
    time = {
      source = "hashicorp/time"
    }
  }
}

resource "random_password" "db" {
  length = 16
}

locals {
  alphabet = split("", "abcdefghijklmnopqrstuvwxyz0123456789")
}

resource "time_static" "c0" {
  rfc3339 = format("2000-01-01T00:00:%02dZ", index(local.alphabet, substr(random_password.db.result, 0, 1)))
}

output "c0" {
  value = time_static.c0.unix
}
